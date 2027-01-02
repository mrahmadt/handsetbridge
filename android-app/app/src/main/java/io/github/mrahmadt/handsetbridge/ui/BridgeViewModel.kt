package io.github.mrahmadt.handsetbridge.ui

import android.Manifest
import android.app.Application
import android.content.pm.PackageManager
import android.os.Build
import androidx.compose.foundation.text.input.TextFieldState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.core.content.ContextCompat
import androidx.lifecycle.AndroidViewModel
import androidx.lifecycle.viewModelScope
import io.github.mrahmadt.handsetbridge.PairingCredentials
import io.github.mrahmadt.handsetbridge.PairingException
import io.github.mrahmadt.handsetbridge.PairingLink
import io.github.mrahmadt.handsetbridge.PairingRequest
import io.github.mrahmadt.handsetbridge.app.BridgeApp
import io.github.mrahmadt.handsetbridge.app.BridgeGraph
import io.github.mrahmadt.handsetbridge.app.BridgeSettingsValues
import io.github.mrahmadt.handsetbridge.edits.ContactAccount
import io.github.mrahmadt.handsetbridge.edits.ContactEditExecutor
import io.github.mrahmadt.handsetbridge.edits.NewContactAccounts
import io.github.mrahmadt.handsetbridge.net.ConnectionStatus
import io.github.mrahmadt.handsetbridge.net.LocalNetwork
import io.github.mrahmadt.handsetbridge.net.Tick
import io.github.mrahmadt.handsetbridge.protocol.SimInfo
import io.github.mrahmadt.handsetbridge.sync.ContactsStatus
import io.github.mrahmadt.handsetbridge.sync.MetaKeys
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.delay
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.SharingStarted
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.combine
import kotlinx.coroutines.flow.conflate
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.flowOn
import kotlinx.coroutines.flow.onStart
import kotlinx.coroutines.flow.receiveAsFlow
import kotlinx.coroutines.flow.stateIn
import kotlinx.coroutines.flow.transform
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import java.time.Instant

sealed interface AppScreen {
    data object Loading : AppScreen

    /** Stored credentials cannot be decrypted; pairing stays blocked until the user erases them. */
    data object Unreadable : AppScreen
    data object Pairing : AppScreen
    data class Paired(val gateway: String, val deviceSuffix: String, val windowStart: Instant, val historyDays: Int) : AppScreen
}

data class Grants(
    val readSms: Boolean = false,
    val sendSms: Boolean = false,
    val readPhoneState: Boolean = false,
    val notifications: Boolean = true,
    val batteryExempt: Boolean = false,
    val localNetwork: Boolean = true,
    val readContacts: Boolean = false,
    val writeContacts: Boolean = false,
)

data class DashboardState(
    val connection: ConnectionStatus = ConnectionStatus(),
    val settings: BridgeSettingsValues = BridgeSettingsValues(),
    val grants: Grants = Grants(),
    val contacts: ContactsStatus = ContactsStatus(),
    val sims: List<SimInfo> = emptyList(),
    val backfillDone: Boolean = false,
    val backfillTotal: Int = 0,
    val backfillUploaded: Int = 0,
    val lastSyncAtMs: Long? = null,
    val recent: List<SendActivity> = emptyList(),
    val contactEdits: List<ContactEditActivity> = emptyList(),
) {
    /** `edits_enabled` as the gateway is told it. */
    val editsEnabled: Boolean
        get() = settings.shareContacts && settings.allowContactEdits && grants.readContacts && grants.writeContacts
}

class BridgeViewModel(application: Application) : AndroidViewModel(application) {
    private val graph: BridgeGraph = (application as BridgeApp).graph

    private val screenState = MutableStateFlow<AppScreen>(AppScreen.Loading)
    val screen: StateFlow<AppScreen> = screenState

    var gatewayUrl by mutableStateOf("")
    val code = TextFieldState()
    var deviceName by mutableStateOf(Build.MODEL.orEmpty().ifBlank { "Android phone" })
    var historyDays by mutableStateOf("90")
    var pairing by mutableStateOf(false)
        private set
    var pairingError by mutableStateOf<String?>(null)
        private set

    private val eventChannel = Channel<String>(Channel.BUFFERED)
    val events = eventChannel.receiveAsFlow()

    private val refresh = MutableStateFlow(0)

    private val accountsState = MutableStateFlow<List<ContactAccount>>(listOf(NewContactAccounts.LOCAL))

    /** Accounts new contacts can be saved to; read from the provider when the app comes to the front. */
    val contactAccounts: StateFlow<List<ContactAccount>> = accountsState

    val dashboard: StateFlow<DashboardState> =
        combine(
            graph.status.status,
            graph.settings.values,
            graph.store.changes.onStart { emit(Unit) },
            refresh,
            graph.contactsStatus.status,
        ) { connection, settings, _, _, contacts -> Triple(connection, settings, contacts) }
            .conflate()
            .transform { (connection, settings, contacts) ->
                emit(loadDashboard(connection, settings, contacts))
                delay(DASHBOARD_THROTTLE_MS)
            }
            .flowOn(Dispatchers.IO)
            .stateIn(viewModelScope, SharingStarted.WhileSubscribed(5_000), DashboardState())

    init {
        viewModelScope.launch { loadScreen() }
    }

    private suspend fun loadScreen() {
        screenState.value = withContext(Dispatchers.IO) {
            try {
                graph.credentialStore.load()?.toScreen() ?: AppScreen.Pairing
            } catch (_: IllegalStateException) {
                AppScreen.Unreadable
            }
        }
        if (screenState.value is AppScreen.Paired) startIfAllowed()
    }

    private fun PairingCredentials.toScreen() =
        AppScreen.Paired(origin.ifBlank { "Unknown gateway" }, deviceId.takeLast(6), windowStart, historyDays)

    /** Called when the app comes to the foreground; the only moment Android lets us start a foreground service freely. */
    fun startIfAllowed() {
        if (screenState.value is AppScreen.Paired && !graph.settings.paused()) graph.startService()
        refreshState()
    }

    fun refreshState() {
        refresh.value += 1
        loadContactAccounts()
    }

    private fun loadContactAccounts() {
        viewModelScope.launch {
            val accounts = withContext(Dispatchers.IO) {
                if (!graph.permissions.canReadContacts()) return@withContext null
                try {
                    graph.contactEditor.writableAccounts()
                } catch (_: RuntimeException) {
                    null
                }
            }
            accountsState.value = accounts ?: listOf(NewContactAccounts.LOCAL)
        }
    }

    fun handleLink(link: PairingLink?) {
        viewModelScope.launch {
            val current = screenState.first { it !is AppScreen.Loading }
            if (current is AppScreen.Paired) {
                eventChannel.send("This phone is already paired. Unpair it first to use a new link.")
                return@launch
            }
            if (current is AppScreen.Unreadable) {
                eventChannel.send("Erase the unreadable pairing data first.")
                return@launch
            }
            if (link == null) {
                eventChannel.send("That is not a HandsetBridge pairing link.")
                return@launch
            }
            gatewayUrl = link.origin
            code.edit { replace(0, length, link.code) }
            pairingError = null
            eventChannel.send("Pairing details filled in. Check them, then tap Pair phone.")
        }
    }

    private fun localNetworkAllowed(): Boolean =
        Build.VERSION.SDK_INT < LocalNetwork.REQUIRED_FROM_SDK ||
            ContextCompat.checkSelfPermission(getApplication(), LocalNetwork.PERMISSION) == PackageManager.PERMISSION_GRANTED

    /** True when Android would block the connection to this gateway until local network access is allowed. */
    suspend fun needsLocalNetworkPermission(): Boolean {
        if (pairing || localNetworkAllowed()) return false
        val url = gatewayUrl
        return withContext(Dispatchers.IO) { LocalNetwork.gatewayIsLocal(url) }
    }

    fun onLocalNetworkDenied() {
        graph.settings.markRequested(LocalNetwork.PERMISSION)
        pairingError = "This gateway is on your local network, which Android blocks until you allow Nearby devices. " +
            "Tap Pair phone and choose Allow, or open Settings > Apps > HandsetBridge > Permissions > Nearby devices."
    }

    fun pair() {
        if (pairing) return
        val days = historyDays.toIntOrNull()
        if (days == null) {
            pairingError = "Enter the number of history days."
            return
        }
        val request = PairingRequest(gatewayUrl, code.text.toString(), deviceName, days)
        pairing = true
        pairingError = null
        viewModelScope.launch {
            try {
                val credentials = withContext(Dispatchers.IO) { graph.pairingWorkflow.pair(request) }
                code.edit { replace(0, length, "") }
                graph.settings.setPaused(false)
                screenState.value = credentials.toScreen()
                graph.startService()
            } catch (error: PairingException) {
                pairingError = error.message
            } catch (_: IllegalStateException) {
                pairingError =
                    "The gateway may have paired this phone, but its credential was not saved. Check the gateway before retrying."
            } finally {
                pairing = false
            }
        }
    }

    fun setAllowRemoteSending(value: Boolean) {
        graph.settings.setAllowRemoteSending(value)
    }

    fun setShareContacts(value: Boolean) {
        graph.settings.setShareContacts(value)
    }

    fun setAllowContactEdits(value: Boolean) {
        graph.settings.setAllowContactEdits(value)
    }

    /** The system dialog asked for WRITE_CONTACTS after the user switched contact edits on. */
    fun onAllowContactEditsPermission(granted: Boolean) {
        if (granted) {
            setAllowContactEdits(true)
        } else {
            eventChannel.trySend("Contact edits stay off: allow the Contacts permission to turn this on.")
        }
    }

    fun setNewContactAccount(account: ContactAccount) {
        graph.settings.setNewContactAccount(account)
    }

    /** The system dialog asked for READ_CONTACTS after the user switched sharing on. */
    fun onShareContactsPermission(granted: Boolean) {
        if (granted) {
            setShareContacts(true)
        } else {
            eventChannel.trySend("Contacts are not shared: allow the Contacts permission to turn this on.")
        }
    }

    fun setHourlyLimit(value: Int) {
        graph.settings.setHourlyLimit(value)
    }

    fun setPaused(paused: Boolean) {
        graph.settings.setPaused(paused)
        if (paused) {
            graph.stopService()
        } else {
            graph.startService()
        }
    }

    /** Stops the connection, then wipes credentials, local database and settings. */
    fun unpair() {
        viewModelScope.launch {
            withContext(Dispatchers.IO) { graph.unpair() }
            graph.stopService()
            gatewayUrl = ""
            code.edit { replace(0, length, "") }
            pairingError = null
            screenState.value = AppScreen.Pairing
        }
    }

    fun onPermissionResult(permission: String) {
        graph.settings.markRequested(permission)
        when (permission) {
            Manifest.permission.READ_SMS -> graph.signal(Tick.KICK)
            Manifest.permission.READ_PHONE_STATE -> graph.signal(Tick.SIMS_CHANGED)
            Manifest.permission.READ_CONTACTS -> {
                graph.ensureContactsObserver()
                graph.signal(Tick.KICK)
                loadContactAccounts()
            }
            Manifest.permission.WRITE_CONTACTS -> graph.signal(Tick.KICK)
        }
        refreshState()
    }

    fun wasRequested(permission: String): Boolean = graph.settings.wasRequested(permission)

    private suspend fun loadDashboard(
        connection: ConnectionStatus,
        settings: BridgeSettingsValues,
        contacts: ContactsStatus,
    ): DashboardState {
        val permissions = graph.permissions
        val grants = Grants(
            readSms = permissions.canReadSms(),
            sendSms = permissions.canSendSms(),
            readPhoneState = permissions.canReadPhoneState(),
            notifications = permissions.canPostNotifications(),
            batteryExempt = permissions.ignoresBatteryOptimizations(),
            localNetwork = localNetworkAllowed(),
            readContacts = permissions.canReadContacts(),
            writeContacts = permissions.canWriteContacts(),
        )
        val progress = graph.sync.progress()
        val (pendingRows, lastSync, recent) = graph.store.read {
            Triple(outboxCount(), getMeta(MetaKeys.LAST_COMPLETE_AT)?.toLongOrNull(), recentCommands(RECENT_LIMIT))
        }
        val edits = graph.store.read { recentContactEdits(ContactEditExecutor.KEEP_EDITS) }
        return DashboardState(
            connection = connection,
            settings = settings,
            grants = grants,
            contacts = contacts,
            sims = graph.simInventory.current(),
            backfillDone = progress.done,
            backfillTotal = progress.total,
            backfillUploaded = (progress.processed - pendingRows).coerceIn(0, progress.total.coerceAtLeast(0)),
            lastSyncAtMs = lastSync,
            recent = recent.map(::describeSend),
            contactEdits = edits.map(::describeContactEdit),
        )
    }

    private companion object {
        const val DASHBOARD_THROTTLE_MS = 400L
        const val RECENT_LIMIT = 15
    }
}
