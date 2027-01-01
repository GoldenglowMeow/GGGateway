package com.gggateway.gateway

import java.nio.ByteBuffer
import kotlin.test.Test
import kotlin.test.assertEquals
import kotlin.test.assertFalse
import kotlin.test.assertNull
import kotlin.test.assertTrue
import com.gggateway.gateway.MdnsRecord.Action

class MdnsRecordTest {
    private val label = "gg-a7k2"
    private val mine = MdnsRecord(label, byteArrayOf(10, 0, 0, 17))
    private fun inspect(bytes: ByteArray, ready: Boolean = true, port: Int = 5353) =
        mine.inspect(bytes, bytes.size, port, ready)

    @Test fun labelValidationAndConfig() {
        for (invalid in listOf("", " ", "-a", "a-", "a.local", "a/b", "网关", "a".repeat(64))) {
            assertNull(LanName.normalize(invalid))
        }
        assertEquals("gg-a7k2", LanName.normalize(" GG-A7K2 "))
        val config = gatewayJson.decodeFromString<GatewayConfig>("{}")
        assertFalse(config.mdnsEnabled)
        assertTrue(config.lanHostLabel.matches(Regex("gg-[a-z0-9]{4}")))
        val withName = config.copy(mdnsEnabled = true, mdnsName = "unit").normalized()
        val loaded = gatewayJson.decodeFromString<GatewayConfig>(gatewayJson.encodeToString(withName))
        assertEquals("unit", loaded.lanHostLabel)
        assertEquals(config.lanHostLabel, loaded.copy(mdnsName = null).lanHostLabel)
    }

    @Test fun localHostChecksRequirePublishedLabel() {
        fun accepted(host: String, lan: Boolean = true, published: String? = mine.hostname) =
            isAllowedLocalHost(host, 18080, lan, publishedHost = published)
        assertTrue(accepted("GG-A7K2.local.:18080"))
        assertTrue(accepted("192.168.1.25:18080"))
        assertFalse(accepted("gg-a7k2.local:18080", published = null))
        assertFalse(accepted("gg-a7k2.local:18080", lan = false))
        assertFalse(accepted("gg-a7k2.local:18081"))
        assertFalse(accepted("gg-a7k2.local.invalid:18080"))
        assertFalse(accepted("other.local:18080"))
    }

    @Test fun multicastAndLegacyReplies() {
        val query = mine.probe.copyOf(mine.probe.size - 29).also {
            it[0] = 51; it[1] = 49
            it[9] = 0
            it[it.lastIndex - 2] = 1
        }
        assertEquals(Action.MULTICAST, inspect(query).action)
        assertEquals(Action.IGNORE, inspect(query, false).action)
        val legacy = inspect(query, port = 45678)
        assertEquals(Action.LEGACY, legacy.action)
        val reply = ByteBuffer.wrap(legacy.bytes!!)
        assertEquals(0x3331, reply.getShort(0).toInt())
        assertEquals(1, reply.getShort(4).toInt())
        assertEquals(10, reply.getInt(reply.limit() - 10))
        query[query.lastIndex - 1] = 0x80.toByte()
        assertEquals(Action.UNICAST, inspect(query).action)
        query[query.lastIndex - 2] = 28
        assertEquals(Action.IGNORE, inspect(query).action)
    }

    @Test fun conflictAndCompressedRecords() {
        val rival = MdnsRecord(label, byteArrayOf(10, 0, 0, 18))
        assertEquals(Action.IGNORE, inspect(mine.announcement).action)
        assertEquals(Action.IGNORE, inspect(rival.goodbye).action)
        assertEquals(Action.CONFLICT, inspect(rival.announcement).action)
        assertEquals(Action.CONFLICT, inspect(rival.probe, false).action)
        assertEquals(Action.IGNORE, rival.inspect(mine.probe, mine.probe.size, 5353, false).action)
        assertEquals(Action.MULTICAST, inspect(rival.probe).action)
        val compressed = rival.probe.copyOf(31) + byteArrayOf(0xc0.toByte(), 12) + rival.probe.takeLast(14)
        assertEquals(Action.CONFLICT, inspect(compressed, false).action)
        assertEquals(Action.IGNORE, inspect(compressed.copyOf(20)).action)
        val loop = compressed.clone().apply { this[12] = 0xc0.toByte(); this[13] = 12 }
        assertEquals(Action.IGNORE, inspect(loop).action)
        for (n in compressed.indices) assertEquals(Action.IGNORE, inspect(compressed.copyOf(n)).action)
    }
}
