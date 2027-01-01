package com.gggateway.gateway

import java.nio.file.Files
import java.time.Instant
import java.util.UUID
import java.util.concurrent.atomic.AtomicLong
import kotlin.test.Test
import kotlin.test.assertEquals
import kotlin.test.assertFailsWith
import kotlin.test.assertFalse
import kotlin.test.assertNotNull
import kotlin.test.assertNull
import kotlin.test.assertTrue
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Job
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import okhttp3.OkHttpClient
import okhttp3.Request

class ResponseReplayTest {
    private val config = GatewayConfig(saveCaptures = true, keepReceiving = true, captureHours = 1)
    private val key = config.accessKeys.single()
    private val id = UUID.randomUUID().toString()

    private fun capture(protocol: ApiProtocol, delivery: Delivery, raw: String) = CapturedTraffic(
        summary = CaptureSummary(
            id = id, invocationId = id, category = CaptureCategory.CHAT, model = "fixture",
            protocolKind = protocol.label, delivery = delivery.label, responseSaved = true, httpStatus = 200,
            apiKeyId = key.id, keyVersion = key.version ?: key.id, createdAt = Instant.now().toString(),
        ),
        clientRawResponse = raw,
    )

    @Test fun onlySuccessfulUploadsCanDetach() = runBlocking {
        val dir = Files.createTempDirectory("gateway-upload-watch").toFile()
        val manager = ResponseReplay(GatewayState(GatewayPreferences(config)) {}, RawTrafficStore(dir) { config }, { true }, { 0 })
        val job = Job()
        val receiver = ReplayReceiver(manager, id, job)
        try {
            val call = OkHttpClient().newCall(Request.Builder().url("http://127.0.0.1/").tag(ReplayReceiver::class.java, receiver).build())
            val timings = UpstreamTimings()
            timings.callStart(call)
            assertFalse(receiver.disconnect())
            timings.requestBodyStart(call)
            assertFalse(receiver.disconnect())
            timings.requestBodyEnd(call, 123)
            assertFalse(receiver.endTransport())
            assertFalse(receiver.disconnect())
            timings.requestBodyEnd(call, 123)
            assertTrue(receiver.disconnect())
            assertEquals(setOf(id), manager.receiving.value)
            receiver.cannotSave()
            assertTrue(job.isCancelled)
        } finally {
            receiver.finish()
            job.cancel()
            dir.deleteRecursively()
        }
        assertTrue(manager.receiving.value.isEmpty())
    }

    @Test fun captureBudgetCountsOnlyRetainedRoundsAndStopsDetachedProgress() {
        val dir = Files.createTempDirectory("gateway-replay-budget").toFile()
        val limits = config.copy(captureLimitMB = 5)
        val manager = ResponseReplay(GatewayState(GatewayPreferences(limits)) {}, RawTrafficStore(dir) { limits }, { true }, { 0 })
        val job = Job()
        val receiver = ReplayReceiver(manager, id, job)
        try {
            val capture = RequestCapture("", ApiProtocol.GEMINI, receiver)
            val wire = wireList(value("round"))
            val size = wire.toString().toByteArray().size
            // The latest upstream preview also appears in the multi-round
            // array. Budget for 4 + 2 * 2 upstream bytes, 2 client bytes and
            // one byte remaining before the last read.
            receiver.retain(manager.captureBudget - 2 * size - 11)
            val replaced = capture.beginRound(1, wireList(value("x".repeat(256))))
            receiver.submitted()
            assertFalse(receiver.disconnect())
            assertTrue(job.isActive)
            assertFalse(receiver.endTransport())
            capture.finishRound(replaced)

            capture.finishRound(capture.beginRound(1, wire).apply { append("1234") })
            val second = capture.beginRound(2, wire)
            receiver.submitted()
            second.append("56")
            val client = CaptureBuffer().apply { append("78") }
            receiver.clientProgress(client)
            assertTrue(receiver.disconnect())
            assertTrue(job.isActive)
            second.append("9")
            assertTrue(job.isCancelled)
        } finally {
            receiver.finish()
            job.cancel()
            dir.deleteRecursively()
        }
        assertTrue(manager.receiving.value.isEmpty())
    }

    @Test fun closedSocketCannotConsumeAReplayEvenBeforeItsCallbackRuns() = runBlocking {
        val dir = Files.createTempDirectory("gateway-replay-claim").toFile()
        val store = RawTrafficStore(dir) { config }
        val state = GatewayState(GatewayPreferences(config)) {}
        val manager = ResponseReplay(state, store, { true }, { 10L })
        val entry = capture(ApiProtocol.OPENAI, Delivery.ONE, """{"choices":[{"finish_reason":"stop"}]}""")
        val request = InvocationRecord(protocol = ApiProtocol.OPENAI, model = "fixture", delivery = Delivery.ONE.label)
        val reader = Job()
        try {
            assertNotNull(store.save(entry))
            manager.arm(manager.preview(id))
            val closed = Job().apply { complete() }
            assertFailsWith<CancellationException> { manager.claim(key, request, closed) }
            assertEquals(id, manager.pending.value?.source?.id)
            assertEquals(id, manager.claim(key, request, reader)?.id)
            assertNull(manager.claim(key, request, reader))
        } finally {
            reader.cancel()
            manager.reset()
            dir.deleteRecursively()
        }
    }

    @Test fun expiryDoesNotDependOnPruningOrFurtherTraffic() = runBlocking {
        val dir = Files.createTempDirectory("gateway-replay-expiry").toFile()
        val store = RawTrafficStore(dir) { config }
        val state = GatewayState(GatewayPreferences(config)) {}
        val entry = capture(ApiProtocol.OPENAI, Delivery.ONE, """{"choices":[{"message":{"content":"hi"},"finish_reason":"stop"}]}""")
        val end = Instant.parse(entry.summary.createdAt).toEpochMilli() + 3_600_000L
        val now = AtomicLong(end - 2_000)
        val manager = ResponseReplay(state, store, { true }, { 10L }, now::get)
        try {
            assertNotNull(store.save(entry))
            val selection = manager.preview(id)
            manager.arm(selection)
            assertEquals(2_010L, manager.pending.value?.expires)
            now.set(end)
            assertFailsWith<GatewayFailure> { manager.preview(id) }
            val request = InvocationRecord(protocol = ApiProtocol.OPENAI, model = "fixture")
            assertNull(manager.claim(key, request, Job()))
            assertNull(manager.pending.value)
            assertFailsWith<GatewayFailure> { manager.arm(selection) }
            assertFailsWith<GatewayFailure> { manager.read(entry.summary) }
            assertNotNull(store.detail(id))

            now.set(end - 100)
            manager.arm(selection)
            withTimeout(3_000) { manager.pending.first { it == null } }
            now.set(end - 60_000)
            manager.arm(selection)
            store.clear()
            withTimeout(3_000) { manager.pending.first { it == null } }
            assertFailsWith<GatewayFailure> { manager.arm(selection) }
            assertNull(manager.pending.value)
        } finally {
            manager.reset()
            dir.deleteRecursively()
        }
    }

    @Test fun sharedStatelessReplay() {
        val raw = checkNotNull(javaClass.getResourceAsStream("/stateless-replay.json")).bufferedReader().use { it.readText() }
        for (case in parseJson(raw).items) {
            val protocol = ApiProtocol.entries.single { it.label == case["protocol"].text }
            val entry = capture(protocol, Delivery.SSE, case["raw"].text!!)
            val label = "$protocol " + case["name"].text
            if (case["valid"].boolean == true) {
                entry.replayBody()
            } else {
                assertEquals(410, assertFailsWith<GatewayFailure>(label) { entry.replayBody() }.status, label)
            }
        }
    }

    @Test fun missingTerminalAndEmbeddedErrorsAreNeverAccepted() {
        val fakeEnd = """{"candidates":[{"content":{"parts":[{"functionCall":{"args":{"finishReason":"STOP"}}}]}}]}"""
        val unknown = """{"promptFeedback":{"blockReason":"BLOCK_REASON_UNSPECIFIED"}}"""
        val entries = listOf(
            capture(ApiProtocol.GEMINI, Delivery.ONE, unknown),
            capture(ApiProtocol.GEMINI, Delivery.SSE, "data: $unknown\n\n"),
            capture(ApiProtocol.GEMINI, Delivery.JSON_ARRAY, "[$unknown]"),
            capture(ApiProtocol.GEMINI, Delivery.JSON_ARRAY, "[$fakeEnd]"),
            capture(ApiProtocol.GEMINI, Delivery.SSE, "data: $fakeEnd\n\n"),
            capture(ApiProtocol.OPENAI, Delivery.SSE, "data: {\"choices\":[]}\n\ndata: [DONE]\n\n"),
            capture(ApiProtocol.RESPONSES, Delivery.ONE, """{"status":"failed","output":[]}"""),
            capture(ApiProtocol.RESPONSES, Delivery.ONE, """{"status":"completed","error":{"code":"server_error"}}"""),
            capture(ApiProtocol.INTERACTIONS, Delivery.ONE, """{"status":"in_progress"}"""),
            capture(ApiProtocol.INTERACTIONS, Delivery.SSE, "event: done\ndata: [DONE]\n\n"),
        )
        for (entry in entries) assertFailsWith<GatewayFailure> { entry.replayBody() }
        val blocked = """{"promptFeedback":{"blockReason":"SAFETY"}}"""
        assertEquals(blocked, capture(ApiProtocol.GEMINI, Delivery.ONE, blocked).replayBody())
    }

    @Test fun usesOnlyVisibleTextAndActualFunctionCallsInFinalClientOutput() {
        val terminal = """{"status":"completed","text":{"format":{"type":"text"}},"output":[{"type":"function_call","arguments":"secret"},{"type":"message","content":[{"type":"output_text","text":"hello"}]}]}"""
        val response = "event: response.output_text.delta\ndata: {\"delta\":\"hello\"}\n\n" +
            "event: response.completed\ndata: {\"response\":$terminal}\n\n"
        val gemini = """{"candidates":[{"content":{"parts":[{"text":"private","thought":true},{"text":"hello"},{"functionCall":{"name":"f","args":{"data":[$JSON_PULSE,{}]}}}]},"finishReason":"STOP"}]}"""
        val interaction = """{"status":"requires_action","steps":[{"type":"function_call","arguments":{"text":"secret"}},{"type":"model_output","content":[{"type":"text","text":"hello"}]}]}"""
        val chat = """{"choices":[{"message":{"content":"hello","tool_calls":[{"type":"function"}]},"finish_reason":"tool_calls"}]}"""
        for (entry in listOf(
            capture(ApiProtocol.RESPONSES, Delivery.SSE, response),
            capture(ApiProtocol.INTERACTIONS, Delivery.ONE, interaction),
            capture(ApiProtocol.GEMINI, Delivery.JSON_ARRAY, "[$JSON_PULSE,$gemini]"),
            capture(ApiProtocol.OPENAI, Delivery.ONE, chat),
        )) {
            val preview = StringBuilder()
            val result = ReplayContent(ApiProtocol.entries.single { it.label == entry.summary.protocolKind }, preview)
            val sent = entry.replayBody(result)
            assertTrue(result.hasTools)
            assertEquals("hello", preview.toString())
            if (entry.summary.delivery == Delivery.JSON_ARRAY.label) assertEquals("[$gemini]", sent)
        }
    }
}
