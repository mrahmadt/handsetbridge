package io.github.mrahmadt.handsetbridge.app

import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent

/** Restarts the connection after a reboot or an app update, if the phone is paired and not paused. */
class BootReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        if (intent.action != Intent.ACTION_BOOT_COMPLETED && intent.action != Intent.ACTION_MY_PACKAGE_REPLACED) return
        val graph = (context.applicationContext as BridgeApp).graph
        if (graph.settings.paused() || !graph.isPaired()) return
        try {
            BridgeService.start(context)
        } catch (_: RuntimeException) {
            // Foreground start was refused; the next app open starts the service.
        }
    }
}
