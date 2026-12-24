package io.github.mrahmadt.handsetbridge.sync

import io.github.mrahmadt.handsetbridge.data.BridgeStore
import io.github.mrahmadt.handsetbridge.data.StoreTx
import io.github.mrahmadt.handsetbridge.net.Clock
import io.github.mrahmadt.handsetbridge.protocol.FrameCodec

/** A row of the SMS provider. [body] is null for the light projection used by reconcile scans. */
class ProviderSms(
    val id: Long,
    val dateMs: Long,
    val type: Int,
    val address: String?,
    val body: String?,
    val read: Boolean,
    val subscriptionId: Int,
) {
    override fun toString(): String = "ProviderSms(id=$id, dateMs=$dateMs, type=$type, address=[REDACTED], body=[REDACTED])"
}

/** Read-only view of `content://sms` restricted to inbox and sent rows. */
interface SmsSource {
    fun canRead(): Boolean

    /** Newest-first by (date, _id), strictly before the cursor when given, never older than [minDateMs]. */
    suspend fun page(minDateMs: Long, beforeDateMs: Long?, beforeId: Long?, limit: Int, withBody: Boolean): List<ProviderSms>

    /** Rows with `_id` greater than [afterId], ascending, never older than [minDateMs]. */
    suspend fun after(afterId: Long, minDateMs: Long, limit: Int): List<ProviderSms>

    suspend fun read(id: Long): ProviderSms?

    suspend fun countSince(minDateMs: Long): Int
}

data class SyncProgress(val done: Boolean, val total: Int, val processed: Int)

class SyncEngine(
    private val store: BridgeStore,
    private val outbox: MessageOutbox,
    private val source: SmsSource,
    private val clock: Clock,
    private val pageSize: Int = 200,
    private val maxPendingRows: Int = 400,
) {
    private var subscriptionToSimId: Map<Int, String> = emptyMap()
    private var sessionBindings: Map<Int, String> = emptyMap()
    private var windowStartMs: Long = 0

    fun configure(windowStartMs: Long, subscriptionToSimId: Map<Int, String>) {
        this.windowStartMs = windowStartMs
        this.sessionBindings = subscriptionToSimId
        this.subscriptionToSimId = subscriptionToSimId
    }

    /**
     * Folds this session's subscription→sim_id pairs into the persisted cumulative map and, when a
     * pair was added or changed, rewinds the backfill so rows uploaded under the old attribution are
     * uploaded again. The session wins on conflict and old pairs are never dropped: a removed SIM's
     * history must keep resolving to its sim_id, or a rescan would blank a good attribution.
     * Returns true when uploaded history was rewound. Call after [configure], before any enqueue.
     */
    suspend fun adoptSimBindings(): Boolean {
        val session = sessionBindings
        val (merged, rewound) = store.transaction {
            val persisted = decodeBindings(getMeta(MetaKeys.SIM_BINDINGS))
            val combined = persisted + session
            if (combined == persisted) return@transaction combined to false
            putMeta(MetaKeys.SIM_BINDINGS, encodeBindings(combined))
            // Nothing uploaded yet (first ever binding) means nothing to re-attribute.
            val uploaded = maxProviderId() != null
            if (uploaded) {
                clearUploadedProviderSources()
                resetBackfill()
            }
            combined to uploaded
        }
        subscriptionToSimId = merged
        return rewound
    }

    fun canRead(): Boolean = source.canRead()

    suspend fun backfillDone(): Boolean = store.transaction { getMeta(MetaKeys.BACKFILL_DONE) == "1" }

    /** Whether `hello.backfill_pending` should be true. */
    suspend fun backfillPending(): Boolean = !backfillDone() || !source.canRead()

    suspend fun progress(): SyncProgress = store.read {
        SyncProgress(
            done = getMeta(MetaKeys.BACKFILL_DONE) == "1",
            total = getMeta(MetaKeys.BACKFILL_TOTAL)?.toIntOrNull() ?: 0,
            processed = getMeta(MetaKeys.BACKFILL_PROCESSED)?.toIntOrNull() ?: 0,
        )
    }

    /** Adopts the gateway's window; a wider window restarts the backfill (dedupe keeps that cheap). */
    suspend fun adoptWindow(newWindowStartMs: Long) {
        windowStartMs = newWindowStartMs
        store.transaction {
            val previous = getMeta(MetaKeys.WINDOW_START)?.toLongOrNull()
            if (previous == null || newWindowStartMs < previous) resetBackfill()
            putMeta(MetaKeys.WINDOW_START, newWindowStartMs.toString())
        }
    }

    private suspend fun StoreTx.resetBackfill() {
        deleteMeta(MetaKeys.CURSOR_DATE)
        deleteMeta(MetaKeys.CURSOR_ID)
        deleteMeta(MetaKeys.BACKFILL_DONE)
        deleteMeta(MetaKeys.BACKFILL_TOTAL)
        deleteMeta(MetaKeys.BACKFILL_PROCESSED)
    }

    sealed interface BackfillResult {
        /** Backfill finished; everything is enqueued. */
        data object Done : BackfillResult

        /** Stopped early because enough frames are waiting for acks; call again after acks. */
        data object Throttled : BackfillResult

        data object NoPermission : BackfillResult
    }

    suspend fun runBackfill(): BackfillResult {
        if (!source.canRead()) return BackfillResult.NoPermission
        if (backfillDone()) return BackfillResult.Done
        store.transaction {
            if (getMeta(MetaKeys.BACKFILL_TOTAL) == null) {
                putMeta(MetaKeys.BACKFILL_TOTAL, source.countSince(windowStartMs).toString())
                putMeta(MetaKeys.BACKFILL_PROCESSED, "0")
            }
        }
        while (true) {
            val (cursorDate, cursorId, pending) = store.transaction {
                Triple(
                    getMeta(MetaKeys.CURSOR_DATE)?.toLongOrNull(),
                    getMeta(MetaKeys.CURSOR_ID)?.toLongOrNull(),
                    outboxCount(),
                )
            }
            if (pending >= maxPendingRows) return BackfillResult.Throttled
            val rows = source.page(windowStartMs, cursorDate, cursorId, pageSize, withBody = true)
            val items = rows.map(::toNewMessage)
            store.transaction {
                outbox.enqueueNew(this, items)
                val processed = (getMeta(MetaKeys.BACKFILL_PROCESSED)?.toIntOrNull() ?: 0) + rows.size
                putMeta(MetaKeys.BACKFILL_PROCESSED, processed.toString())
                if (rows.isNotEmpty()) {
                    val last = rows.last()
                    putMeta(MetaKeys.CURSOR_DATE, last.dateMs.toString())
                    putMeta(MetaKeys.CURSOR_ID, last.id.toString())
                }
                if (rows.size < pageSize) putMeta(MetaKeys.BACKFILL_DONE, "1")
            }
            if (rows.size < pageSize) return BackfillResult.Done
        }
    }

    /** Picks up rows newer than anything already handled. Returns the number of frames enqueued. */
    suspend fun tailScan(): Int {
        if (!source.canRead()) return 0
        // Before the first backfill page is recorded there is no head to tail from; scanning
        // from id 0 would walk the provider oldest-first and defeat the newest-first backfill.
        if (store.transaction { maxProviderId() == null && getMeta(MetaKeys.BACKFILL_DONE) != "1" }) return 0
        var total = 0
        while (true) {
            val afterId = store.transaction { maxProviderId() } ?: 0L
            val rows = source.after(afterId, windowStartMs, pageSize)
            if (rows.isEmpty()) return total
            val items = rows.map(::toNewMessage)
            val created = store.transaction { outbox.enqueueNew(this, items) }
            total += created
            // Rows outside the window are skipped without being recorded, so stop on a short page
            // and on pages that could not advance the max recorded id.
            if (rows.size < pageSize) return total
            val advanced = store.transaction { maxProviderId() } ?: 0L
            if (advanced <= afterId) return total
        }
    }

    /**
     * Full pass over the window comparing the provider with the synced map. Returns the scan's
     * start time (the `scanned_through` to report) or null when the provider cannot be read.
     */
    suspend fun reconcileScan(): Long? {
        if (!source.canRead()) return null
        val startedAt = clock.wallMs()
        var beforeDate: Long? = null
        var beforeId: Long? = null
        while (true) {
            val light = source.page(windowStartMs, beforeDate, beforeId, pageSize, withBody = false)
            if (light.isEmpty()) break
            val keys = light.map { sourceKey(it) }
            val known = store.transaction { existingSourceKeys(keys) }.toHashSet()
            val missing = light.filter { sourceKey(it) !in known }
            if (missing.isNotEmpty()) {
                val full = missing.mapNotNull { source.read(it.id) }
                val items = full.map(::toNewMessage)
                store.transaction { outbox.enqueueNew(this, items) }
            }
            if (light.size < pageSize) break
            beforeDate = light.last().dateMs
            beforeId = light.last().id
        }
        return startedAt
    }

    private fun toNewMessage(row: ProviderSms): NewMessage {
        val key = sourceKey(row)
        val address = row.address?.trim().orEmpty()
        val unsyncable = row.dateMs <= 0 || !FrameCodec.addressFits(address)
        val body = FrameCodec.sanitizeBody(row.body.orEmpty())
        val payload = if (unsyncable) {
            null
        } else {
            FrameCodec.messagePayload(
                messageKey = key,
                simId = subscriptionToSimId[row.subscriptionId].orEmpty(),
                address = address,
                direction = if (row.type == TYPE_SENT) "outgoing" else "incoming",
                occurredAtMs = row.dateMs,
                read = row.read || row.type == TYPE_SENT,
                body = body,
            )
        }
        val echo = if (payload != null && row.type == TYPE_SENT) SentEchoes.fingerprint(address, body) else null
        return NewMessage(key, row.id, row.dateMs, payload, echo)
    }

    companion object {
        const val TYPE_INBOX = 1
        const val TYPE_SENT = 2

        fun sourceKey(row: ProviderSms): String = "p${row.id}:${row.dateMs}"

        /** Sorted `subscriptionId=simId` lines, so equal maps always serialize identically. */
        internal fun encodeBindings(bindings: Map<Int, String>): String =
            bindings.toSortedMap().entries.joinToString("\n") { "${it.key}=${it.value}" }

        internal fun decodeBindings(text: String?): Map<Int, String> {
            if (text.isNullOrEmpty()) return emptyMap()
            val result = HashMap<Int, String>()
            for (line in text.lineSequence()) {
                val subscriptionId = line.substringBefore('=').toIntOrNull() ?: continue
                val simId = line.substringAfter('=', "")
                if (simId.isNotEmpty()) result[subscriptionId] = simId
            }
            return result
        }
    }
}
