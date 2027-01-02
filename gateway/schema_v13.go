package gateway

// Schema v13 records contact edits requested by apps. Each row is both the
// edit's delivery state and its audit entry; edits are never deleted.
func schemaV13Statements() []string {
	return []string{
		`CREATE TABLE vault.contact_edits (
			edit_id TEXT PRIMARY KEY,
			user_id TEXT NOT NULL,
			client_id TEXT NOT NULL,
			key_id TEXT,
			device_id TEXT NOT NULL,
			client_name TEXT NOT NULL,
			kind TEXT NOT NULL CHECK(kind IN ('update', 'create')),
			contact_id TEXT NOT NULL,
			contact_key TEXT NOT NULL,
			contact_name TEXT NOT NULL,
			request_json TEXT NOT NULL,
			intent_hash BLOB NOT NULL,
			idempotency_key TEXT,
			state TEXT NOT NULL CHECK(state IN ('dispatched', 'applied', 'failed', 'expired', 'outcome-unknown')),
			reason TEXT NOT NULL,
			created_at TEXT NOT NULL,
			created_unix INTEGER NOT NULL,
			expires_at TEXT NOT NULL,
			completed_at TEXT,
			UNIQUE(user_id, client_id, idempotency_key),
			FOREIGN KEY(user_id, device_id) REFERENCES devices(user_id, device_id)
		)`,
		`CREATE INDEX vault.contact_edits_by_time ON contact_edits(user_id, created_unix)`,
		`CREATE INDEX vault.contact_edits_by_state ON contact_edits(user_id, device_id, state)`,
	}
}
