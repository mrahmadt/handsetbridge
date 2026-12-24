package io.github.mrahmadt.handsetbridge.whatsapp

import android.accessibilityservice.AccessibilityService
import android.app.KeyguardManager
import android.content.ActivityNotFoundException
import android.content.Intent
import android.os.Bundle
import android.os.PowerManager
import android.os.SystemClock
import android.view.accessibility.AccessibilityEvent
import android.view.accessibility.AccessibilityNodeInfo
import io.github.mrahmadt.handsetbridge.send.WhatsAppOutcome

/**
 * Operates WhatsApp's own screen to send a message: open the chat, put the text in the composer,
 * press Send, and watch for the bubble. Only `com.whatsapp` windows are visible to this service.
 * Everything here blocks, so callers run it on a worker thread.
 */
class WhatsAppAccessibilityService : AccessibilityService() {
    override fun onServiceConnected() {
        instance = this
    }

    override fun onAccessibilityEvent(event: AccessibilityEvent?) = Unit

    override fun onInterrupt() = Unit

    override fun onUnbind(intent: Intent?): Boolean {
        if (instance === this) instance = null
        return super.onUnbind(intent)
    }

    override fun onDestroy() {
        if (instance === this) instance = null
        super.onDestroy()
    }

    /**
     * Sends [text] in the chat [open] leads to. [report] receives [WhatsAppOutcome.Submitted] as soon as
     * the bubble appears and possibly [WhatsAppOutcome.Delivered] afterwards; every other path reports
     * exactly one final outcome. Failed means Send was never pressed.
     */
    fun send(open: Intent, text: String, report: (WhatsAppOutcome) -> Unit) {
        val wakeLock = wakeScreen()
        try {
            if (getSystemService(KeyguardManager::class.java).isKeyguardLocked) {
                report(WhatsAppOutcome.Failed("device_locked"))
                return
            }
            try {
                startActivity(open.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK))
            } catch (_: ActivityNotFoundException) {
                report(WhatsAppOutcome.Failed("whatsapp_not_installed"))
                return
            }
            if (waitFor(OPEN_TIMEOUT_MS) { composer() } == null) {
                report(WhatsAppOutcome.Failed("chat_not_opened"))
                return
            }
            val before = bubbles(text).size
            if (!fillComposer(text)) {
                clearComposer()
                report(WhatsAppOutcome.Failed("composer_unavailable"))
                return
            }
            val button = waitFor(STEP_TIMEOUT_MS) { find { id(it, "send") && it.isEnabled }.firstOrNull() }
            if (button == null) {
                clearComposer()
                report(WhatsAppOutcome.Failed("send_button_missing"))
                return
            }
            if (!button.performAction(AccessibilityNodeInfo.ACTION_CLICK)) {
                if (composer()?.text?.toString() == text) {
                    clearComposer()
                    report(WhatsAppOutcome.Failed("send_click_rejected"))
                } else {
                    report(WhatsAppOutcome.Unknown("send_click_unconfirmed"))
                }
                return
            }
            if (waitFor(CONFIRM_TIMEOUT_MS) { bubbles(text).takeIf { it.size > before } } == null) {
                report(WhatsAppOutcome.Unknown("bubble_not_seen"))
                return
            }
            report(WhatsAppOutcome.Submitted)
            if (waitFor(DELIVERY_TIMEOUT_MS) { status(text)?.takeIf(::isDelivered) } != null) {
                report(WhatsAppOutcome.Delivered)
            }
        } finally {
            // Leaving the chat open would mark later messages read and suppress their notifications.
            performGlobalAction(GLOBAL_ACTION_HOME)
            wakeLock?.release()
        }
    }

    private fun wakeScreen(): PowerManager.WakeLock? {
        val power = getSystemService(PowerManager::class.java)
        if (power.isInteractive) return null
        @Suppress("DEPRECATION") // the only way for a service to turn the screen on
        val lock = power.newWakeLock(
            PowerManager.SCREEN_BRIGHT_WAKE_LOCK or PowerManager.ACQUIRE_CAUSES_WAKEUP,
            "handsetbridge:whatsapp-send",
        )
        lock.acquire(WAKE_TIMEOUT_MS)
        SystemClock.sleep(WAKE_SETTLE_MS)
        return lock
    }

    private fun fillComposer(text: String): Boolean {
        val args = Bundle().apply { putCharSequence(AccessibilityNodeInfo.ACTION_ARGUMENT_SET_TEXT_CHARSEQUENCE, text) }
        repeat(SET_TEXT_ATTEMPTS) {
            // The composer ignores ACTION_SET_TEXT until the chat has finished opening.
            SystemClock.sleep(SETTLE_MS)
            val node = composer() ?: return@repeat
            node.performAction(AccessibilityNodeInfo.ACTION_CLICK) || node.performAction(AccessibilityNodeInfo.ACTION_FOCUS)
            if (node.performAction(AccessibilityNodeInfo.ACTION_SET_TEXT, args) &&
                waitFor(STEP_TIMEOUT_MS) { composer()?.takeIf { it.text?.toString() == text } } != null
            ) {
                return true
            }
        }
        return false
    }

    private fun clearComposer() {
        val args = Bundle().apply { putCharSequence(AccessibilityNodeInfo.ACTION_ARGUMENT_SET_TEXT_CHARSEQUENCE, "") }
        composer()?.performAction(AccessibilityNodeInfo.ACTION_SET_TEXT, args)
    }

    private fun composer(): AccessibilityNodeInfo? = find { id(it, "entry") && it.isEditable }.firstOrNull()

    private fun bubbles(text: String): List<AccessibilityNodeInfo> {
        val wanted = WhatsApp.bubbleText(text)
        return find { id(it, "message_text") && it.text?.let { shown -> WhatsApp.bubbleText(shown.toString()) } == wanted }
    }

    /** Content description of the status tick next to the newest bubble holding [text]. */
    private fun status(text: String): String? {
        var row: AccessibilityNodeInfo? = bubbles(text).lastOrNull() ?: return null
        repeat(STATUS_SEARCH_DEPTH) {
            row = row?.parent ?: return null
            collect(row) { id(it, "status") }.firstOrNull()?.let { return it.contentDescription?.toString() }
        }
        return null
    }

    private fun isDelivered(status: String): Boolean =
        status.equals("Delivered", ignoreCase = true) || status.equals("Read", ignoreCase = true)

    /** Every WhatsApp window: a popup of WhatsApp's own can be the active window while the chat sits behind it. */
    private fun roots(): List<AccessibilityNodeInfo> {
        val active = rootInActiveWindow?.takeIf { it.packageName == WhatsApp.PACKAGE }
        val others = windows.orEmpty().mapNotNull { window -> window.root?.takeIf { it.packageName == WhatsApp.PACKAGE } }
        return (listOfNotNull(active) + others).distinctBy { it.windowId }
    }

    private fun find(predicate: (AccessibilityNodeInfo) -> Boolean) = roots().flatMap { collect(it, predicate) }

    private fun collect(start: AccessibilityNodeInfo?, predicate: (AccessibilityNodeInfo) -> Boolean): List<AccessibilityNodeInfo> {
        val found = ArrayList<AccessibilityNodeInfo>()
        val queue = ArrayDeque<AccessibilityNodeInfo>()
        start?.let(queue::add)
        var visited = 0
        while (queue.isNotEmpty() && visited++ < MAX_NODES) {
            val node = queue.removeFirst()
            if (predicate(node)) found += node
            for (i in 0 until node.childCount) node.getChild(i)?.let(queue::add)
        }
        return found
    }

    private fun id(node: AccessibilityNodeInfo, name: String) = node.viewIdResourceName == "${WhatsApp.PACKAGE}:id/$name"

    private fun <T> waitFor(timeoutMs: Long, probe: () -> T?): T? {
        val deadline = SystemClock.elapsedRealtime() + timeoutMs
        while (true) {
            probe()?.let { return it }
            if (SystemClock.elapsedRealtime() >= deadline) return null
            SystemClock.sleep(POLL_MS)
        }
    }

    companion object {
        @Volatile
        var instance: WhatsAppAccessibilityService? = null
            private set

        private const val OPEN_TIMEOUT_MS = 15_000L
        private const val STEP_TIMEOUT_MS = 5_000L
        private const val CONFIRM_TIMEOUT_MS = 10_000L
        private const val DELIVERY_TIMEOUT_MS = 20_000L
        private const val WAKE_TIMEOUT_MS = 90_000L
        private const val WAKE_SETTLE_MS = 800L
        private const val SETTLE_MS = 1_200L
        private const val POLL_MS = 250L
        private const val SET_TEXT_ATTEMPTS = 3
        private const val STATUS_SEARCH_DEPTH = 4
        private const val MAX_NODES = 2_000
    }
}
