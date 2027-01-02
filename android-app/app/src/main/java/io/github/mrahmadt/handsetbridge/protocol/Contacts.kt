package io.github.mrahmadt.handsetbridge.protocol

import java.security.MessageDigest

/** A phone number or email address as read from the provider, before any sanitizing. */
class SourceChannel(val value: String, val label: String) {
    override fun toString(): String = "SourceChannel(value=[REDACTED], label=[REDACTED])"
}

/** One contact as read from the provider. Every text field may be unclean; [ContactSnapshots] fixes that. */
class SourceContact(
    val id: Long,
    val displayName: String = "",
    val givenName: String = "",
    val familyName: String = "",
    val nickname: String = "",
    val organization: String = "",
    val jobTitle: String = "",
    val numbers: List<SourceChannel> = emptyList(),
    val emails: List<SourceChannel> = emptyList(),
) {
    override fun toString(): String = "SourceContact(id=$id, numbers=${numbers.size}, emails=${emails.size}, …=[REDACTED])"
}

/** The wire form of a number in `contacts.snapshot`. Always within the protocol's limits. */
class ContactNumber(val number: String, val label: String) {
    override fun toString(): String = "ContactNumber([REDACTED])"
    override fun equals(other: Any?): Boolean = other is ContactNumber && number == other.number && label == other.label
    override fun hashCode(): Int = 31 * number.hashCode() + label.hashCode()
}

class ContactEmail(val address: String, val label: String) {
    override fun toString(): String = "ContactEmail([REDACTED])"
    override fun equals(other: Any?): Boolean = other is ContactEmail && address == other.address && label == other.label
    override fun hashCode(): Int = 31 * address.hashCode() + label.hashCode()
}

/** The wire form of a contact in `contacts.snapshot`. Always within the protocol's limits. */
class Contact(
    val contactKey: String,
    val displayName: String,
    val givenName: String,
    val familyName: String,
    val nickname: String,
    val organization: String,
    val jobTitle: String,
    val numbers: List<ContactNumber>,
    val emails: List<ContactEmail>,
) {
    override fun toString(): String = "Contact(contactKey=$contactKey, …=[REDACTED])"
}

/** The full, final set of contacts to mirror on the gateway, and the digest that identifies it. */
class ContactSnapshot(val contacts: List<Contact>, val digest: String) {
    val count: Int get() = contacts.size

    override fun toString(): String = "ContactSnapshot(count=$count, digest=$digest)"

    companion object {
        val EMPTY = ContactSnapshot(emptyList(), "")
    }
}

/**
 * Turns raw provider rows into a [ContactSnapshot]: applies the protocol's limits by truncating or
 * dropping (never by emitting something the gateway would reject), puts everything in a canonical
 * order, and hashes the final content so equal contact sets always have the same digest.
 */
object ContactSnapshots {
    const val MAX_CONTACTS = 20_000
    const val MAX_CHANNELS = 20
    const val MAX_KEY_LENGTH = 64
    const val MAX_DISPLAY_NAME = 256
    const val MAX_ORGANIZATION = 256
    const val MAX_SHORT_NAME = 128
    const val MAX_NUMBER = 64
    const val MAX_ADDRESS = 320
    const val MAX_LABEL = 64
    const val DEFAULT_LABEL = "other"

    /**
     * Upper bound for the serialized contacts of one snapshot. A snapshot is queued on the socket all
     * at once and OkHttp closes the socket when more than 16 MiB are queued, so an enormous address
     * book is cut (deterministically, after sorting) instead of overflowing the queue.
     */
    const val MAX_SNAPSHOT_BYTES = 12 * 1024 * 1024

    private const val DIGEST_PREFIX = "HB-contacts-v1"

    fun build(raw: List<SourceContact>, maxSnapshotBytes: Int = MAX_SNAPSHOT_BYTES): ContactSnapshot {
        val sorted = raw.asSequence()
            .filter { it.id >= 0 }
            .mapNotNull(::contact)
            .distinctBy { it.contactKey }
            .sortedBy { it.contactKey }
            .take(MAX_CONTACTS)
            .toList()
        var bytes = 0L
        val kept = ArrayList<Contact>(sorted.size)
        for (contact in sorted) {
            bytes += FrameCodec.contactJson(contact).toByteArray(Charsets.UTF_8).size + 1
            if (bytes > maxSnapshotBytes) break
            kept += contact
        }
        if (kept.isEmpty()) return ContactSnapshot.EMPTY
        return ContactSnapshot(kept, digest(kept))
    }

    /** One contact as a snapshot would carry it; null when it has no number or email and so is not shared. */
    internal fun contact(raw: SourceContact): Contact? {
        val numbers = raw.numbers
            .mapNotNull { channel -> identifier(channel.value, MAX_NUMBER)?.let { ContactNumber(it, label(channel.label)) } }
            .sortedWith(compareBy({ it.number }, { it.label }))
            .distinctBy { it.number }
            .take(MAX_CHANNELS)
        val emails = raw.emails
            .mapNotNull { channel -> identifier(channel.value, MAX_ADDRESS)?.let { ContactEmail(it, label(channel.label)) } }
            .sortedWith(compareBy({ it.address }, { it.label }))
            .distinctBy { it.address }
            .take(MAX_CHANNELS)
        if (numbers.isEmpty() && emails.isEmpty()) return null
        val given = clean(raw.givenName, MAX_SHORT_NAME)
        val family = clean(raw.familyName, MAX_SHORT_NAME)
        val display = clean(raw.displayName, MAX_DISPLAY_NAME)
            .ifEmpty { clean(listOf(given, family).filter { it.isNotEmpty() }.joinToString(" "), MAX_DISPLAY_NAME) }
            .ifEmpty { clean(numbers.firstOrNull()?.number ?: emails.first().address, MAX_DISPLAY_NAME) }
        return Contact(
            contactKey = "c${raw.id}",
            displayName = display,
            givenName = given,
            familyName = family,
            nickname = clean(raw.nickname, MAX_SHORT_NAME),
            organization = clean(raw.organization, MAX_ORGANIZATION),
            jobTitle = clean(raw.jobTitle, MAX_SHORT_NAME),
            numbers = numbers,
            emails = emails,
        )
    }

    private fun label(raw: String): String = clean(raw, MAX_LABEL).ifEmpty { DEFAULT_LABEL }

    /** A number or address is identifying, so one that does not fit is dropped rather than cut short. */
    internal fun identifier(raw: String, maxCodePoints: Int): String? {
        val cleaned = clean(raw, Int.MAX_VALUE)
        if (cleaned.isEmpty() || cleaned.codePointCount(0, cleaned.length) > maxCodePoints) return null
        return cleaned
    }

    /**
     * Repairs lone surrogates, drops control characters (tabs and line breaks become spaces), trims,
     * and truncates to [maxCodePoints] without splitting a surrogate pair. Format characters such as
     * ZWNJ and ZWJ stay: they change how Persian and Arabic names are shaped.
     */
    internal fun clean(raw: String, maxCodePoints: Int): String {
        val fixed = FrameCodec.replaceLoneSurrogates(raw)
        val out = StringBuilder(fixed.length)
        var index = 0
        while (index < fixed.length) {
            val codePoint = fixed.codePointAt(index)
            index += Character.charCount(codePoint)
            when {
                codePoint == 0x09 || codePoint == 0x0A || codePoint == 0x0D || codePoint == 0x85 -> out.append(' ')
                Character.isISOControl(codePoint) -> Unit
                else -> out.appendCodePoint(codePoint)
            }
        }
        var text = out.toString().trim()
        if (text.codePointCount(0, text.length) > maxCodePoints) {
            text = text.substring(0, text.offsetByCodePoints(0, maxCodePoints)).trim()
        }
        return text
    }

    /** Lowercase hex SHA-256 over an unambiguous, length-prefixed serialization of [contacts]. */
    fun digest(contacts: List<Contact>): String {
        val sha = MessageDigest.getInstance("SHA-256")
        fun int(value: Int) {
            sha.update(byteArrayOf((value ushr 24).toByte(), (value ushr 16).toByte(), (value ushr 8).toByte(), value.toByte()))
        }
        fun text(value: String) {
            val bytes = value.toByteArray(Charsets.UTF_8)
            int(bytes.size)
            sha.update(bytes)
        }
        text(DIGEST_PREFIX)
        int(contacts.size)
        for (contact in contacts) {
            text(contact.contactKey)
            text(contact.displayName)
            text(contact.givenName)
            text(contact.familyName)
            text(contact.nickname)
            text(contact.organization)
            text(contact.jobTitle)
            int(contact.numbers.size)
            contact.numbers.forEach { text(it.number); text(it.label) }
            int(contact.emails.size)
            contact.emails.forEach { text(it.address); text(it.label) }
        }
        return sha.digest().joinToString("") { "%02x".format(it) }
    }
}
