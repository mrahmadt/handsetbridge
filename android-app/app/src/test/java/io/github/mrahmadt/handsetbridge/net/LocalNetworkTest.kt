package io.github.mrahmadt.handsetbridge.net

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import java.net.InetAddress
import java.net.UnknownHostException

class LocalNetworkTest {
    private fun ip(literal: String) = InetAddress.getByName(literal)

    @Test
    fun privateLinkLocalSharedAndUniqueLocalAddressesAreLocal() {
        listOf("10.0.2.2", "172.16.4.1", "192.168.1.20", "169.254.10.1", "100.64.0.7", "fd12:3456::1", "fe80::1")
            .forEach { assertTrue(it, LocalNetwork.isLocal(ip(it))) }
    }

    @Test
    fun publicAddressesAreNotLocal() {
        listOf("8.8.8.8", "172.32.0.1", "100.128.0.1", "2001:4860:4860::8888")
            .forEach { assertFalse(it, LocalNetwork.isLocal(ip(it))) }
    }

    @Test
    fun gatewayHostIsResolvedBeforeDeciding() {
        val lookups = mutableListOf<String>()
        val resolver = { host: String ->
            lookups += host
            when (host) {
                "gateway.lan" -> arrayOf(ip("192.168.1.10"))
                "sms.example.com" -> arrayOf(ip("203.0.113.5"))
                else -> throw UnknownHostException(host)
            }
        }

        assertTrue(LocalNetwork.gatewayIsLocal("https://gateway.lan:8443", resolver))
        assertFalse(LocalNetwork.gatewayIsLocal("https://sms.example.com", resolver))
        assertFalse(LocalNetwork.gatewayIsLocal("https://offline.example.com", resolver))
        assertTrue(LocalNetwork.gatewayIsLocal(" https://10.0.2.2:28443 ", resolver))
        assertTrue(LocalNetwork.gatewayIsLocal("https://[fd00::5]:8443", resolver))
        assertTrue(LocalNetwork.gatewayIsLocal("https://printer.local", resolver))
        assertFalse(LocalNetwork.gatewayIsLocal("not a url", resolver))
        assertEquals(listOf("gateway.lan", "sms.example.com", "offline.example.com"), lookups)
    }
}
