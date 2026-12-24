# Proposed architecture and invariants

> **Historical record.** This is the Phase 1 design as approved on 2026-12-10.
> The beta implements its core (phone-initiated WSS, owner-run gateway, encrypted
> store, durable send ledger); see the [release checklist](../phase-2/release-checklist.md)
> for what is built and what is not.

Date: 2026-12-10. **Approved direction, not implemented product behavior.**

```mermaid
flowchart LR
  AI[AI clients / n8n] -->|HTTPS MCP + API key or OAuth| Edge[Public allowlist listener - off by default]
  Phone[Android sync + executor] -->|Outbound WSS only| Edge
  Phone -->|Outbound WSS on LAN| LAN[Local API listener]
  Owner[Owner / household browser] -->|Local HTTPS| UI[Private UI listener]
  Edge --> Auth[Authentication + user/client/device principal]
  LAN --> Auth
  UI --> Auth
  Auth --> Grants[Grants + safeguards]
  Grants --> Repo[User-scoped data-access layer]
  Repo --> DB[Encrypted SQLite / FTS5 + command ledger + event outbox]
  DB --> Dispatch[Per-device dispatcher]
  Dispatch -->|Existing phone connection| Phone
  DB --> Hooks[Webhook worker + validated egress]
  Hooks -->|Signed HTTPS JSON| Receivers[Owner-approved receivers]
```

Public listener mounts **only** `/mcp`, OAuth discovery/authorize/token and
minimal login/consent routes needed for OAuth, and the phone protocol/pairing
exchange. OAuth interaction is intentionally public when enabled; the full
admin/user UI, exports, diagnostics and health detail remain on a separate
private listener. Deny unknown paths; test the actual proxy map. Exposing OAuth
does not imply exposing account-management pages.

Local-only means loopback publication by default; a phone on LAN cannot connect
to loopback. Setup must explicitly approve a LAN bind with TLS/firewall rules,
or enable public access. Container examples must bind published ports to
127.0.0.1 by default, not Docker's all-interface default.

## Tenant and identity boundary

Authenticate before deriving the user. `TenantRepository(principal)` accepts
only a verified principal, never a request's user ID. All message, conversation,
FTS, command, device, grant, webhook, export, cursor and audit access is
user-scoped in that layer. Every cross-table relation includes `user_id`;
foreign keys and uniqueness constraints include it. FTS joins check ownership
before returning counts, snippets or identifiers. There is no unscoped
repository API available to ordinary handlers or jobs.

Admin configures the service but does not gain a normal cross-user read API.
This is not protection against the OS/gateway administrator, who controls the
running process and decryption keys. The invitation must say:

> This gateway's operator can access your messages and metadata while the
> gateway runs. Encryption protects stored disks and backups, not against the
> operator. Only join an operator you trust.

External OAuth software metadata may be reusable, but **each authorized client
installation/credential belongs to exactly one user**. Do not treat a globally
shared CIMD URL as a multi-user principal. Consent creates a distinct per-user
grant. Access tokens bind issuer, audience/resource, user, client and grant
revision. Revocation applies to queued sends and future webhook delivery too.

API keys: random 256-bit secrets, shown once; hash for lookup/verification,
constant-time comparison, prefix/ID only in UI, revocation and optional expiry.
Separate credentials for phones, web sessions and MCP. Strong password hashing
(Argon2id) plus TOTP, or passkeys; hashed recovery codes; rate-limited logins,
CSRF defenses, secure HttpOnly cookies and session rotation.

## Pairing and phone connection

An authenticated user's private UI creates a short-lived single-use QR/code.
QR includes gateway origin and a high-entropy secret, not a permanent API key.
Short codes need a rate-limited attempt budget and phone approval in the UI.
Phone confirms operator trust, history window, SIM labels and local safeguards
before credentials are activated. Exchange is atomic and origin-bound.

Phone establishes TLS WSS and authenticates a device credential in the upgrade
header (never URL). Gateway derives device/user; claimed identity fields must
match or be rejected. Device revocation closes sockets and invalidates leases.

Proposed frame: `{v, type, stream_id, seq, event_id, occurred_at, payload}`.
Separate sync and command streams; stable IDs survive reconnect. Max uncompressed
frame 256 KiB; sync pages bounded by both bytes and rows. Reject unsupported
versions and malformed/oversize frames; no WebSocket compression initially.

Persist source changes and the phone outbox in one transaction. Gateway commits
deduplicated events AND their webhook outbox records before ACKing the highest
contiguous committed sequence. Phone deletes only ACKed entries. Reconnect
exchanges stream identity and watermark; replay is at-least-once. Sequence
rollback/new installation requires a new stream epoch, not silently dropping
unseen events. Heartbeats detect dead connections; jittered exponential backoff
(roughly 1-60 seconds) and network callbacks re-establish them. Battery
measurements, not folklore, choose the final heartbeat interval.

## Sync correctness

Provider row ID is a locator, not identity. Versioned device-scoped fingerprint:
subscription binding, original address, provider timestamp, direction, body hash.
Use length-prefixed canonical UTF-8 fields and retain original number alongside
libphonenumber E.164 normalization with an explicitly configured default region.
Normalize for search/conversations, not by mutating the original fingerprint.
Unknown/unavailable subscription remains unknown; never guess a SIM.

Two genuinely identical messages with equal timestamps can collide semantically.
Preserve occurrence evidence/provider aliases and surface ambiguous restores;
do not advertise mathematical uniqueness. Test exact duplicates and restored
row IDs. Provider timestamps may differ from broadcast timestamps: do not
deduplicate by assuming equality.

Incoming receiver assembles all PDUs from one delivered message, captures
durably, and reconciles with provider rows. Unmatched broadcast captures remain
provisional with source attribution until matched; bounded address/body/time/
subscription matching must not merge two legitimate identical messages.
SMS Retriever broadcasts can be withheld (A13); reconciliation is mandatory.
Outgoing changes from the default app are observed via ContentObserver and
periodic provider scans; RCS-only data is explicitly excluded.

Backfill: user window defaults to 90 days; stable `(date, _id)` keyset pages,
resumable checkpoints, overlapping incremental scans and extend-window jobs.
Use a reconciliation generation with a defined scan horizon, not an offset that
can skip rows as the provider changes. Read-state changes update the mirrored
record only. Never write the provider or suppress the default app.

Deletion: only infer missing rows after a **complete successful** scan of the
declared window on the same permission/provider epoch. Permission loss, partial
pages, clock movement, window shrink and scan failures must not mass-delete.
Default mirror deletions; user can retain instead. Tombstones and retention
watermarks prevent deleted/expired content reappearing on later backfill.
Explicit user deletion is distinct from phone deletion and from retention.
Exports and FTS content follow deletion/retention; encrypted backups have their
own documented expiry and cannot promise immediate physical erasure.

```mermaid
sequenceDiagram
  participant P as SMS provider / broadcasts
  participant A as Android local DB
  participant G as Gateway encrypted DB
  participant W as Webhook receiver
  P->>A: Read-only page / provisional incoming capture
  A->>A: Commit record + outbox event
  A->>G: Replayable sync batch
  G->>G: Tenant check + dedupe + commit records and event outbox
  G-->>A: Durable contiguous ACK
  A->>A: Retire ACKed outbox entries
  G->>W: Signed event (original time, delayed flag)
  W-->>G: 2xx or retryable failure
```

## Send ledger and uncertainty

```mermaid
stateDiagram-v2
  [*] --> accepted: authorization + durable ledger
  accepted --> queued: explicit allow_queue and expiry
  accepted --> dispatched: connected device lease
  queued --> dispatched: revalidate grants and safeguards
  queued --> expired
  queued --> cancelled
  accepted --> failed: connection unavailable and no queue permission
  dispatched --> submitted: all sent callbacks successful
  dispatched --> failed: known failure
  dispatched --> outcome_unknown: attempted but outcome not provable
  dispatched --> cancelled: phone durably confirms not attempted
  dispatched --> expired: provably not attempted before deadline
  submitted --> delivered: all required successful delivery reports
  submitted --> failed: definitive carrier delivery failure
  submitted --> outcome_unknown: report policy elapsed with missing results
```

Wire spelling is `outcome-unknown`. Terminal knowledge can be refined by a
late authenticated callback, with an append-only history; no resend follows.
For a partly sent multipart message, retain every part result; label partial
failure explicitly. Retrying the whole message risks duplicates and is never
automatic. Absence of delivery reports is not evidence of failure or a read
receipt. A pending delivery state can remain `submitted` until the configured
report deadline, then be `outcome-unknown` with reason `delivery_unconfirmed`.

The phone commits command receipt and an execution-attempt marker **before**
calling SmsManager. The gap between commit and the radio call is inherently
ambiguous after a crash. On recovery: unknown, not retry. Accepted RPCs use
durable `(user, client, idempotency_key)` uniqueness plus payload hash;
reusing a key with a different payload is a conflict. Omitting a key allows a
new intent; document that network retries without a stable key can duplicate.

Dispatch binds one device, subscription ID and binding epoch. Recheck SIM,
pause, local rate budget, expiry and gateway authorization immediately before
the call. Epoch invalidates on inventory change, reboot or uncertainty; manual
reapproval may be required. Do not collect privileged ICCID or fall back to a
default SIM. No queue receipt confers unlimited sending authority.

Cancellation and dispatch use a transactional compare-and-set. Once dispatched,
cancellation is a request until the phone durably certifies no attempt.
Never report `cancelled`/`expired` merely because an offline dispatched command
was removed from a server queue. Expiry is the **latest time to begin sending**,
not a way to recall a submitted SMS. Phone clock skew and lease expiry are
validated; an untrustworthy clock fails closed. RPC short-wait/disconnect does
not undo an accepted command; return/retrieve the durable command ID.

## Webhooks and egress

Gateway-only dispatcher; versioned event schema, stable event ID, original
event time, recorded time, delayed catch-up flag, user/device/SIM identity.
`sms.sent` denotes an outgoing provider message; `send.status_changed` denotes
the command ledger. They are distinct, correlated when evidence permits.

A subscription belongs to a user and client, with filters/phone/SIM scope and
body opt-in intersected with current grants. Filter on bodies requires body
permission too. Persist payload and delivery ID before sending, but scrub/
cancel pending body payloads on grant revocation or user deletion; immutable
event identity does not require retaining forbidden body content.

Signature: `HandsetBridge-Timestamp`, `HandsetBridge-Event-Id`,
`HandsetBridge-Key-Id`,
`HandsetBridge-Signature: v1=<hex HMAC-SHA256(secret, timestamp + "." + raw_body)>`.
Receiver verifies bytes before parsing, constant-time comparison, a five-minute
clock window, and durable event-ID deduplication. Replays keep event ID and
original time; use a new delivery ID and fresh signing timestamp. Secret
rotation accepts an explicitly bounded overlap. Signing secrets must be
encrypted/recoverable, not stored only hashed like API keys.

Bounded retry schedule proposed: 10 s, 30 s, 2 m, 10 m, 1 h, 6 h with jitter;
honor bounded Retry-After, then dead-letter. Admin-configurable, not paid quotas.
2xx acknowledges delivery; network/408/429/5xx retry; other 4xx dead-letter.
Manual replay is an explicit user action; delivery history never logs bodies.

HTTPS-only by default. Validate URL, port and every resolved IPv4/IPv6 address
at registration **and each delivery**, pin the validated destination to the
actual connection, prohibit redirect following and ambient HTTP proxy use.
Block loopback, link-local, metadata, multicast and private ranges. Explicit
owner approval may allow a named private destination/CIDR, never broadly
disable SSRF checks or enable metadata/localhost access. Apply equivalent
egress controls to CIMD/JWKS/logo fetches. Browser-supplied URLs are not trusted.

## Public access, storage and operations

Funnel integration is optional and disabled. A sidecar/adapter first is simpler
to upgrade than embedding tsnet; an embedded Go adapter remains possible.
Owner must opt in and authenticate their own tailnet, enable MagicDNS/HTTPS/
funnel node policy, accept beta status and bandwidth limits. Only 443, 8443,
10000 and assigned ts.net names. No Tailscale application is required on a
phone using its public URL.

Cloudflare named tunnel is another explicit option; disclose edge plaintext
access. Quick Tunnels do not support SSE and are not an accepted production
path. Owner reverse proxy must support WSS and unbuffered request-scoped SSE.
Trust forwarded IP/proto/host only from configured proxy addresses; use a
configured canonical issuer/public origin, not attacker-controlled Host.

Encrypt DB, WAL/journals, temp storage and backups; keys live in an owner-mounted
secret/key service separately from data. No hardcoded/bootstrap default key.
SQLCipher temp storage must be memory-only; disable sensitive core dumps.
A retained admin can read running-process plaintext. Test key loss, rotation,
wrong key, backup import, schema rollback strategy and FTS rebuild on both
amd64 and arm64. Backups need authenticated encryption and manifest/checksum;
restore into a fresh environment and reconcile outstanding send attempts as
unknown, never replay them blindly.

Migrations are versioned and transactional where possible, with pre-upgrade
backup and disk-space checks. Restore, not arbitrary downgrade, is the fallback
for destructive migrations. Limits protect memory/storage/queues (bounded
pages, frames, concurrency, disk watermarks); expose them and make operational
budgets adjustable. No artificial product quotas. Do not ACK data discarded
under disk pressure.

Metadata-only audit records actor, operation, scoped resource IDs, timestamp,
result and counts, never body, raw search terms, number text, tokens or secrets.
Health endpoints return generic liveness/readiness; detailed diagnostics remain
local. User exports are tenant-authorized downloads, not logged responses.
Uninstall/revoke instructions must distinguish app-local data, gateway data,
keys, backups and phone-provider SMS (which remains untouched).
