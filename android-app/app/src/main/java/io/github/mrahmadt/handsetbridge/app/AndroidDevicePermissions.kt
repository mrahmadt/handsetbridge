package io.github.mrahmadt.handsetbridge.app

import android.Manifest
import android.content.ComponentName
import android.content.Context
import android.content.pm.PackageManager
import android.os.Build
import android.os.PowerManager
import android.provider.Settings
import androidx.core.app.NotificationManagerCompat
import androidx.core.content.ContextCompat
import io.github.mrahmadt.handsetbridge.send.DevicePermissions
import io.github.mrahmadt.handsetbridge.whatsapp.WhatsApp
import io.github.mrahmadt.handsetbridge.whatsapp.WhatsAppAccessibilityService

class AndroidDevicePermissions(private val context: Context) : DevicePermissions {
    override fun canReadSms(): Boolean = granted(Manifest.permission.READ_SMS)
    override fun canSendSms(): Boolean = granted(Manifest.permission.SEND_SMS)
    override fun canReadPhoneState(): Boolean = granted(Manifest.permission.READ_PHONE_STATE)

    fun canPostNotifications(): Boolean =
        Build.VERSION.SDK_INT < Build.VERSION_CODES.TIRAMISU || granted(Manifest.permission.POST_NOTIFICATIONS)

    fun ignoresBatteryOptimizations(): Boolean =
        context.getSystemService(PowerManager::class.java).isIgnoringBatteryOptimizations(context.packageName)

    fun whatsAppInstalled(): Boolean = try {
        context.packageManager.getPackageInfo(WhatsApp.PACKAGE, 0)
        true
    } catch (_: PackageManager.NameNotFoundException) {
        false
    }

    fun hasNotificationAccess(): Boolean =
        NotificationManagerCompat.getEnabledListenerPackages(context).contains(context.packageName)

    fun hasWhatsAppAccessibility(): Boolean {
        val enabled = Settings.Secure.getString(context.contentResolver, Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES)
            ?: return false
        val ours = ComponentName(context, WhatsAppAccessibilityService::class.java)
        return enabled.split(':').any { ComponentName.unflattenFromString(it) == ours }
    }

    private fun granted(permission: String) =
        ContextCompat.checkSelfPermission(context, permission) == PackageManager.PERMISSION_GRANTED
}
