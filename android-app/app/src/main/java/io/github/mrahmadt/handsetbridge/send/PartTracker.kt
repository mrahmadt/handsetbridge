package io.github.mrahmadt.handsetbridge.send

import io.github.mrahmadt.handsetbridge.protocol.ReportPart
import org.json.JSONArray
import org.json.JSONObject

/** Per-part Android callback results, persisted as JSON on the command row. */
data class PartRecord(
    val index: Int,
    val sentCode: Int? = null,
    val sentAtMs: Long? = null,
    val deliveredOk: Boolean? = null,
    val deliveredAtMs: Long? = null,
)

sealed interface PartEvent {
    val index: Int
    val atMs: Long

    /** `resultCode` is `Activity.RESULT_OK` (-1) or an `SmsManager.RESULT_ERROR_*` value. */
    data class Sent(override val index: Int, val resultCode: Int, override val atMs: Long) : PartEvent

    /** `ok` is false only for a permanent delivery failure; transient statuses are not events. */
    data class Delivery(override val index: Int, val ok: Boolean, override val atMs: Long) : PartEvent
}

data class Aggregate(val state: String, val reason: String? = null)

object PartTracker {
    const val RESULT_OK = -1

    fun parse(json: String): List<PartRecord> {
        val array = JSONArray(json)
        return (0 until array.length()).map { i ->
            val o = array.getJSONObject(i)
            PartRecord(
                index = o.getInt("i"),
                sentCode = if (o.has("sc")) o.getInt("sc") else null,
                sentAtMs = if (o.has("sa")) o.getLong("sa") else null,
                deliveredOk = if (o.has("dv")) o.getBoolean("dv") else null,
                deliveredAtMs = if (o.has("da")) o.getLong("da") else null,
            )
        }
    }

    fun serialize(parts: List<PartRecord>): String {
        val array = JSONArray()
        parts.forEach { p ->
            val o = JSONObject().put("i", p.index)
            p.sentCode?.let { o.put("sc", it) }
            p.sentAtMs?.let { o.put("sa", it) }
            p.deliveredOk?.let { o.put("dv", it) }
            p.deliveredAtMs?.let { o.put("da", it) }
            array.put(o)
        }
        return array.toString()
    }

    /** First result per part and kind wins: callbacks can be redelivered but never change history. */
    fun apply(parts: List<PartRecord>, event: PartEvent): List<PartRecord> {
        val byIndex = parts.associateBy { it.index }.toMutableMap()
        val current = byIndex[event.index] ?: PartRecord(event.index)
        byIndex[event.index] = when (event) {
            is PartEvent.Sent ->
                if (current.sentCode != null) current else current.copy(sentCode = event.resultCode, sentAtMs = event.atMs)
            is PartEvent.Delivery ->
                if (current.deliveredOk != null) current else current.copy(deliveredOk = event.ok, deliveredAtMs = event.atMs)
        }
        return byIndex.values.sortedBy { it.index }
    }

    /** Maps Android callbacks to a command state; null while sent-callbacks are still outstanding. */
    fun aggregate(parts: List<PartRecord>, partCount: Int): Aggregate? {
        if (partCount <= 0) return null
        val sent = parts.filter { it.index in 0 until partCount && it.sentCode != null }
        if (sent.size < partCount) return null
        val ok = sent.count { it.sentCode == RESULT_OK }
        if (ok == 0) {
            val code = sent.first().sentCode ?: 0
            return Aggregate("failed", "send_error:${errorName(code)}")
        }
        if (ok < partCount) return Aggregate("failed", "partial: $ok/$partCount parts sent")
        if (sent.any { it.deliveredOk == false }) return Aggregate("failed", "delivery_failed")
        if (sent.all { it.deliveredOk == true }) return Aggregate("delivered")
        return Aggregate("submitted")
    }

    fun toReportParts(parts: List<PartRecord>, partCount: Int): List<ReportPart> =
        parts.filter { it.index in 0 until partCount }.mapNotNull { p ->
            val sentCode = p.sentCode ?: return@mapNotNull null
            val at = maxOf(p.sentAtMs ?: 0L, p.deliveredAtMs ?: 0L)
            val state = when {
                sentCode != RESULT_OK || p.deliveredOk == false -> "failed"
                p.deliveredOk == true -> "delivered"
                else -> "sent"
            }
            ReportPart(p.index, state, sentCode, at)
        }

    fun errorName(code: Int): String = when (code) {
        1 -> "generic_failure"
        2 -> "radio_off"
        3 -> "null_pdu"
        4 -> "no_service"
        5 -> "limit_exceeded"
        6 -> "fdn_check_failure"
        7 -> "short_code_not_allowed"
        8 -> "short_code_never_allowed"
        else -> "code_$code"
    }
}
