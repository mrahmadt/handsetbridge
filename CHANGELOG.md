# Changelog

All notable changes to HandsetBridge are recorded here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and versions follow
[Semantic Versioning](https://semver.org/). The Android app (`versionName`)
and the gateway image share one version number.

## [Unreleased]

## [1.0.0-rc.1] - 2026-12-24

First public release candidate. Please test it with your own phones and
[report compatibility](https://github.com/mrahmadt/handsetbridge/issues/new/choose)
before 1.0.0.

### Gateway

- Self-hosted Go gateway with an encrypted SQLCipher store. The database key
  lives in a separate owner-only file.
- MCP server (Streamable HTTP) and an equivalent HTTPS JSON API with eight
  operations: list devices, list conversations, read, search, send, get send
  status, cancel and send WhatsApp.
- Per-app API keys with separate `metadata`, `bodies` and `send` grants,
  per-phone and per-SIM scopes, expiry, revocation and hourly send budgets.
- A durable send ledger with idempotency keys, an optional offline queue with
  deadlines, cancellation and never-retry semantics for uncertain outcomes.
- Signed HTTPS webhooks (HMAC-SHA256) for incoming messages and send-status
  changes. A transactional outbox gives retries with backoff and SSRF
  protection.
- Private owner portal on a separate listener with password and mandatory TOTP
  MFA, QR phone pairing, phones, app keys, access scopes and webhooks. It
  never shows or sends SMS.
- One-command installer (`setup.sh`) for local, LAN and public-domain setups
  with Caddy TLS.
- Encrypted backup and restore that revokes every restored credential.
- Non-root, read-only container image that bundles third-party licences
  under `/usr/share/licenses/handsetbridge-gateway`. It ships no curl; the
  Compose healthcheck uses the built-in, loopback-only `healthcheck` command.
- Pairing attempts are limited per client (10 per minute). Behind a reverse
  proxy on a loopback or private address, the client comes from the rightmost
  `X-Forwarded-For` entry.
- `handsetbridge-gateway version`, `--help` on every command, and the version
  in the startup log.

### Android app

- Pairing by scanning the portal QR code or opening a `handsetbridge://pair`
  link. The device credential is protected by the Android Keystore.
- A foreground service with an outbound WSS connection, reconnect with backoff,
  and a restart after boot and app updates.
- SMS history backfill (configurable window) and live sync of new messages,
  with SIM attribution.
- Remote sending is off by default. It needs a cost confirmation, honours an
  hourly cap and a pause switch, and runs a crash-safe executor that never
  sends a command twice.
- Delivery reports for single and multipart SMS.
- Android 17 support: when the gateway resolves to a private or local
  address, pairing first asks for local network access, which Android 17
  requires. The dashboard lists the permission too.
- On Android 15 and later, a sideloaded install must use **Allow restricted
  settings** before SMS access can be granted; the app explains the step when
  Android blocks it.
- No cloud backup or device transfer of credentials or synced messages.
- Optional, off by default: WhatsApp sync and send through WhatsApp
  notifications and an Accessibility service limited to WhatsApp (see the
  Android README).

### Release engineering

- GitHub Actions CI covers gateway race tests, `go vet`, `govulncheck` and an
  image smoke test, plus Android unit tests, lint and builds.
- A tag-driven release workflow builds a multi-arch GHCR image with SBOM and
  provenance, and a signed APK with checksums and provenance.
- An emulator end-to-end harness (`scripts/e2e/emulator_e2e.py`) runs on
  disposable Android 12–17 AVDs.

[Unreleased]: https://github.com/mrahmadt/handsetbridge/compare/v1.0.0-rc.1...HEAD
[1.0.0-rc.1]: https://github.com/mrahmadt/handsetbridge/releases/tag/v1.0.0-rc.1
