package webhook

import "testing"

func TestTagMatchesSharedSlugAndValueConvention(t *testing.T) {
	got, ok := Tag("tag", "Café / Bug")
	if !ok {
		t.Fatal("Tag rejected a non-empty label")
	}
	if got.Key != "tag.cafe-bug" || got.Value != "Café / Bug" {
		t.Fatalf("tag = %#v", got)
	}

	long, ok := Tag("assignee", "Ada")
	if !ok || long.Key != "assignee.ada" || long.Value != "Ada" {
		t.Fatalf("assignee tag = %#v, ok=%v", long, ok)
	}
}

func TestRequestIDIsStableAndOrdinalSensitive(t *testing.T) {
	first := RequestID("lifecycle:delivery-1", 0)
	if first != RequestID("lifecycle:delivery-1", 0) {
		t.Fatal("same event and ordinal produced different IDs")
	}
	if first == RequestID("lifecycle:delivery-1", 1) {
		t.Fatal("different ordinals produced the same ID")
	}
	if first != "c9d3f45f-8d0c-883e-9c79-bccfc23ba27a" {
		t.Fatalf("request ID = %q", first)
	}
}
