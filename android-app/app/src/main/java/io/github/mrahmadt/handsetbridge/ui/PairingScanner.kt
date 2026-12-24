package io.github.mrahmadt.handsetbridge.ui

import androidx.activity.compose.BackHandler
import androidx.camera.core.CameraSelector
import androidx.camera.core.CameraState
import androidx.camera.view.CameraController
import androidx.camera.view.LifecycleCameraController
import androidx.camera.view.PreviewView
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.remember
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.unit.dp
import androidx.compose.ui.viewinterop.AndroidView
import androidx.core.view.doOnLayout
import androidx.lifecycle.Observer
import androidx.lifecycle.compose.LocalLifecycleOwner
import io.github.mrahmadt.handsetbridge.PairingQrDecoder
import java.util.concurrent.ExecutionException
import java.util.concurrent.Executors

@Composable
internal fun PairingScanner(
    modifier: Modifier,
    onCancel: () -> Unit,
    onUnavailable: () -> Unit,
    onScan: (String) -> Unit,
) {
    val context = LocalContext.current
    val owner = LocalLifecycleOwner.current
    val preview = remember(context) {
        PreviewView(context).apply { implementationMode = PreviewView.ImplementationMode.COMPATIBLE }
    }
    BackHandler(onBack = onCancel)
    Column(modifier.padding(24.dp), verticalArrangement = Arrangement.spacedBy(16.dp)) {
        Text("Fit the entire pairing QR code in the camera view.", style = MaterialTheme.typography.titleMedium)
        AndroidView(
            factory = { preview },
            modifier = Modifier.weight(1f).fillMaxWidth().clip(MaterialTheme.shapes.large),
        )
        OutlinedButton(onClick = onCancel, modifier = Modifier.fillMaxWidth()) { Text("Cancel") }
    }

    DisposableEffect(preview, owner) {
        val camera = LifecycleCameraController(context)
        val worker = Executors.newSingleThreadExecutor()
        val decoder = PairingQrDecoder()
        var active = true
        fun unavailable() {
            if (!active) return
            active = false
            onUnavailable()
        }
        val observer = Observer<CameraState> { state ->
            if (state.error != null) unavailable()
        }
        camera.setEnabledUseCases(CameraController.IMAGE_ANALYSIS)
        camera.setImageAnalysisAnalyzer(worker) { image ->
            val text = image.use {
                val y = it.planes[0]
                val crop = it.cropRect
                decoder.decode(y.buffer, y.rowStride, crop.left, crop.top, crop.width(), crop.height())
            }
            if (text != null) context.mainExecutor.execute {
                if (active) {
                    active = false
                    onScan(text)
                }
            }
        }
        val ready = camera.initializationFuture
        fun bindCamera() {
            if (!active) return
            try {
                ready.get()
                if (!camera.hasCamera(CameraSelector.DEFAULT_BACK_CAMERA)) {
                    if (!camera.hasCamera(CameraSelector.DEFAULT_FRONT_CAMERA)) return unavailable()
                    camera.cameraSelector = CameraSelector.DEFAULT_FRONT_CAMERA
                }
                preview.controller = camera
                camera.bindToLifecycle(owner)
                camera.cameraInfo?.cameraState?.observe(owner, observer)
            } catch (_: ExecutionException) {
                unavailable()
            } catch (_: IllegalStateException) {
                unavailable()
            } catch (_: SecurityException) {
                unavailable()
            }
        }
        // The controller needs a measured preview to bind the camera and expose its state.
        preview.doOnLayout { ready.addListener(::bindCamera, context.mainExecutor) }
        onDispose {
            active = false
            camera.cameraInfo?.cameraState?.removeObserver(observer)
            camera.clearImageAnalysisAnalyzer()
            camera.unbind()
            preview.controller = null
            worker.shutdown()
        }
    }
}
