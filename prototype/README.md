# Disposable Phase 1 probe

This is a laboratory instrument, **not HandsetBridge v1**. Do not expose it
publicly or use personal message archives for new experiments. Initial builds
sent no SMS; subsequent owner-authorized Surface Duo tests include a
carrier-confirmed send. See the [dated evidence](../docs/phase-1/evidence.md).
No default SMS role is requested or changed.

## What it exercises

- Read-only SMS-provider keyset pages, default 90-day window, checkpointed resume.
- Provider row ID plus device-keyed fingerprint; read-state metadata retained.
- Incoming broadcast PDU assembly; provider observation while the visible
  service runs; manual reconciliation.
- Explicit on-phone SIM selection and consent, durable pre-send attempt,
  per-part sent/delivery callbacks, one-shot enable and 30-second test cooldown.
- Version 0.0.2 adds per-part radio error codes and callback timestamps,
  latest-send diagnostics, and a user-initiated metadata-only JSON export.
- Outbound WSS, normal TLS validation, heartbeat/ACK timeout, network callbacks,
  jittered reconnect, SQLite telemetry outbox, durable gateway receipt ACKs.

Incoming `incoming` telemetry is a **broadcast observation**, not a second
customer `sms.received` event. `provider` telemetry is a canonical-provider
observation. They deliberately remain separate so the experiment can expose
timing/deduplication difficulties. The final matching algorithm, restore
ambiguities and deletion reconciliation are not implemented here.

## Build on a development machine

Android needs JDK 17 and Android SDK platform 37.0/build tools. The wrapper is
pinned to Gradle 9.3.1 with the published distribution SHA-256; AGP 9.1.1 uses
built-in Kotlin 2.2.10. Dependencies resolve through Google/Maven Central.

```sh
cd prototype/android
./gradlew --no-daemon testDebugUnitTest assembleDebug assembleRelease lintDebug
```

For SQLite instrumentation, build `assembleDebugAndroidTest`, install both
debug APKs on an isolated emulator, and run:

```sh
adb -s TEST_EMULATOR install -r app/build/outputs/apk/debug/app-debug.apk
adb -s TEST_EMULATOR install -r app/build/outputs/apk/androidTest/debug/app-debug-androidTest.apk
adb -s TEST_EMULATOR shell am instrument -w -r \
  -e class org.example.yana.probe.ProbeStoreTest,org.example.yana.probe.SendResultReceiverTest,org.example.yana.probe.MainActivityStartupTest \
  org.example.yana.probe.test/androidx.test.runner.AndroidJUnitRunner
```

Storage tests use uniquely named synthetic databases. The callback test uses
the isolated emulator app's store, injects a synthetic PendingIntent result,
and removes its own command/part/outbox records. The startup test requires
READ_SMS, RECEIVE_SMS, READ_PHONE_STATE and SEND_SMS to remain denied while the
activity launches successfully. None of the tests invokes SmsManager. Run
them only on the isolated emulator. `am instrument` can return shell exit 0
even when tests fail: require `OK (9 tests)` and no failure/crash result. This
ADB route is a software check, never normal-install evidence.

Outputs:

- `app/build/outputs/apk/debug/app-debug.apk`: development-signed, not release
  evidence. The extended emulator run used a separate debug build with a
  temporary lab-only trust anchor.
- `app/build/outputs/apk/release/app-release-unsigned.apk`: unsigned and therefore
  **not installable as a release artifact until signed** by approved secure
  tooling. No release keystore/password configuration is in this project.
- `../dist/yana-probe-0.0.2-phase1-unsigned.apk`: versioned copy of that update;
  verify it with the adjacent `.sha256` file before signing.

Use the existing secure signer when the owner authorizes it. Sign a copy, verify
certificate identity and APK signatures, record SHA-256 and install normally
from the phone's browser/file manager. Do not paste signing secrets into chat
or put them in command arguments, source, environment logs, or Gradle files.
The throwaway `org.example.yana.probe` package must not become the product's
stable package merely because it was used for this experiment.

### Upgrade the existing probe without losing test data

Version **0.0.2-phase1**, version code **2**, migrates the version-1 database
in place. Sign the unsigned APK with the **same test signing key** used for
the installed version and use the normal Files/browser update flow. Do not
uninstall, clear app data, or substitute a debug-signed APK on the physical
phone. The installed Surface Duo app has not been updated by this development
pass; the new build is unsigned.

Existing command states, part results, fingerprints, stream identity,
pending telemetry and sequence numbers are preserved. Previously unrecorded
radio error codes and callback timestamps remain `null`; an upgrade cannot
recover them retroactively. A platform-held callback created by version 1
may still lack the radio error extra even after updating.

### Save send diagnostics without ADB

Use **Refresh diagnostics** to see the latest test's raw sent result, optional
radio error, parsed delivery status and callback times. Use **Save diagnostic
report** to choose a JSON destination with Android's document picker. Choose
local Downloads to keep it on the phone; choosing a cloud document provider
is a user-directed upload. No storage permission or automatic upload is added.
Cancellation and write/access failures are shown explicitly.

The allowlisted report contains app/device metadata (no serial), SMS permission
states, the default package if visible, local scan/count information and the
100 most recent send commands with per-part results. It excludes SMS bodies,
recipient numbers, fingerprints, raw PDUs, endpoint URLs, credentials and
pending event payloads. Review reports before sharing: times, command IDs and
subscription IDs remain metadata. `total_commands`, `command_limit` and
`commands_truncated` disclose omitted older commands; no history is deleted.
This is a diagnostic output bound, not a sending quota or a full backup.

Callback timestamps are the last observation on the phone's wall clock, not
carrier delivery times. Missing values are unknown, not failure. A radio
error code is carrier/technology-specific; do not infer insufficient credit
from error 38. `delivered` still requires sent success and TP-ST `0x00` for
every part; it is not a read receipt. Sent PendingIntents are now mutable
only to accept Android's `errorCode` extra; their receiver, action, data and
command/part binding remain explicit.

This report does not replace the sink journal: acknowledged incoming/provider
frames are not archived in the app. Preserve the private receipt journal for
incoming timing, fingerprint matching and resumption experiments. Saving a
report neither drains nor acknowledges the local telemetry outbox.

Gateway needs Go 1.27:

```sh
cd prototype/gateway
go test -race -count=1 ./...
go vet ./...
go build -o probe-gateway .
```

Proposed schema fixtures (from the workspace root):

```sh
python3 -m venv .venv
.venv/bin/pip install -r prototype/contracts/requirements.txt
.venv/bin/python -m unittest discover -s prototype/contracts -v
```

They validate schema structure, body omission and input guards. They do not
implement authorization, enforce semantic time ordering, verify phone numbers,
or run real MCP clients. `format` remains an annotation here; RFC3339 validation
and future-expiry checks belong in the eventual request handlers.

Run only on an owner-approved lab network. Provide a TLS certificate/key using
local secure files and a disposable random token file with mode 0600:

```sh
./probe-gateway \
  -listen 127.0.0.1:8443 \
  -cert /secure/lab/fullchain.pem \
  -key /secure/lab/tls.key \
  -token-file /secure/lab/probe-token \
  -receipts /private/lab/probe-receipts.jsonl
```

These are placeholder paths, not generated credentials. The process refuses
missing TLS configuration or a short/non-private token file. A separate
owner-approved LAN bind is required for a physical phone; `127.0.0.1` is
intentionally not reachable from the phone. Use a host name whose certificate
is normally trusted by Android. Do not disable hostname/certificate validation,
install a trust-all client, or expose a plaintext workaround. A production
local-CA provisioning flow is not implemented.

### Run the sink without a Go development environment

An offline lab image archive is available in this workspace at
`prototype/dist/yana-phase1-sink.oci.tar`. This is just the **receipt sink**,
not the product gateway. Verify the archive against the adjacent `SHA256SUMS`.
Use an owner-operated Docker Engine with OCI archive support. From the workspace
root, with an existing private directory containing `fullchain.pem`, `tls.key`
and a random mode-0600 `probe-token`, plus a second empty private directory
writable by the non-root lab user:

```sh
docker load -i prototype/dist/yana-phase1-sink.oci.tar
export LAB_TLS_DIR=/absolute/private/lab-tls LAB_DATA_DIR=/absolute/private/lab-data
export LAB_UID="$(id -u)" LAB_GID="$(id -g)"
docker compose -f prototype/gateway/compose.lab.yaml up -d
# When finished, stop only this lab project:
docker compose -f prototype/gateway/compose.lab.yaml down
```

The sample publishes only `127.0.0.1:8443`, cannot pull an image, mounts TLS
credentials read-only, and gives the process no Linux capabilities. Do not make
the token or private key world-readable to resolve a mount error. A physical phone
needs a separately approved LAN bind/firewall and a normally trusted certificate.
To rebuild locally without pushing:

```sh
docker buildx build --platform linux/arm64,linux/amd64 --provenance=false \
  -t yana-phase1-sink:local -o type=oci,dest=/tmp/yana-phase1-sink.oci.tar prototype/gateway
```

`python3 prototype/gateway/smoke_compose.py` runs actual Compose instances on
both architectures with disposable credentials and tears them down. On this Mac
the unmodified emulated amd64 TLS smoke did **not** pass; see the [controlled
AVX2 comparison and other lab results](../docs/phase-1/local-lab.md). Use arm64
on Apple Silicon. No container was pushed.

The sink has `GET /healthz` (generic probe status) and WSS `GET /probe` only.
It cannot receive an HTTP send request or dispatch an SMS command.
It accepts a bearer token in the header, never the URL; browser Origins are
rejected. It is single-token and single-laboratory, **not multi-user auth**.
Any holder of this token could forge probe telemetry; do not treat it as
independently attested device evidence.

Receipt journal is private metadata-only JSONL, fsynced before ACK, with
contiguous sequence validation and replay deduplication. No SMS bodies,
addresses or token values are accepted as fields. Fingerprints are keyed on the
phone to avoid exposing a simple body-hash dictionary oracle.
The probe caps frames at 4 KiB, active sockets at four, journal events at 100000
and phone pending events at 50000. These are visible laboratory safety budgets,
not the future product's usage quotas.

Retain the journal across sink restarts. Deleting it while keeping an existing
phone stream makes later sequence numbers invalid. An incomplete/corrupt
journal fails closed; preserve it for diagnosis. To start a new lab run,
archive the journal and clear/uninstall this disposable app deliberately.
Never apply that reset instruction to real HandsetBridge product data.

## Use on an approved test phone

1. Follow [normal-install intake](../docs/phase-1/device-runbook.md), not ADB
   grants. Record the unchanged default SMS app in Android Settings.
2. Open the probe and request capture permissions. It never requests the default
   SMS role. The SMS_DELIVER manifest entry is a package-visibility **query**
   needed for diagnostics, not a receiver (A16).
3. Choose history days and read history. Refresh diagnostics after a scan.
   Record seeded-message comparisons, not just totals.
4. Enter the private lab WSS URL ending `/probe` and disposable token. For
   Android 17 LAN tests, explicitly grant LAN permission. Start the visible
   service; allow the normal notification prompt.
5. Observe incoming SMS and outgoing SMS sent with the normal default app.
   Wait for provider visibility or run reconciliation; no message bodies are
   displayed or uploaded by this probe.
6. Only with a dedicated consenting recipient: request test-send permission,
   select one explicit SIM, enable one send, enter the recipient/text, review
   the full confirmation and segment count, then choose **Consent and send once**.
   Repeat separately for the second SIM, with fresh consent. Neither the
   automated tests nor the setup steps invoke this control.
7. Switch networks/restart the sink and compare original event IDs/sequences.
   Stop the connection when done.

## Permissions and rationale

| Permission | Probe need and boundary |
|---|---|
| READ_SMS | Read-only provider backfill and reconciliation; installer allowlist and runtime grant required. |
| RECEIVE_SMS | Fast, non-abortable incoming observation; no SMS_DELIVER receiver. |
| SEND_SMS | Only the separately enabled, confirmed manual test; not requested at setup. |
| READ_PHONE_STATE | Active subscriptions and explicit SIM selection; not unrestricted ICCID/phone-number access. |
| POST_NOTIFICATIONS | Android 13+ notification visibility; this probe refuses to start capture without it. |
| FOREGROUND_SERVICE | User-started visible connection on Android 12+. |
| FOREGROUND_SERVICE_REMOTE_MESSAGING | Android 14+ declared remoteMessaging type; semantic fit is inferred, not a background exemption. |
| INTERNET / ACCESS_NETWORK_STATE | Outbound WSS and default-network callbacks; no phone listener. |
| ACCESS_LOCAL_NETWORK | Android 17 target37+ LAN destination access; requested separately from Internet access. |

No READ_CONTACTS, READ_PHONE_NUMBERS, privileged phone-state, battery-exemption
request, Accessibility, screen capture, default-role request or boot receiver.

## Limitations that must remain visible

- Version 0.0.1 has partial normally installed Surface Duo evidence. Version
  0.0.2 diagnostics and migration have emulator evidence only; no signed physical
  update has run. Neither establishes Pixel/Samsung, Doze, dual-SIM identity
  or full default-app coexistence.
- Plain English platform controls, not final Compose UI or localization.
  Accessibility/TalkBack and keyboard coverage remain a product acceptance gate.
- SIM fingerprint is subscription/slot/carrier/eSIM state, **not ICCID**.
  The activity invalidates pending consent on subscription change and pause,
  but an undetectable swap/reuse remains an unresolved platform risk.
- No remote sending, MCP, OAuth, production pairing/grants, gateway message
  store/full-text search, webhooks, public tunnel, deletion propagation,
  contact lookup, RCS/MMS, or default-SMS role.
- Credentials are memory-only; no background/boot service restart. WorkManager
  reconciliation, OEM guidance and durable reconnect scheduling are later work.
- Local telemetry DB contains keyed fingerprints and metadata, not bodies or
  numbers. It relies on Android app-private/OS storage, not SQLCipher.
  Body text and recipient are briefly in memory for provider reads/test sends.
- Provider fingerprints can merge truly identical same-time messages. No
  production duplicate-prevention claim follows from the unit test.
- Unknown subscription metadata remains `-1` for capture and is not guessed.
- No production premium-number database, daily caps, configurable allowlists or
  automatic outcome timeout. A test send can still cost money. A missing
  callback remains attempting until recovery marks it unknown; no retry occurs.
- Release builds are unsigned. Two clean version-0.0.1 unsigned builds matched
  on this Mac; that comparison has not been repeated for version 0.0.2.
  Cross-host reproducibility, signing, supply-chain audit and complete
  transitive license inventory remain Phase 4 gates.

Uninstall the probe through Settings to remove its local metadata. Stop the
sink and remove only its named disposable token/journal/TLS test files when the
operator no longer needs them. Never remove the owner's general TLS/signing
keys, normal SMS app, or provider messages.
