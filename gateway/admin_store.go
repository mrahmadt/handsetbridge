package gateway

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"
	"time"
)

type appPolicy struct {
	KeyID          string         `json:"key_id"`
	Name           string         `json:"name"`
	Grants         []string       `json:"grants"`
	Scope          []AccessTarget `json:"scope"`
	AllPhones      bool           `json:"all_phones"`
	MaxPerHour     int            `json:"max_per_hour"`
	ExpiresAt      string         `json:"expires_at"`
	Revoked        bool           `json:"revoked"`
	MCPAppsEnabled bool           `json:"mcp_apps_enabled"`
}

type adminEvent struct {
	At     string `json:"at"`
	Action string `json:"action"`
	Target string `json:"target"`
}

type overview struct {
	Phones       []Device                  `json:"phones"`
	LastSeen     map[string]string         `json:"last_seen"`
	Apps         []appPolicy               `json:"apps"`
	Webhooks     map[string]webhookSummary `json:"webhooks"`
	Events       []adminEvent              `json:"events"`
	ContactEdits []ContactEditAudit        `json:"contact_edits"`
	Origin       string                    `json:"origin"`
	MaxPerHour   int                       `json:"max_per_hour"`
	PendingCodes int                       `json:"pending_codes"`
	SessionUntil int64                     `json:"session_until"`
}

func (a *Admin) overview(ctx context.Context) (overview, error) {
	var out overview
	phones, err := a.v.ListAllDevices(ctx, ownerID)
	if err != nil {
		return out, err
	}
	out.MaxPerHour = a.hub.cfg.maxSendsPerHour
	out.LastSeen = make(map[string]string)
	for i := range phones {
		if phones[i].SyncState != "revoked" {
			phones[i].Online, phones[i].ContactEditsEnabled = a.hub.contactEditState(ownerID, phones[i].DeviceID)
		}
	}
	out.Phones = phones
	a.v.mu.Lock()
	defer a.v.mu.Unlock()
	err = a.v.conn.QueryRowContext(ctx, `SELECT origin, session_until, (SELECT count(*) FROM vault.pairing_codes
		WHERE user_id=? AND consumed_at IS NULL AND julianday(expires_at)>julianday('now'))
		FROM vault.admin WHERE user_id=?`, ownerID, ownerID).Scan(&out.Origin, &out.SessionUntil, &out.PendingCodes)
	if err != nil {
		return out, err
	}
	rows, err := a.v.conn.QueryContext(ctx, `SELECT device_id,last_seen_at FROM vault.devices
		WHERE user_id=? AND last_seen_at IS NOT NULL`, ownerID)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, seen string
		if err := rows.Scan(&id, &seen); err != nil {
			return out, err
		}
		out.LastSeen[id] = seen
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	rows, err = a.v.conn.QueryContext(ctx, `SELECT k.key_id, k.client_id, k.grants_json, k.scope_json,
		k.max_per_hour, coalesce(k.expires_at,''), k.revoked, coalesce(p.mcp_apps_enabled,0)
		FROM vault.api_keys k LEFT JOIN vault.client_policies p
			ON p.user_id=k.user_id AND p.client_id=k.client_id
		WHERE k.user_id=? ORDER BY k.revoked,k.client_id COLLATE NOCASE,k.key_id`, ownerID)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var app appPolicy
		var grants string
		var scope sql.NullString
		if err := rows.Scan(&app.KeyID, &app.Name, &grants, &scope, &app.MaxPerHour, &app.ExpiresAt,
			&app.Revoked, &app.MCPAppsEnabled); err != nil {
			return out, err
		}
		if err := json.Unmarshal([]byte(grants), &app.Grants); err != nil {
			return out, err
		}
		app.AllPhones = !scope.Valid
		if scope.Valid {
			if err := json.Unmarshal([]byte(scope.String), &app.Scope); err != nil {
				return out, err
			}
		}
		out.Apps = append(out.Apps, app)
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	out.Webhooks, err = webhookSummaries(ctx, a.v.conn, ownerID)
	if err != nil {
		return out, err
	}
	if out.ContactEdits, err = listContactEditsLocked(ctx, a.v.conn, ownerID); err != nil {
		return out, err
	}
	rows, err = a.v.conn.QueryContext(ctx, `SELECT at,action,target FROM vault.admin_events
		WHERE user_id=? ORDER BY id DESC LIMIT 200`, ownerID)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var event adminEvent
		if err := rows.Scan(&event.At, &event.Action, &event.Target); err != nil {
			return out, err
		}
		out.Events = append(out.Events, event)
	}
	return out, rows.Err()
}

func (a *Admin) noteSeen(ctx context.Context, p DevicePrincipal) error {
	a.v.mu.Lock()
	defer a.v.mu.Unlock()
	_, err := a.v.conn.ExecContext(ctx, `UPDATE vault.devices SET last_seen_at=?
		WHERE user_id=? AND device_id=? AND sync_state!='revoked'`, formatStoredTime(a.now()), p.UserID, p.DeviceID)
	return err
}

func (a *Admin) updateOne(ctx context.Context, query string, args ...any) error {
	a.v.mu.Lock()
	defer a.v.mu.Unlock()
	result, err := a.v.conn.ExecContext(ctx, query, args...)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return adminProblem("This item is no longer available. Refresh and try again.")
	}
	return nil
}

func (a *Admin) saveApp(ctx context.Context, app appPolicy) (string, error) {
	app.Name = strings.TrimSpace(app.Name)
	if app.Name == "" || !cleanText(app.Name, 80) || app.Revoked {
		return "", adminProblem("Provide an app name of up to 80 characters.")
	}
	grants := map[string]bool{}
	for _, g := range app.Grants {
		if grants[g] || !slices.Contains(apiKeyGrants, g) {
			return "", adminProblem("Invalid permissions.")
		}
		grants[g] = true
	}
	if len(grants) == 0 || (grants["bodies"] && !grants["metadata"]) {
		return "", adminProblem("Select permissions. Message content also requires metadata.")
	}
	if grants["contacts_write"] && !grants["contacts"] {
		return "", adminProblem("Editing contacts also requires reading contacts.")
	}
	if app.MaxPerHour < 0 || app.MaxPerHour > a.hub.cfg.maxSendsPerHour || (!grants["send"] && app.MaxPerHour != 0) {
		return "", adminProblem("The app limit must be within the gateway send budget.")
	}
	expires, err := parseOptionalTime(app.ExpiresAt)
	if err != nil || (expires != nil && !expires.After(a.now())) {
		return "", adminProblem("Select a future expiration date.")
	}
	if app.AllPhones && len(app.Scope) != 0 || !app.AllPhones && len(app.Scope) == 0 || len(app.Scope) > 256 {
		return "", adminProblem("Choose specific phones or SIMs, or explicitly allow all phones.")
	}
	if app.AllPhones {
		app.Scope = nil
	}
	phones, err := a.v.ListAllDevices(ctx, ownerID)
	if err != nil {
		return "", err
	}
	allowed := make(map[AccessTarget]bool)
	for _, d := range phones {
		if d.SyncState == "revoked" || d.SyncState == "restore-required" {
			continue
		}
		allowed[AccessTarget{DeviceID: d.DeviceID}] = true
		for _, sim := range d.SIMs {
			allowed[AccessTarget{DeviceID: d.DeviceID, SIMID: sim.SIMID}] = true
		}
	}
	for i, target := range app.Scope {
		if !allowed[target] || slices.Contains(app.Scope[:i], target) ||
			(target.SIMID != "" && slices.Contains(app.Scope, AccessTarget{DeviceID: target.DeviceID})) {
			return "", adminProblem("Check the selected phones and SIMs. Do not combine a whole phone with its individual SIMs.")
		}
	}
	if app.KeyID == "" {
		record, token, err := NewAPIKey(ownerID, app.Name, app.Grants, expires)
		if err != nil {
			return "", err
		}
		record.Scope, record.MaxPerHour = app.Scope, app.MaxPerHour
		return token, a.v.StoreAPIKey(ctx, record)
	}
	var scope, expiry any
	if !app.AllPhones {
		raw, err := json.Marshal(app.Scope)
		if err != nil {
			return "", err
		}
		scope = string(raw)
	}
	if expires != nil {
		expiry = formatStoredTime(*expires)
	}
	raw, err := json.Marshal(app.Grants)
	if err != nil {
		return "", err
	}
	return "", a.updateOne(ctx, `UPDATE vault.api_keys SET grants_json=?,scope_json=?,max_per_hour=?,expires_at=?
		WHERE user_id=? AND key_id=? AND client_id=? AND revoked=0 AND
		(expires_at IS NULL OR julianday(expires_at)>julianday('now'))`,
		string(raw), scope, app.MaxPerHour, expiry, ownerID, app.KeyID, app.Name)
}

func (a *Admin) setMCPApps(ctx context.Context, keyID string, enabled bool) error {
	if !validAPIKeyID(keyID) {
		return adminProblem("Invalid key ID.")
	}
	a.v.mu.Lock()
	defer a.v.mu.Unlock()
	tx, err := a.v.conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var clientID string
	err = tx.QueryRowContext(ctx, `SELECT client_id FROM vault.api_keys
		WHERE user_id=? AND key_id=? AND revoked=0
		AND (expires_at IS NULL OR julianday(expires_at)>julianday('now'))`, ownerID, keyID).Scan(&clientID)
	if errors.Is(err, sql.ErrNoRows) {
		return adminProblem("This app key is no longer active. Refresh and try again.")
	}
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO vault.client_policies(user_id,client_id,mcp_apps_enabled)
		VALUES(?,?,?) ON CONFLICT(user_id,client_id) DO UPDATE SET mcp_apps_enabled=excluded.mcp_apps_enabled`,
		ownerID, clientID, enabled); err != nil {
		return err
	}
	action := "MCP Apps disabled"
	if enabled {
		action = "MCP Apps enabled"
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO vault.admin_events(user_id,action,target) VALUES(?,?,?)`,
		ownerID, action, clientID); err != nil {
		return err
	}
	return tx.Commit()
}

func (a *Admin) rotate(ctx context.Context, id string) (string, error) {
	if !validAPIKeyID(id) {
		return "", adminProblem("Invalid key ID.")
	}
	// Keep the key ID, policy and ledger ownership; replace only its secret.
	hash, token, err := newAPISecret(id)
	if err != nil {
		return "", err
	}
	err = a.updateOne(ctx, `UPDATE vault.api_keys SET secret_hash=? WHERE user_id=? AND key_id=? AND revoked=0
		AND (expires_at IS NULL OR julianday(expires_at)>julianday('now'))`, hash[:], ownerID, id)
	if err != nil {
		return "", err
	}
	return token, nil
}

func (a *Admin) cancelPairing(ctx context.Context) error {
	a.v.mu.Lock()
	defer a.v.mu.Unlock()
	tx, err := a.v.conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE vault.pairing_codes SET consumed_at=? WHERE user_id=? AND consumed_at IS NULL`,
		formatStoredTime(a.now()), ownerID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO vault.admin_events(user_id,action)
		VALUES(?,'Unused pairing codes cancelled')`, ownerID); err != nil {
		return err
	}
	return tx.Commit()
}

func NormalizeOrigin(raw string) (string, error) {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.User != nil ||
		(parsed.Path != "" && parsed.Path != "/") || parsed.RawQuery != "" || parsed.Fragment != "" ||
		parsed.ForceQuery || parsed.RawPath != "" || len(raw) > 512 {
		return "", errors.New("--origin must be an https origin such as https://gateway.example:8443")
	}
	return "https://" + parsed.Host, nil
}

func PairingLink(origin, code string) string {
	return "handsetbridge://pair?origin=" + url.QueryEscape(origin) + "&code=" + url.QueryEscape(code)
}

func (a *Admin) pair(ctx context.Context, origin string) (map[string]any, error) {
	until := a.now().UTC().Add(10 * time.Minute)
	code, err := a.v.CreatePairingCode(ctx, ownerID, until)
	if err != nil {
		return nil, err
	}
	link := PairingLink(origin, code)
	image, err := qrImage(link)
	if err != nil {
		return nil, err
	}
	return map[string]any{"code": code, "link": link, "qr": image, "expires_at": until}, nil
}
