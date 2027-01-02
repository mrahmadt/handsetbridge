package gateway

func schemaV11Statements() []string {
	return []string{
		`CREATE TABLE vault.client_policies (
			user_id TEXT NOT NULL REFERENCES users(user_id),
			client_id TEXT NOT NULL,
			mcp_apps_enabled INTEGER NOT NULL DEFAULT 0 CHECK(mcp_apps_enabled IN (0, 1)),
			PRIMARY KEY(user_id, client_id)
		)`,
	}
}
