package io.github.mrahmadt.handsetbridge.net

/** Minimal socket surface so the connection logic is testable without a network. */
interface PhoneSocket {
    /** Queues a text frame; false if the socket is closed or the queue is full. */
    fun send(text: String): Boolean
    fun close(code: Int, reason: String)
    fun cancel()
}

interface PhoneSocketListener {
    fun onOpen()
    fun onMessage(text: String)
    fun onClosed(code: Int, reason: String)

    /** [httpCode] is set when the upgrade itself was answered with an HTTP error. */
    fun onFailure(error: Throwable, httpCode: Int?)
}

fun interface PhoneSocketFactory {
    fun open(origin: String, deviceToken: String, listener: PhoneSocketListener): PhoneSocket
}
