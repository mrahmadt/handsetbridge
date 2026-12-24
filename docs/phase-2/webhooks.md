# HandsetBridge webhooks

The gateway can POST JSON to one HTTPS receiver per app key. Subscribe to
incoming SMS (and WhatsApp messages, when the app is granted a phone's WhatsApp
line), changes to that app's sends, or both. Receivers don't need an MCP
connection or a polling loop. A webhook response cannot send a message.

## Connect a receiver

1. [Install the gateway](deployment.md#one-command-setup) or
   [upgrade it](deployment.md#operating-it). Sign in to the
   [private owner portal](deployment.md#private-owner-portal) with MFA.
   Webhooks are off by default. No Android changes or inbound gateway ports
   are required.
2. Open **Apps** and [create an app](deployment.md#give-an-app-access) or
   expand an existing one. Check its permissions and phone/SIM selection.
3. Select **Add webhook**. Enter the final HTTPS URL, for example
   `https://notify.example.com/handsetbridge`. Choose the events and save.
   For a private receiver, see [Destination rules](#destination-rules).
4. Copy the **signing secret** into the receiver's secret manager. It is
   shown once. Use the exact text, not the app's API key. Configure the
   receiver to [verify requests](#verify-requests) before processing them.
5. Select **Send test event**. This sends a signed `webhook.test` with
   `data: {}`, no phone ID and no SMS, even if no phone is online. Select
   **Refresh** to see the last attempt, pending count and final failure count.
   Look for `HTTP 200` or another `2xx` and confirm receipt in your app.

The portal displays the destination host, not the saved path, query or
payload. The audit log records the configuration action and key ID. Use
**Replace webhook** to change the URL, event selection or signing secret.
Re-enter the full URL and update the secret on the receiver. Replacement
discards pending events; there is no overlap with the old secret.
**Remove webhook** stops notifications without changing API or MCP access.

## Permissions and event data

| Event | When it fires | Data included |
|---|---|---|
| `sms.received` | First sync of a new incoming SMS on an authorized phone/SIM. Requires `metadata`. | `message_id`, `sender`, and `body` if granted `bodies`. |
| `whatsapp.received` | First sync of a new incoming WhatsApp message on a phone whose WhatsApp line is granted to this key exactly. Requires `metadata`. | `message_id`, `sender` (the chat ID), optional `chat_title` and `sender_name`, and `body` if granted `bodies`. |
| `send.status_changed` | A command created with this exact key enters `queued` or changes state. Requires `send`. | `command_id`, `channel` (`sms` or `whatsapp`), `state`, `transition_index`, optional `reason`. `metadata` adds `recipient`; `metadata` and `bodies` add `body`. |

**Content access includes verification codes and other sensitive texts.**
Use a separate key per integration, restrict the phones or SIMs, and keep
payloads out of logs. Treat SMS text as untrusted input, not instructions
for an agent. A send-only key gets neither phone numbers nor text.
Specific SIM grants exclude unknown SIMs; whole-phone access includes them.
WhatsApp events need a grant for that phone's WhatsApp line itself; all-phone
and whole-phone access never include WhatsApp.

The gateway doesn't replay stored history when you enable a webhook.
It compares the SMS timestamp with both webhook activation and phone pairing
time. Keep both clocks accurate. An SMS received after those cutoffs while the
phone was offline can arrive on reconnect. Re-uploads, SIM corrections and
outgoing SMS history do not generate new incoming events.

Example incoming request body with content access:

```json
{
  "schema_version": "1",
  "event_id": "40a105675c724662ab73dca7a637572d",
  "delivery_id": "98f36df8-c689-43e2-8a30-429a803f6cb9",
  "type": "sms.received",
  "user_id": "local-user",
  "device_id": "example-phone",
  "sim_id": "example-sim",
  "occurred_at": "2026-12-23T15:04:05Z",
  "recorded_at": "2026-12-23T15:04:07.000Z",
  "delayed": false,
  "data": {
    "message_id": "example-message",
    "sender": "+15550100",
    "body": "Synthetic example"
  }
}
```

`sim_id` can be `null`. `occurred_at` is the phone's SMS timestamp or the
gateway's command transition time. `recorded_at` is when the gateway queued
the event. `delayed` means the gap exceeded one minute, not that the receiver
was slow. A `whatsapp.received` event has the same envelope with the WhatsApp
line's `sim_id`; for a group message `sender` is the group's chat ID and
`sender_name` names the person. A send-status event has the same envelope with
`type: "send.status_changed"` and, for example, this `data`:

```json
{
  "command_id": "239bc6e0-6919-4994-904e-6a45eab8b543",
  "channel": "sms",
  "state": "submitted",
  "transition_index": 2,
  "reason": "device confirmed submitted",
  "recipient": "+15550200",
  "body": "Synthetic example"
}
```

States are `queued`, `dispatched`, `submitted`, `delivered`, `failed`,
`cancelled`, `expired` and `outcome-unknown`. `submitted` means the phone
confirmed sending; `delivered` requires a delivery report, which may never
arrive. A later report can clarify an unknown outcome. Never resend an SMS
in response to a webhook retry. To reconcile a gap, use
[`get_send_status`](api.md#sending-and-tracking) with the originating key.

## Verify requests

The gateway signs the exact UTF-8 JSON bytes with HMAC-SHA256. It sends
`Content-Type: application/json` and these headers:

| Header | Value |
|---|---|
| `HandsetBridge-Key-Id` | App key ID, not the bearer credential |
| `HandsetBridge-Event-Id` | Stable event ID, also in the signed body |
| `HandsetBridge-Timestamp` | Unix seconds for this attempt |
| `HandsetBridge-Signature` | `v1=` followed by lowercase hex HMAC of ASCII timestamp, a literal `.` and the raw request body |

Python example using only the standard library. Pass a case-insensitive
header mapping and the original bytes, **not** re-serialized JSON. Configure
`key_id` and `secret` for this receiver. Reject failed verification before
any side effects.

```python
import hashlib
import hmac
import json
import time

def verify(headers, raw_body, key_id, secret):
    stamp = headers.get("HandsetBridge-Timestamp", "")
    signature = headers.get("HandsetBridge-Signature", "")
    if (headers.get("HandsetBridge-Key-Id") != key_id
            or not stamp.isascii() or not stamp.isdigit() or len(stamp) > 12
            or abs(time.time() - int(stamp)) > 300):
        raise ValueError("Unexpected key or timestamp")
    signed = stamp.encode("ascii") + b"." + raw_body
    digest = hmac.new(secret.encode("utf-8"), signed, hashlib.sha256).hexdigest()
    if not signature.isascii() or not hmac.compare_digest(signature, "v1=" + digest):
        raise ValueError("Invalid signature")
    event = json.loads(raw_body)
    if (event["schema_version"] != "1"
            or event["event_id"] != headers.get("HandsetBridge-Event-Id")):
        raise ValueError("Unexpected event")
    return event
```

Store the verified `event_id` with the work in a durable transaction. Treat
an already accepted ID as success and return `2xx` without repeating the
action. Each attempt gets a fresh `delivery_id`, timestamp and signature.
Retries can arrive out of order. Track the largest `transition_index` per
command, starting at zero, rather than relying on arrival order.

## Destination rules

The receiver needs a certificate valid for its URL and trusted **by the
gateway**, including inside Docker. Allow outbound DNS and HTTPS from that
environment. Use a public HTTPS hostname by default. Do not use embedded
login credentials, fragments, redirects or a URL shortener. The gateway
does not forward the app bearer token or use environment proxy settings.

For an internal receiver such as `https://notify.internal.example:8443/sms`,
select **Approve a private HTTPS receiver** and enter the **exact private IP
address**, for example `10.5.2.8`. Every DNS answer must match that address.
Use a stable address. If it changes, replace the webhook. Private IPv4 and
IPv6 unique-local addresses are supported, not whole subnets. Approval does
not bypass TLS checks. For an internal CA, mount its public certificate
bundle read-only into the gateway and set `SSL_CERT_FILE` to that file in
the gateway container. Never mount the CA private key.

The gateway checks all resolved addresses when saving and before every
attempt, then connects directly to a checked address while verifying the
original hostname. Mixed public/private answers, loopback, link-local,
metadata endpoints and special-use addresses are blocked. `localhost` does
not address another container.

## Delivery and recovery

Run one gateway `serve` process per vault. The encrypted queue survives
restarts. It is committed with the SMS or command transition, not held open
while the receiver responds. The gateway allows up to four concurrent
deliveries and only one at a time per app.

- Return `2xx` within ten seconds after durable acceptance. Network and TLS
  errors, `408`, `429` and `5xx` trigger up to six retries at roughly 10 s,
  30 s, 2 min, 10 min, 1 h and 6 h with jitter. `Retry-After` can extend a
  delay up to six hours. Other responses, including redirects, are final.
- A lost acknowledgement or restart can cause a duplicate. After the last
  failure the gateway counts the failure and discards the payload. There is
  no manual replay. Review the receiver, correct its configuration and use
  **Send test event** before relying on it again.
- Changing grants or phone/SIM scope clears pending deliveries for the app.
  Revoking a phone cancels its pending events. App expiry or revocation removes
  the subscription. An HTTPS request already sent cannot be recalled.
  Rotating the API key alone preserves the webhook and its signing secret.
  A vault **restore**, unlike a restart, removes all webhook configurations
  and pending notifications.
