# Product

<!-- impeccable:product-schema 1 -->

## Platform

android

## Users

People who want AI agents or workflow tools to read, search, and send SMS
through phones they own, including self-hosters managing a household gateway.

## Product Purpose

HandsetBridge connects Android phones to an owner-operated gateway. The gateway
exposes message and send capabilities to explicitly authorized AI clients; the
phone syncs messages and executes approved commands while its normal SMS app
remains the default.

## Positioning

The phone is a user-controlled sync agent and SMS executor, not an AI endpoint
or a project-hosted service. The gateway is self-hosted. The beta has one
owner, multiple individually authorized apps and multiple paired phones.

## Operating Context

The gateway runs in an owner-managed container. Phones pair with a one-time
code, initiate encrypted connections, and can be dedicated always-powered
devices or personal phones. Apps connect over MCP or the HTTPS JSON API.
Each app can receive signed HTTPS notifications for incoming SMS and its own
send-status changes, subject to the same phone, SIM and content permissions.
An owner can also turn on WhatsApp on the phone: the gateway then syncs WhatsApp
messages from notifications and can send through the owner's personal WhatsApp,
but only for apps granted that phone's WhatsApp line.
The separate owner portal requires a password and authenticator code, opens
on Phones and offers an Apps view of the same permissions. It does not expose
message browsing, recipients or sending.

## Capabilities and Constraints

- Android 12+; Kotlin, Jetpack Compose Material 3, Room, WorkManager, OkHttp,
  and Android Keystore are the approved production direction.
- Pairing selects a message history window, defaulting to 90 days.
- The app never becomes the default SMS app and must not request that role.
- MMS, RCS, contact names, phone-hosted MCP and FCM are outside v1. Screen
  recording is prohibited. Android UI control is limited to the optional,
  off-by-default WhatsApp feature: a notification listener and an Accessibility
  service that only see WhatsApp. It is not the WhatsApp Business API and can put
  the WhatsApp account at risk under WhatsApp's terms.
- SMS send and unattended dispatch require explicit authorization and safeguards.
- Current production Android app (beta): pairs, syncs history and live messages,
  reports SIMs, and executes remote sends only after the owner turns on "Allow
  remote sending" on the phone. A phone-side hourly cap and a pause switch apply.

## Evidence on Hand

The Phase 1 feasibility probe and device evidence are documented under
`prototype/` and `docs/phase-1/`. They are not a production app or a release
signing approval. The production gateway is under `gateway/` and the production
app under `android-app/`; what has and has not been verified is in
`docs/phase-2/release-checklist.md`.

## Product Principles

- Keep the user's normal SMS app and phone authority intact.
- Keep AI access on the self-hosted gateway, never on an inbound phone listener.
- Minimize phone permissions and make network and sending state visible.
- Preserve tenant isolation, consent, and reliable sync acknowledgements.
- Prefer owner-controlled deployment without product-imposed quotas.
