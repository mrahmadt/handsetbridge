package io.github.mrahmadt.handsetbridge.net

import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow

enum class ConnectionPhase {
    /** Service not running (never started, paused, or unpaired). */
    STOPPED,
    CONNECTING,

    /** Socket is open and the hello/hello_ack exchange is complete. */
    ONLINE,
    WAITING_TO_RETRY,
    RE_PAIR_REQUIRED,
}

data class ConnectionStatus(
    val phase: ConnectionPhase = ConnectionPhase.STOPPED,
    val detail: String? = null,
    /** Wall-clock time at which the next reconnect attempt happens, while waiting. */
    val retryAtMs: Long? = null,
    /** True once `sync.complete` was sent on the current connection. */
    val syncComplete: Boolean = false,
)

class StatusBoard {
    private val state = MutableStateFlow(ConnectionStatus())
    val status: StateFlow<ConnectionStatus> = state

    fun set(value: ConnectionStatus) {
        state.value = value
    }

    fun update(block: (ConnectionStatus) -> ConnectionStatus) {
        state.value = block(state.value)
    }
}
