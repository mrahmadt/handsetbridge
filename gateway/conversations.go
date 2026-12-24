package gateway

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"time"
	"unicode/utf8"
)

type ConversationFilter struct {
	DeviceID string
	SIMID    *string
}

type ConversationView struct {
	ConversationID string      `json:"conversation_id"`
	MessageCount   int64       `json:"message_count"`
	UnreadCount    int64       `json:"unread_count"`
	LatestMessage  MessageView `json:"latest_message"`
}

type ConversationPage = resultPage[ConversationView]

var errConversationChanged = errors.New("conversation data changed; restart listing without a cursor")

func (v *Vault) ListConversations(
	ctx context.Context,
	userID, clientID string,
	filter ConversationFilter,
	includeBody bool,
	cursor string,
	limit int,
) (ConversationPage, error) {
	if userID == "" || clientID == "" || filter.DeviceID == "" || len(filter.DeviceID) > 128 ||
		!utf8.ValidString(filter.DeviceID) ||
		filter.SIMID != nil && (*filter.SIMID == "" || len(*filter.SIMID) > 128 || !utf8.ValidString(*filter.SIMID)) {
		return ConversationPage{}, codedError(errInvalidArgument, "invalid conversation scope")
	}
	limit, err := normalizePageSize(limit)
	if err != nil {
		return ConversationPage{}, err
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	tx, err := v.conn.BeginTx(ctx, nil)
	if err != nil {
		return ConversationPage{}, err
	}
	defer tx.Rollback()
	scope, filterHash, err := messageAccess(ctx, tx, userID, clientID, filter, includeBody)
	if err != nil {
		return ConversationPage{}, err
	}
	state, err := v.decodeMessageCursor(cursor, "conversations", userID, clientID, filterHash)
	if err != nil {
		return ConversationPage{}, err
	}
	var simID string
	if filter.SIMID != nil {
		simID = *filter.SIMID
	}
	// The ranked query is already restricted to this exact device/SIM pair.
	if !scope.allows(filter.DeviceID, simID) {
		return ConversationPage{Items: []ConversationView{}, Freshness: []Device{}}, nil
	}
	var revision int64
	err = tx.QueryRowContext(ctx, `SELECT messages_revision FROM vault.devices
		WHERE user_id=? AND device_id=?`, userID, filter.DeviceID).Scan(&revision)
	if errors.Is(err, sql.ErrNoRows) {
		return ConversationPage{Items: []ConversationView{}, Freshness: []Device{}}, nil
	}
	if err != nil {
		return ConversationPage{}, err
	}
	watermark := strconv.FormatInt(revision, 10)
	if state != nil && state.HighWater != watermark {
		return ConversationPage{}, errConversationChanged
	}
	if state == nil {
		state = &messageCursor{HighWater: watermark}
	}
	items, err := queryConversations(ctx, tx, userID, filter, includeBody, state, limit+1)
	if err != nil {
		return ConversationPage{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT device_id, name, last_sync_at, sync_state, window_start,
		app_version, sending_enabled FROM vault.devices WHERE user_id=? AND device_id=?`, userID, filter.DeviceID)
	if err != nil {
		return ConversationPage{}, err
	}
	freshness, err := scope.scanDevicesWithSIMs(ctx, tx, userID, rows)
	if err != nil {
		return ConversationPage{}, err
	}
	page, err := buildResultPage(items, limit, freshness, func(last ConversationView) (string, error) {
		return v.encodeMessageCursor(messageCursor{
			Kind: "conversations", UserID: userID, ClientID: clientID, FilterHash: filterHash,
			LastTime: formatStoredTime(last.LatestMessage.OccurredAt),
			LastID:   last.ConversationID, HighWater: watermark,
		})
	})
	if err != nil {
		return ConversationPage{}, err
	}
	if err := tx.Commit(); err != nil {
		return ConversationPage{}, err
	}
	return page, nil
}

func queryConversations(
	ctx context.Context,
	tx *sql.Tx,
	userID string,
	filter ConversationFilter,
	includeBody bool,
	state *messageCursor,
	limit int,
) ([]ConversationView, error) {
	bodyColumn := "NULL"
	if includeBody {
		bodyColumn = "body"
	}
	query := `WITH ranked AS (
		SELECT message_id, device_id, sim_id, conversation_id, address_original,
			direction, occurred_at, read, source, channel, chat_title, sender_name, ` + bodyColumn + ` AS body,
			count(*) OVER (PARTITION BY conversation_id) AS message_count,
			sum(CASE WHEN direction='incoming' AND read=0 THEN 1 ELSE 0 END)
				OVER (PARTITION BY conversation_id) AS unread_count,
			row_number() OVER (PARTITION BY conversation_id
				ORDER BY occurred_at DESC, message_id DESC) AS position
		FROM vault.messages WHERE user_id=? AND device_id=? AND sim_id IS ?
	)
	SELECT message_id, device_id, sim_id, conversation_id, address_original,
		direction, occurred_at, read, source, channel, chat_title, sender_name, body, message_count, unread_count
	FROM ranked WHERE position=1`
	var simID any
	if filter.SIMID != nil {
		simID = *filter.SIMID
	}
	args := []any{userID, filter.DeviceID, simID}
	if state.LastTime != "" {
		query += ` AND (occurred_at<? OR (occurred_at=? AND conversation_id<?))`
		args = append(args, state.LastTime, state.LastTime, state.LastID)
	}
	query += ` ORDER BY occurred_at DESC, conversation_id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]ConversationView, 0)
	for rows.Next() {
		var item ConversationView
		latest := &item.LatestMessage
		var sim, chatTitle, senderName, body sql.NullString
		var at string
		if err := rows.Scan(&latest.MessageID, &latest.DeviceID, &sim, &item.ConversationID,
			&latest.AddressOriginal, &latest.Direction, &at, &latest.Read, &latest.Source,
			&latest.Channel, &chatTitle, &senderName, &body, &item.MessageCount, &item.UnreadCount); err != nil {
			return nil, err
		}
		latest.ChatTitle, latest.SenderName = optionalText(chatTitle), optionalText(senderName)
		latest.ConversationID = item.ConversationID
		latest.OccurredAt, err = time.Parse(time.RFC3339Nano, at)
		if err != nil {
			return nil, errors.New("stored message timestamp is invalid")
		}
		if sim.Valid {
			latest.SIMID = &sim.String
		}
		latest.BodyAccess = "not_granted"
		if includeBody {
			latest.BodyAccess = "granted"
			latest.Body = &body.String
		}
		items = append(items, item)
	}
	return items, rows.Err()
}
