package io.github.mrahmadt.handsetbridge.edits

import io.github.mrahmadt.handsetbridge.data.BridgeStore
import io.github.mrahmadt.handsetbridge.data.ContactEditRow
import io.github.mrahmadt.handsetbridge.data.EditPhase
import io.github.mrahmadt.handsetbridge.data.EditState
import io.github.mrahmadt.handsetbridge.net.Clock
import io.github.mrahmadt.handsetbridge.net.ServerClock
import io.github.mrahmadt.handsetbridge.protocol.ContactEditFrames
import io.github.mrahmadt.handsetbridge.protocol.ContactEditRequest
import io.github.mrahmadt.handsetbridge.protocol.FrameCodec
import io.github.mrahmadt.handsetbridge.protocol.Inbound
import io.github.mrahmadt.handsetbridge.send.DevicePermissions
import io.github.mrahmadt.handsetbridge.send.FrameSink
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.withContext
import org.json.JSONException
import org.json.JSONObject

/**
 * Handles `contact.edit` in the order the protocol requires: persist, check, commit the attempt
 * marker, apply one provider batch, persist the result and report it until the gateway confirms it.
 * An edit that reached the attempt marker is never applied again. Kept apart from SMS commands: it
 * has its own store, switch and limits.
 *
 * Shared by every connection and driven serially by the current session.
 */
class ContactEditExecutor(
    private val store: BridgeStore,
    private val editor: ContactEditor,
    private val policy: ContactEditPolicy,
    private val permissions: DevicePermissions,
    private val clock: Clock,
    private val serverClock: ServerClock,
    private val processId: String,
) {
    private var supported = false
    private var sentSetting: Boolean? = null
    private val resultSentAt = HashMap<String, Long>()

    /** Edits between their attempt marker and their stored result in this process. */
    private val inFlight: MutableSet<String> = java.util.concurrent.ConcurrentHashMap.newKeySet()

    /** `edits_enabled` of `contacts.settings`. */
    fun editsEnabled(): Boolean =
        policy.shareContacts() && policy.allowContactEdits() && permissions.canReadContacts() && permissions.canWriteContacts()

    /** [supported] is `features.contact_edits` of this connection's `hello_ack`. */
    fun onSessionStart(supported: Boolean) {
        this.supported = supported
        sentSetting = null
        resultSentAt.clear()
    }

    /**
     * Restart recovery, `contacts.settings`, edits stored but never checked, and every result the
     * gateway has not confirmed. Returns true when the phone's contacts may have changed.
     */
    suspend fun onHelloAcked(out: FrameSink): Boolean {
        recoverAfterRestart()
        if (!supported) return false
        sendSettings(out)
        var changed = false
        store.transaction { contactEditsInPhase(EditPhase.RECEIVED) }.forEach { row ->
            if (evaluate(row.editId)) changed = true
        }
        flushResults(out, force = true)
        return changed
    }

    /** Returns true when the phone's contacts may have changed. */
    suspend fun onEdit(edit: Inbound.ContactEdit, out: FrameSink): Boolean {
        // A gateway without the feature cannot take a result, so the edit is not even stored.
        if (!supported) return false
        val request = edit.request
        val existing = store.transaction {
            val found = getContactEdit(request.editId)
            if (found == null) upsertContactEdit(newRow(request, edit.frame))
            found
        }
        if (existing != null) {
            if (existing.state != null && !existing.deadLetter) send(existing, out)
            return false
        }
        val changed = evaluate(request.editId)
        flushResults(out, force = false)
        return changed
    }

    suspend fun onAck(ack: Inbound.ContactEditAck) {
        store.transaction {
            val row = getContactEdit(ack.editId) ?: return@transaction
            if (row.state != null && !row.acked) upsertContactEdit(row.copy(acked = true))
        }
        resultSentAt.remove(ack.editId)
    }

    /** The gateway refused the result (`INVALID_REPORT`): keep it for the list, stop sending it. */
    suspend fun onResultRejected(editId: String) {
        store.transaction {
            val row = getContactEdit(editId) ?: return@transaction
            if (row.state != null && !row.deadLetter && !row.acked) upsertContactEdit(row.copy(deadLetter = true))
        }
        resultSentAt.remove(editId)
    }

    /** A switch or permission may have changed: tell the gateway when `edits_enabled` did. */
    fun onSettingsChanged(out: FrameSink) {
        if (supported && editsEnabled() != sentSetting) sendSettings(out)
    }

    suspend fun housekeeping(out: FrameSink) {
        onSettingsChanged(out)
        flushResults(out, force = false)
        store.transaction { pruneContactEdits(KEEP_EDITS) }
    }

    suspend fun flushResults(out: FrameSink, force: Boolean) {
        if (!supported) return
        val now = clock.elapsedMs()
        for (row in store.transaction { contactEditsToReport() }) {
            val last = resultSentAt[row.editId]
            if (!force && last != null && now - last < RESULT_RETRY_MS) continue
            send(row, out)
        }
    }

    private fun send(row: ContactEditRow, out: FrameSink) {
        val state = row.state ?: return
        val key = if (state == EditState.APPLIED) row.resultContactKey else ""
        if (out.send(FrameCodec.contactEditResult(row.editId, state, key, row.reason))) {
            resultSentAt[row.editId] = clock.elapsedMs()
        }
    }

    private fun sendSettings(out: FrameSink) {
        val enabled = editsEnabled()
        if (out.send(FrameCodec.contactsSettings(enabled))) sentSetting = enabled
    }

    /**
     * An attempt marker with no result and no apply running in this process (left by an earlier
     * process, or by this one when the engine stopped or the result could not be saved): the batch
     * may or may not have run.
     */
    private suspend fun recoverAfterRestart() {
        store.transaction {
            contactEditsInPhase(EditPhase.ATTEMPTED)
                .filter { it.attemptProcess != processId || it.editId !in inFlight }
                .forEach {
                    val detail = if (it.attemptProcess != processId) "the app stopped during the edit" else "the edit was interrupted"
                    upsertContactEdit(finished(it, EditState.OUTCOME_UNKNOWN, "${EditReasons.RESTART_AFTER_ATTEMPT}: $detail"))
                }
            pruneContactEdits(KEEP_EDITS)
        }
    }

    private fun newRow(request: ContactEditRequest, frame: String) = ContactEditRow(
        editId = request.editId,
        kind = request.kind,
        clientName = ContactEditSummary.clientName(request.clientName),
        contactKey = request.contactKey.take(MAX_KEY),
        expiresAtMs = request.expiresAtMs,
        requestJson = frame,
        receivedAtMs = clock.wallMs(),
        phase = EditPhase.RECEIVED,
        contactName = ContactEditSummary.requestedName(request),
        summary = ContactEditSummary.requested(request),
    )

    /** Checks and applies a stored edit. Returns true when the phone's contacts may have changed. */
    private suspend fun evaluate(editId: String): Boolean {
        val row = store.transaction { getContactEdit(editId) } ?: return false
        if (row.phase != EditPhase.RECEIVED) return false
        val plan = when (val verdict = check(row)) {
            is Verdict.Reject -> {
                finishBeforeAttempt(row, verdict.state, verdict.reason, verdict.contactName)
                return false
            }
            is Verdict.Apply -> verdict.plan
        }
        if (plan.ops.isEmpty()) {
            store.transaction {
                val current = getContactEdit(editId)
                if (current?.phase != EditPhase.RECEIVED) return@transaction
                val named = current.copy(contactName = plan.contactName, summary = plan.summary)
                upsertContactEdit(finished(named, EditState.APPLIED, "", "c${plan.contactId}"))
                pruneContactEdits(KEEP_EDITS)
            }
            return false
        }

        // The marker must be durable before the provider is touched; a crash after it can only
        // ever produce outcome-unknown, never a second write.
        inFlight += editId
        try {
            val committed = store.transaction {
                val current = getContactEdit(editId)
                if (current?.phase != EditPhase.RECEIVED) return@transaction false
                upsertContactEdit(
                    current.copy(
                        phase = EditPhase.ATTEMPTED,
                        attemptAtMs = clock.wallMs(),
                        attemptProcess = processId,
                        requestJson = "",
                        contactName = plan.contactName,
                        summary = plan.summary,
                    ),
                )
                true
            }
            if (!committed) return false
            withContext(NonCancellable) {
                val outcome = try {
                    editor.apply(plan)
                } catch (error: Exception) {
                    ApplyOutcome.Unknown("${EditReasons.RESTART_AFTER_ATTEMPT}: the edit stopped with ${error.javaClass.simpleName}")
                }
                store.transaction {
                    val current = getContactEdit(editId) ?: return@transaction
                    val result = when (outcome) {
                        is ApplyOutcome.Applied -> finished(current, EditState.APPLIED, "", outcome.contactKey)
                        // Nothing changed, so the list shows what was asked rather than what would have changed.
                        is ApplyOutcome.Failed -> finished(current.copy(summary = row.summary), EditState.FAILED, outcome.reason)
                        is ApplyOutcome.Unknown -> finished(current, EditState.OUTCOME_UNKNOWN, outcome.reason)
                    }
                    upsertContactEdit(result)
                    pruneContactEdits(KEEP_EDITS)
                }
            }
        } finally {
            inFlight -= editId
        }
        return true
    }

    private sealed interface Verdict {
        class Reject(val state: String, val reason: String, val contactName: String) : Verdict
        class Apply(val plan: ContactEditPlan) : Verdict
    }

    /** Step 2 of the protocol: expired, then each `failed` reason in the documented order. */
    private suspend fun check(row: ContactEditRow): Verdict {
        fun failed(rejected: PlanResult.Rejected) =
            Verdict.Reject(EditState.FAILED, rejected.reason, rejected.contactName.ifEmpty { row.contactName })
        fun failed(code: String, detail: String) = failed(PlanResult.Rejected(code, detail))

        val request = try {
            ContactEditFrames.parse(JSONObject(row.requestJson))
        } catch (_: JSONException) {
            null
        }
        val nowServer = serverClock.serverNowMs() ?: clock.wallMs()
        val expiresAt = request?.expiresAtMs ?: row.expiresAtMs
        if (expiresAt != null && nowServer >= expiresAt) {
            return Verdict.Reject(EditState.EXPIRED, "${EditReasons.EXPIRED}: the edit arrived after it expired", row.contactName)
        }
        if (!policy.shareContacts() || !policy.allowContactEdits()) {
            return failed(EditReasons.EDITS_DISABLED, "contact edits are turned off on the phone")
        }
        if (!permissions.canReadContacts() || !permissions.canWriteContacts()) {
            return failed(EditReasons.PERMISSION_DENIED, "the app may not read and change contacts")
        }
        if (request == null) return failed(EditReasons.INVALID, "the edit is malformed")
        ContactEditPlanner.validate(request)?.let { return failed(it) }
        val planned = try {
            if (request.isCreate) {
                val account = NewContactAccounts.choose(editor.writableAccounts(), policy.newContactAccount())
                ContactEditPlanner.planCreate(request, account)
            } else {
                val contactId = ContactEditPlanner.contactIdOf(request.contactKey)
                val model = contactId?.let { editor.readContact(it) }
                    ?: return failed(EditReasons.NOT_FOUND, "no contact with that key")
                ContactEditPlanner.plan(request, model)
            }
        } catch (_: SecurityException) {
            return failed(EditReasons.PERMISSION_DENIED, "the app may not read and change contacts")
        } catch (error: CancellationException) {
            throw error
        } catch (_: Exception) {
            return failed(EditReasons.NOT_FOUND, "the phone could not read the contact")
        }
        return when (planned) {
            is PlanResult.Rejected -> failed(planned)
            is PlanResult.Ready -> Verdict.Apply(planned.plan)
        }
    }

    private suspend fun finishBeforeAttempt(row: ContactEditRow, state: String, reason: String, contactName: String) {
        store.transaction {
            val current = getContactEdit(row.editId) ?: return@transaction
            if (current.phase != EditPhase.RECEIVED) return@transaction
            upsertContactEdit(finished(current.copy(contactName = contactName.ifEmpty { current.contactName }), state, reason))
            pruneContactEdits(KEEP_EDITS)
        }
    }

    private fun finished(row: ContactEditRow, state: String, reason: String, contactKey: String = "") = row.copy(
        phase = EditPhase.FINAL,
        state = state,
        reason = FrameCodec.truncateReason(reason),
        resultContactKey = if (state == EditState.APPLIED) contactKey else "",
        requestJson = "",
        finishedAtMs = clock.wallMs(),
    )

    companion object {
        /** The phone lists and keeps this many edits; older confirmed ones are deleted. */
        const val KEEP_EDITS = 50
        const val RESULT_RETRY_MS = 30_000L
        private const val MAX_KEY = 128
    }
}
