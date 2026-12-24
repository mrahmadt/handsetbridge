package io.github.mrahmadt.handsetbridge.sync

import io.github.mrahmadt.handsetbridge.data.StoreTx
import io.github.mrahmadt.handsetbridge.protocol.FrameCodec
import java.security.MessageDigest
import kotlin.math.abs

/**
 * Android persists messages sent through SmsManager into the SMS provider on behalf of
 * non-default apps. A gateway-sent message would therefore reach the gateway twice: as the
 * outgoing upload synthesized after submit and as the provider's sent row. Every attempted
 * command leaves a short-lived fingerprint (never the text itself); whichever representation is
 * enqueued first wins and the other is suppressed.
 */
object SentEchoes {
    private const val META_KEY = "sent.echoes"
    private const val MATCH_WINDOW_MS = 10 * 60_000L
    private const val KEEP_MS = 60 * 60_000L

    enum class State(val code: Char) { PENDING('p'), SYNTHESIZED('s'), PROVIDER('v') }

    internal data class Entry(val fingerprint: String, val atMs: Long, val state: State, val commandId: String)

    fun fingerprint(address: String, body: String): String {
        val digits = address.filter { it.isDigit() }.takeLast(8)
        val peer = digits.ifEmpty { address.trim().lowercase() }
        val digest = MessageDigest.getInstance("SHA-256")
            .digest("$peer\u0000${FrameCodec.sanitizeBody(body)}".toByteArray(Charsets.UTF_8))
        return digest.joinToString("") { "%02x".format(it) }
    }

    /** Recorded in the attempt-marker transaction, before the radio is touched. */
    suspend fun expect(tx: StoreTx, commandId: String, address: String, body: String, atMs: Long) {
        val entries = load(tx).filter { atMs - it.atMs < KEEP_MS }
        write(tx, entries + Entry(fingerprint(address, body), atMs, State.PENDING, commandId))
    }

    /** Whether the synthesized outgoing upload for [commandId] should still be enqueued. */
    suspend fun claimSynthesized(tx: StoreTx, commandId: String): Boolean {
        val entries = load(tx)
        val entry = entries.firstOrNull { it.commandId == commandId } ?: return true
        return when (entry.state) {
            State.PROVIDER -> {
                write(tx, entries - entry)
                false
            }
            State.PENDING -> {
                write(tx, entries - entry + entry.copy(state = State.SYNTHESIZED))
                true
            }
            State.SYNTHESIZED -> true
        }
    }

    suspend fun open(tx: StoreTx): Book = Book(load(tx))

    /** In-memory view used while enqueuing a batch of provider rows; call [save] afterwards. */
    class Book internal constructor(initial: List<Entry>) {
        private var entries = initial
        private var dirty = false

        /** True when the provider row duplicates an upload that was already synthesized. */
        fun providerRowIsDuplicate(fingerprint: String, dateMs: Long): Boolean {
            val entry = entries.firstOrNull {
                it.fingerprint == fingerprint &&
                    it.state != State.PROVIDER &&
                    abs(dateMs - it.atMs) <= MATCH_WINDOW_MS
            } ?: return false
            dirty = true
            return if (entry.state == State.SYNTHESIZED) {
                entries = entries - entry
                true
            } else {
                entries = entries - entry + entry.copy(state = State.PROVIDER)
                false
            }
        }

        suspend fun save(tx: StoreTx) {
            if (dirty) write(tx, entries)
            dirty = false
        }
    }

    private suspend fun load(tx: StoreTx): List<Entry> =
        tx.getMeta(META_KEY).orEmpty().lineSequence().mapNotNull(::parse).toList()

    private suspend fun write(tx: StoreTx, entries: List<Entry>) {
        if (entries.isEmpty()) {
            tx.deleteMeta(META_KEY)
        } else {
            tx.putMeta(META_KEY, entries.joinToString("\n") { "${it.fingerprint}|${it.atMs}|${it.state.code}|${it.commandId}" })
        }
    }

    private fun parse(line: String): Entry? {
        val parts = line.split('|')
        if (parts.size != 4) return null
        val state = State.entries.firstOrNull { it.code.toString() == parts[2] } ?: return null
        return Entry(parts[0], parts[1].toLongOrNull() ?: return null, state, parts[3])
    }
}
