package gateway

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"
)

// A phone reports its WhatsApp account as one more line next to its SIMs: a
// device_sims row with this fixed key. Its sim_id has its own prefix so access
// checks can recognise it without a lookup.
const (
	whatsAppLineKey    = "whatsapp"
	whatsAppLinePrefix = "wa_"
	channelSMS         = "sms"
	channelWhatsApp    = "whatsapp"
	maxWhatsAppName    = 128
)

var (
	whatsAppChatPattern  = regexp.MustCompile(`^[0-9]{1,24}(-[0-9]{1,24})?@(s\.whatsapp\.net|lid|g\.us)$`)
	whatsAppPhonePattern = regexp.MustCompile(`^\+[1-9][0-9]{5,14}$`)
)

// helloWhatsApp is present when WhatsApp is enabled on the phone.
type helloWhatsApp struct {
	Key            string `json:"key"`
	SendingEnabled bool   `json:"sending_enabled"`
}

// DeviceWhatsApp is a device's WhatsApp line as exposed to authorized clients.
type DeviceWhatsApp struct {
	SIMID          string `json:"sim_id"`
	Epoch          int    `json:"epoch"`
	Active         bool   `json:"active"`
	SendingEnabled bool   `json:"sending_enabled"`
}

// wireChannel omits the default so SMS command frames stay as they were.
func wireChannel(channel string) string {
	if channel == channelWhatsApp {
		return channelWhatsApp
	}
	return ""
}

func isWhatsAppLine(simID string) bool {
	return strings.HasPrefix(simID, whatsAppLinePrefix)
}

func deriveWhatsAppLineID(userID, deviceID string) string {
	digest := sha256.Sum256([]byte(userID + "\x00" + deviceID + "\x00" + whatsAppLineKey))
	return whatsAppLinePrefix + hex.EncodeToString(digest[:8])
}

// validWhatsAppRecipient accepts a chat JID (as found in a WhatsApp message's
// address_original) or an international number to start a chat with.
func validWhatsAppRecipient(recipient string) bool {
	return whatsAppChatPattern.MatchString(recipient) || whatsAppPhonePattern.MatchString(recipient)
}

// validateMessageChannel ties a synced message to the right line of the
// sending device: WhatsApp messages must carry the device's own WhatsApp line
// and SMS must not claim it.
func validateMessageChannel(phone DevicePrincipal, message PhoneMessage) error {
	switch message.Channel {
	case "", channelSMS:
		if isWhatsAppLine(message.SIMID) || message.ChatTitle != "" || message.SenderName != "" {
			return errInvalidFrame
		}
	case channelWhatsApp:
		if !experimentalWhatsApp || message.SIMID != deriveWhatsAppLineID(phone.UserID, phone.DeviceID) ||
			!cleanText(message.ChatTitle, maxWhatsAppName) || !cleanText(message.SenderName, maxWhatsAppName) {
			return errInvalidFrame
		}
	default:
		return errInvalidFrame
	}
	return nil
}

// syncWhatsAppLineTx records whether the phone currently offers WhatsApp. Like
// a SIM, a line that comes back after being absent gets a new epoch, so a
// command bound to the old one is refused by the phone.
func syncWhatsAppLineTx(ctx context.Context, tx *sql.Tx, phone DevicePrincipal, hello *helloWhatsApp, now string) (*helloAckSIM, error) {
	var epoch int
	var active bool
	err := tx.QueryRowContext(ctx, `SELECT epoch, active FROM vault.device_sims
		WHERE user_id=? AND device_id=? AND sim_key=?`, phone.UserID, phone.DeviceID, whatsAppLineKey).
		Scan(&epoch, &active)
	found := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	err = nil
	if hello == nil {
		if found && active {
			_, err = tx.ExecContext(ctx, `UPDATE vault.device_sims SET active=0, updated_at=?
				WHERE user_id=? AND device_id=? AND sim_key=?`, now, phone.UserID, phone.DeviceID, whatsAppLineKey)
		}
		return nil, err
	}
	simID := deriveWhatsAppLineID(phone.UserID, phone.DeviceID)
	if found {
		if !active {
			epoch++
		}
		_, err = tx.ExecContext(ctx, `UPDATE vault.device_sims SET epoch=?, active=1, updated_at=?
			WHERE user_id=? AND device_id=? AND sim_key=?`, epoch, now, phone.UserID, phone.DeviceID, whatsAppLineKey)
	} else {
		epoch = 1
		_, err = tx.ExecContext(ctx, `INSERT INTO vault.device_sims
			(user_id, device_id, sim_id, sim_key, slot, subscription_id, carrier, display_name,
			epoch, active, updated_at) VALUES(?, ?, ?, ?, -1, -1, 'WhatsApp', 'WhatsApp', 1, 1, ?)`,
			phone.UserID, phone.DeviceID, simID, whatsAppLineKey, now)
	}
	if err != nil {
		return nil, err
	}
	return &helloAckSIM{Key: whatsAppLineKey, SIMID: simID, Epoch: epoch, Slot: -1}, nil
}
