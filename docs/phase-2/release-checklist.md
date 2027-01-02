# Release checklist

**1.0.0-rc.4 is an SMS-only candidate, not a stable release.** Its signed APK
and matching gateway are built from the commit tagged `v1.0.0-rc.4`. Since
rc.2 it adds MCP Apps conversation excerpts, opt-in contact sync and contact
editing (see [1.0.0-rc.4](#100-rc4)). The `v1.0.0-rc.3` tag was never
published. The tables below record the rc.1 checks
unless marked otherwise.
The signed rc.4 download paired, synced and sent over publicly trusted HTTPS
on one physical phone (see [1.0.0-rc.4](#100-rc4)).

## Verified automatically

| Check | Result |
|---|---|
| Gateway: SQLCipher, linux/arm64 | Both packages passed `go test -race` and `go vet`. The default build registered seven MCP tools in rc.1 (12 since rc.4; see [1.0.0-rc.4](#100-rc4)) and rejects non-SMS frames and searches. |
| Gateway: linux/amd64 under emulation on Apple silicon | The race-tested runtime built and reported `1.0.0-rc.1`. An OpenSSL 3.6.3 client verified HTTPS and the authenticated API before and after restart. LibreSSL clients failed the TLS handshake under emulation (see below). |
| Gateway: earlier `govulncheck` v1.11.0 | No findings in that run. Review dependencies locally before release. |
| Gateway image: earlier Trivy 0.58.1 scan | Go binary: 0 findings. Debian bookworm base: 229 OS findings, none with a fix available at scan time (11 HIGH; 1 CRITICAL, zlib CVE-2023-45853 in minizip). Review the actual tagged image before deployment. |
| [Webhooks](webhooks.md) | Isolated HTTPS receiver and simulated WebSocket phone: signature verification, history and duplicate suppression, four send states, independent receivers, retry after a 503 across a gateway restart, removal and revocation. Portal controls exercised at desktop and mobile widths with fixture responses. No public receiver or carrier traffic. |
| `./setup.sh` | Docker Desktop on macOS: new encrypted store, local TLS, MFA enrollment, repeat setup without changing keys or enrolled owner. Domain mode exercised on loopback with Caddy's local CA, not public certificate issuance. Rerun on 2026-12-24 from a clean copy with the curl-free rc.1 image: the container became healthy through its built-in `healthcheck` and the owner setup token printed. |
| Owner portal and JSON API | Local HTTPS Compose deployment, headless Chrome at desktop and mobile widths, simulated dual-SIM WebSocket phone. Checked MFA enrollment and sign-in, pairing, single-SIM API results, permission changes, rotation, revocation, offline status and sign-out. No carrier traffic. |
| Clean gateway image | `handsetbridge-gateway 1.0.0-rc.1`. Isolated Compose run with a separate image name and loopback ports: encrypted initialization, native health checks, private portal, owner setup token, public root 404 and unchanged key on rerun. |
| Android: JVM and lint | `702eb39`: 168 debug and 156 release tests passed, with 15 lint warnings per variant and no lint errors. |
| Typed pairing link | Android 17 debug emulator: entering a gateway link in stages kept the input intact until the last code character. The app filled in the URL and all 65 code characters. No registration before **Pair phone**; one online device after confirmation and Nearby devices permission. |
| In-app QR pairing | Android 16 emulator with a virtual camera and isolated gateway: camera denial and manual fallback, Back, rejection of an authenticator QR, portal QR autofill, no registration until confirmation, then online. No SMS permissions granted. Physical camera scanning remains unverified. |
| Android: instrumented test (`androidTest`, 1 test: Keystore-encrypted credential round trip) | Passes on the Surface Duo (run with `am instrument`) and, through `connectedDebugAndroidTest`, on all six emulators below. |
| Android: release build | `versionName` 1.0.0-rc.1, `versionCode` 3. The owner-signed APK passed `apksigner` and `scripts/release/verify-apk.sh` against the [recorded certificate fingerprint](../../README.md#verify-the-download). Earlier checks rejected a wrong fingerprint, wrong version and debug APK. Partial signing configuration fails the build. |
| Release APK contents | Checked manifest, resources and DEX. SMS components present; no cleartext, backup, development CA override, WhatsApp package query, wake lock, notification listener, Accessibility service or experimental implementation classes. |
| Signed APK installation | Android 16 and 17 emulators installed the owner-signed APK through Files (details below). In separate `adb install` runs, both rejected the private test CA and no phone registered. All four installations matched the original APK SHA-256. |
| Local release scripts | `shellcheck --severity=warning` passed. The APK and gateway checks run locally; publication is manual. |
| Security review | An AI-agent review of the gateway, portal, pairing and Android client found no critical, high or medium issues. Low findings: the pairing limit was shared by all clients behind a proxy (fixed) and the portal sign-in limit is owner-wide (accepted; see limitations). This is not a penetration test. |

Reproduce:

```sh
(cd gateway && docker build --platform linux/arm64 --target test -f Dockerfile -t handsetbridge-gateway-test:local .)
docker build --target runtime -t handsetbridge-gateway:local gateway
(cd android-app && ./gradlew testDebugUnitTest testReleaseUnitTest lintDebug lintRelease assembleDebug assembleRelease)
python3 scripts/e2e/emulator_e2e.py --image 'system-images;android-35;default;arm64-v8a' --instrumented
```

## Verified on emulators

The earlier [emulator matrix](../RELEASING.md#emulator-matrix) ran each version on a
fresh arm64 Android Emulator (macOS host) against an isolated gateway, with a
debug build installed by adb. The emulator's modem injects inbound SMS and
returns delivery reports; no carrier is involved. Each run has 12 checks:
deep-link pairing, history sync, live inbound, enabling remote sending, a
single-part and a 3-part send (delivered, in the Sent folder and synced back),
an idempotent retry, recovery after a gateway restart, after `kill -9` of the
idle app, after network loss (with a send queued while offline) and after a
reboot, and the instrumented test.

| Android (API) | System image | Result |
|---|---|---|
| 12 (31) | `default` | 12/12 |
| 13 (33) | `default` | 12/12 |
| 14 (34) | `default` | 12/12 |
| 15 (35) | `default` | 12/12 |
| 16 (36) | `google_apis` | 12/12 |
| 17 (37) | `google_apis_playstore` | 12/12 after the local network fix. Before it, pairing failed: Android 17 drops the app's traffic to private addresses (it targets SDK 37) until **Nearby devices** is allowed. |

These six debug runs predate the SMS-only release packaging changes.
Android 12, 14 and 15 ran before the Android 17 permission changes.

After separating the release builds, Android 16 and 17 each passed all 11
debug checks without instrumentation against the SMS-only gateway. Android
16 used `32e5965`. Android 17 used a working tree with the experiment
switched off and passed all 11 again after the typed-link fix. Both used a
private CA and simulated modems.

The earlier Android 17 run also enrolled an owner with MFA and configured an isolated
HTTPS webhook receiver through the private portal API. The receiver verified
signatures, timestamps and event IDs for one test event, five incoming SMS
(including one received offline) and 16 status events. Each of four sends
produced `queued`, `dispatched`, `submitted` and `delivered`. Pre-pairing
history produced no event.

**Owner-signed APK, 2026-12-25.** SHA-256:
`ba678f13a00d157b3f1012b2289606587947f54619865b54785615ba5c99be63`.
On fresh, offline Android 16 and 17 emulators, we copied the APK to the
Download folder and opened it through Files. Android 17 returned to the
list from the Downloads shortcut, but opening the file from internal storage
started the system installer. On both versions, denying camera access left
manual pairing available. After **Only this time**, a virtual camera scanned
a synthetic QR code and filled in the expected HTTPS address and 65-character
masked code. The app stayed on the confirmation screen without SMS permissions.
This did not test a browser download, an online Play Protect scan, a physical
camera or successful registration.

**Installed from a downloaded file** (Files app and the system package
installer, `packageSource=3`, debug builds):

| Android | Result |
|---|---|
| 13 | SMS granted normally, both from the app and from Settings. |
| 15 | SMS refused with "App was denied access to SMS". After the app had asked once, **App info → ⋮ → Allow restricted settings** appeared, and SMS was then granted from the app's **Open settings**. A grant attempted only from Settings didn't make the menu item appear. |
| 17 (Google Play image) | Play Protect asked to scan the unknown app (**Install without scanning** used). SMS then behaved as on 15, and the app's dialog showed its new hint. **Nearby devices**: denying it showed the app's explanation; pairing again and allowing it paired the phone. |

## Verified on a physical phone

One Microsoft Surface Duo, Android 12 (API 32), one stc SIM, a debug APK, real
SMS to the owner's own number, driven through real MCP calls and the real UI.

| Behavior | Evidence |
|---|---|
| Pairing by deep link; permission flow through the real dialogs | Device reached `ready` with its SIM. Pairing never auto-submits. |
| History sync | 49 messages in 8 conversations; the gateway count equals the phone's provider count. |
| SIM permission granted **after** the first sync | All 49 messages moved from "unknown SIM" to the SIM; 0 left under unknown; total unchanged (no duplicates). |
| Live inbound messages | Messages that arrived after sync reached the gateway within seconds, with timestamps matching the phone's rows to the millisecond. They were carrier-originated, not a text from a second handset. |
| Remote send | `queued`, `dispatched`, `submitted`, `delivered`; one outgoing row in history per send. |
| Multipart send | A 398-character message tracked as 3 parts, all delivered. |
| Idempotency key | A repeated key returned the same command and sent one SMS. |
| Offline queue | `DEVICE_OFFLINE` without `allow_queue`; with it, queued, then delivered once after the phone resumed. |
| Cancel and expiry | A cancelled and an expired command were never sent. |
| Sending off | `send_sms` returns `SENDING_PAUSED` until the owner enables remote sending on the phone. |
| Pause, resume, unpair | All work. Unpair resets remote sending to OFF. |
| Crash recovery | The service restarts and reconnects in about 2 s. Across repeated mid-send crashes each command produced **at most one SMS**; the outcome was `outcome-unknown` or `delivered`, never a resend. |
| Reverse proxy (Caddy 2) | Pairing, WebSocket, a delivered send, and automatic reconnect within about 5 s after the proxy was stopped and started. Non-allowlisted paths returned 404. |
| Revoke device | The device disappears from MCP lists and cannot be sent to; history stays readable and is marked `revoked`. |

## Since rc.1

`main` removed the debug-only WhatsApp experiment after rc.1 (see the
[changelog](../../CHANGELOG.md)). On 2026-12-31 its source was checked as follows:

| Check | Result |
|---|---|
| Gateway | `go test -race` and `go vet` passed. New tests confirm that WhatsApp tools, frames and searches are refused and that rows written by an experimental build are never listed, granted or dispatched. The runtime image passed the local HTTPS and authenticated API check. |
| Android: JVM and lint | 156 debug and 156 release tests passed, with 14 lint warnings per variant and no errors. Neither APK contains WhatsApp code, a wake lock, a notification listener or an Accessibility service. |
| Android 17 emulator (`google_apis_playstore`) | Debug build: 11 of 11 functional checks, including the Nearby devices prompt. |
| Android 16 emulator (`google_apis`) | Debug build: 11 of 11 functional checks, and the instrumented test passed. |

Both emulator runs used a private CA and a simulated modem. The physical phone
and signed-APK checks were not repeated. No new signed APK was built from
`main`; the rc.1 download is unchanged.

## 1.0.0-rc.2

Built from `916b481` on 2027-01-01 after merging the Dependabot updates
([#1](https://github.com/mrahmadt/handsetbridge/pull/1),
[#2](https://github.com/mrahmadt/handsetbridge/pull/2),
[#3](https://github.com/mrahmadt/handsetbridge/pull/3)).

| Check | Result |
|---|---|
| Toolchain update | Gradle 9.9.4, AGP 9.5.3, Kotlin 2.5.0 Compose compiler. The wrapper JAR and distribution SHA-256 matched services.gradle.org. AGP 9.5 enforces Compose UI 1.13.1's requirement of `compileSdk` 37.1, which was added; `targetSdk` stays 37. |
| Gateway | `go test -race` and `go vet` passed with websocket 1.8.17, jsonschema-go 0.4.4 and go-sqlite3 1.14.55. The `1.0.0-rc.2` runtime image passed the local HTTPS and authenticated API check. `shellcheck` and the Python syntax check passed. |
| Android: JVM and lint | 156 debug and 156 release tests passed, with 12 lint warnings per variant and no errors. |
| Android 17 emulator (`google_apis_playstore`) | Debug build of the updated source, before the version bump: 11 of 11 functional checks. |
| Signed APK | SHA-256 `5d2e4650ee896e81a9bee95decbbc6f3107c733faf8d9694ae03443141f8706d`, `versionCode` 4. One v3 signer matching the [recorded fingerprint](../../README.md#verify-the-download). `scripts/release/verify-apk.sh` passed on the original and on the file downloaded from the release, which was byte-identical. |
| Signed APK: untrusted TLS | Android 16 and 17 emulators: installed hash matched, the private test CA was rejected and no phone registered. |
| Signed APK: update from rc.1 | Android 17 emulator: the rc.1 download installed and started; rc.2 installed over it in place (same first-install time, `versionCode` 3 to 4) and started without a crash. |

Not repeated for rc.2: the physical phone, installation through Files, QR
scanning and the debug emulator matrix on Android 12–16.

## 1.0.0-rc.4

Built on 2027-01-02 from the commit tagged `v1.0.0-rc.4`. It adds MCP Apps
conversation excerpts (gateway schema v11), opt-in contact sync (v12) and
contact edits (v13; Android database v2).

| Check | Result |
|---|---|
| Gateway | The test image ran `go test -race` and `go vet` for both packages. The default build registers 12 MCP tools. The `1.0.0-rc.4` runtime image passed the local HTTPS and authenticated API check. `shellcheck` and the Python syntax check passed. |
| Android: JVM and lint | 226 debug and 226 release tests passed, with 7 lint warnings per variant and no errors. The tests include the Room migration from database v1 to v2, run against the exported schemas. |
| Contact edits on the Surface Duo | Debug build under a separate package against an isolated gateway (Android 12). With edits off, requests returned 409. An update applied in about 0.2 s and the gateway's copy changed at once. A change that conflicted with the phone kept the phone's value. A duplicate name returned `CONTACT_EXISTS`, and a new contact was saved in **This phone only**. An edit resent after the app was frozen and killed was applied once. A contact held only by a read-only account was refused with `read_only`. A joined contact's job title changed in place without a duplicate row. Turning edits off returned 409 at once. |
| Contacts watcher fix | With the signed build of the `v1.0.0-rc.3` tag on the Surface Duo, contacts added or changed on the phone didn't reach the gateway when Contacts access was granted after pairing, until the app restarted or reconnected. Android refuses a contacts watcher without that permission, and the app tried only once, when the connection started. It now tries again when access is granted and when sharing is turned on. A new emulator harness check grants Contacts access after pairing, turns sharing on and then adds a contact: before the fix it timed out after 120 s on Android 16 (the other 11 checks passed); with the fix, debug builds passed all 12 functional checks on Android 16 and 17, and the contact arrived in 26–28 s without an app restart. The `v1.0.0-rc.3` tag on `4fa7680` has this bug and was never published; rc.4 replaces it. |
| Signed APK | SHA-256 `25689284ab66b55b30778840d31d55aba9049599ddb496443afc3d5ef1534cd0`, `versionCode` 6. One signer matching the [recorded fingerprint](../../README.md#verify-the-download), using APK Signature Scheme v2 (rc.2 used v3; Android accepted the update). `scripts/release/verify-apk.sh` passed on the original and on the file downloaded from the draft release, which was byte-identical. |
| Signed APK: untrusted TLS | Android 16 and 17 emulators: installed hash matched, the private test CA was rejected and no phone registered. |
| Signed APK: update from rc.2 | Android 17 emulator: the rc.2 download installed and started; rc.4 installed over it in place (same first-install time, `versionCode` 4 to 6) and started without a crash. |
| Signed APK on the Surface Duo over trusted HTTPS | The downloaded rc.4 APK, installed with adb (hash matched) on a Surface Duo (Android 12, real SIM) after removing the previous build, with no permissions granted. A disposable `1.0.0-rc.4` gateway sat behind a Cloudflare quick tunnel (publicly trusted certificate) and Caddy, which passed only `/healthz`, `/phone/pair` and `/phone/ws` (the API returned 404 there). A pairing link filled in the details; after **Pair phone** the app connected and synced 65 messages in 8 conversations. Read messages showed the app's explanation, then Android's SMS dialog. SIM cards showed Android's "make and manage phone calls" dialog. Send messages was granted without a dialog, because the SMS group was already allowed. **Share contacts** showed the app's confirmation and then Android's contacts dialog. 462 contacts reached the gateway, and the same app process started watching contacts. A contact added on the phone reached the gateway 28 s later, and its deletion 31 s later. Remote sending needed the app's cost confirmation. One SMS to the owner's other handset was submitted in 1.8 s and delivered (carrier report) in 3.8 s, and the owner confirmed it arrived; its sent copy synced in 4 s. Two carrier texts that arrived meanwhile synced live. After a gateway restart, the phone reconnected in about 2 s. |
| Contact edits with the signed rc.3 build (Surface Duo) | The contact edit code is unchanged in rc.4. Turning on **Allow contact edits** showed only the app's confirmation; Android granted Change contacts without a dialog because Contacts was already allowed. New contacts defaulted to the phone's Google account. `create_contact` applied in 0.3 s; the contact was saved in that account's My Contacts group and uploaded to Google in about 35 s. A messaging app's sync then linked its own copy, which changed the contact's ID. `update_contact` with the old ID failed safely with `not_found` (see [known limitations](#known-limitations)), and with the new ID it applied in 0.3 s. The test contact was then deleted on the phone. |

## Gateway TLS under emulation

On this ARM Mac, the emulated linux/amd64 gateway passed its internal health
check, but macOS curl (LibreSSL 3.3.6) reported `bad decrypt` and Python
(LibreSSL 2.8.3) reported `bad record MAC`. Curl also failed against an
independent Go 1.27.5 `http.ListenAndServeTLS` server under the same emulation.
The same clients worked against the native arm64 gateway. This does not
establish how a native amd64 host behaves. Use the native image for your
host. Run the [local gateway check](../RELEASING.md#local-checks) on native
hardware before claiming support for an architecture.

## Not verified

- **Other hardware.** Only one physical phone: a Surface Duo on Android 12. No physical Pixel, Samsung or other vendor, no Android 13+ hardware, no dual-SIM or eSIM phone, and no OEM battery manager. The emulators run stock Android, without vendor changes, real carriers or dual SIM.
- **The final APK on a physical phone, installed as users will.** The signed rc.4 download was tested end to end over publicly trusted HTTPS on the Surface Duo, but it was installed with adb and paired through a pairing link. Installing it through Files or a browser and scanning a QR code on a physical phone remain untested. Follow the [signed APK checks](../RELEASING.md#signed-apk-checks).
- **Long-running behavior.** No multi-day soak, Doze, Wi-Fi to cellular switching, or gateway restart under load.
- **A kill during a send.** `kill -9` of the idle app recovers on every emulator. The Surface Duo's mid-send crash tests used `am crash`, which leaves the process blocked on a dialog instead of dying. A true `SIGKILL` or out-of-memory kill mid-send was not tested.
- **Inbound text from a second handset.** In a separate two-emulator trial, the sender reported delivery but the peer inbox had no matching SMS. The matrix tests inbound sync by injecting SMS independently.
- **Instrumented coverage.** Only one instrumented test exists; the sync engine, service and UI have JVM tests, the emulator harness and manual device runs.
- **Native linux/amd64.** External HTTPS and authenticated API access still need confirmation on an amd64 host.
- **Penetration test.** Only the agent review above.

## Known limitations

- `outcome-unknown` after a crash during sending is by design. Check the phone's sent history before re-sending; the gateway never retries it.
- The gateway cap (`--max-sends-per-hour`, default 60), phone cap (default 30) and optional app cap all apply.
- The portal supports one owner. Offline status and last seen cannot distinguish an uninstall from a phone that lost power or connectivity.
- Unpairing in the app does not revoke the device on the gateway. Use **Revoke phone** in the portal or run `revoke-device`.
- With an IP-address origin, Caddy needs `default_sni` (see the deployment guide). Use a hostname.
- Sending with `allow_queue` to a device marked `restore-required` is accepted and waits until it expires.
- A command already `submitted` is not changed by revoking the device.
- Data written by pre-release development builds (before stable message keys) is duplicated if re-synced; fresh installs are unaffected.
- SMS text only; no MMS or RCS. Apps can change or add contacts only while **Allow contact edits** is on in the phone app, and never delete one. Contacts held only by a read-only account (such as a messaging app's) can't be changed. Distribution is by direct download. Google Play restricts SMS permissions.
- A contact's ID changes when Android links or unlinks contacts, for example when a messaging app's sync adds a linked copy just after a contact is created. Requests with the old ID fail as not found; search again for the new one.
- On Android 15 and later, an APK installed from a downloaded file needs **Allow restricted settings** once before SMS access can be granted ([steps](deployment.md#choose-permissions-and-verify-the-connection)). Google Play Protect may also ask to scan it before installing.
- On Android 17, a gateway with a local network address needs the **Nearby devices** permission, which the app requests when pairing.
- The portal's sign-in limit (10 attempts a minute) is shared by all clients, so anyone who can reach the private portal can slow the owner's sign-in. Keep the portal private (SSH tunnel or VPN), as documented.
- A pairing link or QR code fills in whichever gateway it names. The app shows the gateway URL and pairs only after **Pair phone**; use codes from your own portal only.

## Owner steps before a release

1. Confirm `mrahmadt/handsetbridge` or update repository references. Review the source and history before making them public. Disable Actions in repository settings, enable private vulnerability reporting and protect `main`.
2. Confirm the [signing key and password are backed up offline](../RELEASING.md#one-time-setup). Use the existing key for every update and check its certificate against the [published fingerprint](../../README.md#verify-the-download). Keep the key and passwords off GitHub.
3. Run the [local checks](../RELEASING.md#local-checks) on the intended revision. Review the release notes, carrier terms, privacy implications, trademark use and third-party notices.
4. [Package the signed APK locally](../RELEASING.md#cutting-a-release), tag the tested commit `v1.0.0-rc.1` and create the draft manually. Verify the downloaded APK, checksums and signing identity.
5. Run the [signed APK checks](../RELEASING.md#signed-apk-checks) with a dedicated, publicly trusted HTTPS hostname. Install the same download on a physical test phone without adb. Confirm permission prompts, QR pairing, sync, an authorized send, receipt and reconnect.
6. Publish as a **pre-release** only after these checks. Confirm users can download the APK and build the gateway from the tagged source with `./setup.sh`.

## Before stable 1.0.0

- Collect [device reports](https://github.com/mrahmadt/handsetbridge/issues/new?template=device_report.yml) from physical Pixel, Samsung and dual-SIM/eSIM phones. Check SIM selection, pairing, incoming and outgoing SMS, offline queue, reboot and vendor battery settings.
- Run a multi-day soak with Doze, Wi-Fi/cellular handovers and gateway restarts. Check for missed messages and duplicate sends.
- Review enrollment, MFA recovery, key custody, private listener isolation, app grants and the proxy allowlist with a human reviewer.
