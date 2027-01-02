package io.github.mrahmadt.handsetbridge.app

import android.Manifest
import android.content.Context
import android.content.pm.PackageManager
import android.os.Build
import android.os.PowerManager
import androidx.core.content.ContextCompat
import io.github.mrahmadt.handsetbridge.send.DevicePermissions

class AndroidDevicePermissions(private val context: Context) : DevicePermissions {
    override fun canReadSms(): Boolean = granted(Manifest.permission.READ_SMS)
    override fun canSendSms(): Boolean = granted(Manifest.permission.SEND_SMS)
    override fun canReadPhoneState(): Boolean = granted(Manifest.permission.READ_PHONE_STATE)
    override fun canReadContacts(): Boolean = granted(Manifest.permission.READ_CONTACTS)
    override fun canWriteContacts(): Boolean = granted(Manifest.permission.WRITE_CONTACTS)

    fun canPostNotifications(): Boolean =
        Build.VERSION.SDK_INT < Build.VERSION_CODES.TIRAMISU || granted(Manifest.permission.POST_NOTIFICATIONS)

    fun ignoresBatteryOptimizations(): Boolean =
        context.getSystemService(PowerManager::class.java).isIgnoringBatteryOptimizations(context.packageName)

    private fun granted(permission: String) =
        ContextCompat.checkSelfPermission(context, permission) == PackageManager.PERMISSION_GRANTED
}
