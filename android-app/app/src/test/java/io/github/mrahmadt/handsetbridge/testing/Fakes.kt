package io.github.mrahmadt.handsetbridge.testing

import io.github.mrahmadt.handsetbridge.data.BridgeStore
import io.github.mrahmadt.handsetbridge.data.CommandRow
import io.github.mrahmadt.handsetbridge.data.ContactEditRow
import io.github.mrahmadt.handsetbridge.data.EditPhase
import io.github.mrahmadt.handsetbridge.data.MetaEntry
import io.github.mrahmadt.handsetbridge.data.OutboxRow
import io.github.mrahmadt.handsetbridge.data.SendLogRow
import io.github.mrahmadt.handsetbridge.data.StoreTx
import io.github.mrahmadt.handsetbridge.data.SyncedSource
import io.github.mrahmadt.handsetbridge.edits.ApplyOutcome
import io.github.mrahmadt.handsetbridge.edits.ContactAccount
import io.github.mrahmadt.handsetbridge.edits.ContactEditPlan
import io.github.mrahmadt.handsetbridge.edits.ContactEditPolicy
import io.github.mrahmadt.handsetbridge.edits.ContactEditor
import io.github.mrahmadt.handsetbridge.edits.ContactModel
import io.github.mrahmadt.handsetbridge.edits.NewContactAccounts
import io.github.mrahmadt.handsetbridge.net.Clock
import io.github.mrahmadt.handsetbridge.protocol.SimInfo
import io.github.mrahmadt.handsetbridge.protocol.SourceChannel
import io.github.mrahmadt.handsetbridge.protocol.SourceContact
import io.github.mrahmadt.handsetbridge.send.DevicePermissions
import io.github.mrahmadt.handsetbridge.send.FrameSink
import io.github.mrahmadt.handsetbridge.send.SendPolicy
import io.github.mrahmadt.handsetbridge.send.SmsSender
import io.github.mrahmadt.handsetbridge.sync.ContactsPolicy
import io.github.mrahmadt.handsetbridge.sync.ContactsSource
import io.github.mrahmadt.handsetbridge.sync.ProviderSms
import io.github.mrahmadt.handsetbridge.sync.SimInventory
import io.github.mrahmadt.handsetbridge.sync.SmsSource
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.SharedFlow
import kotlinx.coroutines.runBlocking
import org.json.JSONObject
import java.util.TreeMap

/**
 * In-memory [BridgeStore] with the same conflict semantics as the Room DAO (IGNORE for sources,
 * REPLACE for commands and meta, ABORT for outbox) and real rollback, so a simulated crash
 * inside a transaction leaves the previous state intact.
 */
class InMemoryStore : BridgeStore, StoreTx {
    private var meta = mapOf<String, String>()
    private var outbox = TreeMap<Long, OutboxRow>()
    private var sources = mapOf<String, SyncedSource>()
    private var commands = LinkedHashMap<String, CommandRow>()
    private var sendLog = listOf<SendLogRow>()
    private var nextLogId = 1L
    private var contactEdits = LinkedHashMap<String, ContactEditRow>()

    private val changeSignal = MutableSharedFlow<Unit>(extraBufferCapacity = 1)
    override val changes: SharedFlow<Unit> = changeSignal

    var committedTransactions = 0
        private set

    override suspend fun <T> transaction(block: suspend StoreTx.() -> T): T {
        val savedMeta = meta
        val savedOutbox = TreeMap(outbox)
        val savedSources = sources
        val savedCommands = LinkedHashMap(commands)
        val savedLog = sendLog
        val savedLogId = nextLogId
        val savedEdits = LinkedHashMap(contactEdits)
        try {
            val result = block()
            committedTransactions++
            changeSignal.tryEmit(Unit)
            return result
        } catch (error: Throwable) {
            meta = savedMeta
            outbox = savedOutbox
            sources = savedSources
            commands = savedCommands
            sendLog = savedLog
            nextLogId = savedLogId
            contactEdits = savedEdits
            throw error
        }
    }

    override suspend fun <T> read(block: suspend StoreTx.() -> T): T = block()

    override suspend fun wipe() {
        meta = emptyMap()
        outbox = TreeMap()
        sources = emptyMap()
        commands = LinkedHashMap()
        sendLog = emptyList()
        contactEdits = LinkedHashMap()
    }

    override suspend fun getMeta(key: String): String? = meta[key]
    override suspend fun putMeta(key: String, value: String) {
        meta = meta + (key to value)
    }

    override suspend fun deleteMeta(key: String) {
        meta = meta - key
    }

    fun metaEntries(): List<MetaEntry> = meta.map { MetaEntry(it.key, it.value) }

    override suspend fun insertOutbox(row: OutboxRow) {
        check(row.seq !in outbox) { "duplicate outbox seq ${row.seq}" }
        outbox[row.seq] = row
    }

    override suspend fun outboxAfter(seq: Long, limit: Int): List<OutboxRow> =
        outbox.tailMap(seq, false).values.take(limit)

    override suspend fun outboxCount(): Int = outbox.size
    override suspend fun deleteOutboxThrough(seq: Long) {
        outbox.headMap(seq, true).clear()
    }

    override suspend fun clearOutbox() = outbox.clear()

    override suspend fun replaceOutboxPayload(seq: Long, payload: String) {
        outbox[seq] = outbox.getValue(seq).copy(payload = payload)
    }

    override suspend fun sourceKeyForSeq(seq: Long): String? = sources.values.firstOrNull { it.seq == seq }?.sourceKey

    fun outboxRows(): List<OutboxRow> = outbox.values.toList()

    override suspend fun existingSourceKeys(keys: List<String>): List<String> = keys.filter { it in sources }
    override suspend fun insertSource(row: SyncedSource) {
        if (row.sourceKey !in sources) sources = sources + (row.sourceKey to row)
    }

    override suspend fun maxProviderId(): Long? = sources.values.mapNotNull { it.providerId }.maxOrNull()
    override suspend fun clearSources() {
        sources = emptyMap()
    }

    override suspend fun clearUploadedProviderSources() {
        sources = sources.filterValues { it.providerId == null || it.seq == null }
    }

    fun sourceRows(): List<SyncedSource> = sources.values.toList()

    override suspend fun getCommand(commandId: String): CommandRow? = commands[commandId]
    override suspend fun upsertCommand(row: CommandRow) {
        commands[row.commandId] = row
    }

    override suspend fun commandsInPhase(phase: String): List<CommandRow> =
        commands.values.filter { it.phase == phase }.sortedBy { it.receivedAtMs }

    override suspend fun commandsWithPendingReport(): List<CommandRow> =
        commands.values.filter { it.pendingEventId != null && !it.deadLetter }.sortedBy { it.receivedAtMs }

    override suspend fun unreportedCommandIds(limit: Int): List<String> =
        commands.values.filter { it.reportedState == null && !it.deadLetter }
            .sortedByDescending { it.receivedAtMs }.take(limit).map { it.commandId }

    override suspend fun recentCommands(limit: Int): List<CommandRow> =
        commands.values.sortedByDescending { it.receivedAtMs }.take(limit)

    override suspend fun deleteFinishedCommandsBefore(beforeMs: Long) {
        commands.values.removeAll {
            it.receivedAtMs < beforeMs && (it.deadLetter || (it.pendingEventId == null && it.reportedState != null))
        }
    }

    override suspend fun clearCommandTextBefore(beforeMs: Long) {
        commands.replaceAll { _, row -> if (row.receivedAtMs < beforeMs && row.text.isNotEmpty()) row.copy(text = "") else row }
    }

    override suspend fun insertSendLog(row: SendLogRow) {
        sendLog = sendLog + row.copy(id = nextLogId++)
    }

    override suspend fun countSendLogSince(sinceMs: Long): Int = sendLog.count { it.atMs > sinceMs }
    override suspend fun deleteSendLogBefore(beforeMs: Long) {
        sendLog = sendLog.filter { it.atMs >= beforeMs }
    }

    /** Thrown once by the next write of a finished contact edit, like a full disk when saving a result. */
    var failNextEditResult: RuntimeException? = null

    override suspend fun getContactEdit(editId: String): ContactEditRow? = contactEdits[editId]
    override suspend fun upsertContactEdit(row: ContactEditRow) {
        if (row.phase == EditPhase.FINAL) {
            failNextEditResult?.let {
                failNextEditResult = null
                throw it
            }
        }
        contactEdits[row.editId] = row
    }

    override suspend fun contactEditsInPhase(phase: String): List<ContactEditRow> =
        contactEdits.values.filter { it.phase == phase }.sortedBy { it.receivedAtMs }

    override suspend fun contactEditsToReport(): List<ContactEditRow> =
        contactEdits.values.filter { it.state != null && !it.acked && !it.deadLetter }.sortedBy { it.receivedAtMs }

    override suspend fun recentContactEdits(limit: Int): List<ContactEditRow> =
        contactEdits.values.sortedByDescending { it.receivedAtMs }.take(limit)

    override suspend fun pruneContactEdits(keep: Int) {
        val newest = recentContactEdits(keep).map { it.editId }.toSet()
        contactEdits.values.removeAll { (it.acked || it.deadLetter) && it.editId !in newest }
    }

    fun contactEdit(id: String): ContactEditRow? = contactEdits[id]
    fun contactEditRows(): List<ContactEditRow> = contactEdits.values.toList()

    fun commandRows(): List<CommandRow> = commands.values.toList()
    fun command(id: String): CommandRow? = commands[id]
    fun sendLogCount(): Int = sendLog.size
}

class FakeClock(var wall: Long = START_WALL_MS, var elapsed: Long = 1_000_000L) : Clock {
    override fun wallMs(): Long = wall
    override fun elapsedMs(): Long = elapsed

    fun advance(ms: Long) {
        wall += ms
        elapsed += ms
    }

    /** Moves only the wall clock, as a user (or NTP) adjusting the phone's time would. */
    fun jumpWallTo(ms: Long) {
        wall = ms
    }

    companion object {
        const val START_WALL_MS = 1_800_000_000_000L
    }
}

class RecordingSink : FrameSink {
    val frames = mutableListOf<String>()
    var open = true

    override fun send(frame: String): Boolean {
        if (!open) return false
        frames += frame
        return true
    }

    fun ofType(type: String): List<JSONObject> =
        frames.map { JSONObject(it) }.filter { it.optString("type") == type }

    fun clear() = frames.clear()
}

data class SendCall(val commandId: String, val subscriptionId: Int, val recipient: String, val parts: List<String>)

/** Thrown from fakes to stand in for the process dying: it is an Error, so no `catch` in app code swallows it. */
class SimulatedCrash(message: String) : Error(message)

class FakeSmsSender : SmsSender {
    val calls = mutableListOf<SendCall>()
    var splitInto: (String) -> List<String> = { listOf(it) }
    var failWith: RuntimeException? = null
    var crashAfterRadio = false

    /** Runs at the moment the radio is touched, before the call is recorded. */
    var onRadio: (() -> Unit)? = null

    override fun split(subscriptionId: Int, text: String): List<String> = splitInto(text)

    override fun send(commandId: String, subscriptionId: Int, recipient: String, parts: List<String>) {
        onRadio?.invoke()
        failWith?.let { throw it }
        calls += SendCall(commandId, subscriptionId, recipient, parts)
        if (crashAfterRadio) throw SimulatedCrash("process died after SmsManager call")
    }
}

class FakePolicy(
    var sending: Boolean = true,
    var limit: Int = 30,
    var shareContacts: Boolean = false,
    var allowContactEdits: Boolean = false,
    var newContactAccount: ContactAccount? = null,
) : SendPolicy, ContactsPolicy, ContactEditPolicy {
    override fun allowRemoteSending(): Boolean = sending
    override fun hourlyLimit(): Int = limit
    override fun shareContacts(): Boolean = shareContacts
    override fun allowContactEdits(): Boolean = allowContactEdits
    override fun newContactAccount(): ContactAccount? = newContactAccount
}

class FakePermissions(
    var readSms: Boolean = true,
    var sendSms: Boolean = true,
    var readPhoneState: Boolean = true,
    var readContacts: Boolean = true,
    var writeContacts: Boolean = true,
) : DevicePermissions {
    override fun canReadSms(): Boolean = readSms
    override fun canSendSms(): Boolean = sendSms
    override fun canReadPhoneState(): Boolean = readPhoneState
    override fun canReadContacts(): Boolean = readContacts
    override fun canWriteContacts(): Boolean = writeContacts
}

/**
 * A contacts provider for edits: [contacts] by `Contacts._ID`. [apply] records each plan and, unless
 * told to fail, reports the contact key the real provider would ([newContactId] for a create).
 */
class FakeContactEditor(
    val contacts: MutableMap<Long, ContactModel> = mutableMapOf(),
    var accounts: List<ContactAccount> = listOf(NewContactAccounts.LOCAL),
) : ContactEditor {
    val applied = mutableListOf<ContactEditPlan>()
    var reads = 0
        private set
    var outcome: ((ContactEditPlan) -> ApplyOutcome)? = null
    var readFailure: RuntimeException? = null

    /** Runs when the batch is handed to the provider, before it is recorded. */
    var onApply: (() -> Unit)? = null
    var newContactId = 900L

    override suspend fun readContact(contactId: Long): ContactModel? {
        reads++
        readFailure?.let { throw it }
        return contacts[contactId]
    }

    override suspend fun writableAccounts(): List<ContactAccount> = accounts

    override suspend fun apply(plan: ContactEditPlan): ApplyOutcome {
        onApply?.invoke()
        applied += plan
        outcome?.let { return it(plan) }
        return ApplyOutcome.Applied("c${if (plan.contactId > 0) plan.contactId else newContactId}")
    }
}

/** The phone's address book as a mutable list; [reads] counts provider queries. */
class FakeContactsSource(
    var readable: Boolean = true,
    var contacts: List<SourceContact> = emptyList(),
) : ContactsSource {
    var reads = 0
        private set
    var failWith: RuntimeException? = null

    override fun canRead(): Boolean = readable

    override suspend fun read(): List<SourceContact> {
        reads++
        failWith?.let { throw it }
        return contacts
    }
}

/** A contact with one number, for tests that only care about the set changing. */
fun sourceContact(id: Long, name: String = "Person $id", number: String = "+1555010$id") =
    SourceContact(id = id, displayName = name, numbers = listOf(SourceChannel(number, "mobile")))

class FakeSims(var sims: List<SimInfo> = listOf(SIM_A)) : SimInventory {
    private val listeners = mutableListOf<() -> Unit>()

    override fun canRead(): Boolean = true
    override fun current(): List<SimInfo> = sims
    override fun observe(onChange: () -> Unit): AutoCloseable {
        listeners += onChange
        return AutoCloseable { listeners -= onChange }
    }

    fun change(newSims: List<SimInfo>) {
        sims = newSims
        listeners.toList().forEach { it() }
    }

    companion object {
        val SIM_A = SimInfo(key = "key-a", slot = 0, subscriptionId = 11, carrier = "Carrier A", displayName = "SIM 1")
        val SIM_B = SimInfo(key = "key-b", slot = 1, subscriptionId = 12, carrier = "Carrier B", displayName = "SIM 2")
    }
}

/** A provider with a mutable list of rows; rows are matched on `date >= minDateMs`. */
class FakeSmsSource(var readable: Boolean = true) : SmsSource {
    val rows = mutableListOf<ProviderSms>()
    var pageCalls = 0

    fun add(
        id: Long,
        dateMs: Long,
        type: Int = 1,
        address: String? = "+15550100",
        body: String? = "synthetic body $id",
        subscriptionId: Int = 11,
    ) {
        rows += ProviderSms(id, dateMs, type, address, body, read = false, subscriptionId = subscriptionId)
    }

    override fun canRead(): Boolean = readable

    override suspend fun page(minDateMs: Long, beforeDateMs: Long?, beforeId: Long?, limit: Int, withBody: Boolean): List<ProviderSms> {
        pageCalls++
        return rows.asSequence()
            .filter { it.dateMs >= minDateMs }
            .filter { row ->
                beforeDateMs == null || row.dateMs < beforeDateMs ||
                    (row.dateMs == beforeDateMs && row.id < (beforeId ?: Long.MAX_VALUE))
            }
            .sortedWith(compareByDescending<ProviderSms> { it.dateMs }.thenByDescending { it.id })
            .take(limit)
            .map { if (withBody) it else it.withoutBody() }
            .toList()
    }

    override suspend fun after(afterId: Long, minDateMs: Long, limit: Int): List<ProviderSms> =
        rows.filter { it.id > afterId && it.dateMs >= minDateMs }.sortedBy { it.id }.take(limit)

    override suspend fun read(id: Long): ProviderSms? = rows.firstOrNull { it.id == id }

    override suspend fun countSince(minDateMs: Long): Int = rows.count { it.dateMs >= minDateMs }

    private fun ProviderSms.withoutBody() = ProviderSms(id, dateMs, type, address, null, read, subscriptionId)
}

/** Runs a suspending test body to completion; always returns Unit so JUnit accepts the method. */
fun suspendTest(block: suspend CoroutineScope.() -> Unit) {
    runBlocking { block() }
}

/** Deterministic ids ("e1", "e2", ...) so replay stability can be asserted on exact values. */
class SequentialIds(private val prefix: String = "e") {
    private var next = 1
    fun next(): String = "$prefix${next++}"
}
