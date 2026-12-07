// Package slack maps Slack Events API payloads into board sync imports.
package slack

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"

	board "github.com/vercel/board/go-board"
	"github.com/vercel/board/go-board/sync/webhook"
)

type envelope struct {
	Type    string          `json:"type"`
	EventID string          `json:"event_id"`
	Event   json.RawMessage `json:"event"`
}

type slackEvent struct {
	Type      string     `json:"type"`
	Subtype   string     `json:"subtype"`
	Channel   string     `json:"channel"`
	TS        string     `json:"ts"`
	ThreadTS  string     `json:"thread_ts"`
	User      string     `json:"user"`
	BotID     string     `json:"bot_id"`
	Text      string     `json:"text"`
	EventTS   string     `json:"event_ts"`
	DeletedTS string     `json:"deleted_ts"`
	Message   *slackEvent `json:"message"`
	Previous  *slackEvent `json:"previous_message"`
	Item      struct {
		Type    string `json:"type"`
		Channel string `json:"channel"`
		TS      string `json:"ts"`
	} `json:"item"`
	Reaction string `json:"reaction"`
	Edited struct {
		Timestamp string `json:"ts"`
	} `json:"edited"`
}

// Map parses a Slack event_callback body. boardChannel is the local channel
// receiving new roots; updates and replies are addressed by external origin.
// Delivery IDs match the shared Chat SDK eventId conventions used by board.
func Map(key, boardChannel string, _ http.Header, payload []byte) ([]webhook.Delivery, error) {
	if key == "" || boardChannel == "" {
		return nil, fmt.Errorf("slack: key and board channel are required")
	}
	var outer envelope
	if json.Unmarshal(payload, &outer) != nil || outer.Type != "event_callback" || len(outer.Event) == 0 {
		return nil, nil
	}
	var event slackEvent
	if json.Unmarshal(outer.Event, &event) != nil {
		return nil, nil
	}
	if event.Channel == "" {
		event.Channel = event.Item.Channel
	}
	if event.Channel == "" {
		return nil, nil
	}
	nativeThread := event.ThreadTS
	if nativeThread == "" { nativeThread = event.TS }
	if nativeThread == "" && (event.Type == "reaction_added" || event.Type == "reaction_removed") { nativeThread = event.Item.TS }
	if nativeThread == "" && event.Message != nil {
		nativeThread = event.Message.ThreadTS
		if nativeThread == "" { nativeThread = event.Message.TS }
	}
	if nativeThread == "" { return nil, nil }
	externalThread := key + ":" + event.Channel + ":" + nativeThread
	externalChannel := key + ":" + event.Channel
	if event.Type == "reaction_added" || event.Type == "reaction_removed" {
		message := event.Item.TS
		channel := event.Item.Channel
		if event.Item.Type != "message" || message == "" || channel == "" || event.User == "" { return nil, nil }
		threadTS := message
		if event.ThreadTS != "" { threadTS = event.ThreadTS }
		thread := key + ":" + channel + ":" + threadTS
		added := event.Type == "reaction_added"
		id := fmt.Sprintf("reaction:%s:%s:%s|%s|%s|%t|%s", key, channel+":"+threadTS, message, event.Reaction, event.User, added, event.EventTS)
		request := board.SyncImportRequest{Operation:"react", Author:webhook.Author("slack",event.User,event.User,event.User,"",false), From:webhook.Ptr(key), Origin:&board.ImportOrigin{Thread:thread,Message:message}, Emoji:event.Reaction, Remove:!added}
		return []webhook.Delivery{{ID:id,Request:request}},nil
	}
	if event.Type != "message" { return nil,nil }
	if event.Subtype == "message_deleted" {
		if event.Previous==nil||event.Previous.TS=="" {return nil,nil}
		threadTS:=event.Previous.ThreadTS;if threadTS==""{threadTS=event.Previous.TS}
		thread:=key+":"+event.Channel+":"+threadTS
		message:=event.Previous.TS
		id:=fmt.Sprintf("deleted:%s:%s|%s",key,event.Channel+":"+threadTS,message)
		request:=board.SyncImportRequest{Operation:"delete",Author:systemAuthor(),From:webhook.Ptr(key),Origin:&board.ImportOrigin{Thread:thread,Message:message}}
		return []webhook.Delivery{{ID:id,Request:request}},nil
	}
	if event.Subtype == "message_changed" {
		if event.Message==nil||event.Message.TS=="" {return nil,nil}
		message:=event.Message
		threadTS:=message.ThreadTS;if threadTS==""{threadTS=message.TS}
		thread:=key+":"+event.Channel+":"+threadTS
		location:=key+":"+event.Channel+":"+threadTS+"|"+message.TS
		digest:=sha256.Sum256([]byte(message.Text))
		editAt:=""
		if message.Edited.Timestamp!="" { if seconds,err:=strconv.ParseFloat(message.Edited.Timestamp,64);err==nil{editAt="|"+strconv.FormatInt(int64(math.Round(seconds*1000)),10)} }
		id:="edited:"+location+"|"+base64.RawURLEncoding.EncodeToString(digest[:])+editAt
		request:=board.SyncImportRequest{Operation:"edit",Author:webhook.Author("slack",message.User,message.User,message.User,"",message.BotID!=""),From:webhook.Ptr(key),Origin:&board.ImportOrigin{Thread:thread,Message:message.TS},Text:message.Text}
		return []webhook.Delivery{{ID:id,Request:request}},nil
	}
	if event.Subtype!=""||event.TS==""||event.User=="" {return nil,nil}
	location:=key+":"+event.Channel+":"+nativeThread+"|"+event.TS
	id:="message:"+location
	author:=webhook.Author("slack",event.User,event.User,event.User,"",event.BotID!="")
	request := board.SyncImportRequest{
		Operation:"post",Author:author,From:webhook.Ptr(key),
		Origin:&board.ImportOrigin{Thread:externalThread,Message:event.TS},
		Source:&board.ImportSource{Key:key,Channel:externalChannel,Thread:externalThread},
		Channel:boardChannel,Text:event.Text,ID:webhook.RequestID(id,0),
	}
	return []webhook.Delivery{{ID:id,Request:request}},nil
}


func systemAuthor() board.SyncAuthor { return webhook.Author("slack","system","slack","Slack","",true) }
