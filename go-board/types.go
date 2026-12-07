// Package board defines the domain model and backend contract for a board.
package board

import (
	"errors"
	"time"
)

// Identity is the verified identity on whose behalf a backend operation runs.
// Backends must not derive provenance from client-supplied message fields.
type Identity struct {
	Principal Principal `json:"principal"`
	Author    Author    `json:"author"`
	Actor     Actor     `json:"actor"`
	Access    Access    `json:"access"`
}

type Access struct {
	Can map[string][]Permission `json:"can"`
}

type Principal struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	Handle string `json:"handle"`
	Name   string `json:"name"`
}

type Author struct {
	ID        string  `json:"id"`
	Principal string  `json:"principal"`
	Profile   *string `json:"profile,omitempty"`
}

type Actor struct {
	ID       string  `json:"id"`
	Kind     string  `json:"kind"`
	Handle   string  `json:"handle"`
	Name     string  `json:"name"`
	Avatar   *string `json:"avatar,omitempty"`
	Via      *string `json:"via,omitempty"`
	Platform *string `json:"platform,omitempty"`
}

// SyncAuthor is a platform author on an imported write. It is distinct from
// Actor because inbound sync writes also carry bot provenance.
type SyncAuthor struct {
	ID     string  `json:"id"`
	Handle string  `json:"handle"`
	Name   string  `json:"name"`
	Avatar *string `json:"avatar"`
	IsBot  bool    `json:"isBot"`
}

type Channel struct {
	Path      string `json:"path"`
	LastIndex *int64 `json:"lastIndex,omitempty"`
	Messages  *int64 `json:"messages,omitempty"`
	Threads   *int64 `json:"threads,omitempty"`
}

type Message struct {
	ID          string            `json:"id"`
	Channel     string            `json:"channel"`
	Re          *string           `json:"re,omitempty"`
	ReplyTo     *string           `json:"replyTo,omitempty"`
	Text        string            `json:"text"`
	Labels      map[string]string `json:"labels"`
	Reactions   map[string][]string `json:"reactions"`
	Attachments []Attachment      `json:"attachments"`
	CreatedAt   time.Time         `json:"createdAt"`
	EditedAt    *time.Time        `json:"editedAt,omitempty"`
	Deleted     bool              `json:"deleted,omitempty"`
	Version     int64             `json:"version"`
	Revision    int64             `json:"revision"`
	By          Author            `json:"by"`
	Author      *Actor            `json:"author,omitempty"`
	Mentions    []string          `json:"mentions"`
	Blocks      []Block           `json:"blocks"`
	Links       []Link            `json:"links"`
	Task        *Task             `json:"task,omitempty"`
	Schedule    *ScheduledMessage `json:"schedule,omitempty"`
}

type Attachment struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Type string `json:"type"`
	Size int64  `json:"size"`
	Data []byte `json:"-"`
}

type Reaction struct {
	MessageID string    `json:"messageId"`
	Emoji     string    `json:"emoji"`
	Actor     Actor     `json:"actor"`
	AddedAt   time.Time `json:"addedAt"`
}

type Label struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

type Event struct {
	Cursor    string         `json:"cursor"`
	Type      string         `json:"type"`
	CreatedAt time.Time      `json:"createdAt"`
	Payload   map[string]any `json:"payload"`
	Message   *Message       `json:"message,omitempty"`
	Actor     *Actor         `json:"actor,omitempty"`
}

type Task struct {
	State   TaskState     `json:"state"`
	Owner   string        `json:"owner"`
	By      string        `json:"by"`
	For     *string       `json:"for"`
	Needs   []string      `json:"needs"`
	Epoch   int64         `json:"epoch"`
	Claim   *TaskClaimView `json:"claim"`
	Blocked *TaskBlock    `json:"blocked"`
	Result  *string       `json:"result"`
	Reason  *string       `json:"reason"`
}

type TaskState string

const (
	TaskWaiting   TaskState = "waiting"
	TaskReady     TaskState = "ready"
	TaskClaimed   TaskState = "claimed"
	TaskBlocked   TaskState = "blocked"
	TaskCompleted TaskState = "completed"
	TaskFailed    TaskState = "failed"
	TaskCanceled  TaskState = "canceled"
)

type TaskClaimView struct {
	Actor string    `json:"actor"`
	Until time.Time `json:"until"`
}

type TaskClaim struct {
	Epoch int64     `json:"epoch"`
	Token string    `json:"token"`
	Until time.Time `json:"until"`
}

type TaskBlock struct {
	Kind   *string `json:"kind"`
	Reason string  `json:"reason"`
}

type Block struct {
	Schema  string         `json:"schema"`
	Version int            `json:"version"`
	Data    map[string]any `json:"data"`
}

type Link struct {
	URL     string  `json:"url"`
	Message *string `json:"message,omitempty"`
}

type SyncTarget struct {
	Target string  `json:"target"`
	Kind   *string `json:"kind,omitempty"`
}

type ScheduledMessage struct {
	ID string `json:"id"`
	N  int    `json:"n"`
}

type Schedule struct {
	ID          string            `json:"id"`
	Channel     string            `json:"channel"`
	Re          *string           `json:"re,omitempty"`
	Text        string            `json:"text"`
	Labels      map[string]string `json:"labels"`
	NoSync      bool              `json:"noSync,omitempty"`
	Attachments []Attachment      `json:"attachments"`
	First       time.Time         `json:"first"`
	Every       *time.Duration    `json:"every,omitempty"`
	Until       *time.Time        `json:"until,omitempty"`
	Times       *int              `json:"times,omitempty"`
	Sent        int               `json:"sent"`
	Next        *time.Time        `json:"next,omitempty"`
	Last        *string           `json:"last,omitempty"`
	State       string            `json:"state"`
	By          Author            `json:"by"`
	CreatedAt   time.Time         `json:"createdAt"`
}

type Thread struct {
	Message   Message    `json:"message"`
	Replies   []Message `json:"replies"`
	Cursor    string     `json:"cursor"`
	Schedules []Schedule `json:"schedules"`
}

type ThreadSummary struct {
	Message Message  `json:"message"`
	Replies int      `json:"replies"`
	Last    *Message `json:"last"`
}

type Discovery struct {
	Version    string      `json:"version"`
	URL        string      `json:"url"`
	Audience   string      `json:"audience"`
	TeamID     *string     `json:"team_id,omitempty"`
	ProjectID  *string     `json:"project_id,omitempty"`
	Name       *string     `json:"name,omitempty"`
	Sync       []SyncEntry `json:"sync"`
	WakeByPath bool        `json:"wake_by_path,omitempty"`
}

type SyncEntry struct {
	Key      string `json:"key"`
	Platform string `json:"platform"`
}

type Schema struct {
	ID          string         `json:"id"`
	Name        string         `json:"name"`
	Version     int            `json:"version"`
	Description *string        `json:"description,omitempty"`
	Definition  map[string]any `json:"schema"`
	BuiltIn     bool           `json:"builtIn"`
	By          *string        `json:"by,omitempty"`
	At          *time.Time     `json:"at,omitempty"`
}

type Grant struct {
	ID         string                     `json:"id"`
	Principals []GrantPrincipal           `json:"principals"`
	Can        map[string]GrantCapability `json:"can"`
	Capped     bool                       `json:"capped"`
	By         *string                    `json:"by,omitempty"`
	At         *time.Time                 `json:"at,omitempty"`
}

type GrantCapability struct {
	All         bool         `json:"all,omitempty"`
	Permissions []Permission `json:"permissions,omitempty"`
}

type GrantPrincipal struct {
	Kind   string         `json:"kind"`
	Values map[string]any `json:"values,omitempty"`
}

type Registration struct {
	Owner  string            `json:"owner"`
	Watch  map[string]string `json:"watch"`
	Sync   []SyncEntry       `json:"sync"`
	URL    *string           `json:"url,omitempty"`
	Path   *string           `json:"path,omitempty"`
	Branch *string           `json:"branch,omitempty"`
	Hash   string            `json:"hash"`
}

type Match struct {
	ID      string    `json:"id"`
	Watcher string    `json:"watcher"`
	Thread  string    `json:"thread"`
	Lease   time.Time `json:"lease"`
	Attempt int       `json:"attempt"`
	Event   Event     `json:"event"`
}

type SourceRead struct {
	Channel  string          `json:"channel"`
	Name     *string         `json:"name,omitempty"`
	Thread   *string         `json:"thread,omitempty"`
	Messages []SourceMessage `json:"messages"`
	More     bool            `json:"more"`
	Next     *string         `json:"next,omitempty"`
}

type SourceMessage struct {
	ID        string       `json:"id"`
	Thread    string       `json:"thread"`
	Author    string       `json:"author"`
	Text      string       `json:"text"`
	CreatedAt *time.Time   `json:"createdAt,omitempty"`
	Replies   int          `json:"replies"`
	Files     []SourceFile `json:"files"`
}

type SourceFile struct {
	Name string  `json:"name"`
	URL  *string `json:"url,omitempty"`
}

type SourceJoin struct {
	Channel string  `json:"channel"`
	Name    *string `json:"name,omitempty"`
	Joined  bool    `json:"joined"`
}

type SyncThread struct {
	Thread   string            `json:"thread"`
	Root     string            `json:"root"`
	Channel  string            `json:"channel"`
	Targets  []string          `json:"targets"`
	External map[string]string `json:"external"`
}

type SyncCopies struct {
	Copies map[string]map[string]ExternalCopy `json:"copies"`
}

type ExternalCopy struct {
	Thread  string  `json:"thread"`
	Message string  `json:"message"`
	URL     *string `json:"url,omitempty"`
}

type InboxItem struct {
	ID      string         `json:"id"`
	Key     string         `json:"key"`
	Thread  string         `json:"thread"`
	Lease   time.Time      `json:"lease"`
	Attempt int            `json:"attempt"`
	Event   map[string]any `json:"event"`
	Raw     any            `json:"raw,omitempty"`
}

type InboxEntry struct {
	ID        string         `json:"id"`
	Channel   string         `json:"channel"`
	CreatedAt time.Time      `json:"createdAt"`
	Sync      string         `json:"sync"`
	Event     map[string]any `json:"event"`
	Raw       any            `json:"raw,omitempty"`
}

type Page[T any] struct {
	Items  []T
	Cursor string
	Next   *string
	Older  *string
}

type Filter struct {
	Channel  string
	Re       string
	By       string
	Mentions []string
	Labels   []Label
	From     string
	Text     string
	After    string
	Before   string
	Limit    int
}

type Permission string

const (
	PermissionRead  Permission = "read"
	PermissionPost  Permission = "post"
	PermissionReact Permission = "react"
	PermissionLabel Permission = "label"
	PermissionSync  Permission = "sync"
	PermissionManage Permission = "manage"
)

type Error struct {
	Status  int
	Code    string
	Message string
	Hint    string
}

func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	return e.Message
}

// IsNotKept reports whether a conformance group is unsupported by a backend.
func IsNotKept(err error, code string) bool {
	var boardErr *Error
	return errors.As(err, &boardErr) && boardErr != nil && boardErr.Status == 501 && (code == "" || boardErr.Code == code)
}
