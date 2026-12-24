package io.github.mrahmadt.handsetbridge

import com.google.zxing.BinaryBitmap
import com.google.zxing.PlanarYUVLuminanceSource
import com.google.zxing.ReaderException
import com.google.zxing.common.HybridBinarizer
import com.google.zxing.qrcode.QRCodeReader
import java.nio.ByteBuffer

internal class PairingQrDecoder {
    private val reader = QRCodeReader()
    private var pixels = ByteArray(0)

    // CameraX's Y plane has one byte per pixel, but rows can include padding.
    fun decode(buffer: ByteBuffer, rowStride: Int, left: Int, top: Int, width: Int, height: Int): String? {
        if (pixels.size != buffer.remaining()) pixels = ByteArray(buffer.remaining())
        buffer.get(pixels)
        val source = PlanarYUVLuminanceSource(pixels, rowStride, top + height, left, top, width, height, false)
        return try {
            reader.decode(BinaryBitmap(HybridBinarizer(source))).text
        } catch (_: ReaderException) {
            // Most frames contain no complete, readable QR code yet.
            null
        }
    }
}
