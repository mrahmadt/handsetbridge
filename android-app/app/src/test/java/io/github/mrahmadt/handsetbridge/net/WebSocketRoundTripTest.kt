package io.github.mrahmadt.handsetbridge.net

import io.github.mrahmadt.handsetbridge.protocol.FrameCodec
import io.github.mrahmadt.handsetbridge.testing.DAY_MS
import io.github.mrahmadt.handsetbridge.testing.FakeClock
import io.github.mrahmadt.handsetbridge.testing.Phone
import io.github.mrahmadt.handsetbridge.testing.STREAM_ID
import io.github.mrahmadt.handsetbridge.testing.Wire
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.cancelAndJoin
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import mockwebserver3.MockResponse
import mockwebserver3.MockWebServer
import okhttp3.OkHttpClient
import okhttp3.WebSocket
import okhttp3.WebSocketListener
import okhttp3.tls.HandshakeCertificates
import okhttp3.tls.HeldCertificate
import org.json.JSONObject
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import java.util.concurrent.CopyOnWriteArrayList
import kotlin.random.Random

/** The production OkHttp transport against an in-process TLS gateway that speaks protocol v1. */
class WebSocketRoundTripTest {
    private class FakeGateway : WebSocketListener() {
        val received = CopyOnWriteArrayList<JSONObject>()
        val syncComplete = CompletableDeferred<Unit>()

        @Volatile
        var acked = 0L

        override fun onMessage(webSocket: WebSocket, text: String) {
            val frame = JSONObject(text)
            received += frame
            when (frame.getString("type")) {
                "hello" -> webSocket.send(
                    Wire.helloAck(acked, FakeClock.START_WALL_MS, FakeClock.START_WALL_MS - 90 * DAY_MS),
                )
                "message.upsert" -> {
                    val message = frame.getJSONObject("message")
                    if (!FrameCodec.isValidMessageKey(message.optString("message_key"))) {
                        webSocket.close(1008, "invalid frame")
                        return
                    }
                    acked = frame.getLong("seq")
                    webSocket.send(Wire.ack(acked))
                }
                "sync.complete" -> syncComplete.complete(Unit)
            }
        }

        override fun onClosing(webSocket: WebSocket, code: Int, reason: String) {
            webSocket.close(code, null)
        }
    }

    private lateinit var server: MockWebServer
    private lateinit var clientCertificates: HandshakeCertificates

    @Before
    fun startGateway() {
        val held = HeldCertificate.Builder()
            .addSubjectAlternativeName("localhost")
            .addSubjectAlternativeName("127.0.0.1")
            .build()
        clientCertificates = HandshakeCertificates.Builder().addTrustedCertificate(held.certificate).build()
        server = MockWebServer()
        server.useHttps(HandshakeCertificates.Builder().heldCertificate(held).build().sslSocketFactory())
    }

    @After
    fun stopGateway() {
        server.close()
    }

    @Test
    fun backfillsOverTlsResumesAfterTheReconnectAndCompletesSync() = runBlocking {
        val gateway = FakeGateway()
        repeat(2) { server.enqueue(MockResponse.Builder().webSocketUpgrade(gateway).build()) }
        server.start()

        val phone = Phone()
        phone.policy.sending = false
        listOf(3L, 2L, 1L).forEach { phone.source.add(it, phone.clock.wall - it * DAY_MS) }
        val status = StatusBoard()
        val realClock = object : Clock {
            override fun wallMs() = System.currentTimeMillis()
            override fun elapsedMs() = System.nanoTime() / 1_000_000
        }
        val supervisor = ConnectionSupervisor(
            credentials = { ConnectionCredentials("https://localhost:${server.port}", "synthetic-token", STREAM_ID) },
            sockets = OkHttpPhoneSocketFactory(
                OkHttpClient.Builder()
                    .sslSocketFactory(clientCertificates.sslSocketFactory(), clientCertificates.trustManager)
                    .build(),
            ),
            newSession = { creds, sink ->
                PhoneSession(
                    SessionConfig(creds.streamId, "0.2.0-test", 37),
                    phone.store, phone.outbox, phone.sync, phone.executor, phone.sims, phone.policy,
                    phone.clock, phone.serverClock, status, sink,
                )
            },
            clock = realClock,
            backoff = Backoff(Random(1)),
            status = status,
        )

        val job = launch(Dispatchers.Default) { supervisor.run() }
        try {
            withTimeout(30_000) { gateway.syncComplete.await() }
        } finally {
            job.cancelAndJoin()
        }

        val first = server.takeRequest()
        assertEquals("/phone/ws", first.url.encodedPath)
        assertEquals("Bearer synthetic-token", first.headers["Authorization"])

        val frames = gateway.received.toList()
        assertEquals(
            listOf("hello", "message.upsert", "message.upsert", "message.upsert", "hello", "sync.complete"),
            frames.map { it.getString("type") },
        )
        assertEquals(listOf(1L, 2L, 3L), frames.filter { it.getString("type") == "message.upsert" }.map { it.getLong("seq") })
        assertEquals(
            listOf(1L, 2L, 3L).map { "p$it:${phone.clock.wall - it * DAY_MS}" },
            frames.filter { it.getString("type") == "message.upsert" }.map { it.getJSONObject("message").getString("message_key") },
        )
        assertTrue(frames[0].getBoolean("backfill_pending"))
        assertEquals(false, frames[4].getBoolean("backfill_pending"))
        assertEquals(false, frames[0].getBoolean("sending_enabled"))
        assertTrue(phone.store.transaction { outboxAfter(0, 10) }.isEmpty())
        assertEquals(3L, gateway.acked)
    }
}
