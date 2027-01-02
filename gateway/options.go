package gateway

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

const (
	defaultPairingAttempts = 10
	defaultPairingWindow   = time.Minute
)

// HandlerOption configures optional gateway behaviour.
type HandlerOption func(*handlerConfig)

type handlerConfig struct {
	version       string
	onHub         func(*phoneHub)
	hub           hubConfig
	pairAttempts  int
	pairingWindow time.Duration
	contacts      ContactRepository
	contactEdits  ContactEditRepository
	maxEdits      int
}

func defaultHandlerConfig() handlerConfig {
	return handlerConfig{
		version: "dev", hub: defaultHubConfig(), pairAttempts: defaultPairingAttempts,
		pairingWindow: defaultPairingWindow, maxEdits: defaultMaxContactEditsPerHour,
	}
}

// WithContacts serves the contact tools, names on message results and sends
// by contact name. Without it those features are absent.
func WithContacts(contacts ContactRepository) HandlerOption {
	return func(c *handlerConfig) { c.contacts = contacts }
}

// WithContactEdits serves the tools that change or add contacts on a phone.
// It needs WithContacts; without both, the tools are absent.
func WithContactEdits(edits ContactEditRepository) HandlerOption {
	return func(c *handlerConfig) { c.contactEdits = edits }
}

// WithMaxContactEditsPerHour sets the per-user hourly contact edit budget.
// Values below one are ignored.
func WithMaxContactEditsPerHour(limit int) HandlerOption {
	return func(c *handlerConfig) {
		if limit >= 1 {
			c.maxEdits = limit
		}
	}
}

// WithVersion reports the same build version during MCP initialization as the CLI.
func WithVersion(version string) HandlerOption {
	return func(c *handlerConfig) { c.version = version }
}

// WithMaxSendsPerHour sets the per-user hourly send budget. Values below one
// are ignored; unlimited sending is not supported.
func WithMaxSendsPerHour(limit int) HandlerOption {
	return func(c *handlerConfig) {
		if limit >= 1 {
			c.hub.maxSendsPerHour = limit
		}
	}
}

// WithLogger sets the operational logger. It receives identifiers only, never
// secrets, message text or recipients.
func WithLogger(logger *slog.Logger) HandlerOption {
	return func(c *handlerConfig) {
		if logger != nil {
			c.hub.logger = logger
		}
	}
}

// WithBaseContext closes live phone sockets when ctx ends.
func WithBaseContext(ctx context.Context) HandlerOption {
	return func(c *handlerConfig) { c.hub.baseCtx = ctx }
}

// WithPairingRateLimit bounds pairing attempts per remote address.
func WithPairingRateLimit(attempts int, window time.Duration) HandlerOption {
	return func(c *handlerConfig) {
		if attempts >= 1 && window > 0 {
			c.pairAttempts, c.pairingWindow = attempts, window
		}
	}
}

func withSocketTiming(ping, pong, revocation time.Duration) HandlerOption {
	return func(c *handlerConfig) {
		c.hub.pingInterval, c.hub.pongTimeout, c.hub.revocationInterval = ping, pong, revocation
	}
}

// addressLimiter is a sliding-window attempt limiter keyed by remote host.
type addressLimiter struct {
	mu       sync.Mutex
	attempts int
	window   time.Duration
	now      func() time.Time
	hits     map[string][]time.Time
	pruned   time.Time
}

func newAddressLimiter(attempts int, window time.Duration) *addressLimiter {
	return &addressLimiter{attempts: attempts, window: window, now: time.Now, hits: make(map[string][]time.Time)}
}

// allow records an attempt and reports whether it is within budget. When it is
// not, retryAfter is how long until the oldest counted attempt leaves the window.
func (l *addressLimiter) allow(host string) (bool, time.Duration) {
	if l == nil {
		return true, 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	cutoff := now.Add(-l.window)
	if now.Sub(l.pruned) >= l.window {
		for key, times := range l.hits {
			if len(times) == 0 || !times[len(times)-1].After(cutoff) {
				delete(l.hits, key)
			}
		}
		l.pruned = now
	}
	times := l.hits[host]
	keep := 0
	for keep < len(times) && !times[keep].After(cutoff) {
		keep++
	}
	times = times[keep:]
	if len(times) >= l.attempts {
		l.hits[host] = times
		return false, max(times[0].Add(l.window).Sub(now), time.Second)
	}
	l.hits[host] = append(times, now)
	return true, 0
}
