package io.github.mrahmadt.handsetbridge.sync

import io.github.mrahmadt.handsetbridge.data.SyncedSource
import io.github.mrahmadt.handsetbridge.protocol.FrameCodec
import io.github.mrahmadt.handsetbridge.testing.FakeClock
import io.github.mrahmadt.handsetbridge.testing.FakeSmsSource
import io.github.mrahmadt.handsetbridge.testing.InMemoryStore
import io.github.mrahmadt.handsetbridge.testing.SequentialIds
import kotlinx.coroutines.runBlocking
import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class SyncEngineTest {
    private val store = InMemoryStore()
    private val clock = FakeClock()
    private val source = FakeSmsSource()
    private val outbox = MessageOutbox(SequentialIds()::next)
    private val windowStart = clock.wall - 90 * DAY

    private fun engine(pageSize: Int = 3, maxPending: Int = 400) =
        SyncEngine(store, outbox, source, clock, pageSize, maxPending).also {
            it.configure(windowStart, mapOf(11 to "sim_a"))
        }

    private suspend fun SyncEngine.start() = adoptWindow(windowStart)

    private fun payloads() = store.outboxRows().map { JSONObject(it.payload) }

    private fun bodies() = payloads().map { it.getString("body") }

    @Test
    fun backfillWalksNewestFirstAndEnqueuesEveryRowOnce() = runBlocking {
        (1..8).forEach { source.add(it.toLong(), clock.wall - it * 1000L) }
        val engine = engine().also { it.start() }

        val result = engine.runBackfill()

        assertEquals(SyncEngine.BackfillResult.Done, result)
        assertEquals((1..8).map { "synthetic body $it" }, bodies())
        assertEquals(listOf(1L, 2L, 3L, 4L, 5L, 6L, 7L, 8L), store.outboxRows().map { it.seq })
        assertEquals(SyncProgress(done = true, total = 8, processed = 8), engine.progress())
        assertFalse(engine.backfillPending())
    }

    @Test
    fun rowsSharingATimestampAreNotLostAcrossPageBoundaries() = runBlocking {
        val sameMoment = clock.wall - 5000
        (1..7).forEach { source.add(it.toLong(), sameMoment) }
        val engine = engine(pageSize = 2).also { it.start() }

        engine.runBackfill()

        assertEquals(7, store.outboxCount())
        assertEquals(7, bodies().toSet().size)
    }

    @Test
    fun rowsOlderThanTheWindowAreNotSynced() = runBlocking {
        source.add(1, windowStart - 1)
        source.add(2, windowStart + 1)
        val engine = engine().also { it.start() }

        engine.runBackfill()

        assertEquals(listOf("synthetic body 2"), bodies())
    }

    @Test
    fun backfillThrottlesOnUnackedFramesAndResumesFromTheCheckpointAfterARestart() = runBlocking {
        (1..9).forEach { source.add(it.toLong(), clock.wall - it * 1000L) }
        val first = engine(pageSize = 2, maxPending = 4).also { it.start() }

        assertEquals(SyncEngine.BackfillResult.Throttled, first.runBackfill())
        val enqueuedBeforeRestart = store.outboxCount()
        assertEquals(4, enqueuedBeforeRestart)
        val readsBefore = source.pageCalls

        // "Restart": a new engine over the same durable store continues from the saved cursor.
        val second = engine(pageSize = 2, maxPending = 4).also { it.start() }
        store.transaction { outbox.retire(this, 4) }
        assertEquals(SyncEngine.BackfillResult.Throttled, second.runBackfill())
        store.transaction { outbox.retire(this, 8) }
        assertEquals(SyncEngine.BackfillResult.Done, second.runBackfill())

        assertEquals(1, store.outboxCount())
        assertEquals((1..9).map { "p$it:${clock.wall - it * 1000L}" }.toSet(), store.sourceRows().map { it.sourceKey }.toSet())
        assertEquals(9L, store.outboxRows().single().seq)
        assertTrue(source.pageCalls > readsBefore)
    }

    @Test
    fun tailScanPicksUpNewRowsOnceAndNeverBeforeTheFirstBackfillPage() = runBlocking {
        source.add(1, clock.wall - 5000)
        val engine = engine().also { it.start() }
        assertEquals(0, engine.tailScan())

        engine.runBackfill()
        source.add(2, clock.wall - 1000)
        source.add(3, clock.wall - 500, type = SyncEngine.TYPE_SENT)

        assertEquals(2, engine.tailScan())
        assertEquals(0, engine.tailScan())
        assertEquals("outgoing", payloads().last().getString("direction"))
    }

    @Test
    fun reconcileFindsRowsTheObserverMissedAndReportsWhenTheScanStarted() = runBlocking {
        (10..12).forEach { source.add(it.toLong(), clock.wall - it * 100L) }
        val engine = engine().also { it.start() }
        engine.runBackfill()
        // A row with a lower provider id than anything synced, like a restored backup.
        source.add(2, clock.wall - 50)
        clock.advance(7)

        val scannedThrough = engine.reconcileScan()

        assertEquals(clock.wall, scannedThrough)
        assertEquals(4, store.outboxCount())
        engine.reconcileScan()
        assertEquals(4, store.outboxCount())
    }

    @Test
    fun unsyncableRowsAreRecordedButNeverUploadedOrRetried() = runBlocking {
        source.add(1, clock.wall - 3000, address = "")
        source.add(2, clock.wall - 2000, address = null)
        source.add(3, clock.wall - 1000)
        val engine = engine().also { it.start() }

        engine.runBackfill()
        engine.reconcileScan()

        assertEquals(1, store.outboxCount())
        assertEquals(3, store.sourceRows().size)
    }

    @Test
    fun subscriptionsMapToGatewaySimIdsAndUnknownOnesAreEmpty() = runBlocking {
        source.add(1, clock.wall - 2000, subscriptionId = 11)
        source.add(2, clock.wall - 1000, subscriptionId = 99)
        val engine = engine().also { it.start() }

        engine.runBackfill()

        assertEquals(listOf("", "sim_a"), payloads().map { it.getString("sim_id") })
    }

    @Test
    fun withoutReadSmsNothingIsReadAndBackfillStaysPending() = runBlocking {
        source.readable = false
        source.add(1, clock.wall - 1000)
        val engine = engine().also { it.start() }

        assertEquals(SyncEngine.BackfillResult.NoPermission, engine.runBackfill())
        assertTrue(engine.backfillPending())
        assertEquals(0, engine.tailScan())
        assertEquals(null, engine.reconcileScan())
        assertEquals(0, store.outboxCount())
    }

    @Test
    fun aWiderWindowRestartsTheBackfillWithoutDuplicatingRows() = runBlocking {
        source.add(1, windowStart - 2 * DAY)
        source.add(2, windowStart + 1000)
        val engine = engine().also { it.start() }
        engine.runBackfill()
        assertEquals(1, store.outboxCount())

        engine.adoptWindow(windowStart - 10 * DAY)
        engine.runBackfill()

        assertEquals(2, store.outboxCount())
        assertEquals(setOf(1L, 2L), store.outboxRows().map { it.seq }.toSet())
    }

    private fun SyncEngine.bind(vararg pairs: Pair<Int, String>) = configure(windowStart, mapOf(*pairs))

    private fun simIds() = payloads().map { it.getString("sim_id") }

    private fun messageKeys() = payloads().map { it.getString("message_key") }

    @Test
    fun everyEnqueuedPayloadCarriesItsSourceKeyAsMessageKey() = runBlocking {
        source.add(1, clock.wall - 3000)
        source.add(2, clock.wall - 2000, type = 2)
        source.add(3, clock.wall - 1000)
        val engine = engine().also { it.start() }

        engine.runBackfill()
        source.add(4, clock.wall)
        engine.tailScan()

        val sourceKeyBySeq = store.sourceRows().associate { it.seq to it.sourceKey }
        assertEquals(4, store.outboxCount())
        store.outboxRows().forEach { row ->
            assertEquals(sourceKeyBySeq[row.seq], JSONObject(row.payload).getString("message_key"))
        }
        assertEquals(listOf("p3:${clock.wall - 1000}", "p2:${clock.wall - 2000}", "p1:${clock.wall - 3000}", "p4:${clock.wall}"), messageKeys())
        assertTrue(messageKeys().all(FrameCodec::isValidMessageKey))
    }

    @Test
    fun aRebindReuploadKeepsEveryMessageKeyAndGetsNewEventIdsIncludingSentRows() = runBlocking {
        source.add(1, clock.wall - 3000)
        source.add(2, clock.wall - 2000, type = 2, body = "typed by the user")
        source.add(3, clock.wall - 1000)
        val engine = engine().also { it.bind(); it.start() }
        engine.runBackfill()
        val firstKeys = messageKeys()
        val firstEventIds = store.outboxRows().map { it.eventId }

        engine.bind(11 to "sim_a")
        assertTrue(engine.adoptSimBindings())
        engine.runBackfill()

        val rows = store.outboxRows()
        assertEquals(6, rows.size)
        assertEquals(firstKeys + firstKeys, messageKeys())
        assertTrue(firstEventIds.intersect(rows.drop(3).map { it.eventId }.toSet()).isEmpty())
        assertEquals(List(3) { "" } + List(3) { "sim_a" }, simIds())
        assertEquals(listOf("incoming", "outgoing", "incoming"), payloads().drop(3).map { it.getString("direction") })
    }

    @Test
    fun simBindingsAreCumulativeAndTheSessionWinsOnConflict() = runBlocking {
        val engine = engine()
        engine.bind(11 to "sim_a", 12 to "sim_b")
        engine.adoptSimBindings()
        engine.bind(12 to "sim_c")
        engine.adoptSimBindings()

        engine.bind()
        assertFalse("a SIM-less session changes nothing", engine.adoptSimBindings())

        assertEquals("11=sim_a\n12=sim_c", store.getMeta(MetaKeys.SIM_BINDINGS))
    }

    @Test
    fun theFirstBindingBeforeAnythingIsUploadedDoesNotRewindOrDoubleEnqueue() = runBlocking {
        (1..5).forEach { source.add(it.toLong(), clock.wall - it * 1000L) }
        val engine = engine().also { it.start() }

        assertFalse(engine.adoptSimBindings())
        engine.runBackfill()

        assertEquals(5, store.outboxCount())
        assertEquals(List(5) { "sim_a" }, simIds())
        assertFalse(engine.adoptSimBindings())
        assertEquals(5, store.outboxCount())
    }

    @Test
    fun aBindingAddedAfterAnUnboundBackfillReenqueuesEverythingWithFreshEventIds() = runBlocking {
        (1..5).forEach { source.add(it.toLong(), clock.wall - it * 1000L) }
        val engine = engine().also { it.bind(); it.start() }
        engine.runBackfill()
        assertEquals(List(5) { "" }, simIds())
        val firstEventIds = store.outboxRows().map { it.eventId }

        engine.bind(11 to "sim_a")
        assertTrue(engine.adoptSimBindings())
        assertTrue("hello must say backfill_pending again", engine.backfillPending())
        engine.runBackfill()

        assertEquals((1L..10L).toList(), store.outboxRows().map { it.seq })
        assertEquals(List(5) { "" } + List(5) { "sim_a" }, simIds())
        assertEquals(10, (firstEventIds + store.outboxRows().map { it.eventId }).toSet().size)
        assertFalse(engine.adoptSimBindings())
    }

    @Test
    fun aNewSimAfterRemovalRewindsButOldRowsKeepTheirOriginalSim() = runBlocking {
        (1..3).forEach { source.add(it.toLong(), clock.wall - it * 1000L) }
        val engine = engine().also { it.start() }
        engine.adoptSimBindings()
        engine.runBackfill()

        engine.bind(12 to "sim_b")
        assertTrue(engine.adoptSimBindings())
        engine.runBackfill()

        assertEquals(List(6) { "sim_a" }, simIds())
    }

    @Test
    fun rewindKeepsNotUploadedMarkersAndCommandSources() = runBlocking {
        store.insertSource(SyncedSource("p900:1", 900, "e1", null, 1))
        store.insertSource(SyncedSource("c-cmd", null, "e2", 7, 1))
        store.insertSource(SyncedSource("p5:1", 5, "e3", 3, 1))
        val engine = engine().also { it.bind(); it.start() }

        engine.bind(11 to "sim_a")
        assertTrue(engine.adoptSimBindings())

        assertEquals(setOf("p900:1", "c-cmd"), store.sourceRows().map { it.sourceKey }.toSet())
    }

    private companion object {
        const val DAY = 24L * 60 * 60 * 1000
    }
}
