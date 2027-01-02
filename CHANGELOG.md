# Changelog

All notable changes to HandsetBridge are recorded here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and versions follow
[Semantic Versioning](https://semver.org/). The Android app (`versionName`)
and the gateway image share one version number.

## [Unreleased]

## [1.0.0-rc.4] - 2027-01-02

Replaces the `v1.0.0-rc.3` tag, which was never published: with Contacts
access granted after pairing (the usual order), its app didn't pass on
contact changes made on the phone until it restarted or reconnected.

### Added

- Optional MCP Apps conversation excerpt for `handsetbridge_search_messages`,
  enabled per app by the owner in the portal (schema v11).
- Read-only contact sync (schema v12). With **Share contacts** on in the Android
  app and the new per-app `contacts` grant, AI clients can search contacts
  (`handsetbridge_search_contacts`, `handsetbridge_get_contact`), see
  `contact_name` on message and conversation results, and send by contact name
  (`contact`, `contact_number` in `handsetbridge_send_sms`). Name resolution is
  strict: unknown or shared names and ambiguous numbers fail with
  `CONTACT_NOT_FOUND`, `AMBIGUOUS_CONTACT` or `AMBIGUOUS_NUMBER`.
- Contact editing (schema v13). With **Allow contact edits** on in the Android
  app (off by default) and the new `contacts_write` grant, AI clients can change
  names, organisation, job title, numbers and emails of shared contacts
  (`handsetbridge_update_contact`) and add contacts
  (`handsetbridge_create_contact`), then follow each edit with
  `handsetbridge_get_contact_edit`. Contacts are never deleted. Edits are never
  queued, expire after two minutes, fail with `conflict` if the contact changed
  on the phone, and are capped per hour (`serve --max-contact-edits-per-hour`,
  default 60). The phone lists recent edits, and the portal's audit log shows
  every edit. `handsetbridge_list_devices` reports `contact_edits_enabled`.

## [1.0.0-rc.2] - 2027-01-01

### Changed

- The Android app builds with Gradle 9.9.4, Android Gradle Plugin 9.5.3 and
  the Kotlin 2.5.0 Compose compiler, and bundles Kotlin standard library
  2.5.0. It compiles against Android SDK 37.1, which Compose UI 1.13.1
  requires; `minSdk` 31 and `targetSdk` 37 are unchanged. Building from
  source needs Android SDK Platform 37.1.
- The gateway uses a refreshed Go 1.27.5 base image, `coder/websocket`
  1.8.17, `google/jsonschema-go` 0.4.4 and `mattn/go-sqlite3` 1.14.55.

### Removed

- The debug-only WhatsApp experiment. The app no longer contains its
  notification listener, Accessibility service or `WAKE_LOCK` permission, and
  the gateway no longer has the `experimental_whatsapp` build or the
  always-`null` `whatsapp` field in device records. Schema v10 is unchanged;
  rows an experimental build wrote stay stored but are never listed, searched,
  granted or sent.

## [1.0.0-rc.1] - 2026-12-24

First public release candidate. Please test it with your own phones and
[report compatibility](https://github.com/mrahmadt/handsetbridge/issues/new/choose)
before 1.0.0.

### Gateway

- Self-hosted Go gateway with an encrypted SQLCipher store. The database key
  lives in a separate owner-only file.
- MCP server (Streamable HTTP) and an equivalent HTTPS JSON API with seven
  operations: list devices, list conversations, read messages, search messages,
  send SMS, get send status and cancel a send.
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
- SMS only. The release APK excludes the experimental notification listener
  and Accessibility service. The default gateway doesn't expose WhatsApp.

### Release engineering

- Builds, tests and signing run locally. The maintainer uploads the APK,
  checksums and third-party notices manually.
- Local verification checks the APK's signing certificate against the owner's
  fingerprint, inspects packaged code, permissions and TLS settings, and
  exercises the gateway's HTTPS and authenticated API.
- An emulator end-to-end harness (`scripts/e2e/emulator_e2e.py`) runs on
  disposable Android 12–17 AVDs. It can also install an unmodified signed
  APK and compare its installed SHA-256 with the input file.

[Unreleased]: https://github.com/mrahmadt/handsetbridge/compare/v1.0.0-rc.4...HEAD
[1.0.0-rc.4]: https://github.com/mrahmadt/handsetbridge/compare/v1.0.0-rc.2...v1.0.0-rc.4
[1.0.0-rc.2]: https://github.com/mrahmadt/handsetbridge/compare/v1.0.0-rc.1...v1.0.0-rc.2
[1.0.0-rc.1]: https://github.com/mrahmadt/handsetbridge/releases/tag/v1.0.0-rc.1
