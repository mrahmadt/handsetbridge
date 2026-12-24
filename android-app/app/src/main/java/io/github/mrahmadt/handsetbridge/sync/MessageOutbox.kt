package io.github.mrahmadt.handsetbridge.sync

import io.github.mrahmadt.handsetbridge.data.OutboxRow
import io.github.mrahmadt.handsetbridge.data.StoreTx
import io.github.mrahmadt.handsetbridge.data.SyncedSource
import io.github.mrahmadt.handsetbridge.protocol.FrameCodec
import java.util.UUID

object MetaKeys {
    const val LAST_SEQ = "outbox.last_seq"
    const val RETIRED_THROUGH = "outbox.retired_through"
    const val CURSOR_DATE = "backfill.cursor_date"
    const val CURSOR_ID = "backfill.cursor_id"
    const val BACKFILL_DONE = "backfill.done"
    const val BACKFILL_TOTAL = "backfill.total"
    const val BACKFILL_PROCESSED = "backfill.processed"
    const val WINDOW_START = "backfill.window_start"
    const val LAST_COMPLETE_AT = "sync.last_complete_at"
    const val SIM_BINDINGS = "sync.sim_bindings"
    const val CANCEL_PREFIX = "cancel:"
}

/** A local item to upload. A null [payload] records the source as handled without uploading it. */
class NewMessage(
    val sourceKey: String,
    val providerId: Long?,
    val dateMs: Long,
    val payload: String?,
    val echoFingerprint: String? = null,
)

sealed interface HelloAckOutcome {
    data object Normal : HelloAckOutcome

    /** The gateway's stream is behind what this phone already retired; history must be re-uploaded. */
    data object Rewound : HelloAckOutcome
}

/**
 * Durable, contiguous outbox. `seq` starts at `hello_ack.ack + 1`; `event_id` is created once
 * per row and stored with it, and the frame is rebuilt from the stored payload, so a replay is
 * byte-identical. Acked rows are deleted ("retired").
 */
class MessageOutbox(private val newEventId: () -> String = { UUID.randomUUID().toString() }) {

    suspend fun lastSeq(tx: StoreTx): Long = tx.getMeta(MetaKeys.LAST_SEQ)?.toLongOrNull() ?: 0L

    suspend fun retiredThrough(tx: StoreTx): Long = tx.getMeta(MetaKeys.RETIRED_THROUGH)?.toLongOrNull() ?: 0L

    suspend fun onHelloAck(tx: StoreTx, ack: Long): HelloAckOutcome {
        val retired = retiredThrough(tx)
        if (ack < retired) {
            tx.clearOutbox()
            tx.clearSources()
            listOf(
                MetaKeys.CURSOR_DATE,
                MetaKeys.CURSOR_ID,
                MetaKeys.BACKFILL_DONE,
                MetaKeys.BACKFILL_TOTAL,
                MetaKeys.BACKFILL_PROCESSED,
                MetaKeys.LAST_COMPLETE_AT,
            ).forEach { tx.deleteMeta(it) }
            tx.putMeta(MetaKeys.LAST_SEQ, ack.toString())
            tx.putMeta(MetaKeys.RETIRED_THROUGH, ack.toString())
            return HelloAckOutcome.Rewound
        }
        if (ack > lastSeq(tx)) tx.putMeta(MetaKeys.LAST_SEQ, ack.toString())
        retire(tx, ack)
        addMissingMessageKeys(tx)
        return HelloAckOutcome.Normal
    }

    /**
     * Rows queued by a build that predates `message_key` would be rejected by the gateway (1008)
     * and replayed forever. Everything still queued after `hello_ack` is uncommitted on the
     * gateway, so rewriting its payload cannot disturb the replay digest check.
     */
    private suspend fun addMissingMessageKeys(tx: StoreTx) {
        var after = 0L
        while (true) {
            val page = tx.outboxAfter(after, REPAIR_PAGE)
            if (page.isEmpty()) return
            for (row in page) {
                if (FrameCodec.hasMessageKey(row.payload)) continue
                val key = tx.sourceKeyForSeq(row.seq)?.takeIf(FrameCodec::isValidMessageKey) ?: "e${row.eventId}"
                FrameCodec.withMessageKey(row.payload, key)?.let { tx.replaceOutboxPayload(row.seq, it) }
            }
            after = page.last().seq
        }
    }

    suspend fun retire(tx: StoreTx, ack: Long) {
        if (ack > retiredThrough(tx)) tx.putMeta(MetaKeys.RETIRED_THROUGH, ack.toString())
        tx.deleteOutboxThrough(ack)
    }

    /** Enqueues every item whose source is not yet known; returns how many frames were created. */
    suspend fun enqueueNew(tx: StoreTx, items: List<NewMessage>): Int {
        if (items.isEmpty()) return 0
        val known = HashSet<String>()
        items.map { it.sourceKey }.chunked(KEY_CHUNK).forEach { known += tx.existingSourceKeys(it) }
        var seq = lastSeq(tx)
        var created = 0
        val seenNow = HashSet<String>()
        val echoes = if (items.any { it.echoFingerprint != null }) SentEchoes.open(tx) else null
        for (item in items) {
            if (item.sourceKey in known || !seenNow.add(item.sourceKey)) continue
            val eventId = newEventId()
            val payload = item.payload.takeIf { FrameCodec.isValidMessageKey(item.sourceKey) }
            val duplicate = payload != null && item.echoFingerprint != null &&
                echoes?.providerRowIsDuplicate(item.echoFingerprint, item.dateMs) == true
            if (payload == null || duplicate) {
                tx.insertSource(SyncedSource(item.sourceKey, item.providerId, eventId, null, item.dateMs))
                continue
            }
            seq += 1
            tx.insertOutbox(OutboxRow(seq, eventId, payload))
            tx.insertSource(SyncedSource(item.sourceKey, item.providerId, eventId, seq, item.dateMs))
            created++
        }
        echoes?.save(tx)
        if (created > 0) tx.putMeta(MetaKeys.LAST_SEQ, seq.toString())
        return created
    }

    private companion object {
        const val KEY_CHUNK = 400
        const val REPAIR_PAGE = 200
    }
}
