package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestVaultPersistsEncryptedTenantRecords(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "gateway.db")
	key := bytes.Repeat([]byte{0x5a}, 32)
	vault, err := OpenVault(ctx, path, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := vault.CreateUser(ctx, "user-a"); err != nil {
		t.Fatal(err)
	}
	if err := vault.CreateUser(ctx, "user-b"); err != nil {
		t.Fatal(err)
	}
	if err := vault.UpsertDevice(ctx, "user-a", Device{DeviceID: "device-a", Name: "phone A"}); err != nil {
		t.Fatal(err)
	}
	if err := vault.UpsertDevice(ctx, "user-b", Device{DeviceID: "device-b", Name: "phone B"}); err != nil {
		t.Fatal(err)
	}
	record, _, err := NewAPIKey("user-a", "client-a", []string{"metadata"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := vault.StoreAPIKey(ctx, record); err != nil {
		t.Fatal(err)
	}
	canary := "vault-body-canary-DoNotPersistInPlaintext"
	if err := vault.UpsertMessages(ctx, "user-a", "device-a", []Message{{
		MessageID: "message-a", DeviceID: "device-a", ConversationID: "conversation-a",
		AddressOriginal: "+15551234567", Direction: "incoming",
		OccurredAt: time.Date(2026, 12, 11, 3, 0, 0, 0, time.UTC),
		Read:       false, Body: canary, Source: "provider",
	}}); err != nil {
		t.Fatal(err)
	}
	for _, filePath := range []string{path, path + "-wal"} {
		data, err := os.ReadFile(filePath)
		if os.IsNotExist(err) && filePath == path+"-wal" {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if bytes.HasPrefix(data, []byte("SQLite format 3\x00")) || bytes.Contains(data, []byte(canary)) {
			t.Fatalf("plaintext SQLite header or message body found in %s", filepath.Base(filePath))
		}
	}
	if err := vault.Close(); err != nil {
		t.Fatal(err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0077 != 0 {
		t.Fatalf("database permissions are not private: %o", info.Mode().Perm())
	}
	sealed, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.HasPrefix(sealed, []byte("SQLite format 3\x00")) || bytes.Contains(sealed, []byte(canary)) {
		t.Fatal("database contains a plaintext SQLite header or message body")
	}
	if _, err := OpenVault(ctx, path, bytes.Repeat([]byte{0xa5}, 32)); err == nil {
		t.Fatal("wrong encryption key opened the database")
	}

	vault, err = OpenVault(ctx, path, key)
	if err != nil {
		t.Fatal(err)
	}
	defer vault.Close()
	got, found, err := vault.LookupAPIKey(ctx, record.KeyID)
	if err != nil || !found || got.SecretHash != record.SecretHash || got.UserID != "user-a" {
		t.Fatalf("API key record did not persist safely: found=%v err=%v", found, err)
	}
	devices, err := vault.ListDevices(ctx, "user-a")
	if err != nil || len(devices) != 1 || devices[0].DeviceID != "device-a" {
		t.Fatalf("user-a device scope mismatch: %#v err=%v", devices, err)
	}
	devices, err = vault.ListDevices(ctx, "user-b")
	if err != nil || len(devices) != 1 || devices[0].DeviceID != "device-b" {
		t.Fatalf("user-b device scope mismatch: %#v err=%v", devices, err)
	}
}

func TestVaultRejectsUnsafePathAndWeakKey(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "unsafe.db")
	if err := os.WriteFile(path, []byte("existing"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenVault(ctx, path, bytes.Repeat([]byte{1}, 32)); err == nil {
		t.Fatal("database with unsafe permissions was accepted")
	}
	if _, err := OpenVault(ctx, filepath.Join(t.TempDir(), "new.db"), []byte("short")); err == nil {
		t.Fatal("short encryption key was accepted")
	}
}

func TestVaultPairsDeviceAndAcknowledgesOnlyCommittedSyncFrames(t *testing.T) {
	ctx := context.Background()
	vault, err := OpenVault(ctx, filepath.Join(t.TempDir(), "gateway.db"), bytes.Repeat([]byte{0x31}, 32))
	if err != nil {
		t.Fatal(err)
	}
	defer vault.Close()
	if err := vault.CreateUser(ctx, "user-a"); err != nil {
		t.Fatal(err)
	}
	code, err := vault.CreatePairingCode(ctx, "user-a", time.Now().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	pairing, err := vault.PairDevice(ctx, code, "Test phone", 90)
	if err != nil {
		t.Fatal(err)
	}
	if pairing.DeviceID == "" || pairing.StreamID == "" || pairing.HistoryDays != 90 ||
		pairing.WindowStartAt.After(time.Now().Add(-89*24*time.Hour)) {
		t.Fatalf("unexpected pairing result: %#v", pairing)
	}
	if _, err := vault.PairDevice(ctx, code, "Second attempt", 90); !errors.Is(err, errInvalidPairingCode) {
		t.Fatalf("pairing code was not single-use: %v", err)
	}
	expiringCode, err := vault.CreatePairingCode(ctx, "user-a", time.Now().Add(5*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond)
	if _, err := vault.PairDevice(ctx, expiringCode, "Expired phone", 90); !errors.Is(err, errInvalidPairingCode) {
		t.Fatalf("expired pairing code was accepted: %v", err)
	}
	credential, found, err := vault.LookupDeviceCredential(ctx, pairing.DeviceID)
	if err != nil || !found {
		t.Fatalf("paired device credential missing: found=%v err=%v", found, err)
	}
	deviceID, deviceSecret, ok := parseDeviceToken(pairing.DeviceToken)
	if !ok || deviceID != pairing.DeviceID || credential.SecretHash != sha256.Sum256(deviceSecret) {
		t.Fatal("pairing result did not match the stored device credential hash")
	}

	frame := PhoneFrame{
		Version: 1, Type: "message.upsert", StreamID: pairing.StreamID, Sequence: 1,
		EventID: "123e4567-e89b-42d3-a456-426614174000",
		Message: PhoneMessage{
			MessageKey: "p1:1797929252219", SIMID: "sim-1", AddressOriginal: "+15551234567", Direction: "incoming",
			OccurredAt: time.Now().UTC(), Body: "synthetic sync test",
		},
	}
	principal := DevicePrincipal{UserID: "user-a", DeviceID: pairing.DeviceID}
	ack, err := vault.IngestPhoneFrame(ctx, principal, frame)
	if err != nil || ack != 1 {
		t.Fatalf("first frame was not committed and acknowledged: ack=%d err=%v", ack, err)
	}
	ack, err = vault.IngestPhoneFrame(ctx, principal, frame)
	if err != nil || ack != 1 {
		t.Fatalf("identical replay was not safely acknowledged: ack=%d err=%v", ack, err)
	}
	conflictingReplay := frame
	conflictingReplay.Message.Body = "different content"
	if _, err := vault.IngestPhoneFrame(ctx, principal, conflictingReplay); err == nil {
		t.Fatal("conflicting replay was accepted")
	}
	gap := frame
	gap.Sequence = 3
	gap.EventID = "123e4567-e89b-42d3-a456-426614174001"
	if _, err := vault.IngestPhoneFrame(ctx, principal, gap); err == nil {
		t.Fatal("non-contiguous frame was accepted")
	}
	if _, err := vault.IngestPhoneFrame(ctx, DevicePrincipal{UserID: "user-b", DeviceID: pairing.DeviceID}, frame); err == nil {
		t.Fatal("sync frame was accepted under a different user")
	}

	vault.mu.Lock()
	defer vault.mu.Unlock()
	var messageCount, lastSequence int
	if err := vault.conn.QueryRowContext(ctx, `SELECT count(*) FROM vault.messages
		WHERE user_id='user-a' AND device_id=?`, pairing.DeviceID).Scan(&messageCount); err != nil {
		t.Fatal(err)
	}
	if err := vault.conn.QueryRowContext(ctx, `SELECT last_seq FROM vault.device_streams
		WHERE user_id='user-a' AND device_id=?`, pairing.DeviceID).Scan(&lastSequence); err != nil {
		t.Fatal(err)
	}
	if messageCount != 1 || lastSequence != 1 {
		t.Fatalf("replay or invalid sequence mutated state: messages=%d last_sequence=%d", messageCount, lastSequence)
	}
}

func TestVaultMigratesVersionOneDataToPairingSchema(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "gateway.db")
	key := bytes.Repeat([]byte{0x73}, 32)
	vault := legacyVault(t, path, key, 1)
	if err := vault.CreateUser(ctx, "user-a"); err != nil {
		t.Fatal(err)
	}
	execRaw(t, vault, `INSERT INTO vault.devices(user_id,device_id,name,sync_state)
		VALUES('user-a','device-a','Existing phone','paired')`)
	legacyTime := time.Date(2026, 12, 11, 0, 0, 0, 100_000_000, time.UTC)
	// Raw SQL: the current write path targets the latest schema.
	execRaw(t, vault, `INSERT INTO vault.messages(user_id,device_id,message_id,conversation_id,
		address_original,direction,occurred_at,read,body,source)
		VALUES('user-a','device-a','legacy-message','legacy-conversation','+15550000001','incoming',
		'2026-12-11T00:00:00.1Z',0,'legacy','provider')`)
	vault.mu.Lock()
	if _, err := vault.conn.ExecContext(ctx, `UPDATE vault.messages SET occurred_at=?
		WHERE user_id='user-a' AND device_id='device-a' AND message_id='legacy-message'`,
		legacyTime.Format(time.RFC3339Nano)); err != nil {
		vault.mu.Unlock()
		vault.Close()
		t.Fatal(err)
	}
	vault.mu.Unlock()
	if err := vault.Close(); err != nil {
		t.Fatal(err)
	}

	vault, err := OpenVault(ctx, path, key)
	if err != nil {
		t.Fatal(err)
	}
	defer vault.Close()
	devices, err := vault.ListDevices(ctx, "user-a")
	if err != nil || len(devices) != 1 || devices[0].DeviceID != "device-a" {
		t.Fatalf("v1 device data was lost during migration: %#v err=%v", devices, err)
	}
	var version int
	vault.mu.Lock()
	defer vault.mu.Unlock()
	if err := vault.conn.QueryRowContext(ctx, "PRAGMA vault.user_version").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != vaultSchemaVersion {
		t.Fatalf("schema version after migration=%d, want %d", version, vaultSchemaVersion)
	}
	var storedTime string
	if err := vault.conn.QueryRowContext(ctx, `SELECT occurred_at FROM vault.messages
		WHERE user_id='user-a' AND device_id='device-a' AND message_id='legacy-message'`).
		Scan(&storedTime); err != nil {
		t.Fatal(err)
	}
	if storedTime != "2026-12-11T00:00:00.100000000Z" {
		t.Fatalf("legacy message timestamp was not normalized for stable ordering: %q", storedTime)
	}
}
