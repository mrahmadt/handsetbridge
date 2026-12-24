<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/brand/logo-on-dark.svg">
  <img alt="HandsetBridge" src="docs/brand/logo-on-light.svg" width="320">
</picture>

# HandsetBridge for Android™

A project by Yana, an open-source personal AI assistant platform.
HandsetBridge does not depend on the Yana assistant. Apps can use the
[HTTPS JSON API](docs/phase-2/api.md) directly or the Model Context Protocol (MCP).
The gateway can also notify apps of incoming SMS and send-status changes
through [signed HTTPS webhooks](docs/phase-2/webhooks.md).

**Status: beta, updated 2026-12-23.** The gateway and the Android app are
implemented end to end and have been run together on one physical phone
(Microsoft Surface Duo, Android 12): pairing, history sync, live inbound
messages, SIM selection, remote sends with delivery reports, cancel and expiry,
an offline queue, and recovery after a crash. The product is **not release
published**: there is no signed APK and no published gateway image yet. The
[release checklist](docs/phase-2/release-checklist.md) lists what is verified,
what is not, and the manual steps that remain.

The [private owner portal](docs/phase-2/deployment.md#private-owner-portal)
manages Android phones, app keys and per-SIM access. Sign-in requires a password
and an authenticator code. The portal has no SMS browser or send interface. Android
phones initiate encrypted connections to that gateway and keep their normal
default SMS app. There is no project-run backend, phone listener, FCM or screen
recording. Optional, off by default: the phone can also sync and send WhatsApp
messages through WhatsApp's notifications and an Accessibility service limited to
WhatsApp ([details](android-app/README.md#whatsapp)).

## Start here

- [Paired H brand kit](docs/brand/) — [visual guide](docs/brand/identity.svg), [usage](docs/brand/usage.txt), logos and icons
Follow the [installation walkthrough](docs/phase-2/deployment.md#one-command-setup)
to [open the private admin portal](docs/phase-2/deployment.md#private-owner-portal),
[create the owner account with MFA](docs/phase-2/deployment.md#create-the-admin-account-and-enable-mfa)
and [add an Android device](docs/phase-2/deployment.md#add-an-android-device).

With Docker running, start a local gateway and portal from the project root:

```sh
./setup.sh
```

For phones connecting over the internet, use your server's DNS name instead:

```sh
./setup.sh --domain sms.example.com
```

The installer creates the encrypted database and key. Back up
`gateway/secrets/db.key` separately. Trust the [portal certificate](docs/phase-2/deployment.md#open-the-portal-in-your-browser)
and use the **15-minute setup token** printed in the terminal to enroll at
`https://localhost:9443/`. The portal stays private in both modes. A phone
needs a reachable gateway address, such as `https://sms.example.com`, or a
[private Wi-Fi setup](docs/phase-2/deployment.md#trying-it-without-a-domain-debug-build).

- [Recover owner access](docs/phase-2/deployment.md#recover-owner-access): expired setup token, lost authenticator or forgotten password
- [Deploying HandsetBridge](docs/phase-2/deployment.md): manual installation, TLS, app permissions and operations
- [JSON API v1](docs/phase-2/api.md): eight HTTPS operations for apps without MCP
- [Webhooks](docs/phase-2/webhooks.md): configure a receiver, verify signatures and handle retries
- [Release checklist](docs/phase-2/release-checklist.md): verified scope, known limitations, owner steps
- [Wire protocol v1](docs/phase-2/protocol.md): the phone-to-gateway contract
- [Gateway](gateway/README.md) and [Android app](android-app/README.md): component details, build and test commands

## Review the Phase 1 work

- [Findings, recommendations, and approval gate](docs/phase-1/decision-record.md)
- [Dated source register](docs/phase-1/sources.md)
- [Requirements-to-tests matrix](docs/phase-1/requirements-to-tests.csv)
- [Architecture and data flows](docs/phase-1/architecture.md)
- [Threat model and risk register](docs/phase-1/threat-model.md)
- [MCP and shared-domain contract proposals](docs/phase-1/contracts.md)
- [Real-device test plan](docs/phase-1/device-runbook.md)
- [Local evidence and milestone status](docs/phase-1/evidence.md)
- [Emulator capture, encrypted storage, MCP client and local image results](docs/phase-1/local-lab.md)
- [Dependency and license inventory](docs/phase-1/dependencies.md)
- [Disposable probe instructions](prototype/README.md)
- [Gateway implementation status and current test instructions](gateway/README.md)

**The architecture direction and Phase 2 start were approved in Phase 1.** The
feasibility probe under `prototype/` is deliberately smaller than the product:
metadata-only capture, manual on-phone consent for every send, and an
authenticated WSS receipt sink. It is kept as the record of what was built and
tested in Phase 1; nothing sends an SMS merely by building, installing or
starting it.

The production code lives in two separate projects:

- [`gateway/`](gateway/): a Go gateway with an encrypted SQLCipher store, API-key
  JSON API and MCP access (list devices, list conversations, read, search, send, get status,
  cancel), single-use phone pairing, a live WebSocket link to phones, a durable
  send ledger, encrypted backup and restore, and a non-root container image with
  a Compose example.
- [`android-app/`](android-app/): a Kotlin app with a foreground service, message
  sync (history backfill plus live changes), SIM inventory, a send executor with
  crash-safe never-retry semantics, and a Compose dashboard with a pause switch
  and an hourly send cap.

OAuth, multi-user administration, a signed release APK, a published
container image, and Play Store distribution are out of scope for this beta.

HandsetBridge project code is licensed under [Apache-2.0](LICENSE); third-party
components retain their [own licenses](docs/phase-1/dependencies.md).
The probe does not establish a production package identity or publish a release.

The project was renamed from its working name "Yana-Android" on 2026-12-11; see
the [decision record](docs/phase-1/decision-record.md). The Phase 1 probe, its
built artifacts and the dated evidence keep the earlier identifiers
(`org.example.yana.probe`, `yana-*` file names) because they record what was
built and tested. Android is a trademark of Google LLC.
