package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// deviceBacklog lists the commands a freshly connected phone may need to hear
// about, oldest first.
type deviceBacklog struct {
	// Queued commands have never been dispatched.
	Queued []string
	// Unconfirmed commands were dispatched but the phone never confirmed holding them.
	Unconfirmed []string
	// CancelPending commands are held by the phone and have a recorded cancel request.
	CancelPending []string
	// WhatsApp marks the queued and unconfirmed commands that use the WhatsApp line.
	WhatsApp map[string]bool
}

// messageKeyPattern is the phone's stable per-message identity from protocol.md.
var messageKeyPattern = regexp.MustCompile(`^[A-Za-z0-9:._-]{1,64}$`)

// messageIDForKey derives the stored message_id. It is stable for a phone's
// message_key, unique per user and device, and opaque to clients; the event_id
// of a frame is never part of it because every upload of the same message
// carries a new one.
func messageIDForKey(userID, deviceID, messageKey string) string {
	digest := sha256.Sum256([]byte(userID + "\x00" + deviceID + "\x00" + messageKey))
	return "msg_" + hex.EncodeToString(digest[:])
}

func validatePhoneFrame(frame PhoneFrame) error {
	if frame.Version != 1 || frame.Type != "message.upsert" || !uuidPattern.MatchString(frame.StreamID) ||
		!uuidPattern.MatchString(frame.EventID) || frame.Sequence < 1 ||
		!messageKeyPattern.MatchString(frame.Message.MessageKey) ||
		frame.Message.Direction != "incoming" && frame.Message.Direction != "outgoing" ||
		frame.Message.OccurredAt.IsZero() || strings.TrimSpace(frame.Message.AddressOriginal) == "" ||
		len(frame.Message.AddressOriginal) > 256 || !utf8.ValidString(frame.Message.AddressOriginal) ||
		len(frame.Message.SIMID) > 128 ||
		!utf8.ValidString(frame.Message.Body) || utf8.RuneCountInString(frame.Message.Body) > 4096 {
		return errInvalidFrame
	}
	return nil
}

func (v *Vault) IngestPhoneFrame(ctx context.Context, principal DevicePrincipal, frame PhoneFrame) (int64, error) {
	ack, err := v.ingestFrames(ctx, principal, []PhoneFrame{frame})
	if err != nil {
		return 0, err
	}
	return ack, nil
}

// ingestFrames commits a pipelined batch in order. The prefix of valid frames
// before the first semantic problem is committed and its ack returned together
// with the typed error; storage failures roll everything back.
func (v *Vault) ingestFrames(ctx context.Context, principal DevicePrincipal, frames []PhoneFrame) (int64, error) {
	if principal.UserID == "" || principal.DeviceID == "" {
		return 0, errInvalidFrame
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	tx, err := v.conn.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if err := activeDeviceTx(ctx, tx, principal); err != nil {
		return 0, err
	}
	var streamID string
	var lastSeq int64
	err = tx.QueryRowContext(ctx, `SELECT stream_id, last_seq FROM vault.device_streams
		WHERE user_id=? AND device_id=?`, principal.UserID, principal.DeviceID).Scan(&streamID, &lastSeq)
	if err != nil {
		return 0, errors.New("device stream is unavailable")
	}
	startSeq := lastSeq
	var stop error
	for _, frame := range frames {
		if stop = validatePhoneFrame(frame); stop != nil {
			break
		}
		if stop = validateMessageChannel(principal, frame.Message); stop != nil {
			break
		}
		if frame.StreamID != streamID {
			stop = errStreamMismatch
			break
		}
		canonical, err := json.Marshal(frame)
		if err != nil {
			return 0, err
		}
		digest := sha256.Sum256(canonical)
		if frame.Sequence <= lastSeq {
			var eventID string
			var oldDigest []byte
			err := tx.QueryRowContext(ctx, `SELECT event_id, digest FROM vault.sync_events
				WHERE user_id=? AND device_id=? AND stream_id=? AND seq=?`,
				principal.UserID, principal.DeviceID, streamID, frame.Sequence).Scan(&eventID, &oldDigest)
			if errors.Is(err, sql.ErrNoRows) || err == nil && (eventID != frame.EventID || !bytes.Equal(oldDigest, digest[:])) {
				stop = errInvalidFrame
				break
			}
			if err != nil {
				return 0, err
			}
			continue
		}
		if frame.Sequence != lastSeq+1 {
			stop = errSequenceGap
			break
		}
		conversationDigest := sha256.Sum256([]byte(principal.UserID + "\x00" + principal.DeviceID + "\x00" +
			frame.Message.SIMID + "\x00" + frame.Message.AddressOriginal))
		message := Message{
			MessageID: messageIDForKey(principal.UserID, principal.DeviceID, frame.Message.MessageKey),
			DeviceID:  principal.DeviceID, SIMID: frame.Message.SIMID,
			ConversationID:  "conv_" + hex.EncodeToString(conversationDigest[:]),
			AddressOriginal: frame.Message.AddressOriginal, Direction: frame.Message.Direction,
			OccurredAt: frame.Message.OccurredAt, Read: frame.Message.Read,
			Body: frame.Message.Body, Source: "provider", Channel: frame.Message.Channel,
			ChatTitle: frame.Message.ChatTitle, SenderName: frame.Message.SenderName,
		}
		if err := upsertMessageTx(ctx, tx, principal.UserID, principal.DeviceID, message); err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO vault.sync_events
			(user_id, device_id, stream_id, seq, event_id, digest) VALUES(?, ?, ?, ?, ?, ?)`,
			principal.UserID, principal.DeviceID, streamID, frame.Sequence, frame.EventID, digest[:]); err != nil {
			return 0, err
		}
		lastSeq = frame.Sequence
	}
	if lastSeq > startSeq {
		result, err := tx.ExecContext(ctx, `UPDATE vault.device_streams SET last_seq=?
			WHERE user_id=? AND device_id=? AND stream_id=? AND last_seq=?`,
			lastSeq, principal.UserID, principal.DeviceID, streamID, startSeq)
		if err != nil {
			return 0, err
		}
		if rows, err := result.RowsAffected(); err != nil || rows != 1 {
			return 0, errors.Join(err, errors.New("device stream advanced concurrently"))
		}
		if _, err := tx.ExecContext(ctx, `UPDATE vault.devices SET last_sync_at=?
			WHERE user_id=? AND device_id=?`, time.Now().UTC().Format(time.RFC3339Nano),
			principal.UserID, principal.DeviceID); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return lastSeq, stop
}

func (v *Vault) completeSync(ctx context.Context, phone DevicePrincipal, scannedThrough time.Time) error {
	if scannedThrough.IsZero() {
		return errInvalidFrame
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	tx, err := v.conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := activeDeviceTx(ctx, tx, phone); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE vault.devices SET sync_state='ready', last_sync_at=?
		WHERE user_id=? AND device_id=?`, time.Now().UTC().Format(time.RFC3339Nano),
		phone.UserID, phone.DeviceID); err != nil {
		return err
	}
	return tx.Commit()
}

// recordReceived marks a command as durably held by the phone so it is never
// redelivered. Unknown or foreign command IDs are ignored.
func (v *Vault) recordReceived(ctx context.Context, phone DevicePrincipal, commandID string) error {
	if !uuidPattern.MatchString(commandID) {
		return errInvalidFrame
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	_, err := v.conn.ExecContext(ctx, `UPDATE vault.send_commands
		SET received_at=COALESCE(received_at, ?)
		WHERE command_id=? AND user_id=? AND device_id=?`,
		time.Now().UTC().Format(time.RFC3339Nano), commandID, phone.UserID, phone.DeviceID)
	return err
}

func (v *Vault) backlog(ctx context.Context, phone DevicePrincipal) (deviceBacklog, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	rows, err := v.conn.QueryContext(ctx, `SELECT command_id, state, cancellation_requested,
		received_at IS NOT NULL, channel FROM vault.send_commands
		WHERE user_id=? AND device_id=? AND state IN ('queued', 'dispatched')
		ORDER BY rowid`, phone.UserID, phone.DeviceID)
	if err != nil {
		return deviceBacklog{}, err
	}
	defer rows.Close()
	backlog := deviceBacklog{WhatsApp: make(map[string]bool)}
	for rows.Next() {
		var id, state, channel string
		var cancelRequested, received bool
		if err := rows.Scan(&id, &state, &cancelRequested, &received, &channel); err != nil {
			return deviceBacklog{}, err
		}
		if channel == channelWhatsApp {
			backlog.WhatsApp[id] = true
		}
		switch {
		case state == "queued":
			backlog.Queued = append(backlog.Queued, id)
		case state == "dispatched" && !received:
			backlog.Unconfirmed = append(backlog.Unconfirmed, id)
		case received && cancelRequested:
			backlog.CancelPending = append(backlog.CancelPending, id)
		}
	}
	return backlog, rows.Err()
}

// RevokeDevice permanently disables a device credential. Commands the phone
// can no longer confirm are settled honestly: undispatched ones are cancelled
// and dispatched ones become outcome-unknown.
func (v *Vault) RevokeDevice(ctx context.Context, userID, deviceID string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	tx, err := v.conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `UPDATE vault.device_credentials SET revoked=1
		WHERE user_id=? AND device_id=?`, userID, deviceID)
	if err != nil {
		return err
	}
	if rows, err := result.RowsAffected(); err != nil || rows == 0 {
		return errors.Join(err, errors.New("device not found"))
	}
	if _, err := tx.ExecContext(ctx, `UPDATE vault.devices SET sync_state='revoked', sending_enabled=0
		WHERE user_id=? AND device_id=?`, userID, deviceID); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT command_id, state FROM vault.send_commands
		WHERE user_id=? AND device_id=? AND state IN ('queued', 'dispatched')`, userID, deviceID)
	if err != nil {
		return err
	}
	type pending struct{ id, state string }
	var settle []pending
	for rows.Next() {
		var item pending
		if err := rows.Scan(&item.id, &item.state); err != nil {
			rows.Close()
			return err
		}
		settle = append(settle, item)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	now := time.Now().UTC()
	for _, item := range settle {
		next, reason := "outcome-unknown", "device revoked; outcome not confirmed"
		if item.state == "queued" {
			next, reason = "cancelled", "device revoked before dispatch"
		}
		if err := transitionCommand(ctx, tx, item.id, item.state, next, reason, now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE vault.send_commands SET dispatch_token_hash=NULL
			WHERE command_id=?`, item.id); err != nil {
			return err
		}
	}
	return tx.Commit()
}
