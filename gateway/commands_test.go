package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestVaultSendQueueIsExplicitIdempotentScopedAndCancellable(t *testing.T) {
	ctx := context.Background()
	vault, err := OpenVault(ctx, filepath.Join(t.TempDir(), "gateway.db"), bytes.Repeat([]byte{0x75}, 32))
	if err != nil {
		t.Fatal(err)
	}
	defer vault.Close()
	if err := vault.CreateUser(ctx, "user-a"); err != nil {
		t.Fatal(err)
	}
	if err := vault.CreateUser(ctx, "user-b"); err != nil {
		t.Fatal(err)
	}
	if err := vault.UpsertDevice(ctx, "user-a", Device{DeviceID: "device-a", Name: "A"}); err != nil {
		t.Fatal(err)
	}
	seedSIM(t, vault, "user-a", "device-a", "sim-a")
	expiry := time.Now().Add(time.Hour)
	if _, err := vault.CreateSendCommand(ctx, "user-a", "client-a", "device-a", "sim-a",
		"+15551234567", "Synthetic message", "", false, nil); !errors.Is(err, errDeviceOffline) {
		t.Fatalf("offline send without queue permission was not rejected: %v", err)
	}
	command, err := vault.CreateSendCommand(ctx, "user-a", "client-a", "device-a", "sim-a",
		"+15551234567", "Synthetic message", "request-2", true, &expiry)
	if err != nil || command.State != "queued" || len(command.History) != 1 {
		t.Fatalf("explicit queued command was not persisted: command=%#v err=%v", command, err)
	}
	replayed, err := vault.CreateSendCommand(ctx, "user-a", "client-a", "device-a", "sim-a",
		"+15551234567", "Synthetic message", "request-2", true, &expiry)
	if err != nil || replayed.CommandID != command.CommandID {
		t.Fatalf("same idempotency intent did not return the existing command: command=%#v err=%v", replayed, err)
	}
	if _, err := vault.CreateSendCommand(ctx, "user-a", "client-a", "device-a", "sim-a",
		"+15551234567", "Changed text", "request-2", true, &expiry); !errors.Is(err, errIdempotencyConflict) {
		t.Fatalf("changed idempotency intent was not rejected: %v", err)
	}
	if _, err := vault.GetSendStatus(ctx, "user-b", "client-a", command.CommandID); !errors.Is(err, errCommandNotFound) {
		t.Fatalf("another user read command status: %v", err)
	}
	if _, err := vault.GetSendStatus(ctx, "user-a", "other-client", command.CommandID); !errors.Is(err, errCommandNotFound) {
		t.Fatalf("another client read command status: %v", err)
	}
	cancelled, err := vault.CancelSend(ctx, "user-a", "client-a", command.CommandID)
	if err != nil || cancelled.State != "cancelled" || len(cancelled.History) != 2 ||
		cancelled.History[1].State != "cancelled" {
		t.Fatalf("queued command cancellation was not durable: command=%#v err=%v", cancelled, err)
	}
	status, err := vault.GetSendStatus(ctx, "user-a", "client-a", command.CommandID)
	if err != nil || status.State != "cancelled" || len(status.History) != 2 {
		t.Fatalf("cancelled command status did not persist: command=%#v err=%v", status, err)
	}
}

func TestVaultSendQueueExpiresCommandsAndRejectsInvalidExpiry(t *testing.T) {
	ctx := context.Background()
	vault, err := OpenVault(ctx, filepath.Join(t.TempDir(), "gateway.db"), bytes.Repeat([]byte{0x76}, 32))
	if err != nil {
		t.Fatal(err)
	}
	defer vault.Close()
	if err := vault.CreateUser(ctx, "user-a"); err != nil {
		t.Fatal(err)
	}
	if err := vault.UpsertDevice(ctx, "user-a", Device{DeviceID: "device-a", Name: "A"}); err != nil {
		t.Fatal(err)
	}
	seedSIM(t, vault, "user-a", "device-a", "sim-a")
	past := time.Now().Add(-time.Second)
	if _, err := vault.CreateSendCommand(ctx, "user-a", "client-a", "device-a", "sim-a",
		"+15551234567", "Synthetic message", "", true, &past); err == nil {
		t.Fatal("expired command request was accepted")
	}
	farFuture := time.Now().Add(8 * 24 * time.Hour)
	if _, err := vault.CreateSendCommand(ctx, "user-a", "client-a", "device-a", "sim-a",
		"+15551234567", "Synthetic message", "", true, &farFuture); err == nil {
		t.Fatal("command exceeded the configured seven-day queue horizon")
	}
	// The vault compares persisted UTC deadlines, not the monotonic sleep clock.
	expiry := time.Now().UTC().Add(time.Second)
	command, err := vault.CreateSendCommand(ctx, "user-a", "client-a", "device-a", "sim-a",
		"+15551234567", "Synthetic message", "expires-once", true, &expiry)
	if err != nil {
		t.Fatal(err)
	}
	for time.Now().Before(expiry) {
		time.Sleep(time.Until(expiry))
	}
	status, err := vault.GetSendStatus(ctx, "user-a", "client-a", command.CommandID)
	if err != nil || status.State != "expired" || len(status.History) != 2 ||
		status.History[1].State != "expired" {
		t.Fatalf("expired command transition did not persist: command=%#v err=%v", status, err)
	}
	replayed, err := vault.CreateSendCommand(ctx, "user-a", "client-a", "device-a", "sim-a",
		"+15551234567", "Synthetic message", "expires-once", true, &expiry)
	if err != nil || replayed.CommandID != command.CommandID || replayed.State != "expired" ||
		len(replayed.History) != 2 {
		t.Fatalf("retry after expiry did not return the existing command: command=%#v err=%v", replayed, err)
	}
	if _, err := vault.CreateSendCommand(ctx, "user-a", "client-a", "device-a", "sim-a",
		"+15551234567", "Changed text", "expires-once", true, &expiry); !errors.Is(err, errIdempotencyConflict) {
		t.Fatalf("changed intent after expiry was not a conflict: %v", err)
	}
}

func TestMCPSendQueueRequiresGrantAndExplicitQueueAndScopesCommands(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	vault, err := OpenVault(ctx, filepath.Join(t.TempDir(), "gateway.db"), bytes.Repeat([]byte{0x77}, 32))
	if err != nil {
		t.Fatal(err)
	}
	defer vault.Close()
	for _, userID := range []string{"user-a", "user-b"} {
		if err := vault.CreateUser(ctx, userID); err != nil {
			t.Fatal(err)
		}
	}
	if err := vault.UpsertDevice(ctx, "user-a", Device{DeviceID: "device-a", Name: "A"}); err != nil {
		t.Fatal(err)
	}
	seedSIM(t, vault, "user-a", "device-a", "sim-a")
	keyA, tokenA := testKey(t, "user-a", "client-a", []string{"send"}, nil)
	keyOtherClient, tokenOtherClient := testKey(t, "user-a", "client-other", []string{"send"}, nil)
	keyB, tokenB := testKey(t, "user-b", "client-b", []string{"send"}, nil)
	keyNoSend, tokenNoSend := testKey(t, "user-a", "client-no-send", []string{"metadata"}, nil)
	for _, record := range []APIKeyRecord{keyA, keyOtherClient, keyB, keyNoSend} {
		if err := vault.StoreAPIKey(ctx, record); err != nil {
			t.Fatal(err)
		}
	}
	server := httptest.NewTLSServer(NewHandler(vault, vault, nil, nil, vault))
	defer server.Close()
	connect := func(token string) *mcp.ClientSession {
		t.Helper()
		endpoint, err := url.Parse(server.URL + "/mcp")
		if err != nil {
			t.Fatal(err)
		}
		client := &http.Client{Transport: authRoundTripper{
			base: server.Client().Transport, token: token,
		}}
		session, err := mcp.NewClient(&mcp.Implementation{Name: "handsetbridge-command-test", Version: "0"}, nil).
			Connect(ctx, &mcp.StreamableClientTransport{Endpoint: endpoint.String(), HTTPClient: client},
				&mcp.ClientSessionOptions{ProtocolVersion: protocolRevision})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = session.Close() })
		return session
	}
	sessionA := connect(tokenA)
	sessionOtherClient := connect(tokenOtherClient)
	sessionB := connect(tokenB)
	sessionNoSend := connect(tokenNoSend)
	call := func(session *mcp.ClientSession, name string, args map[string]any) (*mcp.CallToolResult, error) {
		t.Helper()
		return session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	}
	expiry := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	sendArgs := map[string]any{
		"device_id": "device-a", "sim_id": "sim-a", "recipient": "+15551234567",
		"text": "Synthetic test only", "allow_queue": false,
	}
	if result, err := call(sessionNoSend, "handsetbridge_send_sms", sendArgs); err != nil || !result.IsError {
		t.Fatalf("send without grant was not denied: result=%v err=%v", result, err)
	}
	if result, err := call(sessionA, "handsetbridge_send_sms", sendArgs); err != nil || !result.IsError {
		t.Fatalf("offline send without explicit queue permission was not denied: result=%v err=%v", result, err)
	}
	sendArgs["allow_queue"] = true
	sendArgs["expires_at"] = expiry
	queued, err := call(sessionA, "handsetbridge_send_sms", sendArgs)
	if err != nil || queued.IsError {
		t.Fatalf("explicit queue request failed: result=%v err=%v", queued, err)
	}
	raw, err := json.Marshal(queued.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var command SendCommand
	if err := json.Unmarshal(raw, &command); err != nil || command.CommandID == "" || command.State != "queued" {
		t.Fatalf("send did not return a queued ledger record: command=%#v err=%v", command, err)
	}
	commandArgs := map[string]any{"command_id": command.CommandID}
	for _, session := range []*mcp.ClientSession{sessionOtherClient, sessionB, sessionNoSend} {
		for _, name := range []string{"handsetbridge_get_send_status", "handsetbridge_cancel_send"} {
			if result, err := call(session, name, commandArgs); err != nil || !result.IsError {
				t.Fatalf("%s escaped its grant, client or user scope: result=%v err=%v", name, result, err)
			}
		}
	}
	status, err := call(sessionA, "handsetbridge_get_send_status", commandArgs)
	if err != nil || status.IsError {
		t.Fatalf("owner client could not read command status: result=%v err=%v", status, err)
	}
	cancelled, err := call(sessionA, "handsetbridge_cancel_send", commandArgs)
	if err != nil || cancelled.IsError {
		t.Fatalf("owner client could not cancel queued command: result=%v err=%v", cancelled, err)
	}
	raw, err = json.Marshal(cancelled.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &command); err != nil || command.State != "cancelled" ||
		len(command.History) != 2 || command.History[1].State != "cancelled" {
		t.Fatalf("MCP cancellation did not return durable history: command=%#v err=%v", command, err)
	}
}
