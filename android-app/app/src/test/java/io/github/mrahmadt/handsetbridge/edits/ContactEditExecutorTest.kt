package io.github.mrahmadt.handsetbridge.edits

import android.provider.ContactsContract.CommonDataKinds.Phone as PhoneKind
import android.provider.ContactsContract.CommonDataKinds.StructuredName
import io.github.mrahmadt.handsetbridge.data.EditPhase
import io.github.mrahmadt.handsetbridge.data.EditState
import io.github.mrahmadt.handsetbridge.net.Directive
import io.github.mrahmadt.handsetbridge.net.Tick
import io.github.mrahmadt.handsetbridge.protocol.ContactSnapshots
import io.github.mrahmadt.handsetbridge.protocol.SourceChannel
import io.github.mrahmadt.handsetbridge.protocol.SourceContact
import io.github.mrahmadt.handsetbridge.testing.FakeContactEditor
import io.github.mrahmadt.handsetbridge.testing.Phone
import io.github.mrahmadt.handsetbridge.testing.SimulatedCrash
import io.github.mrahmadt.handsetbridge.testing.Wire
import io.github.mrahmadt.handsetbridge.testing.suspendTest
import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Test

class ContactEditExecutorTest {
    private val google = ContactAccount(ContactAccount.GOOGLE_TYPE, "owner@example.com", local = false)

    /** Contact 1, John Smyth, in a Google account; contact 2, Sam, only in WhatsApp. */
    private fun addressBook(): MutableMap<Long, ContactModel> = mutableMapOf(
        1L to ContactModel(
            1, 10, listOf(RawContactInfo(10, google.type, google.name, writable = true)),
            listOf(
                DataRow(1, 10, StructuredName.CONTENT_ITEM_TYPE, "John Smyth", "John", "Smyth"),
                DataRow(2, 10, PhoneKind.CONTENT_ITEM_TYPE, "+966561234567", PhoneKind.TYPE_MOBILE.toString()),
            ),
        ),
        2L to ContactModel(
            2, 20, listOf(RawContactInfo(20, "com.whatsapp", "WhatsApp", writable = false)),
            listOf(
                DataRow(3, 20, StructuredName.CONTENT_ITEM_TYPE, "Sam", "Sam"),
                DataRow(4, 20, PhoneKind.CONTENT_ITEM_TYPE, "+966561234568", PhoneKind.TYPE_MOBILE.toString()),
            ),
        ),
    )

    private fun john(family: String) = SourceContact(
        id = 1, displayName = "John $family", givenName = "John", familyName = family,
        numbers = listOf(SourceChannel("+966561234567", "mobile")),
    )

    /** Sharing and edits on, first backfill done, so the next hello goes straight to steady state. */
    private suspend fun editingPhone(configure: Phone.() -> Unit = {}): Phone {
        val first = Phone(editor = FakeContactEditor(addressBook(), listOf(NewContactAccounts.LOCAL, google)))
        first.policy.shareContacts = true
        first.policy.allowContactEdits = true
        first.contactsSource.contacts = listOf(john("Smyth"))
        first.configure()
        first.connect()
        return first.restart("process-2")
    }

    private val gatewayDigest = ContactSnapshots.build(listOf(john("Smyth"))).digest

    private suspend fun Phone.online(): Directive = connect(contactsDigest = gatewayDigest, contactEdits = true)

    private fun Phone.rename(id: String = "e1", expiresAtMs: Long = clock.wall + 60_000, base: String = "Smyth") =
        Wire.contactEdit(id, expiresAtMs, set = mapOf("family_name" to "Smith"), base = mapOf("family_name" to base))

    private fun Phone.types() = sink.frames.map { JSONObject(it).getString("type") }

    private fun JSONObject.result() = listOf(getString("edit_id"), getString("state"), getString("contact_key"))

    private fun Phone.results() = editResults().map { it.result() }

    private fun Phone.reasonCodes() = editResults().map { EditReasons.codeOf(it.getString("reason")) }

    @Test
    fun settingsFollowHelloAckOnlyWhenTheGatewaySupportsEdits() = suspendTest {
        val old = editingPhone()
        old.connect(contactsDigest = gatewayDigest, contactEdits = false)
        listOf(Tick.SETTINGS_CHANGED, Tick.KICK, Tick.RECONCILE, Tick.HOUSEKEEPING).forEach { old.session.onTick(it) }
        assertEquals(Directive.Continue, old.receive(old.rename()))

        assertTrue(old.editSettings().isEmpty())
        assertTrue(old.editResults().isEmpty())
        assertTrue("an edit from a gateway without the feature is not even stored", old.store.contactEditRows().isEmpty())
        assertEquals(0, old.editor.reads)

        val current = old.restart("process-2")
        current.online()
        assertEquals("settings come straight after the hello", listOf("hello", "contacts.settings"), current.types().take(2))
        assertEquals(listOf(true), current.editSettings())
    }

    @Test
    fun settingsFollowTheSwitchesAndPermissionsWithoutAReconnect() = suspendTest {
        val phone = editingPhone()
        phone.online()

        phone.policy.allowContactEdits = false
        assertEquals(Directive.Continue, phone.session.onTick(Tick.SETTINGS_CHANGED))
        phone.session.onTick(Tick.SETTINGS_CHANGED)
        phone.policy.allowContactEdits = true
        phone.permissions.writeContacts = false
        phone.session.onTick(Tick.KICK)
        phone.permissions.writeContacts = true
        phone.session.onTick(Tick.KICK)
        phone.permissions.readContacts = false
        phone.session.onTick(Tick.RECONCILE)
        phone.permissions.readContacts = true
        phone.session.onTick(Tick.RECONCILE)
        phone.policy.shareContacts = false
        phone.session.onTick(Tick.HOUSEKEEPING)

        assertEquals("sent only when the value changes", listOf(true, false, true, false, true, false), phone.editSettings())
        assertEquals("one connection throughout", 1, phone.sink.ofType("hello").size)
    }

    @Test
    fun anAppliedUpdateIsReportedAndSharedAtOnce() = suspendTest {
        val phone = editingPhone()
        phone.online()
        assertTrue(phone.contactFrames().isEmpty())
        phone.editor.onApply = { phone.contactsSource.contacts = listOf(john("Smith")) }

        phone.receive(phone.rename())

        val plan = phone.editor.applied.single()
        assertEquals(1L, plan.contactId)
        assertEquals(listOf(listOf("e1", EditState.APPLIED, "c1")), phone.results())
        assertEquals("", phone.editResults().single().getString("reason"))
        assertEquals("the snapshot does not wait for the contacts observer", 1, phone.contactFrames().size)
        val row = phone.store.contactEdit("e1")!!
        assertEquals(EditPhase.FINAL, row.phase)
        assertEquals("John Smith", row.contactName)
        assertEquals("changed last name", row.summary)
        assertEquals("Claude", row.clientName)
        assertEquals("the frame is not kept once there is a result", "", row.requestJson)
    }

    @Test
    fun aCreateGoesToTheChosenAccountAndReportsTheNewContact() = suspendTest {
        val phone = editingPhone()
        phone.online()
        fun create(id: String) = Wire.contactEdit(
            id, phone.clock.wall + 60_000, contactKey = null,
            set = mapOf("given_name" to "Jane"), addNumbers = listOf("+966500000001" to "mobile"),
        )

        phone.receive(create("e1"))
        phone.policy.newContactAccount = NewContactAccounts.LOCAL
        phone.receive(create("e2"))
        phone.policy.newContactAccount = ContactAccount("com.example", "gone@example.com", local = false)
        phone.receive(create("e3"))

        assertEquals(
            "Google by default, then the user's choice, then Google again once the choice is gone",
            listOf(google, NewContactAccounts.LOCAL, google),
            phone.editor.applied.map { (it.ops.first() as EditOp.InsertRawContact).account },
        )
        assertEquals(listOf("e1", EditState.APPLIED, "c900"), phone.results().first())
        assertEquals("Jane", phone.store.contactEdit("e1")!!.contactName)
    }

    @Test
    fun refusalsAreReportedWithTheirReasonCodeAndChangeNothing() = suspendTest {
        val phone = editingPhone()
        phone.online()
        var next = 0
        suspend fun send(frame: (String) -> String) = phone.receive(frame("e${++next}"))
        fun rename(key: String, base: String = "Smyth") = { id: String ->
            Wire.contactEdit(id, phone.clock.wall + 60_000, contactKey = key, set = mapOf("family_name" to "Smith"), base = mapOf("family_name" to base))
        }

        phone.policy.allowContactEdits = false
        send(rename("c1"))
        phone.policy.allowContactEdits = true
        phone.permissions.writeContacts = false
        send(rename("c1"))
        phone.permissions.writeContacts = true
        send(rename("c77"))
        send(rename("not-a-key"))
        send(rename("c1", base = "Smithe"))
        send(rename("c2", base = ""))
        send { Wire.contactEdit(it, phone.clock.wall + 60_000, set = mapOf("birthday" to "1990-01-01"), base = mapOf("birthday" to "")) }
        phone.editor.outcome = { ApplyOutcome.Failed("${EditReasons.CONFLICT}: the contact changed during the edit") }
        send(rename("c1"))

        assertEquals(
            listOf(
                EditReasons.EDITS_DISABLED, EditReasons.PERMISSION_DENIED, EditReasons.NOT_FOUND, EditReasons.NOT_FOUND,
                EditReasons.CONFLICT, EditReasons.READ_ONLY, EditReasons.INVALID, EditReasons.CONFLICT,
            ),
            phone.reasonCodes(),
        )
        assertTrue(phone.results().all { (_, state, key) -> state == EditState.FAILED && key == "" })
        assertEquals("only the last edit reached the provider", 1, phone.editor.applied.size)
        assertTrue(phone.contactFrames().isEmpty())
        assertEquals("a failed edit lists what was asked", "change last name", phone.store.contactEdit("e8")!!.summary)
    }

    @Test
    fun anEditPastItsExpiryByTheGatewayClockIsExpired() = suspendTest {
        val phone = editingPhone()
        val start = phone.clock.wall
        phone.connect(contactsDigest = gatewayDigest, contactEdits = true, serverTimeMs = start + 10 * 60_000)

        phone.receive(phone.rename("e1", expiresAtMs = start + 5 * 60_000))
        phone.clock.jumpWallTo(start + 60 * 60_000)
        phone.receive(phone.rename("e2", expiresAtMs = start + 30 * 60_000))

        assertEquals(
            "the gateway's clock decides, not the phone's",
            listOf(listOf("e1", EditState.EXPIRED, ""), listOf("e2", EditState.APPLIED, "c1")),
            phone.results(),
        )
        assertEquals(EditReasons.EXPIRED, phone.reasonCodes().first())
        assertEquals(1, phone.editor.applied.size)
    }

    @Test
    fun aRepeatedEditGetsTheStoredResultAndIsNeverAppliedTwice() = suspendTest {
        val phone = editingPhone()
        phone.online()

        phone.receive(phone.rename())
        phone.editor.contacts.getValue(1).let { phone.editor.contacts[1] = ContactModel(1, 10, it.rawContacts, emptyList()) }
        phone.receive(phone.rename())

        val frames = phone.sink.frames.filter { JSONObject(it).getString("type") == "contact.edit.result" }
        assertEquals(2, frames.size)
        assertEquals("re-sent unchanged", frames[0], frames[1])
        assertEquals(1, phone.editor.applied.size)
        assertEquals(1, phone.editor.reads)
    }

    @Test
    fun aRestartAfterTheAttemptMarkerReportsOutcomeUnknownAndNeverReapplies() = suspendTest {
        val phone = editingPhone()
        phone.online()
        phone.editor.onApply = { throw SimulatedCrash("process died inside applyBatch") }
        val frame = phone.rename()
        try {
            phone.receive(frame)
            fail("the crash should propagate")
        } catch (_: SimulatedCrash) {
        }
        val marker = phone.store.contactEdit("e1")!!
        assertEquals(EditPhase.ATTEMPTED, marker.phase)
        assertEquals("the request is dropped with the marker", "", marker.requestJson)
        phone.editor.onApply = null

        val restarted = phone.restart("process-3")
        restarted.online()
        restarted.receive(frame)

        assertEquals(listOf(listOf("e1", EditState.OUTCOME_UNKNOWN, ""), listOf("e1", EditState.OUTCOME_UNKNOWN, "")), restarted.results())
        assertEquals(EditReasons.RESTART_AFTER_ATTEMPT, restarted.reasonCodes().first())
        assertTrue(restarted.editor.applied.isEmpty())
    }

    @Test
    fun anAttemptInterruptedWithoutARestartIsReportedOnTheNextConnection() = suspendTest {
        val phone = editingPhone()
        phone.online()
        phone.store.failNextEditResult = IllegalStateException("disk full")
        val frame = phone.rename()
        try {
            phone.receive(frame)
            fail("the storage error should propagate")
        } catch (_: IllegalStateException) {
        }
        assertEquals(EditPhase.ATTEMPTED, phone.store.contactEdit("e1")!!.phase)

        phone.reconnect(contactsDigest = gatewayDigest, contactEdits = true)
        phone.receive(frame)

        assertEquals(listOf(listOf("e1", EditState.OUTCOME_UNKNOWN, ""), listOf("e1", EditState.OUTCOME_UNKNOWN, "")), phone.results())
        assertEquals(EditReasons.RESTART_AFTER_ATTEMPT, phone.reasonCodes().first())
        assertEquals("never applied a second time", 1, phone.editor.applied.size)
    }

    @Test
    fun aResultIsResentOnEveryConnectionUntilTheGatewayAcksIt() = suspendTest {
        val phone = editingPhone()
        phone.online()
        phone.receive(phone.rename())

        phone.session.onTick(Tick.HOUSEKEEPING)
        phone.clock.advance(ContactEditExecutor.RESULT_RETRY_MS + 1)
        phone.session.onTick(Tick.HOUSEKEEPING)
        assertEquals("retried once the interval passed", 2, phone.editResults().size)

        val reconnected = phone.restart("process-2")
        reconnected.online()
        assertEquals(listOf(listOf("e1", EditState.APPLIED, "c1")), reconnected.results())
        reconnected.receive(Wire.contactEditAck("e1", EditState.APPLIED))
        reconnected.clock.advance(ContactEditExecutor.RESULT_RETRY_MS + 1)
        reconnected.session.onTick(Tick.HOUSEKEEPING)
        assertEquals(1, reconnected.editResults().size)
        assertTrue(reconnected.store.contactEdit("e1")!!.acked)

        val again = reconnected.restart("process-2")
        again.online()
        assertTrue(again.editResults().isEmpty())
        assertEquals(1, again.editor.applied.size)
    }

    @Test
    fun anInvalidReportErrorForTheEditStopsResendingItsResult() = suspendTest {
        val phone = editingPhone()
        phone.online()
        phone.receive(phone.rename())

        assertEquals(Directive.Continue, phone.receive(Wire.error("INVALID_REPORT", editId = "e1")))
        phone.clock.advance(ContactEditExecutor.RESULT_RETRY_MS + 1)
        phone.session.onTick(Tick.HOUSEKEEPING)
        val reconnected = phone.restart("process-2")
        reconnected.online()
        reconnected.receive(phone.rename())

        assertEquals(1, phone.editResults().size)
        assertTrue(reconnected.editResults().isEmpty())
        assertTrue(reconnected.store.contactEdit("e1")!!.deadLetter)
        assertEquals(1, reconnected.editor.applied.size)
    }

    @Test
    fun onlyTheNewestFiftyFinishedEditsAreKept() = suspendTest {
        val phone = editingPhone()
        phone.online()
        // The contact already has the number, so each edit applies without touching the provider.
        repeat(55) { index ->
            phone.receive(Wire.contactEdit("e$index", phone.clock.wall + 60_000, addNumbers = listOf("0561234567" to "mobile")))
            phone.receive(Wire.contactEditAck("e$index", EditState.APPLIED))
            phone.clock.advance(1)
        }
        phone.session.onTick(Tick.HOUSEKEEPING)

        val kept = phone.store.contactEditRows().map { it.editId }.toSet()
        assertEquals(ContactEditExecutor.KEEP_EDITS, kept.size)
        assertFalse(kept.contains("e4"))
        assertTrue(kept.contains("e5"))
        assertTrue(phone.editor.applied.isEmpty())
    }
}
