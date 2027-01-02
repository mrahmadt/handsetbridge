<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/brand/logo-on-dark.svg">
  <img alt="HandsetBridge" src="docs/brand/logo-on-light.svg" width="320">
</picture>

# HandsetBridge for Android™

**Let your AI agents and apps read and send SMS through your own Android
phone. Self-hosted, no SMS provider, no third-party cloud.**

HandsetBridge has two parts. A small gateway runs on your server. An Android
app on a phone with a normal SIM connects out to it. Agents use the gateway
through the [Model Context Protocol (MCP)](https://modelcontextprotocol.io),
apps use a plain [HTTPS JSON API](docs/phase-2/api.md), and signed
[webhooks](docs/phase-2/webhooks.md) push new messages and send-status changes
to your services. Texts go out from your own number at your normal plan rates.

> **Status: [1.0.0-rc.4](https://github.com/mrahmadt/handsetbridge/releases/tag/v1.0.0-rc.4)
> is an SMS-only pre-release.** Debug builds have run on one physical phone
> and Android 12–17 emulators. The signed APK has paired, synced and sent
> through a publicly trusted HTTPS gateway on that phone (Android 12), and
> installs on Android 16 and 17 emulators. The [release checklist](docs/phase-2/release-checklist.md)
> lists what is verified and what remains before 1.0.0. Please
> [tell us how it works on your phone](https://github.com/mrahmadt/handsetbridge/issues/new?template=device_report.yml).

## Features

- **For AI agents:** MCP tools to list phones and conversations, read, search,
  send SMS, track delivery and cancel queued sends.
- **For apps:** the same operations as a JSON API, plus HMAC-signed webhooks
  with retries.
- **Per-app access control:** each app key gets its own `metadata`, `bodies`
  and `send` grants, limited to chosen phones or SIMs, with expiry and hourly
  send budgets.
- **Sending controls:** remote sending is off until you enable it on the phone.
  You can pause it or set hourly limits. Reuse the same idempotency key when
  retrying a request. The phone never automatically resends a command after
  an uncertain outcome.
- **Private by design:** the gateway stores messages in an encrypted
  (SQLCipher) database on your server. Phones connect out over TLS, so you
  never open a port on the phone. There is no project-run backend, no Firebase
  push and no analytics. Your phone keeps its normal SMS app.
- **Owner portal with mandatory MFA:** pair phones by scanning a QR code,
  issue and scope app keys, and manage webhooks. It deliberately cannot read
  or send SMS.
- **Multiple phones and dual SIM:** pick the phone and SIM per send. History
  sync records which SIM each message used.
- **Resilient:** reconnects after network loss, gateway restarts, app kills and
  reboots. Sends can wait in a queue with a deadline while a phone is offline.

## How it works

![HandsetBridge components and SMS message flows](docs/how-it-works.png)

The phone holds a device credential protected by the Android Keystore. It
uploads SMS history and new messages, and runs send commands only while you
allow remote sending. The gateway checks every app request against that app's
grants and phone/SIM scope. Protocol details are in the
[wire protocol](docs/phase-2/protocol.md).

## Quick start

You need a Linux or macOS host with Docker, a domain name pointing at it (the
release app accepts only publicly trusted HTTPS certificates), and an
**Android 12 or newer** phone with a SIM.

1. **Install the gateway** on the server:

   ```sh
   git clone --branch v1.0.0-rc.4 https://github.com/mrahmadt/handsetbridge.git
   cd handsetbridge
   ./setup.sh --domain sms.example.com
   ```

   The tag builds the gateway that matches the released app; `main` may be
   ahead of it.

   The installer builds and tests the gateway and creates the encrypted
   database and its key; Caddy obtains a public HTTPS certificate. It then
   prints a **15-minute owner setup token**. Back up
   `gateway/secrets/db.key` somewhere separate.

2. **Open the private portal** through an SSH tunnel
   ([how](docs/phase-2/deployment.md#access-a-remote-server)) at
   `https://localhost:9443/`. Enter the setup token, choose a password and
   [scan the MFA code](docs/phase-2/deployment.md#create-the-admin-account-and-enable-mfa)
   with your authenticator app.

3. **Install the Android app.** Download `HandsetBridge-1.0.0-rc.4.apk` from
   the [release page](https://github.com/mrahmadt/handsetbridge/releases/tag/v1.0.0-rc.4) and
   [verify it](#verify-the-download). Open it on the phone and allow your
   browser or file manager to install unknown apps. If Google Play Protect
   shows **App scan recommended**, choose **Scan app**.

4. **Pair the phone.** In the portal, choose **Phones → Pair phone**, then in
   the app tap **Scan pairing QR code**, scan it and tap **Pair phone**. On
   Android 17, if the gateway has a home or office network address, allow
   **Nearby devices** when asked.

5. **Grant the permissions** on the app's dashboard. On **Android 15 and
   later**, Android refuses SMS access to an app installed from a downloaded
   file ("App was denied access to SMS") until you allow it once:
   1. In HandsetBridge, tap **Allow** next to **Read messages**, then
      **Continue**. Android refuses; close its message.
   2. Open **Settings → Apps → HandsetBridge**, tap **⋮** (top right) and
      choose **Allow restricted settings**. The ⋮ menu appears only after
      step 1.
   3. Back in HandsetBridge, tap **Open settings** next to **Read messages**
      and allow **SMS**.

   Android 12 to 14 grant SMS access normally. To send, turn on **Allow remote
   sending** in the app.

6. **Connect an agent or app.** In the portal, choose **Apps → Add app**, pick
   its grants and phones, and copy the key (it is shown only once). For an MCP
   client that supports remote Streamable HTTP servers (the exact configuration
   format depends on the client):

   ```json
   {
     "mcpServers": {
       "handsetbridge": {
         "type": "http",
         "url": "https://sms.example.com/mcp",
         "headers": { "Authorization": "Bearer <app key>" }
       }
     }
   }
   ```

   Or call the API directly:

   ```sh
   curl -s https://sms.example.com/api/v1/list_devices \
     -H "Authorization: Bearer $HANDSETBRIDGE_API_KEY" \
     -H 'Content-Type: application/json' -d '{}'
   ```

To try it at home without a domain, use `./setup.sh` with a
[debug build over Wi-Fi](docs/phase-2/deployment.md#trying-it-without-a-domain-debug-build).
The full guide, with manual installation, TLS options, permissions,
operations and recovery, is in [Deploying HandsetBridge](docs/phase-2/deployment.md).

### Verify the download

Download the APK, `THIRD_PARTY_NOTICES.md` and `SHA256SUMS` together. In the
download directory, run `shasum -a 256 -c SHA256SUMS` (or `sha256sum -c SHA256SUMS`).

HandsetBridge Android signing certificate (SHA-256):

```text
36:C4:70:A3:29:4A:07:06:72:4F:08:57:15:1B:41:32:88:57:60:6A:03:07:86:6F:E7:40:E7:A7:94:F2:7A:D4
```

Before installing, [check the signer](docs/RELEASING.md#verify-the-draft-apk)
against this fingerprint. A checksum alone doesn't
identify the signer. Android requires the same signing identity for updates.

## Compatibility

The **signed 1.0.0-rc.1 APK** installed through Files on Android 16 and 17
emulators. Both scanned a test QR code and filled in the pairing details.
In separate checks, both rejected an untrusted gateway without registering.
The **signed 1.0.0-rc.2 APK** updated an rc.1 installation in place on an
Android 17 emulator and rejected an untrusted gateway on Android 16 and 17.
The **signed 1.0.0-rc.4 APK** did the same, updating rc.2. On a Surface Duo
(Android 12, real SIM), the downloaded file paired with a publicly trusted
HTTPS gateway through a pairing link. It synced history, live texts and
contacts, sent an SMS with a delivery report, and reconnected after a gateway
restart. It was installed with adb; a QR scan and installing through Files
on a physical phone remain untested.

The following results are from **debug builds**:

| Environment | Android | Result |
|---|---|---|
| Microsoft Surface Duo (physical, real SIM and carrier) | 12 | Pairing, history sync, live inbound, sends with delivery reports, cancel/expiry, offline queue, crash recovery |
| Android Emulator, `default` system images | 12, 13, 14, 15 | All 12 harness checks pass |
| Android Emulator, Google APIs image | 16 | All 12 harness checks pass |
| Android Emulator, Google Play image | 17 | All 12 harness checks pass, including the Nearby devices prompt |
| Android Emulator, installed from a downloaded file | 13, 15, 17 | 13: SMS granted normally. 15 and 17: SMS blocked until **Allow restricted settings**, then granted. 17 with Google Play: Play Protect asks to scan first |

The [debug emulator matrix](docs/RELEASING.md#emulator-matrix) checks the
following on a fresh virtual phone:

- pairing through a deep link;
- history and live sync;
- single and multipart sends with delivery reports;
- idempotent retries;
- contact sync when Contacts access is granted after pairing (added in rc.4);
- recovery after a gateway restart, `kill -9` of the app, network loss (with a
  queued send) and a reboot;
- the instrumented tests.

Emulators don't reproduce vendor battery managers (Samsung, Xiaomi, Huawei and
others), real carriers or dual-SIM hardware. That is why
[device reports](https://github.com/mrahmadt/handsetbridge/issues/new?template=device_report.yml)
matter.

## Good to know

- **SMS only:** no MMS, RCS, WhatsApp or other messaging apps. Contact names are
  optional: turn on **Share contacts** in the app and give an AI client the
  `contacts` permission to see names on messages, look people up and send by
  name. To let it fix or add contacts too (never delete), also turn on
  **Allow contact edits** and give it the `contacts_write` permission.
  The app has no notification listener or Accessibility service.
- **Sideloaded only:** Google Play restricts SMS permissions to default SMS apps
  and a few approved uses, so HandsetBridge is not on Google Play. Install the APK from GitHub
  Releases or build it yourself.
- **Keep the phone awake:** use a phone that stays plugged in and on Wi-Fi or
  mobile data. Exempt HandsetBridge from battery optimization. Some vendors
  need extra "never sleep" settings.
- **Costs and carrier rules:** texts are billed by your carrier. Long messages
  count as several parts. Check your plan's terms for automated or bulk sending.
- **`delivered` is a carrier report**, not a read receipt. `submitted` means the
  phone handed the message to the radio.
- **Treat SMS as untrusted input:** an incoming text can contain instructions
  aimed at your AI agent. Grant `send` only to agents you trust.
- **Single owner:** one owner account administers the gateway. There is no
  multi-user or OAuth login.

The [release checklist](docs/phase-2/release-checklist.md) lists exactly what
has and hasn't been verified.

## Documentation

| Guide | What's in it |
|---|---|
| [Deploying HandsetBridge](docs/phase-2/deployment.md) | Installation, TLS, portal and MFA, pairing, app keys, operations, recovery, security notes |
| [JSON API v1](docs/phase-2/api.md) | Operations, fields, errors and idempotency |
| [Webhooks](docs/phase-2/webhooks.md) | Events, signatures, retries and receiver examples |
| [Wire protocol v1](docs/phase-2/protocol.md) | The phone-to-gateway contract |
| [Gateway](gateway/README.md) / [Android app](android-app/README.md) | Component internals, build and test |
| [Release checklist](docs/phase-2/release-checklist.md) | Verified scope, known limitations, open items |
| [Releasing](docs/RELEASING.md) | Local checks, APK signing, emulator matrix and manual releases |
| [Design records](docs/phase-1/decision-record.md) | Phase 1 research, [architecture](docs/phase-1/architecture.md) and [threat model](docs/phase-1/threat-model.md) |

## Contributing and security

Device reports, bug reports and pull requests are welcome. See
[CONTRIBUTING.md](CONTRIBUTING.md) and the [Code of Conduct](CODE_OF_CONDUCT.md).
Please report vulnerabilities privately as described in
[SECURITY.md](SECURITY.md), never in a public issue.

## License

HandsetBridge is licensed under the [Apache License 2.0](LICENSE).
Third-party components keep their own licenses; see
[THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).

HandsetBridge is a project by Yana, an open-source personal AI assistant
platform, and does not depend on the Yana assistant. Android is a trademark of
Google LLC. HandsetBridge is not affiliated with or endorsed by Google. The
`prototype/` directory holds the Phase 1 feasibility probe, kept as a record of
what was tested.
