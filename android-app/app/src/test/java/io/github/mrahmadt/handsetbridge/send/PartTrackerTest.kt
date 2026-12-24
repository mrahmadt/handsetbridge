package io.github.mrahmadt.handsetbridge.send

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test

class PartTrackerTest {
    private fun parts(vararg events: PartEvent): List<PartRecord> =
        events.fold(emptyList()) { acc, event -> PartTracker.apply(acc, event) }

    private fun sent(i: Int, code: Int = PartTracker.RESULT_OK, at: Long = 10) = PartEvent.Sent(i, code, at)
    private fun delivery(i: Int, ok: Boolean, at: Long = 20) = PartEvent.Delivery(i, ok, at)

    @Test
    fun aggregationWaitsForEverySentCallback() {
        assertNull(PartTracker.aggregate(emptyList(), 2))
        assertNull(PartTracker.aggregate(parts(sent(0)), 2))
        assertNull(PartTracker.aggregate(parts(delivery(0, true), delivery(1, true)), 2))
        assertNull(PartTracker.aggregate(parts(sent(0)), 0))
    }

    @Test
    fun allPartsSentWithoutDeliveryReportsIsSubmitted() {
        assertEquals(Aggregate("submitted"), PartTracker.aggregate(parts(sent(0), sent(1)), 2))
    }

    @Test
    fun deliveredNeedsEveryPartConfirmed() {
        assertEquals(Aggregate("submitted"), PartTracker.aggregate(parts(sent(0), sent(1), delivery(0, true)), 2))
        assertEquals(
            Aggregate("delivered"),
            PartTracker.aggregate(parts(sent(0), sent(1), delivery(0, true), delivery(1, true)), 2),
        )
    }

    @Test
    fun aPermanentDeliveryFailureFailsTheCommand() {
        assertEquals(
            Aggregate("failed", "delivery_failed"),
            PartTracker.aggregate(parts(sent(0), sent(1), delivery(1, false)), 2),
        )
    }

    @Test
    fun noPartSentFailsWithTheAndroidErrorName() {
        assertEquals(
            Aggregate("failed", "send_error:no_service"),
            PartTracker.aggregate(parts(sent(0, code = 4)), 1),
        )
        assertEquals(
            Aggregate("failed", "send_error:code_99"),
            PartTracker.aggregate(parts(sent(0, code = 99)), 1),
        )
    }

    @Test
    fun aMixOfSentAndFailedPartsIsAPartialFailure() {
        assertEquals(
            Aggregate("failed", "partial: 1/2 parts sent"),
            PartTracker.aggregate(parts(sent(0), sent(1, code = 1)), 2),
        )
    }

    @Test
    fun theFirstResultPerPartAndKindWins() {
        val first = parts(sent(0, code = 1, at = 5), sent(0, code = PartTracker.RESULT_OK, at = 9), delivery(0, false), delivery(0, true))
        assertEquals(1, first.single().sentCode)
        assertEquals(5L, first.single().sentAtMs)
        assertEquals(false, first.single().deliveredOk)
    }

    @Test
    fun recordsRoundTripThroughJsonAndStaySortedByIndex() {
        val records = parts(sent(2, at = 3), sent(0, at = 1), delivery(0, true, at = 4))
        val restored = PartTracker.parse(PartTracker.serialize(records))

        assertEquals(listOf(0, 2), restored.map { it.index })
        assertEquals(records, restored)
        assertEquals(emptyList<PartRecord>(), PartTracker.parse("[]"))
    }

    @Test
    fun reportPartsDescribeEachPartAndSkipThoseWithoutASentCallback() {
        val records = parts(sent(0, at = 1), sent(1, code = 4, at = 2), delivery(0, true, at = 7), sent(3))
        val report = PartTracker.toReportParts(records, partCount = 3)

        assertEquals(listOf(0, 1), report.map { it.index })
        assertEquals("delivered", report[0].state)
        assertEquals(7L, report[0].atMs)
        assertEquals("failed", report[1].state)
        assertEquals(4, report[1].resultCode)
        assertEquals("sent", PartTracker.toReportParts(parts(sent(0)), 1).single().state)
    }
}
