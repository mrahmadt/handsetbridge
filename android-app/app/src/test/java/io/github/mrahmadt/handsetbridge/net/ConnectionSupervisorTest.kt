package io.github.mrahmadt.handsetbridge.net

import io.github.mrahmadt.handsetbridge.testing.FakeClock
import io.github.mrahmadt.handsetbridge.testing.Phone
import io.github.mrahmadt.handsetbridge.testing.STREAM_ID
import io.github.mrahmadt.handsetbridge.testing.Wire
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.TestCoroutineScheduler
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.advanceTimeBy
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import java.io.IOException
import kotlin.random.Random

@OptIn(ExperimentalCoroutinesApi::class)
class ConnectionSupervisorTest {
    private class VirtualClock(private val scheduler: TestCoroutineScheduler) : Clock {
        override fun wallMs() = FakeClock.START_WALL_MS + scheduler.currentTime
        override fun elapsedMs() = scheduler.currentTime
    }

    private class FakeSocket(val token: String, val listener: PhoneSocketListener) : PhoneSocket {
        val sent = mutableListOf<String>()
        var closedWith: Pair<Int, String>? = null
        var cancelled = false

        override fun send(text: String): Boolean {
            if (closedWith != null || cancelled) return false
            sent += text
            return true
        }

        override fun close(code: Int, reason: String) {
            closedWith = code to reason
        }

        override fun cancel() {
            cancelled = true
        }

        fun types(): List<String> = sent.map { JSONObject(it).getString("type") }
    }

    private class FakeSockets(private val clock: Clock) : PhoneSocketFactory {
        val sockets = mutableListOf<FakeSocket>()
        val openedAtMs = mutableListOf<Long>()
        val origins = mutableListOf<String>()
        var onOpen: (FakeSocket) -> Unit = {}

        override fun open(origin: String, deviceToken: String, listener: PhoneSocketListener): PhoneSocket {
            val socket = FakeSocket(deviceToken, listener)
            sockets += socket
            origins += origin
            openedAtMs += clock.elapsedMs()
            onOpen(socket)
            return socket
        }
    }

    private class Rig(scope: TestScope, val phone: Phone) {
        val clock = VirtualClock(scope.testScheduler)
        val sockets = FakeSockets(clock)
        val status = StatusBoard()
        var credentials: ConnectionCredentials? = ConnectionCredentials("https://gateway.example", "synthetic-token", STREAM_ID)
        val supervisor = ConnectionSupervisor(
            credentials = { credentials },
            sockets = sockets,
            newSession = { creds, sink ->
                PhoneSession(
                    SessionConfig(creds.streamId, "0.2.0-test", 37),
                    phone.store, phone.outbox, phone.sync, phone.executor, phone.sims, phone.policy,
                    phone.clock, phone.serverClock, status, sink,
                )
            },
            clock = clock,
            backoff = Backoff(Random(7)),
            status = status,
        )
        val phase get() = status.status.value.phase
        val latest get() = sockets.sockets.last()

        fun helloAck(ack: Long = 0) {
            latest.listener.onMessage(Wire.helloAck(ack, serverTimeMs = phone.clock.wall, windowStartMs = phone.clock.wall - 90L * 86_400_000))
        }
    }

    // A phone that finished its first backfill, so its connections stay open instead of cycling once.
    private suspend fun TestScope.rig(): Rig {
        val first = Phone()
        first.connect()
        return Rig(this, first.restart("process-settled"))
    }

    private suspend fun TestScope.onlineRig(): Rig {
        val rig = rig()
        backgroundScope.launch { rig.supervisor.run() }
        runCurrent()
        rig.latest.listener.onOpen()
        runCurrent()
        rig.helloAck()
        runCurrent()
        assertEquals(ConnectionPhase.ONLINE, rig.phase)
        return rig
    }

    @Test
    fun connectsWithTheBearerTokenSendsHelloFirstAndGoesOnlineAfterHelloAck() = runTest {
        val rig = rig()
        backgroundScope.launch { rig.supervisor.run() }
        runCurrent()

        assertEquals(ConnectionPhase.CONNECTING, rig.phase)
        assertEquals(listOf("https://gateway.example"), rig.sockets.origins)
        assertEquals("synthetic-token", rig.latest.token)
        assertEquals(emptyList<String>(), rig.latest.types())

        rig.latest.listener.onOpen()
        runCurrent()
        assertEquals(listOf("hello"), rig.latest.types())

        rig.helloAck()
        runCurrent()
        assertEquals(ConnectionPhase.ONLINE, rig.phase)
        assertEquals(listOf("hello", "sync.complete"), rig.latest.types())
    }

    @Test
    fun failedConnectionsRetryWithJitteredExponentialBackoffCappedAtAMinute() = runTest {
        val rig = rig()
        rig.sockets.onOpen = { it.listener.onFailure(IOException("synthetic"), null) }
        backgroundScope.launch { rig.supervisor.run() }
        advanceTimeBy(15 * 60_000)
        runCurrent()

        val opens = rig.sockets.openedAtMs
        assertTrue("expected many attempts, got ${opens.size}", opens.size >= 15)
        opens.zipWithNext { a, b -> b - a }.forEachIndexed { index, gap ->
            val ceiling = minOf(60_000L, 1_000L shl index)
            assertTrue("gap #$index = $gap within ${maxOf(1_000, ceiling / 2)}..$ceiling", gap in maxOf(1_000, ceiling / 2)..ceiling)
        }
        assertEquals(1_000L, opens[1] - opens[0])
        assertTrue("the cap is reached", opens.zipWithNext { a, b -> b - a }.drop(7).all { it in 30_000..60_000 })
        assertEquals(ConnectionPhase.WAITING_TO_RETRY, rig.phase)
        assertTrue(rig.status.status.value.retryAtMs!! > rig.clock.wallMs())
    }

    @Test
    fun anUnauthorizedUpgradeStopsReconnectingAndAsksForRePairing() = runTest {
        listOf(401, 403).forEach { code ->
            val rig = rig()
            rig.sockets.onOpen = { it.listener.onFailure(IOException("rejected"), code) }
            val job = backgroundScope.launch { rig.supervisor.run() }
            runCurrent()
            advanceTimeBy(10 * 60_000)
            runCurrent()

            assertEquals("HTTP $code", ConnectionPhase.RE_PAIR_REQUIRED, rig.phase)
            assertEquals(1, rig.sockets.sockets.size)
            assertTrue(job.isCompleted)
        }
    }

    @Test
    fun aRevokedDeviceErrorFrameIsFatalToo() = runTest {
        val rig = onlineRig()

        rig.latest.listener.onMessage(Wire.error("DEVICE_REVOKED"))
        runCurrent()
        advanceTimeBy(5 * 60_000)

        assertEquals(ConnectionPhase.RE_PAIR_REQUIRED, rig.phase)
        assertEquals(1008, rig.latest.closedWith?.first)
        assertEquals(1, rig.sockets.sockets.size)
    }

    @Test
    fun serverErrorsAndDroppedConnectionsRetryInsteadOfStopping() = runTest {
        val rig = rig()
        rig.sockets.onOpen = { it.listener.onFailure(IOException("bad gateway"), 502) }
        backgroundScope.launch { rig.supervisor.run() }
        runCurrent()

        assertEquals(ConnectionPhase.WAITING_TO_RETRY, rig.phase)
        assertEquals("Gateway answered HTTP 502", rig.status.status.value.detail)
        advanceTimeBy(1_001)
        assertEquals(2, rig.sockets.sockets.size)
    }

    @Test
    fun aNetworkComingBackCutsTheBackoffWaitShort() = runTest {
        val rig = rig()
        rig.sockets.onOpen = { it.listener.onFailure(IOException("offline"), null) }
        backgroundScope.launch { rig.supervisor.run() }
        runCurrent()
        advanceTimeBy(1_001)
        runCurrent()
        assertEquals(2, rig.sockets.sockets.size)
        val before = rig.clock.elapsedMs()

        rig.supervisor.onNetworkAvailable()
        runCurrent()

        assertEquals(3, rig.sockets.sockets.size)
        assertEquals("no time passed", before, rig.clock.elapsedMs())
    }

    @Test
    fun aNetworkCallbackNeverDisturbsAHealthyConnection() = runTest {
        val rig = onlineRig()

        rig.supervisor.onNetworkAvailable()
        runCurrent()
        advanceTimeBy(1_000)

        assertEquals(1, rig.sockets.sockets.size)
        assertNull(rig.latest.closedWith)
        assertFalse(rig.latest.cancelled)
    }

    @Test
    fun backoffRestartsFromOneSecondAfterAConnectionStayedUp() = runTest {
        val rig = onlineRig()
        advanceTimeBy(2 * 60_000)

        rig.latest.listener.onClosed(1001, "going away")
        runCurrent()

        assertEquals(ConnectionPhase.WAITING_TO_RETRY, rig.phase)
        assertEquals(1_000L, rig.status.status.value.retryAtMs!! - rig.clock.wallMs())
        advanceTimeBy(1_001)
        assertEquals(2, rig.sockets.sockets.size)
    }

    @Test
    fun aShortLivedConnectionKeepsGrowingTheBackoff() = runTest {
        val rig = rig()
        rig.sockets.onOpen = { socket ->
            socket.listener.onOpen()
            socket.listener.onClosed(1011, "internal")
        }
        backgroundScope.launch { rig.supervisor.run() }
        advanceTimeBy(60_000)
        runCurrent()

        val gaps = rig.sockets.openedAtMs.zipWithNext { a, b -> b - a }
        assertTrue(gaps.size >= 4)
        assertTrue("grows: $gaps", gaps[3] > gaps[0])
    }

    @Test
    fun noHelloAckWithinFifteenSecondsClosesTheSocketAndRetries() = runTest {
        val rig = rig()
        backgroundScope.launch { rig.supervisor.run() }
        runCurrent()
        rig.latest.listener.onOpen()
        runCurrent()

        advanceTimeBy(ConnectionSupervisor.HELLO_ACK_TIMEOUT_MS + 1)

        assertEquals(4000, rig.latest.closedWith?.first)
        assertEquals(ConnectionPhase.WAITING_TO_RETRY, rig.phase)
    }

    @Test
    fun anImmediateCloseAfterALongConnectionReconnectsWithoutWaiting() = runTest {
        val rig = onlineRig()
        advanceTimeBy(5_000)

        rig.phone.policy.sending = false
        rig.supervisor.post(Tick.SETTINGS_CHANGED)
        runCurrent()

        assertEquals("refresh hello", rig.sockets.sockets.first().closedWith?.second)
        assertEquals(2, rig.sockets.sockets.size)
        assertEquals(rig.sockets.openedAtMs[0] + 5_000, rig.sockets.openedAtMs[1])
    }

    @Test
    fun theObserverAndThePeriodicReconcilePushNewMessagesWhileOnline() = runTest {
        val rig = onlineRig()
        val now = rig.phone.clock.wall

        rig.phone.source.add(10, now - 1_000)
        rig.supervisor.post(Tick.OBSERVER)
        runCurrent()
        assertEquals(1, rig.latest.types().count { it == "message.upsert" })

        rig.phone.source.add(11, now - 500)
        advanceTimeBy(ConnectionSupervisor.RECONCILE_EVERY_MS + 1)
        assertEquals(2, rig.latest.types().count { it == "message.upsert" })
    }

    @Test
    fun removingTheCredentialsStopsTheLoopWithoutConnecting() = runTest {
        val rig = rig()
        rig.credentials = null
        val job = backgroundScope.launch { rig.supervisor.run() }
        runCurrent()

        assertTrue(job.isCompleted)
        assertEquals(ConnectionPhase.STOPPED, rig.phase)
        assertTrue(rig.sockets.sockets.isEmpty())
    }

    @Test
    fun cancellingTheServiceAbortsTheOpenSocket() = runTest {
        val rig = rig()
        val job = backgroundScope.launch { rig.supervisor.run() }
        runCurrent()
        rig.latest.listener.onOpen()
        rig.helloAck()
        runCurrent()

        job.cancel()
        runCurrent()

        assertTrue(rig.latest.cancelled)
        assertTrue(job.isCancelled)
    }

    @Test
    fun postedTicksAreDroppedWhileDisconnected() = runTest {
        val rig = rig()

        rig.supervisor.post(Tick.OBSERVER)
        runCurrent()

        assertTrue(rig.sockets.sockets.isEmpty())
    }
}
