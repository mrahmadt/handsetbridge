package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

const testToken = "synthetic-test-credential-not-for-real-use"
const testStream = "df5db0b4-4750-4e98-ab45-4fd8e64f906c"

func testFrame(seq int64) Frame {
	return Frame{V: 1, StreamID: testStream, Seq: seq, Kind: "heartbeat", ObservedAt: 1234}
}

func dial(t *testing.T, s *httptest.Server, token string) *websocket.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, strings.Replace(s.URL, "https:", "wss:", 1)+"/probe",
		&websocket.DialOptions{HTTPClient: s.Client(), HTTPHeader: http.Header{"Authorization": {"Bearer " + token}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.CloseNow() })
	return c
}

func exchange(t *testing.T, c *websocket.Conn, f Frame) int64 {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	data, _ := json.Marshal(f)
	if err := c.Write(ctx, websocket.MessageText, data); err != nil {
		t.Fatal(err)
	}
	_, data, err := c.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var ack struct {
		Ack      int64  `json:"ack"`
		StreamID string `json:"stream_id"`
	}
	if err = json.Unmarshal(data, &ack); err != nil || ack.StreamID != f.StreamID {
		t.Fatalf("invalid acknowledgement: %s (%v)", data, err)
	}
	return ack.Ack
}

func TestDurableAckReplayAndRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "receipts.jsonl")
	store, err := openLedger(path)
	if err != nil {
		t.Fatal(err)
	}
	s := httptest.NewTLSServer(handler(testToken, store))
	if ack := exchange(t, dial(t, s, testToken), testFrame(1)); ack != 1 {
		t.Fatalf("ack = %d", ack)
	}
	if ack := exchange(t, dial(t, s, testToken), testFrame(1)); ack != 1 {
		t.Fatalf("duplicate ack = %d", ack)
	}
	s.Close()
	if err := store.file.Close(); err != nil {
		t.Fatal(err)
	}
	recovered, err := openLedger(path)
	if err != nil {
		t.Fatal(err)
	}
	defer recovered.file.Close()
	if len(recovered.frames) != 1 {
		t.Fatal("duplicate persisted")
	}
	s2 := httptest.NewTLSServer(handler(testToken, recovered))
	defer s2.Close()
	if ack := exchange(t, dial(t, s2, testToken), testFrame(2)); ack != 2 {
		t.Fatal("did not resume recovered stream")
	}
}

func TestAuthenticationAndOrigin(t *testing.T) {
	store, err := openLedger(filepath.Join(t.TempDir(), "receipts.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.file.Close()
	s := httptest.NewTLSServer(handler(testToken, store))
	defer s.Close()
	for _, tc := range []struct {
		token, origin string
		status        int
	}{
		{"", "", 401}, {"wrong", "", 401}, {testToken, "https://evil.invalid", 403},
	} {
		req, _ := http.NewRequest(http.MethodGet, s.URL+"/probe", nil)
		req.Header.Set("Authorization", "Bearer "+tc.token)
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		res, err := s.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != tc.status {
			t.Fatalf("got %d, want %d", res.StatusCode, tc.status)
		}
	}
}

func TestIncompleteJournalFailsClosed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "partial.jsonl")
	data, _ := json.Marshal(testFrame(1))
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if store, err := openLedger(path); err == nil {
		store.file.Close()
		t.Fatal("incomplete journal was accepted")
	}
}

func TestInvalidFramesAndPersistenceFailureNeverAck(t *testing.T) {
	for _, scenario := range []string{"gap", "mutation", "body", "oversize", "closed-disk"} {
		t.Run(scenario, func(t *testing.T) {
			store, err := openLedger(filepath.Join(t.TempDir(), "receipts.jsonl"))
			if err != nil {
				t.Fatal(err)
			}

			defer store.file.Close()
			s := httptest.NewTLSServer(handler(testToken, store))
			defer s.Close()
			c := dial(t, s, testToken)
			f := testFrame(1)
			switch scenario {
			case "gap":
				f.Seq = 2
			case "mutation":
				exchange(t, c, f)
				f.ObservedAt++
			case "closed-disk":
				store.file.Close()
			}
			data, _ := json.Marshal(f)
			if scenario == "body" {
				data = append(data[:len(data)-1], []byte(`,"body":"must not be accepted"}`)...)
			}
			if scenario == "oversize" {
				data = []byte(strings.Repeat("x", 5000))
			}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if err := c.Write(ctx, websocket.MessageText, data); err != nil {
				t.Fatal(err)
			}
			_, _, err = c.Read(ctx)
			if err == nil {
				t.Fatal("invalid or unpersisted frame was acknowledged")
			}
		})
	}
}
