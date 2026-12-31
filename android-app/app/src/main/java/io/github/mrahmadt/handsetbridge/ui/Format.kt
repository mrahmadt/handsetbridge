package io.github.mrahmadt.handsetbridge.ui

import io.github.mrahmadt.handsetbridge.data.CommandPhase
import io.github.mrahmadt.handsetbridge.data.CommandRow
import io.github.mrahmadt.handsetbridge.data.CommandState

/** Keeps only the last digits of a recipient; the dashboard never shows a full number or any body. */
internal fun maskRecipient(address: String): String {
    val digits = address.filter(Char::isDigit)
    val keep = when {
        digits.length >= 8 -> 4
        digits.length >= 5 -> 2
        else -> 0
    }
    return if (keep == 0) "••••" else "•••• ${digits.takeLast(keep)}"
}

enum class ActivityTone { GOOD, PROBLEM, NEUTRAL }

data class SendActivity(
    val commandId: String,
    val recipient: String,
    val label: String,
    val tone: ActivityTone,
    val atMs: Long,
)

internal fun describeSend(row: CommandRow): SendActivity {
    val (label, tone) = when {
        row.state == CommandState.DELIVERED -> "Delivered" to ActivityTone.GOOD
        row.state == CommandState.SUBMITTED -> "Sent to carrier" to ActivityTone.GOOD
        row.state == CommandState.FAILED -> ("Failed" + reasonSuffix(row.reason)) to ActivityTone.PROBLEM
        row.state == CommandState.OUTCOME_UNKNOWN -> "Outcome unknown" to ActivityTone.PROBLEM
        row.state == CommandState.CANCELLED -> "Cancelled" to ActivityTone.NEUTRAL
        row.state == CommandState.EXPIRED -> "Expired" to ActivityTone.NEUTRAL
        row.phase == CommandPhase.ATTEMPTED -> "Sending" to ActivityTone.NEUTRAL
        else -> "Waiting" to ActivityTone.NEUTRAL
    }
    return SendActivity(row.commandId, maskRecipient(row.recipient), label, tone, row.receivedAtMs)
}

private fun reasonSuffix(reason: String?): String = when (reason) {
    null, "" -> ""
    "sending_disabled" -> ": remote sending is off"
    "rate_limited" -> ": hourly limit reached"
    "clock_skew" -> ": phone clock differs from the gateway"
    "sim_unavailable", "sim_epoch_mismatch" -> ": SIM changed"
    "permission_denied" -> ": permission missing"
    "invalid_request" -> ": invalid request"
    else -> ": ${reason.replace('_', ' ')}"
}
