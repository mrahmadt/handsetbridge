package gateway

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
)

// AccessTarget grants a single SIM or, if SIMID is empty, the whole phone
// including messages whose SIM could not be identified.
type AccessTarget struct {
	DeviceID string `json:"device_id"`
	SIMID    string `json:"sim_id,omitempty"`
}

// A misspelled or null SIM field must not silently become whole-phone access.
func (t *AccessTarget) UnmarshalJSON(data []byte) error {
	var fields map[string]*string
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	device, sim := fields["device_id"], fields["sim_id"]
	if device == nil || len(fields) != 1 && (len(fields) != 2 || sim == nil) {
		return errors.New("invalid access target")
	}
	*t = AccessTarget{DeviceID: *device}
	if sim != nil {
		t.SIMID = *sim
	}
	return nil
}

var errAccessDenied = errors.New("forbidden")

func (key APIKeyRecord) validPolicy() bool {
	for _, t := range key.Scope {
		if t.DeviceID == "" || !cleanText(t.DeviceID, 128) || !cleanText(t.SIMID, 128) {
			return false
		}
	}
	return key.MaxPerHour >= 0
}

func (key APIKeyRecord) active(now time.Time) bool {
	return !key.Revoked && key.UserID != "" && key.ClientID != "" &&
		(key.ExpiresAt == nil || now.Before(*key.ExpiresAt))
}

// Recheck the credential under the vault lock, inside the transaction for
// writes. Only internal callers (e.g. the CLI) have no API principal.
func currentKey(ctx context.Context, q keyQueryer, userID, clientID string, grants ...string) (APIKeyRecord, error) {
	p, ok := principalFromContext(ctx)
	if !ok {
		if _, device := devicePrincipalFromContext(ctx); device {
			return APIKeyRecord{}, errAccessDenied
		}
		return APIKeyRecord{}, nil
	}
	if p.KeyID == "" || p.UserID != userID || clientID != "" && p.ClientID != clientID {
		return APIKeyRecord{}, errAccessDenied
	}
	key, err := lookupAPIKey(ctx, q, p.KeyID)
	if errors.Is(err, sql.ErrNoRows) {
		return APIKeyRecord{}, errAccessDenied
	}
	if err != nil {
		return APIKeyRecord{}, err
	}
	if !key.active(time.Now()) || key.UserID != p.UserID || key.ClientID != p.ClientID || key.SecretHash != p.secretHash {
		return APIKeyRecord{}, errAccessDenied
	}
	for _, grant := range grants {
		if !p.HasGrant(grant) || !slices.Contains(key.Grants, grant) {
			return APIKeyRecord{}, errAccessDenied
		}
	}
	return key, nil
}

type accessScope []AccessTarget

// allows reports whether the scope covers a device line. A phone's WhatsApp
// line is never implied: neither all-phones nor whole-phone access includes
// it, only a target naming its exact sim_id.
func (scope accessScope) allows(deviceID, simID string) bool {
	if isWhatsAppLine(simID) {
		return experimentalWhatsApp && slices.Contains(scope, AccessTarget{DeviceID: deviceID, SIMID: simID})
	}
	if scope == nil {
		return true
	}
	for _, target := range scope {
		if target.DeviceID == deviceID && (target.SIMID == "" || target.SIMID == simID) {
			return true
		}
	}
	return false
}

func (scope accessScope) filterDevices(devices []Device) []Device {
	if scope == nil {
		return devices
	}
	return slices.DeleteFunc(devices, func(d Device) bool {
		return !slices.ContainsFunc(scope, func(t AccessTarget) bool { return t.DeviceID == d.DeviceID })
	})
}

// Apply to both the high-water query and each page, before ordering/limiting.
// A specific SIM can never match a NULL m.sim_id. WhatsApp messages carry
// their line's sim_id, so only an exact target reaches them.
func (scope accessScope) constrainMessages(query string, args []any) (string, []any) {
	if scope == nil {
		return query + ` AND m.channel='sms'`, args
	}
	if len(scope) == 0 {
		return query + ` AND 0`, args
	}
	if !experimentalWhatsApp {
		query += ` AND m.channel='sms'`
	}
	clauses := make([]string, 0, len(scope))
	for _, target := range scope {
		args = append(args, target.DeviceID)
		if target.SIMID == "" {
			clauses = append(clauses, `(m.device_id=? AND m.channel='sms')`)
		} else {
			clauses = append(clauses, `(m.device_id=? AND m.sim_id=?)`)
			args = append(args, target.SIMID)
		}
	}
	return query + ` AND (` + strings.Join(clauses, ` OR `) + `)`, args
}
