// Package github maps GitHub issue, pull-request, review, and workflow
// webhooks into idempotent board sync imports.
package github

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	board "github.com/vercel/board/go-board"
	"github.com/vercel/board/go-board/sync/webhook"
)

type user struct {
	ID int64 `json:"id"`
	Login string `json:"login"`
	Type string `json:"type"`
	Avatar string `json:"avatar_url"`
}
type label struct { Name string `json:"name"` }
type item struct {
	Number int `json:"number"`
	Title string `json:"title"`
	URL string `json:"html_url"`
	State string `json:"state"`
	Draft bool `json:"draft"`
	Merged bool `json:"merged"`
	Head struct { SHA string `json:"sha"` } `json:"head"`
	Labels []label `json:"labels"`
	Assignees []user `json:"assignees"`
}
type repository struct { FullName string `json:"full_name"`; ID int64 `json:"id"` }
type payload struct {
	Action string `json:"action"`
	Sender user `json:"sender"`
	Assignee user `json:"assignee"`
	Repository repository `json:"repository"`
	Issue item `json:"issue"`
	PullRequest item `json:"pull_request"`
	Changes struct { Title json.RawMessage `json:"title"` } `json:"changes"`
	Label label `json:"label"`
	Review struct { State string `json:"state"`; Body string `json:"body"` } `json:"review"`
	WorkflowRun struct {
		ID int64 `json:"id"`
		Name string `json:"name"`
		Path string `json:"path"`
		Conclusion string `json:"conclusion"`
		HeadSHA string `json:"head_sha"`
		URL string `json:"html_url"`
		PullRequests []struct { Number int `json:"number"`; Head struct { SHA string `json:"sha"` } `json:"head"` } `json:"pull_requests"`
	} `json:"workflow_run"`
}

// Map converts a GitHub webhook to board sync operations. boardChannel is the
// local destination for newly imported issue/PR roots.
func Map(key, boardChannel string, headers http.Header, body []byte) ([]webhook.Delivery,error) {
	if key==""||boardChannel==""{return nil,fmt.Errorf("github: key and board channel are required")}
	name:=headers.Get("X-GitHub-Event")
	var data payload
	if json.Unmarshal(body,&data)!=nil||data.Repository.FullName==""{return nil,nil}
	repo:=data.Repository.FullName
	if name=="workflow_run" {return workflow(key,repo,headers.Get("X-GitHub-Delivery"),data),nil}
	isIssue:=name=="issues"
	if name!="pull_request"&&!isIssue&&name!="pull_request_review"{return nil,nil}
	item:=data.PullRequest
	kind:="pulls"
	thread:=fmt.Sprintf("%s:%s:%d",key,repo,item.Number)
	prefix:="pr"
	if isIssue {item=data.Issue;kind="issues";prefix="issue";thread=fmt.Sprintf("%s:%s:issue:%d",key,repo,item.Number)}
	if name=="pull_request_review" {item=data.PullRequest}
	if item.Number<1{return nil,nil}
	externalChannel:=key+":"+repo+":"+kind
	author:=webhook.Author("github",fmt.Sprint(data.Sender.ID),data.Sender.Login,data.Sender.Login,data.Sender.Avatar,data.Sender.Type=="Bot")
	delivery:=headers.Get("X-GitHub-Delivery")
	if delivery=="" {delivery=fmt.Sprintf("%s:%s:%d",name,data.Action,item.Number)}
	if name=="pull_request_review" {
		state:=strings.ToLower(data.Review.State)
		if data.Action=="dismissed" {return []webhook.Delivery{{ID:"lifecycle:"+delivery,Request:labelsRequest(key,author,thread,nil,[]string{"review"})}},nil}
		if data.Action!="submitted"{return nil,nil}
		if state=="approved"||state=="changes_requested" {return []webhook.Delivery{{ID:"lifecycle:"+delivery,Request:labelsRequest(key,author,thread,map[string]string{"review":state},nil)}},nil}
		return nil,nil
	}
	const lifecyclePrefix="lifecycle:"
	if data.Action=="labeled"||data.Action=="unlabeled"||data.Action=="assigned"||data.Action=="unassigned" {
		set:=itemTags(item)
		unset:=[]string{}
		if data.Action=="unlabeled"||data.Action=="unassigned" {
			prefix:="tag";name:=data.Label.Name
			if data.Action=="unassigned" {prefix="assignee";name=data.Assignee.Login}
			if mapped,ok:=webhook.Tag(prefix,name);ok{unset=append(unset,mapped.Key)}
		}
		return []webhook.Delivery{{ID:lifecyclePrefix+delivery,Request:labelsRequest(key,author,thread,set,unset),Owns:ownedPrefixes(item)}},nil
	}
	state:=item.State
	if isIssue {prefix="issue"} else if item.Merged {state="merged"} else if item.State=="closed" {state="closed"} else if item.Draft {state="draft"} else {state="open"}
	baseLabels:=map[string]string{prefix:repo+"#"+fmt.Sprint(item.Number),"state":state}
	if !isIssue&&item.Head.SHA!="" {baseLabels["head"]=item.Head.SHA}
	tags:=itemTags(item)
	for k,v:=range tags{baseLabels[k]=v}
	if data.Action=="opened"||data.Action=="reopened"||data.Action=="ready_for_review" {
		text:=fmt.Sprintf("%s #%d: %s\n%s",kindTitle(prefix),item.Number,item.Title,item.URL)
		request:=board.SyncImportRequest{Operation:"post",Author:author,From:webhook.Ptr(key),Origin:&board.ImportOrigin{Thread:thread,Message:"root:"+delivery},Source:&board.ImportSource{Key:key,Channel:externalChannel,Thread:thread},Channel:boardChannel,Text:text,Labels:baseLabels,ID:webhook.RequestID(lifecyclePrefix+delivery,0)}
		return []webhook.Delivery{{ID:lifecyclePrefix+delivery,Request:request}},nil
	}
	if data.Action=="closed" {
		set:=itemTags(item);set["state"]=state
		return []webhook.Delivery{{ID:lifecyclePrefix+delivery,Request:labelsRequest(key,author,thread,set,nil),Owns:ownedPrefixes(item)}},nil
	}
	if data.Action=="converted_to_draft" {
		set:=itemTags(item);set["state"]="draft"
		return []webhook.Delivery{{ID:lifecyclePrefix+delivery,Request:labelsRequest(key,author,thread,set,nil),Owns:ownedPrefixes(item)}},nil
	}
	if data.Action=="synchronize"&&item.Head.SHA!="" {
		set:=itemTags(item);set["head"]=item.Head.SHA
		owns:=ownedPrefixes(item)
		if data.Repository.ID>0 {owns=append(owns,fmt.Sprintf("ci.%d-%d.",data.Repository.ID,item.Number))}
		return []webhook.Delivery{{ID:lifecyclePrefix+delivery,Request:labelsRequest(key,author,thread,set,nil),Owns:owns}},nil
	}
	if data.Action=="edited"&&len(data.Changes.Title)>0 {
		request:=board.SyncImportRequest{Operation:"edit",Author:author,From:webhook.Ptr(key),Origin:&board.ImportOrigin{Thread:thread},Text:fmt.Sprintf("%s #%d: %s\n%s",kindTitle(prefix),item.Number,item.Title,item.URL)}
		set:=itemTags(item)
		return []webhook.Delivery{{ID:lifecyclePrefix+delivery+":edit",Request:request},{ID:lifecyclePrefix+delivery+":labels",Request:labelsRequest(key,author,thread,set,nil),Owns:ownedPrefixes(item)}},nil
	}
	return nil,nil
}

func kindTitle(kind string)string{if kind=="pr"{return "PR"};return "Issue"}

func itemTags(value item) map[string]string {
	labels := map[string]string{}
	for _, source := range value.Labels {
		if mapped, ok := webhook.Tag("tag", source.Name); ok {
			labels[mapped.Key] = mapped.Value
		}
	}
	for _, source := range value.Assignees {
		if mapped, ok := webhook.Tag("assignee", source.Login); ok {
			labels[mapped.Key] = mapped.Value
		}
	}
	return labels
}

// ownedPrefixes reports only collections present in GitHub's payload. An omitted
// collection is partial data, not an instruction to clear all corresponding labels.
func ownedPrefixes(value item) []string {
	var prefixes []string
	if value.Labels != nil {
		prefixes = append(prefixes, "tag.")
	}
	if value.Assignees != nil {
		prefixes = append(prefixes, "assignee.")
	}
	return prefixes
}

func labelsRequest(key string,author board.SyncAuthor,thread string,set map[string]string,unset []string)board.SyncImportRequest{
	return board.SyncImportRequest{Operation:"labels",Author:author,From:webhook.Ptr(key),Origin:&board.ImportOrigin{Thread:thread},Set:set,Unset:unset}
}

func workflow(key,repo,delivery string,data payload)[]webhook.Delivery{
	run:=data.WorkflowRun
	if data.Action!="completed"||run.Name==""||run.Path==""||run.HeadSHA==""||run.Conclusion==""||data.Repository.ID==0{return nil}
	failed:=run.Conclusion=="failure"||run.Conclusion=="timed_out"||run.Conclusion=="startup_failure"
	if !failed&&run.Conclusion!="success"{return nil}
	file:=run.Path[strings.LastIndex(run.Path,"/")+1:]
	file=strings.TrimSuffix(strings.TrimSuffix(file,".yaml"),".yml")
	file=webhook.Slug(file);if file==""{return nil}
	if delivery==""{delivery=fmt.Sprintf("workflow_run:%d",run.ID)}
	bot:=webhook.Author("github","41898282","github-actions[bot]","github-actions[bot]","",true)
	out:=[]webhook.Delivery{}
	for _,pr:=range run.PullRequests{
		if pr.Number<1||pr.Head.SHA!=run.HeadSHA{continue}
		thread:=fmt.Sprintf("%s:%s:%d",key,repo,pr.Number)
		labelKey:=fmt.Sprintf("ci.%d-%d.%s",data.Repository.ID,pr.Number,file);if len(labelKey)>64{labelKey=labelKey[:64]}
		set,unset:=map[string]string{},[]string{}
		if failed{set[labelKey]=run.Conclusion}else{unset=append(unset,labelKey)}
		id:=fmt.Sprintf("lifecycle:%s:%d",delivery,pr.Number)
		out=append(out,webhook.Delivery{ID:id,Request:labelsRequest(key,bot,thread,set,unset)})
	}
	return out
}
