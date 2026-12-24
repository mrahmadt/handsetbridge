package io.github.mrahmadt.handsetbridge.app

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import io.github.mrahmadt.handsetbridge.MainActivity
import io.github.mrahmadt.handsetbridge.R
import io.github.mrahmadt.handsetbridge.net.ConnectionPhase
import io.github.mrahmadt.handsetbridge.net.ConnectionStatus

object BridgeNotifications {
    const val CHANNEL_ID = "connection"
    const val NOTIFICATION_ID = 1

    fun ensureChannel(context: Context) {
        val channel = NotificationChannel(
            CHANNEL_ID,
            context.getString(R.string.notification_channel_name),
            NotificationManager.IMPORTANCE_LOW,
        ).apply {
            description = context.getString(R.string.notification_channel_description)
            setShowBadge(false)
        }
        context.getSystemService(NotificationManager::class.java).createNotificationChannel(channel)
    }

    fun build(context: Context, status: ConnectionStatus, paused: Boolean): Notification {
        val text = when {
            paused -> context.getString(R.string.notification_paused)
            else -> when (status.phase) {
                ConnectionPhase.ONLINE -> context.getString(R.string.notification_online)
                ConnectionPhase.CONNECTING, ConnectionPhase.STOPPED -> context.getString(R.string.notification_connecting)
                ConnectionPhase.WAITING_TO_RETRY -> context.getString(R.string.notification_retrying)
                ConnectionPhase.RE_PAIR_REQUIRED -> context.getString(R.string.notification_repair)
            }
        }
        val open = PendingIntent.getActivity(
            context,
            0,
            Intent(context, MainActivity::class.java).addFlags(Intent.FLAG_ACTIVITY_SINGLE_TOP),
            PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT,
        )
        return Notification.Builder(context, CHANNEL_ID)
            .setSmallIcon(R.drawable.ic_stat_bridge)
            .setContentTitle(context.getString(R.string.app_name))
            .setContentText(text)
            .setContentIntent(open)
            .setOngoing(true)
            .setOnlyAlertOnce(true)
            .setCategory(Notification.CATEGORY_SERVICE)
            .setForegroundServiceBehavior(Notification.FOREGROUND_SERVICE_IMMEDIATE)
            .build()
    }

    fun notify(context: Context, status: ConnectionStatus, paused: Boolean) {
        context.getSystemService(NotificationManager::class.java)
            .notify(NOTIFICATION_ID, build(context, status, paused))
    }
}
