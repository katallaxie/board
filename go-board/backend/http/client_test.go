package http_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	board "github.com/vercel/board/go-board"
	boardhttp "github.com/vercel/board/go-board/backend/http"
	"github.com/vercel/board/go-board/backend/sqlite"
	"github.com/vercel/board/go-board/conformance"
	"github.com/vercel/board/go-board/httpapi"
)

func TestConformanceOverHTTP(t *testing.T) {
	backend, err := sqlite.OpenMemory()
	if err != nil { t.Fatalf("open sqlite: %v", err) }
	defer backend.Close()

	identity := board.Identity{
		Principal: board.Principal{ID: "principal:http-test", Kind: "deployment", Handle: "http-test", Name: "HTTP test"},
		Author: board.Author{ID: "actor:http-test", Principal: "principal:http-test"},
		Actor: board.Actor{ID: "actor:http-test", Kind: "deployment", Handle: "http-test", Name: "HTTP test"},
		Access: board.Access{Can: map[string][]board.Permission{"*": {
			board.PermissionRead, board.PermissionPost, board.PermissionReact,
			board.PermissionLabel, board.PermissionSync, board.PermissionManage,
		}}},
	}
	server := httptest.NewServer(httpapi.Handler(backend, httpapi.Options{Auth: httpapi.AuthOptions{
		Authenticate: func(_ context.Context, _ *http.Request) (board.Identity, error) { return identity, nil },
	}}))
	defer server.Close()

	client, err := boardhttp.New(server.URL)
	if err != nil { t.Fatalf("create client: %v", err) }
	report := conformance.Run(t, client, conformance.Options{Caller: board.Caller{Identity: identity}})
	if !report.OK { t.Fatalf("HTTP backend conformance failed: %+v", report.Checks) }
}
