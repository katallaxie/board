package linear

import (
	"net/http"
	"testing"
)

func TestMapLinearIssueCreateLabelsAndDedupeID(t *testing.T) {
	headers := http.Header{"Linear-Delivery": []string{"linear-delivery-1"}}
	body := []byte(`{"type":"Issue","action":"create","webhookId":"hook","webhookTimestamp":"123","actor":{"id":"user-1","type":"user","name":"Ada Lovelace","displayName":"Ada","url":"https://linear.app/acme/profiles/ada-lovelace"},"data":{"id":"issue-uuid","identifier":"ENG-123","title":"Fix the bug","description":"  Details here  ","url":"https://linear.app/acme/issue/ENG-123","team":{"key":"ENG"},"state":{"name":"In Progress","type":"started"},"priority":2,"priorityLabel":"High","project":{"name":"V0 Accessibility"},"labels":[{"name":"Customer Report"}],"assignee":{"id":"user-2","type":"user","name":"Grace Hopper","displayName":"Grace","url":"https://linear.app/acme/profiles/grace-hopper"}}}`)

	deliveries, err := Map("linear/acme", "engineering", headers, body)
	if err != nil {
		t.Fatal(err)
	}
	if len(deliveries) != 1 {
		t.Fatalf("deliveries = %d, want 1", len(deliveries))
	}
	got := deliveries[0]
	request := got.Request
	if got.ID != "lifecycle:linear-delivery-1" {
		t.Fatalf("delivery ID = %q", got.ID)
	}
	if request.Operation != "post" || request.Channel != "engineering" || request.Text != "ENG-123: Fix the bug\n\nDetails here\n\nhttps://linear.app/acme/issue/ENG-123" {
		t.Fatalf("post request = %#v", request)
	}
	if request.Origin == nil || request.Origin.Thread != "linear/acme:ENG:issue-uuid" {
		t.Fatalf("origin = %#v", request.Origin)
	}
	want := map[string]string{
		"issue":                   "ENG-123",
		"state":                   "started",
		"priority":                "high",
		"project":                 "v0-accessibility",
		"tag.customer-report":     "Customer Report",
		"assignee.grace-hopper":   "grace-hopper",
	}
	for key, value := range want {
		if request.Labels[key] != value {
			t.Errorf("label %q = %q, want %q", key, request.Labels[key], value)
		}
	}
	if request.Author.ID != "linear:user:user-1" || request.Author.IsBot {
		t.Errorf("author = %#v", request.Author)
	}
}

func TestMapLinearUpdateUnsetsEmptyPropertiesAndOwnsPrefixes(t *testing.T) {
	headers := http.Header{}
	body := []byte(`{"type":"Issue","action":"update","webhookId":"hook-2","webhookTimestamp":"456","actor":{"id":"user-1","type":"user","name":"Ada"},"data":{"id":"issue-uuid","identifier":"ENG-123","title":"Fix the bug","team":{"key":"ENG"},"priority":0,"priorityLabel":"No priority","labels":[]}}`)

	deliveries, err := Map("linear/acme", "engineering", headers, body)
	if err != nil {
		t.Fatal(err)
	}
	if len(deliveries) != 1 {
		t.Fatalf("deliveries = %#v", deliveries)
	}
	got := deliveries[0]
	if got.ID != "lifecycle:hook-2:456" || got.Request.Operation != "labels" {
		t.Fatalf("delivery = %#v", got)
	}
	if len(got.Request.Unset) != 2 || got.Request.Unset[0] != "priority" || got.Request.Unset[1] != "project" {
		t.Errorf("unset = %#v", got.Request.Unset)
	}
	if len(got.Owns) != 2 || got.Owns[0] != "tag." || got.Owns[1] != "assignee." {
		t.Errorf("owned prefixes = %#v", got.Owns)
	}
}
