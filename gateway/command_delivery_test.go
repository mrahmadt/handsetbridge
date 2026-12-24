package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func deliveryFixture(t *testing.T) (*Vault, PairingResult, APIKeyRecord, SendCommand) {
	t.Helper()
	ctx := context.Background()
	vault, err := OpenVault(ctx, filepath.Join(t.TempDir(), "gateway.db"), make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = vault.Close() })
	if err := vault.CreateUser(ctx, "user"); err != nil {
		t.Fatal(err)
	}
	code, err := vault.CreatePairingCode(ctx, "user", time.Now().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	pairing, err := vault.PairDevice(ctx, code, "Synthetic phone only", 90)
	if err != nil {
		t.Fatal(err)
	}
	seedSIM(t, vault, "user", pairing.DeviceID, "sim-approved")
	key, _ := testKey(t, "user", "client", []string{"send"}, nil)
	if err := vault.StoreAPIKey(ctx, key); err != nil {
		t.Fatal(err)
	}
	expiry := time.Now().Add(time.Hour)
	command, err := vault.CreateSendCommand(ctx, "user", "client", pairing.DeviceID, "sim-approved",
		"+15550000001", "Synthetic delivery; no radio", "synthetic-request", true, &expiry)
	if err != nil {
		t.Fatal(err)
	}
	return vault, pairing, key, command
}

func TestCommandClaimChecksAuthorityAndNeverFallsBackSIM(t *testing.T) {
	ctx := context.Background()
	vault, pairing, key, command := deliveryFixture(t)
	principal := DevicePrincipal{UserID: "user", DeviceID: pairing.DeviceID}
	for _, invalid := range []DevicePrincipal{
		{UserID: "other-user", DeviceID: pairing.DeviceID},
		{UserID: "user", DeviceID: "other-device"},
	} {
		if _, err := vault.claimQueuedCommand(ctx, invalid, command.CommandID, "sim-approved"); !errors.Is(err, errCommandNotFound) {
			t.Fatalf("command escaped device/user scope: %v", err)
		}
	}
	if _, err := vault.claimQueuedCommand(ctx, principal, command.CommandID, "other-sim"); !errors.Is(err, errCommandNotDispatchable) {
		t.Fatalf("command fell back to another SIM: %v", err)
	}
	if err := vault.RevokeAPIKey(ctx, "user", key.KeyID); err != nil {
		t.Fatal(err)
	}
	if _, err := vault.claimQueuedCommand(ctx, principal, command.CommandID, "sim-approved"); !errors.Is(err, errDispatchNotAuthorized) {
		t.Fatalf("revoked client authority allowed dispatch: %v", err)
	}
	status, err := vault.GetSendStatus(ctx, "user", "client", command.CommandID)
	if err != nil || status.State != "queued" || len(status.History) != 1 {
		t.Fatalf("denied claim mutated the command: %#v %v", status, err)
	}
}

func TestCommandCancellationRequiresDurableNoAttemptConfirmation(t *testing.T) {
	ctx := context.Background()
	vault, pairing, _, command := deliveryFixture(t)
	principal := DevicePrincipal{UserID: "user", DeviceID: pairing.DeviceID}
	delivery, err := vault.claimQueuedCommand(ctx, principal, command.CommandID, "sim-approved")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := vault.claimQueuedCommand(ctx, principal, command.CommandID, "sim-approved"); !errors.Is(err, errCommandNotDispatchable) {
		t.Fatalf("command could be dispatched twice: %v", err)
	}
	status, err := vault.CancelSend(ctx, "user", "client", command.CommandID)
	if err != nil || status.State != "dispatched" || !status.CancellationRequested || len(status.History) != 2 {
		t.Fatalf("dispatched cancellation falsely claimed a recall: %#v %v", status, err)
	}
	report := deliveryReport{EventID: "123e4567-e89b-42d3-a456-426614174001", State: "cancelled"}
	if _, err := vault.recordDeliveryReport(ctx, principal, delivery.CommandID, delivery.Token, report); err == nil {
		t.Fatal("cancellation accepted without explicit no-attempt confirmation")
	}
	report.NotAttempted = true
	status, err = vault.recordDeliveryReport(ctx, principal, delivery.CommandID, delivery.Token, report)
	if err != nil || status.State != "cancelled" || len(status.History) != 3 {
		t.Fatalf("no-attempt confirmation did not cancel: %#v %v", status, err)
	}
	status, err = vault.recordDeliveryReport(ctx, principal, delivery.CommandID, delivery.Token, report)
	if err != nil || status.State != "cancelled" || len(status.History) != 3 {
		t.Fatalf("duplicate report was not idempotent: %#v %v", status, err)
	}
	report.State = "expired"
	if _, err := vault.recordDeliveryReport(ctx, principal, delivery.CommandID, delivery.Token, report); !errors.Is(err, errIdempotencyConflict) {
		t.Fatalf("changed report replay was not rejected: %v", err)
	}
}

func TestSyntheticPhoneDisconnectLeavesUnknownWithoutRedispatch(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	vault, pairing, _, command := deliveryFixture(t)
	principal := DevicePrincipal{UserID: "user", DeviceID: pairing.DeviceID}
	finished := make(chan error, 1)
	// This route exists only in this test. Production routes cannot claim commands.
	server := httptest.NewTLSServer(deviceAuthMiddleware(vault, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		phone, ok := devicePrincipalFromContext(r.Context())
		if !ok {
			finished <- errors.New("missing device principal")
			return
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			finished <- err
			return
		}
		defer conn.CloseNow()
		delivery, err := vault.claimQueuedCommand(r.Context(), phone, command.CommandID, "sim-approved")
		if err != nil {
			finished <- err
			return
		}
		data, err := json.Marshal(delivery)
		if err == nil {
			err = conn.Write(ctx, websocket.MessageText, data)
		}
		if err != nil {
			finished <- err
			return
		}
		if _, _, err := conn.Read(ctx); err == nil {
			finished <- errors.New("synthetic disconnect unexpectedly sent a result")
			return
		}
		_, err = vault.recordDeliveryReport(ctx, phone, delivery.CommandID, delivery.Token, deliveryReport{
			EventID: "123e4567-e89b-42d3-a456-426614174002", State: "outcome-unknown",
		})
		finished <- err
	})))
	defer server.Close()
	conn, _, err := websocket.Dial(ctx, "wss"+strings.TrimPrefix(server.URL, "https"), &websocket.DialOptions{
		HTTPClient: server.Client(), HTTPHeader: http.Header{"Authorization": {"Bearer " + pairing.DeviceToken}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	_, data, err := conn.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var delivery commandDelivery
	if err := json.Unmarshal(data, &delivery); err != nil || delivery.CommandID != command.CommandID ||
		delivery.Text != "Synthetic delivery; no radio" || delivery.SIMID != "sim-approved" {
		t.Fatalf("wrong synthetic delivery: %v", err)
	}
	status, err := vault.GetSendStatus(ctx, "user", "client", command.CommandID)
	if err != nil || status.State != "dispatched" || len(status.History) != 2 {
		t.Fatalf("wire delivery preceded durable dispatch: %#v %v", status, err)
	}
	_ = conn.CloseNow()
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	status, err = vault.GetSendStatus(ctx, "user", "client", command.CommandID)
	if err != nil || status.State != "outcome-unknown" {
		t.Fatalf("lost result did not preserve uncertainty: %#v %v", status, err)
	}
	server.Close()
	var databasePath string
	if err := vault.conn.QueryRowContext(ctx, `SELECT file FROM pragma_database_list WHERE name='vault'`).Scan(&databasePath); err != nil {
		t.Fatal(err)
	}
	if err := vault.Close(); err != nil {
		t.Fatal(err)
	}
	vault, err = OpenVault(ctx, databasePath, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	defer vault.Close()
	if _, err := vault.claimQueuedCommand(ctx, principal, command.CommandID, "sim-approved"); !errors.Is(err, errCommandNotDispatchable) {
		t.Fatalf("uncertain command was redispatched: %v", err)
	}
	report := deliveryReport{EventID: "123e4567-e89b-42d3-a456-426614174003", State: "submitted"}
	if _, err := vault.recordDeliveryReport(ctx, principal, delivery.CommandID, strings.Repeat("0", 64), report); err == nil {
		t.Fatal("forged delivery token was accepted")
	}
	status, err = vault.recordDeliveryReport(ctx, principal, delivery.CommandID, delivery.Token, report)
	if err != nil || status.State != "submitted" {
		t.Fatalf("late authenticated result did not refine uncertainty: %#v %v", status, err)
	}
	if _, err := vault.CancelSend(ctx, "user", "client", command.CommandID); !errors.Is(err, errTooLate) {
		t.Fatalf("submitted SMS cancellation was not too late: %v", err)
	}
	report.EventID = "123e4567-e89b-42d3-a456-426614174004"
	report.State = "delivered"
	status, err = vault.recordDeliveryReport(ctx, principal, delivery.CommandID, delivery.Token, report)
	if err != nil || status.State != "delivered" || len(status.History) != 5 {
		t.Fatalf("late delivery lost the durable history: %#v %v", status, err)
	}
}

func TestCommandExpiryDoesNotRecallDispatchedWork(t *testing.T) {
	ctx := context.Background()
	vault, pairing, _, command := deliveryFixture(t)
	principal := DevicePrincipal{UserID: "user", DeviceID: pairing.DeviceID}
	delivery, err := vault.claimQueuedCommand(ctx, principal, command.CommandID, "sim-approved")
	if err != nil {
		t.Fatal(err)
	}
	// Advance this fixture's deadline without waiting an hour.
	if _, err := vault.conn.ExecContext(ctx, `UPDATE vault.send_commands SET expires_at=? WHERE command_id=?`,
		time.Now().Add(-time.Second).UTC().Format(time.RFC3339Nano), command.CommandID); err != nil {
		t.Fatal(err)
	}
	status, err := vault.GetSendStatus(ctx, "user", "client", command.CommandID)
	if err != nil || status.State != "dispatched" {
		t.Fatalf("deadline falsely recalled dispatched work: %#v %v", status, err)
	}
	report := deliveryReport{EventID: "123e4567-e89b-42d3-a456-426614174005", State: "expired"}
	if _, err := vault.recordDeliveryReport(ctx, principal, delivery.CommandID, delivery.Token, report); err == nil {
		t.Fatal("deadline accepted as proof of non-execution")
	}
	report.NotAttempted = true
	wrongPhone := DevicePrincipal{UserID: "other-user", DeviceID: pairing.DeviceID}
	if _, err := vault.recordDeliveryReport(ctx, wrongPhone, delivery.CommandID, delivery.Token, report); !errors.Is(err, errCommandNotFound) {
		t.Fatalf("other tenant refined a command: %v", err)
	}
	status, err = vault.recordDeliveryReport(ctx, principal, delivery.CommandID, delivery.Token, report)
	if err != nil || status.State != "expired" {
		t.Fatalf("no-attempt expiry confirmation failed: %#v %v", status, err)
	}
}

func TestCommandClaimRechecksDeviceExpiryAndConcurrentClaims(t *testing.T) {
	for _, invalidation := range []string{"device", "client-expiry", "command-expiry"} {
		t.Run(invalidation, func(t *testing.T) {
			ctx := context.Background()
			vault, pairing, key, command := deliveryFixture(t)
			var err error
			switch invalidation {
			case "device":
				_, err = vault.conn.ExecContext(ctx, `UPDATE vault.device_credentials SET revoked=1 WHERE device_id=?`, pairing.DeviceID)
			case "client-expiry":
				_, err = vault.conn.ExecContext(ctx, `UPDATE vault.api_keys SET expires_at=? WHERE key_id=?`,
					time.Now().Add(-time.Second).UTC().Format(time.RFC3339Nano), key.KeyID)
			case "command-expiry":
				_, err = vault.conn.ExecContext(ctx, `UPDATE vault.send_commands SET expires_at=? WHERE command_id=?`,
					time.Now().Add(-time.Second).UTC().Format(time.RFC3339Nano), command.CommandID)
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := vault.claimQueuedCommand(ctx, DevicePrincipal{"user", pairing.DeviceID}, command.CommandID, "sim-approved"); err == nil {
				t.Fatal("invalidated authority/deadline still allowed a claim")
			}
			status, err := vault.GetSendStatus(ctx, "user", "client", command.CommandID)
			want := "queued"
			if invalidation == "command-expiry" {
				want = "expired"
			}
			if err != nil || status.State != want {
				t.Fatalf("invalid claim mutated state incorrectly: %#v %v", status, err)
			}
		})
	}
	ctx := context.Background()
	vault, pairing, _, command := deliveryFixture(t)
	results := make(chan error, 6)
	for range 6 {
		go func() {
			_, err := vault.claimQueuedCommand(ctx, DevicePrincipal{"user", pairing.DeviceID}, command.CommandID, "sim-approved")
			results <- err
		}()
	}
	claims := 0
	for range 6 {
		err := <-results
		if err == nil {
			claims++
		} else if !errors.Is(err, errCommandNotDispatchable) {
			t.Fatal(err)
		}
	}
	if claims != 1 {
		t.Fatalf("concurrent peers received %d claims, want one", claims)
	}
}
