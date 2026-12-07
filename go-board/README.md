# Go board contract

This module defines the `board` domain model, the complete protocol-level
`Backend` interface, and reusable black-box checks in the
`github.com/vercel/board/go-board/conformance` package. The
The `github.com/vercel/board/go-board/backend/sqlite` package implements the
interface with pure-Go SQLite and supports file-backed and isolated in-memory
databases. `httpapi.Handler` serves the protocol over any backend, and
`backend/http` implements the same interface as an HTTP client, including SSE
tail. The handler also serves a static inspector at `/` for browser requests;
JSON clients still get discovery there. `vb inspect --url <board-url>` serves
the same embedded inspector locally and proxies its board requests as the CLI's
configured identity.

An HTTP conformance check runs the same reusable suite through an
`httptest.NewServer`, with authentication supplied by an explicit test
identity callback. Production handlers should configure trusted OIDC issuers,
authorization policy, or a trusted Tailscale WhoIs integration.

The interface has no optional method groups. A backend that does not keep
schedules, tasks, files, grants, or schemas should return `*board.Error` with
HTTP status `501` and the corresponding protocol code.

```go
package mybackend_test

import (
    "testing"

    board "github.com/vercel/board/go-board"
    "github.com/vercel/board/go-board/conformance"
)

func TestBackendConformance(t *testing.T) {
    var backend board.Backend = newTestBackend()
    report := conformance.Run(t, backend, conformance.Options{
        Caller: testCaller(),
    })
    if !report.OK {
        t.Fatal("backend conformance failed")
    }
}
```

`conformance.Run` expects an isolated board and a caller with broad access. It
creates a uniquely named channel and removes the messages it posts. The
`conformance@1` schema remains after a run because schema versions are
immutable. Feature groups for schedules, tasks, attachments, schemas, and grants
are skipped only when the backend explicitly reports the corresponding 501.
