package io.github.mrahmadt.handsetbridge.edits

import android.provider.ContactsContract.CommonDataKinds.Email
import android.provider.ContactsContract.CommonDataKinds.Organization
import android.provider.ContactsContract.CommonDataKinds.Phone
import android.provider.ContactsContract.CommonDataKinds.StructuredName
import io.github.mrahmadt.handsetbridge.protocol.ContactEditRequest
import io.github.mrahmadt.handsetbridge.protocol.EditChannel
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class ContactEditPlannerTest {
    private val google = RawContactInfo(10, "com.google", "owner@example.com", writable = true)
    private val whatsapp = RawContactInfo(20, "com.whatsapp", "WhatsApp", writable = false)

    private fun name(id: Long, raw: Long, given: String, family: String) =
        DataRow(id, raw, StructuredName.CONTENT_ITEM_TYPE, "$given $family".trim(), given, family)

    private fun phone(id: Long, raw: Long, number: String) =
        DataRow(id, raw, Phone.CONTENT_ITEM_TYPE, number, Phone.TYPE_MOBILE.toString())

    private fun email(id: Long, raw: Long, address: String) =
        DataRow(id, raw, Email.CONTENT_ITEM_TYPE, address, Email.TYPE_HOME.toString())

    private fun contact(nameRaw: Long?, raws: List<RawContactInfo>, vararg rows: DataRow) =
        ContactModel(1, nameRaw, raws, rows.toList())

    /** John Smyth: one Google raw contact with a mobile number. */
    private fun john(vararg extra: DataRow) =
        contact(10, listOf(google), name(1, 10, "John", "Smyth"), phone(2, 10, "+966 56 123 4567"), *extra)

    private fun update(
        set: Map<String, String> = emptyMap(),
        base: Map<String, String> = set.mapValues { "" },
        addNumbers: List<EditChannel> = emptyList(),
        removeNumbers: List<String> = emptyList(),
        addEmails: List<EditChannel> = emptyList(),
        removeEmails: List<String> = emptyList(),
    ) = ContactEditRequest(
        "e1", ContactEditRequest.KIND_UPDATE, "Claude", "c1", 0,
        set, base, addNumbers, removeNumbers, addEmails, removeEmails,
    )

    private fun plan(request: ContactEditRequest, model: ContactModel): PlanResult {
        assertNull(ContactEditPlanner.validate(request))
        return ContactEditPlanner.plan(request, model)
    }

    private fun ready(result: PlanResult): ContactEditPlan {
        assertTrue("expected a plan, got $result", result is PlanResult.Ready)
        return (result as PlanResult.Ready).plan
    }

    private fun assertRejected(code: String, result: PlanResult) {
        assertTrue("expected $code, got $result", result is PlanResult.Rejected)
        assertEquals(code, (result as PlanResult.Rejected).code)
    }

    private fun assertStructurallyInvalid(request: ContactEditRequest) =
        assertEquals(EditReasons.INVALID, ContactEditPlanner.validate(request)?.code)

    @Test
    fun aNameChangeUpdatesTheComponentAndLetsTheProviderRebuildTheDisplayName() {
        val plan = ready(plan(update(set = mapOf("family_name" to "Smith"), base = mapOf("family_name" to "Smyth")), john()))

        assertEquals(
            EditOp.UpdateData(1, mapOf(StructuredName.FAMILY_NAME to "Smith", StructuredName.DISPLAY_NAME to null)),
            plan.ops.single(),
        )
        assertEquals("John Smith", plan.contactName)
        assertEquals("changed last name", plan.summary)
    }

    @Test
    fun setFieldsGoToTheNameRawContactElseTheFirstWritableOne() {
        val jobTitle = update(set = mapOf("job_title" to "CTO"))
        assertEquals(
            EditOp.InsertData(10, Organization.CONTENT_ITEM_TYPE, mapOf("data2" to Organization.TYPE_WORK, "data4" to "CTO")),
            ready(plan(jobTitle, john())).ops.single(),
        )

        // The name comes from a read-only WhatsApp raw contact: the new row goes to the Google one.
        val shared = contact(20, listOf(google, whatsapp), name(1, 20, "John", "Smyth"), phone(2, 10, "+966561234567"))
        assertEquals(10L, (ready(plan(jobTitle, shared)).ops.single() as EditOp.InsertData).rawContactId)

        // The shown name would still come from the WhatsApp row, which cannot be changed.
        assertRejected(
            EditReasons.READ_ONLY,
            plan(update(set = mapOf("family_name" to "Smith"), base = mapOf("family_name" to "Smyth")), shared),
        )
        val onlyWhatsapp = contact(20, listOf(whatsapp), name(1, 20, "John", "Smyth"), phone(2, 20, "+966561234567"))
        assertRejected(EditReasons.READ_ONLY, plan(jobTitle, onlyWhatsapp))
    }

    @Test
    fun aSetFieldChangesTheWritableRowTheContactShowsInsteadOfAddingASecondOne() {
        val local = RawContactInfo(30, null, null, writable = true)
        val company = DataRow(3, 30, Organization.CONTENT_ITEM_TYPE, "Acme", Organization.TYPE_WORK.toString(), null, "Eng")
        val model = contact(10, listOf(google, local), name(1, 10, "John", "Smyth"), phone(2, 10, "+966561234567"), company)

        val plan = ready(plan(update(set = mapOf("job_title" to "CTO"), base = mapOf("job_title" to "Eng")), model))

        assertEquals(EditOp.UpdateData(3, mapOf("data4" to "CTO")), plan.ops.single())
    }

    @Test
    fun addSkipsNumbersAndEmailsTheContactAlreadyHasInAnyFormat() {
        val model = john(email(3, 10, "john@example.com"))
        val request = update(
            addNumbers = listOf(
                EditChannel("0561234567", "mobile"),
                EditChannel("00966561234567", "home"),
                EditChannel("+966 50 000 0001", "work"),
            ),
            addEmails = listOf(EditChannel(" JOHN@Example.com ", "work")),
        )
        val plan = ready(plan(request, model))

        assertEquals(
            EditOp.InsertData(10, Phone.CONTENT_ITEM_TYPE, mapOf("data1" to "+966 50 000 0001", "data2" to Phone.TYPE_WORK)),
            plan.ops.single(),
        )
        assertEquals("added a number", plan.summary)

        val nothing = ready(plan(update(addNumbers = listOf(EditChannel("056-123-4567", "mobile"))), model))
        assertTrue(nothing.ops.isEmpty())
    }

    @Test
    fun removeDeletesMatchingRowsAndRefusesWhenAMatchIsReadOnly() {
        val model = john(phone(3, 10, "0500000000"), email(4, 10, "Old@Example.com"))
        val plan = ready(plan(update(removeNumbers = listOf("0561234567"), removeEmails = listOf("old@example.com")), model))
        assertEquals(setOf(EditOp.DeleteData(2), EditOp.DeleteData(4)), plan.ops.toSet())
        assertEquals("removed a number, removed an email", plan.summary)

        val alsoOnWhatsapp = contact(
            10, listOf(google, whatsapp),
            name(1, 10, "John", "Smyth"), phone(2, 10, "+966561234567"), phone(3, 20, "+966561234567"), phone(5, 10, "0500000000"),
        )
        assertRejected(EditReasons.READ_ONLY, plan(update(removeNumbers = listOf("+966561234567")), alsoOnWhatsapp))
    }

    @Test
    fun aChangedBaseOrAMissingValueToRemoveIsAConflict() {
        assertRejected(
            EditReasons.CONFLICT,
            plan(update(set = mapOf("family_name" to "Smith"), base = mapOf("family_name" to "Smithe")), john()),
        )
        assertRejected(EditReasons.CONFLICT, plan(update(removeNumbers = listOf("+15550100")), john()))
        assertRejected(EditReasons.CONFLICT, plan(update(removeEmails = listOf("nobody@example.com")), john()))

        // Compared after the snapshot's cleanup, so stray whitespace and control characters on the phone do not count.
        val messy = contact(10, listOf(google), name(1, 10, " John\u0007 ", "Smyth\t"), phone(2, 10, "+966561234567"))
        ready(plan(update(set = mapOf("given_name" to "Jon"), base = mapOf("given_name" to "John")), messy))
    }

    @Test
    fun anEditThatWouldBreakTheSnapshotRulesIsInvalid() {
        assertRejected(EditReasons.INVALID, plan(update(removeNumbers = listOf("+966561234567")), john()))
        assertRejected(
            EditReasons.INVALID,
            plan(
                update(set = mapOf("given_name" to "", "family_name" to ""), base = mapOf("given_name" to "John", "family_name" to "Smyth")),
                john(),
            ),
        )
        val twenty = john(*(0 until 19).map { phone(100L + it, 10, "+9665000000" + it.toString().padStart(2, '0')) }.toTypedArray())
        assertRejected(EditReasons.INVALID, plan(update(addNumbers = listOf(EditChannel("+966590000000", "mobile"))), twenty))

        assertStructurallyInvalid(update(set = mapOf("birthday" to "1990-01-01")))
        assertStructurallyInvalid(update(set = mapOf("family_name" to "Smith"), base = emptyMap()))
        assertStructurallyInvalid(update(set = mapOf("nickname" to "n".repeat(129))))
        assertStructurallyInvalid(update())
        assertStructurallyInvalid(update(addNumbers = listOf(EditChannel("12", "mobile"))))
        assertStructurallyInvalid(update(addEmails = listOf(EditChannel("no-at-sign", "work"))))
        assertStructurallyInvalid(update(addNumbers = (0..10).map { EditChannel("+9665000" + it.toString().padStart(5, '0'), "mobile") }))
    }

    @Test
    fun createInsertsARawContactInTheAccountWithMappedLabels() {
        val account = ContactAccount(ContactAccount.GOOGLE_TYPE, "owner@example.com", local = false)
        val numbers = listOf(EditChannel("+966561234567", "mobile"), EditChannel("+966561234568", "Boat"))
        val request = ContactEditRequest(
            "e2", ContactEditRequest.KIND_CREATE, "Claude", "", 0,
            set = mapOf("given_name" to "Jane", "family_name" to "Doe", "job_title" to "CTO"),
            addNumbers = numbers,
            addEmails = listOf(EditChannel("jane@example.com", "work")),
        )
        assertNull(ContactEditPlanner.validate(request))
        val plan = ready(ContactEditPlanner.planCreate(request, account))

        assertEquals(EditOp.InsertRawContact(account), plan.ops.first())
        val rows = plan.ops.drop(1).map { it as EditOp.InsertData }
        assertTrue(rows.all { it.rawContactId == ContactEditPlan.NEW_RAW_CONTACT })
        assertEquals(
            listOf(
                mapOf("data2" to "Jane", "data3" to "Doe"),
                mapOf("data2" to Organization.TYPE_WORK, "data4" to "CTO"),
                mapOf("data1" to "+966561234567", "data2" to Phone.TYPE_MOBILE),
                mapOf("data1" to "+966561234568", "data2" to Phone.TYPE_CUSTOM, "data3" to "Boat"),
                mapOf("data1" to "jane@example.com", "data2" to Email.TYPE_WORK),
            ),
            rows.map { it.values },
        )
        assertEquals("Jane Doe", plan.contactName)

        fun create(key: String, set: Map<String, String>, add: List<EditChannel>) =
            ContactEditRequest("e3", ContactEditRequest.KIND_CREATE, "Claude", key, 0, set = set, addNumbers = add)
        assertStructurallyInvalid(create("", mapOf("nickname" to "J"), numbers))
        assertStructurallyInvalid(create("", mapOf("given_name" to "Jane"), emptyList()))
        assertStructurallyInvalid(create("c1", mapOf("given_name" to "Jane"), numbers))
    }

    @Test
    fun numbersMatchLikeTheGateway() {
        assertTrue(ContactMatching.sameNumber("+966 56 123 4567", "0561234567"))
        assertTrue(ContactMatching.sameNumber("00966561234567", "+966561234567"))
        assertTrue(ContactMatching.sameNumber("0561234567", "561234567"))
        assertFalse("under 7 local digits never match an international number", ContactMatching.sameNumber("+9665612345", "12345"))
        assertFalse(ContactMatching.sameNumber("+966561234567", "+971561234567"))
    }

    @Test
    fun newContactsGoToTheChosenWritableAccountElseGoogleElseThisPhone() {
        val work = ContactAccount("com.example.work", "me@work.example", local = false)
        val gmail = ContactAccount(ContactAccount.GOOGLE_TYPE, "owner@example.com", local = false)
        val writable = listOf(work, gmail, NewContactAccounts.LOCAL)

        assertEquals(gmail, NewContactAccounts.choose(writable, null))
        assertEquals(work, NewContactAccounts.choose(writable, work))
        assertEquals(NewContactAccounts.LOCAL, NewContactAccounts.choose(writable, NewContactAccounts.LOCAL))
        assertEquals("an account that is gone falls back", gmail, NewContactAccounts.choose(listOf(gmail), work))
        assertEquals(NewContactAccounts.LOCAL, NewContactAccounts.choose(listOf(work, NewContactAccounts.LOCAL), null))
    }
}
