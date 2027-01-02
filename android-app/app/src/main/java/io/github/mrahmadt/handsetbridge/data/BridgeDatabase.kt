package io.github.mrahmadt.handsetbridge.data

import androidx.room.Dao
import androidx.room.Database
import androidx.room.Insert
import androidx.room.OnConflictStrategy
import androidx.room.Query
import androidx.room.RoomDatabase

@Dao
interface BridgeDao : StoreTx {
    @Query("SELECT value FROM meta WHERE `key` = :key")
    override suspend fun getMeta(key: String): String?

    @Insert(onConflict = OnConflictStrategy.REPLACE)
    suspend fun putMetaEntry(entry: MetaEntry)

    @Query("DELETE FROM meta WHERE `key` = :key")
    override suspend fun deleteMeta(key: String)

    @Insert(onConflict = OnConflictStrategy.ABORT)
    suspend fun insertOutboxEntity(row: OutboxRow)

    @Query("SELECT * FROM outbox WHERE seq > :seq ORDER BY seq ASC LIMIT :limit")
    override suspend fun outboxAfter(seq: Long, limit: Int): List<OutboxRow>

    @Query("SELECT COUNT(*) FROM outbox")
    override suspend fun outboxCount(): Int

    @Query("DELETE FROM outbox WHERE seq <= :seq")
    override suspend fun deleteOutboxThrough(seq: Long)

    @Query("DELETE FROM outbox")
    override suspend fun clearOutbox()

    @Query("UPDATE outbox SET payload = :payload WHERE seq = :seq")
    override suspend fun replaceOutboxPayload(seq: Long, payload: String)

    @Query("SELECT source_key FROM synced_messages WHERE seq = :seq LIMIT 1")
    override suspend fun sourceKeyForSeq(seq: Long): String?

    @Query("SELECT source_key FROM synced_messages WHERE source_key IN (:keys)")
    override suspend fun existingSourceKeys(keys: List<String>): List<String>

    @Insert(onConflict = OnConflictStrategy.IGNORE)
    suspend fun insertSourceEntity(row: SyncedSource)

    @Query("SELECT MAX(provider_id) FROM synced_messages")
    override suspend fun maxProviderId(): Long?

    @Query("DELETE FROM synced_messages")
    override suspend fun clearSources()

    @Query("DELETE FROM synced_messages WHERE provider_id IS NOT NULL AND seq IS NOT NULL")
    override suspend fun clearUploadedProviderSources()

    @Query("SELECT * FROM commands WHERE command_id = :commandId")
    override suspend fun getCommand(commandId: String): CommandRow?

    @Insert(onConflict = OnConflictStrategy.REPLACE)
    suspend fun upsertCommandEntity(row: CommandRow)

    @Query("SELECT * FROM commands WHERE phase = :phase ORDER BY received_at_ms ASC")
    override suspend fun commandsInPhase(phase: String): List<CommandRow>

    @Query("SELECT * FROM commands WHERE pending_event_id IS NOT NULL AND dead_letter = 0 ORDER BY received_at_ms ASC")
    override suspend fun commandsWithPendingReport(): List<CommandRow>

    @Query("SELECT command_id FROM commands WHERE reported_state IS NULL AND dead_letter = 0 ORDER BY received_at_ms DESC LIMIT :limit")
    override suspend fun unreportedCommandIds(limit: Int): List<String>

    @Query("SELECT * FROM commands ORDER BY received_at_ms DESC LIMIT :limit")
    override suspend fun recentCommands(limit: Int): List<CommandRow>

    @Query(
        "DELETE FROM commands WHERE received_at_ms < :beforeMs AND (dead_letter = 1 OR (pending_event_id IS NULL AND reported_state IS NOT NULL))",
    )
    override suspend fun deleteFinishedCommandsBefore(beforeMs: Long)

    @Query("UPDATE commands SET text = '' WHERE received_at_ms < :beforeMs AND text != ''")
    override suspend fun clearCommandTextBefore(beforeMs: Long)

    @Insert
    suspend fun insertSendLogEntity(row: SendLogRow)

    @Query("SELECT COUNT(*) FROM send_log WHERE at_ms > :sinceMs")
    override suspend fun countSendLogSince(sinceMs: Long): Int

    @Query("DELETE FROM send_log WHERE at_ms < :beforeMs")
    override suspend fun deleteSendLogBefore(beforeMs: Long)

    @Query("SELECT * FROM contact_edits WHERE edit_id = :editId")
    override suspend fun getContactEdit(editId: String): ContactEditRow?

    @Insert(onConflict = OnConflictStrategy.REPLACE)
    suspend fun upsertContactEditEntity(row: ContactEditRow)

    @Query("SELECT * FROM contact_edits WHERE phase = :phase ORDER BY received_at_ms ASC")
    override suspend fun contactEditsInPhase(phase: String): List<ContactEditRow>

    @Query(
        "SELECT * FROM contact_edits WHERE state IS NOT NULL AND acked = 0 AND dead_letter = 0 ORDER BY received_at_ms ASC",
    )
    override suspend fun contactEditsToReport(): List<ContactEditRow>

    @Query("SELECT * FROM contact_edits ORDER BY received_at_ms DESC LIMIT :limit")
    override suspend fun recentContactEdits(limit: Int): List<ContactEditRow>

    @Query(
        "DELETE FROM contact_edits WHERE (acked = 1 OR dead_letter = 1) AND edit_id NOT IN " +
            "(SELECT edit_id FROM contact_edits ORDER BY received_at_ms DESC LIMIT :keep)",
    )
    override suspend fun pruneContactEdits(keep: Int)

    @Query("DELETE FROM contact_edits")
    suspend fun wipeContactEdits()

    @Query("DELETE FROM commands")
    suspend fun wipeCommands()

    @Query("DELETE FROM send_log")
    suspend fun wipeSendLog()

    @Query("DELETE FROM meta")
    suspend fun wipeMeta()

    override suspend fun putMeta(key: String, value: String) = putMetaEntry(MetaEntry(key, value))
    override suspend fun insertOutbox(row: OutboxRow) = insertOutboxEntity(row)
    override suspend fun insertSource(row: SyncedSource) = insertSourceEntity(row)
    override suspend fun upsertCommand(row: CommandRow) = upsertCommandEntity(row)
    override suspend fun insertSendLog(row: SendLogRow) = insertSendLogEntity(row)
    override suspend fun upsertContactEdit(row: ContactEditRow) = upsertContactEditEntity(row)
}

@Database(
    entities = [MetaEntry::class, OutboxRow::class, SyncedSource::class, CommandRow::class, SendLogRow::class, ContactEditRow::class],
    version = 2,
    exportSchema = true,
)
abstract class BridgeDatabase : RoomDatabase() {
    abstract fun dao(): BridgeDao
}
