package io.github.mrahmadt.handsetbridge

import android.content.Intent
import android.os.Bundle
import androidx.activity.ComponentActivity
import androidx.activity.compose.setContent
import androidx.activity.enableEdgeToEdge
import androidx.activity.viewModels
import androidx.compose.foundation.Image
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.Scaffold
import androidx.compose.material3.SnackbarHost
import androidx.compose.material3.SnackbarHostState
import androidx.compose.material3.TopAppBar
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.remember
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.painterResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.unit.dp
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import io.github.mrahmadt.handsetbridge.ui.AppScreen
import io.github.mrahmadt.handsetbridge.ui.BridgeViewModel
import io.github.mrahmadt.handsetbridge.ui.DashboardScreen
import io.github.mrahmadt.handsetbridge.ui.HandsetBridgeTheme
import io.github.mrahmadt.handsetbridge.ui.PairingScreen
import io.github.mrahmadt.handsetbridge.ui.UnreadableScreen

class MainActivity : ComponentActivity() {
    private val viewModel: BridgeViewModel by viewModels()

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        enableEdgeToEdge()
        if (savedInstanceState == null) handleIntent(intent)
        setContent {
            HandsetBridgeTheme { AppRoot(viewModel) }
        }
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        setIntent(intent)
        handleIntent(intent)
    }

    override fun onStart() {
        super.onStart()
        viewModel.startIfAllowed()
    }

    override fun onResume() {
        super.onResume()
        viewModel.refreshState()
    }

    private fun handleIntent(intent: Intent?) {
        if (intent?.action == Intent.ACTION_VIEW) viewModel.handleLink(PairingLink.parse(intent.dataString))
    }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun AppRoot(viewModel: BridgeViewModel) {
    val screen by viewModel.screen.collectAsStateWithLifecycle()
    val snackbar = remember { SnackbarHostState() }
    LaunchedEffect(viewModel) {
        viewModel.events.collect { snackbar.showSnackbar(it) }
    }
    Scaffold(
        topBar = {
            TopAppBar(title = {
                Image(
                    painter = painterResource(R.drawable.logo_handsetbridge),
                    contentDescription = stringResource(R.string.app_name),
                    modifier = Modifier.width(196.dp),
                )
            })
        },
        snackbarHost = { SnackbarHost(snackbar) },
    ) { contentPadding ->
        val modifier = Modifier
            .fillMaxSize()
            .padding(contentPadding)
        when (val current = screen) {
            AppScreen.Loading -> Box(modifier, contentAlignment = Alignment.Center) { CircularProgressIndicator() }
            AppScreen.Unreadable -> UnreadableScreen(viewModel, modifier)
            AppScreen.Pairing -> PairingScreen(viewModel, modifier)
            is AppScreen.Paired -> DashboardScreen(viewModel, current, modifier)
        }
    }
}
