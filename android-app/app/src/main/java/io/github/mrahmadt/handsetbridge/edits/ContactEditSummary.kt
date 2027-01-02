package io.github.mrahmadt.handsetbridge.edits

import io.github.mrahmadt.handsetbridge.protocol.ContactEditRequest
import io.github.mrahmadt.handsetbridge.protocol.ContactSnapshots
import io.github.mrahmadt.handsetbridge.protocol.SourceContact

/** Short, plain descriptions of an edit for the phone's list. They never contain a number or email. */
object ContactEditSummary {
    private const val MAX_NAME = 128
    private const val MAX_CLIENT_NAME = 64

    /** A contact's name from its name fields only (never the number fallback a snapshot uses). */
    fun nameOf(contact: SourceContact): String {
        val given = ContactSnapshots.clean(contact.givenName, MAX_NAME)
        val family = ContactSnapshots.clean(contact.familyName, MAX_NAME)
        return ContactSnapshots.clean(contact.displayName, MAX_NAME)
            .ifEmpty { listOf(given, family).filter { it.isNotEmpty() }.joinToString(" ") }
            .ifEmpty { ContactSnapshots.clean(contact.nickname, MAX_NAME) }
            .ifEmpty { ContactSnapshots.clean(contact.organization, MAX_NAME) }
    }

    /** The name a `create` asks for, for an edit that was never planned. */
    fun requestedName(request: ContactEditRequest): String {
        if (!request.isCreate) return ""
        fun field(field: EditField) = ContactSnapshots.clean(request.set[field.key].orEmpty(), MAX_NAME)
        return listOf(field(EditField.GIVEN_NAME), field(EditField.FAMILY_NAME)).filter { it.isNotEmpty() }.joinToString(" ")
            .ifEmpty { field(EditField.ORGANIZATION) }
    }

    fun clientName(raw: String): String = ContactSnapshots.clean(raw, MAX_CLIENT_NAME).ifEmpty { "An app" }

    /** What [request] asks for, before it is checked. */
    fun requested(request: ContactEditRequest): String = describe(
        fields = request.set.mapNotNull { (key, value) -> EditField.of(key)?.let { it to value.isBlank() } }
            .filter { (field, cleared) -> !(request.isCreate && (cleared || field.isName())) },
        addedNumbers = request.addNumbers.size,
        removedNumbers = request.removeNumbers.size,
        addedEmails = request.addEmails.size,
        removedEmails = request.removeEmails.size,
        create = request.isCreate,
        past = false,
    )

    /**
     * For example "changed last name, cleared job title, added a number, removed 2 emails"
     * ([past]) or "change last name, add a number" (requested).
     */
    fun describe(
        fields: List<Pair<EditField, Boolean>>,
        addedNumbers: Int,
        removedNumbers: Int,
        addedEmails: Int,
        removedEmails: Int,
        create: Boolean,
        past: Boolean,
    ): String {
        val parts = ArrayList<String>()
        for ((field, cleared) in fields.sortedBy { it.first.ordinal }) {
            if (create && field.isName()) continue
            val verb = when {
                cleared -> if (past) "cleared" else "clear"
                create -> "set"
                else -> if (past) "changed" else "change"
            }
            parts += "$verb ${field.label}"
        }
        fun count(n: Int, verbPast: String, verbNow: String, one: String, many: String) {
            if (n <= 0) return
            val verb = if (past) verbPast else verbNow
            parts += if (n == 1) "$verb $one" else "$verb $n $many"
        }
        count(addedNumbers, "added", "add", "a number", "numbers")
        count(removedNumbers, "removed", "remove", "a number", "numbers")
        count(addedEmails, "added", "add", "an email", "emails")
        count(removedEmails, "removed", "remove", "an email", "emails")
        if (parts.isEmpty()) return if (past) "nothing needed to change" else "no changes"
        return parts.joinToString(", ")
    }

    private fun EditField.isName() = this == EditField.GIVEN_NAME || this == EditField.FAMILY_NAME
}
