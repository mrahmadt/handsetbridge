package gateway

// Schema v12 adds the optional, read-only contact mirror. A phone's contacts
// are replaced as a whole by each snapshot, so there is no per-contact history.
func schemaV12Statements() []string {
	return []string{
		`CREATE TABLE vault.contact_syncs (
			user_id TEXT NOT NULL,
			device_id TEXT NOT NULL,
			digest TEXT NOT NULL,
			contact_count INTEGER NOT NULL CHECK(contact_count >= 0),
			synced_at TEXT NOT NULL,
			PRIMARY KEY(user_id, device_id),
			FOREIGN KEY(user_id, device_id) REFERENCES devices(user_id, device_id)
		)`,
		`CREATE TABLE vault.contacts (
			user_id TEXT NOT NULL,
			device_id TEXT NOT NULL,
			contact_id TEXT NOT NULL,
			contact_key TEXT NOT NULL,
			display_name TEXT NOT NULL,
			given_name TEXT NOT NULL,
			family_name TEXT NOT NULL,
			nickname TEXT NOT NULL,
			organization TEXT NOT NULL,
			job_title TEXT NOT NULL,
			name_key TEXT NOT NULL,
			nickname_key TEXT NOT NULL,
			search_text TEXT NOT NULL,
			PRIMARY KEY(user_id, device_id, contact_id),
			UNIQUE(user_id, device_id, contact_key),
			FOREIGN KEY(user_id, device_id) REFERENCES devices(user_id, device_id)
		)`,
		`CREATE INDEX vault.contacts_by_name ON contacts(user_id, device_id, name_key)`,
		`CREATE INDEX vault.contacts_by_order ON contacts(user_id, name_key, contact_id)`,
		`CREATE TABLE vault.contact_numbers (
			user_id TEXT NOT NULL,
			device_id TEXT NOT NULL,
			contact_id TEXT NOT NULL,
			position INTEGER NOT NULL,
			number TEXT NOT NULL,
			label TEXT NOT NULL,
			canon TEXT NOT NULL,
			tail TEXT NOT NULL,
			PRIMARY KEY(user_id, device_id, contact_id, position),
			FOREIGN KEY(user_id, device_id, contact_id) REFERENCES contacts(user_id, device_id, contact_id)
		)`,
		`CREATE INDEX vault.contact_numbers_by_tail ON contact_numbers(user_id, device_id, tail)`,
		`CREATE TABLE vault.contact_emails (
			user_id TEXT NOT NULL,
			device_id TEXT NOT NULL,
			contact_id TEXT NOT NULL,
			position INTEGER NOT NULL,
			address TEXT NOT NULL,
			label TEXT NOT NULL,
			PRIMARY KEY(user_id, device_id, contact_id, position),
			FOREIGN KEY(user_id, device_id, contact_id) REFERENCES contacts(user_id, device_id, contact_id)
		)`,
	}
}
