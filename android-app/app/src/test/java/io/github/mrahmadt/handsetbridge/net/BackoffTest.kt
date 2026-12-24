package io.github.mrahmadt.handsetbridge.net

import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import kotlin.random.Random

class BackoffTest {
    @Test
    fun delaysGrowFromOneSecondToTheSixtySecondCapWithJitter() {
        val backoff = Backoff(Random(42))
        val ceilings = listOf(1_000L, 2_000, 4_000, 8_000, 16_000, 32_000, 60_000, 60_000, 60_000)

        ceilings.forEach { ceiling ->
            val delay = backoff.nextDelayMs()
            assertTrue("$delay within ${ceiling / 2}..$ceiling", delay in maxOf(1_000, ceiling / 2)..ceiling)
        }
    }

    @Test
    fun jitterActuallyVariesTheDelay() {
        val delays = (1..20).map { Backoff(Random(it)).also { b -> repeat(5) { b.nextDelayMs() } }.nextDelayMs() }.toSet()

        assertTrue(delays.size > 5)
    }

    @Test
    fun aConnectionThatStayedUpForAMinuteResetsTheSchedule() {
        val backoff = Backoff(Random(1))
        repeat(6) { backoff.nextDelayMs() }

        backoff.onConnectionEnded(upMs = 59_999)
        assertTrue(backoff.nextDelayMs() >= 16_000)

        backoff.onConnectionEnded(upMs = 60_000)
        assertEquals(1_000L, backoff.nextDelayMs())
    }

    @Test
    fun resetStartsOverFromTheBase() {
        val backoff = Backoff(Random(3))
        repeat(4) { backoff.nextDelayMs() }
        backoff.reset()

        assertEquals(1_000L, backoff.nextDelayMs())
    }

    @Test
    fun serverClockFollowsTheMonotonicClockSoAWallClockJumpIsSeenAsSkew() {
        val clock = object : Clock {
            var wall = 1_000_000L
            var elapsed = 500L
            override fun wallMs() = wall
            override fun elapsedMs() = elapsed
        }
        val serverClock = ServerClock(clock)
        assertEquals(null, serverClock.skewMs())

        serverClock.onServerTime(1_000_000L)
        clock.wall += 60_000
        clock.elapsed += 60_000
        assertEquals(0L, serverClock.skewMs())

        clock.wall += 400_000
        assertEquals(400_000L, serverClock.skewMs())
        assertTrue(serverClock.skewMs()!! > ServerClock.MAX_SKEW_MS)
    }
}
