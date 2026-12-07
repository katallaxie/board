package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vercel/board/go-board/backend/sqlite"
)

func TestHandlerServesInspectorAndPreservesDiscoveryAPI(t *testing.T) {
	backend, err := sqlite.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()

	handler := Handler(backend, Options{Auth: AuthOptions{AllowAnonymous: true}})
	browserRequest := httptest.NewRequest(http.MethodGet, "/", nil)
	browserRequest.Header.Set("Accept", "text/html,application/xhtml+xml")
	browserResponse := httptest.NewRecorder()
	handler.ServeHTTP(browserResponse, browserRequest)
	if browserResponse.Code != http.StatusOK || !strings.Contains(browserResponse.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("browser response: status=%d content-type=%q", browserResponse.Code, browserResponse.Header().Get("Content-Type"))
	}
	for _, feature := range []string{`href="./style.css"`, `src="./app.js"`} {
		if !strings.Contains(browserResponse.Body.String(), feature) {
			t.Errorf("inspector shell missing %q", feature)
		}
	}

	for _, path := range []string{"/app.js", "/style.css"} {
		request := httptest.NewRequest(http.MethodGet, path, nil)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Errorf("GET %s status = %d", path, response.Code)
		}
		if path == "/app.js" {
			for _, route := range []string{"/channels", "/threads", "/tasks", "/events"} {
				if !strings.Contains(response.Body.String(), route) {
					t.Errorf("inspector app does not use %s", route)
				}
			}
		}
	}

	baseHandler := Handler(backend, Options{BasePath: "/board", Auth: AuthOptions{AllowAnonymous: true}})
	basePageRequest := httptest.NewRequest(http.MethodGet, "/board/", nil)
	basePageRequest.Header.Set("Accept", "text/html")
	basePageResponse := httptest.NewRecorder()
	baseHandler.ServeHTTP(basePageResponse, basePageRequest)
	if basePageResponse.Code != http.StatusOK || !strings.Contains(basePageResponse.Body.String(), `src="./app.js"`) {
		t.Fatalf("base-path inspector response: status=%d body=%s", basePageResponse.Code, basePageResponse.Body.String())
	}
	baseAssetRequest := httptest.NewRequest(http.MethodGet, "/board/app.js", nil)
	baseAssetResponse := httptest.NewRecorder()
	baseHandler.ServeHTTP(baseAssetResponse, baseAssetRequest)
	if baseAssetResponse.Code != http.StatusOK || !strings.Contains(baseAssetResponse.Body.String(), "new EventSource") {
		t.Fatalf("base-path asset response: status=%d", baseAssetResponse.Code)
	}

	apiRequest := httptest.NewRequest(http.MethodGet, "/", nil)
	apiResponse := httptest.NewRecorder()
	handler.ServeHTTP(apiResponse, apiRequest)
	if apiResponse.Code != http.StatusOK || !strings.Contains(apiResponse.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("discovery response: status=%d content-type=%q", apiResponse.Code, apiResponse.Header().Get("Content-Type"))
	}
	var discovery map[string]any
	if err := json.Unmarshal(apiResponse.Body.Bytes(), &discovery); err != nil {
		t.Fatalf("decode discovery response: %v", err)
	}
	if _, ok := discovery["version"]; !ok {
		t.Fatalf("discovery response missing version: %#v", discovery)
	}

	channelsRequest := httptest.NewRequest(http.MethodGet, "/channels", nil)
	channelsRequest.Header.Set("Accept", "application/json")
	channelsResponse := httptest.NewRecorder()
	handler.ServeHTTP(channelsResponse, channelsRequest)
	if channelsResponse.Code != http.StatusOK || !strings.Contains(channelsResponse.Body.String(), `"channels"`) {
		t.Fatalf("channels response: status=%d body=%s", channelsResponse.Code, channelsResponse.Body.String())
	}
}
