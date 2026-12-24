package io.github.mrahmadt.handsetbridge.sync

import io.github.mrahmadt.handsetbridge.data.OutboxRow
import io.github.mrahmadt.handsetbridge.data.SyncedSource
import io.github.mrahmadt.handsetbridge.protocol.FrameCodec
import io.github.mrahmadt.handsetbridge.testing.InMemoryStore
import io.github.mrahmadt.handsetbridge.testing.SequentialIds
import kotlinx.coroutines.runBlocking
import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class MessageOutboxTest {
    private val store = InMemoryStore()
    private val ids = SequentialIds()
    private val outbox = MessageOutbox(ids::next)

    private fun item(key: String, providerId: Long? = null, payload: String? = """{"message_key":"$key","k":1}""") =
        NewMessage(key, providerId, 1_000, payload)

    @Test
    fun seqIsContiguousAndStartsAfterTheGatewayAck() = runBlocking {
        store.transaction { outbox.onHelloAck(this, 41) }

        store.transaction { outbox.enqueueNew(this, listOf(item("a"), item("b"), item("c"))) }

        assertEquals(listOf(42L, 43L, 44L), store.outboxRows().map { it.seq })
        assertEquals(44L, store.transaction { outbox.lastSeq(this) })
    }

    @Test
    fun eventIdIsCreatedOnceAndNeverRegeneratedOnReplay() = runBlocking {
        store.transaction { outbox.enqueueNew(this, listOf(item("a"), item("b"))) }
        val firstPass = store.outboxRows()

        val created = store.transaction { outbox.enqueueNew(this, listOf(item("a"), item("b"))) }

        assertEquals(0, created)
        assertEquals(firstPass, store.outboxRows())
        assertEquals(listOf("e1", "e2"), firstPass.map { it.eventId })
    }

    @Test
    fun duplicateKeysInOneBatchProduceOneFrame() = runBlocking {
        val created = store.transaction { outbox.enqueueNew(this, listOf(item("a"), item("a"))) }

        assertEquals(1, created)
        assertEquals(1, store.outboxCount())
    }

    @Test
    fun unsyncableItemsAreRecordedWithoutConsumingASeq() = runBlocking {
        store.transaction {
            outbox.enqueueNew(this, listOf(item("a"), item("bad", payload = null), item("c")))
        }

        assertEquals(listOf(1L, 2L), store.outboxRows().map { it.seq })
        val bad = store.sourceRows().single { it.sourceKey == "bad" }
        assertNull(bad.seq)
        assertEquals(0, store.transaction { outbox.enqueueNew(this, listOf(item("bad", payload = null))) })
    }

    @Test
    fun ackRetiresRowsAndOnlyMovesForward() = runBlocking {
        store.transaction { outbox.enqueueNew(this, (1..5).map { item("k$it") }) }

        store.transaction { outbox.retire(this, 3) }
        store.transaction { outbox.retire(this, 2) }

        assertEquals(listOf(4L, 5L), store.outboxRows().map { it.seq })
        assertEquals(3L, store.transaction { outbox.retiredThrough(this) })
    }

    @Test
    fun helloAckBelowRetiredHorizonRewindsEverything() = runBlocking {
        store.transaction { outbox.enqueueNew(this, (1..5).map { item("k$it", providerId = it.toLong()) }) }
        store.transaction { outbox.retire(this, 5) }
        store.transaction { putMeta(MetaKeys.BACKFILL_DONE, "1") }

        val outcome = store.transaction { outbox.onHelloAck(this, 2) }

        assertEquals(HelloAckOutcome.Rewound, outcome)
        assertEquals(0, store.outboxCount())
        assertEquals(emptyList<Any>(), store.sourceRows())
        assertNull(store.transaction { getMeta(MetaKeys.BACKFILL_DONE) })
        store.transaction { outbox.enqueueNew(this, listOf(item("again"))) }
        assertEquals(listOf(3L), store.outboxRows().map { it.seq })
    }

    @Test
    fun helloAckAheadOfLocalStateAdoptsTheGatewaysNumbering() = runBlocking {
        store.transaction { outbox.onHelloAck(this, 90) }

        assertEquals(90L, store.transaction { outbox.lastSeq(this) })
        assertEquals(90L, store.transaction { outbox.retiredThrough(this) })
    }

    @Test
    fun aRowWhoseKeyBreaksTheProtocolGrammarIsRecordedButNeverQueued() = runBlocking {
        val overlong = "c" + "x".repeat(64)
        val created = store.transaction {
            outbox.enqueueNew(this, listOf(item("ok"), item(overlong), item("has space"), item("")))
        }

        assertEquals(1, created)
        assertEquals(listOf("ok"), store.outboxRows().map { JSONObject(it.payload).getString("message_key") })
        assertEquals(setOf("ok", overlong, "has space", ""), store.sourceRows().map { it.sourceKey }.toSet())
        assertEquals(0, store.transaction { outbox.enqueueNew(this, listOf(item(overlong))) })
    }

    @Test
    fun rowsQueuedBeforeMessageKeyExistedGetOneOnHelloAckWithoutChangingEventIds() = runBlocking {
        listOf("p1:5" to 1L, "c-legacy" to null, "p3:9" to 3L).forEachIndexed { index, (key, providerId) ->
            val seq = index + 1L
            store.insertSource(SyncedSource(key, providerId, "e$seq", seq, 5))
            store.insertOutbox(OutboxRow(seq, "e$seq", """{"sim_id":"","body":"b$seq"}"""))
        }
        store.transaction { putMeta(MetaKeys.LAST_SEQ, "3") }
        val eventIds = store.outboxRows().map { it.eventId }

        store.transaction { outbox.onHelloAck(this, 0) }

        val rows = store.outboxRows()
        assertEquals(listOf("p1:5", "c-legacy", "p3:9"), rows.map { JSONObject(it.payload).getString("message_key") })
        assertEquals(eventIds, rows.map { it.eventId })
        assertEquals(listOf("b1", "b2", "b3"), rows.map { JSONObject(it.payload).getString("body") })
        store.transaction { outbox.onHelloAck(this, 0) }
        assertEquals(rows, store.outboxRows())
    }

    @Test
    fun aLegacyRowWithoutAUsableSourceFallsBackToAKeyDerivedFromItsEventId() = runBlocking {
        store.insertOutbox(OutboxRow(1, "0b1c2d3e-0000-4000-8000-000000000001", """{"sim_id":"","body":"a"}"""))
        store.transaction { putMeta(MetaKeys.LAST_SEQ, "1") }

        store.transaction { outbox.onHelloAck(this, 0) }

        val key = JSONObject(store.outboxRows().single().payload).getString("message_key")
        assertEquals("e0b1c2d3e-0000-4000-8000-000000000001", key)
        assertTrue(FrameCodec.isValidMessageKey(key))
    }
}
