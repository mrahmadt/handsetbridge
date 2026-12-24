# Phone ↔ gateway protocol v1 (production)

Status: **normative for the Phase 2 implementation.** The gateway (`gateway/`)
and the Android app (`android-app/`) are both built against this file. If an
implementation needs a change, change this file in the same edit and say so.

Transport and invariants come from `docs/phase-1/architecture.md`; this file
pins the exact wire format. Where they disagree, this file wins for v1.

**Release scope:** v1 in `1.0.0-rc.1` supports SMS only. All WhatsApp fields,
frames and operations below describe a separate [experimental build](../../gateway/README.md#experimental-build).
The default gateway rejects a `hello` offering that line and a
`message.upsert` using that channel with `INVALID_FRAME`.

## Transport

- `GET /phone/ws` over TLS, WebSocket, `Authorization: Bearer <device_token>`
  in the upgrade request (never in the URL). No `Origin` header.
- Text frames only, UTF-8 JSON, one object per frame, **max 256 KiB**.
  No WebSocket compression. Binary frames are a protocol violation (close 1008).
- The gateway decodes strictly: **unknown fields are rejected** (close 1008).
  Senders must emit only the fields defined here.
- Every frame has `"v": 1` and a `"type"`. Gateway→phone frames always have a
  `type` (the legacy ack frame without one is replaced by `type: "ack"`).
- IDs (`stream_id`, `event_id`, `command_id`) are lowercase UUIDs.
  Timestamps are RFC 3339 UTC. `delivery_token` is 64 lowercase hex chars.
- One active connection per device. A new authenticated connection replaces the
  old one; the old socket is closed with code **4001** `replaced`.
- Gateway pings every 30 s; it closes the socket if no pong arrives within 15 s.
  The phone (OkHttp `pingInterval` 25 s) also pings. Either side may close.
- Phone reconnect: jittered exponential backoff 1 s → 60 s, reset after a
  connection that stayed up for 60 s; reconnect immediately on a network
  availability callback. HTTP 401/403 on upgrade = credentials revoked: stop
  retrying and show "re-pair required".

## Phone → gateway frames

### `hello` (first frame on every connection)

```json
{"v":1,"type":"hello","stream_id":"<uuid>","app_version":"1.0.0-rc.1","android_sdk":32,
 "clock":"2026-12-23T04:00:00Z","sending_enabled":false,"backfill_pending":true,
 "sims":[{"key":"<=128 chars","slot":0,"subscription_id":1,"carrier":"stc ksa","display_name":"SIM 1"}],
 "known_commands":["<uuid>"]}
```

- `stream_id` must equal the stream issued at pairing, else the gateway sends
  `error` code `STREAM_MISMATCH` and closes 1008.
- `sims[].key` is a phone-local stable identifier (the app derives it from slot,
  carrier id, MCC/MNC and subscription id; it never reads ICCID/IMSI). At most 4 SIMs.
- `sending_enabled` mirrors the on-phone "Allow remote sending" switch.
- `backfill_pending`: the phone still has history in its window to upload.
- `known_commands`: every `command_id` the phone has **durably** stored and not
  yet had acknowledged as reported (≤ 200 ids).
- Experimental only: `"whatsapp":{"key":"whatsapp","sending_enabled":true}`
  offers the phone's WhatsApp line. It is present only while the
  app's "Sync WhatsApp messages" switch is on; `key` is always `"whatsapp"`, and
  `sending_enabled` mirrors "Allow WhatsApp sending". No SIM may use the key `whatsapp`.
  A gateway older than this field closes the socket 1008, so update the gateway first.
- The phone must not send anything else until it receives `hello_ack`.

### `message.upsert` (unchanged from the Phase 2 gateway)

```json
{"v":1,"type":"message.upsert","stream_id":"<uuid>","seq":42,"event_id":"<uuid>",
 "message":{"message_key":"p19:1797929252219","sim_id":"sim_…","address_original":"+966…",
            "direction":"incoming","occurred_at":"2026-12-23T04:00:00Z","read":true,"body":"…"}}
```

- `message_key` is **required**: a stable identity for the message on that phone, 1–64
  characters from `[A-Za-z0-9:._-]`. The phone uses `p<provider _id>:<date ms>` for a
  row of the SMS provider and `c<command_id>` for a message it sent for the gateway.
  It never changes for the same message, unlike `event_id`, which is new for every
  frame.
- The gateway derives the stored `message_id` deterministically from
  `(user, device, message_key)` and **updates the existing message in place** when
  it sees the same key again (sim, conversation, body, read state and time are
  replaced; the full-text index entry is replaced too). Re-uploading history after
  a SIM binding changed, after the gateway was restored from a backup, or after a
  wider history window was chosen therefore never creates duplicates.
- A frame without a valid `message_key` is an invalid frame (close 1008).

Experimental WhatsApp messages use the same frame with three more fields:

```json
"message":{"message_key":"w1798080574000:3f1c0d5e9a7b2c4d6e8f","sim_id":"wa_…",
           "address_original":"120363000000000000@g.us","direction":"incoming",
           "occurred_at":"2026-12-23T04:00:00Z","read":false,"body":"…",
           "channel":"whatsapp","chat_title":"Family","sender_name":"Contact"}
```

- `channel` is `"sms"` (or omitted) for SMS and `"whatsapp"` for WhatsApp. An SMS frame
  must not use a `wa_` `sim_id` or carry `chat_title`/`sender_name`.
- A WhatsApp frame must use exactly this device's WhatsApp line `sim_id` from
  `hello_ack.whatsapp`. `address_original` is the chat ID (`<digits>@s.whatsapp.net`,
  `<digits>@lid` or `<digits>-<digits>@g.us`), or `+<E.164>` for a message the
  gateway sent to a number. `chat_title` and `sender_name` are optional, at most
  128 characters without control characters. `sender_name` is set only for other
  people's messages in a group.
- The phone captures WhatsApp messages from WhatsApp's own notifications. Their
  `message_key` is `w<time ms>:<first 10 bytes of SHA-256 over chat, time, sender
  and text, in hex>`, so WhatsApp re-posting a notification never duplicates a message.
  Muted chats, a chat open on screen and edits or deletions are not captured, and
  media files are never uploaded: only the notification's text is.

- `seq` is a contiguous per-stream counter starting at `ack + 1` from `hello_ack`.
- The phone **pipelines** up to 100 unacknowledged frames; the gateway ingests
  sequentially and acknowledges the highest contiguous committed `seq`.
- `event_id` is generated once per outbox row and persisted with it, so a replay
  after reconnect is byte-identical (gateway treats identical replay as a no-op,
  changed replay as an error).
- `sim_id` is the gateway id from `hello_ack` (empty string = unknown SIM).
- Body ≤ 4096 characters; longer provider bodies are truncated by the phone and
  the truncation is not signalled in v1 (documented limitation).
- Gateway-originated sends that the phone submitted are also uploaded as
  `direction: "outgoing"` messages. Android also persists such messages to the SMS
  provider for non-default apps, so the phone suppresses whichever copy it enqueues
  second and the gateway receives each sent message once.

### `sync.complete`

```json
{"v":1,"type":"sync.complete","scanned_through":"2026-12-23T04:00:00Z"}
```

Sent when backfill has been fully enqueued **and** everything up to it has been
acknowledged. The gateway sets the device `sync_state` to `ready` and
`last_sync_at` to now. While `hello.backfill_pending` is true the gateway keeps
`sync_state` = `backfilling`. (`paired` before the first hello.)

### `command.received`

```json
{"v":1,"type":"command.received","command_id":"<uuid>"}
```

Sent only after the phone has durably committed the command row. The gateway
records it and will not redeliver that command.

### `command.report`

```json
{"v":1,"type":"command.report","command_id":"<uuid>","delivery_token":"<64 hex>",
 "report":{"event_id":"<uuid>","state":"submitted","not_attempted":false},
 "reason":"optional ≤200 chars",
 "parts":[{"index":0,"state":"sent","result_code":-1,"at":"2026-12-23T04:00:00Z"}]}
```

- `report` is the existing `deliveryReport`; validation rules in
  `gateway/command_delivery.go` (`validateDeliveryTransition`) are unchanged.
  `state` ∈ `submitted`, `delivered`, `failed`, `outcome-unknown`, `cancelled`, `expired`.
- `parts[].state` ∈ `sent`, `delivered`, `failed`; `result_code` is the Android
  `SmsManager`/`Activity` result (`-1` = OK for sent callbacks, otherwise
  `RESULT_ERROR_*`); max 20 parts. WhatsApp reports carry no parts. The gateway stores the latest `parts` and
  `reason` for the command and returns them from `handsetbridge_get_send_status`.
- Each report has its own fresh `event_id` and is retried (same `event_id`)
  until `command.ack` arrives. Late reports refine `outcome-unknown` but never
  authorize a resend.
- Mapping from Android callbacks: all part sent-callbacks OK → `submitted`;
  no part sent and a known error → `failed`; some parts sent, some failed →
  `failed` with reason `partial: n/m parts sent` (never auto-retried); all
  delivery reports positive → `delivered`; a negative delivery report →
  `failed`; process died after the attempt marker with no sent result →
  `outcome-unknown` (reason `restart_after_attempt`).

## Gateway → phone frames

### `hello_ack`

```json
{"v":1,"type":"hello_ack","stream_id":"<uuid>","ack":41,"server_time":"2026-12-23T04:00:01Z",
 "window_start":"2026-09-24T04:00:00Z",
 "sims":[{"key":"<same key>","sim_id":"sim_<hex>","epoch":1,"slot":0}],
 "limits":{"max_sends_per_hour":60}}
```

- `ack` = last committed `seq`; the phone resumes at `ack + 1` and drops outbox
  rows ≤ `ack`.
- `server_time` lets the phone measure clock skew. **Fail closed:** the phone
  must refuse to start any send while |phone clock − server_time| > 5 minutes.
- `sim_id` is stable per (device, `key`); `epoch` increments each time that
  binding becomes active again after being absent from a hello. Sims in the DB
  that are absent from the latest hello become inactive (`SIM_UNAVAILABLE`).
- Experimental only: `"whatsapp":{"key":"whatsapp","sim_id":"wa_<hex>","epoch":1,"slot":-1}`
  binds the WhatsApp line when the hello offered one. Its `sim_id`
  (`wa_<16 hex>`) is stable per device and its `epoch` follows the SIM rule. A
  hello without `whatsapp` makes the line inactive. Until this binding arrives the
  phone holds WhatsApp captures in memory.

### `ack`

```json
{"v":1,"type":"ack","stream_id":"<uuid>","ack":42}
```

### `command`

```json
{"v":1,"type":"command","command_id":"<uuid>","delivery_token":"<64 hex>",
 "sim_id":"sim_…","sim_key":"<key>","sim_epoch":1,"recipient":"+966…","text":"…",
 "expires_at":"2026-12-23T04:05:00Z"}
```

`channel` is omitted for SMS. An experimental command uses
`"channel":"whatsapp"`, the line's `sim_id`,
`sim_key: "whatsapp"` and its epoch; `recipient` is a chat ID or `+<E.164>`.

The gateway commits `queued → dispatched` (and the token hash) **before**
writing the frame. Delivery rules:

1. Dispatch on connect (after `hello_ack`) for every `queued` command of that
   device, and immediately when a command is created for an online device.
2. After a reconnect, a `dispatched` command that the gateway has no
   `command.received` for **and** that is absent from `hello.known_commands` is
   redelivered with a **rotated** `delivery_token` (same `command_id`). A
   command listed in `known_commands` is never redelivered.
3. The gateway never dispatches an SMS command to a device whose
   `hello.sending_enabled` is false, nor a WhatsApp command while
   `hello.whatsapp.sending_enabled` is false or absent: such commands stay `queued`
   (they expire normally) and a send with `allow_queue:false` returns
   `SENDING_PAUSED`.

Phone-side handling, in this order — each step durable before the next:

1. Persist the command (idempotent on `command_id`), then send `command.received`.
2. Re-check: not expired, `sending_enabled`, local rate budget, clock skew,
   `sim_key` still present and `sim_epoch` equals the latest `hello_ack` epoch.
   On failure report `failed` (reason code) or, if past `expires_at`,
   `expired` with `not_attempted:true`.
3. Commit the **attempt marker**, only then call `SmsManager`
   (`divideMessage` + `sendMultipartTextMessage` with sent+delivery
   `PendingIntent`s, targeted subscription).
4. Report outcomes as above, then upload the outgoing message record.

For a WhatsApp command step 2 checks the recipient, both WhatsApp switches, the
phone's WhatsApp hourly limit (default 20), clock skew, the acked line and its epoch,
and that WhatsApp can be reached now. Step 3 then uses one of two paths:

- If the chat has a WhatsApp notification with a Reply action, the phone fills that
  action. `submitted` follows once WhatsApp re-posts the notification with the
  message as the user's own; otherwise `outcome-unknown` (`reply_unconfirmed`).
- Otherwise the phone's Accessibility service wakes the screen, opens the chat (or
  `wa.me/<number>`), enters the text and presses Send. `submitted` follows when the
  bubble appears and `delivered` when WhatsApp shows it as delivered or read. The
  phone returns to the Home screen afterwards.

Failures before Send are `failed` with a reason such as `accessibility_off`,
`device_locked`, `whatsapp_not_installed`, `chat_not_opened`, `composer_unavailable`,
`send_button_missing` or `send_click_rejected`. After Send, an unconfirmed result is
`outcome-unknown` (`send_click_unconfirmed`, `bubble_not_seen`). Delivery detection
reads WhatsApp's English status labels.

### `command.cancel`

```json
{"v":1,"type":"command.cancel","command_id":"<uuid>"}
```

If the phone has not committed the attempt marker it marks the command
cancelled and reports `cancelled` with `not_attempted:true`; otherwise it
ignores the request (a normal report follows).

### `command.ack`

```json
{"v":1,"type":"command.ack","command_id":"<uuid>","event_id":"<uuid>","state":"submitted"}
```

Confirms a `command.report` was committed (also for an identical replay).
`state` is the gateway's current command state. The phone then stops retrying
that report.

### `error`

```json
{"v":1,"type":"error","code":"STREAM_MISMATCH","message":"…","command_id":"<uuid, optional>"}
```

Fatal errors (`STREAM_MISMATCH`, `INVALID_FRAME`, `SEQUENCE_GAP`,
`DEVICE_REVOKED`) are followed by close 1008. A rejected `command.report`
(`INVALID_REPORT`) is **not** fatal; the phone marks the report dead-lettered
and surfaces it in the UI.

## Pairing changes (`POST /phone/pair`)

Request adds an optional `request_id` (lowercase UUID). Response is unchanged.

- If a code was consumed with `request_id = R` and the same code and `R` arrive
  again within 15 minutes **and the device has never opened `/phone/ws`**, the
  gateway rotates that device's secret and returns a fresh `PairingResult` for
  the same `device_id`/`stream_id`. Otherwise a consumed code is
  `401 invalid or expired pairing code`. This repairs the "response lost after
  the code was consumed" case without allowing a second device.
- Pairing attempts are rate-limited per client address (default 10 per minute,
  then 429 with `Retry-After`). IPv6 clients are grouped by /64. Behind a proxy
  on a loopback or private address, the rightmost `X-Forwarded-For` entry is
  the client.
- The portal's pairing QR encodes the same link printed by
  `create-pairing-code --origin https://host`:
  `handsetbridge://pair?origin=<url-encoded origin>&code=<code>`. Scanning,
  opening or pasting it prefills the HTTPS origin and code. The phone sends
  the pairing request only after the user taps **Pair phone**.

## MCP surface changes

- `handsetbridge_list_devices` devices add: `online` (live socket now),
  `sending_enabled`, `app_version`, `sims:[{sim_id,slot,carrier,display_name,epoch,active}]`.
- `handsetbridge_send_sms`: `allow_queue:false` requires the device online with
  sending enabled (else `DEVICE_OFFLINE` / `SENDING_PAUSED`) and uses a 2-minute
  dispatch deadline when `expires_at` is omitted. The `sim_id` must be an active
  SIM of that device (`SIM_UNAVAILABLE`, `NOT_FOUND`). `wait_ms` (0–10000) waits
  for the first state beyond `dispatched`/`queued`, or the timeout; it never
  retries. A per-user send budget (`--max-sends-per-hour`, default 60) returns
  `RATE_LIMITED`.
- `handsetbridge_get_send_status` adds `parts`, `reason` and `delivered_at`/`submitted_at`
  derivable from history.
- Experimental only: `handsetbridge_list_devices` adds `whatsapp:{sim_id,epoch,active,sending_enabled}`
  only for a key granted that exact line; messages add `channel`, `chat_title` and
  `sender_name`; `handsetbridge_search_messages` accepts `channel`; and
  `handsetbridge_send_whatsapp` takes `{device_id, recipient, text, idempotency_key,
  allow_queue, expires_at, wait_ms}`. Access rules are in [api.md](api.md#whatsapp).
- Tool errors keep the existing `errors.New(...)` shape; stable codes appear as
  the message prefix (`DEVICE_OFFLINE: …`).

## Gateway notifications

The gateway queues [webhooks](webhooks.md) for new incoming SMS and send
state transitions. No phone frames or permissions are added. An `ack` or
`command.ack` confirms the gateway commit, not delivery to an external app.

## Out of scope for v1 (documented, not silently dropped)

MMS/RCS, OAuth, multi-user admin UI, message edit/delete mirroring,
read-state updates after first upload, FCM, ICCID/IMSI. For WhatsApp: media,
calls, status updates, channels, broadcast lists, reading chats that never posted
a notification, and the WhatsApp Business API.
