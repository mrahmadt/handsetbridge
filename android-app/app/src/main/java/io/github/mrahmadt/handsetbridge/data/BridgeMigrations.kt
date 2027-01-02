package io.github.mrahmadt.handsetbridge.data

import androidx.room.migration.Migration
import androidx.sqlite.db.SupportSQLiteDatabase

/** Schema migrations. The SQL must match the exported schema (`schemas/`) exactly; a test checks it. */
object BridgeMigrations {
    /** Version 2 adds the contact edit history. */
    val SQL_1_2 = listOf(
        "CREATE TABLE IF NOT EXISTS `contact_edits` (`edit_id` TEXT NOT NULL, `kind` TEXT NOT NULL, " +
            "`client_name` TEXT NOT NULL, `contact_key` TEXT NOT NULL, `expires_at_ms` INTEGER, `request_json` TEXT NOT NULL, " +
            "`received_at_ms` INTEGER NOT NULL, `phase` TEXT NOT NULL, `attempt_at_ms` INTEGER, `attempt_process` TEXT, " +
            "`state` TEXT, `reason` TEXT NOT NULL, `result_contact_key` TEXT NOT NULL, `contact_name` TEXT NOT NULL, " +
            "`summary` TEXT NOT NULL, `acked` INTEGER NOT NULL, `dead_letter` INTEGER NOT NULL, `finished_at_ms` INTEGER, " +
            "PRIMARY KEY(`edit_id`))",
        "CREATE INDEX IF NOT EXISTS `index_contact_edits_received_at_ms` ON `contact_edits` (`received_at_ms`)",
    )

    val MIGRATION_1_2 = object : Migration(1, 2) {
        override fun migrate(db: SupportSQLiteDatabase) {
            SQL_1_2.forEach(db::execSQL)
        }
    }

    val ALL: Array<Migration> = arrayOf(MIGRATION_1_2)
}
