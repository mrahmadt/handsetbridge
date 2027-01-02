package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"
)

type PairingResult struct {
	DeviceID      string    `json:"device_id"`
	DeviceToken   string    `json:"device_token"`
	StreamID      string    `json:"stream_id"`
	HistoryDays   int       `json:"history_days"`
	WindowStartAt time.Time `json:"window_start"`
}

type PhoneFrame struct {
	Version  int          `json:"v"`
	Type     string       `json:"type"`
	StreamID string       `json:"stream_id"`
	Sequence int64        `json:"seq"`
	EventID  string       `json:"event_id"`
	Message  PhoneMessage `json:"message"`
}

type PhoneMessage struct {
	MessageKey      string    `json:"message_key"`
	SIMID           string    `json:"sim_id"`
	AddressOriginal string    `json:"address_original"`
	Direction       string    `json:"direction"`
	OccurredAt      time.Time `json:"occurred_at"`
	Read            bool      `json:"read"`
	Body            string    `json:"body"`
	// Channel may be "sms" and is usually omitted, so SMS frames re-marshal to
	// the same replay digest.
	Channel string `json:"channel,omitempty"`
}

type PhoneRepository interface {
	CreatePairingCode(context.Context, string, time.Time) (string, error)
	PairDeviceRequest(context.Context, string, string, int, string) (PairingResult, error)
	DeviceCredentialRepository
	phoneSession
}

type phonePairRequest struct {
	PairingCode string `json:"pairing_code"`
	DeviceName  string `json:"device_name"`
	HistoryDays int    `json:"history_days"`
	RequestID   string `json:"request_id,omitempty"`
}

type helloLimits struct {
	MaxSendsPerHour int `json:"max_sends_per_hour"`
}

type helloAckFrame struct {
	Version     int              `json:"v"`
	Type        string           `json:"type"`
	StreamID    string           `json:"stream_id"`
	Ack         int64            `json:"ack"`
	ServerTime  time.Time        `json:"server_time"`
	WindowStart time.Time        `json:"window_start"`
	SIMs        []helloAckSIM    `json:"sims"`
	Limits      helloLimits      `json:"limits"`
	Features    helloAckFeatures `json:"features"`
}

type ackFrame struct {
	Version  int    `json:"v"`
	Type     string `json:"type"`
	StreamID string `json:"stream_id"`
	Ack      int64  `json:"ack"`
}

type commandFrame struct {
	Version       int       `json:"v"`
	Type          string    `json:"type"`
	CommandID     string    `json:"command_id"`
	DeliveryToken string    `json:"delivery_token"`
	SIMID         string    `json:"sim_id"`
	SIMKey        string    `json:"sim_key"`
	SIMEpoch      int       `json:"sim_epoch"`
	Recipient     string    `json:"recipient"`
	Text          string    `json:"text"`
	ExpiresAt     time.Time `json:"expires_at"`
}

type cancelFrame struct {
	Version   int    `json:"v"`
	Type      string `json:"type"`
	CommandID string `json:"command_id"`
}

type commandAckFrame struct {
	Version   int    `json:"v"`
	Type      string `json:"type"`
	CommandID string `json:"command_id"`
	EventID   string `json:"event_id"`
	State     string `json:"state"`
}

type errorFrame struct {
	Version   int    `json:"v"`
	Type      string `json:"type"`
	Code      string `json:"code"`
	Message   string `json:"message"`
	CommandID string `json:"command_id,omitempty"`
	EditID    string `json:"edit_id,omitempty"`
}

type syncCompleteFrame struct {
	Version        int       `json:"v"`
	Type           string    `json:"type"`
	ScannedThrough time.Time `json:"scanned_through"`
}

type commandReceivedFrame struct {
	Version   int    `json:"v"`
	Type      string `json:"type"`
	CommandID string `json:"command_id"`
}

type commandReportFrame struct {
	Version       int            `json:"v"`
	Type          string         `json:"type"`
	CommandID     string         `json:"command_id"`
	DeliveryToken string         `json:"delivery_token"`
	Report        deliveryReport `json:"report"`
	Reason        string         `json:"reason,omitempty"`
	Parts         []CommandPart  `json:"parts,omitempty"`
}

func marshalFrame(frame any) ([]byte, error) {
	return json.Marshal(frame)
}

// parsePhoneFrame decodes one phone frame. The envelope is read leniently to
// pick the type, then the typed body is decoded strictly so unknown fields are
// rejected.
func parsePhoneFrame(data []byte) (any, error) {
	var envelope struct {
		Version int    `json:"v"`
		Type    string `json:"type"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil || envelope.Version != 1 {
		return nil, errInvalidFrame
	}
	var err error
	switch envelope.Type {
	case "hello":
		var frame helloFrame
		err = decodeStrictBytes(data, &frame)
		return frame, frameError(err)
	case "message.upsert":
		var frame PhoneFrame
		err = decodeStrictBytes(data, &frame)
		return frame, frameError(err)
	case "sync.complete":
		var frame syncCompleteFrame
		err = decodeStrictBytes(data, &frame)
		if err == nil && frame.ScannedThrough.IsZero() {
			err = errInvalidFrame
		}
		return frame, frameError(err)
	case "contacts.snapshot":
		var frame contactsSnapshotFrame
		err = decodeStrictBytes(data, &frame)
		if err == nil {
			err = frame.validate()
		}
		return frame, frameError(err)
	case "contacts.settings":
		var frame contactsSettingsFrame
		err = decodeStrictBytes(data, &frame)
		if err == nil && frame.EditsEnabled == nil {
			err = errInvalidFrame
		}
		return frame, frameError(err)
	case "contact.edit.result":
		var frame contactEditResultFrame
		err = decodeStrictBytes(data, &frame)
		if err == nil {
			err = frame.validate()
		}
		return frame, frameError(err)
	case "command.received":
		var frame commandReceivedFrame
		err = decodeStrictBytes(data, &frame)
		if err == nil && !uuidPattern.MatchString(frame.CommandID) {
			err = errInvalidFrame
		}
		return frame, frameError(err)
	case "command.report":
		var frame commandReportFrame
		err = decodeStrictBytes(data, &frame)
		if err == nil && !uuidPattern.MatchString(frame.CommandID) {
			err = errInvalidFrame
		}
		return frame, frameError(err)
	default:
		return nil, errInvalidFrame
	}
}

func frameError(err error) error {
	if err != nil {
		return errInvalidFrame
	}
	return nil
}

func mountPhoneRoutes(mux *http.ServeMux, repo PhoneRepository, hub *phoneHub, limiter *addressLimiter) {
	mux.Handle("POST /phone/pair", limitBody(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil {
			http.Error(w, "TLS is required", http.StatusBadRequest)
			return
		}
		if len(r.Header.Values("Origin")) != 0 {
			http.Error(w, "browser origins are not supported", http.StatusForbidden)
			return
		}
		if allowed, retryAfter := limiter.allow(remoteHost(r)); !allowed {
			w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(retryAfter.Seconds()))))
			http.Error(w, "too many pairing attempts", http.StatusTooManyRequests)
			return
		}
		var input phonePairRequest
		if err := decodeStrictJSON(r, &input); err != nil ||
			input.PairingCode == "" || input.DeviceName == "" ||
			len(input.DeviceName) > 128 {
			http.Error(w, "invalid pairing request", http.StatusBadRequest)
			return
		}
		if input.HistoryDays == 0 {
			input.HistoryDays = 90
		}
		if input.HistoryDays < 1 || input.HistoryDays > 36500 {
			http.Error(w, "invalid history window", http.StatusBadRequest)
			return
		}
		result, err := repo.PairDeviceRequest(r.Context(), input.PairingCode, input.DeviceName,
			input.HistoryDays, input.RequestID)
		if err != nil {
			switch {
			case errors.Is(err, errInvalidPairingCode):
				http.Error(w, "invalid or expired pairing code", http.StatusUnauthorized)
			case errors.Is(err, errInvalidPairingRequest):
				http.Error(w, "invalid pairing request", http.StatusBadRequest)
			default:
				http.Error(w, "pairing unavailable", http.StatusServiceUnavailable)
			}
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(result)
	}), 8<<10))
	mux.Handle("GET /phone/ws", deviceAuthMiddleware(repo, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil {
			http.Error(w, "TLS is required", http.StatusBadRequest)
			return
		}
		principal, ok := devicePrincipalFromContext(r.Context())
		if !ok {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		hub.serve(w, r, principal)
	})))
}

// remoteHost is the client identity used for per-address rate limits. Behind a
// reverse proxy on a loopback or private address, such as the bundled Caddy, every
// request arrives from the proxy, so the rightmost X-Forwarded-For entry (the one
// that proxy wrote) is used instead. Public peers cannot supply the header. IPv6
// clients are grouped by /64, the smallest block a single subscriber usually gets.
func remoteHost(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	peer, err := netip.ParseAddr(host)
	if err != nil {
		return host
	}
	peer = peer.Unmap()
	client := peer
	if peer.IsLoopback() || peer.IsPrivate() {
		if values := r.Header.Values("X-Forwarded-For"); len(values) > 0 {
			entries := strings.Split(values[len(values)-1], ",")
			if forwarded, err := netip.ParseAddr(strings.TrimSpace(entries[len(entries)-1])); err == nil {
				client = forwarded.Unmap()
			}
		}
	}
	if client.Is6() {
		prefix, _ := client.WithZone("").Prefix(64)
		return prefix.String()
	}
	return client.String()
}

func decodeStrictJSON(r *http.Request, destination any) error {
	return decodeStrictReader(r.Body, destination)
}

func decodeStrictBytes(data []byte, destination any) error {
	return decodeStrictReader(bytes.NewReader(data), destination)
}

func decodeStrictReader(reader io.Reader, destination any) error {
	decoder := json.NewDecoder(reader)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		return err
	}
	if decoder.Decode(new(any)) != io.EOF {
		return errors.New("trailing JSON data")
	}
	return nil
}
