package io.github.mrahmadt.handsetbridge.data

import java.io.File
import java.sql.Connection
import java.sql.DriverManager
import org.json.JSONObject
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

/** Runs the migrations on a real SQLite engine and compares the result with Room's exported schemas. */
class BridgeMigrationsTest {
    private val open = mutableListOf<Connection>()

    @After
    fun close() = open.forEach(Connection::close)

    private fun schema(version: Int): JSONObject {
        val path = "schemas/${BridgeDatabase::class.java.name}/$version.json"
        val file = listOf(File(path), File("app/$path")).first { it.exists() }
        return JSONObject(file.readText()).getJSONObject("database")
    }

    private fun database(): Connection {
        // The driver unpacks its native library; keep it inside the build directory.
        System.setProperty("org.sqlite.tmpdir", File("build/tmp/sqlite").apply { mkdirs() }.absolutePath)
        return DriverManager.getConnection("jdbc:sqlite::memory:").also { open += it }
    }

    private fun Connection.exec(sql: String) = createStatement().use { it.execute(sql) }

    private fun Connection.rows(sql: String): List<List<String?>> = createStatement().use { statement ->
        statement.executeQuery(sql).use { result ->
            val columns = result.metaData.columnCount
            buildList { while (result.next()) add((1..columns).map { result.getString(it) }) }
        }
    }

    private fun entities(schema: JSONObject): List<JSONObject> =
        schema.getJSONArray("entities").let { array -> (0 until array.length()).map { array.getJSONObject(it) } }

    private fun Connection.create(schema: JSONObject) {
        for (entity in entities(schema)) {
            val table = entity.getString("tableName")
            exec(entity.getString("createSql").replace("\${TABLE_NAME}", table))
            val indices = entity.optJSONArray("indices") ?: continue
            for (index in 0 until indices.length()) {
                exec(indices.getJSONObject(index).getString("createSql").replace("\${TABLE_NAME}", table))
            }
        }
    }

    /** Every column, index and key of the app's tables, as SQLite reports them. */
    private fun Connection.shape(): Map<String, List<List<String?>>> =
        rows("SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' AND name != 'room_master_table'")
            .map { it.single()!! }
            .associateWith { table ->
                rows("PRAGMA table_info(`$table`)") +
                    rows("PRAGMA index_list(`$table`)").sortedBy { it[1] }.flatMap { index ->
                        listOf(index.drop(1)) + rows("PRAGMA index_info(`${index[1]}`)")
                    }
            }

    @Test
    fun migratingFromVersion1KeepsEveryRowAndMatchesTheVersion2Schema() {
        val v1 = schema(1)
        val migrated = database().apply { create(v1) }
        val tables = entities(v1).map { it.getString("tableName") }
        for (entity in entities(v1)) {
            val fields = entity.getJSONArray("fields").let { array -> (0 until array.length()).map { array.getJSONObject(it) } }
            val values = fields.map { if (it.getString("affinity") == "INTEGER") "7" else "'${entity.getString("tableName")}-${it.getString("columnName")}'" }
            migrated.exec(
                "INSERT INTO `${entity.getString("tableName")}` (${fields.joinToString { "`${it.getString("columnName")}`" }}) " +
                    "VALUES (${values.joinToString()})",
            )
        }
        val before = tables.associateWith { migrated.rows("SELECT * FROM `$it`") }

        BridgeMigrations.SQL_1_2.forEach { migrated.exec(it) }

        assertEquals(before, tables.associateWith { migrated.rows("SELECT * FROM `$it`") })
        assertTrue(before.values.all { it.size == 1 })
        val latest = schema(2)
        assertEquals(latest.getInt("version"), BridgeMigrations.ALL.last().endVersion)
        assertEquals(database().apply { create(latest) }.shape(), migrated.shape())
    }
}
