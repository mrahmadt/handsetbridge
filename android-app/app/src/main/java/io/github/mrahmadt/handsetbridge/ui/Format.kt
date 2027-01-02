package io.github.mrahmadt.handsetbridge.ui

import io.github.mrahmadt.handsetbridge.data.CommandPhase
import io.github.mrahmadt.handsetbridge.data.CommandRow
import io.github.mrahmadt.handsetbridge.data.CommandState
import io.github.mrahmadt.handsetbridge.data.ContactEditRow
import io.github.mrahmadt.handsetbridge.data.EditPhase
import io.github.mrahmadt.handsetbridge.data.EditState
import io.github.mrahmadt.handsetbridge.edits.ContactAccount
import io.github.mrahmadt.handsetbridge.edits.EditReasons
import io.github.mrahmadt.handsetbridge.protocol.ContactEditRequest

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

data class ContactEditActivity(
    val editId: String,
    val client: String,
    val title: String,
    val summary: String,
    val label: String,
    val tone: ActivityTone,
    val atMs: Long,
)

/** One row of "Recent contact edits". Rows hold names and change counts only, never a number or email. */
internal fun describeContactEdit(row: ContactEditRow): ContactEditActivity {
    val create = row.kind == ContactEditRequest.KIND_CREATE
    val name = row.contactName.ifBlank { if (create) "a new contact" else "a contact" }
    val title = when {
        row.state == EditState.APPLIED -> (if (create) "Created " else "Updated ") + name
        create -> "Create $name"
        else -> "Update $name"
    }
    var (label, tone) = when (row.state) {
        EditState.APPLIED -> "Applied" to ActivityTone.GOOD
        EditState.FAILED -> ("Failed" + editReasonSuffix(row.reason)) to ActivityTone.PROBLEM
        EditState.EXPIRED -> "Expired before it reached the phone" to ActivityTone.NEUTRAL
        EditState.OUTCOME_UNKNOWN -> "Outcome unknown: check the contact" to ActivityTone.PROBLEM
        else -> (if (row.phase == EditPhase.ATTEMPTED) "Applying" else "Waiting") to ActivityTone.NEUTRAL
    }
    if (row.deadLetter) {
        label += ". The gateway did not accept the result"
        tone = ActivityTone.PROBLEM
    }
    return ContactEditActivity(row.editId, row.clientName, title, row.summary, label, tone, row.receivedAtMs)
}

private fun editReasonSuffix(reason: String): String = when (EditReasons.codeOf(reason)) {
    "" -> ""
    EditReasons.EDITS_DISABLED -> ": contact edits are off"
    EditReasons.PERMISSION_DENIED -> ": permission missing"
    EditReasons.NOT_FOUND -> ": contact not found"
    EditReasons.CONFLICT -> ": the contact changed on the phone"
    EditReasons.READ_ONLY -> ": that part of the contact cannot be changed"
    EditReasons.INVALID -> ": invalid edit"
    else -> ": ${EditReasons.codeOf(reason).replace('_', ' ')}"
}

/** "This phone only", or the account's name (a Google account shows its email address). */
internal fun accountLabel(account: ContactAccount): String = when {
    account.local -> "This phone only"
    !account.name.isNullOrBlank() -> account.name
    else -> account.type ?: "Unknown account"
}
