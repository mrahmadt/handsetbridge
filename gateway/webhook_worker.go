package gateway

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"math/rand/v2"
	"slices"
	"time"
)

var webhookBackoff = [...]time.Duration{10 * time.Second, 30 * time.Second, 2 * time.Minute, 10 * time.Minute, time.Hour, 6 * time.Hour}

// RunWebhooks drains committed events only. No vault lock is held during
// DNS resolution, the HTTPS request, or the retry delay.
func (v *Vault) RunWebhooks(ctx context.Context, log *slog.Logger) {
	// Only one in-flight request per app, so a slow receiver cannot occupy
	// every slot. Leave interrupted attempts in the outbox on shutdown.
	done := make(chan string, 4)
	active := make([]string, 0, cap(done))
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	var sweep time.Time
	for ctx.Err() == nil {
		if time.Now().After(sweep) {
			if err := v.expireWebhooks(ctx); err != nil && ctx.Err() == nil {
				log.Error("Webhook expiry check failed")
			}
			sweep = time.Now().Add(10 * time.Second)
		}
		if len(active) < cap(done) {
			job, err := v.nextWebhook(ctx, active...)
			if err != nil && ctx.Err() == nil {
				log.Error("Webhook queue unavailable")
			}
			if job != nil {
				active = append(active, job.KeyID)
				go func() {
					if err := v.processWebhook(ctx, *job); err != nil && ctx.Err() == nil {
						log.Error("Webhook queue update failed")
						select {
						case <-ctx.Done():
						case <-time.After(time.Second):
						}
					}
					done <- job.KeyID
				}()
				continue
			}
		}
		select {
		case <-ctx.Done():
		case key := <-done:
			i := slices.Index(active, key)
			active = slices.Delete(active, i, i+1)
		case <-tick.C:
		}
	}
	for range active {
		<-done
	}
}

func (v *Vault) processWebhook(ctx context.Context, job webhookJob) error {
	result, err := v.deliverWebhook(ctx, job)
	if err != nil || ctx.Err() != nil {
		return errors.Join(err, ctx.Err())
	}
	return v.finishWebhook(ctx, job, result)
}

// An offline queued send might never be polled by a webhook-only consumer.
func (v *Vault) expireWebhooks(ctx context.Context) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	tx, err := v.conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().UTC()
	if _, err := tx.ExecContext(ctx, `DELETE FROM vault.webhooks WHERE key_id IN
		(SELECT key_id FROM vault.api_keys WHERE julianday(expires_at)<=julianday('now'))`); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT c.command_id FROM vault.send_commands c
		JOIN vault.webhooks w ON w.key_id=c.key_id
		WHERE w.statuses AND c.state='queued' AND julianday(c.expires_at)<=julianday(?) LIMIT 100`, formatStoredTime(now))
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, id := range ids {
		if err := transitionCommand(ctx, tx, id, "queued", "expired", "expired before dispatch", now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (v *Vault) nextWebhook(ctx context.Context, active ...string) (*webhookJob, error) {
	busy, err := json.Marshal(active)
	if err != nil {
		return nil, err
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	var job webhookJob
	e := &job.event
	e.SchemaVersion = "1"
	var data string
	err = v.conn.QueryRowContext(ctx, `SELECT o.key_id,w.url,w.private_ip,w.secret,o.attempts,
		o.event_id,o.kind,k.user_id,o.device_id,o.sim_id,o.occurred_at,o.recorded_at,o.data
		FROM vault.webhook_outbox o JOIN vault.webhooks w USING(key_id) JOIN vault.api_keys k USING(key_id)
		WHERE o.due<=unixepoch() AND o.key_id NOT IN (SELECT value FROM json_each(?) WHERE value IS NOT NULL)
		ORDER BY o.due,o.id LIMIT 1`, string(busy)).
		Scan(&job.KeyID, &job.URL, &job.PrivateIP, &job.secret, &job.attempts,
			&e.EventID, &e.Type, &e.UserID, &e.DeviceID, &e.SIMID, &e.OccurredAt, &e.RecordedAt, &data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	e.Data = []byte(data)
	occurred, err := time.Parse(time.RFC3339Nano, e.OccurredAt)
	if err != nil {
		return nil, err
	}
	recorded, err := time.Parse(time.RFC3339Nano, e.RecordedAt)
	if err != nil {
		return nil, err
	}
	e.Delayed = recorded.Sub(occurred) > time.Minute
	return &job, nil
}

func (v *Vault) webhookAllowed(ctx context.Context, job webhookJob) (bool, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	key, err := lookupAPIKey(ctx, v.conn, job.KeyID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	e := job.event
	if !key.active(time.Now()) || key.UserID != e.UserID {
		return false, nil
	}
	// Removing/replacing a hook, revoking a phone or changing grants/scope
	// deletes the old snapshot, even if the permissions are later restored.
	var currentSIM string
	err = v.conn.QueryRowContext(ctx, `SELECT coalesce(m.sim_id,'') FROM vault.webhook_outbox o
		JOIN vault.webhook_targets t USING(key_id)
		LEFT JOIN vault.messages m ON o.kind IN ('sms.received','whatsapp.received')
			AND m.user_id=t.user_id AND m.device_id=o.device_id
			AND m.message_id=json_extract(o.data,'$.message_id')
		WHERE o.event_id=? AND o.key_id=?
		AND (o.kind='webhook.test' OR (o.kind IN ('sms.received','whatsapp.received') AND t.incoming AND t.metadata
				AND m.direction='incoming')
			OR (o.kind='send.status_changed' AND t.statuses AND t.can_send))
		AND (t.bodies AND t.metadata OR json_type(o.data,'$.body') IS NULL)
		AND (t.metadata OR json_type(o.data,'$.recipient') IS NULL)
		AND (o.kind='webhook.test' OR EXISTS(
			SELECT 1 FROM vault.devices d WHERE d.user_id=? AND d.device_id=o.device_id
			AND d.sync_state NOT IN ('revoked','restore-required') AND `+deviceNotRevoked+`))`,
		e.EventID, job.KeyID, key.UserID).Scan(&currentSIM)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil || e.Type == "webhook.test" {
		return err == nil, err
	}
	// A correction can move a message to another SIM while a retry is pending.
	sim := ""
	if e.SIMID != nil {
		sim = *e.SIMID
	}
	scope := accessScope(key.Scope)
	incoming := e.Type == "sms.received" || e.Type == "whatsapp.received"
	return scope.allows(e.DeviceID, sim) && (!incoming || scope.allows(e.DeviceID, currentSIM)), nil
}

func (v *Vault) finishWebhook(ctx context.Context, job webhookJob, result webhookResult) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	tx, err := v.conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var changed sql.Result
	failed := 0
	if result.retry && job.attempts < len(webhookBackoff) {
		delay := webhookBackoff[job.attempts]
		delay = min(6*time.Hour, max(result.retryAfter, delay+rand.N(delay/5)))
		changed, err = tx.ExecContext(ctx, `UPDATE vault.webhook_outbox SET attempts=attempts+1,due=?
			WHERE event_id=?`, time.Now().Add(delay).Unix()+1, job.event.EventID)
		result.message += "; retry scheduled"
	} else {
		changed, err = tx.ExecContext(ctx, `DELETE FROM vault.webhook_outbox WHERE event_id=?`, job.event.EventID)
		if !result.accepted {
			failed = 1
		}
	}
	if err != nil {
		return err
	}
	n, err := changed.RowsAffected()
	if err != nil || n == 0 {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE vault.webhooks SET last_at=unixepoch(),last_result=?,failed=failed+?
		WHERE key_id=?`, result.message, failed, job.KeyID); err != nil {
		return err
	}
	return tx.Commit()
}
