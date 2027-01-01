package com.gggateway.app

import android.content.Context
import android.net.ConnectivityManager
import android.net.LinkProperties
import android.net.Network
import android.net.NetworkCapabilities
import android.net.NetworkRequest
import android.net.wifi.WifiManager
import com.gggateway.gateway.LanPublisher
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.channels.awaitClose
import kotlinx.coroutines.flow.callbackFlow
import kotlinx.coroutines.flow.conflate

internal fun androidLanPublisher(context: Context, scope: CoroutineScope): LanPublisher {
    // Listen to changes on the actual LAN even if a VPN is the default network.
    val changes = callbackFlow {
        val manager = context.getSystemService(ConnectivityManager::class.java)
        fun callback() = object : ConnectivityManager.NetworkCallback() {
            override fun onAvailable(network: Network) { trySend(Unit) }
            override fun onLost(network: Network) { trySend(Unit) }
            override fun onLinkPropertiesChanged(network: Network, linkProperties: LinkProperties) { trySend(Unit) }
        }
        val request = NetworkRequest.Builder()
            .addTransportType(NetworkCapabilities.TRANSPORT_WIFI)
            .addTransportType(NetworkCapabilities.TRANSPORT_ETHERNET)
            .build()
        val registered = mutableListOf<ConnectivityManager.NetworkCallback>()
        if (manager != null) {
            val lan = callback()
            val active = callback()
            if (runCatching { manager.registerNetworkCallback(request, lan) }.isSuccess) registered.add(lan)
            if (runCatching { manager.registerDefaultNetworkCallback(active) }.isSuccess) registered.add(active)
        }
        awaitClose {
            for (cb in registered) runCatching { manager?.unregisterNetworkCallback(cb) }
        }
    }.conflate()
    return LanPublisher(changes, scope) {
        val wifi = context.applicationContext.getSystemService(WifiManager::class.java)
        val lock = checkNotNull(wifi).createMulticastLock("GGGateway:mDNS")
        lock.setReferenceCounted(false)
        lock.acquire()
        AutoCloseable { if (lock.isHeld) lock.release() }
    }
}
