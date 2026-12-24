package io.github.mrahmadt.handsetbridge.protocol

import org.json.JSONArray
import org.json.JSONException
import org.json.JSONObject
import java.time.Instant

/** A SIM as the phone describes it in `hello`. Holds no ICCID, IMSI or phone number. */
data class SimInfo(
    val key: String,
    val slot: Int,
    val subscriptionId: Int,
    val carrier: String,
    val displayName: String,
)

/** The gateway's binding for a SIM key, from `hello_ack`. */
data class AckSim(val key: String, val simId: String, val epoch: Long, val slot: Int)

/** The WhatsApp line as the phone describes it in `hello`; absent when WhatsApp is switched off. */
data class WhatsAppHello(val sendingEnabled: Boolean)

/** Optional WhatsApp fields of an uploaded message. */
data class WhatsAppFields(val chatTitle: String?, val senderName: String?)

class ProtocolException(message: String) : Exception(message)

sealed interface Inbound {
    data class HelloAck(
        val streamId: String,
        val ack: Long,
        val serverTimeMs: Long,
        val windowStartMs: Long?,
        val sims: List<AckSim>,
        val maxSendsPerHour: Int?,
        /** The WhatsApp line binding; null when the hello had no `whatsapp` or the gateway predates it. */
        val whatsapp: AckSim? = null,
    ) : Inbound

    data class Ack(val streamId: String, val ack: Long) : Inbound

    data class Command(
        val commandId: String,
        val deliveryToken: String,
        val simId: String,
        val simKey: String,
        val simEpoch: Long,
        val recipient: String,
        val text: String,
        val expiresAtMs: Long,
        val channel: String = CHANNEL_SMS,
    ) : Inbound {
        override fun toString(): String = "Command(commandId=$commandId, recipient=[REDACTED], text=[REDACTED])"
    }

    data class CommandCancel(val commandId: String) : Inbound
    data class CommandAck(val commandId: String, val eventId: String, val state: String) : Inbound
    data class Error(val code: String, val message: String, val commandId: String?) : Inbound
    data class Unknown(val type: String) : Inbound
}

data class ReportPart(val index: Int, val state: String, val resultCode: Int?, val atMs: Long)

const val CHANNEL_SMS = "sms"
const val CHANNEL_WHATSAPP = "whatsapp"

object FrameCodec {
    const val MAX_FRAME_BYTES = 256 * 1024
    const val MAX_NAME_CODE_POINTS = 128
    const val MAX_BODY_CODE_POINTS = 4096
    const val MAX_ADDRESS_BYTES = 256
    const val MAX_REASON_CHARS = 200
    const val MAX_PARTS = 20

    fun parse(text: String): Inbound {
        val json = try {
            JSONObject(text)
        } catch (_: JSONException) {
            throw ProtocolException("frame is not a JSON object")
        }
        if (json.optInt("v", -1) != 1) throw ProtocolException("unsupported protocol version")
        val type = json.optString("type", "")
        try {
            return when (type) {
                "hello_ack" -> Inbound.HelloAck(
                    streamId = json.getString("stream_id"),
                    ack = json.getLong("ack"),
                    serverTimeMs = Instant.parse(json.getString("server_time")).toEpochMilli(),
                    windowStartMs = json.optString("window_start", "").takeIf { it.isNotEmpty() }
                        ?.let { Instant.parse(it).toEpochMilli() },
                    sims = parseAckSims(json.optJSONArray("sims")),
                    maxSendsPerHour = json.optJSONObject("limits")?.optInt("max_sends_per_hour")
                        ?.takeIf { it > 0 },
                    whatsapp = json.optJSONObject("whatsapp")?.let { parseAckSim(it) },
                )
                "ack" -> Inbound.Ack(json.getString("stream_id"), json.getLong("ack"))
                "command" -> Inbound.Command(
                    commandId = json.getString("command_id"),
                    deliveryToken = json.getString("delivery_token"),
                    simId = json.optString("sim_id", ""),
                    simKey = json.optString("sim_key", ""),
                    simEpoch = json.optLong("sim_epoch", -1),
                    recipient = json.getString("recipient"),
                    text = json.getString("text"),
                    expiresAtMs = Instant.parse(json.getString("expires_at")).toEpochMilli(),
                    channel = json.optString("channel", "").ifEmpty { CHANNEL_SMS },
                )
                "command.cancel" -> Inbound.CommandCancel(json.getString("command_id"))
                "command.ack" -> Inbound.CommandAck(
                    json.getString("command_id"),
                    json.getString("event_id"),
                    json.optString("state", ""),
                )
                "error" -> Inbound.Error(
                    json.optString("code", ""),
                    json.optString("message", ""),
                    json.optString("command_id", "").takeIf { it.isNotEmpty() },
                )
                else -> Inbound.Unknown(type)
            }
        } catch (error: JSONException) {
            throw ProtocolException("malformed $type frame")
        } catch (error: java.time.DateTimeException) {
            throw ProtocolException("malformed timestamp in $type frame")
        }
    }

    private fun parseAckSims(array: JSONArray?): List<AckSim> {
        if (array == null) return emptyList()
        return (0 until array.length()).map { index -> parseAckSim(array.getJSONObject(index)) }
    }

    private fun parseAckSim(sim: JSONObject) = AckSim(
        key = sim.getString("key"),
        simId = sim.getString("sim_id"),
        epoch = sim.getLong("epoch"),
        slot = sim.optInt("slot", -1),
    )

    fun hello(
        streamId: String,
        appVersion: String,
        androidSdk: Int,
        clockMs: Long,
        sendingEnabled: Boolean,
        backfillPending: Boolean,
        sims: List<SimInfo>,
        knownCommands: List<String>,
        whatsapp: WhatsAppHello? = null,
    ): String {
        val simArray = JSONArray()
        sims.forEach { sim ->
            simArray.put(
                JSONObject()
                    .put("key", sim.key)
                    .put("slot", sim.slot)
                    .put("subscription_id", sim.subscriptionId)
                    .put("carrier", sim.carrier)
                    .put("display_name", sim.displayName),
            )
        }
        val json = JSONObject()
            .put("v", 1)
            .put("type", "hello")
            .put("stream_id", streamId)
            .put("app_version", appVersion)
            .put("android_sdk", androidSdk)
            .put("clock", iso(clockMs))
            .put("sending_enabled", sendingEnabled)
            .put("backfill_pending", backfillPending)
            .put("sims", simArray)
            .put("known_commands", JSONArray(knownCommands))
        if (whatsapp != null) {
            json.put("whatsapp", JSONObject().put("key", WHATSAPP_KEY).put("sending_enabled", whatsapp.sendingEnabled))
        }
        return json.toString()
    }

    /** The fixed line key of WhatsApp in `hello`, `hello_ack` and `command.sim_key`. */
    const val WHATSAPP_KEY = "whatsapp"

    const val MAX_MESSAGE_KEY_LENGTH = 64

    /** `message_key` grammar from the protocol: 1-64 characters of `[A-Za-z0-9:._-]`. */
    fun isValidMessageKey(key: String): Boolean =
        key.length in 1..MAX_MESSAGE_KEY_LENGTH && key.all { it in 'a'..'z' || it in 'A'..'Z' || it in '0'..'9' || it in ":._-" }

    /**
     * The `message` object; serialized once per outbox row and replayed verbatim. Returns null for
     * an invalid [messageKey]: the gateway closes the socket (1008) on such a frame, and the
     * rejected row would be replayed forever. Fields are written by hand so `message_key` always
     * comes first, as in the protocol example.
     */
    fun messagePayload(
        messageKey: String,
        simId: String,
        address: String,
        direction: String,
        occurredAtMs: Long,
        read: Boolean,
        body: String,
        whatsapp: WhatsAppFields? = null,
    ): String? {
        if (!isValidMessageKey(messageKey)) return null
        return buildString {
            append("{\"message_key\":").append(JSONObject.quote(messageKey))
            append(",\"sim_id\":").append(JSONObject.quote(simId))
            append(",\"address_original\":").append(JSONObject.quote(address))
            append(",\"direction\":").append(JSONObject.quote(direction))
            append(",\"occurred_at\":").append(JSONObject.quote(iso(occurredAtMs)))
            append(",\"read\":").append(read)
            append(",\"body\":").append(JSONObject.quote(body))
            if (whatsapp != null) {
                append(",\"channel\":").append(JSONObject.quote(CHANNEL_WHATSAPP))
                whatsapp.chatTitle?.let(::sanitizeName)?.let { append(",\"chat_title\":").append(JSONObject.quote(it)) }
                whatsapp.senderName?.let(::sanitizeName)?.let { append(",\"sender_name\":").append(JSONObject.quote(it)) }
            }
            append('}')
        }
    }

    fun hasMessageKey(payload: String): Boolean = payload.startsWith(MESSAGE_KEY_PREFIX)

    /** Prefixes an outbox payload written before `message_key` existed; null when it already has one. */
    fun withMessageKey(payload: String, messageKey: String): String? {
        if (hasMessageKey(payload) || !payload.startsWith("{\"") || !isValidMessageKey(messageKey)) return null
        return "$MESSAGE_KEY_PREFIX${JSONObject.quote(messageKey)},${payload.substring(1)}"
    }

    private const val MESSAGE_KEY_PREFIX = "{\"message_key\":"

    fun upsert(streamId: String, seq: Long, eventId: String, messagePayload: String): String =
        """{"v":1,"type":"message.upsert","stream_id":"$streamId","seq":$seq,"event_id":"$eventId","message":$messagePayload}"""

    fun syncComplete(scannedThroughMs: Long): String =
        JSONObject().put("v", 1).put("type", "sync.complete").put("scanned_through", iso(scannedThroughMs)).toString()

    fun commandReceived(commandId: String): String =
        JSONObject().put("v", 1).put("type", "command.received").put("command_id", commandId).toString()

    fun commandReport(
        commandId: String,
        deliveryToken: String,
        eventId: String,
        state: String,
        notAttempted: Boolean,
        reason: String?,
        parts: List<ReportPart>,
    ): String {
        val json = JSONObject()
            .put("v", 1)
            .put("type", "command.report")
            .put("command_id", commandId)
            .put("delivery_token", deliveryToken)
            .put(
                "report",
                JSONObject().put("event_id", eventId).put("state", state).put("not_attempted", notAttempted),
            )
        if (!reason.isNullOrEmpty()) json.put("reason", reason.take(MAX_REASON_CHARS))
        if (parts.isNotEmpty()) {
            val array = JSONArray()
            parts.take(MAX_PARTS).forEach { part ->
                val entry = JSONObject().put("index", part.index).put("state", part.state)
                if (part.resultCode != null) entry.put("result_code", part.resultCode)
                entry.put("at", iso(part.atMs))
                array.put(entry)
            }
            json.put("parts", array)
        }
        return json.toString()
    }

    fun iso(epochMs: Long): String = Instant.ofEpochMilli(epochMs).toString()

    /** Replaces lone surrogates and truncates to the gateway's limit without splitting a code point. */
    fun sanitizeBody(body: String): String {
        val cleaned = replaceLoneSurrogates(body)
        val codePoints = cleaned.codePointCount(0, cleaned.length)
        if (codePoints <= MAX_BODY_CODE_POINTS) return cleaned
        return cleaned.substring(0, cleaned.offsetByCodePoints(0, MAX_BODY_CODE_POINTS))
    }

    /** Display names: lone surrogates replaced, trimmed, at most [MAX_NAME_CODE_POINTS]; null when blank. */
    fun sanitizeName(name: String): String? {
        val cleaned = replaceLoneSurrogates(name).trim()
        if (cleaned.isEmpty()) return null
        if (cleaned.codePointCount(0, cleaned.length) <= MAX_NAME_CODE_POINTS) return cleaned
        return cleaned.substring(0, cleaned.offsetByCodePoints(0, MAX_NAME_CODE_POINTS))
    }

    fun replaceLoneSurrogates(value: String): String {
        var needsFix = false
        var index = 0
        while (index < value.length) {
            val ch = value[index]
            if (Character.isHighSurrogate(ch) && index + 1 < value.length && Character.isLowSurrogate(value[index + 1])) {
                index += 2
                continue
            }
            if (Character.isSurrogate(ch)) {
                needsFix = true
                break
            }
            index++
        }
        if (!needsFix) return value
        val out = StringBuilder(value.length)
        index = 0
        while (index < value.length) {
            val ch = value[index]
            when {
                Character.isHighSurrogate(ch) && index + 1 < value.length && Character.isLowSurrogate(value[index + 1]) -> {
                    out.append(ch).append(value[index + 1])
                    index += 2
                }
                Character.isSurrogate(ch) -> {
                    out.append('\uFFFD')
                    index++
                }
                else -> {
                    out.append(ch)
                    index++
                }
            }
        }
        return out.toString()
    }

    fun addressFits(address: String): Boolean =
        address.isNotBlank() && address.toByteArray(Charsets.UTF_8).size <= MAX_ADDRESS_BYTES
}
