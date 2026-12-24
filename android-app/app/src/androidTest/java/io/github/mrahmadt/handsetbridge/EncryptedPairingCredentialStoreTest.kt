package io.github.mrahmadt.handsetbridge

import androidx.test.ext.junit.runners.AndroidJUnit4
import androidx.test.platform.app.InstrumentationRegistry
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import java.time.Instant

@RunWith(AndroidJUnit4::class)
class EncryptedPairingCredentialStoreTest {
    private val context = InstrumentationRegistry.getInstrumentation().targetContext

    @Before
    @After
    fun clearPreferences() {
        context.getSharedPreferences("handsetbridge_pairing_credentials", 0).edit().clear().commit()
    }

    @Test
    fun credentialsRoundTripWithoutPlaintextInPreferences() {
        val deviceId = "d".repeat(32)
        val token = "handsetbridge_d1.$deviceId.${"Z".repeat(43)}"
        val credentials = PairingCredentials(
            deviceId = deviceId,
            deviceToken = token,
            streamId = "123e4567-e89b-42d3-a456-426614174000",
            historyDays = 90,
            windowStart = Instant.parse("2026-09-12T00:00:00Z"),
        )

        val store = EncryptedPairingCredentialStore(context)
        store.prepare()
        assertNull(store.load())
        assertTrue(context.getSharedPreferences("handsetbridge_pairing_credentials", 0).all.isEmpty())
        store.save(credentials)

        val storedValues = context.getSharedPreferences("handsetbridge_pairing_credentials", 0)
            .all.values.joinToString()
        assertFalse(storedValues.contains(token))
        assertEquals(credentials, store.load())
    }
}
