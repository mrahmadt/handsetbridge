package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"
)

// legacyVault opens a database that genuinely carries an older schema version.
func legacyVault(t *testing.T, path string, key []byte, version int) *Vault {
	t.Helper()
	vault, err := openVaultAt(context.Background(), path, key, true, version)
	if err != nil {
		t.Fatal(err)
	}
	return vault
}

func execRaw(t *testing.T, vault *Vault, statements ...string) {
	t.Helper()
	vault.mu.Lock()
	defer vault.mu.Unlock()
	for _, statement := range statements {
		if _, err := vault.conn.ExecContext(context.Background(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

func queryInt(t *testing.T, vault *Vault, query string, args ...any) int {
	t.Helper()
	vault.mu.Lock()
	defer vault.mu.Unlock()
	var value int
	if err := vault.conn.QueryRowContext(context.Background(), query, args...).Scan(&value); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return value
}

func foreignKeyViolations(t *testing.T, vault *Vault) int {
	t.Helper()
	vault.mu.Lock()
	defer vault.mu.Unlock()
	rows, err := vault.conn.QueryContext(context.Background(), "PRAGMA vault.foreign_key_check")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		count++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestMCPAppsPolicyMigrationDefaultsOff(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "gateway.db")
	key := bytes.Repeat([]byte{0x42}, 32)
	legacy := legacyVault(t, path, key, 10)
	if err := legacy.CreateUser(ctx, "user"); err != nil {
		t.Fatal(err)
	}
	record, _, err := NewAPIKey("user", "search-agent", []string{"metadata", "bodies"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := legacy.StoreAPIKey(ctx, record); err != nil {
		t.Fatal(err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}

	vault, err := OpenVault(ctx, path, key)
	if err != nil {
		t.Fatal(err)
	}
	defer vault.Close()
	migrated, found, err := vault.LookupAPIKey(ctx, record.KeyID)
	if err != nil || !found || migrated.MCPAppsEnabled {
		t.Fatalf("migrated key policy should default off: found=%t enabled=%t err=%v",
			found, migrated.MCPAppsEnabled, err)
	}
}

func TestDeliveryMigrationPreservesQueuedIntentAndHistory(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "gateway.db")
	key := bytes.Repeat([]byte{0x41}, 32)
	expiry := time.Now().Add(time.Hour).UTC()
	intent, err := json.Marshal(commandIntent{
		DeviceID: "device-a", SIMID: "sim-a", Recipient: "+15550000001", Text: "Synthetic delivery; no radio",
		AllowQueue: true, ExpiresAt: expiry.Format(time.RFC3339Nano),
	})
	if err != nil {
		t.Fatal(err)
	}
	legacy := legacyVault(t, path, key, 5)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	execRaw(t, legacy,
		`INSERT INTO vault.users(user_id, created_at) VALUES('user', '`+now+`')`,
		`INSERT INTO vault.devices(user_id, device_id, name, sync_state) VALUES('user', 'device-a', 'Legacy', 'paired')`,
	)
	hash := sha256.Sum256(intent)
	legacy.mu.Lock()
	if _, err := legacy.conn.ExecContext(ctx, `INSERT INTO vault.send_commands
		(command_id, user_id, client_id, device_id, sim_id, recipient, message_text, intent_hash,
		idempotency_key, state, created_at, expires_at, allow_queue)
		VALUES('command-a', 'user', 'client', 'device-a', 'sim-a', '+15550000001',
		'Synthetic delivery; no radio', ?, 'synthetic-request', 'queued', ?, ?, 1)`,
		hash[:], now, expiry.Format(time.RFC3339Nano)); err != nil {
		legacy.mu.Unlock()
		t.Fatal(err)
	}
	legacy.mu.Unlock()
	execRaw(t, legacy, `INSERT INTO vault.send_command_history(command_id, transition_index, state, at)
		VALUES('command-a', 0, 'queued', '`+now+`')`)
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}

	vault, err := OpenVault(ctx, path, key)
	if err != nil {
		t.Fatal(err)
	}
	defer vault.Close()
	status, err := vault.CreateSendCommand(ctx, "user", "client", "device-a", "sim-a",
		"+15550000001", "Synthetic delivery; no radio", "synthetic-request", true, &expiry)
	if err != nil || status.CommandID != "command-a" || status.State != "queued" || len(status.History) != 1 {
		t.Fatalf("migration lost queue/idempotency/history: %#v %v", status, err)
	}
	status, err = vault.CancelSend(ctx, "user", "client", "command-a")
	if err != nil || status.State != "cancelled" || len(status.History) != 2 {
		t.Fatalf("migrated history foreign key no longer works: %#v %v", status, err)
	}
}

func TestVaultMigratesVersionSixLedgerAndEnablesOnlineSends(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "gateway.db")
	key := bytes.Repeat([]byte{0x42}, 32)
	legacy := legacyVault(t, path, key, 6)
	if got := queryInt(t, legacy, "PRAGMA vault.user_version"); got != 6 {
		t.Fatalf("fixture is at schema %d, want 6", got)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	later := time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)
	execRaw(t, legacy,
		`INSERT INTO vault.users(user_id, created_at) VALUES('user', '`+now+`')`,
		`INSERT INTO vault.devices(user_id, device_id, name, sync_state) VALUES('user', 'device-a', 'Legacy', 'ready')`,
		`INSERT INTO vault.device_credentials(device_id, user_id, secret_hash) VALUES('device-a', 'user', randomblob(32))`,
	)
	for _, row := range []struct{ id, state string }{{"queued-1", "queued"}, {"dispatched-1", "dispatched"}, {"submitted-1", "submitted"}} {
		token := "NULL"
		if row.state != "queued" {
			token = "randomblob(32)"
		}
		execRaw(t, legacy,
			`INSERT INTO vault.send_commands (command_id, user_id, client_id, device_id, sim_id, recipient,
				message_text, intent_hash, state, created_at, expires_at, allow_queue, dispatch_token_hash)
				VALUES('`+row.id+`', 'user', 'client', 'device-a', 'sim-a', '+15550000001', 'Synthetic', randomblob(32),
				'`+row.state+`', '`+now+`', '`+later+`', 1, `+token+`)`,
			`INSERT INTO vault.send_command_history(command_id, transition_index, state, at)
				VALUES('`+row.id+`', 0, 'queued', '`+now+`')`,
		)
	}
	execRaw(t, legacy,
		`INSERT INTO vault.send_command_history(command_id, transition_index, state, at)
			VALUES('submitted-1', 1, 'dispatched', '`+now+`'), ('submitted-1', 2, 'submitted', '`+now+`')`,
		`INSERT INTO vault.command_reports(command_id, event_id, digest)
			VALUES('submitted-1', '123e4567-e89b-42d3-a456-426614174001', randomblob(32))`,
	)
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}

	vault, err := OpenVault(ctx, path, key)
	if err != nil {
		t.Fatal(err)
	}
	defer vault.Close()
	if got := queryInt(t, vault, "PRAGMA vault.user_version"); got != vaultSchemaVersion {
		t.Fatalf("schema version %d, want %d", got, vaultSchemaVersion)
	}
	if tables := queryInt(t, vault, `SELECT count(*) FROM vault.sqlite_master WHERE type='table' AND
		name IN ('contacts', 'contact_numbers', 'contact_emails', 'contact_syncs')`); tables != 4 {
		t.Fatalf("migration created %d of the 4 contact tables", tables)
	}
	if queryInt(t, vault, `SELECT count(*) FROM vault.sqlite_master WHERE type='table' AND name='contact_edits'`) != 1 {
		t.Fatal("migration did not create the contact_edits table")
	}
	if rows := foreignKeyViolations(t, vault); rows != 0 {
		t.Fatalf("migration left %d dangling foreign keys", rows)
	}
	if leftovers := queryInt(t, vault, `SELECT count(*) FROM vault.sqlite_master WHERE name LIKE '%_v7'`); leftovers != 0 {
		t.Fatalf("migration left %d temporary tables", leftovers)
	}
	for _, index := range []string{"send_commands_client_created", "send_commands_expiry", "send_commands_device_state"} {
		if queryInt(t, vault, `SELECT count(*) FROM vault.sqlite_master WHERE type='index' AND name=?`, index) != 1 {
			t.Fatalf("index %s was not recreated", index)
		}
	}
	for id, wantHistory := range map[string]int{"queued-1": 1, "dispatched-1": 1, "submitted-1": 3} {
		status, err := vault.GetSendStatus(ctx, "user", "client", id)
		if err != nil || len(status.History) != wantHistory {
			t.Fatalf("%s lost its history: %#v %v", id, status, err)
		}
	}
	for id, want := range map[string]int{"queued-1": 0, "dispatched-1": 1, "submitted-1": 1} {
		if got := queryInt(t, vault, `SELECT dispatch_count FROM vault.send_commands WHERE command_id=?`, id); got != want {
			t.Fatalf("%s dispatch_count=%d, want %d", id, got, want)
		}
	}
	if queryInt(t, vault, `SELECT count(*) FROM vault.command_reports`) != 1 {
		t.Fatal("delivery report digest was lost")
	}
	devices, err := vault.ListDevices(ctx, "user")
	if err != nil || len(devices) != 1 || devices[0].SendingEnabled || devices[0].AppVersion != "" || len(devices[0].SIMs) != 0 {
		t.Fatalf("migrated device has unexpected live-phone state: %#v %v", devices, err)
	}

	execRaw(t, vault, `UPDATE vault.devices SET sending_enabled=1 WHERE device_id='device-a'`)
	seedSIM(t, vault, "user", "device-a", "sim-a")
	command, err := vault.CreateSend(ctx, SendRequest{
		UserID: "user", ClientID: "client", DeviceID: "device-a", SIMID: "sim-a", Recipient: "+15550000001",
		Text: "Synthetic online send", AllowQueue: false, DeviceOnline: true,
	})
	if err != nil || command.State != "queued" || command.AllowQueue {
		t.Fatalf("migrated ledger cannot hold allow_queue=false: %#v %v", command, err)
	}
	status, err := vault.CancelSend(ctx, "user", "client", "queued-1")
	if err != nil || status.State != "cancelled" {
		t.Fatalf("migrated history foreign key is broken: %#v %v", status, err)
	}
	if err := vault.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenVault(ctx, path, key)
	if err != nil {
		t.Fatalf("second open of a migrated database failed: %v", err)
	}
	defer reopened.Close()
	if got := queryInt(t, reopened, `SELECT count(*) FROM vault.send_commands`); got != 4 {
		t.Fatalf("reopened ledger has %d rows, want 4", got)
	}
}
