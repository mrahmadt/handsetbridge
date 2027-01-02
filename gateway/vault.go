package gateway

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	_ "github.com/mattn/go-sqlite3"
)

type Message struct {
	MessageID       string    `json:"message_id"`
	DeviceID        string    `json:"device_id"`
	SIMID           string    `json:"sim_id"`
	ConversationID  string    `json:"conversation_id"`
	AddressOriginal string    `json:"address_original"`
	Direction       string    `json:"direction"`
	OccurredAt      time.Time `json:"occurred_at"`
	Read            bool      `json:"read"`
	Body            string    `json:"body"`
	Source          string    `json:"source"`
}

const vaultSchemaVersion = 13

// apiKeyGrants are the permissions an API key can hold. contacts_write
// requires contacts.
var apiKeyGrants = []string{"metadata", "bodies", "send", "contacts", "contacts_write"}

type Vault struct {
	db        *sql.DB
	conn      *sql.Conn
	cursorKey [32]byte
	mu        sync.Mutex
}

func OpenVault(ctx context.Context, path string, key []byte) (*Vault, error) {
	return openVault(ctx, path, key, true)
}

// OpenVaultForBackup never creates or migrates a live database. Take upgrade
// backups with the binary that owns the existing schema.
func OpenVaultForBackup(ctx context.Context, path string, key []byte) (*Vault, error) {
	if _, err := os.Lstat(path); err != nil {
		return nil, err
	}
	vault, err := openVault(ctx, path, key, false)
	if err != nil {
		return nil, err
	}
	var version int
	err = vault.conn.QueryRowContext(ctx, "PRAGMA vault.user_version").Scan(&version)
	if err != nil || version != vaultSchemaVersion {
		closeErr := vault.Close()
		return nil, errors.Join(err, closeErr, errors.New("backup requires the binary matching the stored schema; no migration was performed"))
	}
	return vault, nil
}

func openVault(ctx context.Context, path string, key []byte, upgrade bool) (*Vault, error) {
	return openVaultAt(ctx, path, key, upgrade, vaultSchemaVersion)
}

// openVaultAt migrates to target rather than the latest schema so tests can
// build databases that genuinely carry an older version.
func openVaultAt(ctx context.Context, path string, key []byte, upgrade bool, target int) (*Vault, error) {
	if len(key) != 32 {
		return nil, errors.New("database key must be exactly 32 bytes")
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if err := preparePrivateDatabaseFile(path); err != nil {
		return nil, err
	}

	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	conn, err := db.Conn(ctx)
	if err != nil {
		db.Close()
		return nil, err
	}
	fail := func(err error) (*Vault, error) {
		_ = conn.Close()
		_ = db.Close()
		return nil, err
	}
	var cipherVersion string
	if err := conn.QueryRowContext(ctx, "PRAGMA cipher_version").Scan(&cipherVersion); err != nil ||
		strings.TrimSpace(cipherVersion) == "" {
		return fail(errors.New("SQLCipher is required; plain SQLite is not supported"))
	}
	var memoryOnly, extensionsEnabled int
	if err := conn.QueryRowContext(ctx, `SELECT
		sqlite_compileoption_used('TEMP_STORE=3'),
		sqlite_compileoption_used('ENABLE_LOAD_EXTENSION')`).Scan(&memoryOnly, &extensionsEnabled); err != nil ||
		memoryOnly != 1 || extensionsEnabled != 0 {
		return fail(errors.New("SQLCipher must use memory-only temporary storage with extension loading disabled"))
	}
	keyText := hex.EncodeToString(key)
	if _, err := conn.ExecContext(ctx, "ATTACH DATABASE ? AS vault KEY ?", path, keyText); err != nil {
		return fail(errors.New("cannot open encrypted database"))
	}
	if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys=ON"); err != nil {
		return fail(err)
	}
	if _, err := conn.ExecContext(ctx, "PRAGMA temp_store=MEMORY"); err != nil {
		return fail(err)
	}
	var journalMode string
	if err := conn.QueryRowContext(ctx, "PRAGMA vault.journal_mode=WAL").Scan(&journalMode); err != nil ||
		!strings.EqualFold(journalMode, "wal") {
		return fail(errors.New("encrypted database WAL mode is required"))
	}
	if _, err := conn.ExecContext(ctx, "PRAGMA vault.synchronous=FULL"); err != nil {
		return fail(err)
	}
	if upgrade {
		if err := migrateVaultTo(ctx, conn, target); err != nil {
			return fail(err)
		}
	} else {
		var version int
		if err := conn.QueryRowContext(ctx, "PRAGMA vault.user_version").Scan(&version); err != nil {
			return fail(errors.New("encrypted database key is invalid or schema is unreadable"))
		}
		if version < 1 || version > vaultSchemaVersion {
			return fail(fmt.Errorf("unsupported database schema version %d", version))
		}
	}
	cursorKey := sha256.Sum256(append([]byte("handsetbridge-cursor-key-v1\x00"), key...))
	return &Vault{db: db, conn: conn, cursorKey: cursorKey}, nil
}

func preparePrivateDatabaseFile(path string) error {
	info, err := os.Lstat(path)
	if err == nil {
		if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
			return errors.New("database must be a regular file with owner-only permissions")
		}
		return nil
	}
	if !os.IsNotExist(err) {
		return err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	return file.Close()
}

func migrateVault(ctx context.Context, conn *sql.Conn) error {
	return migrateVaultTo(ctx, conn, vaultSchemaVersion)
}

func migrateVaultTo(ctx context.Context, conn *sql.Conn, target int) error {
	var version int
	if err := conn.QueryRowContext(ctx, "PRAGMA vault.user_version").Scan(&version); err != nil {
		return errors.New("encrypted database key is invalid or schema is unreadable")
	}
	if version > vaultSchemaVersion {
		return fmt.Errorf("unsupported database schema version %d", version)
	}
	if version == 0 && version < target {
		statements := []string{
			`CREATE TABLE vault.users (
			user_id TEXT PRIMARY KEY,
			created_at TEXT NOT NULL
		)`,
			`CREATE TABLE vault.api_keys (
			key_id TEXT PRIMARY KEY,
			user_id TEXT NOT NULL,
			client_id TEXT NOT NULL,
			secret_hash BLOB NOT NULL CHECK(length(secret_hash) = 32),
			grants_json TEXT NOT NULL,
			expires_at TEXT,
			revoked INTEGER NOT NULL DEFAULT 0 CHECK(revoked IN (0, 1)),
			FOREIGN KEY(user_id) REFERENCES users(user_id)
		)`,
			`CREATE INDEX vault.api_keys_user_client ON api_keys(user_id, client_id)`,
			`CREATE TABLE vault.devices (
			user_id TEXT NOT NULL,
			device_id TEXT NOT NULL,
			name TEXT NOT NULL,
			last_sync_at TEXT,
			sync_state TEXT NOT NULL,
			window_start TEXT,
			PRIMARY KEY(user_id, device_id),
			FOREIGN KEY(user_id) REFERENCES users(user_id)
		)`,
			`CREATE TABLE vault.messages (
			user_id TEXT NOT NULL,
			device_id TEXT NOT NULL,
			message_id TEXT NOT NULL,
			sim_id TEXT,
			conversation_id TEXT NOT NULL,
			address_original TEXT NOT NULL,
			direction TEXT NOT NULL CHECK(direction IN ('incoming', 'outgoing')),
			occurred_at TEXT NOT NULL,
			read INTEGER NOT NULL CHECK(read IN (0, 1)),
			body TEXT NOT NULL,
			source TEXT NOT NULL CHECK(source IN ('provider', 'broadcast-provisional')),
			PRIMARY KEY(user_id, device_id, message_id),
			FOREIGN KEY(user_id, device_id) REFERENCES devices(user_id, device_id)
		)`,
			`CREATE INDEX vault.messages_conversation_time
			ON messages(user_id, device_id, sim_id, conversation_id, occurred_at, message_id)`,
			`CREATE VIRTUAL TABLE vault.message_fts USING fts5(
			user_id UNINDEXED, device_id UNINDEXED, message_id UNINDEXED, body
		)`,
		}
		if err := applyMigration(ctx, conn, statements, 1); err != nil {
			return err
		}
		version = 1
	}
	if version == 1 && version < target {
		statements := []string{
			`CREATE TABLE vault.pairing_codes (
				code_hash BLOB PRIMARY KEY CHECK(length(code_hash) = 32),
				user_id TEXT NOT NULL,
				expires_at TEXT NOT NULL,
				consumed_at TEXT,
				FOREIGN KEY(user_id) REFERENCES users(user_id)
			)`,
			`CREATE TABLE vault.device_credentials (
				device_id TEXT PRIMARY KEY,
				user_id TEXT NOT NULL,
				secret_hash BLOB NOT NULL CHECK(length(secret_hash) = 32),
				revoked INTEGER NOT NULL DEFAULT 0 CHECK(revoked IN (0, 1)),
				FOREIGN KEY(user_id, device_id) REFERENCES devices(user_id, device_id)
			)`,
			`CREATE TABLE vault.device_streams (
				user_id TEXT NOT NULL,
				device_id TEXT NOT NULL,
				stream_id TEXT NOT NULL,
				last_seq INTEGER NOT NULL DEFAULT 0 CHECK(last_seq >= 0),
				PRIMARY KEY(user_id, device_id),
				FOREIGN KEY(user_id, device_id) REFERENCES devices(user_id, device_id)
			)`,
			`CREATE TABLE vault.sync_events (
				user_id TEXT NOT NULL,
				device_id TEXT NOT NULL,
				stream_id TEXT NOT NULL,
				seq INTEGER NOT NULL CHECK(seq > 0),
				event_id TEXT NOT NULL,
				digest BLOB NOT NULL CHECK(length(digest) = 32),
				PRIMARY KEY(user_id, device_id, stream_id, seq),
				UNIQUE(user_id, device_id, event_id),
				FOREIGN KEY(user_id, device_id) REFERENCES devices(user_id, device_id)
			)`,
			`CREATE INDEX vault.pairing_codes_expiry ON pairing_codes(expires_at)`,
		}
		if err := applyMigration(ctx, conn, statements, 2); err != nil {
			return err
		}
		version = 2
	}
	if version == 2 && version < target {
		if err := normalizeMessageTimestamps(ctx, conn); err != nil {
			return err
		}
		version = 3
	}
	if version == 3 && version < target {
		statements := []string{
			`CREATE TABLE vault.send_commands (
				command_id TEXT PRIMARY KEY,
				user_id TEXT NOT NULL,
				client_id TEXT NOT NULL,
				device_id TEXT NOT NULL,
				sim_id TEXT NOT NULL,
				recipient TEXT NOT NULL,
				message_text TEXT NOT NULL,
				intent_hash BLOB NOT NULL CHECK(length(intent_hash) = 32),
				idempotency_key TEXT,
				state TEXT NOT NULL CHECK(state IN ('queued', 'cancelled', 'expired')),
				created_at TEXT NOT NULL,
				expires_at TEXT NOT NULL,
				allow_queue INTEGER NOT NULL CHECK(allow_queue = 1),
				reason TEXT,
				cancellation_requested INTEGER NOT NULL DEFAULT 0 CHECK(cancellation_requested IN (0, 1)),
				UNIQUE(user_id, client_id, idempotency_key),
				FOREIGN KEY(user_id, device_id) REFERENCES devices(user_id, device_id)
			)`,
			`CREATE INDEX vault.send_commands_client_created
				ON send_commands(user_id, client_id, created_at, command_id)`,
			`CREATE INDEX vault.send_commands_expiry
				ON send_commands(state, expires_at)`,
			`CREATE TABLE vault.send_command_history (
				command_id TEXT NOT NULL,
				transition_index INTEGER NOT NULL CHECK(transition_index >= 0),
				state TEXT NOT NULL CHECK(state IN ('queued', 'cancelled', 'expired')),
				at TEXT NOT NULL,
				reason TEXT,
				PRIMARY KEY(command_id, transition_index),
				FOREIGN KEY(command_id) REFERENCES send_commands(command_id) ON DELETE CASCADE
			)`,
		}
		if err := applyMigration(ctx, conn, statements, 4); err != nil {
			return err
		}
		version = 4
	}
	if version == 4 && version < target {
		statements := []string{
			`ALTER TABLE vault.devices ADD COLUMN messages_revision INTEGER NOT NULL DEFAULT 0
				CHECK(messages_revision >= 0)`,
			`CREATE TRIGGER vault.messages_insert_revision AFTER INSERT ON messages BEGIN
				UPDATE devices SET messages_revision=messages_revision+1
				WHERE user_id=NEW.user_id AND device_id=NEW.device_id;
			END`,
			`CREATE TRIGGER vault.messages_update_revision AFTER UPDATE ON messages BEGIN
				UPDATE devices SET messages_revision=messages_revision+1
				WHERE (user_id=OLD.user_id AND device_id=OLD.device_id)
					OR (user_id=NEW.user_id AND device_id=NEW.device_id);
			END`,
			`CREATE TRIGGER vault.messages_delete_revision AFTER DELETE ON messages BEGIN
				UPDATE devices SET messages_revision=messages_revision+1
				WHERE user_id=OLD.user_id AND device_id=OLD.device_id;
			END`,
		}
		if err := applyMigration(ctx, conn, statements, 5); err != nil {
			return err
		}
		version = 5
	}
	if version == 5 && version < target {
		statements := []string{
			`CREATE TABLE vault.send_commands_v6 (
				command_id TEXT PRIMARY KEY,
				user_id TEXT NOT NULL,
				client_id TEXT NOT NULL,
				device_id TEXT NOT NULL,
				sim_id TEXT NOT NULL,
				recipient TEXT NOT NULL,
				message_text TEXT NOT NULL,
				intent_hash BLOB NOT NULL CHECK(length(intent_hash) = 32),
				idempotency_key TEXT,
				state TEXT NOT NULL CHECK(state IN
					('queued', 'dispatched', 'submitted', 'delivered', 'failed', 'outcome-unknown', 'cancelled', 'expired')),
				created_at TEXT NOT NULL,
				expires_at TEXT NOT NULL,
				allow_queue INTEGER NOT NULL CHECK(allow_queue = 1),
				reason TEXT,
				cancellation_requested INTEGER NOT NULL DEFAULT 0 CHECK(cancellation_requested IN (0, 1)),
				dispatch_token_hash BLOB CHECK(dispatch_token_hash IS NULL OR length(dispatch_token_hash) = 32),
				UNIQUE(user_id, client_id, idempotency_key),
				FOREIGN KEY(user_id, device_id) REFERENCES devices(user_id, device_id)
			)`,
			`CREATE TABLE vault.send_command_history_v6 (
				command_id TEXT NOT NULL,
				transition_index INTEGER NOT NULL CHECK(transition_index >= 0),
				state TEXT NOT NULL CHECK(state IN
					('queued', 'dispatched', 'submitted', 'delivered', 'failed', 'outcome-unknown', 'cancelled', 'expired')),
				at TEXT NOT NULL,
				reason TEXT,
				PRIMARY KEY(command_id, transition_index),
				FOREIGN KEY(command_id) REFERENCES send_commands_v6(command_id) ON DELETE CASCADE
			)`,
			`INSERT INTO vault.send_commands_v6 (command_id, user_id, client_id, device_id, sim_id,
				recipient, message_text, intent_hash, idempotency_key, state, created_at, expires_at,
				allow_queue, reason, cancellation_requested) SELECT command_id, user_id, client_id,
				device_id, sim_id, recipient, message_text, intent_hash, idempotency_key, state,
				created_at, expires_at, allow_queue, reason, cancellation_requested FROM vault.send_commands`,
			`INSERT INTO vault.send_command_history_v6 SELECT * FROM vault.send_command_history`,
			`DROP TABLE vault.send_command_history`,
			`DROP TABLE vault.send_commands`,
			`ALTER TABLE vault.send_commands_v6 RENAME TO send_commands`,
			`ALTER TABLE vault.send_command_history_v6 RENAME TO send_command_history`,
			`CREATE INDEX vault.send_commands_client_created
				ON send_commands(user_id, client_id, created_at, command_id)`,
			`CREATE INDEX vault.send_commands_expiry ON send_commands(state, expires_at)`,
			`CREATE TABLE vault.command_reports (
				command_id TEXT NOT NULL,
				event_id TEXT NOT NULL,
				digest BLOB NOT NULL CHECK(length(digest) = 32),
				PRIMARY KEY(command_id, event_id),
				FOREIGN KEY(command_id) REFERENCES send_commands(command_id) ON DELETE CASCADE
			)`,
		}
		if err := applyMigration(ctx, conn, statements, 6); err != nil {
			return err
		}
		version = 6
	}
	if version == 6 && version < target {
		if err := applyMigration(ctx, conn, schemaV7Statements(), 7); err != nil {
			return err
		}
		version = 7
	}
	if version == 7 && version < target {
		if err := applyMigration(ctx, conn, schemaV8Statements(), 8); err != nil {
			return err
		}
		version = 8
	}
	if version == 8 && version < target {
		if err := applyMigration(ctx, conn, schemaV9Statements(), 9); err != nil {
			return err
		}
		version = 9
	}
	if version == 9 && version < target {
		if err := applyMigration(ctx, conn, schemaV10Statements(), 10); err != nil {
			return err
		}
		version = 10
	}
	if version == 10 && version < target {
		if err := applyMigration(ctx, conn, schemaV11Statements(), 11); err != nil {
			return err
		}
		version = 11
	}
	if version == 11 && version < target {
		if err := applyMigration(ctx, conn, schemaV12Statements(), 12); err != nil {
			return err
		}
		version = 12
	}
	if version == 12 && version < target {
		if err := applyMigration(ctx, conn, schemaV13Statements(), 13); err != nil {
			return err
		}
		version = 13
	}
	if version != target {
		return fmt.Errorf("unsupported database schema version %d", version)
	}
	return nil
}

func normalizeMessageTimestamps(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT user_id, device_id, message_id, occurred_at
		FROM vault.messages`)
	if err != nil {
		_ = tx.Rollback()
		return err
	}
	type storedTime struct {
		userID, deviceID, messageID string
		occurredAt                  time.Time
	}
	var messages []storedTime
	for rows.Next() {
		var userID, deviceID, messageID, rawTime string
		if err := rows.Scan(&userID, &deviceID, &messageID, &rawTime); err != nil {
			rows.Close()
			_ = tx.Rollback()
			return err
		}
		occurredAt, err := time.Parse(time.RFC3339Nano, rawTime)
		if err != nil {
			rows.Close()
			_ = tx.Rollback()
			return errors.New("stored message timestamp is invalid")
		}
		messages = append(messages, storedTime{userID, deviceID, messageID, occurredAt})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		_ = tx.Rollback()
		return err
	}
	if err := rows.Close(); err != nil {
		_ = tx.Rollback()
		return err
	}
	for _, message := range messages {
		if _, err := tx.ExecContext(ctx, `UPDATE vault.messages SET occurred_at=?
			WHERE user_id=? AND device_id=? AND message_id=?`,
			formatStoredTime(message.occurredAt), message.userID, message.deviceID, message.messageID); err != nil {
			_ = tx.Rollback()
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, "PRAGMA vault.user_version=3"); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

func applyMigration(ctx context.Context, conn *sql.Conn, statements []string, version int) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	for _, statement := range statements {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			_ = tx.Rollback()
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA vault.user_version=%d", version)); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

func (v *Vault) Close() error {
	v.mu.Lock()
	defer v.mu.Unlock()
	connErr := v.conn.Close()
	dbErr := v.db.Close()
	return errors.Join(connErr, dbErr)
}

func (v *Vault) CreateUser(ctx context.Context, userID string) error {
	if userID == "" {
		return errors.New("user ID is required")
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	_, err := v.conn.ExecContext(ctx,
		"INSERT INTO vault.users(user_id, created_at) VALUES(?, ?)",
		userID, time.Now().UTC().Format(time.RFC3339Nano))
	return err
}

func (v *Vault) StoreAPIKey(ctx context.Context, record APIKeyRecord) error {
	if record.KeyID == "" || record.UserID == "" || record.ClientID == "" {
		return errors.New("API key, user and client IDs are required")
	}
	if !validAPIKeyID(record.KeyID) {
		return errors.New("invalid API key ID")
	}
	for _, grant := range record.Grants {
		if !slices.Contains(apiKeyGrants, grant) {
			return fmt.Errorf("unknown API key grant %q", grant)
		}
	}
	if slices.Contains(record.Grants, "contacts_write") && !slices.Contains(record.Grants, "contacts") {
		return errors.New("the contacts_write grant requires the contacts grant")
	}
	grants, err := json.Marshal(record.Grants)
	if err != nil {
		return err
	}
	if !record.validPolicy() {
		return errors.New("invalid API key policy")
	}
	var scope any
	if record.Scope != nil {
		raw, err := json.Marshal(record.Scope)
		if err != nil {
			return err
		}
		scope = string(raw)
	}
	var expires any
	if record.ExpiresAt != nil {
		expires = record.ExpiresAt.UTC().Format(time.RFC3339Nano)
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	_, err = v.conn.ExecContext(ctx, `INSERT INTO vault.api_keys
		(key_id, user_id, client_id, secret_hash, grants_json, expires_at, revoked, scope_json, max_per_hour)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		record.KeyID, record.UserID, record.ClientID, record.SecretHash[:], string(grants), expires,
		record.Revoked, scope, record.MaxPerHour)
	return err
}

func validAPIKeyID(keyID string) bool {
	if len(keyID) != 16 {
		return false
	}
	for _, char := range keyID {
		if !(char >= '0' && char <= '9') && !(char >= 'a' && char <= 'f') {
			return false
		}
	}
	return true
}

var errInvalidPairingCode = errors.New("invalid or expired pairing code")
var uuidPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func (v *Vault) CreatePairingCode(ctx context.Context, userID string, expiresAt time.Time) (string, error) {
	now := time.Now().UTC()
	expiresAt = expiresAt.UTC()
	if userID == "" || !expiresAt.After(now) || expiresAt.After(now.Add(time.Hour)) {
		return "", errors.New("pairing code requires a user and expiry within one hour")
	}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return "", err
	}
	code := "handsetbridge_pair_v1." + base64.RawURLEncoding.EncodeToString(secret)
	hash := sha256.Sum256(secret)
	v.mu.Lock()
	defer v.mu.Unlock()
	_, err := v.conn.ExecContext(ctx, `INSERT INTO vault.pairing_codes
		(code_hash, user_id, expires_at) VALUES(?, ?, ?)`,
		hash[:], userID, expiresAt.Format(time.RFC3339Nano))
	if err != nil {
		return "", err
	}
	return code, nil
}

var errInvalidPairingRequest = errors.New("invalid pairing request")

const pairingRetryWindow = 15 * time.Minute

func (v *Vault) PairDevice(ctx context.Context, code, name string, historyDays int) (PairingResult, error) {
	return v.PairDeviceRequest(ctx, code, name, historyDays, "")
}

// PairDeviceRequest consumes a pairing code. A repeat of the same code and
// request ID shortly after consumption, before the device has ever connected,
// rotates that device's secret and returns it again so a lost response does
// not strand the code; it never creates a second device.
func (v *Vault) PairDeviceRequest(ctx context.Context, code, name string, historyDays int, requestID string) (PairingResult, error) {
	secret, ok := parsePairingCode(code)
	if !ok {
		return PairingResult{}, errInvalidPairingCode
	}
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 128 || !utf8.ValidString(name) || historyDays < 1 || historyDays > 36500 {
		return PairingResult{}, errInvalidPairingRequest
	}
	for _, char := range name {
		if char < 0x20 || char == 0x7f {
			return PairingResult{}, errInvalidPairingRequest
		}
	}
	if requestID != "" && !uuidPattern.MatchString(requestID) {
		return PairingResult{}, errInvalidPairingRequest
	}
	codeHash := sha256.Sum256(secret)
	deviceID, err := randomHexID(16)
	if err != nil {
		return PairingResult{}, err
	}
	deviceSecret := make([]byte, 32)
	if _, err := rand.Read(deviceSecret); err != nil {
		return PairingResult{}, err
	}
	deviceToken := "handsetbridge_d1." + deviceID + "." + base64.RawURLEncoding.EncodeToString(deviceSecret)
	credentialHash := sha256.Sum256(deviceSecret)
	streamID, err := randomUUID()
	if err != nil {
		return PairingResult{}, err
	}
	now := time.Now().UTC()
	windowStart := now.Add(-time.Duration(historyDays) * 24 * time.Hour)

	v.mu.Lock()
	defer v.mu.Unlock()
	tx, err := v.conn.BeginTx(ctx, nil)
	if err != nil {
		return PairingResult{}, err
	}
	defer tx.Rollback()
	var userID string
	var expiry string
	var consumed, storedRequest, storedDevice sql.NullString
	var storedDays sql.NullInt64
	err = tx.QueryRowContext(ctx, `SELECT user_id, expires_at, consumed_at, request_id, device_id, history_days
		FROM vault.pairing_codes WHERE code_hash=?`, codeHash[:]).
		Scan(&userID, &expiry, &consumed, &storedRequest, &storedDevice, &storedDays)
	if errors.Is(err, sql.ErrNoRows) {
		return PairingResult{}, errInvalidPairingCode
	}
	if err != nil {
		return PairingResult{}, err
	}
	expiryAt, err := time.Parse(time.RFC3339Nano, expiry)
	if err != nil {
		return PairingResult{}, errors.New("stored pairing expiry is invalid")
	}
	if consumed.Valid {
		return retryPairingTx(ctx, tx, userID, consumed.String, requestID, storedRequest, storedDevice, storedDays,
			deviceSecret, credentialHash, now)
	}
	if !now.Before(expiryAt) {
		return PairingResult{}, errInvalidPairingCode
	}
	result, err := tx.ExecContext(ctx, `UPDATE vault.pairing_codes
		SET consumed_at=?, request_id=?, device_id=?, history_days=?
		WHERE code_hash=? AND consumed_at IS NULL`,
		now.Format(time.RFC3339Nano), nullableString(requestID), deviceID, historyDays, codeHash[:])
	if err != nil {
		return PairingResult{}, err
	}
	rows, err := result.RowsAffected()
	if err != nil || rows != 1 {
		if err != nil {
			return PairingResult{}, err
		}
		return PairingResult{}, errInvalidPairingCode
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO vault.devices
		(user_id, device_id, name, sync_state, window_start)
		VALUES(?, ?, ?, 'paired', ?)`, userID, deviceID, name, windowStart.Format(time.RFC3339Nano)); err != nil {
		return PairingResult{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO vault.device_credentials
		(device_id, user_id, secret_hash) VALUES(?, ?, ?)`,
		deviceID, userID, credentialHash[:]); err != nil {
		return PairingResult{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO vault.device_streams
		(user_id, device_id, stream_id, last_seq) VALUES(?, ?, ?, 0)`,
		userID, deviceID, streamID); err != nil {
		return PairingResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return PairingResult{}, err
	}
	return PairingResult{
		DeviceID: deviceID, DeviceToken: deviceToken, StreamID: streamID,
		HistoryDays: historyDays, WindowStartAt: windowStart,
	}, nil
}

func nullableString(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func retryPairingTx(
	ctx context.Context, tx *sql.Tx, userID, consumedAt, requestID string,
	storedRequest, storedDevice sql.NullString, storedDays sql.NullInt64,
	deviceSecret []byte, credentialHash [32]byte, now time.Time,
) (PairingResult, error) {
	consumed, err := time.Parse(time.RFC3339Nano, consumedAt)
	if requestID == "" || err != nil || !storedRequest.Valid || storedRequest.String != requestID ||
		!storedDevice.Valid || !storedDays.Valid || now.Sub(consumed) > pairingRetryWindow {
		return PairingResult{}, errInvalidPairingCode
	}
	var firstConnected sql.NullString
	var revoked bool
	var streamID, windowStartText string
	err = tx.QueryRowContext(ctx, `SELECT d.first_connected_at, c.revoked, s.stream_id, d.window_start
		FROM vault.devices d
		JOIN vault.device_credentials c ON c.user_id=d.user_id AND c.device_id=d.device_id
		JOIN vault.device_streams s ON s.user_id=d.user_id AND s.device_id=d.device_id
		WHERE d.user_id=? AND d.device_id=?`, userID, storedDevice.String).
		Scan(&firstConnected, &revoked, &streamID, &windowStartText)
	if errors.Is(err, sql.ErrNoRows) {
		return PairingResult{}, errInvalidPairingCode
	}
	if err != nil {
		return PairingResult{}, err
	}
	if firstConnected.Valid || revoked {
		return PairingResult{}, errInvalidPairingCode
	}
	windowStart, err := time.Parse(time.RFC3339Nano, windowStartText)
	if err != nil {
		return PairingResult{}, errors.New("stored window start is invalid")
	}
	if _, err := tx.ExecContext(ctx, `UPDATE vault.device_credentials SET secret_hash=?
		WHERE user_id=? AND device_id=?`, credentialHash[:], userID, storedDevice.String); err != nil {
		return PairingResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return PairingResult{}, err
	}
	return PairingResult{
		DeviceID: storedDevice.String,
		DeviceToken: "handsetbridge_d1." + storedDevice.String + "." +
			base64.RawURLEncoding.EncodeToString(deviceSecret),
		StreamID: streamID, HistoryDays: int(storedDays.Int64), WindowStartAt: windowStart,
	}, nil
}

func parsePairingCode(code string) ([]byte, bool) {
	parts := strings.Split(code, ".")
	if len(parts) != 2 || parts[0] != "handsetbridge_pair_v1" {
		return nil, false
	}
	secret, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || len(secret) != 32 {
		return nil, false
	}
	return secret, true
}

func randomHexID(size int) (string, error) {
	data := make([]byte, size)
	if _, err := rand.Read(data); err != nil {
		return "", err
	}
	return hex.EncodeToString(data), nil
}

func randomUUID() (string, error) {
	data := make([]byte, 16)
	if _, err := rand.Read(data); err != nil {
		return "", err
	}
	data[6] = data[6]&0x0f | 0x40
	data[8] = data[8]&0x3f | 0x80
	encoded := hex.EncodeToString(data)
	return encoded[:8] + "-" + encoded[8:12] + "-" + encoded[12:16] + "-" +
		encoded[16:20] + "-" + encoded[20:], nil
}

func (v *Vault) LookupDeviceCredential(ctx context.Context, deviceID string) (DeviceCredential, bool, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	var record DeviceCredential
	var hash []byte
	var revoked int
	err := v.conn.QueryRowContext(ctx, `SELECT user_id, device_id, secret_hash, revoked
		FROM vault.device_credentials WHERE device_id=?`, deviceID).
		Scan(&record.UserID, &record.DeviceID, &hash, &revoked)
	if errors.Is(err, sql.ErrNoRows) {
		return DeviceCredential{}, false, nil
	}
	if err != nil {
		return DeviceCredential{}, false, err
	}
	if len(hash) != len(record.SecretHash) {
		return DeviceCredential{}, false, errors.New("stored device credential hash has invalid length")
	}
	copy(record.SecretHash[:], hash)
	record.Revoked = revoked == 1
	return record, true, nil
}

func (v *Vault) LookupAPIKey(ctx context.Context, keyID string) (APIKeyRecord, bool, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	record, err := lookupAPIKey(ctx, v.conn, keyID)
	if errors.Is(err, sql.ErrNoRows) {
		return APIKeyRecord{}, false, nil
	}
	return record, err == nil, err
}

type keyQueryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

const apiKeyColumns = `k.key_id, k.user_id, k.client_id, k.secret_hash, k.grants_json, k.expires_at,
	k.revoked, k.scope_json, k.max_per_hour, coalesce(p.mcp_apps_enabled, 0)`

func lookupAPIKey(ctx context.Context, q keyQueryer, keyID string) (APIKeyRecord, error) {
	return scanAPIKey(q.QueryRowContext(ctx, `SELECT `+apiKeyColumns+` FROM vault.api_keys k
		LEFT JOIN vault.client_policies p ON p.user_id=k.user_id AND p.client_id=k.client_id
		WHERE k.key_id=?`, keyID))
}

func scanAPIKey(row interface{ Scan(...any) error }) (APIKeyRecord, error) {
	var record APIKeyRecord
	var hash []byte
	var grantsJSON string
	var expires, scope sql.NullString
	var mcpAppsEnabled bool
	if err := row.Scan(&record.KeyID, &record.UserID, &record.ClientID, &hash, &grantsJSON, &expires,
		&record.Revoked, &scope, &record.MaxPerHour, &mcpAppsEnabled); err != nil {
		return APIKeyRecord{}, err
	}
	record.MCPAppsEnabled = mcpAppsEnabled
	if len(hash) != len(record.SecretHash) {
		return APIKeyRecord{}, errors.New("stored API key hash has invalid length")
	}
	copy(record.SecretHash[:], hash)
	if err := json.Unmarshal([]byte(grantsJSON), &record.Grants); err != nil {
		return APIKeyRecord{}, errors.New("stored API key grants are invalid")
	}
	if scope.Valid {
		if err := json.Unmarshal([]byte(scope.String), &record.Scope); err != nil || record.Scope == nil {
			return APIKeyRecord{}, errors.New("stored API key scope is invalid")
		}
	}
	if !record.validPolicy() {
		return APIKeyRecord{}, errors.New("stored API key policy is invalid")
	}
	if expires.Valid {
		at, err := time.Parse(time.RFC3339Nano, expires.String)
		if err != nil {
			return APIKeyRecord{}, errors.New("stored API key expiry is invalid")
		}
		record.ExpiresAt = &at
	}
	return record, nil
}

func (v *Vault) RevokeAPIKey(ctx context.Context, userID, keyID string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	result, err := v.conn.ExecContext(ctx,
		"UPDATE vault.api_keys SET revoked=1 WHERE user_id=? AND key_id=?", userID, keyID)
	if err != nil {
		return err
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if rows == 0 {
		return errors.New("API key not found")
	}
	return nil
}

func (v *Vault) UpsertDevice(ctx context.Context, userID string, device Device) error {
	if userID == "" || device.DeviceID == "" {
		return errors.New("user and device IDs are required")
	}
	syncState := device.SyncState
	if syncState == "" {
		syncState = "never-synced"
	}
	var lastSync, windowStart any
	if device.LastSyncAt != nil {
		lastSync = device.LastSyncAt.UTC().Format(time.RFC3339Nano)
	}
	if device.WindowStartAt != nil {
		windowStart = device.WindowStartAt.UTC().Format(time.RFC3339Nano)
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	_, err := v.conn.ExecContext(ctx, `INSERT INTO vault.devices
		(user_id, device_id, name, last_sync_at, sync_state, window_start)
		VALUES(?, ?, ?, ?, ?, ?)
		ON CONFLICT(user_id, device_id) DO UPDATE SET
		name=excluded.name, last_sync_at=excluded.last_sync_at,
		sync_state=excluded.sync_state, window_start=excluded.window_start`,
		userID, device.DeviceID, device.Name, lastSync, syncState, windowStart)
	return err
}

// deviceNotRevoked filters vault.devices rows aliased as d to the devices MCP
// clients may use: a device whose credential the operator revoked is
// indistinguishable from an unknown one. Restore also revokes every credential
// but deliberately keeps its devices listed as restore-required.
const deviceNotRevoked = `(d.sync_state='restore-required' OR NOT EXISTS (SELECT 1 FROM vault.device_credentials rc
	WHERE rc.user_id=d.user_id AND rc.device_id=d.device_id AND rc.revoked=1))`

// ListDevices returns the devices MCP clients may see and use.
func (v *Vault) ListDevices(ctx context.Context, userID string) ([]Device, error) {
	return v.listDevices(ctx, userID, deviceNotRevoked)
}

// ListAllDevices is the operator view: revoked devices stay listed, marked
// revoked.
func (v *Vault) ListAllDevices(ctx context.Context, userID string) ([]Device, error) {
	return v.listDevices(ctx, userID, "1")
}

func (v *Vault) listDevices(ctx context.Context, userID, filter string) ([]Device, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	key, err := currentKey(ctx, v.conn, userID, "", "metadata")
	if err != nil {
		return nil, err
	}
	rows, err := v.conn.QueryContext(ctx, `SELECT d.device_id, d.name, d.last_sync_at, d.sync_state, d.window_start,
		d.app_version, d.sending_enabled FROM vault.devices d
		WHERE d.user_id=? AND `+filter+` ORDER BY d.device_id`, userID)
	if err != nil {
		return nil, err
	}
	return accessScope(key.Scope).scanDevicesWithSIMs(ctx, v.conn, userID, rows)
}

func (v *Vault) UpsertMessages(ctx context.Context, userID, deviceID string, messages []Message) error {
	if userID == "" || deviceID == "" {
		return errors.New("user and device IDs are required")
	}
	for _, message := range messages {
		if message.MessageID == "" || message.DeviceID != deviceID || message.ConversationID == "" ||
			message.Direction != "incoming" && message.Direction != "outgoing" ||
			message.OccurredAt.IsZero() ||
			message.Source != "provider" && message.Source != "broadcast-provisional" ||
			len(message.Body) > 1<<20 || isReservedLine(message.SIMID) {
			return errors.New("invalid synced message")
		}
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	tx, err := v.conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	for _, message := range messages {
		if err := upsertMessageTx(ctx, tx, userID, deviceID, message); err != nil {
			_ = tx.Rollback()
			return err
		}
	}
	return tx.Commit()
}

func upsertMessageTx(ctx context.Context, tx *sql.Tx, userID, deviceID string, message Message) error {
	var simID any
	if message.SIMID != "" {
		simID = message.SIMID
	}
	// An unchanged message (a rewound or repeated upload) touches nothing, so it
	// neither rewrites the full-text row nor bumps the device's messages revision.
	result, err := tx.ExecContext(ctx, `INSERT INTO vault.messages
		(user_id, device_id, message_id, sim_id, conversation_id, address_original,
		direction, occurred_at, read, body, source, channel, chat_title, sender_name)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'sms', NULL, NULL)
		ON CONFLICT(user_id, device_id, message_id) DO UPDATE SET
		sim_id=excluded.sim_id, conversation_id=excluded.conversation_id,
		address_original=excluded.address_original, direction=excluded.direction,
		occurred_at=excluded.occurred_at, read=excluded.read, body=excluded.body,
		source=excluded.source, channel=excluded.channel, chat_title=excluded.chat_title,
		sender_name=excluded.sender_name
		WHERE sim_id IS NOT excluded.sim_id OR conversation_id IS NOT excluded.conversation_id
		OR address_original IS NOT excluded.address_original OR direction IS NOT excluded.direction
		OR occurred_at IS NOT excluded.occurred_at OR read IS NOT excluded.read
		OR body IS NOT excluded.body OR source IS NOT excluded.source
		OR channel IS NOT excluded.channel OR chat_title IS NOT excluded.chat_title
		OR sender_name IS NOT excluded.sender_name`,
		userID, deviceID, message.MessageID, simID, message.ConversationID,
		message.AddressOriginal, message.Direction, formatStoredTime(message.OccurredAt),
		message.Read, message.Body, message.Source)
	if err != nil {
		return err
	}
	if changed, err := result.RowsAffected(); err != nil || changed == 0 {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM vault.message_fts
		WHERE user_id=? AND device_id=? AND message_id=?`,
		userID, deviceID, message.MessageID); err != nil {
		return err
	}

	_, err = tx.ExecContext(ctx, `INSERT INTO vault.message_fts
		(user_id, device_id, message_id, body) VALUES(?, ?, ?, ?)`,
		userID, deviceID, message.MessageID, message.Body)
	return err
}

func formatStoredTime(value time.Time) string {
	return value.UTC().Format("2006-01-02T15:04:05.000000000Z")
}
