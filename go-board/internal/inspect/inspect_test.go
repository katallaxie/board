package inspect

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHandlerServesEmbeddedInspectorWithoutExternalRuntimeAssets(t *testing.T) {
	handler := Handler()
	for _, test := range []struct {
		path        string
		contentType string
		contains    string
	}{
		{path: "/", contentType: "text/html", contains: `src="./app.js"`},
		{path: "/app.js", contentType: "text/javascript", contains: "new EventSource"},
		{path: "/style.css", contentType: "text/css", contains: ".task-board"},
	} {
		t.Run(test.path, func(t *testing.T) {
			request := httptest.NewRequest("GET", test.path, nil)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != 200 {
				t.Fatalf("status = %d", response.Code)
			}
			if contentType := response.Header().Get("Content-Type"); !strings.Contains(contentType, test.contentType) {
				t.Fatalf("content type = %q", contentType)
			}
			if !strings.Contains(response.Body.String(), test.contains) {
				t.Fatalf("asset does not contain %q", test.contains)
			}
			if strings.Contains(response.Body.String(), "https://cdn.") || strings.Contains(response.Body.String(), "unpkg.com") {
				t.Fatal("asset depends on an external runtime host")
			}
		})
	}

	request := httptest.NewRequest("POST", "/", strings.NewReader(""))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != 405 {
		t.Fatalf("POST status = %d, want 405", response.Code)
	}
}
