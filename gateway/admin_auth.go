package gateway

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"errors"
	"net/http"
	"time"
	"unicode/utf8"

	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
	"golang.org/x/crypto/bcrypt"
)

const (
	ownerID        = "local-user"
	sessionCookie  = "__Host-handsetbridge"
	sessionMaxAge  = 30 * time.Minute
	adminSetupLife = 15 * time.Minute
)

type adminProblem string

func (e adminProblem) Error() string { return string(e) }

const (
	denied         = adminProblem("Check your credentials and use a fresh authenticator code.")
	sessionExpired = adminProblem("Sign in to manage this gateway.")
	setupInvalid   = adminProblem("Invalid or expired setup token. Generate a new token on the gateway.")
)

func tokenHash(token string) []byte {
	hash := sha256.Sum256([]byte(token))
	return hash[:]
}

var ErrAdminEnrolled = errors.New("admin already enrolled; --reset-mfa invalidates the password, MFA and current session")

// StartAdminSetup requires operator access to the vault. There is no web route
// for resetting the second factor or taking ownership of a new installation.
func (v *Vault) StartAdminSetup(ctx context.Context, reset bool, origin string) (string, error) {
	if origin != "" {
		normalized, err := NormalizeOrigin(origin)
		if err != nil {
			return "", err
		}
		origin = normalized
	}
	key, err := totp.Generate(totp.GenerateOpts{Issuer: "HandsetBridge", AccountName: "owner"})
	if err != nil {
		return "", err
	}
	token := rand.Text()
	v.mu.Lock()
	defer v.mu.Unlock()
	result, err := v.conn.ExecContext(ctx, `INSERT INTO vault.admin(user_id,setup_hash,setup_until,otp_uri,origin)
		VALUES(?,?,?,?,?) ON CONFLICT(user_id) DO UPDATE SET
		setup_hash=excluded.setup_hash,setup_until=excluded.setup_until,otp_uri=excluded.otp_uri,
		origin=coalesce(nullif(excluded.origin,''),admin.origin),
		last_step=-1,password_hash=NULL,session_hash=NULL,session_until=NULL
		WHERE admin.password_hash IS NULL OR ?`, ownerID, tokenHash(token), time.Now().Add(adminSetupLife).Unix(), key.String(), origin, reset)
	if err != nil {
		return "", err
	}
	if n, err := result.RowsAffected(); err != nil {
		return "", err
	} else if n == 0 {
		return "", ErrAdminEnrolled
	}
	return token, nil
}

type signIn struct {
	Token       string `json:"token"`
	Password    string `json:"password"`
	Code        string `json:"code"`
	NewPassword string `json:"new_password"`
}

func (a *Admin) enrollment(ctx context.Context, token string) (*otp.Key, error) {
	a.v.mu.Lock()
	defer a.v.mu.Unlock()
	var uri string
	err := a.v.conn.QueryRowContext(ctx, `SELECT otp_uri FROM vault.admin
		WHERE user_id=? AND setup_hash=? AND setup_until>? AND password_hash IS NULL`,
		ownerID, tokenHash(token), a.now().Unix()).Scan(&uri)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, setupInvalid
	}
	if err != nil {
		return nil, err
	}
	return otp.NewKeyFromURL(uri)
}

func validStep(secret, code string, now time.Time) (int64, bool) {
	if len(code) != 6 {
		return 0, false
	}
	for _, offset := range []int64{0, -1, 1} {
		step := now.Unix()/30 + offset
		valid, err := totp.ValidateCustom(code, secret, time.Unix(step*30, 0), totp.ValidateOpts{
			Period: 30, Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1,
		})
		if err == nil && valid {
			return step, true
		}
	}
	return 0, false
}

func adminPassword(raw string) ([]byte, error) {
	if utf8.RuneCountInString(raw) < 12 || len(raw) > 72 {
		return nil, adminProblem("Use at least 12 characters and at most 72 bytes for the password.")
	}
	return bcrypt.GenerateFromPassword([]byte(raw), 12)
}

func (a *Admin) authenticate(ctx context.Context, action string, in signIn) (string, error) {
	var key *otp.Key
	var old, hash []byte
	var err error
	if action == "enroll" {
		key, err = a.enrollment(ctx, in.Token)
		if err != nil {
			return "", err
		}
		hash, err = adminPassword(in.Password)
	} else {
		var uri string
		a.v.mu.Lock()
		err = a.v.conn.QueryRowContext(ctx, `SELECT password_hash, otp_uri FROM vault.admin
			WHERE user_id=? AND password_hash IS NOT NULL`, ownerID).Scan(&old, &uri)
		a.v.mu.Unlock()
		if errors.Is(err, sql.ErrNoRows) {
			return "", denied
		}
		if err != nil {
			return "", err
		}
		if len(in.Password) > 72 || bcrypt.CompareHashAndPassword(old, []byte(in.Password)) != nil {
			return "", denied
		}
		key, err = otp.NewKeyFromURL(uri)
		hash = old
		if err == nil && action == "password" {
			hash, err = adminPassword(in.NewPassword)
		}
	}
	if err != nil {
		return "", err
	}
	now := a.now()
	step, ok := validStep(key.Secret(), in.Code, now)
	if !ok {
		return "", denied
	}
	token := rand.Text()
	// Consume the step and replace the sole owner session atomically. Re-check
	// the factors in case setup, recovery or another login raced verification.
	a.v.mu.Lock()
	defer a.v.mu.Unlock()
	result, err := a.v.conn.ExecContext(ctx, `UPDATE vault.admin SET
		password_hash=?,last_step=?,session_hash=?,session_until=?,setup_hash=NULL,setup_until=NULL
		WHERE user_id=? AND otp_uri=? AND last_step<? AND
		((? AND password_hash IS NULL AND setup_hash=? AND setup_until>?) OR
		(NOT ? AND password_hash=? AND setup_hash IS NULL))`,
		hash, step, tokenHash(token), now.Add(sessionMaxAge).Unix(), ownerID, key.String(), step,
		action == "enroll", tokenHash(in.Token), now.Unix(), action == "enroll", old)
	if err != nil {
		return "", err
	}
	if n, err := result.RowsAffected(); err != nil {
		return "", err
	} else if n != 1 {
		return "", denied
	}
	return token, nil
}

func (a *Admin) session(r *http.Request, logout bool) error {
	cookie, err := r.Cookie(sessionCookie)
	if err != nil || cookie.Value == "" {
		return sessionExpired
	}
	a.v.mu.Lock()
	defer a.v.mu.Unlock()
	query := `SELECT 1 FROM vault.admin WHERE user_id=? AND session_hash=? AND session_until>?`
	if logout {
		query = `UPDATE vault.admin SET session_hash=NULL, session_until=NULL
			WHERE user_id=? AND session_hash=? AND session_until>? RETURNING 1`
	}
	var valid int
	err = a.v.conn.QueryRowContext(r.Context(), query, ownerID, tokenHash(cookie.Value), a.now().Unix()).Scan(&valid)
	if errors.Is(err, sql.ErrNoRows) {
		return sessionExpired
	}
	return err
}

func setSession(w http.ResponseWriter, token string) {
	age := int(sessionMaxAge.Seconds())
	if token == "" {
		age = -1
	}
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: token, Path: "/", Secure: true, HttpOnly: true,
		SameSite: http.SameSiteStrictMode, MaxAge: age,
	})
}
