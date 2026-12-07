// Package webhook contains shared helpers for platform webhook adapters.
package webhook

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode"

	board "github.com/vercel/board/go-board"
	"golang.org/x/text/unicode/norm"
)

// Delivery is one normalized inbound platform event. ID is the stable
// provider-specific deduplication key; Request is the board import it maps to.
type Delivery struct {
	ID      string
	Request board.SyncImportRequest
	// Owns lists label-key prefixes whose stale values should be unset before
	// applying Request.Set, matching GitHub and Linear reconciliation behavior.
	Owns []string
}

// Apply submits mapped writes in order. Retrying a batch is safe for posts
// because the adapter puts the same stable ID on each post.
func Apply(ctx context.Context, target *board.Board, deliveries []Delivery) error {
	if target == nil {
		return fmt.Errorf("webhook: board is nil")
	}
	for _, delivery := range deliveries {
		request := delivery.Request
		if request.Operation == "labels" && len(delivery.Owns) > 0 && request.Origin != nil {
			found, err := target.SyncFind(ctx, board.SyncFindQuery{Thread:request.Origin.Thread})
			if err != nil { return fmt.Errorf("webhook event %q lookup: %w", delivery.ID, err) }
			if found.Thread != nil {
				thread, err := target.Thread(ctx,*found.Thread)
				if err != nil { return fmt.Errorf("webhook event %q thread: %w", delivery.ID, err) }
				present := map[string]bool{}
				for key := range request.Set { present[key] = true }
				for key := range thread.Message.Labels {
					for _, prefix := range delivery.Owns { if strings.HasPrefix(key,prefix) && !present[key] { request.Unset=append(request.Unset,key); break } }
				}
			}
		}
		if _, err := target.SyncImport(ctx, request); err != nil {
			return fmt.Errorf("webhook event %q: %w", delivery.ID, err)
		}
	}
	return nil
}

// Author builds the external identity used by sync imports. Platform user IDs
// are namespaced so identically named accounts on other services do not merge.
func Author(platform, id, handle, name, avatar string, bot bool) board.SyncAuthor {
	if id == "" {
		id = "unknown"
	}
	if handle == "" {
		handle = "unknown"
	}
	if name == "" {
		name = handle
	}
	var icon *string
	if strings.HasPrefix(avatar, "https://") {
		icon = &avatar
	}
	return board.SyncAuthor{ID: platform + ":user:" + id, Handle: handle, Name: name, Avatar: icon, IsBot: bot}
}

// Tag maps a platform label or assignee to the shared board label convention:
// tag.bug=bug and assignee.ada=ada. The value retains the source spelling.
func Tag(prefix, name string) (board.Label, bool) {
	key := Slug(name)
	if key == "" {
		return board.Label{}, false
	}
	if len(prefix)+1 >= 64 {
		return board.Label{}, false
	}
	if len(key)+len(prefix)+1 > 64 {
		key = key[:64-len(prefix)-1]
	}
	value := stripControls(name)
	if len([]rune(value)) > 256 {
		value = string([]rune(value)[:256])
	}
	return board.Label{Key: prefix + "." + key, Value: value}, true
}

// Slug follows the board's platform-tag convention: NFKD, lowercase, runs of
// non-ASCII-alphanumeric punctuation become one hyphen, then trim separators.
func Slug(value string) string {
	value = norm.NFKD.String(value)
	var out strings.Builder
	pendingDash := false
	for _, char := range value {
		if unicode.Is(unicode.Mn, char) {
			continue
		}
		if char >= 'A' && char <= 'Z' {
			char += 'a' - 'A'
		}
		if char >= 'a' && char <= 'z' || char >= '0' && char <= '9' || char == '_' || char == '.' || char == '-' {
			if pendingDash && out.Len() > 0 {
				out.WriteByte('-')
			}
			pendingDash = false
			out.WriteRune(char)
		} else {
			pendingDash = true
		}
	}
	slug := strings.TrimLeft(out.String(), "-_.")
	return strings.TrimRight(slug, "-")
}

func stripControls(value string) string {
	var out strings.Builder
	for _, char := range value {
		if !unicode.IsControl(char) {
			out.WriteRune(char)
		}
	}
	return out.String()
}

// RequestID mirrors the board's deterministic inbound write IDs.
func RequestID(eventID string, ordinal int) string {
	parts, _ := json.Marshal([]string{"board-inbound", eventID, strconv.Itoa(ordinal)})
	digest := sha256.Sum256(parts)
	bytes := digest[:16]
	bytes[6] = bytes[6]&0x0f | 0x80
	bytes[8] = bytes[8]&0x3f | 0x80
	text := hex.EncodeToString(bytes)
	return text[:8] + "-" + text[8:12] + "-" + text[12:16] + "-" + text[16:20] + "-" + text[20:]
}

// Ptr returns a pointer for optional wire fields.
func Ptr[T any](value T) *T { return &value }
