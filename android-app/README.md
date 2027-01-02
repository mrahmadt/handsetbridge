# HandsetBridge for Android

HandsetBridge connects a phone to an owner-operated gateway. The phone uploads
its SMS history to the gateway and carries out the SMS sends the gateway
dispatches, while the user's normal SMS app stays the default. The wire format
is [`docs/phase-2/protocol.md`](../docs/phase-2/protocol.md) (protocol v1). This
is the production app project; `prototype/android` remains the Phase 1
feasibility probe.

Package `io.github.mrahmadt.handsetbridge`, Kotlin 2.2, Jetpack Compose
Material 3, `minSdk` 31, `compileSdk` 37.1, `targetSdk` 37.

## What the app does

- **Pairs** with the gateway (`POST /phone/pair` over HTTPS). Tap **Scan pairing
  QR code** to read the portal's QR with CameraX and ZXing on the phone. No
  image is saved or uploaded. You can also open or paste the
  `handsetbridge://pair?origin=...&code=...` link, or enter the details manually.
  Check the gateway address and tap **Pair phone** to submit. The app saves a
  `request_id` (UUID) before the request and reuses it when retrying the same code.
- **Keeps a connection** from a foreground service to `<origin>/phone/ws` with
  `Authorization: Bearer <device_token>`: `hello` / `hello_ack`, a 25 s ping,
  jittered exponential reconnect (1 s to 60 s, reset after 60 s of stable
  connection), and an immediate retry when the network comes back. A 401/403 stops
  reconnecting and shows "re-pair required". The service starts after pairing, when
  the app opens while paired, and on boot or app update (unless paused).
- **Syncs SMS** (inbox and sent) from `content://sms`, read-only. It backfills the
  window the gateway chooses (`window_start`, default 90 days), newest first, with
  a resumable `(date, _id)` checkpoint, pipelines up to 100 unacknowledged
  `message.upsert` frames, deletes acknowledged rows, and sends `sync.complete`
  once everything enqueued is acknowledged. Every frame carries a stable
  `message.message_key` (`p<provider _id>:<date ms>` for a provider row,
  `c<command_id>` for a message the app sent for the gateway); the gateway derives
  the stored message from it and updates in place, so re-uploading a message is
  idempotent. A key that would break the protocol grammar (1-64 characters of
  `[A-Za-z0-9:._-]`) is never sent: the row is recorded as unsyncable instead of
  producing a frame the gateway would reject. New messages arrive through a
  `ContentObserver`; a reconcile scan runs about every 15 minutes while connected
  and on each reconnect.
- **Reports SIMs** from `SubscriptionManager`. A SIM key is the sha256 hex of
  `slot|carrierId|mccmnc|subscriptionId`. ICCIDs, IMSIs and phone numbers are never
  read.
- **Sends SMS on the gateway's command**, only when "Allow remote sending" is on.
  See [Send safety](#send-safety).
- **Shares contacts, only when "Share contacts with your gateway" is on** (off by
  default). See [Contact sharing](#contact-sharing).
- **Applies contact edits from the gateway, only when "Allow contact edits" is
  also on** (off by default). Contacts are never deleted. See
  [Contact edits](#contact-edits).
- **Shows a dashboard**: connection state, last sync and backfill progress, SIMs,
  remote-sending switch and hourly limit, the contact-sharing and contact-edit
  switches and status, the account new contacts are saved to, recent contact
  edits, recent sends (state and masked recipient, never text), a permissions checklist
  with rationale, a battery-optimization prompt, "Pause everything", and "Unpair
  this phone".

## Permissions

| Permission | Why |
| --- | --- |
| `INTERNET`, `ACCESS_NETWORK_STATE` | Gateway connection and reconnect on network changes. |
| `ACCESS_LOCAL_NETWORK` (API 37+, runtime) | Android 17 blocks traffic to private addresses without it (shown as **Nearby devices**). Requested at pairing only when the gateway host resolves to a local address (RFC 1918, link-local, 100.64/10, IPv6 ULA, or `.local`). |
| `CAMERA` (runtime, optional) | Only requested when you tap **Scan pairing QR code**. Cancel or deny access to use the link or manual entry instead. |
| `FOREGROUND_SERVICE`, `FOREGROUND_SERVICE_REMOTE_MESSAGING` | The connection service (`foregroundServiceType="remoteMessaging"`). |
| `RECEIVE_BOOT_COMPLETED` | Restart the service after reboot or app update. |
| `POST_NOTIFICATIONS` (API 33+, runtime) | The status notification. The service still runs if it is denied. |
| `READ_SMS` (runtime) | Backfill and observe SMS. Without it nothing is uploaded. |
| `READ_PHONE_STATE` (runtime) | SIM inventory. Without it the gateway sees no SIMs and sends are refused. |
| `SEND_SMS` (runtime) | Only needed when remote sending is on. |
| `READ_CONTACTS` (runtime, optional) | Only requested when you turn on **Share contacts with your gateway**. |
| `WRITE_CONTACTS` (runtime, optional) | Only requested when you turn on **Allow contact edits**. Used only to apply the gateway's contact edits while that switch is on. |
| `REQUEST_IGNORE_BATTERY_OPTIMIZATIONS` | Lets the user exempt the app so Android does not pause the connection. |

The app never asks for the default-SMS role, `RECEIVE_SMS`, MMS, `GET_ACCOUNTS`
or screen recording. Each runtime permission is explained in the app before the
system dialog appears. On Android 15 and later, Android blocks `READ_SMS` and
`SEND_SMS` for an app installed from a downloaded file until the owner taps
**⋮ → Allow restricted settings** in its app info; that menu item appears only
after the app has asked once. The app's permission dialog explains this when
Android refuses. Verified on Android 15 and 17 emulators; Android 13 grants SMS
normally. The status notification doesn't require access to other apps'
notifications.

## Send safety

Sending is **off by default**. When on, the gateway's `command` frames follow the
order in `docs/phase-1/architecture.md` and `docs/phase-2/protocol.md`:

1. Persist the command, then send `command.received`.
2. Re-check locally: not expired, sending enabled, hourly budget (default 30,
   range 1 to 200, counted on this phone), phone clock within 5 minutes of the
   gateway's `server_time` (fail closed), SIM key present and `sim_epoch` equal to
   the latest `hello_ack`, `SEND_SMS` granted, 1 to 20 message parts.
3. Commit the **attempt marker** in the database **before** calling `SmsManager`.
4. Send with the subscription-specific `SmsManager` (`divideMessage` plus
   `sendMultipartTextMessage`, sent and delivery `PendingIntent`s carrying the
   command id and part index) and track each part.
5. Report with `command.report`, retrying with the same `event_id` until
   `command.ack`.

An attempted command is never retried or resent. After a restart, a command with
an attempt marker and no result is reported `outcome-unknown`
(`restart_after_attempt`); one that was only received is re-evaluated normally.
Part callbacks that never arrive turn into `outcome-unknown` after 10 minutes.
`command.cancel` is honored until the attempt marker exists. Message text is
dropped from the database once a command is rejected, cancelled, or submitted, and
at the latest after 24 hours. It is never logged or shown.

Android also writes messages sent through `SmsManager` into the SMS provider. The
app uploads its own outgoing copy after submit, and suppresses the provider's
duplicate (matched by a short-lived hash of recipient and text, never stored as
text) so the gateway receives each sent message once.

## Contact sharing

Sharing is **off by default**. Turning it on asks for `READ_CONTACTS`. Sharing
alone never changes contacts; see [Contact edits](#contact-edits) for that.
Once the gateway's `hello_ack` carries `features.contacts`, the phone reads
`ContactsContract` (`ProviderContactsSource`) and uploads a full snapshot as
`contacts.snapshot` frames, as specified in `docs/phase-2/protocol.md`. A gateway
that doesn't advertise `features.contacts` never receives a contact frame, and the
dashboard says "Gateway update needed".

- **What is shared:** names (display, given, family, nickname), organization and job
  title, phone numbers and email addresses with a `mobile`, `home`, `work`, `other`
  or custom label. Never notes, photos, addresses, birthdays or account names.
  Contacts with neither a number nor an email are skipped.
- **Limits** are applied by truncating or dropping, never by sending an invalid
  frame. Text has lone surrogates replaced and control characters stripped;
  counts and lengths follow the protocol (20,000 contacts, 20 numbers and 20 emails
  per contact, identical numbers de-duplicated). A number or email over its
  length limit is dropped, not shortened, because a cut value would be wrong. The
  phone also caps one snapshot at 12 MiB and cuts the rest of the key-sorted list,
  so OkHttp never closes a socket over an oversized send queue.
- **Digest:** contacts are sorted by `contact_key` (`c<Contacts _ID>`) and the
  digest is the SHA-256 of a canonical serialization of the final content, so equal
  sets always produce the same digest. The phone sends a snapshot only when its
  digest differs from the gateway's, which it learns from `hello_ack` and
  `contacts.ack`. One snapshot is in flight at a time; a change made meanwhile is
  sent after the ack.
- **When:** after `hello_ack`, after the SMS backfill drains (contacts never delay
  SMS sync or `sync.complete`), when the switch or the permission changes, and
  after the address book changes (a `ContentObserver` debounced to 30 seconds). The
  provider is read off the main thread.
- **Turning it off**, or revoking the permission, sends an empty snapshot that
  removes the gateway's copy. If the phone is offline at that moment, the next
  connection sends it. Unpairing while sharing is on tells you that the gateway
  keeps its copy until it is cleared there.
- **Privacy:** contacts are not stored in Room or SharedPreferences (only the
  on/off switch is), are not logged, and every class holding them has a redacting
  `toString`. The one exception is the edit list described below.

## Contact edits

"Allow contact edits" sits under the sharing switch, is **off by default**, and
can only be on while sharing is on (turning sharing off turns it off too).
Turning it on shows what it allows, then asks for `WRITE_CONTACTS`. While it is
on, edits apply without a prompt and each one is listed under **Recent contact
edits**. The wire format is the "Contact edits" section of
`docs/phase-2/protocol.md`.

- **Gating:** `edits_enabled` is sharing on, edits on, and both contact
  permissions granted. The phone sends `contacts.settings` right after
  `hello_ack` and whenever that value changes (no reconnect), but only to a
  gateway whose `hello_ack` carries `features.contact_edits`. Other gateways never
  receive a contact-edit frame, and the dashboard says "Gateway update needed".
- **Order** (`edits/ContactEditExecutor.kt`): persist the edit by `edit_id` (a
  duplicate re-sends the stored result, or is ignored while in progress); check
  `expired` (against the gateway-corrected clock), then `edits_disabled`,
  `permission_denied`, a malformed edit (`invalid`), `not_found`, and finally
  `conflict`, `read_only` or `invalid` while planning the change; commit
  the **attempt marker**; run one `ContentResolver.applyBatch`; persist the
  result; send `contact.edit.result` and repeat it after every reconnect until
  `contact.edit.ack`. An `error` frame with `INVALID_REPORT` and the same
  `edit_id` stops the repeats. After an applied edit a fresh contacts snapshot is
  sent without the 30-second debounce. An edit with an attempt marker and no
  result after a restart, or after an interruption in the same process (the
  engine stopping, or the result failing to save), is reported
  `outcome-unknown` (`restart_after_attempt`) and never applied again.
- **Planning** (`edits/ContactEditPlanner.kt`, pure Kotlin): `base` values are
  compared with the contact after the same cleanup the snapshot uses, so a
  contact changed on the phone since the gateway's copy fails with `conflict`.
  `set` fields go to the raw contact the name comes from when it is writable,
  else the first writable one. When that raw contact has no row of the field's
  kind, the writable row the contact shows is changed instead, and a row is
  inserted only when there is none to change. Name changes update
  the given and family name and let the provider rebuild the display name.
  `remove_*` delete matching rows from writable raw contacts; a value that only a
  read-only account (for example WhatsApp) holds fails with `read_only`, and a
  value that is not on the contact fails with `conflict`. `add_*` skip values the
  contact already has. Numbers match the way the gateway matches them (an
  international number and a local one match when the local digits, at least 7,
  end the international digits); emails match case-insensitively. An edit that
  would leave the contact without a name, a number or email, or over a snapshot
  limit fails with `invalid`. Contacts are never deleted.
- **New contacts** go to the account shown under "New contacts are saved to":
  the first Google account by default, else "This phone only". Writable accounts
  are found without `GET_ACCOUNTS`: accounts seen in `RawContacts` whose contacts
  sync adapter supports uploading, plus this phone. Read-only accounts are never
  offered or written.
- **Stored on the phone:** each edit's row in Room (`contact_edits`) keeps the
  app's name, the contact's name, a short summary such as "added a number,
  changed job title" and the result. The requested values (including numbers
  and emails) are kept only until the edit has a result. The list keeps the 50
  newest edits, never shows a number or email, and is wiped on unpair.

## Pause and unpair

"Pause everything" closes the connection and stops the service and sync; it
persists across reboots until resumed. Sends already handed to the carrier still
finish. "Unpair this phone" asks for confirmation, stops the service, and wipes the
credentials and the local database.

## Storage

- Device token, origin and the pending pairing `request_id`: AES-GCM with an
  Android Keystore key (`PairingCredentialStore.kt`). Backup and device transfer
  are disabled.
- Synced-message map, outbox (contiguous `seq`, one persisted `event_id` per row),
  commands, the send log, and contact edits: Room (`data/`), written
  transactionally. Schema changes use Room migrations (`BridgeMigrations`), never
  a destructive reset.
- Settings ("Allow remote sending", "Share contacts with your gateway", "Allow
  contact edits", the account for new contacts, hourly limit, pause):
  `BridgeSettings` (SharedPreferences). The only contact data stored on the phone
  is the edit list described under [Contact edits](#contact-edits).

## Network trust

Release builds trust only the system CA store and require HTTPS; cleartext is
disabled. The release manifest has no network security config.

**Debug builds only** can additionally trust a private development CA. The
`scripts/make-dev-tls.sh` script writes it to the gitignored
`app/src/devCa/res/raw/handsetbridge_dev_ca.crt`. When that file exists,
`app/build.gradle.kts` adds `app/src/devCa/` to the debug source set, and its
manifest wires up a `<debug-overrides>` block in
`res/xml/network_security_config.xml`. Without the file, for example in a fresh
clone, the debug build trusts only system CAs, like the release build.
Rebuild the debug APK after you create or replace the CA.

## Build, test, install

For a first installation, follow the [gateway and owner setup](../docs/phase-2/deployment.md#one-command-setup)
and [Android pairing steps](../docs/phase-2/deployment.md#add-an-android-device).
Scan the owner enrollment QR in your authenticator. Scan the **Pair phone**
QR in HandsetBridge on the Android device you want to connect.

JDK 17 and the Android SDK are required.

```sh
export JAVA_HOME=$(/usr/libexec/java_home -v 17)
./gradlew testDebugUnitTest testReleaseUnitTest assembleDebug assembleRelease lintDebug lintRelease
```

Add `assembleDebugAndroidTest` to also compile the instrumented test APK. Do not
run `connectedAndroidTest` unless a device or emulator you own is the only one
attached.

- Debug APK: `app/build/outputs/apk/debug/app-debug.apk` (local debug key).
- Release APK: `app/build/outputs/apk/release/app-release.apk` when signing is
  configured, otherwise `app-release-unsigned.apk`. Signing values come from
  `HB_RELEASE_STORE_FILE`, `HB_RELEASE_STORE_PASSWORD`, `HB_RELEASE_KEY_ALIAS`
  and `HB_RELEASE_KEY_PASSWORD`, or the gitignored
  `release-signing.properties` (`storeFile`, `storePassword`, `keyAlias`,
  `keyPassword`). A partial configuration fails the build. The signing key
  never belongs in the repository; see [Releasing](../docs/RELEASING.md).
- [Verify the APK](../docs/RELEASING.md#verify-the-draft-apk) with the expected
  version and the owner's `HB_RELEASE_CERT_SHA256` fingerprint.

Install a debug build on a specific device:

```sh
adb -s <serial> install -r app/build/outputs/apk/debug/app-debug.apk
```

Always pass `-s <serial>`; with several devices attached adb otherwise refuses or
picks the wrong one.

## Tests

JVM unit tests (`app/src/test`) run the protocol logic against an in-memory store
and fake socket, clock, SMS provider, SIM inventory and SMS sender, so the state
machines are tested without a device:

- frame codec, pairing client and link parsing;
- hello, ack, resume and rewind, pipelining and ack retirement, stable replay of
  `event_id`s, `message_key` on every frame (same key and new `event_id` on a
  rebind or rewind re-upload);
- reconnect backoff schedule and the connection supervisor;
- command handling order, including crashes after persist, after the attempt
  marker, and mid-callback; rate budget; clock skew; SIM mismatch; cancel before
  and after the attempt; report retry until `command.ack`; duplicate suppression
  for the provider copy of a sent message;
- contact snapshots: exact JSON fields, limits and sanitization, chunking by UTF-8
  size, digest determinism, and the session rules (nothing sent while sharing is
  off, the permission is missing or the gateway lacks `features.contacts`; send,
  skip, clear and resend by digest; one snapshot in flight; contacts after SMS);
- contact edits: the new frames, `contacts.settings` gating and updates without
  a reconnect, each result and reason, dedupe, restart after the attempt marker,
  result retry until ack, `INVALID_REPORT`, the edit planner (writable and
  read-only raw contacts, number matching, conflicts, limits) and the Room
  migration;
- one WebSocket round trip against an OkHttp `MockWebServer` over TLS.

A command for any channel other than SMS fails before it reaches the radio.
Debug and release builds run the same suite.

## Known limitations

The app supports SMS only. It doesn't sync MMS or RCS. Contacts change only
through "Allow contact edits" and are never deleted.

- The contacts provider side of edits (`ProviderContactEditor`) needs a real
  device to test: raw contact writability, display name rebuilding, the account
  of new contacts, and how other apps' accounts react are not covered by the JVM
  tests.

- Message bodies longer than 4096 characters are truncated without a signal.
- Rows uploaded before the SIM permission or the first `hello_ack` carry an empty
  `sim_id`. When a SIM binding is later added or changed, the app rewinds the
  backfill and uploads the history again with the right `sim_id`: same
  `message_key`, fresh `event_id`, so the gateway updates each message in place.
  Bindings are remembered cumulatively, so a removed SIM's rows keep their old
  `sim_id`. Frames still queued with the old empty `sim_id` are replaced by the
  later frame with the same key. The gateway must implement `message_key` (see
  `docs/phase-2/protocol.md`); against a gateway that still keys messages by
  `event_id` the re-upload would duplicate history.
- Outbox rows queued by a build that predates `message_key` get a key on the next
  `hello_ack` (from their source, else derived from their `event_id`), so an
  upgrade never replays a frame the gateway rejects.
- The gateway's `max_sends_per_hour` is parsed but not enforced locally; the local
  hourly limit is independent.
- Delivery receipts depend on the carrier; a missing receipt leaves the command at
  `submitted`.
- Some manufacturers restrict foreground services or background starts beyond
  what the battery-optimization exemption removes; the app recovers the next time
  it is opened or the device reboots.
