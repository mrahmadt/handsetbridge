package io.github.mrahmadt.handsetbridge.protocol

import io.github.mrahmadt.handsetbridge.testing.Wire
import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertThrows
import org.junit.Assert.assertTrue
import org.junit.Test

class FrameCodecTest {
    private val serverTime = 1_800_000_000_000L

    @Test
    fun parsesHelloAckWithSimBindingsAndWindow() {
        val frame = FrameCodec.parse(Wire.helloAck(ack = 41, serverTimeMs = serverTime, windowStartMs = serverTime - 1000))

        frame as Inbound.HelloAck
        assertEquals(41L, frame.ack)
        assertEquals(serverTime, frame.serverTimeMs)
        assertEquals(serverTime - 1000, frame.windowStartMs)
        assertEquals(60, frame.maxSendsPerHour)
        assertEquals(listOf(AckSim("key-a", "sim_a", 1, 0)), frame.sims)
    }

    @Test
    fun helloAckAdvertisesContactsOnlyThroughFeaturesContacts() {
        fun digestOf(contactsDigest: String?) =
            (FrameCodec.parse(Wire.helloAck(serverTimeMs = serverTime, contactsDigest = contactsDigest)) as Inbound.HelloAck).contactsDigest

        assertEquals("abc123", digestOf("abc123"))
        assertEquals("supported, nothing shared yet", "", digestOf(""))
        assertNull("no features object: unsupported", digestOf(null))
    }

    @Test
    fun helloAckWithOtherFeaturesOrAMalformedContactsFeatureIsUnsupported() {
        fun digestOf(features: String) = (FrameCodec.parse(
            """{"v":1,"type":"hello_ack","stream_id":"s","ack":0,"server_time":"2026-12-23T04:00:00Z","features":$features}""",
        ) as Inbound.HelloAck).contactsDigest

        assertNull(digestOf("""{"future":{}}"""))
        assertNull(digestOf("{}"))
        assertNull(digestOf("""{"contacts":true}"""))
        assertEquals("a feature without a digest yet", "", digestOf("""{"contacts":{}}"""))
        assertEquals("", digestOf("""{"contacts":{"digest":null}}"""))
    }

    @Test
    fun helloAckAdvertisesContactEditsOnlyAsAnObject() {
        fun editsOf(features: String?) = (FrameCodec.parse(
            """{"v":1,"type":"hello_ack","stream_id":"s","ack":0,"server_time":"2026-12-23T04:00:00Z"""" +
                (features?.let { ""","features":$it}""" } ?: "}"),
        ) as Inbound.HelloAck).contactEdits

        assertTrue(editsOf("""{"contacts":{"digest":""},"contact_edits":{}}"""))
        assertTrue("independent of contacts", editsOf("""{"contact_edits":{"future":1}}"""))
        assertFalse(editsOf(null))
        assertFalse(editsOf("""{"contacts":{"digest":""}}"""))
        assertFalse(editsOf("""{"contact_edits":true}"""))
        assertFalse(editsOf("""{"contact_edits":null}"""))
    }

    @Test
    fun parsesContactEdit() {
        val text = Wire.contactEdit(
            "e1", serverTime, contactKey = "c42",
            set = mapOf("family_name" to "Smith"), base = mapOf("family_name" to "Smyth"),
            addNumbers = listOf("+15550123" to "mobile"), removeNumbers = listOf("+15550100"),
            addEmails = listOf("a@example.com" to "work"), removeEmails = listOf("b@example.com"),
        )
        val frame = FrameCodec.parse(text) as Inbound.ContactEdit
        val request = frame.request

        assertEquals(text, frame.frame)
        assertEquals("e1", request.editId)
        assertEquals(ContactEditRequest.KIND_UPDATE, request.kind)
        assertEquals("Claude", request.clientName)
        assertEquals("c42", request.contactKey)
        assertEquals(serverTime, request.expiresAtMs)
        assertEquals(mapOf("family_name" to "Smith"), request.set)
        assertEquals(mapOf("family_name" to "Smyth"), request.base)
        assertEquals(listOf("+15550123" to "mobile"), request.addNumbers.map { it.value to it.label })
        assertEquals(listOf("+15550100"), request.removeNumbers)
        assertEquals(listOf("a@example.com" to "work"), request.addEmails.map { it.value to it.label })
        assertEquals(listOf("b@example.com"), request.removeEmails)
        assertNull(request.malformed)
        assertFalse(request.toString().contains("15550123"))
        assertFalse(request.toString().contains("Smith"))

        val create = (FrameCodec.parse(Wire.contactEdit("e2", serverTime, contactKey = null)) as Inbound.ContactEdit).request
        assertEquals(ContactEditRequest.KIND_CREATE, create.kind)
        assertEquals("", create.contactKey)
    }

    @Test
    fun aMisshapenContactEditIsFlaggedSoItCanBeAnsweredInvalid() {
        fun malformed(body: String) = (FrameCodec.parse(
            """{"v":1,"type":"contact.edit","edit_id":"e1","kind":"update","client_name":"C","contact_key":"c1",$body}""",
        ) as Inbound.ContactEdit).request.malformed

        assertNull(malformed(""""expires_at":"2026-12-23T04:00:00Z","set":{"nickname":"J"},"base":{"nickname":""}"""))
        assertTrue(malformed(""""expires_at":"soon"""")!!.contains("expires_at"))
        assertTrue(malformed(""""expires_at":"2026-12-23T04:00:00Z","set":{"nickname":1}""")!!.contains("set"))
        assertTrue(malformed(""""expires_at":"2026-12-23T04:00:00Z","add_numbers":["+15550123"]""")!!.contains("add_numbers"))
        assertTrue(malformed(""""expires_at":"2026-12-23T04:00:00Z","remove_emails":"b@example.com"""")!!.contains("remove_emails"))
        assertThrows("no edit_id: cannot be answered", ProtocolException::class.java) {
            FrameCodec.parse("""{"v":1,"type":"contact.edit","kind":"update"}""")
        }
    }

    @Test
    fun parsesContactEditAckAndAnErrorNamingAnEdit() {
        assertEquals(Inbound.ContactEditAck("e1", "applied"), FrameCodec.parse(Wire.contactEditAck("e1", "applied")))
        assertEquals(Inbound.Error("INVALID_REPORT", "synthetic", null, "e1"), FrameCodec.parse(Wire.error("INVALID_REPORT", editId = "e1")))
        assertEquals(
            "an empty edit_id names nothing",
            Inbound.Error("INVALID_FRAME", "m", null, null),
            FrameCodec.parse("""{"v":1,"type":"error","code":"INVALID_FRAME","message":"m","edit_id":""}"""),
        )
    }

    @Test
    fun contactEditFramesCarryExactlyTheDocumentedFields() {
        assertEquals("""{"v":1,"type":"contacts.settings","edits_enabled":true}""", FrameCodec.contactsSettings(true))
        assertEquals("""{"v":1,"type":"contacts.settings","edits_enabled":false}""", FrameCodec.contactsSettings(false))
        assertEquals(
            """{"v":1,"type":"contact.edit.result","edit_id":"e1","state":"applied","contact_key":"c42","reason":""}""",
            FrameCodec.contactEditResult("e1", "applied", "c42", ""),
        )
        val failed = JSONObject(FrameCodec.contactEditResult("e2", "failed", "", "conflict: \"x\"\n" + "y".repeat(300)))
        assertEquals(setOf("v", "type", "edit_id", "state", "contact_key", "reason"), failed.keys().asSequence().toSet())
        assertEquals(FrameCodec.MAX_REASON_CHARS, failed.getString("reason").length)
        assertTrue(failed.getString("reason").startsWith("conflict: \"x\" y"))
    }

    @Test
    fun parsesContactsAck() {
        assertEquals(Inbound.ContactsAck("snap-1", "d".repeat(64), 12), FrameCodec.parse(Wire.contactsAck("snap-1", "d".repeat(64), 12)))
        assertEquals(
            "a clearing ack has an empty digest",
            Inbound.ContactsAck("snap-2", "", 0),
            FrameCodec.parse("""{"v":1,"type":"contacts.ack","snapshot_id":"snap-2","digest":"","count":0}"""),
        )
        assertThrows(ProtocolException::class.java) { FrameCodec.parse("""{"v":1,"type":"contacts.ack","digest":"x","count":1}""") }
    }

    @Test
    fun parsesCommandAndKeepsRecipientAndTextOutOfToString() {
        val frame = FrameCodec.parse(Wire.command("c1", serverTime, recipient = "+15550123", text = "secret words"))

        frame as Inbound.Command
        assertEquals("c1", frame.commandId)
        assertEquals("+15550123", frame.recipient)
        assertEquals("secret words", frame.text)
        assertEquals(1L, frame.simEpoch)
        assertFalse(frame.toString().contains("15550123"))
        assertFalse(frame.toString().contains("secret"))
    }

    @Test
    fun parsesCancelAckAndError() {
        assertEquals(Inbound.CommandCancel("c1"), FrameCodec.parse(Wire.cancel("c1")))
        assertEquals(Inbound.CommandAck("c1", "e1", "submitted"), FrameCodec.parse(Wire.commandAck("c1", "e1", "submitted")))
        assertEquals(Inbound.Error("INVALID_REPORT", "synthetic", "c1"), FrameCodec.parse(Wire.error("INVALID_REPORT", "c1")))
        assertEquals(Inbound.Ack(STREAM, 7), FrameCodec.parse(Wire.ack(7)))
    }

    @Test
    fun unknownFrameTypesAreIgnorableNotErrors() {
        assertEquals(Inbound.Unknown("future.thing"), FrameCodec.parse("""{"v":1,"type":"future.thing"}"""))
    }

    @Test
    fun rejectsMalformedFrames() {
        listOf(
            "not json",
            "[]",
            """{"v":2,"type":"ack","stream_id":"s","ack":1}""",
            """{"type":"ack","stream_id":"s","ack":1}""",
            """{"v":1,"type":"ack","stream_id":"s"}""",
            """{"v":1,"type":"hello_ack","stream_id":"s","ack":1,"server_time":"yesterday"}""",
            """{"v":1,"type":"command","command_id":"c"}""",
        ).forEach { text ->
            assertThrows(text, ProtocolException::class.java) { FrameCodec.parse(text) }
        }
    }

    @Test
    fun helloCarriesExactlyTheDocumentedFields() {
        val sim = SimInfo("key-a", slot = 0, subscriptionId = 11, carrier = "Carrier", displayName = "SIM 1")
        val json = JSONObject(
            FrameCodec.hello(STREAM, "0.2.0", 37, serverTime, sendingEnabled = false, backfillPending = true, sims = listOf(sim), knownCommands = listOf("c1", "c2")),
        )

        assertEquals(
            setOf("v", "type", "stream_id", "app_version", "android_sdk", "clock", "sending_enabled", "backfill_pending", "sims", "known_commands"),
            json.keys().asSequence().toSet(),
        )
        assertEquals("hello", json.getString("type"))
        assertFalse(json.getBoolean("sending_enabled"))
        assertTrue(json.getBoolean("backfill_pending"))
        assertEquals(2, json.getJSONArray("known_commands").length())
        val simJson = json.getJSONArray("sims").getJSONObject(0)
        assertEquals(setOf("key", "slot", "subscription_id", "carrier", "display_name"), simJson.keys().asSequence().toSet())
    }

    @Test
    fun upsertEmbedsTheStoredPayloadVerbatim() {
        val payload = FrameCodec.messagePayload("p19:1797929252219", "sim_a", "+15550100", "incoming", serverTime, false, "héllo \"quoted\" ✓")!!

        val first = FrameCodec.upsert(STREAM, 5, "e1", payload)
        val second = FrameCodec.upsert(STREAM, 5, "e1", payload)

        assertEquals(first, second)
        val json = JSONObject(first)
        assertEquals(5L, json.getLong("seq"))
        assertEquals("e1", json.getString("event_id"))
        assertEquals("héllo \"quoted\" ✓", json.getJSONObject("message").getString("body"))
        assertEquals("incoming", json.getJSONObject("message").getString("direction"))
        assertEquals("p19:1797929252219", json.getJSONObject("message").getString("message_key"))
    }

    @Test
    fun messagePayloadHasExactlyTheProtocolFieldsWithMessageKeyFirst() {
        val payload = FrameCodec.messagePayload("c0a1b2c3d-1", "sim_a", "+15550100", "outgoing", serverTime, true, "line1\nline2 \\ /")!!

        assertTrue(payload.startsWith("""{"message_key":"c0a1b2c3d-1","sim_id":"sim_a","address_original":"+15550100","direction":"outgoing","""))
        val message = JSONObject(payload)
        assertEquals(
            setOf("message_key", "sim_id", "address_original", "direction", "occurred_at", "read", "body"),
            message.keys().asSequence().toSet(),
        )
        assertEquals("line1\nline2 \\ /", message.getString("body"))
        assertTrue(message.getBoolean("read"))
    }

    @Test
    fun messageKeyFollowsTheProtocolGrammar() {
        listOf("p19:1797929252219", "c" + "0".repeat(36), "a", "A.b_c-d:9", "x".repeat(64)).forEach {
            assertTrue(it, FrameCodec.isValidMessageKey(it))
        }
        listOf("", "x".repeat(65), "p 1", "p1/2", "é1", "a\"b", "a\nb", "a,b", "p1#2").forEach {
            assertFalse(it, FrameCodec.isValidMessageKey(it))
        }
    }

    @Test
    fun anInvalidMessageKeyYieldsNoPayload() {
        listOf("", "x".repeat(65), "bad key").forEach {
            assertEquals(null, FrameCodec.messagePayload(it, "sim_a", "+15550100", "incoming", serverTime, false, "b"))
        }
    }

    @Test
    fun withMessageKeyPrefixesLegacyPayloadsOnly() {
        val legacy = """{"sim_id":"sim_a","body":"b"}"""

        val upgraded = FrameCodec.withMessageKey(legacy, "p1:2")!!

        assertEquals("""{"message_key":"p1:2","sim_id":"sim_a","body":"b"}""", upgraded)
        assertEquals(null, FrameCodec.withMessageKey(upgraded, "p9:9"))
        assertEquals(null, FrameCodec.withMessageKey(legacy, "bad key"))
    }

    @Test
    fun sanitizeBodyReplacesLoneSurrogates() {
        assertEquals("a\uFFFDb\uFFFD", FrameCodec.sanitizeBody("a\uD800b\uDC00"))
        assertEquals("ok 😀", FrameCodec.sanitizeBody("ok 😀"))
    }

    @Test
    fun sanitizeBodyTruncatesOnCodePointsWithoutSplittingPairs() {
        val body = "😀".repeat(FrameCodec.MAX_BODY_CODE_POINTS + 5)

        val cleaned = FrameCodec.sanitizeBody(body)

        assertEquals(FrameCodec.MAX_BODY_CODE_POINTS, cleaned.codePointCount(0, cleaned.length))
        assertFalse(Character.isHighSurrogate(cleaned.last()))
    }

    @Test
    fun addressLimitsAreByteBased() {
        assertTrue(FrameCodec.addressFits("+15550100"))
        assertFalse(FrameCodec.addressFits("   "))
        assertFalse(FrameCodec.addressFits("é".repeat(129)))
        assertTrue(FrameCodec.addressFits("é".repeat(128)))
    }

    @Test
    fun commandReportShapeMatchesTheSpec() {
        val parts = listOf(ReportPart(0, "sent", -1, serverTime), ReportPart(1, "failed", 4, serverTime))

        val json = JSONObject(FrameCodec.commandReport("c1", "tok", "e9", "failed", false, "partial: 1/2 parts sent", parts))

        assertEquals("c1", json.getString("command_id"))
        assertEquals("tok", json.getString("delivery_token"))
        val report = json.getJSONObject("report")
        assertEquals(setOf("event_id", "state", "not_attempted"), report.keys().asSequence().toSet())
        assertEquals("e9", report.getString("event_id"))
        assertEquals("partial: 1/2 parts sent", json.getString("reason"))
        assertEquals(4, json.getJSONArray("parts").getJSONObject(1).getInt("result_code"))
    }

    @Test
    fun reportReasonIsTruncatedToTheLimit() {
        val json = JSONObject(FrameCodec.commandReport("c1", "t", "e", "failed", false, "x".repeat(500), emptyList()))

        assertEquals(FrameCodec.MAX_REASON_CHARS, json.getString("reason").length)
        assertFalse(json.has("parts"))
    }

    private companion object {
        const val STREAM = "123e4567-e89b-42d3-a456-426614174000"
    }
}
