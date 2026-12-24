package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestConversationListingScopesOrdersAndInvalidatesChangedPages(t *testing.T) {
	ctx := context.Background()
	vault, err := OpenVault(ctx, filepath.Join(t.TempDir(), "gateway.db"), bytes.Repeat([]byte{0x78}, 32))
	if err != nil {
		t.Fatal(err)
	}
	defer vault.Close()
	for _, userID := range []string{"user-a", "user-b"} {
		if err := vault.CreateUser(ctx, userID); err != nil {
			t.Fatal(err)
		}
		if err := vault.UpsertDevice(ctx, userID, Device{DeviceID: "device", Name: "Synthetic"}); err != nil {
			t.Fatal(err)
		}
	}
	at := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	message := func(id, conversation, sim string, when time.Time) Message {
		return Message{
			MessageID: id, DeviceID: "device", SIMID: sim, ConversationID: conversation,
			AddressOriginal: "+15550000001", Direction: "incoming", OccurredAt: when,
			Body: "private conversation body", Source: "provider",
		}
	}
	old := message("old", "conv-a", "sim-a", at.Add(-time.Hour))
	latest := message("latest", "conv-a", "sim-a", at)
	latest.Direction = "outgoing"
	if err := vault.UpsertMessages(ctx, "user-a", "device", []Message{
		old, latest,
		message("b", "conv-b", "sim-a", at.Add(time.Hour)),
		message("c", "conv-c", "sim-a", at.Add(time.Hour)),
		message("other-sim", "other-sim-conv", "sim-b", at.Add(2*time.Hour)),
		message("unknown-sim", "unknown-sim-conv", "", at.Add(2*time.Hour)),
	}); err != nil {
		t.Fatal(err)
	}
	if err := vault.UpsertMessages(ctx, "user-b", "device", []Message{
		message("other-user", "other-user-conv", "sim-a", at.Add(2*time.Hour)),
	}); err != nil {
		t.Fatal(err)
	}
	simID := "sim-a"
	filter := ConversationFilter{DeviceID: "device", SIMID: &simID}
	first, err := vault.ListConversations(ctx, "user-a", "client-a", filter, false, "", 1)
	if err != nil || len(first.Items) != 1 || first.Items[0].ConversationID != "conv-c" ||
		first.NextCursor == nil || first.Items[0].LatestMessage.Body != nil {
		t.Fatalf("wrong first conversation page: page=%#v err=%v", first, err)
	}
	encoded, err := json.Marshal(first)
	if err != nil || bytes.Contains(encoded, []byte("private conversation body")) {
		t.Fatalf("metadata-only conversation body leakage: %s err=%v", encoded, err)
	}
	for _, scope := range []struct {
		user, client string
		body         bool
	}{
		{"user-b", "client-a", false},
		{"user-a", "other-client", false},
		{"user-a", "client-a", true},
	} {
		if _, err := vault.ListConversations(ctx, scope.user, scope.client, filter,
			scope.body, *first.NextCursor, 1); err == nil {
			t.Fatalf("cursor escaped its user, client or body-grant scope: %#v", scope)
		}
	}
	if err := vault.UpsertMessages(ctx, "user-b", "device", []Message{
		message("other-update", "other-user-conv", "sim-a", at.Add(3*time.Hour)),
	}); err != nil {
		t.Fatal(err)
	}
	second, err := vault.ListConversations(ctx, "user-a", "client-a", filter, false, *first.NextCursor, 2)
	if err != nil || len(second.Items) != 2 || second.Items[0].ConversationID != "conv-b" ||
		second.Items[1].ConversationID != "conv-a" || second.NextCursor != nil {
		t.Fatalf("stable timestamp/ID ordering or tenant scope failed: page=%#v err=%v", second, err)
	}
	summary := second.Items[1]
	if summary.MessageCount != 2 || summary.UnreadCount != 1 ||
		summary.LatestMessage.MessageID != "latest" || summary.LatestMessage.BodyAccess != "not_granted" {
		t.Fatalf("conversation summary counted outgoing messages as unread or chose wrong latest: %#v", summary)
	}
	authorized, err := vault.ListConversations(ctx, "user-a", "client-a", filter, true, "", 10)
	if err != nil || len(authorized.Items) != 3 || authorized.Items[0].LatestMessage.Body == nil ||
		*authorized.Items[0].LatestMessage.Body != "private conversation body" {
		t.Fatalf("authorized latest-message body missing: page=%#v err=%v", authorized, err)
	}
	unknown, err := vault.ListConversations(ctx, "user-a", "client-a",
		ConversationFilter{DeviceID: "device"}, false, "", 10)
	if err != nil || len(unknown.Items) != 1 || unknown.Items[0].ConversationID != "unknown-sim-conv" {
		t.Fatalf("null SIM did not select only unknown subscriptions: page=%#v err=%v", unknown, err)
	}
	missing := "missing-sim"
	empty, err := vault.ListConversations(ctx, "user-a", "client-a",
		ConversationFilter{DeviceID: "device", SIMID: &missing}, false, "", 10)
	if err != nil || len(empty.Items) != 0 || len(empty.Freshness) != 1 ||
		empty.Freshness[0].LastSyncAt != nil {
		t.Fatalf("empty page lost device freshness or invented a sync time: page=%#v err=%v", empty, err)
	}
	latest.Read = true
	if err := vault.UpsertMessages(ctx, "user-a", "device", []Message{latest}); err != nil {
		t.Fatal(err)
	}
	if _, err := vault.ListConversations(ctx, "user-a", "client-a", filter, false, *first.NextCursor, 1); !errors.Is(err, errConversationChanged) {
		t.Fatal("conversation cursor survived a device message mutation")
	}
	for _, change := range []string{"insert", "delete"} {
		page, err := vault.ListConversations(ctx, "user-a", "client-a", filter, false, "", 1)
		if err != nil || page.NextCursor == nil {
			t.Fatalf("could not start a new conversation page: page=%#v err=%v", page, err)
		}
		if change == "insert" {
			err = vault.UpsertMessages(ctx, "user-a", "device", []Message{
				message("new", "conv-new", "sim-a", at.Add(3*time.Hour)),
			})
		} else {
			vault.mu.Lock()
			_, err = vault.conn.ExecContext(ctx, `DELETE FROM vault.messages
				WHERE user_id='user-a' AND device_id='device' AND message_id='new'`)
			vault.mu.Unlock()
		}
		if err != nil {
			t.Fatal(err)
		}
		if _, err := vault.ListConversations(ctx, "user-a", "client-a", filter, false,
			*page.NextCursor, 1); !errors.Is(err, errConversationChanged) {
			t.Fatalf("conversation cursor survived %s: %v", change, err)
		}
	}
}

func TestConversationPagesBoundBytesWithoutTruncatingBodies(t *testing.T) {
	ctx := context.Background()
	vault, err := OpenVault(ctx, filepath.Join(t.TempDir(), "gateway.db"), bytes.Repeat([]byte{0x79}, 32))
	if err != nil {
		t.Fatal(err)
	}
	defer vault.Close()
	if err := vault.CreateUser(ctx, "user"); err != nil {
		t.Fatal(err)
	}
	if err := vault.UpsertDevice(ctx, "user", Device{DeviceID: "device", Name: "Synthetic"}); err != nil {
		t.Fatal(err)
	}
	body := strings.Repeat(`"`, 16<<10)
	messages := make([]Message, 20)
	for i := range messages {
		id := fmt.Sprintf("conversation-%02d", i)
		messages[i] = Message{MessageID: id, DeviceID: "device", ConversationID: id,
			AddressOriginal: "+15550000001", Direction: "incoming", OccurredAt: time.Unix(1, 0),
			Body: body, Source: "provider"}
	}
	if err := vault.UpsertMessages(ctx, "user", "device", messages); err != nil {
		t.Fatal(err)
	}
	seen := make(map[string]bool)
	cursor := ""
	for pageNumber := 0; pageNumber < 20; pageNumber++ {
		page, err := vault.ListConversations(ctx, "user", "client",
			ConversationFilter{DeviceID: "device"}, true, cursor, 20)
		if err != nil {
			t.Fatal(err)
		}
		encoded, err := json.Marshal(page)
		if err != nil || len(encoded) > maxMessageResponseSize {
			t.Fatalf("conversation response exceeded byte bound: size=%d err=%v", len(encoded), err)
		}
		for _, item := range page.Items {
			if seen[item.ConversationID] || item.LatestMessage.Body == nil || *item.LatestMessage.Body != body {
				t.Fatal("conversation pagination duplicated a summary or truncated its latest body")
			}
			seen[item.ConversationID] = true
		}
		if page.NextCursor == nil {
			break
		}
		cursor = *page.NextCursor
	}
	if len(seen) != len(messages) {
		t.Fatalf("conversation pagination lost records: got %d want %d", len(seen), len(messages))
	}
}
