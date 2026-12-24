package gateway

func schemaV8Statements() []string {
	return []string{
		`ALTER TABLE vault.api_keys ADD COLUMN scope_json TEXT`,
		`ALTER TABLE vault.api_keys ADD COLUMN max_per_hour INTEGER NOT NULL DEFAULT 0 CHECK(max_per_hour >= 0)`,
		`ALTER TABLE vault.send_commands ADD COLUMN key_id TEXT`,
		`CREATE INDEX vault.send_commands_key_created ON send_commands(user_id, key_id, created_at)`,
		`ALTER TABLE vault.devices ADD COLUMN last_seen_at TEXT`,
		`CREATE TABLE vault.admin (
			user_id TEXT PRIMARY KEY REFERENCES users(user_id),
			setup_hash BLOB, setup_until INTEGER, password_hash BLOB, otp_uri TEXT NOT NULL,
			last_step INTEGER NOT NULL DEFAULT -1, session_hash BLOB, session_until INTEGER,
			origin TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE vault.admin_events (
			id INTEGER PRIMARY KEY, user_id TEXT NOT NULL REFERENCES users(user_id),
			at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
			action TEXT NOT NULL, target TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX vault.admin_events_owner ON admin_events(user_id, id)`,
		`CREATE TRIGGER vault.admin_events_bound AFTER INSERT ON admin_events BEGIN
			DELETE FROM admin_events WHERE id <= NEW.id - 2000;
		END`,
		`CREATE TRIGGER vault.key_created AFTER INSERT ON api_keys BEGIN
			INSERT INTO admin_events(user_id,action,target) VALUES(NEW.user_id,'App key created',NEW.key_id);
		END`,
		`CREATE TRIGGER vault.key_changed AFTER UPDATE ON api_keys BEGIN
			INSERT INTO admin_events(user_id,action,target) VALUES(NEW.user_id,CASE
				WHEN NEW.revoked AND NOT OLD.revoked THEN 'App key revoked'
				WHEN NEW.secret_hash != OLD.secret_hash THEN 'App key rotated'
				ELSE 'App permissions updated' END, NEW.key_id);
		END`,
		`CREATE TRIGGER vault.phone_paired AFTER INSERT ON device_credentials BEGIN
			INSERT INTO admin_events(user_id,action,target) VALUES(NEW.user_id,'Phone paired',NEW.device_id);
		END`,
		`CREATE TRIGGER vault.phone_revoked AFTER UPDATE OF revoked ON device_credentials
			WHEN NEW.revoked AND NOT OLD.revoked BEGIN
			INSERT INTO admin_events(user_id,action,target) VALUES(NEW.user_id,'Phone access revoked',NEW.device_id);
		END`,
		`CREATE TRIGGER vault.phone_renamed AFTER UPDATE OF name ON devices WHEN NEW.name != OLD.name BEGIN
			INSERT INTO admin_events(user_id,action,target) VALUES(NEW.user_id,'Phone renamed',NEW.device_id);
		END`,
		`CREATE TRIGGER vault.pairing_issued AFTER INSERT ON pairing_codes BEGIN
			INSERT INTO admin_events(user_id,action) VALUES(NEW.user_id,'Pairing code issued');
		END`,
		`CREATE TRIGGER vault.admin_configured AFTER INSERT ON admin BEGIN
			INSERT INTO admin_events(user_id,action) VALUES(NEW.user_id,'Owner setup requested');
		END`,
		`CREATE TRIGGER vault.admin_changed AFTER UPDATE ON admin BEGIN
			INSERT INTO admin_events(user_id,action) VALUES(NEW.user_id,CASE
				WHEN NEW.setup_hash IS NOT NULL THEN 'Owner setup reset'
				WHEN OLD.setup_hash IS NOT NULL THEN 'MFA enrolled'
				WHEN NEW.password_hash != OLD.password_hash THEN 'Password changed'
				WHEN NEW.session_hash IS NULL THEN 'Signed out'
				WHEN NEW.session_hash IS NOT OLD.session_hash THEN 'Signed in'
				ELSE 'Gateway settings updated' END);
		END`,
	}
}
