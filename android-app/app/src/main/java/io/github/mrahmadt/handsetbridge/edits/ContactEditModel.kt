package io.github.mrahmadt.handsetbridge.edits

/** A raw contact of the contact being edited. Only [writable] ones are ever changed. */
data class RawContactInfo(val id: Long, val accountType: String?, val accountName: String?, val writable: Boolean)

/** One name, nickname, organization, phone or email row of the contact, with the generic data columns. */
class DataRow(
    val id: Long,
    val rawContactId: Long,
    val mimetype: String,
    val data1: String? = null,
    val data2: String? = null,
    val data3: String? = null,
    val data4: String? = null,
    val isPrimary: Boolean = false,
    val isSuperPrimary: Boolean = false,
) {
    override fun toString(): String = "DataRow(id=$id, rawContactId=$rawContactId, mimetype=$mimetype, …=[REDACTED])"
}

/** What the contacts provider holds for one contact (`Contacts._ID`). */
class ContactModel(
    val contactId: Long,
    /** `Contacts.NAME_RAW_CONTACT_ID`: the raw contact the contact's name comes from. */
    val nameRawContactId: Long?,
    val rawContacts: List<RawContactInfo>,
    val rows: List<DataRow>,
)

/** An account new contacts can be saved to; [local] is "This phone only". */
data class ContactAccount(val type: String?, val name: String?, val local: Boolean) {
    companion object {
        const val GOOGLE_TYPE = "com.google"
    }
}

/** One change to the provider. Values are keyed by `ContactsContract.Data` column names. */
sealed interface EditOp {
    /** Only in a create plan, always first; [InsertData] rows with [ContactEditPlan.NEW_RAW_CONTACT] refer to it. */
    data class InsertRawContact(val account: ContactAccount) : EditOp

    data class InsertData(val rawContactId: Long, val mimetype: String, val values: Map<String, Any?>) : EditOp {
        override fun toString(): String = "InsertData(rawContactId=$rawContactId, mimetype=$mimetype, columns=${values.keys})"
    }

    data class UpdateData(val dataId: Long, val values: Map<String, Any?>) : EditOp {
        override fun toString(): String = "UpdateData(dataId=$dataId, columns=${values.keys})"
    }

    data class DeleteData(val dataId: Long) : EditOp
}

/** The provider changes for one edit, applied in a single batch. An empty [ops] means nothing needs to change. */
class ContactEditPlan(
    val ops: List<EditOp>,
    /** The contact as the gateway knows it (0 for a create). */
    val contactId: Long,
    /** A raw contact of the contact after the batch, to find its (possibly new) `Contacts._ID`. */
    val anchorRawContactId: Long,
    /** The contact's name after the edit, for the phone's edit list; never a number or email. */
    val contactName: String,
    /** What the edit changes, for the phone's edit list; never a number or email. */
    val summary: String,
) {
    override fun toString(): String = "ContactEditPlan(ops=$ops, contactId=$contactId)"

    companion object {
        /** Stands for the raw contact a create plan inserts first. */
        const val NEW_RAW_CONTACT = -1L
    }
}

/** The reason codes of `contact.edit.result`. */
object EditReasons {
    const val EXPIRED = "expired"
    const val EDITS_DISABLED = "edits_disabled"
    const val PERMISSION_DENIED = "permission_denied"
    const val NOT_FOUND = "not_found"
    const val CONFLICT = "conflict"
    const val READ_ONLY = "read_only"
    const val INVALID = "invalid"
    const val RESTART_AFTER_ATTEMPT = "restart_after_attempt"

    /** The code a stored reason starts with, for the phone's edit list. */
    fun codeOf(reason: String): String = reason.substringBefore(':').trim()
}

sealed interface PlanResult {
    class Ready(val plan: ContactEditPlan) : PlanResult

    class Rejected(val code: String, val detail: String, val contactName: String = "") : PlanResult {
        val reason: String get() = "$code: $detail"
        override fun toString(): String = "Rejected($reason)"
    }
}
