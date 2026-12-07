// Package http implements board.Backend over the board HTTP protocol.
package http

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"

	"reflect"
	"strconv"
	"strings"
	"time"

	board "github.com/vercel/board/go-board"
)

// Options configures an HTTP board client.
type Options struct {
	HTTPClient *http.Client
	Token      string
	Profile    string
	As         string
	Headers    http.Header
}

// Client is a board.Backend backed by an HTTP board endpoint.
type Client struct {
	base    *url.URL
	http    *http.Client
	token   string
	profile string
	acting  string
	headers http.Header
}

var _ board.Backend = (*Client)(nil)

// New creates a client for a board URL. BOARD_PROFILE supplies Profile when it
// is not explicitly configured. A caller can pass its own HTTP client for
// custom transports, test servers, or credential refresh.
func New(rawURL string, options ...Options) (*Client, error) {
	base, err := url.Parse(strings.TrimRight(rawURL, "/"))
	if err != nil || base.Scheme == "" || base.Host == "" {
		return nil, fmt.Errorf("invalid board URL %q", rawURL)
	}
	var opts Options
	if len(options) != 0 { opts = options[0] }
	if opts.HTTPClient == nil { opts.HTTPClient = http.DefaultClient }
	if opts.Profile == "" { opts.Profile = os.Getenv("BOARD_PROFILE") }
	return &Client{base: base, http: opts.HTTPClient, token: opts.Token, profile: opts.Profile, acting: opts.As, headers: opts.Headers.Clone()}, nil
}

func (c *Client) endpoint(route string, query url.Values) string {
	u := *c.base
	rawPath := strings.TrimSuffix(c.base.EscapedPath(), "/") + "/" + strings.TrimPrefix(route, "/")
	decoded, err := url.PathUnescape(rawPath)
	if err == nil { u.Path, u.RawPath = decoded, rawPath } else { u.Path, u.RawPath = rawPath, "" }
	u.RawQuery = query.Encode()
	return u.String()
}

func (c *Client) request(ctx context.Context, caller board.Caller, method, route string, query url.Values, body any, out any) error {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(wireValue(reflect.ValueOf(body)))
		if err != nil { return err }
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.endpoint(route, query), reader)
	if err != nil { return err }
	if body != nil { req.Header.Set("Content-Type", "application/json") }
	if c.token != "" { req.Header.Set("Authorization", "Bearer "+c.token) }
	for k, values := range c.headers { for _, value := range values { req.Header.Add(k, value) } }
	profile := c.profile
	if caller.Profile != nil { profile = *caller.Profile }
	if c.acting != "" { req.Header.Set("X-Board-As", c.acting) } else if profile != "" { req.Header.Set("X-Board-Profile", profile) }
	resp, err := c.http.Do(req)
	if err != nil { return err }
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var envelope struct { Error struct { Code string `json:"code"`; Message string `json:"message"`; Hint string `json:"hint"` } `json:"error"` }
		_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&envelope)
		if envelope.Error.Code == "" { envelope.Error.Code = "http_error" }
		if envelope.Error.Message == "" { envelope.Error.Message = resp.Status }
		return &board.Error{Status: resp.StatusCode, Code: envelope.Error.Code, Message: envelope.Error.Message, Hint: envelope.Error.Hint}
	}
	if out == nil { _, err = io.Copy(io.Discard, resp.Body); return err }
	return json.NewDecoder(resp.Body).Decode(out)
}

func q() url.Values { return make(url.Values) }
func set(q url.Values, key, value string) { if value != "" { q.Set(key, value) } }
func setInt(q url.Values, key string, value int) { if value != 0 { q.Set(key, strconv.Itoa(value)) } }
func setBool(q url.Values, key string, value bool) { if value { q.Set(key, "true") } }
func addFilter(query url.Values, f board.Filter) {
	set(query,"channel",f.Channel); set(query,"re",f.Re); set(query,"by",f.By); set(query,"from",f.From); set(query,"text",f.Text)
	set(query,"after",f.After); set(query,"before",f.Before); setInt(query,"limit",f.Limit)
	for _, value := range f.Mentions { query.Add("mentions",value) }
	for _, label := range f.Labels { if label.Value == "" { query.Add("label",label.Key) } else { query.Add("label",label.Key+"="+label.Value) } }
}
func escaped(v string) string { return url.PathEscape(v) }
func decodeAs[T any](ctx context.Context,c *Client,caller board.Caller,method,route string,query url.Values,body any)(T,error){var value T;err:=c.request(ctx,caller,method,route,query,body,&value);return value,err}
func envelope[T any](ctx context.Context,c *Client,caller board.Caller,method,route string,query url.Values,body any,key string)(T,error){var wrapped map[string]json.RawMessage;if err:=c.request(ctx,caller,method,route,query,body,&wrapped);err!=nil{var zero T;return zero,err};var value T;err:=json.Unmarshal(wrapped[key],&value);return value,err}

func (c *Client) Discovery(ctx context.Context, caller board.Caller)(board.Discovery,error){return decodeAs[board.Discovery](ctx,c,caller,"GET","/",nil,nil)}
func (c *Client) Me(ctx context.Context, caller board.Caller)(board.Me,error){return decodeAs[board.Me](ctx,c,caller,"GET","/me",nil,nil)}
func (c *Client) Channels(ctx context.Context,caller board.Caller,x board.ChannelsQuery)(board.ChannelsResult,error){query:=q();set(query,"prefix",x.Prefix);set(query,"after",x.After);setInt(query,"limit",x.Limit);return decodeAs[board.ChannelsResult](ctx,c,caller,"GET","/channels",query,nil)}
func (c *Client) CreateChannel(ctx context.Context,caller board.Caller,x board.CreateChannelRequest)(board.CreateChannelResult,error){return decodeAs[board.CreateChannelResult](ctx,c,caller,"POST","/channels",nil,x)}
func (c *Client) Actors(ctx context.Context,caller board.Caller,x board.ActorsQuery)([]board.Actor,string,error){var out struct{Actors []board.Actor `json:"actors"`;Cursor string `json:"cursor"`};err:=c.request(ctx,caller,"GET","/actors",values("id",x.IDs),nil,&out);return out.Actors,out.Cursor,err}
func (c *Client) ChannelMessages(ctx context.Context,caller board.Caller,x board.ChannelMessagesQuery)(board.MessagesResult,error){query:=q();set(query,"channel",x.Channel);set(query,"after",x.After);setInt(query,"limit",x.Limit);return decodeAs[board.MessagesResult](ctx,c,caller,"GET","/messages",query,nil)}
func (c *Client) Threads(ctx context.Context,caller board.Caller,x board.ThreadsQuery)(board.ThreadsResult,error){query:=q();addFilter(query,x.Filter);setBool(query,"latest",x.Latest);return decodeAs[board.ThreadsResult](ctx,c,caller,"GET","/threads",query,nil)}
func (c *Client) Message(ctx context.Context,caller board.Caller,x board.ThreadQuery)(board.Thread,error){query:=q();set(query,"after",x.After);setInt(query,"limit",x.Limit);return decodeAs[board.Thread](ctx,c,caller,"GET","/messages/"+escaped(x.ID),query,nil)}
func (c *Client) Post(ctx context.Context,caller board.Caller,x board.PostRequest)(board.Message,error){return envelope[board.Message](ctx,c,caller,"POST","/messages",nil,x,"message")}
func (c *Client) Posted(ctx context.Context,caller board.Caller,id string)(board.PostedResult,error){return decodeAs[board.PostedResult](ctx,c,caller,"GET","/posts/"+escaped(id),nil,nil)}
func (c *Client) Edit(ctx context.Context,caller board.Caller,x board.EditRequest)(board.WriteResult,error){body:=map[string]any{"text":x.Text};if x.Revision!=nil{body["revision"]=x.Revision};return decodeAs[board.WriteResult](ctx,c,caller,"POST","/messages/"+escaped(x.ID)+"/edit",nil,body)}
func (c *Client) Delete(ctx context.Context,caller board.Caller,x board.DeleteRequest)(board.WriteResult,error){body:=map[string]any{};if x.Revision!=nil{body["revision"]=x.Revision};return decodeAs[board.WriteResult](ctx,c,caller,"POST","/messages/"+escaped(x.ID)+"/delete",nil,body)}
func (c *Client) React(ctx context.Context,caller board.Caller,x board.ReactionRequest)(board.WriteResult,error){body:=map[string]any{"emoji":x.Emoji};if x.Remove{body["remove"]=true};return decodeAs[board.WriteResult](ctx,c,caller,"POST","/messages/"+escaped(x.ID)+"/reactions",nil,body)}
func (c *Client) Label(ctx context.Context,caller board.Caller,x board.LabelRequest)(board.WriteResult,error){body:=map[string]any{};if x.Set!=nil{body["set"]=x.Set};if x.Unset!=nil{body["unset"]=x.Unset};if x.If!=nil{body["if"]=x.If};return decodeAs[board.WriteResult](ctx,c,caller,"POST","/messages/"+escaped(x.ID)+"/labels",nil,body)}
func (c *Client) Schedule(ctx context.Context,caller board.Caller,x board.ScheduleRequest)(board.Schedule,error){body:=map[string]any{};if x.Channel!=""{body["channel"]=x.Channel};if x.Re!=nil{body["re"]=x.Re};if x.Text!=""{body["text"]=x.Text};if x.Labels!=nil{body["labels"]=x.Labels};if x.NoSync{body["noSync"]=true};if x.Attachments!=nil{body["attachments"]=x.Attachments};if x.In!=nil{body["in"]=durationString(*x.In)};if x.At!=nil{body["at"]=x.At};if x.Every!=nil{body["every"]=durationString(*x.Every)};if x.Until!=nil{body["until"]=x.Until};if x.For!=nil{body["for"]=durationString(*x.For)};if x.Times!=nil{body["times"]=x.Times};return envelope[board.Schedule](ctx,c,caller,"POST","/schedules",nil,body,"schedule")}
func (c *Client) Schedules(ctx context.Context,caller board.Caller,x board.SchedulesQuery)([]board.Schedule,error){query:=q();set(query,"re",x.Re);set(query,"channel",x.Channel);set(query,"by",x.By);setBool(query,"all",x.All);return envelope[[]board.Schedule](ctx,c,caller,"GET","/schedules",query,nil,"schedules")}
func (c *Client) CancelSchedule(ctx context.Context,caller board.Caller,id string)(board.CancelScheduleResult,error){return decodeAs[board.CancelScheduleResult](ctx,c,caller,"POST","/schedules/"+escaped(id)+"/cancel",nil,map[string]any{})}
func (c *Client) Tasks(ctx context.Context,caller board.Caller,x board.TaskQuery)(board.TasksResult,error){query:=q();addFilter(query,x.Filter);set(query,"state",x.State);set(query,"owner",x.Owner);set(query,"for",x.For);set(query,"needs",x.Needs);setBool(query,"latest",x.Latest);return decodeAs[board.TasksResult](ctx,c,caller,"GET","/tasks",query,nil)}
func (c *Client) CreateTask(ctx context.Context,caller board.Caller,x board.CreateTaskRequest)(board.TaskResult,error){return decodeAs[board.TaskResult](ctx,c,caller,"POST","/tasks",nil,x)}
func (c *Client) CreateTasks(ctx context.Context,caller board.Caller,x board.CreateTasksRequest)([]board.Message,error){return envelope[[]board.Message](ctx,c,caller,"POST","/tasks/batch",nil,x,"tasks")}
func (c *Client) CreatedTasks(ctx context.Context,caller board.Caller,x board.CreatedTasksQuery)([]board.Message,error){query:=q();set(query,"request",x.Request);return envelope[[]board.Message](ctx,c,caller,"GET","/tasks/batch/"+escaped(x.ID),query,nil,"tasks")}
func (c *Client) ClaimReadyTask(ctx context.Context,caller board.Caller,x board.ClaimReadyTaskRequest)(board.OptionalClaimResult,error){body:=map[string]any{"channel":x.Channel};if len(x.Labels)>0{labels:=map[string]string{};for _,label:=range x.Labels{labels[label.Key]=label.Value};body["label"]=labels};if x.From!=nil{body["from"]=x.From};if x.Lease!=nil{body["lease"]=x.Lease};if x.Wait!=nil{body["wait"]=x.Wait};return decodeAs[board.OptionalClaimResult](ctx,c,caller,"POST","/tasks/claim",nil,body)}
func (c *Client) ClaimTask(ctx context.Context,caller board.Caller,x board.ClaimTaskRequest)(board.ClaimResult,error){return decodeAs[board.ClaimResult](ctx,c,caller,"POST","/tasks/"+escaped(x.ID)+"/claim",nil,map[string]any{"lease":x.Lease})}
func (c *Client) RenewTask(ctx context.Context,caller board.Caller,x board.RenewTaskRequest)(board.RenewTaskResult,error){body:=map[string]any{"epoch":x.Epoch,"token":x.Token};if x.Lease!=nil{body["lease"]=x.Lease};return decodeAs[board.RenewTaskResult](ctx,c,caller,"POST","/tasks/"+escaped(x.ID)+"/renew",nil,body)}
func (c *Client) ReleaseTask(ctx context.Context,caller board.Caller,x board.TaskTokenRequest)(board.TaskResult,error){return decodeAs[board.TaskResult](ctx,c,caller,"POST","/tasks/"+escaped(x.ID)+"/release",nil,map[string]any{"epoch":x.Epoch,"token":x.Token})}
func (c *Client) CompleteTask(ctx context.Context,caller board.Caller,x board.CompleteTaskRequest)(board.TaskResult,error){body:=map[string]any{"epoch":x.Epoch,"token":x.Token};if x.Result!=nil{body["result"]=x.Result};return decodeAs[board.TaskResult](ctx,c,caller,"POST","/tasks/"+escaped(x.ID)+"/complete",nil,body)}
func (c *Client) FailTask(ctx context.Context,caller board.Caller,x board.FailTaskRequest)(board.TaskResult,error){return decodeAs[board.TaskResult](ctx,c,caller,"POST","/tasks/"+escaped(x.ID)+"/fail",nil,map[string]any{"epoch":x.Epoch,"token":x.Token,"reason":x.Reason})}
func (c *Client) BlockTask(ctx context.Context,caller board.Caller,x board.BlockTaskRequest)(board.TaskResult,error){body:=map[string]any{"reason":x.Reason};if x.Kind!=nil{body["kind"]=x.Kind};if x.Epoch!=nil{body["epoch"]=x.Epoch};if x.Token!=nil{body["token"]=x.Token};return decodeAs[board.TaskResult](ctx,c,caller,"POST","/tasks/"+escaped(x.ID)+"/block",nil,body)}
func (c *Client) UnblockTask(ctx context.Context,caller board.Caller,id string)(board.TaskResult,error){return decodeAs[board.TaskResult](ctx,c,caller,"POST","/tasks/"+escaped(id)+"/unblock",nil,map[string]any{})}
func (c *Client) ReopenTask(ctx context.Context,caller board.Caller,id string)(board.TaskResult,error){return decodeAs[board.TaskResult](ctx,c,caller,"POST","/tasks/"+escaped(id)+"/reopen",nil,map[string]any{})}
func (c *Client) AssignTask(ctx context.Context,caller board.Caller,x board.AssignTaskRequest)(board.TaskResult,error){return decodeAs[board.TaskResult](ctx,c,caller,"POST","/tasks/"+escaped(x.ID)+"/assign",nil,map[string]any{"for":x.For})}
func (c *Client) SetTaskNeeds(ctx context.Context,caller board.Caller,x board.NeedsTaskRequest)(board.TaskResult,error){return decodeAs[board.TaskResult](ctx,c,caller,"POST","/tasks/"+escaped(x.ID)+"/needs",nil,map[string]any{"needs":x.Needs})}
func (c *Client) CancelTask(ctx context.Context,caller board.Caller,x board.CancelTaskRequest)(board.TaskResult,error){body:=map[string]any{};if x.Reason!=""{body["reason"]=x.Reason};return decodeAs[board.TaskResult](ctx,c,caller,"POST","/tasks/"+escaped(x.ID)+"/cancel",nil,body)}
func (c *Client) Grants(ctx context.Context,caller board.Caller)([]board.Grant,error){return envelope[[]board.Grant](ctx,c,caller,"GET","/grants",nil,nil,"grants")}
func (c *Client) CreateGrant(ctx context.Context,caller board.Caller,x board.GrantRequest)(board.Grant,error){return envelope[board.Grant](ctx,c,caller,"POST","/grants",nil,x,"grant")}
func (c *Client) CreateGrants(ctx context.Context,caller board.Caller,x board.CreateGrantsRequest)([]board.Grant,error){return envelope[[]board.Grant](ctx,c,caller,"POST","/grants/batch",nil,x,"grants")}
func (c *Client) UpdateGrant(ctx context.Context,caller board.Caller,x board.UpdateGrantRequest)(board.Grant,error){body:=map[string]any{};if x.Add!=nil{body["add"]=x.Add};if x.Remove!=nil{body["remove"]=x.Remove};if x.Can!=nil{body["can"]=x.Can};if x.LockMeOut{body["lockMeOut"]=true};return envelope[board.Grant](ctx,c,caller,"PATCH","/grants/"+escaped(x.ID),nil,body,"grant")}
func (c *Client) Explain(ctx context.Context,caller board.Caller,x board.ExplainRequest)(board.ExplainResult,error){query:=q();set(query,"channel",x.Channel);if x.Principal!=nil{values:=x.Principal.Values;switch x.Principal.Kind{case "user":set(query,"user",stringValue(values["user"]));case "project":set(query,"project",stringValue(values["project"]));set(query,"environment",stringValue(values["environment"]));case "github":set(query,"github",stringValue(values["repository"]));set(query,"workflow",stringValue(values["workflow"]));set(query,"branch",stringValue(values["branch"]));set(query,"event",stringValue(values["event"]));case "oidc":set(query,"oidc",stringValue(values["issuer"]));if claims,ok:=values["claims"].(map[string]any);ok{for key,value:=range claims{query.Add("claim",key+"="+stringValue(value))}};case "app":set(query,"app",stringValue(values["app"]))}};return decodeAs[board.ExplainResult](ctx,c,caller,"GET","/grants/explain",query,nil)}
func (c *Client) RevokeGrant(ctx context.Context,caller board.Caller,x board.RevokeGrantRequest)(bool,error){var out struct{Revoked bool `json:"revoked"`};err:=c.request(ctx,caller,"POST","/grants/"+escaped(x.ID)+"/revoke",nil,map[string]any{"lockMeOut":x.LockMeOut},&out);return out.Revoked,err}
func (c *Client) Schemas(ctx context.Context,caller board.Caller)([]board.Schema,error){return envelope[[]board.Schema](ctx,c,caller,"GET","/schemas",nil,nil,"schemas")}
func (c *Client) Schema(ctx context.Context,caller board.Caller,id string)(board.Schema,error){return envelope[board.Schema](ctx,c,caller,"GET","/schemas/"+escaped(id),nil,nil,"schema")}
func (c *Client) CreateSchema(ctx context.Context,caller board.Caller,x board.SchemaRequest)(board.SchemaResult,error){body:=map[string]any{"name":x.Name,"version":x.Version,"schema":x.Definition};if x.Description!=nil{body["description"]=x.Description};return decodeAs[board.SchemaResult](ctx,c,caller,"POST","/schemas",nil,body)}
func (c *Client) Upload(ctx context.Context,caller board.Caller,x board.UploadRequest)(board.UploadResult,error){req,err:=http.NewRequestWithContext(ctx,"POST",c.endpoint("/attachments",nil),bytes.NewReader(x.Data));if err!=nil{return board.UploadResult{},err};req.Header.Set("Content-Type",value(x.Type,"application/octet-stream"));if x.Name!=nil{req.Header.Set("X-Board-Filename",url.PathEscape(*x.Name))};c.authHeaders(req,caller);resp,err:=c.http.Do(req);if err!=nil{return board.UploadResult{},err};defer resp.Body.Close();var out struct{Attachment board.Attachment `json:"attachment"`};err=decodeResponse(resp,&out);return board.UploadResult{Attachment:out.Attachment},err}
func (c *Client) Attachment(ctx context.Context,caller board.Caller,id string)(board.AttachmentResult,error){req,err:=http.NewRequestWithContext(ctx,"GET",c.endpoint("/attachments/"+escaped(id),nil),nil);if err!=nil{return board.AttachmentResult{},err};c.authHeaders(req,caller);resp,err:=c.http.Do(req);if err!=nil{return board.AttachmentResult{},err};defer resp.Body.Close();var out board.AttachmentResult;if resp.StatusCode<200||resp.StatusCode>=300{return out,readError(resp)};out.Data,err=io.ReadAll(resp.Body);out.Attachment=board.Attachment{ID:id,Type:resp.Header.Get("Content-Type"),Size:int64(len(out.Data))};return out,err}
func (c *Client) UploadStart(ctx context.Context,caller board.Caller,x board.UploadStartRequest)(board.UploadTicket,error){return decodeAs[board.UploadTicket](ctx,c,caller,"POST","/attachments/uploads",nil,x)}
func (c *Client) UploadFinish(ctx context.Context,caller board.Caller,id string)(board.Attachment,error){return envelope[board.Attachment](ctx,c,caller,"POST","/attachments/uploads/"+escaped(id),nil,map[string]any{},"attachment")}
func (c *Client) Watchers(ctx context.Context,caller board.Caller)(board.WatchersResult,error){return decodeAs[board.WatchersResult](ctx,c,caller,"GET","/watchers",nil,nil)}
func (c *Client) Register(ctx context.Context,caller board.Caller,x board.RegisterRequest)(board.Registration,error){return decodeAs[board.Registration](ctx,c,caller,"POST","/watchers",nil,x)}
func (c *Client) Matches(ctx context.Context,caller board.Caller,x board.MatchesQuery)(board.MatchesResult,error){query:=q();setInt(query,"limit",x.Limit);if x.Wait!=nil{query.Set("wait",strconv.FormatInt(*x.Wait,10))};return decodeAs[board.MatchesResult](ctx,c,caller,"GET","/watchers/matches",query,nil)}
func (c *Client) Ack(ctx context.Context,caller board.Caller,x board.AckRequest)(board.AckResult,error){body:=map[string]any{};if x.Lease!=nil{body["lease"]=x.Lease};if x.Error!=nil{body["error"]=x.Error};if x.Skip{body["skip"]=true};return decodeAs[board.AckResult](ctx,c,caller,"POST","/watchers/matches/"+escaped(x.ID)+"/ack",nil,body)}
func (c *Client) Events(ctx context.Context,caller board.Caller,x board.EventsQuery)(board.EventsResult,error){query:=q();addFilter(query,x.Filter);if x.Wait!=nil{query.Set("wait",strconv.FormatInt(*x.Wait,10))};setBool(query,"all",x.All);setInt(query,"last",x.Last);return decodeAs[board.EventsResult](ctx,c,caller,"GET","/events",query,nil)}
func (c *Client) Typing(ctx context.Context,caller board.Caller,x board.TypingRequest)(board.TypingResult,error){body:=map[string]any{};if x.Status!=""{body["status"]=x.Status};return decodeAs[board.TypingResult](ctx,c,caller,"POST","/messages/"+escaped(x.ID)+"/typing",nil,body)}
func (c *Client) ReadSource(ctx context.Context,caller board.Caller,x board.ReadSourceRequest)(board.SourceRead,error){query:=q();set(query,"target",x.Target);set(query,"after",x.After);setInt(query,"limit",x.Limit);return decodeAs[board.SourceRead](ctx,c,caller,"GET","/sources/"+escaped(x.Key)+"/read",query,nil)}
func (c *Client) JoinSource(ctx context.Context,caller board.Caller,x board.JoinSourceRequest)(board.SourceJoin,error){return decodeAs[board.SourceJoin](ctx,c,caller,"POST","/sources/"+escaped(x.Key)+"/join",nil,map[string]string{"target":x.Target})}
func (c *Client) Sync(ctx context.Context,caller board.Caller,id,target string)(board.SyncReceiptResult,error){return decodeAs[board.SyncReceiptResult](ctx,c,caller,"POST","/messages/"+escaped(id)+"/sync",nil,map[string]string{"target":target})}
func (c *Client) Synced(ctx context.Context,caller board.Caller,id string)(board.SyncedResult,error){return decodeAs[board.SyncedResult](ctx,c,caller,"GET","/messages/"+escaped(id)+"/sync",nil,nil)}
func (c *Client) Linked(ctx context.Context,caller board.Caller,x board.LinkedQuery)(board.Thread,error){query:=q();set(query,"url",x.URL);return decodeAs[board.Thread](ctx,c,caller,"GET","/links",query,nil)}
func (c *Client) SyncImport(ctx context.Context,caller board.Caller,x board.SyncImportRequest)(board.SyncImportResult,error){return decodeAs[board.SyncImportResult](ctx,c,caller,"POST","/sync/imports",nil,x)}
func (c *Client) SyncReceipt(ctx context.Context,caller board.Caller,x board.SyncReceiptRequest)(board.SyncReceiptResult,error){return decodeAs[board.SyncReceiptResult](ctx,c,caller,"POST","/sync/receipts",nil,x)}
func (c *Client) SyncThread(ctx context.Context,caller board.Caller,id string)(board.SyncThread,error){return decodeAs[board.SyncThread](ctx,c,caller,"GET","/sync/threads/"+escaped(id),nil,nil)}
func (c *Client) SyncFind(ctx context.Context,caller board.Caller,x board.SyncFindQuery)(board.SyncFindResult,error){query:=q();set(query,"post",x.Post);set(query,"thread",x.Thread);set(query,"message",x.Message);return decodeAs[board.SyncFindResult](ctx,c,caller,"GET","/sync/find",query,nil)}
func (c *Client) SyncCopies(ctx context.Context,caller board.Caller,x board.SyncCopiesQuery)(board.SyncCopies,error){query:=values("message",x.Messages);return decodeAs[board.SyncCopies](ctx,c,caller,"GET","/sync/copies",query,nil)}
func (c *Client) InboxPush(ctx context.Context,caller board.Caller,x board.InboxPushRequest)(board.AckResult,error){return decodeAs[board.AckResult](ctx,c,caller,"POST","/inbox/"+escaped(x.Key),nil,map[string]any{"events":x.Events})}
func (c *Client) InboxNext(ctx context.Context,caller board.Caller,x board.InboxNextQuery)(board.InboxResult,error){query:=q();setInt(query,"limit",x.Limit);return decodeAs[board.InboxResult](ctx,c,caller,"GET","/inbox/"+escaped(x.Key)+"/next",query,nil)}
func (c *Client) InboxAck(ctx context.Context,caller board.Caller,x board.InboxAckRequest)(board.AckResult,error){body:=map[string]any{"lease":x.Lease};if x.Error!=nil{body["error"]=*x.Error};return decodeAs[board.AckResult](ctx,c,caller,"POST","/inbox/"+escaped(x.Key)+"/"+escaped(x.ID)+"/ack",nil,body)}
func (c *Client) Inbox(ctx context.Context,caller board.Caller,x board.InboxQuery)(board.InboxEventsResult,error){query:=q();set(query,"channel",x.Channel);setInt(query,"limit",x.Limit);return decodeAs[board.InboxEventsResult](ctx,c,caller,"GET","/inbox/"+escaped(x.Key),query,nil)}

// Tail follows the event SSE endpoint and resumes with Last-Event-ID after a
// reconnect. It returns when the context is canceled or the server closes.
func (c *Client) Tail(ctx context.Context, caller board.Caller, filter board.Filter, last string, receive func(board.Event) error) error {
	for {
		query := q()
		addFilter(query, filter)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.endpoint("/events", query), nil)
		if err != nil { return err }
		req.Header.Set("Accept", "text/event-stream")
		if last != "" { req.Header.Set("Last-Event-ID", last) }
		c.authHeaders(req, caller)
		resp, err := c.http.Do(req)
		if err != nil { if ctx.Err() != nil { return nil }; return err }
		if resp.StatusCode < 200 || resp.StatusCode >= 300 { err = readError(resp); resp.Body.Close(); return err }
		scanner := bufio.NewScanner(resp.Body)
		scanner.Buffer(make([]byte, 4096), 1<<20)
		var event board.Event
		var data strings.Builder
		flush := func() error {
			if data.Len() == 0 { return nil }
			if err := json.Unmarshal([]byte(data.String()), &event); err != nil { return err }
			if event.Cursor != "" { last = event.Cursor }
			err := receive(event)
			event = board.Event{}
			data.Reset()
			return err
		}
		for scanner.Scan() {
			line := scanner.Text()
			if line == "" { if err := flush(); err != nil { resp.Body.Close(); return err }; continue }
			if strings.HasPrefix(line, ":") { continue }
			field, value, ok := strings.Cut(line, ":")
			if !ok { continue }
			value = strings.TrimPrefix(value, " ")
			switch field {
			case "id": event.Cursor = value; last = value
			case "event": event.Type = value
			case "data": if data.Len() > 0 { data.WriteByte('\n') }; data.WriteString(value)
			}
		}
		if err := flush(); err != nil { resp.Body.Close(); return err }
		scanErr := scanner.Err()
		resp.Body.Close()
		if ctx.Err() != nil { return nil }
		if scanErr != nil && !errors.Is(scanErr, context.Canceled) { return scanErr }
		select { case <-ctx.Done(): return nil; case <-time.After(200 * time.Millisecond): }
	}
}

func (c *Client) authHeaders(req *http.Request,caller board.Caller){if c.token!=""{req.Header.Set("Authorization","Bearer "+c.token)};for k,values:=range c.headers{for _,v:=range values{req.Header.Add(k,v)}};profile:=c.profile;if caller.Profile!=nil{profile=*caller.Profile};if c.acting!=""{req.Header.Set("X-Board-As",c.acting)}else if profile!=""{req.Header.Set("X-Board-Profile",profile)}}
func values(key string,items []string)url.Values{result:=q();for _,item:=range items{result.Add(key,item)};return result}
func value(v *string,fallback string)string{if v==nil||*v==""{return fallback};return *v}
func stringValue(v any)string{if v==nil{return ""};return fmt.Sprint(v)}
func durationString(seconds int64)string{return strconv.FormatInt(seconds,10)+"s"}
func decodeResponse(resp *http.Response,out any)error{if resp.StatusCode<200||resp.StatusCode>=300{return readError(resp)};return json.NewDecoder(resp.Body).Decode(out)}
var jsonMarshalerType = reflect.TypeOf((*json.Marshaler)(nil)).Elem()

func wireValue(value reflect.Value) any {
	if !value.IsValid() { return nil }
	if value.Kind() == reflect.Interface || value.Kind() == reflect.Pointer {
		if value.IsNil() { return nil }
		if value.CanInterface() && value.Type().Implements(jsonMarshalerType) { return value.Interface() }
		return wireValue(value.Elem())
	}
	if value.CanInterface() && value.Type().Implements(jsonMarshalerType) { return value.Interface() }
	switch value.Kind() {
	case reflect.Struct:
		out := map[string]any{}
		for i := 0; i < value.NumField(); i++ {
			field := value.Type().Field(i)
			if field.PkgPath != "" { continue }
			tag := field.Tag.Get("json")
			parts := strings.Split(tag, ",")
			if parts[0] == "-" { continue }
			name := parts[0]
			if name == "" { name = lowerCamel(field.Name) }
			item := value.Field(i)
			if (item.Kind() == reflect.Pointer || item.Kind() == reflect.Interface || item.Kind() == reflect.Slice || item.Kind() == reflect.Map) && item.IsNil() { continue }
			if item.IsZero() { continue }
			if field.Anonymous && parts[0] == "" && item.Kind() == reflect.Struct {
				for key, embedded := range wireValue(item).(map[string]any) { out[key] = embedded }
				continue
			}
			out[name] = wireValue(item)
		}
		return out
	case reflect.Map:
		if value.IsNil() { return nil }
		out := make(map[string]any, value.Len())
		iter := value.MapRange()
		for iter.Next() { out[fmt.Sprint(iter.Key().Interface())] = wireValue(iter.Value()) }
		return out
	case reflect.Slice:
		if value.IsNil() { return nil }
		if value.Type().Elem().Kind() == reflect.Uint8 { return value.Interface() }
		out := make([]any, value.Len())
		for i := range out { out[i] = wireValue(value.Index(i)) }
		return out
	case reflect.Array:
		out := make([]any, value.Len())
		for i := range out { out[i] = wireValue(value.Index(i)) }
		return out
	default:
		return value.Interface()
	}
}

func lowerCamel(name string) string {
	runes := []rune(name)
	upper := 0
	for upper < len(runes) && runes[upper] >= 'A' && runes[upper] <= 'Z' { upper++ }
	if upper == 0 { return name }
	lowercase := false
	for _, r := range runes { if r >= 'a' && r <= 'z' { lowercase = true; break } }
	count := upper
	if lowercase && upper > 1 { count-- }
	for i := 0; i < count; i++ { runes[i] += 'a' - 'A' }
	return string(runes)
}

func readError(resp *http.Response)error{var envelope struct{Error struct{Code,Message,Hint string} `json:"error"`};_ = json.NewDecoder(io.LimitReader(resp.Body,1<<20)).Decode(&envelope);if envelope.Error.Code==""{envelope.Error.Code="http_error"};if envelope.Error.Message==""{envelope.Error.Message=resp.Status};return &board.Error{Status:resp.StatusCode,Code:envelope.Error.Code,Message:envelope.Error.Message,Hint:envelope.Error.Hint}}
