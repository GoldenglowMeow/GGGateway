package com.gggateway.app

import com.gggateway.gateway.CaptureSummary
import com.gggateway.gateway.GatewayConfig
import com.gggateway.gateway.GatewayPreferences
import java.time.Instant
import kotlin.test.Test
import kotlin.test.assertNotNull
import kotlin.test.assertNull
import kotlin.test.assertTrue
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.produceIn
import kotlinx.coroutines.flow.take
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout

class CaptureRecoveryTest {
    @Test fun recoveredSettingsRestartIdleCaptureExpiryWithAnUnchangedIndex() = runBlocking {
        val restored = CaptureSummary(createdAt = Instant.now().minusSeconds(300).toString())
        val captures = MutableStateFlow(listOf(restored))
        val preferences = MutableStateFlow(GatewayPreferences(config = GatewayConfig(captureHours = 1)))
        val unavailable = MutableStateFlow(true)
        withTimeout(5_000) {
            val delays = captureExpiryDelays(captures, preferences, unavailable).take(3).produceIn(this)
            assertNull(delays.receive())
            unavailable.value = false
            assertTrue(assertNotNull(delays.receive()) in 1L..3_600_000L)
            unavailable.value = true
            assertNull(delays.receive())
        }
    }
}
