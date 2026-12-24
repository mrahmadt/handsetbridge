package org.example.yana.probe

import java.io.ByteArrayOutputStream
import java.io.DataOutputStream
import java.security.MessageDigest
import javax.crypto.Mac
import javax.crypto.spec.SecretKeySpec

object ProbeLogic {
    fun fingerprint(
        key: ByteArray, subscription: Int, address: String, timestamp: Long,
        direction: Int, body: String
    ): String {
        val bodyHash = MessageDigest.getInstance("SHA-256").digest(body.toByteArray(Charsets.UTF_8))
        val bytes = ByteArrayOutputStream()
        DataOutputStream(bytes).use { out ->
            out.writeInt(1)
            out.writeInt(subscription)
            val original = address.toByteArray(Charsets.UTF_8)
            out.writeInt(original.size)
            out.write(original)
            out.writeLong(timestamp)
            out.writeInt(direction)
            out.write(bodyHash)
        }
        val mac = Mac.getInstance("HmacSHA256")
        mac.init(SecretKeySpec(key, "HmacSHA256"))
        return mac.doFinal(bytes.toByteArray()).joinToString("") { "%02x".format(it) }
    }

    fun outcome(sent: List<Int?>, delivery: List<Int?>): String {
        require(sent.isNotEmpty() && sent.size == delivery.size)
        if (sent.any { it != null && it != -1 }) return "failed"
        if (delivery.any { it != null && it in 0x40..0x7f }) return "failed"
        if (sent.any { it == null }) return "attempting"
        // TP-ST 0x01 is forwarded without confirmation; 0x02 is replaced.
        if (delivery.all { it == 0x00 }) return "delivered"
        return "submitted"
    }

    fun validateRecipient(recipient: String): Boolean =
        Regex("^\\+[1-9][0-9]{7,14}$").matches(recipient)
}
