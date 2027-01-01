package com.gggateway.app

import com.gggateway.gateway.GatewayPhase
import kotlin.test.Test
import kotlin.test.assertEquals
import kotlin.test.assertFailsWith
import kotlin.test.assertFalse
import kotlin.test.assertNotNull
import kotlin.test.assertNull
import kotlin.test.assertTrue

class ServiceControlsTest {
    @Test fun startupCleanupAndRebindShowTheSameStateOnBothPages() {
        for (listener in GatewayPhase.entries) {
            assertEquals(GatewayPhase.STOPPED, serviceDisplayPhase(false, false, listener))
            assertEquals(GatewayPhase.STARTING, serviceDisplayPhase(true, true, listener))
        }
        assertEquals(GatewayPhase.STARTING, serviceDisplayPhase(true, false, GatewayPhase.STOPPED))
        assertEquals(GatewayPhase.STARTING, serviceDisplayPhase(true, false, GatewayPhase.STARTING))
        assertEquals(GatewayPhase.RUNNING, serviceDisplayPhase(true, false, GatewayPhase.RUNNING))
    }

    @Test fun repeatedStartDuringInitializationNeverStopsTheService() {
        val commands = ServiceCommands(100)
        val submitted = mutableListOf<Long>()
        commands.submit(true) { submitted += it }
        commands.submit(true) { submitted += it }
        assertEquals(1, submitted.size)
        assertTrue(commands.requested.value)
        assertTrue(commands.transitioning.value)
        commands.transitioning.value = false
        commands.submit(true) { error("already requested") }
        commands.submit(false) { submitted += it }
        assertFalse(commands.requested.value)
        assertEquals(2, submitted.size)
    }

    @Test fun notificationStopsOnlyTheRunThatCreatedIt() {
        val commands = ServiceCommands(100)
        var old = 0L
        var current = 0L
        commands.submit(true) { old = it }
        commands.submit(false) {}
        commands.submit(true) { current = it }
        assertNull(commands.stopFromNotification(old))
        assertTrue(commands.isCurrent(current))
        assertTrue(commands.requested.value)
        val stop = assertNotNull(commands.stopFromNotification(current))
        assertTrue(commands.isCurrent(stop))
        assertFalse(commands.requested.value)
        assertNull(commands.stopFromNotification(current))
    }

    @Test fun rejectedStopKeepsOriginalCommandAndState() {
        val commands = ServiceCommands(100)
        var id = 0L
        commands.submit(true) { id = it }
        assertFailsWith<IllegalStateException> { commands.submit(false) { error("rejected") } }
        assertTrue(commands.transitioning.value)
        assertNotNull(commands.stopFromNotification(id))
    }

    @Test fun overlayDragAndRestoreUseTheSameRange() {
        val portrait = OverlayVerticalRange(2400, 138, 156)
        val landscape = OverlayVerticalRange(1080, 138, 156)
        for (y in listOf(138, 156, 1000, 2106, 2124)) {
            val saved = portrait.fraction(y)
            assertEquals(y.coerceIn(156, 2106), portrait.position(saved))
            assertTrue(landscape.position(saved) in 156..786)
        }
        assertEquals(156, landscape.position(portrait.fraction(156)))
        assertEquals(786, landscape.position(portrait.fraction(2106)))
        assertEquals(0, OverlayVerticalRange(100, 138, 156).position(1f))
    }
}
