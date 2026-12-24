package io.github.mrahmadt.handsetbridge.whatsapp

import io.github.mrahmadt.handsetbridge.protocol.FrameCodec
import io.github.mrahmadt.handsetbridge.send.WhatsAppOutcome
import io.github.mrahmadt.handsetbridge.testing.Phone
import io.github.mrahmadt.handsetbridge.testing.Wire
import io.github.mrahmadt.handsetbridge.testing.suspendTest
import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class WhatsAppCaptureTest {
    private val person = "191688800000001@lid"
    private val group = "15550100000-1600000000@g.us"

    private fun message(text: String?, timeMs: Long, sender: String? = null, key: String? = null) =
        RawMessage(text, timeMs, sender, key, noSender = sender == null && key == null)

    private fun conversation(
        jid: String? = person,
        messages: List<RawMessage>,
        title: String? = "Contact A",
        conversationTitle: String? = null,
        isGroup: Boolean = false,
        summary: Boolean = false,
    ) = RawConversation(jid, summary, isGroup, conversationTitle, title, "You", null, messages)

    @Test
    fun personChatMessagesUseTheJidAsAddressAndTheContactAsSender() {
        val parsed = WhatsAppParser.parse(
            conversation(
                messages = listOf(
                    message("hello", 1_000, sender = "Contact A", key = "k1"),
                    message("my answer", 2_000),
                ),
            ),
        )

        assertEquals(2, parsed.size)
        val incoming = parsed[0]
        assertEquals(person, incoming.chatJid)
        assertEquals("Contact A", incoming.chatTitle)
        assertNull(incoming.senderName)
        assertFalse(incoming.fromSelf)
        val own = parsed[1]
        assertTrue(own.fromSelf)
        assertNull(own.senderName)
    }

    @Test
    fun aPersonChatKeepsTheContactAsTitleAfterTheUserReplied() {
        // WhatsApp titles a re-posted person chat after its last sender, here the user's own reply.
        val parsed = WhatsAppParser.parse(
            conversation(
                title = "You",
                messages = listOf(message("hello", 1_000, "Contact A", "k1"), message("reply", 2_000, "You")),
            ),
        )
        assertEquals(listOf("Contact A", "Contact A"), parsed.map { it.chatTitle })
        assertTrue(parsed[1].fromSelf)

        val onlyOwn = WhatsAppParser.parse(conversation(title = "You", messages = listOf(message("reply", 2_000, "You"))))
        assertNull(onlyOwn.single().chatTitle)
    }

    @Test
    fun groupMessagesKeepTheGroupTitleAndEachSender() {
        val parsed = WhatsAppParser.parse(
            conversation(
                jid = group,
                title = "Contact B",
                conversationTitle = "Family (3 messages)",
                isGroup = true,
                messages = listOf(message("hi all", 1_000, sender = "Contact B", key = "kb")),
            ),
        ).single()

        assertEquals(group, parsed.chatJid)
        assertEquals("Family", parsed.chatTitle)
        assertEquals("Contact B", parsed.senderName)
    }

    @Test
    fun ignoresSummariesUnknownChatsAndEmptyMessages() {
        val one = listOf(message("x", 1_000, sender = "A", key = "a"))
        assertTrue(WhatsAppParser.parse(conversation(summary = true, messages = one)).isEmpty())
        assertTrue(WhatsAppParser.parse(conversation(jid = null, messages = one)).isEmpty())
        assertTrue(WhatsAppParser.parse(conversation(jid = "status@broadcast", messages = one)).isEmpty())
        assertTrue(WhatsAppParser.parse(conversation(jid = "120363000000000000@newsletter", messages = one)).isEmpty())
        assertTrue(
            WhatsAppParser.parse(
                conversation(messages = listOf(message(null, 1_000, "A", "a"), message("", 1_000, "A", "a"), message("t", 0, "A", "a"))),
            ).isEmpty(),
        )
    }

    @Test
    fun messageKeysAreValidAndStableAcrossRepostsAndRenames() {
        val first = WhatsAppParser.parse(conversation(messages = listOf(message("hello", 1_000, "Contact A", "k1")))).single()
        val renamed = WhatsAppParser.parse(
            conversation(title = "Renamed", messages = listOf(message("hello", 1_000, "Renamed", "k9"))),
        ).single()
        val other = WhatsAppParser.parse(conversation(messages = listOf(message("hello!", 1_000, "Contact A", "k1")))).single()

        assertTrue(FrameCodec.isValidMessageKey(first.messageKey))
        assertEquals(first.messageKey, renamed.messageKey)
        assertNotEquals(first.messageKey, other.messageKey)
    }

    @Test
    fun capturesWaitForTheLineThenUploadOnceWithWhatsAppFields() = suspendTest {
        val phone = Phone()
        phone.policy.whatsApp = true
        val parsed = WhatsAppParser.parse(
            conversation(messages = listOf(message("hello", phone.clock.wall - 5_000, "Contact A", "k1"))),
        )

        assertEquals(0, phone.capture.capture(parsed))
        assertTrue(phone.store.outboxRows().isEmpty())

        phone.connect(whatsapp = Wire.WHATSAPP_BINDING)
        phone.capture.capture(parsed)

        val uploads = phone.upserts().map { it.getJSONObject("message") }.filter { it.optString("channel") == "whatsapp" }
        assertEquals(1, uploads.size)
        val upload = uploads.single()
        assertEquals("wa_1", upload.getString("sim_id"))
        assertEquals(person, upload.getString("address_original"))
        assertEquals("incoming", upload.getString("direction"))
        assertEquals("Contact A", upload.getString("chat_title"))
        assertFalse(upload.has("sender_name"))
        assertFalse(upload.getBoolean("read"))
        assertEquals("hello", upload.getString("body"))
    }

    @Test
    fun aRepliedEchoOfAnAlreadyUploadedCommandIsNotUploadedAgain() = suspendTest {
        val phone = Phone()
        phone.policy.whatsApp = true
        phone.policy.whatsAppSending = true
        phone.connect(whatsapp = Wire.WHATSAPP_BINDING)
        phone.receive(Wire.whatsAppCommand("cmd-w", phone.clock.wall + 60_000, recipient = person, text = "on my way"))
        phone.executor.onWhatsAppOutcome("cmd-w", WhatsAppOutcome.Submitted)

        val echo = WhatsAppParser.parse(conversation(messages = listOf(message("on my way", phone.clock.wall))))
        phone.capture.capture(echo)

        val bodies = phone.store.outboxRows().map { JSONObject(it.payload) }.filter { it.optString("body") == "on my way" }
        assertEquals(listOf("ccmd-w"), bodies.map { it.getString("message_key") })
    }
}
