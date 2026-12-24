package io.github.mrahmadt.handsetbridge.ui

import io.github.mrahmadt.handsetbridge.data.CommandPhase
import io.github.mrahmadt.handsetbridge.data.CommandRow
import io.github.mrahmadt.handsetbridge.data.CommandState
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Test

class FormatTest {
    @Test
    fun recipientsKeepOnlyTheLastDigits() {
        assertEquals("•••• 0100", maskRecipient("+15550100"))
        assertEquals("•••• 01", maskRecipient("55-501"))
        assertEquals("••••", maskRecipient("1234"))
        assertEquals("••••", maskRecipient("SENDER"))
        assertFalse(maskRecipient("+15550100").contains("1555"))
    }

    private fun row(state: String?, phase: String = CommandPhase.FINAL, reason: String? = null) = CommandRow(
        commandId = "cmd-1", deliveryToken = "t", simId = "sim_a", simKey = "key-a", simEpoch = 1,
        recipient = "+15550100", text = "secret body", expiresAtMs = 1, phase = phase,
        state = state, reason = reason, receivedAtMs = 42,
    )

    @Test
    fun activityLabelsFollowTheCommandState() {
        assertEquals("Delivered" to ActivityTone.GOOD, describeSend(row(CommandState.DELIVERED)).let { it.label to it.tone })
        assertEquals("Sent to carrier" to ActivityTone.GOOD, describeSend(row(CommandState.SUBMITTED)).let { it.label to it.tone })
        assertEquals("Outcome unknown" to ActivityTone.PROBLEM, describeSend(row(CommandState.OUTCOME_UNKNOWN)).let { it.label to it.tone })
        assertEquals("Cancelled" to ActivityTone.NEUTRAL, describeSend(row(CommandState.CANCELLED)).let { it.label to it.tone })
        assertEquals("Sending", describeSend(row(null, CommandPhase.ATTEMPTED)).label)
        assertEquals("Waiting", describeSend(row(null, CommandPhase.RECEIVED)).label)
    }

    @Test
    fun failureLabelsExplainTheReasonWithoutExposingTheBodyOrFullNumber() {
        val activity = describeSend(row(CommandState.FAILED, reason = "rate_limited"))

        assertEquals("Failed: hourly limit reached", activity.label)
        assertEquals(ActivityTone.PROBLEM, activity.tone)
        assertEquals("•••• 0100", activity.recipient)
        assertEquals(42L, activity.atMs)
        assertFalse(activity.toString().contains("secret body"))
        assertEquals("Failed: send error:no service", describeSend(row(CommandState.FAILED, reason = "send_error:no_service")).label)
        assertEquals("Failed", describeSend(row(CommandState.FAILED)).label)
    }
}
