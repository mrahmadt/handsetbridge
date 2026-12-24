//go:build !experimental_whatsapp

package gateway

import "testing"

func TestSMSBuildRejectsExperimentalChannels(t *testing.T) {
	h := newHarness(t)
	client := h.apiClient(testUser, "sms", "metadata", "bodies", "send")
	tools, err := client.viaMCP().session.ListTools(h.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(tools.Tools) != 7 {
		t.Fatalf("expected seven SMS operations, got %d", len(tools.Tools))
	}
	for _, tool := range tools.Tools {
		if tool.Name == "handsetbridge_send_whatsapp" {
			t.Fatal("experimental send exposed to MCP clients")
		}
	}
	client.reject("send_whatsapp", map[string]any{}, 404, "NOT_FOUND")
	client.reject("search_messages", map[string]any{"query": "test", "channel": "whatsapp"}, 400, "INVALID_ARGUMENT")

	pairing := h.pair("Synthetic phone")
	phone := h.connect(pairing)
	phone.sendHello(helloOptions{WhatsApp: &helloWhatsApp{Key: whatsAppLineKey, SendingEnabled: true}})
	phone.expectFatal("INVALID_FRAME")

	phone = h.connect(pairing)
	phone.hello(helloOptions{SIMs: []helloSIM{simKey(0)}})
	frame := phone.upsertFrame("synthetic")
	frame.Message.Channel = channelWhatsApp
	frame.Message.SIMID = deriveWhatsAppLineID(testUser, pairing.DeviceID)
	phone.write(frame)
	phone.expectFatal("INVALID_FRAME")
}
