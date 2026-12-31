package io.github.mrahmadt.handsetbridge.send

import io.github.mrahmadt.handsetbridge.data.CommandPhase
import io.github.mrahmadt.handsetbridge.data.CommandState
import io.github.mrahmadt.handsetbridge.net.Tick
import io.github.mrahmadt.handsetbridge.protocol.FrameCodec
import io.github.mrahmadt.handsetbridge.protocol.Inbound
import io.github.mrahmadt.handsetbridge.testing.DAY_MS
import io.github.mrahmadt.handsetbridge.testing.FakeSims
import io.github.mrahmadt.handsetbridge.testing.Phone
import io.github.mrahmadt.handsetbridge.testing.SimulatedCrash
import io.github.mrahmadt.handsetbridge.testing.Wire
import io.github.mrahmadt.handsetbridge.testing.suspendTest
import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Test

class CommandExecutorTest {
    // A phone that finished its first backfill, so tests start on a quiet second connection.
    private suspend fun ready(
        serverOffsetMs: Long = 0,
        configure: Phone.() -> Unit = {},
    ): Phone {
        val first = Phone()
        first.connect()
        val phone = first.restart("process-a")
        phone.configure()
        phone.connect(serverTimeMs = phone.clock.wall + serverOffsetMs)
        return phone
    }

    private fun Phone.command(
        id: String = "cmd-1",
        ttlMs: Long = 10 * MINUTE,
        simKey: String = "key-a",
        simEpoch: Long = 1,
        token: String = "t".repeat(64),
    ): String = Wire.command(id, clock.wall + ttlMs, simKey, simEpoch, token = token)

    private fun Phone.reportsFor(id: String = "cmd-1") = reports().filter { it.getString("command_id") == id }
    private fun Phone.types() = sink.frames.map { JSONObject(it).getString("type") }
    private fun JSONObject.state() = getJSONObject("report").getString("state")
    private fun JSONObject.eventId() = getJSONObject("report").getString("event_id")
    private fun JSONObject.notAttempted() = getJSONObject("report").getBoolean("not_attempted")

    private suspend fun Phone.sentOk(index: Int = 0, total: Int = 1, id: String = "cmd-1") =
        callback(id, PartEvent.Sent(index, PartTracker.RESULT_OK, clock.wall), total)

    private suspend fun Phone.callback(id: String, event: PartEvent, total: Int = 1) {
        executor.onPartEvent(id, total, event)
        session.onTick(Tick.REPORTS_CHANGED)
    }

    private suspend fun Phone.receiveButCrashBeforeAnything(frame: String) {
        val inbound = FrameCodec.parse(frame) as Inbound.Command
        store.transaction { ledger.receive(this, inbound, clock.wall) }
    }

    @Test
    fun persistsAcknowledgesThenCommitsTheMarkerBeforeTouchingTheRadio() = suspendTest {
        val phone = ready()
        var atRadio: Triple<String?, Long?, List<String>>? = null
        phone.sender.onRadio = {
            val row = phone.store.command("cmd-1")
            atRadio = Triple(row?.phase, row?.attemptAtMs, phone.types())
        }

        phone.receive(phone.command())

        val (phase, attemptAt, framesSoFar) = atRadio!!
        assertEquals(CommandPhase.ATTEMPTED, phase)
        assertNotNull(attemptAt)
        assertEquals("command.received", framesSoFar.last())
        assertEquals(1, phone.sender.calls.size)
        val call = phone.sender.calls.single()
        assertEquals("cmd-1", call.commandId)
        assertEquals(11, call.subscriptionId)
        assertEquals("+15550100", call.recipient)
        assertEquals(listOf("synthetic text"), call.parts)
        assertEquals(1, phone.store.sendLogCount())
    }

    private data class Rejection(
        val name: String,
        val before: Phone.() -> Unit = {},
        val after: suspend Phone.() -> Unit = {},
        val frame: (Phone.() -> String)? = null,
        val serverOffsetMs: Long = 0,
        val state: String,
        val reason: String,
        val notAttempted: Boolean = false,
    )

    @Test
    fun everyPreAttemptCheckRejectsWithoutTouchingTheRadio() = suspendTest {
        val cases = listOf(
            Rejection("expired", frame = { Wire.command("cmd-1", clock.wall - 1) }, state = "expired", reason = "expired", notAttempted = true),
            Rejection("sending off", before = { policy.sending = false }, state = "failed", reason = "sending_disabled"),
            Rejection(
                "hourly limit",
                before = { policy.limit = 1 },
                after = { receive(command("prior")) },
                state = "failed",
                reason = "rate_limited",
            ),
            Rejection("phone clock jumped", after = { clock.wall += 10 * MINUTE }, state = "failed", reason = "clock_skew"),
            Rejection("gateway clock ahead", serverOffsetMs = 6 * MINUTE, state = "failed", reason = "clock_skew"),
            Rejection("sim key unknown to gateway", frame = { command(simKey = "key-z") }, state = "failed", reason = "sim_unavailable"),
            Rejection("sim epoch changed", frame = { command(simEpoch = 2) }, state = "failed", reason = "sim_epoch_mismatch"),
            Rejection("sim removed locally", after = { sims.sims = listOf(FakeSims.SIM_B) }, state = "failed", reason = "sim_unavailable"),
            Rejection("send permission revoked", after = { permissions.sendSms = false }, state = "failed", reason = "permission_denied"),
            Rejection("unsplittable text", before = { sender.splitInto = { emptyList() } }, state = "failed", reason = "invalid_request"),
            Rejection(
                "too many parts",
                before = { sender.splitInto = { List(21) { "p$it" } } },
                state = "failed",
                reason = "invalid_request",
            ),
        )

        for (case in cases) {
            val phone = ready(case.serverOffsetMs, case.before)
            phone.run { case.after(this) }
            val callsBefore = phone.sender.calls.size

            phone.receive(case.frame?.invoke(phone) ?: phone.command())

            val label = case.name
            assertEquals(label, callsBefore, phone.sender.calls.size)
            val report = phone.reportsFor().single()
            assertEquals(label, case.state, report.state())
            assertEquals(label, case.reason, report.getString("reason"))
            assertEquals(label, case.notAttempted, report.notAttempted())
            val types = phone.types()
            assertTrue(label, types.indexOf("command.received") < types.indexOf("command.report"))
            val row = phone.store.command("cmd-1")!!
            assertEquals(label, CommandPhase.FINAL, row.phase)
            assertEquals(label, "", row.text)
        }
    }

    @Test
    fun aCommandOnAnotherChannelFailsWithoutTouchingTheRadio() = suspendTest {
        val phone = ready()
        val expires = phone.clock.wall + 10 * MINUTE

        // The first is what a gateway built from the WhatsApp branch sends; the second names a real SIM.
        phone.receive(Wire.command("own-line", expires, simKey = "whatsapp", channel = "whatsapp"))
        phone.receive(Wire.command("sms-line", expires, simKey = "key-a", channel = "whatsapp"))

        for (id in listOf("own-line", "sms-line")) {
            val report = phone.reportsFor(id).single()
            assertEquals(id, "failed", report.state())
            assertEquals(id, "sim_unavailable", report.getString("reason"))
            assertFalse(id, report.notAttempted())
        }
        assertTrue(phone.sender.calls.isEmpty())
        phone.receive(phone.command("sms"))
        assertEquals(listOf("sms"), phone.sender.calls.map { it.commandId })

        // A restart forgets the channel; the stored command still has no line to send on.
        val crashed = ready()
        crashed.receiveButCrashBeforeAnything(Wire.command("cmd-1", crashed.clock.wall + 10 * MINUTE, channel = "whatsapp"))
        val after = crashed.restart("process-b")
        after.connect()
        assertEquals("sim_unavailable", after.reportsFor().single().getString("reason"))
        assertTrue(after.sender.calls.isEmpty())
    }

    @Test
    fun theHourlyBudgetIsRollingAndCountsOnlyAttempts() = suspendTest {
        val phone = ready { policy.limit = 2 }

        phone.receive(phone.command("a"))
        phone.receive(phone.command("b"))
        phone.receive(phone.command("c"))
        assertEquals(2, phone.sender.calls.size)
        assertEquals("rate_limited", phone.reportsFor("c").single().getString("reason"))

        phone.clock.advance(HOUR + MINUTE)
        phone.receive(phone.command("d"))

        assertEquals(listOf("a", "b", "d"), phone.sender.calls.map { it.commandId })
    }

    @Test
    fun clockSkewToleranceIsFiveMinutes() = suspendTest {
        val within = ready()
        within.clock.wall += 4 * MINUTE
        within.receive(within.command())
        assertEquals(1, within.sender.calls.size)

        val beyond = ready()
        beyond.clock.wall += 5 * MINUTE + 1
        beyond.receive(beyond.command())
        assertTrue(beyond.sender.calls.isEmpty())
    }

    @Test
    fun expiryUsesServerTimeSoASlowGatewayClockDoesNotExpireValidCommands() = suspendTest {
        val phone = ready(serverOffsetMs = -3 * MINUTE)

        // The phone clock says this expired a minute ago; server time (3 minutes behind) says 2 minutes remain.
        phone.receive(Wire.command("cmd-1", phone.clock.wall - MINUTE))

        assertEquals(1, phone.sender.calls.size)
    }

    @Test
    fun aRedeliveredCommandWithARotatedTokenIsNeverSentTwice() = suspendTest {
        val phone = ready()
        phone.receive(phone.command(token = "a".repeat(64)))
        phone.sentOk()
        val firstReport = phone.reportsFor().single()

        phone.receive(phone.command(token = "b".repeat(64)))

        assertEquals(1, phone.sender.calls.size)
        assertEquals(2, phone.types().count { it == "command.received" })
        assertEquals("b".repeat(64), phone.store.command("cmd-1")!!.deliveryToken)
        phone.clock.advance(31_000)
        phone.session.onTick(Tick.HOUSEKEEPING)
        assertEquals("b".repeat(64), phone.reportsFor().last().getString("delivery_token"))
        assertEquals(firstReport.eventId(), phone.reportsFor().last().eventId())
    }

    @Test
    fun crashAfterPersistIsReevaluatedAndSentExactlyOnce() = suspendTest {
        val before = ready()
        before.receiveButCrashBeforeAnything(before.command())

        val after = before.restart("process-b")
        after.connect()

        val hello = JSONObject(after.sink.frames.first())
        assertEquals("cmd-1", hello.getJSONArray("known_commands").getString(0))
        assertEquals(1, after.sender.calls.size)
        assertEquals(1, after.types().count { it == "command.received" })
        assertEquals(CommandPhase.ATTEMPTED, after.store.command("cmd-1")!!.phase)

        val third = after.restart("process-c")
        third.connect()
        assertEquals("a reconnect must not resend", 1, third.sender.calls.size)
    }

    @Test
    fun crashAfterPersistOfAnExpiredCommandExpiresInsteadOfSending() = suspendTest {
        val before = ready()
        before.receiveButCrashBeforeAnything(before.command(ttlMs = 5 * MINUTE))
        before.clock.advance(6 * MINUTE)

        val after = before.restart("process-b")
        after.connect()

        assertTrue(after.sender.calls.isEmpty())
        val report = after.reportsFor().single()
        assertEquals("expired", report.state())
        assertTrue(report.notAttempted())
    }

    @Test
    fun crashBeforeTheMarkerLeavesTheCommandSafeToRetry() = suspendTest {
        val before = ready()
        before.sender.splitInto = { throw SimulatedCrash("died while splitting") }
        try {
            before.receive(before.command())
            fail("expected the simulated crash")
        } catch (_: SimulatedCrash) {
        }
        assertEquals(CommandPhase.RECEIVED, before.store.command("cmd-1")!!.phase)

        val after = before.restart("process-b")
        after.sender.splitInto = { listOf(it) }
        after.connect()

        assertEquals(1, after.sender.calls.size)
    }

    @Test
    fun crashAfterTheMarkerButBeforeTheRadioReportsOutcomeUnknownAndNeverSends() = suspendTest {
        val before = ready()
        before.sender.onRadio = { throw SimulatedCrash("died before SmsManager") }
        try {
            before.receive(before.command())
            fail("expected the simulated crash")
        } catch (_: SimulatedCrash) {
        }
        assertEquals(CommandPhase.ATTEMPTED, before.store.command("cmd-1")!!.phase)
        before.sender.onRadio = null

        val after = before.restart("process-b")
        after.connect()

        assertTrue("the marker means this command must never be sent again", after.sender.calls.isEmpty())
        val report = after.reportsFor().single()
        assertEquals(CommandState.OUTCOME_UNKNOWN, report.state())
        assertEquals("restart_after_attempt", report.getString("reason"))
        assertFalse(report.notAttempted())
        assertEquals("the attempt still counts against the budget", 1, after.store.sendLogCount())
    }

    @Test
    fun crashAfterTheRadioCallReportsOutcomeUnknownAndNeverResends() = suspendTest {
        val before = ready()
        before.sender.crashAfterRadio = true
        try {
            before.receive(before.command())
            fail("expected the simulated crash")
        } catch (_: SimulatedCrash) {
        }
        assertEquals(1, before.sender.calls.size)

        val after = before.restart("process-b")
        after.connect()

        assertEquals(1, after.sender.calls.size)
        assertEquals(CommandState.OUTCOME_UNKNOWN, after.reportsFor().single().state())
    }

    @Test
    fun crashBetweenMultipartCallbacksThenLateCallbacksRefineWithoutResending() = suspendTest {
        val before = ready()
        before.sender.splitInto = { listOf("part one", "part two", "part three") }
        before.receive(before.command())
        before.sentOk(index = 0, total = 3)
        before.sentOk(index = 1, total = 3)
        assertEquals(null, before.store.command("cmd-1")!!.state)

        val after = before.restart("process-b")
        after.connect()
        val unknown = after.reportsFor().single()
        assertEquals(CommandState.OUTCOME_UNKNOWN, unknown.state())
        assertEquals(2, unknown.getJSONArray("parts").length())

        after.session.onFrame(Wire.commandAck("cmd-1", unknown.eventId(), "outcome-unknown"))
        after.sentOk(index = 2, total = 3)

        val refined = after.reportsFor().last()
        assertEquals(CommandState.SUBMITTED, refined.state())
        assertEquals(3, refined.getJSONArray("parts").length())
        assertEquals(1, after.sender.calls.size)
    }

    @Test
    fun atomicMarkerRollsBackWhenTheProcessDiesInsideTheTransaction() = suspendTest {
        val phone = ready()
        phone.receiveButCrashBeforeAnything(phone.command())

        try {
            phone.store.transaction {
                phone.ledger.commitAttempt(this, "cmd-1", phone.clock.wall, 1)
                throw SimulatedCrash("died mid-transaction")
            }
            fail("expected the simulated crash")
        } catch (_: SimulatedCrash) {
        }

        assertEquals(CommandPhase.RECEIVED, phone.store.command("cmd-1")!!.phase)
        assertEquals(0, phone.store.sendLogCount())
    }

    @Test
    fun cancelBeforeTheCommandArrivesCancelsItOnArrival() = suspendTest {
        val phone = ready()

        phone.receive(Wire.cancel("cmd-1"))
        phone.receive(phone.command())

        assertTrue(phone.sender.calls.isEmpty())
        val report = phone.reportsFor().single()
        assertEquals(CommandState.CANCELLED, report.state())
        assertTrue(report.notAttempted())
    }

    @Test
    fun cancelAfterPersistButBeforeTheMarkerWinsAndSurvivesRestart() = suspendTest {
        val before = ready()
        before.receiveButCrashBeforeAnything(before.command())

        before.receive(Wire.cancel("cmd-1"))
        assertEquals(CommandState.CANCELLED, before.reportsFor().single().state())

        val after = before.restart("process-b")
        after.connect()
        assertTrue(after.sender.calls.isEmpty())
        assertEquals(CommandState.CANCELLED, after.reportsFor().last().state())
    }

    @Test
    fun cancelAfterTheMarkerIsIgnoredAndTheNormalReportFollows() = suspendTest {
        val phone = ready()
        phone.receive(phone.command())

        phone.receive(Wire.cancel("cmd-1"))
        phone.sentOk()

        assertEquals(1, phone.sender.calls.size)
        assertEquals(listOf(CommandState.SUBMITTED), phone.reportsFor().map { it.state() }.distinct())
    }

    @Test
    fun reportsRetryWithTheSameEventIdUntilTheGatewayAcks() = suspendTest {
        val phone = ready()
        phone.receive(phone.command())
        phone.sentOk()
        val first = phone.lastReportFrame()
        val eventId = JSONObject(first).eventId()

        phone.session.onTick(Tick.REPORTS_CHANGED)
        assertEquals("no resend inside the retry interval", 1, phone.reportsFor().size)

        phone.clock.advance(CommandExecutor.REPORT_RETRY_MS + 1)
        phone.session.onTick(Tick.HOUSEKEEPING)
        assertEquals(2, phone.reportsFor().size)
        assertEquals(first, phone.lastReportFrame())

        val reconnected = phone.restart("process-b")
        reconnected.connect()
        assertEquals("a reconnect resends immediately", first, reconnected.lastReportFrame())

        reconnected.receive(Wire.commandAck("cmd-1", eventId, "submitted"))
        reconnected.clock.advance(CommandExecutor.REPORT_RETRY_MS + 1)
        reconnected.session.onTick(Tick.HOUSEKEEPING)
        assertEquals("an acked report is never sent again", 1, reconnected.reportsFor().size)
    }

    private fun Phone.lastReportFrame(): String =
        sink.frames.last { JSONObject(it).getString("type") == "command.report" }

    @Test
    fun deliveredIsReportedOnlyAfterSubmittedIsAcked() = suspendTest {
        val phone = ready()
        phone.receive(phone.command())
        phone.sentOk()
        val submitted = phone.reportsFor().single()

        phone.callback("cmd-1", PartEvent.Delivery(0, true, phone.clock.wall))
        assertEquals(listOf(CommandState.SUBMITTED), phone.reportsFor().map { it.state() }.distinct())

        phone.receive(Wire.commandAck("cmd-1", submitted.eventId(), "submitted"))

        val delivered = phone.reportsFor().last()
        assertEquals(CommandState.DELIVERED, delivered.state())
        assertTrue(delivered.eventId() != submitted.eventId())
        phone.receive(Wire.commandAck("cmd-1", delivered.eventId(), "delivered"))
        phone.clock.advance(HOUR)
        phone.session.onTick(Tick.HOUSEKEEPING)
        assertEquals(2, phone.reportsFor().size)
    }

    @Test
    fun anAckForAnOldEventIdDoesNotClearTheCurrentPendingReport() = suspendTest {
        val phone = ready()
        phone.receive(phone.command())
        phone.sentOk()

        phone.receive(Wire.commandAck("cmd-1", "someone-elses-event", "submitted"))

        assertNotNull(phone.store.command("cmd-1")!!.pendingEventId)
    }

    @Test
    fun theGatewayRejectingAReportStopsItsRetries() = suspendTest {
        val phone = ready()
        phone.receive(phone.command())
        phone.sentOk()

        phone.receive(Wire.error("INVALID_REPORT", commandId = "cmd-1"))
        val next = phone.restart("process-b")
        next.connect()

        assertEquals(1, phone.reportsFor().size)
        assertTrue(next.reportsFor().isEmpty())
        assertTrue(next.store.command("cmd-1")!!.deadLetter)
    }

    @Test
    fun outcomeUnknownEventIdsSurviveRepeatedRestarts() = suspendTest {
        val first = ready()
        first.sender.crashAfterRadio = true
        try {
            first.receive(first.command())
        } catch (_: SimulatedCrash) {
        }

        val second = first.restart("process-b")
        second.connect()
        val third = second.restart("process-c")
        third.connect()

        assertEquals(second.reportsFor().single().toString(), third.reportsFor().single().toString())
        assertEquals(1, third.sender.calls.size)
    }

    @Test
    fun submittedMessagesBecomeOneOutgoingUpsertAndTheTextIsDropped() = suspendTest {
        val phone = ready()
        phone.receive(phone.command())

        phone.sentOk()
        phone.callback("cmd-1", PartEvent.Delivery(0, true, phone.clock.wall))

        val outgoing = phone.upserts().filter { it.getJSONObject("message").getString("direction") == "outgoing" }
        assertEquals(1, outgoing.size)
        val message = outgoing.single().getJSONObject("message")
        assertEquals("+15550100", message.getString("address_original"))
        assertEquals("synthetic text", message.getString("body"))
        assertEquals("sim_a", message.getString("sim_id"))
        assertEquals("ccmd-1", message.getString("message_key"))
        assertEquals("", phone.store.command("cmd-1")!!.text)
    }

    @Test
    fun aCommandIdThatCannotFormAMessageKeyLeavesTheProviderCopyAsTheOnlyUpload() = suspendTest {
        val id = "x".repeat(64)
        val phone = ready()
        phone.receive(phone.command(id))
        phone.sentOk(id = id)
        assertTrue("no frame the gateway would reject", phone.outgoingRows().isEmpty())

        phone.source.add(900, phone.clock.wall, type = 2, address = "+15550100", body = "synthetic text")
        phone.sync.tailScan()

        val outgoing = phone.outgoingRows().single()
        assertEquals("p900:${phone.clock.wall}", outgoing.getString("message_key"))
    }

    private fun Phone.outgoingRows() =
        store.outboxRows().map { JSONObject(it.payload) }.filter { it.getString("direction") == "outgoing" }

    @Test
    fun theProviderCopyOfASentMessageDoesNotDuplicateTheSynthesizedUpload() = suspendTest {
        val phone = ready()
        phone.receive(phone.command())
        phone.sentOk()
        assertEquals(1, phone.outgoingRows().size)

        phone.source.add(900, phone.clock.wall, type = 2, address = "+15550100", body = "synthetic text")
        phone.sync.tailScan()

        assertEquals(1, phone.outgoingRows().size)
        assertEquals(listOf("p900:${phone.clock.wall}"), phone.store.existingSourceKeys(listOf("p900:${phone.clock.wall}")))
    }

    @Test
    fun aProviderRowThatAppearsBeforeTheSentCallbackIsTheOnlyUpload() = suspendTest {
        val phone = ready()
        phone.receive(phone.command())
        phone.source.add(900, phone.clock.wall, type = 2, address = "+15550100", body = "synthetic text")
        phone.sync.tailScan()
        assertEquals(1, phone.outgoingRows().size)

        phone.sentOk()
        phone.callback("cmd-1", PartEvent.Delivery(0, true, phone.clock.wall))

        assertEquals(1, phone.outgoingRows().size)
        assertEquals(CommandState.DELIVERED, phone.store.command("cmd-1")!!.state)
    }

    @Test
    fun aDifferentSentMessageToTheSamePeerIsStillSynced() = suspendTest {
        val phone = ready()
        phone.receive(phone.command())
        phone.sentOk()

        phone.source.add(900, phone.clock.wall, type = 2, address = "+15550100", body = "typed by the user")
        phone.sync.tailScan()

        assertEquals(2, phone.outgoingRows().size)
    }

    @Test
    fun aSimRebindRescanDoesNotDuplicateTheAppSentMessage() = suspendTest {
        val phone = ready()
        phone.receive(phone.command())
        phone.sentOk()
        phone.source.add(900, phone.clock.wall, type = 2, address = "+15550100", body = "synthetic text")
        phone.source.add(901, phone.clock.wall - 1000, address = "+15550100", body = "incoming")
        phone.sync.tailScan()
        assertEquals(1, phone.outgoingRows().size)

        phone.sync.configure(phone.clock.wall - 90 * DAY_MS, mapOf(11 to "sim_z"))
        assertTrue(phone.sync.adoptSimBindings())
        phone.sync.runBackfill()

        assertEquals("the provider copy of the app-sent message stays suppressed", 1, phone.outgoingRows().size)
        val incoming = phone.store.outboxRows().map { JSONObject(it.payload) }.filter { it.getString("direction") == "incoming" }
        assertEquals(listOf("sim_a", "sim_z"), incoming.map { it.getString("sim_id") })
        assertEquals("the re-upload reuses the incoming row's key", 1, incoming.map { it.getString("message_key") }.toSet().size)
    }

    @Test
    fun aProviderRowIsAlwaysUploadedWhenNoSynthesizedUploadExists() = suspendTest {
        val phone = ready()
        phone.receive(phone.command())
        phone.callback("cmd-1", PartEvent.Sent(0, 4, phone.clock.wall))

        phone.source.add(900, phone.clock.wall, type = 2, address = "+15550100", body = "synthetic text")
        phone.sync.tailScan()

        assertEquals(1, phone.outgoingRows().size)
    }

    @Test
    fun aSendErrorCallbackFailsTheCommandAndNeverRetries() = suspendTest {
        val phone = ready()
        phone.receive(phone.command())

        phone.callback("cmd-1", PartEvent.Sent(0, 4, phone.clock.wall))

        val report = phone.reportsFor().single()
        assertEquals(CommandState.FAILED, report.state())
        assertEquals("send_error:no_service", report.getString("reason"))
        phone.clock.advance(HOUR)
        phone.session.onTick(Tick.HOUSEKEEPING)
        assertEquals(1, phone.sender.calls.size)
        assertTrue(phone.upserts().none { it.getJSONObject("message").getString("direction") == "outgoing" })
    }

    @Test
    fun aSynchronousRadioExceptionFailsTheCommandAndNeverRetries() = suspendTest {
        val phone = ready()
        phone.sender.failWith = IllegalStateException("radio refused")

        phone.receive(phone.command())

        val report = phone.reportsFor().single()
        assertEquals(CommandState.FAILED, report.state())
        assertEquals("send_exception:IllegalStateException", report.getString("reason"))
        assertFalse("a thrown exception must not leak the message", report.toString().contains("radio refused"))
        phone.sender.failWith = null
        phone.restart("process-b").connect()
        assertTrue(phone.sender.calls.isEmpty())
    }

    @Test
    fun anAttemptWithoutCallbacksBecomesOutcomeUnknownAfterTenMinutes() = suspendTest {
        val phone = ready()
        phone.receive(phone.command())

        phone.clock.advance(9 * MINUTE)
        phone.session.onTick(Tick.HOUSEKEEPING)
        assertTrue(phone.reportsFor().isEmpty())

        phone.clock.advance(2 * MINUTE)
        phone.session.onTick(Tick.HOUSEKEEPING)

        val report = phone.reportsFor().single()
        assertEquals(CommandState.OUTCOME_UNKNOWN, report.state())
        assertEquals("no_send_callback", report.getString("reason"))
    }

    @Test
    fun housekeepingDropsStaleTextButKeepsTheAttemptRecord() = suspendTest {
        val phone = ready()
        phone.receive(phone.command())
        assertEquals("synthetic text", phone.store.command("cmd-1")!!.text)

        phone.clock.advance(25 * HOUR)
        phone.session.onTick(Tick.HOUSEKEEPING)

        val row = phone.store.command("cmd-1")!!
        assertEquals("", row.text)
        assertEquals(CommandPhase.ATTEMPTED, row.phase)
    }

    @Test
    fun commitAttemptSucceedsOnlyOnce() = suspendTest {
        val phone = ready()
        val missing = phone.store.transaction { phone.ledger.commitAttempt(this, "missing", phone.clock.wall, 1) }
        assertFalse(missing)

        phone.receiveButCrashBeforeAnything(phone.command())
        val first = phone.store.transaction { phone.ledger.commitAttempt(this, "cmd-1", phone.clock.wall, 1) }
        val second = phone.store.transaction { phone.ledger.commitAttempt(this, "cmd-1", phone.clock.wall, 1) }

        assertTrue(first)
        assertFalse(second)
        assertEquals(1, phone.store.sendLogCount())
    }

    private companion object {
        const val MINUTE = 60_000L
        const val HOUR = 60 * MINUTE
    }
}
