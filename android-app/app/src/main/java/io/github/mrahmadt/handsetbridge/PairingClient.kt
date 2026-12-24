package io.github.mrahmadt.handsetbridge

import org.json.JSONException
import org.json.JSONObject
import java.io.ByteArrayOutputStream
import java.io.IOException
import java.io.InputStream
import java.net.URI
import java.net.URL
import java.time.Instant
import java.util.UUID
import javax.net.ssl.HttpsURLConnection

internal const val MAX_PAIRING_CODE_LENGTH = 256

data class PairingRequest(
    val gatewayUrl: String,
    val pairingCode: String,
    val deviceName: String,
    val historyDays: Int = 90,
    /** Lets the gateway recognise a retry of the same pairing after a lost response. */
    val requestId: String? = null,
) {
    override fun toString(): String =
        "PairingRequest(gatewayUrl=[REDACTED], pairingCode=[REDACTED], deviceName=$deviceName, historyDays=$historyDays)"
}

data class PairingCredentials(
    val deviceId: String,
    val deviceToken: String,
    val streamId: String,
    val historyDays: Int,
    val windowStart: Instant,
    /** `https://host[:port]` the phone paired with; blank only for credentials stored by v0.1. */
    val origin: String = "",
) {
    override fun toString(): String =
        "PairingCredentials(deviceId=$deviceId, deviceToken=[REDACTED], streamId=$streamId, historyDays=$historyDays, windowStart=$windowStart, origin=$origin)"
}

data class PairingHttpResponse(val status: Int, val body: String) {
    override fun toString(): String =
        "PairingHttpResponse(status=$status, body=[REDACTED])"
}

fun interface PairingTransport {
    fun post(endpoint: URL, body: ByteArray): PairingHttpResponse
}

class PairingException(message: String) : Exception(message)

class PairingClient(
    private val transport: PairingTransport = HttpsPairingTransport(),
) {
    fun pair(request: PairingRequest): PairingCredentials {
        val endpoint = PairingEndpoint.parse(request.gatewayUrl)
        validateRequest(request)

        val json = JSONObject()
            .put("pairing_code", request.pairingCode.trim())
            .put("device_name", request.deviceName.trim())
            .put("history_days", request.historyDays)
        request.requestId?.let { json.put("request_id", it) }
        val body = json.toString().toByteArray(Charsets.UTF_8)

        val response = try {
            transport.post(endpoint, body)
        } catch (_: IOException) {
            throw PairingException(
                "The connection failed; pairing may have completed. Check the gateway before retrying.",
            )
        }

        if (response.status != HttpsURLConnection.HTTP_OK) {
            val message = when (response.status) {
                HttpsURLConnection.HTTP_UNAUTHORIZED ->
                    "The pairing code is invalid or expired. Create a new code on the gateway."
                else -> "The gateway could not complete pairing (HTTP ${response.status})."
            }
            throw PairingException(message)
        }

        return parseResponse(response.body, request.historyDays, PairingEndpoint.origin(endpoint))
    }

    private fun validateRequest(request: PairingRequest) {
        val name = request.deviceName.trim()
        if (request.pairingCode.isBlank() || request.pairingCode.length > MAX_PAIRING_CODE_LENGTH) {
            throw PairingException("Enter a valid pairing code.")
        }
        if (name.isEmpty() || name.toByteArray(Charsets.UTF_8).size > MAX_DEVICE_NAME_BYTES ||
            name.any { it.code < 0x20 || it.code == 0x7f }
        ) {
            throw PairingException("Device name must be 1–128 UTF-8 bytes without control characters.")
        }
        if (request.historyDays !in 1..MAX_HISTORY_DAYS) {
            throw PairingException("History must be between 1 and 36,500 days.")
        }
    }

    private fun parseResponse(body: String, expectedHistoryDays: Int, origin: String): PairingCredentials {
        try {
            if (body.toByteArray(Charsets.UTF_8).size > MAX_RESPONSE_BYTES) {
                throw PairingException("The gateway returned an oversized pairing response.")
            }
            val json = JSONObject(body)
            val deviceId = json.requiredString("device_id")
            val deviceToken = json.requiredString("device_token")
            val streamId = json.requiredString("stream_id")
            val historyDays = json.requiredInt("history_days")
            val windowStart = Instant.parse(json.requiredString("window_start"))

            if (!DEVICE_ID.matches(deviceId) ||
                !DEVICE_TOKEN.matches(deviceToken) ||
                !deviceToken.startsWith("handsetbridge_d1.$deviceId.") ||
                !UUID_ID.matches(streamId) ||
                historyDays != expectedHistoryDays
            ) {
                throw PairingException("The gateway returned invalid pairing credentials.")
            }

            return PairingCredentials(deviceId, deviceToken, streamId, historyDays, windowStart, origin)
        } catch (error: PairingException) {
            throw error
        } catch (_: JSONException) {
            throw PairingException("The gateway returned an invalid pairing response.")
        } catch (_: RuntimeException) {
            throw PairingException("The gateway returned an invalid pairing response.")
        }
    }

    private fun JSONObject.requiredString(key: String): String =
        opt(key) as? String ?: throw PairingException("The gateway returned an invalid pairing response.")

    private fun JSONObject.requiredInt(key: String): Int {
        val value = opt(key) as? Number
            ?: throw PairingException("The gateway returned an invalid pairing response.")
        val intValue = value.toInt()
        if (value.toDouble() != intValue.toDouble()) {
            throw PairingException("The gateway returned an invalid pairing response.")
        }
        return intValue
    }

    private companion object {
        const val MAX_DEVICE_NAME_BYTES = 128
        const val MAX_HISTORY_DAYS = 36_500
        const val MAX_RESPONSE_BYTES = 8 * 1024
        val DEVICE_ID = Regex("[0-9a-f]{32}")
        val DEVICE_TOKEN = Regex("handsetbridge_d1\\.[0-9a-f]{32}\\.[A-Za-z0-9_-]{43}")
        val UUID_ID =
            Regex("[0-9a-f]{8}-[0-9a-f]{4}-[1-8][0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}")
    }
}

internal object PairingEndpoint {
    fun origin(endpoint: URL): String {
        val port = if (endpoint.port == -1) "" else ":${endpoint.port}"
        return "https://${endpoint.host.lowercase()}$port"
    }

    fun parse(input: String): URL {
        val uri = try {
            URI(input.trim())
        } catch (_: Exception) {
            throw PairingException("Enter a valid HTTPS gateway URL.")
        }
        if (!uri.scheme.equals("https", ignoreCase = true) ||
            uri.host.isNullOrBlank() ||
            uri.userInfo != null ||
            uri.query != null ||
            uri.fragment != null ||
            uri.path !in listOf("", "/") ||
            uri.port !in -1..65535
        ) {
            throw PairingException("Gateway URL must be an HTTPS origin without a path, query, or credentials.")
        }
        return try {
            uri.resolve("/phone/pair").toURL()
        } catch (_: Exception) {
            throw PairingException("Enter a valid HTTPS gateway URL.")
        }
    }
}

private class HttpsPairingTransport : PairingTransport {
    override fun post(endpoint: URL, body: ByteArray): PairingHttpResponse {
        val connection = endpoint.openConnection() as? HttpsURLConnection
            ?: throw IOException("Pairing requires HTTPS.")
        connection.connectTimeout = CONNECT_TIMEOUT_MILLIS
        connection.readTimeout = READ_TIMEOUT_MILLIS
        connection.instanceFollowRedirects = false
        connection.requestMethod = "POST"
        connection.doOutput = true
        connection.setRequestProperty("Content-Type", "application/json; charset=utf-8")
        connection.setRequestProperty("Accept", "application/json")
        connection.setRequestProperty("Cache-Control", "no-store")
        return try {
            connection.outputStream.use { it.write(body) }
            val status = connection.responseCode
            val stream = if (status in 200..299) connection.inputStream else connection.errorStream
            val responseBody = stream?.use { readLimited(it, MAX_RESPONSE_BYTES) }.orEmpty()
            PairingHttpResponse(status, responseBody)
        } finally {
            connection.disconnect()
        }
    }

    private fun readLimited(input: InputStream, limit: Int): String {
        val output = ByteArrayOutputStream()
        val buffer = ByteArray(1024)
        while (true) {
            val count = input.read(buffer)
            if (count < 0) break
            if (output.size() + count > limit) {
                throw IOException("Pairing response exceeds the size limit.")
            }
            output.write(buffer, 0, count)
        }
        return output.toString(Charsets.UTF_8.name())
    }

    private companion object {
        const val CONNECT_TIMEOUT_MILLIS = 10_000
        const val READ_TIMEOUT_MILLIS = 10_000
        const val MAX_RESPONSE_BYTES = 8 * 1024
    }
}
