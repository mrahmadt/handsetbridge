package gateway

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"
	"unicode/utf8"
)

var (
	errCommandNotDispatchable = errors.New("COMMAND_NOT_DISPATCHABLE")
	errDispatchNotAuthorized  = errors.New("DISPATCH_NOT_AUTHORIZED")
	errInvalidDeliveryReport  = errors.New("INVALID_DELIVERY_REPORT")
	// errDeviceRevoked is a kind of errDispatchNotAuthorized so callers can tell
	// a revoked phone (fatal for its socket) from a revoked client grant.
	errDeviceRevoked = fmt.Errorf("%w: device credential revoked", errDispatchNotAuthorized)
)

// commandDelivery is the result of claiming a command for one phone. The
// production wire form is commandFrame; this type keeps device_id for
// in-process callers and tests.
type commandDelivery struct {
	CommandID string    `json:"command_id"`
	DeviceID  string    `json:"device_id"`
	SIMID     string    `json:"sim_id"`
	SIMKey    string    `json:"sim_key"`
	SIMEpoch  int       `json:"sim_epoch"`
	Recipient string    `json:"recipient"`
	Text      string    `json:"text"`
	ExpiresAt time.Time `json:"expires_at"`
	Token     string    `json:"delivery_token"`

	CancelRequested bool `json:"-"`
}

type deliveryReport struct {
	EventID      string `json:"event_id"`
	State        string `json:"state"`
	NotAttempted bool   `json:"not_attempted"`
}

type CommandPart struct {
	Index      int       `json:"index"`
	State      string    `json:"state"`
	ResultCode int       `json:"result_code"`
	At         time.Time `json:"at"`
}

type reportDetails struct {
	Reason string
	Parts  []CommandPart
}

const (
	maxReportReasonRunes = 200
	maxReportParts       = 20
)

func (details reportDetails) validate() error {
	if utf8.RuneCountInString(details.Reason) > maxReportReasonRunes || !utf8.ValidString(details.Reason) {
		return errInvalidDeliveryReport
	}
	for _, char := range details.Reason {
		if char < 0x20 || char == 0x7f {
			return errInvalidDeliveryReport
		}
	}
	if len(details.Parts) > maxReportParts {
		return errInvalidDeliveryReport
	}
	seen := make(map[int]bool, len(details.Parts))
	for _, part := range details.Parts {
		if part.Index < 0 || seen[part.Index] || part.At.IsZero() ||
			part.State != "sent" && part.State != "delivered" && part.State != "failed" {
			return errInvalidDeliveryReport
		}
		seen[part.Index] = true
	}
	return nil
}

func (v *Vault) claimQueuedCommand(ctx context.Context, phone DevicePrincipal, commandID, simID string) (commandDelivery, error) {
	if simID == "" {
		return commandDelivery{}, errCommandNotDispatchable
	}
	return v.claimQueued(ctx, phone, commandID, &simID)
}

// claimQueued commits queued -> dispatched together with a fresh token hash.
// The caller writes the frame only after this returns. A nil wantSIM accepts
// the command's own SIM; the SIM must still be active for this device.
func (v *Vault) claimQueued(ctx context.Context, phone DevicePrincipal, commandID string, wantSIM *string) (commandDelivery, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	tx, err := v.conn.BeginTx(ctx, nil)
	if err != nil {
		return commandDelivery{}, err
	}
	defer tx.Rollback()
	var delivery commandDelivery
	var clientID, state, expiry string
	var keyID sql.NullString
	var cancelRequested int
	err = tx.QueryRowContext(ctx, `SELECT client_id, key_id, state, expires_at, device_id, sim_id,
		recipient, message_text, cancellation_requested FROM vault.send_commands
		WHERE command_id=? AND user_id=? AND device_id=? AND channel='sms'`, commandID, phone.UserID, phone.DeviceID).
		Scan(&clientID, &keyID, &state, &expiry, &delivery.DeviceID, &delivery.SIMID, &delivery.Recipient,
			&delivery.Text, &cancelRequested)
	if errors.Is(err, sql.ErrNoRows) {
		return commandDelivery{}, errCommandNotFound
	}
	if err != nil {
		return commandDelivery{}, err
	}
	if state != "queued" || wantSIM != nil && *wantSIM != delivery.SIMID {
		return commandDelivery{}, errCommandNotDispatchable
	}
	delivery.ExpiresAt, err = time.Parse(time.RFC3339Nano, expiry)
	if err != nil {
		return commandDelivery{}, errors.New("stored command expiry is invalid")
	}
	now := time.Now().UTC()
	if !now.Before(delivery.ExpiresAt) {
		if err := expireCommandIfDue(ctx, tx, phone.UserID, clientID, commandID, now); err != nil {
			return commandDelivery{}, err
		}
		if err := tx.Commit(); err != nil {
			return commandDelivery{}, err
		}
		return commandDelivery{}, errCommandNotDispatchable
	}
	if err := activeDeviceTx(ctx, tx, phone); err != nil {
		return commandDelivery{}, err
	}
	if err := activeSendGrantTx(ctx, tx, phone, clientID, keyID, delivery.SIMID, now); err != nil {
		return commandDelivery{}, err
	}
	binding, err := simBindingTx(ctx, tx, phone, delivery.SIMID)
	if err != nil {
		return commandDelivery{}, err
	}
	if !binding.Active {
		return commandDelivery{}, errCommandNotDispatchable
	}
	delivery.SIMKey, delivery.SIMEpoch = binding.Key, binding.Epoch
	delivery.CommandID = commandID
	delivery.CancelRequested = cancelRequested == 1
	delivery.Token, err = randomHexID(32)
	if err != nil {
		return commandDelivery{}, err
	}
	tokenHash := sha256.Sum256([]byte(delivery.Token))
	if err := transitionCommand(ctx, tx, commandID, state, "dispatched", "dispatch committed", now); err != nil {
		return commandDelivery{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE vault.send_commands
		SET dispatch_token_hash=?, dispatch_count=dispatch_count+1 WHERE command_id=?`,
		tokenHash[:], commandID); err != nil {
		return commandDelivery{}, err
	}
	if err := tx.Commit(); err != nil {
		return commandDelivery{}, err
	}
	return delivery, nil
}

// redeliverUnconfirmed rotates the token of a dispatched command the phone
// never confirmed (no command.received and absent from hello.known_commands).
// The previous token stops working, so a late report for the first delivery
// cannot race the second.
func (v *Vault) redeliverUnconfirmed(ctx context.Context, phone DevicePrincipal, commandID string) (commandDelivery, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	tx, err := v.conn.BeginTx(ctx, nil)
	if err != nil {
		return commandDelivery{}, err
	}
	defer tx.Rollback()
	var delivery commandDelivery
	var clientID, state, expiry string
	var keyID, received sql.NullString
	var cancelRequested int
	err = tx.QueryRowContext(ctx, `SELECT client_id, key_id, state, expires_at, device_id, sim_id,
		recipient, message_text, received_at, cancellation_requested FROM vault.send_commands
		WHERE command_id=? AND user_id=? AND device_id=? AND channel='sms'`, commandID, phone.UserID, phone.DeviceID).
		Scan(&clientID, &keyID, &state, &expiry, &delivery.DeviceID, &delivery.SIMID, &delivery.Recipient,
			&delivery.Text, &received, &cancelRequested)
	if errors.Is(err, sql.ErrNoRows) {
		return commandDelivery{}, errCommandNotFound
	}
	if err != nil {
		return commandDelivery{}, err
	}
	if state != "dispatched" || received.Valid {
		return commandDelivery{}, errCommandNotDispatchable
	}
	delivery.ExpiresAt, err = time.Parse(time.RFC3339Nano, expiry)
	if err != nil {
		return commandDelivery{}, errors.New("stored command expiry is invalid")
	}
	if err := activeDeviceTx(ctx, tx, phone); err != nil {
		return commandDelivery{}, err
	}
	if err := activeSendGrantTx(ctx, tx, phone, clientID, keyID, delivery.SIMID, time.Now().UTC()); err != nil {
		return commandDelivery{}, err
	}
	// An inactive SIM is still delivered with its last binding: the phone's own
	// re-check rejects it and reports a definite failure instead of leaving the
	// command dispatched forever.
	binding, err := simBindingTx(ctx, tx, phone, delivery.SIMID)
	if err != nil {
		return commandDelivery{}, err
	}
	delivery.SIMKey, delivery.SIMEpoch = binding.Key, binding.Epoch
	delivery.CommandID = commandID
	delivery.CancelRequested = cancelRequested == 1
	delivery.Token, err = randomHexID(32)
	if err != nil {
		return commandDelivery{}, err
	}
	tokenHash := sha256.Sum256([]byte(delivery.Token))
	if _, err := tx.ExecContext(ctx, `UPDATE vault.send_commands
		SET dispatch_token_hash=?, dispatch_count=dispatch_count+1
		WHERE command_id=? AND state='dispatched' AND received_at IS NULL`,
		tokenHash[:], commandID); err != nil {
		return commandDelivery{}, err
	}
	if err := tx.Commit(); err != nil {
		return commandDelivery{}, err
	}
	return delivery, nil
}

func activeDeviceTx(ctx context.Context, tx *sql.Tx, phone DevicePrincipal) error {
	var revoked bool
	err := tx.QueryRowContext(ctx, `SELECT revoked FROM vault.device_credentials
		WHERE user_id=? AND device_id=?`, phone.UserID, phone.DeviceID).Scan(&revoked)
	if errors.Is(err, sql.ErrNoRows) || err == nil && revoked {
		return errDeviceRevoked
	}
	return err
}

// Only legacy commands with a NULL key_id may use another key of the client.
func activeSendGrantTx(ctx context.Context, tx *sql.Tx, phone DevicePrincipal, clientID string,
	keyID sql.NullString, simID string, now time.Time) error {
	rows, err := tx.QueryContext(ctx, `SELECT `+apiKeyColumns+` FROM vault.api_keys k
		LEFT JOIN vault.client_policies p ON p.user_id=k.user_id AND p.client_id=k.client_id
		WHERE k.user_id=? AND k.client_id=? AND k.revoked=0 AND (? IS NULL OR k.key_id=?)`,
		phone.UserID, clientID, keyID, keyID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		key, err := scanAPIKey(rows)
		if err != nil {
			return err
		}
		if key.active(now) && slices.Contains(key.Grants, "send") && accessScope(key.Scope).allows(phone.DeviceID, simID) {
			return nil
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return errDispatchNotAuthorized
}

func (v *Vault) recordDeliveryReport(ctx context.Context, phone DevicePrincipal, commandID, token string, report deliveryReport) (SendCommand, error) {
	return v.recordDeliveryReportDetailed(ctx, phone, commandID, token, report, reportDetails{})
}

func (v *Vault) recordDeliveryReportDetailed(
	ctx context.Context,
	phone DevicePrincipal,
	commandID, token string,
	report deliveryReport,
	details reportDetails,
) (SendCommand, error) {
	if !uuidPattern.MatchString(report.EventID) || len(token) != 64 || details.validate() != nil {
		return SendCommand{}, errInvalidDeliveryReport
	}
	// Reports without details keep the original digest so replays recorded
	// before details existed still match.
	var canonical []byte
	var err error
	if details.Reason == "" && len(details.Parts) == 0 {
		canonical, err = json.Marshal(report)
	} else {
		canonical, err = json.Marshal(struct {
			Report deliveryReport `json:"report"`
			Reason string         `json:"reason"`
			Parts  []CommandPart  `json:"parts"`
		}{report, details.Reason, details.Parts})
	}
	if err != nil {
		return SendCommand{}, err
	}
	digest := sha256.Sum256(canonical)
	tokenHash := sha256.Sum256([]byte(token))
	v.mu.Lock()
	defer v.mu.Unlock()
	tx, err := v.conn.BeginTx(ctx, nil)
	if err != nil {
		return SendCommand{}, err
	}
	defer tx.Rollback()
	var clientID string
	var storedToken []byte
	err = tx.QueryRowContext(ctx, `SELECT client_id, dispatch_token_hash FROM vault.send_commands
		WHERE command_id=? AND user_id=? AND device_id=?`, commandID, phone.UserID, phone.DeviceID).
		Scan(&clientID, &storedToken)
	if errors.Is(err, sql.ErrNoRows) {
		return SendCommand{}, errCommandNotFound
	}
	if err != nil {
		return SendCommand{}, err
	}
	if !equalHash(storedToken, tokenHash[:]) {
		return SendCommand{}, errInvalidDeliveryReport
	}
	if err := activeDeviceTx(ctx, tx, phone); err != nil {
		return SendCommand{}, err
	}
	command, err := readSendCommandTx(ctx, tx, phone.UserID, clientID, commandID)
	if err != nil {
		return SendCommand{}, err
	}
	var previousDigest []byte
	err = tx.QueryRowContext(ctx, `SELECT digest FROM vault.command_reports
		WHERE command_id=? AND event_id=?`, commandID, report.EventID).Scan(&previousDigest)
	if err == nil {
		if !equalHash(previousDigest, digest[:]) {
			return SendCommand{}, errIdempotencyConflict
		}
		return command, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return SendCommand{}, err
	}
	now := time.Now().UTC()
	reason, err := validateDeliveryTransition(command, report, now)
	if err != nil {
		return SendCommand{}, err
	}
	if details.Reason != "" {
		reason = details.Reason
	}
	if report.State != command.State {
		if err := transitionCommand(ctx, tx, commandID, command.State, report.State, reason, now); err != nil {
			return SendCommand{}, err
		}
	} else if details.Reason != "" {
		if _, err := tx.ExecContext(ctx, `UPDATE vault.send_commands SET reason=? WHERE command_id=?`,
			details.Reason, commandID); err != nil {
			return SendCommand{}, err
		}
	}
	if len(details.Parts) > 0 {
		partsJSON, err := json.Marshal(details.Parts)
		if err != nil {
			return SendCommand{}, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE vault.send_commands SET parts_json=? WHERE command_id=?`,
			string(partsJSON), commandID); err != nil {
			return SendCommand{}, err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE vault.send_commands SET received_at=COALESCE(received_at, ?)
		WHERE command_id=?`, now.Format(time.RFC3339Nano), commandID); err != nil {
		return SendCommand{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO vault.command_reports(command_id, event_id, digest)
		VALUES(?, ?, ?)`, commandID, report.EventID, digest[:]); err != nil {
		return SendCommand{}, err
	}
	command, err = readSendCommandTx(ctx, tx, phone.UserID, clientID, commandID)
	if err != nil {
		return SendCommand{}, err
	}
	return command, tx.Commit()
}

func validateDeliveryTransition(command SendCommand, report deliveryReport, now time.Time) (string, error) {
	wasSubmitted := command.State == "submitted" || command.State == "delivered"
	for _, transition := range command.History {
		wasSubmitted = wasSubmitted || transition.State == "submitted" || transition.State == "delivered"
	}
	if report.NotAttempted && (wasSubmitted || report.State != "cancelled" && report.State != "expired") {
		return "", errInvalidDeliveryReport
	}
	switch report.State {
	case "cancelled":
		if !report.NotAttempted || !command.CancellationRequested {
			return "", errInvalidDeliveryReport
		}
	case "expired":
		if !report.NotAttempted || now.Before(command.ExpiresAt) {
			return "", errInvalidDeliveryReport
		}
	case "submitted", "delivered", "failed", "outcome-unknown":
	default:
		return "", errInvalidDeliveryReport
	}
	if report.State == command.State {
		return command.Reason, nil
	}
	switch command.State {
	case "dispatched":
		if report.State == "delivered" {
			return "", errInvalidDeliveryReport
		}
	case "submitted":
		if report.State != "delivered" && report.State != "failed" && report.State != "outcome-unknown" {
			return "", errInvalidDeliveryReport
		}
	case "outcome-unknown":
		// Late authenticated knowledge refines uncertainty, never authorizes a resend.
	default:
		return "", errInvalidDeliveryReport
	}
	if report.State == "outcome-unknown" {
		return "outcome not confirmed; no automatic retry", nil
	}
	return "device confirmed " + report.State, nil
}
