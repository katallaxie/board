package board

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Board is the SDK handle: a backend plus the verified caller used for its
// requests. It deliberately leaves authorization to the backend boundary.
type Board struct {
	backend Backend
	caller  Caller
}

// NewBoard wraps a backend for one caller. For HTTP, pass backend/http.Client;
// local callers can wrap a local backend with their verified Caller.
func NewBoard(backend Backend, caller Caller) *Board {
	return &Board{backend: backend, caller: caller}
}

func (b *Board) Post(ctx context.Context, request PostRequest) (Message, error) {
	return b.backend.Post(ctx, b.caller, request)
}

// SyncImport applies a platform-authored write. The backend still checks the
// caller's sync permission and owns idempotency for request.ID.
func (b *Board) SyncImport(ctx context.Context, request SyncImportRequest) (SyncImportResult, error) {
	return b.backend.SyncImport(ctx, b.caller, request)
}

// SyncFind looks up an imported platform thread or message.
func (b *Board) SyncFind(ctx context.Context, query SyncFindQuery) (SyncFindResult, error) {
	return b.backend.SyncFind(ctx, b.caller, query)
}

// Thread reads one board thread, usually the root found by SyncFind.
func (b *Board) Thread(ctx context.Context, id string) (Thread, error) {
	return b.backend.Message(ctx, b.caller, ThreadQuery{ID:id})
}

// ScheduleTarget is either a new channel thread or an existing board thread.
type ScheduleTarget struct {
	Channel string
	Re      string
}

// ScheduleOptions describes a one-time or repeating message. Exactly one of
// In, At, and Every must be set. A repeat can end with Until, For, or Times.
type ScheduleOptions struct {
	Text        string
	Labels      map[string]string
	NoSync      bool
	Attachments []string
	In          time.Duration
	At          *time.Time
	Every       time.Duration
	Until       *time.Time
	For         time.Duration
	Times       *int
}

// Schedule creates a scheduled message through the backend's scheduler.
func (b *Board) Schedule(ctx context.Context, target ScheduleTarget, options ScheduleOptions) (Schedule, error) {
	when := 0
	if options.In > 0 { when++ }
	if options.At != nil { when++ }
	if options.Every > 0 { when++ }
	if when != 1 { return Schedule{}, fmt.Errorf("schedule needs exactly one of In, At, or Every") }
	if options.Every == 0 && (options.Until != nil || options.For > 0 || options.Times != nil) {
		return Schedule{}, fmt.Errorf("repeat bounds require Every")
	}
	if options.Until != nil && (options.For > 0 || options.Times != nil) || options.For > 0 && options.Times != nil {
		return Schedule{}, fmt.Errorf("use at most one of Until, For, or Times")
	}
	request := ScheduleRequest{
		Channel: target.Channel, Text: options.Text, Labels: options.Labels,
		NoSync: options.NoSync, Attachments: options.Attachments,
	}
	if target.Re != "" { request.Re = &target.Re }
	if options.In > 0 { seconds := durationSeconds(options.In); request.In = &seconds }
	if options.At != nil { value := options.At.UTC().Format(time.RFC3339Nano); request.At = &value }
	if options.Every > 0 { seconds := durationSeconds(options.Every); request.Every = &seconds }
	if options.Until != nil { value := options.Until.UTC().Format(time.RFC3339Nano); request.Until = &value }
	if options.For > 0 { seconds := durationSeconds(options.For); request.For = &seconds }
	request.Times = options.Times
	return b.backend.Schedule(ctx, b.caller, request)
}

func durationSeconds(value time.Duration) int64 {
	seconds := int64(value / time.Second)
	if value%time.Second != 0 { seconds++ }
	if seconds < 1 { return 1 }
	return seconds
}

func (b *Board) Schedules(ctx context.Context, query SchedulesQuery) ([]Schedule, error) {
	return b.backend.Schedules(ctx, b.caller, query)
}

func (b *Board) CancelSchedule(ctx context.Context, id string) (CancelScheduleResult, error) {
	return b.backend.CancelSchedule(ctx, b.caller, id)
}

// WatchState reports whether the event feed is live or backing off after an
// error. It changes only when the state changes.
type WatchState string

const (
	WatchLive     WatchState = "live"
	WatchRetrying WatchState = "retrying"
)

// WatchHandler processes one matching event. An error retries that event, so
// handlers should be idempotent.
type WatchHandler func(context.Context, Event) error

type WatchOptions struct {
	// OnState is called on each transition after the first request answers or fails.
	OnState func(WatchState)
	// Last replays this many events before following. Zero starts at the current cursor.
	Last int
	RetryMin time.Duration
	RetryMax time.Duration
	PollInterval time.Duration
}

type Tail struct {
	Filter Filter
	Labels []TailLabel
	All bool
}

type TailLabel struct {
	Key string
	Values []string
}

var tailLabelKey = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]*$`)

// ParseTail parses the filter expression accepted by a watcher: one optional
// channel, the read/tail filter flags, repeated labels, and --all.
func ParseTail(expression string) (Tail, error) {
	words, err := shellWords(expression)
	if err != nil { return Tail{}, err }
	result := Tail{}
	positionals := []string{}
	for i := 0; i < len(words); i++ {
		word := words[i]
		if word == "--" { positionals = append(positionals, words[i+1:]...); break }
		if !strings.HasPrefix(word, "-") || word == "-" { positionals = append(positionals, word); continue }
		if !strings.HasPrefix(word, "--") { return Tail{}, fmt.Errorf("%s isn't a filter", word[:min(2,len(word))]) }
		nameValue := strings.TrimPrefix(word,"--")
		name, value, hasValue := strings.Cut(nameValue,"=")
		if name == "all" {
			if hasValue { return Tail{}, fmt.Errorf("--all takes no value") }
			result.All=true
			continue
		}
		if name == "mentions" && !hasValue {
			if i+1<len(words) && mentionValue(words[i+1]) { i++; value=words[i] } else { value="me" }
			hasValue=true
		}
		if name!="re"&&name!="by"&&name!="mentions"&&name!="label"&&name!="source"&&name!="text" {
			return Tail{},fmt.Errorf("--%s isn't a filter",name)
		}
		if !hasValue {
			if i+1>=len(words)||strings.HasPrefix(words[i+1],"-") { return Tail{},fmt.Errorf("--%s needs a value",name) }
			i++;value=words[i];hasValue=true
		}
		if value=="" { return Tail{},fmt.Errorf("--%s needs a value",name) }
		switch name {
		case "re": result.Filter.Re=strings.TrimPrefix(value,"#")
		case "by": result.Filter.By=strings.TrimPrefix(value,"@")
		case "mentions":
			if value=="true" { value="me" };if value=="false" { return Tail{},fmt.Errorf("--mentions takes a handle or no value") }
			result.Filter.Mentions=append(result.Filter.Mentions,strings.TrimPrefix(value,"@"))
		case "source": result.Filter.From=value
		case "text": result.Filter.Text=value
		case "label":
			key,raw,found:=strings.Cut(value,"=")
			if !tailLabelKey.MatchString(key) { return Tail{},fmt.Errorf("invalid label filter %q",value) }
			label:=TailLabel{Key:key}
			if found { label.Values=strings.Split(raw,"|");for _,candidate:=range label.Values{if candidate==""{return Tail{},fmt.Errorf("invalid label filter %q",value)}} }
			result.Labels=append(result.Labels,label)
		}
	}
	if len(positionals)>1 { return Tail{},fmt.Errorf("expected one channel, got: %s",strings.Join(positionals," ")) }
	if len(positionals)==1 { result.Filter.Channel=positionals[0] }
	return result,nil
}

func mentionValue(value string) bool {
	return value=="me"||strings.Contains(value,"@")
}

func shellWords(input string) ([]string,error) {
	var words []string
	var current strings.Builder
	var quote rune
	active:=false
	runes:=[]rune(input)
	for i:=0;i<len(runes);i++ {
		c:=runes[i]
		if quote!=0 {
			if c==quote { quote=0 } else if c=='\\'&&quote=='"'&&i+1<len(runes) { i++;current.WriteRune(runes[i]) } else { current.WriteRune(c) }
			continue
		}
		switch {
		case c=='"'||c=='\'': quote=c;active=true
		case c=='\\'&&i+1<len(runes): i++;current.WriteRune(runes[i]);active=true
		case c==' '||c=='\t'||c=='\n'||c=='\r': if active { words=append(words,current.String());current.Reset();active=false }
		default: current.WriteRune(c);active=true
		}
	}
	if quote!=0 { return nil,fmt.Errorf("unterminated %q",quote) }
	if active { words=append(words,current.String()) }
	return words,nil
}

// Watch tails a board event feed. The server receives channel and non-label
// filters; the local matcher applies all filters as a final guard for backends
// that implement only cursor ordering.
func (b *Board) Watch(ctx context.Context, expression string, handler WatchHandler, options ...WatchOptions) error {
	if handler == nil {
		return fmt.Errorf("watch handler is nil")
	}
	tail, err := ParseTail(expression)
	if err != nil {
		return err
	}
	var opts WatchOptions
	if len(options) > 0 {
		opts = options[0]
	}
	minimum := opts.RetryMin
	if minimum <= 0 {
		minimum = 500 * time.Millisecond
	}
	maximum := opts.RetryMax
	if maximum <= 0 {
		maximum = 30 * time.Second
	}
	if maximum < minimum {
		maximum = minimum
	}
	poll := opts.PollInterval
	if poll <= 0 {
		poll = 200 * time.Millisecond
	}
	filter := tail.Filter
	filter.Labels = nil
	state := watchState{callback: opts.OnState}
	cursor := ""
	failures := 0
	if opts.Last <= 0 {
		for {
			head, headErr := b.backend.Events(ctx, b.caller, EventsQuery{Filter: filter, Last: 1})
			if headErr == nil {
				cursor = head.Cursor
				break
			}
			if ctx.Err() != nil {
				return nil
			}
			if permanent(headErr) {
				return headErr
			}
			state.set(WatchRetrying)
			if sleepContext(ctx, backoff(minimum, maximum, failures)) != nil {
				return nil
			}
			failures++
		}
	}
	for ctx.Err() == nil {
		query := EventsQuery{Filter: filter, After: cursor, Last: 100, All: tail.All}
		if opts.Last > 0 && cursor == "" {
			query.Last = opts.Last
		}
		waitSeconds := int64(1)
		query.Wait = &waitSeconds
		page, readErr := b.backend.Events(ctx, b.caller, query)
		if readErr != nil {
			if ctx.Err() != nil {
				return nil
			}
			if permanent(readErr) {
				return readErr
			}
			state.set(WatchRetrying)
			if err := sleepContext(ctx, backoff(minimum, maximum, failures)); err != nil {
				return nil
			}
			failures++
			continue
		}
		state.set(WatchLive)
		failures = 0

		for _, event := range page.Events {
			if ctx.Err() != nil {
				return nil
			}
			if !tail.matches(event, b.caller.Identity) {
				if event.Cursor != "" {
					cursor = event.Cursor
				}
				continue
			}
			for {
				if err := handler(ctx, event); err == nil {
					state.set(WatchLive)
					if event.Cursor != "" {
						cursor = event.Cursor
					}
					failures = 0
					break
				} else {
					if ctx.Err() != nil {
						return nil
					}
					state.set(WatchRetrying)
					if sleepContext(ctx, backoff(minimum, maximum, failures)) != nil {
						return nil
					}
					failures++
				}
			}
		}
		if page.Cursor != "" {
			cursor = page.Cursor
		}
		if len(page.Events) == 0 {
			if err := sleepContext(ctx, poll); err != nil {
				return nil
			}
		}
	}
	return nil
}

type watchState struct { callback func(WatchState); current WatchState }
func (s *watchState)set(next WatchState){if s.current!=next{s.current=next;if s.callback!=nil{s.callback(next)}}}
func permanent(err error)bool{var api *Error;if errors.As(err,&api){return api.Status==501||api.Status>=400&&api.Status<500};return false}
func backoff(minimum,maximum time.Duration,failures int)time.Duration{delay:=minimum;for i:=0;i<failures&&delay<maximum;i++{if delay>maximum/2{return maximum};delay*=2};if delay>maximum{return maximum};return delay}
func sleepContext(ctx context.Context,delay time.Duration)error{timer:=time.NewTimer(delay);defer timer.Stop();select{case<-ctx.Done():return ctx.Err();case<-timer.C:return nil}}

func (tail Tail) matches(event Event, identity Identity) bool {
	message:=event.Message
	if message==nil { return false }
	if tail.Filter.Channel!=""&&!channelMatchesFilter(tail.Filter.Channel,message.Channel){return false}
	if tail.Filter.Re!="" { root:=message.ID;if message.Re!=nil{root=*message.Re};if root!=tail.Filter.Re{return false} }
	if tail.Filter.By!="" {
		by:=tail.Filter.By
		match:=message.By.ID==by||message.By.Principal==by||message.By.Profile!=nil&&*message.By.Profile==by
		if message.Author!=nil{match=match||message.Author.ID==by||message.Author.Handle==by||message.Author.Name==by}
		if by=="me"{match=match||identity.Actor.ID!=""&&message.By.ID==identity.Actor.ID||identity.Principal.ID!=""&&message.By.Principal==identity.Principal.ID}
		if !match{return false}
	}
	if len(tail.Filter.Mentions)>0 {
		for _,wanted:=range tail.Filter.Mentions {
			found:=wanted=="me"&&hasString(message.Mentions,identity.Actor.ID)
			if !found { found=hasString(message.Mentions,wanted) }
			if !found{return false}
		}
	}
	if tail.Filter.From != "" && eventSource(event) != tail.Filter.From {
		return false
	}
	if tail.Filter.Text!=""&&!strings.Contains(strings.ToLower(message.Text),strings.ToLower(tail.Filter.Text)){return false}
	for _,filter:=range tail.Labels {
		value,ok:=message.Labels[filter.Key]
		if !ok { return false }
		if len(filter.Values)>0 { match:=false;for _,candidate:=range filter.Values{if candidate==value{match=true;break}};if !match{return false} }
	}
	return true
}
func eventSource(event Event) string {
	if value, ok := event.Payload["from"].(string); ok {
		return value
	}
	switch source := event.Payload["source"].(type) {
	case string:
		return source
	case map[string]any:
		value, _ := source["key"].(string)
		return value
	case map[string]string:
		return source["key"]
	default:
		return ""
	}
}

func channelMatchesFilter(pattern, channel string) bool {
	if strings.HasSuffix(pattern, "/") {
		return strings.HasPrefix(channel, pattern)
	}
	return channel == pattern
}

func hasString(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}
