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
| `send_sms` | `send` (plus `contacts` when using `contact`) | `device_id`, `sim_id`, `text`, `allow_queue`, and exactly one of `recipient` or `contact` | `contact_number`, `expires_at` (required when queueing), `idempotency_key`, `wait_ms` | Send command |
| `get_send_status` | `send` | `command_id` | None | Send command |
| `cancel_send` | `send` | `command_id` | None | Send command |
| `search_contacts` | `contacts` | `{}` | `query`, `device_id`, `cursor`, `limit` | Contact page, by name |
| `get_contact` | `contacts` | `contact_id` | None | Contact |
| `update_contact` | `contacts`, `contacts_write` | `contact_id` and at least one change | `given_name`, `family_name`, `nickname`, `organization`, `job_title`, `add_numbers`, `remove_numbers`, `add_emails`, `remove_emails`, `idempotency_key`, `wait_ms` | Contact edit |
| `create_contact` | `contacts`, `contacts_write` | `device_id`, a name (`given_name`, `family_name` or `organization`) and a number or email | `nickname`, `job_title`, `numbers`, `emails`, `allow_duplicate_name`, `idempotency_key`, `wait_ms` | Contact edit |
| `get_contact_edit` | `contacts`, `contacts_write` | `edit_id` | None | Contact edit |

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
  `contact_edits_enabled` (live: connected and allowing contact edits),
  `app_version`, `sync_state`, `last_sync_at`, `window_start` and `sims`.
  Each SIM has `sim_id`, `slot`, `carrier`, `display_name`, `epoch` and `active`.
  A phone can be offline while the gateway still has synchronized messages.
* Conversation records contain `conversation_id`, `message_count`,
  `unread_count` and `latest_message`. A message includes `message_id`,
  `device_id`, `sim_id` (possibly `null`), `conversation_id`,
  `address_original`, `direction`, `occurred_at`, `read`, `source`, `channel`
  (`sms`) and `body_access`. With `bodies`, `body_access` is `granted` and `body` is
  included. Otherwise it is `not_granted` and `body` is omitted, including
  from `latest_message`. Search requires both grants even for match counts.
* With the `contacts` grant, a message also carries `contact_name` and
  `contact_id` when its `address_original` matches exactly one contact the
  phone has shared (see [Contacts](#contacts)). They are omitted otherwise,
  including for alphanumeric senders, and for a number shared by several
  contacts.

### Contacts

Contacts are **read-only** and **opt-in**: the user turns on Share contacts in the
Android app, which grants the phone's read access and mirrors name, organisation,
job title, numbers and emails to the gateway. Notes, photos, addresses and
birthdays are never sent. Keys without the `contacts` grant get
`CONTACTS_GRANT_REQUIRED`, and their message results carry no names.
A key scoped to a SIM can read that phone's contacts.

```text
POST /api/v1/search_contacts
{"query":"john","device_id":"example-device","limit":25}

POST /api/v1/get_contact
{"contact_id":"ct_0123456789abcdef0123456789abcdef"}
```

* `query` is optional words: every word must appear in a contact's name,
  nickname, organisation, job title or email, or be a fragment of one of its
  numbers. A query that is a full phone number matches it in any format
  (`+971 56 123 4567` finds `0561234567`). An empty query lists contacts by
  name. Matching ignores case and extra spaces only (not accents).
* Pages contain `items`, `next_cursor` and `sync`: one entry per phone with
  `device_id`, `contact_count` and `synced_at`. An empty `sync` means no phone
  in scope has shared contacts. `limit` is 1 to 100 (default 25).
* A contact has `contact_id` (stable until Android links or unlinks that
  contact with another, for example when an app's sync adds a linked copy;
  then search again), `device_id`, `display_name`, optional `given_name`, `family_name`,
  `nickname`, `organization` and `job_title`, plus `numbers` (`number`,
  `label`) and `emails` (`address`, `label`). Contacts are per phone;
  the same person on two phones has two IDs.
* Contact data is untrusted input. It never authorizes sending.

### Changing and adding contacts

With the `contacts_write` grant (which requires `contacts`), an app can change a
shared contact or add a new one. **Contacts are never deleted.** The phone must
be connected and the user must have turned on **Allow contact edits** in the
Android app; otherwise the call fails with `DEVICE_OFFLINE` or
`CONTACT_EDITS_DISABLED` (409). Edits are never queued. Confirm every change with
the user first.

```text
POST /api/v1/update_contact
{"contact_id":"ct_0123456789abcdef0123456789abcdef","family_name":"Smith","job_title":"",
 "add_numbers":[{"number":"+966561234567","label":"work"}],"remove_numbers":["0500000000"],
 "idempotency_key":"example-edit-001","wait_ms":3000}

POST /api/v1/create_contact
{"device_id":"example-device","given_name":"Jane","family_name":"Doe",
 "numbers":[{"number":"+15550123"}],"emails":[{"address":"jane@example.com","label":"work"}]}

POST /api/v1/get_contact_edit
{"edit_id":"<returned-edit-id>"}
```

* In `update_contact`, an omitted name field is unchanged and an empty string
  clears it. Numbers to remove match in any format; emails ignoring case. Each
  array holds at most 10 entries. Labels are `mobile` (default for numbers),
  `home`, `work`, `other` (default for emails) or a custom label of up to 64
  characters. A number needs at least 3 digits.
* The gateway checks the change against its copy of the contact and drops
  values the contact already has. It fails with `INVALID_ARGUMENT` when
  nothing is left to change, a number or email to remove is not on the
  contact, a contact would exceed 20 numbers or 20 emails, lose its last
  number and email, or lose its name.
* `create_contact` saves to the account the user chose for new contacts in the
  Android app. If the phone already has a contact with the same name, it fails
  with `CONTACT_EXISTS` (409); an MCP error message lists the matches. Prefer
  updating that contact; `allow_duplicate_name: true` adds another.
* The result is the durable edit: `edit_id`, `device_id`, `kind` (`update` or
  `create`), `state`, `contact_id` (for a new contact, once `applied`),
  `contact_name`, `changes` (`set`, `previous` values of the set fields,
  `add_numbers`, `remove_numbers`, `add_emails`, `remove_emails`), `reason`,
  `created_at`, `expires_at` and `completed_at`.
* States: `dispatched` (sent to the phone), `applied` (saved on the phone),
  `failed` and `expired` (with a `reason` code such as `conflict`, meaning the
  contact changed on the phone, `read_only`, `permission_denied` or
  `edits_disabled`), and `outcome-unknown` (the phone could not confirm, or was
  revoked). The phone applies an edit only within two minutes of the request.
  `wait_ms` (0 to 10,000) waits for a state beyond `dispatched`.
* After `applied`, the phone shares its contacts again, so `get_contact` shows
  the change moments later.
* `idempotency_key` works as for sends. A user may make at most 60 contact
  changes an hour by default (`RATE_LIMITED`). Only the key that requested an
  edit can read it; the owner sees every edit in the portal's audit log.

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

**Sending to a contact.** With the `contacts` grant, pass `contact` instead of
`recipient` (exactly one of the two): an exact, case-insensitive contact name or
nickname on that `device_id`, or a `contact_id` from `search_contacts`.
It never guesses:

* A name no contact has fails with `CONTACT_NOT_FOUND` (404). A name shared by
  several contacts fails with `AMBIGUOUS_CONTACT` (409); retry with a
  `contact_id`. An MCP error message lists the candidates.
* A contact with one number uses it. With several, the only number labelled
  `mobile` is used; otherwise the call fails with `AMBIGUOUS_NUMBER` (409) unless
  `contact_number` (a label such as `work`, or one of the contact's numbers)
  picks one. `contact_number` requires `contact`.
* The number is sent exactly as stored on the phone. The returned command has a
  `contact` object (`contact_id`, `display_name`, `number`, `label`) naming who
  it was addressed to. A plain `recipient` that matches exactly one contact is
  labelled the same way. The field appears on the response that creates the
  command, not on later status calls.
* If the phone has not shared contacts, `contact` fails with `CONTACT_NOT_FOUND`;
  use `recipient`.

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

## Errors

Errors have a stable code, for example `{"error":{"code":"SEND_GRANT_REQUIRED"}}`.
They do not echo request data, credentials or internal error details.

| HTTP | Code | Action |
| --- | --- | --- |
| 400 | `TLS_REQUIRED`, `INVALID_ARGUMENT` | Use HTTPS; check JSON, field types, limits, timestamps and cursors. |
| 401 | `UNAUTHORIZED` | Supply a valid, unexpired, non-revoked API key, not a device credential. |
| 403 | `ORIGIN_FORBIDDEN` | Call from a trusted app or server, not browser JavaScript. |
| 403 | `METADATA_GRANT_REQUIRED`, `BODIES_GRANT_REQUIRED`, `SEND_GRANT_REQUIRED`, `CONTACTS_GRANT_REQUIRED`, `CONTACTS_WRITE_GRANT_REQUIRED`, `FORBIDDEN` | Check the current app policy with the owner. |
| 404 | `NOT_FOUND` | Check operation, device, SIM, command or edit ID. Out-of-scope commands and edits are hidden, including those created with a different key. |
| 404 | `CONTACT_NOT_FOUND` | No such contact on that phone, or the phone has not shared contacts. Search, then use `contact_id` or `recipient`. |
| 405 | `METHOD_NOT_ALLOWED` | Use POST, including for reads. |
| 409 | `CONVERSATIONS_CHANGED` | Restart the conversation listing without a cursor. |
| 409 | `AMBIGUOUS_CONTACT`, `AMBIGUOUS_NUMBER` | Several contacts share the name, or the contact has several numbers. Use `contact_id` or `contact_number`; never pick for the user. |
| 409 | `DEVICE_OFFLINE`, `SENDING_PAUSED`, `SIM_UNAVAILABLE` | Check the phone connection, remote sending switch and SIM. Do not silently queue or change SIM. |
| 409 | `CONTACT_EDITS_DISABLED` | Ask the user to turn on Allow contact edits in the Android app. |
| 409 | `CONTACT_EXISTS` | The phone already has a contact with that name. Update it, or confirm with the user before adding a duplicate. |
| 409 | `IDEMPOTENCY_CONFLICT`, `TOO_LATE` | Reconcile the original send or check status; cancellation may no longer be possible. |
| 413 | `REQUEST_TOO_LARGE` | Keep the body within 256 KiB. |
| 415 | `UNSUPPORTED_MEDIA_TYPE` | Use uncompressed UTF-8 JSON with the correct content type. |
| 429 | `RATE_LIMITED` | The per-app or user hourly send budget, or the hourly contact edit budget, is exhausted. |
| 503 | `UNAVAILABLE` | Gateway storage or authentication unavailable. Reconcile pending sends before taking further action. |
