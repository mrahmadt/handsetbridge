package io.github.mrahmadt.handsetbridge.whatsapp

import io.github.mrahmadt.handsetbridge.data.BridgeStore
import io.github.mrahmadt.handsetbridge.protocol.FrameCodec
import io.github.mrahmadt.handsetbridge.protocol.WhatsAppFields
import io.github.mrahmadt.handsetbridge.sync.MessageOutbox
import io.github.mrahmadt.handsetbridge.sync.NewMessage
import io.github.mrahmadt.handsetbridge.sync.SentEchoes
import java.security.MessageDigest

object WhatsApp {
    const val PACKAGE = "com.whatsapp"
    const val SIM_ID_META = "whatsapp.sim_id"

    private val CHAT_JID = Regex("^[0-9]{1,24}(-[0-9]{1,24})?@(s\\.whatsapp\\.net|lid|g\\.us)$")
    private val PHONE = Regex("^\\+[1-9][0-9]{5,14}$")

    /** A person or group chat; broadcast lists, status updates and channels are excluded. */
    fun isChatJid(value: String): Boolean = CHAT_JID.matches(value)

    /** The digits of a `+<country><number>` recipient, or null. */
    fun phoneDigits(recipient: String): String? = recipient.trim().takeIf(PHONE::matches)?.drop(1)

    fun isValidRecipient(recipient: String): Boolean = isChatJid(recipient) || phoneDigits(recipient) != null

    /** Text as a bubble shows it: WhatsApp renders `*bold*`, `_italic_`, `~strike~` and `` `code` `` without the markers. */
    fun bubbleText(text: String): String = text.filterNot { it in "*_~`" }.replace(WHITESPACE, " ").trim()

    private val WHITESPACE = Regex("\\s+")

    /** WhatsApp appends the unread count to a group's notification title: "Family (3 messages)". */
    fun groupTitle(title: String): String = title.replace(UNREAD_COUNT, "").ifEmpty { title }

    private val UNREAD_COUNT = Regex("\\s+\\(\\d+ [^()]+\\)$")
}

/** One message of a WhatsApp conversation notification, already read out of its `MessagingStyle` bundle. */
class RawMessage(
    val text: CharSequence?,
    val timeMs: Long,
    val senderName: CharSequence?,
    val senderKey: String?,
    /** True when the bundle had neither `sender` nor `sender_person`: MessagingStyle's "the user". */
    val noSender: Boolean,
)

/** The fields of a WhatsApp notification the capture needs, free of Android types so it can be unit-tested. */
class RawConversation(
    val shortcutId: String?,
    val isGroupSummary: Boolean,
    val isGroup: Boolean,
    val conversationTitle: CharSequence?,
    val title: CharSequence?,
    val selfName: CharSequence?,
    val selfKey: String?,
    val messages: List<RawMessage>,
)

class CapturedMessage(
    val chatJid: String,
    val chatTitle: String?,
    val senderName: String?,
    val fromSelf: Boolean,
    val text: String,
    val timeMs: Long,
) {
    /**
     * Stable across re-posts of the same notification, which repeat earlier messages. In a person
     * chat the direction already identifies the sender, so a renamed contact does not duplicate it.
     */
    val messageKey: String by lazy {
        val sender = when {
            fromSelf -> "\u0001self"
            chatJid.endsWith("@g.us") -> senderName.orEmpty()
            else -> ""
        }
        val digest = MessageDigest.getInstance("SHA-256")
            .digest("$chatJid\u0000$timeMs\u0000$sender\u0000$text".toByteArray(Charsets.UTF_8))
        "w$timeMs:" + digest.take(10).joinToString("") { "%02x".format(it) }
    }

    override fun toString(): String = "CapturedMessage(chat=[REDACTED], fromSelf=$fromSelf, timeMs=$timeMs, text=[REDACTED])"
}

object WhatsAppParser {
    /** Messages in a conversation notification; empty for group summaries and anything without a chat JID. */
    fun parse(raw: RawConversation): List<CapturedMessage> {
        if (raw.isGroupSummary) return emptyList()
        val jid = raw.shortcutId?.trim()?.takeIf(WhatsApp::isChatJid) ?: return emptyList()
        val group = raw.isGroup || jid.endsWith("@g.us")
        val selfName = raw.selfName?.toString()
        val fromSelf = raw.messages.map { message ->
            message.noSender ||
                (raw.selfKey != null && message.senderKey == raw.selfKey) ||
                (message.senderKey == null && selfName != null && message.senderName?.toString() == selfName)
        }
        // A person chat's notification title is whoever wrote last, which is "You" after a reply.
        val chatTitle = if (group) {
            (raw.conversationTitle ?: raw.title)?.toString()?.let(WhatsApp::groupTitle)
        } else {
            raw.conversationTitle?.toString()
                ?: raw.messages.withIndex().firstNotNullOfOrNull { (i, m) -> m.senderName?.toString()?.takeUnless { fromSelf[i] } }
                ?: raw.title?.toString()?.takeUnless { it == selfName }
        }?.let(FrameCodec::sanitizeName)
        return raw.messages.mapIndexedNotNull { i, message ->
            val text = message.text?.toString()?.takeIf { it.isNotEmpty() } ?: return@mapIndexedNotNull null
            if (message.timeMs <= 0) return@mapIndexedNotNull null
            // In a person chat the chat title already names the other side.
            val sender = if (fromSelf[i] || !group) null else message.senderName?.toString()
            CapturedMessage(
                chatJid = jid,
                chatTitle = chatTitle,
                senderName = sender?.let(FrameCodec::sanitizeName),
                fromSelf = fromSelf[i],
                text = FrameCodec.sanitizeBody(text),
                timeMs = message.timeMs,
            )
        }
    }
}

/**
 * Turns captured notification messages into outbox frames on the WhatsApp line. Until the gateway
 * has bound the line (`hello_ack.whatsapp`), captures wait in memory, since every frame must carry
 * the line's `sim_id` and a queued payload is never rewritten.
 */
class WhatsAppCapture(
    private val store: BridgeStore,
    private val outbox: MessageOutbox,
    private val maxPending: Int = 200,
) {
    private val pending = ArrayList<CapturedMessage>()

    suspend fun capture(messages: List<CapturedMessage>): Int {
        if (messages.isEmpty()) return 0
        val simId = store.read { getMeta(WhatsApp.SIM_ID_META) }
        if (simId == null) {
            synchronized(pending) {
                pending += messages
                if (pending.size > maxPending) pending.subList(0, pending.size - maxPending).clear()
            }
            return 0
        }
        return store.transaction { outbox.enqueueNew(this, messages.map { toNewMessage(it, simId) }) }
    }

    /** Records the line's `sim_id` from `hello_ack` and uploads anything captured before it was known. */
    suspend fun onLineBound(simId: String): Int {
        store.transaction { if (getMeta(WhatsApp.SIM_ID_META) != simId) putMeta(WhatsApp.SIM_ID_META, simId) }
        val waiting = synchronized(pending) { pending.toList().also { pending.clear() } }
        return capture(waiting)
    }

    private fun toNewMessage(message: CapturedMessage, simId: String): NewMessage {
        val payload = if (FrameCodec.addressFits(message.chatJid)) {
            FrameCodec.messagePayload(
                messageKey = message.messageKey,
                simId = simId,
                address = message.chatJid,
                direction = if (message.fromSelf) "outgoing" else "incoming",
                occurredAtMs = message.timeMs,
                read = message.fromSelf,
                body = message.text,
                whatsapp = WhatsAppFields(message.chatTitle, message.senderName),
            )
        } else {
            null
        }
        // A reply this app sent through the notification comes back as a "You" message; the
        // synthesized upload of that command and this capture must not both reach the gateway.
        val echo = if (message.fromSelf) SentEchoes.fingerprint(message.chatJid, message.text) else null
        return NewMessage(message.messageKey, null, message.timeMs, payload, echo)
    }
}
