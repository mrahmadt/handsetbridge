package io.github.mrahmadt.handsetbridge.send

import io.github.mrahmadt.handsetbridge.data.CommandPhase
import io.github.mrahmadt.handsetbridge.data.CommandRow
import io.github.mrahmadt.handsetbridge.data.CommandState
import io.github.mrahmadt.handsetbridge.data.SendLogRow
import io.github.mrahmadt.handsetbridge.data.StoreTx
import io.github.mrahmadt.handsetbridge.protocol.CHANNEL_WHATSAPP
import io.github.mrahmadt.handsetbridge.protocol.FrameCodec
import io.github.mrahmadt.handsetbridge.protocol.Inbound
import io.github.mrahmadt.handsetbridge.protocol.ReportPart
import io.github.mrahmadt.handsetbridge.protocol.WhatsAppFields
import io.github.mrahmadt.handsetbridge.sync.MessageOutbox
import io.github.mrahmadt.handsetbridge.sync.MetaKeys
import io.github.mrahmadt.handsetbridge.sync.NewMessage
import io.github.mrahmadt.handsetbridge.sync.SentEchoes
import org.json.JSONArray
import org.json.JSONObject
import java.util.UUID

sealed interface ReceiveResult {
    val row: CommandRow

    data class Created(override val row: CommandRow) : ReceiveResult
    data class Existing(override val row: CommandRow) : ReceiveResult
}

/**
 * Durable command state machine. Every public function runs inside a caller-supplied
 * transaction, so each step in the crash-ordering contract (persist → attempt marker →
 * outcomes → report) is one atomic commit.
 */
class CommandLedger(
    private val outbox: MessageOutbox,
    private val processId: String,
    private val newEventId: () -> String = { UUID.randomUUID().toString() },
) {
    /** Idempotent on `command_id`; a redelivery only refreshes the (rotated) delivery token. */
    suspend fun receive(tx: StoreTx, command: Inbound.Command, nowMs: Long): ReceiveResult {
        val existing = tx.getCommand(command.commandId)
        if (existing != null) {
            val refreshed = if (existing.deliveryToken != command.deliveryToken) {
                existing.copy(deliveryToken = command.deliveryToken).also { tx.upsertCommand(it) }
            } else {
                existing
            }
            return ReceiveResult.Existing(refreshed)
        }
        val row = CommandRow(
            commandId = command.commandId,
            deliveryToken = command.deliveryToken,
            simId = command.simId,
            // A channel that disagrees with the line key leaves no usable line, so the command fails before any attempt.
            simKey = if ((command.channel == CHANNEL_WHATSAPP) == (command.simKey == FrameCodec.WHATSAPP_KEY)) command.simKey else "",
            simEpoch = command.simEpoch,
            recipient = command.recipient,
            text = command.text,
            expiresAtMs = command.expiresAtMs,
            phase = CommandPhase.RECEIVED,
            receivedAtMs = nowMs,
        )
        tx.upsertCommand(row)
        if (tx.getMeta(MetaKeys.CANCEL_PREFIX + command.commandId) != null) {
            tx.deleteMeta(MetaKeys.CANCEL_PREFIX + command.commandId)
            return ReceiveResult.Created(cancelRow(tx, row))
        }
        return ReceiveResult.Created(row)
    }

    /** Pre-attempt rejection: nothing was handed to the radio. */
    suspend fun rejectBeforeAttempt(
        tx: StoreTx,
        commandId: String,
        state: String,
        reason: String,
        notAttempted: Boolean,
    ): CommandRow? {
        val row = tx.getCommand(commandId) ?: return null
        if (row.phase != CommandPhase.RECEIVED) return row
        return finish(tx, row.copy(text = "", state = state, reason = reason), notAttempted)
    }

    /** Called when a gateway `command.cancel` arrives. Returns false when it had no effect. */
    suspend fun cancel(tx: StoreTx, commandId: String): Boolean {
        val row = tx.getCommand(commandId)
        if (row == null) {
            tx.putMeta(MetaKeys.CANCEL_PREFIX + commandId, "1")
            return true
        }
        if (row.phase != CommandPhase.RECEIVED) return false
        cancelRow(tx, row)
        return true
    }

    private suspend fun cancelRow(tx: StoreTx, row: CommandRow): CommandRow =
        finish(tx, row.copy(text = "", state = CommandState.CANCELLED, reason = "cancelled_by_gateway"), notAttempted = true)

    /**
     * The attempt marker. Returns false if the command is no longer RECEIVED (cancelled,
     * already attempted), in which case the caller must not touch the radio.
     */
    suspend fun commitAttempt(tx: StoreTx, commandId: String, nowMs: Long, partCount: Int): Boolean {
        val row = tx.getCommand(commandId) ?: return false
        if (row.phase != CommandPhase.RECEIVED) return false
        tx.upsertCommand(
            row.copy(
                phase = CommandPhase.ATTEMPTED,
                attemptAtMs = nowMs,
                attemptProcess = processId,
                partCount = partCount,
                partsJson = "[]",
            ),
        )
        tx.insertSendLog(SendLogRow(commandId = commandId, atMs = nowMs))
        SentEchoes.expect(tx, commandId, row.recipient.trim(), row.text, nowMs)
        return true
    }

    /** The radio call threw synchronously, so nothing was submitted. */
    suspend fun recordSendException(tx: StoreTx, commandId: String, errorClass: String): CommandRow? {
        val row = tx.getCommand(commandId) ?: return null
        if (row.phase != CommandPhase.ATTEMPTED || row.state != null) return row
        return finish(tx, row.copy(text = "", state = CommandState.FAILED, reason = "send_exception:$errorClass"), false)
    }

    suspend fun applyPartEvent(tx: StoreTx, commandId: String, total: Int, event: PartEvent): CommandRow? {
        val row = tx.getCommand(commandId) ?: return null
        if (row.attemptAtMs == null) return row
        val partCount = if (row.partCount > 0) row.partCount else total
        val parts = PartTracker.apply(PartTracker.parse(row.partsJson), event)
        var updated = row.copy(partCount = partCount, partsJson = PartTracker.serialize(parts))
        val aggregate = PartTracker.aggregate(parts, partCount)
        if (aggregate != null && canTransition(row.state, aggregate.state)) {
            updated = updated.copy(state = aggregate.state, reason = aggregate.reason)
            if (aggregate.state == CommandState.SUBMITTED || aggregate.state == CommandState.DELIVERED) {
                updated = enqueueOutgoing(tx, updated)
            }
            return finish(tx, updated, notAttempted = false)
        }
        tx.upsertCommand(updated)
        return updated
    }

    suspend fun applyWhatsAppOutcome(tx: StoreTx, commandId: String, outcome: WhatsAppOutcome): CommandRow? {
        val row = tx.getCommand(commandId) ?: return null
        if (row.attemptAtMs == null) return row
        val (state, reason) = when (outcome) {
            WhatsAppOutcome.Submitted -> CommandState.SUBMITTED to null
            WhatsAppOutcome.Delivered -> CommandState.DELIVERED to null
            is WhatsAppOutcome.Failed -> CommandState.FAILED to outcome.reason
            is WhatsAppOutcome.Unknown -> CommandState.OUTCOME_UNKNOWN to outcome.reason
        }
        if (!canTransition(row.state, state) || row.state == state) return row
        var updated = row.copy(state = state, reason = reason)
        updated = if (state == CommandState.SUBMITTED || state == CommandState.DELIVERED) {
            enqueueOutgoing(tx, updated)
        } else {
            updated.copy(text = "")
        }
        return finish(tx, updated, notAttempted = false)
    }

    /** A report was acknowledged: stop retrying it and schedule the next state change, if any. */
    suspend fun onReportAcked(tx: StoreTx, commandId: String, eventId: String, nowMs: Long): CommandRow? {
        val row = tx.getCommand(commandId) ?: return null
        if (row.pendingEventId != eventId) return row
        val cleared = row.copy(
            reportedState = row.pendingState,
            reportedAtMs = nowMs,
            pendingEventId = null,
            pendingState = null,
            pendingNotAttempted = false,
            pendingReason = null,
            pendingPartsJson = null,
        )
        return schedule(tx, cleared)
    }

    /** `INVALID_REPORT`: the gateway will never accept this report; keep it visible, stop retrying. */
    suspend fun onReportRejected(tx: StoreTx, commandId: String): CommandRow? {
        val row = tx.getCommand(commandId) ?: return null
        if (row.pendingEventId == null) return row
        return row.copy(deadLetter = true).also { tx.upsertCommand(it) }
    }

    /** Commands with an attempt marker from an earlier process and no result become outcome-unknown. */
    suspend fun recoverAfterRestart(tx: StoreTx): List<CommandRow> =
        tx.commandsInPhase(CommandPhase.ATTEMPTED)
            .filter { it.state == null && it.attemptProcess != processId }
            .map { finish(tx, it.copy(state = CommandState.OUTCOME_UNKNOWN, reason = "restart_after_attempt"), false) }

    /** Callbacks that never arrived: after [staleAfterMs] the outcome is honestly unknown. */
    suspend fun sweepStale(tx: StoreTx, nowMs: Long, staleAfterMs: Long = STALE_CALLBACK_MS): List<CommandRow> =
        tx.commandsInPhase(CommandPhase.ATTEMPTED)
            .filter { it.state == null && (it.attemptAtMs ?: nowMs) + staleAfterMs <= nowMs }
            .map { finish(tx, it.copy(state = CommandState.OUTCOME_UNKNOWN, reason = "no_send_callback"), false) }

    private suspend fun enqueueOutgoing(tx: StoreTx, row: CommandRow): CommandRow {
        if (row.text.isEmpty()) return row
        val messageKey = OUTGOING_PREFIX + row.commandId
        // Without a usable key the provider's sent row is the only copy that can be uploaded.
        if (!FrameCodec.isValidMessageKey(messageKey)) return row.copy(text = "")
        if (!SentEchoes.claimSynthesized(tx, row.commandId)) return row.copy(text = "")
        val address = row.recipient.trim()
        val payload = if (FrameCodec.addressFits(address)) {
            FrameCodec.messagePayload(
                messageKey = messageKey,
                simId = row.simId,
                address = address,
                direction = "outgoing",
                occurredAtMs = row.attemptAtMs ?: row.receivedAtMs,
                read = true,
                body = FrameCodec.sanitizeBody(row.text),
                whatsapp = if (row.simKey == FrameCodec.WHATSAPP_KEY) WhatsAppFields(null, null) else null,
            )
        } else {
            null
        }
        outbox.enqueueNew(tx, listOf(NewMessage(messageKey, null, row.attemptAtMs ?: row.receivedAtMs, payload)))
        return row.copy(text = "")
    }

    private suspend fun finish(tx: StoreTx, row: CommandRow, notAttempted: Boolean): CommandRow {
        val phase = when (row.state) {
            CommandState.SUBMITTED, null -> row.phase
            CommandState.OUTCOME_UNKNOWN -> if (row.phase == CommandPhase.RECEIVED) CommandPhase.FINAL else row.phase
            else -> CommandPhase.FINAL
        }
        return schedule(tx, row.copy(phase = phase), notAttempted)
    }

    /** Creates the next pending report, if the local state is ahead of what the gateway has acked. */
    private suspend fun schedule(tx: StoreTx, row: CommandRow, notAttempted: Boolean = false): CommandRow {
        val target = nextReportState(row)
        val updated = if (target != null && row.pendingEventId == null) {
            val isFinalStep = target == row.state
            row.copy(
                pendingEventId = newEventId(),
                pendingState = target,
                pendingNotAttempted = notAttempted && isFinalStep,
                pendingReason = if (isFinalStep) row.reason else null,
                pendingPartsJson = encodeParts(PartTracker.toReportParts(PartTracker.parse(row.partsJson), row.partCount)),
            )
        } else {
            row
        }
        tx.upsertCommand(updated)
        return updated
    }

    companion object {
        const val OUTGOING_PREFIX = "c"
        const val STALE_CALLBACK_MS = 10 * 60 * 1000L

        private val TERMINAL = setOf(
            CommandState.DELIVERED,
            CommandState.FAILED,
            CommandState.CANCELLED,
            CommandState.EXPIRED,
        )

        fun canTransition(from: String?, to: String): Boolean = when (from) {
            null, CommandState.OUTCOME_UNKNOWN -> true
            CommandState.SUBMITTED -> to == CommandState.DELIVERED || to == CommandState.FAILED
            else -> false
        }

        /** What the next `command.report` should say, given the latest acked state. */
        fun nextReportState(row: CommandRow): String? {
            val desired = row.state ?: return null
            val reported = row.reportedState
            if (desired == reported || reported in TERMINAL) return null
            // The gateway rejects dispatched → delivered, so submitted must be reported first.
            if (desired == CommandState.DELIVERED && reported == null) return CommandState.SUBMITTED
            return desired
        }

        fun encodeParts(parts: List<ReportPart>): String {
            val array = JSONArray()
            parts.forEach { array.put(JSONObject().put("i", it.index).put("s", it.state).put("c", it.resultCode ?: JSONObject.NULL).put("a", it.atMs)) }
            return array.toString()
        }

        fun decodeParts(json: String?): List<ReportPart> {
            if (json.isNullOrEmpty()) return emptyList()
            val array = JSONArray(json)
            return (0 until array.length()).map { i ->
                val o = array.getJSONObject(i)
                ReportPart(o.getInt("i"), o.getString("s"), if (o.isNull("c")) null else o.getInt("c"), o.getLong("a"))
            }
        }
    }
}
