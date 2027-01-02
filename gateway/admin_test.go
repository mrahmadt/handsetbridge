package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pquerna/otp/totp"
)

type ownerBrowser struct {
	t      *testing.T
	a      *Admin
	cookie *http.Cookie
	now    time.Time
	secret string
	public http.Handler
}

func newOwnerBrowser(t *testing.T) *ownerBrowser {
	t.Helper()
	v, err := OpenVault(t.Context(), t.TempDir()+"/gateway.db", make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = v.Close() })
	if err := v.CreateUser(t.Context(), ownerID); err != nil {
		t.Fatal(err)
	}
	a := NewAdmin(v)
	b := &ownerBrowser{t: t, a: a, now: time.Now(), public: NewHandler(v, v, v, v, v, WithAdminStatus(a))}
	a.now = func() time.Time { return b.now }
	return b
}

func (b *ownerBrowser) post(action string, input any, status int) []byte {
	b.t.Helper()
	payload, err := json.Marshal(input)
	if err != nil {
		b.t.Fatal(err)
	}
	req := httptest.NewRequest("POST", "https://owner.test/control/"+action, bytes.NewReader(payload))
	req.Header.Set("Origin", "https://owner.test")
	req.Header.Set("Content-Type", "application/json")
	if b.cookie != nil {
		req.AddCookie(b.cookie)
	}
	res := httptest.NewRecorder()
	b.a.ServeHTTP(res, req)
	if res.Code != status || res.Header().Get("Cache-Control") != "no-store" {
		b.t.Fatalf("%s: got HTTP %d, wanted %d with no-store", action, res.Code, status)
	}
	if cookies := res.Result().Cookies(); len(cookies) > 0 {
		b.cookie = cookies[0]
		if !b.cookie.Secure || !b.cookie.HttpOnly || b.cookie.SameSite != http.SameSiteStrictMode || b.cookie.Path != "/" {
			b.t.Fatal("missing session cookie protections")
		}
	}
	return res.Body.Bytes()
}

func (b *ownerBrowser) code() string {
	b.t.Helper()
	value, err := totp.GenerateCode(b.secret, b.now)
	if err != nil {
		b.t.Fatal(err)
	}
	return value
}

func (b *ownerBrowser) setup() string {
	b.t.Helper()
	token, err := b.a.v.StartAdminSetup(b.t.Context(), false, "https://sms.example.org/")
	if err != nil {
		b.t.Fatal(err)
	}
	var setup struct{ Secret, QR string }
	err = json.Unmarshal(b.post("setup", signIn{Token: token}, 200), &setup)
	if err != nil || setup.Secret == "" || !strings.HasPrefix(setup.QR, "data:image/png;base64,") || b.cookie != nil {
		b.t.Fatal("invalid setup response or session granted before proof of MFA")
	}
	b.secret = setup.Secret
	return token
}

func TestOwnerMFARequiredForEverySession(t *testing.T) {
	b := newOwnerBrowser(t)
	ctx := t.Context()
	b.post("state", nil, 401)
	b.cookie = nil
	b.post("setup", signIn{Token: "invalid"}, 403)
	token := b.setup()
	const password = "synthetic owner passphrase"
	b.post("enroll", signIn{Token: token, Password: password}, 403)
	b.post("enroll", signIn{Token: token, Password: password, Code: b.code()}, 200)
	b.post("state", nil, 200)
	if _, err := b.a.v.StartAdminSetup(ctx, false, "https://other.example.org"); !errors.Is(err, ErrAdminEnrolled) {
		t.Fatal("expected already-enrolled owner")
	}
	var state overview
	if err := json.Unmarshal(b.post("state", nil, 200), &state); err != nil || state.Origin != "https://sms.example.org" {
		t.Fatal("rerunning setup changed the enrolled owner's origin or session")
	}
	b.post("setup", signIn{Token: token}, 403)
	first := b.cookie
	b.post("logout", nil, 200)
	b.cookie = first
	b.post("state", nil, 401)
	b.post("login", signIn{Password: password, Code: b.code()}, 403)
	b.now = b.now.Add(30 * time.Second)
	b.post("login", signIn{Password: "wrong password", Code: b.code()}, 403)
	b.post("login", signIn{Password: password, Code: b.code()}, 200)
	b.post("state", nil, 200)
	b.now = b.now.Add(sessionMaxAge)
	b.post("state", nil, 401)
	b.post("login", signIn{Password: password, Code: b.code()}, 200)
	if _, err := b.a.v.StartAdminSetup(ctx, true, ""); err != nil {
		t.Fatal(err)
	}
	b.post("state", nil, 401)
	b.now = b.now.Add(30 * time.Second)
	b.post("login", signIn{Password: password, Code: b.code()}, 403)
}

func TestPrivateListenerAndSetupBoundaries(t *testing.T) {
	b := newOwnerBrowser(t)
	for _, path := range []string{"/", "/portal.js", "/style.css", "/control/state"} {
		method := http.MethodGet
		if path == "/control/state" {
			method = http.MethodPost
		}
		resp := httptest.NewRecorder()
		b.public.ServeHTTP(resp, httptest.NewRequest(method, "https://public.test"+path, nil))
		if resp.Code != 404 {
			t.Fatalf("public handler exposed %s", path)
		}
		if method == http.MethodGet {
			private := httptest.NewRecorder()
			b.a.ServeHTTP(private, httptest.NewRequest(method, "https://owner.test"+path, nil))
			if private.Code != 200 || private.Body.Len() == 0 || private.Header().Get("Content-Security-Policy") == "" {
				t.Fatalf("missing private asset or CSP on %s", path)
			}
		}
	}
	for _, path := range []string{"/api/v1/read_messages", "/api/v1/send_sms", "/mcp", "/phone/pair"} {
		resp := httptest.NewRecorder()
		b.a.ServeHTTP(resp, httptest.NewRequest("POST", "https://owner.test"+path, nil))
		if resp.Code != 404 {
			t.Fatalf("admin handler exposed %s", path)
		}
	}
	for _, origin := range []string{"", "https://owner.test:8443", "https://public.test"} {
		req := httptest.NewRequest("POST", "https://owner.test/control/login", nil)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", origin)
		resp := httptest.NewRecorder()
		b.a.ServeHTTP(resp, req)
		if resp.Code != 403 {
			t.Fatalf("accepted wrong origin %s", origin)
		}
	}
	token := b.setup()
	b.now = time.Unix(int64(queryInt(t, b.a.v, "SELECT setup_until FROM vault.admin")), 0)
	for range 9 {
		b.post("setup", signIn{Token: token}, 403)
	}
	b.post("setup", signIn{Token: token}, 429)
}

func TestOwnerPasswordChangeRequiresFreshMFAAndReplacesSession(t *testing.T) {
	b := newOwnerBrowser(t)
	token := b.setup()
	in := signIn{Token: token, Password: "synthetic first password", Code: b.code()}
	b.post("enroll", in, 200)
	first := b.cookie
	change := signIn{Password: in.Password, NewPassword: "synthetic new password", Code: in.Code}
	b.post("password", change, 403)
	b.now = b.now.Add(30 * time.Second)
	change.Code = b.code()
	b.post("password", change, 200)
	replacement := b.cookie
	b.cookie = first
	b.post("state", nil, 401)
	b.cookie = replacement
	b.post("state", nil, 200)
	b.post("logout", nil, 200)
	b.now = b.now.Add(30 * time.Second)
	b.post("login", signIn{Password: in.Password, Code: b.code()}, 403)
	b.post("login", signIn{Password: change.NewPassword, Code: b.code()}, 200)
}

func TestOwnerAppAndPhoneLifecycleWithoutSMSData(t *testing.T) {
	b := newOwnerBrowser(t)
	ctx := context.Background()
	token := b.setup()
	b.post("enroll", signIn{Token: token, Password: "synthetic password", Code: b.code()}, 200)
	origin := map[string]string{"origin": "https://public.test"}
	b.post("settings", origin, 200)
	var link struct{ Code, Link string }
	if err := json.Unmarshal(b.post("pair", origin, 200), &link); err != nil || link.Link != PairingLink(origin["origin"], link.Code) {
		t.Fatal("invalid pairing link")
	}
	v := b.a.v
	p, err := v.PairDevice(ctx, link.Code, "Synthetic phone", 90)
	if err != nil {
		t.Fatal(err)
	}
	var pending struct{ Code string }
	if err := json.Unmarshal(b.post("pair", origin, 200), &pending); err != nil || pending.Code == "" {
		t.Fatal("missing second pairing code")
	}
	b.post("cancel-pairing", nil, 200)
	if _, err := v.PairDevice(ctx, pending.Code, "Another phone", 90); err == nil {
		t.Fatal("cancelled pairing code accepted")
	}
	seedSIM(t, v, ownerID, p.DeviceID, "sim-one")
	b.post("rename", map[string]string{"id": p.DeviceID, "name": "Office"}, 200)
	if err := v.UpsertMessages(ctx, ownerID, p.DeviceID, []Message{{
		MessageID: "synthetic", DeviceID: p.DeviceID, SIMID: "sim-one", ConversationID: "private-conversation",
		AddressOriginal: "+15550000001", Direction: "incoming", OccurredAt: time.Now(), Body: "private content", Source: "provider",
	}}); err != nil {
		t.Fatal(err)
	}
	app := appPolicy{Name: "Inventory", Grants: []string{"metadata"}}
	b.post("save-app", app, 400)
	app.Scope = []AccessTarget{{DeviceID: p.DeviceID, SIMID: "other"}}
	b.post("save-app", app, 400)
	app.Scope[0].SIMID = "sim-one"
	var issued struct{ Token string }
	if err := json.Unmarshal(b.post("save-app", app, 200), &issued); err != nil {
		t.Fatal(err)
	}
	id, _, ok := parseAPIKey(issued.Token)
	if !ok {
		t.Fatal("invalid API key")
	}
	app.KeyID, app.Grants = id, []string{"contacts_write"}
	b.post("save-app", app, 400)
	app.Grants = []string{"contacts", "contacts_write"}
	b.post("save-app", app, 200)
	app.KeyID, app.Grants, app.MaxPerHour = id, []string{"send"}, 3
	b.post("save-app", app, 200)
	var rotated struct{ Token string }
	if err := json.Unmarshal(b.post("rotate", map[string]string{"id": id}, 200), &rotated); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := authenticateAPIKey(ctx, v, issued.Token, b.now); err != nil || ok {
		t.Fatal("old secret still valid")
	}
	if key, ok, err := authenticateAPIKey(ctx, v, rotated.Token, b.now); err != nil || !ok || !key.HasGrant("send") || key.HasGrant("metadata") {
		t.Fatal("new secret has incorrect permissions")
	}
	raw := b.post("state", nil, 200)
	var state overview
	if err := json.Unmarshal(raw, &state); err != nil || len(state.Apps) != 1 || state.Apps[0].MaxPerHour != 3 ||
		len(state.Apps[0].Scope) != 1 || state.Apps[0].Scope[0] != app.Scope[0] ||
		len(state.Phones) != 1 || state.Phones[0].Name != "Office" || len(state.Events) < 5 || state.ContactEdits == nil {
		t.Fatal("management view did not reflect changes")
	}
	for _, text := range []string{issued.Token, rotated.Token, p.DeviceToken, link.Code, b.secret, "+15550000001", "private content", "private-conversation"} {
		if bytes.Contains(raw, []byte(text)) {
			t.Fatal("sensitive data in the management overview")
		}
	}
	b.post("revoke-app", map[string]string{"id": id}, 200)
	if _, ok, err := authenticateAPIKey(ctx, v, rotated.Token, b.now); err != nil || ok {
		t.Fatal("revoked secret still valid")
	}
	b.post("revoke-phone", map[string]string{"id": p.DeviceID}, 200)
	if _, ok, err := authenticateDevice(ctx, v, p.DeviceToken); err != nil || ok {
		t.Fatal("revoked phone still valid")
	}
}

func TestMCPAppsToggleIsClientWideAndSurvivesRotation(t *testing.T) {
	b := newOwnerBrowser(t)
	setupToken := b.setup()
	b.post("enroll", signIn{
		Token: setupToken, Password: "synthetic owner password", Code: b.code(),
	}, 200)

	app := appPolicy{Name: "Search agent", Grants: []string{"metadata", "bodies"}, AllPhones: true}
	var first, second struct{ Token string }
	if err := json.Unmarshal(b.post("save-app", app, 200), &first); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b.post("save-app", app, 200), &second); err != nil {
		t.Fatal(err)
	}
	firstID, _, ok := parseAPIKey(first.Token)
	if !ok {
		t.Fatal("first API key was invalid")
	}

	readState := func(want bool) {
		t.Helper()
		var state struct {
			Apps []struct {
				KeyID          string `json:"key_id"`
				MCPAppsEnabled bool   `json:"mcp_apps_enabled"`
			} `json:"apps"`
		}
		if err := json.Unmarshal(b.post("state", nil, 200), &state); err != nil {
			t.Fatal(err)
		}
		if len(state.Apps) != 2 {
			t.Fatalf("got %d apps, want 2", len(state.Apps))
		}
		for _, record := range state.Apps {
			if record.MCPAppsEnabled != want {
				t.Fatalf("app %s mcp_apps_enabled=%t, want %t", record.KeyID, record.MCPAppsEnabled, want)
			}
		}
	}

	readState(false)
	b.post("set-mcp-apps", map[string]any{"id": firstID, "enabled": true}, 200)
	readState(true)

	var rotated struct{ Token string }
	if err := json.Unmarshal(b.post("rotate", map[string]string{"id": firstID}, 200), &rotated); err != nil {
		t.Fatal(err)
	}
	rotatedID, _, ok := parseAPIKey(rotated.Token)
	if !ok || rotatedID != firstID {
		t.Fatal("rotation unexpectedly changed the API key identity")
	}
	readState(true)

	b.post("set-mcp-apps", map[string]any{"id": firstID, "enabled": false}, 200)
	readState(false)
	if count := queryInt(t, b.a.v, `SELECT count(*) FROM vault.admin_events
		WHERE user_id=? AND action IN ('MCP Apps enabled','MCP Apps disabled')`, ownerID); count != 2 {
		t.Fatalf("got %d MCP Apps audit events, want 2", count)
	}

	if _, ok, err := authenticateAPIKey(b.t.Context(), b.a.v, second.Token, b.now); err != nil || !ok {
		t.Fatalf("second client key should remain valid: ok=%t err=%v", ok, err)
	}
}
