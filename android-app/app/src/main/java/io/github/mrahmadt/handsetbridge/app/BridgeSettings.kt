package io.github.mrahmadt.handsetbridge.app

import android.annotation.SuppressLint
import android.content.SharedPreferences
import io.github.mrahmadt.handsetbridge.BuildConfig
import io.github.mrahmadt.handsetbridge.send.SendPolicy
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow

data class BridgeSettingsValues(
    val allowRemoteSending: Boolean = false,
    val hourlyLimit: Int = BridgeSettings.DEFAULT_HOURLY_LIMIT,
    val paused: Boolean = false,
    val whatsAppEnabled: Boolean = false,
    val allowWhatsAppSending: Boolean = false,
    val whatsAppHourlyLimit: Int = BridgeSettings.DEFAULT_WHATSAPP_HOURLY_LIMIT,
)

/** User-controlled switches. Remote sending is off until the user turns it on. */
@SuppressLint("ApplySharedPref") // commit(): a changed switch must be durable before the call returns
class BridgeSettings(private val preferences: SharedPreferences) : SendPolicy {
    private val state = MutableStateFlow(read())
    val values: StateFlow<BridgeSettingsValues> = state

    override fun allowRemoteSending(): Boolean = state.value.allowRemoteSending
    override fun hourlyLimit(): Int = state.value.hourlyLimit
    fun paused(): Boolean = state.value.paused
    override fun whatsAppEnabled(): Boolean = state.value.whatsAppEnabled
    override fun allowWhatsAppSending(): Boolean = state.value.whatsAppEnabled && state.value.allowWhatsAppSending
    override fun whatsAppHourlyLimit(): Int = state.value.whatsAppHourlyLimit

    fun setWhatsAppEnabled(value: Boolean) {
        val edit = preferences.edit().putBoolean(KEY_WA_ENABLED, value)
        // Turning WhatsApp off also withdraws sending, so switching it back on never silently re-arms sends.
        if (!value) edit.putBoolean(KEY_WA_SENDING, false)
        edit.commit()
        state.value = read()
    }

    fun setAllowWhatsAppSending(value: Boolean) {
        preferences.edit().putBoolean(KEY_WA_SENDING, value).commit()
        state.value = read()
    }

    fun setWhatsAppHourlyLimit(value: Int) {
        preferences.edit().putInt(KEY_WA_LIMIT, value.coerceIn(MIN_HOURLY_LIMIT, MAX_WHATSAPP_HOURLY_LIMIT)).commit()
        state.value = read()
    }

    fun setAllowRemoteSending(value: Boolean) {
        preferences.edit().putBoolean(KEY_ALLOW_SENDING, value).commit()
        state.value = read()
    }

    fun setHourlyLimit(value: Int) {
        preferences.edit().putInt(KEY_HOURLY_LIMIT, value.coerceIn(MIN_HOURLY_LIMIT, MAX_HOURLY_LIMIT)).commit()
        state.value = read()
    }

    fun setPaused(value: Boolean) {
        preferences.edit().putBoolean(KEY_PAUSED, value).commit()
        state.value = read()
    }

    /** Whether the system permission dialog was ever shown, used to tell "denied" from "never asked". */
    fun wasRequested(permission: String): Boolean = preferences.getBoolean(KEY_REQUESTED_PREFIX + permission, false)

    fun markRequested(permission: String) {
        preferences.edit().putBoolean(KEY_REQUESTED_PREFIX + permission, true).apply()
    }

    fun clear() {
        preferences.edit().clear().commit()
        state.value = read()
    }

    private fun read() = BridgeSettingsValues(
        allowRemoteSending = preferences.getBoolean(KEY_ALLOW_SENDING, false),
        hourlyLimit = preferences.getInt(KEY_HOURLY_LIMIT, DEFAULT_HOURLY_LIMIT).coerceIn(MIN_HOURLY_LIMIT, MAX_HOURLY_LIMIT),
        paused = preferences.getBoolean(KEY_PAUSED, false),
        whatsAppEnabled = BuildConfig.EXPERIMENTAL_WHATSAPP && preferences.getBoolean(KEY_WA_ENABLED, false),
        allowWhatsAppSending = BuildConfig.EXPERIMENTAL_WHATSAPP && preferences.getBoolean(KEY_WA_SENDING, false),
        whatsAppHourlyLimit = preferences.getInt(KEY_WA_LIMIT, DEFAULT_WHATSAPP_HOURLY_LIMIT)
            .coerceIn(MIN_HOURLY_LIMIT, MAX_WHATSAPP_HOURLY_LIMIT),
    )

    companion object {
        const val DEFAULT_HOURLY_LIMIT = 30
        const val MIN_HOURLY_LIMIT = 1
        const val MAX_HOURLY_LIMIT = 200
        const val DEFAULT_WHATSAPP_HOURLY_LIMIT = 20
        const val MAX_WHATSAPP_HOURLY_LIMIT = 100
        const val PREFERENCES_NAME = "handsetbridge_settings"
        private const val KEY_ALLOW_SENDING = "allow_remote_sending"
        private const val KEY_HOURLY_LIMIT = "hourly_limit"
        private const val KEY_PAUSED = "paused"
        private const val KEY_WA_ENABLED = "whatsapp_enabled"
        private const val KEY_WA_SENDING = "whatsapp_sending"
        private const val KEY_WA_LIMIT = "whatsapp_hourly_limit"
        private const val KEY_REQUESTED_PREFIX = "requested:"
    }
}
