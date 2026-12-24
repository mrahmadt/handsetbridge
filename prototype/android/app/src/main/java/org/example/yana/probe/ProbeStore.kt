package org.example.yana.probe

import android.content.ContentValues
import android.content.Context
import android.database.sqlite.SQLiteDatabase
import android.database.sqlite.SQLiteOpenHelper
import android.util.Base64
import org.json.JSONArray
import org.json.JSONObject
import java.security.SecureRandom
import java.util.UUID

class ProbeStore internal constructor(context: Context, databaseName: String = "probe.db") :
    SQLiteOpenHelper(context.applicationContext, databaseName, null, 2) {
    companion object {
        @Volatile private var instance: ProbeStore? = null
        fun get(context: Context): ProbeStore = instance ?: synchronized(this) {
            instance ?: ProbeStore(context).also { instance = it }
        }
    }

    override fun onCreate(db: SQLiteDatabase) {
        db.execSQL("CREATE TABLE meta (name TEXT PRIMARY KEY, value TEXT NOT NULL)")
        db.execSQL("CREATE TABLE messages (fingerprint TEXT PRIMARY KEY, provider_id INTEGER NOT NULL, direction INTEGER NOT NULL, read_state INTEGER NOT NULL)")
        db.execSQL("CREATE TABLE outbox (seq INTEGER PRIMARY KEY AUTOINCREMENT, payload TEXT NOT NULL)")
        db.execSQL("CREATE TABLE commands (id TEXT PRIMARY KEY, subscription INTEGER NOT NULL, created INTEGER NOT NULL, state TEXT NOT NULL)")
        db.execSQL("CREATE TABLE parts (command_id TEXT NOT NULL, part INTEGER NOT NULL, sent INTEGER, delivery INTEGER, sent_error INTEGER, sent_at INTEGER, delivery_at INTEGER, PRIMARY KEY(command_id,part))")
        putMeta(db, "stream", UUID.randomUUID().toString())
        val secret = ByteArray(32).also { SecureRandom().nextBytes(it) }
        putMeta(db, "fingerprint_key", Base64.encodeToString(secret, Base64.NO_WRAP))
    }

    override fun onUpgrade(db: SQLiteDatabase, oldVersion: Int, newVersion: Int) {
        check(oldVersion == 1 && newVersion == 2) { "Unsupported probe database upgrade; preserve the data." }
        db.execSQL("ALTER TABLE parts ADD COLUMN sent_error INTEGER")
        db.execSQL("ALTER TABLE parts ADD COLUMN sent_at INTEGER")
        db.execSQL("ALTER TABLE parts ADD COLUMN delivery_at INTEGER")
    }

    private fun putMeta(db: SQLiteDatabase, name: String, value: String) {
        db.insertWithOnConflict("meta", null, ContentValues().apply {
            put("name", name); put("value", value)
        }, SQLiteDatabase.CONFLICT_REPLACE)
    }

    fun meta(name: String): String? =
        readableDatabase.rawQuery("SELECT value FROM meta WHERE name=?", arrayOf(name)).use {
            if (it.moveToFirst()) it.getString(0) else null
        }

    fun setMeta(name: String, value: String) = putMeta(writableDatabase, name, value)
    fun beginScan(days: Int, now: Long) = transaction { db ->
        val window = days.toString()
        if (meta("scan_days") != window || meta("cursor_date") == null) {
            putMeta(db, "scan_days", window)
            putMeta(db, "scan_since", (now - days * 86_400_000L).toString())
            putMeta(db, "cursor_date", "-1")
            putMeta(db, "cursor_id", "-1")
        }
    }
    fun checkpoint(date: Long, id: Long) = transaction { db ->
        putMeta(db, "cursor_date", date.toString())
        putMeta(db, "cursor_id", id.toString())
    }
    fun key(): ByteArray = Base64.decode(requireNotNull(meta("fingerprint_key")), Base64.NO_WRAP)
    fun stream(): String = requireNotNull(meta("stream"))

    private fun <T> transaction(action: (SQLiteDatabase) -> T): T {
        val db = writableDatabase
        db.beginTransaction()
        try {
            val result = action(db)
            db.setTransactionSuccessful()
            return result
        } finally {
            db.endTransaction()
        }
    }

    private fun emit(db: SQLiteDatabase, kind: String, fields: JSONObject = JSONObject()) {
        val pending = db.rawQuery("SELECT count(*) FROM outbox", null).use {
            it.moveToFirst(); it.getLong(0)
        }
        check(pending < 50000) { "Probe outbox full. Connect the sink before continuing." }
        val seq = db.insertOrThrow("outbox", null, ContentValues().apply { put("payload", "") })
        fields.put("v", 1).put("stream_id", stream()).put("seq", seq)
            .put("kind", kind).put("observed_at", System.currentTimeMillis())
        db.update("outbox", ContentValues().apply { put("payload", fields.toString()) },
            "seq=?", arrayOf(seq.toString()))
    }

    fun event(kind: String, fields: JSONObject = JSONObject()) = transaction { emit(it, kind, fields) }

    fun provider(fingerprint: String, providerId: Long, direction: Int, read: Int) = transaction { db ->
        val inserted = db.insertWithOnConflict("messages", null, ContentValues().apply {
            put("fingerprint", fingerprint); put("provider_id", providerId)
            put("direction", direction); put("read_state", read)
        }, SQLiteDatabase.CONFLICT_IGNORE)
        if (inserted != -1L) emit(db, "provider", JSONObject().put("fingerprint", fingerprint).put("count", 1))
        else db.update("messages", ContentValues().apply {
            put("provider_id", providerId); put("read_state", read)
        }, "fingerprint=?", arrayOf(fingerprint))
    }

    fun next(): Pair<Long, String>? =
        readableDatabase.rawQuery("SELECT seq,payload FROM outbox ORDER BY seq LIMIT 1", null).use {
            if (it.moveToFirst()) Pair(it.getLong(0), it.getString(1)) else null
        }

    fun ack(seq: Long) {
        writableDatabase.delete("outbox", "seq=?", arrayOf(seq.toString()))
    }

    fun prepareSend(id: String, subscription: Int, parts: Int) = transaction { db ->
        db.insertOrThrow("commands", null, ContentValues().apply {
            put("id", id); put("subscription", subscription)
            put("created", System.currentTimeMillis()); put("state", "attempting")
        })
        repeat(parts) { part ->
            db.insertOrThrow("parts", null, ContentValues().apply {
                put("command_id", id); put("part", part)
            })
        }
        emit(db, "send", JSONObject().put("command_id", id).put("state", "attempting").put("parts", parts))
    }

    fun mark(id: String, state: String) = transaction { db ->
        val changed = db.update("commands", ContentValues().apply { put("state", state) },
            "id=? AND state<>?", arrayOf(id, state))
        if (changed > 0) emit(db, "send", JSONObject().put("command_id", id).put("state", state))
    }

    fun result(
        id: String, part: Int, delivery: Boolean, code: Int,
        radioError: Int? = null, observedAt: Long = System.currentTimeMillis()
    ) = transaction { db ->
        val column = if (delivery) "delivery" else "sent"
        val changed = db.update("parts", ContentValues().apply {
            put(column, code)
            put(if (delivery) "delivery_at" else "sent_at", observedAt)
            if (!delivery) {
                if (radioError == null) putNull("sent_error") else put("sent_error", radioError)
            }
        },
            "command_id=? AND part=?", arrayOf(id, part.toString()))
        check(changed == 1) { "Unrecognized send callback" }
        val sent = mutableListOf<Int?>()
        val delivered = mutableListOf<Int?>()
        db.rawQuery("SELECT sent,delivery FROM parts WHERE command_id=? ORDER BY part", arrayOf(id)).use { rows ->
            while (rows.moveToNext()) {
                sent += if (rows.isNull(0)) null else rows.getInt(0)
                delivered += if (rows.isNull(1)) null else rows.getInt(1)
            }
        }
        val outcome = ProbeLogic.outcome(sent, delivered)
        // A late partial callback cannot erase a previously established unknown outcome.
        if (outcome != "attempting") {
            val changedState = db.update("commands", ContentValues().apply { put("state", outcome) },
                "id=? AND state<>?", arrayOf(id, outcome))
            if (changedState > 0) emit(db, "send", JSONObject().put("command_id", id).put("state", outcome))
        }
    }

    fun recoverAttempts() {
        val ids = readableDatabase.rawQuery("SELECT id FROM commands WHERE state='attempting'", null).use { rows ->
            buildList { while (rows.moveToNext()) add(rows.getString(0)) }
        }
        ids.forEach { mark(it, "outcome-unknown") }
    }

    fun summary(): String {
        fun count(sql: String) = readableDatabase.rawQuery(sql, null).use { it.moveToFirst(); it.getLong(0) }
        val states = readableDatabase.rawQuery("SELECT state,count(*) FROM commands GROUP BY state", null).use { rows ->
            buildList { while (rows.moveToNext()) add("${rows.getString(0)}: ${rows.getLong(1)}") }.joinToString(", ")
        }
        return "Provider incoming: ${count("SELECT count(*) FROM messages WHERE direction=1")}\n" +
            "Provider outgoing: ${count("SELECT count(*) FROM messages WHERE direction=2")}\n" +
            "Pending telemetry: ${count("SELECT count(*) FROM outbox")}\n" +
            "Last complete scan: ${meta("scan_complete") ?: "not yet"}\n" +
            "Test commands: ${states.ifEmpty { "none" }}"
    }

    private fun recentCommands(db: SQLiteDatabase, limit: Int): JSONArray {
        val commands = JSONArray()
        db.rawQuery(
            "SELECT id,subscription,created,state FROM commands ORDER BY created DESC,id DESC LIMIT ?",
            arrayOf(limit.toString())
        ).use { rows ->
            while (rows.moveToNext()) {
                val parts = JSONArray()
                db.rawQuery(
                    "SELECT part,sent,sent_error,sent_at,delivery,delivery_at FROM parts WHERE command_id=? ORDER BY part",
                    arrayOf(rows.getString(0))
                ).use { results ->
                    while (results.moveToNext()) {
                        val part = JSONObject().put("part_index", results.getInt(0))
                        listOf("sent_result_code", "sent_radio_error_code", "sent_observed_at_ms",
                            "delivery_status", "delivery_observed_at_ms").forEachIndexed { index, name ->
                            part.put(name, if (results.isNull(index + 1)) JSONObject.NULL else results.getLong(index + 1))
                        }
                        parts.put(part)
                    }
                }
                commands.put(JSONObject().put("command_id", rows.getString(0))
                    .put("subscription_id", rows.getInt(1)).put("created_at_ms", rows.getLong(2))
                    .put("state", rows.getString(3)).put("parts", parts))
            }
        }
        return commands
    }

    fun diagnostics(): JSONObject = transaction { db ->
        fun count(sql: String) = db.rawQuery(sql, null).use { it.moveToFirst(); it.getLong(0) }
        val total = count("SELECT count(*) FROM commands")
        JSONObject().put("database_version", db.version)
            .put("last_complete_scan", meta("scan_complete") ?: JSONObject.NULL)
            .put("provider_incoming", count("SELECT count(*) FROM messages WHERE direction=1"))
            .put("provider_outgoing", count("SELECT count(*) FROM messages WHERE direction=2"))
            .put("pending_telemetry", count("SELECT count(*) FROM outbox"))
            .put("total_commands", total).put("command_limit", 100)
            .put("commands_truncated", total > 100)
            .put("commands", recentCommands(db, 100))
    }

    fun latestSendSummary(): String {
        val command = recentCommands(readableDatabase, 1).optJSONObject(0)
            ?: return "No test sends recorded."
        fun value(part: JSONObject, field: String) =
            if (part.isNull(field)) "not recorded" else part.get(field).toString()
        fun time(part: JSONObject, field: String) =
            if (part.isNull(field)) "not recorded"
            else java.time.Instant.ofEpochMilli(part.getLong(field)).toString()
        val parts = command.getJSONArray("parts")
        return buildString {
            append("Latest test: ${command.getString("state")}\n")
            append("Subscription: ${command.getInt("subscription_id")}\n")
            repeat(parts.length()) { index ->
                val part = parts.getJSONObject(index)
                append("Part ${part.getInt("part_index") + 1}: sent result ${value(part, "sent_result_code")}; radio error ${value(part, "sent_radio_error_code")}\n")
                append("Sent callback (UTC): ${time(part, "sent_observed_at_ms")}\n")
                append("Delivery status: ${value(part, "delivery_status")}; callback (UTC): ${time(part, "delivery_observed_at_ms")}\n")
            }
            append("Delivered means carrier confirmation, not a read receipt. Missing values are not proof of failure.")
        }
    }
}
