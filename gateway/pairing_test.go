package gateway

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"
)

const retryRequestID = "22222222-0000-4000-8000-000000000001"

func TestPairingRetryRotatesTheSecretForTheSameDevice(t *testing.T) {
	h := newHarness(t)
	code := h.newCode()
	request := phonePairRequest{PairingCode: code, DeviceName: "Synthetic phone", HistoryDays: 30, RequestID: retryRequestID}
	response, first := h.postPair(request)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("first pairing returned %d", response.StatusCode)
	}

	response, retry := h.postPair(request)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("a retry of a lost response returned %d", response.StatusCode)
	}
	if retry.DeviceID != first.DeviceID || retry.StreamID != first.StreamID || retry.HistoryDays != 30 ||
		!retry.WindowStartAt.Equal(first.WindowStartAt) {
		t.Fatalf("a retry must describe the same device: %#v vs %#v", retry, first)
	}
	if retry.DeviceToken == first.DeviceToken {
		t.Fatal("a retry must rotate the device secret")
	}
	if devices := h.devices(); len(devices) != 1 {
		t.Fatalf("a retry created %d devices", len(devices))
	}

	if _, response, err := h.dial(first); err == nil || response == nil || response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("the superseded token must be refused, got %v %v", response, err)
	}
	phone := h.connect(retry)
	phone.hello(helloOptions{SendingEnabled: true, SIMs: []helloSIM{simKey(0)}})
}

func TestPairingRetryCannotReviveARevokedDevice(t *testing.T) {
	h := newHarness(t)
	request := phonePairRequest{PairingCode: h.newCode(), DeviceName: "Synthetic phone", HistoryDays: 30, RequestID: retryRequestID}
	response, first := h.postPair(request)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("first pairing returned %d", response.StatusCode)
	}
	if err := h.vault.RevokeDevice(h.ctx, testUser, first.DeviceID); err != nil {
		t.Fatal(err)
	}

	if response, _ := h.postPair(request); response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("a retry must not rotate a revoked device's secret, got %d", response.StatusCode)
	}
	if _, response, err := h.dial(first); err == nil || response == nil || response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("a revoked device must stay refused at the door: response=%v err=%v", response, err)
	}
}

func TestPairingRetryIsRefusedWhenItCouldCreateAnotherDevice(t *testing.T) {
	h := newHarness(t, WithPairingRateLimit(100, time.Minute))
	request := func() phonePairRequest {
		return phonePairRequest{PairingCode: h.newCode(), DeviceName: "Synthetic phone", HistoryDays: 30, RequestID: retryRequestID}
	}
	assertStatus := func(name string, request phonePairRequest, want int) {
		t.Helper()
		if response, _ := h.postPair(request); response.StatusCode != want {
			t.Fatalf("%s: got %d, want %d", name, response.StatusCode, want)
		}
	}

	differentID := request()
	assertStatus("first", differentID, http.StatusOK)
	differentID.RequestID = "22222222-0000-4000-8000-000000000002"
	assertStatus("a different request_id", differentID, http.StatusUnauthorized)

	noID := request()
	noID.RequestID = ""
	assertStatus("first without request_id", noID, http.StatusOK)
	assertStatus("a plain replay of a consumed code", noID, http.StatusUnauthorized)
	noID.RequestID = retryRequestID
	assertStatus("adding a request_id to a consumed code", noID, http.StatusUnauthorized)

	connected := request()
	connected.RequestID = "22222222-0000-4000-8000-000000000003"
	response, result := h.postPair(connected)
	if response.StatusCode != http.StatusOK {
		t.Fatal("pairing failed")
	}
	phone := h.connect(result)
	phone.hello(helloOptions{SendingEnabled: true, SIMs: []helloSIM{simKey(0)}})
	assertStatus("a retry after the device opened /phone/ws", connected, http.StatusUnauthorized)
	phone.barrier()

	malformed := request()
	malformed.RequestID = "NOT-A-UUID"
	assertStatus("malformed request_id", malformed, http.StatusBadRequest)
	malformed.RequestID = "22222222-0000-4000-8000-00000000000A"
	assertStatus("uppercase request_id", malformed, http.StatusBadRequest)
}

func TestPairingIsRateLimitedPerRemoteAddress(t *testing.T) {
	h := newHarness(t, WithPairingRateLimit(2, time.Minute))
	request := phonePairRequest{PairingCode: "handsetbridge_pair_v1.invalid", DeviceName: "Synthetic phone", HistoryDays: 30}
	for attempt := 1; attempt <= 2; attempt++ {
		if response, _ := h.postPair(request); response.StatusCode != http.StatusUnauthorized {
			t.Fatalf("attempt %d returned %d", attempt, response.StatusCode)
		}
	}
	response, _ := h.postPair(request)
	if response.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("third attempt returned %d, want 429", response.StatusCode)
	}
	seconds, err := strconv.Atoi(response.Header.Get("Retry-After"))
	if err != nil || seconds < 1 || seconds > 60 {
		t.Fatalf("Retry-After must be whole seconds within the window, got %q", response.Header.Get("Retry-After"))
	}
	// Even a valid code is refused while the address is over budget.
	valid := phonePairRequest{PairingCode: h.newCode(), DeviceName: "Synthetic phone", HistoryDays: 30}
	if response, _ := h.postPair(valid); response.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("limited address got %d", response.StatusCode)
	}
}

func TestRemoteHostTrustsForwardedForOnlyFromPrivateProxies(t *testing.T) {
	for _, tc := range []struct {
		name, peer, forwarded, want string
	}{
		{"direct public client ignores the header", "203.0.113.5:4000", "198.51.100.7", "203.0.113.5"},
		{"bundled proxy on a private network", "172.18.0.3:5555", "198.51.100.7", "198.51.100.7"},
		{"appending proxy: rightmost entry wins", "127.0.0.1:5555", "192.0.2.66, 198.51.100.7", "198.51.100.7"},
		{"private peer without a header", "10.0.0.2:5555", "", "10.0.0.2"},
		{"malformed header falls back to the peer", "10.0.0.2:5555", "not-an-ip", "10.0.0.2"},
		{"IPv6 clients share a /64 budget", "[::1]:5555", "2001:db8:1:2::5", "2001:db8:1:2::/64"},
		{"direct IPv6 peer", "[2001:db8:1:2::6]:4000", "", "2001:db8:1:2::/64"},
		{"IPv4-mapped peer", "[::ffff:203.0.113.5]:4000", "198.51.100.7", "203.0.113.5"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/phone/pair", nil)
			r.RemoteAddr = tc.peer
			if tc.forwarded != "" {
				r.Header.Set("X-Forwarded-For", tc.forwarded)
			}
			if got := remoteHost(r); got != tc.want {
				t.Fatalf("remoteHost = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestAddressLimiterSlidesAndTracksHostsSeparately(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	limiter := newAddressLimiter(2, time.Minute)
	limiter.now = func() time.Time { return now }

	for range 2 {
		if ok, _ := limiter.allow("192.0.2.1"); !ok {
			t.Fatal("attempts within the budget must be allowed")
		}
	}
	now = now.Add(20 * time.Second)
	ok, retryAfter := limiter.allow("192.0.2.1")
	if ok || retryAfter != 40*time.Second {
		t.Fatalf("expected a refusal with 40s left, got %t %s", ok, retryAfter)
	}
	if ok, _ := limiter.allow("192.0.2.2"); !ok {
		t.Fatal("another address has its own budget")
	}
	now = now.Add(41 * time.Second)
	if ok, _ := limiter.allow("192.0.2.1"); !ok {
		t.Fatal("the window must slide")
	}
	if ok, _ := (*addressLimiter)(nil).allow("192.0.2.1"); !ok {
		t.Fatal("a nil limiter allows everything")
	}
}
