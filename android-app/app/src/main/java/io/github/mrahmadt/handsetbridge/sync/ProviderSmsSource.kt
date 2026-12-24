package io.github.mrahmadt.handsetbridge.sync

import android.content.ContentResolver
import android.database.Cursor
import android.provider.Telephony
import io.github.mrahmadt.handsetbridge.send.DevicePermissions
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext

/** Read-only access to `content://sms`; never writes to the provider. */
class ProviderSmsSource(
    private val resolver: ContentResolver,
    private val permissions: DevicePermissions,
) : SmsSource {
    override fun canRead(): Boolean = permissions.canReadSms()

    override suspend fun page(
        minDateMs: Long,
        beforeDateMs: Long?,
        beforeId: Long?,
        limit: Int,
        withBody: Boolean,
    ): List<ProviderSms> {
        val clauses = mutableListOf(TYPE_FILTER, "${Telephony.Sms.DATE} >= ?")
        val args = mutableListOf(minDateMs.toString())
        if (beforeDateMs != null && beforeId != null) {
            clauses += "(${Telephony.Sms.DATE} < ? OR (${Telephony.Sms.DATE} = ? AND ${Telephony.Sms._ID} < ?))"
            args += listOf(beforeDateMs.toString(), beforeDateMs.toString(), beforeId.toString())
        }
        return query(clauses.joinToString(" AND "), args, "${Telephony.Sms.DATE} DESC, ${Telephony.Sms._ID} DESC", limit, withBody)
    }

    override suspend fun after(afterId: Long, minDateMs: Long, limit: Int): List<ProviderSms> = query(
        "$TYPE_FILTER AND ${Telephony.Sms._ID} > ? AND ${Telephony.Sms.DATE} >= ?",
        listOf(afterId.toString(), minDateMs.toString()),
        "${Telephony.Sms._ID} ASC",
        limit,
        withBody = true,
    )

    override suspend fun read(id: Long): ProviderSms? = query(
        "$TYPE_FILTER AND ${Telephony.Sms._ID} = ?",
        listOf(id.toString()),
        null,
        1,
        withBody = true,
    ).firstOrNull()

    override suspend fun countSince(minDateMs: Long): Int = withContext(Dispatchers.IO) {
        open(arrayOf(Telephony.Sms._ID), "$TYPE_FILTER AND ${Telephony.Sms.DATE} >= ?", listOf(minDateMs.toString()), null)
            .use { it.count }
    }

    private suspend fun query(
        selection: String,
        args: List<String>,
        order: String?,
        limit: Int,
        withBody: Boolean,
    ): List<ProviderSms> = withContext(Dispatchers.IO) {
        val projection = buildList {
            add(Telephony.Sms._ID)
            add(Telephony.Sms.DATE)
            add(Telephony.Sms.TYPE)
            add(Telephony.Sms.ADDRESS)
            add(Telephony.Sms.READ)
            add(Telephony.Sms.SUBSCRIPTION_ID)
            if (withBody) add(Telephony.Sms.BODY)
        }.toTypedArray()
        open(projection, selection, args, order).use { cursor ->
            val id = cursor.getColumnIndexOrThrow(Telephony.Sms._ID)
            val date = cursor.getColumnIndexOrThrow(Telephony.Sms.DATE)
            val type = cursor.getColumnIndexOrThrow(Telephony.Sms.TYPE)
            val address = cursor.getColumnIndexOrThrow(Telephony.Sms.ADDRESS)
            val read = cursor.getColumnIndexOrThrow(Telephony.Sms.READ)
            val sub = cursor.getColumnIndex(Telephony.Sms.SUBSCRIPTION_ID)
            val body = if (withBody) cursor.getColumnIndexOrThrow(Telephony.Sms.BODY) else -1
            val rows = ArrayList<ProviderSms>(minOf(limit, 256))
            while (rows.size < limit && cursor.moveToNext()) {
                rows += ProviderSms(
                    id = cursor.getLong(id),
                    dateMs = cursor.getLong(date),
                    type = cursor.getInt(type),
                    address = cursor.getString(address),
                    body = if (body >= 0) cursor.getString(body) else null,
                    read = cursor.getInt(read) != 0,
                    subscriptionId = if (sub >= 0) cursor.getInt(sub) else -1,
                )
            }
            rows
        }
    }

    // A null cursor means the provider is unavailable; treating it as "no rows" would mark a backfill complete.
    private fun open(projection: Array<String>, selection: String, args: List<String>, order: String?): Cursor =
        resolver.query(Telephony.Sms.CONTENT_URI, projection, selection, args.toTypedArray(), order)
            ?: throw IllegalStateException("SMS provider unavailable")

    private companion object {
        const val TYPE_FILTER = "(${Telephony.Sms.TYPE} = 1 OR ${Telephony.Sms.TYPE} = 2)"
    }
}
