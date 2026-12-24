package io.github.mrahmadt.handsetbridge.app

import android.app.Service
import android.content.Context
import android.content.Intent
import android.content.pm.ServiceInfo
import android.os.Build
import android.os.IBinder
import androidx.core.content.ContextCompat
import kotlinx.coroutines.Job
import kotlinx.coroutines.launch

/**
 * Foreground service (type `remoteMessaging`) that keeps the gateway connection alive. It only
 * owns the notification; the connection itself runs in [BridgeGraph].
 */
class BridgeService : Service() {
    private var statusJob: Job? = null

    override fun onBind(intent: Intent?): IBinder? = null

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        val graph = (application as BridgeApp).graph
        BridgeNotifications.ensureChannel(this)
        val notification = BridgeNotifications.build(this, graph.status.status.value, graph.settings.paused())
        try {
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.UPSIDE_DOWN_CAKE) {
                startForeground(BridgeNotifications.NOTIFICATION_ID, notification, ServiceInfo.FOREGROUND_SERVICE_TYPE_REMOTE_MESSAGING)
            } else {
                startForeground(BridgeNotifications.NOTIFICATION_ID, notification)
            }
        } catch (_: RuntimeException) {
            // The system refused a foreground start from the background; the next app open retries.
            stopSelf()
            return START_NOT_STICKY
        }

        if (intent?.action == ACTION_STOP || graph.settings.paused() || !graph.isPaired()) {
            stopSelf()
            return START_NOT_STICKY
        }
        graph.startEngine()
        if (statusJob == null) {
            statusJob = graph.scope.launch {
                graph.status.status.collect { BridgeNotifications.notify(this@BridgeService, it, graph.settings.paused()) }
            }
        }
        return START_STICKY
    }

    override fun onDestroy() {
        statusJob?.cancel()
        statusJob = null
        val graph = (application as BridgeApp).graph
        graph.scope.launch { graph.stopEngine() }
        super.onDestroy()
    }

    companion object {
        const val ACTION_STOP = "io.github.mrahmadt.handsetbridge.action.STOP"

        fun start(context: Context) {
            ContextCompat.startForegroundService(context, Intent(context, BridgeService::class.java))
        }
    }
}
