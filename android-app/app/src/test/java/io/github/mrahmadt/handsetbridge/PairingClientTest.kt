package io.github.mrahmadt.handsetbridge

import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertThrows
import org.junit.Assert.assertTrue
import org.junit.Test
import java.io.IOException
import java.net.URL
import java.time.Instant

class PairingClientTest {
    @Test
    fun pairingPostsExactGatewayContractAndParsesCredentials() {
        val deviceId = "a".repeat(32)
        val streamId = "123e4567-e89b-42d3-a456-426614174000"
        val token = "handsetbridge_d1.$deviceId.${"A".repeat(43)}"
        val transport = RecordingTransport(
            PairingHttpResponse(
                200,
                JSONObject()
                    .put("device_id", deviceId)
                    .put("device_token", token)
                    .put("stream_id", streamId)
                    .put("history_days", 90)
                    .put("window_start", "2026-09-12T00:00:00Z")
                    .toString(),
            ),
        )

        val credentials = PairingClient(transport).pair(
            PairingRequest(
                gatewayUrl = "https://gateway.example/",
                pairingCode = "  one-time-code  ",
                deviceName = "  Hallway phone  ",
            ),
        )

        assertEquals(URL("https://gateway.example/phone/pair"), transport.endpoint)
        assertEquals("one-time-code", transport.request.getString("pairing_code"))
        assertEquals("Hallway phone", transport.request.getString("device_name"))
        assertEquals(90, transport.request.getInt("history_days"))
        assertEquals(deviceId, credentials.deviceId)
        assertEquals(token, credentials.deviceToken)
        assertFalse(credentials.toString().contains(token))
        assertEquals(streamId, credentials.streamId)
        assertEquals(Instant.parse("2026-09-12T00:00:00Z"), credentials.windowStart)
        assertEquals("https://gateway.example", credentials.origin)
        assertFalse(transport.request.has("request_id"))
    }

    @Test
    fun pairingRejectsNonHttpsAndNonOriginUrlsBeforeSendingSecrets() {
        val transport = RecordingTransport(PairingHttpResponse(200, "{}"))
        val client = PairingClient(transport)

        listOf(
            "http://gateway.example",
            "https://user:pass@gateway.example",
            "https://gateway.example/api",
            "https://gateway.example?token=secret",
            "https://gateway.example/#fragment",
        ).forEach { url ->
            assertThrows(PairingException::class.java) {
                client.pair(PairingRequest(url, "synthetic-code", "Phone"))
            }
        }

        assertFalse(transport.called)
    }

    @Test
    fun pairingRejectsMalformedCredentialsAndUnexpectedHistoryWindow() {
        val deviceId = "b".repeat(32)
        val response = JSONObject()
            .put("device_id", deviceId)
            .put("device_token", "handsetbridge_d1.${"c".repeat(32)}.${"B".repeat(43)}")
            .put("stream_id", "123e4567-e89b-42d3-a456-426614174000")
            .put("history_days", 89)
            .put("window_start", "2026-09-12T00:00:00Z")
            .toString()

        val error = assertThrows(PairingException::class.java) {
            PairingClient(RecordingTransport(PairingHttpResponse(200, response))).pair(
                PairingRequest("https://gateway.example", "synthetic-code", "Phone"),
            )
        }

        assertEquals("The gateway returned invalid pairing credentials.", error.message)
    }

    @Test
    fun pairingInputValidationAndDiagnosticStringsDoNotExposeSecrets() {
        val transport = RecordingTransport(PairingHttpResponse(200, "{}"))
        val client = PairingClient(transport)
        val request = PairingRequest(
            "https://gateway.example",
            "synthetic-secret",
            "Phone",
        )

        assertFalse(request.toString().contains("synthetic-secret"))
        assertFalse(
            PairingHttpResponse(200, "handsetbridge_d1.secret").toString().contains("handsetbridge_d1.secret"),
        )
        listOf(
            request.copy(gatewayUrl = "http://gateway.example"),
            request.copy(pairingCode = " "),
            request.copy(deviceName = " "),
            request.copy(historyDays = 36_501),
        ).forEach { invalidRequest ->
            assertThrows(PairingException::class.java) { client.pair(invalidRequest) }
        }
        assertFalse(transport.called)
    }

    @Test
    fun unauthorizedResponseDoesNotExposeServerBody() {
        val error = assertThrows(PairingException::class.java) {
            PairingClient(
                RecordingTransport(
                    PairingHttpResponse(401, "synthetic-code was rejected"),
                ),
            ).pair(PairingRequest("https://gateway.example", "synthetic-code", "Phone"))
        }

        assertFalse(error.message.orEmpty().contains("synthetic-code"))
        assertEquals(
            "The pairing code is invalid or expired. Create a new code on the gateway.",
            error.message,
        )
    }

    @Test
    fun networkFailureWarnsThatGatewayPairingOutcomeMayBeUnknown() {
        val client = PairingClient(
            PairingTransport { _, _ -> throw IOException("synthetic transport failure") },
        )

        val error = assertThrows(PairingException::class.java) {
            client.pair(PairingRequest("https://gateway.example", "synthetic-code", "Phone"))
        }

        assertTrue(error.message.orEmpty().contains("pairing may have completed"))
        assertFalse(error.message.orEmpty().contains("synthetic-code"))
    }

    @Test
    fun workflowSavesOnlySuccessfulPairingAndDoesNotReplaceExistingCredentials() {
        val deviceId = "e".repeat(32)
        val credentialsResponse = JSONObject()
            .put("device_id", deviceId)
            .put("device_token", "handsetbridge_d1.$deviceId.${"C".repeat(43)}")
            .put("stream_id", "123e4567-e89b-42d3-a456-426614174000")
            .put("history_days", 90)
            .put("window_start", "2026-09-12T00:00:00Z")
            .toString()
        val store = MemoryCredentialStore()
        val transport = RecordingTransport(PairingHttpResponse(200, credentialsResponse))
        val workflow = PairingWorkflow(PairingClient(transport), store)
        val request = PairingRequest("https://gateway.example", "synthetic-code", "Phone")

        val paired = workflow.pair(request)

        assertEquals(paired, store.saved)
        assertThrows(PairingException::class.java) { workflow.pair(request) }
        assertEquals(1, transport.calls)
    }

    @Test
    fun workflowDoesNotPersistARejectedPairingResponse() {
        val store = MemoryCredentialStore()
        val workflow = PairingWorkflow(
            PairingClient(RecordingTransport(PairingHttpResponse(503, "not available"))),
            store,
        )

        assertThrows(PairingException::class.java) {
            workflow.pair(PairingRequest("https://gateway.example", "synthetic-code", "Phone"))
        }
        assertNull(store.saved)
    }

    @Test
    fun workflowDoesNotConsumePairingCodeWhenLocalStoragePreflightFails() {
        val store = MemoryCredentialStore().apply { failPrepare = true }
        val transport = RecordingTransport(PairingHttpResponse(200, "{}"))
        val workflow = PairingWorkflow(PairingClient(transport), store)

        assertThrows(IllegalStateException::class.java) {
            workflow.pair(PairingRequest("https://gateway.example", "synthetic-code", "Phone"))
        }
        assertFalse(transport.called)
    }

    @Test
    fun requestIdIsPersistedBeforeTheRequestAndReusedWhenTheSameCodeIsRetried() {
        val store = MemoryCredentialStore()
        val failing = RecordingTransport(PairingHttpResponse(503, "unavailable"))
        var ids = 0
        var now = 1_000L
        val workflow = PairingWorkflow(PairingClient(failing), store, nowMs = { now }, newRequestId = { "req-${++ids}" })
        val request = PairingRequest("https://gateway.example", " synthetic-code ", "Phone")

        assertThrows(PairingException::class.java) { workflow.pair(request) }
        assertEquals("req-1", failing.request.getString("request_id"))
        assertEquals("req-1", store.pending?.requestId)
        assertFalse(store.pending.toString().contains("synthetic-code"))

        now += 60_000
        assertThrows(PairingException::class.java) { workflow.pair(request.copy(pairingCode = "synthetic-code")) }
        assertEquals("the same code reuses the id", "req-1", failing.request.getString("request_id"))
        assertEquals(1, ids)

        assertThrows(PairingException::class.java) { workflow.pair(request.copy(pairingCode = "another-code")) }
        assertEquals("a different code gets a new id", "req-2", failing.request.getString("request_id"))

        assertThrows(PairingException::class.java) { workflow.pair(request.copy(gatewayUrl = "https://other.example")) }
        assertEquals("a different origin gets a new id", "req-3", failing.request.getString("request_id"))
    }

    @Test
    fun requestIdExpiresAfterTheReuseWindowAndIsClearedOnSuccess() {
        val deviceId = "f".repeat(32)
        val store = MemoryCredentialStore()
        var ids = 0
        var now = 1_000L
        val failing = RecordingTransport(PairingHttpResponse(503, "unavailable"))
        val request = PairingRequest("https://gateway.example", "synthetic-code", "Phone")
        val stale = PairingWorkflow(PairingClient(failing), store, nowMs = { now }, newRequestId = { "req-${++ids}" })
        assertThrows(PairingException::class.java) { stale.pair(request) }

        now += PairingWorkflow.REUSE_WINDOW_MS + 1
        assertThrows(PairingException::class.java) { stale.pair(request) }
        assertEquals("req-2", failing.request.getString("request_id"))

        val ok = RecordingTransport(
            PairingHttpResponse(
                200,
                JSONObject()
                    .put("device_id", deviceId)
                    .put("device_token", "handsetbridge_d1.$deviceId.${"D".repeat(43)}")
                    .put("stream_id", "123e4567-e89b-42d3-a456-426614174000")
                    .put("history_days", 90)
                    .put("window_start", "2026-09-12T00:00:00Z")
                    .toString(),
            ),
        )
        PairingWorkflow(PairingClient(ok), store, nowMs = { now }, newRequestId = { "req-${++ids}" }).pair(request)

        assertEquals("req-2", ok.request.getString("request_id"))
        assertNull(store.pending)
        assertTrue(store.saved != null)
    }

    private class RecordingTransport(
        private val response: PairingHttpResponse,
    ) : PairingTransport {
        var endpoint: URL? = null
        var request = JSONObject()
        var called = false
        var calls = 0

        override fun post(endpoint: URL, body: ByteArray): PairingHttpResponse {
            called = true
            calls += 1
            this.endpoint = endpoint
            request = JSONObject(body.toString(Charsets.UTF_8))
            return response
        }
    }

    private class MemoryCredentialStore : PairingCredentialStore {
        var saved: PairingCredentials? = null
        var pending: PendingPairing? = null
        var failPrepare = false

        override fun prepare() {
            if (failPrepare) throw IllegalStateException("preflight failed")
        }

        override fun save(credentials: PairingCredentials) {
            saved = credentials
        }

        override fun load(): PairingCredentials? = saved

        override fun loadPending(): PendingPairing? = pending

        override fun savePending(pending: PendingPairing) {
            this.pending = pending
        }

        override fun clearPending() {
            pending = null
        }

        override fun clear() {
            saved = null
            pending = null
        }
    }
}
