package org.example.yana.probe

import android.database.SQLException
import android.content.Context
import org.json.JSONObject
import androidx.test.platform.app.InstrumentationRegistry
import org.junit.After
import org.junit.Assert.*
import org.junit.Before
import org.junit.Test
import java.util.UUID

class ProbeStoreTest {
    private val context = InstrumentationRegistry.getInstrumentation().targetContext
    private lateinit var store: ProbeStore
    private lateinit var databaseName: String

    @Before fun createIsolatedStore() {
        databaseName = "test-${UUID.randomUUID()}.db"
        store = ProbeStore(context, databaseName)
    }

    @After fun deleteIsolatedStore() {
        store.close()
        check(context.deleteDatabase(databaseName))
    }

    @Test fun failedWindowChangePreservesEntireCheckpoint() {
        store.beginScan(30, 10_000_000_000L)
        store.checkpoint(9_000_000_000L, 42L)
        val previousSince = store.meta("scan_since")
        store.writableDatabase.execSQL("""
            CREATE TEMP TRIGGER fail_scan BEFORE INSERT ON meta
            WHEN NEW.name='cursor_id'
            BEGIN SELECT RAISE(ABORT, 'synthetic checkpoint failure'); END
        """.trimIndent())
        try {
            store.beginScan(90, 11_000_000_000L)
            fail("Expected injected storage failure")
        } catch (_: SQLException) {
            assertEquals("30", store.meta("scan_days"))
            assertEquals(previousSince, store.meta("scan_since"))
            assertEquals("9000000000", store.meta("cursor_date"))
            assertEquals("42", store.meta("cursor_id"))
        } finally {
            store.writableDatabase.execSQL("DROP TRIGGER fail_scan")
        }
        store.beginScan(90, 11_000_000_000L)
        assertEquals("90", store.meta("scan_days"))
        assertEquals((11_000_000_000L - 90 * 86_400_000L).toString(), store.meta("scan_since"))
        assertEquals("-1", store.meta("cursor_date"))
        assertEquals("-1", store.meta("cursor_id"))
    }

    @Test fun resumesCheckpointAndDeduplicatesAcrossReopen() {
        store.beginScan(90, 10_000_000_000L)
        store.checkpoint(9_000_000_000L, 42L)
        val since = store.meta("scan_since")
        store.provider("a".repeat(64), 42L, 1, 0)
        val originalEvent = requireNotNull(store.next())
        store.close()
        store = ProbeStore(context, databaseName)
        store.beginScan(90, 11_000_000_000L)
        assertEquals(since, store.meta("scan_since"))
        assertEquals("9000000000", store.meta("cursor_date"))
        assertEquals("42", store.meta("cursor_id"))
        store.provider("a".repeat(64), 100L, 1, 1)
        assertEquals(originalEvent, store.next())
        store.ack(originalEvent.first)
        assertNull(store.next())
    }

    @Test fun attemptRecoveryPreservesUnknownUntilAllResultsArrive() {
        val command = UUID.randomUUID().toString()
        store.prepareSend(command, 7, 2)
        store.close()
        store = ProbeStore(context, databaseName)
        store.recoverAttempts()
        fun state(): String = store.readableDatabase.rawQuery(
            "SELECT state FROM commands WHERE id=?", arrayOf(command)
        ).use { it.moveToFirst(); it.getString(0) }
        assertEquals("outcome-unknown", state())
        store.result(command, 0, false, -1)
        assertEquals("outcome-unknown", state())
        store.result(command, 1, false, -1)
        assertEquals("submitted", state())
        store.result(command, 0, true, 0)
        assertEquals("submitted", state())
        store.result(command, 1, true, 0)
        assertEquals("delivered", state())
    }

    @Test fun versionOneUpgradePreservesEvidenceWithoutInventingTimestamps() {
        context.openOrCreateDatabase(databaseName, Context.MODE_PRIVATE, null).use { db ->
            db.execSQL("CREATE TABLE meta (name TEXT PRIMARY KEY, value TEXT NOT NULL)")
            db.execSQL("CREATE TABLE messages (fingerprint TEXT PRIMARY KEY, provider_id INTEGER NOT NULL, direction INTEGER NOT NULL, read_state INTEGER NOT NULL)")
            db.execSQL("CREATE TABLE outbox (seq INTEGER PRIMARY KEY AUTOINCREMENT, payload TEXT NOT NULL)")
            db.execSQL("CREATE TABLE commands (id TEXT PRIMARY KEY, subscription INTEGER NOT NULL, created INTEGER NOT NULL, state TEXT NOT NULL)")
            db.execSQL("CREATE TABLE parts (command_id TEXT NOT NULL, part INTEGER NOT NULL, sent INTEGER, delivery INTEGER, PRIMARY KEY(command_id,part))")
            db.execSQL("INSERT INTO meta VALUES ('stream','legacy-stream')")
            db.execSQL("INSERT INTO meta VALUES ('fingerprint_key','private-key-sentinel')")
            db.execSQL("INSERT INTO commands VALUES ('legacy-send',2,1234,'failed')")
            db.execSQL("INSERT INTO parts VALUES ('legacy-send',0,111,NULL)")
            db.execSQL("INSERT INTO outbox (seq,payload) VALUES (73,'legacy-pending-event')")
            db.version = 1
        }
        val report = store.diagnostics()
        val command = report.getJSONArray("commands").getJSONObject(0)
        val part = command.getJSONArray("parts").getJSONObject(0)
        assertEquals("failed", command.getString("state"))
        assertEquals(111, part.getInt("sent_result_code"))
        assertTrue(part.isNull("sent_radio_error_code"))
        assertTrue(part.isNull("sent_observed_at_ms"))
        assertTrue(part.isNull("delivery_observed_at_ms"))
        assertEquals("legacy-stream", store.stream())
        assertEquals("private-key-sentinel", store.meta("fingerprint_key"))
        assertEquals(73L to "legacy-pending-event", store.next())
        store.ack(73)
        store.event("heartbeat")
        assertEquals(74L, store.next()?.first)
    }

    @Test fun perPartDiagnosticValuesSurviveReopenAndLateDelivery() {
        store.prepareSend("failed-send", 2, 1)
        store.result("failed-send", 0, false, 111, radioError = 38, observedAt = 1234)
        store.prepareSend("delivered-send", 2, 1)
        store.result("delivered-send", 0, false, -1, observedAt = 2345)
        store.result("delivered-send", 0, true, 0, observedAt = 3456)
        store.close()
        store = ProbeStore(context, databaseName)
        val commands = store.diagnostics().getJSONArray("commands")
        val byId = (0 until commands.length()).associate {
            val command = commands.getJSONObject(it)
            command.getString("command_id") to command
        }
        val failure = requireNotNull(byId["failed-send"])
        val failurePart = failure.getJSONArray("parts").getJSONObject(0)
        assertEquals("failed", failure.getString("state"))
        assertEquals(111, failurePart.getInt("sent_result_code"))
        assertEquals(38, failurePart.getInt("sent_radio_error_code"))
        assertEquals(1234L, failurePart.getLong("sent_observed_at_ms"))
        val delivered = requireNotNull(byId["delivered-send"])
        val deliveredPart = delivered.getJSONArray("parts").getJSONObject(0)
        assertEquals("delivered", delivered.getString("state"))
        assertEquals(-1, deliveredPart.getInt("sent_result_code"))
        assertTrue(deliveredPart.isNull("sent_radio_error_code"))
        assertEquals(2345L, deliveredPart.getLong("sent_observed_at_ms"))
        assertEquals(0, deliveredPart.getInt("delivery_status"))
        assertEquals(3456L, deliveredPart.getLong("delivery_observed_at_ms"))
    }

    @Test fun reportExcludesPrivateMetadataAndPendingPayloads() {
        store.setMeta("fingerprint_key", "private-key-sentinel")
        store.setMeta("endpoint", "private-endpoint-sentinel")
        store.provider("private-fingerprint-sentinel", 42, 1, 0)
        store.event("heartbeat", JSONObject().put("body", "private-body-sentinel")
            .put("recipient", "private-recipient-sentinel").put("token", "private-token-sentinel"))
        store.prepareSend("synthetic-command", 2, 1)
        val report = DiagnosticReport.create(context, store)
        assertEquals(setOf("report_schema", "generated_at", "app_version", "device",
            "default_sms_package", "permissions", "capture_running", "storage"),
            report.keys().asSequence().toSet())
        assertFalse(report.toString().contains("sentinel"))
        val storage = report.getJSONObject("storage")
        assertEquals(setOf("database_version", "last_complete_scan", "provider_incoming",
            "provider_outgoing", "pending_telemetry", "total_commands", "command_limit",
            "commands_truncated", "commands"), storage.keys().asSequence().toSet())
        assertEquals(3L, storage.getLong("pending_telemetry"))
        assertEquals(1L, storage.getLong("provider_incoming"))
        assertTrue(storage.getJSONArray("commands").getJSONObject(0)
            .getJSONArray("parts").getJSONObject(0).isNull("sent_result_code"))
    }

    @Test fun reportDeclaresTruncationWithoutDeletingHistory() {
        repeat(101) { index ->
            store.prepareSend("command-$index", 2, 1)
            store.writableDatabase.execSQL("UPDATE commands SET created=? WHERE id=?",
                arrayOf<Any>(index, "command-$index"))
        }
        val report = store.diagnostics()
        assertEquals(101, report.getInt("total_commands"))
        assertTrue(report.getBoolean("commands_truncated"))
        val included = report.getJSONArray("commands")
        assertEquals(100, included.length())
        assertEquals("command-100", included.getJSONObject(0).getString("command_id"))
        assertEquals("command-1", included.getJSONObject(99).getString("command_id"))
        assertEquals(101L, store.readableDatabase.rawQuery("SELECT count(*) FROM commands", null).use {
            it.moveToFirst(); it.getLong(0)
        })
    }
}
