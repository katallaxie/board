package slack

import (
	"net/http"
	"strings"
	"testing"
)

func TestMapSlackMessageAndReactionIDs(t *testing.T){
	headers:=http.Header{}
	message:=[]byte(`{"type":"event_callback","event_id":"Ev1","event":{"type":"message","channel":"C123","ts":"1700.001","user":"U1","text":"hello"}}`)
	mapped,err:=Map("slack","dev",headers,message)
	if err!=nil{t.Fatal(err)}
	if len(mapped)!=1{t.Fatalf("mapped messages = %d",len(mapped))}
	item:=mapped[0]
	if item.ID!="message:slack:C123:1700.001|1700.001"{t.Fatalf("dedupe ID = %q",item.ID)}
	if item.Request.Operation!="post"||item.Request.Channel!="dev"||item.Request.Origin.Thread!="slack:C123:1700.001"||item.Request.Author.ID!="slack:user:U1"{t.Fatalf("mapped import = %#v",item.Request)}
	if len(item.Request.ID)!=36{t.Fatalf("write id = %q",item.Request.ID)}

	reaction:=[]byte(`{"type":"event_callback","event":{"type":"reaction_added","channel":"C123","event_ts":"1701.5","user":"U2","reaction":"eyes","item":{"type":"message","channel":"C123","ts":"1700.001"}}}`)
	mapped,err=Map("slack","dev",headers,reaction)
	if err!=nil{t.Fatal(err)}
	if len(mapped)!=1||mapped[0].ID!="reaction:slack:C123:1700.001|1700.001|eyes|U2|true|1701.5"{t.Fatalf("reaction mapping = %#v",mapped)}
}

func TestMapSlackEditTimestampAndDeleteID(t *testing.T) {
	headers := http.Header{}
	edit := []byte(`{"type":"event_callback","event":{"type":"message","subtype":"message_changed","channel":"C123","message":{"ts":"1700.002","user":"U1","text":"updated","edited":{"ts":"1702.123"}}}}`)
	mapped, err := Map("slack", "dev", headers, edit)
	if err != nil {
		t.Fatal(err)
	}
	if len(mapped) != 1 || !strings.HasPrefix(mapped[0].ID, "edited:slack:C123:1700.002|1700.002|") || !strings.HasSuffix(mapped[0].ID, "|1702123") {
		t.Fatalf("edit mapping = %#v", mapped)
	}

	deleted := []byte(`{"type":"event_callback","event":{"type":"message","subtype":"message_deleted","channel":"C123","previous_message":{"ts":"1700.002","thread_ts":"1700.001"}}}`)
	mapped, err = Map("slack", "dev", headers, deleted)
	if err != nil {
		t.Fatal(err)
	}
	if len(mapped) != 1 || mapped[0].ID != "deleted:slack:C123:1700.001|1700.002" {
		t.Fatalf("delete mapping = %#v", mapped)
	}
}

func TestMapSlackRejectsUnrecognizedEvents(t *testing.T){
	mapped,err:=Map("slack","dev",http.Header{},[]byte(`{"type":"event_callback","event":{"type":"app_mention","channel":"C1"}}`))
	if err!=nil||len(mapped)!=0{t.Fatalf("mapped = %#v, err=%v",mapped,err)}
	if strings.TrimSpace(systemAuthor().ID)==""{t.Fatal("system author has no ID")}
}
