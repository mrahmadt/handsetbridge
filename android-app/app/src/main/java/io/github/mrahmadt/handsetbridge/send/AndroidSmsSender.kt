package io.github.mrahmadt.handsetbridge.send

import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import android.net.Uri
import android.telephony.SmsManager

/** Sends through the subscription-specific [SmsManager]; result PendingIntents carry command id and part index. */
class AndroidSmsSender(private val context: Context) : SmsSender {
    private fun manager(subscriptionId: Int): SmsManager =
        context.getSystemService(SmsManager::class.java).createForSubscriptionId(subscriptionId)

    override fun split(subscriptionId: Int, text: String): List<String> =
        manager(subscriptionId).divideMessage(text)

    override fun send(commandId: String, subscriptionId: Int, recipient: String, parts: List<String>) {
        val manager = manager(subscriptionId)
        val sent = ArrayList<PendingIntent>(parts.size)
        val delivered = ArrayList<PendingIntent>(parts.size)
        parts.indices.forEach { index ->
            sent += resultIntent(commandId, index, parts.size, SmsResultReceiver.KIND_SENT)
            delivered += resultIntent(commandId, index, parts.size, SmsResultReceiver.KIND_DELIVERY)
        }
        if (parts.size == 1) {
            manager.sendTextMessage(recipient, null, parts[0], sent[0], delivered[0])
        } else {
            manager.sendMultipartTextMessage(recipient, null, ArrayList(parts), sent, delivered)
        }
    }

    // The data URI keeps each (command, part, kind) PendingIntent distinct; the system fills in
    // the delivery report PDU, so the intent must be mutable (and is explicit, as required).
    private fun resultIntent(commandId: String, index: Int, total: Int, kind: String): PendingIntent {
        val intent = Intent(context, SmsResultReceiver::class.java)
            .setData(Uri.parse("handsetbridge://sms/$commandId/$index/$kind"))
            .putExtra(SmsResultReceiver.EXTRA_COMMAND_ID, commandId)
            .putExtra(SmsResultReceiver.EXTRA_PART, index)
            .putExtra(SmsResultReceiver.EXTRA_TOTAL, total)
            .putExtra(SmsResultReceiver.EXTRA_KIND, kind)
        return PendingIntent.getBroadcast(
            context,
            0,
            intent,
            PendingIntent.FLAG_MUTABLE or PendingIntent.FLAG_UPDATE_CURRENT,
        )
    }
}
