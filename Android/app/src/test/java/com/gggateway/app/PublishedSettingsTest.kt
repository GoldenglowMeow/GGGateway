package com.gggateway.app

import com.gggateway.gateway.GatewayPreferences
import kotlin.test.Test
import kotlin.test.assertEquals
import kotlin.test.assertFalse
import kotlin.test.assertNotEquals
import kotlin.test.assertTrue
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive

class PublishedSettingsTest {
    private val codec = Json { ignoreUnknownKeys = true; encodeDefaults = true; coerceInputValues = true }

    @Test fun singleKeyKeepsItsValueButDoesNotShareIdentityWithAnotherOldInstallation() {
        // v0.2.4 writes only apiKey, even after opening newer settings and editing the key.
        fun load(value: String) = codec.decodeFromString<GatewayPreferences>(
            """{"config":{"apiKey":"$value","port":24080,"saveCaptures":true,"captureHours":72}}""",
        ).preparedForUse()
        val first = load("fixture-first")
        val key = first.config.accessKeys.single()
        assertEquals("fixture-first", key.value)
        assertEquals(24080, first.config.port)
        assertEquals(72, first.config.captureHours)
        assertTrue(first.config.saveCaptures)
        assertFalse(first.config.keepReceiving)
        assertFalse(first.config.mdnsEnabled)

        val persisted = codec.encodeToString(first)
        assertEquals(key.value, codec.parseToJsonElement(persisted).jsonObject.getValue("config")
            .jsonObject.getValue("apiKey").jsonPrimitive.content)
        assertEquals(first, codec.decodeFromString<GatewayPreferences>(persisted).preparedForUse())
        assertNotEquals(key.id, load("fixture-second").config.accessKeys.single().id)
        assertTrue(load("").config.accessKeys.isEmpty())
    }
}
