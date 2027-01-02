package io.github.mrahmadt.handsetbridge.sync

import android.provider.ContactsContract.CommonDataKinds.Email
import android.provider.ContactsContract.CommonDataKinds.Nickname
import android.provider.ContactsContract.CommonDataKinds.Organization
import android.provider.ContactsContract.CommonDataKinds.Phone
import android.provider.ContactsContract.CommonDataKinds.StructuredName
import io.github.mrahmadt.handsetbridge.protocol.SourceChannel
import io.github.mrahmadt.handsetbridge.protocol.SourceContact

/**
 * The rows of one contact, fed in primary-first order (`IS_SUPER_PRIMARY DESC, IS_PRIMARY DESC,
 * _ID ASC`). The generic data columns mean: name rows (display name, given, family), nickname
 * (name), organization (company in DATA1, job title in DATA4), phone and email (value, type, custom
 * label). The snapshot reader and the edit planner share it so both pick the same rows.
 */
internal class ContactDraft(val id: Long) {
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

    /** The data rows whose values the contact shows; -1 when none does. */
    var nameRowId = -1L
        private set
    var nicknameRowId = -1L
        private set
    var organizationRowId = -1L
        private set

    fun add(mimetype: String?, data1: String, data2: String, data3: String, data4: String, rowId: Long = -1) {
        when (mimetype) {
            StructuredName.CONTENT_ITEM_TYPE -> if (!hasName && (data1.isNotBlank() || data2.isNotBlank() || data3.isNotBlank())) {
                hasName = true
                displayName = data1
                givenName = data2
                familyName = data3
                nameRowId = rowId
            }
            Nickname.CONTENT_ITEM_TYPE -> if (nickname.isBlank()) {
                nickname = data1
                if (data1.isNotBlank()) nicknameRowId = rowId
            }
            Organization.CONTENT_ITEM_TYPE -> if (!hasOrganization && (data1.isNotBlank() || data4.isNotBlank())) {
                hasOrganization = true
                organization = data1
                jobTitle = data4
                organizationRowId = rowId
            }
            Phone.CONTENT_ITEM_TYPE -> numbers += SourceChannel(data1, ContactLabels.phone(data2.toIntOrNull() ?: 0, data3))
            Email.CONTENT_ITEM_TYPE -> emails += SourceChannel(data1, ContactLabels.email(data2.toIntOrNull() ?: 0, data3))
        }
    }

    fun toContact() = SourceContact(id, displayName, givenName, familyName, nickname, organization, jobTitle, numbers, emails)
}
