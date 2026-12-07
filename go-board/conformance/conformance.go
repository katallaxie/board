// Package conformance provides behavioral checks for any board.Backend.
// Checks use public protocol methods, not backend internals. They clean up
// messages they create. The conformance@1 schema remains because schema
// versions are immutable and cannot be removed through the protocol.
package conformance

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/vercel/board/go-board"
)

// Options configures the identity and isolated channel used by Run.
type Options struct {
	Caller  board.Caller
	Channel string
}

// Check records one conformance group result.
type Check struct {
	Group  string
	Status string
	Detail string
}

// Report is the summary of checks performed by Run.
type Report struct {
	Checks []Check
	OK     bool
}

// Run exercises a Backend's public behavior. The backend should be a fresh,
// isolated test board whose caller has broad access. A caller may be supplied
// when tests need to exercise a particular verified principal/profile.
func Run(t *testing.T, backend board.Backend, options ...Options) Report {
	t.Helper()
	if backend == nil {
		t.Fatal("conformance: nil Backend")
	}
	var opts Options
	if len(options) > 0 {
		opts = options[0]
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	var report Report
	check := func(group string, fn func(*testing.T)) {
		skipped := false
		passed := t.Run(group, func(st *testing.T) {
			defer func() { skipped = st.Skipped() }()
			fn(st)
		})
		status := "passed"
		if skipped {
			status = "skipped"
		} else if !passed {
			status = "failed"
		}
		report.Checks = append(report.Checks, Check{Group: group, Status: status})
	}
	optional := func(group, code string, fn func(*testing.T) error) {
		status, detail := "passed", ""
		passed := t.Run(group, func(st *testing.T) {
			err := fn(st)
			if err != nil {
				if board.IsNotKept(err, code) {
					status, detail = "skipped", err.Error()
					st.Skipf("not kept here: %v", err)
					return
				}
				status, detail = "failed", err.Error()
				st.Errorf("%v", err)
			}
		})
		if !passed && status == "passed" {
			status = "failed"
		}
		report.Checks = append(report.Checks, Check{Group: group, Status: status, Detail: detail})
	}

	discovery, err := backend.Discovery(ctx, opts.Caller)
	if err != nil {
		t.Fatalf("conformance discovery: %v", err)
	}
	if discovery.URL == "" || discovery.Audience == "" || discovery.Sync == nil {
		t.Fatalf("discovery must name the board URL, audience, and sync entries: %#v", discovery)
	}
	me, err := backend.Me(ctx, opts.Caller)
	if err != nil {
		t.Fatalf("conformance me: %v", err)
	}
	caller := opts.Caller
	if caller.Identity.Principal.ID == "" {
		caller.Identity = board.Identity{
			Principal: board.Principal{ID: me.Principal, Kind: me.Kind, Handle: me.Handle, Name: me.Name},
			Author:    board.Author{ID: me.Actor, Principal: me.Principal, Profile: me.Profile},
			Actor:     board.Actor{ID: me.Actor, Kind: me.Kind, Handle: me.Handle, Name: me.Name, Avatar: me.Avatar},
			Access:    board.Access{Can: me.Can},
		}
	}
	caller.Origin = "api"
	channel := opts.Channel
	if channel == "" {
		channel = "conformance-" + randomSuffix(t)
	}
	created, err := backend.CreateChannel(ctx, caller, board.CreateChannelRequest{Path: channel})
	if err != nil {
		t.Fatalf("conformance create channel %q: %v", channel, err)
	}
	if created.Channel.Path != channel {
		t.Fatalf("created channel path = %q, want %q", created.Channel.Path, channel)
	}
	again, err := backend.CreateChannel(ctx, caller, board.CreateChannelRequest{Path: channel})
	if err != nil {
		t.Fatalf("create existing channel: %v", err)
	}
	if again.Created {
		t.Fatalf("creating an existing channel should return created=false")
	}

	posted := make([]string, 0, 32)
	var cleanupErrs []string
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cleanCancel()
		for i := len(posted) - 1; i >= 0; i-- {
			if _, err := backend.Delete(cleanCtx, caller, board.DeleteRequest{ID: posted[i]}); err != nil {
				cleanupErrs = append(cleanupErrs, fmt.Sprintf("delete %s: %v", posted[i], err))
			}
		}
		if len(cleanupErrs) > 0 {
			t.Errorf("conformance cleanup: %s", strings.Join(cleanupErrs, "; "))
		}
	})
	labels := map[string]string{"conformance": randomSuffix(t)}
	post := func(st *testing.T, text string, id string, labels map[string]string, attachments ...string) board.Message {
		st.Helper()
		message, err := backend.Post(ctx, caller, board.PostRequest{
			Channel: channel, Text: text, ID: id, Labels: labels,
			Attachments: attachments, NoSync: true,
		})
		if err != nil {
			st.Fatalf("post: %v", err)
		}
		posted = append(posted, message.ID)
		return message
	}
	failOnErr := func(st *testing.T, err error, operation string) {
		st.Helper()
		if err != nil {
			st.Fatalf("%s: %v", operation, err)
		}
	}

	check("core", func(st *testing.T) {
		start, err := backend.ChannelMessages(ctx, caller, board.ChannelMessagesQuery{Channel: channel, Limit: 1})
		failOnErr(st, err, "capture channel cursor")
		feedStart, err := backend.Events(ctx, caller, board.EventsQuery{Filter: board.Filter{Channel: channel}})
		failOnErr(st, err, "capture event cursor")
		root := post(st, "conformance: root", "", labels)
		if root.ID == "" || root.Version <= 0 {
			st.Fatalf("post returned invalid ID/version: %#v", root)
		}
		if root.By.Principal != caller.Identity.Principal.ID || root.By.ID != caller.Identity.Actor.ID {
			st.Fatalf("post provenance = %#v, want verified principal/actor", root.By)
		}
		reply, err := backend.Post(ctx, caller, board.PostRequest{Re: stringPointer(root.ID), Text: "conformance: reply", NoSync: true})
		failOnErr(st, err, "reply")
		posted = append(posted, reply.ID)
		if reply.Re == nil || *reply.Re != root.ID {
			st.Fatalf("reply re = %v, want root %q", reply.Re, root.ID)
		}
		thread, err := backend.Message(ctx, caller, board.ThreadQuery{ID: reply.ID})
		failOnErr(st, err, "read thread by reply ID")
		if thread.Message.ID != root.ID || len(thread.Replies) != 1 || thread.Replies[0].ID != reply.ID {
			st.Fatalf("thread read does not contain root and reply: %#v", thread)
		}

		clientID := "conformance-id-" + labels["conformance"]
		first := post(st, "conformance: idempotent", clientID, nil)
		second, err := backend.Post(ctx, caller, board.PostRequest{Channel: channel, Text: "conformance: idempotent", ID: clientID, NoSync: true})
		failOnErr(st, err, "repeat post with client ID")
		if second.ID != first.ID {
			st.Fatalf("repeated post ID = %q, want %q", second.ID, first.ID)
		}
		byClientID, err := backend.Posted(ctx, caller, clientID)
		failOnErr(st, err, "read post by client ID")
		if byClientID.Message.ID != first.ID {
			st.Fatalf("posted lookup ID = %q, want %q", byClientID.Message.ID, first.ID)
		}

		before := root
		if _, err := backend.Edit(ctx, caller, board.EditRequest{ID: root.ID, Text: "conformance: edited", Revision: &before.Revision}); err != nil {
			st.Fatalf("edit at current revision: %v", err)
		}
		if _, err := backend.React(ctx, caller, board.ReactionRequest{ID: root.ID, Emoji: "eyes"}); err != nil {
			st.Fatalf("add reaction: %v", err)
		}
		if _, err := backend.Label(ctx, caller, board.LabelRequest{ID: root.ID, Set: map[string]string{"state": "open"}}); err != nil {
			st.Fatalf("set label: %v", err)
		}
		updated, err := backend.Message(ctx, caller, board.ThreadQuery{ID: root.ID})
		failOnErr(st, err, "read edited root")
		if updated.Message.Version <= root.Version || updated.Message.Revision == root.Revision {
			st.Fatalf("message version/revision did not advance: before %#v after %#v", root, updated.Message)
		}
		if updated.Message.Text != "conformance: edited" || updated.Message.Labels["state"] != "open" {
			st.Fatalf("message edits/labels not reflected: %#v", updated.Message)
		}
		if _, ok := updated.Message.Reactions["eyes"]; !ok {
			st.Fatalf("reaction not reflected: %#v", updated.Message.Reactions)
		}
		if _, err := backend.Edit(ctx, caller, board.EditRequest{ID: root.ID, Text: "conformance: stale", Revision: &before.Revision}); !hasCode(err, "revision_conflict") {
			st.Fatalf("stale edit error = %v, want revision_conflict", err)
		}

		page, err := backend.ChannelMessages(ctx, caller, board.ChannelMessagesQuery{Channel: channel, After: start.Cursor, Limit: 2})
		failOnErr(st, err, "list channel messages after cursor")
		if len(page.Messages) == 0 || len(page.Messages) > 2 || page.Cursor == "" {
			st.Fatalf("bounded channel page has invalid shape: %#v", page)
		}
		for _, message := range page.Messages {
			if message.Channel != channel {
				st.Fatalf("channel read included %q, want %q", message.Channel, channel)
			}
		}
		all, err := backend.ChannelMessages(ctx, caller, board.ChannelMessagesQuery{Channel: channel, After: start.Cursor, Limit: 100})
		failOnErr(st, err, "read channel messages")
		continuation, err := backend.ChannelMessages(ctx, caller, board.ChannelMessagesQuery{Channel: channel, After: page.Cursor, Limit: 100})
		failOnErr(st, err, "continue channel read")
		for _, message := range continuation.Messages {
			for _, first := range page.Messages {
				if message.ID == first.ID {
					st.Fatalf("cursor continuation repeated message %q", message.ID)
				}
			}
		}
		if len(all.Messages) < 3 {
			st.Fatalf("read after pre-write cursor returned %d messages, want at least 3", len(all.Messages))
		}
		threads, err := backend.Threads(ctx, caller, board.ThreadsQuery{Filter: board.Filter{Channel: channel, Labels: []board.Label{{Key: "conformance", Value: labels["conformance"]}}}})
		failOnErr(st, err, "list filtered threads")
		foundRoot := false
		for _, summary := range threads.Threads {
			if summary.Message.ID == root.ID {
				foundRoot = true
				if summary.Replies != 1 || summary.Last == nil || summary.Last.ID != reply.ID {
					st.Fatalf("thread summary did not reflect reply: %#v", summary)
				}
			}
		}
		if !foundRoot {
			st.Fatalf("filtered thread list omitted root %q", root.ID)
		}
		feed, err := backend.Events(ctx, caller, board.EventsQuery{Filter: board.Filter{Channel: channel, After: feedStart.Cursor}})
		failOnErr(st, err, "read events after cursor")
		foundPost := false
		for _, event := range feed.Events {
			if event.Cursor == "" || event.CreatedAt.IsZero() {
				st.Fatalf("event omitted cursor or creation time: %#v", event)
			}
			if event.Type == "message.posted" && event.Message != nil && event.Message.ID == root.ID {
				foundPost = true
			}
		}
		if !foundPost {
			st.Fatalf("event feed omitted post event for %q", root.ID)
		}
		syncState, err := backend.Synced(ctx, caller, root.ID)
		failOnErr(st, err, "read thread sync state")
		if syncState.Targets == nil {
			st.Fatalf("sync targets must be a list, got nil")
		}
		if _, err := backend.SyncThread(ctx, caller, root.ID); err != nil {
			st.Fatalf("read sync thread state: %v", err)
		}
		if _, err := backend.SyncCopies(ctx, caller, board.SyncCopiesQuery{Messages: []string{root.ID}}); err != nil {
			st.Fatalf("read sync copies: %v", err)
		}
		if _, err := backend.Typing(ctx, caller, board.TypingRequest{ID: root.ID}); err != nil {
			st.Fatalf("typing operation: %v", err)
		}
	})

	optional("search", "not_supported", func(st *testing.T) error {
		page, err := backend.Threads(ctx, caller, board.ThreadsQuery{Filter: board.Filter{Channel: channel, Text: "conformance: idempotent"}})
		if err != nil { return err }
		for _, summary := range page.Threads {
			if strings.Contains(summary.Message.Text, "conformance: idempotent") { return nil }
		}
		return fmt.Errorf("text search omitted the matching root")
	})

	optional("schedules", "no_scheduler", func(st *testing.T) error {
		schedule, err := backend.Schedule(ctx, caller, board.ScheduleRequest{
			Channel: channel, Text: "conformance: scheduled", In: int64Pointer(3600), NoSync: true,
		})
		if err != nil { return err }
		if schedule.ID == "" || schedule.State != "pending" { return fmt.Errorf("invalid pending schedule: %#v", schedule) }
		defer backend.CancelSchedule(ctx, caller, schedule.ID)
		canceled, err := backend.CancelSchedule(ctx, caller, schedule.ID)
		if err != nil { return err }
		if !canceled.Canceled || canceled.Schedule.State != "canceled" { return fmt.Errorf("schedule cancellation was not reflected: %#v", canceled) }
		listed, err := backend.Schedules(ctx, caller, board.SchedulesQuery{All: true, Channel: channel})
		if err != nil { return err }
		found := false
		for _, item := range listed { if item.ID == schedule.ID { found = true } }
		if !found { return fmt.Errorf("canceled schedule missing from all-schedules list") }
		return nil
	})

	optional("tasks", "no_tasks", func(st *testing.T) error {
		first, err := backend.CreateTask(ctx, caller, board.CreateTaskRequest{Channel: channel, Text: "conformance: prerequisite", Labels: labels, NoSync: true})
		if err != nil { return err }
		posted = append(posted, first.Task.ID)
		waiting, err := backend.CreateTask(ctx, caller, board.CreateTaskRequest{Channel: channel, Text: "conformance: dependent", Labels: labels, NoSync: true, Needs: []string{first.Task.ID}})
		if err != nil { return err }
		posted = append(posted, waiting.Task.ID)
		if waiting.Task.Task == nil || waiting.Task.Task.State != board.TaskWaiting || !reflect.DeepEqual(waiting.Task.Task.Needs, []string{first.Task.ID}) {
			return fmt.Errorf("dependent task should wait for prerequisite: %#v", waiting.Task.Task)
		}
		claim, err := backend.ClaimReadyTask(ctx, caller, board.ClaimReadyTaskRequest{Channel: channel, Labels: []board.Label{{Key: "conformance", Value: labels["conformance"]}}, Lease: int64Pointer(300)})
		if err != nil { return err }
		if claim.Task == nil || claim.Claim == nil || claim.Task.ID != first.Task.ID { return fmt.Errorf("claim-ready returned an unexpected task: %#v", claim) }
		if claim.Claim.Epoch < 1 || claim.Claim.Token == "" { return fmt.Errorf("claim lacks fencing credentials: %#v", claim.Claim) }
		if strings.Contains(fmt.Sprintf("%#v", claim.Task), claim.Claim.Token) { return fmt.Errorf("claim token leaked into task view") }
		renewed, err := backend.RenewTask(ctx, caller, board.RenewTaskRequest{TaskTokenRequest: board.TaskTokenRequest{ID: first.Task.ID, Epoch: claim.Claim.Epoch, Token: claim.Claim.Token}, Lease: int64Pointer(300)})
		if err != nil { return err }
		if renewed.Until == "" { return fmt.Errorf("renewed task has no lease end") }
		wrong := claim.Claim
		wrong.Token += "x"
		if _, err := backend.CompleteTask(ctx, caller, board.CompleteTaskRequest{TaskTokenRequest: board.TaskTokenRequest{ID: first.Task.ID, Epoch: wrong.Epoch, Token: wrong.Token}}); !hasCode(err, "claim_lost") {
			return fmt.Errorf("wrong claim token error = %v, want claim_lost", err)
		}
		if _, err := backend.ReleaseTask(ctx, caller, board.TaskTokenRequest{ID: first.Task.ID, Epoch: claim.Claim.Epoch, Token: claim.Claim.Token}); err != nil { return err }
		next, err := backend.ClaimTask(ctx, caller, board.ClaimTaskRequest{ID: first.Task.ID, Lease: int64Pointer(300)})
		if err != nil { return err }
		if next.Claim.Epoch <= claim.Claim.Epoch { return fmt.Errorf("claim epoch did not advance: first=%d next=%d", claim.Claim.Epoch, next.Claim.Epoch) }
		completed, err := backend.CompleteTask(ctx, caller, board.CompleteTaskRequest{TaskTokenRequest: board.TaskTokenRequest{ID: first.Task.ID, Epoch: next.Claim.Epoch, Token: next.Claim.Token}, Result: stringPointer("conformance: done")})
		if err != nil { return err }
		if completed.Task.Task == nil || completed.Task.Task.State != board.TaskCompleted { return fmt.Errorf("task not completed: %#v", completed.Task.Task) }
		got, err := backend.Message(ctx, caller, board.ThreadQuery{ID: waiting.Task.ID})
		if err != nil { return err }
		if got.Message.Task == nil || got.Message.Task.State != board.TaskReady { return fmt.Errorf("dependent task was not readied: %#v", got.Message.Task) }
		listed, err := backend.Tasks(ctx, caller, board.TaskQuery{Filter: board.Filter{Channel: channel}, State: "all"})
		if err != nil { return err }
		found := false
		for _, task := range listed.Tasks { if task.Message.ID == first.Task.ID { found = true } }
		if !found { return fmt.Errorf("task list did not include created task") }

		batchID := "conformance-batch-" + labels["conformance"]
		batch := board.CreateTasksRequest{Channel: channel, ID: batchID, Tasks: []board.BatchTask{
			{Key: "first", Text: "conformance: batch prerequisite", Labels: labels, NoSync: true},
			{Key: "second", Text: "conformance: batch dependent", Labels: labels, NoSync: true, Needs: []board.TaskDependency{{Key: "first"}}},
		}}
		made, err := backend.CreateTasks(ctx, caller, batch)
		if err != nil { return err }
		if len(made) != 2 || made[0].ID == "" || made[1].ID == "" { return fmt.Errorf("batch did not return two task roots in order: %#v", made) }
		posted = append(posted, made[0].ID, made[1].ID)
		if made[1].Task == nil || made[1].Task.State != board.TaskWaiting || !reflect.DeepEqual(made[1].Task.Needs, []string{made[0].ID}) { return fmt.Errorf("batch dependency was not retained: %#v", made[1].Task) }
		repeated, err := backend.CreateTasks(ctx, caller, batch)
		if err != nil { return err }
		if len(repeated) != len(made) || repeated[0].ID != made[0].ID || repeated[1].ID != made[1].ID { return fmt.Errorf("batch retry made different tasks: first=%#v repeated=%#v", made, repeated) }
		foundBatch, err := backend.CreatedTasks(ctx, caller, board.CreatedTasksQuery{ID: batchID})
		if err != nil { return err }
		if len(foundBatch) != len(made) || foundBatch[0].ID != made[0].ID || foundBatch[1].ID != made[1].ID { return fmt.Errorf("batch lookup did not return original task roots: %#v", foundBatch) }
		return nil
	})

	optional("attachments", "no_files", func(st *testing.T) error {
		data := []byte("board conformance attachment")
		upload, err := backend.Upload(ctx, caller, board.UploadRequest{Data: data, Name: stringPointer("conformance.txt"), Type: stringPointer("text/plain")})
		if err != nil { return err }
		if upload.Attachment.ID == "" || upload.Attachment.Size != int64(len(data)) { return fmt.Errorf("invalid attachment record: %#v", upload.Attachment) }
		message := post(st, "conformance: attachment", "", nil, upload.Attachment.ID)
		file, err := backend.Attachment(ctx, caller, upload.Attachment.ID)
		if err != nil { return err }
		if !reflect.DeepEqual(file.Data, data) { return fmt.Errorf("downloaded attachment bytes differ") }
		read, err := backend.Message(ctx, caller, board.ThreadQuery{ID: message.ID})
		if err != nil { return err }
		if len(read.Message.Attachments) != 1 || read.Message.Attachments[0].ID != upload.Attachment.ID { return fmt.Errorf("message attachment metadata missing: %#v", read.Message.Attachments) }
		return nil
	})

	optional("schemas", "no_schemas", func(st *testing.T) error {
		definition := map[string]any{
			"type": "object", "additionalProperties": false,
			"required": []any{"run"},
			"properties": map[string]any{"run": map[string]any{"type": "string"}},
		}
		made, err := backend.CreateSchema(ctx, caller, board.SchemaRequest{Name: "conformance", Version: 1, Definition: definition})
		if err != nil { return err }
		if made.Schema.ID != "conformance@1" { return fmt.Errorf("invalid schema registration: %#v", made) }
		again, err := backend.CreateSchema(ctx, caller, board.SchemaRequest{Name: "conformance", Version: 1, Definition: definition})
		if err != nil { return err }
		if again.Created { return fmt.Errorf("same immutable schema version was reported as newly created") }
		read, err := backend.Schema(ctx, caller, "conformance@1")
		if err != nil { return err }
		if !reflect.DeepEqual(read.Definition, definition) { return fmt.Errorf("schema definition changed: %#v", read.Definition) }
		listed, err := backend.Schemas(ctx, caller)
		if err != nil { return err }
		found := false
		for _, schema := range listed { if schema.ID == "conformance@1" { found = true } }
		if !found { return fmt.Errorf("schema list omitted conformance@1") }
		return nil
	})

	optional("grants", "no_grants", func(st *testing.T) error {
		if _, err := backend.Grants(ctx, caller); err != nil { return err }
		if _, err := backend.Explain(ctx, caller, board.ExplainRequest{Channel: channel}); err != nil { return err }
		grant, err := backend.CreateGrant(ctx, caller, board.GrantRequest{
			Principals: []board.GrantPrincipal{{Kind: "project", Values: map[string]any{
				"project": "prj_conformance" + labels["conformance"],
				"environments": []string{"production"},
			}}},
			Can: map[string]board.GrantCapability{channel + "/": {Permissions: []board.Permission{board.PermissionRead}}},
		})
		if err != nil { return err }
		defer backend.RevokeGrant(ctx, caller, board.RevokeGrantRequest{ID: grant.ID})
		if grant.ID == "" { return fmt.Errorf("created grant has no ID") }
		if _, err := backend.Grants(ctx, caller); err != nil { return err }
		revoked, err := backend.RevokeGrant(ctx, caller, board.RevokeGrantRequest{ID: grant.ID})
		if err != nil { return err }
		if !revoked { return fmt.Errorf("new grant was not revoked") }
		return nil
	})
	check("watchers", func(st *testing.T) {
		result, err := backend.Watchers(ctx, caller)
		if err != nil { st.Fatalf("list watchers: %v", err) }
		if result.Watchers == nil { st.Fatalf("watchers response must be a list, got nil") }
	})
	check("sync", func(st *testing.T) {
		entries := discovery.Sync
		for _, entry := range entries {
			if entry.Key == "" || entry.Platform == "" { st.Fatalf("invalid discovery sync entry: %#v", entry) }
		}
		if len(entries) == 0 { st.Skip("board has no sync entries") }
	})

	report.OK = true
	for _, result := range report.Checks {
		if result.Status == "failed" { report.OK = false }
	}
	return report
}

func hasCode(err error, code string) bool {
	var apiErr *board.Error
	return errors.As(err, &apiErr) && apiErr.Code == code
}

func randomSuffix(t *testing.T) string {
	t.Helper()
	bytes := make([]byte, 6)
	if _, err := rand.Read(bytes); err != nil { t.Fatalf("generate conformance ID: %v", err) }
	return hex.EncodeToString(bytes)
}

func stringPointer(value string) *string { return &value }
func int64Pointer(value int64) *int64 { return &value }
