package io.github.mrahmadt.handsetbridge.protocol

import org.json.JSONArray
import org.json.JSONObject
import java.time.Instant

/** A number or email address an edit adds, with its protocol label. */
class EditChannel(val value: String, val label: String) {
    override fun toString(): String = "EditChannel([REDACTED])"
    override fun equals(other: Any?): Boolean = other is EditChannel && value == other.value && label == other.label
    override fun hashCode(): Int = 31 * value.hashCode() + label.hashCode()
}

/**
 * One `contact.edit` as the gateway sent it. Parsing is lenient: a field of the wrong type does not
 * close the socket (the gateway would re-send the same frame on every reconnect) but sets
 * [malformed], and the edit is then reported as `failed` / `invalid`.
 */
class ContactEditRequest(
    val editId: String,
    val kind: String,
    val clientName: String,
    val contactKey: String,
    /** Null when `expires_at` is missing or unreadable. */
    val expiresAtMs: Long?,
    val set: Map<String, String> = emptyMap(),
    val base: Map<String, String> = emptyMap(),
    val addNumbers: List<EditChannel> = emptyList(),
    val removeNumbers: List<String> = emptyList(),
    val addEmails: List<EditChannel> = emptyList(),
    val removeEmails: List<String> = emptyList(),
    /** Why the frame does not follow the contract's shape; null when it does. */
    val malformed: String? = null,
) {
    val isCreate: Boolean get() = kind == KIND_CREATE

    override fun toString(): String =
        "ContactEditRequest(editId=$editId, kind=$kind, contactKey=$contactKey, set=${set.keys}, " +
            "addNumbers=${addNumbers.size}, removeNumbers=${removeNumbers.size}, addEmails=${addEmails.size}, " +
            "removeEmails=${removeEmails.size}, malformed=$malformed)"

    companion object {
        const val KIND_UPDATE = "update"
        const val KIND_CREATE = "create"
    }
}

/** Parsing of the `contact.edit` frame body, shared by the frame codec and the edit store. */
object ContactEditFrames {
    /** Throws [org.json.JSONException] only when `edit_id` is missing: without it the edit cannot be answered. */
    fun parse(json: JSONObject): ContactEditRequest {
        val editId = json.getString("edit_id")
        if (editId.isBlank()) throw org.json.JSONException("blank edit_id")
        val problems = ArrayList<String>()
        fun text(name: String): String {
            if (!json.has(name) || json.isNull(name)) return ""
            val value = json.get(name)
            if (value !is String) problems += name
            return value as? String ?: ""
        }
        val expiresAt = text("expires_at").let { raw ->
            try {
                Instant.parse(raw).toEpochMilli()
            } catch (_: java.time.DateTimeException) {
                problems += "expires_at"
                null
            }
        }
        val request = ContactEditRequest(
            editId = editId,
            kind = text("kind"),
            clientName = text("client_name"),
            contactKey = text("contact_key"),
            expiresAtMs = expiresAt,
            set = stringMap(json, "set", problems),
            base = stringMap(json, "base", problems),
            addNumbers = channels(json, "add_numbers", "number", problems),
            removeNumbers = strings(json, "remove_numbers", problems),
            addEmails = channels(json, "add_emails", "address", problems),
            removeEmails = strings(json, "remove_emails", problems),
        )
        if (problems.isEmpty()) return request
        return ContactEditRequest(
            request.editId, request.kind, request.clientName, request.contactKey, request.expiresAtMs,
            request.set, request.base, request.addNumbers, request.removeNumbers, request.addEmails,
            request.removeEmails, malformed = "unexpected ${problems.distinct().joinToString(", ")}",
        )
    }

    private fun stringMap(json: JSONObject, name: String, problems: MutableList<String>): Map<String, String> {
        if (!json.has(name) || json.isNull(name)) return emptyMap()
        val obj = json.opt(name) as? JSONObject ?: run {
            problems += name
            return emptyMap()
        }
        val map = LinkedHashMap<String, String>()
        for (key in obj.keys()) {
            val value = obj.opt(key)
            if (value is String) map[key] = value else problems += name
        }
        return map
    }

    private fun array(json: JSONObject, name: String, problems: MutableList<String>): JSONArray? {
        if (!json.has(name) || json.isNull(name)) return null
        return json.opt(name) as? JSONArray ?: run {
            problems += name
            null
        }
    }

    private fun strings(json: JSONObject, name: String, problems: MutableList<String>): List<String> {
        val array = array(json, name, problems) ?: return emptyList()
        return (0 until array.length()).mapNotNull { index ->
            (array.opt(index) as? String) ?: run {
                problems += name
                null
            }
        }
    }

    private fun channels(json: JSONObject, name: String, valueField: String, problems: MutableList<String>): List<EditChannel> {
        val array = array(json, name, problems) ?: return emptyList()
        return (0 until array.length()).mapNotNull { index ->
            val entry = array.opt(index) as? JSONObject
            val value = entry?.opt(valueField) as? String
            val label = entry?.opt("label")
            if (value == null || (label != null && label != JSONObject.NULL && label !is String)) {
                problems += name
                null
            } else {
                EditChannel(value, label as? String ?: "")
            }
        }
    }
}
