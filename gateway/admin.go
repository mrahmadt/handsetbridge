package gateway

import (
	"bytes"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image/png"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/boombuler/barcode"
	"github.com/boombuler/barcode/qr"
)

//go:embed portal/index.html portal/portal.js portal/style.css
var portalFiles embed.FS

// Admin is a separate HTTPS handler. It never mounts the API or phone routes.
type Admin struct {
	v        *Vault
	hub      *phoneHub
	now      func() time.Time
	attempts *addressLimiter
}

func NewAdmin(v *Vault) *Admin {
	return &Admin{v: v, now: time.Now, attempts: newAddressLimiter(10, time.Minute)}
}

// WithAdminStatus connects the private view to the public handler's phone hub.
func WithAdminStatus(a *Admin) HandlerOption {
	return func(c *handlerConfig) {
		c.onHub = func(h *phoneHub) { a.hub = h }
		c.hub.seen = a.noteSeen
	}
}

func qrImage(text string) (string, error) {
	code, err := qr.Encode(text, qr.M, qr.Auto)
	if err != nil {
		return "", err
	}
	img, err := barcode.Scale(code, 384, 384)
	if err != nil {
		return "", err
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return "", err
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes()), nil
}

func (a *Admin) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Content-Security-Policy", "default-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'; script-src 'self'; style-src 'self'; img-src data:; connect-src 'self'")
	if r.TLS == nil || a.hub == nil {
		http.Error(w, "private HTTPS listener required", http.StatusServiceUnavailable)
		return
	}
	if r.Method == http.MethodGet {
		name := r.URL.Path
		switch name {
		case "/":
			name = "/index.html"
			h.Set("Content-Type", "text/html; charset=utf-8")
		case "/style.css":
			h.Set("Content-Type", "text/css; charset=utf-8")
		case "/portal.js":
			h.Set("Content-Type", "text/javascript; charset=utf-8")
		default:
			http.NotFound(w, r)
			return
		}
		data, err := portalFiles.ReadFile("portal" + name)
		if err != nil {
			http.Error(w, "portal unavailable", http.StatusInternalServerError)
			return
		}
		_, _ = w.Write(data)
		return
	}
	action, ok := strings.CutPrefix(r.URL.Path, "/control/")
	if !ok || r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	contentType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || contentType != "application/json" || len(r.Header.Values("Origin")) != 1 ||
		r.Header.Get("Origin") != "https://"+r.Host || (r.Header.Get("Sec-Fetch-Site") != "" && r.Header.Get("Sec-Fetch-Site") != "same-origin") {
		http.Error(w, "same-origin JSON required", http.StatusForbidden)
		return
	}
	h.Set("Content-Type", "application/json")
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if action == "login" || action == "enroll" || action == "setup" || action == "password" {
		if ok, _ := a.attempts.allow(ownerID); !ok {
			w.WriteHeader(http.StatusTooManyRequests)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "Too many attempts. Wait one minute and try again."})
			return
		}
	}
	out, err := a.control(w, r, action)
	if err != nil {
		var problem adminProblem
		status := http.StatusBadRequest
		switch {
		case errors.Is(err, sessionExpired):
			status, problem = http.StatusUnauthorized, sessionExpired
			setSession(w, "")
		case errors.Is(err, denied), errors.Is(err, setupInvalid):
			status, problem = http.StatusForbidden, denied
			if errors.Is(err, setupInvalid) {
				problem = setupInvalid
			}
			a.v.mu.Lock()
			_, auditErr := a.v.conn.ExecContext(r.Context(), `INSERT INTO vault.admin_events(user_id,action) VALUES(?,'Authentication rejected')`, ownerID)
			a.v.mu.Unlock()
			if auditErr != nil {
				a.hub.cfg.logger.Error("admin audit storage unavailable")
			}
		case errors.As(err, &problem):
		default:
			status, problem = http.StatusInternalServerError, "Operation failed. Refresh to check the current state."
			a.hub.cfg.logger.Error("admin operation failed", "error_type", http.StatusText(status))
		}
		w.WriteHeader(status)
		out = map[string]adminProblem{"error": problem}
	}
	if out == nil {
		out = struct{}{}
	}
	if err := json.NewEncoder(w).Encode(out); err != nil {
		a.hub.cfg.logger.Warn("admin response interrupted")
	}
}

const invalidForm = adminProblem("Check the submitted fields.")

func (a *Admin) control(w http.ResponseWriter, r *http.Request, action string) (any, error) {
	ctx := r.Context()
	if action != "login" && action != "enroll" && action != "setup" {
		if err := a.session(r, action == "logout"); err != nil {
			return nil, err
		}
	}
	switch action {
	case "setup", "enroll", "login", "password":
		var in signIn
		if decodeStrictJSON(r, &in) != nil {
			return nil, invalidForm
		}
		if action == "setup" {
			key, err := a.enrollment(ctx, in.Token)
			if err != nil {
				return nil, err
			}
			image, err := qrImage(key.String())
			return map[string]string{"qr": image, "secret": key.Secret()}, err
		}
		token, err := a.authenticate(ctx, action, in)
		if err == nil {
			setSession(w, token)
		}
		return nil, err
	case "logout":
		setSession(w, "")
		return nil, nil
	case "state":
		return a.overview(ctx)
	case "save-app":
		var app appPolicy
		if decodeStrictJSON(r, &app) != nil {
			return nil, invalidForm
		}
		token, err := a.saveApp(ctx, app)
		return map[string]string{"token": token}, err
	case "set-mcp-apps":
		var input struct {
			ID      string `json:"id"`
			Enabled *bool  `json:"enabled"`
		}
		if decodeStrictJSON(r, &input) != nil || !validAPIKeyID(input.ID) || input.Enabled == nil {
			return nil, invalidForm
		}
		return nil, a.setMCPApps(ctx, input.ID, *input.Enabled)
	case "save-webhook":
		var in webhookConfig
		if decodeStrictJSON(r, &in) != nil {
			return nil, invalidForm
		}
		secret, err := a.saveWebhook(ctx, in)
		return map[string]string{"secret": secret}, err
	case "remove-webhook", "test-webhook":
		var in struct{ ID string }
		if decodeStrictJSON(r, &in) != nil || !validAPIKeyID(in.ID) {
			return nil, invalidForm
		}
		return nil, a.manageWebhook(ctx, in.ID, action)
	case "pair", "settings":
		var input struct{ Origin string }
		if decodeStrictJSON(r, &input) != nil {
			return nil, invalidForm
		}
		origin, err := NormalizeOrigin(input.Origin)
		if err != nil || origin == "https://"+r.Host {
			return nil, adminProblem("Enter the phone-facing HTTPS origin, not the admin address. Do not include a path.")
		}
		if action == "pair" {
			return a.pair(ctx, origin)
		}
		return nil, a.updateOne(ctx, "UPDATE vault.admin SET origin=? WHERE user_id=?", origin, ownerID)
	case "cancel-pairing":
		return nil, a.cancelPairing(ctx)
	case "rename", "revoke-phone", "rotate", "revoke-app":
		var input struct{ ID, Name string }
		if decodeStrictJSON(r, &input) != nil || input.ID == "" {
			return nil, invalidForm
		}
		switch action {
		case "rename":
			name := strings.TrimSpace(input.Name)
			if name == "" || !cleanText(name, 80) {
				return nil, invalidForm
			}
			return nil, a.updateOne(ctx, `UPDATE vault.devices SET name=?
				WHERE device_id=? AND user_id=? AND sync_state!='revoked'`, name, input.ID, ownerID)
		case "revoke-phone":
			return nil, a.v.RevokeDevice(ctx, ownerID, input.ID)
		case "rotate":
			token, err := a.rotate(ctx, input.ID)
			return map[string]string{"token": token}, err
		case "revoke-app":
			return nil, a.v.RevokeAPIKey(ctx, ownerID, input.ID)
		}
	}
	return nil, adminProblem("Unknown management operation.")
}
