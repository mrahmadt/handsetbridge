package io.github.mrahmadt.handsetbridge.sync

import io.github.mrahmadt.handsetbridge.net.Clock
import io.github.mrahmadt.handsetbridge.protocol.ContactSnapshot
import io.github.mrahmadt.handsetbridge.protocol.ContactSnapshots
import io.github.mrahmadt.handsetbridge.protocol.FrameCodec
import io.github.mrahmadt.handsetbridge.protocol.Inbound
import io.github.mrahmadt.handsetbridge.protocol.SourceContact
import io.github.mrahmadt.handsetbridge.send.FrameSink
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.yield
import java.util.UUID

/** Read-only view of the phone's contacts. */
interface ContactsSource {
    /** True while the `READ_CONTACTS` permission is granted. */
    fun canRead(): Boolean

    /** Every live contact; throws when the provider is unavailable, never returns a partial list. */
    suspend fun read(): List<SourceContact>
}

/** The user's "Share contacts" switch. */
fun interface ContactsPolicy {
    fun shareContacts(): Boolean
}

enum class GatewayContacts {
    /** No `hello_ack` yet on this connection. */
    UNKNOWN,
    SUPPORTED,

    /** The gateway did not advertise `features.contacts`, so no contact frame is ever sent to it. */
    UNSUPPORTED,
}

/** What the UI shows about contact sharing. Holds counts and times only, never contact data. */
data class ContactsStatus(
    val gateway: GatewayContacts = GatewayContacts.UNKNOWN,
    /** Contacts the gateway holds for this phone; null while nothing is shared or not yet known. */
    val sharedCount: Int? = null,
    val sharedAtMs: Long? = null,
    val syncing: Boolean = false,
    /** The last attempt could not read the phone's contacts. */
    val readFailed: Boolean = false,
    /** The gateway advertised `features.contact_edits` on this connection. */
    val editsSupported: Boolean = false,
)

class ContactsStatusBoard {
    private val state = MutableStateFlow(ContactsStatus())
    val status: StateFlow<ContactsStatus> = state

    fun update(block: (ContactsStatus) -> ContactsStatus) = state.update(block)

    fun reset() {
        state.value = ContactsStatus()
    }
}

/**
 * Mirrors the phone's contacts to the gateway for one connection. Driven serially by the session, so
 * no locking is needed. It holds no contact data between steps: each step reads the provider, sends,
 * and forgets. The gateway's digest is tracked only from `hello_ack` and `contacts.ack`.
 */
class ContactsSync(
    private val source: ContactsSource,
    private val policy: ContactsPolicy,
    private val board: ContactsStatusBoard,
    private val clock: Clock,
    private val newSnapshotId: () -> String = { UUID.randomUUID().toString() },
) {
    private class InFlight(val id: String, val sharedCount: Int?)

    private var supported = false
    private var gatewayDigest = ""
    private var due = false
    private var failed = false
    private var inFlight: InFlight? = null

    /**
     * [digest] is `features.contacts.digest`, or null when the gateway does not support contacts;
     * [editsSupported] is whether it advertised `features.contact_edits` (shown on the dashboard only).
     */
    fun onHelloAck(digest: String?, editsSupported: Boolean = false) {
        supported = digest != null
        gatewayDigest = digest ?: ""
        due = supported
        failed = false
        inFlight = null
        board.update {
            it.copy(
                gateway = if (supported) GatewayContacts.SUPPORTED else GatewayContacts.UNSUPPORTED,
                sharedCount = if (supported) it.sharedCount else null,
                syncing = false,
                readFailed = false,
                editsSupported = editsSupported,
            )
        }
    }

    /** The switch, the permission or the phone's contacts changed: compare with the gateway again. */
    fun request() {
        if (supported) due = true
    }

    fun retryFailed() {
        if (failed) request()
    }

    fun onAck(ack: Inbound.ContactsAck) {
        val sent = inFlight?.takeIf { it.id == ack.snapshotId } ?: return
        inFlight = null
        gatewayDigest = ack.digest
        board.update {
            it.copy(syncing = false, readFailed = false, sharedCount = sent.sharedCount, sharedAtMs = sent.sharedCount?.let { clock.wallMs() })
        }
    }

    /** True when [step] would do something; lets the session skip its own preconditions otherwise. */
    fun pending(): Boolean = supported && due && inFlight == null

    /** Reads the contacts and, if they differ from the gateway's copy, queues one whole snapshot. */
    suspend fun step(out: FrameSink) {
        if (!pending()) return
        due = false
        try {
            val share = policy.shareContacts() && source.canRead()
            val snapshot = if (share) ContactSnapshots.build(source.read()) else ContactSnapshot.EMPTY
            val sharedCount = if (share) snapshot.count else null
            failed = false
            if (snapshot.digest == gatewayDigest) {
                board.update {
                    it.copy(syncing = false, readFailed = false, sharedCount = sharedCount, sharedAtMs = sharedCount?.let { clock.wallMs() })
                }
                return
            }
            send(snapshot, sharedCount, out)
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (_: Exception) {
            inFlight = null
            failed = true
            board.update { it.copy(syncing = false, readFailed = true) }
        }
    }

    private suspend fun send(snapshot: ContactSnapshot, sharedCount: Int?, out: FrameSink) {
        val id = newSnapshotId()
        val frames = FrameCodec.contactsSnapshot(id, snapshot)
        inFlight = InFlight(id, sharedCount)
        board.update { it.copy(syncing = true, readFailed = false) }
        for (frame in frames) {
            if (!out.send(frame)) {
                // The socket is closed or full; the next connection's hello_ack starts over.
                inFlight = null
                board.update { it.copy(syncing = false) }
                return
            }
            yield()
        }
    }
}
