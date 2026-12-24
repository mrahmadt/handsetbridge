package gateway

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestHelloRegistersSIMsAndLiveDeviceState(t *testing.T) {
	h := newHarness(t, WithMaxSendsPerHour(7))
	pairing := h.pair("Synthetic phone")
	phone := h.connect(pairing)
	ack := phone.hello(helloOptions{
		SendingEnabled: true, BackfillPending: true, SIMs: []helloSIM{simKey(0), simKey(1)},
	})
	if ack.Version != 1 || ack.StreamID != pairing.StreamID || ack.Ack != 0 || ack.Limits.MaxSendsPerHour != 7 ||
		ack.ServerTime.IsZero() || !ack.WindowStart.Equal(pairing.WindowStartAt) {
		t.Fatalf("unexpected hello_ack: %#v", ack)
	}
	if len(ack.SIMs) != 2 || ack.SIMs[0].Epoch != 1 || ack.SIMs[1].Epoch != 1 ||
		!strings.HasPrefix(ack.SIMs[0].SIMID, "sim_") || ack.SIMs[0].SIMID == ack.SIMs[1].SIMID ||
		ack.SIMs[0].Key != simKey(0).Key || ack.SIMs[1].Slot != 1 {
		t.Fatalf("unexpected SIM bindings: %#v", ack.SIMs)
	}

	h.waitOnline(pairing.DeviceID, true)
	device := h.device(pairing.DeviceID)
	if !device.Online || !device.SendingEnabled || device.AppVersion != "0.2.0-test" ||
		device.SyncState != "backfilling" || len(device.SIMs) != 2 {
		t.Fatalf("unexpected live device state: %#v", device)
	}
	for _, sim := range device.SIMs {
		if !sim.Active || sim.Epoch != 1 || sim.SIMID == "" {
			t.Fatalf("SIM should be active at epoch 1: %#v", sim)
		}
	}

	phone.write(syncCompleteFrame{Version: 1, Type: "sync.complete", ScannedThrough: time.Now().UTC()})
	phone.barrier()
	if got := h.device(pairing.DeviceID); got.SyncState != "ready" || got.LastSyncAt == nil {
		t.Fatalf("sync.complete did not make the device ready: %#v", got)
	}

	phone.disconnect()
	h.waitOnline(pairing.DeviceID, false)
	if got := h.device(pairing.DeviceID); got.SyncState != "ready" || len(got.SIMs) != 2 {
		t.Fatalf("disconnect lost durable device state: %#v", got)
	}
}

func TestSIMEpochAdvancesWhenSIMReappears(t *testing.T) {
	h := newHarness(t)
	pairing := h.pair("Synthetic phone")
	first := h.connect(pairing)
	ack := first.hello(helloOptions{SendingEnabled: true, SIMs: []helloSIM{simKey(0), simKey(1)}})
	secondSIM := ack.SIMs[1]
	first.disconnect()
	h.waitOnline(pairing.DeviceID, false)

	second := h.connect(pairing)
	ack = second.hello(helloOptions{SendingEnabled: true, SIMs: []helloSIM{simKey(0)}})
	if len(ack.SIMs) != 1 || ack.SIMs[0].Epoch != 1 {
		t.Fatalf("a SIM that stayed present must keep its epoch: %#v", ack.SIMs)
	}
	inactive := false
	for _, sim := range h.device(pairing.DeviceID).SIMs {
		if sim.SIMID == secondSIM.SIMID {
			inactive = !sim.Active
		}
	}
	if !inactive {
		t.Fatal("the SIM missing from hello must be reported inactive")
	}
	second.disconnect()
	h.waitOnline(pairing.DeviceID, false)

	third := h.connect(pairing)
	ack = third.hello(helloOptions{SendingEnabled: true, SIMs: []helloSIM{simKey(0), simKey(1)}})
	if len(ack.SIMs) != 2 || ack.SIMs[1].SIMID != secondSIM.SIMID || ack.SIMs[1].Epoch != 2 || ack.SIMs[0].Epoch != 1 {
		t.Fatalf("a reappearing SIM keeps its sim_id and gets the next epoch: %#v", ack.SIMs)
	}
}

func TestFirstFrameAndHelloValidation(t *testing.T) {
	h := newHarness(t)
	pairing := h.pair("Synthetic phone")
	validHello := func() helloFrame {
		return helloFrame{
			Version: 1, Type: "hello", StreamID: pairing.StreamID, AppVersion: "0.2.0", AndroidSDK: 34,
			Clock: time.Now().UTC(), SIMs: []helloSIM{}, KnownCommands: []string{},
		}
	}
	tooManySIMs := validHello()
	tooManySIMs.SIMs = []helloSIM{simKey(0), simKey(1), simKey(2), simKey(3), simKey(4)}
	otherStream := validHello()
	otherStream.StreamID = "00000000-0000-4000-8000-000000000001"

	tests := []struct {
		name string
		send func(*testPhone)
		code string
	}{
		{"upsert before hello", func(p *testPhone) { p.write(p.upsertFrame("early")) }, "INVALID_FRAME"},
		{"binary frame", func(p *testPhone) { p.writeRaw(websocket.MessageBinary, []byte("{}")) }, "INVALID_FRAME"},
		{"not json", func(p *testPhone) { p.writeRaw(websocket.MessageText, []byte("hello")) }, "INVALID_FRAME"},
		{"unknown field", func(p *testPhone) {
			p.writeRaw(websocket.MessageText, []byte(
				`{"v":1,"type":"hello","stream_id":"`+pairing.StreamID+`","app_version":"1","android_sdk":34,`+
					`"clock":"2026-01-01T00:00:00Z","sending_enabled":true,"backfill_pending":false,`+
					`"sims":[],"known_commands":[],"extra":1}`))
		}, "INVALID_FRAME"},
		{"wrong protocol version", func(p *testPhone) {
			frame := validHello()
			frame.Version = 2
			p.write(frame)
		}, "INVALID_FRAME"},
		{"more than four SIMs", func(p *testPhone) { p.write(tooManySIMs) }, "INVALID_FRAME"},
		{"stream mismatch", func(p *testPhone) { p.write(otherStream) }, "STREAM_MISMATCH"},
	}
	for _, test := range tests {
		t.Log("case:", test.name)
		phone := h.connect(pairing)
		test.send(phone)
		phone.expectFatal(test.code)
		if h.device(pairing.DeviceID).Online {
			t.Fatalf("%s: a connection that failed its handshake must not be online", test.name)
		}
	}
}

func TestOversizedFrameClosesTheConnection(t *testing.T) {
	h := newHarness(t)
	phone, _ := h.connectedPhone(simKey(0))
	phone.writeRaw(websocket.MessageText, []byte(strings.Repeat("x", maxPhoneFrameBytes+1)))
	if status := phone.expectClose(); status != websocket.StatusMessageTooBig {
		t.Fatalf("oversized frame closed with %d, want 1009", status)
	}
	h.waitOnline(phone.pairing.DeviceID, false)
}

func TestPipelinedSyncReplayAndGapRejection(t *testing.T) {
	h := newHarness(t)
	phone, _ := h.connectedPhone(simKey(0))

	frames := []PhoneFrame{
		phone.upsertFrame("synthetic needle one"), phone.upsertFrame("synthetic needle two"),
		phone.upsertFrame("synthetic needle three"), phone.upsertFrame("synthetic needle four"),
		phone.upsertFrame("synthetic needle five"),
	}
	for _, frame := range frames {
		phone.write(frame)
	}
	phone.awaitAck(5)

	var page MessagePage
	h.mustTool("handsetbridge_search_messages", map[string]any{"query": "needle"}, &page)
	if len(page.Items) != 5 {
		t.Fatalf("pipelined messages are not searchable: %d items", len(page.Items))
	}

	phone.write(frames[2])
	phone.awaitAck(5)

	changed := frames[3]
	changed.Message.Body = "tampered replay"
	phone.write(changed)
	phone.expectFatal("INVALID_FRAME")

	h.waitOnline(phone.pairing.DeviceID, false)
	resumed := h.connect(phone.pairing)
	ack := resumed.hello(helloOptions{SendingEnabled: true, SIMs: []helloSIM{simKey(0)}})
	if ack.Ack != 5 {
		t.Fatalf("hello_ack must resume at the committed sequence, got %d", ack.Ack)
	}
	resumed.seq++ // sequence 6 is never sent
	resumed.write(resumed.upsertFrame("gap"))
	resumed.expectFatal("SEQUENCE_GAP")

	h.waitOnline(phone.pairing.DeviceID, false)
	again := h.connect(phone.pairing)
	if ack := again.hello(helloOptions{SendingEnabled: true, SIMs: []helloSIM{simKey(0)}}); ack.Ack != 5 {
		t.Fatalf("a rejected gap must commit nothing, got ack %d", ack.Ack)
	}
	h.mustTool("handsetbridge_search_messages", map[string]any{"query": "needle"}, &page)
	if len(page.Items) != 5 {
		t.Fatalf("replay or rejected frames changed stored messages: %d items", len(page.Items))
	}
}

func TestPartialBatchCommitsItsValidPrefixBeforeTheGapError(t *testing.T) {
	h := newHarness(t)
	phone, _ := h.connectedPhone(simKey(0))
	first := phone.upsertFrame("prefix one")
	second := phone.upsertFrame("prefix two")
	phone.seq++ // skip a sequence number
	gap := phone.upsertFrame("prefix gap")
	phone.write(first)
	phone.write(second)
	phone.write(gap)
	phone.awaitAck(2)
	phone.expectFatal("SEQUENCE_GAP")
}

func TestPhoneMessagesAreSearchableAndReadableThroughMCP(t *testing.T) {
	h := newHarness(t)
	phone, ack := h.connectedPhone(simKey(0))
	frame := phone.upsertFrame("quarterly synthetic zebra report")
	frame.Message.SIMID = ack.SIMs[0].SIMID
	phone.write(frame)
	phone.awaitAck(1)

	var page MessagePage
	h.mustTool("handsetbridge_search_messages", map[string]any{"query": "zebra"}, &page)
	if len(page.Items) != 1 {
		t.Fatalf("search returned %d items", len(page.Items))
	}
	item := page.Items[0]
	if item.DeviceID != phone.pairing.DeviceID || item.Body == nil || *item.Body != "quarterly synthetic zebra report" ||
		item.Direction != "incoming" || item.SIMID == nil || *item.SIMID != ack.SIMs[0].SIMID {
		t.Fatalf("unexpected search hit: %#v", item)
	}
	var read MessagePage
	h.mustTool("handsetbridge_read_messages", map[string]any{"conversation_id": item.ConversationID}, &read)
	if len(read.Items) != 1 || read.Items[0].MessageID != messageIDForKey(testUser, phone.pairing.DeviceID, frame.Message.MessageKey) {
		t.Fatalf("conversation read did not return the synced message: %#v", read.Items)
	}
	if len(read.Freshness) != 1 || !read.Freshness[0].Online {
		t.Fatalf("freshness should expose live device state: %#v", read.Freshness)
	}
}

func TestSecondConnectionReplacesTheFirst(t *testing.T) {
	h := newHarness(t)
	first, ack := h.connectedPhone(simKey(0))
	second := h.connect(first.pairing)
	second.hello(helloOptions{SendingEnabled: true, SIMs: []helloSIM{simKey(0)}})
	if status := first.expectClose(); status != closeReplaced {
		t.Fatalf("replaced connection closed with %d, want 4001", status)
	}
	// The old connection's teardown must not take the device offline.
	time.Sleep(100 * time.Millisecond)
	if !h.device(first.pairing.DeviceID).Online {
		t.Fatal("device went offline when its old connection was replaced")
	}
	command, text := h.send(sendArgs(first.pairing.DeviceID, ack.SIMs[0].SIMID, "to the new socket", nil))
	if text != "" || command.State != "dispatched" {
		t.Fatalf("send to a replaced device: state=%q err=%q", command.State, text)
	}
	if got := second.command(); got.CommandID != command.CommandID {
		t.Fatalf("command went to the wrong connection: %#v", got)
	}
}

func TestRevokedDeviceCannotKeepItsSocket(t *testing.T) {
	h := newHarness(t, withSocketTiming(30*time.Second, 15*time.Second, 50*time.Millisecond))
	phone, ack := h.connectedPhone(simKey(0))
	// One command the phone holds and one queued for later settle on revoke.
	held, text := h.send(sendArgs(phone.pairing.DeviceID, ack.SIMs[0].SIMID, "held by the phone", nil))
	if text != "" {
		t.Fatal(text)
	}
	phone.command()
	phone.disconnect()
	h.waitOnline(phone.pairing.DeviceID, false)
	queued, text := h.send(queueArgs(phone.pairing.DeviceID, ack.SIMs[0].SIMID, "never delivered"))
	if text != "" {
		t.Fatal(text)
	}

	live := h.connect(phone.pairing)
	live.hello(helloOptions{SendingEnabled: false, SIMs: []helloSIM{simKey(0)}})
	if err := h.vault.RevokeDevice(h.ctx, testUser, phone.pairing.DeviceID); err != nil {
		t.Fatal(err)
	}
	live.expectFatal("DEVICE_REVOKED")
	h.waitOnline(phone.pairing.DeviceID, false)

	if _, response, err := h.dial(phone.pairing); err == nil || response == nil || response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("a revoked device must be refused at the door: response=%v err=%v", response, err)
	}
	if got := h.status(held.CommandID); got.State != "outcome-unknown" {
		t.Fatalf("a dispatched command of a revoked device is outcome-unknown, got %s", got.State)
	}
	if got := h.status(queued.CommandID); got.State != "cancelled" {
		t.Fatalf("a queued command of a revoked device is cancelled, got %s", got.State)
	}
}

func TestRevocationIsCaughtOnTheNextFrameToo(t *testing.T) {
	// The periodic check is far too slow to fire; the per-frame check must.
	h := newHarness(t, withSocketTiming(30*time.Second, 15*time.Second, time.Hour))
	phone, _ := h.connectedPhone(simKey(0))
	if err := h.vault.RevokeDevice(h.ctx, testUser, phone.pairing.DeviceID); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond)
	phone.write(phone.upsertFrame("after revoke"))
	phone.expectFatal("DEVICE_REVOKED")
}

func commandsOf(t *testing.T, h *gatewayHarness, deviceID string) int {
	t.Helper()
	return queryInt(t, h.vault, `SELECT COUNT(*) FROM vault.send_commands WHERE device_id=?`, deviceID)
}

func TestRevokedDeviceIsUnknownToMCPClientsEvenWhileItsSocketLingers(t *testing.T) {
	// The revocation sweep is far too slow to fire, so the hub still counts the
	// revoked phone as connected with sending enabled: only the send path itself
	// can refuse it.
	h := newHarness(t, withSocketTiming(30*time.Second, 15*time.Second, time.Hour))
	phone, ack := h.connectedPhone(simKey(0))
	revokedID, revokedSIM := phone.pairing.DeviceID, ack.SIMs[0].SIMID
	other, otherAck := h.connectedPhone(simKey(0))
	otherID, otherSIM := other.pairing.DeviceID, otherAck.SIMs[0].SIMID

	held := mustSend(t, h, sendArgs(revokedID, revokedSIM, "held by the phone", nil))
	phone.command()
	if err := h.vault.RevokeDevice(h.ctx, testUser, revokedID); err != nil {
		t.Fatal(err)
	}
	phone.expectSilence(silence) // the gateway has not noticed the revocation yet

	listed := h.devices()
	if len(listed) != 1 || listed[0].DeviceID != otherID {
		t.Fatalf("a revoked device must not be listed: %#v", listed)
	}

	_, unknown := h.send(sendArgs("no-such-device", revokedSIM, "x", nil))
	expectCode(t, unknown, "NOT_FOUND")
	for name, args := range map[string]map[string]any{
		"allow_queue false": sendArgs(revokedID, revokedSIM, "after revoke", nil),
		"allow_queue true":  queueArgs(revokedID, revokedSIM, "after revoke"),
	} {
		if _, text := h.send(args); text != unknown {
			t.Fatalf("%s: a revoked device must answer exactly like an unknown one: %q vs %q", name, text, unknown)
		}
	}
	if got := commandsOf(t, h, revokedID); got != 1 {
		t.Fatalf("a refused send must not create a command; the device has %d", got)
	}
	phone.expectSilence(silence)

	var status SendCommand
	h.mustTool("handsetbridge_get_send_status", map[string]any{"command_id": held.CommandID}, &status)
	if status.State != "outcome-unknown" {
		t.Fatalf("a command that existed before revocation stays readable, got %s", status.State)
	}

	working := mustSend(t, h, sendArgs(otherID, otherSIM, "other device still works", nil))
	if frame := other.command(); frame.CommandID != working.CommandID {
		t.Fatalf("the healthy device received %s, want %s", frame.CommandID, working.CommandID)
	}
}

func TestRevokedOfflineDeviceIsNotListedAndKeepsItsSettledCommands(t *testing.T) {
	h := newHarness(t)
	pairing, simID := h.offlineDevice(simKey(0))
	queued := mustSend(t, h, queueArgs(pairing.DeviceID, simID, "queued before revoke"))
	if queued.State != "queued" {
		t.Fatalf("setup: got %s", queued.State)
	}
	if err := h.vault.RevokeDevice(h.ctx, testUser, pairing.DeviceID); err != nil {
		t.Fatal(err)
	}

	if listed := h.devices(); len(listed) != 0 {
		t.Fatalf("a revoked device must not be listed: %#v", listed)
	}
	for name, args := range map[string]map[string]any{
		"allow_queue false": sendArgs(pairing.DeviceID, simID, "after revoke", nil),
		"allow_queue true":  queueArgs(pairing.DeviceID, simID, "after revoke"),
	} {
		_, text := h.send(args)
		if text != "NOT_FOUND: device not found" {
			t.Fatalf("%s: got %q", name, text)
		}
	}
	if got := commandsOf(t, h, pairing.DeviceID); got != 1 {
		t.Fatalf("a refused send must not create a command; the device has %d", got)
	}

	var status SendCommand
	h.mustTool("handsetbridge_get_send_status", map[string]any{"command_id": queued.CommandID}, &status)
	if status.State != "cancelled" {
		t.Fatalf("a queued command of a revoked device is cancelled, got %s", status.State)
	}
	if text := h.tool("handsetbridge_cancel_send", map[string]any{"command_id": queued.CommandID}, nil); strings.HasPrefix(text, "NOT_FOUND") {
		t.Fatalf("cancel_send of an existing command must keep working, got %q", text)
	}
}

func TestDeviceRevokedBeforeTheStateMarkerExistedIsHiddenToo(t *testing.T) {
	// Databases revoked by an older gateway only carry the credential flag.
	h := newHarness(t)
	pairing, simID := h.offlineDevice(simKey(0))
	execRaw(t, h.vault, `UPDATE vault.device_credentials SET revoked=1`)
	if queryInt(t, h.vault, `SELECT COUNT(*) FROM vault.devices WHERE sync_state='ready' AND device_id=?`, pairing.DeviceID) != 1 {
		t.Fatal("setup: the legacy device should still be in its ready state")
	}

	if listed := h.devices(); len(listed) != 0 {
		t.Fatalf("a revoked device must not be listed: %#v", listed)
	}
	for _, args := range []map[string]any{
		sendArgs(pairing.DeviceID, simID, "after revoke", nil), queueArgs(pairing.DeviceID, simID, "after revoke"),
	} {
		if _, text := h.send(args); text != "NOT_FOUND: device not found" {
			t.Fatalf("got %q", text)
		}
	}
	all, err := h.vault.ListAllDevices(h.ctx, testUser)
	if err != nil || len(all) != 1 || all[0].SyncState != "revoked" || all[0].SendingEnabled || len(all[0].SIMs) != 0 {
		t.Fatalf("the operator view must show the legacy device as revoked: %#v %v", all, err)
	}
}

func TestRestoredDeviceStaysListedUntilTheOperatorRevokesIt(t *testing.T) {
	h := newHarness(t)
	pairing, _ := h.offlineDevice(simKey(0))
	execRaw(t, h.vault, `UPDATE vault.device_credentials SET revoked=1`,
		`UPDATE vault.devices SET sync_state='restore-required'`)
	listed := h.devices()
	if len(listed) != 1 || listed[0].SyncState != "restore-required" || len(listed[0].SIMs) != 1 {
		t.Fatalf("a restored device keeps its documented restore-required listing: %#v", listed)
	}

	if err := h.vault.RevokeDevice(h.ctx, testUser, pairing.DeviceID); err != nil {
		t.Fatal(err)
	}
	if listed := h.devices(); len(listed) != 0 {
		t.Fatalf("revoking a restored device hides it: %#v", listed)
	}
}

func TestRevokedDeviceHistoryStaysReadableButIsNotPresentedAsLive(t *testing.T) {
	h := newHarness(t)
	phone, ack := h.connectedPhone(simKey(0))
	simID := ack.SIMs[0].SIMID
	frame := phone.upsertFrame("archived synthetic walrus note")
	frame.Message.SIMID = simID
	phone.write(frame)
	phone.awaitAck(1)
	if err := h.vault.RevokeDevice(h.ctx, testUser, phone.pairing.DeviceID); err != nil {
		t.Fatal(err)
	}

	check := func(name string, freshness []Device) {
		t.Helper()
		if len(freshness) != 1 {
			t.Fatalf("%s: freshness %#v", name, freshness)
		}
		device := freshness[0]
		if device.SyncState != "revoked" || device.Online || device.SendingEnabled || len(device.SIMs) != 0 ||
			device.LastSyncAt == nil || device.DeviceID != phone.pairing.DeviceID {
			t.Fatalf("%s: a revoked device must be frozen, not live: %#v", name, device)
		}
	}
	var search MessagePage
	h.mustTool("handsetbridge_search_messages", map[string]any{"query": "walrus"}, &search)
	if len(search.Items) != 1 || search.Items[0].Body == nil || *search.Items[0].Body != "archived synthetic walrus note" {
		t.Fatalf("synced history must stay searchable: %#v", search.Items)
	}
	check("search", search.Freshness)

	var read MessagePage
	h.mustTool("handsetbridge_read_messages", map[string]any{"conversation_id": search.Items[0].ConversationID}, &read)
	if len(read.Items) != 1 {
		t.Fatalf("synced history must stay readable: %#v", read.Items)
	}
	check("read", read.Freshness)

	var conversations ConversationPage
	h.mustTool("handsetbridge_list_conversations",
		map[string]any{"device_id": phone.pairing.DeviceID, "sim_id": simID}, &conversations)
	if len(conversations.Items) != 1 {
		t.Fatalf("synced conversations must stay listed: %#v", conversations.Items)
	}
	check("conversations", conversations.Freshness)
}

func TestGatewayPingsAndDropsAPhoneThatDoesNotPong(t *testing.T) {
	h := newHarness(t, withSocketTiming(500*time.Millisecond, 500*time.Millisecond, time.Hour))
	pairing := h.pair("Synthetic phone")

	healthy := h.connect(pairing)
	healthy.hello(helloOptions{SendingEnabled: true, SIMs: []helloSIM{simKey(0)}})
	time.Sleep(1800 * time.Millisecond)
	if !h.device(pairing.DeviceID).Online {
		t.Fatal("a phone that answers pings must stay connected")
	}
	healthy.disconnect()
	h.waitOnline(pairing.DeviceID, false)

	// Without a running read loop the client library never answers pings.
	deaf, _, err := websocket.Dial(h.ctx, "wss"+strings.TrimPrefix(h.server.URL, "https")+"/phone/ws",
		&websocket.DialOptions{
			HTTPClient: h.server.Client(),
			HTTPHeader: http.Header{"Authorization": {"Bearer " + pairing.DeviceToken}},
		})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = deaf.CloseNow() })
	hello := helloFrame{
		Version: 1, Type: "hello", StreamID: pairing.StreamID, AppVersion: "0.2.0", AndroidSDK: 34,
		Clock: time.Now().UTC(), SIMs: []helloSIM{}, KnownCommands: []string{},
	}
	deafPhone := &testPhone{t: t, h: h, conn: deaf, pairing: pairing}
	deafPhone.write(hello)
	h.waitOnline(pairing.DeviceID, true)
	h.waitOnline(pairing.DeviceID, false)
}
