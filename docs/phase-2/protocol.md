# Phone ↔ gateway protocol v1 (production)

Status: **normative for the Phase 2 implementation.** The gateway (`gateway/`)
and the Android app (`android-app/`) are both built against this file. If an
implementation needs a change, change this file in the same edit and say so.

Transport and invariants come from `docs/phase-1/architecture.md`; this file
pins the exact wire format. Where they disagree, this file wins for v1.

**Scope:** v1 carries SMS only, plus an optional, read-only
[contact snapshot](#contactssnapshot) the user explicitly enables on the phone,
and optional [contact edits](#contact-edits) the user separately allows.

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
- The SIM key `whatsapp` is reserved; a `hello` using it is an invalid frame.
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
- `channel` is optional; when present it must be `"sms"`. `sim_id` values
  starting with `wa_` are reserved. Either violation is an invalid frame.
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

### `contacts.snapshot`

Optional. The phone sends it only while the user has turned on **Share contacts**
on the phone, Android's `READ_CONTACTS` permission is granted, and the gateway
advertised `features.contacts` in `hello_ack`. A snapshot replaces **all** of the
phone's contacts on the gateway, so the protocol has no per-contact upserts or
deletes. It is not part of the `seq`/`ack` stream and has no outbox: if the
connection drops before the gateway commits the final chunk, the gateway discards
the partial snapshot and the phone sends a new one on the next connection.

```json
{"v":1,"type":"contacts.snapshot","snapshot_id":"<uuid>","chunk":0,"final":true,
 "digest":"<64 lowercase hex>",
 "contacts":[{"contact_key":"c123","display_name":"John Smith","given_name":"John",
   "family_name":"Smith","nickname":"","organization":"Acme","job_title":"",
   "numbers":[{"number":"+966561234567","label":"mobile"}],
   "emails":[{"address":"john@example.com","label":"work"}]}]}
```

- A snapshot is one or more frames with the same `snapshot_id` and contiguous
  `chunk` values from 0. The last frame has `final: true`; all others `false`.
  `digest` is required on the final frame and omitted on the others. It is an
  opaque string of at most 64 characters: the phone computes it over its
  canonical contact set, the gateway stores it unchanged and returns it in
  `hello_ack` and `contacts.ack`. The phone compares it with its own current
  digest to decide whether to send a snapshot.
- The gateway buffers chunks in memory and replaces the phone's contacts in one
  transaction when the final chunk arrives, then sends `contacts.ack`.
- An empty `contacts` array in a final chunk 0 **clears** all of the phone's
  contacts on the gateway (the user turned sharing off). Its `digest` is empty.
- Each contact needs a unique `contact_key` (1–64 characters from
  `[A-Za-z0-9:._-]`; the phone uses `c<ContactsContract _ID>`), a non-blank
  `display_name` and at least one number or email. Omit contacts with none.
  `numbers[].number` is the number as stored in the phone's contact.
  `label` is the lowercase phone or email type (`mobile`, `home`, `work`,
  `other`, or the user's custom label, at most 64 characters). Apple's internal
  label markers from iCloud or vCard imports are unwrapped: `_$!<Mobile>!$_`
  becomes `mobile` and `_$!<OtherFAX>!$_` becomes `other fax`.
- Limits (violations are an invalid frame, close 1008): at most 20 000 contacts
  per snapshot, 20 numbers and 20 emails per contact; `display_name` and
  `organization` ≤ 256 characters, `given_name`, `family_name`, `nickname` and
  `job_title` ≤ 128, `number` ≤ 64, `address` ≤ 320. The phone truncates
  instead of failing, and keeps each frame at or under 128 KiB (the frame
  limit is 256 KiB). Unknown fields are rejected like everywhere else.
- The phone sends a new snapshot after `hello_ack` when sharing is enabled and
  its digest differs from `features.contacts.digest`, when Android reports a
  contacts change (debounced, with at most one snapshot in flight), and a
  clearing snapshot when sharing is disabled and the gateway still holds a digest.
- Contact notes, photos, addresses, birthdays and account names are never sent.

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
  `RESULT_ERROR_*`); max 20 parts. The gateway stores the latest `parts` and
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
 "limits":{"max_sends_per_hour":60},
 "features":{"contacts":{"digest":"<64 hex, or empty>"},"contact_edits":{}}}
```

- `features.contacts` is present only on gateways that accept
  [`contacts.snapshot`](#contactssnapshot); a phone must **never** send contact
  frames to a gateway whose `hello_ack` lacks it (an older gateway would close
  the socket with 1008). `digest` is the opaque digest the gateway currently
  holds for this phone's contacts (empty when it holds none).
- `features.contact_edits` (an empty object) is present only on gateways that
  accept [contact edits](#contact-edits). The same rule applies: no
  `contacts.settings` or `contact.edit.result` frames without it.

- `ack` = last committed `seq`; the phone resumes at `ack + 1` and drops outbox
  rows ≤ `ack`.
- `server_time` lets the phone measure clock skew. **Fail closed:** the phone
  must refuse to start any send while |phone clock − server_time| > 5 minutes.
- `sim_id` is stable per (device, `key`); `epoch` increments each time that
  binding becomes active again after being absent from a hello. Sims in the DB
  that are absent from the latest hello become inactive (`SIM_UNAVAILABLE`).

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

The gateway commits `queued → dispatched` (and the token hash) **before**
writing the frame. Delivery rules:

1. Dispatch on connect (after `hello_ack`) for every `queued` command of that
   device, and immediately when a command is created for an online device.
2. After a reconnect, a `dispatched` command that the gateway has no
   `command.received` for **and** that is absent from `hello.known_commands` is
   redelivered with a **rotated** `delivery_token` (same `command_id`). A
   command listed in `known_commands` is never redelivered.
3. The gateway never dispatches a command to a device whose
   `hello.sending_enabled` is false: such commands stay `queued`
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

### `contacts.ack`

```json
{"v":1,"type":"contacts.ack","snapshot_id":"<uuid>","digest":"<64 hex, or empty>","count":123}
```

Confirms that the final chunk of `snapshot_id` was committed: the gateway now
holds exactly `count` contacts for the phone, with the given `digest`. It is sent
once per snapshot and is never a reason to resend.

### `error`

```json
{"v":1,"type":"error","code":"STREAM_MISMATCH","message":"…","command_id":"<uuid, optional>"}
```

`command_id` is set for a rejected `command.report`, and `edit_id` (instead)
for a rejected [`contact.edit.result`](#contacteditresult-phone--gateway).

Fatal errors (`STREAM_MISMATCH`, `INVALID_FRAME`, `SEQUENCE_GAP`,
`DEVICE_REVOKED`) are followed by close 1008. A rejected `command.report`
(`INVALID_REPORT`) is **not** fatal; the phone marks the report dead-lettered
and surfaces it in the UI.

## Contact edits

Optional, on top of [contact sharing](#contactssnapshot). The user turns on
**Allow contact edits** on the phone, which needs Share contacts on and
Android's `WRITE_CONTACTS`. An app whose key has the `contacts_write` grant can
then change a shared contact or add a new one. **Contacts are never deleted.**
A phone uses these frames only with a gateway whose `hello_ack` has
`features.contact_edits`. The gateway sends `contact.edit` only on a connection
where the phone has sent `contacts.settings`, which proves the phone
understands it.

### `contacts.settings` (phone → gateway)

```json
{"v":1,"type":"contacts.settings","edits_enabled":true}
```

- Sent right after `hello_ack` when `features.contact_edits` is present, and
  again whenever the value changes.
- `edits_enabled` is true only while Share contacts and Allow contact edits are
  both on and `READ_CONTACTS` and `WRITE_CONTACTS` are granted.
- The gateway keeps the value for this connection only. A new connection has
  edits disabled until the phone sends this frame.
- The first `contacts.settings` on a connection (either value) makes the
  gateway re-send, oldest first, every `contact.edit` of this phone that is
  still `dispatched` (no result yet), even past its `expires_at`.

### `contact.edit` (gateway → phone)

```json
{"v":1,"type":"contact.edit","edit_id":"<uuid>","kind":"update","client_name":"Claude",
 "contact_key":"c123","expires_at":"2026-12-23T04:02:00Z",
 "set":{"family_name":"Smith","job_title":"CTO"},
 "base":{"family_name":"Smyth","job_title":""},
 "add_numbers":[{"number":"+966561234567","label":"mobile"}],
 "remove_numbers":["0500000000"],
 "add_emails":[{"address":"john@example.com","label":"work"}],
 "remove_emails":["old@example.com"]}
```

- `kind` is `update` or `create`. `client_name` (1–64 characters) names the
  app for the phone's edit list. `expires_at` is 2 minutes after creation.
- `set` may contain `given_name`, `family_name`, `nickname`, `organization` and
  `job_title` (length limits as in snapshots). An empty string clears a field;
  absent keys are unchanged. `set` and the four arrays may be omitted when
  empty, but every edit changes something.
- `update`: `contact_key` is the snapshot key. `base` has exactly the keys of
  `set`, holding the values from the gateway's copy of the contact.
  `remove_numbers` and `remove_emails` hold values as the gateway's copy has them.
- `create`: no `contact_key`, `base`, `remove_numbers` or `remove_emails`; `set`
  has a non-empty `given_name`, `family_name` or `organization`, and there is at
  least one number or email.
- Labels are `mobile`, `home`, `work`, `other` or a custom label (≤ 64
  characters). A number is ≤ 64 characters with at least 3 digits; an email
  address is ≤ 320 characters and contains `@`. At most 10 entries per array.

Phone-side handling, in this order, each step durable before the next:

1. If the `edit_id` is already stored, re-send its result if it has one and
   otherwise ignore the frame. Else persist the edit.
2. Check, reporting `expired` with the reason code `expired` (past
   `expires_at` on the server-corrected clock) or `failed` with the reason
   code: `edits_disabled` (edits are not enabled
   now), `permission_denied`, `not_found` (no contact with that key),
   `conflict` (a `base` value differs from the phone's value after snapshot
   normalisation, or a value to remove is not on the contact), `read_only` (the
   change needs a raw contact that only a read-only account such as WhatsApp
   holds) or `invalid` (the result would break a snapshot rule, such as a
   blank name or more than 20 numbers).
3. Commit an attempt marker, then apply every change in one
   `ContentResolver.applyBatch`:
   - Change only writable raw contacts: device-local ones, or accounts whose
     contacts sync adapter supports uploading. `set` fields go to the contact's
     name raw contact when writable, else to its first writable raw contact.
     When that raw contact has no row of the field's kind but the row the
     contact shows is writable, that row is changed instead; otherwise the
     data row is inserted.
   - `remove_*` delete the matching rows (numbers match like the gateway's
     number matching, emails case-insensitively) from writable raw contacts.
   - `add_*` skip values the contact already has and otherwise insert rows,
     mapping labels to Android types (custom labels as `TYPE_CUSTOM`).
   - `create` inserts a raw contact and its rows in the account the user chose
     for new contacts (default: the first writable Google account, else this
     phone only).
4. Persist the result, report it, and send a contacts snapshot at once (not
   debounced) so the gateway's copy shows the change.

After a restart with an attempt marker but no stored result, the phone reports
`outcome-unknown` with reason `restart_after_attempt` and never re-applies.

### `contact.edit.result` (phone → gateway)

```json
{"v":1,"type":"contact.edit.result","edit_id":"<uuid>","state":"applied","contact_key":"c123","reason":""}
```

- `state` ∈ `applied`, `failed`, `expired`, `outcome-unknown`. `reason`
  (≤ 200 characters) starts with a code above unless `applied`: `expired` for
  `expired`, `restart_after_attempt` for `outcome-unknown`, and one of the
  `failed` codes for `failed`, optionally followed by `: ` and a detail.
  `contact_key` is required for `applied` (the changed or new contact) and
  empty otherwise.
- The phone re-sends it unchanged after every reconnect until `contact.edit.ack`.
  The gateway accepts a repeat of the recorded result, and a result that
  refines `outcome-unknown`. It answers anything else, including an unknown
  `edit_id`, with the non-fatal `error` `INVALID_REPORT`; the phone then stops
  re-sending that result.

### `contact.edit.ack` (gateway → phone)

```json
{"v":1,"type":"contact.edit.ack","edit_id":"<uuid>","state":"applied"}
```

Confirms the result was committed; `state` is the gateway's current state for
the edit. The phone stops re-sending the result.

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
- Tool errors keep the existing `errors.New(...)` shape; stable codes appear as
  the message prefix (`DEVICE_OFFLINE: …`).

## Gateway notifications

The gateway queues [webhooks](webhooks.md) for new incoming SMS and send
state transitions. No phone frames or permissions are added. An `ack` or
`command.ack` confirms the gateway commit, not delivery to an external app.

## Out of scope for v1 (documented, not silently dropped)

MMS/RCS, OAuth, multi-user admin UI, message edit/delete mirroring,
read-state updates after first upload, FCM, ICCID/IMSI, messaging apps
such as WhatsApp, and deleting contacts (edits can change or add contacts,
never remove one).
