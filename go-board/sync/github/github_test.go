package github

import (
	"net/http"
	"testing"
)

func TestMapPullRequestLabelsAndLifecycleID(t *testing.T) {
	headers := http.Header{"X-GitHub-Event": []string{"pull_request"}, "X-GitHub-Delivery": []string{"delivery-1"}}
	body := []byte(`{"action":"opened","sender":{"id":7,"login":"ada","type":"User"},"repository":{"id":42,"full_name":"acme/web"},"pull_request":{"number":12,"title":"Fix the bug","html_url":"https://github.com/acme/web/pull/12","state":"open","draft":false,"head":{"sha":"abc123"},"labels":[{"name":"Good First Issue"}],"assignees":[{"id":8,"login":"grace-hopper"}]}}`)

	deliveries, err := Map("github/acme", "prs", headers, body)
	if err != nil {
		t.Fatal(err)
	}
	if len(deliveries) != 1 {
		t.Fatalf("deliveries = %d, want 1", len(deliveries))
	}
	got := deliveries[0]
	request := got.Request
	if got.ID != "lifecycle:delivery-1" {
		t.Fatalf("delivery ID = %q", got.ID)
	}
	if request.Operation != "post" || request.Channel != "prs" || request.Text != "PR #12: Fix the bug\nhttps://github.com/acme/web/pull/12" {
		t.Fatalf("post request = %#v", request)
	}
	if request.Origin == nil || request.Origin.Thread != "github/acme:acme/web:12" {
		t.Fatalf("origin = %#v", request.Origin)
	}
	want := map[string]string{
		"pr":                 "acme/web#12",
		"state":              "open",
		"head":               "abc123",
		"tag.good-first-issue": "Good First Issue",
		"assignee.grace-hopper": "grace-hopper",
	}
	for key, value := range want {
		if request.Labels[key] != value {
			t.Errorf("label %q = %q, want %q", key, request.Labels[key], value)
		}
	}
	if len(request.ID) != 36 {
		t.Errorf("request ID = %q", request.ID)
	}
}

func TestMapGitHubLabelUpdatesOwnOnlyIncludedCollections(t *testing.T) {
	headers := http.Header{"X-GitHub-Event": []string{"issues"}, "X-GitHub-Delivery": []string{"delivery-2"}}
	body := []byte(`{"action":"labeled","sender":{"id":7,"login":"ada"},"repository":{"full_name":"acme/web"},"issue":{"number":9,"labels":[{"name":"Bug"}]},"label":{"name":"Bug"}}`)

	deliveries, err := Map("github/acme", "issues", headers, body)
	if err != nil {
		t.Fatal(err)
	}
	if len(deliveries) != 1 {
		t.Fatalf("deliveries = %#v", deliveries)
	}
	got := deliveries[0]
	if got.ID != "lifecycle:delivery-2" || got.Request.Operation != "labels" {
		t.Fatalf("delivery = %#v", got)
	}
	if got.Request.Set["tag.bug"] != "Bug" {
		t.Fatalf("set labels = %#v", got.Request.Set)
	}
	if len(got.Owns) != 1 || got.Owns[0] != "tag." {
		t.Fatalf("owned prefixes = %#v", got.Owns)
	}
}

func TestMapGitHubUnassignmentUsesAssignedUser(t *testing.T) {
	headers := http.Header{"X-GitHub-Event": []string{"issues"}, "X-GitHub-Delivery": []string{"delivery-3"}}
	body := []byte(`{"action":"unassigned","sender":{"id":7,"login":"ada"},"assignee":{"id":8,"login":"grace-hopper"},"repository":{"full_name":"acme/web"},"issue":{"number":9,"labels":[],"assignees":[]}}`)

	deliveries, err := Map("github/acme", "issues", headers, body)
	if err != nil {
		t.Fatal(err)
	}
	if len(deliveries) != 1 {
		t.Fatalf("deliveries = %#v", deliveries)
	}
	got := deliveries[0]
	if len(got.Request.Unset) != 1 || got.Request.Unset[0] != "assignee.grace-hopper" {
		t.Fatalf("unset = %#v", got.Request.Unset)
	}
}

func TestMapGitHubWorkflowDedupesPerPullRequest(t *testing.T) {
	headers := http.Header{"X-GitHub-Event": []string{"workflow_run"}, "X-GitHub-Delivery": []string{"delivery-ci"}}
	body := []byte(`{"action":"completed","repository":{"id":42,"full_name":"acme/web"},"workflow_run":{"id":100,"name":"Check","path":".github/workflows/CI.yml","conclusion":"failure","head_sha":"abc123","html_url":"https://github.com/acme/web/actions/runs/100","pull_requests":[{"number":12,"head":{"sha":"abc123"}},{"number":13,"head":{"sha":"old"}}]}}`)

	deliveries, err := Map("github/acme", "prs", headers, body)
	if err != nil {
		t.Fatal(err)
	}
	if len(deliveries) != 1 {
		t.Fatalf("deliveries = %#v", deliveries)
	}
	got := deliveries[0]
	if got.ID != "lifecycle:delivery-ci:12" || got.Request.Origin == nil || got.Request.Origin.Thread != "github/acme:acme/web:12" {
		t.Fatalf("workflow delivery = %#v", got)
	}
	if got.Request.Set["ci.42-12.ci"] != "failure" {
		t.Fatalf("workflow labels = %#v", got.Request.Set)
	}
}
