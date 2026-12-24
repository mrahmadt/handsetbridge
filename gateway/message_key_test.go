package gateway

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func messageRows(t *testing.T, h *gatewayHarness, deviceID string) int {
	t.Helper()
	return queryInt(t, h.vault, `SELECT COUNT(*) FROM vault.messages WHERE user_id=? AND device_id=?`, testUser, deviceID)
}

func ftsHits(t *testing.T, h *gatewayHarness, term string) int {
	t.Helper()
	return queryInt(t, h.vault, `SELECT COUNT(*) FROM vault.message_fts WHERE message_fts MATCH ?`, term)
}

func listConversations(t *testing.T, h *gatewayHarness, deviceID string, simID any) ConversationPage {
	t.Helper()
	var page ConversationPage
	h.mustTool("handsetbridge_list_conversations", map[string]any{"device_id": deviceID, "sim_id": simID}, &page)
	return page
}

func TestMessageKeyReuploadUpdatesTheMessageInPlace(t *testing.T) {
	h := newHarness(t)
	phone, ack := h.connectedPhone(simKey(0))
	deviceID, simID := phone.pairing.DeviceID, ack.SIMs[0].SIMID

	// First upload, before the SIM could be resolved.
	first := phone.upsertKeyed("p19:1797929252219", "relocated synthetic quokka")
	phone.write(first)
	phone.awaitAck(first.Sequence)
	before := listConversations(t, h, deviceID, nil)
	if len(before.Items) != 1 {
		t.Fatalf("the unknown-SIM conversation should exist: %#v", before.Items)
	}
	oldConversation := before.Items[0].ConversationID

	// The same message again: new event_id, new sim_id, edited body and read state.
	again := phone.upsertKeyed("p19:1797929252219", "relocated synthetic quokka")
	again.Message.SIMID = simID
	again.Message.Read = false
	if again.EventID == first.EventID {
		t.Fatal("test setup: the re-upload must carry a fresh event_id")
	}
	phone.write(again)
	phone.awaitAck(again.Sequence)

	if rows := messageRows(t, h, deviceID); rows != 1 {
		t.Fatalf("a re-upload under the same key must not add a message, got %d rows", rows)
	}
	if hits := ftsHits(t, h, "quokka"); hits != 1 {
		t.Fatalf("the full-text index must hold the body exactly once, got %d", hits)
	}
	var search MessagePage
	h.mustTool("handsetbridge_search_messages", map[string]any{"query": "quokka"}, &search)
	wantID := messageIDForKey(testUser, deviceID, "p19:1797929252219")
	if len(search.Items) != 1 || search.Items[0].MessageID != wantID || search.Items[0].SIMID == nil ||
		*search.Items[0].SIMID != simID || search.Items[0].Read {
		t.Fatalf("search should return the one updated message: %#v", search.Items)
	}
	if search.Items[0].ConversationID == oldConversation {
		t.Fatal("the conversation id must follow the new SIM binding")
	}

	if unknown := listConversations(t, h, deviceID, nil); len(unknown.Items) != 0 {
		t.Fatalf("the old unknown-SIM conversation must be empty now: %#v", unknown.Items)
	}
	bound := listConversations(t, h, deviceID, simID)
	if len(bound.Items) != 1 || bound.Items[0].ConversationID != search.Items[0].ConversationID {
		t.Fatalf("exactly one conversation under the SIM expected: %#v", bound.Items)
	}
	var oldRead MessagePage
	h.mustTool("handsetbridge_read_messages", map[string]any{"conversation_id": oldConversation}, &oldRead)
	if len(oldRead.Items) != 0 {
		t.Fatalf("the old conversation must hold no messages: %#v", oldRead.Items)
	}

	// An edited body replaces the full-text entry instead of adding one.
	edited := phone.upsertKeyed("p19:1797929252219", "rewritten synthetic marmot")
	edited.Message.SIMID = simID
	phone.write(edited)
	phone.awaitAck(edited.Sequence)
	if ftsHits(t, h, "quokka") != 0 || ftsHits(t, h, "marmot") != 1 || messageRows(t, h, deviceID) != 1 {
		t.Fatal("an edited body must replace the old text in place")
	}
}

func TestSameBodyUnderDifferentKeysAreDifferentMessages(t *testing.T) {
	h := newHarness(t)
	phone, _ := h.connectedPhone(simKey(0))
	one := phone.upsertKeyed("p1:1000", "synthetic identical ocelot")
	two := phone.upsertKeyed("p2:1000", "synthetic identical ocelot")
	two.Message.OccurredAt = one.Message.OccurredAt
	phone.write(one)
	phone.write(two)
	phone.awaitAck(two.Sequence)
	if rows := messageRows(t, h, phone.pairing.DeviceID); rows != 2 {
		t.Fatalf("two keys are two messages even with identical content, got %d", rows)
	}
	var search MessagePage
	h.mustTool("handsetbridge_search_messages", map[string]any{"query": "ocelot"}, &search)
	if len(search.Items) != 2 || search.Items[0].MessageID == search.Items[1].MessageID {
		t.Fatalf("search should show both messages: %#v", search.Items)
	}
}

func TestSameMessageKeyOnTwoDevicesDoesNotCollide(t *testing.T) {
	h := newHarness(t)
	first, _ := h.connectedPhone(simKey(0))
	second, _ := h.connectedPhone(simKey(0))
	a := first.upsertKeyed("p7:5000", "synthetic shared-key lynx")
	b := second.upsertKeyed("p7:5000", "synthetic shared-key lynx")
	first.write(a)
	first.awaitAck(a.Sequence)
	second.write(b)
	second.awaitAck(b.Sequence)

	for _, phone := range []*testPhone{first, second} {
		if rows := messageRows(t, h, phone.pairing.DeviceID); rows != 1 {
			t.Fatalf("device %s should own exactly one message, got %d", phone.pairing.DeviceID, rows)
		}
	}
	var search MessagePage
	h.mustTool("handsetbridge_search_messages", map[string]any{"query": "lynx"}, &search)
	if len(search.Items) != 2 || search.Items[0].DeviceID == search.Items[1].DeviceID ||
		search.Items[0].MessageID == search.Items[1].MessageID {
		t.Fatalf("each device keeps its own copy: %#v", search.Items)
	}
}

func TestMessageIDDerivationIsScopedAndUnambiguous(t *testing.T) {
	base := messageIDForKey("user", "device", "key")
	if base != messageIDForKey("user", "device", "key") {
		t.Fatal("derivation must be stable")
	}
	for name, other := range map[string]string{
		"user":      messageIDForKey("user-2", "device", "key"),
		"device":    messageIDForKey("user", "device-2", "key"),
		"key":       messageIDForKey("user", "device", "key2"),
		"shifted 1": messageIDForKey("userd", "evice", "key"),
		"shifted 2": messageIDForKey("user", "devicek", "ey"),
	} {
		if other == base {
			t.Fatalf("a different %s must give a different message id", name)
		}
	}
	if !strings.HasPrefix(base, "msg_") || len(base) != len("msg_")+64 {
		t.Fatalf("unexpected message id shape %q", base)
	}
}

// rawUpsert is a hand-built upsert frame whose message object starts with the
// given JSON fragment (a "message_key" member, or nothing).
func rawUpsert(p *testPhone, fragment string) []byte {
	return []byte(`{"v":1,"type":"message.upsert","stream_id":"` + p.pairing.StreamID + `","seq":` +
		strconv.FormatInt(p.seq+1, 10) + `,"event_id":"00000000-0000-4000-8000-000000000999","message":{` + fragment +
		`"sim_id":"","address_original":"+15550101","direction":"incoming",` +
		`"occurred_at":"2026-12-01T00:00:00Z","read":true,"body":"synthetic invalid key"}}`)
}

func TestInvalidMessageKeyClosesTheConnectionAndStoresNothing(t *testing.T) {
	h := newHarness(t)
	pairing := h.pair("Key validation phone")
	tests := []struct{ name, fragment string }{
		{"missing key", ``},
		{"empty key", `"message_key":"",`},
		{"null key", `"message_key":null,`},
		{"illegal space", `"message_key":"p1 2",`},
		{"illegal slash", `"message_key":"p1/2",`},
		{"non-ASCII", `"message_key":"p\u00e91",`},
		{"65 characters", `"message_key":"` + strings.Repeat("k", 65) + `",`},
		{"unknown message field", `"message_key":"ok","extra":1,`},
	}
	for _, test := range tests {
		t.Log("case:", test.name)
		phone := h.connect(pairing)
		phone.hello(helloOptions{SendingEnabled: true, SIMs: []helloSIM{simKey(0)}})
		phone.writeRaw(websocket.MessageText, rawUpsert(phone, test.fragment))
		phone.expectFatal("INVALID_FRAME")
		h.waitOnline(pairing.DeviceID, false)
		if rows := messageRows(t, h, pairing.DeviceID); rows != 0 {
			t.Fatalf("%s: an invalid frame stored %d messages", test.name, rows)
		}
		if seq := queryInt(t, h.vault, `SELECT last_seq FROM vault.device_streams WHERE device_id=?`, pairing.DeviceID); seq != 0 {
			t.Fatalf("%s: an invalid frame advanced the stream to %d", test.name, seq)
		}
	}

	// The boundary cases of the allowed alphabet and length are accepted.
	phone := h.connect(pairing)
	phone.hello(helloOptions{SendingEnabled: true, SIMs: []helloSIM{simKey(0)}})
	for _, key := range []string{"a", "p19:1797929252219", "c123e4567-e89b-42d3-a456-426614174000", "A.b_c-d:9", strings.Repeat("k", 64)} {
		frame := phone.upsertKeyed(key, "valid key "+key)
		phone.write(frame)
		phone.awaitAck(frame.Sequence)
	}
}

func TestIdenticalMessageReplayIsANoOpAndAChangedKeyIsRejected(t *testing.T) {
	h := newHarness(t)
	phone, _ := h.connectedPhone(simKey(0))
	frame := phone.upsertKeyed("p3:3000", "synthetic replay gecko")
	phone.write(frame)
	phone.awaitAck(frame.Sequence)
	revision := queryInt(t, h.vault, `SELECT messages_revision FROM vault.devices WHERE device_id=?`, phone.pairing.DeviceID)

	phone.write(frame)
	phone.awaitAck(frame.Sequence)
	if rows := messageRows(t, h, phone.pairing.DeviceID); rows != 1 {
		t.Fatalf("identical replay changed the message count: %d", rows)
	}
	if got := queryInt(t, h.vault, `SELECT messages_revision FROM vault.devices WHERE device_id=?`, phone.pairing.DeviceID); got != revision {
		t.Fatalf("identical replay touched the stored message: revision %d -> %d", revision, got)
	}

	changed := frame
	changed.Message.MessageKey = "p3:3001"
	phone.write(changed)
	phone.expectFatal("INVALID_FRAME")
	if rows := messageRows(t, h, phone.pairing.DeviceID); rows != 1 ||
		queryInt(t, h.vault, `SELECT COUNT(*) FROM vault.messages WHERE message_id=?`,
			messageIDForKey(testUser, phone.pairing.DeviceID, "p3:3000")) != 1 {
		t.Fatalf("a changed replay must not store anything: %d rows", rows)
	}
}

func TestRewoundFullReuploadLeavesTheMessagesUnchanged(t *testing.T) {
	h := newHarness(t)
	phone, ack := h.connectedPhone(simKey(0))
	deviceID, simID := phone.pairing.DeviceID, ack.SIMs[0].SIMID
	upload := func() int64 {
		var last int64
		for i := 1; i <= 5; i++ {
			frame := phone.upsertKeyed("p"+strconv.Itoa(i)+":1000", "synthetic rewound narwhal "+strconv.Itoa(i))
			frame.Message.SIMID = simID
			// A rewound upload reads the same provider rows, so their content is identical.
			frame.Message.OccurredAt = time.Date(2026, 12, 1, 0, 0, i, 0, time.UTC)
			phone.write(frame)
			last = frame.Sequence
		}
		phone.awaitAck(last)
		return last
	}
	upload()
	revision := queryInt(t, h.vault, `SELECT messages_revision FROM vault.devices WHERE device_id=?`, deviceID)
	conversation := listConversations(t, h, deviceID, simID)
	if messageRows(t, h, deviceID) != 5 || len(conversation.Items) != 1 {
		t.Fatalf("setup: expected 5 messages in one conversation, got %d / %#v", messageRows(t, h, deviceID), conversation.Items)
	}

	last := upload() // every key again, all event_ids new
	if last != 10 {
		t.Fatalf("test setup: expected 10 frames in the stream, got %d", last)
	}
	if rows := messageRows(t, h, deviceID); rows != 5 {
		t.Fatalf("a rewound re-upload duplicated messages: %d rows", rows)
	}
	if hits := ftsHits(t, h, "narwhal"); hits != 5 {
		t.Fatalf("the full-text index must keep one entry per message, got %d", hits)
	}
	var search MessagePage
	h.mustTool("handsetbridge_search_messages", map[string]any{"query": "narwhal"}, &search)
	if len(search.Items) != 5 {
		t.Fatalf("search must still return each message once: %d", len(search.Items))
	}
	if after := listConversations(t, h, deviceID, simID); len(after.Items) != 1 {
		t.Fatalf("a rewound re-upload duplicated conversations: %#v", after.Items)
	}
	if got := queryInt(t, h.vault, `SELECT messages_revision FROM vault.devices WHERE device_id=?`, deviceID); got != revision {
		t.Fatalf("unchanged messages must not bump the revision (cursors stay valid): %d -> %d", revision, got)
	}
}

func TestOutgoingSendUploadedUnderItsCommandKeyIsOneRow(t *testing.T) {
	h := newHarness(t)
	phone, ack := h.connectedPhone(simKey(0))
	deviceID, simID := phone.pairing.DeviceID, ack.SIMs[0].SIMID
	command := mustSend(t, h, sendArgs(deviceID, simID, "synthetic outgoing capybara", nil))
	frame := phone.command()
	phone.received(frame.CommandID)
	phone.expectCommandAck(phone.report(frame, "submitted", false, "", submittedParts(time.Now().UTC())), "submitted")

	// The gateway keeps the send in its ledger only; the message list comes from the phone.
	if rows := messageRows(t, h, deviceID); rows != 0 {
		t.Fatalf("the gateway must not invent its own outgoing message row, found %d", rows)
	}

	key := "c" + command.CommandID
	upload := func(simID string) {
		frame := phone.upsertKeyed(key, "synthetic outgoing capybara")
		frame.Message.Direction, frame.Message.AddressOriginal, frame.Message.SIMID = "outgoing", "+15550100", simID
		phone.write(frame)
		phone.awaitAck(frame.Sequence)
	}
	upload("")
	upload(simID)
	upload(simID)
	if rows := queryInt(t, h.vault, `SELECT COUNT(*) FROM vault.messages WHERE device_id=? AND direction='outgoing'`, deviceID); rows != 1 {
		t.Fatalf("a send uploaded under its command key must be exactly one row, got %d", rows)
	}
	var search MessagePage
	h.mustTool("handsetbridge_search_messages", map[string]any{"query": "capybara", "direction": "outgoing"}, &search)
	if len(search.Items) != 1 || search.Items[0].SIMID == nil || *search.Items[0].SIMID != simID {
		t.Fatalf("search should show the one outgoing message on the send SIM: %#v", search.Items)
	}
}
