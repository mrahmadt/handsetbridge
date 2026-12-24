package io.github.mrahmadt.handsetbridge.net

import io.github.mrahmadt.handsetbridge.send.FrameSink
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.withTimeoutOrNull

data class ConnectionCredentials(val origin: String, val deviceToken: String, val streamId: String) {
    override fun toString(): String = "ConnectionCredentials(origin=$origin, deviceToken=[REDACTED], streamId=$streamId)"
}

/**
 * Owns the connect / reconnect loop. Each connection is driven by a single event channel, so
 * the [PhoneSession] never runs concurrently with itself.
 */
class ConnectionSupervisor(
    private val credentials: () -> ConnectionCredentials?,
    private val sockets: PhoneSocketFactory,
    private val newSession: (ConnectionCredentials, FrameSink) -> PhoneSession,
    private val clock: Clock,
    private val backoff: Backoff,
    private val status: StatusBoard,
    private val reconcileEveryMs: Long = RECONCILE_EVERY_MS,
    private val housekeepingEveryMs: Long = HOUSEKEEPING_EVERY_MS,
    private val helloAckTimeoutMs: Long = HELLO_ACK_TIMEOUT_MS,
) {
    private sealed interface Event {
        data object Opened : Event
        class Text(val text: String) : Event
        class Closed(val code: Int, val reason: String) : Event
        class Failed(val error: Throwable, val httpCode: Int?) : Event
        class Signal(val tick: Tick) : Event
    }

    private enum class End { RETRY, IMMEDIATE, FATAL }

    private val wake = Channel<Unit>(Channel.CONFLATED)

    @Volatile
    private var current: Channel<Event>? = null

    /** Forwards an external trigger to the live connection; dropped while disconnected. */
    fun post(tick: Tick) {
        current?.trySend(Event.Signal(tick))
    }

    /** A network came up: cut a backoff wait short, but never disturb a healthy connection. */
    fun onNetworkAvailable() {
        if (status.status.value.phase != ConnectionPhase.ONLINE) wake.trySend(Unit)
    }

    suspend fun run() {
        try {
            while (true) {
                val creds = credentials()
                if (creds == null) {
                    status.update {
                        if (it.phase == ConnectionPhase.RE_PAIR_REQUIRED) it else ConnectionStatus(ConnectionPhase.STOPPED)
                    }
                    return
                }
                wake.tryReceive()
                status.set(ConnectionStatus(ConnectionPhase.CONNECTING))
                val startedAt = clock.elapsedMs()
                val end = runConnection(creds)
                val upMs = clock.elapsedMs() - startedAt
                backoff.onConnectionEnded(upMs)
                if (end == End.FATAL) return
                if (end == End.IMMEDIATE && upMs >= MIN_IMMEDIATE_UPTIME_MS) continue
                val delayMs = backoff.nextDelayMs()
                status.update {
                    ConnectionStatus(
                        ConnectionPhase.WAITING_TO_RETRY,
                        detail = it.detail,
                        retryAtMs = clock.wallMs() + delayMs,
                    )
                }
                withTimeoutOrNull(delayMs) { wake.receive() }
            }
        } finally {
            current = null
        }
    }

    private suspend fun runConnection(creds: ConnectionCredentials): End = coroutineScope {
        val events = Channel<Event>(Channel.UNLIMITED)
        current = events
        var socket: PhoneSocket? = null
        val sink = FrameSink { text -> socket?.send(text) ?: false }
        val session = newSession(creds, sink)
        val listener = object : PhoneSocketListener {
            override fun onOpen() {
                events.trySend(Event.Opened)
            }

            override fun onMessage(text: String) {
                events.trySend(Event.Text(text))
            }

            override fun onClosed(code: Int, reason: String) {
                events.trySend(Event.Closed(code, reason))
            }

            override fun onFailure(error: Throwable, httpCode: Int?) {
                events.trySend(Event.Failed(error, httpCode))
            }
        }
        val helperJobs = mutableListOf(
            launch {
                while (true) {
                    delay(reconcileEveryMs)
                    events.trySend(Event.Signal(Tick.RECONCILE))
                }
            },
            launch {
                while (true) {
                    delay(housekeepingEveryMs)
                    events.trySend(Event.Signal(Tick.HOUSEKEEPING))
                }
            },
        )
        var closedByUs = false
        try {
            socket = sockets.open(creds.origin, creds.deviceToken, listener)
            for (event in events) {
                val directive = try {
                    when (event) {
                        Event.Opened -> {
                            helperJobs += launch {
                                delay(helloAckTimeoutMs)
                                events.trySend(Event.Signal(Tick.HELLO_ACK_TIMEOUT))
                            }
                            session.start()
                        }
                        is Event.Text -> session.onFrame(event.text)
                        is Event.Signal -> session.onTick(event.tick)
                        is Event.Closed -> return@coroutineScope onRemoteEnd(event.code, event.reason)
                        is Event.Failed -> return@coroutineScope onFailure(event)
                    }
                } catch (cancel: CancellationException) {
                    throw cancel
                } catch (error: Exception) {
                    status.update { it.copy(detail = "Internal error: ${error.javaClass.simpleName}") }
                    Directive.Close(1011, "internal error")
                }
                if (directive is Directive.Close) {
                    closedByUs = true
                    socket.close(directive.code, directive.reason)
                    if (directive.fatal) {
                        status.set(ConnectionStatus(ConnectionPhase.RE_PAIR_REQUIRED, directive.reason))
                        return@coroutineScope End.FATAL
                    }
                    return@coroutineScope if (directive.immediate) End.IMMEDIATE else End.RETRY
                }
            }
            End.RETRY
        } finally {
            current = null
            helperJobs.forEach { it.cancel() }
            events.close()
            if (!closedByUs) socket?.cancel()
        }
    }

    private fun onRemoteEnd(code: Int, reason: String): End {
        status.update { it.copy(detail = "Closed by gateway ($code)", syncComplete = false) }
        return End.RETRY
    }

    private fun onFailure(event: Event.Failed): End {
        if (event.httpCode == 401 || event.httpCode == 403) {
            status.set(ConnectionStatus(ConnectionPhase.RE_PAIR_REQUIRED, "Gateway rejected this device (HTTP ${event.httpCode})"))
            return End.FATAL
        }
        val detail = event.httpCode?.let { "Gateway answered HTTP $it" } ?: "Connection failed (${event.error.javaClass.simpleName})"
        status.update { it.copy(detail = detail, syncComplete = false) }
        return End.RETRY
    }

    companion object {
        const val RECONCILE_EVERY_MS = 15 * 60_000L
        const val HOUSEKEEPING_EVERY_MS = 30_000L
        const val HELLO_ACK_TIMEOUT_MS = 15_000L
        const val MIN_IMMEDIATE_UPTIME_MS = 2_000L
    }
}
