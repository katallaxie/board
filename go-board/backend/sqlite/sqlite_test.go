package sqlite

import (
	"context"
	"errors"

	"sync"
	"testing"
	"time"

	board "github.com/vercel/board/go-board"
	"github.com/vercel/board/go-board/conformance"
)

func TestConformance(t *testing.T) {
	for _, mode := range []string{"memory", "file"} {
		t.Run(mode, func(t *testing.T) {
			var (
				backend *Backend
				err     error
			)
			if mode == "memory" {
				backend, err = OpenMemory()
			} else {
				backend, err = Open(t.TempDir() + "/board.db")
			}
			if err != nil {
				t.Fatalf("open sqlite backend: %v", err)
			}
			defer backend.Close()

			report := conformance.Run(t, backend)
			if !report.OK {
				t.Fatalf("backend conformance failed: %+v", report.Checks)
			}
		})
	}
}

func newTaskTestBackend(t *testing.T) (*Backend, context.Context, board.Caller) {
	t.Helper()
	backend, err := OpenMemory()
	if err != nil {
		t.Fatalf("open sqlite backend: %v", err)
	}
	t.Cleanup(func() { _ = backend.Close() })
	ctx := context.Background()
	caller := board.Caller{Identity: board.Identity{
		Principal: board.Principal{ID: "principal:test", Kind: "deployment", Handle: "test", Name: "test"},
		Author:    board.Author{ID: "actor:test", Principal: "principal:test"},
		Actor:     board.Actor{ID: "actor:test", Kind: "deployment", Handle: "test", Name: "test"},
		Access:    board.Access{Can: map[string][]board.Permission{"*": {board.PermissionRead, board.PermissionPost, board.PermissionLabel, board.PermissionManage}}},
	}}
	return backend, ctx, caller
}

func TestConcurrentTaskClaimsHaveOneHolder(t *testing.T) {
	backend, ctx, caller := newTaskTestBackend(t)
	created, err := backend.CreateTask(ctx, caller, board.CreateTaskRequest{
		Channel: "work/", Text: "claim exactly once", Labels: map[string]string{"step": "fix"},
	})
	if err != nil {
		t.Fatalf("create task: %v", err)
	}

	const contenders = 12
	start := make(chan struct{})
	var wg sync.WaitGroup
	var mu sync.Mutex
	wins := 0
	unexpected := []error{}
	for i := 0; i < contenders; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, claimErr := backend.ClaimTask(ctx, caller, board.ClaimTaskRequest{ID: created.Task.ID, Lease: pointer(int64(300))})
			mu.Lock()
			defer mu.Unlock()
			if claimErr == nil {
				wins++
				return
			}
			var apiErr *board.Error
			if !errors.As(claimErr, &apiErr) || apiErr.Code != "task_claimed" {
				unexpected = append(unexpected, claimErr)
			}
		}()
	}
	close(start)
	wg.Wait()
	if wins != 1 {
		t.Fatalf("successful claims = %d, want exactly 1; other errors: %v", wins, unexpected)
	}
	if len(unexpected) != 0 {
		t.Fatalf("unexpected claim errors: %v", unexpected)
	}
}

func TestFileConnectionsCannotBothClaimTask(t *testing.T) {
	path := t.TempDir() + "/board.db"
	first, err := Open(path)
	if err != nil { t.Fatalf("open first backend: %v", err) }
	defer first.Close()
	second, err := Open(path)
	if err != nil { t.Fatalf("open second backend: %v", err) }
	defer second.Close()
	ctx := context.Background()
	caller := board.Caller{Identity: board.Identity{
		Principal: board.Principal{ID: "principal:cross-connection", Kind: "deployment"},
		Actor: board.Actor{ID: "actor:cross-connection", Kind: "deployment"},
		Access: board.Access{Can: map[string][]board.Permission{"*": {board.PermissionLabel}}},
	}}
	created, err := first.CreateTask(ctx, caller, board.CreateTaskRequest{Channel: "work", Text: "one holder"})
	if err != nil { t.Fatalf("create task: %v", err) }
	assertOneClaim(t, []board.Backend{first, second}, caller, created.Task.ID)
}

func assertOneClaim(t *testing.T, backends []board.Backend, caller board.Caller, taskID string) {
	t.Helper()
	const contenders = 12
	start := make(chan struct{})
	var wg sync.WaitGroup
	var mu sync.Mutex
	wins := 0
	unexpected := []error{}
	for i := 0; i < contenders; i++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			<-start
			_, claimErr := backends[index%len(backends)].ClaimTask(context.Background(), caller, board.ClaimTaskRequest{ID: taskID, Lease: pointer(int64(300))})
			mu.Lock()
			defer mu.Unlock()
			if claimErr == nil { wins++; return }
			var apiErr *board.Error
			if !errors.As(claimErr, &apiErr) || apiErr.Code != "task_claimed" { unexpected = append(unexpected, claimErr) }
		}(i)
	}
	close(start)
	wg.Wait()
	if wins != 1 { t.Fatalf("successful claims = %d, want exactly 1; other errors: %v", wins, unexpected) }
	if len(unexpected) != 0 { t.Fatalf("unexpected claim errors: %v", unexpected) }
}

func TestExpiredClaimIsReclaimedFromReadyPrefix(t *testing.T) {
	backend, ctx, caller := newTaskTestBackend(t)
	clock := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
	backend.now = func() time.Time { return clock }
	created, err := backend.CreateTask(ctx, caller, board.CreateTaskRequest{
		Channel: "work/queue", Text: "expired task", Labels: map[string]string{"step": "fix"},
	})
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	first, err := backend.ClaimTask(ctx, caller, board.ClaimTaskRequest{ID: created.Task.ID, Lease: pointer(int64(30))})
	if err != nil {
		t.Fatalf("first claim: %v", err)
	}
	clock = clock.Add(31 * time.Second)

	second, err := backend.ClaimReadyTask(ctx, caller, board.ClaimReadyTaskRequest{
		Channel: "work/", Labels: []board.Label{{Key: "step", Value: "fix"}}, Lease: pointer(int64(300)),
	})
	if err != nil {
		t.Fatalf("claim expired task from prefix: %v", err)
	}
	if second.Task == nil || second.Claim == nil || second.Task.ID != created.Task.ID {
		t.Fatalf("ready-prefix claim = %#v, want task %s", second, created.Task.ID)
	}
	if second.Claim.Epoch <= first.Claim.Epoch {
		t.Fatalf("claim epoch did not advance: first=%d second=%d", first.Claim.Epoch, second.Claim.Epoch)
	}
	if _, err := backend.CompleteTask(ctx, caller, board.CompleteTaskRequest{
		TaskTokenRequest: board.TaskTokenRequest{ID: created.Task.ID, Epoch: first.Claim.Epoch, Token: first.Claim.Token},
	}); !hasErrorCode(err, "claim_lost") {
		t.Fatalf("expired holder completion = %v, want claim_lost", err)
	}

	page, err := backend.Events(ctx, caller, board.EventsQuery{Filter: board.Filter{Channel: "work/"}})
	if err != nil {
		t.Fatalf("read events: %v", err)
	}
	expiredAt, reclaimedAt := -1, -1
	for index, event := range page.Events {
		if event.Message == nil || event.Message.ID != created.Task.ID {
			continue
		}
		if event.Type == "task.expired" {
			expiredAt = index
		}
		if event.Type == "task.claimed" && event.Cursor != "" {
			reclaimedAt = index
		}
	}
	if expiredAt < 0 || reclaimedAt <= expiredAt {
		t.Fatalf("event feed did not order expiration before reclaim: expired=%d reclaimed=%d", expiredAt, reclaimedAt)
	}
}

func TestTaskListExpiresClaim(t *testing.T) {
	backend, ctx, caller := newTaskTestBackend(t)
	clock := time.Date(2025, 2, 3, 4, 5, 6, 0, time.UTC)
	backend.now = func() time.Time { return clock }
	created, err := backend.CreateTask(ctx, caller, board.CreateTaskRequest{Channel: "work", Text: "listed after expiry"})
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	_, err = backend.ClaimTask(ctx, caller, board.ClaimTaskRequest{ID: created.Task.ID, Lease: pointer(int64(30))})
	if err != nil {
		t.Fatalf("claim task: %v", err)
	}
	clock = clock.Add(time.Minute)
	listed, err := backend.Tasks(ctx, caller, board.TaskQuery{Filter: board.Filter{Channel: "work"}, State: "ready"})
	if err != nil {
		t.Fatalf("list ready tasks after lease expiry: %v", err)
	}
	if len(listed.Tasks) != 1 || listed.Tasks[0].Message.Task == nil || listed.Tasks[0].Message.Task.State != board.TaskReady {
		t.Fatalf("ready tasks after expiry = %#v, want the expired task as ready", listed.Tasks)
	}
}

func pointer[T any](value T) *T { return &value }

func hasErrorCode(err error, code string) bool {
	var apiErr *board.Error
	return errors.As(err, &apiErr) && apiErr.Code == code
}
