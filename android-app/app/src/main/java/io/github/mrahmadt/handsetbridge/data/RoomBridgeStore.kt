package io.github.mrahmadt.handsetbridge.data

import android.content.Context
import androidx.room.Room
import androidx.room.withTransaction
import kotlinx.coroutines.channels.BufferOverflow
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.SharedFlow

class RoomBridgeStore(private val db: BridgeDatabase) : BridgeStore {
    private val changeSignal = MutableSharedFlow<Unit>(
        replay = 0,
        extraBufferCapacity = 1,
        onBufferOverflow = BufferOverflow.DROP_OLDEST,
    )
    override val changes: SharedFlow<Unit> = changeSignal

    override suspend fun <T> transaction(block: suspend StoreTx.() -> T): T {
        val result = db.withTransaction { db.dao().block() }
        changeSignal.tryEmit(Unit)
        return result
    }

    override suspend fun <T> read(block: suspend StoreTx.() -> T): T = db.withTransaction { db.dao().block() }

    override suspend fun wipe() {
        db.withTransaction {
            val dao = db.dao()
            dao.clearOutbox()
            dao.clearSources()
            dao.wipeCommands()
            dao.wipeSendLog()
            dao.wipeContactEdits()
            dao.wipeMeta()
        }
        changeSignal.tryEmit(Unit)
    }

    companion object {
        const val DATABASE_NAME = "handsetbridge.db"

        fun open(context: Context): RoomBridgeStore =
            RoomBridgeStore(
                Room.databaseBuilder(context.applicationContext, BridgeDatabase::class.java, DATABASE_NAME)
                    .addMigrations(*BridgeMigrations.ALL)
                    .build(),
            )
    }
}
