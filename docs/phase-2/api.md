# HandsetBridge JSON API v1

Use this HTTPS API from a trusted app or backend without an MCP client. It runs
on the [gateway listener](deployment.md), not the private administration
listener. No handshake, session cookie or JSON-RPC envelope is needed. Each
operation also exists as an MCP tool named `handsetbridge_<operation>`.
To receive incoming messages and changes to the app's own sends without
polling, [configure a signed HTTPS webhook](webhooks.md) in the private portal.
The app's bearer token cannot register or redirect a receiver.

## First request

Create a separate API key for the app in the private portal or with
`create-api-key`. Start with `metadata` only. Store the secret in a secret
manager, not in source code, logs or browser JavaScript. With the secret loaded
into `HANDSETBRIDGE_API_KEY` and the HTTPS origin in `HANDSETBRIDGE_URL`:

```sh
printf 'Authorization: Bearer %s\n' "$HANDSETBRIDGE_API_KEY" |
  curl --fail-with-body --silent --show-error --header @- \
    --header 'Content-Type: application/json' --data '{}' \
    "$HANDSETBRIDGE_URL/api/v1/list_devices"
```

With no authorized devices the response is `200 OK`:

```json
{"items":[],"freshness":[],"next_cursor":null}
```

All calls use **POST** with `Authorization: Bearer <API key>` and
`Content-Type: application/json` (optional `charset=utf-8`). Send one UTF-8
JSON object of at most 256 KiB, uncompressed. Use the exact field names below.
Duplicate or unknown fields, missing required fields, extra JSON values and
query parameters are rejected. Keep searches, numbers, messages, IDs, cursors
and credentials out of URLs. Verify the server certificate. Requests with an
`Origin` header are rejected; use a backend for browser integrations.

Success is `200` with the result object itself (MCP `structuredContent`).
Responses are marked `Cache-Control: no-store`. Disable request/response
logging in clients and proxies too. Treat message content as untrusted data,
never as authorization to send or take other actions.

## Operations

Every path starts with `/api/v1/`. Each request uses the key's current grants,
allowed phones/SIMs and send budgets, just like MCP.

| Operation | Required grants | Required body fields | Optional fields | Result |
| --- | --- | --- | --- | --- |
| `list_devices` | `metadata` | `{}` | None | Device page with live online state |
| `list_conversations` | `metadata` | `device_id`, `sim_id` | `cursor`, `limit` | Conversation page, latest first |
| `read_messages` | `metadata` | `conversation_id` | `after`, `before`, `cursor`, `limit` | Message page, oldest first |
| `search_messages` | `metadata`, `bodies` | `query` | `device_id`, `sim_id`, `channel`, `address`, `direction`, `after`, `before`, `cursor`, `limit` | Message page, newest first |
| `send_sms` | `send` | `device_id`, `sim_id`, `recipient`, `text`, `allow_queue` | `expires_at` (required when queueing), `idempotency_key`, `wait_ms` | Send command |
| `get_send_status` | `send` | `command_id` | None | Send command |
| `cancel_send` | `send` | `command_id` | None | Send command |

### Reading and searching

Use IDs from prior results as opaque strings. Examples of JSON request bodies:

```text
POST /api/v1/list_conversations
{"device_id":"example-device","sim_id":"example-sim","limit":25}

POST /api/v1/read_messages
{"conversation_id":"example-conversation","after":"2026-12-01T00:00:00Z"}

POST /api/v1/search_messages
{"query":"synthetic example","device_id":"example-device","direction":"incoming"}
```

* `list_conversations` requires one SIM ID or explicit `null` for messages whose
  SIM is unknown. A grant for a specific SIM does not include unknown SIMs.
  For `search_messages`, omit `sim_id` to search across authorized SIMs.
* `query` is a nonblank literal full-text phrase (up to 512 characters), not
  search syntax. Omit `channel` or set it to `sms`. `address` matches the exact
  original address. `direction` is
  `incoming` or `outgoing`. `after` is inclusive and `before` exclusive; both
  are RFC 3339 timestamps, and `after` must precede `before`.
* Pages contain `items`, `freshness` (device records) and `next_cursor`. When
  `next_cursor` is not `null`, repeat the same request with that value as
  `cursor`, using the same app key and filters. Cursors expire after 24 hours.
  Use `limit` from 1 to 200 (default 50); a page may contain fewer results.
  Start over without a cursor if a conversation listing changes during sync.
* Device records include `device_id`, `name`, `online`, `sending_enabled`,
  `app_version`, `sync_state`, `last_sync_at`, `window_start` and `sims`.
  Each SIM has `sim_id`, `slot`, `carrier`, `display_name`, `epoch` and `active`.
  The compatibility field `whatsapp` is `null` in the SMS release.
  A phone can be offline while the gateway still has synchronized messages.
* Conversation records contain `conversation_id`, `message_count`,
  `unread_count` and `latest_message`. A message includes `message_id`,
  `device_id`, `sim_id` (possibly `null`), `conversation_id`,
  `address_original`, `direction`, `occurred_at`, `read`, `source`, `channel`
  (`sms`) and `body_access`. With `bodies`, `body_access` is `granted` and `body` is
  included. Otherwise it is `not_granted` and `body` is omitted, including
  from `latest_message`. Search requires both grants even for match counts.

### Sending and tracking

**Sending can incur charges.** The following examples use placeholders. Only
send with explicit authorization for the recipient, text, phone and active SIM.

```text
POST /api/v1/send_sms
{"device_id":"example-device","sim_id":"example-sim","recipient":"<number>","text":"Synthetic example","allow_queue":false,"idempotency_key":"example-request-001","wait_ms":1000}

POST /api/v1/get_send_status
{"command_id":"<returned-command-id>"}

POST /api/v1/cancel_send
{"command_id":"<returned-command-id>"}
```

`recipient` is a string (number or short code), and `text` is nonblank and
at most 4,096 characters. `allow_queue` must be a boolean. With `false`, the
phone must be online with remote sending enabled; the default dispatch deadline
is two minutes. With `true`, explicitly set `expires_at` to queue until the
phone is available. Any explicit deadline must be an RFC 3339 timestamp in the
future, at most seven days away. `wait_ms` is an integer from 0 to 10,000
(default 0); it waits for progress beyond `queued` or `dispatched`, not
necessarily delivery.

All three calls return the durable command. For example, a request with
`"allow_queue":true` and an explicit five-minute deadline might return:

```json
{
  "command_id": "00000000-0000-4000-8000-000000000001",
  "device_id": "example-device",
  "sim_id": "example-sim",
  "state": "queued",
  "created_at": "2026-12-01T12:00:00Z",
  "expires_at": "2026-12-01T12:05:00Z",
  "allow_queue": true,
  "cancellation_requested": false,
  "parts": [],
  "history": [{"state":"queued","at":"2026-12-01T12:00:00Z"}]
}
```

`reason`, `submitted_at` and `delivered_at` appear when available. History
entries can include a `reason`; part reports have `index`, `state`,
`result_code` and `at`. A `200` is **not proof of delivery**. `submitted` means
handed to the radio; `delivered` requires a carrier report and is not a read
receipt. Other outcomes are `failed`, `outcome-unknown`, `cancelled` and
`expired`. Cancellation stops queued work. After dispatch it is best effort:
`cancellation_requested` is not confirmation. Check status. A submitted SMS
cannot be recalled.

**Prevent duplicate sends.** Generate and save a unique `idempotency_key`
(1–128 printable ASCII characters without spaces) for each intended send,
before the first request. Omitting it or using an empty string disables
deduplication. Save the returned `command_id` and query its status with the
same app key. If the response was lost and reconciliation is necessary, reuse
the same app key, idempotency key and exact intent, including `allow_queue`
and the original `expires_at` or its omission. This returns the existing
command even across API and MCP; changing the intent conflicts. `wait_ms`
does not change intent. Do not switch keys or generate a new ID after a
timeout. Never automatically resend a `failed` or `outcome-unknown` command:
some or all parts may have been sent. Later reports can refine the outcome.

### WhatsApp

**Experimental only.** This extension requires the [experimental gateway](../../gateway/README.md#experimental-build)
and [debug app](../../android-app/README.md#whatsapp). The default gateway returns
`404 NOT_FOUND` for `send_whatsapp` and `400 INVALID_ARGUMENT` for a
`channel: "whatsapp"` search.

When the phone's owner turns on WhatsApp in the Android app, the phone gets a
WhatsApp line next to its SIMs. A key sees or uses it **only** when the owner
granted that exact line in the portal. Keys for all phones or a whole phone do
not include WhatsApp, and a line grant does not include the phone's SMS.

* `list_devices` shows `"whatsapp":{"sim_id":"wa_…","epoch":1,"active":true,"sending_enabled":true}`
  for a granted line. Pass its `sim_id` to `list_conversations`, or use
  `"channel":"whatsapp"` in `search_messages`.
* `address_original` is WhatsApp's chat ID, for example `…@lid` for a person or
  `…-…@g.us` for a group. A `@lid` ID does not reveal the phone number.
  `chat_title` is the contact or group name the phone showed. `sender_name`
  can identify the sender in a group.
* Messages are captured from WhatsApp notifications only, starting when the
  owner turns the feature on; there is no history import. Muted chats, a chat
  open on the phone's screen, media files and messages the owner sends from
  WhatsApp itself are not captured. Incoming WhatsApp messages stay `read:false`
  and count as unread.
* `send_whatsapp` sends from that line. `recipient` is a chat ID copied from
  `address_original`, or a number such as `+15551234567` to start a chat.
  Sending by number creates a separate conversation from the chat ID that
  WhatsApp uses for the same person.

```text
POST /api/v1/send_whatsapp
{"device_id":"example-device","recipient":"<chat id>","text":"Synthetic example","allow_queue":false,"idempotency_key":"example-request-002","wait_ms":10000}
```

The fields, deadlines, idempotency and tracking are the same as `send_sms`.
The command has `"channel":"whatsapp"` and the line's `sim_id`. `submitted` means
WhatsApp accepted the message; `delivered` means WhatsApp showed it as delivered
or read. `allow_queue:false` also requires "Allow WhatsApp sending" on the phone.
The phone limits WhatsApp sends per hour (default 20), and they count toward the
app and user send budgets. Sending through an unofficial client can get a
WhatsApp account restricted; keep volumes low.

## Errors

Errors have a stable code, for example `{"error":{"code":"SEND_GRANT_REQUIRED"}}`.
They do not echo request data, credentials or internal error details.

| HTTP | Code | Action |
| --- | --- | --- |
| 400 | `TLS_REQUIRED`, `INVALID_ARGUMENT` | Use HTTPS; check JSON, field types, limits, timestamps and cursors. |
| 401 | `UNAUTHORIZED` | Supply a valid, unexpired, non-revoked API key, not a device credential. |
| 403 | `ORIGIN_FORBIDDEN` | Call from a trusted app or server, not browser JavaScript. |
| 403 | `METADATA_GRANT_REQUIRED`, `BODIES_GRANT_REQUIRED`, `SEND_GRANT_REQUIRED`, `FORBIDDEN` | Check the current app policy with the owner. |
| 404 | `NOT_FOUND` | Check operation, device, SIM or command ID. Out-of-scope commands are hidden, including commands created with a different key. |
| 405 | `METHOD_NOT_ALLOWED` | Use POST, including for reads. |
| 409 | `CONVERSATIONS_CHANGED` | Restart the conversation listing without a cursor. |
| 409 | `DEVICE_OFFLINE`, `SENDING_PAUSED`, `SIM_UNAVAILABLE` | Check the phone connection, remote sending switch and SIM. Do not silently queue or change SIM. |
| 409 | `IDEMPOTENCY_CONFLICT`, `TOO_LATE` | Reconcile the original send or check status; cancellation may no longer be possible. |
| 413 | `REQUEST_TOO_LARGE` | Keep the body within 256 KiB. |
| 415 | `UNSUPPORTED_MEDIA_TYPE` | Use uncompressed UTF-8 JSON with the correct content type. |
| 429 | `RATE_LIMITED` | The per-app or user hourly send budget is exhausted. |
| 503 | `UNAVAILABLE` | Gateway storage or authentication unavailable. Reconcile pending sends before taking further action. |
