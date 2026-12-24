package io.github.mrahmadt.handsetbridge.net

import kotlin.math.abs
import kotlin.random.Random

interface Clock {
    fun wallMs(): Long
    fun elapsedMs(): Long
}

object SystemClock : Clock {
    override fun wallMs(): Long = System.currentTimeMillis()
    override fun elapsedMs(): Long = android.os.SystemClock.elapsedRealtime()
}

/**
 * Tracks the gateway's clock from `hello_ack.server_time` using the monotonic clock, so a
 * later change to the phone's wall clock is still detected.
 */
class ServerClock(private val clock: Clock) {
    private var serverMsAtAck: Long? = null
    private var elapsedAtAck: Long = 0

    fun onServerTime(serverTimeMs: Long) {
        serverMsAtAck = serverTimeMs
        elapsedAtAck = clock.elapsedMs()
    }

    fun reset() {
        serverMsAtAck = null
    }

    fun hasReading(): Boolean = serverMsAtAck != null

    /** Best estimate of "now" on the gateway, or null before the first `hello_ack`. */
    fun serverNowMs(): Long? = serverMsAtAck?.let { it + (clock.elapsedMs() - elapsedAtAck) }

    /** |phone clock − gateway clock|, or null when unknown. */
    fun skewMs(): Long? = serverNowMs()?.let { abs(clock.wallMs() - it) }

    companion object {
        const val MAX_SKEW_MS = 5 * 60 * 1000L
    }
}

/** Jittered exponential backoff: 1 s doubling to 60 s, reset after a connection stable for 60 s. */
class Backoff(
    private val random: Random = Random.Default,
    private val baseMs: Long = 1_000,
    private val maxMs: Long = 60_000,
    private val stableMs: Long = 60_000,
) {
    private var attempt = 0

    fun nextDelayMs(): Long {
        val ceiling = minOf(maxMs, baseMs shl minOf(attempt, 16))
        attempt++
        val jitter = 0.5 + random.nextDouble() * 0.5
        return maxOf(baseMs, (ceiling * jitter).toLong())
    }

    /** Call when a connection ends; resets the schedule only if it stayed up long enough. */
    fun onConnectionEnded(upMs: Long) {
        if (upMs >= stableMs) attempt = 0
    }

    fun reset() {
        attempt = 0
    }
}
