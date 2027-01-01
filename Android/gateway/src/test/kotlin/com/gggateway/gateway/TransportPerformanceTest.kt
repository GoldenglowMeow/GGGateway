package com.gggateway.gateway

import java.io.ByteArrayInputStream
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.JsonArray
import okio.Buffer
import kotlin.test.Test
import kotlin.test.assertContentEquals
import kotlin.test.assertEquals
import kotlin.test.assertFailsWith
import kotlin.test.assertFalse
import kotlin.test.assertNull
import kotlin.test.assertTrue

class TransportPerformanceTest {
    @Test fun segmentedRequestIsRepeatableAndByteIdentical() {
        val unicode = "x".repeat(2047) + "🙂\"\\\r\n\t\u0000" + "图".repeat(4096)
        val image = "/9j/".repeat(200_000)
        val array = wireList(
            value("models/test"), wireList(wireList(wire(2 to wireList(value("image/jpeg"), value(image))))),
            objectOf("k\"\\\t" to value(unicode)), parseJson("[1e-12,1.230000,9223372036854775808,false,null]"),
        )
        val expected = array.toString().toByteArray()
        val body = WireEncoder.requestBody(array)
        assertEquals(expected.size.toLong(), body.contentLength())
        assertEquals("application/json+protobuf; charset=utf-8", body.contentType().toString())
        assertFalse(body.isOneShot())
        repeat(2) {
            val sink = Buffer()
            body.writeTo(sink)
            assertContentEquals(expected, sink.readByteArray())
        }
        val generation = WireEncoder.requestBody(array, oneShot = true)
        assertTrue(generation.isOneShot())
        assertEquals(body.contentLength(), generation.contentLength())
        assertContentEquals(expected, Buffer().also(generation::writeTo).readByteArray())
    }

    @Test fun digestHonorsEmptyPartsAndSurrogateBoundaries() {
        val text = "a".repeat(16_383) + "🙂中文"
        val image = "/9j/".repeat(70_000)
        val parts = wireList(wire(1 to value(text)), wire(10 to value("ignored")), wire(2 to wireList(value("image/jpeg"), value(image))))
        val turns = wireList(wireList(parts), wireList(wireList(JsonArray(emptyList()))))
        assertEquals(shaHex("SHA-256", "$text  $image "), WireEncoder.contentDigest(wire(1 to turns)))
        assertEquals(shaHex("SHA-256", ""), WireEncoder.contentDigest(JsonArray(emptyList())))
    }

    @Test fun framesSurviveEveryBoundaryAndMalformedTailsFail() = runBlocking {
        fun frame(text: String) = wire(0 to wireList(wire(0 to wireList(wireList(wire(1 to value(text))), value("model")), 1 to value(1))))
        val special = "中文🙂\"\\\\\\\"]}{}[\r\n"
        val long = "x".repeat(65_532) + special.repeat(2_000)
        for (size in listOf(1, 2, 9, 65_536)) {
            val first = if (size <= 2) special else long
            val bytes = (")]}'\n" + wireList(wireList(frame(first), frame(special)), wireList(value(0)))).toByteArray()
            val source = object : ByteArrayInputStream(bytes) {
                override fun read(b: ByteArray, off: Int, len: Int) = super.read(b, off, minOf(size, len))
            }
            val decoded = mutableListOf<String?>()
            WireDecoder().consume(source) { decoded.add(it.parts.single()["text"].text) }
            assertEquals(listOf<String?>(first, special), decoded)
        }
        for (broken in listOf("[[[\"incomplete", "[[[" + "[".repeat(256), "[[[]]")) {
            assertFailsWith<GatewayFailure> { WireDecoder().consume(broken.byteInputStream()) {} }
        }
    }

    @Test fun interpreterCacheEvictsLeastRecentlyUsed() = runBlocking {
        val cache = WaaInterpreterCache()
        val bodies = (1..5).map { "script-$it" }
        val hashes = bodies.map { WaaProtocol.sha256Base64Url(it.toByteArray()) }
        repeat(4) { cache.store(bodies[it], hashes[it]) }
        assertEquals(bodies[0], cache.load(hashes[0]))
        cache.store(bodies[4], hashes[4])
        assertNull(cache.load(hashes[1]))
        assertEquals(bodies[0], cache.load(hashes[0]))
    }
}
