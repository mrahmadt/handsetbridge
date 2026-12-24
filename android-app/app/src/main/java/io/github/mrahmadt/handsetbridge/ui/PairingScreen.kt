package io.github.mrahmadt.handsetbridge.ui

import android.Manifest
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.imePadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.text.input.TextObfuscationMode
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.FilledTonalButton
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedSecureTextField
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.painterResource
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.unit.dp
import io.github.mrahmadt.handsetbridge.PairingLink
import io.github.mrahmadt.handsetbridge.R
import io.github.mrahmadt.handsetbridge.net.LocalNetwork
import kotlinx.coroutines.launch

@Composable
fun PairingScreen(viewModel: BridgeViewModel, modifier: Modifier = Modifier) {
    var link by remember { mutableStateOf("") }
    var scanning by remember { mutableStateOf(false) }
    var scanError by remember { mutableStateOf<String?>(null) }
    val pairing = viewModel.pairing
    val cameraPermission = rememberLauncherForActivityResult(ActivityResultContracts.RequestPermission()) { granted ->
        scanning = granted
        scanError = if (granted) null else "Camera access is off. Allow it in Android settings or paste the pairing link below."
    }
    val scope = rememberCoroutineScope()
    val localNetworkPermission = rememberLauncherForActivityResult(ActivityResultContracts.RequestPermission()) { granted ->
        if (granted) viewModel.pair() else viewModel.onLocalNetworkDenied()
    }

    fun prefill(parsed: PairingLink?): Boolean {
        if (parsed == null) return false
        link = ""
        scanError = null
        viewModel.handleLink(parsed)
        return true
    }

    if (scanning) {
        PairingScanner(
            modifier = modifier,
            onCancel = { scanning = false },
            onUnavailable = {
                scanning = false
                scanError = "Camera unavailable. Try again or enter the pairing details below."
            },
            onScan = { raw ->
                if (scanning && !prefill(PairingLink.parse(raw))) {
                    scanError = "Use the QR code from Phones > Pair phone, not the authenticator code."
                }
                scanning = false
            },
        )
        return
    }

    Box(modifier.imePadding(), contentAlignment = Alignment.TopCenter) {
        Column(
            modifier = Modifier
                .widthIn(max = 640.dp)
                .fillMaxSize()
                .verticalScroll(rememberScrollState())
                .padding(horizontal = 24.dp, vertical = 20.dp),
            verticalArrangement = Arrangement.spacedBy(16.dp),
        ) {
            Text("Pair this phone", style = MaterialTheme.typography.headlineMedium)
            Text(
                "Scan the code from the admin portal or enter the details below. SMS permissions come later.",
                style = MaterialTheme.typography.bodyLarge,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
            FilledTonalButton(
                onClick = { cameraPermission.launch(Manifest.permission.CAMERA) },
                modifier = Modifier.fillMaxWidth(),
                enabled = !pairing,
            ) {
                Icon(painterResource(R.drawable.ic_scan), contentDescription = null, modifier = Modifier.size(20.dp))
                Spacer(Modifier.size(8.dp))
                Text("Scan pairing QR code")
            }
            scanError?.let {
                Text(it, color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodyMedium)
            }

            OutlinedTextField(
                value = link,
                onValueChange = {
                    scanError = null
                    if (!prefill(PairingLink.parseInput(it))) link = it
                },
                modifier = Modifier.fillMaxWidth(),
                label = { Text("Pairing link (optional)") },
                placeholder = { Text("Paste the link from the portal") },
                supportingText = if (link.isNotBlank()) {
                    { Text("Enter the full pairing link or clear it to enter the details below.") }
                } else null,
                keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Uri),
                singleLine = true,
                enabled = !pairing,
            )
            OutlinedTextField(
                value = viewModel.gatewayUrl,
                onValueChange = { viewModel.gatewayUrl = it },
                modifier = Modifier.fillMaxWidth(),
                label = { Text("Gateway HTTPS URL") },
                placeholder = { Text("https://gateway.example.com") },
                keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Uri),
                singleLine = true,
                enabled = !pairing,
            )
            OutlinedSecureTextField(
                state = viewModel.code,
                modifier = Modifier.fillMaxWidth(),
                label = { Text("One-time pairing code") },
                textObfuscationMode = TextObfuscationMode.Hidden,
                enabled = !pairing,
            )
            OutlinedTextField(
                value = viewModel.deviceName,
                onValueChange = { viewModel.deviceName = it },
                modifier = Modifier.fillMaxWidth(),
                label = { Text("Device name") },
                singleLine = true,
                enabled = !pairing,
            )
            OutlinedTextField(
                value = viewModel.historyDays,
                onValueChange = { viewModel.historyDays = it.filter(Char::isDigit).take(5) },
                modifier = Modifier.fillMaxWidth(),
                label = { Text("History to sync (days)") },
                supportingText = { Text("Defaults to 90 days. You can choose up to 36,500.") },
                keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Number),
                singleLine = true,
                enabled = !pairing,
            )
            Button(
                onClick = {
                    scope.launch {
                        if (viewModel.needsLocalNetworkPermission()) {
                            localNetworkPermission.launch(LocalNetwork.PERMISSION)
                        } else {
                            viewModel.pair()
                        }
                    }
                },
                modifier = Modifier.fillMaxWidth(),
                enabled = !pairing && link.isBlank(),
            ) {
                if (pairing) {
                    CircularProgressIndicator(modifier = Modifier.size(20.dp), strokeWidth = 2.dp)
                    Spacer(Modifier.size(8.dp))
                    Text("Pairing")
                } else {
                    Icon(painterResource(R.drawable.ic_phone), contentDescription = null, modifier = Modifier.size(18.dp))
                    Spacer(Modifier.size(8.dp))
                    Text("Pair phone")
                }
            }
            viewModel.pairingError?.let {
                Text(it, color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodyMedium)
            }
        }
    }
}

@Composable
fun UnreadableScreen(viewModel: BridgeViewModel, modifier: Modifier = Modifier) {
    var confirm by remember { mutableStateOf(false) }
    Box(modifier, contentAlignment = Alignment.TopCenter) {
        Column(
            modifier = Modifier
                .widthIn(max = 640.dp)
                .fillMaxSize()
                .verticalScroll(rememberScrollState())
                .padding(horizontal = 24.dp, vertical = 20.dp),
            verticalArrangement = Arrangement.spacedBy(16.dp),
        ) {
            Text("Pairing data unreadable", style = MaterialTheme.typography.headlineMedium)
            Text(
                "Saved pairing data cannot be decrypted, which usually happens after a restore or a lock-screen " +
                    "change. Pairing is blocked so this phone does not create a second device on the gateway " +
                    "by accident.",
                style = MaterialTheme.typography.bodyLarge,
            )
            Text(
                "Revoke the old device in your gateway, then erase the saved data here and pair again.",
                style = MaterialTheme.typography.bodyLarge,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
            OutlinedButton(onClick = { confirm = true }, modifier = Modifier.fillMaxWidth()) {
                Text("Erase saved pairing data")
            }
        }
    }
    if (confirm) {
        AlertDialog(
            onDismissRequest = { confirm = false },
            title = { Text("Erase saved pairing data?") },
            text = { Text("This removes the unreadable credentials and local sync data from this phone. You will need a new pairing code.") },
            confirmButton = {
                TextButton(onClick = {
                    confirm = false
                    viewModel.unpair()
                }) { Text("Erase") }
            },
            dismissButton = { TextButton(onClick = { confirm = false }) { Text("Cancel") } },
        )
    }
}
