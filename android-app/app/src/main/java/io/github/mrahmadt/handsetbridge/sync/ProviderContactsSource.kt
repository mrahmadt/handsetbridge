package io.github.mrahmadt.handsetbridge.sync

import android.content.ContentResolver
import android.database.Cursor
import android.provider.ContactsContract
import android.provider.ContactsContract.CommonDataKinds.Email
import android.provider.ContactsContract.CommonDataKinds.Nickname
import android.provider.ContactsContract.CommonDataKinds.Organization
import android.provider.ContactsContract.CommonDataKinds.Phone
import android.provider.ContactsContract.CommonDataKinds.StructuredName
import android.provider.ContactsContract.Data
import io.github.mrahmadt.handsetbridge.protocol.SourceChannel
import io.github.mrahmadt.handsetbridge.protocol.SourceContact
import io.github.mrahmadt.handsetbridge.send.DevicePermissions
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.withContext

/**
 * Read-only access to `ContactsContract`. It reads names, organizations, phone numbers and emails
 * only: no notes, photos, addresses, birthdays or account names, and it never writes.
 */
class ProviderContactsSource(
    private val resolver: ContentResolver,
    private val permissions: DevicePermissions,
) : ContactsSource {
    override fun canRead(): Boolean = permissions.canReadContacts()

    override suspend fun read(): List<SourceContact> = withContext(Dispatchers.IO) {
        // The data table can still hold rows of contacts that were deleted on the phone; the contacts
        // table only lists live ones.
        val live = liveContactIds()
        val contacts = ArrayList<SourceContact>()
        var draft: Draft? = null
        var scanned = 0

        fun finish() {
            draft?.let { if (it.id in live) contacts += it.toContact() }
            draft = null
        }

        openData().use { cursor ->
            val contactId = cursor.getColumnIndexOrThrow(Data.CONTACT_ID)
            val mimetype = cursor.getColumnIndexOrThrow(Data.MIMETYPE)
            val data1 = cursor.getColumnIndexOrThrow(Data.DATA1)
            val data2 = cursor.getColumnIndexOrThrow(Data.DATA2)
            val data3 = cursor.getColumnIndexOrThrow(Data.DATA3)
            val data4 = cursor.getColumnIndexOrThrow(Data.DATA4)
            while (cursor.moveToNext()) {
                if (++scanned % CANCEL_CHECK_ROWS == 0) ensureActive()
                val id = cursor.getLong(contactId)
                if (draft?.id != id) {
                    finish()
                    if (contacts.size >= MAX_SCANNED_CONTACTS) break
                    draft = Draft(id)
                }
                draft?.add(
                    cursor.getString(mimetype),
                    cursor.text(data1),
                    cursor.text(data2),
                    cursor.text(data3),
                    cursor.text(data4),
                )
            }
        }
        finish()
        contacts
    }

    private fun liveContactIds(): Set<Long> {
        val cursor = resolver.query(ContactsContract.Contacts.CONTENT_URI, arrayOf(ContactsContract.Contacts._ID), null, null, null)
            ?: throw IllegalStateException("Contacts provider unavailable")
        return cursor.use {
            val id = it.getColumnIndexOrThrow(ContactsContract.Contacts._ID)
            val ids = HashSet<Long>()
            while (it.moveToNext()) ids += it.getLong(id)
            ids
        }
    }

    // A null cursor means the provider is unavailable; treating it as "no contacts" would wipe the gateway's copy.
    private fun openData(): Cursor = resolver.query(
        Data.CONTENT_URI,
        arrayOf(Data.CONTACT_ID, Data.MIMETYPE, Data.DATA1, Data.DATA2, Data.DATA3, Data.DATA4),
        "${Data.MIMETYPE} IN (?,?,?,?,?)",
        arrayOf(
            StructuredName.CONTENT_ITEM_TYPE,
            Nickname.CONTENT_ITEM_TYPE,
            Organization.CONTENT_ITEM_TYPE,
            Phone.CONTENT_ITEM_TYPE,
            Email.CONTENT_ITEM_TYPE,
        ),
        "${Data.CONTACT_ID} ASC, ${Data.IS_SUPER_PRIMARY} DESC, ${Data.IS_PRIMARY} DESC, ${Data._ID} ASC",
    ) ?: throw IllegalStateException("Contacts provider unavailable")

    private fun Cursor.text(index: Int): String = getString(index) ?: ""

    /**
     * The rows of one contact, collected in primary-first order. The generic data columns mean:
     * name rows (display name, given, family), nickname (name), organization (company in DATA1, job
     * title in DATA4), phone and email (value, type, custom label).
     */
    private class Draft(val id: Long) {
        private var displayName = ""
        private var givenName = ""
        private var familyName = ""
        private var nickname = ""
        private var organization = ""
        private var jobTitle = ""
        private var hasName = false
        private var hasOrganization = false
        private val numbers = ArrayList<SourceChannel>()
        private val emails = ArrayList<SourceChannel>()

        fun add(mimetype: String?, data1: String, data2: String, data3: String, data4: String) {
            when (mimetype) {
                StructuredName.CONTENT_ITEM_TYPE -> if (!hasName && (data1.isNotBlank() || data2.isNotBlank() || data3.isNotBlank())) {
                    hasName = true
                    displayName = data1
                    givenName = data2
                    familyName = data3
                }
                Nickname.CONTENT_ITEM_TYPE -> if (nickname.isBlank()) nickname = data1
                Organization.CONTENT_ITEM_TYPE -> if (!hasOrganization && (data1.isNotBlank() || data4.isNotBlank())) {
                    hasOrganization = true
                    organization = data1
                    jobTitle = data4
                }
                Phone.CONTENT_ITEM_TYPE -> numbers += SourceChannel(data1, ContactLabels.phone(data2.toIntOrNull() ?: 0, data3))
                Email.CONTENT_ITEM_TYPE -> emails += SourceChannel(data1, ContactLabels.email(data2.toIntOrNull() ?: 0, data3))
            }
        }

        fun toContact() = SourceContact(id, displayName, givenName, familyName, nickname, organization, jobTitle, numbers, emails)
    }

    private companion object {
        const val CANCEL_CHECK_ROWS = 500

        // A guard against a pathological address book exhausting memory; the snapshot caps far below this.
        const val MAX_SCANNED_CONTACTS = 50_000
    }
}

/** Maps Android's phone and email types to the protocol's labels: mobile, home, work, other, or the user's own. */
object ContactLabels {
    fun phone(type: Int, customLabel: String?): String = when (type) {
        Phone.TYPE_MOBILE, Phone.TYPE_WORK_MOBILE -> "mobile"
        Phone.TYPE_HOME -> "home"
        Phone.TYPE_WORK -> "work"
        Phone.TYPE_CUSTOM -> custom(customLabel)
        else -> OTHER
    }

    fun email(type: Int, customLabel: String?): String = when (type) {
        Email.TYPE_MOBILE -> "mobile"
        Email.TYPE_HOME -> "home"
        Email.TYPE_WORK -> "work"
        Email.TYPE_CUSTOM -> custom(customLabel)
        else -> OTHER
    }

    private fun custom(label: String?): String {
        val trimmed = label?.trim().orEmpty()
        val apple = APPLE_LABEL.matchEntire(trimmed) ?: return trimmed.ifEmpty { OTHER }
        // Apple's internal names, e.g. "_$!<OtherFAX>!$_": split camel case ("OtherFAX" -> "other fax").
        val words = apple.groupValues[1].replace(CAMEL_BOUNDARY, " ").trim().lowercase()
        return words.ifEmpty { OTHER }
    }

    /** iCloud sync and Apple vCards store built-in labels such as `_$!<Mobile>!$_` as custom text. */
    private val APPLE_LABEL = Regex("_\\\$!<(.*)>!\\\$_")
    private val CAMEL_BOUNDARY = Regex("""(?<=[a-z]{2})(?=[A-Z])""")

    private const val OTHER = "other"
}
