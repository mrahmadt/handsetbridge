package gateway

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type webhookResolver func(context.Context, string, string) ([]netip.Addr, error)

var webhookLookup = net.DefaultResolver.LookupNetIP
var webhookGlobalIPv6 = netip.MustParsePrefix("2000::/3")

// IsGlobalUnicast also covers documentation, shared, and special-use networks.
var webhookReserved = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("168.63.129.16/32"), netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"), netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("2001::/23"), netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"), netip.MustParsePrefix("3fff::/20"),
	netip.MustParsePrefix("fd00:ec2::254/128"),
}

const webhookBlocked = adminProblem("The destination is not permitted. For private HTTPS, approve the exact private IP address.")
const webhookDNS = adminProblem("The gateway could not resolve the receiver hostname.")

func resolveWebhook(ctx context.Context, raw, privateIP string, lookup webhookResolver) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || len(raw) > 2048 || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		strings.Contains(raw, "#") || strings.ContainsAny(u.Host, "%\\") || strings.HasSuffix(u.Host, ":") {
		return "", adminProblem("Enter an HTTPS URL without login details or a fragment.")
	}
	port := u.Port()
	if port == "" {
		port = "443"
	}
	if p, err := strconv.ParseUint(port, 10, 16); err != nil || p == 0 {
		return "", adminProblem("Use a valid HTTPS port.")
	}
	var approved netip.Addr
	if privateIP != "" {
		approved, err = netip.ParseAddr(privateIP)
		if err != nil || !approved.IsPrivate() || approved.Zone() != "" || approved.Is4In6() {
			return "", webhookBlocked
		}
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || host == "metadata.google.internal" {
		return "", webhookBlocked
	}
	var addresses []netip.Addr
	if ip, err := netip.ParseAddr(u.Hostname()); err == nil {
		addresses = []netip.Addr{ip}
	} else {
		addresses, err = lookup(ctx, "ip", u.Hostname())
		if err != nil || len(addresses) == 0 {
			return "", webhookDNS
		}
	}
	for _, ip := range addresses {
		ip = ip.Unmap()
		if !ip.IsGlobalUnicast() || ip.Zone() != "" || (approved.IsValid() || ip.IsPrivate()) && ip != approved {
			return "", webhookBlocked
		}
		if ip.Is6() && !ip.IsPrivate() && !webhookGlobalIPv6.Contains(ip) {
			return "", webhookBlocked
		}
		for _, prefix := range webhookReserved {
			if prefix.Contains(ip) {
				return "", webhookBlocked
			}
		}
	}
	return net.JoinHostPort(addresses[0].Unmap().String(), port), nil
}

type webhookEvent struct {
	SchemaVersion string          `json:"schema_version"`
	EventID       string          `json:"event_id"`
	DeliveryID    string          `json:"delivery_id"`
	Type          string          `json:"type"`
	UserID        string          `json:"user_id"`
	DeviceID      string          `json:"device_id,omitempty"`
	SIMID         *string         `json:"sim_id"`
	OccurredAt    string          `json:"occurred_at"`
	RecordedAt    string          `json:"recorded_at"`
	Delayed       bool            `json:"delayed"`
	Data          json.RawMessage `json:"data"`
}

type webhookJob struct {
	webhookConfig
	event    webhookEvent
	secret   string
	attempts int
}

type webhookResult struct {
	message    string
	retry      bool
	accepted   bool
	retryAfter time.Duration
}

func (job webhookJob) post(ctx context.Context, transport http.RoundTripper) webhookResult {
	id, err := randomUUID()
	if err != nil {
		return webhookResult{message: "Could not create delivery ID", retry: true}
	}
	job.event.DeliveryID = id
	raw, err := json.Marshal(job.event)
	if err != nil {
		return webhookResult{message: "Invalid event"}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, job.URL, bytes.NewReader(raw))
	if err != nil {
		return webhookResult{message: "Invalid receiver URL"}
	}
	stamp := strconv.FormatInt(time.Now().Unix(), 10)
	mac := hmac.New(sha256.New, []byte(job.secret))
	mac.Write([]byte(stamp + "."))
	mac.Write(raw)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("HandsetBridge-Timestamp", stamp)
	req.Header.Set("HandsetBridge-Key-Id", job.KeyID)
	req.Header.Set("HandsetBridge-Event-Id", job.event.EventID)
	req.Header.Set("HandsetBridge-Signature", "v1="+hex.EncodeToString(mac.Sum(nil)))
	// A single round trip: receiver redirects must never get the signed payload.
	resp, err := transport.RoundTrip(req)
	if err != nil {
		return webhookResult{message: "Connection or TLS error", retry: true}
	}
	resp.Body.Close()
	code := resp.StatusCode
	result := webhookResult{message: "HTTP " + strconv.Itoa(code), accepted: code >= 200 && code < 300,
		retry: code == 408 || code == 429 || code >= 500 && code < 600}
	if raw := resp.Header.Get("Retry-After"); raw != "" {
		if s, err := strconv.ParseUint(raw, 10, 32); err == nil {
			result.retryAfter = time.Duration(s) * time.Second
		} else if until, err := http.ParseTime(raw); err == nil {
			result.retryAfter = time.Until(until)
		}
	}
	return result
}

func webhookTransport(address string) *http.Transport {
	// Keep the original URL hostname for Host, SNI and TLS verification. Dial
	// only the checked IP, with no second DNS lookup or environment proxy.
	return &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, address)
		},
		TLSClientConfig:   &tls.Config{MinVersion: tls.VersionTLS12},
		DisableKeepAlives: true, DisableCompression: true, MaxResponseHeaderBytes: 16 << 10,
	}
}

func (v *Vault) deliverWebhook(ctx context.Context, job webhookJob) (webhookResult, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	address, err := resolveWebhook(ctx, job.URL, job.PrivateIP, webhookLookup)
	if err != nil {
		return webhookResult{message: "Destination unavailable", retry: errors.Is(err, webhookDNS)}, nil
	}
	allowed, err := v.webhookAllowed(ctx, job)
	if err != nil || !allowed {
		return webhookResult{message: "Access ended"}, err
	}
	return job.post(ctx, webhookTransport(address)), nil
}
