package io.github.mrahmadt.handsetbridge.sync

import io.github.mrahmadt.handsetbridge.protocol.SimInfo
import java.security.MessageDigest

object SimKey {
    /** sha256-hex of `slot|carrierId|mccmnc|subscriptionId`; never derived from ICCID, IMSI or numbers. */
    fun compute(slot: Int, carrierId: Int, mccMnc: String, subscriptionId: Int): String {
        val digest = MessageDigest.getInstance("SHA-256")
            .digest("$slot|$carrierId|$mccMnc|$subscriptionId".toByteArray(Charsets.UTF_8))
        return digest.joinToString("") { "%02x".format(it) }
    }
}

interface SimInventory {
    fun canRead(): Boolean

    /** Active SIMs, at most [MAX_SIMS]. Empty when READ_PHONE_STATE is missing. */
    fun current(): List<SimInfo>

    /** Registers a change callback; the returned handle unregisters it. */
    fun observe(onChange: () -> Unit): AutoCloseable

    companion object {
        const val MAX_SIMS = 4
    }
}
