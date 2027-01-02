package io.github.mrahmadt.handsetbridge.app

import android.content.SharedPreferences
import androidx.core.content.edit
import io.github.mrahmadt.handsetbridge.edits.ContactAccount
import io.github.mrahmadt.handsetbridge.edits.ContactEditPolicy
import io.github.mrahmadt.handsetbridge.edits.NewContactAccounts
import io.github.mrahmadt.handsetbridge.send.SendPolicy
import io.github.mrahmadt.handsetbridge.sync.ContactsPolicy
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow

data class BridgeSettingsValues(
    val allowRemoteSending: Boolean = false,
    val hourlyLimit: Int = BridgeSettings.DEFAULT_HOURLY_LIMIT,
    val paused: Boolean = false,
    val shareContacts: Boolean = false,
    val allowContactEdits: Boolean = false,
    /** The account the user picked for new contacts; null until they pick one. */
    val newContactAccount: ContactAccount? = null,
)

/**
 * User-controlled switches. Remote sending, contact sharing and contact edits are off until the user turns them on.
 * Changes are committed synchronously: a changed switch must be durable before the call returns.
 */
class BridgeSettings(private val preferences: SharedPreferences) : SendPolicy, ContactsPolicy, ContactEditPolicy {
    private val state = MutableStateFlow(read())
    val values: StateFlow<BridgeSettingsValues> = state

    override fun allowRemoteSending(): Boolean = state.value.allowRemoteSending
    override fun hourlyLimit(): Int = state.value.hourlyLimit
    override fun shareContacts(): Boolean = state.value.shareContacts
    override fun allowContactEdits(): Boolean = state.value.allowContactEdits
    override fun newContactAccount(): ContactAccount? = state.value.newContactAccount
    fun paused(): Boolean = state.value.paused

    fun setAllowRemoteSending(value: Boolean) {
        preferences.edit(commit = true) { putBoolean(KEY_ALLOW_SENDING, value) }
        state.value = read()
    }

    /** Turning sharing off also turns contact edits off, so they are never re-enabled without asking again. */
    fun setShareContacts(value: Boolean) {
        preferences.edit(commit = true) {
            putBoolean(KEY_SHARE_CONTACTS, value)
            if (!value) putBoolean(KEY_ALLOW_CONTACT_EDITS, false)
        }
        state.value = read()
    }

    fun setAllowContactEdits(value: Boolean) {
        preferences.edit(commit = true) { putBoolean(KEY_ALLOW_CONTACT_EDITS, value) }
        state.value = read()
    }

    fun setNewContactAccount(account: ContactAccount) {
        preferences.edit(commit = true) {
            putBoolean(KEY_NEW_CONTACT_ACCOUNT_CHOSEN, true)
            putBoolean(KEY_NEW_CONTACT_ACCOUNT_LOCAL, account.local)
            putString(KEY_NEW_CONTACT_ACCOUNT_TYPE, account.type)
            putString(KEY_NEW_CONTACT_ACCOUNT_NAME, account.name)
        }
        state.value = read()
    }

    fun setHourlyLimit(value: Int) {
        preferences.edit(commit = true) { putInt(KEY_HOURLY_LIMIT, value.coerceIn(MIN_HOURLY_LIMIT, MAX_HOURLY_LIMIT)) }
        state.value = read()
    }

    fun setPaused(value: Boolean) {
        preferences.edit(commit = true) { putBoolean(KEY_PAUSED, value) }
        state.value = read()
    }

    /** Whether the system permission dialog was ever shown, used to tell "denied" from "never asked". */
    fun wasRequested(permission: String): Boolean = preferences.getBoolean(KEY_REQUESTED_PREFIX + permission, false)

    fun markRequested(permission: String) {
        preferences.edit { putBoolean(KEY_REQUESTED_PREFIX + permission, true) }
    }

    fun clear() {
        preferences.edit(commit = true) { clear() }
        state.value = read()
    }

    private fun read() = BridgeSettingsValues(
        allowRemoteSending = preferences.getBoolean(KEY_ALLOW_SENDING, false),
        hourlyLimit = preferences.getInt(KEY_HOURLY_LIMIT, DEFAULT_HOURLY_LIMIT).coerceIn(MIN_HOURLY_LIMIT, MAX_HOURLY_LIMIT),
        paused = preferences.getBoolean(KEY_PAUSED, false),
        shareContacts = preferences.getBoolean(KEY_SHARE_CONTACTS, false),
        allowContactEdits = preferences.getBoolean(KEY_ALLOW_CONTACT_EDITS, false),
        newContactAccount = readNewContactAccount(),
    )

    private fun readNewContactAccount(): ContactAccount? {
        if (!preferences.getBoolean(KEY_NEW_CONTACT_ACCOUNT_CHOSEN, false)) return null
        if (preferences.getBoolean(KEY_NEW_CONTACT_ACCOUNT_LOCAL, false)) return NewContactAccounts.LOCAL
        val type = preferences.getString(KEY_NEW_CONTACT_ACCOUNT_TYPE, null) ?: return null
        val name = preferences.getString(KEY_NEW_CONTACT_ACCOUNT_NAME, null) ?: return null
        return ContactAccount(type, name, local = false)
    }

    companion object {
        const val DEFAULT_HOURLY_LIMIT = 30
        const val MIN_HOURLY_LIMIT = 1
        const val MAX_HOURLY_LIMIT = 200
        const val PREFERENCES_NAME = "handsetbridge_settings"
        private const val KEY_ALLOW_SENDING = "allow_remote_sending"
        private const val KEY_HOURLY_LIMIT = "hourly_limit"
        private const val KEY_PAUSED = "paused"
        private const val KEY_SHARE_CONTACTS = "share_contacts"
        private const val KEY_ALLOW_CONTACT_EDITS = "allow_contact_edits"
        private const val KEY_NEW_CONTACT_ACCOUNT_CHOSEN = "new_contact_account_chosen"
        private const val KEY_NEW_CONTACT_ACCOUNT_LOCAL = "new_contact_account_local"
        private const val KEY_NEW_CONTACT_ACCOUNT_TYPE = "new_contact_account_type"
        private const val KEY_NEW_CONTACT_ACCOUNT_NAME = "new_contact_account_name"
        private const val KEY_REQUESTED_PREFIX = "requested:"
    }
}
