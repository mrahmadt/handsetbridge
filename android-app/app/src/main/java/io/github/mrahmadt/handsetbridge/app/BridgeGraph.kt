package io.github.mrahmadt.handsetbridge.app

import android.content.Context
import android.content.Intent
import android.database.ContentObserver
import android.net.ConnectivityManager
import android.net.Network
import android.os.Build
import android.os.Handler
import android.os.Looper
import android.provider.ContactsContract
import android.provider.Telephony
import io.github.mrahmadt.handsetbridge.BuildConfig
import io.github.mrahmadt.handsetbridge.EncryptedPairingCredentialStore
import io.github.mrahmadt.handsetbridge.PairingClient
import io.github.mrahmadt.handsetbridge.PairingCredentialStore
import io.github.mrahmadt.handsetbridge.PairingWorkflow
import io.github.mrahmadt.handsetbridge.data.BridgeStore
import io.github.mrahmadt.handsetbridge.data.RoomBridgeStore
import io.github.mrahmadt.handsetbridge.edits.ContactEditExecutor
import io.github.mrahmadt.handsetbridge.edits.ContactEditor
import io.github.mrahmadt.handsetbridge.edits.ProviderContactEditor
import io.github.mrahmadt.handsetbridge.net.Backoff
import io.github.mrahmadt.handsetbridge.net.ConnectionCredentials
import io.github.mrahmadt.handsetbridge.net.ConnectionPhase
import io.github.mrahmadt.handsetbridge.net.ConnectionStatus
import io.github.mrahmadt.handsetbridge.net.ConnectionSupervisor
import io.github.mrahmadt.handsetbridge.net.OkHttpPhoneSocketFactory
import io.github.mrahmadt.handsetbridge.net.PhoneSession
import io.github.mrahmadt.handsetbridge.net.ServerClock
import io.github.mrahmadt.handsetbridge.net.SessionConfig
import io.github.mrahmadt.handsetbridge.net.StatusBoard
import io.github.mrahmadt.handsetbridge.net.SystemClock
import io.github.mrahmadt.handsetbridge.net.Tick
import io.github.mrahmadt.handsetbridge.send.AndroidSmsSender
import io.github.mrahmadt.handsetbridge.send.CommandExecutor
import io.github.mrahmadt.handsetbridge.send.CommandLedger
import io.github.mrahmadt.handsetbridge.send.FrameSink
import io.github.mrahmadt.handsetbridge.sync.AndroidSimInventory
import io.github.mrahmadt.handsetbridge.sync.ContactsStatusBoard
import io.github.mrahmadt.handsetbridge.sync.ContactsSync
import io.github.mrahmadt.handsetbridge.sync.Debouncer
import io.github.mrahmadt.handsetbridge.sync.MessageOutbox
import io.github.mrahmadt.handsetbridge.sync.ProviderContactsSource
import io.github.mrahmadt.handsetbridge.sync.ProviderSmsSource
import io.github.mrahmadt.handsetbridge.sync.SimInventory
import io.github.mrahmadt.handsetbridge.sync.SyncEngine
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancelAndJoin
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.drop
import kotlinx.coroutines.flow.map
import kotlinx.coroutines.flow.receiveAsFlow
import kotlinx.coroutines.launch
import java.util.UUID

/** Application-scoped object graph and engine lifecycle; created once per process. */
class BridgeGraph(private val context: Context) {
    val scope = CoroutineScope(SupervisorJob() + Dispatchers.Default)
    val credentialStore: PairingCredentialStore = EncryptedPairingCredentialStore(context)
    val settings = BridgeSettings(context.getSharedPreferences(BridgeSettings.PREFERENCES_NAME, Context.MODE_PRIVATE))
    val permissions = AndroidDevicePermissions(context)
    val status = StatusBoard()
    val contactsStatus = ContactsStatusBoard()
    val store: BridgeStore by lazy { RoomBridgeStore.open(context) }
    val pairingWorkflow = PairingWorkflow(PairingClient(), credentialStore)

    private val clock = SystemClock
    private val serverClock = ServerClock(clock)
    private val outbox = MessageOutbox()
    private val sims: SimInventory = AndroidSimInventory(context, permissions)
    private val syncEngine by lazy { SyncEngine(store, outbox, ProviderSmsSource(context.contentResolver, permissions), clock) }
    private val contactsSource = ProviderContactsSource(context.contentResolver, permissions)

    // A fresh process id marks every earlier attempt marker as "from a previous run".
    private val processId = UUID.randomUUID().toString()
    private val ledger = CommandLedger(outbox, processId)
    val executor: CommandExecutor by lazy {
        CommandExecutor(store, ledger, AndroidSmsSender(context), sims, settings, permissions, clock, serverClock)
    }
    val contactEditor: ContactEditor = ProviderContactEditor(context)
    private val editExecutor: ContactEditExecutor by lazy {
        ContactEditExecutor(store, contactEditor, settings, permissions, clock, serverClock, processId)
    }

    private val socketFactory = OkHttpPhoneSocketFactory()
    private val smsSignal = Channel<Unit>(Channel.CONFLATED)
    private var engineJob: Job? = null
    private var simHandle: AutoCloseable? = null
    private var networkCallback: ConnectivityManager.NetworkCallback? = null
    private var smsObserver: ContentObserver? = null
    private var contactsObserver: ContentObserver? = null
    private var contactsDebouncer: Debouncer? = null

    @Volatile
    private var supervisor: ConnectionSupervisor? = null

    val simInventory: SimInventory get() = sims
    val sync: SyncEngine get() = syncEngine

    /** Forwards a trigger to the live connection, if any. */
    fun signal(tick: Tick) {
        supervisor?.post(tick)
    }

    fun isPaired(): Boolean = try {
        credentialStore.load() != null
    } catch (_: IllegalStateException) {
        true
    }

    @Synchronized
    fun startEngine() {
        if (engineJob?.isActive == true) return
        val supervisor = ConnectionSupervisor(
            credentials = ::connectionCredentials,
            sockets = socketFactory,
            newSession = ::newSession,
            clock = clock,
            backoff = Backoff(),
            status = status,
        )
        this.supervisor = supervisor
        engineJob = scope.launch {
            launch {
                settings.values.map { Triple(it.allowRemoteSending, it.shareContacts, it.allowContactEdits) }
                    .distinctUntilChanged().drop(1)
                    .collect { (_, shareContacts, _) ->
                        if (shareContacts) ensureContactsObserver()
                        supervisor.post(Tick.SETTINGS_CHANGED)
                    }
            }
            launch {
                smsSignal.receiveAsFlow().collect {
                    delay(SMS_DEBOUNCE_MS)
                    supervisor.post(Tick.OBSERVER)
                }
            }
            supervisor.run()
        }
        registerObservers(supervisor)
    }

    suspend fun stopEngine() {
        val job = synchronized(this) {
            unregisterObservers()
            supervisor = null
            engineJob.also { engineJob = null }
        }
        job?.cancelAndJoin()
        status.set(ConnectionStatus(ConnectionPhase.STOPPED))
    }

    /** Wipes credentials, database and settings. Callers stop the service first. */
    suspend fun unpair() {
        stopEngine()
        store.wipe()
        settings.clear()
        contactsStatus.reset()
        credentialStore.clear()
        status.set(ConnectionStatus(ConnectionPhase.STOPPED))
    }

    private fun connectionCredentials(): ConnectionCredentials? {
        val creds = try {
            credentialStore.load()
        } catch (_: IllegalStateException) {
            status.set(ConnectionStatus(ConnectionPhase.RE_PAIR_REQUIRED, "Stored credentials are unreadable"))
            return null
        } ?: return null
        if (creds.origin.isBlank()) {
            status.set(ConnectionStatus(ConnectionPhase.RE_PAIR_REQUIRED, "Paired with an older app version"))
            return null
        }
        return ConnectionCredentials(creds.origin, creds.deviceToken, creds.streamId)
    }

    private fun newSession(creds: ConnectionCredentials, sink: FrameSink): PhoneSession {
        serverClock.reset()
        return PhoneSession(
            config = SessionConfig(creds.streamId, BuildConfig.VERSION_NAME, Build.VERSION.SDK_INT),
            store = store,
            outbox = outbox,
            sync = syncEngine,
            executor = executor,
            sims = sims,
            policy = settings,
            clock = clock,
            serverClock = serverClock,
            status = status,
            out = sink,
            contacts = ContactsSync(contactsSource, settings, contactsStatus, clock),
            edits = editExecutor,
        )
    }

    private fun registerObservers(supervisor: ConnectionSupervisor) {
        val observer = object : ContentObserver(Handler(Looper.getMainLooper())) {
            override fun onChange(selfChange: Boolean) {
                smsSignal.trySend(Unit)
            }
        }
        context.contentResolver.registerContentObserver(Telephony.Sms.CONTENT_URI, true, observer)
        smsObserver = observer

        ensureContactsObserver()

        val connectivity = context.getSystemService(ConnectivityManager::class.java)
        val callback = object : ConnectivityManager.NetworkCallback() {
            override fun onAvailable(network: Network) {
                supervisor.onNetworkAvailable()
            }
        }
        try {
            connectivity.registerDefaultNetworkCallback(callback)
            networkCallback = callback
        } catch (_: SecurityException) {
            networkCallback = null
        }
        simHandle = sims.observe { supervisor.post(Tick.SIMS_CHANGED) }
    }

    /**
     * Starts watching contacts for changes, unless already watching or the engine is stopped.
     * Registering needs the Contacts permission, which users usually grant after pairing, when
     * the engine is already running, so this is retried when sharing is turned on and when the
     * permission is granted.
     */
    @Synchronized
    fun ensureContactsObserver() {
        val supervisor = supervisor ?: return
        if (contactsObserver != null) return
        val debouncer = Debouncer(scope, CONTACTS_DEBOUNCE_MS) { supervisor.post(Tick.CONTACTS_CHANGED) }
        val contacts = object : ContentObserver(Handler(Looper.getMainLooper())) {
            override fun onChange(selfChange: Boolean) {
                if (settings.shareContacts()) debouncer.trigger()
            }
        }
        try {
            context.contentResolver.registerContentObserver(ContactsContract.Contacts.CONTENT_URI, true, contacts)
        } catch (_: SecurityException) {
            return
        }
        contactsObserver = contacts
        contactsDebouncer = debouncer
    }

    private fun unregisterObservers() {
        smsObserver?.let { context.contentResolver.unregisterContentObserver(it) }
        smsObserver = null
        contactsObserver?.let { context.contentResolver.unregisterContentObserver(it) }
        contactsObserver = null
        contactsDebouncer?.cancel()
        contactsDebouncer = null
        networkCallback?.let {
            try {
                context.getSystemService(ConnectivityManager::class.java).unregisterNetworkCallback(it)
            } catch (_: IllegalArgumentException) {
            }
        }
        networkCallback = null
        simHandle?.close()
        simHandle = null
    }

    fun startService() = BridgeService.start(context)

    fun stopService() = context.stopService(Intent(context, BridgeService::class.java))

    private companion object {
        const val SMS_DEBOUNCE_MS = 2_000L
        const val CONTACTS_DEBOUNCE_MS = 30_000L
    }
}
