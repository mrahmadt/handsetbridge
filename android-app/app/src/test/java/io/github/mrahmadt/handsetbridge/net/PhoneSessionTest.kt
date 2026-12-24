package io.github.mrahmadt.handsetbridge.net

import io.github.mrahmadt.handsetbridge.data.CommandPhase
import io.github.mrahmadt.handsetbridge.protocol.AckSim
import io.github.mrahmadt.handsetbridge.protocol.FrameCodec
import io.github.mrahmadt.handsetbridge.testing.DAY_MS
import io.github.mrahmadt.handsetbridge.testing.FakeSims
import io.github.mrahmadt.handsetbridge.testing.Phone
import io.github.mrahmadt.handsetbridge.testing.Wire
import io.github.mrahmadt.handsetbridge.testing.suspendTest
import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class PhoneSessionTest {
    private fun Phone.types() = sink.frames.map { JSONObject(it).getString("type") }

    private fun Phone.withMessages(count: Int): Phone = apply {
        (1..count).forEach { source.add(it.toLong(), clock.wall - it * 1000L) }
    }

    private fun assertClose(directive: Directive, code: Int, fatal: Boolean = false, immediate: Boolean = false) {
        assertTrue("expected Close but was $directive", directive is Directive.Close)
        directive as Directive.Close
        assertEquals(code, directive.code)
        assertEquals("fatal", fatal, directive.fatal)
        assertEquals("immediate", immediate, directive.immediate)
    }

    @Test
    fun helloIsTheFirstAndOnlyFrameUntilHelloAckArrives() = suspendTest {
        val phone = Phone().withMessages(3)

        phone.session.start()

        assertEquals(listOf("hello"), phone.types())
        val hello = JSONObject(phone.sink.frames.single())
        assertTrue(hello.getBoolean("backfill_pending"))
        assertEquals(1, hello.getJSONArray("sims").length())
    }

    @Test
    fun helloReportsTheSendingSwitchLive() = suspendTest {
        val off = Phone().also { it.policy.sending = false }
        off.session.start()
        val on = Phone().also { it.policy.sending = true }
        on.session.start()

        assertFalse(JSONObject(off.sink.frames.single()).getBoolean("sending_enabled"))
        assertTrue(JSONObject(on.sink.frames.single()).getBoolean("sending_enabled"))
    }

    @Test
    fun anyFrameBeforeHelloAckClosesTheConnection() = suspendTest {
        val phone = Phone()
        phone.session.start()

        assertClose(phone.receive(Wire.ack(1)), 1008)
        assertClose(phone.receive(Wire.command("c1", phone.clock.wall + 60_000)), 1008)
        assertEquals(listOf("hello"), phone.types())
    }

    @Test
    fun helloAckTimeoutClosesOnlyWhileWaiting() = suspendTest {
        val waiting = Phone()
        waiting.session.start()
        assertClose(waiting.session.onTick(Tick.HELLO_ACK_TIMEOUT), 4000)

        val ready = Phone()
        ready.connect()
        assertEquals(Directive.Continue, ready.session.onTick(Tick.HELLO_ACK_TIMEOUT))
    }

    @Test
    fun malformedFramesAndDuplicateHelloAckClose() = suspendTest {
        val phone = Phone()
        phone.connect()

        assertClose(phone.receive("not json"), 1008)
        assertClose(phone.receive(Wire.helloAck(0, phone.clock.wall)), 1008)
    }

    @Test
    fun pipelinesAtMostOneHundredUnackedFramesAndRetiresOnAck() = suspendTest {
        val phone = Phone().withMessages(250)

        phone.connect(ack = 0)
        assertEquals((1L..100L).toList(), phone.upserts().map { it.getLong("seq") })

        phone.receive(Wire.ack(50))
        assertEquals(150, phone.upserts().size)
        assertEquals(51L, phone.store.outboxRows().first().seq)
        assertTrue(phone.upserts().last().getLong("seq") - 50 <= 100)

        phone.receive(Wire.ack(150))
        assertEquals((1L..250L).toList(), phone.upserts().map { it.getLong("seq") })
        assertTrue(phone.types().none { it == "sync.complete" })
    }

    @Test
    fun firstBackfillThatStartedPendingEndsWithAnImmediateReconnectThenSyncComplete() = suspendTest {
        val first = Phone().withMessages(5)
        first.connect(ack = 0)

        val directive = first.receive(Wire.ack(5))

        assertClose(directive, 1000, immediate = true)
        assertTrue(first.types().none { it == "sync.complete" })

        val second = first.restart("process-1")
        second.connect(ack = 5)
        val hello = JSONObject(second.sink.frames.first())
        assertFalse(hello.getBoolean("backfill_pending"))
        val complete = second.sink.ofType("sync.complete").single()
        assertEquals(FrameCodec.iso(second.clock.wall), complete.getString("scanned_through"))
        assertTrue(second.status.status.value.syncComplete)
    }

    @Test
    fun syncCompleteWaitsUntilEverythingEnqueuedIsAcked() = suspendTest {
        val first = Phone().withMessages(5)
        first.connect(ack = 0)
        first.receive(Wire.ack(5))
        val second = first.restart("process-1")
        second.source.add(999, second.clock.wall - 10)

        second.connect(ack = 5)
        assertEquals(listOf(6L), second.upserts().map { it.getLong("seq") })
        assertTrue(second.sink.ofType("sync.complete").isEmpty())

        second.receive(Wire.ack(6))
        assertEquals(1, second.sink.ofType("sync.complete").size)

        second.receive(Wire.ack(6))
        assertEquals("a repeated ack must not repeat sync.complete", 1, second.sink.ofType("sync.complete").size)
    }

    @Test
    fun replayAfterReconnectIsByteIdenticalIncludingEventIds() = suspendTest {
        val first = Phone().withMessages(5)
        first.connect(ack = 0)
        val original = first.upsertFrames()

        val second = first.restart("process-2")
        second.connect(ack = 2)

        assertEquals(original.drop(2), second.upsertFrames())
        assertEquals(listOf(3L, 4L, 5L), second.upserts().map { it.getLong("seq") })
    }

    @Test
    fun resumesAtAckPlusOneAfterAnAckLostWithTheConnection() = suspendTest {
        val first = Phone().withMessages(3)
        first.connect(ack = 0)
        first.receive(Wire.ack(1))

        val second = first.restart("process-1")
        second.connect(ack = 3)

        assertTrue(second.upserts().isEmpty())
        assertEquals(0, second.store.outboxCount())
    }

    @Test
    fun gatewayRollbackBelowTheRetiredHorizonReuploadsHistoryFromTheNewAck() = suspendTest {
        val first = Phone().withMessages(5)
        first.connect(ack = 0)
        first.receive(Wire.ack(5))

        val second = first.restart("process-1")
        second.connect(ack = 2)

        assertEquals((3L..7L).toList(), second.upserts().map { it.getLong("seq") })
        assertEquals("the same messages are re-sent under their original keys", first.messageKeys(), second.messageKeys())
        assertTrue("and under new event ids, so the gateway updates in place", first.eventIds().intersect(second.eventIds().toSet()).isEmpty())
    }

    @Test
    fun everyUploadedFrameCarriesAMessageKeyEqualToItsSourceKey() = suspendTest {
        val phone = Phone().withMessages(4)

        phone.connect(ack = 0)

        val sourceBySeq = phone.store.sourceRows().associate { it.seq to it.sourceKey }
        assertEquals(4, phone.upserts().size)
        phone.upserts().forEach { frame ->
            assertEquals(sourceBySeq[frame.getLong("seq")], frame.getJSONObject("message").getString("message_key"))
        }
        assertTrue(phone.messageKeys().all(FrameCodec::isValidMessageKey))
    }

    @Test
    fun ackBeyondFramesSentAndStreamMismatchesCloseTheConnection() = suspendTest {
        val phone = Phone().withMessages(2)
        phone.connect()

        assertClose(phone.receive(Wire.ack(99)), 1008)
        assertClose(phone.receive(Wire.ack(1, streamId = "other")), 1008, fatal = true)

        val mismatch = Phone()
        mismatch.session.start()
        assertClose(mismatch.receive(Wire.helloAck(0, mismatch.clock.wall, streamId = "other")), 1008, fatal = true)
    }

    @Test
    fun gatewayErrorsMapToFatalOrReconnect() = suspendTest {
        val phone = Phone()
        phone.connect()

        assertClose(phone.receive(Wire.error("DEVICE_REVOKED")), 1008, fatal = true)
        assertClose(phone.receive(Wire.error("STREAM_MISMATCH")), 1008, fatal = true)
        assertClose(phone.receive(Wire.error("SEQUENCE_GAP")), 1008)
        assertClose(phone.receive(Wire.error("INVALID_FRAME")), 1008)
        assertEquals(Directive.Continue, phone.receive(Wire.error("SOMETHING_NEW")))
    }

    @Test
    fun changingTheSendingSwitchOrSimsForcesAFreshHello() = suspendTest {
        val phone = settledPhone().also { it.policy.sending = false }
        phone.connect()
        assertEquals(Directive.Continue, phone.session.onTick(Tick.SETTINGS_CHANGED))

        phone.policy.sending = true
        assertClose(phone.session.onTick(Tick.SETTINGS_CHANGED), 1000, immediate = true)

        val simPhone = settledPhone().also { it.connect() }
        simPhone.sims.change(listOf(FakeSims.SIM_A, FakeSims.SIM_B))
        assertClose(simPhone.session.onTick(Tick.SIMS_CHANGED), 1000, immediate = true)
    }

    // A phone that already finished its first backfill, so a new session starts with backfill_pending=false.
    private suspend fun settledPhone(): Phone {
        val first = Phone()
        first.connect()
        return first.restart("process-settled")
    }

    @Test
    fun windowAndSimBindingsComeFromHelloAck() = suspendTest {
        val phone = Phone()
        phone.source.add(1, phone.clock.wall - 20 * DAY_MS)
        phone.source.add(2, phone.clock.wall - 2 * DAY_MS)
        phone.source.add(3, phone.clock.wall - 1 * DAY_MS, subscriptionId = 12)

        phone.connect(windowStartMs = phone.clock.wall - 10 * DAY_MS)

        val messages = phone.upserts().map { it.getJSONObject("message") }
        assertEquals(2, messages.size)
        assertEquals(listOf("", "sim_a"), messages.map { it.getString("sim_id") })
    }

    @Test
    fun onlineStatusIsPublishedAfterHelloAck() = suspendTest {
        val phone = Phone()
        phone.session.start()
        assertEquals(ConnectionPhase.STOPPED, phone.status.status.value.phase)

        phone.receive(Wire.helloAck(0, phone.clock.wall))

        assertEquals(ConnectionPhase.ONLINE, phone.status.status.value.phase)
    }

    @Test
    fun knownCommandsInHelloListCommandsTheGatewayStillWaitsOn() = suspendTest {
        val phone = Phone()
        phone.connect()
        phone.receive(Wire.command("cmd-1", phone.clock.wall + 60_000))
        assertEquals(CommandPhase.ATTEMPTED, phone.store.command("cmd-1")?.phase)

        val next = phone.restart("process-2")
        next.session.start()

        val known = JSONObject(next.sink.frames.single()).getJSONArray("known_commands")
        assertEquals("cmd-1", known.getString(0))
    }

    private fun Phone.simIds() = upserts().map { it.getJSONObject("message").getString("sim_id") }
    private fun Phone.eventIds() = upserts().map { it.getString("event_id") }
    private fun Phone.messageKeys() = upserts().map { it.getJSONObject("message").getString("message_key") }
    private fun Phone.helloBackfillPending() = JSONObject(sink.frames.first()).getBoolean("backfill_pending")

    @Test
    fun aSimBoundAfterAnUnboundBackfillIsReuploadedAndEndsReady() = suspendTest {
        val unbound = Phone().withMessages(3)
        unbound.sims.sims = emptyList()
        unbound.connect(ack = 0, bindings = emptyList())
        assertEquals(listOf("", "", ""), unbound.simIds())
        assertClose(unbound.receive(Wire.ack(3)), 1000, immediate = true)

        val granted = unbound.restart("process-2")
        granted.sims.sims = listOf(FakeSims.SIM_A)
        assertClose(granted.connect(ack = 3), 1000, immediate = true)
        assertFalse(granted.helloBackfillPending())
        assertTrue("nothing is uploaded before the refreshed hello", granted.upserts().isEmpty())

        val rewound = granted.restart("process-3")
        rewound.connect(ack = 3)
        assertTrue("gateway must see backfilling during the re-upload", rewound.helloBackfillPending())
        assertEquals(listOf(4L, 5L, 6L), rewound.upserts().map { it.getLong("seq") })
        assertEquals(listOf("sim_a", "sim_a", "sim_a"), rewound.simIds())
        assertEquals("the re-upload updates the same gateway messages", unbound.messageKeys(), rewound.messageKeys())
        assertTrue(unbound.eventIds().intersect(rewound.eventIds().toSet()).isEmpty())
        assertTrue(rewound.sink.ofType("sync.complete").isEmpty())
        assertClose(rewound.receive(Wire.ack(6)), 1000, immediate = true)

        val ready = rewound.restart("process-4")
        ready.connect(ack = 6)
        assertFalse(ready.helloBackfillPending())
        assertTrue(ready.upserts().isEmpty())
        assertEquals(1, ready.sink.ofType("sync.complete").size)
    }

    @Test
    fun unackedFramesWithTheOldEmptySimAreSupersededByLaterFramesWithTheSameKey() = suspendTest {
        val unbound = Phone().withMessages(3)
        unbound.sims.sims = emptyList()
        unbound.connect(ack = 0, bindings = emptyList())
        assertEquals((1L..3L).toList(), unbound.upserts().map { it.getLong("seq") })

        val granted = unbound.restart("process-2")
        granted.sims.sims = listOf(FakeSims.SIM_A)
        assertClose(granted.connect(ack = 0), 1000, immediate = true)

        val rewound = granted.restart("process-3")
        rewound.connect(ack = 0)

        assertEquals((1L..6L).toList(), rewound.upserts().map { it.getLong("seq") })
        assertEquals(List(3) { "" } + List(3) { "sim_a" }, rewound.simIds())
        assertEquals("the later frame of each pair replaces the earlier one", rewound.messageKeys().take(3), rewound.messageKeys().drop(3))
    }

    @Test
    fun reconnectingWithTheSameBindingNeverReuploads() = suspendTest {
        val first = Phone().withMessages(3)
        first.connect(ack = 0)
        first.receive(Wire.ack(3))

        var phone = first
        repeat(3) { round ->
            phone = phone.restart("process-${round + 2}")
            assertEquals(Directive.Continue, phone.connect(ack = 3))
            assertTrue(phone.upserts().isEmpty())
            assertFalse(phone.helloBackfillPending())
        }
    }

    @Test
    fun aFirstEverSessionWithABindingEnqueuesEachRowOnce() = suspendTest {
        val phone = Phone().withMessages(3)

        assertEquals(Directive.Continue, phone.connect(ack = 0))

        assertEquals(listOf(1L, 2L, 3L), phone.upserts().map { it.getLong("seq") })
        assertEquals(listOf("sim_a", "sim_a", "sim_a"), phone.simIds())
        assertClose(phone.receive(Wire.ack(3)), 1000, immediate = true)
        assertEquals(3, phone.sourceCount())
    }

    private fun Phone.sourceCount() = store.sourceRows().size

    @Test
    fun removingTheSimLaterKeepsOldAttributionAndDoesNotReupload() = suspendTest {
        val first = Phone().withMessages(3)
        first.connect(ack = 0)
        first.receive(Wire.ack(3))

        val removed = first.restart("process-2")
        removed.sims.sims = emptyList()
        assertEquals(Directive.Continue, removed.connect(ack = 3, bindings = emptyList()))
        assertTrue(removed.upserts().isEmpty())

        removed.source.add(10, removed.clock.wall, subscriptionId = 11)
        removed.session.onTick(Tick.OBSERVER)
        removed.session.onTick(Tick.RECONCILE)

        assertEquals(listOf("sim_a"), removed.simIds())
        assertEquals(listOf(4L), removed.upserts().map { it.getLong("seq") })
    }

    @Test
    fun aDifferentSimAfterRemovalRewindsWithoutBlankingTheOldSimRows() = suspendTest {
        val first = Phone().withMessages(3)
        first.connect(ack = 0)
        first.receive(Wire.ack(3))

        val swapped = first.restart("process-2")
        swapped.sims.sims = listOf(FakeSims.SIM_B)
        val simB = AckSim(key = "key-b", simId = "sim_b", epoch = 1, slot = 1)
        assertClose(swapped.connect(ack = 3, bindings = listOf(simB)), 1000, immediate = true)

        val rewound = swapped.restart("process-3")
        rewound.connect(ack = 3, bindings = listOf(simB))

        assertEquals(listOf("sim_a", "sim_a", "sim_a"), rewound.simIds())
    }
}
