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
or a project-hosted service. The gateway is self-hosted. The release has one
owner, multiple individually authorized apps and multiple paired phones.

## Operating Context

The gateway runs in an owner-managed container. Phones pair with a one-time
code, initiate encrypted connections, and can be dedicated always-powered
devices or personal phones. Apps connect over MCP or the HTTPS JSON API.
Each app can receive signed HTTPS notifications for incoming SMS and its own
send-status changes, subject to the same phone, SIM and content permissions.
The separate owner portal requires a password and authenticator code, opens
on Phones and offers an Apps view of the same permissions. It does not expose
message browsing, recipients or sending.

## Capabilities and Constraints

- Android 12+; Kotlin, Jetpack Compose Material 3, Room, WorkManager, OkHttp,
  and Android Keystore are the approved production direction.
- Pairing selects a message history window, defaulting to 90 days.
- The app never becomes the default SMS app and must not request that role.
- MMS, RCS, contact deletion, phone-hosted MCP and FCM are outside v1. Contacts
  are an opt-in mirror (off by default, its own app permission), used for names
  on messages and for sending by name. Apps may change or add contacts only with
  a separate permission and while the user allows contact edits on the phone,
  which is off by default; every edit is logged. Screen
  recording is prohibited. The app has no notification listener or
  Accessibility service.
- SMS send and unattended dispatch require explicit authorization and safeguards.
- Current Android app (1.0.0-rc.4): pairs, syncs history and live messages,
  reports SIMs, and executes remote sends only after the owner turns on "Allow
  remote sending" on the phone. A phone-side hourly cap and a pause switch apply.
  It shares contacts only while "Share contacts" is on and applies contact edits
  only while "Allow contact edits" is on.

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
