package io.github.mrahmadt.handsetbridge.send

import io.github.mrahmadt.handsetbridge.BuildConfig
import io.github.mrahmadt.handsetbridge.data.BridgeStore
import io.github.mrahmadt.handsetbridge.data.CommandPhase
import io.github.mrahmadt.handsetbridge.data.CommandRow
import io.github.mrahmadt.handsetbridge.data.CommandState
import io.github.mrahmadt.handsetbridge.net.Clock
import io.github.mrahmadt.handsetbridge.net.ServerClock
import io.github.mrahmadt.handsetbridge.protocol.AckSim
import io.github.mrahmadt.handsetbridge.protocol.FrameCodec
import io.github.mrahmadt.handsetbridge.protocol.Inbound
import io.github.mrahmadt.handsetbridge.sync.SimInventory
import io.github.mrahmadt.handsetbridge.whatsapp.WhatsApp

interface SmsSender {
    /** Splits [text] into the parts the radio will send. Pure; does not transmit. */
    fun split(subscriptionId: Int, text: String): List<String>

    /** Hands [parts] to the radio via the subscription-specific manager. Throws on synchronous failure. */
    fun send(commandId: String, subscriptionId: Int, recipient: String, parts: List<String>)
}

interface SendPolicy {
    fun allowRemoteSending(): Boolean
    fun hourlyLimit(): Int

    /** WhatsApp capture and the WhatsApp line in `hello`. */
    fun whatsAppEnabled(): Boolean = false
    fun allowWhatsAppSending(): Boolean = false
    fun whatsAppHourlyLimit(): Int = 0
}

sealed interface WhatsAppOutcome {
    /** WhatsApp accepted the message: its bubble appeared, or the notification echoed the reply. */
    data object Submitted : WhatsAppOutcome

    /** The message's status said Delivered or Read. */
    data object Delivered : WhatsAppOutcome

    /** Nothing was sent. */
    data class Failed(val reason: String) : WhatsAppOutcome

    /** Send was pressed but the result could not be confirmed. Never retried. */
    data class Unknown(val reason: String) : WhatsAppOutcome
}

interface WhatsAppTransport {
    /** Null when a send to [recipient] can start now, otherwise why not. Must not touch WhatsApp. */
    fun readiness(recipient: String): String?

    /** Starts one send in the background; outcomes arrive later through [CommandExecutor.onWhatsAppOutcome]. */
    fun send(commandId: String, recipient: String, text: String)

    companion object {
        val NONE = object : WhatsAppTransport {
            override fun readiness(recipient: String): String = RejectReason.WHATSAPP_UNAVAILABLE
            override fun send(commandId: String, recipient: String, text: String) =
                throw IllegalStateException("WhatsApp is not available")
        }
    }
}

interface DevicePermissions {
    fun canReadSms(): Boolean
    fun canSendSms(): Boolean
    fun canReadPhoneState(): Boolean
}

fun interface FrameSink {
    /** Returns false when the frame could not be queued on the socket. */
    fun send(frame: String): Boolean
}

object RejectReason {
    const val EXPIRED = "expired"
    const val SENDING_DISABLED = "sending_disabled"
    const val RATE_LIMITED = "rate_limited"
    const val CLOCK_SKEW = "clock_skew"
    const val SIM_UNAVAILABLE = "sim_unavailable"
    const val SIM_EPOCH_MISMATCH = "sim_epoch_mismatch"
    const val PERMISSION_DENIED = "permission_denied"
    const val INVALID_REQUEST = "invalid_request"
    const val WHATSAPP_UNAVAILABLE = "whatsapp_unavailable"
}

/**
 * Executes gateway send commands in the order the protocol requires: persist, acknowledge
 * receipt, re-check, commit the attempt marker, and only then call the radio. A command that
 * reached the attempt marker is never sent again.
 */
class CommandExecutor(
    private val store: BridgeStore,
    private val ledger: CommandLedger,
    private val sender: SmsSender,
    private val sims: SimInventory,
    private val policy: SendPolicy,
    private val permissions: DevicePermissions,
    private val clock: Clock,
    private val serverClock: ServerClock,
    private val whatsapp: WhatsAppTransport = WhatsAppTransport.NONE,
) {
    private var ackSims: Map<String, AckSim> = emptyMap()
    private val reportSentAt = HashMap<String, Long>()

    fun onSessionStart(ackSims: List<AckSim>) {
        this.ackSims = ackSims.associateBy { it.key }
        reportSentAt.clear()
    }

    /** Restart recovery plus re-evaluation of commands that were stored but never attempted. */
    suspend fun onHelloAcked(out: FrameSink) {
        store.transaction { ledger.recoverAfterRestart(this) }
        val waiting = store.transaction { commandsInPhase(CommandPhase.RECEIVED) }
        waiting.forEach { row ->
            out.send(FrameCodec.commandReceived(row.commandId))
            evaluate(row.commandId, out)
        }
        flushReports(out, force = true)
    }

    suspend fun onCommand(command: Inbound.Command, out: FrameSink) {
        val result = store.transaction { ledger.receive(this, command, clock.wallMs()) }
        out.send(FrameCodec.commandReceived(command.commandId))
        if (result.row.phase == CommandPhase.RECEIVED) evaluate(command.commandId, out)
        flushReports(out, force = false)
    }

    suspend fun onCancel(commandId: String, out: FrameSink) {
        store.transaction { ledger.cancel(this, commandId) }
        flushReports(out, force = false)
    }

    suspend fun onCommandAck(ack: Inbound.CommandAck, out: FrameSink) {
        val before = store.transaction { getCommand(ack.commandId) }
        store.transaction { ledger.onReportAcked(this, ack.commandId, ack.eventId, clock.wallMs()) }
        before?.pendingEventId?.let { reportSentAt.remove(it) }
        flushReports(out, force = false)
    }

    suspend fun onReportRejected(commandId: String) {
        store.transaction { ledger.onReportRejected(this, commandId) }
    }

    /** Result callbacks from the radio. Safe to call from any process start. */
    suspend fun onPartEvent(commandId: String, total: Int, event: PartEvent): CommandRow? =
        store.transaction { ledger.applyPartEvent(this, commandId, total, event) }

    suspend fun onWhatsAppOutcome(commandId: String, outcome: WhatsAppOutcome): CommandRow? =
        store.transaction { ledger.applyWhatsAppOutcome(this, commandId, outcome) }

    suspend fun housekeeping(out: FrameSink) {
        val now = clock.wallMs()
        store.transaction {
            ledger.sweepStale(this, now)
            deleteSendLogBefore(now - SEND_LOG_RETENTION_MS)
            deleteFinishedCommandsBefore(now - COMMAND_RETENTION_MS)
            clearCommandTextBefore(now - TEXT_RETENTION_MS)
        }
        flushReports(out, force = false)
    }

    suspend fun flushReports(out: FrameSink, force: Boolean) {
        val rows = store.transaction { commandsWithPendingReport() }
        val now = clock.elapsedMs()
        for (row in rows) {
            val eventId = row.pendingEventId ?: continue
            val state = row.pendingState ?: continue
            val last = reportSentAt[eventId]
            if (!force && last != null && now - last < REPORT_RETRY_MS) continue
            val frame = FrameCodec.commandReport(
                commandId = row.commandId,
                deliveryToken = row.deliveryToken,
                eventId = eventId,
                state = state,
                notAttempted = row.pendingNotAttempted,
                reason = row.pendingReason,
                parts = CommandLedger.decodeParts(row.pendingPartsJson),
            )
            if (out.send(frame)) reportSentAt[eventId] = now
        }
    }

    private suspend fun evaluate(commandId: String, out: FrameSink) {
        val row = store.transaction { getCommand(commandId) } ?: return
        if (row.phase != CommandPhase.RECEIVED) return

        val nowServer = serverClock.serverNowMs() ?: clock.wallMs()
        val rejection = checkBeforeAttempt(row, nowServer)
        if (rejection != null) {
            val state = if (rejection.reason == RejectReason.EXPIRED) CommandState.EXPIRED else CommandState.FAILED
            store.transaction {
                ledger.rejectBeforeAttempt(this, commandId, state, rejection.reason, notAttempted = state == CommandState.EXPIRED)
            }
            return
        }

        if (BuildConfig.EXPERIMENTAL_WHATSAPP && row.simKey == FrameCodec.WHATSAPP_KEY) {
            val committed = store.transaction { ledger.commitAttempt(this, commandId, clock.wallMs(), 1) }
            if (!committed) return
            try {
                whatsapp.send(commandId, row.recipient.trim(), row.text)
            } catch (error: RuntimeException) {
                store.transaction { ledger.recordSendException(this, commandId, error.javaClass.simpleName) }
            }
            return
        }

        val subscriptionId = sims.current().firstOrNull { it.key == row.simKey }?.subscriptionId
        if (subscriptionId == null) {
            store.transaction {
                ledger.rejectBeforeAttempt(this, commandId, CommandState.FAILED, RejectReason.SIM_UNAVAILABLE, false)
            }
            return
        }
        val parts = try {
            sender.split(subscriptionId, row.text)
        } catch (_: RuntimeException) {
            emptyList()
        }
        if (parts.isEmpty() || parts.size > FrameCodec.MAX_PARTS) {
            store.transaction {
                ledger.rejectBeforeAttempt(this, commandId, CommandState.FAILED, RejectReason.INVALID_REQUEST, false)
            }
            return
        }

        // The marker must be durable before the radio is touched; a crash after it can only
        // ever produce outcome-unknown, never a second send.
        val committed = store.transaction { ledger.commitAttempt(this, commandId, clock.wallMs(), parts.size) }
        if (!committed) return
        try {
            sender.send(commandId, subscriptionId, row.recipient, parts)
        } catch (error: RuntimeException) {
            store.transaction { ledger.recordSendException(this, commandId, error.javaClass.simpleName) }
        }
    }

    private data class Rejection(val reason: String)

    private suspend fun checkBeforeAttempt(row: CommandRow, nowServerMs: Long): Rejection? {
        if (nowServerMs >= row.expiresAtMs) return Rejection(RejectReason.EXPIRED)
        if (row.recipient.isBlank() || row.text.isEmpty()) return Rejection(RejectReason.INVALID_REQUEST)
        if (row.simKey == FrameCodec.WHATSAPP_KEY) {
            return if (BuildConfig.EXPERIMENTAL_WHATSAPP) checkWhatsApp(row) else Rejection(RejectReason.SIM_UNAVAILABLE)
        }
        if (!policy.allowRemoteSending()) return Rejection(RejectReason.SENDING_DISABLED)
        val since = clock.wallMs() - HOUR_MS
        val sentLastHour = store.transaction { countSendLogSince(since) - countWhatsAppSendsSince(since) }
        if (sentLastHour >= policy.hourlyLimit()) return Rejection(RejectReason.RATE_LIMITED)
        val skew = serverClock.skewMs()
        if (skew == null || skew > ServerClock.MAX_SKEW_MS) return Rejection(RejectReason.CLOCK_SKEW)
        val acked = ackSims[row.simKey] ?: return Rejection(RejectReason.SIM_UNAVAILABLE)
        if (acked.epoch != row.simEpoch) return Rejection(RejectReason.SIM_EPOCH_MISMATCH)
        if (sims.current().none { it.key == row.simKey }) return Rejection(RejectReason.SIM_UNAVAILABLE)
        if (!permissions.canSendSms()) return Rejection(RejectReason.PERMISSION_DENIED)
        return null
    }

    private suspend fun checkWhatsApp(row: CommandRow): Rejection? {
        val recipient = row.recipient.trim()
        if (!WhatsApp.isValidRecipient(recipient)) return Rejection(RejectReason.INVALID_REQUEST)
        if (!policy.whatsAppEnabled() || !policy.allowWhatsAppSending()) return Rejection(RejectReason.SENDING_DISABLED)
        val sentLastHour = store.transaction { countWhatsAppSendsSince(clock.wallMs() - HOUR_MS) }
        if (sentLastHour >= policy.whatsAppHourlyLimit()) return Rejection(RejectReason.RATE_LIMITED)
        val skew = serverClock.skewMs()
        if (skew == null || skew > ServerClock.MAX_SKEW_MS) return Rejection(RejectReason.CLOCK_SKEW)
        val acked = ackSims[FrameCodec.WHATSAPP_KEY] ?: return Rejection(RejectReason.SIM_UNAVAILABLE)
        if (acked.epoch != row.simEpoch) return Rejection(RejectReason.SIM_EPOCH_MISMATCH)
        return whatsapp.readiness(recipient)?.let(::Rejection)
    }

    companion object {
        const val HOUR_MS = 60 * 60 * 1000L
        const val REPORT_RETRY_MS = 30_000L
        const val SEND_LOG_RETENTION_MS = 2 * HOUR_MS
        const val COMMAND_RETENTION_MS = 30 * 24 * HOUR_MS
        const val TEXT_RETENTION_MS = 24 * HOUR_MS
    }
}
