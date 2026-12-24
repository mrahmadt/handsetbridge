package gateway

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"time"
	"unicode/utf8"
)

var (
	errStreamMismatch = errors.New("STREAM_MISMATCH")
	errSequenceGap    = errors.New("SEQUENCE_GAP")
	errInvalidFrame   = errors.New("INVALID_FRAME")
)

const (
	maxHelloSIMs          = 4
	maxHelloKnownCommands = 200
	maxSIMKeyLength       = 128
	defaultHistoryWindow  = 90 * 24 * time.Hour
)

// DeviceSIM is one entry of a device's SIM inventory as exposed to MCP clients.
type DeviceSIM struct {
	SIMID       string `json:"sim_id"`
	Slot        int    `json:"slot"`
	Carrier     string `json:"carrier"`
	DisplayName string `json:"display_name"`
	Epoch       int    `json:"epoch"`
	Active      bool   `json:"active"`
}

type simBinding struct {
	Key    string
	Epoch  int
	Active bool
}

type helloSIM struct {
	Key            string `json:"key"`
	Slot           int    `json:"slot"`
	SubscriptionID int    `json:"subscription_id"`
	Carrier        string `json:"carrier"`
	DisplayName    string `json:"display_name"`
}

type helloFrame struct {
	Version         int        `json:"v"`
	Type            string     `json:"type"`
	StreamID        string     `json:"stream_id"`
	AppVersion      string     `json:"app_version"`
	AndroidSDK      int        `json:"android_sdk"`
	Clock           time.Time  `json:"clock"`
	SendingEnabled  bool       `json:"sending_enabled"`
	BackfillPending bool       `json:"backfill_pending"`
	SIMs            []helloSIM `json:"sims"`
	KnownCommands   []string   `json:"known_commands"`
	// WhatsApp is omitted by phones that do not offer it (and by older apps).
	WhatsApp *helloWhatsApp `json:"whatsapp,omitempty"`
}

type helloAckSIM struct {
	Key   string `json:"key"`
	SIMID string `json:"sim_id"`
	Epoch int    `json:"epoch"`
	Slot  int    `json:"slot"`
}

// helloResult is the committed outcome of a hello.
type helloResult struct {
	Ack         int64
	WindowStart time.Time
	SIMs        []helloAckSIM
	WhatsApp    *helloAckSIM
	Known       map[string]bool
}

func cleanText(value string, max int) bool {
	if utf8.RuneCountInString(value) > max || !utf8.ValidString(value) {
		return false
	}
	for _, char := range value {
		if char < 0x20 || char == 0x7f {
			return false
		}
	}
	return true
}

func (hello helloFrame) validate() error {
	if hello.Version != 1 || hello.Type != "hello" || !uuidPattern.MatchString(hello.StreamID) ||
		hello.AppVersion == "" || !cleanText(hello.AppVersion, 64) ||
		hello.AndroidSDK < 1 || hello.AndroidSDK > 100 || hello.Clock.IsZero() ||
		len(hello.SIMs) > maxHelloSIMs || len(hello.KnownCommands) > maxHelloKnownCommands {
		return errInvalidFrame
	}
	keys := make(map[string]bool, len(hello.SIMs))
	for _, sim := range hello.SIMs {
		if sim.Key == "" || sim.Key == whatsAppLineKey || !cleanText(sim.Key, maxSIMKeyLength) || keys[sim.Key] ||
			sim.Slot < -1 || sim.Slot > 31 || sim.SubscriptionID < -1 ||
			!cleanText(sim.Carrier, 128) || !cleanText(sim.DisplayName, 128) {
			return errInvalidFrame
		}
		keys[sim.Key] = true
	}
	if hello.WhatsApp != nil && (!experimentalWhatsApp || hello.WhatsApp.Key != whatsAppLineKey) {
		return errInvalidFrame
	}
	known := make(map[string]bool, len(hello.KnownCommands))
	for _, id := range hello.KnownCommands {
		if !uuidPattern.MatchString(id) || known[id] {
			return errInvalidFrame
		}
		known[id] = true
	}
	return nil
}

func deriveSIMID(userID, deviceID, key string) string {
	digest := sha256.Sum256([]byte(userID + "\x00" + deviceID + "\x00" + key))
	return "sim_" + hex.EncodeToString(digest[:8])
}

// processHello atomically validates the stream, refreshes the SIM inventory
// and device state, and records which commands the phone already holds.
func (v *Vault) processHello(ctx context.Context, phone DevicePrincipal, hello helloFrame) (helloResult, error) {
	if err := hello.validate(); err != nil {
		return helloResult{}, err
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	tx, err := v.conn.BeginTx(ctx, nil)
	if err != nil {
		return helloResult{}, err
	}
	defer tx.Rollback()
	if err := activeDeviceTx(ctx, tx, phone); err != nil {
		return helloResult{}, err
	}
	var result helloResult
	var streamID string
	err = tx.QueryRowContext(ctx, `SELECT stream_id, last_seq FROM vault.device_streams
		WHERE user_id=? AND device_id=?`, phone.UserID, phone.DeviceID).Scan(&streamID, &result.Ack)
	if err != nil {
		return helloResult{}, errors.New("device stream is unavailable")
	}
	if streamID != hello.StreamID {
		return helloResult{}, errStreamMismatch
	}
	var windowStart sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT window_start FROM vault.devices
		WHERE user_id=? AND device_id=?`, phone.UserID, phone.DeviceID).Scan(&windowStart); err != nil {
		return helloResult{}, err
	}
	now := time.Now().UTC()
	result.WindowStart = now.Add(-defaultHistoryWindow)
	if windowStart.Valid {
		if result.WindowStart, err = time.Parse(time.RFC3339Nano, windowStart.String); err != nil {
			return helloResult{}, errors.New("stored device window time is invalid")
		}
	}
	nowText := now.Format(time.RFC3339Nano)
	if result.SIMs, err = syncSIMsTx(ctx, tx, phone, hello.SIMs, nowText); err != nil {
		return helloResult{}, err
	}
	if result.WhatsApp, err = syncWhatsAppLineTx(ctx, tx, phone, hello.WhatsApp, nowText); err != nil {
		return helloResult{}, err
	}
	syncState, lastSync := "backfilling", any(nil)
	if !hello.BackfillPending {
		syncState, lastSync = "ready", nowText
	}
	if _, err := tx.ExecContext(ctx, `UPDATE vault.devices SET app_version=?, sending_enabled=?,
		whatsapp_sending_enabled=?, first_connected_at=COALESCE(first_connected_at, ?), sync_state=?,
		last_sync_at=COALESCE(?, last_sync_at) WHERE user_id=? AND device_id=?`,
		hello.AppVersion, hello.SendingEnabled, hello.whatsAppSendingEnabled(), nowText, syncState, lastSync,
		phone.UserID, phone.DeviceID); err != nil {
		return helloResult{}, err
	}
	result.Known = make(map[string]bool, len(hello.KnownCommands))
	for _, id := range hello.KnownCommands {
		result.Known[id] = true
		if _, err := tx.ExecContext(ctx, `UPDATE vault.send_commands
			SET received_at=COALESCE(received_at, ?)
			WHERE command_id=? AND user_id=? AND device_id=?`,
			nowText, id, phone.UserID, phone.DeviceID); err != nil {
			return helloResult{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return helloResult{}, err
	}
	return result, nil
}

func (hello helloFrame) whatsAppSendingEnabled() bool {
	return hello.WhatsApp != nil && hello.WhatsApp.SendingEnabled
}

// syncSIMsTx refreshes the SIM rows only; the WhatsApp line has its own sync.
func syncSIMsTx(ctx context.Context, tx *sql.Tx, phone DevicePrincipal, sims []helloSIM, now string) ([]helloAckSIM, error) {
	type stored struct {
		epoch  int
		active bool
	}
	existing := make(map[string]stored)
	rows, err := tx.QueryContext(ctx, `SELECT sim_key, epoch, active FROM vault.device_sims
		WHERE user_id=? AND device_id=? AND sim_key<>?`, phone.UserID, phone.DeviceID, whatsAppLineKey)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var key string
		var row stored
		if err := rows.Scan(&key, &row.epoch, &row.active); err != nil {
			rows.Close()
			return nil, err
		}
		existing[key] = row
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	present := make(map[string]bool, len(sims))
	acked := make([]helloAckSIM, 0, len(sims))
	for _, sim := range sims {
		present[sim.Key] = true
		simID := deriveSIMID(phone.UserID, phone.DeviceID, sim.Key)
		epoch := 1
		if previous, found := existing[sim.Key]; found {
			epoch = previous.epoch
			if !previous.active {
				epoch++
			}
			_, err = tx.ExecContext(ctx, `UPDATE vault.device_sims SET slot=?, subscription_id=?,
				carrier=?, display_name=?, epoch=?, active=1, updated_at=?
				WHERE user_id=? AND device_id=? AND sim_key=?`,
				sim.Slot, sim.SubscriptionID, sim.Carrier, sim.DisplayName, epoch, now,
				phone.UserID, phone.DeviceID, sim.Key)
		} else {
			_, err = tx.ExecContext(ctx, `INSERT INTO vault.device_sims
				(user_id, device_id, sim_id, sim_key, slot, subscription_id, carrier, display_name,
				epoch, active, updated_at) VALUES(?, ?, ?, ?, ?, ?, ?, ?, 1, 1, ?)`,
				phone.UserID, phone.DeviceID, simID, sim.Key, sim.Slot, sim.SubscriptionID,
				sim.Carrier, sim.DisplayName, now)
		}
		if err != nil {
			return nil, err
		}
		acked = append(acked, helloAckSIM{Key: sim.Key, SIMID: simID, Epoch: epoch, Slot: sim.Slot})
	}
	for key, row := range existing {
		if row.active && !present[key] {
			if _, err := tx.ExecContext(ctx, `UPDATE vault.device_sims SET active=0, updated_at=?
				WHERE user_id=? AND device_id=? AND sim_key=?`, now, phone.UserID, phone.DeviceID, key); err != nil {
				return nil, err
			}
		}
	}
	return acked, nil
}

func simBindingTx(ctx context.Context, tx *sql.Tx, phone DevicePrincipal, simID string) (simBinding, error) {
	var binding simBinding
	err := tx.QueryRowContext(ctx, `SELECT sim_key, epoch, active FROM vault.device_sims
		WHERE user_id=? AND device_id=? AND sim_id=?`, phone.UserID, phone.DeviceID, simID).
		Scan(&binding.Key, &binding.Epoch, &binding.Active)
	if errors.Is(err, sql.ErrNoRows) {
		return simBinding{}, errCommandNotDispatchable
	}
	return binding, err
}

type simQueryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// attachSIMs fills every device's inventory; devices without SIMs get an
// empty, non-nil list so the JSON field is always an array. The WhatsApp line
// goes into its own field, unfiltered: callers apply the access scope.
func attachSIMs(ctx context.Context, queryer simQueryer, userID string, devices []Device) error {
	byDevice := make(map[string]*Device, len(devices))
	for i := range devices {
		devices[i].SIMs = make([]DeviceSIM, 0)
		devices[i].WhatsApp = nil
		byDevice[devices[i].DeviceID] = &devices[i]
	}
	if len(devices) == 0 {
		return nil
	}
	rows, err := queryer.QueryContext(ctx, `SELECT s.device_id, s.sim_id, s.sim_key, s.slot, s.carrier,
		s.display_name, s.epoch, s.active, d.whatsapp_sending_enabled
		FROM vault.device_sims s JOIN vault.devices d ON d.user_id=s.user_id AND d.device_id=s.device_id
		WHERE s.user_id=? ORDER BY s.device_id, s.slot, s.sim_id`, userID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var deviceID, key string
		var sim DeviceSIM
		var whatsAppSending bool
		if err := rows.Scan(&deviceID, &sim.SIMID, &key, &sim.Slot, &sim.Carrier, &sim.DisplayName,
			&sim.Epoch, &sim.Active, &whatsAppSending); err != nil {
			return err
		}
		device := byDevice[deviceID]
		switch {
		case device == nil:
		case key == whatsAppLineKey:
			if experimentalWhatsApp {
				device.WhatsApp = &DeviceWhatsApp{SIMID: sim.SIMID, Epoch: sim.Epoch, Active: sim.Active,
					SendingEnabled: sim.Active && whatsAppSending}
			}
		default:
			device.SIMs = append(device.SIMs, sim)
		}
	}
	return rows.Err()
}
