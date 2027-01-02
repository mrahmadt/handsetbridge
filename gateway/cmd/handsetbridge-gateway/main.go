package main

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"handsetbridge.local/gateway"
)

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

const usage = `usage: handsetbridge-gateway <command> [flags]

Commands:
  init                 create the encrypted database and its private key file
  setup-admin          print a 15-minute owner setup token for the private portal
  create-api-key       issue an app key (shown once)
  revoke-api-key       revoke an app key
  create-pairing-code  issue a single-use phone pairing code or link
  list-devices         list paired phones
  revoke-device        revoke a paired phone
  backup, restore      write or restore an encrypted snapshot
  serve                run the gateway
  healthcheck          probe the gateway's own loopback listener (container healthcheck)
  version              print the version

Run "handsetbridge-gateway <command> --help" for a command's flags.
`

// errHelpShown reports that --help output was printed; run treats it as success.
var errHelpShown = errors.New("help shown")

// helpOutput receives --help text; run points it at its stdout.
var helpOutput io.Writer = os.Stdout

func parseFlags(flags *flag.FlagSet, args []string) error {
	err := flags.Parse(args)
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprintf(helpOutput, "usage: handsetbridge-gateway %s [flags]\n\nFlags:\n", flags.Name())
		flags.SetOutput(helpOutput)
		flags.PrintDefaults()
		return errHelpShown
	}
	return err
}

// healthcheck replaces curl in the container image. It only probes loopback,
// where the gateway's own self-signed or private-CA certificate is expected.
func healthcheck(args []string) error {
	flags := flag.NewFlagSet("healthcheck", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	target := flags.String("url", "https://127.0.0.1:8443/healthz", "loopback http(s) URL to probe; the certificate is not verified")
	timeout := flags.Duration("timeout", 5*time.Second, "request timeout")
	if err := parseFlags(flags, args); err != nil {
		return err
	}
	u, err := url.Parse(*target)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return errors.New("healthcheck: --url must be an http or https URL")
	}
	if ip := net.ParseIP(u.Hostname()); u.Hostname() != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return errors.New("healthcheck: --url must point at a loopback address")
	}
	client := &http.Client{
		Timeout:   *timeout,
		Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}, // #nosec G402 -- loopback probe of this gateway
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Get(u.String())
	if err != nil {
		return fmt.Errorf("healthcheck: %w", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode >= http.StatusBadRequest {
		return fmt.Errorf("healthcheck: %s returned %s", u.Redacted(), resp.Status)
	}
	return nil
}

func run(args []string, stdout, stderr io.Writer) error {
	helpOutput = stdout
	if err := runCommand(args, stdout, stderr); !errors.Is(err, errHelpShown) {
		return err
	}
	return nil
}

func runCommand(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New(strings.TrimSpace(usage))
	}
	switch args[0] {
	case "-h", "-help", "--help", "help":
		_, err := io.WriteString(stdout, usage)
		return err
	case "healthcheck":
		return healthcheck(args[1:])
	case "version", "--version":
		_, err := fmt.Fprintln(stdout, "handsetbridge-gateway", version)
		return err
	case "init":
		return initDatabase(args[1:], stdout)
	case "setup-admin":
		return setupAdmin(args[1:], stdout)
	case "create-api-key":
		return createAPIKey(args[1:], stdout)
	case "revoke-api-key":
		return revokeAPIKey(args[1:], stdout)
	case "create-pairing-code":
		return createPairingCode(args[1:], stdout)
	case "list-devices":
		return listDevices(args[1:], stdout)
	case "revoke-device":
		return revokeDevice(args[1:], stdout)
	case "serve":
		return serve(args[1:], stderr)
	case "backup", "restore":
		return backupOrRestore(args[0], args[1:], stdout)
	default:
		return fmt.Errorf("unknown command %q; run \"handsetbridge-gateway --help\" for the list", args[0])
	}
}

func setupAdmin(args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("setup-admin", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	db := flags.String("db", "", "encrypted database path")
	key := flags.String("key-file", "", "private database key file")
	reset := flags.Bool("reset-mfa", false, "invalidate existing password, authenticator and session")
	ifNeeded := flags.Bool("if-needed", false, "keep an enrolled owner unchanged")
	origin := flags.String("origin", "", "initial phone-facing HTTPS origin")
	if err := parseFlags(flags, args); err != nil {
		return err
	}
	if *ifNeeded && *reset {
		return errors.New("--if-needed and --reset-mfa cannot be combined")
	}
	if *db == "" || *key == "" || flags.NArg() != 0 {
		return errors.New("setup-admin requires --db and --key-file; use --reset-mfa only for account recovery")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	v, err := openVault(*db, *key, ctx)
	if err != nil {
		return err
	}
	defer v.Close()
	token, err := v.StartAdminSetup(ctx, *reset, *origin)
	if *ifNeeded && errors.Is(err, gateway.ErrAdminEnrolled) {
		_, err = fmt.Fprintln(stdout, "Owner already enrolled. Sign in with your password and authenticator.")
		return err
	}
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "Owner setup token (valid 15 minutes): %s\nOpen the private portal and select Set up owner access.\n", token)
	return err
}

func backupOrRestore(operation string, args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet(operation, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	dbPath := flags.String("db", "", "database path; restore requires a new file")
	keyPath := flags.String("key-file", "", "private database key file; never included in backup")
	snapshotPath := flags.String("snapshot", "", "snapshot directory; backup requires a new directory")
	if err := parseFlags(flags, args); err != nil {
		return err
	}
	if *dbPath == "" || *keyPath == "" || *snapshotPath == "" {
		return errors.New("backup and restore require --db, --key-file, and --snapshot")
	}
	key, err := readDatabaseKey(*keyPath)
	if err != nil {
		return err
	}
	defer clear(key)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	if operation == "restore" {
		if err := gateway.RestoreVault(ctx, *snapshotPath, *dbPath, key); err != nil {
			return err
		}
		_, err := fmt.Fprintln(stdout, "Restored into a new database. Snapshot credentials revoked; pending sends are outcome-unknown.")
		return err
	}
	vault, err := gateway.OpenVaultForBackup(ctx, *dbPath, key)
	if err != nil {
		return err
	}
	backupErr := vault.Backup(ctx, *snapshotPath, key)
	if err := errors.Join(backupErr, vault.Close()); err != nil {
		return err
	}
	_, err = fmt.Fprintln(stdout, "Created encrypted snapshot and checksum manifest. Store the database key separately.")
	return err
}

func initDatabase(args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("init", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	dbPath := flags.String("db", "", "encrypted database path")
	keyPath := flags.String("key-file", "", "new private 32-byte database key file")
	ifMissing := flags.Bool("if-missing", false, "leave an existing database and key in place")
	if err := parseFlags(flags, args); err != nil {
		return err
	}
	if *dbPath == "" || *keyPath == "" {
		return errors.New("init requires --db and --key-file")
	}
	dbFile, err := filepath.Abs(*dbPath)
	if err != nil {
		return err
	}
	keyFile, err := filepath.Abs(*keyPath)
	if err != nil {
		return err
	}
	if dbFile == keyFile {
		return errors.New("database and key file paths must differ")
	}
	if info, err := os.Lstat(dbFile); err == nil {
		if !*ifMissing {
			return errors.New("database path already exists")
		}
		if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() == 0 {
			return errors.New("expected a nonempty, owner-only database file; check the existing data before retrying")
		}
		key, err := readDatabaseKey(keyFile)
		if err != nil {
			return fmt.Errorf("restore the original key for the existing database: %w", err)
		}
		clear(key)
		_, err = fmt.Fprintln(stdout, "Keeping existing database and key.")
		return err
	} else if !os.IsNotExist(err) {
		return err
	}
	if *ifMissing {
		if _, err := os.Lstat(keyFile); err == nil {
			return errors.New("database missing but key exists; restore the matching database before retrying")
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return err
	}
	if err := writeNewPrivateFile(keyFile, key); err != nil {
		clear(key)
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	vault, err := gateway.OpenVault(ctx, dbFile, key)
	clear(key)
	if err != nil {
		return err
	}
	defer vault.Close()
	if err := vault.CreateUser(ctx, "local-user"); err != nil {
		return err
	}
	_, err = fmt.Fprintln(stdout, "Initialized encrypted gateway for user local-user.")
	return err
}

func createAPIKey(args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("create-api-key", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	dbPath := flags.String("db", "", "encrypted database path")
	keyPath := flags.String("key-file", "", "private database key file")
	clientName := flags.String("client-name", "", "human-readable client name")
	grantsValue := flags.String("grants", "metadata", "comma-separated grants: metadata,bodies,send,contacts,contacts_write (contacts_write requires contacts)")
	expiresIn := flags.Duration("expires-in", 0, "optional expiry duration, for example 720h")
	if err := parseFlags(flags, args); err != nil {
		return err
	}
	if *dbPath == "" || *keyPath == "" || strings.TrimSpace(*clientName) == "" {
		return errors.New("create-api-key requires --db, --key-file, and --client-name")
	}
	grants, err := parseGrants(*grantsValue)
	if err != nil {
		return err
	}
	var expiresAt *time.Time
	if *expiresIn < 0 {
		return errors.New("--expires-in cannot be negative")
	}
	if *expiresIn > 0 {
		at := time.Now().UTC().Add(*expiresIn)
		expiresAt = &at
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	vault, err := openVault(*dbPath, *keyPath, ctx)
	if err != nil {
		return err
	}
	defer vault.Close()
	record, token, err := gateway.NewAPIKey("local-user", strings.TrimSpace(*clientName), grants, expiresAt)
	if err != nil {
		return err
	}
	if err := vault.StoreAPIKey(ctx, record); err != nil {
		return err
	}
	output := fmt.Sprintf("API key (shown once): %s\nClient ID: %s\nKey ID: %s\n",
		token, record.ClientID, record.KeyID)
	n, err := io.WriteString(stdout, output)
	if err != nil || n != len(output) {
		if revokeErr := vault.RevokeAPIKey(ctx, "local-user", record.KeyID); revokeErr != nil {
			return errors.Join(errors.New("could not display API key; revocation also failed"), revokeErr)
		}
		if err != nil {
			return err
		}
		return io.ErrShortWrite
	}
	return nil
}

func createPairingCode(args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("create-pairing-code", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	dbPath := flags.String("db", "", "encrypted database path")
	keyPath := flags.String("key-file", "", "private database key file")
	expiresIn := flags.Duration("expires-in", 10*time.Minute, "pairing code lifetime, up to 1h")
	origin := flags.String("origin", "", "optional gateway origin, for example https://gateway.example:8443; also prints a handsetbridge://pair link")
	if err := parseFlags(flags, args); err != nil {
		return err
	}
	if *dbPath == "" || *keyPath == "" {
		return errors.New("create-pairing-code requires --db and --key-file")
	}
	if *expiresIn <= 0 || *expiresIn > time.Hour {
		return errors.New("--expires-in must be greater than zero and no more than 1h")
	}
	normalizedOrigin := ""
	if *origin != "" {
		var err error
		if normalizedOrigin, err = gateway.NormalizeOrigin(*origin); err != nil {
			return err
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	vault, err := openVault(*dbPath, *keyPath, ctx)
	if err != nil {
		return err
	}
	defer vault.Close()
	code, err := vault.CreatePairingCode(ctx, "local-user", time.Now().UTC().Add(*expiresIn))
	if err != nil {
		return err
	}
	output := fmt.Sprintf("Pairing code (shown once): %s\nExpires in: %s\n",
		code, expiresIn.String())
	if normalizedOrigin != "" {
		output += "Pairing link: " + gateway.PairingLink(normalizedOrigin, code) + "\n"
	}
	n, err := io.WriteString(stdout, output)
	if err != nil {
		return err
	}
	if n != len(output) {
		return io.ErrShortWrite
	}
	return nil
}

func revokeAPIKey(args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("revoke-api-key", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	dbPath := flags.String("db", "", "encrypted database path")
	keyPath := flags.String("key-file", "", "private database key file")
	keyID := flags.String("key-id", "", "key ID printed by create-api-key")
	if err := parseFlags(flags, args); err != nil {
		return err
	}
	if *dbPath == "" || *keyPath == "" || *keyID == "" {
		return errors.New("revoke-api-key requires --db, --key-file, and --key-id")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	vault, err := openVault(*dbPath, *keyPath, ctx)
	if err != nil {
		return err
	}
	defer vault.Close()
	if err := vault.RevokeAPIKey(ctx, "local-user", *keyID); err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "Revoked API key %s.\n", *keyID)
	return err
}

func listDevices(args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("list-devices", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	dbPath := flags.String("db", "", "encrypted database path")
	keyPath := flags.String("key-file", "", "private database key file")
	if err := parseFlags(flags, args); err != nil {
		return err
	}
	if *dbPath == "" || *keyPath == "" {
		return errors.New("list-devices requires --db and --key-file")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	vault, err := openVault(*dbPath, *keyPath, ctx)
	if err != nil {
		return err
	}
	defer vault.Close()
	devices, err := vault.ListAllDevices(ctx, "local-user")
	if err != nil {
		return err
	}
	if len(devices) == 0 {
		_, err = fmt.Fprintln(stdout, "No devices.")
		return err
	}
	for _, device := range devices {
		lastSync := "never"
		if device.LastSyncAt != nil {
			lastSync = device.LastSyncAt.UTC().Format(time.RFC3339)
		}
		active := 0
		for _, sim := range device.SIMs {
			if sim.Active {
				active++
			}
		}
		if _, err := fmt.Fprintf(stdout, "device_id=%s name=%q sync_state=%s sending_enabled=%t app_version=%q last_sync=%s active_sims=%d\n",
			device.DeviceID, device.Name, device.SyncState, device.SendingEnabled, device.AppVersion, lastSync, active); err != nil {
			return err
		}
	}
	return nil
}

func revokeDevice(args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("revoke-device", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	dbPath := flags.String("db", "", "encrypted database path")
	keyPath := flags.String("key-file", "", "private database key file")
	deviceID := flags.String("device-id", "", "device ID from list-devices")
	if err := parseFlags(flags, args); err != nil {
		return err
	}
	if *dbPath == "" || *keyPath == "" || *deviceID == "" {
		return errors.New("revoke-device requires --db, --key-file, and --device-id")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	vault, err := openVault(*dbPath, *keyPath, ctx)
	if err != nil {
		return err
	}
	defer vault.Close()
	if err := vault.RevokeDevice(ctx, "local-user", *deviceID); err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "Revoked device %s. A running gateway closes its socket within seconds; undispatched sends were cancelled and dispatched sends are outcome-unknown.\n", *deviceID)
	return err
}

func serve(args []string, stderr io.Writer) error {
	flags := flag.NewFlagSet("serve", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	dbPath := flags.String("db", "", "encrypted database path")
	keyPath := flags.String("key-file", "", "private database key file")
	certPath := flags.String("tls-cert", "", "TLS certificate chain")
	tlsKeyPath := flags.String("tls-key", "", "private TLS key")
	listenAddress := flags.String("listen", "127.0.0.1:8443", "HTTPS listener; loopback by default")
	adminAddress := flags.String("admin-listen", "", "separate private HTTPS listener for the owner portal, e.g. 127.0.0.1:9443")
	maxSends := flags.Int("max-sends-per-hour", 60, "per-user hourly send budget counted from the ledger; must be at least 1")
	maxEdits := flags.Int("max-contact-edits-per-hour", 60, "per-user hourly budget of contact changes apps may request; must be at least 1")
	if err := parseFlags(flags, args); err != nil {
		return err
	}
	if *dbPath == "" || *keyPath == "" || *certPath == "" || *tlsKeyPath == "" {
		return errors.New("serve requires --db, --key-file, --tls-cert, and --tls-key")
	}
	if *maxSends < 1 {
		return errors.New("--max-sends-per-hour must be at least 1; unlimited sending is not supported")
	}
	if *maxEdits < 1 {
		return errors.New("--max-contact-edits-per-hour must be at least 1")
	}
	cert, err := loadTLSCertificate(*certPath, *tlsKeyPath)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	vault, err := openVault(*dbPath, *keyPath, ctx)
	if err != nil {
		return err
	}
	defer vault.Close()
	logger := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	logger.Info("starting HandsetBridge gateway", "version", version)
	options := []gateway.HandlerOption{gateway.WithVersion(version), gateway.WithMaxSendsPerHour(*maxSends), gateway.WithLogger(logger), gateway.WithBaseContext(ctx), gateway.WithContacts(vault),
		gateway.WithContactEdits(vault), gateway.WithMaxContactEditsPerHour(*maxEdits)}
	var admin *gateway.Admin
	if *adminAddress != "" {
		admin = gateway.NewAdmin(vault)
		options = append(options, gateway.WithAdminStatus(admin))
	}
	newServer := func(addr string, handler http.Handler) *http.Server {
		return &http.Server{
			Addr: addr, Handler: handler, ReadHeaderTimeout: 5 * time.Second,
			IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16 << 10,
			TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert}},
		}
	}
	servers := []*http.Server{newServer(*listenAddress, gateway.NewHandler(vault, vault, vault, vault, vault, options...))}
	if admin != nil {
		private := newServer(*adminAddress, admin)
		private.ReadTimeout, private.WriteTimeout = 15*time.Second, 30*time.Second
		servers = append(servers, private)
	}
	listeners := make([]net.Listener, len(servers))
	for i, server := range servers {
		listeners[i], err = net.Listen("tcp", server.Addr)
		if err != nil {
			return err
		}
		defer listeners[i].Close()
	}
	errCh := make(chan error, len(servers))
	webhooksDone := make(chan struct{})
	go func() {
		defer close(webhooksDone)
		vault.RunWebhooks(ctx, logger)
	}()
	for i, server := range servers {
		go func() { errCh <- server.ServeTLS(listeners[i], "", "") }()
	}
	select {
	case err = <-errCh:
		stop()
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, server := range servers {
		err = errors.Join(err, server.Shutdown(shutdownCtx))
	}
	<-webhooksDone
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(stderr, "Gateway stopped.")
	return err
}

func openVault(dbPath, keyPath string, ctx context.Context) (*gateway.Vault, error) {
	key, err := readDatabaseKey(keyPath)
	if err != nil {
		return nil, err
	}
	defer clear(key)
	return gateway.OpenVault(ctx, dbPath, key)
}

func readDatabaseKey(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("database key must be a regular owner-only file")
	}
	key, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(key) != 32 {
		clear(key)
		return nil, errors.New("database key file must contain exactly 32 bytes")
	}
	return key, nil
}

func writeNewPrivateFile(path string, contents []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	n, err := file.Write(contents)
	if err != nil {
		_ = file.Close()
		_ = os.Remove(path)
		return err
	}
	if n != len(contents) {
		_ = file.Close()
		_ = os.Remove(path)
		return io.ErrShortWrite
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		_ = os.Remove(path)
		return err
	}
	return file.Close()
}

func parseGrants(value string) ([]string, error) {
	parts := strings.Split(value, ",")
	seen := make(map[string]struct{}, len(parts))
	grants := make([]string, 0, len(parts))
	for _, part := range parts {
		grant := strings.TrimSpace(part)
		if grant != "metadata" && grant != "bodies" && grant != "send" && grant != "contacts" && grant != "contacts_write" {
			return nil, fmt.Errorf("unsupported grant %q", grant)
		}
		if _, exists := seen[grant]; exists {
			return nil, fmt.Errorf("duplicate grant %q", grant)
		}
		seen[grant] = struct{}{}
		grants = append(grants, grant)
	}
	return grants, nil
}

func loadTLSCertificate(certPath, keyPath string) (tls.Certificate, error) {
	certInfo, err := os.Lstat(certPath)
	if err != nil {
		return tls.Certificate{}, err
	}
	keyInfo, err := os.Lstat(keyPath)
	if err != nil {
		return tls.Certificate{}, err
	}
	if !certInfo.Mode().IsRegular() || !keyInfo.Mode().IsRegular() || keyInfo.Mode().Perm()&0077 != 0 {
		return tls.Certificate{}, errors.New("TLS certificate and owner-only private key must be regular files")
	}
	return tls.LoadX509KeyPair(certPath, keyPath)
}
