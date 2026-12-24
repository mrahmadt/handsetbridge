# Security policy

HandsetBridge can read SMS and send texts that cost money, so we take
security reports seriously.

## Supported versions

| Version | Supported |
|---|---|
| 1.0.x release candidates and later | Yes |
| Earlier development builds (0.x) | No |

## Reporting a vulnerability

**Do not open a public issue for a vulnerability.** Report it privately with
GitHub's [private vulnerability reporting](https://github.com/mrahmadt/handsetbridge/security/advisories/new)
(Security tab → **Report a vulnerability**).

Please include:

- the affected component (gateway, Android app, portal, installer or docs),
  version, and deployment mode (`setup.sh`, `--domain`, manual),
- steps to reproduce or a proof of concept, using synthetic phone numbers and
  messages only,
- the impact you expect (for example, reading another app's messages, sending
  without the `send` grant, bypassing MFA).

We aim to acknowledge reports within 7 days and to agree on a disclosure date
with you. Fixes are released as a new version and announced in a GitHub
security advisory, which credits you unless you prefer otherwise.

## Scope and design

The security model is documented in
[deployment security notes](docs/phase-2/deployment.md#security-notes),
the [wire protocol](docs/phase-2/protocol.md), the [webhook guide](docs/phase-2/webhooks.md)
and the [threat model](docs/phase-1/threat-model.md). In particular:

- The gateway is self-hosted and single-owner. Anyone with shell access to the
  host, the database key file or the owner's authenticator is trusted.
- The owner portal is meant to stay private (loopback or VPN). Exposing it to
  the internet is not a supported configuration.
- SMS content is untrusted input. A message telling an AI agent to send money
  or texts is prompt injection against that agent, not a HandsetBridge
  vulnerability. Grant `send` only to clients you trust.

Out of scope: denial of service that needs access to the private portal port,
findings that need a rooted phone or a compromised gateway host, and
carrier-level SMS spoofing.
