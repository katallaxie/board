package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestInspectHostGuardAllowsSameOriginAndRejectsRebinding(t *testing.T) {
	handler := inspectHostGuard("127.0.0.1:4101", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	wrongHost := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:4101/", nil)
	wrongHost.Host = "attacker.example"
	wrongHostResponse := httptest.NewRecorder()
	handler.ServeHTTP(wrongHostResponse, wrongHost)
	if wrongHostResponse.Code != http.StatusMisdirectedRequest {
		t.Fatalf("wrong host status = %d", wrongHostResponse.Code)
	}

	crossOriginWrite := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:4101/messages", nil)
	crossOriginWrite.Header.Set("Origin", "https://attacker.example")
	crossOriginResponse := httptest.NewRecorder()
	handler.ServeHTTP(crossOriginResponse, crossOriginWrite)
	if crossOriginResponse.Code != http.StatusForbidden {
		t.Fatalf("cross-origin write status = %d", crossOriginResponse.Code)
	}

	sameOriginWrite := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:4101/messages", nil)
	sameOriginWrite.Header.Set("Origin", "http://127.0.0.1:4101")
	sameOriginResponse := httptest.NewRecorder()
	handler.ServeHTTP(sameOriginResponse, sameOriginWrite)
	if sameOriginResponse.Code != http.StatusNoContent {
		t.Fatalf("same-origin write status = %d", sameOriginResponse.Code)
	}
}
