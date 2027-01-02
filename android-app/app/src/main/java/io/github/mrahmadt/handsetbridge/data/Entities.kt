package io.github.mrahmadt.handsetbridge.data

import androidx.room.ColumnInfo
import androidx.room.Entity
import androidx.room.Index
import androidx.room.PrimaryKey

@Entity(tableName = "meta")
data class MetaEntry(
    @PrimaryKey val key: String,
    val value: String,
)

/** One `message.upsert` waiting for a gateway ack. Retired (deleted) once acked. */
@Entity(tableName = "outbox")
data class OutboxRow(
    @PrimaryKey val seq: Long,
    @ColumnInfo(name = "event_id") val eventId: String,
    /** The frame's `message` object, serialized once so replays are byte-identical. */
    val payload: String,
)

/**
 * Maps a local source (`p<provider _id>:<date>` or `c<command_id>`) to the event it produced.
 * Presence of a key means "already handled": never enqueued twice.
 */
@Entity(tableName = "synced_messages", indices = [Index("provider_id")])
data class SyncedSource(
    @PrimaryKey @ColumnInfo(name = "source_key") val sourceKey: String,
    @ColumnInfo(name = "provider_id") val providerId: Long?,
    @ColumnInfo(name = "event_id") val eventId: String,
    /** Null when the row was recorded but deliberately not uploaded (unsyncable provider row). */
    val seq: Long?,
    @ColumnInfo(name = "date_ms") val dateMs: Long,
)

object CommandPhase {
    const val RECEIVED = "received"
    const val ATTEMPTED = "attempted"
    const val FINAL = "final"
}

/** Wire spellings of command states used by `command.report`. */
object CommandState {
    const val SUBMITTED = "submitted"
    const val DELIVERED = "delivered"
    const val FAILED = "failed"
    const val OUTCOME_UNKNOWN = "outcome-unknown"
    const val CANCELLED = "cancelled"
    const val EXPIRED = "expired"
}

@Entity(tableName = "commands")
data class CommandRow(
    @PrimaryKey @ColumnInfo(name = "command_id") val commandId: String,
    @ColumnInfo(name = "delivery_token") val deliveryToken: String,
    @ColumnInfo(name = "sim_id") val simId: String,
    @ColumnInfo(name = "sim_key") val simKey: String,
    @ColumnInfo(name = "sim_epoch") val simEpoch: Long,
    val recipient: String,
    /** Message body; blanked as soon as it is no longer needed. */
    val text: String,
    @ColumnInfo(name = "expires_at_ms") val expiresAtMs: Long,
    val phase: String,
    /** Latest local knowledge, wire spelling; null until something is known. */
    val state: String? = null,
    val reason: String? = null,
    @ColumnInfo(name = "received_at_ms") val receivedAtMs: Long,
    @ColumnInfo(name = "attempt_at_ms") val attemptAtMs: Long? = null,
    /** Process that committed the attempt marker; lets restart recovery spot orphans. */
    @ColumnInfo(name = "attempt_process") val attemptProcess: String? = null,
    @ColumnInfo(name = "reported_at_ms") val reportedAtMs: Long? = null,
    @ColumnInfo(name = "reported_state") val reportedState: String? = null,
    @ColumnInfo(name = "part_count") val partCount: Int = 0,
    @ColumnInfo(name = "parts_json") val partsJson: String = "[]",
    @ColumnInfo(name = "pending_event_id") val pendingEventId: String? = null,
    @ColumnInfo(name = "pending_state") val pendingState: String? = null,
    @ColumnInfo(name = "pending_not_attempted") val pendingNotAttempted: Boolean = false,
    @ColumnInfo(name = "pending_reason") val pendingReason: String? = null,
    @ColumnInfo(name = "pending_parts_json") val pendingPartsJson: String? = null,
    @ColumnInfo(name = "dead_letter") val deadLetter: Boolean = false,
) {
    override fun toString(): String =
        "CommandRow(commandId=$commandId, phase=$phase, state=$state, recipient=[REDACTED], text=[REDACTED])"
}

@Entity(tableName = "send_log", indices = [Index("at_ms")])
data class SendLogRow(
    @PrimaryKey(autoGenerate = true) val id: Long = 0,
    @ColumnInfo(name = "command_id") val commandId: String,
    @ColumnInfo(name = "at_ms") val atMs: Long,
)

/** Where a contact edit is; each step is committed before the next starts. */
object EditPhase {
    const val RECEIVED = "received"

    /** The attempt marker: the provider batch may have run. Never applied again after a restart. */
    const val ATTEMPTED = "attempted"
    const val FINAL = "final"
}

/** Wire spellings of `contact.edit.result` states. */
object EditState {
    const val APPLIED = "applied"
    const val FAILED = "failed"
    const val EXPIRED = "expired"
    const val OUTCOME_UNKNOWN = "outcome-unknown"
}

/** One `contact.edit` and its result. Holds no number or email once the edit has a result. */
@Entity(tableName = "contact_edits", indices = [Index("received_at_ms")])
data class ContactEditRow(
    @PrimaryKey @ColumnInfo(name = "edit_id") val editId: String,
    val kind: String,
    @ColumnInfo(name = "client_name") val clientName: String,
    @ColumnInfo(name = "contact_key") val contactKey: String,
    @ColumnInfo(name = "expires_at_ms") val expiresAtMs: Long?,
    /** The `contact.edit` frame, kept until the edit has a result and then blanked. */
    @ColumnInfo(name = "request_json") val requestJson: String,
    @ColumnInfo(name = "received_at_ms") val receivedAtMs: Long,
    val phase: String,
    @ColumnInfo(name = "attempt_at_ms") val attemptAtMs: Long? = null,
    /** Process that committed the attempt marker; lets restart recovery spot orphans. */
    @ColumnInfo(name = "attempt_process") val attemptProcess: String? = null,
    /** The result state, wire spelling; null until decided. */
    val state: String? = null,
    val reason: String = "",
    @ColumnInfo(name = "result_contact_key") val resultContactKey: String = "",
    /** The contact's name for the phone's edit list. */
    @ColumnInfo(name = "contact_name") val contactName: String = "",
    /** A short description of the change, without numbers or emails. */
    val summary: String = "",
    /** The gateway confirmed the result (`contact.edit.ack`). */
    val acked: Boolean = false,
    /** The gateway refused the result (`INVALID_REPORT`); it is not sent again. */
    @ColumnInfo(name = "dead_letter") val deadLetter: Boolean = false,
    @ColumnInfo(name = "finished_at_ms") val finishedAtMs: Long? = null,
) {
    override fun toString(): String =
        "ContactEditRow(editId=$editId, kind=$kind, phase=$phase, state=$state, reason=$reason, acked=$acked, deadLetter=$deadLetter)"
}
