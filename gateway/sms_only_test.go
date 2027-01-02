package gateway

import (
	"strings"
	"testing"
	"time"
)

func TestGatewayRejectsNonSMSInput(t *testing.T) {
	h := newHarness(t)
	client := h.apiClient(testUser, "sms", "metadata", "bodies", "send")
	tools, err := client.viaMCP().session.ListTools(h.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(tools.Tools) != 12 {
		t.Fatalf("expected seven SMS operations, two contact reads and three contact edits, got %d", len(tools.Tools))
	}
	client.reject("send_whatsapp", map[string]any{}, 404, "NOT_FOUND")
	client.reject("search_messages", map[string]any{"query": "test", "channel": "whatsapp"}, 400, "INVALID_ARGUMENT")

	pairing := h.pair("Synthetic phone")
	phone := h.connect(pairing)
	phone.write(struct {
		helloFrame
		Line map[string]any `json:"whatsapp"`
	}{helloFrame{
		Version: 1, Type: "hello", StreamID: pairing.StreamID, AppVersion: "0.2.0-test", AndroidSDK: 34,
		Clock: time.Now().UTC(), SIMs: []helloSIM{}, KnownCommands: []string{},
	}, map[string]any{"key": reservedLineKey, "sending_enabled": true}})
	phone.expectFatal("INVALID_FRAME")

	for _, change := range []func(*PhoneFrame){
		func(frame *PhoneFrame) { frame.Message.Channel = "whatsapp" },
		func(frame *PhoneFrame) { frame.Message.SIMID = reservedLinePrefix + "0123456789abcdef" },
	} {
		phone = h.connect(pairing)
		phone.hello(helloOptions{SIMs: []helloSIM{simKey(0)}})
		frame := phone.upsertFrame("synthetic")
		change(&frame)
		phone.write(frame)
		phone.expectFatal("INVALID_FRAME")
	}
}

// Schema v10 lets an experimental build store a reserved, non-SMS line with its
// own commands. This build must neither list, use nor dispatch them.
func TestGatewayIgnoresReservedLineRows(t *testing.T) {
	h := newHarness(t)
	pairing, simID := h.offlineDevice(simKey(0))
	reserved := reservedLinePrefix + "0123456789abcdef"
	if _, err := h.vault.conn.ExecContext(h.ctx, `INSERT INTO vault.device_sims
		(user_id, device_id, sim_id, sim_key, slot, subscription_id, carrier, display_name, epoch, active, updated_at)
		VALUES(?, ?, ?, ?, -1, -1, 'Line', 'Line', 1, 1, ?)`,
		testUser, pairing.DeviceID, reserved, reservedLineKey, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	if sims := h.device(pairing.DeviceID).SIMs; len(sims) != 1 || sims[0].SIMID != simID {
		t.Fatalf("reserved line listed: %#v", sims)
	}
	if _, text := h.send(queueArgs(pairing.DeviceID, reserved, "reserved")); !strings.Contains(text, "NOT_FOUND") {
		t.Fatalf("send through the reserved line: %q", text)
	}
	legacy, text := h.send(queueArgs(pairing.DeviceID, simID, "legacy"))
	if text != "" {
		t.Fatal(text)
	}
	if _, err := h.vault.conn.ExecContext(h.ctx, `UPDATE vault.send_commands SET channel='whatsapp', sim_id=?
		WHERE command_id=?`, reserved, legacy.CommandID); err != nil {
		t.Fatal(err)
	}
	queued, text := h.send(queueArgs(pairing.DeviceID, simID, "queued"))
	if text != "" {
		t.Fatal(text)
	}

	phone := h.connect(pairing)
	phone.hello(helloOptions{SendingEnabled: true, SIMs: []helloSIM{simKey(0)}})
	if command := phone.command(); command.CommandID != queued.CommandID {
		t.Fatalf("dispatched %s, want only %s", command.CommandID, queued.CommandID)
	}
	phone.expectSilence(300 * time.Millisecond)
}
