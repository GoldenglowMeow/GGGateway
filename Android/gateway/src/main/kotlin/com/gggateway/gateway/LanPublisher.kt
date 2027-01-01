package com.gggateway.gateway

import java.io.IOException
import java.net.DatagramPacket
import java.net.Inet4Address
import java.net.InetAddress
import java.net.InetSocketAddress
import java.net.MulticastSocket
import java.net.NetworkInterface
import java.net.SocketTimeoutException
import kotlin.random.Random
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.awaitCancellation
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.delay
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.SharingStarted
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.channelFlow
import kotlinx.coroutines.flow.collectLatest
import kotlinx.coroutines.flow.conflate
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.emptyFlow
import kotlinx.coroutines.flow.flowOn
import kotlinx.coroutines.flow.map
import kotlinx.coroutines.flow.shareIn
import kotlinx.coroutines.launch

enum class LanNamePhase(val hint: String?, val warning: Boolean = false) {
    STOPPED("服务启动后生效"), WAITING("等待局域网连接"), PUBLISHING("正在发布…"), READY(null),
    CONFLICT("域名已被其他设备使用", true), FAILED("域名发布失败，可使用 IP 地址访问", true),
}

data class LanNameStatus(
    val phase: LanNamePhase = LanNamePhase.STOPPED,
    val hostname: String? = null,
    val ip: String? = null,
)

private data class LanLink(val name: String, val index: Int, val ip: Inet4Address, val bits: Int, val priority: Int) {
    fun contains(source: InetAddress): Boolean {
        if (source !is Inet4Address || bits !in 1..32) return false
        val local = ip.address
        val remote = source.address
        return local.indices.all { i ->
            val mask = (0xff shl (8 - (bits - 8 * i).coerceIn(0, 8))) and 0xff
            ((local[i].toInt() xor remote[i].toInt()) and mask) == 0
        }
    }
}

private fun preferredLanLink(): LanLink? = runCatching {
    val interfaces = NetworkInterface.getNetworkInterfaces() ?: return null
    val candidates = mutableListOf<LanLink>()
    while (interfaces.hasMoreElements()) {
        val iface = interfaces.nextElement()
        val name = iface.name?.lowercase() ?: continue
        if (!iface.isUp || iface.isLoopback) continue
        if (name.startsWith("rmnet") || name.startsWith("ccmni") || name.startsWith("pdp") ||
            name.startsWith("wwan") || name.startsWith("dummy")) continue
        val priority = when {
            name.startsWith("wlan") -> 0
            name.startsWith("swlan") || name.startsWith("ap") -> 1
            name.startsWith("eth") || name.startsWith("rndis") || name.startsWith("usb") -> 2
            else -> 3 // Private VPN URLs remain usable via IP, never publish on the VPN.
        }
        for (binding in iface.interfaceAddresses) {
            val address = binding.address as? Inet4Address ?: continue
            if (isPrivateLanIPv4(address.hostAddress ?: continue)) {
                candidates.add(LanLink(iface.name, iface.index, address, binding.networkPrefixLength.toInt(), priority))
            }
        }
    }
    candidates.minWithOrNull(compareBy({ it.priority }, { it.name }, { it.ip.hostAddress }))
}.getOrNull()

fun preferredLanIPv4(): String? = preferredLanLink()?.ip?.hostAddress

// Tethering interfaces can change without being reported as Android Networks.
// Keep refreshing only while a foreground address view or the publisher is active.
internal fun lanRefreshes(events: Flow<Unit>, intervalMs: Long = 15_000L): Flow<Unit> = channelFlow {
    launch { events.collect { send(Unit) } }
    while (true) {
        send(Unit)
        delay(intervalMs)
    }
}.conflate()

/** Inject platform network notifications and the Wi-Fi multicast lock from the Android service. */
class LanPublisher(
    networkChanges: Flow<Unit> = emptyFlow(),
    scope: CoroutineScope? = null,
    private val multicastLock: () -> AutoCloseable = { AutoCloseable {} },
) {
    // Event collection and a blocking multicast read need independent capacity
    // even while ordinary upstream reads occupy every default I/O thread.
    internal val dispatcher = Dispatchers.IO.limitedParallelism(2, "gg-lan")
    private val signals = lanRefreshes(networkChanges).let {
        if (scope == null) it else it.shareIn(scope, SharingStarted.WhileSubscribed(), replay = 1)
    }
    val addresses = signals.map { preferredLanIPv4() }.distinctUntilChanged().flowOn(dispatcher)
    private val updates = MutableStateFlow(LanNameStatus())
    val status = updates.asStateFlow()

    internal suspend fun run(state: GatewayState, logs: RuntimeLogStore) {
        try {
            state.state.map { it.config.run { lanHostLabel.takeIf { allowLan && mdnsEnabled } } }
                .distinctUntilChanged().collectLatest { label ->
                    updates.value = LanNameStatus()
                    if (label == null) return@collectLatest
                    signals.map { preferredLanLink()?.takeIf { it.priority < 3 && it.bits in 1..32 } }
                        .distinctUntilChanged().collectLatest { link ->
                            if (link == null) {
                                updates.value = LanNameStatus(LanNamePhase.WAITING)
                            } else {
                                // collectLatest starts its action undispatched. A blocking
                                // receive here would prevent even the next network event.
                                coroutineScope {
                                    launch(dispatcher) { publish(label, link, logs) }
                                }
                            }
                        }
                }
        } finally {
            updates.value = LanNameStatus()
        }
    }

    private suspend fun publish(label: String, link: LanLink, logs: RuntimeLogStore) {
        val record = MdnsRecord(label, link.ip.address)
        while (true) {
            currentCoroutineContext().ensureActive()
            updates.value = LanNameStatus(LanNamePhase.PUBLISHING)
            try {
                val iface = NetworkInterface.getByIndex(link.index) ?: throw IOException("网卡不可用")
                val lock = if (link.priority < 2) multicastLock() else null
                lock.use {
                    MulticastSocket(null).use { socket ->
                        val group = InetSocketAddress(InetAddress.getByName("224.0.0.251"), MdnsRecord.PORT)
                        socket.reuseAddress = true
                        socket.bind(InetSocketAddress(MdnsRecord.PORT))
                        socket.networkInterface = iface
                        socket.timeToLive = 255
                        socket.joinGroup(group, iface)
                        respond(socket, group, link, record, logs)
                    }
                }
                currentCoroutineContext().ensureActive()
                updates.value = LanNameStatus(LanNamePhase.CONFLICT)
                logs.log("mDNS", "${record.hostname} 已被其他设备使用", LogLevel.WARN)
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (error: Exception) {
                currentCoroutineContext().ensureActive()
                updates.value = LanNameStatus(LanNamePhase.FAILED)
                logs.log("mDNS", "域名发布失败（${error.javaClass.simpleName}）", LogLevel.WARN)
            }
            delay(60_000)
        }
    }

    // Only the probe/announcement phase has a timeout. Wake a blocked receive
    // by closing the socket on cancellation, after sending the TTL-zero goodbye.
    private suspend fun respond(
        socket: MulticastSocket, group: InetSocketAddress, link: LanLink, record: MdnsRecord, logs: RuntimeLogStore,
    ) = coroutineScope {
        val packet = DatagramPacket(ByteArray(9000), 9000)
        var ready = false
        val sendLock = Any()
        fun send(data: ByteArray, target: InetSocketAddress = group) {
            socket.send(DatagramPacket(data, data.size, target))
        }
        val close = launch(cleanupDispatcher, start = CoroutineStart.UNDISPATCHED) {
            try { awaitCancellation() } finally {
                synchronized(sendLock) {
                    if (ready) runCatching { send(record.goodbye) }
                    socket.close()
                }
            }
        }
        try {
            var sent = 0
            var next = System.nanoTime() + Random.nextLong(250_000_000L)
            while (true) {
                currentCoroutineContext().ensureActive()
                val remaining = next - System.nanoTime()
                if (sent < 5 && remaining <= 0) {
                    synchronized(sendLock) {
                        send(if (sent < 3) record.probe else record.announcement)
                        if (sent == 3) {
                            ready = true
                            updates.value = LanNameStatus(LanNamePhase.READY, record.hostname, link.ip.hostAddress)
                            logs.log("mDNS", "${record.hostname} 已发布 · ${link.ip.hostAddress}")
                        }
                    }
                    next = System.nanoTime() + if (sent < 3) 250_000_000L else 1_000_000_000L
                    sent++
                    if (sent == 5) socket.soTimeout = 0
                    continue
                }
                if (sent < 5) socket.soTimeout = (remaining / 1_000_000).toInt().coerceAtLeast(1)
                packet.length = packet.data.size
                try { socket.receive(packet) } catch (_: SocketTimeoutException) { continue }
                if (packet.port == 0 || !link.contains(packet.address)) continue
                val result = record.inspect(packet.data, packet.length, packet.port, ready)
                synchronized(sendLock) {
                    when (result.action) {
                        MdnsRecord.Action.CONFLICT -> return@coroutineScope
                        MdnsRecord.Action.MULTICAST -> send(record.announcement)
                        MdnsRecord.Action.UNICAST, MdnsRecord.Action.LEGACY ->
                            runCatching { send(requireNotNull(result.bytes), InetSocketAddress(packet.address, packet.port)) }
                        MdnsRecord.Action.IGNORE -> Unit
                    }
                }
            }
        } finally { close.cancel() }
    }
}
