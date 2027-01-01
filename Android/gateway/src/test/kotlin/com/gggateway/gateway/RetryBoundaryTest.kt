package com.gggateway.gateway

import com.sun.net.httpserver.HttpServer
import java.io.ByteArrayInputStream
import java.io.EOFException
import java.net.InetSocketAddress
import java.nio.file.Files
import java.util.concurrent.atomic.AtomicInteger
import kotlin.test.Test
import kotlin.test.assertEquals
import kotlin.test.assertFailsWith
import kotlin.test.assertFalse
import kotlin.test.assertTrue
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.JsonObject

class RetryBoundaryTest {
    private val model = "gemini-4-neon"
    private val signature = { token: String ->
        val part = wire(14 to value(token))
        wire(0 to wireList(wire(0 to wireList(wireList(part), value("model")))))
    }

    private fun daily(vararg names: String): String {
        val type = "type.googleapis.com/google.internal.alkali.applications.makersuite.v1.GeminiApiErrorDetails"
        val details = names.map { name ->
            val limit = wire(4 to value("GenerateRequestsPerProjectPerUserPerModelPerDay"),
                5 to wireList(wireList(value("model"), value(name))))
            wireList(value(type), wire(28 to wireList(wireList(limit))))
        }
        return wireList(value(8), value("Quota exceeded"), kotlinx.serialization.json.JsonArray(details)).toString()
    }

    @Test fun retryKeepsOriginalQuotaAndOnlySuccessfulSignature() = runBlocking {
        val temp = Files.createTempDirectory("gateway-retry").toFile()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Default)
        val server = HttpServer.create(InetSocketAddress("127.0.0.1", 0), 0)
        val sends = AtomicInteger()
        val fail = wireList(wireList(signature("discard"), frame(null, 1, Usage(900, 100, total = 1000))),
            wireList(value(14), value("Unavailable"))).toString()
        server.createContext("/GenerateContent") { exchange ->
            exchange.requestBody.use { it.readBytes() }
            val (code, body) = when (sends.incrementAndGet()) {
                1 -> 429 to daily("gemini-4-carbon", model)
                2 -> 200 to fail
                else -> 200 to batch(signature("keep"), frame("ok", 1, Usage(12, 7, total = 19)))
            }
            val bytes = body.toByteArray()
            exchange.sendResponseHeaders(code, bytes.size.toLong())
            exchange.responseBody.use { it.write(bytes) }
        }
        val config = GatewayConfig(autoRetry = true, retryCount = 2, retryIntervalMs = 0,
            retryPolicy = RetryPolicy().withRule(RetryCause.DAILY, RetryAction.RETRY))
        val account = Account(label = "fixture", signedIn = true, tier = AccountTier.ULTRA)
        val state = GatewayState(GatewayPreferences(config, listOf(account))) {}
        val signer = object : AccountSigner {
            override fun isEditing(accountId: String) = false
            override suspend fun material(account: Account) = SessionMaterial("SAPISID=fixture", "", 0, "Test", "fixture")
            override suspend fun sign(account: Account, digest: String, reload: Boolean, promptSample: String) =
                SignedRequest("!fixture", material(account))
            override suspend fun acceptCookies(account: Account, url: String, headers: List<String>) = Unit
        }
        val client = PlaygroundClient(state, signer, RuntimeLogStore(temp.resolve("logs"), { config }, scope),
            RawTrafficStore(temp.resolve("captures")) { config }, "http://127.0.0.1:${server.address.port}")
        val trace = InvocationTrace(InvocationStore(temp.resolve("calls")) { config }, InvocationRecord(upstreamModel = model))
        try {
            server.start()
            client.enable()
            val catalog = client.catalog()
            val spec = checkNotNull(catalog.resolve(model))
            val body = parseJson("""{"contents":[{"parts":[{"text":"hi"}]}]}""") as JsonObject
            val chunks = mutableListOf<GenerationChunk>()
            client.generate(spec, WireEncoder.encode(body, model), catalog, trace, null) { chunks.add(it) }
            assertEquals(3, sends.get())
            assertEquals(2, trace.record.retryCount)
            assertEquals(19L, trace.record.totalTokens)
            assertTrue(trace.record.quotaAttempts.orEmpty().any { it.hitRequestLimit })
            assertEquals(1000L, trace.record.quotaAttempts.orEmpty().single { it.countedCall }.tokens)
            val parts = chunks.flatMap { it.parts }
            assertEquals(listOf("keep"), parts.mapNotNull { it["thoughtSignature"].text })
            assertEquals("ok", parts.joinToString("") { it["text"].text.orEmpty() })
        } finally {
            client.stop()
            server.stop(0)
            scope.cancel()
            temp.deleteRecursively()
        }
    }

    @Test fun onlyContentAndBlocksCommitAndInvalidFramesAreRejected() = runBlocking {
        assertFalse(checkNotNull(WireDecoder().decode(signature("pending"))).commitsOutput)
        assertFalse(GenerationChunk(finish = "STOP").commitsOutput)
        assertTrue(GenerationChunk(finish = "SAFETY").commitsOutput)
        assertTrue(checkNotNull(WireDecoder().decode(frame("answer", null))).commitsOutput)
        val malformed = "[[${frame(null, 1)},[broken]],[0]]"
        assertFailsWith<UnexpectedUpstreamResponse> {
            WireDecoder().consume(malformed.byteInputStream()) {}
        }
        Unit
    }

    @Test fun errorBodyAndContinuationAccounting() {
        val body = daily("gemini-4-carbon", model)
        val damaged = object : ByteArrayInputStream(body.toByteArray()) {
            override fun read(bytes: ByteArray, off: Int, len: Int): Int =
                super.read(bytes, off, len).also { if (it == -1) throw EOFException() }
        }
        val denial = UpstreamFailure(429, readBounded(damaged, 65536, keepPartialOnError = true))
        assertEquals(RetryCause.DAILY, denial.retryCause(model, signing = false))
        val redirect = UpstreamFailure(302, "")
        assertEquals(502, redirect.status)
        assertEquals(RetryCause.OTHER, redirect.retryCause(model, signing = false))
        assertEquals(37L, Usage(12, 7, total = 30).appendRound(Usage(12, 7, total = 19)).total)
    }
}
