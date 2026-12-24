# Release checklist

Status of HandsetBridge **0.2.0-alpha01** (beta), as of 2026-12-24, including the opt-in WhatsApp feature. This lists
what was verified and how, what was not, the known limitations, and the manual
steps only the owner can do. Nothing here is a release approval.

## Verified automatically

| Check | Result |
|---|---|
| Gateway: `go test -race` and `go vet`, linux/arm64 | Pass in both packages, including setup reruns, app scopes, JSON/MCP interoperability, MFA, webhooks and restore. |
| [Webhooks](webhooks.md) | Isolated HTTPS receiver and simulated WebSocket phone: signature verification, history and duplicate suppression, four send states, independent receivers, retry after a 503 across a gateway restart, removal and revocation. Portal controls exercised at desktop and mobile widths with fixture responses. No public receiver or carrier traffic. |
| `./setup.sh` | Docker Desktop on macOS: new encrypted store, local TLS, MFA enrollment, repeat setup without changing keys or enrolled owner. Domain mode exercised on loopback with Caddy's local CA, not public certificate issuance. |
| Owner portal and JSON API | Local HTTPS Compose deployment, headless Chrome at desktop and mobile widths, simulated dual-SIM WebSocket phone. Checked MFA enrollment and sign-in, pairing, single-SIM API results, permission changes, rotation, revocation, offline status and sign-out. No carrier traffic. |
| Gateway: WhatsApp (`whatsapp_test.go` and the full suite, `go vet`, `gofmt`) | Pass with SQLCipher in Docker (without `-race`): exact-line access only, frames bound to their own line, the WhatsApp send path and switch, `whatsapp.received` and `channel` in status webhooks, migration of v9 rows to SMS, and the portal grant. |
| Android: JVM unit tests (`testDebugUnitTest`) | 164 tests, 0 failures, 0 errors, 0 skipped. |
| Android: lint | 0 errors, 18 warnings (KTX suggestions and newer dependency versions). |
| In-app QR pairing | Android 16 emulator with a virtual camera and isolated gateway: camera denial and manual fallback, Back, rejection of an authenticator QR, portal QR autofill, no registration until confirmation, then online. No SMS permissions granted. Physical camera scanning remains unverified. |
| Android: instrumented test (`androidTest`, 1 test: Keystore-encrypted credential round trip) | Passes on the Surface Duo. It was run with `am instrument` because `connectedDebugAndroidTest` uninstalls the app afterwards. |
| Android: `assembleDebug`, `assembleRelease` | Both build. The release APK is **unsigned** and has not been installed anywhere. |
| Release APK contents | No cleartext traffic, no network security config and no development CA. |

Reproduce:

```sh
(cd gateway && docker build --platform linux/arm64 --target test -f Dockerfile -t handsetbridge-gateway-test:local .)
(cd android-app && ./gradlew testDebugUnitTest assembleDebug assembleRelease lint)
```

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

- **Other hardware and Android versions.** Only a Surface Duo on Android 12. No Pixel, Samsung, Android 13+, dual-SIM or eSIM phone, and no OEM battery manager.
- **Sideloaded install on Android 13+.** Those versions can block the SMS permissions for apps not installed by a store until the owner allows restricted settings in the app's info page. Adb installs are exempt, so this path was never exercised.
- **The release build.** It compiles but was never signed, installed or run, and never paired against a publicly trusted certificate.
- **Long-running behavior.** No multi-day soak, Doze, Wi-Fi to cellular switching, or gateway restart under load.
- **A real kill.** Crash tests used `am crash`, which leaves the process blocked on a dialog instead of dying. A true `SIGKILL` or out-of-memory kill mid-send was not tested.
- **Inbound text from a second handset** (see above).
- **Instrumented coverage.** Only one instrumented test exists; the sync engine, service and UI have JVM tests and manual device runs but no instrumented tests.
- **Gateway on linux/amd64** in this run (arm64 only).
- **Security review.** No independent review or penetration test.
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
- `--help` on gateway subcommands prints "flag: help requested" without usage text.
- SMS and WhatsApp text only. No MMS, RCS, contact names or WhatsApp media.
- WhatsApp uses the owner's personal account through notifications and an Accessibility service, not the WhatsApp Business API. Automated sending can break WhatsApp's terms and get the account restricted. Capture misses muted chats, a chat open on screen, earlier history, the owner's own messages sent from WhatsApp, and anything that never posted a notification. Incoming WhatsApp messages stay unread on the gateway. Only `com.whatsapp` is supported, not WhatsApp Business. See the [Android README](../../android-app/README.md#known-limitations) for the full list.
- Google Play also requires a declaration and approval for Accessibility service use outside accessibility tools, another reason the app is distributed outside Play.
- The app has no launcher icon yet.
- There is no CI configuration in the repository.
- The app cannot be distributed through Google Play, whose policy restricts the SMS permissions to default SMS apps. Distribute by direct download or a store that allows it.

## Owner steps before a release

1. **Signing.** Create a release keystore offline and back it up. Configure signing from local properties or the environment, never from source. Run `assembleRelease`, check it with `apksigner verify`, and publish the signing-certificate SHA-256 and the APK checksum.
2. **Gateway image.** Build, scan, and push to your registry (the approved name is `ghcr.io/mrahmadt/handsetbridge-gateway`, with the publisher still to be confirmed). Pin deployments by digest.
3. **Real TLS.** Put the gateway on a hostname with a certificate from a public CA. Pair the **signed release APK** against it and repeat a send and a reconnect.
4. **Install path.** Install the signed APK the way users will (not through adb), including the Android 13+ restricted-settings step for the SMS permissions, notification access and the accessibility service.
5. **Device matrix.** Repeat pairing, sync, send, offline queue, and reboot recovery on at least one Pixel, one Samsung, one dual-SIM phone and Android 13, 14 and later. Check each vendor's battery manager. For WhatsApp, also repeat capture, a notification reply and an Accessibility send on a phone with a screen lock, and in a second language.
6. **Soak.** Leave a phone connected for several days with periodic sends. Watch for Doze, network changes and gateway restarts. Include low-volume WhatsApp sends on a test account (not a personal one) to see whether WhatsApp restricts it.
7. **True kill test.** Kill the app process during a send (for a debug build, `adb shell run-as io.github.mrahmadt.handsetbridge kill -9 <pid>`) and confirm at most one SMS.
8. **Backups.** Restore a backup on a clean host using only your recovery key custody, and confirm phones must pair again.
9. **Security review.** Review the WhatsApp notification listener and accessibility service (what they can read and press, and that only granted keys reach the WhatsApp line), owner enrollment and recovery, MFA, sessions, private listener isolation, pairing, device authentication, JSON/MCP app permissions, key custody and the proxy allowlist. Audit dependencies for known vulnerabilities (Go and Gradle).
10. **Legal.** Check your carrier's terms for automated sending and WhatsApp's terms for automated use of a personal account, write a privacy notice (the gateway operator can read all messages, including other people's WhatsApp messages in the owner's chats and groups), review use of the WhatsApp name, complete third-party license notices and a release SBOM, and clear the name and trademark use ("for Android" only).
11. **CI.** Add automated gateway and Android checks before accepting outside changes.
