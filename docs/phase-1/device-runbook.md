# Real-device evidence runbook

Updated: 2026-12-11. **Partial physical evidence now exists for one supplemental
Microsoft Surface Duo. The Phase 1 exit gate remains blocked.** USB intake did
not enumerate the handset; it was later paired over wireless debugging. See
the evidence record for observed results and limitations. Pixel and Samsung
target devices remain untested.

For this run the owner preauthorized up to 200 SMS; no further owner approval
is needed for individual test actions within that scope. This is a ceiling,
not a test target. Confirm a dedicated, consenting destination separately;
do not infer it from the inbox, address book or SIM. Start with one short,
single-segment test. Record attempts and billable segments separately; budget
each submitted or uncertain segment against the ceiling. The probe's on-phone
confirmation remains in effect. This runbook grants no standing authority to
send on someone else's device. For the Surface Duo run, the owner explicitly
supplied a personal number rather than a dedicated test number; one
single-segment probe attempt was made and ended in `failed`. A separate Google
Messages send also failed; the recipient reported non-receipt. Neither was
retried. The later incoming test was a separate message. On December 11, one
new single-segment probe send received a carrier delivery confirmation after
the owner reported correcting SIM credit. Three outbound test attempts have
been submitted across these runs; conservatively count all three segments
against the authorized ceiling. Actual carrier billing was not inspected.

## Approved test targets (hardware availability unconfirmed)

| Lane | Device | OS target | SIMs / region | Purpose |
|---|---|---|---|---|
| P1-A | Google Pixel 9, UK unlocked | Android 17 / API 37, exact stock build recorded at intake | EE UK physical + Vodafone UK eSIM; GB default region | Current target-SDK/LAN permission, both SIMs and normal install |
| P1-B | Samsung Galaxy S24 SM-S921B/DS | Android 16 / API 36, exact stock One UI build recorded at intake | EE UK physical + Vodafone UK eSIM; GB | Samsung coexistence, battery and dual-SIM routing |
| P4-A | Google Pixel 6 | Stock Android 12 / API 31 already on a dedicated lab phone | Same UK carrier pair where supported | Minimum-platform evidence |
| P4-B | Samsung Galaxy S22 SM-S901B/DS | Stock Android 12 / API 31 already available in lab | Same UK carrier pair where supported | Minimum Samsung evidence |
| P4-C | Pixel 9, Singapore certified device | Stock Android 17 / API 37 | Singtel + StarHub; SG | Regional install/verifier behavior |
| P1-C (supplemental) | Microsoft Surface Duo | Android 12 / API 32; security patch 2023-08-01 | One loaded stc physical SIM; Saudi Arabia | Supplemental install, permissions, 90-day scan, WSS and incoming SMS; first two sends failed, then one new probe SMS received carrier delivery confirmation on December 11 after reported credit correction; IMS SMS still unavailable during success; not a Pixel/Samsung substitute |

These are requested test configurations, not owned hardware or guaranteed
carrier combinations. Never downgrade/flash a user's phone to satisfy a row.
If exact hardware/firmware is unavailable, record the missing cell and bring
back a concrete substitute; do not claim the original row passed. Add API
32-35 and Samsung API 37 coverage before broad compatibility statements.

## Intake and evidence format

On the Mac, `python3 prototype/phone-preflight.py` pins a single authorized USB
device and prints only its model/OS, SIM readiness, default SMS package and
whether the disposable probe is installed. It never installs an APK, grants a
permission, reads an inbox/number, or issues a send. Exit 2 means no unique
authorized USB transport is available, not an SMS failure. If macOS does not
enumerate the phone, use a known data-capable USB cable directly to the Mac or,
with the owner's approval, pair wireless debugging on the same trusted network.
This script is USB-only; the Surface Duo wireless run used `adb devices -l`
and an explicitly selected transport for read-only diagnostics. A normal
file-manager installation does not need ADB. Do not use ADB to install, grant
permissions, change SMS roles, or bypass security/installer protections.

### Observed Surface Duo run (2026-12-10)

[Retained redacted execution records](duo-2026-12-10-records.txt) include
the device radio excerpts and original receiver watcher output. The raw
relay journal was deleted; do not treat narrative details without those
records as verified frame-level evidence.

- Wireless ADB intake: Microsoft Surface Duo, Android 12/API 32, patch
  `2023-08-01`; one loaded stc SIM in slot 1, Saudi Arabia.
- A test-signed, non-debuggable release APK was installed by the user from
  Android Files/Downloads. The on-phone APK hash matched the verified Mac
  artifact. READ_SMS, RECEIVE_SMS, READ_PHONE_STATE and SEND_SMS were granted
  through Android's UI. Google Messages remained the system SMS role holder.
- The default 90-day scan completed with 5 incoming and 0 outgoing provider
  rows. Only local HMAC fingerprints/counts were sent to the temporary
  metadata-only receiver; it acknowledged the five backfill events.
- One explicit slot-1 SMS attempt, one segment, ended in `failed`. After
  force-stop, relaunch recovery first marked it `outcome-unknown`; a late
  callback later changed the final state to `failed`. The probe did not
  expose its stored sent result in diagnostics; radio-specific error codes
  and callback timestamps were not stored by version 0.0.1. The radio log
  supplies those observations below. No retry occurred.
- A separate short SMS was submitted from Google Messages to the
  owner-supplied number. The composer explicitly showed `Send SMS`. A
  subsequent provider scan moved outgoing rows from 0 to 1. The recipient
  later reported non-receipt, and a read-only provider query found no
  outgoing, failed or queued row after the failure.
- Radio evidence from both MO test windows (probe 09:09:41, Google Messages
  16:53:12): `isIms()=false`, `SEND_SMS error 40` (`MODEM_ERR`), modem
  errorCode 38 and SMS result 111. RIL-request-to-dispatcher-failure intervals
  were 149.358 s and 143.862 s. IMS SMS availability logged `reg=true` and
  `cap=false`; a later carrier-config snapshot reported
  `carrier_config_applied_bool=false`. The failure is not confined to the
  probe, but the underlying carrier/device reason is unresolved. Error 38
  alone is not proof of an over-the-air RP cause or permanent incompatibility.
- Incoming SMS test at 17:28 (content not inspected): radio
  `UNSOL_RESPONSE_NEW_SMS` at 17:28:14.345, acknowledgement request at
  17:28:14.409 and response at 17:28:14.614. The original watcher printed
  `radio_new_sms=1 incoming_receipts=1` at 17:28:22 and still one incoming
  receipt at 17:28:42. This counted `"kind":"incoming"` in the receiver
  journal, not heartbeats. A later provider query found six inbox rows,
  including `_id` 8. Google Messages remained the role holder; a matching
  notification has app-provided `when=17:28:14.601` and system record
  creation at 17:28:16.551. The `when` value is not its posting time.
- Evidence caveats: the raw relay journal and temporary sink copy were not
  retained. Exact probe observation times, part count, broadcast/provider
  matching, sequence continuity and individual ACKs cannot be reverified.
  The earlier notes report a temporary change accepting a non-1 first
  sequence; the repository sink requires seq 1. This run does not validate
  unmodified sink resumption. Phone/Mac clock offset was not measured, so
  no end-to-end latency claim is made.
- A phone-initiated WSS connection and user-started foreground capture ran.
  No Wi-Fi/mobile transition, Doze, charging/battery measurement, multipart
  SMS, or second SIM was tested. Probe diagnostics
  displayed the default SMS package as unavailable even though the read-only
  system-role query returned Google Messages.

### Surface Duo follow-up (2026-12-11)

[Fresh redacted records](duo-2026-12-11-records.txt) preserve this run.
The owner reported correcting insufficient SIM credit; no balance/account
inspection was performed. One new ASCII segment was reviewed and confirmed
once on subscription 2, slot 1, using the same installed test APK. The old
failed attempts were not retried.

RIL `SEND_SMS` at 05:10:12.435 succeeded at 05:10:13.470; a status-report
indication arrived at 05:10:14.882. The refreshed probe database summary
showed `delivered: 1, failed: 1` versus `failed: 1` before the new test.
This is a carrier-confirmed delivery, not recipient visual confirmation or
a read receipt. The installed APK hash was unchanged.

Google Messages remained the default app. `isIms()=false`, IMS SMS `cap=false`
and `carrier_config_applied_bool=false` persisted despite success; do not use
them as evidence that sending is impossible. The result is consistent with
the owner's credit explanation, not an independent billing diagnosis.

No WSS service, gateway or tunnel was started. Three status events remain
queued locally, so gateway delivery-status propagation is untested. The
one-send consent switch is off; this test's form values and temporary UI dump
were cleared, and the screen was returned to sleep. No further send is needed
to establish this single successful carrier-report observation.

### Probe 0.0.2 update gate

The diagnostics update is built and emulator-tested, **not installed on the
Duo**. Sign `prototype/dist/yana-probe-0.0.2-phase1-unsigned.apk` with the
existing test key and use the normal update flow without uninstalling.
First verify the old command counts and pending telemetry survived the
version-1-to-2 database migration. Do not send an SMS merely to check the update.

Use **Refresh diagnostics**, then **Save diagnostic report**, and select local
Downloads. Check the report before sharing. Missing old radio errors and
timestamps must remain `null`, not invented values. The report covers the most
recent 100 sends and declares any truncation; it is not a full database backup
or an incoming-event journal. Keep the receiver's journal separately for
broadcast/provider matching and replay evidence. Version 0.0.2's callback-extra
fix and normal signed in-place upgrade still need physical verification.

### Per-run record template

One record per device/firmware/installer/carrier run:

```
run_id:
operator_consent_record: [private reference, never a phone number in public docs]
device_model / hardware_SKU:
android_version / API / build_fingerprint / security_patch / baseband:
default_SMS_package_and_version:
carrier_1 / carrier_2 / country / physical_or_eSIM / active_subscription_IDs:
install_source_app_and_version / installer_on_record:
Play_Protect_state / OEM_security_state / developer_verification_state:
APK_SHA256 / signer_certificate_SHA256 / version_code / target_SDK:
gateway_build / TLS_termination / proxy / network_topology:
permissions_requested / granted / denied / installer_restricted_state:
battery_mode / charging / temperature / network:
case_ID / start_time_UTC / end_time_UTC:
expected / observed / evidence_file / status / limitations:
```

Statuses: `not-run`, `blocked`, `failed`, `mock-tested`, `emulator-observed`,
`real-device-verified`, `release-verified`. "Documented" is a source category,
not a test pass. Keep raw logs/screenshots local and redact message content,
numbers, subscriber identifiers, tokens and URLs containing secrets before
sharing. Record recipient consent privately; do not put it in this repository.

## Phase 1 sequence

| Step | Exact experiment | Pass evidence |
|---|---|---|
| 1 / T01 | Record the normal default app and protections. Install the owner-signed nondebug APK via ordinary browser/file manager. Grant permissions through UI. | Surface Duo test-signed probe installed by Files and runtime grants succeeded. Pixel/Samsung and product-release gates remain open; no ADB/allowlist/role/security-protection workaround. |
| 2 / T02 | Before, during and after running HandsetBridge: open default app, receive a consented test SMS, send one from that app, check notifications. | Google Messages remained the role holder; incoming radio evidence, matching notification metadata and a receiver incoming-event count were retained. A Google Messages send briefly produced one outgoing provider row, then failed at the modem; later queries found no outgoing row. A successful default-app send is unverified, so this is not a full coexistence pass. |
| 3 / T03 | Use a dedicated test-only SMS history with messages before/at/after the cutoff, equal timestamps and more than 200 records. Read 90 days; stop process between pages; reopen and resume; extend window. | API37 emulator reconciled all 205 unique synthetic inbox rows; a repeat scan retained 205 rows/events without duplicates. Surface Duo's physical 90-day scan completed (5 incoming, 0 outgoing). Physical >200-row paging, exact boundary/equal timestamps, interrupted resume and extension remain unverified. |
| 4 / T04-T06 | Receive short GSM, extension-table characters, Arabic, emoji, multipart SMS; send SMS (not RCS) from default app on each SIM. Observe broadcast and provider signals, then reconcile. | Whole text inspected in normal recipient/default app; expected part/signal counts and outgoing provider rows. Broadcast/provider events are distinct probe observations, not two final gateway messages. |
| 5 / T07-T08 | For each explicit SIM, operator enters a dedicated consenting recipient and text, reviews segment count and confirms once. Repeat with a SIM disabled/removed and with a swap between preview and confirmation. | Recipient confirms originating SIM; no fallback, unapproved or duplicate sends. Durable per-part callbacks; unsupported delivery reports explicitly unconfirmed. Stop if identity cannot be distinguished. |
| 6 / T09-T11 | Start visible WSS while charging. Toggle Wi-Fi off/on; switch to mobile data and back; restart gateway; interrupt ACK path; change DNS/network. On API33+ deny notifications and confirm capture is blocked with an explanation, then grant through Android UI; on API37 deny then grant LAN access. | API37 emulator confirms notification denial blocks capture with an explanation, LAN denial blocks local WSS, and OS grants restore the paths; Wi-Fi/cellular/replay also passed in the virtual lab. Physical notification visibility, Wi-Fi/mobile transitions, local/public-route comparison and timing distributions remain open. No Internet-facing service opened without approval. |
| 7 / T13 | Baseline idle versus active probe on battery, then charging; repeat with voluntary battery settings change. | Battery/cpu and latency evidence with intervals/context, not "works in background" based on one message. |

If Android's default-package API returns null, record it as unknown and inspect
the system's default-app Settings UI. An emulator run here returned null even
though a read-only role query listed Google Messages; it is **not** coexistence
evidence. Do not request a role or more privileged permission just to hide it.

## Later recovery/acceptance cases (do not skip these)

T12/T17: reboot, process kill, user FGS stop, Doze and force-stop are separate
events. Verify user-enabled recovery only where platform rules permit.
Force-stop must remain stopped until explicit user action; on relaunch,
ambiguous attempts are unknown. Probe has no auto-restart or WorkManager path.

T14-T16: restore/import changing provider IDs, two identical same-time messages,
read-state changes, deletion within and outside window, provider temporarily
unavailable, permission revoked mid-page, clock changed and retention changed.
No partial scan may trigger deletion.

T24-T28: crash at each boundary before/after command receipt, attempt marker,
radio call and per-part callback; fail one part; remove SIM during dispatch;
race cancel/expiry/revocation with dispatch. A test recipient must observe
actual copies received; server-ledger counts alone cannot prove no duplicates.

T19-T23/T29-T40: real MCP clients, all cross-user interfaces, OAuth flows,
webhook delivery/SSRF tests, outside-network public-URL checks and UI isolation.
These need the later gateway, not this receipt sink.

## Measurements, not guarantees

- Connected SMS capture latency: record provider/broadcast observation time,
  gateway durable-commit time and webhook-receiver time separately. Clock sync
  error must be measured/bounded. Report p50/p95/max, failures and sample count.
- Send latency: acceptance -> dispatch -> phone attempt -> sent callback ->
  delivery report, each separately. Never treat "delivered" as read.
- Reconnect: network-change timestamp -> authenticated socket -> first durable
  replay ACK; at least 20 Wi-Fi/mobile transitions per phone, plus sink restart.
- Battery: paired 24-hour idle and active runs with same signal strength,
  display behavior, temperature, applications and starting charge. Report
  mAh/Wh where available and percentage points/hour, not an unexplained percent.
- Target, not a promise: connected capture/send submission p95 within 5 seconds
  in the documented lab conditions; reconnect p95 within 30 seconds; report
  misses rather than dropping samples. Carrier delivery has no fixed target.
- Home server: Raspberry Pi 4 Model B / 4 GB / arm64 / SSD, and Intel N100
  mini-PC or NAS / 8 GB / amd64. Use 100000 synthetic messages, 4 users and
  8 phones initially. Measure idle and ingest/search RAM, CPU, fsync/FTS latency,
  storage per message, backup time and restore time. Proposed target RSS <=
  256 MiB at idle and <=512 MiB under this fixture, p95 search <=500 ms.
  These are engineering budgets, not caps on users/messages. No measurement
  from this Mac may be reported as Pi/NAS evidence.

Forced-Doze diagnostics may use the official ADB commands **after** normal
install/grants have been established. Pin every command to the intended serial,
record original state, and restore it:

```sh
adb -s TEST_DEVICE shell dumpsys battery unplug
adb -s TEST_DEVICE shell dumpsys deviceidle force-idle
# Observe the approved test; do not send an unannounced SMS.
adb -s TEST_DEVICE shell dumpsys deviceidle unforce
adb -s TEST_DEVICE shell dumpsys battery reset
```

These commands simulate power/idle conditions; they do not prove natural
Doze timing. No permission grants, role modifications or allowlisting commands
belong in release-install evidence.

## Exit gate and next dependency

Phase 1 exits only after T01-T11 core physical experiments on both initial
phones, basic charging/battery observations, and an approved decision record.
A missing signed APK, recipient consent, phone/SIM, trustworthy TLS endpoint or
required credential is a blocker. Do not convert a mock, emulator launch,
compile result, or prior-art claim into a physical pass.

Then Phase 2 builds one-user API-key MCP pairing/sync/search/send and proves
tenant authorization boundaries and conservative send states. Phase 3 adds
the remaining approved product features. Phase 4 proves failures, compatibility,
operations and distribution. Android app control stays roadmap-only.
