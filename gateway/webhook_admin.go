package gateway

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"net/url"
	"slices"
	"time"
)

type webhookConfig struct {
	KeyID     string `json:"key_id"`
	URL       string `json:"url"`
	PrivateIP string `json:"private_ip"`
	Incoming  bool   `json:"incoming"`
	Statuses  bool   `json:"statuses"`
}

type webhookSummary struct {
	Host       string `json:"host"`
	PrivateIP  string `json:"private_ip"`
	Incoming   bool   `json:"incoming"`
	Statuses   bool   `json:"statuses"`
	LastResult string `json:"last_result"`
	LastAt     int64  `json:"last_at"`
	Pending    int    `json:"pending"`
	Failed     int    `json:"failed"`
}

func webhookSummaries(ctx context.Context, conn *sql.Conn, userID string) (map[string]webhookSummary, error) {
	rows, err := conn.QueryContext(ctx, `SELECT w.key_id,w.url,w.private_ip,w.incoming,w.statuses,w.last_result,
		coalesce(w.last_at,0),w.failed,(SELECT count(*) FROM vault.webhook_outbox o WHERE o.key_id=w.key_id)
		FROM vault.webhooks w JOIN vault.api_keys k USING(key_id) WHERE k.user_id=?`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]webhookSummary)
	for rows.Next() {
		var key, raw string
		var s webhookSummary
		if err := rows.Scan(&key, &raw, &s.PrivateIP, &s.Incoming, &s.Statuses, &s.LastResult, &s.LastAt, &s.Failed, &s.Pending); err != nil {
			return nil, err
		}
		u, err := url.Parse(raw)
		if err != nil {
			return nil, err
		}
		// Receiver paths and query strings can contain access tokens.
		s.Host = u.Host
		out[key] = s
	}
	return out, rows.Err()
}

func (a *Admin) saveWebhook(ctx context.Context, in webhookConfig) (string, error) {
	if !validAPIKeyID(in.KeyID) || !in.Incoming && !in.Statuses {
		return "", adminProblem("Select at least one webhook event.")
	}
	check, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if _, err := resolveWebhook(check, in.URL, in.PrivateIP, webhookLookup); err != nil {
		return "", err
	}
	a.v.mu.Lock()
	defer a.v.mu.Unlock()
	tx, err := a.v.conn.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	key, err := lookupAPIKey(ctx, tx, in.KeyID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if key.UserID != ownerID || !key.active(a.now()) ||
		in.Incoming && !slices.Contains(key.Grants, "metadata") ||
		in.Statuses && !slices.Contains(key.Grants, "send") {
		return "", adminProblem("Check the app's access. Incoming SMS requires metadata and send status requires Send.")
	}
	// Replacement always rotates the signing secret and drops old deliveries.
	if _, err = tx.ExecContext(ctx, `DELETE FROM vault.webhooks WHERE key_id=?`, in.KeyID); err != nil {
		return "", err
	}
	secret := rand.Text() + rand.Text()
	if _, err = tx.ExecContext(ctx, `INSERT INTO vault.webhooks(key_id,url,private_ip,secret,incoming,statuses,since)
		VALUES(?,?,?,?,?,?,?)`, in.KeyID, in.URL, in.PrivateIP, secret, in.Incoming, in.Statuses, formatStoredTime(a.now())); err != nil {
		return "", err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO vault.admin_events(user_id,action,target) VALUES(?,'Webhook configured',?)`, ownerID, in.KeyID); err != nil {
		return "", err
	}
	return secret, tx.Commit()
}

func (a *Admin) manageWebhook(ctx context.Context, id, action string) error {
	a.v.mu.Lock()
	defer a.v.mu.Unlock()
	tx, err := a.v.conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	query := `DELETE FROM vault.webhooks WHERE key_id=? AND key_id IN (SELECT key_id FROM vault.api_keys WHERE user_id=?)`
	event := "Webhook removed"
	if action == "test-webhook" {
		query = `INSERT INTO vault.webhook_outbox(key_id,device_id,kind,data,occurred_at)
			SELECT key_id,'','webhook.test','{}',strftime('%Y-%m-%dT%H:%M:%fZ','now')
			FROM vault.webhook_targets WHERE key_id=? AND user_id=?`
		event = "Webhook test requested"
	}
	result, err := tx.ExecContext(ctx, query, id, ownerID)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return adminProblem("Webhook unavailable. Refresh and try again.")
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO vault.admin_events(user_id,action,target) VALUES(?,?,?)`, ownerID, event, id); err != nil {
		return err
	}
	return tx.Commit()
}
