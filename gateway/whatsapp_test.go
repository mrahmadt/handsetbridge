//go:build experimental_whatsapp

package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

func waOn(sending bool) *helloWhatsApp {
	return &helloWhatsApp{Key: whatsAppLineKey, SendingEnabled: sending}
}

func (h *gatewayHarness) scopedClient(client string, scope []AccessTarget, grants ...string) apiTestClient {
	h.t.Helper()
	key, token := testKey(h.t, testUser, client, grants, nil)
	key.Scope = scope
	if err := h.vault.StoreAPIKey(h.ctx, key); err != nil {
		h.t.Fatal(err)
	}
	return apiTestClient{h, token, key.KeyID}
}

func (p *testPhone) whatsAppFrame(lineID, chat, title, sender, body string) PhoneFrame {
	p.t.Helper()
	frame := p.upsertFrame(body)
	frame.Message.MessageKey = fmt.Sprintf("w%d:synthetic", p.seq)
	frame.Message.SIMID, frame.Message.AddressOriginal = lineID, chat
	frame.Message.Channel, frame.Message.ChatTitle, frame.Message.SenderName = channelWhatsApp, title, sender
	return frame
}

func (p *testPhone) writeAll(frames ...PhoneFrame) {
	p.t.Helper()
	for _, frame := range frames {
		p.write(frame)
	}
	p.awaitAck(frames[len(frames)-1].Sequence)
}

func TestWhatsAppLineIsOnlyVisibleToKeysNamingIt(t *testing.T) {
	h := newHarness(t)
	phone := h.connect(h.pair("Synthetic phone"))
	device := phone.pairing.DeviceID
	ack := phone.hello(helloOptions{SendingEnabled: true, SIMs: []helloSIM{simKey(0)}, WhatsApp: waOn(true)})
	if ack.WhatsApp == nil || ack.WhatsApp.Key != whatsAppLineKey || ack.WhatsApp.Epoch != 1 ||
		ack.WhatsApp.SIMID != deriveWhatsAppLineID(testUser, device) || len(ack.SIMs) != 1 {
		t.Fatalf("hello_ack did not bind the WhatsApp line next to the SIM: %#v", ack)
	}
	wa, sim := ack.WhatsApp.SIMID, ack.SIMs[0].SIMID
	sms := phone.upsertFrame("synthetic sms")
	sms.Message.SIMID = sim
	phone.writeAll(sms,
		phone.whatsAppFrame(wa, "12345@lid", "HB chat", "", "synthetic whatsapp"),
		phone.whatsAppFrame(wa, "111-222@g.us", "HB group", "Synthetic sender", "synthetic group"))

	exact := h.scopedClient("exact", []AccessTarget{{DeviceID: device, SIMID: wa}}, "metadata", "bodies")
	var devices devicePage
	exact.post("list_devices", struct{}{}, &devices)
	if len(devices.Items) != 1 || len(devices.Items[0].SIMs) != 0 || devices.Items[0].WhatsApp == nil ||
		*devices.Items[0].WhatsApp != (DeviceWhatsApp{SIMID: wa, Epoch: 1, Active: true, SendingEnabled: true}) {
		t.Fatalf("exact key should see only the WhatsApp line: %#v", devices.Items)
	}
	search := map[string]any{"query": "synthetic"}
	var page MessagePage
	exact.post("search_messages", search, &page)
	if len(page.Items) != 2 || page.Items[0].Channel != channelWhatsApp || page.Items[0].ChatTitle == nil ||
		*page.Items[0].ChatTitle != "HB group" || page.Items[0].SenderName == nil ||
		*page.Items[0].SenderName != "Synthetic sender" || page.Items[1].SenderName != nil {
		t.Fatalf("WhatsApp search results lack their channel fields: %#v", page.Items)
	}
	var conversations ConversationPage
	exact.post("list_conversations", map[string]any{"device_id": device, "sim_id": wa}, &conversations)
	if len(conversations.Items) != 2 {
		t.Fatalf("expected two WhatsApp conversations, got %d", len(conversations.Items))
	}
	chat := conversations.Items[1]
	if chat.LatestMessage.AddressOriginal != "12345@lid" || chat.LatestMessage.Channel != channelWhatsApp {
		t.Fatalf("unexpected conversation order or fields: %#v", chat.LatestMessage)
	}
	read := map[string]any{"conversation_id": chat.ConversationID}
	exact.post("read_messages", read, &page)
	if len(page.Items) != 1 || page.Items[0].Body == nil || *page.Items[0].Body != "synthetic whatsapp" {
		t.Fatal("the exact key could not read its WhatsApp chat")
	}

	for name, client := range map[string]apiTestClient{
		"all phones":  h.apiClient(testUser, "all", "metadata", "bodies"),
		"whole phone": h.scopedClient("whole", []AccessTarget{{DeviceID: device}}, "metadata", "bodies"),
		"one SIM":     h.scopedClient("sim", []AccessTarget{{DeviceID: device, SIMID: sim}}, "metadata", "bodies"),
	} {
		client.post("search_messages", search, &page)
		if len(page.Items) != 1 || page.Items[0].Channel != channelSMS {
			t.Fatalf("%s: search reached WhatsApp messages", name)
		}
		client.post("read_messages", read, &page)
		if len(page.Items) != 0 {
			t.Fatalf("%s: read a WhatsApp chat", name)
		}
		client.post("list_conversations", map[string]any{"device_id": device, "sim_id": wa}, &conversations)
		if len(conversations.Items) != 0 {
			t.Fatalf("%s: listed WhatsApp conversations", name)
		}
		client.post("list_devices", struct{}{}, &devices)
		if len(devices.Items) != 1 || devices.Items[0].WhatsApp != nil {
			t.Fatalf("%s: saw the WhatsApp line", name)
		}
	}

	both := h.scopedClient("both", []AccessTarget{{DeviceID: device}, {DeviceID: device, SIMID: wa}}, "metadata", "bodies")
	for channel, want := range map[string]int{"": 3, channelSMS: 1, channelWhatsApp: 2} {
		both.post("search_messages", map[string]any{"query": "synthetic", "channel": channel}, &page)
		if len(page.Items) != want {
			t.Fatalf("channel %q: got %d results, want %d", channel, len(page.Items), want)
		}
	}
	both.reject("search_messages", map[string]any{"query": "synthetic", "channel": "telegram"}, 400, "INVALID_ARGUMENT")

	operator, err := h.vault.ListAllDevices(h.ctx, testUser)
	if err != nil || len(operator) != 1 || operator[0].WhatsApp == nil || operator[0].WhatsApp.SIMID != wa {
		t.Fatalf("the operator view must show the WhatsApp line to grant it: %#v %v", operator, err)
	}
}

func TestWhatsAppFramesMustUseTheirOwnLine(t *testing.T) {
	h := newHarness(t)
	pairing := h.pair("Synthetic phone")
	wa := deriveWhatsAppLineID(testUser, pairing.DeviceID)
	cases := map[string]func(*PhoneMessage){
		"WhatsApp without its line": func(m *PhoneMessage) { m.Channel = channelWhatsApp },
		"another phone's line": func(m *PhoneMessage) {
			m.Channel, m.SIMID = channelWhatsApp, deriveWhatsAppLineID(testUser, "another-device")
		},
		"SMS on the WhatsApp line": func(m *PhoneMessage) { m.SIMID = wa },
		"chat title on SMS":        func(m *PhoneMessage) { m.ChatTitle = "HB chat" },
		"unknown channel":          func(m *PhoneMessage) { m.Channel, m.SIMID = "telegram", wa },
		"control character in a name": func(m *PhoneMessage) {
			m.Channel, m.SIMID, m.SenderName = channelWhatsApp, wa, "line\nbreak"
		},
	}
	for name, mutate := range cases {
		phone := h.connect(pairing)
		phone.hello(helloOptions{WhatsApp: waOn(false)})
		frame := phone.upsertFrame("synthetic")
		mutate(&frame.Message)
		phone.write(frame)
		phone.expectFatal("INVALID_FRAME")
		if queryInt(t, h.vault, "SELECT count(*) FROM vault.messages") != 0 {
			t.Fatalf("%s: stored an invalid message", name)
		}
	}
	reserved := simKey(0)
	reserved.Key = whatsAppLineKey
	for _, options := range []helloOptions{
		{SIMs: []helloSIM{reserved}},
		{WhatsApp: &helloWhatsApp{Key: "wa"}},
	} {
		phone := h.connect(pairing)
		phone.sendHello(options)
		phone.expectFatal("INVALID_FRAME")
	}
}

func TestSendWhatsAppUsesOnlyItsLineAndSwitch(t *testing.T) {
	h := newHarness(t)
	pairing := h.pair("Synthetic phone")
	device := pairing.DeviceID
	phone := h.connect(pairing)
	// SMS sending is off on the phone; WhatsApp sending is on.
	ack := phone.hello(helloOptions{SIMs: []helloSIM{simKey(0)}, WhatsApp: waOn(true)})
	wa := ack.WhatsApp.SIMID
	args := map[string]any{"device_id": device, "recipient": "12345@lid", "text": "HB synthetic", "allow_queue": false}
	h.apiClient(testUser, "all", "send").reject("send_whatsapp", args, 404, "NOT_FOUND")
	h.scopedClient("whole", []AccessTarget{{DeviceID: device}}, "send").reject("send_whatsapp", args, 404, "NOT_FOUND")

	sender := h.scopedClient("wa", []AccessTarget{{DeviceID: device}, {DeviceID: device, SIMID: wa}}, "metadata", "send")
	execRaw(t, h.vault, `INSERT INTO vault.webhooks(key_id,url,private_ip,secret,incoming,statuses,since)
		VALUES('`+sender.keyID+`','https://example.com','','fixture',0,1,'2026-01-01T00:00:00Z')`)
	for _, recipient := range []string{"+1555", "12345", "12345@example.com", "+0123456789", "12345@lid\n"} {
		bad := map[string]any{"device_id": device, "recipient": recipient, "text": "HB synthetic", "allow_queue": false}
		sender.reject("send_whatsapp", bad, 400, "INVALID_ARGUMENT")
	}
	sender.reject("send_sms", sendArgs(device, wa, "HB synthetic", nil), 400, "INVALID_ARGUMENT")
	sender.reject("send_sms", sendArgs(device, ack.SIMs[0].SIMID, "HB synthetic", nil), 409, "SENDING_PAUSED")

	var command SendCommand
	sender.post("send_whatsapp", args, &command)
	frame := phone.command()
	if command.Channel != channelWhatsApp || command.SIMID != wa || command.State != "dispatched" ||
		frame.CommandID != command.CommandID || frame.Channel != channelWhatsApp || frame.SIMKey != whatsAppLineKey ||
		frame.SIMID != wa || frame.SIMEpoch != 1 || frame.Recipient != "12345@lid" || frame.Text != "HB synthetic" {
		t.Fatalf("WhatsApp command not dispatched on its line: command=%#v frame=%#v", command, frame)
	}
	if job := requireWebhook(t, h.vault); job.KeyID != sender.keyID || job.event.Type != "send.status_changed" ||
		!bytes.Contains(job.event.Data, []byte(`"channel":"whatsapp"`)) || !bytes.Contains(job.event.Data, []byte(`"state":"queued"`)) {
		t.Fatalf("WhatsApp status event lacks its channel: %s", job.event.Data)
	}
	phone.received(frame.CommandID)
	phone.expectCommandAck(phone.report(frame, "submitted", false, "", nil), "submitted")
	var status SendCommand
	sender.viaMCP().mustTool("handsetbridge_get_send_status", map[string]any{"command_id": command.CommandID}, &status)
	if status.State != "submitted" || status.Channel != channelWhatsApp {
		t.Fatalf("status lost the WhatsApp channel: %#v", status)
	}

	reconnect := func(options helloOptions) helloAckFrame {
		t.Helper()
		phone.disconnect()
		h.waitOnline(device, false)
		phone = h.connect(pairing)
		options.SIMs = []helloSIM{simKey(0)}
		return phone.hello(options)
	}
	reconnect(helloOptions{SendingEnabled: true, WhatsApp: waOn(false)})
	sender.reject("send_whatsapp", args, 409, "SENDING_PAUSED")
	queued := map[string]any{"device_id": device, "recipient": "+15551234567", "text": "HB queued", "allow_queue": true,
		"expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}
	sender.post("send_whatsapp", queued, &command)
	if command.State != "queued" {
		t.Fatalf("WhatsApp command dispatched while WhatsApp sending is off: %s", command.State)
	}
	phone.expectSilence(200 * time.Millisecond)
	reconnect(helloOptions{WhatsApp: waOn(true)})
	if frame = phone.command(); frame.CommandID != command.CommandID || frame.Channel != channelWhatsApp {
		t.Fatalf("queued WhatsApp command not released by the WhatsApp switch: %#v", frame)
	}
	phone.received(frame.CommandID)

	reconnect(helloOptions{SendingEnabled: true})
	sender.reject("send_whatsapp", queued, 409, "SIM_UNAVAILABLE")
	var devices devicePage
	sender.post("list_devices", struct{}{}, &devices)
	if line := devices.Items[0].WhatsApp; line == nil || line.Active || line.SendingEnabled {
		t.Fatalf("a WhatsApp line missing from hello must be inactive: %#v", line)
	}
	if again := reconnect(helloOptions{WhatsApp: waOn(true)}); again.WhatsApp == nil || again.WhatsApp.Epoch != 2 ||
		again.WhatsApp.SIMID != wa {
		t.Fatalf("a returning WhatsApp line must get a new epoch: %#v", again.WhatsApp)
	}
}

func TestWhatsAppWebhooksNeedTheExactLine(t *testing.T) {
	h := newHarness(t)
	phone := h.connect(h.pair("Synthetic phone"))
	device := phone.pairing.DeviceID
	ack := phone.hello(helloOptions{SIMs: []helloSIM{simKey(0)}, WhatsApp: waOn(false)})
	wa := ack.WhatsApp.SIMID
	h.apiClient(testUser, "all", "metadata", "bodies")
	h.scopedClient("whole", []AccessTarget{{DeviceID: device}}, "metadata", "bodies")
	exact := h.scopedClient("exact", []AccessTarget{{DeviceID: device, SIMID: wa}}, "metadata", "bodies")
	execRaw(t, h.vault, `INSERT INTO vault.webhooks(key_id,url,private_ip,secret,incoming,statuses,since)
		SELECT key_id,'https://example.com','','fixture',1,0,'2026-01-01T00:00:00Z' FROM vault.api_keys`)
	// Events only cover messages from after pairing.
	sms := phone.upsertFrame("synthetic sms")
	message := phone.whatsAppFrame(wa, "111-222@g.us", "HB group", "Synthetic sender", "synthetic whatsapp")
	sms.Message.OccurredAt, message.Message.OccurredAt = time.Now().UTC(), time.Now().UTC()
	phone.writeAll(sms, message)
	if got := queryInt(t, h.vault, `SELECT count(*) FROM vault.webhook_outbox WHERE kind='sms.received'`); got != 3 {
		t.Fatalf("expected the SMS for the three keys with SMS access, got %d", got)
	}
	if got := queryInt(t, h.vault, `SELECT count(*) FROM vault.webhook_outbox WHERE kind='whatsapp.received'`); got != 1 {
		t.Fatalf("WhatsApp events must reach only the exact key, got %d", got)
	}
	execRaw(t, h.vault, `DELETE FROM vault.webhook_outbox WHERE kind='sms.received'`)
	job := requireWebhook(t, h.vault)
	if job.KeyID != exact.keyID || job.event.Type != "whatsapp.received" || job.event.SIMID == nil || *job.event.SIMID != wa ||
		!bytes.Contains(job.event.Data, []byte(`"chat_title":"HB group"`)) ||
		!bytes.Contains(job.event.Data, []byte(`"sender_name":"Synthetic sender"`)) ||
		!bytes.Contains(job.event.Data, []byte(`"body":"synthetic whatsapp"`)) {
		t.Fatalf("unexpected WhatsApp webhook %s %s", job.event.Type, job.event.Data)
	}
	// A webhook already queued stops when the line is no longer granted exactly.
	execRaw(t, h.vault, `UPDATE vault.api_keys SET scope_json='[{"device_id":"`+device+`"}]' WHERE key_id='`+exact.keyID+`'`)
	if ok, err := h.vault.webhookAllowed(h.ctx, job); err != nil || ok {
		t.Fatalf("whole-phone access must not deliver a WhatsApp event: ok=%v err=%v", ok, err)
	}
}

func TestVersionNineMessagesBecomeSMS(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "gateway.db")
	key := bytes.Repeat([]byte{0x29}, 32)
	vault := legacyVault(t, path, key, 9)
	if err := vault.CreateUser(ctx, "user-a"); err != nil {
		t.Fatal(err)
	}
	execRaw(t, vault, `INSERT INTO vault.devices(user_id,device_id,name,sync_state) VALUES('user-a','device-a','Phone','ready')`,
		`INSERT INTO vault.messages(user_id,device_id,message_id,conversation_id,address_original,direction,occurred_at,read,body,source)
		VALUES('user-a','device-a','m1','c1','+15550000001','incoming','2026-12-11T00:00:00.000000000Z',0,'legacy','provider')`)
	if err := vault.Close(); err != nil {
		t.Fatal(err)
	}
	vault, err := OpenVault(ctx, path, key)
	if err != nil {
		t.Fatal(err)
	}
	defer vault.Close()
	if queryInt(t, vault, `SELECT count(*) FROM vault.messages WHERE channel='sms' AND chat_title IS NULL`) != 1 ||
		queryInt(t, vault, `SELECT whatsapp_sending_enabled FROM vault.devices`) != 0 {
		t.Fatal("existing rows did not migrate as SMS with WhatsApp sending off")
	}
}

func TestOwnerCanGrantWhatsAppNextToTheWholePhone(t *testing.T) {
	b := newOwnerBrowser(t)
	token := b.setup()
	b.post("enroll", signIn{Token: token, Password: "synthetic password", Code: b.code()}, 200)
	origin := map[string]string{"origin": "https://public.test"}
	b.post("settings", origin, 200)
	var link struct{ Code string }
	if err := json.Unmarshal(b.post("pair", origin, 200), &link); err != nil {
		t.Fatal(err)
	}
	v := b.a.v
	p, err := v.PairDevice(t.Context(), link.Code, "Synthetic phone", 90)
	if err != nil {
		t.Fatal(err)
	}
	wa := deriveWhatsAppLineID(ownerID, p.DeviceID)
	app := appPolicy{Name: "Assistant", Grants: []string{"metadata"},
		Scope: []AccessTarget{{DeviceID: p.DeviceID}, {DeviceID: p.DeviceID, SIMID: wa}}}
	b.post("save-app", app, 400)
	execRaw(t, v, `INSERT INTO vault.device_sims(user_id,device_id,sim_id,sim_key,slot,subscription_id,carrier,
		display_name,epoch,active,updated_at) VALUES('`+ownerID+`','`+p.DeviceID+`','`+wa+`','whatsapp',-1,-1,
		'WhatsApp','WhatsApp',1,1,'2026-12-01T00:00:00Z')`)
	var state overview
	if err := json.Unmarshal(b.post("state", nil, 200), &state); err != nil || len(state.Phones) != 1 ||
		state.Phones[0].WhatsApp == nil || state.Phones[0].WhatsApp.SIMID != wa {
		t.Fatal("the owner view must list the WhatsApp line")
	}
	b.post("save-app", app, 200)
}
