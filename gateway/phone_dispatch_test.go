package gateway

import (
	"strings"
	"sync"
	"testing"
	"time"
)

const silence = 300 * time.Millisecond

func mustSend(t *testing.T, h *gatewayHarness, args map[string]any) SendCommand {
	t.Helper()
	command, text := h.send(args)
	if text != "" {
		t.Fatalf("send_sms failed: %s", text)
	}
	return command
}

func expectCode(t *testing.T, text, code string) {
	t.Helper()
	if !strings.HasPrefix(text, code) {
		t.Fatalf("error %q does not start with the stable code %s", text, code)
	}
}

func submittedParts(at time.Time) []CommandPart {
	return []CommandPart{{Index: 0, State: "sent", ResultCode: -1, At: at}}
}

func TestSendDispatchesImmediatelyAndReportsFlowBackToMCP(t *testing.T) {
	h := newHarness(t)
	phone, ack := h.connectedPhone(simKey(0))
	sim := ack.SIMs[0]

	before := time.Now()
	command := mustSend(t, h, sendArgs(phone.pairing.DeviceID, sim.SIMID, "synthetic ping", nil))
	if command.State != "dispatched" || command.AllowQueue || command.SubmittedAt != nil {
		t.Fatalf("an online send is dispatched before the call returns: %#v", command)
	}
	if window := command.ExpiresAt.Sub(before); window < 100*time.Second || window > 125*time.Second {
		t.Fatalf("default dispatch window should be two minutes, got %s", window)
	}

	frame := phone.command()
	if frame.CommandID != command.CommandID || frame.SIMID != sim.SIMID || frame.SIMKey != sim.Key ||
		frame.SIMEpoch != 1 || frame.Recipient != "+15550100" || frame.Text != "synthetic ping" ||
		!frame.ExpiresAt.Equal(command.ExpiresAt) {
		t.Fatalf("command frame does not match the ledger row: %#v vs %#v", frame, command)
	}
	if got := h.status(command.CommandID).State; got != "dispatched" {
		t.Fatalf("the claim must be committed before the frame is visible, got %s", got)
	}

	phone.received(frame.CommandID)
	submitted := phone.report(frame, "submitted", false, "", submittedParts(time.Now().UTC()))
	phone.expectCommandAck(submitted, "submitted")
	var viaMCP SendCommand
	h.mustTool("handsetbridge_get_send_status", map[string]any{"command_id": command.CommandID}, &viaMCP)
	if viaMCP.State != "submitted" || viaMCP.SubmittedAt == nil || len(viaMCP.Parts) != 1 ||
		viaMCP.Parts[0].State != "sent" || viaMCP.Parts[0].ResultCode != -1 {
		t.Fatalf("submitted report was not persisted with its parts: %#v", viaMCP)
	}

	delivered := phone.report(frame, "delivered", false, "", []CommandPart{
		{Index: 0, State: "delivered", ResultCode: 0, At: time.Now().UTC()},
	})
	phone.expectCommandAck(delivered, "delivered")
	h.mustTool("handsetbridge_get_send_status", map[string]any{"command_id": command.CommandID}, &viaMCP)
	if viaMCP.State != "delivered" || viaMCP.DeliveredAt == nil || viaMCP.Parts[0].State != "delivered" {
		t.Fatalf("delivered report was not persisted: %#v", viaMCP)
	}
	states := make([]string, 0, len(viaMCP.History))
	for _, step := range viaMCP.History {
		states = append(states, step.State)
	}
	if strings.Join(states, ",") != "queued,dispatched,submitted,delivered" {
		t.Fatalf("unexpected history %v", states)
	}

	// An identical replay is acknowledged again and changes nothing.
	phone.write(delivered)
	phone.expectCommandAck(delivered, "delivered")
	h.mustTool("handsetbridge_get_send_status", map[string]any{"command_id": command.CommandID}, &viaMCP)
	if len(viaMCP.History) != len(states) {
		t.Fatalf("a duplicate report changed the history: %#v", viaMCP.History)
	}
	// The same event_id with different content is a conflict, not an update.
	conflicting := delivered
	conflicting.Reason = "something else"
	phone.write(conflicting)
	phone.expectInvalidReport(command.CommandID)
	if h.dispatchCount(command.CommandID) != 1 {
		t.Fatal("reports must never cause a redispatch")
	}
}

func TestInvalidReportsAreRejectedWithoutClosingTheSocket(t *testing.T) {
	h := newHarness(t)
	phone, ack := h.connectedPhone(simKey(0))
	command := mustSend(t, h, sendArgs(phone.pairing.DeviceID, ack.SIMs[0].SIMID, "synthetic ping", nil))
	frame := phone.command()
	phone.received("00000000-0000-4000-8000-0000000000ff") // unknown commands are ignored, not fatal

	stale := frame
	stale.DeliveryToken = strings.Repeat("0", 64)
	invalid := []struct {
		name  string
		frame commandReportFrame
	}{
		{"unknown state", phone.report(frame, "bogus", false, "", nil)},
		{"delivered before submitted", phone.report(frame, "delivered", false, "", nil)},
		{"cancelled without a cancel request", phone.report(frame, "cancelled", true, "", nil)},
		{"wrong delivery token", phone.report(stale, "submitted", false, "", nil)},
		{"control character in reason", phone.report(frame, "failed", false, "bad\x07reason", nil)},
		{"duplicate part index", phone.report(frame, "submitted", false, "", []CommandPart{
			{Index: 0, State: "sent", At: time.Now().UTC()}, {Index: 0, State: "sent", At: time.Now().UTC()},
		})},
		{"unknown part state", phone.report(frame, "submitted", false, "", []CommandPart{
			{Index: 0, State: "teleported", At: time.Now().UTC()},
		})},
	}
	for _, test := range invalid {
		t.Log("case:", test.name)
		phone.expectInvalidReport(command.CommandID)
	}
	phone.barrier()
	if got := h.status(command.CommandID); got.State != "dispatched" || len(got.Parts) != 0 {
		t.Fatalf("rejected reports changed the command: %#v", got)
	}

	foreign := phone.report(commandFrame{CommandID: "00000000-0000-4000-8000-0000000000fe", DeliveryToken: frame.DeliveryToken},
		"submitted", false, "", nil)
	phone.expectInvalidReport(foreign.CommandID)
	phone.barrier()
}

func TestFailureReasonAndLateReportsRefineOutcomeWithoutResending(t *testing.T) {
	h := newHarness(t)
	phone, ack := h.connectedPhone(simKey(0))
	command := mustSend(t, h, sendArgs(phone.pairing.DeviceID, ack.SIMs[0].SIMID, "synthetic ping", nil))
	frame := phone.command()
	phone.received(frame.CommandID)

	unknown := phone.report(frame, "outcome-unknown", false, "the app was killed while sending", nil)
	phone.expectCommandAck(unknown, "outcome-unknown")
	if got := h.status(command.CommandID); got.State != "outcome-unknown" || got.Reason != "the app was killed while sending" {
		t.Fatalf("outcome-unknown with reason not persisted: %#v", got)
	}

	late := phone.report(frame, "submitted", false, "", submittedParts(time.Now().UTC()))
	phone.expectCommandAck(late, "submitted")
	done := phone.report(frame, "delivered", false, "", nil)
	phone.expectCommandAck(done, "delivered")
	got := h.status(command.CommandID)
	if got.State != "delivered" || len(got.Parts) != 1 {
		t.Fatalf("late reports did not refine the outcome: %#v", got)
	}
	phone.report(frame, "failed", false, "too late", nil)
	phone.expectInvalidReport(command.CommandID)

	phone.disconnect()
	h.waitOnline(phone.pairing.DeviceID, false)
	again := h.connect(phone.pairing)
	again.hello(helloOptions{SendingEnabled: true, SIMs: []helloSIM{simKey(0)}, Known: []string{frame.CommandID}})
	again.expectSilence(silence)
	if h.dispatchCount(command.CommandID) != 1 {
		t.Fatal("a refined outcome must never lead to another dispatch")
	}
}

func TestQueuedCommandsAreDispatchedInOrderOnConnect(t *testing.T) {
	h := newHarness(t)
	pairing, simID := h.offlineDevice(simKey(0))
	first := mustSend(t, h, queueArgs(pairing.DeviceID, simID, "first"))
	second := mustSend(t, h, queueArgs(pairing.DeviceID, simID, "second"))
	if first.State != "queued" || second.State != "queued" || !first.AllowQueue {
		t.Fatalf("offline sends must wait in the queue: %#v %#v", first, second)
	}

	phone := h.connect(pairing)
	phone.hello(helloOptions{SendingEnabled: true, SIMs: []helloSIM{simKey(0)}})
	if got := phone.command(); got.CommandID != first.CommandID || got.Text != "first" {
		t.Fatalf("expected the oldest command first, got %#v", got)
	}
	if got := phone.command(); got.CommandID != second.CommandID || got.Text != "second" {
		t.Fatalf("expected the second command next, got %#v", got)
	}
	phone.expectSilence(silence)
	for _, id := range []string{first.CommandID, second.CommandID} {
		if h.status(id).State != "dispatched" || h.dispatchCount(id) != 1 {
			t.Fatalf("command %s should be dispatched exactly once", id)
		}
	}
}

func TestClaimRechecksGrantAndExpiry(t *testing.T) {
	h := newHarness(t)
	pairing, simID := h.offlineDevice(simKey(0))

	temp, _ := testKey(t, testUser, "temp-client", []string{"send"}, nil)
	if err := h.vault.StoreAPIKey(h.ctx, temp); err != nil {
		t.Fatal(err)
	}
	revokedSoon, err := h.vault.CreateSend(h.ctx, SendRequest{
		UserID: testUser, ClientID: "temp-client", DeviceID: pairing.DeviceID, SIMID: simID,
		Recipient: "+15550100", Text: "grant revoked", AllowQueue: true, ExpiresAt: timePtr(time.Now().Add(time.Hour)),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.vault.RevokeAPIKey(h.ctx, testUser, temp.KeyID); err != nil {
		t.Fatal(err)
	}
	shortLived := mustSend(t, h, sendArgs(pairing.DeviceID, simID, "expires while offline", map[string]any{
		"allow_queue": true, "expires_at": time.Now().Add(400 * time.Millisecond).UTC().Format(time.RFC3339Nano),
	}))
	time.Sleep(600 * time.Millisecond)

	phone := h.connect(pairing)
	phone.hello(helloOptions{SendingEnabled: true, SIMs: []helloSIM{simKey(0)}})
	phone.expectSilence(silence)
	if got := h.status(shortLived.CommandID).State; got != "expired" {
		t.Fatalf("a command past its deadline must expire instead of dispatching, got %s", got)
	}
	var state string
	if got, err := h.vault.GetSendStatus(h.ctx, testUser, "temp-client", revokedSoon.CommandID); err != nil {
		t.Fatal(err)
	} else {
		state = got.State
	}
	if state != "queued" {
		t.Fatalf("a command whose send grant was revoked must not be dispatched, got %s", state)
	}
}

func TestQueuedCommandWaitsForItsSIMToReturn(t *testing.T) {
	h := newHarness(t)
	pairing := h.pair("Synthetic phone")
	first := h.connect(pairing)
	ack := first.hello(helloOptions{SendingEnabled: true, SIMs: []helloSIM{simKey(0), simKey(1)}})
	secondSIM := ack.SIMs[1]
	first.disconnect()
	h.waitOnline(pairing.DeviceID, false)
	command := mustSend(t, h, queueArgs(pairing.DeviceID, secondSIM.SIMID, "needs the second SIM"))

	withoutSIM := h.connect(pairing)
	withoutSIM.hello(helloOptions{SendingEnabled: true, SIMs: []helloSIM{simKey(0)}})
	withoutSIM.expectSilence(silence)
	if got := h.status(command.CommandID).State; got != "queued" {
		t.Fatalf("a command for an absent SIM must stay queued, got %s", got)
	}
	_, text := h.send(sendArgs(pairing.DeviceID, secondSIM.SIMID, "online but no SIM", nil))
	expectCode(t, text, "SIM_UNAVAILABLE")
	withoutSIM.disconnect()
	h.waitOnline(pairing.DeviceID, false)

	back := h.connect(pairing)
	back.hello(helloOptions{SendingEnabled: true, SIMs: []helloSIM{simKey(0), simKey(1)}})
	if got := back.command(); got.CommandID != command.CommandID || got.SIMKey != simKey(1).Key || got.SIMEpoch != 2 {
		t.Fatalf("the command must carry the SIM's new epoch: %#v", got)
	}
}

func TestSendingDisabledBlocksDispatchButNotQueueing(t *testing.T) {
	h := newHarness(t)
	pairing := h.pair("Synthetic phone")
	paused := h.connect(pairing)
	ack := paused.hello(helloOptions{SendingEnabled: false, SIMs: []helloSIM{simKey(0)}})
	sim := ack.SIMs[0]
	if device := h.device(pairing.DeviceID); !device.Online || device.SendingEnabled {
		t.Fatalf("a paused phone is online with sending disabled: %#v", device)
	}

	_, text := h.send(sendArgs(pairing.DeviceID, sim.SIMID, "paused", nil))
	expectCode(t, text, "SENDING_PAUSED")
	queued := mustSend(t, h, queueArgs(pairing.DeviceID, sim.SIMID, "wait for the toggle"))
	if queued.State != "queued" {
		t.Fatalf("queued send while paused should stay queued, got %s", queued.State)
	}
	paused.expectSilence(silence)
	paused.disconnect()
	h.waitOnline(pairing.DeviceID, false)

	resumed := h.connect(pairing)
	resumed.hello(helloOptions{SendingEnabled: true, SIMs: []helloSIM{simKey(0)}})
	if got := resumed.command(); got.CommandID != queued.CommandID {
		t.Fatalf("queued command should be delivered once sending is enabled: %#v", got)
	}
}

func TestSendErrorsCarryStableCodes(t *testing.T) {
	h := newHarness(t)
	phone, ack := h.connectedPhone(simKey(0), simKey(1))
	device, sim := phone.pairing.DeviceID, ack.SIMs[0].SIMID
	offlinePairing, offlineSIM := h.offlineDevice(simKey(0))

	_, text := h.send(sendArgs(offlinePairing.DeviceID, offlineSIM, "x", nil))
	expectCode(t, text, "DEVICE_OFFLINE")
	_, text = h.send(sendArgs(device, sim, "x", map[string]any{"allow_queue": true}))
	expectCode(t, text, "INVALID_ARGUMENT")
	_, text = h.send(sendArgs("no-such-device", sim, "x", nil))
	expectCode(t, text, "NOT_FOUND")
	_, text = h.send(sendArgs(device, "sim_unknown", "x", nil))
	expectCode(t, text, "NOT_FOUND")
	_, text = h.send(sendArgs(device, sim, "x", map[string]any{"wait_ms": 10001}))
	expectCode(t, text, "INVALID_ARGUMENT")
	_, text = h.send(sendArgs(device, sim, "x", map[string]any{"wait_ms": -1}))
	expectCode(t, text, "INVALID_ARGUMENT")
	_, text = h.send(sendArgs(device, sim, "   ", nil))
	expectCode(t, text, "INVALID_ARGUMENT")
	if text := h.tool("handsetbridge_get_send_status", map[string]any{"command_id": "unknown"}, nil); !strings.HasPrefix(text, "NOT_FOUND") {
		t.Fatalf("unknown command should be NOT_FOUND, got %q", text)
	}

	keyed := sendArgs(device, sim, "same intent", map[string]any{"idempotency_key": "key-1"})
	first := mustSend(t, h, keyed)
	frame := phone.command()
	replay := mustSend(t, h, keyed)
	if replay.CommandID != first.CommandID || frame.CommandID != first.CommandID {
		t.Fatalf("an idempotent retry must return the original command: %#v", replay)
	}
	phone.expectSilence(silence)
	_, text = h.send(sendArgs(device, sim, "different intent", map[string]any{"idempotency_key": "key-1"}))
	expectCode(t, text, "IDEMPOTENCY_CONFLICT")

	phone.received(frame.CommandID)
	submitted := phone.report(frame, "submitted", false, "", nil)
	phone.expectCommandAck(submitted, "submitted")
	text = h.tool("handsetbridge_cancel_send", map[string]any{"command_id": first.CommandID}, nil)
	expectCode(t, text, "TOO_LATE")
}

func TestHourlySendBudget(t *testing.T) {
	h := newHarness(t, WithMaxSendsPerHour(2))
	phone, ack := h.connectedPhone(simKey(0))
	if ack.Limits.MaxSendsPerHour != 2 {
		t.Fatalf("hello_ack must advertise the budget, got %d", ack.Limits.MaxSendsPerHour)
	}
	device, sim := phone.pairing.DeviceID, ack.SIMs[0].SIMID
	first := mustSend(t, h, sendArgs(device, sim, "one", map[string]any{"idempotency_key": "budget-1"}))
	mustSend(t, h, sendArgs(device, sim, "two", nil))
	_, text := h.send(sendArgs(device, sim, "three", nil))
	expectCode(t, text, "RATE_LIMITED")
	replay := mustSend(t, h, sendArgs(device, sim, "one", map[string]any{"idempotency_key": "budget-1"}))
	if replay.CommandID != first.CommandID {
		t.Fatal("an idempotent retry must not consume or be blocked by the budget")
	}
	phone.command()
	phone.command()
	phone.expectSilence(silence)
}

func TestWaitMSReturnsTheFirstStateBeyondDispatched(t *testing.T) {
	h := newHarness(t)
	phone, ack := h.connectedPhone(simKey(0))
	device, sim := phone.pairing.DeviceID, ack.SIMs[0].SIMID

	pending := h.sendAsync(sendArgs(device, sim, "answered", map[string]any{"wait_ms": 5000}))
	frame := phone.command()
	time.Sleep(150 * time.Millisecond)
	phone.received(frame.CommandID)
	phone.expectCommandAck(phone.report(frame, "submitted", false, "", nil), "submitted")
	select {
	case outcome := <-pending:
		if outcome.err != nil || outcome.text != "" || outcome.command.State != "submitted" ||
			outcome.command.CommandID != frame.CommandID {
			t.Fatalf("wait_ms should return the submitted state: %#v", outcome)
		}
	case <-time.After(waitFor):
		t.Fatal("send_sms did not return after the phone reported")
	}

	start := time.Now()
	silent := h.sendAsync(sendArgs(device, sim, "unanswered", map[string]any{"wait_ms": 400}))
	phone.command()
	select {
	case outcome := <-silent:
		elapsed := time.Since(start)
		if outcome.err != nil || outcome.text != "" || outcome.command.State != "dispatched" ||
			elapsed < 350*time.Millisecond || elapsed > 3*time.Second {
			t.Fatalf("wait_ms must give up with the current state after the wait: %#v after %s", outcome, elapsed)
		}
	case <-time.After(waitFor):
		t.Fatal("send_sms ignored wait_ms")
	}
}

func TestCancelQueuedCommandNeverReachesThePhone(t *testing.T) {
	h := newHarness(t)
	pairing, simID := h.offlineDevice(simKey(0))
	queued := mustSend(t, h, queueArgs(pairing.DeviceID, simID, "changed my mind"))
	var cancelled SendCommand
	h.mustTool("handsetbridge_cancel_send", map[string]any{"command_id": queued.CommandID}, &cancelled)
	if cancelled.State != "cancelled" {
		t.Fatalf("a queued command is cancelled immediately, got %s", cancelled.State)
	}
	phone := h.connect(pairing)
	phone.hello(helloOptions{SendingEnabled: true, SIMs: []helloSIM{simKey(0)}})
	phone.expectSilence(silence)
}

func TestCancelOfDispatchedCommandIsForwardedToThePhone(t *testing.T) {
	h := newHarness(t)
	phone, ack := h.connectedPhone(simKey(0))
	command := mustSend(t, h, sendArgs(phone.pairing.DeviceID, ack.SIMs[0].SIMID, "cancel me", nil))
	frame := phone.command()
	phone.received(frame.CommandID)
	phone.barrier()

	var requested SendCommand
	h.mustTool("handsetbridge_cancel_send", map[string]any{"command_id": command.CommandID}, &requested)
	if requested.State != "dispatched" || !requested.CancellationRequested {
		t.Fatalf("cancelling a dispatched command only records the request: %#v", requested)
	}
	var cancel cancelFrame
	phone.expect("command.cancel", &cancel)
	if cancel.CommandID != command.CommandID || cancel.Version != 1 {
		t.Fatalf("unexpected cancel frame %#v", cancel)
	}
	report := phone.report(frame, "cancelled", true, "", nil)
	phone.expectCommandAck(report, "cancelled")
	if got := h.status(command.CommandID).State; got != "cancelled" {
		t.Fatalf("the phone's cancelled report settles the command, got %s", got)
	}
}

func TestPendingCancellationIsReplayedAfterReconnect(t *testing.T) {
	h := newHarness(t)
	phone, ack := h.connectedPhone(simKey(0))
	confirmed := mustSend(t, h, sendArgs(phone.pairing.DeviceID, ack.SIMs[0].SIMID, "confirmed", nil))
	confirmedFrame := phone.command()
	phone.received(confirmedFrame.CommandID)
	unconfirmed := mustSend(t, h, sendArgs(phone.pairing.DeviceID, ack.SIMs[0].SIMID, "never seen", nil))
	phone.command()
	phone.barrier()
	phone.disconnect()
	h.waitOnline(phone.pairing.DeviceID, false)

	for _, id := range []string{confirmed.CommandID, unconfirmed.CommandID} {
		var requested SendCommand
		h.mustTool("handsetbridge_cancel_send", map[string]any{"command_id": id}, &requested)
		if requested.State != "dispatched" || !requested.CancellationRequested {
			t.Fatalf("offline cancel of a dispatched command is recorded: %#v", requested)
		}
	}

	again := h.connect(phone.pairing)
	again.hello(helloOptions{SendingEnabled: true, SIMs: []helloSIM{simKey(0)}})
	// The command the phone never saw is redelivered, followed by its cancel.
	redelivered := again.command()
	if redelivered.CommandID != unconfirmed.CommandID {
		t.Fatalf("unexpected redelivery %#v", redelivered)
	}
	var cancel cancelFrame
	again.expect("command.cancel", &cancel)
	if cancel.CommandID != unconfirmed.CommandID {
		t.Fatalf("redelivery must be followed by its cancel, got %#v", cancel)
	}
	again.expect("command.cancel", &cancel)
	if cancel.CommandID != confirmed.CommandID {
		t.Fatalf("the pending cancel of the confirmed command is replayed, got %#v", cancel)
	}
	again.expectSilence(silence)
}

func TestConfirmedCommandsAreNeverDispatchedAgain(t *testing.T) {
	h := newHarness(t)
	pairing, simID := h.offlineDevice(simKey(0))
	a := mustSend(t, h, queueArgs(pairing.DeviceID, simID, "confirmed by command.received"))
	b := mustSend(t, h, queueArgs(pairing.DeviceID, simID, "confirmed by a report"))
	c := mustSend(t, h, queueArgs(pairing.DeviceID, simID, "never confirmed"))
	d := mustSend(t, h, queueArgs(pairing.DeviceID, simID, "confirmed by known_commands"))
	frames := map[string]int{}

	phone := h.connect(pairing)
	phone.hello(helloOptions{SendingEnabled: true, SIMs: []helloSIM{simKey(0)}})
	var sent []commandFrame
	for range 4 {
		frame := phone.command()
		frames[frame.CommandID]++
		sent = append(sent, frame)
	}
	for i, want := range []string{a.CommandID, b.CommandID, c.CommandID, d.CommandID} {
		if sent[i].CommandID != want {
			t.Fatalf("frame %d is %s, want %s", i, sent[i].CommandID, want)
		}
	}
	phone.received(a.CommandID)
	phone.expectCommandAck(phone.report(sent[1], "submitted", false, "", nil), "submitted")
	phone.barrier()
	phone.disconnect()
	h.waitOnline(pairing.DeviceID, false)

	// Only c and d are unconfirmed; this phone has d on disk and says so.
	second := h.connect(pairing)
	second.hello(helloOptions{SendingEnabled: true, SIMs: []helloSIM{simKey(0)}, Known: []string{d.CommandID}})
	redelivered := second.command()
	frames[redelivered.CommandID]++
	if redelivered.CommandID != c.CommandID || redelivered.DeliveryToken == sent[2].DeliveryToken {
		t.Fatalf("only the never-confirmed command is redelivered, with a rotated token: %#v", redelivered)
	}
	second.expectSilence(silence)
	// The first delivery's token is dead; only the new one may report.
	second.report(sent[2], "submitted", false, "", nil)
	second.expectInvalidReport(c.CommandID)
	second.write(commandReceivedFrame{Version: 1, Type: "command.received", CommandID: c.CommandID})
	second.barrier()
	second.disconnect()
	h.waitOnline(pairing.DeviceID, false)

	for round := range 4 {
		again := h.connect(pairing)
		again.hello(helloOptions{SendingEnabled: round%2 == 0, SIMs: []helloSIM{simKey(0)}})
		again.expectSilence(silence)
		again.disconnect()
		h.waitOnline(pairing.DeviceID, false)
	}

	for id, want := range map[string]int{a.CommandID: 1, b.CommandID: 1, c.CommandID: 2, d.CommandID: 1} {
		if frames[id] != want || h.dispatchCount(id) != want {
			t.Fatalf("command %s: %d frames, dispatch_count %d, want %d", id, frames[id], h.dispatchCount(id), want)
		}
	}
}

func TestConcurrentCreationAndConnectDispatchEveryCommandOnce(t *testing.T) {
	h := newHarness(t)
	pairing, simID := h.offlineDevice(simKey(0))
	const preQueued, racing = 10, 10
	want := map[string]bool{}
	for i := range preQueued {
		command := mustSend(t, h, queueArgs(pairing.DeviceID, simID, "pre-queued "+string(rune('a'+i))))
		want[command.CommandID] = true
	}

	phone := h.connect(pairing)
	var wg sync.WaitGroup
	outcomes := make(chan sendOutcome, racing)
	for i := range racing {
		wg.Add(1)
		go func() {
			defer wg.Done()
			outcomes <- <-h.sendAsync(queueArgs(pairing.DeviceID, simID, "racing "+string(rune('a'+i))))
		}()
	}
	phone.hello(helloOptions{SendingEnabled: true, SIMs: []helloSIM{simKey(0)}})
	wg.Wait()
	close(outcomes)
	for outcome := range outcomes {
		if outcome.err != nil || outcome.text != "" {
			t.Fatalf("racing send failed: %#v", outcome)
		}
		want[outcome.command.CommandID] = true
	}

	seen := map[string]int{}
	for range preQueued + racing {
		seen[phone.command().CommandID]++
	}
	phone.expectSilence(silence)
	for id := range want {
		if seen[id] != 1 || h.dispatchCount(id) != 1 {
			t.Fatalf("command %s was sent %d times (dispatch_count %d)", id, seen[id], h.dispatchCount(id))
		}
	}
	if len(seen) != len(want) {
		t.Fatalf("phone saw %d distinct commands, want %d", len(seen), len(want))
	}
}

func timePtr(at time.Time) *time.Time { return &at }
