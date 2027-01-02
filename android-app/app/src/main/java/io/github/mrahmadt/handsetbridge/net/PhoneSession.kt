package io.github.mrahmadt.handsetbridge.net

import io.github.mrahmadt.handsetbridge.data.BridgeStore
import io.github.mrahmadt.handsetbridge.edits.ContactEditExecutor
import io.github.mrahmadt.handsetbridge.protocol.AckSim
import io.github.mrahmadt.handsetbridge.protocol.FrameCodec
import io.github.mrahmadt.handsetbridge.protocol.Inbound
import io.github.mrahmadt.handsetbridge.protocol.ProtocolException
import io.github.mrahmadt.handsetbridge.protocol.SimInfo
import io.github.mrahmadt.handsetbridge.send.CommandExecutor
import io.github.mrahmadt.handsetbridge.send.FrameSink
import io.github.mrahmadt.handsetbridge.send.SendPolicy
import io.github.mrahmadt.handsetbridge.sync.ContactsSync
import io.github.mrahmadt.handsetbridge.sync.MessageOutbox
import io.github.mrahmadt.handsetbridge.sync.MetaKeys
import io.github.mrahmadt.handsetbridge.sync.SimInventory
import io.github.mrahmadt.handsetbridge.sync.SyncEngine

enum class Tick {
    /** SMS provider changed. */
    OBSERVER,

    /** Periodic full reconcile is due. */
    RECONCILE,
    HOUSEKEEPING,

    /** A send-result callback or UI action changed command state. */
    REPORTS_CHANGED,
    SETTINGS_CHANGED,
    SIMS_CHANGED,

    /** Permissions or other local state changed; re-evaluate everything. */
    KICK,
    HELLO_ACK_TIMEOUT,

    /** The phone's contacts changed (debounced), or the user changed the contact-sharing switch's inputs. */
    CONTACTS_CHANGED,
}

sealed interface Directive {
    data object Continue : Directive

    /**
     * End this connection. [fatal] stops reconnecting (credentials revoked); [immediate] skips
     * the backoff delay (the phone itself chose to reconnect).
     */
    data class Close(
        val code: Int,
        val reason: String,
        val fatal: Boolean = false,
        val immediate: Boolean = false,
    ) : Directive
}

data class SessionConfig(val streamId: String, val appVersion: String, val androidSdk: Int)

/**
 * One WebSocket connection's protocol state: hello/hello_ack, outbox pipelining, sync.complete
 * and command traffic. Driven serially by the supervisor, so no locking is needed here.
 */
class PhoneSession(
    private val config: SessionConfig,
    private val store: BridgeStore,
    private val outbox: MessageOutbox,
    private val sync: SyncEngine,
    private val executor: CommandExecutor,
    private val sims: SimInventory,
    private val policy: SendPolicy,
    private val clock: Clock,
    private val serverClock: ServerClock,
    private val status: StatusBoard,
    private val out: FrameSink,
    private val pipelineLimit: Int = PIPELINE_LIMIT,
    private val contacts: ContactsSync? = null,
    private val edits: ContactEditExecutor? = null,
) {
    private var ready = false
    private var ackedThrough = 0L
    private var sentThrough = 0L
    private var helloSending = false
    private var helloBackfillPending = false
    private var helloSims: List<SimInfo> = emptyList()
    private var scanNeeded = false
    private var lastScanAtMs: Long? = null
    private var completeSentFor: Long? = null

    suspend fun start(): Directive {
        helloSims = sims.current()
        helloSending = policy.allowRemoteSending()
        helloBackfillPending = sync.backfillPending()
        val known = store.transaction { unreportedCommandIds(MAX_KNOWN_COMMANDS) }
        val hello = FrameCodec.hello(
            streamId = config.streamId,
            appVersion = config.appVersion,
            androidSdk = config.androidSdk,
            clockMs = clock.wallMs(),
            sendingEnabled = helloSending,
            backfillPending = helloBackfillPending,
            sims = helloSims,
            knownCommands = known,
        )
        return if (out.send(hello)) Directive.Continue else Directive.Close(1011, "send failed")
    }

    suspend fun onFrame(text: String): Directive {
        val frame = try {
            FrameCodec.parse(text)
        } catch (_: ProtocolException) {
            return Directive.Close(1008, "invalid frame")
        }
        return when (frame) {
            is Inbound.HelloAck -> onHelloAck(frame)
            is Inbound.Error -> onError(frame)
            else -> if (!ready) Directive.Close(1008, "frame before hello_ack") else onReadyFrame(frame)
        }
    }

    suspend fun onTick(tick: Tick): Directive {
        if (!ready) {
            return if (tick == Tick.HELLO_ACK_TIMEOUT) Directive.Close(4000, "hello_ack timeout") else Directive.Continue
        }
        return when (tick) {
            Tick.OBSERVER -> {
                sync.tailScan()
                driveSync()
            }
            Tick.RECONCILE -> {
                scanNeeded = true
                contacts?.retryFailed()
                edits?.onSettingsChanged(out)
                driveSync()
            }
            Tick.HOUSEKEEPING -> {
                executor.housekeeping(out)
                edits?.housekeeping(out)
                driveSync()
            }
            Tick.REPORTS_CHANGED -> {
                executor.flushReports(out, force = false)
                driveSync()
            }
            Tick.SETTINGS_CHANGED, Tick.SIMS_CHANGED, Tick.KICK -> {
                if (needsFreshHello()) {
                    Directive.Close(1000, "refresh hello", immediate = true)
                } else {
                    if (tick != Tick.SIMS_CHANGED) contacts?.request()
                    // The edits switch never needs a new hello: contacts.settings updates the gateway.
                    edits?.onSettingsChanged(out)
                    executor.flushReports(out, force = false)
                    edits?.flushResults(out, force = false)
                    driveSync()
                }
            }
            Tick.CONTACTS_CHANGED -> {
                contacts?.request()
                driveSync()
            }
            Tick.HELLO_ACK_TIMEOUT -> Directive.Continue
        }
    }

    private suspend fun onHelloAck(frame: Inbound.HelloAck): Directive {
        if (ready) return Directive.Close(1008, "duplicate hello_ack")
        if (frame.streamId != config.streamId) {
            return Directive.Close(1008, "stream mismatch", fatal = true)
        }
        serverClock.onServerTime(frame.serverTimeMs)
        store.transaction { outbox.onHelloAck(this, frame.ack) }
        ackedThrough = frame.ack
        sentThrough = frame.ack

        val bound = frame.sims.associateBy(AckSim::key)
        val subscriptionToSimId = helloSims
            .mapNotNull { sim -> bound[sim.key]?.let { sim.subscriptionId to it.simId } }
            .toMap()
        val windowStart = frame.windowStartMs ?: (clock.wallMs() - DEFAULT_WINDOW_MS)
        sync.configure(windowStart, subscriptionToSimId)
        sync.adoptWindow(windowStart)
        val rebound = sync.adoptSimBindings()
        executor.onSessionStart(frame.sims)
        contacts?.onHelloAck(frame.contactsDigest, frame.contactEdits)
        edits?.onSessionStart(frame.contactEdits)

        ready = true
        scanNeeded = true
        // A SIM rebind rewinds the backfill after this hello already said backfill_pending=false;
        // reconnect so the gateway shows `backfilling` while history is re-uploaded.
        if (needsFreshHello() || rebound && !helloBackfillPending) {
            return Directive.Close(1000, "refresh hello", immediate = true)
        }
        status.update { it.copy(phase = ConnectionPhase.ONLINE, detail = null, syncComplete = false) }
        executor.onHelloAcked(out)
        if (edits?.onHelloAcked(out) == true) contacts?.request()
        return driveSync()
    }

    private suspend fun onReadyFrame(frame: Inbound): Directive {
        when (frame) {
            is Inbound.Ack -> {
                if (frame.streamId != config.streamId) return Directive.Close(1008, "stream mismatch", fatal = true)
                if (frame.ack > sentThrough) return Directive.Close(1008, "ack beyond sent frames")
                if (frame.ack > ackedThrough) {
                    ackedThrough = frame.ack
                    store.transaction { outbox.retire(this, frame.ack) }
                }
                return driveSync()
            }
            is Inbound.Command -> {
                executor.onCommand(frame, out)
                return driveSync()
            }
            is Inbound.CommandCancel -> {
                executor.onCancel(frame.commandId, out)
                return Directive.Continue
            }
            is Inbound.CommandAck -> {
                executor.onCommandAck(frame, out)
                return driveSync()
            }
            is Inbound.ContactsAck -> {
                contacts?.onAck(frame)
                return driveSync()
            }
            is Inbound.ContactEdit -> {
                // An applied edit is shared at once, not after the contacts observer's debounce.
                if (edits?.onEdit(frame, out) == true) contacts?.request()
                return driveSync()
            }
            is Inbound.ContactEditAck -> {
                edits?.onAck(frame)
                return Directive.Continue
            }
            else -> return Directive.Continue
        }
    }

    private suspend fun onError(frame: Inbound.Error): Directive = when (frame.code) {
        "INVALID_REPORT" -> {
            frame.commandId?.let { executor.onReportRejected(it) }
            frame.editId?.let { edits?.onResultRejected(it) }
            Directive.Continue
        }
        "STREAM_MISMATCH", "DEVICE_REVOKED" -> Directive.Close(1008, frame.code, fatal = true)
        "INVALID_FRAME", "SEQUENCE_GAP" -> Directive.Close(1008, frame.code)
        else -> Directive.Continue
    }

    private suspend fun needsFreshHello(): Boolean {
        if (policy.allowRemoteSending() != helloSending) return true
        fun List<SimInfo>.identity() = map { it.key to it.subscriptionId }.sortedBy { it.first }
        return sims.current().identity() != helloSims.identity()
    }

    private suspend fun driveSync(): Directive {
        val sms = driveSms()
        if (sms !is Directive.Continue) return sms
        driveContacts()
        return Directive.Continue
    }

    /** Contacts come after the SMS stream and wait for it to be acknowledged, so they never delay messages. */
    private suspend fun driveContacts() {
        val contacts = contacts ?: return
        if (contacts.pending() && drained()) contacts.step(out)
    }

    private suspend fun driveSms(): Directive {
        pump()
        if (!sync.backfillDone()) {
            sync.runBackfill()
            pump()
        }
        if (!sync.backfillDone()) return Directive.Continue

        // The gateway only leaves `backfilling` on a hello that says backfill_pending=false.
        if (helloBackfillPending && !sync.backfillPending() && drained()) {
            return Directive.Close(1000, "backfill complete", immediate = true)
        }
        if (scanNeeded) {
            sync.reconcileScan()?.let { lastScanAtMs = it }
            scanNeeded = false
            pump()
        }
        val scanned = lastScanAtMs
        if (!helloBackfillPending && scanned != null && completeSentFor != scanned && drained()) {
            if (out.send(FrameCodec.syncComplete(scanned))) {
                completeSentFor = scanned
                store.transaction { putMeta(MetaKeys.LAST_COMPLETE_AT, clock.wallMs().toString()) }
                status.update { it.copy(syncComplete = true) }
            }
        }
        return Directive.Continue
    }

    private suspend fun drained(): Boolean {
        val last = store.transaction { outbox.lastSeq(this) }
        return ackedThrough >= last
    }

    private suspend fun pump() {
        val room = pipelineLimit - (sentThrough - ackedThrough).toInt()
        if (room <= 0) return
        val rows = store.transaction { outboxAfter(sentThrough, room) }
        for (row in rows) {
            val frame = FrameCodec.upsert(config.streamId, row.seq, row.eventId, row.payload)
            if (!out.send(frame)) return
            sentThrough = row.seq
        }
    }

    companion object {
        const val PIPELINE_LIMIT = 100
        const val MAX_KNOWN_COMMANDS = 200
        const val DEFAULT_WINDOW_MS = 90L * 24 * 60 * 60 * 1000
    }
}
