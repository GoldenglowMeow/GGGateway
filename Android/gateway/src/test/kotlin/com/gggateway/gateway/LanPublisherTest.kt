package com.gggateway.gateway

import kotlin.test.Test
import kotlin.test.assertEquals
import kotlin.test.assertTrue
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.awaitCancellation
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.flow
import kotlinx.coroutines.flow.map
import kotlinx.coroutines.flow.take
import kotlinx.coroutines.flow.toList
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout

class LanPublisherTest {
    @Test fun systemNotificationRefreshesBeforeTheNextTimer() = runBlocking {
        var address: String? = "192.168.10.1"
        val initialRead = CompletableDeferred<Unit>()
        val updates = flow {
            initialRead.await()
            address = "192.168.11.1"
            emit(Unit)
        }
        val observed = withTimeout(3_000) {
            lanRefreshes(updates, intervalMs = 60_000).map {
                address.also { initialRead.complete(Unit) }
            }.distinctUntilChanged().take(2).toList()
        }
        assertEquals(listOf("192.168.10.1", "192.168.11.1"), observed)
    }

    @Test fun tetheringRefreshesWithoutSystemEventAndReleasesWatcher() = runBlocking {
        val closed = CompletableDeferred<Unit>()
        val silent = flow<Unit> {
            try { awaitCancellation() } finally { closed.complete(Unit) }
        }
        val addresses = listOf(null, "192.168.10.1", "192.168.11.1", null)
        var index = 0
        val observed = withTimeout(3_000) {
            lanRefreshes(silent, intervalMs = 20).map { addresses[index++] }.take(addresses.size).toList()
        }
        assertEquals(addresses, observed)
        assertTrue(closed.isCompleted)
    }
}
