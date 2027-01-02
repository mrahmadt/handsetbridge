package io.github.mrahmadt.handsetbridge.edits

/** Reads and writes the phone's contacts for edits. [ProviderContactEditor] is the real one. */
interface ContactEditor {
    /** The contact with `Contacts._ID` [contactId], or null when there is none. */
    suspend fun readContact(contactId: Long): ContactModel?

    /** Accounts new contacts can be saved to, "This phone only" included. */
    suspend fun writableAccounts(): List<ContactAccount>

    /** Runs [plan] as one provider batch. Never throws for a provider failure. */
    suspend fun apply(plan: ContactEditPlan): ApplyOutcome
}

sealed interface ApplyOutcome {
    /** The batch ran; [contactKey] is the contact's key after it. */
    data class Applied(val contactKey: String) : ApplyOutcome

    /** The batch did not run or was rolled back: nothing changed. */
    data class Failed(val reason: String) : ApplyOutcome

    /** The batch may or may not have run. */
    data class Unknown(val reason: String) : ApplyOutcome
}

interface ContactEditPolicy {
    fun shareContacts(): Boolean
    fun allowContactEdits(): Boolean

    /** The account the user chose for new contacts, or null to use the default. */
    fun newContactAccount(): ContactAccount?
}

object NewContactAccounts {
    val LOCAL = ContactAccount(type = null, name = null, local = true)

    /**
     * The account new contacts go to: the user's choice while it is still writable, else the first
     * Google account, else this phone only.
     */
    fun choose(writable: List<ContactAccount>, chosen: ContactAccount?): ContactAccount {
        if (chosen != null) {
            if (chosen.local) return LOCAL
            writable.firstOrNull { !it.local && it.type == chosen.type && it.name == chosen.name }?.let { return it }
        }
        return writable.firstOrNull { !it.local && it.type == ContactAccount.GOOGLE_TYPE } ?: LOCAL
    }
}
