package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"handsetbridge.local/gateway"
)

func TestHealthcheckProbesOnlyLoopbackAndFailsOnErrorStatus(t *testing.T) {
	healthy := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			w.WriteHeader(http.StatusOK)
			return
		}
		http.Redirect(w, r, "/login", http.StatusSeeOther)
	}))
	defer healthy.Close()
	failing := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer failing.Close()

	var out bytes.Buffer
	for _, target := range []string{healthy.URL + "/healthz", healthy.URL + "/"} {
		if err := run([]string{"healthcheck", "--url", target}, &out, &out); err != nil {
			t.Fatalf("%s: %v", target, err)
		}
	}
	for _, target := range []string{failing.URL + "/healthz", "https://192.0.2.1/healthz", "file:///etc/passwd"} {
		if err := run([]string{"healthcheck", "--url", target, "--timeout", "1s"}, &out, &out); err == nil {
			t.Fatalf("%s: want an error", target)
		}
	}
}

func TestHelpAndVersionPrintUsageAndSucceed(t *testing.T) {
	var stdout, stderr bytes.Buffer
	for _, args := range [][]string{{"--help"}, {"-h"}, {"help"}} {
		stdout.Reset()
		if err := run(args, &stdout, &stderr); err != nil || !strings.Contains(stdout.String(), "create-pairing-code") {
			t.Fatalf("%v: err=%v output=%q", args, err, stdout.String())
		}
	}
	stdout.Reset()
	if err := run([]string{"create-api-key", "--help"}, &stdout, &stderr); err != nil ||
		!strings.Contains(stdout.String(), "create-api-key") || !strings.Contains(stdout.String(), "-grants") {
		t.Fatalf("subcommand help: err=%v output=%q", err, stdout.String())
	}
	stdout.Reset()
	if err := run([]string{"serve", "-h"}, &stdout, &stderr); err != nil || !strings.Contains(stdout.String(), "-admin-listen") {
		t.Fatalf("serve help: err=%v output=%q", err, stdout.String())
	}
	stdout.Reset()
	if err := run([]string{"version"}, &stdout, &stderr); err != nil || strings.TrimSpace(stdout.String()) != "handsetbridge-gateway "+version {
		t.Fatalf("version: err=%v output=%q", err, stdout.String())
	}
	if err := run([]string{"init", "--no-such-flag"}, &stdout, &stderr); err == nil {
		t.Fatal("unknown flags must still fail")
	}
}

func TestParseGrants(t *testing.T) {
	grants, err := parseGrants("metadata, bodies,send")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(grants, []string{"metadata", "bodies", "send"}) {
		t.Fatalf("unexpected grants: %#v", grants)
	}
	for _, invalid := range []string{"", "metadata,metadata", "admin", "send,"} {
		if _, err := parseGrants(invalid); err == nil {
			t.Fatalf("invalid grant list %q was accepted", invalid)
		}
	}
}

func TestBackupRestoreCLIRequiresFreshDestinations(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "gateway.db")
	key := filepath.Join(dir, "db.key")
	snapshot := filepath.Join(dir, "snapshot")
	restored := filepath.Join(dir, "restored.db")
	var output bytes.Buffer
	for _, args := range [][]string{
		{"init", "--db", db, "--key-file", key},
		{"backup", "--db", db, "--key-file", key, "--snapshot", snapshot},
		{"restore", "--db", restored, "--key-file", key, "--snapshot", snapshot},
	} {
		if err := run(args, &output, &output); err != nil {
			t.Fatalf("%s failed: %v", args[0], err)
		}
	}
	if !strings.Contains(output.String(), "Snapshot credentials revoked") {
		t.Fatal("restore did not explain its authority reset")
	}
	before, err := os.ReadFile(restored)
	if err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"restore", "--db", restored, "--key-file", key, "--snapshot", snapshot}, &output, &output); err == nil {
		t.Fatal("CLI restore overwrote an existing database")
	}
	after, err := os.ReadFile(restored)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("rejected restore modified its destination: %v", err)
	}
}

func TestOperatorCLIManagesKeysDevicesAndPairingLinks(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "gateway.db")
	key := filepath.Join(dir, "db.key")
	base := []string{"--db", db, "--key-file", key}
	invoke := func(command string, extra ...string) string {
		t.Helper()
		var stdout, stderr bytes.Buffer
		args := append(append([]string{command}, base...), extra...)
		if err := run(args, &stdout, &stderr); err != nil {
			t.Fatalf("%s failed: %v", command, err)
		}
		return stdout.String()
	}
	if err := run([]string{"init", "--db", db, "--key-file", key}, &bytes.Buffer{}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}

	created := invoke("create-api-key", "--client-name", "cli-test", "--grants", "metadata,bodies,send")
	keyID := regexp.MustCompile(`Key ID: (\S+)`).FindStringSubmatch(created)
	if keyID == nil {
		t.Fatalf("create-api-key did not print a key ID: %q", created)
	}

	pairing := invoke("create-pairing-code", "--origin", "https://localhost:8443/")
	code := regexp.MustCompile(`Pairing code \(shown once\): (\S+)`).FindStringSubmatch(pairing)
	link := regexp.MustCompile(`Pairing link: (\S+)`).FindStringSubmatch(pairing)
	if code == nil || link == nil {
		t.Fatalf("pairing output lacks the code or link: %q", pairing)
	}
	parsed, err := url.Parse(link[1])
	if err != nil || parsed.Scheme != "handsetbridge" || parsed.Host != "pair" ||
		parsed.Query().Get("origin") != "https://localhost:8443" || parsed.Query().Get("code") != code[1] {
		t.Fatalf("unexpected pairing link %q (%v)", link[1], err)
	}
	if strings.Contains(invoke("create-pairing-code"), "Pairing link") {
		t.Fatal("a link is only printed when --origin is given")
	}
	for _, origin := range []string{"http://localhost:8443", "https://localhost:8443/path", "https://user@localhost", "localhost:8443"} {
		var out bytes.Buffer
		if err := run(append([]string{"create-pairing-code", "--origin", origin}, base...), &out, &out); err == nil {
			t.Fatalf("origin %q was accepted", origin)
		}
	}

	ctx := context.Background()
	secret, err := readDatabaseKey(key)
	if err != nil {
		t.Fatal(err)
	}
	vault, err := gateway.OpenVault(ctx, db, secret)
	if err != nil {
		t.Fatal(err)
	}
	paired, err := vault.PairDevice(ctx, code[1], "Synthetic phone", 30)
	if err != nil {
		t.Fatal(err)
	}
	if err := vault.Close(); err != nil {
		t.Fatal(err)
	}

	if listed := invoke("list-devices"); !strings.Contains(listed, "device_id="+paired.DeviceID) ||
		!strings.Contains(listed, `name="Synthetic phone"`) || strings.Contains(listed, paired.DeviceToken) {
		t.Fatalf("list-devices output is wrong or leaks the token: %q", listed)
	}
	if revoked := invoke("revoke-device", "--device-id", paired.DeviceID); !strings.Contains(revoked, paired.DeviceID) {
		t.Fatalf("unexpected revoke-device output %q", revoked)
	}
	if listed := invoke("list-devices"); !strings.Contains(listed, "device_id="+paired.DeviceID) ||
		!strings.Contains(listed, "sync_state=revoked") || !strings.Contains(listed, "sending_enabled=false") {
		t.Fatalf("the operator view must keep showing a revoked device as revoked: %q", listed)
	}
	if revoked := invoke("revoke-api-key", "--key-id", keyID[1]); !strings.Contains(revoked, keyID[1]) {
		t.Fatalf("unexpected revoke-api-key output %q", revoked)
	}
	for _, args := range [][]string{
		{"revoke-device", "--device-id", "missing"}, {"revoke-api-key", "--key-id", "missing"},
		{"revoke-device"}, {"revoke-api-key"},
	} {
		var out bytes.Buffer
		if err := run(append(args, base...), &out, &out); err == nil {
			t.Fatalf("%v unexpectedly succeeded", args)
		}
	}

	vault, err = gateway.OpenVault(ctx, db, secret)
	if err != nil {
		t.Fatal(err)
	}
	defer vault.Close()
	if credential, found, err := vault.LookupDeviceCredential(ctx, paired.DeviceID); err != nil || !found || !credential.Revoked {
		t.Fatalf("revoke-device did not revoke the credential: %#v found=%t err=%v", credential, found, err)
	}
	if record, found, err := vault.LookupAPIKey(ctx, keyID[1]); err != nil || !found || !record.Revoked {
		t.Fatalf("revoke-api-key did not revoke the key: %#v found=%t err=%v", record, found, err)
	}
}

func TestServeRejectsAnUnlimitedOrInvalidSendBudget(t *testing.T) {
	for _, budget := range []string{"0", "-1"} {
		err := run([]string{"serve", "--db", "x", "--key-file", "x", "--tls-cert", "x", "--tls-key", "x",
			"--max-sends-per-hour", budget}, &bytes.Buffer{}, &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), "--max-sends-per-hour") {
			t.Fatalf("budget %s should be rejected before anything is opened, got %v", budget, err)
		}
	}
}

func TestSetupRerunsKeepDatabaseAndKeyTogether(t *testing.T) {
	dir := t.TempDir()
	db, key := filepath.Join(dir, "gateway.db"), filepath.Join(dir, "db.key")
	args := []string{"--db", db, "--key-file", key}
	var out bytes.Buffer
	init := func() error {
		return run(append([]string{"init", "--if-missing"}, args...), &out, &out)
	}
	if err := init(); err != nil {
		t.Fatal(err)
	}
	original, err := readDatabaseKey(key)
	if err != nil {
		t.Fatal(err)
	}
	if err := run(append([]string{"setup-admin", "--if-needed", "--origin", "https://sms.example.org"}, args...), &out, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Owner setup token") {
		t.Fatal("first install must issue an owner enrollment token")
	}
	before, err := os.ReadFile(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := init(); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(db); err != nil || !bytes.Equal(got, before) {
		t.Fatal("rerun changed the existing database")
	}
	if got, err := readDatabaseKey(key); err != nil || !bytes.Equal(got, original) {
		t.Fatal("rerun replaced the key")
	}
	if err := os.Rename(key, key+".saved"); err != nil {
		t.Fatal(err)
	}
	if err := init(); err == nil {
		t.Fatal("missing key was not reported")
	}
	if _, err := os.Lstat(key); !os.IsNotExist(err) {
		t.Fatal("a key was generated for an existing database")
	}
	if err := os.Rename(key+".saved", key); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(db, db+".saved"); err != nil {
		t.Fatal(err)
	}
	if err := init(); err == nil {
		t.Fatal("missing database was not reported")
	}
	if _, err := os.Lstat(db); !os.IsNotExist(err) {
		t.Fatal("an empty database was substituted for a missing one")
	}
}

func TestReadDatabaseKeyRequiresPrivate32ByteFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "key")
	key := bytes.Repeat([]byte{0x42}, 32)
	if err := os.WriteFile(path, key, 0600); err != nil {
		t.Fatal(err)
	}
	got, err := readDatabaseKey(path)
	if err != nil || !bytes.Equal(got, key) {
		t.Fatalf("private key file read failed: err=%v", err)
	}
	clear(got)
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := readDatabaseKey(path); err == nil {
		t.Fatal("group/world-readable key file was accepted")
	}
}
