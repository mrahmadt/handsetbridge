package io.github.mrahmadt.handsetbridge.send

import android.app.Activity
import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.telephony.SmsMessage
import io.github.mrahmadt.handsetbridge.app.BridgeApp
import io.github.mrahmadt.handsetbridge.net.Tick
import kotlinx.coroutines.launch

/** Receives per-part sent and delivery results from the radio and records them on the command row. */
class SmsResultReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        val commandId = intent.getStringExtra(EXTRA_COMMAND_ID) ?: return
        val part = intent.getIntExtra(EXTRA_PART, -1)
        val total = intent.getIntExtra(EXTRA_TOTAL, -1)
        if (part < 0 || total <= 0) return
        val now = System.currentTimeMillis()
        val event = when (intent.getStringExtra(EXTRA_KIND)) {
            KIND_SENT -> PartEvent.Sent(part, resultCode, now)
            KIND_DELIVERY -> deliveryEvent(intent, part, now) ?: return
            else -> return
        }
        val pending = goAsync()
        val graph = (context.applicationContext as BridgeApp).graph
        graph.scope.launch {
            try {
                graph.executor.onPartEvent(commandId, total, event)
                graph.signal(Tick.REPORTS_CHANGED)
            } finally {
                pending.finish()
            }
        }
    }

    /** Only final statuses count: 0x00–0x1F delivered, 0x40+ permanent failure, anything else is still in progress. */
    private fun deliveryEvent(intent: Intent, part: Int, now: Long): PartEvent.Delivery? {
        val pdu = intent.getByteArrayExtra("pdu")
        val format = intent.getStringExtra("format")
        val status = try {
            if (pdu == null) null else SmsMessage.createFromPdu(pdu, format)?.status
        } catch (_: RuntimeException) {
            null
        }
        return when {
            status == null -> if (resultCode == Activity.RESULT_OK) null else PartEvent.Delivery(part, false, now)
            status < 0x20 -> PartEvent.Delivery(part, true, now)
            status >= 0x40 -> PartEvent.Delivery(part, false, now)
            else -> null
        }
    }

    companion object {
        const val EXTRA_COMMAND_ID = "command_id"
        const val EXTRA_PART = "part"
        const val EXTRA_TOTAL = "total"
        const val EXTRA_KIND = "kind"
        const val KIND_SENT = "sent"
        const val KIND_DELIVERY = "delivery"
    }
}
