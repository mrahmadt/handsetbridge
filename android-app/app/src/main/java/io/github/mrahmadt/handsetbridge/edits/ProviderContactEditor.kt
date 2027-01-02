package io.github.mrahmadt.handsetbridge.edits

import android.content.ContentProviderOperation
import android.content.ContentResolver
import android.content.ContentUris
import android.content.Context
import android.content.OperationApplicationException
import android.os.Build
import android.os.RemoteException
import android.provider.ContactsContract
import android.provider.ContactsContract.CommonDataKinds.Email
import android.provider.ContactsContract.CommonDataKinds.Nickname
import android.provider.ContactsContract.CommonDataKinds.Organization
import android.provider.ContactsContract.CommonDataKinds.Phone
import android.provider.ContactsContract.CommonDataKinds.StructuredName
import android.provider.ContactsContract.Contacts
import android.provider.ContactsContract.Data
import android.provider.ContactsContract.RawContacts
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext

/**
 * The thin `ContactsContract` side of contact edits: reads one contact into a [ContactModel] and
 * runs a [ContactEditPlan] as a single `applyBatch`. It never deletes a contact or raw contact,
 * and only writes raw contacts [isWritable] accepts.
 */
class ProviderContactEditor(private val context: Context) : ContactEditor {
    private val resolver: ContentResolver get() = context.contentResolver

    override suspend fun readContact(contactId: Long): ContactModel? = withContext(Dispatchers.IO) {
        val nameRawContactId = resolver.query(
            ContentUris.withAppendedId(Contacts.CONTENT_URI, contactId),
            arrayOf(Contacts.NAME_RAW_CONTACT_ID),
            null,
            null,
            null,
        )?.use { cursor ->
            if (!cursor.moveToFirst()) return@withContext null
            cursor.getLong(0).takeIf { !cursor.isNull(0) }
        } ?: throw IllegalStateException("Contacts provider unavailable")

        val uploading = uploadingAccountTypes()
        val rawContacts = resolver.query(
            RawContacts.CONTENT_URI,
            arrayOf(RawContacts._ID, RawContacts.ACCOUNT_TYPE, RawContacts.ACCOUNT_NAME, RawContacts.DATA_SET),
            "${RawContacts.CONTACT_ID} = ? AND ${RawContacts.DELETED} = 0",
            arrayOf(contactId.toString()),
            "${RawContacts._ID} ASC",
        )?.use { cursor ->
            val list = ArrayList<RawContactInfo>()
            while (cursor.moveToNext()) {
                val type = cursor.getString(1)
                list += RawContactInfo(
                    id = cursor.getLong(0),
                    accountType = type,
                    accountName = cursor.getString(2),
                    writable = isWritable(type, cursor.getString(3), uploading),
                )
            }
            list
        } ?: throw IllegalStateException("Contacts provider unavailable")
        if (rawContacts.isEmpty()) return@withContext null

        val rows = resolver.query(
            Data.CONTENT_URI,
            arrayOf(
                Data._ID, Data.RAW_CONTACT_ID, Data.MIMETYPE, Data.DATA1, Data.DATA2, Data.DATA3, Data.DATA4,
                Data.IS_PRIMARY, Data.IS_SUPER_PRIMARY,
            ),
            "${Data.CONTACT_ID} = ? AND ${Data.MIMETYPE} IN (?,?,?,?,?)",
            arrayOf(
                contactId.toString(),
                StructuredName.CONTENT_ITEM_TYPE,
                Nickname.CONTENT_ITEM_TYPE,
                Organization.CONTENT_ITEM_TYPE,
                Phone.CONTENT_ITEM_TYPE,
                Email.CONTENT_ITEM_TYPE,
            ),
            "${Data._ID} ASC",
        )?.use { cursor ->
            val known = rawContacts.map { it.id }.toSet()
            val list = ArrayList<DataRow>()
            while (cursor.moveToNext()) {
                val rawContactId = cursor.getLong(1)
                if (rawContactId !in known) continue
                list += DataRow(
                    id = cursor.getLong(0),
                    rawContactId = rawContactId,
                    mimetype = cursor.getString(2),
                    data1 = cursor.getString(3),
                    data2 = cursor.getString(4),
                    data3 = cursor.getString(5),
                    data4 = cursor.getString(6),
                    isPrimary = cursor.getInt(7) != 0,
                    isSuperPrimary = cursor.getInt(8) != 0,
                )
            }
            list
        } ?: throw IllegalStateException("Contacts provider unavailable")
        ContactModel(contactId, nameRawContactId, rawContacts, rows)
    }

    /**
     * Accounts that already hold contacts and whose sync adapter uploads changes, plus this phone
     * only. Found from the contacts themselves, so no `GET_ACCOUNTS` permission is needed.
     */
    override suspend fun writableAccounts(): List<ContactAccount> = withContext(Dispatchers.IO) {
        val uploading = uploadingAccountTypes()
        val local = localAccountType()
        val accounts = LinkedHashSet<ContactAccount>()
        resolver.query(
            RawContacts.CONTENT_URI,
            arrayOf(RawContacts.ACCOUNT_TYPE, RawContacts.ACCOUNT_NAME, RawContacts.DATA_SET),
            "${RawContacts.DELETED} = 0",
            null,
            "${RawContacts._ID} ASC",
        )?.use { cursor ->
            while (cursor.moveToNext()) {
                val type = cursor.getString(0) ?: continue
                val name = cursor.getString(1) ?: continue
                if (type == local) continue
                if (isWritable(type, cursor.getString(2), uploading)) accounts += ContactAccount(type, name, local = false)
            }
        }
        accounts.sortedWith(compareBy<ContactAccount> { it.type != ContactAccount.GOOGLE_TYPE }) + NewContactAccounts.LOCAL
    }

    override suspend fun apply(plan: ContactEditPlan): ApplyOutcome = withContext(Dispatchers.IO) {
        val ops = ArrayList<ContentProviderOperation>()
        for (op in plan.ops) {
            ops += when (op) {
                is EditOp.InsertRawContact -> ContentProviderOperation.newInsert(RawContacts.CONTENT_URI)
                    .withValue(RawContacts.ACCOUNT_TYPE, if (op.account.local) localAccountType() else op.account.type)
                    .withValue(RawContacts.ACCOUNT_NAME, if (op.account.local) localAccountName() else op.account.name)
                    .build()
                is EditOp.InsertData -> ContentProviderOperation.newInsert(Data.CONTENT_URI).apply {
                    if (op.rawContactId == ContactEditPlan.NEW_RAW_CONTACT) {
                        withValueBackReference(Data.RAW_CONTACT_ID, 0)
                    } else {
                        withValue(Data.RAW_CONTACT_ID, op.rawContactId)
                    }
                    withValue(Data.MIMETYPE, op.mimetype)
                    op.values.forEach { (column, value) -> withValue(column, value) }
                }.build()
                is EditOp.UpdateData -> ContentProviderOperation.newUpdate(ContentUris.withAppendedId(Data.CONTENT_URI, op.dataId))
                    .apply { op.values.forEach { (column, value) -> withValue(column, value) } }
                    // The row must still be there; a vanished row rolls the whole batch back.
                    .withExpectedCount(1)
                    .build()
                is EditOp.DeleteData -> ContentProviderOperation.newDelete(ContentUris.withAppendedId(Data.CONTENT_URI, op.dataId))
                    .withExpectedCount(1)
                    .build()
            }
        }
        val results = try {
            resolver.applyBatch(ContactsContract.AUTHORITY, ops)
        } catch (_: SecurityException) {
            return@withContext ApplyOutcome.Failed("${EditReasons.PERMISSION_DENIED}: the app may not change contacts")
        } catch (_: OperationApplicationException) {
            // An expected row count did not match; the provider rolled the whole batch back.
            return@withContext ApplyOutcome.Failed("${EditReasons.CONFLICT}: the contact changed on the phone during the edit")
        } catch (_: RemoteException) {
            // The provider process died: the batch may have committed just before.
            return@withContext ApplyOutcome.Unknown("${EditReasons.RESTART_AFTER_ATTEMPT}: the contacts app stopped during the edit")
        } catch (_: RuntimeException) {
            // Thrown inside the provider's transaction, which is then rolled back.
            return@withContext ApplyOutcome.Failed("${EditReasons.INVALID}: the contacts app refused the change")
        }

        val anchor = if (plan.anchorRawContactId == ContactEditPlan.NEW_RAW_CONTACT) {
            results.firstOrNull()?.uri?.let { runCatching { ContentUris.parseId(it) }.getOrNull() }
        } else {
            plan.anchorRawContactId.takeIf { it > 0 }
        }
        val contactId = anchor?.let(::contactIdOf) ?: plan.contactId.takeIf { it > 0 }
            ?: return@withContext ApplyOutcome.Unknown(
                "${EditReasons.RESTART_AFTER_ATTEMPT}: the new contact was saved but could not be found",
            )
        ApplyOutcome.Applied("c$contactId")
    }

    private fun contactIdOf(rawContactId: Long): Long? = try {
        resolver.query(
            ContentUris.withAppendedId(RawContacts.CONTENT_URI, rawContactId),
            arrayOf(RawContacts.CONTACT_ID),
            null,
            null,
            null,
        )?.use { cursor -> if (cursor.moveToFirst() && !cursor.isNull(0)) cursor.getLong(0).takeIf { it > 0 } else null }
    } catch (_: RuntimeException) {
        null
    }

    /** The device's own account for contacts on this phone only; null (no account) before Android 14. */
    private fun localAccountType(): String? =
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.UPSIDE_DOWN_CAKE) RawContacts.getLocalAccountType(context) else null

    private fun localAccountName(): String? =
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.UPSIDE_DOWN_CAKE) RawContacts.getLocalAccountName(context) else null

    /** Contact account types whose sync adapter sends changes made on the phone back to the account. */
    private fun uploadingAccountTypes(): Set<String> = ContentResolver.getSyncAdapterTypes()
        .filter { it.authority == ContactsContract.AUTHORITY && it.supportsUploading() }
        .mapTo(HashSet()) { it.accountType }

    private fun isWritable(accountType: String?, dataSet: String?, uploading: Set<String>): Boolean = when {
        dataSet != null -> false
        accountType == null -> true
        accountType == localAccountType() -> true
        else -> accountType in uploading
    }
}
