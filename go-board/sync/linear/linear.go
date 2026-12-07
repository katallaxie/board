// Package linear maps Linear issue webhooks into board sync imports.
package linear

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	board "github.com/vercel/board/go-board"
	"github.com/vercel/board/go-board/sync/webhook"
)

type Adapter struct {
	Key string
	Channel string
	BotUserID string
}

type actor struct {
	ID string `json:"id"`
	Type string `json:"type"`
	Name string `json:"name"`
	DisplayName string `json:"displayName"`
	Email string `json:"email"`
	Avatar string `json:"avatarUrl"`
	URL string `json:"url"`
}
type issue struct {
	ID string `json:"id"`
	Identifier string `json:"identifier"`
	Title string `json:"title"`
	Description *string `json:"description"`
	URL string `json:"url"`
	Team struct { Key string `json:"key"` } `json:"team"`
	State struct { Name string `json:"name"`; Type string `json:"type"` } `json:"state"`
	Priority int `json:"priority"`
	PriorityLabel string `json:"priorityLabel"`
	Project *struct { Name string `json:"name"` } `json:"project"`
	ProjectID string `json:"projectId"`
	Labels []struct { Name string `json:"name"` } `json:"labels"`
	Assignee *actor `json:"assignee"`
	AssigneeID string `json:"assigneeId"`
	CreatorID string `json:"creatorId"`
	ArchivedAt string `json:"archivedAt"`
}
type payload struct {
	Type string `json:"type"`
	Action string `json:"action"`
	WebhookID string `json:"webhookId"`
	WebhookTimestamp string `json:"webhookTimestamp"`
	URL string `json:"url"`
	Actor actor `json:"actor"`
	Data issue `json:"data"`
	UpdatedFrom map[string]json.RawMessage `json:"updatedFrom"`
}

// Map converts Linear Issue create/update webhooks. A BotUserID suppresses
// echoes from issues created by the board's own Linear bot.
func (a Adapter) Map(headers http.Header, body []byte) ([]webhook.Delivery,error) {
	if a.Key==""||a.Channel==""{return nil,fmt.Errorf("linear: key and board channel are required")}
	var event payload
	if json.Unmarshal(body,&event)!=nil||event.Type!="Issue"||event.Data.Identifier==""{return nil,nil}
	created:=event.Action=="create"
	if !created&&event.Action!="update"{return nil,nil}
	data:=event.Data
	team:=data.Team.Key
	if team==""{team=teamOf(data.Identifier)}
	if team==""{return nil,nil}
	thread:=fmt.Sprintf("%s:%s:%s",a.Key,strings.ToUpper(team),data.ID)
	externalChannel:=fmt.Sprintf("%s:%s",a.Key,strings.ToUpper(team))
	delivery:=headers.Get("Linear-Delivery")
	if delivery==""{delivery=event.WebhookID+":"+event.WebhookTimestamp}
	id:="lifecycle:"+delivery
	labels,unset,owns:=properties(data)
	labels["issue"]=data.Identifier
	state:=data.State.Type
	if state==""{state=strings.ToLower(data.State.Name)}
	if state!=""{labels["state"]=state}
	user:=event.Actor
	own:=a.BotUserID!=""&&user.ID==a.BotUserID
	isBot:=own||(user.Type!=""&&user.Type!="user")
	handle:=linearHandle(user)
	author:=webhook.Author("linear",user.ID,handle,firstNonempty(user.Name,user.DisplayName),user.Avatar,isBot)
	if created&&!own {
		text:=data.Identifier+": "+data.Title
		if data.Description!=nil&&strings.TrimSpace(*data.Description)!=""{text+="\n\n"+strings.TrimSpace(*data.Description)}
		if data.URL!=""{text+="\n\n"+data.URL}else if event.URL!=""{text+="\n\n"+event.URL}
		request:=board.SyncImportRequest{Operation:"post",Author:author,From:webhook.Ptr(a.Key),Origin:&board.ImportOrigin{Thread:thread,Message:"lifecycle:"+delivery},Source:&board.ImportSource{Key:a.Key,Channel:externalChannel,Thread:thread},Channel:a.Channel,Text:text,Labels:labels,ID:webhook.RequestID(id,0)}
		return []webhook.Delivery{{ID:id,Request:request}},nil
	}
	request:=board.SyncImportRequest{Operation:"labels",Author:author,From:webhook.Ptr(a.Key),Origin:&board.ImportOrigin{Thread:thread},Set:labels,Unset:unset}
	if len(event.UpdatedFrom)>0&&data.Title!="" {
		if _,changed:=event.UpdatedFrom["title"];changed {
			edit:=board.SyncImportRequest{Operation:"edit",Author:author,From:webhook.Ptr(a.Key),Origin:&board.ImportOrigin{Thread:thread},Text:data.Identifier+": "+data.Title}
			return []webhook.Delivery{{ID:id+":labels",Request:request,Owns:owns},{ID:id+":edit",Request:edit}},nil
		}
	}
	return []webhook.Delivery{{ID:id,Request:request,Owns:owns}},nil
}

// Map is a package-level convenience for deployments without bot identity
// configuration.
func Map(key, channel string, headers http.Header, body []byte) ([]webhook.Delivery,error) {
	return (Adapter{Key:key,Channel:channel}).Map(headers,body)
}

func teamOf(identifier string)string{if at:=strings.IndexByte(identifier,'-');at>0{return identifier[:at]};return ""}
func linearHandle(user actor)string{if at:=strings.Index(user.URL,"/profiles/");at>=0{tail:=user.URL[at+len("/profiles/"):];if end:=strings.IndexAny(tail,"/?#");end>=0{tail=tail[:end]};if tail!=""{return tail}};return firstNonempty(user.DisplayName,user.Name)}
func firstNonempty(values ...string)string{for _,value:=range values{if value!=""{return value}};return "unknown"}

func properties(data issue)(map[string]string,[]string,[]string){
	labels:=map[string]string{};unset:=[]string{};owns:=[]string{}
	if data.Priority==0||data.PriorityLabel=="No priority"{unset=append(unset,"priority")}else if data.PriorityLabel!="" {if slug:=webhook.Slug(data.PriorityLabel);slug!=""{labels["priority"]=truncate(slug,256)}}
	if data.Project!=nil&&data.Project.Name!="" {if slug:=webhook.Slug(data.Project.Name);slug!=""{labels["project"]=truncate(slug,256)}} else if data.Project==nil&&data.ProjectID=="" {unset=append(unset,"project")}
	if data.Labels!=nil {owns=append(owns,"tag.");for _,label:=range data.Labels{if tag,ok:=webhook.Tag("tag",label.Name);ok{labels[tag.Key]=tag.Value}}}
	if data.Assignee!=nil {owns=append(owns,"assignee.");if tag,ok:=webhook.Tag("assignee",linearHandle(*data.Assignee));ok{labels[tag.Key]=tag.Value}} else if data.AssigneeID=="" {owns=append(owns,"assignee.")}
	return labels,unset,owns
}
func truncate(value string,limit int)string{runes:=[]rune(value);if len(runes)>limit{return string(runes[:limit])};return value}
