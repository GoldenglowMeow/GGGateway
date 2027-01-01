package com.gggateway.app

import com.gggateway.gateway.GatewayPhase
import kotlinx.coroutines.flow.MutableStateFlow

/** The listener may still be stopping the previous run or rebinding to a new port. */
internal fun serviceDisplayPhase(requested: Boolean, transitioning: Boolean, listener: GatewayPhase) = when {
    !requested -> GatewayPhase.STOPPED
    transitioning || listener != GatewayPhase.RUNNING -> GatewayPhase.STARTING
    else -> GatewayPhase.RUNNING
}

/** Main-thread service requests can arrive before the previous run finishes shutting down. */
internal class ServiceCommands(initialId: Long) {
    val requested = MutableStateFlow(false)
    val transitioning = MutableStateFlow(false)
    private var current = initialId
    private var next = initialId

    fun isCurrent(id: Long) = current == id

    fun submit(start: Boolean, dispatch: (Long) -> Unit) {
        if (requested.value == start) return
        val previous = current
        val wasTransitioning = transitioning.value
        val id = select(start)
        try {
            dispatch(id)
        } catch (error: Exception) {
            if (isCurrent(id)) {
                current = previous
                requested.value = !start
                transitioning.value = wasTransitioning
            }
            throw error
        }
    }

    fun stop() = select(false)

    fun stopFromNotification(source: Long): Long? =
        if (requested.value && isCurrent(source)) stop() else null

    private fun select(start: Boolean): Long {
        current = ++next
        requested.value = start
        transitioning.value = start
        return current
    }
}
