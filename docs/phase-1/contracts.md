# Contract proposals

> **Historical record.** Production dispatch and SIM inventory are implemented
> since this was written. The current wire contract is
> [`docs/phase-2/protocol.md`](../phase-2/protocol.md) and the current tool
> behavior is in the [gateway README](../../gateway/README.md).

Updated: 2026-12-11. **Approved target contracts; implementation is partial.**
The gateway now exposes all seven tool names with device/conversation listing,
reads/search and queue-only send/status/cancel. The
[gateway README](../../gateway/README.md) records the current subset.
SIM inventory/epochs, per-part outcomes, segment estimates, complete structured
errors and production dispatch remain pending. The
[JSON tool definitions](mcp-tools.json) describe target input contracts; the
[domain schema](domain.schema.json) is the common source for generated Kotlin
and Go fixtures/types in Phase 2, not a claim that code is already shared.

## MCP tools

| Name | Required input | Result | Grant |
|---|---|---|---|
| `handsetbridge_list_devices` | None | Devices with SIM inventory, online/last-seen, `last_sync_at`, sync-window/status | metadata |
| `handsetbridge_list_conversations` | `device_id`, `sim_id` | Newest-first summaries; no body previews without body grant | metadata |
| `handsetbridge_read_messages` | `conversation_id` | Stable chronological pages with optional time bounds | metadata; bodies separately |
| `handsetbridge_search_messages` | `query` | Matching messages and filters, newest-first; no raw SQL/FTS syntax | bodies required for body search |
| `handsetbridge_send_sms` | `device_id`, `sim_id`, `recipient`, `text`, `allow_queue` | `command_id`, current state/reason, segment estimate and expiry | send plus matching device/SIM grants |
| `handsetbridge_get_send_status` | `command_id` | State, full transition history, per-part outcomes | command owner's authorized send client |
| `handsetbridge_cancel_send` | `command_id` | Current command state and `cancellation_requested`; not a recall guarantee | same command authorization |

`handsetbridge_list_devices` includes SIMs rather than a redundant separate tool.
Each tool description warns that SMS text is untrusted. Metadata can include
addresses/timestamps and is still sensitive. Never return hashes of OTP/body
text as a substitute for body permission.

Read/list/search envelope:

```json
{
  "items": [],
  "next_cursor": null,
  "freshness": [
    {
      "device_id": "dev_example",
      "last_sync_at": "2026-12-09T21:40:00Z",
      "online": false,
      "sync_state": "ready",
      "window_start": "2026-09-10T00:00:00Z"
    }
  ]
}
```

Freshness is present for every device in the selected authorized scope, even
when the page is empty. `last_sync_at: null` means never synced, never "now".
It denotes the last successful committed reconciliation/coverage point, not
the last socket heartbeat. Expose incremental event time separately if useful.
An online socket does not establish a fresh message store.

Default page 50, maximum 200; response cap 256 KiB. Stop at byte boundary and
return a cursor, never silently truncate a body. A single over-limit record
returns a structured size error. Opaque signed cursors bind user/client grant
revision, query/filter hash, sort key, snapshot/high-watermark and expiry.
Deleted data or revoked scope invalidates cursors; IDs are not credentials.
Sort by timestamp plus stable message ID. RFC3339 timestamps are UTC; filters
use `after` inclusive and `before` exclusive. Validate after < before.

Current conversation listing requires an explicit device and nullable SIM
property. Null selects unknown-SIM records, not all subscriptions. Results
contain `conversation_id`, `message_count`, incoming-only `unread_count`, and
`latest_message`. Ordering is latest timestamp descending, then conversation
ID descending. A device-message revision protects pagination: any mutation on
that device requires restarting without the old cursor. The cursor also binds
body access, user, client and scope. Read/search cursors currently retain their
timestamp high-watermark behavior; their complete mutation/revocation matrix
is still a target, not a proven equivalent snapshot.

Message output has `message_id`, device/SIM/conversation IDs, original address,
optional normalized E.164, direction, provider timestamp, source, read-state,
and optional body. Body absence is paired with `body_access: "not_granted"` or
`"filtered"`; body hash/snippet/search hit text must not leak indirectly.
Provider IDs/fingerprints stay internal. `sim_id` is an opaque gateway binding
including an epoch, not just Android's slot number.

Send requires explicit `allow_queue` (no implicit offline authority).
If true, `expires_at` is required and must be in the future within the user's
configured maximum. If false and offline, return `DEVICE_OFFLINE` without
creating an offline queue item. Online sends also have a bounded dispatch
deadline, returned in the result. `wait_ms` defaults to 0 and is bounded at
10000; it is not a request for delivery guarantees or an implicit retry.
Text cap 4096 characters is a parser/memory guard, not a monthly quota;
billable segments depend on alphabet/carrier and local configured safeguards.
Final phone division is authoritative; never quote a carrier charge as certain.

Optional idempotency key is 1-128 printable ASCII characters. Same user/client/
key and identical canonical intent returns the same command; a changed intent
returns `IDEMPOTENCY_CONFLICT`. Document retention of the idempotency tombstone.
Without a key, a retry is a distinct request and can send twice.

MCP authentication/transport failures use the appropriate HTTP/JSON-RPC errors.
Tool-domain failures use `isError: true` and structured content:

```json
{
  "isError": true,
  "structuredContent": {
    "error": {
      "code": "SIM_BINDING_CHANGED",
      "message": "Reapprove the current SIM on this phone before sending.",
      "retryable": false,
      "request_id": "req_example"
    }
  },
  "content": [{"type": "text", "text": "SIM_BINDING_CHANGED: Reapprove the current SIM on this phone before sending."}]
}
```

Stable error codes proposed: `UNAUTHORIZED`, `FORBIDDEN`, `NOT_FOUND`,
`INVALID_ARGUMENT`, `INVALID_CURSOR`, `BODY_GRANT_REQUIRED`, `DEVICE_OFFLINE`,
`SIM_UNAVAILABLE`, `SIM_BINDING_CHANGED`, `SENDING_PAUSED`, `RATE_LIMITED`,
`RECIPIENT_BLOCKED`, `EXPIRED`, `TOO_LATE`, `IDEMPOTENCY_CONFLICT`,
`PAYLOAD_TOO_LARGE`, `STORAGE_UNAVAILABLE`, `OUTCOME_UNKNOWN`.
Cross-user unknown/forbidden object access must not reveal existence.
Retryability never authorizes re-sending a possibly submitted SMS.

## Versioned webhook example

Synthetic metadata-only example; body is absent by default:

```json
{
  "schema_version": "1",
  "event_id": "evt_example",
  "delivery_id": "delivery_example",
  "type": "sms.received",
  "user_id": "usr_example",
  "device_id": "dev_example",
  "sim_id": "sim_example",
  "occurred_at": "2026-12-09T20:00:00Z",
  "recorded_at": "2026-12-09T21:00:00Z",
  "delayed": true,
  "data": {"message_id": "msg_example", "direction": "incoming", "body_access": "not_granted"}
}
```

For `device.online`/`device.offline`, `sim_id` is null; device events are not
attributed to an arbitrary SIM. A sync-discovered historical message retains
its original time and `delayed: true`. An outgoing provider message and an
API command-status event have distinct identities and semantics.

Python receiver verification core (not a deployed receiver):

```python
import hashlib
import hmac
import time

def verify(secret: bytes, timestamp: str, signature: str, raw_body: bytes) -> bool:
    if not timestamp.isascii() or not timestamp.isdecimal():
        return False
    if abs(int(time.time()) - int(timestamp)) > 300:
        return False
    expected = "v1=" + hmac.new(
        secret, timestamp.encode("ascii") + b"." + raw_body, hashlib.sha256
    ).hexdigest()
    return hmac.compare_digest(expected, signature)
```

Verify body bytes before JSON parsing; enforce HTTP payload limit first.
Authenticate the event ID inside the signed body and require it to match the
header. Persist `event_id` deduplication and downstream work transactionally,
then return 2xx; reject invalid signatures rather than treating them as done.
Keep secrets in receiver secret storage. Timestamp policy permits new signatures
for manual replays; event-ID deduplication still prevents duplicate processing.

Proposed n8n example for Phase 3: gateway -> raw-body verification endpoint
(or verified n8n raw-body handling) -> durable event-ID inbox -> n8n workflow
with explicit filters -> acknowledgement. Do not rely on an in-memory Set in
a Code node or reserialized JSON for HMAC. Disable workflow execution/body
logging for sensitive data, and do not add an auto-reply loop by default.
