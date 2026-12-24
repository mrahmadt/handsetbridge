# Phase 1 evidence and handoff

> **Historical record.** Statements below such as "actual SMS sending remains
> unimplemented" describe 2026-12-11, not the current code. Current status is in
> the [release checklist](../phase-2/release-checklist.md).

Updated: **2026-12-11 (+03:00)**. **The production direction is conditionally
approved, and Phase 2 gateway work is in progress. A supplementary Surface Duo
run provides partial real-device evidence, but physical release gates remain
open. No production release has been verified.**

**2026-12-11 Phase 2 gateway evidence:** added single-user SQLCipher schema
migrations, hashed API/device credentials, single-use pairing, and phone-initiated
TLS WSS sync with contiguous sequence validation and commit-before-ACK behavior.
Synthetic integration tests cover pairing expiry/reuse, authenticated sync,
exact replay, changed replay, sequence gaps, tenant scope, and schema migration.
MCP includes device/SIM-scoped conversation listing, metadata-grant message reads and body-grant FTS search with signed
user/client/filter-bound cursors; official Go SDK tests verify body redaction,
grant denial and cross-tenant isolation. The send/status/cancel tools persist a
queue-only command ledger; tests cover explicit queue consent, expiry,
idempotency (including retries after expiry), durable cancellation, and
user/client scoping. Conversation tests cover counts, ordering, explicit null
SIM, body omission, response byte limits and mutation-invalidated cursors.
Schema v6 adds durable delivery-token hashes and replay-checked outcome events.
A **test-only** authenticated WSS peer verifies commit-before-transmission,
lost results becoming unknown, restart without redispatch, late status
refinement, and explicit no-attempt confirmation for cancellation/expiry.
Concurrent claims produce one winner; revoked/expired authority and mismatched
SIMs cannot claim. No production route invokes these delivery primitives.
Per-part radio outcomes and actual SMS sending remain unimplemented.

Encrypted snapshot/restore tests cover FTS and tenant scope, checksum and
SQLCipher tamper rejection (including a rewritten checksum), wrong keys, old
schema migration, immutable source snapshots and no-overwrite destinations.
Restore publishes only a reconciled staging copy, revokes old credentials and
marks pending sends unknown. Backup refuses to migrate an older live schema.
Full arm64 and emulated amd64 SQLCipher race tests and `go vet` passed for this
source revision.
A subprocess fault-injection test aborts without defers after snapshot copying
and before database verification/reconciliation. The final destination remains
absent, and a fresh restore succeeds without reviving pending execution.
Power-loss/filesystem-fault testing at every publication boundary remains open.

The current non-root runtime images built for both `linux/arm64` and
`linux/amd64`. Compose smoke tests passed initialization, certificate-verified
HTTPS health, read-only database keys, root-owned executable protection, live
encrypted backup and new-file restore. The arm64 run was native; amd64 ran
under ARM-hosted emulation with `GODEBUG=cpu.all=off`. Earlier default-emulation
TLS failures remain a caveat; the workaround is not in production Compose.
Initial smoke failures exposed a read-only mount override that did not become
writable and empty-volume ownership resetting from the image. A separate
network-disabled `setup` service and private UID-10001 key mountpoint fixed
these paths. Buildx exported an OCI image with both required architectures
and UID/GID 10001, and backup/environment context canaries were excluded.
Temporary smoke containers, volumes and canaries were removed.
Native amd64 runtime behavior remains unverified. No Android
production client or physical-phone freshness was tested, and no release image
has been published.

**2026-12-10 lab and initial physical run:** [Local lab results](local-lab.md) supersede the
initial coverage snapshot below for emulator telephony, phone-to-sink WSS,
SQLCipher/FTS, the Go MCP client and lab image. The final JVM suite has four
passing cases, including a regression for forwarded-only delivery reports.
The physical phone was paired over wireless debugging after USB intake returned
`no_usb_device`. A normally installed, test-signed release probe completed a
90-day provider scan and authenticated metadata-only WSS. One single-segment
probe send attempt and one Google Messages SMS both failed with `MODEM_ERR`,
SMS result 111 and modem error code 38; the recipient reported non-receipt.
Neither was retried. A subsequent incoming SMS reached the phone, and the
receiver's watcher counted one incoming event while Google Messages remained
the default app. [Retained redacted records](duo-2026-12-10-records.txt)
support these observations; the deleted relay journal prevents verification
of the earlier draft's precise latency, fingerprint-match and sequence claims.

**2026-12-11 sending follow-up:** after the owner reported correcting SIM
credit, one new single-segment probe SMS received a successful modem response
and a delivery report. The probe's persisted counts changed from `failed: 1`
to `delivered: 1, failed: 1`; neither old attempt was retried. Google Messages
remained the default. [Fresh redacted records](duo-2026-12-11-records.txt)
preserve the review, before/after states and radio results. No gateway was
started; recipient visual confirmation remains unrecorded.

The workspace was empty and is not a Git repository. No existing project files
were overwritten during initial Phase 1 inspection. Phase 2 gateway files have
since been added under `gateway/`. No public repository, release, container
upload, purchase or Play submission was created. Temporary Cloudflare Quick Tunnels were used only
for the December 10 physical WSS runs and were stopped. The two December 10
outbound attempts failed; the incoming test and December 11 delivered probe
send are separate observations.

## Initial local verification (before the extended lab run)

| Area | Implemented/prepared | Evidence | Still unverified |
|---|---|---|---|
| Research and design | Source register, 55-row matrix, approved direction, architecture/flows, threat model/risks, test runbook | Primary-source reads; matrix fields/IDs and local links checked | Current regional installer behavior |
| Shared contract proposal | Seven MCP input schemas; message/command/event domain schema | Four Python fixture tests: schema validity, body omission, explicit queue/SIM/expiry, bounds/unknown fields | Actual MCP output schemas/server/client integration, authorization and semantic/date validation |
| Android build | Kotlin probe, read-only capture, visible WSS, manual consented SIM send path | Debug APK and unsigned release APK build; 4 JVM tests; lint 0 errors/6 warnings | Real telephony/provider/send behavior; release signing/install |
| Android local durability | SQLite outbox, provider fingerprints/checkpoints, pre-send marker and part results | 9 instrumentation tests on API37 emulator: atomic rollback, migration, reopen/resume/dedupe, unknown-to-known callback state, privacy/truncation, receiver callback and denied-permission launch | Crash at real modem boundary, provider restore/duplicates, deletion sync |
| Go WSS sink | TLS bearer authentication, bounded telemetry, durable ACK/replay/recovery | Four top-level race-enabled tests, including five negative subcases; `go vet` | Phone-to-sink path, gateway multi-user auth, MCP, search or remote dispatch |
| Emulator UI | Launch and first-screen light/dark/1.3x-text smoke | Debug install/launch succeeds, diagnostics show no SMS grants, messages or sends; no crash-buffer output | TalkBack/keyboard/full onboarding; Pixel/Samsung coexistence |
| API37 permissions | `POST_NOTIFICATIONS` and optional `ACCESS_LOCAL_NETWORK` runtime grants | Isolated emulator lab denied notifications through OS UI and confirmed capture stayed stopped with a clear explanation; OS grant restored capture. LAN denial blocked local sink telemetry and OS grant connected to the same sink. Full synthetic capture/replay lab passed. | Physical API37 behavior, OEM differences and public-route independence |
| Multiarch preparation | Linux amd64/arm64 Go executable cross-builds | `file` confirms x86-64/aarch64 ELF artifacts | Execution on Pi/NAS; containers; performance or release evidence |
| Distribution | Project license, build instructions, permission rationale, dependency/license inventory, secure-signing gate | Debug signature verified; release artifact confirmed unsigned | Publisher identity, owner signer, reproducible comparison, full SBOM/notices, signed release |

These are fixture/in-process or **emulator-observed** results, not
real-device-verified results. There is no physical or release-verified row.

## Exact local checks

Android, from `prototype/android`:

```sh
./gradlew --no-daemon --console=plain \
  testDebugUnitTest assembleDebug assembleRelease lintDebug \
  assembleDebugAndroidTest :app:dependencies \
  --configuration releaseRuntimeClasspath
```

Final output:

```text
BUILD SUCCESSFUL in 14s
122 actionable tasks: 31 executed, 91 up-to-date
```

The JVM XML records `tests="3" skipped="0" failures="0" errors="0"`.
Lint's exact summary is `0 errors, 6 warnings`: pinned older Gradle,
telephony-required feature, and four English-only/string-formatting warnings.
The installed SDK's newer XML metadata also produced a tooling warning with
this deliberately older AGP baseline. These are not a production lint waiver.

SQLite tests, only on the session-created `emulator-5580`:

```sh
adb -s emulator-5580 install -r app/build/outputs/apk/debug/app-debug.apk
adb -s emulator-5580 install -r app/build/outputs/apk/androidTest/debug/app-debug-androidTest.apk
adb -s emulator-5580 shell am instrument -w -r \
  -e class org.example.yana.probe.ProbeStoreTest \
  org.example.yana.probe.test/androidx.test.runner.AndroidJUnitRunner
```

The storage-failure regression first demonstrated a real probe defect:
changing the backfill window wrote new metadata before the old cursor was
replaced. An injected SQLite trigger failure left the window partially updated.
The original assertion failed:

```text
org.junit.ComparisonFailure: expected:<[3]0> but was:<[9]0>
FAILURES!!!
Tests run: 3,  Failures: 1
```

Window/cutoff/cursor initialization now commits in one transaction; failed scan
setup also clears the in-process running flag. Final instrumentation output:

```text
Time: 0.088

OK (3 tests)
```

Instrumentation used uniquely named disposable databases, removed after each
test. It neither granted permissions nor read the Telephony provider nor called
SmsManager. Reopening a DB tests persistence, not physical process/modem timing.

Go, from `prototype/gateway`:

```sh
go test -race -count=1 -v ./...
go vet ./...
GOOS=linux GOARCH=arm64 go build -o probe-gateway-linux-arm64 .
GOOS=linux GOARCH=amd64 go build -o probe-gateway-linux-amd64 .
```

The actual cross-build outputs were saved in the session artifacts folder,
not the source tree. Fresh test output ended:

```text
PASS
ok  	yana.local/phase1/probe	1.510s
```

Covered: valid authenticated TLS WebSocket exchange; durable ACK; duplicate
replay; sink restart; absent/wrong bearer; forbidden browser Origin; sequence
gap/mutation; forbidden body field; oversized frame; closed persistence file;
truncated journal. Negative-case rejection logs are expected. Connection-count
and 100000-event budgets were inspected, **not load/boundary tested**.
No independent security review or penetration test is implied.

Schema fixture suite, from workspace root, using an isolated virtualenv with
`prototype/contracts/requirements.txt` installed:

```sh
python -m unittest discover -s prototype/contracts -v
```

```text
Ran 4 tests in 0.034s

OK
```

This validates shapes, not a running tenant authorization boundary. JSON Schema
`format` annotations do not enforce dates in this fixture suite. Expiry,
recipient validity, scope, UTC and time ordering need handler tests in Phase 2.

## December 10 artifact snapshot (historical)

The hashes below identify the earlier version-0.0.1 lab builds. The debug and
unsigned output paths are reused by later builds; use the version-0.0.2 table
below for current artifacts. The former local signed-APK path is no longer
present at the December 11 check; the installed Duo APK was unchanged by this
development pass.

| Artifact | Location / SHA-256 |
|---|---|
| Development APK | `prototype/android/app/build/outputs/apk/debug/app-debug.apk` |
| SHA-256 (after delivery-report correction) | `4fcccfad0f9f167195c1f740d9623103ac8e92981030f8640c9a41c658468acb` |
| Unsigned release APK | `prototype/android/app/build/outputs/apk/release/app-release-unsigned.apk` |
| SHA-256 (after correction; both clean builds matched) | `a62f79a55503ef12535228dfd5d62c83082e668b1475a94d7d5d783d7ccab654` |
| Test-signed release probe APK (not a product release) | `prototype/android/app/release/app-release.apk` |
| SHA-256 | `e6a41debc9d4524ac301a4adc927f2a07d55b6c74dd8e7251bbe06633ca5c262` |
| Local metadata-only sink archive | `prototype/dist/yana-phase1-sink.oci.tar` |
| SHA-256 | `f2fbb0aecb7cdfc0901e2ee970236c00f930d5dceaafe25b9afc155775bba1c4` |

`apksigner verify` succeeds for the debug APK and fails for the unsigned release,
as expected. **Neither is an owner-signed release deliverable.** A debug install
by ADB is not evidence for the normal browser/file-manager route.

Raw logs retained in this session's `files/`: `android-validation.log`,
`android-store-tests-before.log`, `android-store-tests-after.log`,
`android-test-dependencies.log`, `gateway-validation.log`,
`contract-validation.log`; screenshots `probe-light.png` and
`probe-dark-large-text.png`; Linux cross-build artifacts.

The isolated API37 headless emulator was stopped and its specifically named
AVD `yana-phase1-3354ce06` deleted. No shared SDK or other AVD was removed.
The physical Surface Duo remains available over wireless debugging. The
temporary metadata receiver and tunnel used for the physical run were stopped
after evidence collection.

## Supplementary physical run: Microsoft Surface Duo (2026-12-10)

This is one supplemental device, not a Pixel or Samsung compatibility pass.
The phone was detected over wireless debugging after the USB hub failed to
enumerate it. Read-only intake recorded Microsoft Surface Duo, Android 12
(API 32), security patch `2023-08-01`, and one loaded stc SIM in slot 1
(Saudi Arabia). No phone number, contact, or message body was recorded in
gateway evidence.

The [redacted execution excerpts](duo-2026-12-10-records.txt) preserve
re-read radio, provider, role and notification metadata plus the original
receiver watcher's successful tool output. They replace unsupported detail
in the earlier narrative. The receiver's raw journal was deleted, so its
serialized event fields and per-frame acknowledgement history are unavailable.

| Experiment | Observed evidence | Status and limits |
|---|---|---|
| Normal install and grants | User installed the test-signed, non-debuggable release APK from Android Files/Downloads. `apksigner verify` passed; on-phone APK SHA-256 matched the Mac artifact. UI permission flow granted READ_SMS, RECEIVE_SMS, READ_PHONE_STATE and later SEND_SMS. | Real-device verified on this Surface Duo only. Not a product release; Play Protect state and other OEM/region behavior were not recorded. |
| Default SMS app | Read-only system role query listed Google Messages before and after the run. The probe's `Telephony.Sms.getDefaultSmsPackage()` diagnostic displayed `unavailable`. A separate Google Messages SMS test was submitted. | Role unchanged. Google Messages notification metadata corresponds to the physical incoming SMS during capture (see below). The Google Messages send failed at the modem, as did the probe send (see radio evidence below). Because no successful default-app send was observed, this is not a full coexistence pass. |
| Physical incoming SMS | Radio `UNSOL_RESPONSE_NEW_SMS` at 17:28:14.345, followed by a successful acknowledgement. The original receiver watcher printed `radio_new_sms=1 incoming_receipts=1` at 17:28:22 and still one incoming record at 17:28:42. A later provider query shows six inbox rows, including `_id` 8. | Google Messages remained the SMS role holder; its notification metadata has app-provided `when=17:28:14.601` and system record creation at 17:28:16.551. These are not probe or gateway latency measurements. Raw relay frames were not retained, so exact probe timestamps, part count, broadcast/provider matching, sequence continuity and individual ACKs are unverified. Prior run notes describe an unretained temporary sink modification accepting a non-1 initial sequence; this is not a pass for the repository sink's resumption. |
| Provider backfill | Default 90-day scan completed: 5 incoming, 0 outgoing provider rows. The metadata sink acknowledged five provider fingerprint/count events; local pending telemetry returned to zero. | Real-device subset only: five existing rows, not a controlled >200-row paging, boundary, restart or extension test. Bodies and addresses were fingerprinted locally and not sent to the sink. |
| Phone-initiated WSS | Authenticated connection through a temporary Cloudflare Quick Tunnel delivered and acknowledged the provider events and heartbeats. Sink records contained fingerprints/counts and states, not bodies or destination numbers. | Real-device connection observed; no Wi-Fi/mobile handoff, restart timing, battery or Doze measurement. Cloudflare terminated public TLS at its edge; tunnel and receiver were stopped afterward. |
| One consented send attempt | The probe selected the single stc SIM, reviewed one ASCII segment, and recorded one attempt to the recipient the owner supplied. After force-stop, relaunch recovery marked the attempt `outcome-unknown`; a late callback subsequently changed it to `failed`. The phone did not retry, and the receiver acknowledged the state events. | Failed status is the probe's final recorded state. Version 0.0.1 had no export for its stored sent result and did not store radio errorCode or callback timestamps. Re-read radio logs show SMSDispatcher result 111 and errorCode 38 at 09:12:10.878, 149.358 s after the RIL send request; this is not an app callback-persistence timestamp. Recipient reported non-receipt. Do not retry this attempt. |
| Google Messages outgoing capture | A separate short SMS was submitted from Google Messages to the owner-supplied number. The compose action explicitly showed `Send SMS`; a provider scan changed from 0 to 1 outgoing row. | The scan captured a `type=2` row while the send was still pending. The recipient reported non-receipt. After the failure, a read-only provider query (`_id`, `type`, `status`, `error_code`, `sub_id` only) found 5 inbox rows and no outgoing, failed or queued row. The probe still retains the earlier outgoing fingerprint. This was separate from, and not a retry of, the failed probe send. |
| Send-failure evidence; underlying cause unresolved in this run | In the two scheduled outbound test windows, 09:09:41 and 16:53:12, `GsmSMSDispatcher` logged `isIms()=false`, and `ImsSmsDispatcher` logged `reg= true, cap= false`. Both returned `SEND_SMS error 40`, `MODEM_ERR`, `mErrorCode = 38`, then `SMS failed with error 111, errorCode 38`. RIL-request-to-dispatcher-failure intervals were 149.358 s and 143.862 s. A later carrier-config snapshot reported `carrier_config_applied_bool = false`. | Both test paths reached the same lower-level failure; the symptom was not confined to the probe. These logs do not establish an over-the-air RP cause or permanent incompatibility. Neither attempt delivered. The December 11 follow-up below supersedes the earlier lack of successful outbound evidence. |

The test did not exercise multipart/Unicode over
carrier, a second SIM, SIM removal or swap, delivery reports, network
transitions, Doze, or a battery-use measurement. A read-only check at the end
showed the phone charging at 100%; this was not a battery experiment.
No evidence from this device establishes Pixel/Samsung compatibility or broad
Android 12+ support.

## Surface Duo sending follow-up (2026-12-11)

The owner reported restoring SIM credit; the balance/account was not inspected.
Using the same installed test APK and stc subscription 2, slot 1, the normal
probe review showed one ASCII segment to the previously authorized recipient.
Exactly one new confirmation was issued at 05:10:12. No old command was retried,
and no role, permission, radio setting, app build or gateway configuration changed.

The [retained records](duo-2026-12-11-records.txt) show one RIL `SEND_SMS` at
05:10:12.435, a successful response at 05:10:13.470 (`mErrorCode=-1`), and
`UNSOL_RESPONSE_NEW_SMS_STATUS_REPORT` at 05:10:14.882. Refreshed SQLite-backed
diagnostics showed `delivered: 1, failed: 1`. The implementation requires
successful sent results and parsed 3GPP TP-ST `0x00` for every part before
recording `delivered`; this is carrier confirmation, not a read receipt.
Recipient visual confirmation and originating-number verification are still
unrecorded.

`isIms()=false`, IMS SMS `cap=false`, and
`carrier_config_applied_bool=false` remained observable despite the successful
send. These flags were not blockers on this run. The result supports the
owner's credit explanation but does not prove it was the sole cause or justify
mapping modem error 38 to insufficient credit.

Google Messages remained the default SMS app. A new outgoing provider row
had `type=2`, `status=0`, and `sub_id=2`; it was not used as the sole delivery
evidence. Capture stayed stopped and three status-telemetry events remain
local, so this is not a gateway delivery-status synchronization pass. The
one-send switch is off, this test's form inputs were cleared, and the screen
was returned to sleep. The original failed command and all stored evidence
remain intact.

## Probe diagnostics update 0.0.2 (2026-12-11)

This is a Phase 1 instrument improvement, not Phase 2 or a physical-device
release. No SMS was sent, no phone permissions were granted, no gateway/tunnel
was started, and the installed Duo app was not replaced during development.

- Database version 2 adds optional per-part radio error codes and sent/delivery
  callback observation times. The version-1 migration preserves old commands,
  result codes, fingerprints, stream identity and pending sequence numbers.
  Previously absent fields stay null. These are last-observed phone wall-clock
  timestamps, not independently measured delivery times.
- The new latest-send display and **Save diagnostic report** expose an explicit
  metadata schema through Android's document picker. Reports exclude bodies,
  addresses, fingerprints, credentials, raw PDUs, URLs and pending event
  payloads. They include the most recent 100 commands with total/truncation
  fields; no stored history is deleted and no sending limit is introduced.
- A regression sending a synthetic PendingIntent result to the real receiver
  first failed with `Platform errorCode extra was lost`: the original sent
  intent was immutable. Making the already component-explicit, uniquely bound
  callback mutable preserves Android's extra. The passing case also attempts
  to override the command/part using fill-in extras and verifies the original
  binding still receives the result. No SmsManager call is involved.
- Final validation: four JVM cases pass; eight API37 emulator instrumentation
  cases pass, including migration, reopen persistence, privacy canaries,
  export truncation and the real callback receiver. Debug/release builds and
  lint pass with `0 errors, 6 warnings` (the existing pinned-version,
  telephony-feature and English-only/text-formatting categories).
- A separate fresh API37 emulator install launched `MainActivity` with
  READ_SMS, RECEIVE_SMS, READ_PHONE_STATE and SEND_SMS all denied. It returned
  `Status: ok`, and the AndroidRuntime crash buffer contained no fatal
  exception. `MainActivityStartupTest` now guards this first-run path.
- A synthetic failed-command UI fixture was used to save and parse an actual
  JSON file through local Downloads with all SMS permissions denied. Picker
  cancellation displayed `Report not saved.`; successful write displayed the
  saved notice. Light and dark/1.3x-text screenshots were inspected; the
  details wrap and the export button remains reachable by scrolling. This
  does not establish TalkBack, all document-provider failures, or OEM coverage.

Exact final build command from `prototype/android`, using the installed
Android Studio JDK via `JAVA_HOME`:

```sh
./gradlew --no-daemon --console=plain testDebugUnitTest \
  assembleDebug assembleDebugAndroidTest assembleRelease lintDebug
```

Final instrumented runner selection:

```sh
adb -s emulator-5582 shell am instrument -w -r \
  -e class org.example.yana.probe.ProbeStoreTest,org.example.yana.probe.SendResultReceiverTest,org.example.yana.probe.MainActivityStartupTest \
  org.example.yana.probe.test/androidx.test.runner.AndroidJUnitRunner
```

The original v0.0.2 validation reported `OK (8 tests)`. The later no-permission
startup regression run reported `OK (9 tests)`; it changed test sources only,
not the v0.0.2 app code or APK.
Retained session artifacts: `diagnostics-build.log`,
`diagnostics-before-callback-fix.log`, `diagnostics-after-callback-fix.log`,
`diagnostics-export-synthetic.json`, `diagnostics-light.png` and
`diagnostics-dark-large-text.png`. The export/screenshots are synthetic, not
phone-message evidence.

The isolated emulator was stopped and its session-local AVD
`yana-probe-diagnostics-3354` deleted after validation. Shared SDK images and
other devices were left intact. The separate no-permission startup regression
used `yana-probe-startup-3354`, also stopped and deleted; the physical Duo was
not touched.

## Synthetic provider backfill 205-row follow-up (2026-12-11)

On a disposable API37 Play Store emulator, injected 205 unique synthetic
incoming SMS messages into the Android provider using the emulator's SMS
console. The existing Google Messages role holder remained unchanged; the
probe had only READ_SMS and RECEIVE_SMS granted. No carrier, physical phone,
outbound SMS, gateway, or remote sink was involved.

The first scan was started before the emulator had finished processing all
injected events and completed with 106 rows. After the provider settled, a
read-only provider query confirmed all 205 expected fixture IDs and no extra
rows. A fresh 90-day scan reported `Provider incoming: 205` and
`Pending telemetry: 205`; a repeat scan retained both values, indicating no
duplicate provider fingerprints/events. The app scan traversed the 200-row
page boundary and the following page of five rows. It did not test a crash
between pages, equal timestamps, a moving cutoff, or history-window extension,
and does not substitute for physical-carrier tests.

Retained synthetic result: session `files/backfill-provider-205.txt`.

| Current artifact | SHA-256 |
|---|---|
| `prototype/android/app/build/outputs/apk/debug/app-debug.apk` | `ccadec842c65b1787695c00b1b5e5b4278797d5941817b6400339b76e8145746` |
| `prototype/dist/yana-probe-0.0.2-phase1-unsigned.apk` | `78797317b94716a6e44cd6e1a6246bf11c8020c44a34f8724500b72f0aff02fe` |

Version code is 2; package identity remains `org.example.yana.probe`. The
versioned artifact matches the unsigned Gradle output, with a sibling checksum
file. It needs the **existing owner test key** and normal Files/browser
installation to update the Duo without data loss. No signing secret was read
or generated. Signed physical upgrade, new real-carrier callback evidence,
and cross-build reproducibility for version 0.0.2 remain unverified.

## Known limitations and blockers

1. **R01: installation is verified only for this test APK on one Surface Duo.**
   Its normal Files installation and runtime permission requests succeeded.
   SMS permissions are installer-restricted as well as runtime-controlled.
   Play Protect, developer verification and other OEM/region behavior remain
   separate gates; no bypass is proposed.
2. **R03: physical SIM identity is unresolved.** A subscription/slot/carrier
   snapshot is not ICCID. Detectable changes invalidate consent; undetectable
   swaps cannot be declared safe without experiments.
3. **Carrier and physical background coverage is incomplete.** The two
   December 10 attempts reached `MODEM_ERR`, result 111 and errorCode 38.
   One new single-segment probe send received a carrier delivery confirmation
   on December 11 after the owner reported correcting SIM credit. IMS SMS
   was unavailable in both failure and success; permanent device/carrier
   incompatibility is not supported. Design inputs from the earlier
   failure: (a) dispatcher failure can occur roughly 144-149 s after
   submission; this sample does not establish a safe 150 s timeout or
   universal command deadline; after dispatch, timeout/expiry must not imply
   non-delivery or trigger a resend, and late results must remain acceptable;
   (b) record both the `resultCode` and `errorCode` extra;
   (c) an observed default-app `type=2` row is not proof of carrier acceptance.
   The earlier row was absent in later provider queries, so reconciliation
   must handle disappearance without assuming which component removed it.
   Recipient visual confirmation and originating-SIM verification remain
   open; do not gate sending on an unproven privileged IMS-capability
   preflight or treat the observed error code as a balance diagnosis.
   Multipart capture and network handoffs were observed on
   a virtual modem only. One incoming carrier SMS reached the Duo,
   with a surviving receiver incoming-event count but no retained
   frame-level timing or matching proof. No Pixel/Samsung, Doze or
   charging/battery experiment ran. Lab timings are not product latency or
   resource measurements.
4. **Probe default-SMS diagnostic uncertainty:** both the emulator and this
   Surface Duo showed `unavailable` from the probe's API call, while a
   read-only system-role query listed Google Messages. The role was unchanged
   and Google Messages received and notified for an incoming SMS, but no
   successful default-app send was observed; this is not a full coexistence
   pass. Use Settings evidence on target phones.
5. **Deliberately incomplete product:** the separate Phase 2 gateway now
   implements SQLCipher/FTS, repository tenant scoping, API-key MCP,
   conversations, a queue ledger and encrypted recovery. OAuth, user/admin UI,
   production remote commands, deletion mirroring, production
   duplicate matching, webhooks, public access, boot recovery, final UI or
   release pipeline. The probe persists metadata only; it is not a body-sync
   vertical slice.
6. **Production integrations remain gated:** SQLCipher and MCP are integrated
   in the in-progress gateway and exercised with synthetic fixtures. An OAuth AS,
   complete notices/SBOM, cross-host reproducibility, signing custody and
   all-client compatibility still need evidence.

## Approval and next dependency

The user approved the proposed architecture direction on 2026-12-10, including
Apache-2.0 as the selected license. The approval is conditional: it keeps the
physical normal-install, dual-SIM, coexistence and network experiments as
prerequisites. It is not permission to publish, buy services, submit to Play,
disclose signing credentials or send messages without recipient consent.

The physical release dependencies are secure access to the release signer, dedicated
Pixel/Samsung lab phones and SIMs, a consenting test operator/recipient, and an
owner-approved TLS lab endpoint. Follow [the runbook](device-runbook.md) and
record failures honestly. The user approved starting Phase 2 on 2026-12-11
before these checks; they remain release gates, not blockers to gateway work.
