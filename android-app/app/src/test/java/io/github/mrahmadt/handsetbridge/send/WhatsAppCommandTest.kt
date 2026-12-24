package io.github.mrahmadt.handsetbridge.send

import io.github.mrahmadt.handsetbridge.net.Directive
import io.github.mrahmadt.handsetbridge.net.Tick
import io.github.mrahmadt.handsetbridge.testing.Phone
import io.github.mrahmadt.handsetbridge.testing.WhatsAppCall
import io.github.mrahmadt.handsetbridge.testing.Wire
import io.github.mrahmadt.handsetbridge.testing.suspendTest
import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class WhatsAppCommandTest {
    private val chat = "191688800000001@lid"

    private suspend fun ready(configure: Phone.() -> Unit = {}): Phone {
        val phone = Phone()
        phone.policy.whatsApp = true
        phone.policy.whatsAppSending = true
        phone.configure()
        phone.connect(whatsapp = Wire.WHATSAPP_BINDING)
        return phone
    }

    private fun Phone.whatsApp(id: String = "cmd-w", recipient: String = chat, epoch: Long = 1) =
        Wire.whatsAppCommand(id, clock.wall + 10 * 60_000, recipient = recipient, epoch = epoch)

    private fun Phone.reportsFor(id: String) = reports().filter { it.getString("command_id") == id }
    private fun JSONObject.state() = getJSONObject("report").getString("state")

    private suspend fun Phone.outcome(id: String, outcome: WhatsAppOutcome) {
        executor.onWhatsAppOutcome(id, outcome)
        session.onTick(Tick.REPORTS_CHANGED)
    }

    @Test
    fun helloDescribesTheWhatsAppLineOnlyWhileItIsSwitchedOn() = suspendTest {
        val off = Phone()
        off.session.start()
        assertFalse(JSONObject(off.sink.frames.single()).has("whatsapp"))

        val on = Phone()
        on.policy.whatsApp = true
        on.session.start()
        val line = JSONObject(on.sink.frames.single()).getJSONObject("whatsapp")
        assertEquals("whatsapp", line.getString("key"))
        assertFalse(line.getBoolean("sending_enabled"))
    }

    @Test
    fun switchingWhatsAppSendingReconnectsWithAFreshHello() = suspendTest {
        val phone = ready { policy.whatsAppSending = false }
        phone.policy.whatsAppSending = true
        val directive = phone.session.onTick(Tick.SETTINGS_CHANGED)
        assertTrue(directive is Directive.Close && directive.immediate)
    }

    @Test
    fun sendsOnceThroughTheTransportAndUploadsTheSentMessage() = suspendTest {
        val phone = ready()
        phone.receive(phone.whatsApp())

        assertEquals(listOf(WhatsAppCall("cmd-w", chat, "synthetic whatsapp text")), phone.whatsApp.calls)
        assertTrue(phone.sender.calls.isEmpty())
        assertTrue(phone.reportsFor("cmd-w").isEmpty())

        phone.outcome("cmd-w", WhatsAppOutcome.Submitted)
        phone.outcome("cmd-w", WhatsAppOutcome.Delivered)

        assertEquals(listOf("submitted"), phone.reportsFor("cmd-w").map { it.state() })
        val sent = phone.upserts().map { it.getJSONObject("message") }.single { it.getString("message_key") == "ccmd-w" }
        assertEquals("whatsapp", sent.getString("channel"))
        assertEquals("wa_1", sent.getString("sim_id"))
        assertEquals(chat, sent.getString("address_original"))
        assertEquals("outgoing", sent.getString("direction"))
        assertEquals("", phone.store.command("cmd-w")!!.text)
    }

    @Test
    fun anUnconfirmedSendIsReportedOnceAndNeverRetried() = suspendTest {
        val phone = ready()
        phone.receive(phone.whatsApp())
        phone.outcome("cmd-w", WhatsAppOutcome.Unknown("bubble_not_seen"))

        val restarted = phone.restart("process-2")
        restarted.connect(whatsapp = Wire.WHATSAPP_BINDING)
        restarted.receive(restarted.whatsApp())

        assertEquals(1, phone.whatsApp.calls.size)
        val report = restarted.reportsFor("cmd-w").last()
        assertEquals("outcome-unknown", report.state())
        assertEquals("bubble_not_seen", report.getString("reason"))
    }

    private data class Case(val name: String, val reason: String, val setup: suspend Phone.() -> String)

    @Test
    fun everyPreAttemptCheckRejectsWithoutOpeningWhatsApp() = suspendTest {
        val cases = listOf(
            Case("sending off", "sending_disabled") {
                policy.whatsAppSending = false
                whatsApp()
            },
            Case("whatsapp off", "sending_disabled") {
                policy.whatsApp = false
                whatsApp()
            },
            Case("not ready", "accessibility_off") {
                whatsApp.notReady = "accessibility_off"
                whatsApp()
            },
            Case("epoch moved", "sim_epoch_mismatch") { whatsApp(epoch = 2) },
            Case("bad recipient", "invalid_request") { whatsApp(recipient = "Contact A") },
            Case("whatsapp limit", "rate_limited") {
                policy.whatsAppLimit = 1
                receive(whatsApp(id = "prior"))
                whatsApp()
            },
            Case("channel without the whatsapp key", "sim_unavailable") {
                Wire.command("cmd-w", clock.wall + 60_000, simKey = "key-a", channel = "whatsapp")
            },
        )
        for (case in cases) {
            val phone = ready()
            val frame = phone.(case.setup)()
            val before = phone.whatsApp.calls.size
            phone.receive(frame)
            val report = phone.reportsFor("cmd-w").single()
            assertEquals(case.name, "failed", report.state())
            assertEquals(case.name, case.reason, report.getString("reason"))
            assertEquals(case.name, before, phone.whatsApp.calls.size)
            assertTrue(case.name, phone.sender.calls.isEmpty())
        }
    }

    @Test
    fun whatsAppAndSmsHourlyLimitsAreCountedSeparately() = suspendTest {
        val phone = ready {
            policy.limit = 1
            policy.whatsAppLimit = 1
        }
        phone.receive(phone.whatsApp(id = "w1"))
        phone.receive(Wire.command("s1", phone.clock.wall + 60_000))

        assertEquals(1, phone.whatsApp.calls.size)
        assertEquals(1, phone.sender.calls.size)
    }
}
