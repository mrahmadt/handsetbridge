package io.github.mrahmadt.handsetbridge

import com.google.zxing.BarcodeFormat
import com.google.zxing.qrcode.QRCodeWriter
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test
import java.nio.ByteBuffer

class PairingQrDecoderTest {
    @Test
    fun readsRotatedPortalCodeFromPaddedCameraRowsAfterAnEmptyFrame() {
        val decoder = PairingQrDecoder()
        val code = "handsetbridge_pair_v1." + "A".repeat(43)
        val link = "handsetbridge://pair?origin=https%3A%2F%2Fsms.example%3A8443&code=$code"
        val qr = QRCodeWriter().encode(link, BarcodeFormat.QR_CODE, 320, 320)
        val stride = 400
        val plane = ByteBuffer.allocateDirect(stride * 360)
        fun read() = decoder.decode(plane.duplicate(), stride, 24, 20, 320, 320)

        assertNull(read())
        for (y in 0 until 320) {
            for (x in 0 until 320) {
                plane.put((y + 20) * stride + x + 24, if (qr[y, 319 - x]) 0 else -1)
            }
        }
        assertEquals(PairingLink("https://sms.example:8443", code), PairingLink.parse(read()))
    }
}
