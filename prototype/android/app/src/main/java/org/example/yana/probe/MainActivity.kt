package org.example.yana.probe

import android.Manifest
import android.app.Activity
import android.app.AlertDialog
import android.app.PendingIntent
import android.content.ActivityNotFoundException
import android.content.Intent
import android.content.pm.PackageManager
import android.database.SQLException
import android.os.Build
import android.os.Bundle
import android.provider.Settings
import android.provider.Telephony
import android.telephony.SmsManager
import android.telephony.SubscriptionInfo
import android.telephony.SubscriptionManager
import android.text.InputType
import android.view.View
import android.view.WindowInsets
import android.widget.ArrayAdapter
import android.widget.Button
import android.widget.EditText
import android.widget.LinearLayout
import android.widget.ScrollView
import android.widget.Spinner
import android.widget.Switch
import android.widget.TextView
import java.io.IOException
import java.net.URI
import java.net.URISyntaxException
import java.util.UUID
import java.util.concurrent.Executors

class MainActivity : Activity() {
    private lateinit var content: LinearLayout
    private lateinit var status: TextView
    private lateinit var sims: Spinner
    private lateinit var endpoint: EditText
    private lateinit var token: EditText
    private lateinit var days: EditText
    private lateinit var recipient: EditText
    private lateinit var body: EditText
    private lateinit var sendingSwitch: Switch
    private lateinit var sendStatus: TextView
    private lateinit var exportStatus: TextView
    private val exportIo = Executors.newSingleThreadExecutor()
    private var inventory = emptyList<SubscriptionInfo>()
    @Volatile private var simEpoch = 0L
    @Volatile private var allowSend = false
    @Volatile private var resumed = false
    private val subscriptionListener = object : SubscriptionManager.OnSubscriptionsChangedListener() {
        override fun onSubscriptionsChanged() {
            simEpoch++
            refreshSims()
            allowSend = false
            sendingSwitch.isChecked = false
        }
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        title = getString(org.example.yana.probe.R.string.app_name)
        val scroll = ScrollView(this)
        content = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            setPadding(dp(20), dp(12), dp(20), dp(24))
        }
        scroll.addView(content)
        setContentView(scroll)
        scroll.setOnApplyWindowInsetsListener { view, insets ->
            val bars = insets.getInsets(WindowInsets.Type.systemBars() or WindowInsets.Type.ime())
            view.setPadding(bars.left, bars.top, bars.right, bars.bottom)
            insets
        }
        heading("Disposable feasibility probe")
        label("Not the product. No SMS is sent during setup. Bodies and numbers never leave this phone through the probe. Your default SMS app stays unchanged.")
        status = label("Loading local diagnostics...")
        button("Refresh diagnostics") { refresh() }
        sendStatus = label(getString(R.string.diagnostics_loading))
        button(getString(R.string.diagnostics_save)) {
            try {
                startActivityForResult(Intent(Intent.ACTION_CREATE_DOCUMENT).apply {
                    addCategory(Intent.CATEGORY_OPENABLE)
                    type = "application/json"
                    putExtra(Intent.EXTRA_TITLE, "yana-probe-diagnostics-${System.currentTimeMillis()}.json")
                }, 4)
            } catch (_: ActivityNotFoundException) {
                exportStatus.setText(R.string.diagnostics_no_picker)
            }
        }
        label(getString(R.string.diagnostics_privacy))
        exportStatus = label("").apply { accessibilityLiveRegion = View.ACCESSIBILITY_LIVE_REGION_POLITE }
        heading("Permissions and history")
        button("Request capture permissions") {
            requestPermissions(buildList {
                add(Manifest.permission.READ_SMS)
                add(Manifest.permission.RECEIVE_SMS)
                add(Manifest.permission.READ_PHONE_STATE)
                if (Build.VERSION.SDK_INT >= 33) add(Manifest.permission.POST_NOTIFICATIONS)
            }.filterNot { granted(it) }.toTypedArray(), 1)
        }
        days = input("History days (default 90)", InputType.TYPE_CLASS_NUMBER).apply { setText("90") }
        button("Read history / reconcile now") {
            if (!granted(Manifest.permission.READ_SMS)) notifyUser("Grant READ_SMS first. Do not change the default SMS app.")
            else {
                val window = days.text.toString().toIntOrNull()
                if (window == null || window !in 1..36500) notifyUser("Enter a history window from 1 to 36500 days.")
                else {
                    getSharedPreferences("probe", MODE_PRIVATE).edit().putInt("days", window).apply()
                    ProbeRuntime.io.execute {
                        ProbeRuntime.guarded { Capture.scan(applicationContext, window) }
                        runOnUiThread { refresh() }
                    }
                }
            }
        }
        heading("Encrypted probe connection")
        label("Use an owner-controlled WSS sink with a normally trusted TLS certificate. The token stays in memory; re-enter it after process death. This is not production pairing.")
        endpoint = input("WSS URL, ending /probe", InputType.TYPE_CLASS_TEXT or InputType.TYPE_TEXT_VARIATION_URI)
        token = input("Disposable sink token (32+ characters)", InputType.TYPE_CLASS_TEXT or InputType.TYPE_TEXT_VARIATION_PASSWORD)
        token.isSaveEnabled = false
        button("Allow LAN access (Android 17+)") {
            if (Build.VERSION.SDK_INT >= 37) requestPermissions(arrayOf(Manifest.permission.ACCESS_LOCAL_NETWORK), 2)
            else notifyUser("This runtime does not need the Android 17 LAN permission.")
        }
        button("Start visible connection and capture") { startProbe() }
        button("Stop connection and capture") {
            stopService(Intent(this, ProbeService::class.java))
            getSharedPreferences("probe", MODE_PRIVATE).edit().putBoolean("capture", false).apply()
            refresh()
        }
        button("Open battery optimization settings") {
            startActivity(Intent(Settings.ACTION_IGNORE_BATTERY_OPTIMIZATION_SETTINGS))
        }
        label("Charging avoids ordinary Doze. On battery, networking may pause. Battery exemptions are voluntary and can increase battery use. Force-stop is respected.")
        heading("Consented test send")
        label("Only dedicated test numbers with recipient consent. International format required. Premium-number classification is NOT implemented in this probe; do not enter premium numbers. Unicode/long text can incur multiple charges.")
        sims = Spinner(this).also { content.addView(it, rowParams()) }
        button("Refresh SIM inventory") { refreshSims() }
        button("Request test-send permission") { requestPermissions(arrayOf(Manifest.permission.SEND_SMS), 3) }
        sendingSwitch = Switch(this).apply {
            text = "Allow one confirmed test send"
            minHeight = dp(48)
            setOnCheckedChangeListener { _, checked -> allowSend = checked }
        }
        content.addView(sendingSwitch, rowParams())
        recipient = input("Consenting test recipient, e.g. +country code...", InputType.TYPE_CLASS_PHONE)
        body = input("Test message", InputType.TYPE_CLASS_TEXT or InputType.TYPE_TEXT_FLAG_MULTI_LINE).apply {
            minLines = 2
            isSaveEnabled = false
        }
        button("Review test send...") { reviewSend() }
        ProbeRuntime.io.execute {
            ProbeRuntime.guarded {
                val store = ProbeStore.get(this)
                if (!ProbeRuntime.processInitialized) {
                    store.recoverAttempts()
                    ProbeRuntime.processInitialized = true
                }
            }
            runOnUiThread { refresh() }
        }
        refreshSims()
        getSystemService(SubscriptionManager::class.java).addOnSubscriptionsChangedListener(mainExecutor, subscriptionListener)
    }

    private fun dp(value: Int) = (value * resources.displayMetrics.density).toInt()
    private fun rowParams() = LinearLayout.LayoutParams(-1, -2).apply { bottomMargin = dp(8) }
    private fun label(text: String): TextView = TextView(this).apply {
        this.text = text
        textSize = 16f
        val colors = obtainStyledAttributes(intArrayOf(android.R.attr.textColorPrimary))
        setTextColor(requireNotNull(colors.getColorStateList(0)))
        colors.recycle()
        setTextIsSelectable(true)
        content.addView(this, rowParams())
    }
    private fun heading(text: String) = label(text).apply {
        textSize = 20f
        setPadding(0, dp(16), 0, dp(4))
        isAccessibilityHeading = true
    }
    private fun input(label: String, kind: Int): EditText {
        val caption = label(label)
        return EditText(this).apply {
            id = View.generateViewId()
            caption.labelFor = id
            inputType = kind
            minHeight = dp(48)
            content.addView(this, rowParams())
        }
    }
    private fun button(text: String, action: () -> Unit) = Button(this).apply {
        this.text = text
        minHeight = dp(48)
        setOnClickListener { action() }
        content.addView(this, rowParams())
    }
    private fun granted(permission: String) = checkSelfPermission(permission) == PackageManager.PERMISSION_GRANTED
    private fun notifyUser(message: String) {
        AlertDialog.Builder(this).setTitle("Probe status").setMessage(message).setPositiveButton("OK", null).show()
    }

    private fun refresh() {
        refreshSims()
        ProbeRuntime.io.execute {
            ProbeRuntime.guarded {
                val summary = ProbeStore.get(this).summary()
                val latestSend = ProbeStore.get(this).latestSendSummary()
                val defaultApp = Telephony.Sms.getDefaultSmsPackage(this) ?: "unavailable"
                val permissions = listOf(Manifest.permission.READ_SMS, Manifest.permission.RECEIVE_SMS,
                    Manifest.permission.SEND_SMS, Manifest.permission.READ_PHONE_STATE).joinToString("\n") {
                    "${it.substringAfterLast('.')}: ${if (granted(it)) "granted" else "not granted"}"
                }
                runOnUiThread {
                    status.text = "${ProbeRuntime.status}\nDefault SMS: $defaultApp\n$permissions\n$summary\n${ProbeRuntime.error}"
                    sendStatus.text = latestSend
                }
            }
        }
    }

    private fun refreshSims() {
        if (!::sims.isInitialized) return
        inventory = if (granted(Manifest.permission.READ_PHONE_STATE)) {
            try {
                activeSims()
            } catch (_: SecurityException) {
                ProbeRuntime.fail("SIM inventory access denied. Check phone-state permission.")
                emptyList()
            }
        } else emptyList()
        sims.adapter = ArrayAdapter(this, android.R.layout.simple_spinner_dropdown_item,
            listOf("Choose one explicit subscription") + inventory.map {
                "Subscription ${it.subscriptionId}, slot ${it.simSlotIndex + 1}, ${it.carrierName}"
            })
    }

    private fun startProbe() {
        if (!granted(Manifest.permission.READ_SMS) || !granted(Manifest.permission.RECEIVE_SMS) ||
            (Build.VERSION.SDK_INT >= 33 && !granted(Manifest.permission.POST_NOTIFICATIONS))) {
            notifyUser("Capture and notification permissions are required for this visible probe.")
            return
        }
        val address = endpoint.text.toString().trim()
        val secret = token.text.toString()
        val uri = try { URI(address) } catch (_: URISyntaxException) { null }
        if (uri == null || uri.scheme != "wss" || uri.host.isNullOrBlank() || uri.path != "/probe" ||
            uri.rawUserInfo != null || uri.rawQuery != null || uri.rawFragment != null || secret.length < 32) {
            notifyUser("Use wss://your-trusted-host:port/probe without query or embedded credentials, and a 32+ character token.")
            return
        }
        startForegroundService(Intent(this, ProbeService::class.java).putExtra("url", address).putExtra("token", secret))
        refresh()
    }

    private fun signature(info: SubscriptionInfo) =
        "${info.subscriptionId}:${info.simSlotIndex}:${info.carrierId}:${info.isEmbedded}"

    private fun activeSims(): List<SubscriptionInfo> {
        if (checkSelfPermission(Manifest.permission.READ_PHONE_STATE) != PackageManager.PERMISSION_GRANTED) {
            throw SecurityException("Phone-state permission required")
        }
        return getSystemService(SubscriptionManager::class.java).activeSubscriptionInfoList.orEmpty()
    }

    private fun reviewSend() {
        val sim = inventory.getOrNull(sims.selectedItemPosition - 1)
        val number = recipient.text.toString().trim()
        val text = body.text.toString()
        if (!allowSend || !resumed || ProbeRuntime.sending || sim == null ||
            !granted(Manifest.permission.SEND_SMS) || !granted(Manifest.permission.READ_PHONE_STATE) ||
            !ProbeLogic.validateRecipient(number) || text.isBlank() || text.length > 1024) {
            notifyUser("Enable one test send, grant sending/phone-state permissions, choose a SIM, enter an international test number and 1-1024 characters.")
            return
        }
        val manager = getSystemService(SmsManager::class.java).createForSubscriptionId(sim.subscriptionId)
        val parts = manager.divideMessage(text)
        val epoch = simEpoch
        AlertDialog.Builder(this).setTitle("Send a real, billable test SMS?")
            .setMessage("Recipient: $number\nSubscription: ${sim.subscriptionId}, slot ${sim.simSlotIndex + 1}\nSegments: ${parts.size}\n\n$text\n\nConfirm only if this dedicated recipient consented. The probe will never retry this send automatically.")
            .setNegativeButton("Cancel", null)
            .setPositiveButton("Consent and send once") { _, _ ->
                if (!resumed || !allowSend || simEpoch != epoch || ProbeRuntime.sending) {
                    notifyUser("Sending paused or SIM inventory changed. Review again.")
                    return@setPositiveButton
                }
                ProbeRuntime.sending = true
                ProbeRuntime.io.execute {
                    try {
                        ProbeRuntime.guarded {
                            val active = activeSims()
                            check(resumed && allowSend && simEpoch == epoch &&
                                active.any { signature(it) == signature(sim) }) { "SIM binding changed" }
                            val store = ProbeStore.get(this)
                            val last = store.meta("last_send")?.toLongOrNull() ?: 0L
                            check(System.currentTimeMillis() - last >= 30000) { "Probe send cooldown" }
                            val id = UUID.randomUUID().toString()
                            store.prepareSend(id, sim.subscriptionId, parts.size)
                            store.setMeta("last_send", System.currentTimeMillis().toString())
                            val sent = ArrayList<PendingIntent>()
                            val delivery = ArrayList<PendingIntent>()
                            repeat(parts.size) { part ->
                                sent += SendResultReceiver.callback(this, id, part, false)
                                delivery += SendResultReceiver.callback(this, id, part, true)
                            }
                            // Persisted attempt precedes the side effect; uncertain recovery never resends.
                            if (!resumed || !allowSend || simEpoch != epoch ||
                                activeSims()
                                    .none { signature(it) == signature(sim) }) {
                                store.mark(id, "failed")
                                ProbeRuntime.fail("Sending paused or SIM changed before the radio call. No send attempted.")
                            } else {
                                try {
                                    if (parts.size == 1) manager.sendTextMessage(number, null, parts[0], sent[0], delivery[0])
                                    else manager.sendMultipartTextMessage(number, null, parts, sent, delivery)
                                } catch (_: SecurityException) {
                                    store.mark(id, "failed")
                                    ProbeRuntime.fail("SMS permission was denied at transmission time.")
                                } catch (_: IllegalArgumentException) {
                                    store.mark(id, "failed")
                                    ProbeRuntime.fail("SMS arguments were rejected at transmission time.")
                                } catch (_: UnsupportedOperationException) {
                                    store.mark(id, "failed")
                                    ProbeRuntime.fail("This device does not support SMS transmission.")
                                }
                            }
                        }
                    } finally {
                        ProbeRuntime.sending = false
                        allowSend = false
                        runOnUiThread {
                            sendingSwitch.isChecked = false
                            refresh()
                        }
                    }
                }
            }.show()
    }

    override fun onActivityResult(requestCode: Int, resultCode: Int, data: Intent?) {
        super.onActivityResult(requestCode, resultCode, data)
        if (requestCode != 4) return
        if (resultCode != RESULT_OK) {
            exportStatus.setText(R.string.diagnostics_cancelled)
            return
        }
        val destination = data?.data
        if (destination == null) {
            exportStatus.setText(R.string.diagnostics_no_destination)
            return
        }
        exportStatus.setText(R.string.diagnostics_saving)
        exportIo.execute {
            val message = try {
                val report = DiagnosticReport.create(applicationContext, ProbeStore.get(applicationContext))
                val output = contentResolver.openOutputStream(destination, "wt")
                    ?: throw IOException("Document provider returned no output stream")
                output.bufferedWriter(Charsets.UTF_8).use { it.write(report.toString(2)) }
                R.string.diagnostics_saved
            } catch (_: IOException) {
                R.string.diagnostics_write_failed
            } catch (_: SecurityException) {
                R.string.diagnostics_access_denied
            } catch (_: SQLException) {
                R.string.diagnostics_storage_failed
            }
            runOnUiThread { if (!isDestroyed) exportStatus.setText(message) }
        }
    }

    override fun onResume() { super.onResume(); resumed = true }
    override fun onPause() {
        resumed = false
        allowSend = false
        if (::sendingSwitch.isInitialized) sendingSwitch.isChecked = false
        super.onPause()
    }
    override fun onDestroy() {
        getSystemService(SubscriptionManager::class.java).removeOnSubscriptionsChangedListener(subscriptionListener)
        exportIo.shutdown()
        super.onDestroy()
    }
    override fun onRequestPermissionsResult(requestCode: Int, permissions: Array<out String>, results: IntArray) {
        super.onRequestPermissionsResult(requestCode, permissions, results)
        refresh()
    }
}
