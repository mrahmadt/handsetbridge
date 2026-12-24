package gateway

// INSERT, not UPDATE: history re-scans, SIM corrections and repeated reports
// must not notify a receiver twice. Queue writes share the original transaction.
func schemaV9Statements() []string {
	return []string{
		`ALTER TABLE vault.devices ADD COLUMN paired_at TEXT`,
		`CREATE TRIGGER vault.webhook_pair_time AFTER INSERT ON devices BEGIN
			UPDATE devices SET paired_at=strftime('%Y-%m-%dT%H:%M:%fZ','now')
			WHERE user_id=NEW.user_id AND device_id=NEW.device_id;
		END`,
		`CREATE TABLE vault.webhooks (
			key_id TEXT PRIMARY KEY REFERENCES api_keys(key_id) ON DELETE CASCADE,
			url TEXT NOT NULL, private_ip TEXT NOT NULL, secret TEXT NOT NULL,
			incoming INTEGER NOT NULL, statuses INTEGER NOT NULL, since TEXT NOT NULL,
			last_result TEXT NOT NULL DEFAULT '', last_at INTEGER, failed INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE TABLE vault.webhook_outbox (
			id INTEGER PRIMARY KEY,
			event_id TEXT NOT NULL UNIQUE DEFAULT (lower(hex(randomblob(16)))),
			key_id TEXT NOT NULL REFERENCES webhooks(key_id) ON DELETE CASCADE,
			device_id TEXT NOT NULL, sim_id TEXT, kind TEXT NOT NULL, data TEXT NOT NULL,
			occurred_at TEXT NOT NULL, recorded_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
			attempts INTEGER NOT NULL DEFAULT 0, due INTEGER NOT NULL DEFAULT (unixepoch())
		)`,
		`CREATE INDEX vault.webhook_due ON webhook_outbox(due,id)`,
		`CREATE INDEX vault.webhook_by_app ON webhook_outbox(key_id)`,
		`CREATE VIEW vault.webhook_targets AS SELECT w.key_id,w.incoming,w.statuses,w.since,
			k.user_id,k.client_id,k.scope_json,
			EXISTS(SELECT 1 FROM json_each(k.grants_json) WHERE value='metadata') AS metadata,
			EXISTS(SELECT 1 FROM json_each(k.grants_json) WHERE value='bodies') AS bodies,
			EXISTS(SELECT 1 FROM json_each(k.grants_json) WHERE value='send') AS can_send
			FROM webhooks w JOIN api_keys k USING(key_id)
			WHERE k.revoked=0 AND (k.expires_at IS NULL OR julianday(k.expires_at)>julianday('now'))`,
		`CREATE TRIGGER vault.webhook_incoming AFTER INSERT ON messages
		WHEN NEW.direction='incoming' AND EXISTS(SELECT 1 FROM webhooks WHERE incoming) BEGIN
			INSERT INTO webhook_outbox(key_id,device_id,sim_id,kind,occurred_at,data)
			SELECT t.key_id,NEW.device_id,NEW.sim_id,'sms.received',NEW.occurred_at,
				json_patch(json_object('message_id',NEW.message_id,'sender',NEW.address_original),
					json_object('body',CASE WHEN t.bodies THEN NEW.body END))
			FROM webhook_targets t JOIN devices d ON d.user_id=t.user_id AND d.device_id=NEW.device_id
			WHERE t.user_id=NEW.user_id AND t.incoming AND t.metadata AND d.sync_state NOT IN ('revoked','restore-required')
			AND julianday(NEW.occurred_at)>=julianday(t.since)
			AND (d.paired_at IS NULL OR julianday(NEW.occurred_at)>=julianday(d.paired_at))
			AND (t.scope_json IS NULL OR EXISTS (SELECT 1 FROM json_each(t.scope_json) s
				WHERE s.value->>'device_id'=NEW.device_id AND
				(coalesce(s.value->>'sim_id','')='' OR s.value->>'sim_id'=NEW.sim_id)));
		END`,
		`CREATE TRIGGER vault.webhook_status AFTER INSERT ON send_command_history
		WHEN EXISTS(SELECT 1 FROM webhooks WHERE statuses) BEGIN
			INSERT INTO webhook_outbox(key_id,device_id,sim_id,kind,occurred_at,data)
			SELECT t.key_id,c.device_id,c.sim_id,'send.status_changed',NEW.at,
				json_patch(json_object('command_id',NEW.command_id,'state',NEW.state,'transition_index',NEW.transition_index),
					json_object('reason',NEW.reason,'recipient',CASE WHEN t.metadata THEN c.recipient END,
						'body',CASE WHEN t.metadata AND t.bodies THEN c.message_text END))
			FROM send_commands c JOIN webhook_targets t ON t.key_id=c.key_id AND t.user_id=c.user_id AND t.client_id=c.client_id
			JOIN devices d ON d.user_id=c.user_id AND d.device_id=c.device_id
			WHERE c.command_id=NEW.command_id AND t.statuses AND t.can_send AND d.sync_state NOT IN ('revoked','restore-required')
			AND (t.scope_json IS NULL OR EXISTS (SELECT 1 FROM json_each(t.scope_json) s
				WHERE s.value->>'device_id'=c.device_id AND
				(coalesce(s.value->>'sim_id','')='' OR s.value->>'sim_id'=c.sim_id)));
		END`,
		`CREATE TRIGGER vault.webhook_key_revoked AFTER UPDATE OF revoked ON api_keys WHEN NEW.revoked BEGIN
			DELETE FROM webhooks WHERE key_id=NEW.key_id;
		END`,
		`CREATE TRIGGER vault.webhook_policy AFTER UPDATE OF grants_json,scope_json ON api_keys
		WHEN NEW.grants_json IS NOT OLD.grants_json OR NEW.scope_json IS NOT OLD.scope_json BEGIN
			DELETE FROM webhook_outbox WHERE key_id=NEW.key_id;
		END`,
		`CREATE TRIGGER vault.webhook_phone_revoked AFTER UPDATE OF revoked ON device_credentials WHEN NEW.revoked BEGIN
			DELETE FROM webhook_outbox WHERE device_id=NEW.device_id
			AND key_id IN (SELECT key_id FROM api_keys WHERE user_id=NEW.user_id);
		END`,
	}
}
