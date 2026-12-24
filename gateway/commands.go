package gateway

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	maxQueuedSendLifetime  = 7 * 24 * time.Hour
	defaultDispatchWindow  = 2 * time.Minute
	defaultMaxSendsPerHour = 60
)

var (
	errDeviceOffline       = errors.New("DEVICE_OFFLINE")
	errIdempotencyConflict = errors.New("IDEMPOTENCY_CONFLICT")
	errCommandNotFound     = errors.New("NOT_FOUND")
	errTooLate             = errors.New("TOO_LATE")
	errSendingPaused       = errors.New("SENDING_PAUSED")
	errSIMUnavailable      = errors.New("SIM_UNAVAILABLE")
	errRateLimited         = errors.New("RATE_LIMITED")
	errInvalidArgument     = errors.New("INVALID_ARGUMENT")
)

// codedError keeps the stable code as the message prefix: "CODE: detail".
func codedError(code error, detail string) error {
	return fmt.Errorf("%w: %s", code, detail)
}

type SendCommandTransition struct {
	State  string    `json:"state"`
	At     time.Time `json:"at"`
	Reason string    `json:"reason,omitempty"`
}

type SendCommand struct {
	CommandID             string                  `json:"command_id"`
	DeviceID              string                  `json:"device_id"`
	SIMID                 string                  `json:"sim_id"`
	Channel               string                  `json:"channel"`
	State                 string                  `json:"state"`
	CreatedAt             time.Time               `json:"created_at"`
	ExpiresAt             time.Time               `json:"expires_at"`
	AllowQueue            bool                    `json:"allow_queue"`
	Reason                string                  `json:"reason,omitempty"`
	CancellationRequested bool                    `json:"cancellation_requested"`
	Parts                 []CommandPart           `json:"parts"`
	SubmittedAt           *time.Time              `json:"submitted_at,omitempty"`
	DeliveredAt           *time.Time              `json:"delivered_at,omitempty"`
	History               []SendCommandTransition `json:"history"`
}

// SendRequest is a validated-on-entry request to create a send command.
// DeviceOnline is supplied by the live hub; the ledger cannot know it.
type SendRequest struct {
	UserID, ClientID, DeviceID, SIMID string
	// Channel is "sms" (the default when empty) or "whatsapp", whose SIMID is
	// the device's WhatsApp line.
	Channel                         string
	Recipient, Text, IdempotencyKey string
	AllowQueue                      bool
	ExpiresAt                       *time.Time
	DeviceOnline                    bool
	MaxPerHour                      int
}

type SendCommandRepository interface {
	CreateSend(context.Context, SendRequest) (SendCommand, error)
	GetSendStatus(context.Context, string, string, string) (SendCommand, error)
	CancelSend(context.Context, string, string, string) (SendCommand, error)
}

type commandIntent struct {
	DeviceID   string `json:"device_id"`
	SIMID      string `json:"sim_id"`
	Recipient  string `json:"recipient"`
	Text       string `json:"text"`
	AllowQueue bool   `json:"allow_queue"`
	ExpiresAt  string `json:"expires_at"`
	Channel    string `json:"channel,omitempty"`
}

// CreateSendCommand creates a command for a device the caller treats as
// offline, so only allow_queue=true can succeed.
func (v *Vault) CreateSendCommand(
	ctx context.Context,
	userID, clientID, deviceID, simID, recipient, text, idempotencyKey string,
	allowQueue bool,
	expiresAt *time.Time,
) (SendCommand, error) {
	return v.CreateSend(ctx, SendRequest{
		UserID: userID, ClientID: clientID, DeviceID: deviceID, SIMID: simID,
		Recipient: recipient, Text: text, IdempotencyKey: idempotencyKey,
		AllowQueue: allowQueue, ExpiresAt: expiresAt,
	})
}

func (req SendRequest) channel() string {
	if req.Channel == "" {
		return channelSMS
	}
	return req.Channel
}

func (req SendRequest) validate() error {
	whatsApp := req.channel() == channelWhatsApp
	switch {
	case req.channel() != channelSMS && !(experimentalWhatsApp && whatsApp):
		return codedError(errInvalidArgument, "channel is invalid")
	case req.UserID == "" || req.ClientID == "":
		return codedError(errInvalidArgument, "missing principal")
	case req.DeviceID == "" || len(req.DeviceID) > 128:
		return codedError(errInvalidArgument, "device_id is required")
	case req.SIMID == "" || len(req.SIMID) > 128:
		return codedError(errInvalidArgument, "sim_id is required")
	case strings.TrimSpace(req.Recipient) == "" || len(req.Recipient) > 256 || !utf8.ValidString(req.Recipient):
		return codedError(errInvalidArgument, "recipient is invalid")
	case whatsApp && (!isWhatsAppLine(req.SIMID) || !validWhatsAppRecipient(req.Recipient)):
		return codedError(errInvalidArgument,
			"recipient must be a WhatsApp chat ID from a message's address_original or an international number such as +15551234567")
	case strings.TrimSpace(req.Text) == "" || !utf8.ValidString(req.Text) ||
		utf8.RuneCountInString(req.Text) > 4096 || len(req.Text) > 16<<10:
		return codedError(errInvalidArgument, "text must be 1 to 4096 characters")
	case !validIdempotencyKey(req.IdempotencyKey):
		return codedError(errInvalidArgument, "idempotency_key is invalid")
	case req.ExpiresAt == nil && req.AllowQueue:
		return codedError(errInvalidArgument, "queued sends require expires_at")
	}
	return nil
}

func (v *Vault) CreateSend(ctx context.Context, req SendRequest) (SendCommand, error) {
	if err := req.validate(); err != nil {
		return SendCommand{}, err
	}
	// An omitted expiry hashes as "" so an idempotent retry does not see a new deadline.
	var expiry time.Time
	expiryText := ""
	if req.ExpiresAt != nil {
		expiry = req.ExpiresAt.UTC()
		expiryText = expiry.Format(time.RFC3339Nano)
	}
	intent := commandIntent{
		DeviceID: req.DeviceID, SIMID: req.SIMID, Recipient: req.Recipient, Text: req.Text,
		AllowQueue: req.AllowQueue, ExpiresAt: expiryText,
	}
	if req.channel() == channelWhatsApp {
		intent.Channel = channelWhatsApp
	}
	intentJSON, err := json.Marshal(intent)
	if err != nil {
		return SendCommand{}, err
	}
	intentHash := sha256.Sum256(intentJSON)
	commandID, err := randomUUID()
	if err != nil {
		return SendCommand{}, err
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	tx, err := v.conn.BeginTx(ctx, nil)
	if err != nil {
		return SendCommand{}, err
	}
	defer tx.Rollback()
	key, err := currentKey(ctx, tx, req.UserID, req.ClientID, "send")
	if err != nil {
		return SendCommand{}, err
	}
	if !accessScope(key.Scope).allows(req.DeviceID, req.SIMID) {
		return SendCommand{}, errCommandNotFound
	}
	if req.channel() == channelSMS && isWhatsAppLine(req.SIMID) {
		return SendCommand{}, codedError(errInvalidArgument, "sim_id is a WhatsApp line; use handsetbridge_send_whatsapp")
	}
	now := time.Now().UTC()
	if req.IdempotencyKey != "" {
		var existingID string
		var existingHash []byte
		var existingKey sql.NullString
		err := tx.QueryRowContext(ctx, `SELECT command_id, intent_hash, key_id FROM vault.send_commands
			WHERE user_id=? AND client_id=? AND idempotency_key=?`,
			req.UserID, req.ClientID, req.IdempotencyKey).Scan(&existingID, &existingHash, &existingKey)
		if err == nil {
			if key.KeyID != "" && existingKey.Valid && existingKey.String != key.KeyID {
				return SendCommand{}, errCommandNotFound
			}
			if !equalHash(existingHash, intentHash[:]) {
				return SendCommand{}, codedError(errIdempotencyConflict, "the key was used with a different request")
			}
			if err := expireCommandIfDue(ctx, tx, req.UserID, req.ClientID, existingID, now); err != nil {
				return SendCommand{}, err
			}
			command, err := readSendCommandTx(ctx, tx, req.UserID, req.ClientID, existingID)
			if err != nil {
				return SendCommand{}, err
			}
			return command, tx.Commit()
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return SendCommand{}, err
		}
	}
	if req.ExpiresAt == nil {
		expiry = now.Add(defaultDispatchWindow)
	}
	if !expiry.After(now) || expiry.After(now.Add(maxQueuedSendLifetime)) {
		return SendCommand{}, codedError(errInvalidArgument, "expires_at must be in the future and within seven days")
	}
	var sendingEnabled, whatsAppSendingEnabled bool
	err = tx.QueryRowContext(ctx, `SELECT d.sending_enabled, d.whatsapp_sending_enabled FROM vault.devices d
		WHERE d.user_id=? AND d.device_id=? AND `+deviceNotRevoked, req.UserID, req.DeviceID).
		Scan(&sendingEnabled, &whatsAppSendingEnabled)
	if errors.Is(err, sql.ErrNoRows) {
		return SendCommand{}, codedError(errCommandNotFound, "device not found")
	}
	if err != nil {
		return SendCommand{}, err
	}
	whatsApp := req.channel() == channelWhatsApp
	if !req.AllowQueue {
		if !req.DeviceOnline {
			return SendCommand{}, codedError(errDeviceOffline, "the phone is not connected and allow_queue is false")
		}
		if whatsApp && !whatsAppSendingEnabled {
			return SendCommand{}, codedError(errSendingPaused, "WhatsApp sending is switched off on the phone")
		}
		if !whatsApp && !sendingEnabled {
			return SendCommand{}, codedError(errSendingPaused, "remote sending is switched off on the phone")
		}
	}
	var simActive bool
	err = tx.QueryRowContext(ctx, `SELECT active FROM vault.device_sims
		WHERE user_id=? AND device_id=? AND sim_id=?`, req.UserID, req.DeviceID, req.SIMID).Scan(&simActive)
	if errors.Is(err, sql.ErrNoRows) && whatsApp {
		return SendCommand{}, codedError(errSIMUnavailable, "WhatsApp is not enabled in the phone app")
	}
	if errors.Is(err, sql.ErrNoRows) {
		return SendCommand{}, codedError(errCommandNotFound, "sim_id is not a SIM of this device")
	}
	if err != nil {
		return SendCommand{}, err
	}
	if !simActive && whatsApp {
		return SendCommand{}, codedError(errSIMUnavailable, "WhatsApp is not enabled in the phone's latest report")
	}
	if !simActive {
		return SendCommand{}, codedError(errSIMUnavailable, "the SIM is not present in the phone's latest report")
	}
	budget := req.MaxPerHour
	if budget < 1 {
		budget = defaultMaxSendsPerHour
	}
	var recent, keyRecent int
	// created_at is not lexicographically ordered (variable fractional digits), so compare epoch seconds.
	if err := tx.QueryRowContext(ctx, `SELECT count(*), count(*) FILTER (WHERE key_id=?) FROM vault.send_commands
		WHERE user_id=? AND CAST(strftime('%s', created_at) AS INTEGER) >= ?`,
		key.KeyID, req.UserID, now.Add(-time.Hour).Unix()).Scan(&recent, &keyRecent); err != nil {
		return SendCommand{}, err
	}
	if recent >= budget {
		return SendCommand{}, codedError(errRateLimited, fmt.Sprintf("hourly send budget of %d reached", budget))
	}
	if key.MaxPerHour > 0 && keyRecent >= key.MaxPerHour {
		return SendCommand{}, codedError(errRateLimited, fmt.Sprintf("hourly key send budget of %d reached", key.MaxPerHour))
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO vault.send_commands
		(command_id, user_id, client_id, key_id, device_id, sim_id, recipient, message_text,
		intent_hash, idempotency_key, state, created_at, expires_at, allow_queue, reason, channel)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'queued', ?, ?, ?, NULL, ?)`,
		commandID, req.UserID, req.ClientID, nullIfEmpty(key.KeyID), req.DeviceID, req.SIMID, req.Recipient, req.Text,
		intentHash[:], nullIfEmpty(req.IdempotencyKey), now.Format(time.RFC3339Nano),
		expiry.Format(time.RFC3339Nano), req.AllowQueue, req.channel()); err != nil {
		return SendCommand{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO vault.send_command_history
		(command_id, transition_index, state, at) VALUES(?, 0, 'queued', ?)`,
		commandID, now.Format(time.RFC3339Nano)); err != nil {
		return SendCommand{}, err
	}
	command := SendCommand{
		CommandID: commandID, DeviceID: req.DeviceID, SIMID: req.SIMID, Channel: req.channel(), State: "queued",
		CreatedAt: now, ExpiresAt: expiry, AllowQueue: req.AllowQueue, Parts: []CommandPart{},
		History: []SendCommandTransition{{State: "queued", At: now}},
	}
	return command, tx.Commit()
}

func validIdempotencyKey(key string) bool {
	if key == "" {
		return true
	}
	if len(key) > 128 {
		return false
	}
	for _, char := range key {
		if char < 0x21 || char > 0x7e {
			return false
		}
	}
	return true
}

func equalHash(stored, expected []byte) bool {
	if len(stored) != sha256.Size {
		return false
	}
	var actual [sha256.Size]byte
	copy(actual[:], stored)
	var want [sha256.Size]byte
	copy(want[:], expected)
	return actual == want
}

func nullIfEmpty(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func checkCommandAccess(ctx context.Context, tx *sql.Tx, userID, clientID, commandID string) error {
	key, err := currentKey(ctx, tx, userID, clientID, "send")
	if err != nil || key.KeyID == "" {
		return err
	}
	var deviceID, simID string
	err = tx.QueryRowContext(ctx, `SELECT device_id, sim_id FROM vault.send_commands
		WHERE command_id=? AND user_id=? AND client_id=? AND (key_id IS NULL OR key_id=?)`,
		commandID, userID, clientID, key.KeyID).Scan(&deviceID, &simID)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !accessScope(key.Scope).allows(deviceID, simID) {
		return errCommandNotFound
	}
	return err
}

func (v *Vault) GetSendStatus(ctx context.Context, userID, clientID, commandID string) (SendCommand, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	tx, err := v.conn.BeginTx(ctx, nil)
	if err != nil {
		return SendCommand{}, err
	}
	if err := checkCommandAccess(ctx, tx, userID, clientID, commandID); err != nil {
		_ = tx.Rollback()
		return SendCommand{}, err
	}
	if err := expireCommandIfDue(ctx, tx, userID, clientID, commandID, time.Now().UTC()); err != nil {
		_ = tx.Rollback()
		return SendCommand{}, err
	}
	command, err := readSendCommandTx(ctx, tx, userID, clientID, commandID)
	if err != nil {
		_ = tx.Rollback()
		return SendCommand{}, err
	}
	if err := tx.Commit(); err != nil {
		return SendCommand{}, err
	}
	return command, nil
}

func (v *Vault) CancelSend(ctx context.Context, userID, clientID, commandID string) (SendCommand, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	tx, err := v.conn.BeginTx(ctx, nil)
	if err != nil {
		return SendCommand{}, err
	}
	if err := checkCommandAccess(ctx, tx, userID, clientID, commandID); err != nil {
		_ = tx.Rollback()
		return SendCommand{}, err
	}
	command, err := readSendCommandTx(ctx, tx, userID, clientID, commandID)
	if err != nil {
		_ = tx.Rollback()
		return SendCommand{}, err
	}
	now := time.Now().UTC()
	if command.State == "queued" {
		nextState := "cancelled"
		reason := "cancelled before dispatch"
		if !now.Before(command.ExpiresAt) {
			nextState = "expired"
			reason = "expired before dispatch"
		}
		if err := transitionCommand(ctx, tx, commandID, "queued", nextState, reason, now); err != nil {
			_ = tx.Rollback()
			return SendCommand{}, err
		}
	} else if command.State == "dispatched" || command.State == "outcome-unknown" {
		for _, transition := range command.History {
			if transition.State == "submitted" {
				_ = tx.Rollback()
				return SendCommand{}, errTooLate
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE vault.send_commands SET cancellation_requested=1
			WHERE command_id=? AND user_id=? AND client_id=?`, commandID, userID, clientID); err != nil {
			_ = tx.Rollback()
			return SendCommand{}, err
		}
	} else if command.State == "submitted" || command.State == "delivered" || command.State == "failed" {
		_ = tx.Rollback()
		return SendCommand{}, errTooLate
	}
	command, err = readSendCommandTx(ctx, tx, userID, clientID, commandID)
	if err != nil {
		_ = tx.Rollback()
		return SendCommand{}, err
	}
	if err := tx.Commit(); err != nil {
		return SendCommand{}, err
	}
	return command, nil
}

func expireCommandIfDue(
	ctx context.Context,
	tx *sql.Tx,
	userID, clientID, commandID string,
	now time.Time,
) error {
	var state, expiry string
	err := tx.QueryRowContext(ctx, `SELECT state, expires_at FROM vault.send_commands
		WHERE user_id=? AND client_id=? AND command_id=?`,
		userID, clientID, commandID).Scan(&state, &expiry)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if state != "queued" {
		return nil
	}
	expiresAt, err := time.Parse(time.RFC3339Nano, expiry)
	if err != nil {
		return errors.New("stored command expiry is invalid")
	}
	if now.Before(expiresAt) {
		return nil
	}
	return transitionCommand(ctx, tx, commandID, "queued", "expired", "expired before dispatch", now)
}

func transitionCommand(
	ctx context.Context,
	tx *sql.Tx,
	commandID, previousState, state, reason string,
	at time.Time,
) error {
	result, err := tx.ExecContext(ctx, `UPDATE vault.send_commands SET state=?, reason=?
		WHERE command_id=? AND state=?`, state, reason, commandID, previousState)
	if err != nil {
		return err
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if rows == 0 {
		return errCommandNotDispatchable
	}
	var nextIndex int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(max(transition_index), -1)+1
		FROM vault.send_command_history WHERE command_id=?`, commandID).Scan(&nextIndex); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO vault.send_command_history
		(command_id, transition_index, state, at, reason) VALUES(?, ?, ?, ?, ?)`,
		commandID, nextIndex, state, at.UTC().Format(time.RFC3339Nano), reason)
	return err
}

func readSendCommandTx(
	ctx context.Context,
	tx *sql.Tx,
	userID, clientID, commandID string,
) (SendCommand, error) {
	var command SendCommand
	var createdAt, expiresAt string
	var reason, partsJSON sql.NullString
	var allowQueue, cancellationRequested int
	err := tx.QueryRowContext(ctx, `SELECT command_id, device_id, sim_id, channel, state, created_at,
		expires_at, allow_queue, reason, cancellation_requested, parts_json
		FROM vault.send_commands WHERE user_id=? AND client_id=? AND command_id=?`,
		userID, clientID, commandID).Scan(&command.CommandID, &command.DeviceID, &command.SIMID, &command.Channel,
		&command.State, &createdAt, &expiresAt, &allowQueue, &reason, &cancellationRequested, &partsJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return SendCommand{}, errCommandNotFound
	}
	if err != nil {
		return SendCommand{}, err
	}
	command.CreatedAt, err = time.Parse(time.RFC3339Nano, createdAt)
	if err != nil {
		return SendCommand{}, errors.New("stored command creation time is invalid")
	}
	command.ExpiresAt, err = time.Parse(time.RFC3339Nano, expiresAt)
	if err != nil {
		return SendCommand{}, errors.New("stored command expiry is invalid")
	}
	command.AllowQueue = allowQueue == 1
	command.CancellationRequested = cancellationRequested == 1
	command.Reason = reason.String
	command.Parts = make([]CommandPart, 0)
	if partsJSON.Valid {
		if err := json.Unmarshal([]byte(partsJSON.String), &command.Parts); err != nil {
			return SendCommand{}, errors.New("stored command parts are invalid")
		}
	}
	command.History = make([]SendCommandTransition, 0)
	rows, err := tx.QueryContext(ctx, `SELECT state, at, reason FROM vault.send_command_history
		WHERE command_id=? ORDER BY transition_index`, commandID)
	if err != nil {
		return SendCommand{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var transition SendCommandTransition
		var at string
		var reason sql.NullString
		if err := rows.Scan(&transition.State, &at, &reason); err != nil {
			return SendCommand{}, err
		}
		transition.At, err = time.Parse(time.RFC3339Nano, at)
		if err != nil {
			return SendCommand{}, errors.New("stored command history time is invalid")
		}
		transition.Reason = reason.String
		command.History = append(command.History, transition)
		stamp := transition.At
		if transition.State == "submitted" && command.SubmittedAt == nil {
			command.SubmittedAt = &stamp
		}
		if transition.State == "delivered" && command.DeliveredAt == nil {
			command.DeliveredAt = &stamp
		}
	}
	if err := rows.Err(); err != nil {
		return SendCommand{}, err
	}
	return command, nil
}
