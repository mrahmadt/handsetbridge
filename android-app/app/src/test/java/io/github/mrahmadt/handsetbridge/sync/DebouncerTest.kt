package io.github.mrahmadt.handsetbridge.sync

import kotlinx.coroutines.test.advanceTimeBy
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Test

class DebouncerTest {
    @Test
    fun aBurstOfTriggersRunsTheActionOncePerWindow() = runTest {
        var runs = 0
        val debouncer = Debouncer(backgroundScope, 30_000) { runs++ }

        debouncer.trigger()
        advanceTimeBy(10_000)
        debouncer.trigger()
        debouncer.trigger()
        advanceTimeBy(19_999)
        runCurrent()
        assertEquals("nothing before the window ends", 0, runs)

        advanceTimeBy(1)
        runCurrent()
        assertEquals(1, runs)

        debouncer.trigger()
        advanceTimeBy(30_000)
        runCurrent()
        assertEquals("a change after the run starts a new window", 2, runs)
    }

    @Test
    fun cancelDropsAPendingRunAndTheDebouncerStillWorksAfterwards() = runTest {
        var runs = 0
        val debouncer = Debouncer(backgroundScope, 30_000) { runs++ }

        debouncer.trigger()
        debouncer.cancel()
        advanceTimeBy(60_000)
        runCurrent()
        assertEquals(0, runs)

        debouncer.trigger()
        advanceTimeBy(30_000)
        runCurrent()
        assertEquals(1, runs)
    }
}
