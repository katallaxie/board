// Package httpapi serves the board HTTP protocol over any board.Backend.
package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"time"

	board "github.com/vercel/board/go-board"
	inspectui "github.com/vercel/board/go-board/internal/inspect"
)

// Options configures the HTTP handler and its request identity middleware.
type Options struct {
	BasePath       string
	Auth           AuthOptions
	OpenAPI        []byte
	Avatar         func(name string) (contentType string, body []byte, ok bool)
	WebhookHandler http.Handler
	WakeHandler    http.Handler
}

// Handler constructs a standard net/http handler implementing the board protocol.
// Discovery, the embedded inspector, configured static resources, webhooks, and
// wake callbacks are public routes. Board operations require a verified identity unless
// Auth.AllowAnonymous is enabled for a trusted local test.
func Handler(backend board.Backend, options ...Options) http.Handler {
	var opts Options
	if len(options) != 0 { opts = options[0] }
	auth := newAuthenticator(opts.Auth)
	base := strings.TrimSuffix(opts.BasePath, "/")
	staticUI := inspectui.Handler()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.EscapedPath()
		if base != "" && path == base && acceptsHTML(r) && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			http.Redirect(w, r, base+"/", http.StatusPermanentRedirect)
			return
		}
		if base != "" {
			if path == base { path = "/" } else if strings.HasPrefix(path, base+"/") { path = strings.TrimPrefix(path, base) } else { writeError(w, httpError(http.StatusNotFound,"not_found","route not found")); return }
		}
		if (path == "/" && acceptsHTML(r)) || path == "/index.html" || path == "/app.js" || path == "/style.css" {
			uiRequest := r.Clone(r.Context())
			uiURL := *r.URL
			uiURL.Path = path
			uiURL.RawPath = ""
			uiRequest.URL = &uiURL
			staticUI.ServeHTTP(w, uiRequest)
			return
		}
		name, params, ok := routeFor(r.Method, path)
		if !ok { writeError(w, httpError(http.StatusNotFound,"not_found","route not found")); return }
		switch name {
		case "discovery":
			result, err := backend.Discovery(r.Context(), board.Caller{})
			if err != nil { writeError(w, err); return }
			writeJSON(w,http.StatusOK,result); return
		case "openapi":
			if len(opts.OpenAPI)==0 { writeError(w,httpError(http.StatusNotFound,"not_found","OpenAPI document is not configured")); return }
			w.Header().Set("Content-Type","application/json; charset=utf-8");_,_=w.Write(opts.OpenAPI);return
		case "avatar":
			if opts.Avatar!=nil { contentType,body,ok:=opts.Avatar(params["name"]);if ok { w.Header().Set("Content-Type",contentType);w.Header().Set("Cache-Control","public, max-age=86400");_,_=w.Write(body);return } }
			writeError(w,httpError(http.StatusNotFound,"not_found","avatar not found"));return
		case "webhook":
			if opts.WebhookHandler!=nil { opts.WebhookHandler.ServeHTTP(w,r);return }
			writeError(w,httpError(http.StatusNotFound,"not_found","webhook handler is not configured"));return
		case "wake":
			if opts.WakeHandler!=nil { opts.WakeHandler.ServeHTTP(w,r);return }
			writeError(w,httpError(http.StatusNotFound,"not_found","wake handler is not configured"));return
		}
		caller, err := auth.caller(r)
		if err != nil { writeError(w,err); return }
		query := r.URL.Query()
		input, err := inputFor(r, name, params, query)
		if err != nil { writeError(w,err); return }
		if name == "events" && strings.Contains(r.Header.Get("Accept"),"text/event-stream") {
			handleSSE(w,r,backend,caller,input.(board.EventsQuery)); return
		}
		if name == "attachment" {
			result, err := backend.Attachment(r.Context(), caller, params["id"])
			if err != nil { writeError(w, err); return }
			contentType := "application/octet-stream"
			if result.Attachment.Type != "" { contentType = result.Attachment.Type }
			w.Header().Set("Content-Type", contentType)
			w.Header().Set("Content-Security-Policy", "sandbox")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			_, _ = w.Write(result.Data)
			return
		}

		output, status, err := invoke(r.Context(),backend,caller,name,params,input)
		if err != nil { writeError(w,err); return }
		writeJSON(w,status,output)
	})
}

func acceptsHTML(r *http.Request) bool {
	for _, value := range strings.Split(r.Header.Get("Accept"), ",") {
		mediaType, _, _ := strings.Cut(strings.TrimSpace(value), ";")
		if strings.EqualFold(mediaType, "text/html") {
			return true
		}
	}
	return false
}

func routeFor(method, path string) (string,map[string]string,bool) {
	parts := splitPath(path)
	if method==http.MethodGet && path=="/" { return "discovery",nil,true }
	if method==http.MethodGet && path=="/openapi.json" { return "openapi",nil,true }
	if method==http.MethodGet && len(parts)==2 && parts[0]=="avatars" { return "avatar",map[string]string{"name":parts[1]},true }
	if method==http.MethodPost && path=="/wake" { return "wake",nil,true }
	if method==http.MethodPost && len(parts)==2 && parts[0]=="webhooks" { return "webhook",map[string]string{"name":parts[1]},true }
	if method==http.MethodGet && path=="/me" { return "me",nil,true }
	if method==http.MethodGet && path=="/channels" { return "channels",nil,true }
	if method==http.MethodPost && path=="/channels" { return "createChannel",nil,true }
	if method==http.MethodGet && path=="/actors" { return "actors",nil,true }
	if method==http.MethodGet && path=="/messages" { return "channelMessages",nil,true }
	if method==http.MethodGet && len(parts)==2 && parts[0]=="messages" { return "message",map[string]string{"id":parts[1]},true }
	if method==http.MethodGet && path=="/threads" { return "threads",nil,true }
	if method==http.MethodPost && path=="/messages" { return "post",nil,true }
	if len(parts)==3 && parts[0]=="messages" && method==http.MethodPost {
		switch parts[2] { case "edit": return "edit",map[string]string{"id":parts[1]},true; case "delete": return "delete",map[string]string{"id":parts[1]},true; case "reactions": return "react",map[string]string{"id":parts[1]},true; case "labels": return "label",map[string]string{"id":parts[1]},true; case "typing": return "typing",map[string]string{"id":parts[1]},true; case "sync": return "sync",map[string]string{"id":parts[1]},true }
	}
	if method==http.MethodGet && len(parts)==3 && parts[0]=="messages" && parts[2]=="sync" { return "synced",map[string]string{"id":parts[1]},true }
	if method==http.MethodGet && path=="/links" { return "linked",nil,true }
	if method==http.MethodPost && path=="/schedules" { return "schedule",nil,true }
	if method==http.MethodGet && path=="/schedules" { return "schedules",nil,true }
	if method==http.MethodPost && len(parts)==3 && parts[0]=="schedules" && parts[2]=="cancel" { return "cancelSchedule",map[string]string{"id":parts[1]},true }
	if method==http.MethodGet && path=="/tasks" { return "tasks",nil,true }
	if method==http.MethodPost && path=="/tasks" { return "createTask",nil,true }
	if method==http.MethodPost && path=="/tasks/batch" { return "createTasks",nil,true }
	if method==http.MethodGet && len(parts)==3 && parts[0]=="tasks" && parts[1]=="batch" { return "createdTasks",map[string]string{"id":parts[2]},true }
	if method==http.MethodPost && path=="/tasks/claim" { return "claimReadyTask",nil,true }
	if len(parts)==3 && parts[0]=="tasks" && method==http.MethodPost {
		routes:=map[string]string{"claim":"claimTask","renew":"renewTask","release":"releaseTask","complete":"completeTask","fail":"failTask","block":"blockTask","unblock":"unblockTask","reopen":"reopenTask","assign":"assignTask","needs":"setTaskNeeds","cancel":"cancelTask"}
		if name,ok:=routes[parts[2]];ok{return name,map[string]string{"id":parts[1]},true}
	}
	if method==http.MethodGet && path=="/grants" { return "grants",nil,true }
	if method==http.MethodPost && path=="/grants" { return "createGrant",nil,true }
	if method==http.MethodPost && path=="/grants/batch" { return "createGrants",nil,true }
	if method==http.MethodGet && path=="/grants/explain" { return "explain",nil,true }
	if method==http.MethodPatch && len(parts)==2 && parts[0]=="grants" { return "updateGrant",map[string]string{"id":parts[1]},true }
	if method==http.MethodPost && len(parts)==3 && parts[0]=="grants" && parts[2]=="revoke" { return "revokeGrant",map[string]string{"id":parts[1]},true }
	if method==http.MethodGet && path=="/schemas" { return "schemas",nil,true }
	if method==http.MethodPost && path=="/schemas" { return "createSchema",nil,true }
	if method==http.MethodGet && len(parts)==2 && parts[0]=="schemas" { return "schema",map[string]string{"id":parts[1]},true }
	if method==http.MethodGet && len(parts)==2 && parts[0]=="posts" { return "posted",map[string]string{"id":parts[1]},true }
	if method==http.MethodGet && len(parts)==2 && parts[0]=="inbox" { return "inbox",map[string]string{"key":parts[1]},true }
	if method==http.MethodPost && len(parts)==2 && parts[0]=="inbox" { return "inboxPush",map[string]string{"key":parts[1]},true }
	if method==http.MethodGet && len(parts)==3 && parts[0]=="inbox" && parts[2]=="next" { return "inboxNext",map[string]string{"key":parts[1]},true }
	if method==http.MethodPost && len(parts)==4 && parts[0]=="inbox" && parts[3]=="ack" { return "inboxAck",map[string]string{"key":parts[1],"id":parts[2]},true }
	if method==http.MethodPost && path=="/sync/imports" { return "syncImport",nil,true }
	if method==http.MethodPost && path=="/sync/receipts" { return "syncReceipt",nil,true }
	if method==http.MethodGet && len(parts)==3 && parts[0]=="sync" && parts[1]=="threads" { return "syncThread",map[string]string{"thread":parts[2]},true }
	if method==http.MethodGet && path=="/sync/find" { return "syncFind",nil,true }
	if method==http.MethodGet && path=="/sync/copies" { return "syncCopies",nil,true }
	if method==http.MethodGet && len(parts)==3 && parts[0]=="sources" && parts[2]=="read" { return "readSource",map[string]string{"key":parts[1]},true }
	if method==http.MethodPost && len(parts)==3 && parts[0]=="sources" && parts[2]=="join" { return "joinSource",map[string]string{"key":parts[1]},true }
	if method==http.MethodGet && path=="/events" { return "events",nil,true }
	if method==http.MethodPost && path=="/attachments" { return "upload",nil,true }
	if method==http.MethodGet && len(parts)==2 && parts[0]=="attachments" { return "attachment",map[string]string{"id":parts[1]},true }
	if method==http.MethodPost && path=="/attachments/uploads" { return "uploadStart",nil,true }
	if method==http.MethodPost && len(parts)==3 && parts[0]=="attachments" && parts[1]=="uploads" { return "uploadFinish",map[string]string{"id":parts[2]},true }
	if method==http.MethodGet && path=="/watchers" { return "watchers",nil,true }
	if method==http.MethodPost && path=="/watchers" { return "register",nil,true }
	if method==http.MethodGet && path=="/watchers/matches" { return "matches",nil,true }
	if method==http.MethodPost && len(parts)==4 && parts[0]=="watchers" && parts[1]=="matches" && parts[3]=="ack" { return "ack",map[string]string{"id":parts[2]},true }
	return "",nil,false
}

func splitPath(path string) []string { trimmed:=strings.Trim(path,"/"); if trimmed=="" {return nil}; parts:=strings.Split(trimmed,"/"); for i,p:=range parts { decoded,err:=url.PathUnescape(p);if err==nil{parts[i]=decoded} };return parts }

func inputFor(r *http.Request,name string,params map[string]string,q url.Values)(any,error) {
	id,key:=params["id"],params["key"]
	switch name {
	case "me": return nil,nil
	case "channels","actors","channelMessages","threads","schedules","tasks","matches","syncFind","syncCopies":
		return queryInput(name,q)
	case "explain": return explainInput(q),nil
	case "inboxNext": return board.InboxNextQuery{Key:key,Limit:intQuery(q,"limit")},nil
	case "inbox": return board.InboxQuery{Key:key,Channel:q.Get("channel"),Limit:intQuery(q,"limit")},nil
	case "readSource": return board.ReadSourceRequest{Key:key,Target:q.Get("target"),After:q.Get("after"),Limit:intQuery(q,"limit")},nil
	case "message": return board.ThreadQuery{ID:id,After:q.Get("after"),Limit:intQuery(q,"limit")},nil
	case "posted","synced","schema","attachment","uploadFinish","cancelSchedule","unblockTask","reopenTask": return id,nil
	case "createChannel": var x board.CreateChannelRequest; err:=decodeBody(r,&x); return x,err
	case "post": var x board.PostRequest; err:=decodeBody(r,&x); return x,err
	case "edit": var x board.EditRequest; x.ID=id; err:=decodeBody(r,&x); return x,err
	case "delete": var x board.DeleteRequest; x.ID=id; err:=decodeBody(r,&x); return x,err
	case "react": var x board.ReactionRequest; x.ID=id; err:=decodeBody(r,&x); return x,err
	case "label": var x board.LabelRequest; x.ID=id; err:=decodeBody(r,&x); return x,err
	case "typing": var x board.TypingRequest; x.ID=id; err:=decodeBody(r,&x); return x,err
	case "sync": var x board.SyncReceiptRequest; x.Message=id; err:=decodeBody(r,&x); return x,err
	case "schedule": var wire struct { Channel string `json:"channel"`; Re *string `json:"re"`; Text string `json:"text"`; Labels map[string]string `json:"labels"`; NoSync bool `json:"noSync"`; Attachments []string `json:"attachments"`; In *string `json:"in"`; At *string `json:"at"`; Every *string `json:"every"`; Until *string `json:"until"`; For *string `json:"for"`; Times *int `json:"times"` }; err:=decodeBody(r,&wire);request:=board.ScheduleRequest{Channel:wire.Channel,Re:wire.Re,Text:wire.Text,Labels:wire.Labels,NoSync:wire.NoSync,Attachments:wire.Attachments,At:wire.At,Until:wire.Until,Times:wire.Times};if wire.In!=nil{seconds,e:=durationSeconds(*wire.In);if e!=nil{return nil,httpError(400,"invalid_request",e.Error())};request.In=&seconds};if wire.Every!=nil{seconds,e:=durationSeconds(*wire.Every);if e!=nil{return nil,httpError(400,"invalid_request",e.Error())};request.Every=&seconds};if wire.For!=nil{seconds,e:=durationSeconds(*wire.For);if e!=nil{return nil,httpError(400,"invalid_request",e.Error())};request.For=&seconds};return request,err
	case "cancelSchedule": return id,nil
	case "createTask": var x board.CreateTaskRequest; err:=decodeBody(r,&x); return x,err
	case "createTasks": var x board.CreateTasksRequest; err:=decodeBody(r,&x); return x,err
	case "createdTasks": return board.CreatedTasksQuery{ID:id,Request:q.Get("request")},nil
	case "claimReadyTask": var wire struct { Channel string `json:"channel"`; Label map[string]string `json:"label"`; From []string `json:"from"`; Lease *int64 `json:"lease"`; Wait *int64 `json:"wait"` }; err:=decodeBody(r,&wire); labels:=make([]board.Label,0,len(wire.Label));for key,value:=range wire.Label{labels=append(labels,board.Label{Key:key,Value:value})};x:=board.ClaimReadyTaskRequest{Channel:wire.Channel,Labels:labels,From:wire.From,Lease:wire.Lease,Wait:wire.Wait}; if x.Wait!=nil { wait:=*x.Wait; x.Wait=nil; return waitInput{value:x,wait:wait},err }; return x,err
	case "claimTask": var x board.ClaimTaskRequest; x.ID=id; err:=decodeBody(r,&x); return x,err
	case "renewTask": var x board.RenewTaskRequest; x.ID=id; err:=decodeBody(r,&x); return x,err
	case "releaseTask": var x board.TaskTokenRequest; x.ID=id; err:=decodeBody(r,&x); return x,err
	case "completeTask": var x board.CompleteTaskRequest; x.ID=id; err:=decodeBody(r,&x); return x,err
	case "failTask": var x board.FailTaskRequest; x.ID=id; err:=decodeBody(r,&x); return x,err
	case "blockTask": var x board.BlockTaskRequest; x.ID=id; err:=decodeBody(r,&x); return x,err
	case "assignTask": var x board.AssignTaskRequest; x.ID=id; err:=decodeBody(r,&x); return x,err
	case "setTaskNeeds": var x board.NeedsTaskRequest; x.ID=id; err:=decodeBody(r,&x); return x,err
	case "cancelTask": var x board.CancelTaskRequest; x.ID=id; err:=decodeBody(r,&x); return x,err
	case "createGrant": var x board.GrantRequest; err:=decodeBody(r,&x); return x,err
	case "createGrants": var x board.CreateGrantsRequest; err:=decodeBody(r,&x); return x,err
	case "updateGrant": var x board.UpdateGrantRequest; x.ID=id; err:=decodeBody(r,&x); return x,err
	case "revokeGrant": var x board.RevokeGrantRequest; x.ID=id; err:=decodeBody(r,&x); return x,err
	case "createSchema": var wire struct { Name string `json:"name"`; Version int `json:"version"`; Description *string `json:"description"`; Schema map[string]any `json:"schema"` }; err:=decodeBody(r,&wire); return board.SchemaRequest{Name:wire.Name,Version:wire.Version,Description:wire.Description,Definition:wire.Schema},err
	case "upload": data,err:=io.ReadAll(io.LimitReader(r.Body,4<<20+1));if err!=nil{return nil,err};if len(data)>4<<20{return nil,httpError(413,"file_too_large","attachment is larger than 4 MB")};name,_:=url.PathUnescape(r.Header.Get("X-Board-Filename"));kind:=r.Header.Get("Content-Type");return board.UploadRequest{Data:data,Name:strPtr(name),Type:strPtr(kind)},nil
	case "uploadStart": var x board.UploadStartRequest; err:=decodeBody(r,&x); return x,err
	case "register": var x board.RegisterRequest; err:=decodeBody(r,&x); return x,err
	case "ack": var x board.AckRequest; x.ID=id; err:=decodeBody(r,&x); return x,err
	case "events": return queryInput(name,q)
	case "syncImport": var x board.SyncImportRequest; err:=decodeBody(r,&x); return x,err
	case "syncReceipt": var x board.SyncReceiptRequest; err:=decodeBody(r,&x); return x,err
	case "syncThread": return id,nil
	case "inboxPush": var x board.InboxPushRequest; x.Key=key; err:=decodeBody(r,&x); return x,err
	case "inboxAck": var x board.InboxAckRequest; x.Key=key;x.ID=id;err:=decodeBody(r,&x);return x,err
	case "joinSource": var x board.JoinSourceRequest; x.Key=key;err:=decodeBody(r,&x);return x,err
	case "linked": return board.LinkedQuery{URL:q.Get("url")},nil
	default: return nil,httpError(400,"invalid_request","unsupported request")
	}
}

type waitInput struct { value board.ClaimReadyTaskRequest; wait int64 }

func queryInput(name string,q url.Values)(any,error) {
	f:=parseFilter(q)
	switch name {
	case "channels": return board.ChannelsQuery{Prefix:q.Get("prefix"),After:q.Get("after"),Limit:intQuery(q,"limit")},nil
	case "actors": return board.ActorsQuery{IDs:q["id"]},nil
	case "channelMessages": return board.ChannelMessagesQuery{Channel:q.Get("channel"),After:q.Get("after"),Limit:intQuery(q,"limit")},nil
	case "threads": return board.ThreadsQuery{Filter:f,Latest:boolQuery(q,"latest")},nil
	case "schedules": return board.SchedulesQuery{Re:q.Get("re"),Channel:q.Get("channel"),By:q.Get("by"),All:boolQuery(q,"all")},nil
	case "tasks": return board.TaskQuery{Filter:f,State:q.Get("state"),Owner:q.Get("owner"),For:q.Get("for"),Needs:q.Get("needs"),Latest:boolQuery(q,"latest")},nil
	case "matches": wait:=int64Query(q,"wait");return board.MatchesQuery{Limit:intQuery(q,"limit"),Wait:wait},nil
	case "explain": return board.ExplainRequest{Channel:q.Get("channel")},nil
	case "syncFind": return board.SyncFindQuery{Post:q.Get("post"),Thread:q.Get("thread"),Message:q.Get("message")},nil
	case "syncCopies": return board.SyncCopiesQuery{Messages:q["message"]},nil
	case "inboxNext": return board.InboxNextQuery{Key:q.Get("key"),Limit:intQuery(q,"limit")},nil
	case "inbox": return board.InboxQuery{Key:q.Get("key"),Channel:q.Get("channel"),Limit:intQuery(q,"limit")},nil
	case "readSource": return board.ReadSourceRequest{Key:q.Get("key"),Target:q.Get("target"),After:q.Get("after"),Limit:intQuery(q,"limit")},nil
	case "events": return board.EventsQuery{Filter:f,Wait:int64Query(q,"wait"),All:boolQuery(q,"all"),Last:intQuery(q,"last")},nil
	}
	return nil,httpError(400,"invalid_request","invalid query")
}

func parseFilter(q url.Values) board.Filter { labels:=[]board.Label{};for _,raw:=range q["label"]{k,v,has:=strings.Cut(raw,"=");if has{labels=append(labels,board.Label{Key:k,Value:v})}else{labels=append(labels,board.Label{Key:raw})}};return board.Filter{Channel:q.Get("channel"),Re:q.Get("re"),By:q.Get("by"),Mentions:q["mentions"],Labels:labels,From:q.Get("from"),Text:q.Get("text"),After:q.Get("after"),Before:q.Get("before"),Limit:intQuery(q,"limit")} }
func explainInput(q url.Values) board.ExplainRequest { result:=board.ExplainRequest{Channel:q.Get("channel")};var kind string;values:=map[string]any{};for _,key:=range []string{"user","project","github","oidc","app"}{if value:=q.Get(key);value!=""{kind=key;values[key]=value}};for _,key:=range []string{"environment","workflow","branch","event"}{if value:=q.Get(key);value!=""{values[key]=value}};if claims:=q["claim"];len(claims)>0{items:=map[string]string{};for _,claim:=range claims{k,v,ok:=strings.Cut(claim,"=");if ok{items[k]=v}};values["claims"]=items};if kind!=""{result.Principal=&board.PrincipalInput{Kind:kind,Values:values}};return result }
func durationSeconds(value string)(int64,error){if len(value)<2{return 0,fmt.Errorf("duration must use s, m, h, or d")};unit:=value[len(value)-1];multiplier:=float64(0);switch unit{case 's':multiplier=1;case 'm':multiplier=60;case 'h':multiplier=3600;case 'd':multiplier=86400;default:return 0,fmt.Errorf("duration must use s, m, h, or d")};number,err:=strconv.ParseFloat(value[:len(value)-1],64);if err!=nil||number<=0||math.IsInf(number,0)||math.IsNaN(number)||number>float64(math.MaxInt64)/multiplier{return 0,fmt.Errorf("invalid duration %q",value)};return int64(number*multiplier),nil}
func intQuery(q url.Values,key string)int{v,_:=strconv.Atoi(q.Get(key));return v}
func int64Query(q url.Values,key string)*int64{if q.Get(key)==""{return nil};v,err:=strconv.ParseInt(q.Get(key),10,64);if err!=nil{return nil};return &v}
func boolQuery(q url.Values,key string)bool{v:=q.Get(key);return v=="true"||v=="1"}
func strPtr(v string)*string{if v==""{return nil};return &v}
func decodeBody(r *http.Request,dst any)error{if r.Body==nil{return nil};decoder:=json.NewDecoder(io.LimitReader(r.Body,8<<20));decoder.DisallowUnknownFields();if err:=decoder.Decode(dst);err!=nil{if errors.Is(err,io.EOF){return nil};return httpError(400,"invalid_request",err.Error())};var extra any;if decoder.Decode(&extra)!=io.EOF{return httpError(400,"invalid_request","request body must contain one JSON value")};return nil}

func invoke(ctx context.Context,b board.Backend,c board.Caller,name string,p map[string]string,input any)(any,int,error) {
	ok:=http.StatusOK
	switch name {
	case "me": v,e:=b.Me(ctx,c);return v,ok,e
	case "channels": v,e:=b.Channels(ctx,c,input.(board.ChannelsQuery));return map[string]any{"channels":v.Channels,"cursor":v.Cursor,"next":v.Next},ok,e
	case "createChannel": v,e:=b.CreateChannel(ctx,c,input.(board.CreateChannelRequest));if v.Created{ok=http.StatusCreated};return map[string]any{"channel":v.Channel,"created":v.Created},ok,e
	case "actors": v,cur,e:=b.Actors(ctx,c,input.(board.ActorsQuery));return map[string]any{"actors":v,"cursor":cur},ok,e
	case "channelMessages": v,e:=b.ChannelMessages(ctx,c,input.(board.ChannelMessagesQuery));return map[string]any{"messages":v.Messages,"cursor":v.Cursor},ok,e
	case "message": v,e:=b.Message(ctx,c,input.(board.ThreadQuery));return v,ok,e
	case "threads": v,e:=b.Threads(ctx,c,input.(board.ThreadsQuery));return v,ok,e
	case "post": v,e:=b.Post(ctx,c,input.(board.PostRequest));ok=http.StatusCreated;return map[string]any{"message":v},ok,e
	case "posted": v,e:=b.Posted(ctx,c,p["id"]);return v,ok,e
	case "edit": v,e:=b.Edit(ctx,c,input.(board.EditRequest));return v,ok,e
	case "delete": v,e:=b.Delete(ctx,c,input.(board.DeleteRequest));return v,ok,e
	case "react": v,e:=b.React(ctx,c,input.(board.ReactionRequest));return v,ok,e
	case "label": v,e:=b.Label(ctx,c,input.(board.LabelRequest));return v,ok,e
	case "sync": request:=input.(board.SyncReceiptRequest); request.Kind="thread";request.Message=p["id"];v,e:=b.SyncReceipt(ctx,c,request);return v,ok,e
	case "synced": v,e:=b.Synced(ctx,c,p["id"]);return v,ok,e
	case "typing": v,e:=b.Typing(ctx,c,input.(board.TypingRequest));return v,ok,e
	case "schedule": v,e:=b.Schedule(ctx,c,input.(board.ScheduleRequest));ok=http.StatusCreated;return map[string]any{"schedule":v},ok,e
	case "schedules": v,e:=b.Schedules(ctx,c,input.(board.SchedulesQuery));return map[string]any{"schedules":v},ok,e
	case "cancelSchedule": v,e:=b.CancelSchedule(ctx,c,p["id"]);return v,ok,e
	case "tasks": v,e:=b.Tasks(ctx,c,input.(board.TaskQuery));return v,ok,e
	case "createTask": v,e:=b.CreateTask(ctx,c,input.(board.CreateTaskRequest));ok=http.StatusCreated;return v,ok,e
	case "createTasks": v,e:=b.CreateTasks(ctx,c,input.(board.CreateTasksRequest));ok=http.StatusCreated;return map[string]any{"tasks":v},ok,e
	case "createdTasks": v,e:=b.CreatedTasks(ctx,c,input.(board.CreatedTasksQuery));return map[string]any{"tasks":v},ok,e
	case "claimReadyTask": request, wait := board.ClaimReadyTaskRequest{}, time.Duration(0); if pending, ok := input.(waitInput); ok { request=pending.value; wait=time.Duration(pending.wait)*time.Second } else { request=input.(board.ClaimReadyTaskRequest) }; v,e:=claimReady(ctx,b,c,request,wait);return v,ok,e
	case "claimTask": v,e:=b.ClaimTask(ctx,c,input.(board.ClaimTaskRequest));return v,ok,e
	case "renewTask": v,e:=b.RenewTask(ctx,c,input.(board.RenewTaskRequest));return v,ok,e
	case "releaseTask": v,e:=b.ReleaseTask(ctx,c,input.(board.TaskTokenRequest));return v,ok,e
	case "completeTask": v,e:=b.CompleteTask(ctx,c,input.(board.CompleteTaskRequest));return v,ok,e
	case "failTask": v,e:=b.FailTask(ctx,c,input.(board.FailTaskRequest));return v,ok,e
	case "blockTask": v,e:=b.BlockTask(ctx,c,input.(board.BlockTaskRequest));return v,ok,e
	case "unblockTask": v,e:=b.UnblockTask(ctx,c,p["id"]);return v,ok,e
	case "reopenTask": v,e:=b.ReopenTask(ctx,c,p["id"]);return v,ok,e
	case "assignTask": v,e:=b.AssignTask(ctx,c,input.(board.AssignTaskRequest));return v,ok,e
	case "setTaskNeeds": v,e:=b.SetTaskNeeds(ctx,c,input.(board.NeedsTaskRequest));return v,ok,e
	case "cancelTask": v,e:=b.CancelTask(ctx,c,input.(board.CancelTaskRequest));return v,ok,e
	case "grants": v,e:=b.Grants(ctx,c);return map[string]any{"grants":v},ok,e
	case "createGrant": v,e:=b.CreateGrant(ctx,c,input.(board.GrantRequest));ok=http.StatusCreated;return map[string]any{"grant":v},ok,e
	case "createGrants": v,e:=b.CreateGrants(ctx,c,input.(board.CreateGrantsRequest));ok=http.StatusCreated;return map[string]any{"grants":v},ok,e
	case "updateGrant": v,e:=b.UpdateGrant(ctx,c,input.(board.UpdateGrantRequest));return map[string]any{"grant":v},ok,e
	case "explain": v,e:=b.Explain(ctx,c,input.(board.ExplainRequest));return v,ok,e
	case "revokeGrant": v,e:=b.RevokeGrant(ctx,c,input.(board.RevokeGrantRequest));return map[string]any{"revoked":v},ok,e
	case "schemas": v,e:=b.Schemas(ctx,c);return map[string]any{"schemas":v},ok,e
	case "schema": v,e:=b.Schema(ctx,c,p["id"]);return map[string]any{"schema":v},ok,e
	case "createSchema": v,e:=b.CreateSchema(ctx,c,input.(board.SchemaRequest));if v.Created{ok=http.StatusCreated};return v,ok,e
	case "upload": v,e:=b.Upload(ctx,c,input.(board.UploadRequest));ok=http.StatusCreated;return v,ok,e
	case "attachment": v,e:=b.Attachment(ctx,c,p["id"]);return v,ok,e
	case "uploadStart": v,e:=b.UploadStart(ctx,c,input.(board.UploadStartRequest));ok=http.StatusCreated;return v,ok,e
	case "uploadFinish": v,e:=b.UploadFinish(ctx,c,p["id"]);return map[string]any{"attachment":v},ok,e
	case "watchers": v,e:=b.Watchers(ctx,c);return v,ok,e
	case "register": v,e:=b.Register(ctx,c,input.(board.RegisterRequest));return v,ok,e
	case "matches": v,e:=matchesWait(ctx,b,c,input.(board.MatchesQuery));return v,ok,e
	case "ack": v,e:=b.Ack(ctx,c,input.(board.AckRequest));return v,ok,e
	case "events": v,e:=eventsWait(ctx,b,c,input.(board.EventsQuery));return v,ok,e
	case "readSource": v,e:=b.ReadSource(ctx,c,input.(board.ReadSourceRequest));return v,ok,e
	case "joinSource": v,e:=b.JoinSource(ctx,c,input.(board.JoinSourceRequest));return v,ok,e
	case "linked": v,e:=b.Linked(ctx,c,input.(board.LinkedQuery));return v,ok,e
	case "syncImport": v,e:=b.SyncImport(ctx,c,input.(board.SyncImportRequest));return v,ok,e
	case "syncReceipt": v,e:=b.SyncReceipt(ctx,c,input.(board.SyncReceiptRequest));return v,ok,e
	case "syncThread": v,e:=b.SyncThread(ctx,c,p["thread"]);return v,ok,e
	case "syncFind": v,e:=b.SyncFind(ctx,c,input.(board.SyncFindQuery));return v,ok,e
	case "syncCopies": v,e:=b.SyncCopies(ctx,c,input.(board.SyncCopiesQuery));return v,ok,e
	case "inboxPush": v,e:=b.InboxPush(ctx,c,input.(board.InboxPushRequest));return v,ok,e
	case "inboxNext": v,e:=b.InboxNext(ctx,c,input.(board.InboxNextQuery));return v,ok,e
	case "inboxAck": v,e:=b.InboxAck(ctx,c,input.(board.InboxAckRequest));return v,ok,e
	case "inbox": v,e:=b.Inbox(ctx,c,input.(board.InboxQuery));return v,ok,e
	}
	return nil,0,httpError(404,"not_found","route not implemented")
}

func eventsWait(ctx context.Context,b board.Backend,c board.Caller,q board.EventsQuery)(board.EventsResult,error){
	wait:=time.Duration(0);if q.Wait!=nil{wait=time.Duration(*q.Wait)*time.Second};q.Wait=nil;deadline:=time.Now().Add(wait)
	for { result,err:=b.Events(ctx,c,q);if err!=nil||len(result.Events)>0||wait==0{return result,err};if time.Now().After(deadline){return result,nil};select{case<-ctx.Done():return board.EventsResult{},ctx.Err();case<-time.After(min(100*time.Millisecond,time.Until(deadline))):} }
}
func matchesWait(ctx context.Context,b board.Backend,c board.Caller,q board.MatchesQuery)(board.MatchesResult,error){wait:=time.Duration(0);if q.Wait!=nil{wait=time.Duration(*q.Wait)*time.Second};q.Wait=nil;deadline:=time.Now().Add(wait);for{result,err:=b.Matches(ctx,c,q);if err!=nil||len(result.Matches)>0||wait==0{return result,err};if time.Now().After(deadline){return result,nil};select{case<-ctx.Done():return board.MatchesResult{},ctx.Err();case<-time.After(min(100*time.Millisecond,time.Until(deadline))):}}}
func claimReady(ctx context.Context,b board.Backend,c board.Caller,q board.ClaimReadyTaskRequest,wait time.Duration)(board.OptionalClaimResult,error){
	if q.Wait!=nil&&wait==0{wait=time.Duration(*q.Wait)*time.Second;q.Wait=nil};deadline:=time.Now().Add(wait)
	for { result,err:=b.ClaimReadyTask(ctx,c,q);if err!=nil||result.Task!=nil||wait==0{return result,err};if time.Now().After(deadline){return result,nil};select{case<-ctx.Done():return board.OptionalClaimResult{},ctx.Err();case<-time.After(min(100*time.Millisecond,time.Until(deadline))):} }
}
func handleSSE(w http.ResponseWriter,r *http.Request,b board.Backend,c board.Caller,q board.EventsQuery){
	flusher,ok:=w.(http.Flusher);if !ok{writeError(w,httpError(500,"stream_unsupported","server does not support streaming"));return}
	w.Header().Set("Content-Type","text/event-stream");w.Header().Set("Cache-Control","no-cache");w.Header().Set("Connection","keep-alive");w.WriteHeader(http.StatusOK);flusher.Flush()
	after:=r.Header.Get("Last-Event-ID");if after==""{after=q.After};q.After=after;wait:=int64(10);q.Wait=&wait;q.Last=100
	ping:=time.NewTicker(15*time.Second);defer ping.Stop()
	for { q.After=after; result,err:=b.Events(r.Context(),c,q);if err!=nil{return};for _,event:=range result.Events{data,err:=json.Marshal(event);if err!=nil{return};if _,err=fmt.Fprintf(w,"id: %s\nevent: board\ndata: %s\n\n",event.Cursor,data);err!=nil{return};after=event.Cursor;flusher.Flush()};if result.Cursor!=""&&result.Cursor!=after{after=result.Cursor;if len(result.Events)==0{if _,err:=fmt.Fprintf(w,"id: %s\n\n",after);err!=nil{return};flusher.Flush()}};select{case<-r.Context().Done():return;case<-ping.C:if _,err:=io.WriteString(w,": ping\n\n");err!=nil{return};flusher.Flush();case<-time.After(100*time.Millisecond):} }
}
func writeJSON(w http.ResponseWriter,status int,value any){w.Header().Set("Content-Type","application/json; charset=utf-8");data,err:=json.Marshal(wireValue(reflect.ValueOf(value)));if err!=nil{w.WriteHeader(http.StatusInternalServerError);return};w.WriteHeader(status);_,_=w.Write(append(data,'\n'))}

var jsonMarshalerType=reflect.TypeOf((*json.Marshaler)(nil)).Elem()
func wireValue(value reflect.Value)any{
	if !value.IsValid(){return nil}
	if value.Kind()==reflect.Interface||value.Kind()==reflect.Pointer{if value.IsNil(){return nil};if value.CanInterface()&&value.Type().Implements(jsonMarshalerType){return value.Interface()};return wireValue(value.Elem())}
	if value.CanInterface()&&value.Type().Implements(jsonMarshalerType){return value.Interface()}
	switch value.Kind(){
	case reflect.Struct:
		out:=map[string]any{}
		for i:=0;i<value.NumField();i++{field:=value.Type().Field(i);if field.PkgPath!=""{continue};parts:=strings.Split(field.Tag.Get("json"),",");if parts[0]=="-"{continue};name:=parts[0];if name==""{name=lowerCamel(field.Name)};omit:=false;for _,option:=range parts[1:]{if option=="omitempty"{omit=true}};item:=value.Field(i);if omit&&item.IsZero(){continue};if field.Anonymous&&parts[0]==""&&item.Kind()==reflect.Struct{for key,embedded:=range wireValue(item).(map[string]any){out[key]=embedded};continue};out[name]=wireValue(item)};return out
	case reflect.Map:
		if value.IsNil(){return nil};out:=make(map[string]any,value.Len());iter:=value.MapRange();for iter.Next(){out[fmt.Sprint(iter.Key().Interface())]=wireValue(iter.Value())};return out
	case reflect.Slice:
		if value.IsNil(){return nil};if value.Type().Elem().Kind()==reflect.Uint8{return value.Interface()};out:=make([]any,value.Len());for i:=range out{out[i]=wireValue(value.Index(i))};return out
	case reflect.Array:
		out:=make([]any,value.Len());for i:=range out{out[i]=wireValue(value.Index(i))};return out
	default:return value.Interface()
	}
}
func lowerCamel(name string)string{runes:=[]rune(name);upper:=0;for upper<len(runes)&&runes[upper]>='A'&&runes[upper]<='Z'{upper++};if upper==0{return name};lowercase:=false;for _,r:=range runes{if r>='a'&&r<='z'{lowercase=true;break}};count:=upper;if lowercase&&upper>1{count--};for i:=0;i<count;i++{runes[i]+='a'-'A'};return string(runes)}
func writeError(w http.ResponseWriter,err error){var apiErr *board.Error;if errors.As(err,&apiErr){detail:=map[string]any{"code":apiErr.Code,"message":apiErr.Message};if apiErr.Hint!=""{detail["hint"]=apiErr.Hint};writeJSON(w,apiErr.Status,map[string]any{"error":detail});return};if errors.Is(err,context.Canceled)||errors.Is(err,context.DeadlineExceeded){writeJSON(w,499,map[string]any{"error":map[string]any{"code":"canceled","message":"request canceled"}});return};writeJSON(w,500,map[string]any{"error":map[string]any{"code":"internal","message":"internal error"}})}
