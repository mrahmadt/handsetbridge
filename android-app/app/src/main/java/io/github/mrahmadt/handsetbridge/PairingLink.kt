package io.github.mrahmadt.handsetbridge

import java.net.URI
import java.net.URLDecoder

/** `handsetbridge://pair?origin=<url-encoded origin>&code=<code>`; used to prefill, never to auto-submit. */
data class PairingLink(val origin: String, val code: String) {
    override fun toString(): String = "PairingLink(origin=$origin, code=[REDACTED])"

    companion object {
        // A partial code is already a valid URI. Only consume an edit once the
        // gateway's full v1 code (32 bytes, unpadded base64url) has arrived.
        internal fun parseInput(input: String): PairingLink? =
            parse(input)?.takeIf { GATEWAY_CODE.matches(it.code) }

        fun parse(input: String?): PairingLink? {
            val trimmed = input?.trim()?.trim('"', '\'', '<', '>') ?: return null
            if (trimmed.isEmpty() || trimmed.length > MAX_LINK_CHARS) return null
            val uri = try {
                URI(trimmed)
            } catch (_: Exception) {
                return null
            }
            if (!uri.scheme.equals("handsetbridge", ignoreCase = true) ||
                !uri.rawAuthority.equals("pair", ignoreCase = true) ||
                !uri.rawPath.isNullOrEmpty() || uri.rawFragment != null
            ) {
                return null
            }
            val fields = (uri.rawQuery ?: return null).split('&')
            if (fields.size != 2) return null
            val params = fields.associate { pair ->
                val index = pair.indexOf('=')
                if (index <= 0) return null
                decode(pair.substring(0, index)) to decode(pair.substring(index + 1))
            }
            val code = params["code"] ?: return null
            if (!PAIRING_CODE.matches(code)) return null
            val endpoint = try {
                PairingEndpoint.parse(params["origin"] ?: return null)
            } catch (_: PairingException) {
                return null
            }
            return PairingLink(PairingEndpoint.origin(endpoint), code)
        }

        // `+` is kept literal: pairing codes are URL-safe base64 and never contain a space.
        private fun decode(value: String): String =
            try {
                URLDecoder.decode(value.replace("+", "%2B"), "UTF-8")
            } catch (_: IllegalArgumentException) {
                value
            }

        private const val MAX_LINK_CHARS = 2048
        private val PAIRING_CODE = Regex("[A-Za-z0-9._+-]{1,$MAX_PAIRING_CODE_LENGTH}")
        private val GATEWAY_CODE = Regex("handsetbridge_pair_v1\\.[A-Za-z0-9_-]{43}")
    }
}
