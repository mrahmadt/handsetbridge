package io.github.mrahmadt.handsetbridge

import java.security.MessageDigest
import java.util.UUID

class PairingWorkflow(
    private val client: PairingClient,
    private val credentialStore: PairingCredentialStore,
    private val nowMs: () -> Long = System::currentTimeMillis,
    private val newRequestId: () -> String = { UUID.randomUUID().toString() },
) {
    fun pair(request: PairingRequest): PairingCredentials {
        if (credentialStore.load() != null) {
            throw PairingException("This phone is already paired with a gateway.")
        }
        credentialStore.prepare()
        val origin = PairingEndpoint.origin(PairingEndpoint.parse(request.gatewayUrl))
        val codeHash = sha256Hex(request.pairingCode.trim())
        val now = nowMs()

        // Persisted before the request: if the response is lost after the gateway consumed the
        // code, retrying the same code with the same request_id repairs the pairing.
        val pending = credentialStore.loadPending()
            ?.takeIf { it.origin == origin && it.codeHash == codeHash && now - it.createdAtMs in 0..REUSE_WINDOW_MS }
            ?: PendingPairing(origin, codeHash, newRequestId(), now).also(credentialStore::savePending)

        val credentials = client.pair(request.copy(requestId = pending.requestId))
        credentialStore.save(credentials)
        credentialStore.clearPending()
        return credentials
    }

    private fun sha256Hex(value: String): String =
        MessageDigest.getInstance("SHA-256").digest(value.toByteArray(Charsets.UTF_8))
            .joinToString("") { "%02x".format(it) }

    companion object {
        const val REUSE_WINDOW_MS = 15 * 60 * 1000L
    }
}
