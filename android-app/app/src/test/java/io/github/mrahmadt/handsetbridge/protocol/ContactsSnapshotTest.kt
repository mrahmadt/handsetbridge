package io.github.mrahmadt.handsetbridge.protocol

import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertTrue
import org.junit.Test

class ContactsSnapshotTest {
    private fun number(value: String, label: String = "mobile") = SourceChannel(value, label)

    private fun person(
        id: Long,
        name: String = "Person $id",
        numbers: List<SourceChannel> = listOf(number("+1555010$id")),
        emails: List<SourceChannel> = emptyList(),
        given: String = "",
        family: String = "",
        nickname: String = "",
        organization: String = "",
        jobTitle: String = "",
    ) = SourceContact(id, name, given, family, nickname, organization, jobTitle, numbers, emails)

    private fun build(vararg contacts: SourceContact) = ContactSnapshots.build(contacts.toList())

    private fun JSONObject.keySet(): Set<String> = keys().asSequence().toSet()

    private fun frames(snapshot: ContactSnapshot, maxBytes: Int = FrameCodec.MAX_CONTACTS_FRAME_BYTES) =
        FrameCodec.contactsSnapshot("snap-1", snapshot, maxBytes)

    @Test
    fun encodesEveryDocumentedFieldAndNothingElse() {
        val snapshot = build(
            person(
                7, "John Smith", listOf(number("+966561234567")), listOf(SourceChannel("john@example.com", "work")),
                given = "John", family = "Smith", nickname = "JS", organization = "Acme", jobTitle = "CTO",
            ),
        )

        val frame = JSONObject(frames(snapshot).single())

        assertEquals(setOf("v", "type", "snapshot_id", "chunk", "final", "digest", "contacts"), frame.keySet())
        assertEquals(1, frame.getInt("v"))
        assertEquals("contacts.snapshot", frame.getString("type"))
        assertEquals("snap-1", frame.getString("snapshot_id"))
        assertEquals(0, frame.getInt("chunk"))
        assertTrue(frame.getBoolean("final"))
        assertEquals(snapshot.digest, frame.getString("digest"))
        val contact = frame.getJSONArray("contacts").getJSONObject(0)
        assertEquals(
            setOf("contact_key", "display_name", "given_name", "family_name", "nickname", "organization", "job_title", "numbers", "emails"),
            contact.keySet(),
        )
        assertEquals("c7", contact.getString("contact_key"))
        assertEquals("John Smith", contact.getString("display_name"))
        assertEquals("CTO", contact.getString("job_title"))
        val first = contact.getJSONArray("numbers").getJSONObject(0)
        assertEquals(setOf("number", "label"), first.keySet())
        assertEquals("+966561234567", first.getString("number"))
        val email = contact.getJSONArray("emails").getJSONObject(0)
        assertEquals(setOf("address", "label"), email.keySet())
        assertEquals("work", email.getString("label"))
    }

    @Test
    fun anEmptyAddressBookIsOneFinalClearingFrameWithAnEmptyDigest() {
        val snapshot = ContactSnapshots.build(emptyList())

        val frame = JSONObject(frames(snapshot).single())

        assertEquals("", snapshot.digest)
        assertEquals(0, frame.getInt("chunk"))
        assertTrue(frame.getBoolean("final"))
        assertEquals("", frame.getString("digest"))
        assertEquals(0, frame.getJSONArray("contacts").length())
    }

    @Test
    fun contactsWithNoUsableNumberOrEmailAreLeftOut() {
        val snapshot = build(
            person(1, numbers = emptyList()),
            person(2, numbers = listOf(number("   "), number("\u0007"))),
            person(3, numbers = emptyList(), emails = listOf(SourceChannel("a@example.com", "home"))),
        )

        assertEquals(listOf("c3"), snapshot.contacts.map { it.contactKey })
        assertEquals("nothing left means clear", "", build(person(1, numbers = emptyList())).digest)
    }

    @Test
    fun aNamelessContactIsShownByItsGivenAndFamilyNameThenItsFirstNumberThenItsEmail() {
        val byName = build(person(1, name = " ", given = "Mona", family = "Ali")).contacts.single()
        val byNumber = build(person(2, name = "", numbers = listOf(number("+15550102"), number("+15550101")))).contacts.single()
        val byEmail = build(person(3, name = "", numbers = emptyList(), emails = listOf(SourceChannel("x@example.com", "work")))).contacts.single()

        assertEquals("Mona Ali", byName.displayName)
        assertEquals("the first number after sorting, so it is stable", "+15550101", byNumber.displayName)
        assertEquals("x@example.com", byEmail.displayName)
    }

    @Test
    fun repairsLoneSurrogatesAndStripsControlCharacters() {
        val contact = build(
            person(1, name = "Ana\uD800 Lee\u0000\u0007", numbers = listOf(number("+1 555\u0001 0100\n"))),
            person(2, name = "Line\none\ttab"),
        ).contacts

        assertEquals("Ana\uFFFD Lee", contact[0].displayName)
        assertEquals("+1 555 0100", contact[0].numbers.single().number)
        assertEquals("Line one tab", contact[1].displayName)
        contact.forEach { frame -> assertTrue(FrameCodec.replaceLoneSurrogates(frame.displayName) == frame.displayName) }
    }

    @Test
    fun truncatesFieldsToTheDocumentedLimitsWithoutSplittingACodePoint() {
        val emoji = "\uD83D\uDE00"
        val contact = build(
            person(
                1,
                name = emoji.repeat(300),
                given = "g".repeat(200),
                nickname = "n".repeat(200),
                organization = "o".repeat(300),
                jobTitle = "j".repeat(200),
                numbers = listOf(SourceChannel("+15550100", "L".repeat(100))),
            ),
        ).contacts.single()

        assertEquals(256, contact.displayName.codePointCount(0, contact.displayName.length))
        assertEquals(128, contact.givenName.length)
        assertEquals(128, contact.nickname.length)
        assertEquals(256, contact.organization.length)
        assertEquals(128, contact.jobTitle.length)
        assertEquals(64, contact.numbers.single().label.length)
    }

    @Test
    fun aNumberOrAddressThatDoesNotFitIsDroppedNotCut() {
        val snapshot = build(
            person(1, numbers = listOf(number("1".repeat(65)), number("+15550100"))),
            person(2, numbers = emptyList(), emails = listOf(SourceChannel("a".repeat(321), "home"))),
        )

        assertEquals(listOf("c1"), snapshot.contacts.map { it.contactKey })
        assertEquals(listOf("+15550100"), snapshot.contacts.single().numbers.map { it.number })
    }

    @Test
    fun capsChannelsAtTwentyAndDeduplicatesNumbers() {
        val numbers = (1..30).map { number("+1555010%02d".format(it)) } + number("+15550101", "work")
        val emails = (1..30).map { SourceChannel("e%02d@example.com".format(it), "home") }

        val contact = build(person(1, numbers = numbers, emails = emails)).contacts.single()

        assertEquals(20, contact.numbers.size)
        assertEquals(20, contact.numbers.map { it.number }.toSet().size)
        assertEquals(20, contact.emails.size)
    }

    @Test
    fun keepsTheFirstTwentyThousandContactsByKeyAndDropsTheRestDeterministically() {
        val all = (1L..20_050L).map { person(it) }

        val snapshot = ContactSnapshots.build(all)
        val shuffled = ContactSnapshots.build(all.reversed())

        assertEquals(20_000, snapshot.count)
        assertEquals(snapshot.contacts.map { it.contactKey }, shuffled.contacts.map { it.contactKey })
        assertEquals(snapshot.digest, shuffled.digest)
        assertEquals(snapshot.contacts.map { it.contactKey }, snapshot.contacts.map { it.contactKey }.sorted())
    }

    @Test
    fun cutsTheSnapshotAtTheByteBudgetAfterSorting() {
        val all = (1L..50L).map { person(it) }
        val full = ContactSnapshots.build(all).contacts
        val budget = full.take(10).sumOf { FrameCodec.contactJson(it).toByteArray(Charsets.UTF_8).size + 1 }

        val cut = ContactSnapshots.build(all, maxSnapshotBytes = budget)

        assertEquals(full.take(10).map { it.contactKey }, cut.contacts.map { it.contactKey })
        assertEquals(10, ContactSnapshots.build(all, maxSnapshotBytes = budget + 1).count)
        assertEquals(9, ContactSnapshots.build(all, maxSnapshotBytes = budget - 1).count)
    }

    @Test
    fun digestIsA64CharLowercaseHexThatIgnoresInputOrder() {
        val a = person(1, numbers = listOf(number("+15550103"), number("+15550102", "home")))
        val b = person(2, emails = listOf(SourceChannel("b@example.com", "work"), SourceChannel("a@example.com", "home")))
        val swapped = person(1, numbers = listOf(number("+15550102", "home"), number("+15550103")))

        val first = build(a, b)

        assertTrue(first.digest.matches(Regex("[0-9a-f]{64}")))
        assertEquals(first.digest, build(b, a).digest)
        assertEquals(first.digest, build(swapped, b).digest)
        assertEquals(first.digest, build(a, b).digest)
    }

    @Test
    fun digestChangesWithAnyVisibleChange() {
        val base = person(1, "Ana", organization = "Acme", emails = listOf(SourceChannel("a@example.com", "work")))
        val baseDigest = build(base).digest
        val changed = listOf(
            person(1, "Ana B", organization = "Acme", emails = listOf(SourceChannel("a@example.com", "work"))),
            person(1, "Ana", organization = "Acme2", emails = listOf(SourceChannel("a@example.com", "work"))),
            person(1, "Ana", organization = "Acme", emails = listOf(SourceChannel("a@example.com", "home"))),
            person(1, "Ana", organization = "Acme", emails = listOf(SourceChannel("b@example.com", "work"))),
            person(1, "Ana", organization = "Acme", numbers = listOf(number("+15550199")), emails = listOf(SourceChannel("a@example.com", "work"))),
            person(1, "Ana", organization = "Acme", jobTitle = "CEO", emails = listOf(SourceChannel("a@example.com", "work"))),
            person(9, "Ana", organization = "Acme", emails = listOf(SourceChannel("a@example.com", "work"))),
        ).map { build(it).digest }

        assertEquals("every variant differs from the base and from each other", changed.size + 1, (changed + baseDigest).toSet().size)
    }

    @Test
    fun digestDoesNotConfuseFieldBoundaries() {
        val a = build(person(1, name = "ab", given = "c")).digest
        val b = build(person(1, name = "a", given = "bc")).digest

        assertNotEquals(a, b)
    }

    @Test
    fun editsThatTruncationHidesDoNotChangeTheDigest() {
        val longName = "x".repeat(300)
        val first = build(person(1, name = longName)).digest
        val second = build(person(1, name = longName + "extra")).digest

        assertEquals("the digest covers what is actually sent", first, second)
    }

    @Test
    fun splitsIntoFramesOfAtMostTheByteLimitCountingUtf8() {
        val contacts = (1L..120L).map { id ->
            person(id, name = "\u0645\u062D\u0645\u062F $id " + "\u0634".repeat(120), organization = "\uD83C\uDFE2".repeat(60))
        }
        val snapshot = ContactSnapshots.build(contacts)
        val limit = 4 * 1024

        val frames = frames(snapshot, limit)
        val parsed = frames.map(::JSONObject)

        assertTrue("expected several frames", frames.size > 3)
        frames.forEach { assertTrue("${it.toByteArray().size} > $limit", it.toByteArray(Charsets.UTF_8).size <= limit) }
        assertEquals((0 until frames.size).toList(), parsed.map { it.getInt("chunk") })
        assertEquals(List(frames.size - 1) { false } + true, parsed.map { it.getBoolean("final") })
        assertEquals(List(frames.size - 1) { false } + true, parsed.map { it.has("digest") })
        assertEquals(snapshot.digest, parsed.last().getString("digest"))
        assertEquals(1, parsed.map { it.getString("snapshot_id") }.toSet().size)
        val keys = parsed.flatMap { frame -> frame.getJSONArray("contacts").let { array -> (0 until array.length()).map { array.getJSONObject(it).getString("contact_key") } } }
        assertEquals("every contact exactly once, in order", snapshot.contacts.map { it.contactKey }, keys)
    }

    @Test
    fun theDefaultLimitIs128KiBAndAFullSnapshotKeepsEveryFrameUnderIt() {
        val contacts = (1L..3_000L).map { person(it, name = "n".repeat(200), organization = "o".repeat(200)) }
        val snapshot = ContactSnapshots.build(contacts)

        val frames = frames(snapshot)

        assertTrue(frames.size > 1)
        assertTrue(frames.all { it.toByteArray(Charsets.UTF_8).size <= 128 * 1024 })
        assertEquals(snapshot.count, frames.sumOf { JSONObject(it).getJSONArray("contacts").length() })
    }

    @Test
    fun aRoundTripThroughJsonKeepsTextExactly() {
        val tricky = "Quote \" backslash \\ slash / \u2028 line-sep \u0645\u062D\u0645\u062F \uD83D\uDE00"
        val snapshot = build(person(1, name = tricky, numbers = listOf(number("+1 (555) 010-0100"))))

        val contact = JSONObject(frames(snapshot).single()).getJSONArray("contacts").getJSONObject(0)

        assertEquals(tricky, contact.getString("display_name"))
        assertEquals("+1 (555) 010-0100", contact.getJSONArray("numbers").getJSONObject(0).getString("number"))
    }

    @Test
    fun contactDataNeverAppearsInToString() {
        val source = person(1, name = "Secret Name", numbers = listOf(number("+15550123456")), emails = listOf(SourceChannel("secret@example.com", "work")))
        val snapshot = build(source)
        val text = listOf(
            source.toString(),
            source.numbers.toString(),
            snapshot.toString(),
            snapshot.contacts.single().toString(),
            snapshot.contacts.single().numbers.single().toString(),
            snapshot.contacts.single().emails.single().toString(),
        ).joinToString(" ")

        listOf("Secret", "15550123456", "secret@example.com").forEach { assertFalse(it, text.contains(it)) }
    }
}
