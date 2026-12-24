package org.example.yana.probe

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.app.Service
import android.content.Intent
import android.content.pm.ServiceInfo
import android.database.ContentObserver
import android.net.ConnectivityManager
import android.net.Network
import android.os.Build
import android.os.Handler
import android.os.IBinder
import android.os.Looper
import android.os.SystemClock
import android.provider.Telephony
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.Response
import okhttp3.WebSocket
import okhttp3.WebSocketListener
import org.json.JSONException
import org.json.JSONObject
import java.net.URI
import java.util.concurrent.ScheduledFuture
import java.util.concurrent.TimeUnit
import kotlin.random.Random

class ProbeService : Service() {
    private val client = OkHttpClient.Builder()
        .pingInterval(30, TimeUnit.SECONDS)
        .connectTimeout(15, TimeUnit.SECONDS)
        .build()
    @Volatile private var alive = false
    private var socket: WebSocket? = null
    private var generation = 0L
    private var attempt = 0
    private var inFlight: Long? = null
    private var inFlightAt = 0L
    private var connected = false
    private var url = ""
    private var token = ""
    private var heartbeatAt = 0L
    private var tick: ScheduledFuture<*>? = null
    private var retry: ScheduledFuture<*>? = null
    private var scan: ScheduledFuture<*>? = null
    private val networkCallback = object : ConnectivityManager.NetworkCallback() {
        override fun onAvailable(network: Network) {
            ProbeRuntime.io.execute { ProbeRuntime.guarded { if (alive && url.isNotEmpty()) connect() } }
        }
        override fun onLost(network: Network) {
            ProbeRuntime.io.execute { ProbeRuntime.guarded { if (alive && url.isNotEmpty()) connect() } }
        }
    }
    private val observer = object : ContentObserver(Handler(Looper.getMainLooper())) {
        override fun onChange(selfChange: Boolean) {
            ProbeRuntime.io.execute {
                scan?.cancel(false)
                scan = ProbeRuntime.io.schedule({
                    ProbeRuntime.guarded {
                        if (alive) Capture.scan(applicationContext,
                            getSharedPreferences("probe", MODE_PRIVATE).getInt("days", 90))
                    }
                }, 1, TimeUnit.SECONDS)
            }
        }
    }

    override fun onCreate() {
        super.onCreate()
        val manager = getSystemService(NotificationManager::class.java)
        manager.createNotificationChannel(NotificationChannel("probe", "Yana probe connection", NotificationManager.IMPORTANCE_LOW))
        val open = PendingIntent.getActivity(this, 0, Intent(this, MainActivity::class.java),
            PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT)
        val notification = Notification.Builder(this, "probe")
            .setSmallIcon(android.R.drawable.stat_notify_sync)
            .setContentTitle("Yana feasibility probe")
            .setContentText("Metadata capture active. Remote sending is unavailable.")
            .setContentIntent(open).setOngoing(true).build()
        if (Build.VERSION.SDK_INT >= 34) startForeground(1, notification, ServiceInfo.FOREGROUND_SERVICE_TYPE_REMOTE_MESSAGING)
        else startForeground(1, notification)
        alive = true
        ProbeRuntime.serviceRunning = true
        getSharedPreferences("probe", MODE_PRIVATE).edit().putBoolean("capture", true).apply()
        contentResolver.registerContentObserver(Telephony.Sms.CONTENT_URI, true, observer)
        getSystemService(ConnectivityManager::class.java).registerDefaultNetworkCallback(networkCallback)
        tick = ProbeRuntime.io.scheduleWithFixedDelay({
            ProbeRuntime.guarded {
                if (connected && alive) {
                    if (inFlight != null && SystemClock.elapsedRealtime() - inFlightAt > 15000) {
                        connect()
                    } else {
                        val store = ProbeStore.get(this)
                        if (store.next() == null && SystemClock.elapsedRealtime() - heartbeatAt >= 30000) {
                            store.event("heartbeat")
                            heartbeatAt = SystemClock.elapsedRealtime()
                        }
                        flush()
                    }
                }
            }
        }, 1, 1, TimeUnit.SECONDS)
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        val endpoint = intent?.getStringExtra("url").orEmpty()
        val credential = intent?.getStringExtra("token").orEmpty()
        ProbeRuntime.io.execute {
            ProbeRuntime.guarded {
                val uri = URI(endpoint)
                require(uri.scheme == "wss" && !uri.host.isNullOrBlank() && uri.path == "/probe" &&
                    uri.rawUserInfo == null && uri.rawQuery == null && uri.rawFragment == null)
                require(credential.length >= 32)
                url = endpoint
                token = credential
                attempt = 0
                connect()
            }
        }
        return START_NOT_STICKY
    }

    private fun connect() {
        if (!alive) return
        retry?.cancel(false)
        generation++
        val current = generation
        socket?.cancel()
        connected = false
        inFlight = null
        ProbeRuntime.status = "Connecting using WSS; no remote send endpoint."
        socket = client.newWebSocket(Request.Builder().url(url)
            .header("Authorization", "Bearer $token").build(), object : WebSocketListener() {
            override fun onOpen(webSocket: WebSocket, response: Response) {
                ProbeRuntime.io.execute {
                    ProbeRuntime.guarded {
                        if (!alive || current != generation) {
                            webSocket.cancel()
                        } else {
                            connected = true
                            attempt = 0
                            ProbeRuntime.status = "Connected. Durable metadata receipts enabled."
                            flush()
                        }
                    }
                }
            }

            override fun onMessage(webSocket: WebSocket, text: String) {
                ProbeRuntime.io.execute {
                    ProbeRuntime.guarded {
                        if (!alive || current != generation) return@guarded
                        try {
                            val ack = JSONObject(text)
                            val seq = ack.getLong("ack")
                            val store = ProbeStore.get(this@ProbeService)
                            if (ack.length() != 3 || ack.getInt("v") != 1 ||
                                ack.getString("stream_id") != store.stream() || seq != inFlight) {
                                ProbeRuntime.fail("Sink sent an unexpected acknowledgement; telemetry retained.")
                                connect()
                            } else {
                                store.ack(seq)
                                inFlight = null
                                flush()
                            }
                        } catch (_: JSONException) {
                            ProbeRuntime.fail("Sink returned invalid JSON; telemetry retained.")
                            connect()
                        }
                    }
                }
            }

            override fun onFailure(webSocket: WebSocket, t: Throwable, response: Response?) {
                disconnected(current, response?.code)
            }

            override fun onClosed(webSocket: WebSocket, code: Int, reason: String) = disconnected(current, null)
            override fun onClosing(webSocket: WebSocket, code: Int, reason: String) {
                webSocket.close(code, null)
            }
        })
    }

    private fun disconnected(current: Long, httpCode: Int?) {
        ProbeRuntime.io.execute {
            if (!alive || current != generation) return@execute
            connected = false
            inFlight = null
            if (httpCode == 401 || httpCode == 403) {
                ProbeRuntime.status = "Authentication rejected. Stop, correct the token, and start again."
            } else {
                val bound = minOf(60, 1 shl minOf(attempt++, 6))
                val delay = Random.nextLong(1000, bound * 1000L + 1001)
                ProbeRuntime.status = "Disconnected (TLS/network). Retry in ${delay / 1000}s; telemetry retained."
                retry = ProbeRuntime.io.schedule({ ProbeRuntime.guarded { connect() } }, delay, TimeUnit.MILLISECONDS)
            }
        }
    }

    private fun flush() {
        if (!alive || !connected || inFlight != null) return
        val next = ProbeStore.get(this).next() ?: return
        if (socket?.send(next.second) == true) {
            inFlight = next.first
            inFlightAt = SystemClock.elapsedRealtime()
        } else connect()
    }

    override fun onDestroy() {
        alive = false
        ProbeRuntime.serviceRunning = false
        getSharedPreferences("probe", MODE_PRIVATE).edit().putBoolean("capture", false).apply()
        contentResolver.unregisterContentObserver(observer)
        getSystemService(ConnectivityManager::class.java).unregisterNetworkCallback(networkCallback)
        tick?.cancel(false)
        ProbeRuntime.io.execute {
            retry?.cancel(false)
            scan?.cancel(false)
            generation++
            socket?.cancel()
            token = ""
            ProbeRuntime.status = "Stopped. Pending telemetry retained locally."
            client.dispatcher.executorService.shutdown()
            client.connectionPool.evictAll()
        }
        super.onDestroy()
    }

    override fun onBind(intent: Intent?): IBinder? = null
}
