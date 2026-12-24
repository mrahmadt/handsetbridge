package io.github.mrahmadt.handsetbridge.testing

import io.github.mrahmadt.handsetbridge.net.Directive
import io.github.mrahmadt.handsetbridge.net.PhoneSession
import io.github.mrahmadt.handsetbridge.net.ServerClock
import io.github.mrahmadt.handsetbridge.net.SessionConfig
import io.github.mrahmadt.handsetbridge.net.StatusBoard
import io.github.mrahmadt.handsetbridge.protocol.AckSim
import io.github.mrahmadt.handsetbridge.protocol.FrameCodec
import io.github.mrahmadt.handsetbridge.send.CommandExecutor
import io.github.mrahmadt.handsetbridge.send.CommandLedger
import io.github.mrahmadt.handsetbridge.sync.MessageOutbox
import io.github.mrahmadt.handsetbridge.sync.SyncEngine
import io.github.mrahmadt.handsetbridge.whatsapp.WhatsAppCapture
import org.json.JSONArray
import org.json.JSONObject

const val STREAM_ID = "123e4567-e89b-42d3-a456-426614174000"
const val DAY_MS = 24L * 60 * 60 * 1000

/** Frames the gateway would send, built the way `docs/phase-2/protocol.md` specifies them. */
object Wire {
    val SIM_A_BINDING = AckSim(key = "key-a", simId = "sim_a", epoch = 1, slot = 0)
    val WHATSAPP_BINDING = AckSim(key = "whatsapp", simId = "wa_1", epoch = 1, slot = -1)

    fun helloAck(
        ack: Long = 0,
        serverTimeMs: Long,
        windowStartMs: Long? = null,
        sims: List<AckSim> = listOf(SIM_A_BINDING),
        streamId: String = STREAM_ID,
        whatsapp: AckSim? = null,
    ): String {
        val json = JSONObject()
            .put("v", 1).put("type", "hello_ack").put("stream_id", streamId).put("ack", ack)
            .put("server_time", FrameCodec.iso(serverTimeMs))
            .put("limits", JSONObject().put("max_sends_per_hour", 60))
        if (windowStartMs != null) json.put("window_start", FrameCodec.iso(windowStartMs))
        val array = JSONArray()
        sims.forEach {
            array.put(JSONObject().put("key", it.key).put("sim_id", it.simId).put("epoch", it.epoch).put("slot", it.slot))
        }
        if (whatsapp != null) {
            json.put("whatsapp", JSONObject().put("key", whatsapp.key).put("sim_id", whatsapp.simId).put("epoch", whatsapp.epoch))
        }
        return json.put("sims", array).toString()
    }

    fun ack(ack: Long, streamId: String = STREAM_ID): String =
        JSONObject().put("v", 1).put("type", "ack").put("stream_id", streamId).put("ack", ack).toString()

    fun command(
        id: String,
        expiresAtMs: Long,
        simKey: String = "key-a",
        simEpoch: Long = 1,
        recipient: String = "+15550100",
        text: String = "synthetic text",
        token: String = "t".repeat(64),
        channel: String? = null,
        simId: String = "sim_a",
    ): String {
        val json = JSONObject()
            .put("v", 1).put("type", "command").put("command_id", id).put("delivery_token", token)
            .put("sim_id", simId).put("sim_key", simKey).put("sim_epoch", simEpoch)
            .put("recipient", recipient).put("text", text).put("expires_at", FrameCodec.iso(expiresAtMs))
        if (channel != null) json.put("channel", channel)
        return json.toString()
    }

    fun whatsAppCommand(
        id: String,
        expiresAtMs: Long,
        recipient: String = "191688800000001@lid",
        text: String = "synthetic whatsapp text",
        epoch: Long = 1,
    ): String = command(id, expiresAtMs, "whatsapp", epoch, recipient, text, channel = "whatsapp", simId = "wa_1")

    fun cancel(id: String): String =
        JSONObject().put("v", 1).put("type", "command.cancel").put("command_id", id).toString()

    fun commandAck(id: String, eventId: String, state: String): String =
        JSONObject().put("v", 1).put("type", "command.ack").put("command_id", id)
            .put("event_id", eventId).put("state", state).toString()

    fun error(code: String, commandId: String? = null): String {
        val json = JSONObject().put("v", 1).put("type", "error").put("code", code).put("message", "synthetic")
        if (commandId != null) json.put("command_id", commandId)
        return json.toString()
    }
}

/**
 * A whole phone-side protocol stack over in-memory fakes. [restart] builds a second instance on
 * the same store, which is how a process death is simulated: durable state survives, every
 * in-memory object is new, and the process id changes.
 */
class Phone(
    val store: InMemoryStore = InMemoryStore(),
    val clock: FakeClock = FakeClock(),
    val source: FakeSmsSource = FakeSmsSource(),
    val sims: FakeSims = FakeSims(),
    val policy: FakePolicy = FakePolicy(),
    val permissions: FakePermissions = FakePermissions(),
    val sender: FakeSmsSender = FakeSmsSender(),
    val whatsApp: FakeWhatsAppTransport = FakeWhatsAppTransport(),
    val ids: SequentialIds = SequentialIds(),
    val processId: String = "process-1",
    private val pageSize: Int = 200,
    private val maxPendingRows: Int = 400,
    private val pipelineLimit: Int = PhoneSession.PIPELINE_LIMIT,
) {
    val serverClock = ServerClock(clock)
    val status = StatusBoard()
    val outbox = MessageOutbox(ids::next)
    val sync = SyncEngine(store, outbox, source, clock, pageSize, maxPendingRows)
    val ledger = CommandLedger(outbox, processId, ids::next)
    val executor = CommandExecutor(store, ledger, sender, sims, policy, permissions, clock, serverClock, whatsApp)
    val capture = WhatsAppCapture(store, outbox)
    val sink = RecordingSink()
    val session = PhoneSession(
        SessionConfig(STREAM_ID, "0.2.0-test", 37),
        store, outbox, sync, executor, sims, policy, clock, serverClock, status, sink, pipelineLimit, capture,
    )

    fun restart(processId: String): Phone = Phone(
        store, clock, source, sims, policy, permissions, sender, whatsApp, ids, processId, pageSize, maxPendingRows, pipelineLimit,
    )

    /** Sends `hello` and feeds the matching `hello_ack`; returns the directive for the ack. */
    suspend fun connect(
        ack: Long = 0,
        windowStartMs: Long? = clock.wall - 90 * DAY_MS,
        serverTimeMs: Long = clock.wall,
        bindings: List<AckSim> = listOf(Wire.SIM_A_BINDING),
        whatsapp: AckSim? = null,
    ): Directive {
        session.start()
        return session.onFrame(Wire.helloAck(ack, serverTimeMs, windowStartMs, bindings, whatsapp = whatsapp))
    }

    suspend fun receive(frame: String): Directive = session.onFrame(frame)

    fun upserts(): List<JSONObject> = sink.ofType("message.upsert")
    fun reports(): List<JSONObject> = sink.ofType("command.report")

    /** Raw frame text of every `message.upsert`, for byte-identity checks across connections. */
    fun upsertFrames(): List<String> = sink.frames.filter { JSONObject(it).optString("type") == "message.upsert" }
}
