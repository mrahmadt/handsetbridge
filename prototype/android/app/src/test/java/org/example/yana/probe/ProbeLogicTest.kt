package org.example.yana.probe

import org.junit.Assert.*
import org.junit.Test

class ProbeLogicTest {
    private val key = ByteArray(32) { it.toByte() }

    @Test fun fingerprintSurvivesRowIdChangeButSeparatesDeviceSimAndUnicode() {
        fun fp(k: ByteArray = key, sim: Int = 1, body: String = "test \u0627\u0644\u0633\u0644\u0627\u0645") =
            ProbeLogic.fingerprint(k, sim, "+447700900000", 123L, 1, body)
        assertEquals(fp(), fp())
        assertNotEquals(fp(), fp(sim = 2))
        assertNotEquals(fp(), fp(k = ByteArray(32) { 7 }))
        assertNotEquals(fp(), fp(body = "test"))
    }

    @Test fun multipartRequiresAllSentAndAllSuccessfulDeliveryReports() {
        assertEquals("attempting", ProbeLogic.outcome(listOf(-1, null), listOf(null, null)))
        assertEquals("submitted", ProbeLogic.outcome(listOf(-1, -1), listOf(0, null)))
        assertEquals("submitted", ProbeLogic.outcome(listOf(-1, -1), listOf(0, 32)))
        assertEquals("delivered", ProbeLogic.outcome(listOf(-1, -1), listOf(0, 0)))
        assertEquals("failed", ProbeLogic.outcome(listOf(-1, 1), listOf(null, null)))
        assertEquals("failed", ProbeLogic.outcome(listOf(-1, -1), listOf(0, 64)))
    }

    @Test fun testSendRejectsShortCodesAndNonInternationalNumbers() {
        assertTrue(ProbeLogic.validateRecipient("+447700900000"))
        assertFalse(ProbeLogic.validateRecipient("12345"))
        assertFalse(ProbeLogic.validateRecipient("+1234"))
        assertFalse(ProbeLogic.validateRecipient("07700900000"))
        assertFalse(ProbeLogic.validateRecipient("+447700900000;1234"))
    }

    @Test fun forwardedReplacedOrReservedReportsDoNotConfirmHandsetDelivery() {
        for (report in listOf(0x01, 0x02, 0x03, 0x1f, 0x80, 0xff)) {
            assertEquals("TP-ST=$report", "submitted",
                ProbeLogic.outcome(listOf(-1, -1), listOf(0x00, report)))
        }
    }
}
