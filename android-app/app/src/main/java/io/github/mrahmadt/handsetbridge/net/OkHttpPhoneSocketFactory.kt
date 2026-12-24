package io.github.mrahmadt.handsetbridge.net

import okhttp3.HttpUrl.Companion.toHttpUrlOrNull
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.Response
import okhttp3.WebSocket
import okhttp3.WebSocketListener
import java.util.concurrent.TimeUnit

/** OkHttp WSS transport: `Authorization: Bearer`, 25 s pings, text frames only. */
class OkHttpPhoneSocketFactory(
    baseClient: OkHttpClient = OkHttpClient(),
) : PhoneSocketFactory {
    private val client: OkHttpClient = baseClient.newBuilder()
        .pingInterval(PING_INTERVAL_SECONDS, TimeUnit.SECONDS)
        .connectTimeout(10, TimeUnit.SECONDS)
        .readTimeout(20, TimeUnit.SECONDS)
        .writeTimeout(20, TimeUnit.SECONDS)
        .retryOnConnectionFailure(false)
        .build()

    override fun open(origin: String, deviceToken: String, listener: PhoneSocketListener): PhoneSocket {
        val url = webSocketUrl(origin)
        val request = Request.Builder()
            .url(url)
            .header("Authorization", "Bearer $deviceToken")
            .build()
        val socket = client.newWebSocket(request, object : WebSocketListener() {
            override fun onOpen(webSocket: WebSocket, response: Response) = listener.onOpen()

            override fun onMessage(webSocket: WebSocket, text: String) = listener.onMessage(text)

            override fun onClosing(webSocket: WebSocket, code: Int, reason: String) {
                webSocket.close(code, "")
                listener.onClosed(code, reason)
            }

            override fun onClosed(webSocket: WebSocket, code: Int, reason: String) = listener.onClosed(code, reason)

            override fun onFailure(webSocket: WebSocket, t: Throwable, response: Response?) {
                val httpCode = response?.code
                response?.close()
                listener.onFailure(t, httpCode)
            }
        })
        return object : PhoneSocket {
            override fun send(text: String): Boolean = socket.send(text)
            override fun close(code: Int, reason: String) {
                socket.close(code, reason.take(100))
            }

            override fun cancel() = socket.cancel()
        }
    }

    companion object {
        const val PING_INTERVAL_SECONDS = 25L

        /** `https://host[:port]` → `https://host[:port]/phone/ws`; OkHttp upgrades https URLs itself. */
        fun webSocketUrl(origin: String): okhttp3.HttpUrl {
            val base = origin.trimEnd('/').toHttpUrlOrNull()
                ?: throw IllegalArgumentException("invalid gateway origin")
            require(base.isHttps) { "gateway origin must use https" }
            return base.newBuilder().encodedPath("/phone/ws").build()
        }
    }
}
