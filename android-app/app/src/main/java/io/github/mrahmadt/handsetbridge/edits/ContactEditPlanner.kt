package io.github.mrahmadt.handsetbridge.edits

import android.provider.ContactsContract.CommonDataKinds.Email
import android.provider.ContactsContract.CommonDataKinds.Nickname
import android.provider.ContactsContract.CommonDataKinds.Organization
import android.provider.ContactsContract.CommonDataKinds.Phone
import android.provider.ContactsContract.CommonDataKinds.StructuredName
import io.github.mrahmadt.handsetbridge.protocol.ContactEditRequest
import io.github.mrahmadt.handsetbridge.protocol.ContactSnapshots
import io.github.mrahmadt.handsetbridge.protocol.EditChannel
import io.github.mrahmadt.handsetbridge.protocol.SourceContact
import io.github.mrahmadt.handsetbridge.sync.ContactDraft

/** A `set` field and where it lives: the data kind and its column (0 = DATA1 … 3 = DATA4). */
enum class EditField(val key: String, val mimetype: String, val column: Int, val limit: Int, val label: String) {
    GIVEN_NAME("given_name", StructuredName.CONTENT_ITEM_TYPE, 1, ContactSnapshots.MAX_SHORT_NAME, "first name"),
    FAMILY_NAME("family_name", StructuredName.CONTENT_ITEM_TYPE, 2, ContactSnapshots.MAX_SHORT_NAME, "last name"),
    NICKNAME("nickname", Nickname.CONTENT_ITEM_TYPE, 0, ContactSnapshots.MAX_SHORT_NAME, "nickname"),
    ORGANIZATION("organization", Organization.CONTENT_ITEM_TYPE, 0, ContactSnapshots.MAX_ORGANIZATION, "company"),
    JOB_TITLE("job_title", Organization.CONTENT_ITEM_TYPE, 3, ContactSnapshots.MAX_SHORT_NAME, "job title"),
    ;

    /** The value a snapshot shows for this field. */
    fun valueIn(contact: SourceContact): String = ContactSnapshots.clean(
        when (this) {
            GIVEN_NAME -> contact.givenName
            FAMILY_NAME -> contact.familyName
            NICKNAME -> contact.nickname
            ORGANIZATION -> contact.organization
            JOB_TITLE -> contact.jobTitle
        },
        limit,
    )

    companion object {
        fun of(key: String): EditField? = entries.firstOrNull { it.key == key }
    }
}

/**
 * Decides, without touching the provider, which data rows an edit updates, inserts and deletes,
 * and whether it must be refused. It simulates the change on a copy of the contact's rows and
 * reads the result back the way a snapshot would ([ContactDraft]), so what the gateway sees after
 * the edit is what was asked for, or the edit is refused.
 */
object ContactEditPlanner {
    const val MAX_ENTRIES = 10

    /** `c<Contacts._ID>`, as snapshots write it; null for anything else. */
    fun contactIdOf(contactKey: String): Long? {
        if (contactKey.length < 2 || contactKey[0] != 'c' || !contactKey.substring(1).all { it in '0'..'9' }) return null
        return contactKey.substring(1).toLongOrNull()
    }

    /** The structural rules of `contact.edit`; breaking one is `invalid`. */
    fun validate(request: ContactEditRequest): PlanResult.Rejected? {
        fun invalid(detail: String) = PlanResult.Rejected(EditReasons.INVALID, detail, ContactEditSummary.requestedName(request))
        request.malformed?.let { return invalid("the edit is malformed") }
        val create = when (request.kind) {
            ContactEditRequest.KIND_CREATE -> true
            ContactEditRequest.KIND_UPDATE -> false
            else -> return invalid("unknown kind")
        }
        for ((key, value) in request.set) {
            val field = EditField.of(key) ?: return invalid("unknown field in set")
            if (value.codePointCount(0, value.length) > field.limit) return invalid("the ${field.label} is too long")
        }
        val lists = listOf(request.addNumbers.size, request.removeNumbers.size, request.addEmails.size, request.removeEmails.size)
        if (lists.any { it > MAX_ENTRIES }) return invalid("more than $MAX_ENTRIES entries in a list")
        if (request.set.isEmpty() && lists.all { it == 0 }) return invalid("the edit changes nothing")
        for (number in request.addNumbers) {
            if (!numberFits(number.value) || ContactMatching.digitCount(number.value) < 3) return invalid("a number to add is not valid")
            if (!labelFits(number)) return invalid("a label is too long")
        }
        for (email in request.addEmails) {
            if (!emailFits(email.value) || '@' !in email.value) return invalid("an email to add is not valid")
            if (!labelFits(email)) return invalid("a label is too long")
        }
        if (request.removeNumbers.any { !numberFits(it) }) return invalid("a number to remove is not valid")
        if (request.removeEmails.any { !emailFits(it) }) return invalid("an email to remove is not valid")
        if (create) {
            if (request.contactKey.isNotEmpty() || request.base.isNotEmpty() ||
                request.removeNumbers.isNotEmpty() || request.removeEmails.isNotEmpty()
            ) {
                return invalid("a new contact has no contact_key, base or values to remove")
            }
            val named = listOf(EditField.GIVEN_NAME, EditField.FAMILY_NAME, EditField.ORGANIZATION)
                .any { ContactSnapshots.clean(request.set[it.key].orEmpty(), it.limit).isNotEmpty() }
            if (!named) return invalid("a new contact needs a name or company")
            if (request.addNumbers.isEmpty() && request.addEmails.isEmpty()) return invalid("a new contact needs a number or email")
        } else if (request.base.keys != request.set.keys) {
            return invalid("base does not match set")
        }
        return null
    }

    private fun numberFits(value: String) =
        ContactSnapshots.identifier(value, ContactSnapshots.MAX_NUMBER) != null

    private fun emailFits(value: String) =
        ContactSnapshots.identifier(value, ContactSnapshots.MAX_ADDRESS) != null

    private fun labelFits(channel: EditChannel) =
        channel.label.codePointCount(0, channel.label.length) <= ContactSnapshots.MAX_LABEL

    /** Plans an `update` of [model]; [request] must have passed [validate]. */
    fun plan(request: ContactEditRequest, model: ContactModel): PlanResult {
        val sim = Simulation(model.contactId, model.rows)
        val before = sim.draft().toContact()
        val beforeName = ContactEditSummary.nameOf(before)
        fun reject(code: String, detail: String) = PlanResult.Rejected(code, detail, beforeName)
        if (ContactSnapshots.contact(before) == null) return reject(EditReasons.NOT_FOUND, "the contact is not shared")

        for ((key, base) in request.base) {
            val field = EditField.of(key) ?: continue
            if (ContactSnapshots.clean(base, field.limit) != field.valueIn(before)) {
                return reject(EditReasons.CONFLICT, "the ${field.label} changed on the phone")
            }
        }
        for (value in request.removeNumbers) {
            if (sim.live(Phone.CONTENT_ITEM_TYPE).none { ContactMatching.sameNumber(it.value(), value) }) {
                return reject(EditReasons.CONFLICT, "a number to remove is not on the contact")
            }
        }
        for (value in request.removeEmails) {
            if (sim.live(Email.CONTENT_ITEM_TYPE).none { ContactMatching.sameEmail(it.value(), value) }) {
                return reject(EditReasons.CONFLICT, "an email to remove is not on the contact")
            }
        }

        val writable = model.rawContacts.filter { it.writable }.map { it.id }.toSet()
        val target = model.nameRawContactId?.takeIf { it in writable } ?: writable.minOrNull()
        return sim.apply(request, target, writable, before, create = false)
    }

    /** Plans a `create` in [account]; [request] must have passed [validate]. */
    fun planCreate(request: ContactEditRequest, account: ContactAccount): PlanResult {
        val sim = Simulation(0, emptyList())
        val before = sim.draft().toContact()
        val target = ContactEditPlan.NEW_RAW_CONTACT
        return when (val result = sim.apply(request, target, setOf(target), before, create = true)) {
            is PlanResult.Rejected -> result
            is PlanResult.Ready -> PlanResult.Ready(
                ContactEditPlan(
                    ops = listOf(EditOp.InsertRawContact(account)) + result.plan.ops,
                    contactId = 0,
                    anchorRawContactId = target,
                    contactName = result.plan.contactName,
                    summary = result.plan.summary,
                ),
            )
        }
    }

    /** Android's type and custom label for a protocol label. */
    fun phoneType(label: String): Pair<Int, String?> = when (label.trim().lowercase()) {
        "mobile" -> Phone.TYPE_MOBILE to null
        "home" -> Phone.TYPE_HOME to null
        "work" -> Phone.TYPE_WORK to null
        "other", "" -> Phone.TYPE_OTHER to null
        else -> Phone.TYPE_CUSTOM to ContactSnapshots.clean(label, ContactSnapshots.MAX_LABEL)
    }

    fun emailType(label: String): Pair<Int, String?> = when (label.trim().lowercase()) {
        "mobile" -> Email.TYPE_MOBILE to null
        "home" -> Email.TYPE_HOME to null
        "work" -> Email.TYPE_WORK to null
        "other", "" -> Email.TYPE_OTHER to null
        else -> Email.TYPE_CUSTOM to ContactSnapshots.clean(label, ContactSnapshots.MAX_LABEL)
    }

    private class SimRow(
        val id: Long,
        val rawContactId: Long,
        val mimetype: String,
        val cols: Array<String?>,
        val primary: Boolean,
        val superPrimary: Boolean,
        val original: DataRow?,
    ) {
        var deleted = false

        fun text(column: Int): String = cols[column] ?: ""

        /** DATA1 as a snapshot would show it (the number or address of a phone or email row). */
        fun value(): String = ContactSnapshots.clean(text(0), Int.MAX_VALUE)

        fun put(field: EditField, value: String) {
            cols[field.column] = value.ifEmpty { null }
            // The provider recomputes the display name from the components; approximate it.
            if (mimetype == StructuredName.CONTENT_ITEM_TYPE) {
                cols[0] = listOf(text(1), text(2)).filter { it.isNotBlank() }.joinToString(" ").ifEmpty { null }
            }
        }
    }

    private class Simulation(val contactId: Long, rows: List<DataRow>) {
        val rows: MutableList<SimRow> = rows.mapTo(ArrayList()) {
            SimRow(it.id, it.rawContactId, it.mimetype, arrayOf(it.data1, it.data2, it.data3, it.data4), it.isPrimary, it.isSuperPrimary, it)
        }
        private var nextId = (rows.maxOfOrNull { it.id } ?: 0L) + 1

        /** Live rows in the order the snapshot reader sees them. */
        fun ordered(): List<SimRow> = rows.filter { !it.deleted }
            .sortedWith(compareByDescending<SimRow> { it.superPrimary }.thenByDescending { it.primary }.thenBy { it.id })

        fun live(mimetype: String): List<SimRow> = ordered().filter { it.mimetype == mimetype }

        fun draft(): ContactDraft {
            val draft = ContactDraft(contactId)
            ordered().forEach { draft.add(it.mimetype, it.text(0), it.text(1), it.text(2), it.text(3), it.id) }
            return draft
        }

        fun insert(rawContactId: Long, mimetype: String, vararg cols: String?): SimRow {
            val values = arrayOfNulls<String>(4)
            cols.forEachIndexed { index, value -> values[index] = value }
            val row = SimRow(nextId++, rawContactId, mimetype, values, primary = false, superPrimary = false, original = null)
            rows += row
            return row
        }

        private fun winnerOf(draft: ContactDraft, field: EditField): Long = when (field.mimetype) {
            StructuredName.CONTENT_ITEM_TYPE -> draft.nameRowId
            Nickname.CONTENT_ITEM_TYPE -> draft.nicknameRowId
            else -> draft.organizationRowId
        }

        fun apply(request: ContactEditRequest, target: Long?, writable: Set<Long>, before: SourceContact, create: Boolean): PlanResult {
            val beforeName = ContactEditSummary.nameOf(before)
            fun reject(code: String, detail: String) = PlanResult.Rejected(code, detail, beforeName)
            val noWritable = "no account that holds this contact can be edited"

            var removedNumbers = 0
            for (value in request.removeNumbers) {
                val matches = live(Phone.CONTENT_ITEM_TYPE).filter { ContactMatching.sameNumber(it.value(), value) }
                if (matches.any { it.rawContactId !in writable }) {
                    return reject(EditReasons.READ_ONLY, "a number to remove is saved in a read-only account")
                }
                matches.forEach { it.deleted = true }
                removedNumbers++
            }
            var removedEmails = 0
            for (value in request.removeEmails) {
                val matches = live(Email.CONTENT_ITEM_TYPE).filter { ContactMatching.sameEmail(it.value(), value) }
                if (matches.any { it.rawContactId !in writable }) {
                    return reject(EditReasons.READ_ONLY, "an email to remove is saved in a read-only account")
                }
                matches.forEach { it.deleted = true }
                removedEmails++
            }

            val changes = request.set.mapNotNull { (key, raw) ->
                val field = EditField.of(key) ?: return@mapNotNull null
                val value = ContactSnapshots.clean(raw, field.limit)
                if (value == field.valueIn(before)) null else field to value
            }
            if (changes.isNotEmpty() && target == null) return reject(EditReasons.READ_ONLY, noWritable)
            for ((field, value) in changes) {
                val row = live(field.mimetype).firstOrNull { it.rawContactId == target }
                // A writable row that the contact already shows takes the change, rather than a
                // second row of the same kind on the target.
                val shown = rows.firstOrNull { !it.deleted && it.id == winnerOf(draft(), field) && it.rawContactId in writable }
                when {
                    row != null -> row.put(field, value)
                    shown != null -> shown.put(field, value)
                    value.isNotEmpty() -> insert(target!!, field.mimetype, *defaultsFor(field.mimetype)).put(field, value)
                }
            }
            // The contact shows the first row of each kind, which can belong to another raw contact:
            // change that one too when it is writable, and refuse when it is not.
            var settled = changes.isEmpty()
            repeat(rows.size + changes.size + 1) {
                if (settled) return@repeat
                val draft = draft()
                val shown = draft.toContact()
                val wrong = changes.filter { (field, value) -> field.valueIn(shown) != value }
                if (wrong.isEmpty()) {
                    settled = true
                    return@repeat
                }
                for ((field, value) in wrong) {
                    val winner = rows.firstOrNull { !it.deleted && it.id == winnerOf(draft, field) }
                        ?: return reject(EditReasons.INVALID, "the ${field.label} cannot be changed on this contact")
                    if (winner.rawContactId !in writable) {
                        return reject(EditReasons.READ_ONLY, "the ${field.label} comes from a read-only account")
                    }
                    winner.put(field, value)
                }
            }
            if (!settled) return reject(EditReasons.INVALID, "the change cannot be shown on this contact")

            var addedNumbers = 0
            for (add in request.addNumbers) {
                val value = ContactSnapshots.clean(add.value, Int.MAX_VALUE)
                if (live(Phone.CONTENT_ITEM_TYPE).any { ContactMatching.sameNumber(it.value(), value) }) continue
                if (target == null) return reject(EditReasons.READ_ONLY, noWritable)
                val (type, label) = phoneType(add.label)
                insert(target, Phone.CONTENT_ITEM_TYPE, value, type.toString(), label)
                addedNumbers++
            }
            var addedEmails = 0
            for (add in request.addEmails) {
                val value = ContactSnapshots.clean(add.value, Int.MAX_VALUE)
                if (live(Email.CONTENT_ITEM_TYPE).any { ContactMatching.sameEmail(it.value(), value) }) continue
                if (target == null) return reject(EditReasons.READ_ONLY, noWritable)
                val (type, label) = emailType(add.label)
                insert(target, Email.CONTENT_ITEM_TYPE, value, type.toString(), label)
                addedEmails++
            }

            val after = draft().toContact()
            if (ContactSnapshots.contact(after) == null) {
                return reject(EditReasons.INVALID, "the contact would have no number or email left")
            }
            if (channelCount(after.numbers.map { it.value }, ContactSnapshots.MAX_NUMBER) > ContactSnapshots.MAX_CHANNELS &&
                channelCount(after.numbers.map { it.value }, ContactSnapshots.MAX_NUMBER) >
                channelCount(before.numbers.map { it.value }, ContactSnapshots.MAX_NUMBER)
            ) {
                return reject(EditReasons.INVALID, "the contact would have more than ${ContactSnapshots.MAX_CHANNELS} numbers")
            }
            if (channelCount(after.emails.map { it.value }, ContactSnapshots.MAX_ADDRESS) > ContactSnapshots.MAX_CHANNELS &&
                channelCount(after.emails.map { it.value }, ContactSnapshots.MAX_ADDRESS) >
                channelCount(before.emails.map { it.value }, ContactSnapshots.MAX_ADDRESS)
            ) {
                return reject(EditReasons.INVALID, "the contact would have more than ${ContactSnapshots.MAX_CHANNELS} emails")
            }
            val afterName = ContactEditSummary.nameOf(after)
            if (afterName.isEmpty() && (create || beforeName.isNotEmpty())) {
                return reject(EditReasons.INVALID, "the contact would have no name")
            }

            val ops = ops(writable) ?: return reject(EditReasons.READ_ONLY, noWritable)
            val anchor = target ?: rows.firstOrNull { it.original == null || it.deleted || changed(it) }?.rawContactId ?: -1
            val summary = ContactEditSummary.describe(
                fields = changes.map { (field, value) -> field to value.isEmpty() },
                addedNumbers = addedNumbers,
                removedNumbers = removedNumbers,
                addedEmails = addedEmails,
                removedEmails = removedEmails,
                create = create,
                past = true,
            )
            return PlanResult.Ready(ContactEditPlan(ops, contactId, anchor, afterName, summary))
        }

        private fun changed(row: SimRow): Boolean {
            val original = row.original ?: return true
            return row.cols.toList() != listOf(original.data1, original.data2, original.data3, original.data4)
        }

        /** The provider operations that turn the original rows into the simulated ones; null if one touches a read-only row. */
        private fun ops(writable: Set<Long>): List<EditOp>? {
            val deletes = ArrayList<EditOp>()
            val updates = ArrayList<EditOp>()
            val inserts = ArrayList<EditOp>()
            for (row in rows) {
                val original = row.original
                if (original == null) {
                    if (row.deleted) continue
                    if (row.rawContactId !in writable) return null
                    val values = LinkedHashMap<String, Any?>()
                    row.cols.forEachIndexed { index, value ->
                        if (value != null && !(index == 0 && row.mimetype == StructuredName.CONTENT_ITEM_TYPE)) {
                            values[COLUMNS[index]] = typed(row.mimetype, index, value)
                        }
                    }
                    inserts += EditOp.InsertData(row.rawContactId, row.mimetype, values)
                    continue
                }
                if (row.deleted) {
                    if (row.rawContactId !in writable) return null
                    deletes += EditOp.DeleteData(original.id)
                    continue
                }
                if (!changed(row)) continue
                if (row.rawContactId !in writable) return null
                val originals = listOf(original.data1, original.data2, original.data3, original.data4)
                val values = LinkedHashMap<String, Any?>()
                for (index in 0..3) {
                    if (index == 0 && row.mimetype == StructuredName.CONTENT_ITEM_TYPE) continue
                    if (row.cols[index] != originals[index]) values[COLUMNS[index]] = row.cols[index]?.let { typed(row.mimetype, index, it) }
                }
                if (values.isEmpty()) continue
                // Clearing the display name makes the provider rebuild it from the changed components.
                if (row.mimetype == StructuredName.CONTENT_ITEM_TYPE) values[StructuredName.DISPLAY_NAME] = null
                updates += EditOp.UpdateData(original.id, values)
            }
            return deletes + updates + inserts
        }
    }

    private val COLUMNS = arrayOf("data1", "data2", "data3", "data4")

    /** DATA2 holds the integer type for phone, email, organization and nickname rows. */
    private fun typed(mimetype: String, column: Int, value: String): Any =
        if (column == 1 && mimetype != StructuredName.CONTENT_ITEM_TYPE) value.toIntOrNull() ?: value else value

    private fun defaultsFor(mimetype: String): Array<String?> = when (mimetype) {
        Organization.CONTENT_ITEM_TYPE -> arrayOf(null, Organization.TYPE_WORK.toString())
        Nickname.CONTENT_ITEM_TYPE -> arrayOf(null, Nickname.TYPE_DEFAULT.toString())
        else -> emptyArray()
    }

    private fun channelCount(values: List<String>, max: Int): Int =
        values.mapNotNull { ContactSnapshots.identifier(it, max) }.distinct().size
}
