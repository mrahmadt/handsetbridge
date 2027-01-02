package io.github.mrahmadt.handsetbridge.app

import android.annotation.SuppressLint
import android.content.SharedPreferences
import io.github.mrahmadt.handsetbridge.send.SendPolicy
import io.github.mrahmadt.handsetbridge.sync.ContactsPolicy
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow

data class BridgeSettingsValues(
    val allowRemoteSending: Boolean = false,
    val hourlyLimit: Int = BridgeSettings.DEFAULT_HOURLY_LIMIT,
    val paused: Boolean = false,
    val shareContacts: Boolean = false,
)

/** User-controlled switches. Remote sending and contact sharing are off until the user turns them on. */
@SuppressLint("ApplySharedPref") // commit(): a changed switch must be durable before the call returns
class BridgeSettings(private val preferences: SharedPreferences) : SendPolicy, ContactsPolicy {
    private val state = MutableStateFlow(read())
    val values: StateFlow<BridgeSettingsValues> = state

    override fun allowRemoteSending(): Boolean = state.value.allowRemoteSending
    override fun hourlyLimit(): Int = state.value.hourlyLimit
    override fun shareContacts(): Boolean = state.value.shareContacts
    fun paused(): Boolean = state.value.paused

    fun setAllowRemoteSending(value: Boolean) {
        preferences.edit().putBoolean(KEY_ALLOW_SENDING, value).commit()
        state.value = read()
    }

    fun setShareContacts(value: Boolean) {
        preferences.edit().putBoolean(KEY_SHARE_CONTACTS, value).commit()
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
        shareContacts = preferences.getBoolean(KEY_SHARE_CONTACTS, false),
    )

    companion object {
        const val DEFAULT_HOURLY_LIMIT = 30
        const val MIN_HOURLY_LIMIT = 1
        const val MAX_HOURLY_LIMIT = 200
        const val PREFERENCES_NAME = "handsetbridge_settings"
        private const val KEY_ALLOW_SENDING = "allow_remote_sending"
        private const val KEY_HOURLY_LIMIT = "hourly_limit"
        private const val KEY_PAUSED = "paused"
        private const val KEY_SHARE_CONTACTS = "share_contacts"
        private const val KEY_REQUESTED_PREFIX = "requested:"
    }
}
