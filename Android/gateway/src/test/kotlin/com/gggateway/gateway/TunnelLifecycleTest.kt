package com.gggateway.gateway

import io.netty.channel.DefaultChannelPromise
import io.netty.channel.embedded.EmbeddedChannel
import java.net.InetAddress
import java.util.Base64
import java.util.UUID
import kotlin.coroutines.CoroutineContext
import kotlin.test.Test
import kotlin.test.assertEquals
import kotlin.test.assertFalse
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineDispatcher
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout

class TunnelLifecycleTest {
    @Test fun queuedStopCannotCancelANewerStart() = runBlocking {
        val queued = CompletableDeferred<Runnable>()
        val paused = object : CoroutineDispatcher() {
            override fun dispatch(context: CoroutineContext, block: Runnable) {
                if (!queued.complete(block)) block.run()
            }
        }
        val dial = CompletableDeferred<DefaultChannelPromise>()
        val channel = EmbeddedChannel()
        val client = CloudflareTunnelClient(
            localPortProvider = { 18080 },
            edgeDiscoveryOverride = { listOf(TunnelEdgeEndpoint("127.0.0.1", 7844, listOf(InetAddress.getLoopbackAddress()))) },
            connectFutureOverride = { DefaultChannelPromise(channel).also { dial.complete(it) } },
        )
        val token = Base64.getEncoder().encodeToString(
            """{"a":"offline","t":"${UUID.randomUUID()}","s":"dGVzdA=="}""".toByteArray(),
        )
        val oldStop = launch(start = CoroutineStart.UNDISPATCHED) { client.stopOn(paused) }
        val cleanup = withTimeout(5_000) { queued.await() }
        try {
            val newerDial = try {
                client.start(token)
                withTimeout(5_000) { dial.await() }
            } finally {
                cleanup.run()
            }
            withTimeout(5_000) { oldStop.join() }
            assertFalse(newerDial.isDone)
            assertEquals(CloudflareTunnelPhase.CONNECTING, client.status.value.phase)
        } finally {
            client.stop()
            channel.finishAndReleaseAll()
        }
        assertEquals(CloudflareTunnelPhase.STOPPED, client.status.value.phase)
    }
}
