package gateway

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"time"
)

const apiKeyPrefix = "handsetbridge_v1"

type APIKeyRecord struct {
	KeyID          string
	UserID         string
	ClientID       string
	SecretHash     [32]byte
	Grants         []string
	Scope          []AccessTarget // nil permits all phones; an empty list permits none.
	MaxPerHour     int            // Additional send limit; zero leaves only the user budget.
	ExpiresAt      *time.Time
	Revoked        bool
	MCPAppsEnabled bool
}

type APIKeyRepository interface {
	LookupAPIKey(context.Context, string) (APIKeyRecord, bool, error)
}

type Principal struct {
	KeyID          string
	UserID         string
	ClientID       string
	MCPAppsEnabled bool
	grants         map[string]struct{}
	secretHash     [32]byte
}

type DevicePrincipal struct {
	UserID   string
	DeviceID string
}

type DeviceCredential struct {
	UserID     string
	DeviceID   string
	SecretHash [32]byte
	Revoked    bool
}

type DeviceCredentialRepository interface {
	LookupDeviceCredential(context.Context, string) (DeviceCredential, bool, error)
}

func (p Principal) HasGrant(grant string) bool {
	_, ok := p.grants[grant]
	return ok
}

type principalContextKey struct{}

func principalFromContext(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(principalContextKey{}).(Principal)
	return p, ok
}

func devicePrincipalFromContext(ctx context.Context) (DevicePrincipal, bool) {
	p, ok := ctx.Value(principalContextKey{}).(DevicePrincipal)
	return p, ok
}

func NewAPIKey(userID, clientID string, grants []string, expiresAt *time.Time) (APIKeyRecord, string, error) {
	if strings.TrimSpace(userID) == "" || strings.TrimSpace(clientID) == "" {
		return APIKeyRecord{}, "", errors.New("user and client IDs are required")
	}
	keyIDBytes := make([]byte, 8)
	if _, err := rand.Read(keyIDBytes); err != nil {
		return APIKeyRecord{}, "", err
	}
	keyID := hex.EncodeToString(keyIDBytes)
	hash, token, err := newAPISecret(keyID)
	if err != nil {
		return APIKeyRecord{}, "", err
	}
	record := APIKeyRecord{
		KeyID:      keyID,
		UserID:     userID,
		ClientID:   clientID,
		SecretHash: hash,
		Grants:     append([]string(nil), grants...),
		ExpiresAt:  expiresAt,
	}
	return record, token, nil
}

func newAPISecret(keyID string) ([32]byte, string, error) {
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return [32]byte{}, "", err
	}
	return sha256.Sum256(secret), apiKeyPrefix + "." + keyID + "." + base64.RawURLEncoding.EncodeToString(secret), nil
}

func parseAPIKey(token string) (string, []byte, bool) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 || parts[0] != apiKeyPrefix || len(parts[1]) != 16 {
		return "", nil, false
	}
	if _, err := hex.DecodeString(parts[1]); err != nil {
		return "", nil, false
	}
	secret, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(secret) != 32 {
		return "", nil, false
	}
	return parts[1], secret, true
}

func authenticateAPIKey(ctx context.Context, repo APIKeyRepository, token string, now time.Time) (Principal, bool, error) {
	keyID, secret, ok := parseAPIKey(token)
	if !ok {
		return Principal{}, false, nil
	}
	record, found, err := repo.LookupAPIKey(ctx, keyID)
	if err != nil || !found {
		return Principal{}, false, err
	}
	secretHash := sha256.Sum256(secret)
	if record.KeyID != keyID || !record.active(now) ||
		subtle.ConstantTimeCompare(record.SecretHash[:], secretHash[:]) != 1 {
		return Principal{}, false, nil
	}
	grants := make(map[string]struct{}, len(record.Grants))
	for _, grant := range record.Grants {
		grants[grant] = struct{}{}
	}
	return Principal{KeyID: keyID, UserID: record.UserID, ClientID: record.ClientID,
		MCPAppsEnabled: record.MCPAppsEnabled, grants: grants, secretHash: secretHash}, true, nil
}

func apiKeyMiddleware(repo APIKeyRepository, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fields := strings.Fields(r.Header.Get("Authorization"))
		if len(fields) != 2 || !strings.EqualFold(fields[0], "Bearer") {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		principal, ok, err := authenticateAPIKey(r.Context(), repo, fields[1], time.Now())
		if err != nil {
			http.Error(w, "authentication unavailable", http.StatusServiceUnavailable)
			return
		}
		if !ok {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if len(r.Header.Values("Origin")) != 0 {
			http.Error(w, "browser origins are not supported", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), principalContextKey{}, principal)))
	})
}

func authenticateDevice(ctx context.Context, repo DeviceCredentialRepository, token string) (DevicePrincipal, bool, error) {
	deviceID, secret, ok := parseDeviceToken(token)
	if !ok {
		return DevicePrincipal{}, false, nil
	}
	record, found, err := repo.LookupDeviceCredential(ctx, deviceID)
	if err != nil || !found {
		return DevicePrincipal{}, false, err
	}
	secretHash := sha256.Sum256(secret)
	if record.Revoked || record.DeviceID != deviceID || record.UserID == "" ||
		subtle.ConstantTimeCompare(record.SecretHash[:], secretHash[:]) != 1 {
		return DevicePrincipal{}, false, nil
	}
	return DevicePrincipal{UserID: record.UserID, DeviceID: record.DeviceID}, true, nil
}

func parseDeviceToken(token string) (string, []byte, bool) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 || parts[0] != "handsetbridge_d1" || len(parts[1]) != 32 {
		return "", nil, false
	}
	if _, err := hex.DecodeString(parts[1]); err != nil {
		return "", nil, false
	}
	secret, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(secret) != 32 {
		return "", nil, false
	}
	return parts[1], secret, true
}

func deviceAuthMiddleware(repo DeviceCredentialRepository, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fields := strings.Fields(r.Header.Get("Authorization"))
		if len(fields) != 2 || !strings.EqualFold(fields[0], "Bearer") {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		principal, ok, err := authenticateDevice(r.Context(), repo, fields[1])
		if err != nil {
			http.Error(w, "authentication unavailable", http.StatusServiceUnavailable)
			return
		}
		if !ok {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if len(r.Header.Values("Origin")) != 0 {
			http.Error(w, "browser origins are not supported", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), principalContextKey{}, principal)))
	})
}
