package org.example.yana.probe

import android.Manifest
import android.content.Intent
import android.content.pm.PackageManager
import androidx.test.platform.app.InstrumentationRegistry
import org.junit.Assert.assertEquals
import org.junit.Test

class MainActivityStartupTest {
    @Test fun startsWithoutSmsOrPhoneStatePermissions() {
        val instrumentation = InstrumentationRegistry.getInstrumentation()
        val context = instrumentation.targetContext
        listOf(
            Manifest.permission.READ_SMS,
            Manifest.permission.RECEIVE_SMS,
            Manifest.permission.READ_PHONE_STATE,
            Manifest.permission.SEND_SMS
        ).forEach { permission ->
            assertEquals("$permission must not be pre-granted",
                PackageManager.PERMISSION_DENIED, context.checkSelfPermission(permission))
        }

        val activity = instrumentation.startActivitySync(
            Intent(context, MainActivity::class.java).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK))
        try {
            assertEquals(MainActivity::class.java, activity.javaClass)
        } finally {
            activity.finish()
            instrumentation.waitForIdleSync()
        }
    }
}
