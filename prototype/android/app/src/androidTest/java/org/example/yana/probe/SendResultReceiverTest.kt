package org.example.yana.probe

import android.content.Intent
import android.os.SystemClock
import androidx.test.platform.app.InstrumentationRegistry
import org.junit.Assert.*
import org.junit.Test
import java.util.UUID

class SendResultReceiverTest {
    @Test fun platformFillInErrorCodeReachesDurablePartRecord() {
        val context = InstrumentationRegistry.getInstrumentation().targetContext
        val store = ProbeStore.get(context)
        val command = UUID.randomUUID().toString()
        store.prepareSend(command, 2, 1)
        val callback = SendResultReceiver.callback(context, command, 0, false)
        val started = System.currentTimeMillis()
        try {
            // Exercise the real callback receiver, never SmsManager or a carrier.
            callback.send(context, 111, Intent().putExtra("errorCode", 38)
                .putExtra("command", "must-not-replace-the-bound-command").putExtra("part", 99))
            val deadline = SystemClock.elapsedRealtime() + 5000
            var received = false
            while (SystemClock.elapsedRealtime() < deadline) {
                received = store.readableDatabase.rawQuery(
                    "SELECT sent FROM parts WHERE command_id=?", arrayOf(command)
                ).use { it.moveToFirst() && !it.isNull(0) }
                if (received) break
                SystemClock.sleep(25)
            }
            assertTrue("Callback was not persisted", received)
            store.readableDatabase.rawQuery(
                "SELECT sent,sent_error,sent_at FROM parts WHERE command_id=?", arrayOf(command)
            ).use {
                assertTrue(it.moveToFirst())
                assertEquals(111, it.getInt(0))
                assertFalse("Platform errorCode extra was lost", it.isNull(1))
                assertEquals(38, it.getInt(1))
                assertTrue(it.getLong(2) >= started)
            }
        } finally {
            callback.cancel()
            val db = store.writableDatabase
            db.delete("outbox", "payload LIKE ?", arrayOf("%\"command_id\":\"$command\"%"))
            db.delete("parts", "command_id=?", arrayOf(command))
            db.delete("commands", "id=?", arrayOf(command))
        }
    }
}
