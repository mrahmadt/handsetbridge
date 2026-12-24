package org.example.yana.probe

import android.os.Build
import android.provider.Telephony
import androidx.test.platform.app.InstrumentationRegistry
import org.json.JSONArray
import org.junit.Assert.*
import org.junit.Test

class VirtualInboxTest {
    @Test fun exactCorpusMatchesProviderAndDurableCapture() {
        require(Build.HARDWARE in setOf("ranchu", "goldfish"))
        val instrumentation = InstrumentationRegistry.getInstrumentation()
        val context = instrumentation.targetContext
        val store = ProbeStore.get(context)
        val corpus = instrumentation.context.assets.open("lab-corpus.json").bufferedReader().use {
            JSONArray(it.readText())
        }
        val fields = arrayOf("_id", "address", "date", "type", "body", "sub_id")
        for (index in 0 until corpus.length()) {
            val text = corpus.getString(index)
            val rows = requireNotNull(context.contentResolver.query(
                Telephony.Sms.Inbox.CONTENT_URI, fields, "body=?", arrayOf(text), null))
            rows.use {
                assertEquals("Fixture $index missing/duplicated in default app's inbox", 1, it.count)
                assertTrue(it.moveToFirst())
                val sub = if (it.isNull(5)) -1 else it.getInt(5)
                val fp = ProbeLogic.fingerprint(store.key(), sub, it.getString(1), it.getLong(2),
                    it.getInt(3), it.getString(4))
                store.readableDatabase.rawQuery("SELECT provider_id, direction FROM messages WHERE fingerprint=?",
                    arrayOf(fp)).use { saved ->
                    assertTrue("Fixture $index missing from capture", saved.moveToFirst())
                    assertEquals(it.getLong(0), saved.getLong(0))
                    assertEquals(Telephony.Sms.MESSAGE_TYPE_INBOX, saved.getInt(1))
                }
            }
        }
    }
}
