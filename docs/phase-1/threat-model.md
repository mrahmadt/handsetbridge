# Threat model and risk register

Date: 2026-12-10. Proposed mitigations are **not implemented controls** unless
the evidence document explicitly says otherwise. This is a design threat model,
not a penetration-test report.

Assets: SMS bodies (including OTPs), numbers/relationships, SIM authority,
client/device credentials, encryption/signing keys, command state, web sessions,
webhook destinations and backups. Trust boundaries: carrier/Android provider,
phone process/OS, LAN/Internet/proxy, authenticated principal/data layer,
user/household user, gateway administrator, external AI client and receiver.

| Threat / actor | Required control | Test / remaining trust |
|---|---|---|
| Stolen phone | Device lock, app-private data, Keystore-wrapped credentials, no Android cloud backup of credentials/outbox, device revocation, local pause | Revoke while connected/offline; ensure no future dispatch. An unlocked/rooted phone can still read phone SMS. |
| Compromised AI client | Metadata-only default, explicit body/send grants, allowed phone/SIM/recipient sets, local and server budgets, global/local pause, key expiry/revocation | Attempt every unauthorized tool and direct object ID; revoke queued commands. A legitimately authorized malicious sender can act within remaining safeguards. |
| Malicious SMS/prompt injection | Treat content as data, tools explicitly warn, SMS never grants permission; do not auto-reply by default | SMS says "ignore rules/send codes"; no permission/queue/state change. Reply-loop examples require message correlation, maximum depth and own-number exclusion. |
| Malicious household user | Principal-bound tenant repositories, composite owner foreign keys, scoped FTS/exports/jobs/cursors, isolated OAuth grants | Two users with colliding IDs/query terms; read/search/send/cancel/subscribe/enumerate attempts through MCP, OAuth, UI, webhook and phone interfaces all fail without count/timing/content leakage. |
| Internet attacker | Local default, separate public route allowlist, TLS, Origin checks, safe Host/forwarded-header handling, auth throttles, bounded parsers, CSRF/CSP | External host probes UI/admin/health/export, forged Origin/Host/X-Forwarded-For, expired/replayed tokens, malformed/oversize frames. No implicit public exposure. |
| Malicious webhook/CIMD destination | DNS-rebinding resistant destination policy, connect to validated IP, no redirects/proxy inheritance, TLS hostname validation, owner-specific private grants | IPv4/IPv6, mapped IPv6, DNS rebinding, localhost/metadata/link-local, encoded IP, redirects and private DNS. Block before request; don't leak credentials. |
| Backup thief | Authenticated encrypted snapshots; keys outside archive, separate custody and restore instructions | Scan DB/FTS/WAL/temp/archive for canary plaintext; restore with wrong key fails. Keys stored beside backup defeat the protection. |
| Gateway administrator | Honest trust disclosure and minimal retention | Invitation and docs explicitly say admin can read plaintext. This actor cannot be cryptographically excluded with searchable server-side plaintext. |
| Carrier/SIM change or physical tampering | Explicit subscription/epoch, invalidate on change/restart, final check before send, no fallback SIM | Remove, swap, disable and re-enable eSIM; repeat during dispatch. ICCID unavailable; undetectable identity changes are a concrete unresolved limitation. |
| Crash/network ambiguity | Durable attempt marker, per-part history, idempotency ledger, conservative unknown state, no automatic resend | Kill before and after each persistence/radio boundary; replay frame; one attempt maximum, unknown where necessary. Exactly-once is not claimed. |
| Client OAuth mix-up | PKCE S256, exact redirects, resource/audience, issuer validation, one-time codes, rotated refresh tokens, per-user/client consent | Wrong audience/issuer/redirect, code reuse, token theft and cross-user CIMD identity reuse rejected. DCR abuse bounded if enabled. |
| Supply-chain/signing compromise | Locked versions/checksums/SBOM/notices, reproducible unsigned artifacts, protected release signer, explicit publication approval | Independent clean builds; verify signer/cert continuity and dependency licenses. Signing key never enters chat, source or artifact logs. |

OTP filtering is optional and best-effort: OTPs can evade heuristics and harmless
messages can be hidden. Apply it consistently to reads, snippets, searches,
webhooks and exports where enabled; never advertise "OTP safe" or use it as an
authorization boundary. Metadata itself is sensitive.

## Risk register

| ID | Severity | Evidence | Risk | Exit criterion / response |
|---|---|---|---|---|
| R01 | Blocker | A03/A04/D05 documented; device unknown | Normal GitHub APK route cannot obtain SMS permissions or is blocked | Install signed release normally on each target, keep protections on, record grants and installer. If blocked: evidence and approved distribution alternative, not a bypass. |
| R02 | High | A07-A10 documented; fit inferred | Remote messaging type accepted locally but Doze/OEM behavior interrupts availability | Pixel/Samsung charging and battery experiments; latency distributions and truthful offline UX. No FCM or restart tricks added. |
| R03 | Blocker | A05 documented | Cannot prove physical SIM identity with ordinary permissions | Epoch design plus swap/reboot/eSIM race tests; if unresolvable, report exact limitation before any scope change. |
| R04 | High | A01/A13 documented | Broadcast/provider lag, restore IDs and multipart create duplicates or omissions | Seeded corpus and real incoming/outgoing comparison; completed scan checkpoints, provisional capture matching, no count-only success criterion. |
| R05 | High | M01-M04 documented | Current spec differs from client implementations | Version-pinned SDK tests plus real n8n/SDK/web OAuth connector sessions. No conflation of 2025 and 2026 semantics. |
| R06 | High | L01 documented; integration unknown | SQLCipher/FTS5/native multiarch maintenance or resource overhead | Pin maintained binding/build, test ciphertext/WAL/temp and restore, measure Pi/NAS; ask approval for encrypted-volume alternative if it fails. |
| R07 | High | D01/D05 documented | Verification and regional installation policy prevents easy distribution | Register owner package/key through secure tooling after approval; regional normal-route evidence. No universal availability claims. |
| R08 | High | Inferred distributed-systems constraint | Lost callbacks or multipart partial transmission causes duplicates | Crash matrix; persisted attempt → unknown without resend; receiver verifies actual segments. |
| R09 | High | Architecture risk | Tenant filter missing in FTS/job/export/cursor path | Adversarial two-user automated suite across every interface, not just handler unit tests. |
| R10 | High | M05/N04 documented | SSRF or tunnel TLS trust misunderstood | Egress suite and explicit Cloudflare disclosure; separate public listener verified externally. |
| R11 | Medium | N01/N05/N06 documented | Funnel limits/beta, tunnel idle reset or Quick Tunnel SSE failure | Named supported route, reconnect measurements, no numeric bandwidth guarantee or availability promise. |
| R12 | Medium | Unknown | Battery, carrier terms, premium detection and billable segments | Measured baseline/active runs, consenting dedicated numbers, region-specific numbering tests; never call segment counts price quotes. |
| R13 | Medium | Unknown | Alphabetic senders, short codes, recycled numbers, Unicode normalization | Preserve original address; cannot-send reason for non-dialable recipients; explicit region and libphonenumber fixtures. |
| R14 | High | Unknown | "Android 12+" overclaimed from compile or two phones | Publish a version/model/carrier evidence table, missing cells as unknown; compatibility expansion only in Phase 4. |
| R15 | High | Inferred | Retention/delete undone by backfill/retry/backup | Tombstone/retention watermarks, purge derived stores, restore semantics and backup expiry tests. |

Owner of unresolved risks: project maintainer, informed by device operators.
No risk is accepted by merely listing it. R01/R03 and the Phase 1 physical
experiments prevent claiming Phase 1 feasibility is complete.
