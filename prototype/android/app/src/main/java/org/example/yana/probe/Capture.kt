package org.example.yana.probe

import android.app.PendingIntent
import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.database.SQLException
import android.net.Uri
import android.os.Bundle
import android.provider.Telephony
import android.telephony.SmsMessage
import android.util.Log
import org.json.JSONObject
import java.util.concurrent.Executors

object ProbeRuntime {
    val io = Executors.newSingleThreadScheduledExecutor()
    @Volatile var status = "Stopped. No remote send capability."
    @Volatile var error = ""
    @Volatile var serviceRunning = false
    @Volatile var sending = false
    @Volatile var scanRunning = false
    @Volatile var processInitialized = false

    fun guarded(action: () -> Unit) {
        try {
            action()
        } catch (_: SecurityException) {
            fail("Permission denied. Check grants using the normal installation route.")
        } catch (_: SQLException) {
            fail("Local storage operation failed. Stop this run and preserve its metadata.")
        } catch (_: IllegalStateException) {
            fail("Probe state or storage budget rejected the operation. Stop and inspect diagnostics.")
        } catch (_: IllegalArgumentException) {
            fail("The platform rejected a probe argument. Stop and record the failing step.")
        }
    }

    fun fail(message: String) {
        error = message
        Log.e("YanaProbe", message)
    }
}

object Capture {
    fun scan(context: Context, days: Int) {
        require(days in 1..36500)
        if (ProbeRuntime.scanRunning) return
        ProbeRuntime.scanRunning = true
        try {
            ProbeStore.get(context).beginScan(days, System.currentTimeMillis())
            page(context.applicationContext)
        } catch (e: RuntimeException) {
            ProbeRuntime.scanRunning = false
            throw e
        }
    }

    private fun page(context: Context) {
        try {
            val store = ProbeStore.get(context)
            val since = requireNotNull(store.meta("scan_since"))
            val date = requireNotNull(store.meta("cursor_date"))
            val id = requireNotNull(store.meta("cursor_id"))
            val columns = arrayOf("_id", "address", "date", "type", "body", "sub_id", "read")
            val args = Bundle().apply {
                putString(android.content.ContentResolver.QUERY_ARG_SQL_SELECTION,
                    "date >= ? AND (date > ? OR (date = ? AND _id > ?)) AND type IN (1,2)")
                putStringArray(android.content.ContentResolver.QUERY_ARG_SQL_SELECTION_ARGS, arrayOf(since, date, date, id))
                putString(android.content.ContentResolver.QUERY_ARG_SQL_SORT_ORDER, "date ASC, _id ASC")
                putInt(android.content.ContentResolver.QUERY_ARG_LIMIT, 200)
            }
            val cursor = context.contentResolver.query(Telephony.Sms.CONTENT_URI, columns, args, null)
                ?: error("SMS provider returned no cursor")
            var count = 0
            cursor.use { rows ->
                val key = store.key()
                while (count < 200 && rows.moveToNext()) {
                    val providerId = rows.getLong(0)
                    val timestamp = rows.getLong(2)
                    val direction = rows.getInt(3)
                    val fp = ProbeLogic.fingerprint(key, if (rows.isNull(5)) -1 else rows.getInt(5),
                        rows.getString(1).orEmpty(), timestamp, direction, rows.getString(4).orEmpty())
                    store.provider(fp, providerId, direction, rows.getInt(6))
                    // Replaying the last page after a crash is safe; fingerprint insert is idempotent.
                    store.checkpoint(timestamp, providerId)
                    count++
                }
            }
            if (count == 200) {
                ProbeRuntime.io.execute { ProbeRuntime.guarded { page(context) } }
            } else {
                store.setMeta("scan_complete", java.time.Instant.now().toString())
                store.writableDatabase.delete("meta", "name IN ('cursor_date','cursor_id')", null)
                ProbeRuntime.scanRunning = false
            }
        } catch (e: RuntimeException) {
            ProbeRuntime.scanRunning = false
            throw e
        }
    }
}

class IncomingReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        if (intent.action != Telephony.Sms.Intents.SMS_RECEIVED_ACTION) return
        if (!context.getSharedPreferences("probe", Context.MODE_PRIVATE).getBoolean("capture", false)) return
        val pending = goAsync()
        ProbeRuntime.io.execute {
            try {
                ProbeRuntime.guarded {
                    val parts = Telephony.Sms.Intents.getMessagesFromIntent(intent)
                    check(parts.isNotEmpty()) { "No SMS PDUs" }
                    val store = ProbeStore.get(context)
                    val fp = ProbeLogic.fingerprint(store.key(), intent.getIntExtra("subscription", -1),
                        parts[0].originatingAddress.orEmpty(), parts[0].timestampMillis, 1,
                        parts.joinToString("") { it.messageBody.orEmpty() })
                    store.event("incoming", JSONObject().put("fingerprint", fp).put("parts", parts.size))
                    val days = context.getSharedPreferences("probe", Context.MODE_PRIVATE).getInt("days", 90)
                    ProbeRuntime.io.schedule({ ProbeRuntime.guarded { Capture.scan(context, days) } },
                        2, java.util.concurrent.TimeUnit.SECONDS)
                }
            } finally {
                pending.finish()
            }
        }
    }
}

class SendResultReceiver : BroadcastReceiver() {
    companion object {
        internal fun callback(context: Context, command: String, part: Int, delivery: Boolean): PendingIntent {
            val kind = if (delivery) "DELIVERY" else "SENT"
            val intent = Intent(context, SendResultReceiver::class.java)
                .setAction("org.example.yana.probe.$kind")
                .setData(Uri.parse("yana-probe://callback/$command/$kind/$part"))
                .putExtra("command", command).putExtra("part", part)
            // Android fills in errorCode or the delivery PDU; keep the receiver and callback identity explicit.
            return PendingIntent.getBroadcast(context, 0, intent,
                PendingIntent.FLAG_MUTABLE or PendingIntent.FLAG_UPDATE_CURRENT)
        }
    }

    override fun onReceive(context: Context, intent: Intent) {
        val id = intent.getStringExtra("command") ?: return
        val part = intent.getIntExtra("part", -1)
        if (part < 0 || intent.action !in setOf("org.example.yana.probe.SENT", "org.example.yana.probe.DELIVERY")) return
        val sentCode = resultCode
        val delivery = intent.action == "org.example.yana.probe.DELIVERY"
        val observedAt = System.currentTimeMillis()
        val radioError = if (intent.hasExtra("errorCode")) intent.getIntExtra("errorCode", 0) else null
        val pending = goAsync()
        ProbeRuntime.io.execute {
            try {
                ProbeRuntime.guarded {
                    if (delivery) {
                        val pdu = intent.getByteArrayExtra("pdu")
                        val format = intent.getStringExtra("format")
                        if (pdu == null || format == null) {
                            ProbeRuntime.fail("Delivery report missing PDU/format; delivery remains unconfirmed.")
                        } else if (format != SmsMessage.FORMAT_3GPP) {
                            ProbeRuntime.fail("Unrecognized delivery report format; delivery remains unconfirmed.")
                        } else {
                            val sms = SmsMessage.createFromPdu(pdu, format)
                            if (sms == null || !sms.isStatusReportMessage || sms.status !in 0..255) {
                                ProbeRuntime.fail("Unparseable delivery report; delivery remains unconfirmed.")
                            } else ProbeStore.get(context).result(id, part, true, sms.status, observedAt = observedAt)
                        }
                    } else ProbeStore.get(context).result(id, part, false, sentCode, radioError, observedAt)
                }
            } finally {
                pending.finish()
            }
        }
    }
}
