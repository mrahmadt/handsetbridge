package io.github.mrahmadt.handsetbridge.app

import android.app.Application

class BridgeApp : Application() {
    lateinit var graph: BridgeGraph
        private set

    override fun onCreate() {
        super.onCreate()
        graph = BridgeGraph(this)
    }
}
