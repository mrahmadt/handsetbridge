package gateway

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"
)

func TestWebhookOwnerAndInbox(t *testing.T) {
	b := newOwnerBrowser(t)
	ctx, v := t.Context(), b.a.v
	b.post("save-webhook", nil, 401)
	b.cookie = nil
	token := b.setup()
	b.post("enroll", signIn{Token: token, Password: "synthetic password", Code: b.code()}, 200)
	var issued struct{ Token string }
	if err := json.Unmarshal(b.post("save-app", appPolicy{
		Name: "Receiver", AllPhones: true, Grants: []string{"metadata", "bodies"},
	}, 200), &issued); err != nil {
		t.Fatal(err)
	}
	id, _, ok := parseAPIKey(issued.Token)
	if !ok {
		t.Fatal("invalid app credential")
	}
	in := map[string]any{"key_id": id, "url": "https://10.5.2.8:8443/private-path", "incoming": true}
	b.post("save-webhook", in, 400)
	in["private_ip"] = "10.5.2.8"
	in["statuses"] = true
	b.post("save-webhook", in, 400)
	in["statuses"] = false
	var result struct{ Secret string }
	if err := json.Unmarshal(b.post("save-webhook", in, 200), &result); err != nil || result.Secret == "" {
		t.Fatal("missing webhook signing secret")
	}
	code, err := v.CreatePairingCode(ctx, ownerID, time.Now().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	p, err := v.PairDevice(ctx, code, "Fixture", 90)
	if err != nil {
		t.Fatal(err)
	}
	seedSIM(t, v, ownerID, p.DeviceID, "sim-one")
	phone := DevicePrincipal{UserID: ownerID, DeviceID: p.DeviceID}
	emit := func(seq int64, key, direction, sim string, when time.Time) {
		t.Helper()
		event, err := randomUUID()
		if err != nil {
			t.Fatal(err)
		}
		frame := PhoneFrame{Version: 1, Type: "message.upsert", StreamID: p.StreamID, Sequence: seq, EventID: event,
			Message: PhoneMessage{MessageKey: key, Direction: direction, SIMID: sim, OccurredAt: when,
				AddressOriginal: "+15550100", Body: "synthetic private content"}}
		if _, err := v.IngestPhoneFrame(ctx, phone, frame); err != nil {
			t.Fatal(err)
		}
	}
	pending := func(want int) {
		t.Helper()
		if got := queryInt(t, v, "SELECT count(*) FROM vault.webhook_outbox"); got != want {
			t.Fatalf("pending=%d, want %d", got, want)
		}
	}
	now := time.Now().UTC()
	emit(1, "old", "incoming", "sim-one", now.Add(-time.Hour))
	emit(2, "sent", "outgoing", "sim-one", now)
	pending(0)
	emit(3, "new", "incoming", "sim-one", now)
	emit(4, "new", "incoming", "sim-one", now)
	pending(1)
	job := requireWebhook(t, v)
	if job.event.Type != "sms.received" || job.secret != result.Secret ||
		!bytes.Contains(job.event.Data, []byte(`"body":"synthetic private content"`)) ||
		!bytes.Contains(job.event.Data, []byte(`"sender":"+15550100"`)) {
		t.Fatal("missing authorized incoming SMS details")
	}
	state := b.post("state", nil, 200)
	for _, s := range []string{result.Secret, "private-path", "+15550100", "synthetic private content"} {
		if bytes.Contains(state, []byte(s)) {
			t.Fatal("sensitive webhook data in the owner overview")
		}
	}
	b.post("save-app", appPolicy{KeyID: id, Name: "Receiver", Grants: []string{"metadata"}, Scope: []AccessTarget{{DeviceID: p.DeviceID, SIMID: "sim-one"}}}, 200)
	pending(0)
	if allowed, err := v.webhookAllowed(ctx, job); err != nil || allowed {
		t.Fatal("stale content still authorized after permission change")
	}
	emit(5, "other", "incoming", "sim-two", now)
	emit(6, "unknown", "incoming", "", now)
	pending(0)
	emit(7, "allowed", "incoming", "sim-one", now)
	pending(1)
	if bytes.Contains(requireWebhook(t, v).event.Data, []byte(`"body"`)) {
		t.Fatal("metadata-only app got SMS text")
	}
	stale := requireWebhook(t, v)
	emit(8, "allowed", "incoming", "sim-two", now)
	pending(1)
	if ok, err := v.webhookAllowed(ctx, stale); err != nil || ok {
		t.Fatal("corrected SIM was not rechecked before delivery")
	}
	b.post("save-webhook", in, 200)
	pending(0)
	input := map[string]string{"id": id}
	b.post("test-webhook", input, 200)
	test := requireWebhook(t, v)
	if test.event.Type != "webhook.test" || string(test.event.Data) != "{}" || test.secret == result.Secret {
		t.Fatal("test event or replacement secret invalid")
	}
	b.post("remove-webhook", input, 200)
	pending(0)
	b.post("test-webhook", input, 400)
	b.post("save-webhook", in, 200)
	emit(9, "revoked", "incoming", "sim-one", time.Now().Add(time.Second))
	pending(1)
	b.post("revoke-phone", map[string]string{"id": p.DeviceID}, 200)
	pending(0)
	b.post("test-webhook", input, 200)
	b.post("revoke-app", map[string]string{"id": id}, 200)
	pending(0)
}

func requireWebhook(t *testing.T, v *Vault) webhookJob {
	t.Helper()
	job, err := v.nextWebhook(t.Context())
	if err != nil || job == nil {
		t.Fatalf("expected a due webhook: %v", err)
	}
	if ok, err := v.webhookAllowed(t.Context(), *job); err != nil || !ok {
		t.Fatalf("expected allowed event: %v", err)
	}
	return *job
}

func TestWebhookStatusOwnershipAndReplay(t *testing.T) {
	h := newHarness(t)
	p, ack := h.connectedPhone(simKey(0))
	sim := ack.SIMs[0]
	app := h.apiClient(testUser, "shared", "metadata", "bodies", "send")
	sibling := h.apiClient(testUser, "shared", "send")
	execRaw(t, h.vault, `INSERT INTO vault.webhooks(key_id,url,private_ip,secret,incoming,statuses,since)
		SELECT key_id,'https://example.com','','fixture',0,1,'2026-01-01T00:00:00Z' FROM vault.api_keys`)
	args := sendArgs(p.pairing.DeviceID, sim.SIMID, "synthetic notification", map[string]any{"idempotency_key": "one"})
	var command SendCommand
	app.post("send_sms", args, &command)
	app.viaMCP().mustTool("handsetbridge_send_sms", args, &command)
	frame := p.command()
	p.received(frame.CommandID)
	part := p.report(frame, "submitted", false, "", submittedParts(time.Now().UTC()))
	p.expectCommandAck(part, "submitted")
	p.write(part)
	p.expectCommandAck(part, "submitted")
	p.expectCommandAck(p.report(frame, "delivered", false, "", []CommandPart{{Index: 0, State: "delivered", At: time.Now().UTC()}}), "delivered")
	for index, state := range []string{"queued", "dispatched", "submitted", "delivered"} {
		job := requireWebhook(t, h.vault)
		var payload struct {
			Command                string `json:"command_id"`
			Index                  int    `json:"transition_index"`
			State, Recipient, Body string
			Channel                string
		}
		if json.Unmarshal(job.event.Data, &payload) != nil || job.KeyID != app.keyID || job.event.Type != "send.status_changed" ||
			payload.Command != command.CommandID || payload.Index != index || payload.State != state || payload.Channel != channelSMS ||
			payload.Recipient != frame.Recipient || payload.Body != frame.Text {
			t.Fatalf("wrong payload or owner for %s", state)
		}
		if err := h.vault.finishWebhook(h.ctx, job, webhookResult{accepted: true}); err != nil {
			t.Fatal(err)
		}
	}
	if queryInt(t, h.vault, "SELECT COUNT(*) FROM vault.webhook_outbox") != 0 {
		t.Fatal("report replay or sibling key got extra event")
	}
	delete(args, "idempotency_key")
	sibling.viaMCP().mustTool("handsetbridge_send_sms", args, &command)
	job := requireWebhook(t, h.vault)
	if job.KeyID != sibling.keyID || bytes.Contains(job.event.Data, []byte("recipient")) || bytes.Contains(job.event.Data, []byte("body")) {
		t.Fatal("send-only app received private content")
	}
}

func TestWebhookOfflineExpiryWithoutPolling(t *testing.T) {
	h := newHarness(t)
	phone, sim := h.offlineDevice(simKey(0))
	execRaw(t, h.vault, `INSERT INTO vault.webhooks(key_id,url,private_ip,secret,incoming,statuses,since)
		SELECT key_id,'https://example.com','','fixture',0,1,'2026-01-01T00:00:00Z' FROM vault.api_keys`)
	mustSend(t, h, queueArgs(phone.DeviceID, sim, "synthetic expiry"))
	execRaw(t, h.vault, `UPDATE vault.send_commands SET expires_at='2000-01-01T00:00:00Z'`)
	if err := h.vault.expireWebhooks(h.ctx); err != nil {
		t.Fatal(err)
	}
	if queryInt(t, h.vault, `SELECT COUNT(*) FROM vault.webhook_outbox WHERE json_extract(data,'$.state')='expired'`) != 1 {
		t.Fatal("missing expired event")
	}
}

func TestWebhookDestinationApproval(t *testing.T) {
	current := []netip.Addr{netip.MustParseAddr("93.184.216.34")}
	lookup := func(context.Context, string, string) ([]netip.Addr, error) { return current, nil }
	check := func(raw, ip, want string) {
		t.Helper()
		got, err := resolveWebhook(t.Context(), raw, ip, lookup)
		if got != want || (err == nil) != (want != "") {
			t.Fatalf("unexpected destination for %q: %q, %v", raw, got, err)
		}
	}
	const url = "https://app.example/hooks"
	check(url, "", "93.184.216.34:443")
	for _, raw := range []string{"http://app.example", "https://user@app.example", "https://localhost", "https://[::1]",
		"https://127.0.0.1", "https://169.254.169.254", "https://[::ffff:10.0.0.3]", "https://[fe80::1]", "https://app.example:0"} {
		check(raw, "", "")
	}
	current = append(current, netip.MustParseAddr("10.0.0.3"))
	check(url, "", "")
	check(url, "10.0.0.3", "")
	current = current[1:]
	check(url, "", "")
	check(url, "10.0.0.4", "")
	check(url, "10.0.0.3", "10.0.0.3:443")
	check("https://[fd12::4]:9443/notify", "fd12::4", "[fd12::4]:9443")
	check("https://169.254.169.254", "169.254.169.254", "")
}

func TestWebhookRestartAndReceiverIsolation(t *testing.T) {
	ctx := t.Context()
	path := t.TempDir() + "/gateway.db"
	open := func() *Vault {
		v, err := OpenVault(ctx, path, make([]byte, 32))
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	v := open()
	if err := v.CreateUser(ctx, ownerID); err != nil {
		t.Fatal(err)
	}
	a := NewAdmin(v)
	for _, name := range []string{"slow", "fast"} {
		key, _ := testKey(t, ownerID, name, []string{"metadata"}, nil)
		if err := v.StoreAPIKey(ctx, key); err != nil {
			t.Fatal(err)
		}
		if _, err := a.saveWebhook(ctx, webhookConfig{KeyID: key.KeyID, URL: "https://93.184.216.34/", Incoming: true}); err != nil {
			t.Fatal(err)
		}
		if err := a.manageWebhook(ctx, key.KeyID, "test-webhook"); err != nil {
			t.Fatal(err)
		}
	}
	first := requireWebhook(t, v)
	other, err := v.nextWebhook(ctx, first.KeyID)
	if err != nil || other == nil || other.KeyID == first.KeyID {
		t.Fatal("busy receiver blocked another app")
	}
	if err := v.finishWebhook(ctx, first, webhookResult{retry: true}); err != nil {
		t.Fatal(err)
	}
	if err := v.finishWebhook(ctx, *other, webhookResult{accepted: true}); err != nil {
		t.Fatal(err)
	}
	if err := v.Close(); err != nil {
		t.Fatal(err)
	}
	v = open()
	defer v.Close()
	execRaw(t, v, "UPDATE vault.webhook_outbox SET due=0")
	retry := requireWebhook(t, v)
	if retry.event.EventID != first.event.EventID || retry.secret != first.secret || retry.attempts != 1 {
		t.Fatal("gateway restart lost pending retry or signing identity")
	}
	execRaw(t, v, `UPDATE vault.api_keys SET expires_at='2000-01-01T00:00:00Z'`)
	if allowed, err := v.webhookAllowed(ctx, retry); err != nil || allowed {
		t.Fatal("expired key was still authorized")
	}
	if err := v.expireWebhooks(ctx); err != nil || queryInt(t, v, "SELECT count(*) FROM vault.webhook_outbox") != 0 {
		t.Fatal("expiry did not discard pending deliveries")
	}
}

func TestWebhookSignedHTTPSAndRetry(t *testing.T) {
	b := newOwnerBrowser(t)
	ctx, v := t.Context(), b.a.v
	key, _ := testKey(t, ownerID, "receiver", []string{"metadata"}, nil)
	if err := v.StoreAPIKey(ctx, key); err != nil {
		t.Fatal(err)
	}
	secret, err := b.a.saveWebhook(ctx, webhookConfig{KeyID: key.KeyID, URL: "https://93.184.216.34/hooks", Incoming: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := b.a.manageWebhook(ctx, key.KeyID, "test-webhook"); err != nil {
		t.Fatal(err)
	}
	events := make(chan webhookEvent, 3)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		stamp := r.Header.Get("HandsetBridge-Timestamp")
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write(append([]byte(stamp+"."), raw...))
		var e webhookEvent
		if err != nil || json.Unmarshal(raw, &e) != nil || stamp == "" || e.EventID != r.Header.Get("HandsetBridge-Event-Id") ||
			r.Header.Get("HandsetBridge-Signature") != "v1="+hex.EncodeToString(mac.Sum(nil)) ||
			r.Header.Get("HandsetBridge-Key-Id") != key.KeyID || r.Header.Get("Authorization") != "" || r.Method != "POST" {
			t.Error("invalid signed request")
		}
		events <- e
		switch r.URL.Path {
		case "/busy":
			w.Header().Set("Retry-After", "90")
			w.WriteHeader(429)
		case "/redirect":
			http.Redirect(w, r, "/ok", 307)
		default:
			w.WriteHeader(204)
		}
	}))
	defer server.Close()
	transport := webhookTransport(server.Listener.Addr().String())
	transport.TLSClientConfig.RootCAs = server.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	post := func(path string) webhookEvent {
		t.Helper()
		job := requireWebhook(t, v)
		job.URL = "https://example.com" + path
		result := job.post(ctx, transport)
		if err := v.finishWebhook(ctx, job, result); err != nil {
			t.Fatal(err)
		}
		select {
		case event := <-events:
			return event
		default:
			t.Fatalf("no HTTPS delivery: %s", result.message)
		}
		return webhookEvent{}
	}
	first := post("/busy")
	if queryInt(t, v, "SELECT COUNT(*) FROM vault.webhook_outbox WHERE attempts=1 AND due>=unixepoch()+85") != 1 {
		t.Fatal("retry was not persisted")
	}
	execRaw(t, v, "UPDATE vault.webhook_outbox SET due=0")
	second := post("/ok")
	if first.EventID == "" || second.EventID != first.EventID || first.DeliveryID == second.DeliveryID || queryInt(t, v, "SELECT COUNT(*) FROM vault.webhook_outbox") != 0 {
		t.Fatal("event redelivery identity or acknowledgement invalid")
	}
	if err := b.a.manageWebhook(ctx, key.KeyID, "test-webhook"); err != nil {
		t.Fatal(err)
	}
	post("/redirect")
	if len(events) != 0 || queryInt(t, v, "SELECT failed FROM vault.webhooks") != 1 {
		t.Fatal("redirect followed or not marked failed")
	}
}
