package io.github.mrahmadt.handsetbridge.ui

import android.Manifest
import android.annotation.SuppressLint
import android.content.ActivityNotFoundException
import android.content.Intent
import android.net.Uri
import android.os.Build
import android.provider.Settings
import android.text.format.DateUtils
import androidx.activity.compose.LocalActivity
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.selection.selectable
import androidx.compose.foundation.selection.selectableGroup
import androidx.compose.foundation.selection.toggleable
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.FilledTonalButton
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.LinearProgressIndicator
import androidx.compose.material3.ListItem
import androidx.compose.material3.ListItemDefaults
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.RadioButton
import androidx.compose.material3.Slider
import androidx.compose.material3.Surface
import androidx.compose.material3.Switch
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableFloatStateOf
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.produceState
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.painterResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.heading
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.stateDescription
import androidx.compose.ui.unit.dp
import androidx.core.app.ActivityCompat
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import io.github.mrahmadt.handsetbridge.R
import io.github.mrahmadt.handsetbridge.app.BridgeSettings
import io.github.mrahmadt.handsetbridge.edits.ContactAccount
import io.github.mrahmadt.handsetbridge.edits.NewContactAccounts
import io.github.mrahmadt.handsetbridge.net.ConnectionPhase
import io.github.mrahmadt.handsetbridge.net.LocalNetwork
import io.github.mrahmadt.handsetbridge.sync.GatewayContacts
import kotlinx.coroutines.delay
import kotlin.math.roundToInt

private enum class Need { RUNTIME, BATTERY }

private const val BATTERY_KEY = "battery_exemption"

// Android 15+ blocks SMS permissions for apps installed from a downloaded file until the owner allows them.
private fun restrictedHint(spec: PermissionSpec): String =
    if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.VANILLA_ICE_CREAM &&
        spec.permission in setOf(Manifest.permission.READ_SMS, Manifest.permission.SEND_SMS)
    ) {
        "\n\nIf Android said access was denied, first tap ⋮ in App info and choose Allow restricted " +
            "settings, then allow SMS under Permissions."
    } else {
        ""
    }

private data class PermissionSpec(
    val permission: String,
    val need: Need,
    val title: String,
    val purpose: String,
    val rationale: String,
    val granted: Boolean,
)

@Composable
fun DashboardScreen(viewModel: BridgeViewModel, paired: AppScreen.Paired, modifier: Modifier = Modifier) {
    val state by viewModel.dashboard.collectAsStateWithLifecycle()
    val accounts by viewModel.contactAccounts.collectAsStateWithLifecycle()
    val newContactAccount = NewContactAccounts.choose(accounts, state.settings.newContactAccount)
    val context = LocalContext.current
    val activity = LocalActivity.current

    var rationale by remember { mutableStateOf<PermissionSpec?>(null) }
    var pendingPermission by remember { mutableStateOf<String?>(null) }
    var permissionEpoch by remember { mutableIntStateOf(0) }
    var confirmUnpair by remember { mutableStateOf(false) }
    var confirmSending by remember { mutableStateOf(false) }
    var confirmContacts by remember { mutableStateOf(false) }
    var pendingShareContacts by rememberSaveable { mutableStateOf(false) }
    var confirmEdits by remember { mutableStateOf(false) }
    var pendingAllowEdits by rememberSaveable { mutableStateOf(false) }
    var pickAccount by remember { mutableStateOf(false) }

    val launcher = rememberLauncherForActivityResult(ActivityResultContracts.RequestPermission()) { granted ->
        if (pendingShareContacts) {
            pendingShareContacts = false
            viewModel.onPermissionResult(Manifest.permission.READ_CONTACTS)
            viewModel.onShareContactsPermission(granted)
        } else if (pendingAllowEdits) {
            pendingAllowEdits = false
            viewModel.onPermissionResult(Manifest.permission.WRITE_CONTACTS)
            viewModel.onAllowContactEditsPermission(granted)
        } else {
            pendingPermission?.let(viewModel::onPermissionResult)
        }
        permissionEpoch += 1
    }

    val specs = remember(state.grants) { permissionSpecs(state.grants) }
    val contactsSpec = specs.first { it.permission == Manifest.permission.READ_CONTACTS }
    val editsSpec = specs.first { it.permission == Manifest.permission.WRITE_CONTACTS }

    LaunchedEffect(Unit) {
        // Android hides the foreground-service notification until this is granted, so ask once up front.
        val notifications = notificationSpec(state.grants)
        if (notifications != null && !notifications.granted && !viewModel.wasRequested(notifications.permission)) {
            rationale = notifications
        }
    }

    fun permanentlyDenied(spec: PermissionSpec): Boolean {
        // Reads permissionEpoch so a fresh answer from the system dialog is re-evaluated.
        permissionEpoch
        return spec.need == Need.RUNTIME && !spec.granted && viewModel.wasRequested(spec.permission) &&
            activity != null && !ActivityCompat.shouldShowRequestPermissionRationale(activity, spec.permission)
    }

    fun proceed(spec: PermissionSpec) {
        when {
            spec.need == Need.BATTERY -> requestBatteryExemption(context)
            permanentlyDenied(spec) -> context.startActivity(
                Intent(Settings.ACTION_APPLICATION_DETAILS_SETTINGS, Uri.fromParts("package", context.packageName, null)),
            )
            else -> {
                pendingPermission = spec.permission
                launcher.launch(spec.permission)
            }
        }
    }

    Box(modifier, contentAlignment = Alignment.TopCenter) {
        Column(
            modifier = Modifier
                .widthIn(max = 640.dp)
                .fillMaxSize()
                .verticalScroll(rememberScrollState())
                .padding(horizontal = 16.dp, vertical = 8.dp),
        ) {
            StatusBand(paired, state)

            SectionHeader("Permissions")
            specs.forEach { spec ->
                ListItem(
                    headlineContent = { Text(spec.title) },
                    supportingContent = { Text(spec.purpose) },
                    trailingContent = {
                        if (spec.granted) {
                            Text("Allowed", color = MaterialTheme.colorScheme.onSurfaceVariant)
                        } else {
                            FilledTonalButton(onClick = { rationale = spec }) {
                                Text(if (permanentlyDenied(spec)) "Open settings" else "Allow")
                            }
                        }
                    },
                    colors = transparentItem(),
                )
            }

            SectionHeader("Messages")
            MessagesSection(state)

            SectionHeader("SIM cards")
            SimSection(state)

            SectionHeader("Remote sending")
            SendingSection(
                state = state,
                onToggle = { enable -> if (enable) confirmSending = true else viewModel.setAllowRemoteSending(false) },
                onLimit = viewModel::setHourlyLimit,
            )

            SectionHeader("Contacts")
            ContactsSection(
                state = state,
                newContactAccount = newContactAccount,
                onToggle = { enable -> if (enable) confirmContacts = true else viewModel.setShareContacts(false) },
                onToggleEdits = { enable -> if (enable) confirmEdits = true else viewModel.setAllowContactEdits(false) },
                onPickAccount = {
                    viewModel.refreshState()
                    pickAccount = true
                },
            )

            if (state.settings.allowContactEdits || state.contactEdits.isNotEmpty()) {
                SectionHeader("Recent contact edits")
                RecentContactEdits(state)
            }

            SectionHeader("Recent sends")
            RecentSends(state)

            SectionHeader("Control")
            Column(Modifier.padding(horizontal = 16.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
                if (state.settings.paused) {
                    Button(onClick = { viewModel.setPaused(false) }, modifier = Modifier.fillMaxWidth()) { Text("Resume") }
                    Text(
                        "Paused: nothing syncs or sends until you resume.",
                        style = MaterialTheme.typography.bodyMedium,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                } else {
                    OutlinedButton(onClick = { viewModel.setPaused(true) }, modifier = Modifier.fillMaxWidth()) {
                        Icon(painterResource(R.drawable.ic_pause), contentDescription = null, modifier = Modifier.size(18.dp))
                        Spacer(Modifier.size(8.dp))
                        Text("Pause everything")
                    }
                    Text(
                        "Closes the connection and stops the service. Sends already handed to the carrier still finish.",
                        style = MaterialTheme.typography.bodyMedium,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                }
                TextButton(
                    onClick = { confirmUnpair = true },
                    modifier = Modifier.fillMaxWidth(),
                ) {
                    Text("Unpair this phone", color = MaterialTheme.colorScheme.error)
                }
            }
            Box(Modifier.size(24.dp))
        }
    }

    rationale?.let { spec ->
        AlertDialog(
            onDismissRequest = { rationale = null },
            icon = { Icon(painterResource(R.drawable.ic_access), contentDescription = null) },
            title = { Text(spec.title) },
            text = { Text(if (permanentlyDenied(spec)) spec.rationale + restrictedHint(spec) else spec.rationale) },
            confirmButton = {
                TextButton(onClick = {
                    rationale = null
                    proceed(spec)
                }) { Text(if (permanentlyDenied(spec)) "Open settings" else "Continue") }
            },
            dismissButton = { TextButton(onClick = { rationale = null }) { Text("Not now") } },
        )
    }

    if (confirmSending) {
        AlertDialog(
            onDismissRequest = { confirmSending = false },
            title = { Text("Allow remote sending?") },
            text = {
                Text(
                    "Your gateway will be able to send text messages from this phone. Each message can cost money on " +
                        "your plan, and long messages are billed per part. Sending stays limited to " +
                        "${state.settings.hourlyLimit} per hour. You can turn this off at any time.",
                )
            },
            confirmButton = {
                TextButton(onClick = {
                    confirmSending = false
                    viewModel.setAllowRemoteSending(true)
                }) { Text("Allow sending") }
            },
            dismissButton = { TextButton(onClick = { confirmSending = false }) { Text("Cancel") } },
        )
    }

    if (confirmContacts) {
        AlertDialog(
            onDismissRequest = { confirmContacts = false },
            title = { Text("Share contacts with your gateway?") },
            text = {
                Text(
                    "HandsetBridge will upload the names, phone numbers, emails and organizations in your contacts " +
                        "and keep them up to date. Notes, photos and addresses are never sent. Sharing alone never " +
                        "changes your contacts on this phone. Turn this off at any time to remove the copy from your gateway.",
                )
            },
            confirmButton = {
                TextButton(onClick = {
                    confirmContacts = false
                    val spec = contactsSpec
                    when {
                        state.grants.readContacts -> viewModel.setShareContacts(true)
                        permanentlyDenied(spec) -> rationale = spec
                        else -> {
                            pendingShareContacts = true
                            proceed(spec)
                        }
                    }
                }) { Text("Share contacts") }
            },
            dismissButton = { TextButton(onClick = { confirmContacts = false }) { Text("Cancel") } },
        )
    }

    if (confirmEdits) {
        AlertDialog(
            onDismissRequest = { confirmEdits = false },
            title = { Text("Allow contact edits?") },
            text = {
                Text(
                    "Apps you allowed on your gateway will be able to change names, phone numbers and emails in your " +
                        "contacts and add new contacts. Changes are made right away, without asking each time. " +
                        "Contacts are never deleted. Every edit is listed here, and you can turn this off at any time.",
                )
            },
            confirmButton = {
                TextButton(onClick = {
                    confirmEdits = false
                    val spec = editsSpec
                    when {
                        state.grants.writeContacts -> viewModel.setAllowContactEdits(true)
                        permanentlyDenied(spec) -> rationale = spec
                        else -> {
                            pendingAllowEdits = true
                            proceed(spec)
                        }
                    }
                }) { Text("Allow edits") }
            },
            dismissButton = { TextButton(onClick = { confirmEdits = false }) { Text("Cancel") } },
        )
    }

    if (pickAccount) {
        AlertDialog(
            onDismissRequest = { pickAccount = false },
            title = { Text("Save new contacts to") },
            text = {
                Column(Modifier.selectableGroup()) {
                    accounts.forEach { account ->
                        val selected = account == newContactAccount
                        ListItem(
                            leadingContent = { RadioButton(selected = selected, onClick = null) },
                            headlineContent = { Text(accountLabel(account)) },
                            supportingContent = accountHint(account)?.let { hint -> { Text(hint) } },
                            colors = transparentItem(),
                            modifier = Modifier.selectable(selected = selected, role = Role.RadioButton) {
                                pickAccount = false
                                viewModel.setNewContactAccount(account)
                            },
                        )
                    }
                }
            },
            confirmButton = { TextButton(onClick = { pickAccount = false }) { Text("Close") } },
        )
    }

    if (confirmUnpair) {
        AlertDialog(
            onDismissRequest = { confirmUnpair = false },
            title = { Text("Unpair this phone?") },
            text = {
                Text(
                    "This disconnects from the gateway and erases the saved pairing and all local sync data from " +
                        "this phone. Messages on the phone and on the gateway are not deleted. You will need a new " +
                        "pairing code to connect again." +
                        if (state.settings.shareContacts) {
                            " Contacts already shared stay on the gateway; turn off Share contacts first to remove them."
                        } else {
                            ""
                        },
                )
            },
            confirmButton = {
                TextButton(onClick = {
                    confirmUnpair = false
                    viewModel.unpair()
                }) { Text("Unpair", color = MaterialTheme.colorScheme.error) }
            },
            dismissButton = { TextButton(onClick = { confirmUnpair = false }) { Text("Cancel") } },
        )
    }
}

@SuppressLint("InlinedApi") // the spec list only contains the permission on API 33+
private fun notificationSpec(grants: Grants): PermissionSpec? =
    permissionSpecs(grants).firstOrNull { it.permission == Manifest.permission.POST_NOTIFICATIONS }

private fun permissionSpecs(grants: Grants): List<PermissionSpec> = buildList {
    add(
        PermissionSpec(
            Manifest.permission.READ_SMS, Need.RUNTIME, "Read messages",
            "Uploads your SMS history and new messages to your gateway.",
            "HandsetBridge reads the text messages already on this phone, within the history window you chose, and " +
                "uploads them to your gateway. It never changes or deletes messages, and your SMS app stays the default.",
            grants.readSms,
        ),
    )
    add(
        PermissionSpec(
            Manifest.permission.READ_PHONE_STATE, Need.RUNTIME, "SIM cards",
            "Lets you pick which SIM the gateway uses.",
            "HandsetBridge lists your active SIM slots so the gateway can name them and use the right one. It does " +
                "not read phone numbers or SIM serial numbers.",
            grants.readPhoneState,
        ),
    )
    add(
        PermissionSpec(
            Manifest.permission.SEND_SMS, Need.RUNTIME, "Send messages",
            "Needed only when remote sending is on.",
            "This lets HandsetBridge send the text messages your gateway dispatches. It is used only while Remote " +
                "sending is switched on, and sending can cost money on your plan.",
            grants.sendSms,
        ),
    )
    add(
        PermissionSpec(
            Manifest.permission.READ_CONTACTS, Need.RUNTIME, "Contacts",
            "Needed only when Share contacts is on.",
            "This lets HandsetBridge read the names, phone numbers, emails and organizations in your contacts so it " +
                "can share them with your gateway. It is used only while Share contacts is switched on. Reading " +
                "never changes your contacts, and notes, photos and addresses are never read.",
            grants.readContacts,
        ),
    )
    add(
        PermissionSpec(
            Manifest.permission.WRITE_CONTACTS, Need.RUNTIME, "Change contacts",
            "Needed only when Allow contact edits is on.",
            "This lets HandsetBridge make the contact changes that apps on your gateway ask for: names, phone " +
                "numbers, emails and new contacts. It is used only while Allow contact edits is switched on, every " +
                "edit is listed in the app, and contacts are never deleted.",
            grants.writeContacts,
        ),
    )
    if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
        add(
            PermissionSpec(
                Manifest.permission.POST_NOTIFICATIONS, Need.RUNTIME, "Status notification",
                "Shows whether the connection is up.",
                "Android requires a notification while HandsetBridge keeps its connection open. Without this " +
                    "permission it still runs, but you cannot see its status.",
                grants.notifications,
            ),
        )
    }
    if (Build.VERSION.SDK_INT >= LocalNetwork.REQUIRED_FROM_SDK) {
        add(
            PermissionSpec(
                LocalNetwork.PERMISSION, Need.RUNTIME, "Local network",
                "Needed only if your gateway is on your home or office network.",
                "Android blocks connections to your local network unless you allow Nearby devices. HandsetBridge " +
                    "uses this only to reach your own gateway when it has a local address.",
                grants.localNetwork,
            ),
        )
    }
    add(
        PermissionSpec(
            BATTERY_KEY, Need.BATTERY, "Run in the background",
            "Stops Android from pausing the connection.",
            "Battery optimization can suspend the connection while the screen is off, which delays syncing and " +
                "sends. Exempting HandsetBridge keeps it reachable. Android will ask you to confirm.",
            grants.batteryExempt,
        ),
    )
}

@SuppressLint("BatteryLife") // sideloaded, owner-operated app; the exemption is the user's explicit choice
private fun requestBatteryExemption(context: android.content.Context) {
    val request = Intent(Settings.ACTION_REQUEST_IGNORE_BATTERY_OPTIMIZATIONS, Uri.parse("package:${context.packageName}"))
    try {
        context.startActivity(request)
    } catch (_: ActivityNotFoundException) {
        try {
            context.startActivity(Intent(Settings.ACTION_IGNORE_BATTERY_OPTIMIZATION_SETTINGS))
        } catch (_: ActivityNotFoundException) {
        }
    }
}

@Composable
private fun transparentItem() = ListItemDefaults.colors(containerColor = Color.Transparent)

@Composable
private fun SectionHeader(text: String) {
    Text(
        text,
        style = MaterialTheme.typography.titleMedium,
        modifier = Modifier
            .padding(start = 16.dp, end = 16.dp, top = 28.dp, bottom = 4.dp)
            .semantics { heading() },
    )
}

@Composable
private fun StatusBand(paired: AppScreen.Paired, state: DashboardState) {
    val connection = state.connection
    val paused = state.settings.paused
    val nowMs by produceState(System.currentTimeMillis(), connection.retryAtMs) {
        while (connection.phase == ConnectionPhase.WAITING_TO_RETRY) {
            value = System.currentTimeMillis()
            delay(1_000)
        }
    }
    val headline: String
    val detail: String
    val container: Color
    val onContainer: Color
    val scheme = MaterialTheme.colorScheme
    when {
        paused -> {
            headline = "Paused"
            detail = "Not connected. Nothing syncs or sends until you resume."
            container = scheme.secondaryContainer
            onContainer = scheme.onSecondaryContainer
        }
        connection.phase == ConnectionPhase.ONLINE -> {
            headline = "Connected"
            detail = if (connection.syncComplete) "Messages are up to date." else "Syncing messages."
            container = scheme.primaryContainer
            onContainer = scheme.onPrimaryContainer
        }
        connection.phase == ConnectionPhase.WAITING_TO_RETRY -> {
            headline = "Offline"
            val wait = connection.retryAtMs?.let { ((it - nowMs) / 1000).coerceAtLeast(0) }
            detail = buildString {
                append(if (wait != null) "Retrying in $wait s." else "Retrying soon.")
                connection.detail?.let { append(' ').append(it) }
            }
            container = scheme.surfaceContainerHigh
            onContainer = scheme.onSurface
        }
        connection.phase == ConnectionPhase.RE_PAIR_REQUIRED -> {
            headline = "Re-pair required"
            detail = (connection.detail?.let { "$it. " } ?: "") +
                "The gateway no longer accepts this phone. Unpair below, then pair again with a new code."
            container = scheme.errorContainer
            onContainer = scheme.onErrorContainer
        }
        else -> {
            headline = "Connecting"
            detail = "Reaching your gateway."
            container = scheme.surfaceContainerHigh
            onContainer = scheme.onSurface
        }
    }
    Surface(
        color = container,
        contentColor = onContainer,
        shape = RoundedCornerShape(16.dp),
        modifier = Modifier
            .fillMaxWidth()
            .semantics(mergeDescendants = true) { stateDescription = headline },
    ) {
        Row(Modifier.padding(16.dp), verticalAlignment = Alignment.Top, horizontalArrangement = Arrangement.spacedBy(12.dp)) {
            Box(
                Modifier
                    .padding(top = 8.dp)
                    .size(10.dp)
                    .background(onContainer, CircleShape),
            )
            Column(verticalArrangement = Arrangement.spacedBy(2.dp)) {
                Text(headline, style = MaterialTheme.typography.titleLarge)
                Text(detail, style = MaterialTheme.typography.bodyMedium)
                Text(
                    "${paired.gateway} · device …${paired.deviceSuffix}",
                    style = MaterialTheme.typography.bodySmall,
                )
            }
        }
    }
}

@Composable
private fun MessagesSection(state: DashboardState) {
    val lastSync = state.lastSyncAtMs?.let {
        "Last full sync " + DateUtils.getRelativeTimeSpanString(it, System.currentTimeMillis(), DateUtils.MINUTE_IN_MILLIS)
    } ?: "Not fully synced yet."
    ListItem(
        leadingContent = { Icon(painterResource(R.drawable.ic_sync), contentDescription = null) },
        headlineContent = { Text("Sync") },
        supportingContent = { Text(lastSync) },
        colors = transparentItem(),
    )
    val history: String
    var fraction: Float? = null
    when {
        state.backfillDone -> history = "History uploaded."
        !state.grants.readSms -> history = "Allow reading messages to start uploading history."
        state.backfillTotal <= 0 -> history = "Waiting for the gateway to start the upload."
        else -> {
            history = "Uploaded %,d of %,d messages".format(state.backfillUploaded, state.backfillTotal)
            fraction = state.backfillUploaded.toFloat() / state.backfillTotal
        }
    }
    ListItem(
        headlineContent = { Text("History") },
        supportingContent = {
            Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                Text(history)
                fraction?.let {
                    LinearProgressIndicator(
                        progress = { it },
                        modifier = Modifier
                            .fillMaxWidth()
                            .semantics { contentDescription = "History upload progress" },
                    )
                }
            }
        },
        colors = transparentItem(),
    )
}

@Composable
private fun SimSection(state: DashboardState) {
    if (state.sims.isEmpty()) {
        ListItem(
            leadingContent = { Icon(painterResource(R.drawable.ic_sim), contentDescription = null) },
            headlineContent = {
                Text(if (state.grants.readPhoneState) "No active SIM found" else "SIM cards unavailable")
            },
            supportingContent = {
                if (!state.grants.readPhoneState) Text("Allow SIM access above so the gateway can list them.")
            },
            colors = transparentItem(),
        )
    } else {
        state.sims.sortedBy { it.slot }.forEach { sim ->
            ListItem(
                leadingContent = { Icon(painterResource(R.drawable.ic_sim), contentDescription = null) },
                headlineContent = { Text(sim.displayName.ifBlank { "SIM ${sim.slot + 1}" }) },
                supportingContent = { Text("Slot ${sim.slot + 1}" + if (sim.carrier.isNotBlank()) " · ${sim.carrier}" else "") },
                colors = transparentItem(),
            )
        }
    }
}

@Composable
private fun SendingSection(state: DashboardState, onToggle: (Boolean) -> Unit, onLimit: (Int) -> Unit) {
    val enabled = state.settings.allowRemoteSending
    Surface(
        color = MaterialTheme.colorScheme.errorContainer,
        contentColor = MaterialTheme.colorScheme.onErrorContainer,
        shape = RoundedCornerShape(12.dp),
        modifier = Modifier
            .fillMaxWidth()
            .padding(horizontal = 16.dp, vertical = 4.dp),
    ) {
        Text(
            "Texts sent through the gateway can cost money, and long messages are billed per part. " +
                "Leave this off unless you trust the gateway and your plan covers it.",
            style = MaterialTheme.typography.bodyMedium,
            modifier = Modifier.padding(12.dp),
        )
    }
    ListItem(
        headlineContent = { Text("Allow remote sending") },
        supportingContent = {
            Text(
                when {
                    !enabled -> "Off. The gateway cannot send from this phone."
                    !state.grants.sendSms -> "On, but the send permission is missing, so sends will fail."
                    else -> "On. The gateway can send texts from this phone."
                },
            )
        },
        trailingContent = { Switch(checked = enabled, onCheckedChange = null) },
        colors = transparentItem(),
        modifier = Modifier.toggleable(value = enabled, role = Role.Switch, onValueChange = onToggle),
    )
    var slider by remember(state.settings.hourlyLimit) { mutableFloatStateOf(state.settings.hourlyLimit.toFloat()) }
    val shown = slider.roundToInt()
    ListItem(
        headlineContent = { Text("Hourly limit") },
        supportingContent = {
            Column {
                Text("At most $shown ${if (shown == 1) "text" else "texts"} per hour, counted on this phone.")
                Slider(
                    value = slider,
                    onValueChange = { slider = it },
                    onValueChangeFinished = { onLimit(slider.roundToInt()) },
                    valueRange = BridgeSettings.MIN_HOURLY_LIMIT.toFloat()..BridgeSettings.MAX_HOURLY_LIMIT.toFloat(),
                    modifier = Modifier.semantics { stateDescription = "$shown per hour" },
                )
            }
        },
        colors = transparentItem(),
    )
}

@Composable
private fun ContactsSection(
    state: DashboardState,
    newContactAccount: ContactAccount,
    onToggle: (Boolean) -> Unit,
    onToggleEdits: (Boolean) -> Unit,
    onPickAccount: () -> Unit,
) {
    val enabled = state.settings.shareContacts
    Surface(
        color = MaterialTheme.colorScheme.secondaryContainer,
        contentColor = MaterialTheme.colorScheme.onSecondaryContainer,
        shape = RoundedCornerShape(12.dp),
        modifier = Modifier
            .fillMaxWidth()
            .padding(horizontal = 16.dp, vertical = 4.dp),
    ) {
        Text(
            "Shares names, phone numbers, emails and organizations so your gateway can show who a number belongs " +
                "to. Notes, photos and addresses are never shared. Apps connected to your gateway see them only if " +
                "you grant them the Contacts permission in the portal. Your contacts change only if you also turn " +
                "on Allow contact edits. Turning sharing off removes the copy from your gateway.",
            style = MaterialTheme.typography.bodyMedium,
            modifier = Modifier.padding(12.dp),
        )
    }
    ListItem(
        headlineContent = { Text("Share contacts with your gateway") },
        supportingContent = { Text(contactsStatusLine(state)) },
        trailingContent = { Switch(checked = enabled, onCheckedChange = null) },
        colors = transparentItem(),
        modifier = Modifier.toggleable(value = enabled, role = Role.Switch, onValueChange = onToggle),
    )
    val edits = enabled && state.settings.allowContactEdits
    ListItem(
        headlineContent = { Text("Allow contact edits") },
        supportingContent = { Text(editsStatusLine(state)) },
        trailingContent = { Switch(checked = edits, onCheckedChange = null, enabled = enabled) },
        colors = transparentItem(),
        modifier = Modifier.toggleable(value = edits, enabled = enabled, role = Role.Switch, onValueChange = onToggleEdits),
    )
    if (edits) {
        ListItem(
            headlineContent = { Text("New contacts are saved to") },
            supportingContent = { Text(accountLabel(newContactAccount)) },
            trailingContent = { TextButton(onClick = onPickAccount) { Text("Change") } },
            colors = transparentItem(),
        )
    }
}

private fun editsStatusLine(state: DashboardState): String = when {
    !state.settings.shareContacts -> "Off. Turn on Share contacts first."
    !state.settings.allowContactEdits -> "Off. Apps cannot change your contacts."
    !state.grants.readContacts || !state.grants.writeContacts ->
        "Permission needed. Allow Contacts and Change contacts under Permissions above, or edits stay off."
    state.connection.phase != ConnectionPhase.ONLINE -> "On. Edits arrive when the phone is connected."
    state.contacts.gateway != GatewayContacts.UNKNOWN && !state.contacts.editsSupported ->
        "Gateway update needed. Your gateway does not support contact edits yet."
    else -> "On. Apps you allowed can change and add contacts. Contacts are never deleted."
}

private fun accountHint(account: ContactAccount): String? = when {
    account.local -> "Not backed up to an online account."
    account.type == ContactAccount.GOOGLE_TYPE -> "Google account"
    else -> account.type
}

@Composable
private fun RecentContactEdits(state: DashboardState) {
    if (state.contactEdits.isEmpty()) {
        ListItem(
            headlineContent = { Text("No contact edits yet") },
            supportingContent = {
                Text("Changes apps make to your contacts appear here. Phone numbers and emails are never shown.")
            },
            colors = transparentItem(),
        )
        return
    }
    val now = System.currentTimeMillis()
    state.contactEdits.forEachIndexed { index, item ->
        if (index > 0) HorizontalDivider(Modifier.padding(horizontal = 16.dp))
        ListItem(
            overlineContent = { Text(item.client) },
            headlineContent = { Text(item.title) },
            supportingContent = {
                Column {
                    Text(item.summary.replaceFirstChar { it.uppercase() })
                    Text(
                        item.label,
                        color = if (item.tone == ActivityTone.PROBLEM) MaterialTheme.colorScheme.error else Color.Unspecified,
                    )
                }
            },
            trailingContent = {
                Text(
                    DateUtils.getRelativeTimeSpanString(item.atMs, now, DateUtils.MINUTE_IN_MILLIS).toString(),
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            },
            colors = transparentItem(),
        )
    }
}

private fun contactsStatusLine(state: DashboardState): String {
    val contacts = state.contacts
    return when {
        !state.settings.shareContacts -> "Off. No contacts are shared."
        !state.grants.readContacts ->
            "Permission needed. Allow Contacts under Permissions above, or sharing stays paused."
        state.connection.phase != ConnectionPhase.ONLINE -> "On. Contacts sync when the phone is connected."
        contacts.gateway == GatewayContacts.UNSUPPORTED ->
            "Gateway update needed. Your gateway does not support contacts yet."
        contacts.readFailed -> "Could not read your contacts. Will try again."
        contacts.sharedCount != null -> {
            val count = contacts.sharedCount
            val noun = if (count == 1) "contact" else "contacts"
            val at = contacts.sharedAtMs?.let {
                ", updated " + DateUtils.getRelativeTimeSpanString(it, System.currentTimeMillis(), DateUtils.MINUTE_IN_MILLIS)
            }.orEmpty()
            "Shared %,d %s%s.".format(count, noun, at)
        }
        else -> "On. Sharing starts shortly."
    }
}

@Composable
private fun RecentSends(state: DashboardState) {
    if (state.recent.isEmpty()) {
        ListItem(
            headlineContent = { Text("No sends yet") },
            supportingContent = { Text("Messages the gateway sends from this phone appear here. Message text is never shown.") },
            colors = transparentItem(),
        )
        return
    }
    val now = System.currentTimeMillis()
    state.recent.forEachIndexed { index, item ->
        if (index > 0) HorizontalDivider(Modifier.padding(horizontal = 16.dp))
        ListItem(
            headlineContent = { Text(item.recipient) },
            supportingContent = {
                Text(
                    item.label,
                    color = if (item.tone == ActivityTone.PROBLEM) MaterialTheme.colorScheme.error else Color.Unspecified,
                )
            },
            trailingContent = {
                Text(
                    DateUtils.getRelativeTimeSpanString(item.atMs, now, DateUtils.MINUTE_IN_MILLIS).toString(),
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            },
            colors = transparentItem(),
        )
    }
}
