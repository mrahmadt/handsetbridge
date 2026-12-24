# Phase 1 decisions and feasibility

Date: **2026-12-11 (+03:00)**. Status: **architecture conditionally approved
by the user on 2026-12-10; Phase 2 start approved on 2026-12-11; physical
feasibility gates remain open for release**.
Source IDs refer to [sources.md](sources.md). The user's confirmed decisions are
constraints, not subjects for a new vote. Phase 2 gateway work is in progress.

## Outcome

The architecture is plausible, but **normal APK distribution and real-device
background/SIM behavior are not yet proven across the required targets**.
Initial intake had no attached device. Subsequent Surface Duo tests provide
partial install, capture and single-SIM send evidence; see the dated
[evidence record](evidence.md) for current status. The production gate is
unchanged. The 0.0.2 probe update remains an unsigned, emulator-tested build.
Additional API 37 emulator runs now verify that denying `POST_NOTIFICATIONS`
blocks capture with a clear explanation, and that granting it through Android
UI restores the test path. LAN permission denial/grant, WSS replay, synthetic
capture and force-stop checks also passed in the isolated lab. These results
do not establish notification visibility, background behavior, or installation
on physical Pixel/Samsung devices; they remain Phase 4 release gates.

Three important qualifications:

1. Non-default SMS access is documented (A01-A04), but installer allowlisting,
   runtime permission, Play Protect and OEM policy are independent gates.
   Developer verification does not itself grant SMS access. A GitHub release
   cannot be promised installable everywhere.
2. `remoteMessaging` is a better semantic match than unlimited `dataSync`
   (A07). It does not exempt networking from Doze. An always-powered phone is
   the best initial deployment; personal-phone latency can be unbounded offline.
3. Ordinary apps cannot rely on ICCID (A05). Use a user-approved subscription
   binding epoch, invalidate on subscription changes and uncertain restart,
   revalidate immediately before transmission, and fail closed. Whether this
   detects all relevant OEM SIM-change cases is a release-blocking experiment.

## Approved direction and remaining gates

The user approved the proposed direction conditionally on 2026-12-10. This
approves the recommendations below as the production direction, including
Apache-2.0 as the selected license. It does **not** waive device/install/send
experiments or authorize public publication, purchases, signing-key disclosure,
Google Play submission, or any real SMS without a dedicated consenting recipient.
On 2026-12-11 the user approved beginning Phase 2 before the missing
Pixel/Samsung experiments. This changes phase sequencing only: those physical
checks remain release gates. Phase 2 is currently implementing a single-user,
owner-operated gateway slice. API-key MCP access, pairing/sync, message reads,
FTS search, conversation listing, the durable send queue/status/cancel ledger,
encrypted snapshot/restore, and an unpublished local runtime container/Compose
example are implemented. A test-only synthetic WSS peer exercises durable
dispatch and uncertainty; the serving binary still cannot dispatch commands.
Production phone-side send dispatch, OAuth, webhooks, and release image publication remain
future work. The gateway slice uses synthetic message data only and does not
transmit SMS.

## Approved recommendations

| Decision | Recommendation | Rationale, alternative and gate |
|---|---|---|
| License | [Apache-2.0](../../LICENSE) | Permissive with patent grant; compatible with inspected prior art. Third-party components retain their own licenses and notices. |
| Gateway | Go, standard `net/http`, official MCP Go SDK, SQLite FTS5 with SQLCipher | Single process, small operational footprint, transactional queue/outbox, no Redis/Elasticsearch. SQLite's single writer is acceptable only after home-hardware testing. SQLCipher protects the full searchable store, not merely body columns. Use maintained SQLite bindings linked against a pinned SQLCipher build; prove FTS5, CGO amd64/arm64 builds, WAL and restore before committing to this storage integration. |
| Storage alternative | Plain SQLite on a verified encrypted host volume | Lower binary/build complexity, but pushes encryption setup onto NAS owners and makes safe installation harder. Not a silent fallback. PostgreSQL adds operations/RAM; consider it only if measured workload or a maintained SQLCipher binding fails the gate. |
| Android | Kotlin, Compose Material 3, Room, WorkManager, OkHttp | Compose provides accessible modern native UI; Room gives transactions/migrations; WorkManager reconciles, never drives an always-on socket. Android Keystore protects credential wrapping keys; app-private DB, backup exclusion, and later encrypted storage assessment cover local secrets. Probe uses plain platform controls and SQLiteOpenHelper deliberately; it is not the production UI or persistence choice. |
| Phone transport | TLS WebSocket with versioned JSON envelopes | Widely deployable through owner proxies; explicit sequence/event IDs, transactional ACKs and resumable replay. Binary protobuf is smaller but unnecessary for SMS-scale payloads; SSE plus POST is viable but adds two paths. This protocol is separate from MCP Streamable HTTP. |
| Names | **HandsetBridge for Android** (short form HandsetBridge), credited "by Yana"; **HandsetBridge Gateway**; production Android `io.github.mrahmadt.handsetbridge`; image `ghcr.io/mrahmadt/handsetbridge-gateway` | The user approved this name on 2026-12-11, replacing the working name "Yana-Android". "Android" may appear in an application name only as "for Android" (D06), and a "Yana" prefix would suggest the product works only with the Yana assistant. MCP tools use the `handsetbridge_` prefix; credentials use `handsetbridge_v1`, `handsetbridge_pair_v1` and `handsetbridge_d1`; webhook headers use `HandsetBridge-`. Clear roles; namespace ownership and final publisher must be confirmed. Only GitHub repository-name and domain availability were checked; no trademark clearance was performed. Probe keeps `org.example.yana.probe` and its `yana-*` artifact names, because the dated evidence and the pending Duo upgrade depend on them; it is intentionally not a stable product identity. Do not publish/reserve any name yet. |
| Initial hardware | Google Pixel 9 / Android 17 API 37; Samsung Galaxy S24 **SM-S921B/DS** / Android 16 API 36 | Complement latest platform LAN restriction with Samsung battery/SIM behavior. Proposed UK unlocked variants, EE physical SIM + Vodafone UK eSIM, UK region. Availability is not known; record exact build/baseband/installer/carrier before execution. Android 17 on Samsung is a follow-up when an official OTA is available, not an assumed version. |
| Lower-version coverage | Pixel 6 / stock Android 12 API 31; Galaxy S22 **SM-S901B/DS** / stock Android 12 API 31 | Phase 4 baseline devices, only if available on supported stock firmware. Add API 32-35/36/37 coverage rather than infer it. No flashing or rollback required/authorized by this proposal. |
| Distribution-region check | Pixel 9 in Singapore, Singtel + StarHub, certified stock firmware | Explicit extra install-policy test because D01/D05 identify regional risk. Not a substitute for UK carrier tests; no purchases or subscriptions authorized. |
| Real MCP clients | n8n MCP Client Tool using bearer/API-key credential; official Go SDK client; Claude web custom connector; ChatGPT web connector/developer mode | Covers automation, reproducible SDK calls, and outside-network OAuth connectors. Accounts/features and client versions must be recorded and checked before asserting support. Pre-registration/CIMD preferred; enable bounded DCR compatibility only if a chosen real connector needs it. |

Version snapshot: current AGP docs resolve to 9.5 / Gradle 9.6.0; the probe pins
AGP 9.1.1 / Gradle 9.3.1 / built-in Kotlin 2.2.10 because that combination
explicitly supports installed API 37.0 with JDK 17. OkHttp 5.5.1,
coder/websocket 1.8.16, and Go 1.27.5 are the probe baseline. Versions are
reproducibility inputs, not product decisions.

The Go production recommendation is contingent on continued SQLCipher
maintenance and a complete OAuth AS integration evaluation. Do not mistake the
MCP SDK's token-validation helpers for a secure OAuth authorization server.
Evaluate a maintained OAuth framework (for example Ory Fosite, license and
current maintenance to be verified) rather than inventing OAuth cryptography.
Phase 2 is approved to proceed with API keys while physical checks remain open.

## Current protocol consequence

MCP 2026-07-28 has **no protocol sessions, GET stream or SSE resumption** (M01-M04).
Use POST, per-request metadata and capability negotiation. Support earlier
clients through the official SDK's version-specific implementation and separate
conformance tests, not by mixing session rules into the new revision. DCR is
deprecated, not forbidden; CIMD is recommended, not an exemption from redirect,
issuer, resource, PKCE, consent or SSRF validation.

## Installation and store assessment

The normal release path is owner-signed APK, downloaded and installed using the
ordinary OS flow, with security protections left enabled. Do not use ADB grants,
restricted-permission allowlist commands, role changes, a custom privileged
installer, or disabling Play Protect to call that test a pass.

If blocked, record installer/package verifier, OS/build, region and exact error.
Options to bring back for approval are verified package distribution, appeal/
review of a false-positive block, an honestly qualifying Play exception, or a
documented unsupported route/region. None is automatically authorized here.

Play's cross-device synchronization exception is the closest candidate; backup/
restore is not honest because restoring the provider is out of scope. Device
automation is not a reason to add unrelated OS control. A permission-stripped
Play edition would lose SMS history, live capture and unattended sends and
would not satisfy the core product; do not quietly substitute it.

## Scope and gate

Phase 1 deliverables include the dated matrix, source register, proposals,
diagrams, threat model, risk register, contracts and disposable probe. The
physical experiments in [the runbook](device-runbook.md) remain required.

Before release, not before the approved Phase 2 gateway work:
establish namespace/signing custody through secure tooling;
supply consenting device test operators and dedicated numbers; pass normal
installs and core dual-SIM/coexistence/network experiments. Failure reopens only
the conflicting decision, with evidence and alternatives. Approval of a design
is not approval to publish, buy services, submit to Play, or send messages.
