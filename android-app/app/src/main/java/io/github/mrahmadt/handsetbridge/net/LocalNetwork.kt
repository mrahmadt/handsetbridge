package io.github.mrahmadt.handsetbridge.net

import java.net.Inet4Address
import java.net.Inet6Address
import java.net.InetAddress
import java.net.URI

/**
 * Android 17 (API 37) drops traffic to local-network addresses from apps targeting it unless they hold
 * [PERMISSION]. HandsetBridge asks for it only when the gateway resolves to such an address.
 */
object LocalNetwork {
    const val PERMISSION = "android.permission.ACCESS_LOCAL_NETWORK"
    const val REQUIRED_FROM_SDK = 37

    private val ipv4Literal = Regex("""\d{1,3}(\.\d{1,3}){3}""")

    fun isLocal(address: InetAddress): Boolean {
        if (address.isLoopbackAddress || address.isAnyLocalAddress || address.isLinkLocalAddress ||
            address.isSiteLocalAddress || address.isMulticastAddress
        ) {
            return true
        }
        val bytes = address.address
        return when (address) {
            // 100.64.0.0/10, shared address space (CGNAT, and overlay VPNs such as Tailscale)
            is Inet4Address -> bytes[0].toInt() and 0xff == 100 && bytes[1].toInt() and 0xc0 == 0x40
            // fc00::/7, unique local addresses
            is Inet6Address -> bytes[0].toInt() and 0xfe == 0xfc
            else -> false
        }
    }

    /** Resolves the gateway host; unresolvable or malformed URLs count as not local. */
    fun gatewayIsLocal(
        gatewayUrl: String,
        resolve: (String) -> Array<InetAddress> = InetAddress::getAllByName,
    ): Boolean {
        val host = runCatching { URI(gatewayUrl.trim()).host }.getOrNull()?.removeSurrounding("[", "]")
        if (host.isNullOrEmpty()) return false
        if (host.endsWith(".local", ignoreCase = true)) return true
        val addresses = runCatching {
            if (ipv4Literal.matches(host) || ':' in host) arrayOf(InetAddress.getByName(host)) else resolve(host)
        }.getOrNull() ?: return false
        return addresses.any(::isLocal)
    }
}
