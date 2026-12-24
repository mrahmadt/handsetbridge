package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// This sink accepts only probe telemetry. It cannot issue SMS commands.
type Frame struct {
	V           int    `json:"v"`
	StreamID    string `json:"stream_id"`
	Seq         int64  `json:"seq"`
	Kind        string `json:"kind"`
	ObservedAt  int64  `json:"observed_at"`
	Count       int    `json:"count,omitempty"`
	Parts       int    `json:"parts,omitempty"`
	Fingerprint string `json:"fingerprint,omitempty"`
	State       string `json:"state,omitempty"`
	CommandID   string `json:"command_id,omitempty"`
}

var uuidPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
var hashPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

func decodeFrame(data []byte) (Frame, error) {
	var f Frame
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(&f); err != nil {
		return f, errors.New("invalid frame schema")
	}
	if d.Decode(new(any)) != io.EOF {
		return f, errors.New("trailing data")
	}
	if f.V != 1 || !uuidPattern.MatchString(f.StreamID) || f.Seq < 1 ||
		f.ObservedAt < 0 || f.Count < 0 || f.Parts < 0 || f.Parts > 255 {
		return f, errors.New("invalid frame values")
	}
	switch f.Kind {
	case "heartbeat", "provider", "incoming", "send":
	default:
		return f, errors.New("unknown event kind")
	}
	if f.Fingerprint != "" && !hashPattern.MatchString(f.Fingerprint) {
		return f, errors.New("invalid fingerprint")
	}
	if f.CommandID != "" && !uuidPattern.MatchString(f.CommandID) {
		return f, errors.New("invalid command ID")
	}
	switch f.State {
	case "", "attempting", "submitted", "delivered", "failed", "outcome-unknown":
	default:
		return f, errors.New("invalid send state")
	}
	return f, nil
}

type ledger struct {
	mu     sync.Mutex
	file   *os.File
	frames map[string][32]byte
	last   map[string]int64
	broken bool
}

func frameKey(f Frame) string { return fmt.Sprintf("%s:%d", f.StreamID, f.Seq) }

func openLedger(path string) (*ledger, error) {
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
			return nil, errors.New("receipt file must be regular and private (0600)")
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0600)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, err
	}
	if info.Size() > 0 {
		last := []byte{0}
		if _, err := file.ReadAt(last, info.Size()-1); err != nil || last[0] != '\n' {
			file.Close()
			return nil, errors.New("incomplete receipt journal; preserve it for diagnosis")
		}
	}
	l := &ledger{file: file, frames: make(map[string][32]byte), last: make(map[string]int64)}
	scan := bufio.NewScanner(file)
	scan.Buffer(make([]byte, 4096), 4096)
	for scan.Scan() {
		f, err := decodeFrame(scan.Bytes())
		if err != nil || f.Seq != l.last[f.StreamID]+1 || len(l.frames) >= 100000 {
			file.Close()
			return nil, errors.New("invalid or over-budget receipt journal; preserve it for diagnosis")
		}
		data, _ := json.Marshal(f)
		l.frames[frameKey(f)] = sha256.Sum256(data)
		l.last[f.StreamID] = f.Seq
	}
	if err := scan.Err(); err != nil {
		file.Close()
		return nil, err
	}
	return l, nil
}

func (l *ledger) commit(f Frame) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.broken {
		return errors.New("receipt persistence unavailable")
	}
	data, _ := json.Marshal(f)
	digest := sha256.Sum256(data)
	if old, exists := l.frames[frameKey(f)]; exists {
		if old != digest {
			return errors.New("sequence reused with different content")
		}
		return nil
	}
	if f.Seq != l.last[f.StreamID]+1 {
		return errors.New("non-contiguous sequence")
	}
	if len(l.frames) >= 100000 {
		return errors.New("probe receipt budget exhausted; archive this test run")
	}
	data = append(data, '\n')
	n, err := l.file.Write(data)
	if err != nil || n != len(data) {
		l.broken = true
		return errors.New("receipt write failed")
	}
	if err = l.file.Sync(); err != nil {
		l.broken = true
		return errors.New("receipt sync failed")
	}
	l.frames[frameKey(f)] = digest
	l.last[f.StreamID] = f.Seq
	return nil
}

func handler(token string, store *ledger) http.Handler {
	mux := http.NewServeMux()
	slots := make(chan struct{}, 4)
	expected := sha256.Sum256([]byte("Bearer " + token))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintln(w, `{"status":"probe-only"}`)
	})
	mux.HandleFunc("GET /probe", func(w http.ResponseWriter, r *http.Request) {
		actual := sha256.Sum256([]byte(r.Header.Get("Authorization")))
		if subtle.ConstantTimeCompare(expected[:], actual[:]) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		// Native phones do not send Origin; this probe has no browser client.
		if _, present := r.Header["Origin"]; present {
			http.Error(w, "browser origins are not supported", http.StatusForbidden)
			return
		}
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		default:
			http.Error(w, "probe connection budget exhausted", http.StatusServiceUnavailable)
			return
		}
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		c.SetReadLimit(4096)
		for {
			ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
			kind, data, err := c.Read(ctx)
			cancel()
			if err != nil {
				return
			}
			f, err := decodeFrame(data)
			if kind != websocket.MessageText || err != nil {
				c.Close(websocket.StatusPolicyViolation, "invalid telemetry frame")
				return
			}
			if err = store.commit(f); err != nil {
				log.Printf("receipt rejected: %s", err)
				c.Close(websocket.StatusPolicyViolation, "receipt not committed")
				return
			}
			ack, _ := json.Marshal(map[string]any{"v": 1, "stream_id": f.StreamID, "ack": f.Seq})
			ctx, cancel = context.WithTimeout(r.Context(), 5*time.Second)
			err = c.Write(ctx, websocket.MessageText, ack)
			cancel()
			if err != nil {
				return
			}
		}
	})
	return mux
}

func main() {
	addr := flag.String("listen", "127.0.0.1:8443", "explicit listener; loopback by default")
	cert := flag.String("cert", "", "TLS certificate file")
	key := flag.String("key", "", "TLS private key file")
	tokenFile := flag.String("token-file", "", "private file containing a disposable 32+ character token")
	receipts := flag.String("receipts", "probe-receipts.jsonl", "private metadata-only receipt journal")
	flag.Parse()
	if *cert == "" || *key == "" || *tokenFile == "" {
		log.Fatal("cert, key and token-file are required; no insecure server mode exists")
	}
	info, err := os.Stat(*tokenFile)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		log.Fatal("token-file must be a readable private regular file (0600)")
	}
	token, err := os.ReadFile(*tokenFile)
	if err != nil || len(strings.TrimSpace(string(token))) < 32 {
		log.Fatal("token-file must contain at least 32 characters")
	}
	store, err := openLedger(*receipts)
	if err != nil {
		log.Fatal(err)
	}
	defer store.file.Close()
	server := &http.Server{
		Addr: *addr, Handler: handler(strings.TrimSpace(string(token)), store),
		ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second,
		MaxHeaderBytes: 8192, TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12},
	}
	log.Printf("metadata-only probe listening on %s; no send endpoint", *addr)
	log.Fatal(server.ListenAndServeTLS(*cert, *key))
}
