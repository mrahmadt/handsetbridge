package gateway

// schemaV7Statements adds the device SIM inventory and live-phone columns and
// rebuilds the send ledger so allow_queue may be false and the phone-reported
// parts and receipt marker have a home. The ledger tables are rebuilt as a
// family because dropping a parent with ON DELETE CASCADE children would
// delete the children's rows.
func schemaV7Statements() []string {
	return []string{
		`ALTER TABLE vault.devices ADD COLUMN app_version TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE vault.devices ADD COLUMN sending_enabled INTEGER NOT NULL DEFAULT 0
			CHECK(sending_enabled IN (0, 1))`,
		`ALTER TABLE vault.devices ADD COLUMN first_connected_at TEXT`,
		`ALTER TABLE vault.pairing_codes ADD COLUMN request_id TEXT`,
		`ALTER TABLE vault.pairing_codes ADD COLUMN device_id TEXT`,
		`ALTER TABLE vault.pairing_codes ADD COLUMN history_days INTEGER`,
		`CREATE TABLE vault.device_sims (
			user_id TEXT NOT NULL,
			device_id TEXT NOT NULL,
			sim_id TEXT NOT NULL,
			sim_key TEXT NOT NULL,
			slot INTEGER NOT NULL,
			subscription_id INTEGER NOT NULL,
			carrier TEXT NOT NULL,
			display_name TEXT NOT NULL,
			epoch INTEGER NOT NULL CHECK(epoch >= 1),
			active INTEGER NOT NULL CHECK(active IN (0, 1)),
			updated_at TEXT NOT NULL,
			PRIMARY KEY(user_id, device_id, sim_id),
			UNIQUE(user_id, device_id, sim_key),
			FOREIGN KEY(user_id, device_id) REFERENCES devices(user_id, device_id)
		)`,
		`CREATE TABLE vault.send_commands_v7 (
			command_id TEXT PRIMARY KEY,
			user_id TEXT NOT NULL,
			client_id TEXT NOT NULL,
			device_id TEXT NOT NULL,
			sim_id TEXT NOT NULL,
			recipient TEXT NOT NULL,
			message_text TEXT NOT NULL,
			intent_hash BLOB NOT NULL CHECK(length(intent_hash) = 32),
			idempotency_key TEXT,
			state TEXT NOT NULL CHECK(state IN
				('queued', 'dispatched', 'submitted', 'delivered', 'failed', 'outcome-unknown', 'cancelled', 'expired')),
			created_at TEXT NOT NULL,
			expires_at TEXT NOT NULL,
			allow_queue INTEGER NOT NULL CHECK(allow_queue IN (0, 1)),
			reason TEXT,
			cancellation_requested INTEGER NOT NULL DEFAULT 0 CHECK(cancellation_requested IN (0, 1)),
			dispatch_token_hash BLOB CHECK(dispatch_token_hash IS NULL OR length(dispatch_token_hash) = 32),
			parts_json TEXT,
			received_at TEXT,
			dispatch_count INTEGER NOT NULL DEFAULT 0 CHECK(dispatch_count >= 0),
			UNIQUE(user_id, client_id, idempotency_key),
			FOREIGN KEY(user_id, device_id) REFERENCES devices(user_id, device_id)
		)`,
		`CREATE TABLE vault.send_command_history_v7 (
			command_id TEXT NOT NULL,
			transition_index INTEGER NOT NULL CHECK(transition_index >= 0),
			state TEXT NOT NULL CHECK(state IN
				('queued', 'dispatched', 'submitted', 'delivered', 'failed', 'outcome-unknown', 'cancelled', 'expired')),
			at TEXT NOT NULL,
			reason TEXT,
			PRIMARY KEY(command_id, transition_index),
			FOREIGN KEY(command_id) REFERENCES send_commands_v7(command_id) ON DELETE CASCADE
		)`,
		`CREATE TABLE vault.command_reports_v7 (
			command_id TEXT NOT NULL,
			event_id TEXT NOT NULL,
			digest BLOB NOT NULL CHECK(length(digest) = 32),
			PRIMARY KEY(command_id, event_id),
			FOREIGN KEY(command_id) REFERENCES send_commands_v7(command_id) ON DELETE CASCADE
		)`,
		`INSERT INTO vault.send_commands_v7 (command_id, user_id, client_id, device_id, sim_id,
			recipient, message_text, intent_hash, idempotency_key, state, created_at, expires_at,
			allow_queue, reason, cancellation_requested, dispatch_token_hash, dispatch_count)
			SELECT command_id, user_id, client_id, device_id, sim_id, recipient, message_text,
			intent_hash, idempotency_key, state, created_at, expires_at, allow_queue, reason,
			cancellation_requested, dispatch_token_hash,
			CASE WHEN dispatch_token_hash IS NULL THEN 0 ELSE 1 END
			FROM vault.send_commands`,
		`INSERT INTO vault.send_command_history_v7 SELECT * FROM vault.send_command_history`,
		`INSERT INTO vault.command_reports_v7 SELECT * FROM vault.command_reports`,
		`DROP TABLE vault.command_reports`,
		`DROP TABLE vault.send_command_history`,
		`DROP TABLE vault.send_commands`,
		`ALTER TABLE vault.send_commands_v7 RENAME TO send_commands`,
		`ALTER TABLE vault.send_command_history_v7 RENAME TO send_command_history`,
		`ALTER TABLE vault.command_reports_v7 RENAME TO command_reports`,
		`CREATE INDEX vault.send_commands_client_created
			ON send_commands(user_id, client_id, created_at, command_id)`,
		`CREATE INDEX vault.send_commands_expiry ON send_commands(state, expires_at)`,
		`CREATE INDEX vault.send_commands_device_state ON send_commands(user_id, device_id, state)`,
	}
}
