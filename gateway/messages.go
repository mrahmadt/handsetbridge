package gateway

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	defaultMessagePageSize = 50
	maxMessagePageSize     = 200
	maxMessageResponseSize = 256 << 10
)

type MessageView struct {
	MessageID       string    `json:"message_id"`
	DeviceID        string    `json:"device_id"`
	SIMID           *string   `json:"sim_id"`
	ConversationID  string    `json:"conversation_id"`
	AddressOriginal string    `json:"address_original"`
	Direction       string    `json:"direction"`
	OccurredAt      time.Time `json:"occurred_at"`
	Read            bool      `json:"read"`
	Source          string    `json:"source"`
	Channel         string    `json:"channel"`
	ChatTitle       *string   `json:"chat_title,omitempty"`
	SenderName      *string   `json:"sender_name,omitempty"`
	BodyAccess      string    `json:"body_access"`
	Body            *string   `json:"body,omitempty"`
}

type resultPage[T any] struct {
	Items      []T      `json:"items"`
	NextCursor *string  `json:"next_cursor"`
	Freshness  []Device `json:"freshness"`
}

type MessagePage = resultPage[MessageView]

type MessageReadFilter struct {
	ConversationID string
	After          *time.Time
	Before         *time.Time
}

type MessageSearchFilter struct {
	Query     string
	DeviceID  string
	SIMID     *string
	Address   string
	Direction string
	// Channel narrows to "sms" or "whatsapp"; omitted from the cursor hash when empty.
	Channel string `json:",omitempty"`
	After   *time.Time
	Before  *time.Time
}

type MessageRepository interface {
	ListConversations(context.Context, string, string, ConversationFilter, bool, string, int) (ConversationPage, error)
	ReadMessages(context.Context, string, string, MessageReadFilter, bool, string, int) (MessagePage, error)
	SearchMessages(context.Context, string, string, MessageSearchFilter, bool, string, int) (MessagePage, error)
}

type messageCursor struct {
	Kind       string `json:"k"`
	UserID     string `json:"u"`
	ClientID   string `json:"c"`
	FilterHash string `json:"f"`
	LastTime   string `json:"t"`
	LastID     string `json:"i"`
	LastDevice string `json:"d,omitempty"`
	HighWater  string `json:"h"`
	ExpiresAt  int64  `json:"e"`
}

func (v *Vault) ReadMessages(
	ctx context.Context,
	userID, clientID string,
	filter MessageReadFilter,
	includeBody bool,
	cursor string,
	limit int,
) (MessagePage, error) {
	if userID == "" || clientID == "" || filter.ConversationID == "" || len(filter.ConversationID) > 128 {
		return MessagePage{}, codedError(errInvalidArgument, "invalid read scope")
	}
	if err := validateTimeBounds(filter.After, filter.Before); err != nil {
		return MessagePage{}, err
	}
	limit, err := normalizePageSize(limit)
	if err != nil {
		return MessagePage{}, err
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	scope, filterHash, err := messageAccess(ctx, v.conn, userID, clientID, filter, includeBody)
	if err != nil {
		return MessagePage{}, err
	}
	cursorState, err := v.decodeMessageCursor(cursor, "read", userID, clientID, filterHash)
	if err != nil {
		return MessagePage{}, err
	}
	if cursorState == nil {
		highWater, err := v.messageHighWater(ctx, userID, scope, filter)
		if err != nil {
			return MessagePage{}, err
		}
		if highWater == "" {
			return MessagePage{Items: []MessageView{}, Freshness: []Device{}}, nil
		}
		cursorState = &messageCursor{HighWater: highWater}
	}
	rows, err := v.queryReadMessages(ctx, userID, scope, filter, cursorState, includeBody, limit+1)
	if err != nil {
		return MessagePage{}, err
	}
	freshness, err := v.freshnessForConversation(ctx, userID, filter.ConversationID, scope)
	if err != nil {
		return MessagePage{}, err
	}
	return v.buildMessagePage(rows, limit, "read", userID, clientID, filterHash, cursorState.HighWater, freshness)
}

func (v *Vault) SearchMessages(
	ctx context.Context,
	userID, clientID string,
	filter MessageSearchFilter,
	includeBody bool,
	cursor string,
	limit int,
) (MessagePage, error) {
	if userID == "" || clientID == "" || strings.TrimSpace(filter.Query) == "" ||
		utf8.RuneCountInString(filter.Query) > 512 || len(filter.Query) > 2048 ||
		!utf8.ValidString(filter.Query) || strings.ContainsRune(filter.Query, '\x00') ||
		len(filter.DeviceID) > 128 || len(filter.Address) > 256 ||
		filter.Direction != "" && filter.Direction != "incoming" && filter.Direction != "outgoing" ||
		filter.Channel != "" && filter.Channel != channelSMS && !(experimentalWhatsApp && filter.Channel == channelWhatsApp) ||
		filter.SIMID != nil && len(*filter.SIMID) > 128 {
		return MessagePage{}, codedError(errInvalidArgument, "invalid search filter")
	}
	if err := validateTimeBounds(filter.After, filter.Before); err != nil {
		return MessagePage{}, err
	}
	limit, err := normalizePageSize(limit)
	if err != nil {
		return MessagePage{}, err
	}
	filter.Query = strings.TrimSpace(filter.Query)
	ftsQuery := `"` + strings.ReplaceAll(filter.Query, `"`, `""`) + `"`

	v.mu.Lock()
	defer v.mu.Unlock()
	// Matching on a body requires the bodies grant even for redacted results.
	scope, filterHash, err := messageAccess(ctx, v.conn, userID, clientID, filter, true)
	if err != nil {
		return MessagePage{}, err
	}
	cursorState, err := v.decodeMessageCursor(cursor, "search", userID, clientID, filterHash)
	if err != nil {
		return MessagePage{}, err
	}
	if cursorState == nil {
		highWater, err := v.searchHighWater(ctx, userID, scope, filter, ftsQuery)
		if err != nil {
			return MessagePage{}, err
		}
		if highWater == "" {
			freshness, err := v.freshnessForSearch(ctx, userID, scope, filter)
			if err != nil {
				return MessagePage{}, err
			}
			return MessagePage{Items: []MessageView{}, Freshness: freshness}, nil
		}
		cursorState = &messageCursor{HighWater: highWater}
	}
	rows, err := v.querySearchMessages(ctx, userID, scope, filter, ftsQuery, cursorState, includeBody, limit+1)
	if err != nil {
		return MessagePage{}, err
	}
	freshness, err := v.freshnessForSearch(ctx, userID, scope, filter)
	if err != nil {
		return MessagePage{}, err
	}
	return v.buildMessagePage(rows, limit, "search", userID, clientID, filterHash, cursorState.HighWater, freshness)
}

func validateTimeBounds(after, before *time.Time) error {
	if after != nil && after.IsZero() || before != nil && before.IsZero() {
		return codedError(errInvalidArgument, "invalid time bound")
	}
	if after != nil && before != nil && !after.Before(*before) {
		return codedError(errInvalidArgument, "after must be earlier than before")
	}
	return nil
}

func normalizePageSize(limit int) (int, error) {
	if limit == 0 {
		return defaultMessagePageSize, nil
	}
	if limit < 1 || limit > maxMessagePageSize {
		return 0, codedError(errInvalidArgument, "page size must be between 1 and 200")
	}
	return limit, nil
}

func messageAccess(ctx context.Context, q keyQueryer, userID, clientID string, filter any, bodies bool) (accessScope, string, error) {
	grants := []string{"metadata"}
	if bodies {
		grants = append(grants, "bodies")
	}
	key, err := currentKey(ctx, q, userID, clientID, grants...)
	if err != nil {
		return nil, "", err
	}
	data, err := json.Marshal(struct {
		KeyID  string
		Scope  []AccessTarget
		Filter any
		Bodies bool
	}{key.KeyID, key.Scope, filter, bodies})
	if err != nil {
		return nil, "", err
	}
	sum := sha256.Sum256(data)
	return key.Scope, hex.EncodeToString(sum[:]), nil
}

func (v *Vault) encodeMessageCursor(state messageCursor) (string, error) {
	state.ExpiresAt = time.Now().Add(24 * time.Hour).Unix()
	payload, err := json.Marshal(state)
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, v.cursorKey[:])
	_, _ = mac.Write(payload)
	return base64.RawURLEncoding.EncodeToString(payload) + "." +
		base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), nil
}

func (v *Vault) decodeMessageCursor(
	token, kind, userID, clientID, filterHash string,
) (*messageCursor, error) {
	if token == "" {
		return nil, nil
	}
	invalid := codedError(errInvalidArgument, "invalid or expired cursor")
	if len(token) > 2048 {
		return nil, invalid
	}
	parts := strings.Split(token, ".")
	if len(parts) != 2 {
		return nil, invalid
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, invalid
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, invalid
	}
	mac := hmac.New(sha256.New, v.cursorKey[:])
	_, _ = mac.Write(payload)
	if !hmac.Equal(signature, mac.Sum(nil)) {
		return nil, invalid
	}
	var state messageCursor
	if err := json.Unmarshal(payload, &state); err != nil ||
		state.Kind != kind || state.UserID != userID || state.ClientID != clientID ||
		state.FilterHash != filterHash || state.ExpiresAt <= time.Now().Unix() ||
		state.HighWater == "" || state.LastTime == "" || state.LastID == "" ||
		kind != "conversations" && state.LastDevice == "" {
		return nil, invalid
	}
	return &state, nil
}

func (v *Vault) messageHighWater(ctx context.Context, userID string, scope accessScope, filter MessageReadFilter) (string, error) {
	query := `SELECT max(occurred_at) FROM vault.messages m WHERE user_id=? AND conversation_id=?`
	args := []any{userID, filter.ConversationID}
	query, args = scope.constrainMessages(query, args)
	query, args = addTimeBounds(query, args, filter.After, filter.Before)
	var highWater sql.NullString
	if err := v.conn.QueryRowContext(ctx, query, args...).Scan(&highWater); err != nil {
		return "", err
	}
	return highWater.String, nil
}

func (v *Vault) searchHighWater(
	ctx context.Context,
	userID string,
	scope accessScope,
	filter MessageSearchFilter,
	ftsQuery string,
) (string, error) {
	query := `SELECT max(m.occurred_at) FROM vault.message_fts f
		JOIN vault.messages m ON m.user_id=f.user_id AND m.device_id=f.device_id AND m.message_id=f.message_id
		WHERE f.body MATCH ? AND m.user_id=?`
	args := []any{ftsQuery, userID}
	query, args = scope.addSearchFilters(query, args, filter)
	var highWater sql.NullString
	if err := v.conn.QueryRowContext(ctx, query, args...).Scan(&highWater); err != nil {
		return "", err
	}
	return highWater.String, nil
}

func (v *Vault) queryReadMessages(
	ctx context.Context,
	userID string,
	scope accessScope,
	filter MessageReadFilter,
	cursor *messageCursor,
	includeBody bool,
	limit int,
) ([]MessageView, error) {
	query := `SELECT message_id, device_id, sim_id, conversation_id, address_original,
		direction, occurred_at, read, source, channel, chat_title, sender_name, body
		FROM vault.messages m WHERE user_id=? AND conversation_id=? AND occurred_at<=?`
	args := []any{userID, filter.ConversationID, cursor.HighWater}
	query, args = scope.constrainMessages(query, args)
	query, args = addTimeBounds(query, args, filter.After, filter.Before)
	if cursor.LastTime != "" {
		query += ` AND (occurred_at, message_id, device_id) > (?, ?, ?)`
		args = append(args, cursor.LastTime, cursor.LastID, cursor.LastDevice)
	}
	query += ` ORDER BY occurred_at ASC, message_id ASC, device_id ASC LIMIT ?`
	args = append(args, limit)
	return v.scanMessageViews(ctx, query, args, includeBody)
}

func (v *Vault) querySearchMessages(
	ctx context.Context,
	userID string,
	scope accessScope,
	filter MessageSearchFilter,
	ftsQuery string,
	cursor *messageCursor,
	includeBody bool,
	limit int,
) ([]MessageView, error) {
	query := `SELECT m.message_id, m.device_id, m.sim_id, m.conversation_id, m.address_original,
		m.direction, m.occurred_at, m.read, m.source, m.channel, m.chat_title, m.sender_name, m.body
		FROM vault.message_fts f
		JOIN vault.messages m ON m.user_id=f.user_id AND m.device_id=f.device_id AND m.message_id=f.message_id
		WHERE f.body MATCH ? AND m.user_id=? AND m.occurred_at<=?`
	args := []any{ftsQuery, userID, cursor.HighWater}
	query, args = scope.addSearchFilters(query, args, filter)
	if cursor.LastTime != "" {
		query += ` AND (m.occurred_at, m.message_id, m.device_id) < (?, ?, ?)`
		args = append(args, cursor.LastTime, cursor.LastID, cursor.LastDevice)
	}
	query += ` ORDER BY m.occurred_at DESC, m.message_id DESC, m.device_id DESC LIMIT ?`
	args = append(args, limit)
	return v.scanMessageViews(ctx, query, args, includeBody)
}

func addTimeBounds(query string, args []any, after, before *time.Time) (string, []any) {
	if after != nil {
		query += ` AND occurred_at>=?`
		args = append(args, formatStoredTime(*after))
	}
	if before != nil {
		query += ` AND occurred_at<?`
		args = append(args, formatStoredTime(*before))
	}
	return query, args
}

func (scope accessScope) addSearchFilters(query string, args []any, filter MessageSearchFilter) (string, []any) {
	query, args = scope.constrainMessages(query, args)
	if filter.DeviceID != "" {
		query += ` AND m.device_id=?`
		args = append(args, filter.DeviceID)
	}
	if filter.SIMID != nil {
		query += ` AND m.sim_id IS ?`
		args = append(args, *filter.SIMID)
	}
	if filter.Address != "" {
		query += ` AND m.address_original=?`
		args = append(args, filter.Address)
	}
	if filter.Direction != "" {
		query += ` AND m.direction=?`
		args = append(args, filter.Direction)
	}
	if filter.Channel != "" {
		query += ` AND m.channel=?`
		args = append(args, filter.Channel)
	}
	return addTimeBounds(query, args, filter.After, filter.Before)
}

func (v *Vault) scanMessageViews(
	ctx context.Context,
	query string,
	args []any,
	includeBody bool,
) ([]MessageView, error) {
	rows, err := v.conn.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]MessageView, 0)
	for rows.Next() {
		var item MessageView
		var simID, chatTitle, senderName sql.NullString
		var occurredAt, body string
		if err := rows.Scan(&item.MessageID, &item.DeviceID, &simID, &item.ConversationID,
			&item.AddressOriginal, &item.Direction, &occurredAt, &item.Read, &item.Source,
			&item.Channel, &chatTitle, &senderName, &body); err != nil {
			return nil, err
		}
		if simID.Valid {
			item.SIMID = &simID.String
		}
		item.ChatTitle, item.SenderName = optionalText(chatTitle), optionalText(senderName)
		at, err := time.Parse(time.RFC3339Nano, occurredAt)
		if err != nil {
			return nil, errors.New("stored message timestamp is invalid")
		}
		item.OccurredAt = at
		item.BodyAccess = "not_granted"
		if includeBody {
			item.BodyAccess = "granted"
			item.Body = &body
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (v *Vault) freshnessForConversation(
	ctx context.Context,
	userID, conversationID string,
	scope accessScope,
) ([]Device, error) {
	query, args := scope.constrainMessages(`SELECT DISTINCT d.device_id, d.name, d.last_sync_at,
		d.sync_state, d.window_start, d.app_version, d.sending_enabled FROM vault.devices d
		JOIN vault.messages m ON m.user_id=d.user_id AND m.device_id=d.device_id
		WHERE d.user_id=? AND m.conversation_id=?`, []any{userID, conversationID})
	rows, err := v.conn.QueryContext(ctx, query+` ORDER BY d.device_id`, args...)
	if err != nil {
		return nil, err
	}
	return scope.scanDevicesWithSIMs(ctx, v.conn, userID, rows)
}

func (v *Vault) freshnessForSearch(ctx context.Context, userID string, scope accessScope, filter MessageSearchFilter) ([]Device, error) {
	query := `SELECT device_id, name, last_sync_at, sync_state, window_start, app_version, sending_enabled
		FROM vault.devices WHERE user_id=?`
	args := []any{userID}
	if filter.DeviceID != "" {
		query += ` AND device_id=?`
		args = append(args, filter.DeviceID)
	}
	query += ` ORDER BY device_id`
	rows, err := v.conn.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	devices, err := scope.scanDevicesWithSIMs(ctx, v.conn, userID, rows)
	if filter.SIMID != nil {
		devices = slices.DeleteFunc(devices, func(d Device) bool { return !scope.allows(d.DeviceID, *filter.SIMID) })
	}
	return devices, err
}

// scanDevicesWithSIMs drains rows before attaching inventories because the
// vault shares one SQLite connection.
func (scope accessScope) scanDevicesWithSIMs(ctx context.Context, queryer simQueryer, userID string, rows *sql.Rows) ([]Device, error) {
	return scope.scanDevicesWithLines(ctx, queryer, userID, rows, false)
}

// scanDevicesWithLines is scanDevicesWithSIMs for the operator, who also sees
// WhatsApp lines that no access target names.
func (scope accessScope) scanDevicesWithLines(ctx context.Context, queryer simQueryer, userID string, rows *sql.Rows, operator bool) ([]Device, error) {
	devices, err := scanDevices(rows)
	if err != nil {
		return nil, err
	}
	devices = scope.filterDevices(devices)
	if err := attachSIMs(ctx, queryer, userID, devices); err != nil {
		return nil, err
	}
	for i := range devices {
		d := &devices[i]
		d.SIMs = slices.DeleteFunc(d.SIMs, func(sim DeviceSIM) bool { return !scope.allows(d.DeviceID, sim.SIMID) })
		if d.WhatsApp != nil && !operator && !scope.allows(d.DeviceID, d.WhatsApp.SIMID) {
			d.WhatsApp = nil
		}
	}
	return devices, markRevoked(ctx, queryer, userID, devices)
}

// markRevoked keeps a revoked device's synced history readable but reports it
// as what it now is: frozen at its last sync, not sendable, with no live SIMs.
// Restored devices keep their restore-required state.
func markRevoked(ctx context.Context, queryer simQueryer, userID string, devices []Device) error {
	if len(devices) == 0 {
		return nil
	}
	rows, err := queryer.QueryContext(ctx, `SELECT device_id FROM vault.device_credentials
		WHERE user_id=? AND revoked=1`, userID)
	if err != nil {
		return err
	}
	defer rows.Close()
	revoked := make(map[string]bool)
	for rows.Next() {
		var deviceID string
		if err := rows.Scan(&deviceID); err != nil {
			return err
		}
		revoked[deviceID] = true
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for i := range devices {
		if revoked[devices[i].DeviceID] && devices[i].SyncState != "restore-required" {
			devices[i].SyncState = "revoked"
			devices[i].SendingEnabled = false
			devices[i].SIMs = make([]DeviceSIM, 0)
			devices[i].WhatsApp = nil
		}
	}
	return nil
}

func scanDevices(rows *sql.Rows) ([]Device, error) {
	defer rows.Close()
	devices := make([]Device, 0)
	for rows.Next() {
		var device Device
		var lastSync, windowStart sql.NullString
		if err := rows.Scan(&device.DeviceID, &device.Name, &lastSync, &device.SyncState, &windowStart,
			&device.AppVersion, &device.SendingEnabled); err != nil {
			return nil, err
		}
		if lastSync.Valid {
			at, err := time.Parse(time.RFC3339Nano, lastSync.String)
			if err != nil {
				return nil, errors.New("stored device sync time is invalid")
			}
			device.LastSyncAt = &at
		}
		if windowStart.Valid {
			at, err := time.Parse(time.RFC3339Nano, windowStart.String)
			if err != nil {
				return nil, errors.New("stored device window time is invalid")
			}
			device.WindowStartAt = &at
		}
		devices = append(devices, device)
	}
	return devices, rows.Err()
}

func (v *Vault) buildMessagePage(
	rows []MessageView,
	limit int,
	kind, userID, clientID, filterHash, highWater string,
	freshness []Device,
) (MessagePage, error) {
	return buildResultPage(rows, limit, freshness, func(last MessageView) (string, error) {
		return v.encodeMessageCursor(messageCursor{
			Kind: kind, UserID: userID, ClientID: clientID, FilterHash: filterHash,
			LastTime: formatStoredTime(last.OccurredAt), LastID: last.MessageID, LastDevice: last.DeviceID, HighWater: highWater,
		})
	})
}

func buildResultPage[T any](
	rows []T,
	limit int,
	freshness []Device,
	nextCursor func(T) (string, error),
) (resultPage[T], error) {
	page := resultPage[T]{Items: rows, Freshness: freshness}
	if len(page.Items) > limit {
		page.Items = page.Items[:limit]
	}
	for {
		page.NextCursor = nil
		if len(rows) > len(page.Items) && len(page.Items) > 0 {
			last := page.Items[len(page.Items)-1]
			token, err := nextCursor(last)
			if err != nil {
				return resultPage[T]{}, err
			}
			page.NextCursor = &token
		}
		data, err := json.Marshal(page)
		if err != nil {
			return resultPage[T]{}, err
		}
		if len(data) <= maxMessageResponseSize {
			break
		}
		if len(page.Items) == 0 {
			return resultPage[T]{}, errors.New("response metadata exceeds response limit")
		}
		page.Items = page.Items[:len(page.Items)-1]
	}
	if len(page.Items) == 0 && len(rows) > 0 {
		return resultPage[T]{}, errors.New("single item exceeds response limit")
	}
	return page, nil
}

func optionalText(value sql.NullString) *string {
	if !value.Valid {
		return nil
	}
	return &value.String
}
