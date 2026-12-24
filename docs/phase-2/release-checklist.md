# Release checklist

Status of HandsetBridge **1.0.0-rc.1** (release candidate), as of 2026-12-24, including the opt-in WhatsApp feature. This lists
what was verified and how, what was not, the known limitations, and the manual
steps only the owner can do. Nothing here is a release approval.

## Verified automatically

| Check | Result |
|---|---|
| Gateway: `go test -race` and `go vet`, linux/arm64 | Pass in both packages on the final gateway code (uncached run), including setup reruns, app scopes, JSON/MCP interoperability, MFA, webhooks, restore, the proxy-aware pairing limit, `--help`, `version` and the `healthcheck` command. |
| Gateway: `govulncheck` v1.11.0 | No vulnerabilities found. |
| Gateway image: Trivy 0.58.1 | Go binary: 0 findings. Debian bookworm base: 229 OS findings, none with a fix available (11 HIGH; 1 CRITICAL, zlib CVE-2023-45853 in minizip, which the gateway doesn't use). Removing curl removed 79 HIGH findings. Dependabot keeps the pinned base image digest current. |
| [Webhooks](webhooks.md) | Isolated HTTPS receiver and simulated WebSocket phone: signature verification, history and duplicate suppression, four send states, independent receivers, retry after a 503 across a gateway restart, removal and revocation. Portal controls exercised at desktop and mobile widths with fixture responses. No public receiver or carrier traffic. |
| `./setup.sh` | Docker Desktop on macOS: new encrypted store, local TLS, MFA enrollment, repeat setup without changing keys or enrolled owner. Domain mode exercised on loopback with Caddy's local CA, not public certificate issuance. Rerun on 2026-12-24 from a clean copy with the curl-free rc.1 image: the container became healthy through its built-in `healthcheck` and the owner setup token printed. |
| Owner portal and JSON API | Local HTTPS Compose deployment, headless Chrome at desktop and mobile widths, simulated dual-SIM WebSocket phone. Checked MFA enrollment and sign-in, pairing, single-SIM API results, permission changes, rotation, revocation, offline status and sign-out. No carrier traffic. |
| Gateway: WhatsApp (`whatsapp_test.go` and the full suite, `go vet`, `gofmt`) | Pass with SQLCipher in Docker (without `-race`): exact-line access only, frames bound to their own line, the WhatsApp send path and switch, `whatsapp.received` and `channel` in status webhooks, migration of v9 rows to SMS, and the portal grant. |
| Android: JVM unit tests (`testDebugUnitTest`) | 167 tests, 0 failures, 0 errors, 0 skipped. |
| Android: lint | 0 errors, 18 warnings (KTX suggestions and newer dependency versions). |
| In-app QR pairing | Android 16 emulator with a virtual camera and isolated gateway: camera denial and manual fallback, Back, rejection of an authenticator QR, portal QR autofill, no registration until confirmation, then online. No SMS permissions granted. Physical camera scanning remains unverified. |
| Android: instrumented test (`androidTest`, 1 test: Keystore-encrypted credential round trip) | Passes on the Surface Duo (run with `am instrument`) and, through `connectedDebugAndroidTest`, on all six emulators below. |
| Android: release build | `versionName` 1.0.0-rc.1, `versionCode` 3, signed from the `HB_RELEASE_*` settings. Checked with a throwaway key: `apksigner verify` and `scripts/release/verify-apk.sh` pass, and a partial signing configuration fails the build. Not yet signed with the real key. |
| Release APK contents | No cleartext traffic, no network security config and no development CA. Debug builds include the CA only when its gitignored file exists. |
| CI and release workflows | `actionlint` and `shellcheck --severity=warning` pass locally. Not yet run on GitHub. |
| Security review | An AI-agent review of the gateway, portal, pairing and Android client found no critical, high or medium issues. Low findings: the pairing limit was shared by all clients behind a proxy (fixed) and the portal sign-in limit is owner-wide (accepted; see limitations). This is not a penetration test. |

Reproduce:

```sh
(cd gateway && docker build --platform linux/arm64 --target test -f Dockerfile -t handsetbridge-gateway-test:local .)
(cd android-app && ./gradlew testDebugUnitTest lint assembleDebug)
python3 scripts/e2e/emulator_e2e.py --image 'system-images;android-35;default;arm64-v8a' --instrumented
```

## Verified on emulators

The [emulator harness](../../scripts/e2e/emulator_e2e.py) ran each version on a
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

Android 13, 16 and 17 ran the final app. Android 12, 14 and 15 ran the app
before the Android 17 changes, which only take effect on Android 17, or on
Android 15+ after Android refuses a permission.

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

### WhatsApp

Same Surface Duo, WhatsApp 2.26.49.97 (personal app, English), an isolated test
gateway, real messages exchanged with the owner's second phone and a group. The
owner confirmed on the receiving phones which messages arrived.

| Behavior | Evidence |
|---|---|
| Capture | Incoming person and group messages were stored once, with the chat ID, the contact or group name (WhatsApp's "(3 messages)" counter removed) and, in groups, the sender. Re-posted notifications created no duplicates. |
| Access | Only keys granted the WhatsApp line saw the line, its conversations, messages and search results. An all-phones key saw none, through both the JSON API and MCP, and got `NOT_FOUND` when sending. |
| Reply through the notification | `submitted` in about 3 s; the reply was stored once as an outgoing WhatsApp message. |
| Send through Accessibility | With the screen off and with HandsetBridge on screen: the screen woke, the message was sent and reached `delivered`, and the phone returned to Home. |
| Send to a new number (`wa.me`) | `submitted`; received on the other phone. |
| Interrupted send | Pressing Home during the send gave `failed` (`composer_unavailable`): nothing sent and no draft left. |
| Sending switch | Off: `SENDING_PAUSED`, and queued commands waited; cancel worked; turning it on (after confirmation) dispatched the queued command. |
| Errors | `send_sms` on the WhatsApp line, invalid recipients and a key without `send` were refused. |
| Webhooks | Signed `whatsapp.received` events reached only the keys granted the line; status events reached only the sending key. |

One of eight uninterrupted Accessibility sends ended `outcome-unknown` (`bubble_not_seen`)
although the message was sent. It was not reproduced afterwards; the service now
searches every WhatsApp window.

## Not verified

- **Other hardware.** Only one physical phone: a Surface Duo on Android 12. No physical Pixel, Samsung or other vendor, no Android 13+ hardware, no dual-SIM or eSIM phone, and no OEM battery manager. The emulators run stock Android, without vendor changes, real carriers or dual SIM.
- **The release build on a phone.** It was signed only with a throwaway key and never installed or paired against a publicly trusted certificate. The emulator install tests used debug builds.
- **Long-running behavior.** No multi-day soak, Doze, Wi-Fi to cellular switching, or gateway restart under load.
- **A kill during a send.** `kill -9` of the idle app recovers on every emulator. The Surface Duo's mid-send crash tests used `am crash`, which leaves the process blocked on a dialog instead of dying. A true `SIGKILL` or out-of-memory kill mid-send was not tested.
- **Inbound text from a second handset** (see above). Emulators inject SMS through the modem.
- **Instrumented coverage.** Only one instrumented test exists; the sync engine, service and UI have JVM tests, the emulator harness and manual device runs.
- **CI on GitHub.** The workflows haven't run yet, so the gateway hasn't been tested on linux/amd64 (local runs were arm64).
- **Penetration test.** Only the agent review above.
- **WhatsApp beyond that run.** A phone with a screen lock (the Duo had none), non-English WhatsApp, other WhatsApp versions, very long messages (whether notifications shorten them), a long-running send volume and WhatsApp's reaction to automated sending.
- **Restricted settings for WhatsApp.** Turning on notification access and the accessibility service for a sideloaded app on Android 13+ (and Android 15's extra confirmation). The test used an adb install.

## Known limitations

- `outcome-unknown` after a crash during sending is by design. Check the phone's sent history before re-sending; the gateway never retries it.
- The gateway cap (`--max-sends-per-hour`, default 60), phone cap (default 30) and optional app cap all apply.
- The portal supports one owner. Offline status and last seen cannot distinguish an uninstall from a phone that lost power or connectivity.
- Unpairing in the app does not revoke the device on the gateway. Use **Revoke phone** in the portal or run `revoke-device`.
- With an IP-address origin, Caddy needs `default_sni` (see the deployment guide). Use a hostname.
- Sending with `allow_queue` to a device marked `restore-required` is accepted and waits until it expires.
- A command already `submitted` is not changed by revoking the device.
- Data written by pre-release development builds (before stable message keys) is duplicated if re-synced; fresh installs are unaffected.
- SMS and WhatsApp text only. No MMS, RCS, contact names or WhatsApp media.
- WhatsApp uses the owner's personal account through notifications and an Accessibility service, not the WhatsApp Business API. Automated sending can break WhatsApp's terms and get the account restricted. Capture misses muted chats, a chat open on screen, earlier history, the owner's own messages sent from WhatsApp, and anything that never posted a notification. Incoming WhatsApp messages stay unread on the gateway. Only `com.whatsapp` is supported, not WhatsApp Business. See the [Android README](../../android-app/README.md#known-limitations) for the full list.
- Google Play also requires a declaration and approval for Accessibility service use outside accessibility tools, another reason the app is distributed outside Play.
- The app cannot be distributed through Google Play, whose policy restricts the SMS permissions to default SMS apps. Distribute by direct download or a store that allows it.
- On Android 15 and later, an APK installed from a downloaded file needs **Allow restricted settings** once before SMS access can be granted ([steps](deployment.md#choose-permissions-and-verify-the-connection)). Google Play Protect may also ask to scan it before installing.
- On Android 17, a gateway with a local network address needs the **Nearby devices** permission, which the app requests when pairing.
- The portal's sign-in limit (10 attempts a minute) is shared by all clients, so anyone who can reach the private portal can slow the owner's sign-in. Keep the portal private (SSH tunnel or VPN), as documented.
- A pairing link or QR code fills in whichever gateway it names. The app shows the gateway URL and pairs only after **Pair phone**; use codes from your own portal only.

## Owner steps before a release

1. **Repository.** Create `mrahmadt/handsetbridge` on GitHub, or replace that name everywhere (README, docs, workflows, CHANGELOG and the image name `ghcr.io/mrahmadt/handsetbridge-gateway`). Push `main` and confirm CI passes.
2. **Signing.** Follow [RELEASING.md](../RELEASING.md): create the release keystore offline with `scripts/release/create-keystore.sh`, back it up, add the `HB_RELEASE_*` secrets and publish the signing-certificate SHA-256 in the README.
3. **Repository settings.** Turn on private vulnerability reporting, Dependabot alerts and branch protection for `main`.
4. **Release.** Push the tag `v1.0.0-rc.1`. The release workflow drafts a release with the signed APK, `SHA256SUMS`, a provenance attestation and a multi-arch gateway image with an SBOM. Review and publish it, then make the GHCR package public.
5. **Install path and real TLS.** Put the gateway on a hostname with a certificate from a public CA. Install the signed release APK the way users will (not through adb), including the restricted-settings step: on Android 15+ for the SMS permissions, and on Android 13+ for notification access and the accessibility service. Pair it and repeat a send and a reconnect.
6. **Device matrix.** Repeat pairing, sync, send, offline queue and reboot recovery on at least one Pixel, one Samsung and one dual-SIM phone, ideally through community [device reports](https://github.com/mrahmadt/handsetbridge/issues/new?template=device_report.yml). Check each vendor's battery manager. For WhatsApp, also repeat capture, a notification reply and an Accessibility send on a phone with a screen lock, and in a second language.
7. **Soak.** Leave a phone connected for several days with periodic sends. Watch for Doze, network changes and gateway restarts. Include low-volume WhatsApp sends on a test account (not a personal one) to see whether WhatsApp restricts it.
8. **Security review.** Review the WhatsApp notification listener and accessibility service (what they can read and press, and that only granted keys reach the WhatsApp line). Consider a human review or penetration test of owner enrollment and recovery, MFA, sessions, private listener isolation, pairing, device authentication, JSON/MCP app permissions, key custody and the proxy allowlist.
9. **Legal.** Check your carrier's terms for automated sending and WhatsApp's terms for automated use of a personal account, write a privacy notice (the gateway operator can read all messages, including other people's WhatsApp messages in the owner's chats and groups), review use of the WhatsApp name, and clear the name and trademark use ("for Android" only). Third-party notices (`THIRD_PARTY_NOTICES.md` and the licences bundled in the image) and the image SBOM are in place; review them.
