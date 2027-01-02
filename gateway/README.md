# HandsetBridge Gateway (Phase 2)

This Go module is the self-hosted gateway. It implements API-key-authenticated
Streamable HTTP MCP and a [standalone HTTPS JSON API](../docs/phase-2/api.md)
with device, SIM and conversation metadata, message reads
and full-text search, SQLCipher-backed persistence, single-use pairing, the
production phone WebSocket protocol (`../docs/phase-2/protocol.md`, version 1),
and SMS sending through a durable send ledger that dispatches commands to the
paired phone. Encrypted snapshot backup and safe restore are available through
the operator CLI. A [private owner portal](../docs/phase-2/deployment.md#private-owner-portal)
manages phones, clients, scopes and audit history without presenting SMS content.
Apps can opt into [signed HTTPS webhooks](../docs/phase-2/webhooks.md) for
incoming SMS and their own send-status changes. The gateway queues each event
in the transaction that records the message or command transition. The `serve`
process delivers events independently of the phone connection.

MCP clients that support MCP Apps can display an optional, read-only
conversation excerpt for message-search results. The owner enables this in
the portal per app; it is off by default. Ordinary MCP tools and results remain
available when the UI is disabled or unsupported by the client.

The Dockerfile provides a pinned SQLCipher build, a race-enabled test target,
and a non-root runtime image. The Compose example binds HTTPS to loopback by
default; it is a local deployment starting point, not yet a release-published
image. There is no OAuth server, multi-user administration,
or public tunnel integration yet. Tests use synthetic messages and an
in-process test phone; they never send SMS.

## How sending works

`handsetbridge_send_sms` writes a `queued` ledger row, then the live phone hub
claims it in a transaction (`dispatched`, with a fresh delivery token and the
SIM's current binding epoch) and only afterwards writes the `command` frame to
the device's WebSocket. A command is dispatched when:

- the device is online with `sending_enabled`, immediately after creation; or
- the phone connects (`hello`) and the command is still queued.

At claim time the gateway checks the originating key's current send grant,
phone and SIM permissions, expiry and the active SIM binding. A command that
fails those checks is not sent: an
expired one becomes `expired` (checked when claimed, read or cancelled, and
periodically for apps subscribed to send status); one whose grant is gone or whose SIM is absent
stays queued. Nothing is dispatched while the phone reports
`sending_enabled: false`; the phone must reconnect to change that flag.

A command the phone has acknowledged (`command.received`, any `command.report`,
or listing it in `hello.known_commands`) is **never** dispatched again. A
command still unconfirmed after a reconnect is redelivered once per
reconnect with a rotated token, so a lost frame does not strand it; the phone
deduplicates by `command_id`. Reports move the ledger forward
(`submitted` → `delivered` / `failed` / `outcome-unknown`), may carry per-part
results and a reason, and later reports may refine `outcome-unknown`. A
cancellation of a dispatched command is forwarded as `command.cancel`, and is
honoured only if the phone reports `cancelled` with `not_attempted: true`.

`allow_queue: false` requires the device to be online with sending enabled
(`DEVICE_OFFLINE`, `SENDING_PAUSED`) and expires after two minutes unless
`expires_at` is given. `allow_queue: true` requires `expires_at` (seven days
at most) and waits for the phone. `wait_ms` (0 to 10000, polled) makes the call
return once the command moves past `queued`/`dispatched`.

A per-user hourly send budget (`serve --max-sends-per-hour`, default 60, must
be at least 1) is counted from the ledger and yields `RATE_LIMITED`. Apps can
have a lower per-key limit shared by JSON and MCP.
Idempotent replays of an existing command are not counted.

Tool errors begin with a stable code: `INVALID_ARGUMENT`, `NOT_FOUND`,
`DEVICE_OFFLINE`, `SENDING_PAUSED`, `SIM_UNAVAILABLE`, `RATE_LIMITED`,
`IDEMPOTENCY_CONFLICT`, `TOO_LATE`.

## Building the MCP App UI

From the repository root, generate the UI bundle and its bundled-dependency
license notices with:

```sh
cd gateway/mcp_app
npm ci
npm run build
```

Commit the generated `dist/index.html` and
`dist/THIRD_PARTY_NOTICES.md`: the Go server embeds the HTML, and the Docker
image installs the notices under `/usr/share/licenses/handsetbridge-gateway/`.

## Verification

Run the full SQLCipher integration suite and `go vet` in the pinned container:

```sh
docker build --platform linux/arm64 --target test \
  -f Dockerfile -t handsetbridge-gateway-phase2-test:local .
```

The test stage checks package and command tests with Go's race detector and
SQLCipher, then runs `go vet`. The regular local SQLite build is intentionally
rejected by `OpenVault`; do not replace SQLCipher with plain SQLite to make a
local test pass.

## Local container

For [one-command setup](../docs/phase-2/deployment.md#one-command-setup),
run `../setup.sh` from this directory. It handles the following manual steps,
including the private owner enrollment token.

To install manually, build the runtime image for the host architecture:

```sh
docker build --target runtime -t handsetbridge-gateway:local .
mkdir -p data tls secrets backups
```

The container runs as UID/GID `10001`, so make `data/` writable by that
identity, keep database keys in a separate `secrets/` mount, and make the TLS private key readable by it while keeping the key
owner-only. Put the certificate chain at `tls/fullchain.pem` and its private
key at `tls/tls.key`. For a typical Linux host:

```sh
chmod 0700 data secrets backups
sudo chown 10001:10001 data secrets backups
chmod 0600 tls/tls.key
sudo chown 10001:10001 tls/tls.key
```

Initialize the encrypted store and key, start the gateway, then run operator
commands inside the running container (the database is shared through SQLite
WAL, so use `exec` rather than a second container on the same volume):

```sh
docker compose --profile tools run --rm setup
docker compose up -d gateway
docker compose exec gateway handsetbridge-gateway setup-admin \
  --db /data/gateway.db --key-file /secrets/db.key
```

Use the token in the [private portal](../docs/phase-2/deployment.md#private-owner-portal)
to [enroll the owner with MFA](../docs/phase-2/deployment.md#create-the-admin-account-and-enable-mfa),
[pair a phone](../docs/phase-2/deployment.md#add-an-android-device) and issue
scoped keys. Alternatively, these CLI commands create an unrestricted
metadata key and a pairing link. Replace `sms.example.com` with the gateway
hostname your phone can reach:

```sh
docker compose exec gateway handsetbridge-gateway create-api-key \
  --db /data/gateway.db --key-file /secrets/db.key \
  --client-name local-agent --grants metadata
docker compose exec gateway handsetbridge-gateway create-pairing-code \
  --db /data/gateway.db --key-file /secrets/db.key \
  --origin https://sms.example.com
```

The API key is printed once. Keep it out of shell history, logs and support
requests. `create-pairing-code --origin` also prints a
`handsetbridge://pair?origin=...&code=...` link that the Android app opens (or
accepts pasted) to prefill the gateway origin and code. The origin must be the
HTTPS address the phone can reach. On the phone, `localhost` points to the
phone itself. The Compose port is bound to host loopback only; do not expose it
publicly without configuring an owner-managed HTTPS/WSS ingress and reviewing
its authentication and firewall rules. A multi-architecture runtime build can
be exported locally with Buildx for `linux/amd64` and `linux/arm64`:

```sh
docker buildx build --platform linux/amd64,linux/arm64 --target runtime \
  -t handsetbridge-gateway:local --output type=oci,dest=./handsetbridge-gateway.oci.tar .
```

No image is published by these commands. The database-key mount is read-only
for normal operation; the network-disabled, one-off `setup` service has a
writable key mount solely for initialization. Do not rely on `compose run -v`
to change the gateway's existing read-only mount.
The build context allowlist excludes data, backups, TLS keys, secrets and environment
files; runtime binaries are root-owned and execute as UID/GID 10001.

## Encrypted backup and recovery

Create a new snapshot directory using the binary matching the live schema.
`backup` refuses to migrate a live store under an older running server.
SQLCipher export includes a consistent committed snapshot, including data
currently in WAL, FTS and command history. Do not copy a running database file
without its transactional snapshot mechanism.

```sh
docker compose run --rm --volume ./backups:/backups:rw gateway backup \
  --db /data/gateway.db --key-file /secrets/db.key \
  --snapshot /backups/checkpoint-1

docker compose run --rm --volume ./backups:/backups:ro gateway restore \
  --db /data/restored.db --key-file /secrets/db.key \
  --snapshot /backups/checkpoint-1
```

The snapshot contains `vault.db` and `manifest.json`, never the database key.
Keep an independent, protected copy of the key outside the backup archive.
Losing the key makes recovery impossible. The manifest's SHA-256 detects
incomplete transfers; authenticated SQLCipher page checks, database integrity
and foreign-key checks are also required during restore.

Restore never overwrites an existing database or modifies the snapshot. It
validates and migrates a private staging copy, revokes all restored API/device
credentials, discards webhooks and queued notifications, clears owner
enrollment and sessions, consumes old pairing codes and marks pending sends
`outcome-unknown`. Even a snapshot's `queued` command may have been attempted
after the snapshot was taken; it must not be replayed. Only after these changes
are durable is the new database published using a no-overwrite hard link.
An interrupted restore can leave a private `.handsetbridge-restore-*` directory,
but not an unreconciled database at the requested destination. Do not serve a
staging file. Recovery requires a filesystem supporting hard links and fsync.

Stop the old gateway before switching the Compose `--db` argument to
`/data/restored.db`. Use that same path in `setup-admin --db /data/restored.db
--key-file /secrets/db.key` to enroll again, then issue new app keys. Devices appear
as `restore-required`; seamless device reauthorization/history merging remains
future work. This is operator recovery, not automatic resumption of sending.
Keep the original database until recovery is verified.

## Implemented command and endpoint surface

- `init` creates the encrypted database and a private 32-byte database key,
  then initializes the current single local user as `local-user`. The installer
  uses `--if-missing` to keep an existing pair. A missing half stops setup.
  The gateway checks that the key decrypts the database when it starts.
- `setup-admin [--if-needed | --reset-mfa] [--origin https://host]` prints a
  15-minute token for private enrollment. `--if-needed` leaves an enrolled
  owner alone. `--origin` sets the initial phone-facing address for enrollment.
  Existing owners must explicitly reset for recovery. This invalidates the old
  password, authenticator and session. No password-only mode is available.
- `create-api-key --client-name NAME [--grants metadata,bodies,send,contacts]
  [--expires-in 720h]` issues a high-entropy client key, stores only its hash,
  and prints the secret and its key ID once. CLI-created and upgraded keys apply
  their grants to all of the owner's phones and SIMs until narrowed in Apps.
- `revoke-api-key --key-id ID` revokes a client key; it stops authenticating on
  the next request.
- `create-pairing-code [--expires-in 10m] [--origin https://host:8443]` creates
  a one-time phone pairing code (10-minute default; maximum one hour) and prints
  it once. With `--origin` it also prints the
  `handsetbridge://pair?origin=<url-encoded origin>&code=<code>` link. The
  origin must be a bare `https` origin.
- `list-devices` lists paired devices with sync state, sending flag, app version,
  last sync and active SIM count. It never prints credentials and, unlike the
  MCP tool, keeps showing revoked devices (`sync_state=revoked`).
- `revoke-device --device-id ID` revokes a device credential. Queued commands
  for it become `cancelled` and dispatched ones `outcome-unknown`. A running
  gateway checks credentials on the next frame (at most once a second) and every
  10 seconds, then sends `DEVICE_REVOKED` and closes the socket (1008). MCP
  clients treat the device as unknown from then on: it is no longer listed and
  `handsetbridge_send_sms` returns `NOT_FOUND: device not found` for it, with or
  without `allow_queue`. Its already-synced history stays readable and
  searchable (`freshness` shows it as `sync_state: "revoked"`, not online, not
  sending, no SIMs), and `get_send_status` / `cancel_send` keep working for
  commands that existed before the revocation.
- `serve` requires TLS certificate and key files; it binds to loopback by
  default (`127.0.0.1:8443`).
  - `--db`, `--key-file`, `--tls-cert`, `--tls-key` (required)
  - `--listen ADDR` (default `127.0.0.1:8443`)
  - `--admin-listen ADDR` (disabled unless supplied; Compose publishes it to
    `127.0.0.1:9443` only). Use a separate trusted host name for the portal.
  - `--max-sends-per-hour N` (default 60; at least 1, unlimited is not
    supported)

  It logs structured connection, dispatch and report events to stderr using
  device and command IDs only; API keys, tokens, pairing codes, SMS bodies and
  recipients are never logged.
- `backup` creates a new encrypted snapshot directory with a checksum manifest.
- `restore` creates a new reconciled database without restoring sending authority.
- `POST /api/v1/<operation>` provides the same twelve operations without the MCP
  envelope or handshake. Both interfaces use the same grant checks, scope
  filters, hourly budgets, command ledger and dispatch path.
- `POST /mcp` exposes `handsetbridge_list_devices`,
  `handsetbridge_list_conversations`, `handsetbridge_read_messages`, and
  `handsetbridge_search_messages`, plus `handsetbridge_send_sms`,
  `handsetbridge_get_send_status`, and
  `handsetbridge_cancel_send`. With the `contacts` grant it also exposes
  `handsetbridge_search_contacts` and `handsetbridge_get_contact`, adds
  `contact_name`/`contact_id` to message and conversation results, and accepts
  `contact` in `handsetbridge_send_sms` (exact name or `contact_id`; an unknown
  or shared name, or a contact with several numbers and no `contact_number`,
  fails instead of guessing). Contacts come from the phone's opt-in, read-only
  `contacts.snapshot` sync and are deleted when the phone is revoked or stops
  sharing. With `contacts_write` too it exposes `handsetbridge_update_contact`,
  `handsetbridge_create_contact` and `handsetbridge_get_contact_edit`: edits are
  recorded (schema v13, also the owner's audit log), sent only to a connected
  phone whose user turned on Allow contact edits, applied by the phone within
  two minutes and reported back; contacts are never deleted. Message
  cursors are bound to the calling key, permissions and filters. Body access is
  grant-checked. `handsetbridge_list_devices` returns, per device, `online`
  (a live socket right now), `sending_enabled`, `contact_edits_enabled`,
  `app_version`, `sync_state`,
  `last_sync_at` and the SIM inventory (`sim_id`, slot, carrier, display name,
  `epoch`, `active`).
  Send requests require the send grant and an
  `active` SIM of the named device. `handsetbridge_get_send_status` returns the state
  history, `parts` (per-SMS-part results), `reason` and
  `cancellation_requested`.
  Conversation listing requires one `device_id` and an explicit `sim_id`;
  `sim_id: null` selects unknown-SIM messages, not all SIMs. Summaries contain
  counts and the latest message, whose body is omitted without a body grant.
  Conversation cursors bind user/client/scope/body access and device message
  revision. If messages change, restart without the cursor rather than
  expecting a silently reshuffled page.
- `POST /phone/pair` exchanges a valid pairing code for device credentials.
  An optional lowercase-UUID `request_id` makes a lost response recoverable:
  repeating the same code and `request_id` within 15 minutes, before the device
  has ever opened `/phone/ws`, rotates the device secret and returns the same
  device and stream again; otherwise a consumed code is `401`. Attempts are
  limited per client address (10 per minute; IPv6 by /64) with `429` and
  `Retry-After`. When the TCP peer is a loopback or private address (the bundled
  Caddy or another local reverse proxy), the limiter keys on the rightmost
  `X-Forwarded-For` entry; public peers cannot set it.
- `GET /phone/ws` authenticates a device bearer credential in the upgrade
  header and speaks protocol v1: `hello` / `hello_ack`, pipelined
  `message.upsert` frames acknowledged cumulatively with `ack` after commit,
  `sync.complete`, `command` delivery, `command.received`, `command.report` /
  `command.ack`, `command.cancel` and `error` frames. Identical replay is
  acknowledged; changed replay, sequence gaps, stream mismatches and malformed
  frames are fatal (close 1008). Frames are limited to 256 KiB. One connection
  per device is kept: a new one replaces the old with close code 4001. The
  gateway pings every 30 seconds and drops a phone that does not answer within
  15 seconds. A phone's messages become searchable and readable through the MCP
  tools as soon as they are acknowledged; `sync_state` moves from `paired` to
  `backfilling` (hello with `backfill_pending`) to `ready`.
- Every `message.upsert` carries a required `message_key` (1-64 characters of
  `[A-Za-z0-9:._-]`): the phone's stable identity for that message. The
  gateway derives the stored `message_id` from `(user, device, message_key)`
  (`msg_` plus a SHA-256 hex digest, opaque to clients), so uploading the same
  message again with a new `event_id` updates it in place (SIM binding,
  conversation, body, read state, time and full-text entry) instead of adding
  a duplicate. A rewound, widened or post-restore re-upload therefore
  leaves the message and conversation counts unchanged, and an upload that
  changes nothing does not even invalidate open pagination cursors. A frame
  without a valid key is malformed (close 1008). The gateway keeps no outgoing
  message row of its own for a send: the phone uploads it as key
  `c<command_id>`, giving exactly one outgoing row per send. Messages stored
  before keys existed keep their old ids and are not merged with a later
  keyed re-upload; wipe and re-pair a development database instead of mixing
  the two.

Device credentials and API keys are secrets: never put them in URLs or logs.
Issue single-use pairing codes through the CLI or the MFA-protected portal.
Protect the pairing QR and deep link like the code itself. Browser `Origin`
headers are rejected on the app, MCP, pairing and WSS endpoints. The separate
private management listener requires a matching browser origin for its operations.

Current fixed operational bounds include 50 default/200 maximum records per
page, a 256 KiB serialized page limit, 4096 characters per send request and a
seven-day maximum queue lifetime. The queue horizon is not yet owner-configurable.
Configurable safeguards, concurrency/disk watermarks, retention and automatic
pre-upgrade backup checks remain required before production deployment.

## Known limitations

- The phone must reconnect for a changed `sending_enabled` flag to take effect.
  `sending_enabled` of an offline device is its last reported value.
- If writing a `command` frame fails after the claim committed, the command
  stays `dispatched` and is only redelivered after the next hello if the phone
  never confirmed it.
- A dispatched command whose API client lost its send grant is not redelivered.
- `wait_ms` polls the ledger every 50 ms rather than being event driven.
- The hourly budget counts every ledger row in the last hour, including
  cancelled and expired ones.
- The CLI and a running `serve` open the same database through SQLite WAL; run
  CLI commands with `docker compose exec` in the serving container.
- A restored database does not resume sending; devices must be paired again.
