// Package sqlite implements board.Backend with modernc.org/sqlite.
package sqlite

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	board "github.com/vercel/board/go-board"
	_ "modernc.org/sqlite"
)

var memoryID atomic.Uint64

// Backend is a transactional SQLite board. All reads and writes are safe for
// concurrent callers; writes are serialized by SQLite transactions.
type Backend struct {
	db  *sql.DB
	now func() time.Time
}

// Open opens a file-backed database. Pass :memory: for a private in-memory
// database; OpenMemory is a convenience alias for that mode.
func Open(path string) (*Backend, error) {
	if path == "" {
		return nil, fmt.Errorf("sqlite: database path is empty")
	}
	dsn := path
	if path == ":memory:" {
		dsn = fmt.Sprintf("file:board-memory-%d?mode=memory&cache=shared&_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)&_txlock=immediate", memoryID.Add(1))
	} else {
		absolute, err := filepath.Abs(path)
		if err != nil {
			return nil, fmt.Errorf("sqlite: resolve database path: %w", err)
		}
		if err := os.MkdirAll(filepath.Dir(absolute), 0o755); err != nil {
			return nil, fmt.Errorf("sqlite: create database directory: %w", err)
		}
		dsn = (&url.URL{Scheme: "file", Path: filepath.ToSlash(absolute)}).String() + "?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)&_txlock=immediate"
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("sqlite: open database: %w", err)
	}
	// One connection makes plain :memory: semantics unambiguous and serializes
	// local transactions. SQLite itself still provides atomicity across processes.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	b := &Backend{db: db, now: func() time.Time { return time.Now().UTC() }}
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("sqlite: connect: %w", err)
	}
	if err := b.migrate(context.Background()); err != nil {
		db.Close()
		return nil, err
	}
	return b, nil
}

// OpenMemory opens a new isolated in-memory board.
func OpenMemory() (*Backend, error) { return Open(":memory:") }

// Close closes the database handle.
func (b *Backend) Close() error { return b.db.Close() }

func (b *Backend) migrate(ctx context.Context) error {
	const schema = `
CREATE TABLE IF NOT EXISTS channels (
  path TEXT PRIMARY KEY
);
CREATE TABLE IF NOT EXISTS events (
  seq INTEGER PRIMARY KEY AUTOINCREMENT,
  type TEXT NOT NULL,
  created_at TEXT NOT NULL,
  data BLOB NOT NULL
);
CREATE TABLE IF NOT EXISTS messages (
  id TEXT PRIMARY KEY,
  seq INTEGER NOT NULL UNIQUE,
  channel TEXT NOT NULL,
  root TEXT NOT NULL,
  re TEXT,
  deleted INTEGER NOT NULL DEFAULT 0,
  client_id TEXT UNIQUE,
  data BLOB NOT NULL,
  FOREIGN KEY(channel) REFERENCES channels(path)
);
CREATE INDEX IF NOT EXISTS messages_channel_seq ON messages(channel, seq);
CREATE INDEX IF NOT EXISTS messages_root_seq ON messages(root, seq);
CREATE TABLE IF NOT EXISTS attachments (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  type TEXT NOT NULL,
  size INTEGER NOT NULL,
  data BLOB NOT NULL,
  uploader TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS tasks (
  id TEXT PRIMARY KEY REFERENCES messages(id),
  state TEXT NOT NULL,
  owner TEXT NOT NULL,
  actor TEXT NOT NULL,
  assigned_to TEXT,
  needs BLOB NOT NULL,
  epoch INTEGER NOT NULL DEFAULT 0,
  claim_token_hash TEXT,
  claim_actor TEXT,
  claim_until TEXT,
  blocked_kind TEXT,
  blocked_reason TEXT,
  result TEXT,
  reason TEXT
);
CREATE INDEX IF NOT EXISTS tasks_state ON tasks(state, id);
CREATE TABLE IF NOT EXISTS schedules (
  id TEXT PRIMARY KEY,
  channel TEXT NOT NULL,
  root TEXT,
  state TEXT NOT NULL,
  data BLOB NOT NULL
);
CREATE TABLE IF NOT EXISTS schemas (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  version INTEGER NOT NULL,
  data BLOB NOT NULL
);
CREATE TABLE IF NOT EXISTS grants (
  id TEXT PRIMARY KEY,
  data BLOB NOT NULL
);
CREATE TABLE IF NOT EXISTS watchers (
  owner TEXT PRIMARY KEY,
  data BLOB NOT NULL
);
CREATE TABLE IF NOT EXISTS inbox (
  key TEXT NOT NULL,
  id TEXT NOT NULL,
  thread TEXT NOT NULL,
  event BLOB NOT NULL,
  raw BLOB,
  attempt INTEGER NOT NULL DEFAULT 0,
  lease TEXT,
  PRIMARY KEY(key, id)
);
`
	if _, err := b.db.ExecContext(ctx, schema); err != nil {
		return fmt.Errorf("sqlite: migrate: %w", err)
	}
	return nil
}

func apiError(status int, code, message string) error {
	return &board.Error{Status: status, Code: code, Message: message}
}

func notFound(code, message string) error { return apiError(404, code, message) }
func conflict(code, message string) error { return apiError(409, code, message) }
func badRequest(code, message string) error { return apiError(400, code, message) }
func unsupported(code, message string) error { return apiError(501, code, message) }

func marshal(value any) ([]byte, error) { return json.Marshal(value) }
func unmarshal(data []byte, value any) error { return json.Unmarshal(data, value) }

func (b *Backend) tx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := b.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

func (b *Backend) head(ctx context.Context, q interface{ QueryRowContext(context.Context, string, ...any) *sql.Row }) (string, error) {
	var seq int64
	err := q.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq), 0) FROM events`).Scan(&seq)
	return strconv.FormatInt(seq, 10), err
}

func (b *Backend) addEvent(tx *sql.Tx, typ string, message *board.Message, payload map[string]any) (board.Event, error) {
	created := b.now()
	event := board.Event{Type: typ, CreatedAt: created, Payload: payload, Message: message}
	data, err := marshal(event)
	if err != nil { return board.Event{}, err }
	result, err := tx.Exec(`INSERT INTO events(type, created_at, data) VALUES(?, ?, ?)`, typ, created.Format(time.RFC3339Nano), data)
	if err != nil { return board.Event{}, err }
	seq, err := result.LastInsertId()
	if err != nil { return board.Event{}, err }
	event.Cursor = strconv.FormatInt(seq, 10)
	data, err = marshal(event)
	if err != nil { return board.Event{}, err }
	if _, err := tx.Exec(`UPDATE events SET data=? WHERE seq=?`, data, seq); err != nil { return board.Event{}, err }
	return event, nil
}

func (b *Backend) saveMessage(tx *sql.Tx, message board.Message, seq int64, clientID string) error {
	data, err := marshal(message)
	if err != nil { return err }
	var re any
	if message.Re != nil { re = *message.Re }
	_, err = tx.Exec(`INSERT INTO messages(id, seq, channel, root, re, deleted, client_id, data)
VALUES(?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET channel=excluded.channel, root=excluded.root, re=excluded.re,
deleted=excluded.deleted, data=excluded.data`, message.ID, seq, message.Channel, rootID(message), re, message.Deleted, nullableString(clientID), data)
	return err
}

func rootID(message board.Message) string {
	if message.Re == nil { return message.ID }
	return *message.Re
}

func nullableString(value string) any {
	if value == "" { return nil }
	return value
}

func (b *Backend) loadMessage(ctx context.Context, q interface{ QueryRowContext(context.Context, string, ...any) *sql.Row }, id string) (board.Message, int64, error) {
	var raw []byte
	var seq int64
	err := q.QueryRowContext(ctx, `SELECT data, seq FROM messages WHERE id=?`, id).Scan(&raw, &seq)
	if errors.Is(err, sql.ErrNoRows) { return board.Message{}, 0, notFound("message_not_found", "message not found") }
	if err != nil { return board.Message{}, 0, err }
	var message board.Message
	if err := unmarshal(raw, &message); err != nil { return board.Message{}, 0, err }
	return message, seq, nil
}

func (b *Backend) cursor(ctx context.Context) (string, error) { return b.head(ctx, b.db) }

func parseCursor(value string) (int64, error) {
	if value == "" { return 0, nil }
	seq, err := strconv.ParseInt(value, 10, 64)
	if err != nil || seq < 0 { return 0, badRequest("invalid_cursor", "invalid cursor") }
	return seq, nil
}

func (b *Backend) ensureChannel(tx *sql.Tx, path string) error {
	if path == "" { return badRequest("invalid_request", "channel is required") }
	_, err := tx.Exec(`INSERT INTO channels(path) VALUES(?) ON CONFLICT(path) DO NOTHING`, path)
	return err
}

func fillIdentity(message *board.Message, caller board.Caller) {
	message.By = caller.Identity.Author
	if message.By.ID == "" { message.By.ID = caller.Identity.Actor.ID }
	if message.By.Principal == "" { message.By.Principal = caller.Identity.Principal.ID }
	if message.By.Profile == nil { message.By.Profile = caller.Identity.Author.Profile }
	actor := caller.Identity.Actor
	if actor.ID != "" { message.Author = &actor }
}

func (b *Backend) postTx(ctx context.Context, tx *sql.Tx, caller board.Caller, request board.PostRequest) (board.Message, error) {
	if request.ID != "" {
		var existing string
		err := tx.QueryRowContext(ctx, `SELECT id FROM messages WHERE client_id=?`, request.ID).Scan(&existing)
		if err == nil {
			message, _, readErr := b.loadMessage(ctx, tx, existing)
			return message, readErr
		}
		if !errors.Is(err, sql.ErrNoRows) { return board.Message{}, err }
	}
	if request.Re == nil && request.Channel == "" { return board.Message{}, badRequest("invalid_request", "channel is required") }
	message := board.Message{Channel: request.Channel, Text: request.Text, Labels: cloneLabels(request.Labels),
		Reactions: map[string][]string{}, Attachments: []board.Attachment{}, CreatedAt: b.now(), Version: 1, Revision: 1,
		Mentions: []string{}, Blocks: []board.Block{}, Links: []board.Link{}}
	fillIdentity(&message, caller)
	if request.Re != nil {
		target, _, err := b.loadMessage(ctx, tx, *request.Re)
		if err != nil { return board.Message{}, err }
		if target.Deleted { return board.Message{}, notFound("message_not_found", "message not found") }
		root := rootID(target)
		message.Channel = target.Channel
		message.Re = &root
		if target.ID != root { replyTo := target.ID; message.ReplyTo = &replyTo }
	} else if err := b.ensureChannel(tx, request.Channel); err != nil { return board.Message{}, err }
	for key, value := range message.Labels {
		if strings.HasPrefix(key, "board.") { return board.Message{}, badRequest("reserved_label", "labels under board. are reserved") }
		_ = value
	}
	for _, id := range request.Attachments {
		attachment, err := b.attachmentTx(ctx, tx, id)
		if err != nil { return board.Message{}, err }
		message.Attachments = append(message.Attachments, attachment)
	}
	if request.Re == nil { message.Re = nil }
	message.ID = "pending"
	event, err := b.addEvent(tx, "message.posted", &message, map[string]any{"id": message.ID})
	if err != nil { return board.Message{}, err }
	message.ID = event.Cursor
	if message.Re != nil && *message.Re == "" { return board.Message{}, badRequest("invalid_request", "reply target is invalid") }
	if err := b.saveMessage(tx, message, mustInt(event.Cursor), request.ID); err != nil { return board.Message{}, err }
	event.Message = &message
	event.Payload["id"] = message.ID
	data, err := marshal(event)
	if err != nil { return board.Message{}, err }
	if _, err := tx.Exec(`UPDATE events SET data=? WHERE seq=?`, data, mustInt(event.Cursor)); err != nil { return board.Message{}, err }
	return message, nil
}

func cloneLabels(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for key, value := range in { out[key] = value }
	return out
}

func mustInt(value string) int64 { n, _ := strconv.ParseInt(value, 10, 64); return n }

func (b *Backend) attachmentTx(ctx context.Context, q interface{ QueryRowContext(context.Context, string, ...any) *sql.Row }, id string) (board.Attachment, error) {
	var attachment board.Attachment
	err := q.QueryRowContext(ctx, `SELECT id, name, type, size FROM attachments WHERE id=?`, id).Scan(&attachment.ID, &attachment.Name, &attachment.Type, &attachment.Size)
	if errors.Is(err, sql.ErrNoRows) { return board.Attachment{}, badRequest("attachment_not_found", "attachment not found") }
	return attachment, err
}

func (b *Backend) thread(ctx context.Context, q interface{ QueryRowContext(context.Context, string, ...any) *sql.Row }, id string, after string, limit int) (board.Thread, error) {
	root, rootSeq, err := b.loadMessage(ctx, q, id)
	if err != nil { return board.Thread{}, err }
	rootID := rootID(root)
	root, _, err = b.loadMessage(ctx, q, rootID)
	if err != nil { return board.Thread{}, err }
	thread := board.Thread{Message: root, Replies: []board.Message{}, Schedules: []board.Schedule{}}
	afterSeq, err := parseCursor(after)
	if err != nil { return board.Thread{}, err }
	rows, err := q.(interface{ QueryContext(context.Context, string, ...any) (*sql.Rows, error) }).QueryContext(ctx,
		`SELECT data FROM messages WHERE root=? AND id<>? AND seq>? ORDER BY seq ASC`, rootID, rootID, afterSeq)
	if err != nil { return board.Thread{}, err }
	defer rows.Close()
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil { return board.Thread{}, err }
		var reply board.Message
		if err := unmarshal(raw, &reply); err != nil { return board.Thread{}, err }
		thread.Replies = append(thread.Replies, reply)
	}
	if err := rows.Err(); err != nil { return board.Thread{}, err }
	if err := rows.Close(); err != nil { return board.Thread{}, err }
	if limit > 0 && len(thread.Replies) > limit { thread.Replies = thread.Replies[len(thread.Replies)-limit:] }
	if rootSeq > 0 { thread.Cursor = strconv.FormatInt(rootSeq, 10) }
	thread.Cursor, err = b.cursor(ctx)
	return thread, err
}

func taskFromRow(ctx context.Context, q interface{ QueryRowContext(context.Context, string, ...any) *sql.Row }, id string) (*board.Task, error) {
	var state string
	var owner, actor, assigned, needsRaw, tokenHash, claimActor, claimUntil sql.NullString
	var epoch int64
	var blockedKind, blockedReason, result, reason sql.NullString
	err := q.QueryRowContext(ctx, `SELECT state, owner, actor, assigned_to, needs, epoch, claim_token_hash, claim_actor, claim_until, blocked_kind, blocked_reason, result, reason FROM tasks WHERE id=?`, id).Scan(
		&state, &owner, &actor, &assigned, &needsRaw, &epoch, &tokenHash, &claimActor, &claimUntil, &blockedKind, &blockedReason, &result, &reason)
	if errors.Is(err, sql.ErrNoRows) { return nil, nil }
	if err != nil { return nil, err }
	var needs []string
	if err := unmarshal([]byte(needsRaw.String), &needs); err != nil { return nil, err }
	task := &board.Task{State: board.TaskState(state), Owner: owner.String, By: actor.String, Needs: needs, Epoch: epoch}
	if assigned.Valid { task.For = &assigned.String }
	if claimActor.Valid && claimUntil.Valid {
		until, err := time.Parse(time.RFC3339Nano, claimUntil.String)
		if err != nil { return nil, err }
		task.Claim = &board.TaskClaimView{Actor: claimActor.String, Until: until}
	}
	if blockedReason.Valid { task.Blocked = &board.TaskBlock{Kind: optionalString(blockedKind), Reason: blockedReason.String} }
	if result.Valid { task.Result = &result.String }
	if reason.Valid { task.Reason = &reason.String }
	return task, nil
}

func optionalString(value sql.NullString) *string { if !value.Valid { return nil }; return &value.String }

func (b *Backend) updateTaskView(ctx context.Context, tx *sql.Tx, id string) (board.Message, error) {
	message, seq, err := b.loadMessage(ctx, tx, id)
	if err != nil { return board.Message{}, err }
	task, err := taskFromRow(ctx, tx, id)
	if err != nil { return board.Message{}, err }
	message.Task = task
	if message.Labels == nil { message.Labels = map[string]string{} }
	if task != nil { message.Labels["board.task"] = string(task.State) }
	message.Version++
	if err := b.saveMessage(tx, message, seq, ""); err != nil { return board.Message{}, err }
	return message, nil
}

func (b *Backend) Discovery(ctx context.Context, caller board.Caller) (board.Discovery, error) {
	return board.Discovery{Version: "1", URL: "sqlite://local", Audience: "board", Sync: []board.SyncEntry{}}, nil
}

func (b *Backend) Me(ctx context.Context, caller board.Caller) (board.Me, error) {
	identity := caller.Identity
	if identity.Principal.ID == "" { identity.Principal = board.Principal{ID: "board:client", Kind: "deployment", Handle: "board:client", Name: "board client"} }
	if identity.Actor.ID == "" { identity.Actor = board.Actor{ID: identity.Principal.ID, Kind: "deployment", Handle: identity.Principal.Handle, Name: identity.Principal.Name} }
	return board.Me{Actor: identity.Actor.ID, Principal: identity.Principal.ID, Kind: identity.Actor.Kind, Handle: identity.Actor.Handle, Name: identity.Actor.Name, Avatar: identity.Actor.Avatar, Profile: identity.Author.Profile, Can: map[string][]board.Permission{"*": {board.PermissionRead, board.PermissionPost, board.PermissionReact, board.PermissionLabel, board.PermissionSync, board.PermissionManage}}}, nil
}

func (b *Backend) Channels(ctx context.Context, caller board.Caller, query board.ChannelsQuery) (board.ChannelsResult, error) {
	rows, err := b.db.QueryContext(ctx, `SELECT path FROM channels WHERE (?='' OR path LIKE ?) AND path>? ORDER BY path LIMIT ?`, query.Prefix, query.Prefix+"%", query.After, positiveLimit(query.Limit, 100))
	if err != nil { return board.ChannelsResult{}, err }
	defer rows.Close()
	result := board.ChannelsResult{Channels: []board.Channel{}}
	for rows.Next() { var path string; if err := rows.Scan(&path); err != nil { return result, err }; result.Channels = append(result.Channels, board.Channel{Path:path}) }
	if err := rows.Err(); err != nil { return result, err }
	if err := rows.Close(); err != nil { return result, err }
	result.Cursor, err = b.cursor(ctx)
	if len(result.Channels) == positiveLimit(query.Limit, 100) { next := result.Channels[len(result.Channels)-1].Path; result.Next = &next }
	return result, err
}

func positiveLimit(value, fallback int) int { if value <= 0 { return fallback }; return value }

func (b *Backend) CreateChannel(ctx context.Context, caller board.Caller, request board.CreateChannelRequest) (board.CreateChannelResult, error) {
	created := false
	err := b.tx(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `INSERT INTO channels(path) VALUES(?) ON CONFLICT(path) DO NOTHING`, request.Path)
		if err != nil { return err }
		count, _ := result.RowsAffected()
		created = count > 0
		return nil
	})
	return board.CreateChannelResult{Channel: board.Channel{Path:request.Path}, Created:created}, err
}

func (b *Backend) Actors(ctx context.Context, caller board.Caller, query board.ActorsQuery) ([]board.Actor, string, error) {
	actor := caller.Identity.Actor
	if actor.ID == "" {
		me, _ := b.Me(ctx, caller)
		actor = board.Actor{ID:me.Actor, Kind:me.Kind, Handle:me.Handle, Name:me.Name, Avatar:me.Avatar}
	}
	if len(query.IDs) > 0 {
		for _, id := range query.IDs { if id == actor.ID { cursor, err := b.cursor(ctx); return []board.Actor{actor}, cursor, err } }
		return []board.Actor{}, "0", nil
	}
	cursor, err := b.cursor(ctx)
	return []board.Actor{actor}, cursor, err
}

func (b *Backend) ChannelMessages(ctx context.Context, caller board.Caller, query board.ChannelMessagesQuery) (board.MessagesResult, error) {
	after, err := parseCursor(query.After)
	if err != nil { return board.MessagesResult{}, err }
	limit := positiveLimit(query.Limit, 100)
	rows, err := b.db.QueryContext(ctx, `SELECT data FROM messages WHERE channel=? AND seq>? ORDER BY seq ASC LIMIT ?`, query.Channel, after, limit)
	if err != nil { return board.MessagesResult{}, err }
	defer rows.Close()
	result := board.MessagesResult{Messages: []board.Message{}}
	for rows.Next() { var raw []byte; if err := rows.Scan(&raw); err != nil { return result, err }; var message board.Message; if err := unmarshal(raw, &message); err != nil { return result, err }; if !message.Deleted { result.Messages = append(result.Messages, message) } }
	if err := rows.Err(); err != nil { return result, err }
	if err := rows.Close(); err != nil { return result, err }
	result.Cursor, err = b.cursor(ctx)
	return result, err
}

func (b *Backend) Message(ctx context.Context, caller board.Caller, query board.ThreadQuery) (board.Thread, error) {
	return b.thread(ctx, b.db, query.ID, query.After, query.Limit)
}

func (b *Backend) Post(ctx context.Context, caller board.Caller, request board.PostRequest) (board.Message, error) {
	var message board.Message
	err := b.tx(ctx, func(tx *sql.Tx) error { var err error; message, err = b.postTx(ctx, tx, caller, request); return err })
	return message, err
}

func (b *Backend) Posted(ctx context.Context, caller board.Caller, id string) (board.PostedResult, error) {
	var messageID string
	err := b.db.QueryRowContext(ctx, `SELECT id FROM messages WHERE client_id=?`, id).Scan(&messageID)
	if errors.Is(err, sql.ErrNoRows) { return board.PostedResult{}, notFound("post_not_found", "post not found") }
	if err != nil { return board.PostedResult{}, err }
	message, _, err := b.loadMessage(ctx, b.db, messageID)
	return board.PostedResult{Message:message}, err
}

func (b *Backend) saveEventMessage(tx *sql.Tx, typ string, message board.Message, payload map[string]any) error {
	event, err := b.addEvent(tx, typ, &message, payload)
	if err != nil { return err }
	data, err := marshal(event)
	if err != nil { return err }
	_, err = tx.Exec(`UPDATE events SET data=? WHERE seq=?`, data, mustInt(event.Cursor))
	return err
}

func (b *Backend) Edit(ctx context.Context, caller board.Caller, request board.EditRequest) (board.WriteResult, error) {
	err := b.tx(ctx, func(tx *sql.Tx) error {
		message, seq, err := b.loadMessage(ctx, tx, request.ID)
		if err != nil { return err }
		if request.Revision != nil && *request.Revision != message.Revision { return conflict("revision_conflict", "message revision changed") }
		message.Text = request.Text
		message.EditedAt = timePointer(b.now())
		message.Revision++
		message.Version++
		if err := b.saveMessage(tx, message, seq, ""); err != nil { return err }
		return b.saveEventMessage(tx, "message.edited", message, map[string]any{"id":message.ID, "text":message.Text})
	})
	return board.WriteResult{OK:err==nil}, err
}

func (b *Backend) Delete(ctx context.Context, caller board.Caller, request board.DeleteRequest) (board.WriteResult, error) {
	err := b.tx(ctx, func(tx *sql.Tx) error {
		message, seq, err := b.loadMessage(ctx, tx, request.ID)
		if err != nil { return err }
		if request.Revision != nil && *request.Revision != message.Revision { return conflict("revision_conflict", "message revision changed") }
		if message.Deleted { return nil }
		message.Deleted = true
		message.Text = ""
		message.Labels = map[string]string{}
		message.Attachments = []board.Attachment{}
		message.Revision++
		message.Version++
		if err := b.saveMessage(tx, message, seq, ""); err != nil { return err }
		if message.Re == nil {
			_, _ = tx.ExecContext(ctx, `UPDATE tasks SET state='canceled', reason='deleted', claim_token_hash=NULL, claim_until=NULL WHERE id=? AND state<>'completed'`, message.ID)
		}
		return b.saveEventMessage(tx, "message.deleted", message, map[string]any{"id":message.ID})
	})
	return board.WriteResult{OK:err==nil}, err
}

func (b *Backend) React(ctx context.Context, caller board.Caller, request board.ReactionRequest) (board.WriteResult, error) {
	err := b.tx(ctx, func(tx *sql.Tx) error {
		message, seq, err := b.loadMessage(ctx, tx, request.ID); if err != nil { return err }
		actors := message.Reactions[request.Emoji]
		actor := caller.Identity.Actor.ID
		if actor == "" { actor = caller.Identity.Principal.ID }
		if request.Remove { actors = removeString(actors, actor) } else if !contains(actors, actor) { actors = append(actors, actor) }
		if len(actors)==0 { delete(message.Reactions, request.Emoji) } else { message.Reactions[request.Emoji]=actors }
		message.Version++
		if err := b.saveMessage(tx, message, seq, ""); err != nil { return err }
		return b.saveEventMessage(tx, "reactions.changed", message, map[string]any{"id":message.ID, "emoji":request.Emoji, "remove":request.Remove})
	})
	return board.WriteResult{OK:err==nil}, err
}

func (b *Backend) Label(ctx context.Context, caller board.Caller, request board.LabelRequest) (board.WriteResult, error) {
	err := b.tx(ctx, func(tx *sql.Tx) error {
		message, seq, err := b.loadMessage(ctx, tx, request.ID); if err != nil { return err }
		for key, expected := range request.If { actual, exists := message.Labels[key]; if expected==nil && exists || expected!=nil && (!exists || actual!=*expected) { return conflict("label_conflict", "label values changed") } }
		if message.Labels==nil { message.Labels=map[string]string{} }
		for key, value := range request.Set { if strings.HasPrefix(key,"board.") { return badRequest("reserved_label", "labels under board. are reserved") }; message.Labels[key]=value }
		for _, key := range request.Unset { if strings.HasPrefix(key,"board.") { return badRequest("reserved_label", "labels under board. are reserved") }; delete(message.Labels,key) }
		message.Version++
		if err:=b.saveMessage(tx,message,seq,""); err!=nil{return err}
		return b.saveEventMessage(tx,"labels.changed",message,map[string]any{"id":message.ID,"set":request.Set,"unset":request.Unset})
	})
	return board.WriteResult{OK:err==nil},err
}

func removeString(values []string, target string) []string { out:=values[:0]; for _, value:=range values { if value!=target { out=append(out,value) } }; return out }
func contains(values []string, target string) bool { for _, value:=range values { if value==target{return true} }; return false }
func timePointer(value time.Time) *time.Time { return &value }

func (b *Backend) Threads(ctx context.Context, caller board.Caller, query board.ThreadsQuery) (board.ThreadsResult, error) {
	rows, err := b.db.QueryContext(ctx, `SELECT data FROM messages WHERE re IS NULL ORDER BY seq DESC`)
	if err != nil { return board.ThreadsResult{}, err }
	messages := []board.Message{}
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil { rows.Close(); return board.ThreadsResult{}, err }
		var message board.Message
		if err := unmarshal(raw, &message); err != nil { rows.Close(); return board.ThreadsResult{}, err }
		if !message.Deleted && matches(message, query.Filter) { messages = append(messages, message) }
	}
	if err := rows.Err(); err != nil { rows.Close(); return board.ThreadsResult{}, err }
	if err := rows.Close(); err != nil { return board.ThreadsResult{}, err }
	result := board.ThreadsResult{Threads: []board.ThreadSummary{}}
	for _, message := range messages {
		thread, err := b.thread(ctx, b.db, board.ThreadQuery{ID: message.ID})
		if err != nil { return result, err }
		var last *board.Message
		if len(thread.Replies) > 0 { copy := thread.Replies[len(thread.Replies)-1]; last = &copy }
		result.Threads = append(result.Threads, board.ThreadSummary{Message: message, Replies: len(thread.Replies), Last: last})
	}
	limit := positiveLimit(query.Limit, 100)
	if len(result.Threads) > limit { result.Threads = result.Threads[:limit] }
	result.Cursor, err = b.cursor(ctx)
	return result, err
}

func matches(message board.Message, filter board.Filter) bool {
	if filter.Channel!="" && message.Channel!=filter.Channel && !(strings.HasSuffix(filter.Channel,"/")&&strings.HasPrefix(message.Channel,filter.Channel)){return false}
	if filter.By!="" && message.By.ID!=filter.By && message.By.Principal!=filter.By{return false}
	if filter.Text!="" && !strings.Contains(strings.ToLower(message.Text),strings.ToLower(filter.Text)){return false}
	for _,label:=range filter.Labels { value,ok:=message.Labels[label.Key];if !ok||label.Value!=""&&value!=label.Value{return false} }
	return true
}

// The SQLite backend intentionally does not run platform sync or remote source
// adapters. Those protocol methods still exist and return explicit empty state
// or a stable not-synced error rather than bypassing the contract.
var _ board.Backend = (*Backend)(nil)
