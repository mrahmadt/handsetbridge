package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestEncryptedBackupRestoresDataWithoutRevivingAuthority(t *testing.T) {
	ctx := context.Background()
	vault, pairing, key, command := deliveryFixture(t)
	canary := "backupCanaryNeverPlaintext"
	if err := vault.UpsertMessages(ctx, "user", pairing.DeviceID, []Message{{
		MessageID: "message", DeviceID: pairing.DeviceID, SIMID: "sim-approved",
		ConversationID: "conversation", AddressOriginal: "+15550000001", Direction: "incoming",
		OccurredAt: time.Now().UTC(), Body: canary, Source: "provider",
	}}); err != nil {
		t.Fatal(err)
	}
	expiry := time.Now().Add(time.Hour)
	dispatched, err := vault.CreateSendCommand(ctx, "user", "client", pairing.DeviceID, "sim-approved",
		"+15550000001", "Synthetic only", "second", true, &expiry)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := vault.claimQueuedCommand(ctx, DevicePrincipal{"user", pairing.DeviceID}, dispatched.CommandID, "sim-approved"); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	snapshot := filepath.Join(dir, "snapshot")
	dbKey := make([]byte, 32)
	if err := vault.CreateUser(ctx, ownerID); err != nil {
		t.Fatal(err)
	}
	if _, err := vault.StartAdminSetup(ctx, false, ""); err != nil {
		t.Fatal(err)
	}
	execRaw(t, vault, `INSERT INTO vault.webhooks(key_id,url,private_ip,secret,incoming,statuses,since)
		SELECT key_id,'https://example.com','','fixture',1,1,'2026-01-01T00:00:00Z' FROM vault.api_keys`,
		`INSERT INTO vault.webhook_outbox(key_id,device_id,kind,data,occurred_at)
		SELECT key_id,'','webhook.test','{}','2026-01-01T00:00:00Z' FROM vault.webhooks`)
	if queryInt(t, vault, "SELECT count(*) FROM vault.webhook_outbox") == 0 {
		t.Fatal("expected a pending delivery before backup")
	}
	if err := vault.Backup(ctx, snapshot, dbKey); err != nil {
		t.Fatal(err)
	}
	if err := vault.Backup(ctx, snapshot, dbKey); err == nil {
		t.Fatal("backup overwrote an existing snapshot")
	}
	data, err := os.ReadFile(filepath.Join(snapshot, "vault.db"))
	if err != nil || len(data) == 0 || bytes.Contains(data, []byte(canary)) ||
		bytes.HasPrefix(data, []byte("SQLite format 3")) {
		t.Fatalf("snapshot was missing or plaintext: %v", err)
	}
	target := filepath.Join(dir, "restored.db")
	if err := RestoreVault(ctx, snapshot, target, bytes.Repeat([]byte{1}, 32)); err == nil {
		t.Fatal("wrong key restored a snapshot")
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatal("failed restore left a database destination behind")
	}
	if err := RestoreVault(ctx, snapshot, target, dbKey); err != nil {
		t.Fatal(err)
	}
	if err := RestoreVault(ctx, snapshot, target, dbKey); err == nil {
		t.Fatal("restore overwrote an existing destination")
	}
	restored, err := OpenVault(ctx, target, dbKey)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	if queryInt(t, restored, "SELECT count(*) FROM vault.admin") != 0 {
		t.Fatal("restore retained owner authentication material")
	}
	if queryInt(t, restored, "SELECT count(*) FROM vault.webhooks") != 0 ||
		queryInt(t, restored, "SELECT count(*) FROM vault.webhook_outbox") != 0 {
		t.Fatal("restore retained a webhook or pending delivery")
	}
	page, err := restored.SearchMessages(ctx, "user", "client", MessageSearchFilter{Query: canary}, true, "", 50)
	if err != nil || len(page.Items) != 1 || page.Items[0].Body == nil || *page.Items[0].Body != canary {
		t.Fatalf("snapshot lost messages or FTS: %#v %v", page, err)
	}
	otherPage, err := restored.SearchMessages(ctx, "other-user", "client", MessageSearchFilter{Query: canary}, true, "", 50)
	if err != nil || len(otherPage.Items) != 0 {
		t.Fatalf("restored search crossed tenant scope: %#v %v", otherPage, err)
	}
	for _, id := range []string{command.CommandID, dispatched.CommandID} {
		status, err := restored.GetSendStatus(ctx, "user", "client", id)
		if err != nil || status.State != "outcome-unknown" {
			t.Fatalf("restore revived pending execution: %#v %v", status, err)
		}
		if _, err := restored.claimQueuedCommand(ctx, DevicePrincipal{"user", pairing.DeviceID}, id, "sim-approved"); err == nil {
			t.Fatal("restored command became dispatchable")
		}
	}
	devices, err := restored.ListDevices(ctx, "user")
	if err != nil || len(devices) != 1 || len(devices[0].SIMs) != 1 || devices[0].SIMs[0].SIMID != "sim-approved" ||
		devices[0].SyncState != "restore-required" {
		t.Fatalf("restore lost the SIM inventory or kept the device trusted: %#v %v", devices, err)
	}
	record, found, err := restored.LookupAPIKey(ctx, key.KeyID)
	if err != nil || !found || !record.Revoked {
		t.Fatalf("restore revived an API key: found=%v err=%v", found, err)
	}
	credential, found, err := restored.LookupDeviceCredential(ctx, pairing.DeviceID)
	if err != nil || !found || !credential.Revoked {
		t.Fatalf("restore revived a device credential: found=%v err=%v", found, err)
	}
	status, err := vault.GetSendStatus(ctx, "user", "client", command.CommandID)
	if err != nil || status.State != "queued" {
		t.Fatalf("restore modified the original database: %#v %v", status, err)
	}
	after, err := os.ReadFile(filepath.Join(snapshot, "vault.db"))
	if err != nil || !bytes.Equal(data, after) {
		t.Fatalf("restore modified its snapshot: %v", err)
	}
	data[len(data)/2] ^= 0x80
	if err := os.WriteFile(filepath.Join(snapshot, "vault.db"), data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := RestoreVault(ctx, snapshot, filepath.Join(dir, "tampered.db"), dbKey); err == nil {
		t.Fatal("tampered snapshot was accepted")
	}
	manifestPath := filepath.Join(snapshot, "manifest.json")
	rawManifest, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	var manifest backupManifest
	if err := json.Unmarshal(rawManifest, &manifest); err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256(data)
	manifest.SHA256 = hex.EncodeToString(hash[:])
	rawManifest, err = json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifestPath, rawManifest, 0600); err != nil {
		t.Fatal(err)
	}
	forgedTarget := filepath.Join(dir, "forged.db")
	if err := RestoreVault(ctx, snapshot, forgedTarget, dbKey); err == nil {
		t.Fatal("corrupt ciphertext with a rewritten checksum passed authenticated integrity checks")
	}
	if _, err := os.Stat(forgedTarget); !os.IsNotExist(err) {
		t.Fatal("failed integrity check published a database")
	}
	staging, err := filepath.Glob(filepath.Join(dir, ".handsetbridge-restore-*"))
	if err != nil || len(staging) != 0 {
		t.Fatalf("failed restore did not clean its private staging files: %v", err)
	}
}

func TestBackupDoesNotMigrateLiveStoreAndRestoreAcceptsOlderSnapshot(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	original := filepath.Join(dir, "legacy.db")
	key := make([]byte, 32)
	vault := legacyVault(t, original, key, 5)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	later := time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)
	execRaw(t, vault,
		`INSERT INTO vault.users(user_id, created_at) VALUES('user', '`+now+`')`,
		`INSERT INTO vault.devices(user_id, device_id, name, sync_state) VALUES('user', 'device-a', 'Legacy', 'paired')`,
		`INSERT INTO vault.send_commands (command_id, user_id, client_id, device_id, sim_id, recipient,
			message_text, intent_hash, state, created_at, expires_at, allow_queue)
			VALUES('legacy-command', 'user', 'client', 'device-a', 'sim-a', '+15550000001', 'Synthetic',
			randomblob(32), 'queued', '`+now+`', '`+later+`', 1)`,
		`INSERT INTO vault.send_command_history(command_id, transition_index, state, at)
			VALUES('legacy-command', 0, 'queued', '`+now+`')`,
	)
	snapshot := filepath.Join(dir, "v5-snapshot")
	if err := vault.Backup(ctx, snapshot, key); err != nil {
		t.Fatal(err)
	}
	if err := vault.Close(); err != nil {
		t.Fatal(err)
	}
	if backup, err := OpenVaultForBackup(ctx, original, key); err == nil {
		backup.Close()
		t.Fatal("backup silently upgraded an older live store")
	}
	legacy, err := openVault(ctx, original, key, false)
	if err != nil {
		t.Fatal(err)
	}
	var version int
	err = legacy.conn.QueryRowContext(ctx, "PRAGMA vault.user_version").Scan(&version)
	legacy.Close()
	if err != nil || version != 5 {
		t.Fatalf("backup changed live schema: version=%d err=%v", version, err)
	}
	target := filepath.Join(dir, "restored.db")
	if err := RestoreVault(ctx, snapshot, target, key); err != nil {
		t.Fatal(err)
	}
	restored, err := OpenVault(ctx, target, key)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	status, err := restored.GetSendStatus(ctx, "user", "client", "legacy-command")
	if err != nil || status.State != "outcome-unknown" || len(status.History) != 2 {
		t.Fatalf("older snapshot was not migrated and reconciled safely: %#v %v", status, err)
	}
}

type crashBeforeDatabaseContext struct{ context.Context }

func (crashBeforeDatabaseContext) Done() <-chan struct{} {
	// Terminate without running defers at the first SQL context check, after
	// the snapshot bytes have been copied but before authority reconciliation.
	os.Exit(99)
	return nil
}

func TestRestoreCrashBeforeReconciliationNeverPublishes(t *testing.T) {
	if snapshot := os.Getenv("HANDSETBRIDGE_RESTORE_CRASH_FIXTURE"); snapshot != "" {
		_ = RestoreVault(crashBeforeDatabaseContext{context.Background()}, snapshot,
			os.Getenv("HANDSETBRIDGE_RESTORE_CRASH_DESTINATION"), make([]byte, 32))
		os.Exit(3)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	vault, _, _, command := deliveryFixture(t)
	dir := t.TempDir()
	snapshot := filepath.Join(dir, "snapshot")
	target := filepath.Join(dir, "restored.db")
	key := make([]byte, 32)
	if err := vault.Backup(ctx, snapshot, key); err != nil {
		t.Fatal(err)
	}
	child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestRestoreCrashBeforeReconciliationNeverPublishes$")
	child.Env = append(os.Environ(),
		"HANDSETBRIDGE_RESTORE_CRASH_FIXTURE="+snapshot, "HANDSETBRIDGE_RESTORE_CRASH_DESTINATION="+target)
	output, err := child.CombinedOutput()
	exit, ok := err.(*exec.ExitError)
	if !ok || exit.ExitCode() != 99 {
		t.Fatalf("fault injection did not terminate at the SQL boundary: %v %s", err, output)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatal("aborted restore published an unreconciled database")
	}
	staging, err := filepath.Glob(filepath.Join(dir, ".handsetbridge-restore-*", "vault.db"))
	if err != nil || len(staging) != 1 {
		t.Fatalf("fault injection did not leave its copied staging file: %v", err)
	}
	if err := RestoreVault(ctx, snapshot, target, key); err != nil {
		t.Fatal(err)
	}
	restored, err := OpenVault(ctx, target, key)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	status, err := restored.GetSendStatus(ctx, "user", "client", command.CommandID)
	if err != nil || status.State != "outcome-unknown" {
		t.Fatalf("retry after interrupted restore revived execution: %#v %v", status, err)
	}
}
