package io.github.mrahmadt.handsetbridge.whatsapp

import android.app.KeyguardManager
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.net.Uri
import android.os.SystemClock
import io.github.mrahmadt.handsetbridge.send.WhatsAppOutcome
import io.github.mrahmadt.handsetbridge.send.WhatsAppTransport
import java.util.concurrent.Executors

/**
 * Picks how a command reaches WhatsApp. A chat with a live notification is answered through its
 * Reply action, which works with the screen off and even locked. Anything else is sent by
 * [WhatsAppAccessibilityService]: a chat JID opens that chat directly, a `+number` goes through
 * wa.me. Sends run one at a time on their own thread, never on the connection's.
 */
class AndroidWhatsAppTransport(
    private val context: Context,
    private val report: (commandId: String, outcome: WhatsAppOutcome) -> Unit,
) : WhatsAppTransport {
    private val worker = Executors.newSingleThreadExecutor { Thread(it, "whatsapp-send") }

    override fun readiness(recipient: String): String? {
        if (!installed()) return "whatsapp_not_installed"
        if (WhatsApp.isChatJid(recipient) && WhatsAppNotificationListener.instance?.canReply(recipient) == true) return null
        if (WhatsAppAccessibilityService.instance == null) return "accessibility_off"
        if (context.getSystemService(KeyguardManager::class.java).isKeyguardLocked) return "device_locked"
        return null
    }

    override fun send(commandId: String, recipient: String, text: String) {
        worker.execute {
            try {
                deliver(recipient, text) { report(commandId, it) }
            } catch (error: RuntimeException) {
                report(commandId, WhatsAppOutcome.Unknown("send_error:${error.javaClass.simpleName}"))
            }
        }
    }

    private fun deliver(recipient: String, text: String, report: (WhatsAppOutcome) -> Unit) {
        val jid = recipient.takeIf(WhatsApp::isChatJid)
        val listener = WhatsAppNotificationListener.instance
        if (jid != null && listener != null) {
            val startedAt = System.currentTimeMillis()
            if (listener.reply(jid, text)) {
                val echoed = waitUntil(REPLY_ECHO_TIMEOUT_MS) { listener.echoed(jid, text, startedAt - CLOCK_SLACK_MS) }
                report(if (echoed) WhatsAppOutcome.Submitted else WhatsAppOutcome.Unknown("reply_unconfirmed"))
                return
            }
        }
        val service = WhatsAppAccessibilityService.instance
        if (service == null) {
            report(WhatsAppOutcome.Failed("accessibility_off"))
            return
        }
        val open = if (jid != null) {
            Intent(Intent.ACTION_VIEW).setClassName(WhatsApp.PACKAGE, CONVERSATION_ACTIVITY).putExtra("jid", jid)
        } else {
            val digits = WhatsApp.phoneDigits(recipient)
            if (digits == null) {
                report(WhatsAppOutcome.Failed("invalid_request"))
                return
            }
            Intent(Intent.ACTION_VIEW, Uri.parse("https://wa.me/$digits")).setPackage(WhatsApp.PACKAGE)
        }
        service.send(open, text, report)
    }

    private fun installed(): Boolean = try {
        context.packageManager.getPackageInfo(WhatsApp.PACKAGE, 0)
        true
    } catch (_: PackageManager.NameNotFoundException) {
        false
    }

    private fun waitUntil(timeoutMs: Long, probe: () -> Boolean): Boolean {
        val deadline = SystemClock.elapsedRealtime() + timeoutMs
        while (!probe()) {
            if (SystemClock.elapsedRealtime() >= deadline) return false
            SystemClock.sleep(POLL_MS)
        }
        return true
    }

    private companion object {
        /** What WhatsApp's own launcher shortcuts open; it takes the chat JID as the `jid` extra. */
        const val CONVERSATION_ACTIVITY = "com.whatsapp.Conversation"
        const val REPLY_ECHO_TIMEOUT_MS = 10_000L
        const val CLOCK_SLACK_MS = 5_000L
        const val POLL_MS = 250L
    }
}
