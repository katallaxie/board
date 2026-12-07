package board

import "context"

// Caller is the board-verified caller for an operation. Self is non-empty for
// in-process board code; backends must not treat client-supplied claims as verified.
type Caller struct {
	Identity Identity
	Origin   string
	Self     string
	Profile  *string
}

type Me struct {
	Actor, Principal, Kind, Handle, Name string
	Avatar, Profile, ExpiresAt           *string
	Can                                 map[string][]Permission
}

type ChannelsQuery struct { Prefix, After string; Limit int }
type ChannelMessagesQuery struct { Channel, After string; Limit int }
type ThreadQuery struct { ID, After string; Limit int }
type ThreadsQuery struct { Filter; Latest bool }
type ActorsQuery struct { IDs []string }
type ChannelsResult struct { Channels []Channel; Cursor string; Next *string }
type MessagesResult struct { Messages []Message; Cursor string }
type ThreadsResult struct { Threads []ThreadSummary; Cursor string; Older *string; Scanned *int }
type CreateChannelRequest struct { Path string }
type CreateChannelResult struct { Channel Channel; Created bool }
type PostRequest struct {
	Channel string
	Re *string
	Text string
	Labels map[string]string
	Attachments []string
	Sync []SyncTarget
	NoSync bool
	ID string
	After string
}
type WriteResult struct { OK bool }
type PostedResult struct { Message Message }
type EditRequest struct { ID, Text string; Revision *int64 }
type DeleteRequest struct { ID string; Revision *int64 }
type ReactionRequest struct { ID, Emoji string; Remove bool }
type LabelRequest struct { ID string; Set map[string]string; Unset []string; If map[string]*string }
type ScheduleRequest struct {
	Channel string
	Re *string
	Text string
	Labels map[string]string
	NoSync bool
	Attachments []string
	In *int64
	At *string
	Every *int64
	Until *string
	For *int64
	Times *int
}
type SchedulesQuery struct { Re, Channel, By string; All bool }
type CancelScheduleResult struct { Schedule Schedule; Canceled bool }
type TaskQuery struct { Filter; State string; Owner, For, Needs string; Latest bool }
type CreateTaskRequest struct { Channel string; Re *string; Text string; Labels map[string]string; NoSync bool; Attachments []string; Needs []string; For *string; Claim bool; Lease *int64; ID string }
type BatchTask struct { Key, Text string; Labels map[string]string; NoSync bool; Attachments []string; Needs []TaskDependency; For *string }
type TaskDependency struct { ID, Key string }
type CreateTasksRequest struct { Channel string; Tasks []BatchTask; ID, Request string }
type CreatedTasksQuery struct { ID, Request string }
type ClaimReadyTaskRequest struct { Channel string; Labels []Label; From []string; Lease, Wait *int64 }
type ClaimTaskRequest struct { ID string; Lease *int64 }
type TaskTokenRequest struct { ID string; Epoch int64; Token string }
type RenewTaskRequest struct { TaskTokenRequest; Lease *int64 }
type CompleteTaskRequest struct { TaskTokenRequest; Result *string }
type FailTaskRequest struct { TaskTokenRequest; Reason string }
type BlockTaskRequest struct { ID, Reason string; Kind *string; Epoch *int64; Token *string }
type AssignTaskRequest struct { ID string; For *string }
type NeedsTaskRequest struct { ID string; Needs []string }
type CancelTaskRequest struct { ID, Reason string }
type ClaimResult struct { Task Message; Claim TaskClaim }
type OptionalClaimResult struct { Task *Message; Claim *TaskClaim }
type TasksResult struct { Tasks []ThreadSummary; Cursor string }
type TaskResult struct { Task Message; Claim *TaskClaim }
type RenewTaskResult struct { Task Message; Until string }
type PrincipalInput struct { Kind string; Values map[string]any }
type GrantRequest struct { Principals []GrantPrincipal; Can map[string]GrantCapability; LockMeOut bool }
type CreateGrantsRequest struct { Grants []GrantRequest; LockMeOut bool }
type UpdateGrantRequest struct { ID string; Add, Remove []GrantPrincipal; Can map[string]GrantCapability; LockMeOut bool }
type ExplainRequest struct { Channel string; Principal *PrincipalInput }
type ExplainResult struct { Channel, Pattern, Level, Capped string; Over []string; Grants []Grant; Can []Permission }
type RevokeGrantRequest struct { ID string; LockMeOut bool }
type SchemaRequest struct { Name string; Version int; Description *string; Definition map[string]any }
type SchemaResult struct { Schema Schema; Created bool }
type UploadRequest struct { Data []byte; Name, Type *string }
type UploadResult struct { Attachment Attachment }
type AttachmentResult struct { Attachment Attachment; Data []byte }
type UploadStartRequest struct { Name, Type string; Size int64; SHA256 string }
type UploadTicket struct { ID, URL string; Headers map[string]string; ExpiresAt string }
type RegisterRequest struct { URL, Path, Branch *string; Watch map[string]string; Sync []SyncEntry }
type MatchesQuery struct { Limit int; Wait *int64 }
type AckRequest struct { ID string; Lease *string; Error *string; Skip bool }
type EventsQuery struct { Filter; Wait *int64; All bool; Last int }
type TypingRequest struct { ID, Status string }
type ReadSourceRequest struct { Key, Target, After string; Limit int }
type JoinSourceRequest struct { Key, Target string }
type LinkedQuery struct { URL string }
type ImportOrigin struct { Thread, Message string }
type ImportSource struct { Key, Channel, Thread string }
type SyncImportRequest struct {
	Operation string `json:"op"`
	Author SyncAuthor
	From *string
	Origin *ImportOrigin
	Source *ImportSource
	Channel string
	Re *string
	Text string
	Labels map[string]string
	NoSync bool
	Attachments []string
	Links []Link
	Mentioned []Actor
	ID string
	After string
	Revision *int64
	Emoji string
	Remove bool
	Set map[string]string
	Unset []string
	If map[string]*string
}
type SyncExternalIDs struct { Thread, Message string }
type SyncReceiptRequest struct {
	Kind string
	Message, Target string
	External *SyncExternalIDs
	Files *[]string
	Error string
	TargetKind, Cause string
}
type SyncFindQuery struct { Post, Thread, Message string }
type SyncCopiesQuery struct { Messages []string }
type InboxPushRequest struct { Key string; Events []InboxDelivery }
type InboxDelivery struct { ID string; Event map[string]any; Raw any }
type InboxNextQuery struct { Key string; Limit int }
type InboxAckRequest struct { Key, ID, Lease string; Error *string }
type InboxQuery struct { Key, Channel string; Limit int }
type InboxResult struct { Items []InboxItem }
type InboxEventsResult struct { Events []InboxEntry }
type SyncFindResult struct { Thread, Message *string }
type SyncedTarget struct { Target, Key string; Thread, Message, URL, Undelivered *string }
type SyncedResult struct { Targets []SyncedTarget }
type TypingResult struct { Targets []string }
type SyncReceiptResult struct { OK bool; Attached *bool }
type SyncImportResult struct { Message *string; Dropped []string }
type AckResult struct { OK bool }
type WatchersResult struct { Watchers []Registration }
type MatchesResult struct { Matches []Match }
type EventsResult struct { Events []Event; Cursor string }

// Backend is the complete board protocol. Every method corresponds to one
// operation in SPEC.md's HTTP API and Protocol table. There are no optional
// method groups; a backend that does not keep a feature returns an *Error with
// status 501 and the protocol code (for example, no_tasks or no_files).
//
// All methods receive the verified caller and request context. Implementations
// must honor the caller's permissions and observe cancellation/deadlines.
type Backend interface {
	Discovery(context.Context, Caller) (Discovery, error)
	Me(context.Context, Caller) (Me, error)
	Channels(context.Context, Caller, ChannelsQuery) (ChannelsResult, error)
	CreateChannel(context.Context, Caller, CreateChannelRequest) (CreateChannelResult, error)
	Actors(context.Context, Caller, ActorsQuery) ([]Actor, string, error)
	ChannelMessages(context.Context, Caller, ChannelMessagesQuery) (MessagesResult, error)
	Threads(context.Context, Caller, ThreadsQuery) (ThreadsResult, error)
	Message(context.Context, Caller, ThreadQuery) (Thread, error)
	Post(context.Context, Caller, PostRequest) (Message, error)
	Posted(context.Context, Caller, string) (PostedResult, error)
	Edit(context.Context, Caller, EditRequest) (WriteResult, error)
	Delete(context.Context, Caller, DeleteRequest) (WriteResult, error)
	React(context.Context, Caller, ReactionRequest) (WriteResult, error)
	Label(context.Context, Caller, LabelRequest) (WriteResult, error)
	Schedule(context.Context, Caller, ScheduleRequest) (Schedule, error)
	Schedules(context.Context, Caller, SchedulesQuery) ([]Schedule, error)
	CancelSchedule(context.Context, Caller, string) (CancelScheduleResult, error)
	Tasks(context.Context, Caller, TaskQuery) (TasksResult, error)
	CreateTask(context.Context, Caller, CreateTaskRequest) (TaskResult, error)
	CreateTasks(context.Context, Caller, CreateTasksRequest) ([]Message, error)
	CreatedTasks(context.Context, Caller, CreatedTasksQuery) ([]Message, error)
	ClaimReadyTask(context.Context, Caller, ClaimReadyTaskRequest) (OptionalClaimResult, error)
	ClaimTask(context.Context, Caller, ClaimTaskRequest) (ClaimResult, error)
	RenewTask(context.Context, Caller, RenewTaskRequest) (RenewTaskResult, error)
	ReleaseTask(context.Context, Caller, TaskTokenRequest) (TaskResult, error)
	CompleteTask(context.Context, Caller, CompleteTaskRequest) (TaskResult, error)
	FailTask(context.Context, Caller, FailTaskRequest) (TaskResult, error)
	BlockTask(context.Context, Caller, BlockTaskRequest) (TaskResult, error)
	UnblockTask(context.Context, Caller, string) (TaskResult, error)
	ReopenTask(context.Context, Caller, string) (TaskResult, error)
	AssignTask(context.Context, Caller, AssignTaskRequest) (TaskResult, error)
	SetTaskNeeds(context.Context, Caller, NeedsTaskRequest) (TaskResult, error)
	CancelTask(context.Context, Caller, CancelTaskRequest) (TaskResult, error)
	Grants(context.Context, Caller) ([]Grant, error)
	CreateGrant(context.Context, Caller, GrantRequest) (Grant, error)
	CreateGrants(context.Context, Caller, CreateGrantsRequest) ([]Grant, error)
	UpdateGrant(context.Context, Caller, UpdateGrantRequest) (Grant, error)
	Explain(context.Context, Caller, ExplainRequest) (ExplainResult, error)
	RevokeGrant(context.Context, Caller, RevokeGrantRequest) (bool, error)
	Schemas(context.Context, Caller) ([]Schema, error)
	Schema(context.Context, Caller, string) (Schema, error)
	CreateSchema(context.Context, Caller, SchemaRequest) (SchemaResult, error)
	Upload(context.Context, Caller, UploadRequest) (UploadResult, error)
	Attachment(context.Context, Caller, string) (AttachmentResult, error)
	UploadStart(context.Context, Caller, UploadStartRequest) (UploadTicket, error)
	UploadFinish(context.Context, Caller, string) (Attachment, error)
	Watchers(context.Context, Caller) (WatchersResult, error)
	Register(context.Context, Caller, RegisterRequest) (Registration, error)
	Matches(context.Context, Caller, MatchesQuery) (MatchesResult, error)
	Ack(context.Context, Caller, AckRequest) (AckResult, error)
	Events(context.Context, Caller, EventsQuery) (EventsResult, error)
	Typing(context.Context, Caller, TypingRequest) (TypingResult, error)
	ReadSource(context.Context, Caller, ReadSourceRequest) (SourceRead, error)
	JoinSource(context.Context, Caller, JoinSourceRequest) (SourceJoin, error)
	Synced(context.Context, Caller, string) (SyncedResult, error)
	Linked(context.Context, Caller, LinkedQuery) (Thread, error)
	SyncImport(context.Context, Caller, SyncImportRequest) (SyncImportResult, error)
	SyncReceipt(context.Context, Caller, SyncReceiptRequest) (SyncReceiptResult, error)
	SyncThread(context.Context, Caller, string) (SyncThread, error)
	SyncFind(context.Context, Caller, SyncFindQuery) (SyncFindResult, error)
	SyncCopies(context.Context, Caller, SyncCopiesQuery) (SyncCopies, error)
	InboxPush(context.Context, Caller, InboxPushRequest) (AckResult, error)
	InboxNext(context.Context, Caller, InboxNextQuery) (InboxResult, error)
	InboxAck(context.Context, Caller, InboxAckRequest) (AckResult, error)
	Inbox(context.Context, Caller, InboxQuery) (InboxEventsResult, error)
}
