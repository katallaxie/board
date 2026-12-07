package board

import (
	"context"
	"errors"
	"testing"
	"time"
)

type sdkTestBackend struct {
	Backend
	events []Event
	eventErrors []error
	eventCalls int
	handledSchedule ScheduleRequest
}

func (b *sdkTestBackend) Events(_ context.Context,_ Caller,query EventsQuery)(EventsResult,error){
	b.eventCalls++
	if len(b.eventErrors)>0 { err:=b.eventErrors[0];b.eventErrors=b.eventErrors[1:];return EventsResult{},err }
	if query.Last==1&&query.After=="" { return EventsResult{Cursor:"cursor-0"},nil }
	if query.After=="cursor-0"&&len(b.events)>0{return EventsResult{Events:[]Event{b.events[0]},Cursor:"cursor-1"},nil}
	return EventsResult{Cursor:"cursor-1"},nil
}
func (b *sdkTestBackend) Schedule(_ context.Context,_ Caller,request ScheduleRequest)(Schedule,error){b.handledSchedule=request;return Schedule{Channel:request.Channel},nil}

func TestParseTail(t *testing.T){
	tail,err:=ParseTail(`work/ --label tag.bug=bug|defect --mentions --text "needs fix" --all`)
	if err!=nil{t.Fatal(err)}
	if tail.Filter.Channel!="work/"||!tail.All||tail.Filter.Text!="needs fix"||len(tail.Labels)!=1||len(tail.Labels[0].Values)!=2||tail.Filter.Mentions[0]!="me"{t.Fatalf("parsed tail = %#v",tail)}
	if _,err:=ParseTail(`dev --after 12`);err==nil{t.Fatal("accepted a filter the watcher tail does not support")}
}

func TestTailMatchesMessageAndSourceFilters(t *testing.T) {
	tail, err := ParseTail(`work/ --re root-1 --by @ada --mentions --label tag.bug=bug --source slack --text FIX`)
	if err != nil {
		t.Fatal(err)
	}
	root := "root-1"
	event := Event{
		Message: &Message{
			ID: "reply-1", Channel: "work/build", Re: &root, Text: "Fix the deployment",
			By: Author{ID: "person-1"},
			Author: &Actor{ID: "person-1", Handle: "ada"},
			Mentions: []string{"actor-1"}, Labels: map[string]string{"tag.bug": "bug"},
		},
		Payload: map[string]any{"source": map[string]any{"key": "slack"}},
	}
	identity := Identity{Actor: Actor{ID: "actor-1"}}
	if !tail.matches(event, identity) {
		t.Fatalf("event did not match parsed tail: %#v", tail)
	}
	event.Payload["source"] = map[string]any{"key": "github"}
	if tail.matches(event, identity) {
		t.Fatal("event with a different sync source matched")
	}
}

func TestWatchRetriesHandlerAndResumesFromCursor(t *testing.T){
	ctx,cancel:=context.WithCancel(context.Background())
	defer cancel()
	backend:=&sdkTestBackend{events:[]Event{{Cursor:"cursor-1",Type:"message.posted",Message:&Message{ID:"m1",Channel:"work",Text:"fix",Labels:map[string]string{"tag.bug":"bug"}}}}}
	handleCalls:=0
	states:=[]WatchState{}
	board:=NewBoard(backend,Caller{})
	err:=board.Watch(ctx,`work --label tag.bug=bug`,func(_ context.Context,event Event)error{
		handleCalls++
		if event.Cursor!="cursor-1"{t.Errorf("event cursor = %q",event.Cursor)}
		if handleCalls==1{return errors.New("temporary handler failure")}
		cancel();return nil
	},WatchOptions{RetryMin:time.Millisecond,RetryMax:time.Millisecond,OnState:func(state WatchState){states=append(states,state)}})
	if err!=nil{t.Fatal(err)}
	if handleCalls!=2{t.Fatalf("handler calls = %d",handleCalls)}
	if backend.eventCalls<2{t.Fatalf("event requests = %d, expected initial cursor and event read",backend.eventCalls)}
	if len(states)<2||states[0]!=WatchLive||states[1]!=WatchRetrying{t.Fatalf("watch states = %v",states)}
}

func TestWatchRetriesTransientInitialRead(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	backend := &sdkTestBackend{
		eventErrors: []error{errors.New("temporary read failure")},
		events: []Event{{Cursor: "cursor-1", Message: &Message{ID: "m1", Channel: "work"}}},
	}
	states := []WatchState{}
	board := NewBoard(backend, Caller{})
	err := board.Watch(ctx, "work", func(context.Context, Event) error {
		cancel()
		return nil
	}, WatchOptions{
		RetryMin: time.Millisecond, RetryMax: time.Millisecond,
		OnState: func(state WatchState) { states = append(states, state) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if backend.eventCalls < 3 {
		t.Fatalf("event requests = %d, want retry, cursor read, and event read", backend.eventCalls)
	}
	if len(states) < 2 || states[0] != WatchRetrying || states[1] != WatchLive {
		t.Fatalf("watch states = %v", states)
	}
}

func TestScheduleBuildsBackendRequest(t *testing.T){
	backend:=&sdkTestBackend{}
	target:=NewBoard(backend,Caller{})
	_,err:=target.Schedule(context.Background(),ScheduleTarget{Channel:"deploys"},ScheduleOptions{Text:"check",In:1500*time.Millisecond,Labels:map[string]string{"kind":"deploy"}})
	if err!=nil{t.Fatal(err)}
	if backend.handledSchedule.Channel!="deploys"||backend.handledSchedule.In==nil||*backend.handledSchedule.In!=2||backend.handledSchedule.Labels["kind"]!="deploy"{t.Fatalf("schedule request = %#v",backend.handledSchedule)}
	if _,err:=target.Schedule(context.Background(),ScheduleTarget{},ScheduleOptions{In:time.Second,Every:time.Minute});err==nil{t.Fatal("accepted conflicting schedule times")}
}
