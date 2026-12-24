package io.github.mrahmadt.handsetbridge.whatsapp

import android.app.Notification
import android.app.PendingIntent
import android.app.Person
import android.app.RemoteInput
import android.content.Intent
import android.os.Bundle
import android.service.notification.NotificationListenerService
import android.service.notification.StatusBarNotification
import io.github.mrahmadt.handsetbridge.app.BridgeApp
import io.github.mrahmadt.handsetbridge.net.Tick
import kotlinx.coroutines.launch

/**
 * Captures WhatsApp messages from WhatsApp's own notifications and replies through their Reply
 * action. Notifications of every other app are ignored. WhatsApp posts nothing for chats that are
 * muted or open on screen, so those messages are never seen.
 */
class WhatsAppNotificationListener : NotificationListenerService() {
    override fun onListenerConnected() {
        instance = this
        activeWhatsApp().forEach(::handle)
    }

    override fun onListenerDisconnected() {
        if (instance === this) instance = null
    }

    override fun onDestroy() {
        if (instance === this) instance = null
        super.onDestroy()
    }

    override fun onNotificationPosted(sbn: StatusBarNotification) {
        if (sbn.packageName == WhatsApp.PACKAGE) handle(sbn)
    }

    private fun handle(sbn: StatusBarNotification) {
        val graph = (applicationContext as BridgeApp).graph
        if (!graph.settings.whatsAppEnabled()) return
        val messages = WhatsAppParser.parse(raw(sbn.notification))
        if (messages.isEmpty()) return
        graph.scope.launch {
            if (!graph.isPaired()) return@launch
            if (graph.whatsAppCapture.capture(messages) > 0) graph.signal(Tick.CAPTURED)
        }
    }

    private fun activeWhatsApp(): List<StatusBarNotification> = try {
        activeNotifications.orEmpty().filter { it.packageName == WhatsApp.PACKAGE }
    } catch (_: RuntimeException) {
        emptyList()
    }

    private fun conversation(jid: String): Notification? = activeWhatsApp()
        .map { it.notification }
        .firstOrNull { it.shortcutId == jid && it.flags and Notification.FLAG_GROUP_SUMMARY == 0 }

    fun canReply(jid: String): Boolean = conversation(jid)?.let(::replyAction) != null

    /** Fills WhatsApp's Reply action. False when nothing was handed to WhatsApp. */
    fun reply(jid: String, text: String): Boolean {
        val action = conversation(jid)?.let(::replyAction) ?: return false
        val inputs = action.remoteInputs
        val results = Bundle()
        inputs.filter { it.allowFreeFormInput }.forEach { results.putCharSequence(it.resultKey, text) }
        val fill = Intent()
        RemoteInput.addResultsToIntent(inputs, fill, results)
        RemoteInput.setResultsSource(fill, RemoteInput.SOURCE_FREE_FORM_INPUT)
        return try {
            action.actionIntent.send(this, 0, fill)
            true
        } catch (_: PendingIntent.CanceledException) {
            false
        }
    }

    /** Whether WhatsApp re-posted the chat's notification with [text] as one of the user's own messages. */
    fun echoed(jid: String, text: String, sinceMs: Long): Boolean {
        val notification = conversation(jid) ?: return false
        return WhatsAppParser.parse(raw(notification)).any { it.fromSelf && it.text == text && it.timeMs >= sinceMs }
    }

    private fun replyAction(notification: Notification): Notification.Action? =
        notification.actions.orEmpty().firstOrNull { action -> action.remoteInputs.orEmpty().any { it.allowFreeFormInput } }

    companion object {
        @Volatile
        var instance: WhatsAppNotificationListener? = null
            private set

        @Suppress("DEPRECATION") // the typed Bundle getters need API 33; minSdk is 31
        fun raw(notification: Notification): RawConversation {
            val extras = notification.extras
            val self = extras.getParcelable<Person>(Notification.EXTRA_MESSAGING_PERSON)
            val messages = extras.getParcelableArray(Notification.EXTRA_MESSAGES).orEmpty().mapNotNull { item ->
                val bundle = item as? Bundle ?: return@mapNotNull null
                val person = bundle.getParcelable<Person>("sender_person")
                val sender = bundle.getCharSequence("sender")
                RawMessage(
                    text = bundle.getCharSequence("text"),
                    timeMs = bundle.getLong("time"),
                    senderName = person?.name ?: sender,
                    senderKey = person?.key,
                    noSender = person == null && sender == null,
                )
            }
            return RawConversation(
                shortcutId = notification.shortcutId,
                isGroupSummary = notification.flags and Notification.FLAG_GROUP_SUMMARY != 0,
                isGroup = extras.getBoolean(Notification.EXTRA_IS_GROUP_CONVERSATION),
                conversationTitle = extras.getCharSequence(Notification.EXTRA_CONVERSATION_TITLE),
                title = extras.getCharSequence(Notification.EXTRA_TITLE),
                selfName = self?.name ?: extras.getCharSequence(Notification.EXTRA_SELF_DISPLAY_NAME),
                selfKey = self?.key,
                messages = messages,
            )
        }
    }
}
