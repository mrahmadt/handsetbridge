package io.github.mrahmadt.handsetbridge.data

import kotlinx.coroutines.flow.Flow

/**
 * Primitive reads and writes. All protocol and ledger rules live in plain Kotlin classes that
 * receive this interface inside [BridgeStore.transaction], so the Room implementation and the
 * in-memory test fake exercise the same logic.
 */
interface StoreTx {
    suspend fun getMeta(key: String): String?
    suspend fun putMeta(key: String, value: String)
    suspend fun deleteMeta(key: String)

    suspend fun insertOutbox(row: OutboxRow)
    suspend fun outboxAfter(seq: Long, limit: Int): List<OutboxRow>
    suspend fun outboxCount(): Int
    suspend fun deleteOutboxThrough(seq: Long)
    suspend fun clearOutbox()

    /** Rewrites a queued payload in place; only used to add `message_key` to rows queued by an older build. */
    suspend fun replaceOutboxPayload(seq: Long, payload: String)

    /** The source key that produced the outbox row [seq], if it is still recorded. */
    suspend fun sourceKeyForSeq(seq: Long): String?

    suspend fun existingSourceKeys(keys: List<String>): List<String>
    suspend fun insertSource(row: SyncedSource)
    suspend fun maxProviderId(): Long?
    suspend fun clearSources()

    /**
     * Forgets provider rows that were uploaded so they can be uploaded again. Rows recorded as
     * "not uploaded" (unsyncable, or the provider copy of an app-sent message) and `c<command>`
     * sources stay, so a rescan cannot resurrect them.
     */
    suspend fun clearUploadedProviderSources()

    suspend fun getCommand(commandId: String): CommandRow?
    suspend fun upsertCommand(row: CommandRow)
    suspend fun commandsInPhase(phase: String): List<CommandRow>
    suspend fun commandsWithPendingReport(): List<CommandRow>
    suspend fun unreportedCommandIds(limit: Int): List<String>
    suspend fun recentCommands(limit: Int): List<CommandRow>
    suspend fun deleteFinishedCommandsBefore(beforeMs: Long)
    suspend fun clearCommandTextBefore(beforeMs: Long)

    suspend fun insertSendLog(row: SendLogRow)
    suspend fun countSendLogSince(sinceMs: Long): Int
    suspend fun deleteSendLogBefore(beforeMs: Long)

    suspend fun getContactEdit(editId: String): ContactEditRow?
    suspend fun upsertContactEdit(row: ContactEditRow)
    suspend fun contactEditsInPhase(phase: String): List<ContactEditRow>

    /** Edits with a result the gateway has neither confirmed nor refused, oldest first. */
    suspend fun contactEditsToReport(): List<ContactEditRow>

    /** Newest first. */
    suspend fun recentContactEdits(limit: Int): List<ContactEditRow>

    /** Deletes confirmed or refused edits beyond the newest [keep]; edits still being handled stay. */
    suspend fun pruneContactEdits(keep: Int)
}

interface BridgeStore {
    /** Runs [block] atomically; a thrown exception rolls everything back. */
    suspend fun <T> transaction(block: suspend StoreTx.() -> T): T

    /** Read-only counterpart of [transaction] that never signals [changes], so a [changes] observer cannot retrigger itself. */
    suspend fun <T> read(block: suspend StoreTx.() -> T): T

    /** Emits (conflated) after every committed transaction so the UI can refresh. */
    val changes: Flow<Unit>

    /** Deletes every row (unpair). */
    suspend fun wipe()
}
