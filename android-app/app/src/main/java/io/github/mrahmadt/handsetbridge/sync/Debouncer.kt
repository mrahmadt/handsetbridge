package io.github.mrahmadt.handsetbridge.sync

import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Job
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch

/**
 * Runs [action] [windowMs] after the first trigger of a burst. Triggers inside the window are
 * absorbed, so a busy provider yields at most one action per window rather than one per change.
 */
class Debouncer(
    private val scope: CoroutineScope,
    private val windowMs: Long,
    private val action: () -> Unit,
) {
    private var pending: Job? = null

    @Synchronized
    fun trigger() {
        if (pending?.isActive == true) return
        pending = scope.launch {
            delay(windowMs)
            action()
        }
    }

    @Synchronized
    fun cancel() {
        pending?.cancel()
        pending = null
    }
}
