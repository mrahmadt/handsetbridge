package org.example.yana.probe

import android.Manifest
import android.content.Context
import android.content.pm.PackageManager
import android.os.Build
import android.provider.Telephony
import org.json.JSONObject
import java.time.Instant

internal object DiagnosticReport {
    fun create(context: Context, store: ProbeStore): JSONObject {
        val permissions = JSONObject()
        listOf(Manifest.permission.READ_SMS, Manifest.permission.RECEIVE_SMS,
            Manifest.permission.SEND_SMS, Manifest.permission.READ_PHONE_STATE).forEach {
            permissions.put(it.substringAfterLast('.'),
                context.checkSelfPermission(it) == PackageManager.PERMISSION_GRANTED)
        }
        return JSONObject().put("report_schema", 1).put("generated_at", Instant.now().toString())
            .put("app_version", context.packageManager.getPackageInfo(context.packageName, 0).versionName)
            .put("device", JSONObject().put("manufacturer", Build.MANUFACTURER)
                .put("model", Build.MODEL).put("android_api", Build.VERSION.SDK_INT))
            .put("default_sms_package", Telephony.Sms.getDefaultSmsPackage(context) ?: JSONObject.NULL)
            .put("permissions", permissions).put("capture_running", ProbeRuntime.serviceRunning)
            .put("storage", store.diagnostics())
    }
}
