package io.github.mrahmadt.handsetbridge

import android.annotation.SuppressLint
import android.content.Context
import android.security.keystore.KeyGenParameterSpec
import android.security.keystore.KeyProperties
import android.util.Base64
import org.json.JSONException
import org.json.JSONObject
import java.io.IOException
import java.security.GeneralSecurityException
import java.security.KeyStore
import java.time.Instant
import javax.crypto.Cipher
import javax.crypto.KeyGenerator
import javax.crypto.SecretKey
import javax.crypto.spec.GCMParameterSpec

/**
 * A pairing attempt whose request may have reached the gateway. Persisted before the request is
 * sent so a retry with the same code reuses [requestId]; only a hash of the code is kept.
 */
data class PendingPairing(
    val origin: String,
    val codeHash: String,
    val requestId: String,
    val createdAtMs: Long,
)

interface PairingCredentialStore {
    fun prepare()
    fun save(credentials: PairingCredentials)
    fun load(): PairingCredentials?
    fun loadPending(): PendingPairing?
    fun savePending(pending: PendingPairing)
    fun clearPending()

    /** Removes credentials, any pending pairing and the encryption key. */
    fun clear()
}

@SuppressLint("ApplySharedPref") // commit(): credentials must be durable before pairing reports success
class EncryptedPairingCredentialStore(context: Context) : PairingCredentialStore {
    private val preferences =
        context.applicationContext.getSharedPreferences(PREFERENCES_NAME, Context.MODE_PRIVATE)

    override fun prepare() {
        try {
            val payload = encrypt(byteArrayOf(1))
            val encoded = Base64.encodeToString(payload, Base64.NO_WRAP)
            if (!preferences.edit().putString(PREFLIGHT_KEY, encoded).commit() ||
                !preferences.edit().remove(PREFLIGHT_KEY).commit()
            ) {
                throw IllegalStateException("Secure credential storage is unavailable.")
            }
        } catch (error: GeneralSecurityException) {
            throw IllegalStateException("Secure credential storage is unavailable.", error)
        } catch (error: IOException) {
            throw IllegalStateException("Secure credential storage is unavailable.", error)
        } catch (error: SecurityException) {
            throw IllegalStateException("Secure credential storage is unavailable.", error)
        }
    }

    override fun save(credentials: PairingCredentials) {
        putEncrypted(CREDENTIALS_KEY, credentials.toJson())
    }

    override fun load(): PairingCredentials? =
        getDecrypted(CREDENTIALS_KEY)?.let(::parseCredentialsJson)

    override fun loadPending(): PendingPairing? = try {
        getDecrypted(PENDING_KEY)?.let(::parsePendingJson)
    } catch (_: IllegalStateException) {
        // An unreadable pending record only costs the retry optimisation; start a fresh attempt.
        null
    }

    override fun savePending(pending: PendingPairing) {
        putEncrypted(PENDING_KEY, pending.toJson())
    }

    override fun clearPending() {
        preferences.edit().remove(PENDING_KEY).commit()
    }

    override fun clear() {
        preferences.edit().clear().commit()
        try {
            KeyStore.getInstance(ANDROID_KEY_STORE).apply { load(null) }.deleteEntry(KEY_ALIAS)
        } catch (_: GeneralSecurityException) {
            // The ciphertext is already gone; a stale key protects nothing.
        } catch (_: IOException) {
        }
    }

    private fun putEncrypted(key: String, plaintext: String) {
        try {
            val encoded = Base64.encodeToString(encrypt(plaintext.toByteArray(Charsets.UTF_8)), Base64.NO_WRAP)
            if (!preferences.edit().putString(key, encoded).commit()) {
                throw IllegalStateException("Could not persist encrypted pairing credentials.")
            }
        } catch (error: GeneralSecurityException) {
            throw IllegalStateException("Could not persist encrypted pairing credentials.", error)
        } catch (error: IOException) {
            throw IllegalStateException("Could not persist encrypted pairing credentials.", error)
        } catch (error: SecurityException) {
            throw IllegalStateException("Could not persist encrypted pairing credentials.", error)
        }
    }

    private fun getDecrypted(key: String): String? {
        val encoded = preferences.getString(key, null) ?: return null
        return try {
            val payload = Base64.decode(encoded, Base64.NO_WRAP)
            if (payload.size <= GCM_IV_BYTES) {
                throw IllegalStateException("Stored pairing credentials are invalid.")
            }
            val cipher = Cipher.getInstance(TRANSFORMATION)
            cipher.init(
                Cipher.DECRYPT_MODE,
                getOrCreateKey(),
                GCMParameterSpec(GCM_TAG_BITS, payload.copyOfRange(0, GCM_IV_BYTES)),
            )
            cipher.updateAAD(ADDITIONAL_DATA)
            cipher.doFinal(payload.copyOfRange(GCM_IV_BYTES, payload.size)).toString(Charsets.UTF_8)
        } catch (_: Exception) {
            throw IllegalStateException("Stored pairing credentials could not be decrypted.")
        }
    }

    private fun getOrCreateKey(): SecretKey {
        val keyStore = KeyStore.getInstance(ANDROID_KEY_STORE).apply { load(null) }
        (keyStore.getKey(KEY_ALIAS, null) as? SecretKey)?.let { return it }

        val generator = KeyGenerator.getInstance(KeyProperties.KEY_ALGORITHM_AES, ANDROID_KEY_STORE)
        generator.init(
            KeyGenParameterSpec.Builder(
                KEY_ALIAS,
                KeyProperties.PURPOSE_ENCRYPT or KeyProperties.PURPOSE_DECRYPT,
            )
                .setBlockModes(KeyProperties.BLOCK_MODE_GCM)
                .setEncryptionPaddings(KeyProperties.ENCRYPTION_PADDING_NONE)
                .setRandomizedEncryptionRequired(true)
                .build(),
        )
        return generator.generateKey()
    }

    private fun encrypt(plaintext: ByteArray): ByteArray {
        val cipher = Cipher.getInstance(TRANSFORMATION)
        cipher.init(Cipher.ENCRYPT_MODE, getOrCreateKey())
        cipher.updateAAD(ADDITIONAL_DATA)
        return cipher.iv + cipher.doFinal(plaintext)
    }

    private companion object {
        const val ANDROID_KEY_STORE = "AndroidKeyStore"
        const val KEY_ALIAS = "handsetbridge.pairing.credentials.v1"
        const val PREFERENCES_NAME = "handsetbridge_pairing_credentials"
        const val CREDENTIALS_KEY = "encrypted"
        const val PENDING_KEY = "pending"
        const val PREFLIGHT_KEY = "preflight"
        const val TRANSFORMATION = "AES/GCM/NoPadding"
        const val GCM_IV_BYTES = 12
        const val GCM_TAG_BITS = 128
        val ADDITIONAL_DATA = "io.github.mrahmadt.handsetbridge/pairing/v1".toByteArray(Charsets.UTF_8)
    }
}

private fun PairingCredentials.toJson(): String = JSONObject()
    .put("device_id", deviceId)
    .put("device_token", deviceToken)
    .put("stream_id", streamId)
    .put("history_days", historyDays)
    .put("window_start", windowStart.toString())
    .put("origin", origin)
    .toString()

private fun parseCredentialsJson(json: String): PairingCredentials {
    try {
        val value = JSONObject(json)
        return PairingCredentials(
            deviceId = value.getString("device_id"),
            deviceToken = value.getString("device_token"),
            streamId = value.getString("stream_id"),
            historyDays = value.getInt("history_days"),
            windowStart = Instant.parse(value.getString("window_start")),
            origin = value.optString("origin", ""),
        )
    } catch (_: JSONException) {
        throw IllegalStateException("Stored pairing credentials are invalid.")
    }
}

private fun PendingPairing.toJson(): String = JSONObject()
    .put("origin", origin)
    .put("code_hash", codeHash)
    .put("request_id", requestId)
    .put("created_at_ms", createdAtMs)
    .toString()

private fun parsePendingJson(json: String): PendingPairing {
    try {
        val value = JSONObject(json)
        return PendingPairing(
            origin = value.getString("origin"),
            codeHash = value.getString("code_hash"),
            requestId = value.getString("request_id"),
            createdAtMs = value.getLong("created_at_ms"),
        )
    } catch (_: JSONException) {
        throw IllegalStateException("Stored pending pairing is invalid.")
    }
}
