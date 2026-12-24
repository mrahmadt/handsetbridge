package io.github.mrahmadt.handsetbridge.send

import io.github.mrahmadt.handsetbridge.testing.Phone
import io.github.mrahmadt.handsetbridge.testing.Wire
import io.github.mrahmadt.handsetbridge.testing.suspendTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class SmsReleaseTest {
    @Test
    fun oldSettingsAndServerBindingCannotEnableExperimentalTransport() = suspendTest {
        val phone = Phone()
        phone.policy.whatsApp = true
        phone.policy.whatsAppSending = true
        phone.connect(whatsapp = Wire.WHATSAPP_BINDING)
        assertFalse(phone.sink.ofType("hello").single().has("whatsapp"))

        phone.receive(Wire.whatsAppCommand("experimental", phone.clock.wall + 60_000))
        assertEquals("failed", phone.reports().single().getJSONObject("report").getString("state"))
        assertTrue(phone.whatsApp.calls.isEmpty())
        assertTrue(phone.sender.calls.isEmpty())
        phone.receive(Wire.command("sms", phone.clock.wall + 60_000))
        assertEquals(1, phone.sender.calls.size)
    }
}
