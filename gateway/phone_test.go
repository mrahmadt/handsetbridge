package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestPhonePairingAndWSSSyncRoutes(t *testing.T) {
	ctx := context.Background()
	vault, err := OpenVault(ctx, t.TempDir()+"/gateway.db", make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	defer vault.Close()
	if err := vault.CreateUser(ctx, "local-user"); err != nil {
		t.Fatal(err)
	}
	code, err := vault.CreatePairingCode(ctx, "local-user", time.Now().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewTLSServer(NewHandler(vault, vault, vault, vault, vault))
	defer server.Close()

	requestBody, err := json.Marshal(phonePairRequest{
		PairingCode: code, DeviceName: "Synthetic phone", HistoryDays: 90,
	})
	if err != nil {
		t.Fatal(err)
	}
	browserRequest, err := http.NewRequest(http.MethodPost, server.URL+"/phone/pair", strings.NewReader(string(requestBody)))
	if err != nil {
		t.Fatal(err)
	}
	browserRequest.Header.Set("Content-Type", "application/json")
	browserRequest.Header.Set("Origin", "https://untrusted.example")
	browserResponse, err := server.Client().Do(browserRequest)
	if err != nil {
		t.Fatal(err)
	}
	browserResponse.Body.Close()
	if browserResponse.StatusCode != http.StatusForbidden {
		t.Fatalf("browser-origin pairing request returned %d", browserResponse.StatusCode)
	}
	response, err := server.Client().Post(server.URL+"/phone/pair", "application/json", strings.NewReader(string(requestBody)))
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK {
		response.Body.Close()
		t.Fatalf("pairing endpoint returned %d", response.StatusCode)
	}
	var pairing PairingResult
	if err := json.NewDecoder(response.Body).Decode(&pairing); err != nil {
		response.Body.Close()
		t.Fatal(err)
	}
	response.Body.Close()
	if pairing.DeviceID == "" || pairing.DeviceToken == "" || pairing.StreamID == "" {
		t.Fatalf("pairing endpoint returned incomplete credentials: %#v", pairing)
	}

	websocketURL := "wss" + strings.TrimPrefix(server.URL, "https") + "/phone/ws"
	conn, _, err := websocket.Dial(ctx, websocketURL, &websocket.DialOptions{
		HTTPClient: server.Client(),
		HTTPHeader: http.Header{"Authorization": {"Bearer " + pairing.DeviceToken}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	hello, err := json.Marshal(helloFrame{
		Version: 1, Type: "hello", StreamID: pairing.StreamID, AppVersion: "0.2.0", AndroidSDK: 34,
		Clock: time.Now().UTC(), SIMs: []helloSIM{}, KnownCommands: []string{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.Write(ctx, websocket.MessageText, hello); err != nil {
		t.Fatal(err)
	}
	_, helloData, err := conn.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var helloAck helloAckFrame
	if err := json.Unmarshal(helloData, &helloAck); err != nil || helloAck.Type != "hello_ack" ||
		helloAck.Ack != 0 || helloAck.StreamID != pairing.StreamID {
		t.Fatalf("unexpected hello acknowledgement: %s err=%v", helloData, err)
	}
	frame := PhoneFrame{
		Version: 1, Type: "message.upsert", StreamID: pairing.StreamID, Sequence: 1,
		EventID: "123e4567-e89b-42d3-a456-426614174000",
		Message: PhoneMessage{
			MessageKey: "p1:1797929252219", SIMID: "sim-1", AddressOriginal: "+15551234567", Direction: "incoming",
			OccurredAt: time.Now().UTC(), Body: "synthetic route test",
		},
	}
	encoded, err := json.Marshal(frame)
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.Write(ctx, websocket.MessageText, encoded); err != nil {
		t.Fatal(err)
	}
	_, data, err := conn.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var ack ackFrame
	if err := json.Unmarshal(data, &ack); err != nil || ack.Version != 1 || ack.Type != "ack" ||
		ack.StreamID != pairing.StreamID || ack.Ack != 1 {
		t.Fatalf("unexpected sync acknowledgement: %#v err=%v", ack, err)
	}

	vault.mu.Lock()
	defer vault.mu.Unlock()
	var messageCount int
	if err := vault.conn.QueryRowContext(ctx, `SELECT count(*) FROM vault.messages
		WHERE user_id='local-user' AND device_id=? AND message_id=?`,
		pairing.DeviceID, messageIDForKey("local-user", pairing.DeviceID, frame.Message.MessageKey)).Scan(&messageCount); err != nil {
		t.Fatal(err)
	}
	if messageCount != 1 {
		t.Fatalf("sync ACK preceded durable message commit: row count=%d", messageCount)
	}
}
