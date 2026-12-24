package io.github.mrahmadt.handsetbridge.sync

import android.content.Context
import android.telephony.SubscriptionManager
import io.github.mrahmadt.handsetbridge.protocol.SimInfo
import io.github.mrahmadt.handsetbridge.send.DevicePermissions

/** Reads SIM metadata from [SubscriptionManager]; never touches ICCID, IMSI or phone numbers. */
class AndroidSimInventory(
    private val context: Context,
    private val permissions: DevicePermissions,
) : SimInventory {
    override fun canRead(): Boolean = permissions.canReadPhoneState()

    override fun current(): List<SimInfo> {
        if (!canRead()) return emptyList()
        val manager = context.getSystemService(SubscriptionManager::class.java) ?: return emptyList()
        val active = try {
            manager.activeSubscriptionInfoList
        } catch (_: SecurityException) {
            null
        } ?: return emptyList()
        return active.sortedBy { it.simSlotIndex }.take(SimInventory.MAX_SIMS).map { info ->
            val mccMnc = "${info.mccString.orEmpty()}${info.mncString.orEmpty()}"
            SimInfo(
                key = SimKey.compute(info.simSlotIndex, info.carrierId, mccMnc, info.subscriptionId),
                slot = info.simSlotIndex,
                subscriptionId = info.subscriptionId,
                carrier = info.carrierName?.toString().orEmpty().take(MAX_LABEL),
                displayName = info.displayName?.toString().orEmpty().take(MAX_LABEL),
            )
        }
    }

    override fun observe(onChange: () -> Unit): AutoCloseable {
        if (!canRead()) return AutoCloseable { }
        val manager = context.getSystemService(SubscriptionManager::class.java) ?: return AutoCloseable { }
        val listener = object : SubscriptionManager.OnSubscriptionsChangedListener() {
            override fun onSubscriptionsChanged() = onChange()
        }
        return try {
            manager.addOnSubscriptionsChangedListener(context.mainExecutor, listener)
            AutoCloseable { manager.removeOnSubscriptionsChangedListener(listener) }
        } catch (_: SecurityException) {
            AutoCloseable { }
        }
    }

    private companion object {
        const val MAX_LABEL = 64
    }
}
