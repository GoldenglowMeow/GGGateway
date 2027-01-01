package com.gggateway.gateway

import java.util.UUID
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.collectLatest
import kotlinx.coroutines.flow.combine
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.map
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import okio.utf8Size

@ConsistentCopyVisibility
data class ReplaySelection internal constructor(
    val source: CaptureSummary, val keyName: String, val excerpt: String = "",
    val token: String = "", val expires: Long = 0, val replaces: String? = null,
)

internal const val JSON_PULSE = """{"candidates":[{"content":{"parts":[{"text":""}],"role":"model"},"index":0}]}"""

// Consume the exact client objects at write time and again when reading the selected capture.
// No history scan, response buffering or JSON reparse is needed for ordinary calls.
internal class ReplayContent(private val protocol: ApiProtocol, private val excerpt: StringBuilder? = null) {
    private var terminal = false
    private var failed = false
    var hasTools = false
        private set

    private fun text(value: JsonElement?) {
        val out = excerpt ?: return
        if (out.length < 100) value.text?.let { out.append(it.takeUtf16Safe(100 - out.length)) }
    }

    private fun output(items: List<JsonElement>) {
        for (item in items) when (item["type"].text) {
            "function_call" -> hasTools = true
            "message", "model_output" -> for (part in item["content"].items) {
                if (part["type"].text == "output_text" || part["type"].text == "text") text(part["text"])
            }
        }
    }

    fun accept(body: JsonElement, event: String? = null) {
        if (body !is JsonObject || body["error"].present != null || event == "error") {
            failed = true
            return
        }
        when (protocol) {
            ApiProtocol.OPENAI -> for (choice in body["choices"].items) {
                val message = choice["message"] ?: choice["delta"]
                if (message["tool_calls"].items.isNotEmpty() || message["function_call"].present != null) hasTools = true
                text(message["content"])
                if (!choice["finish_reason"].text.isNullOrBlank()) terminal = true
            }
            ApiProtocol.GEMINI -> {
                if (body["promptFeedback"].promptBlockReason != null) terminal = true
                for (choice in body["candidates"].items) {
                    if (!choice["finishReason"].text.isNullOrBlank()) terminal = true
                    for (part in choice["content"]["parts"].items) {
                        if (part["functionCall"].present != null) hasTools = true
                        if (part["thought"].boolean != true) text(part["text"])
                    }
                }
            }
            ApiProtocol.RESPONSES -> {
                // The terminal envelope repeats the complete output. Ignore deltas and arguments.
                if (event != null && event != "response.completed" && event != "response.incomplete" && event != "response.failed") return
                val result = if (event == null) body else body["response"]
                val status = result["status"].text
                if (terminal || result["error"].present != null || status != "completed" && status != "incomplete" ||
                    event != null && event != "response.$status") failed = true
                else {
                    terminal = true
                    output(result["output"].items)
                }
            }
            ApiProtocol.INTERACTIONS -> when (event) {
                "step.start" -> if (body["step"]["type"].text == "function_call") hasTools = true
                "step.delta" -> if (body["delta"]["type"].text == "text") text(body["delta"]["text"])
                null, "interaction.completed" -> {
                    val result = if (event == null) body else body["interaction"]
                    val status = result["status"].text
                    if (terminal || result["error"].present != null || status != "completed" && status != "incomplete" && status != "requires_action") failed = true
                    else {
                        terminal = true
                        if (event == null) output(result["steps"].items)
                    }
                }
            }
            ApiProtocol.DEBUG -> failed = true
        }
    }

    fun complete(delivery: String?, raw: String): Boolean {
        if (!terminal || failed || raw.isBlank() || raw.endsWith(TRUNCATION)) return false
        return when (delivery) {
            Delivery.ONE.label -> raw.startsWith('{') && raw.endsWith('}')
            Delivery.SSE.label -> when (protocol) {
                ApiProtocol.OPENAI, ApiProtocol.INTERACTIONS -> raw.endsWith("data: [DONE]\n\n")
                else -> raw.endsWith("\n\n")
            }
            Delivery.JSON_ARRAY.label -> protocol == ApiProtocol.GEMINI && raw.startsWith('[') && raw.endsWith(']')
            else -> false
        }
    }
}

internal fun CapturedTraffic.replayBody(content: ReplayContent = ReplayContent(protocol())): String {
    val raw = clientRawResponse
    fun invalid(): Nothing = throw GatewayFailure(410, "响应已截断或格式不完整，无法回放")
    if (summary.keyVersion.isNullOrBlank() || summary.apiKeyId.isNullOrBlank() || summary.invocationId != summary.id ||
        !summary.responseSaved || summary.responseTruncated || summary.category != CaptureCategory.CHAT ||
        (summary.httpStatus != 200 && summary.httpStatus != 499) || raw.isBlank() || raw.endsWith(TRUNCATION)) invalid()
    fun parse(value: String) = parseStrictJsonOrNull(value) ?: invalid()
    val result = when (summary.delivery) {
        Delivery.ONE.label -> {
            content.accept(parse(raw))
            raw
        }
        Delivery.SSE.label -> {
            var event: String? = null
            for (line in raw.lineSequence()) when {
                line.isEmpty() -> event = null
                line == ": keepalive" || line == "data: [DONE]" -> Unit
                line.startsWith("event: ") -> event = line.drop(7)
                line.startsWith("data: ") -> content.accept(parse(line.drop(6)), event)
                else -> invalid()
            }
            raw.replace(": keepalive\n\n", "")
        }
        Delivery.JSON_ARRAY.label -> {
            val frames = parse(raw) as? JsonArray ?: invalid()
            frames.forEach { content.accept(it) }
            // Only a top-level frame can be a heartbeat. Never replace nested tool arguments.
            if (JSON_PULSE !in raw) raw else {
                val pulse = parse(JSON_PULSE)
                val kept = frames.filterNot { it == pulse }
                if (kept.size == frames.size) raw else JsonArray(kept).toString()
            }
        }
        else -> invalid()
    }
    if (!content.complete(summary.delivery, result)) invalid()
    return result
}

private fun CapturedTraffic.protocol() = ApiProtocol.entries.firstOrNull { it.label == summary.protocolKind } ?: ApiProtocol.DEBUG

// Monitor storage and key changes only while a response is armed. No response bytes in the ticket.
class ResponseReplay internal constructor(
    private val state: GatewayState, private val captures: RawTrafficStore, private val running: () -> Boolean,
    private val elapsed: () -> Long, private val wallTime: () -> Long = System::currentTimeMillis,
) {
    private val selection = MutableStateFlow<ReplaySelection?>(null)
    val pending = selection.asStateFlow()
    private var watch: Job? = null
    private val jobs = mutableMapOf<String, Job>()
    private val detached = MutableStateFlow<Set<String>>(emptySet())
    val receiving = detached.asStateFlow()

    private fun owner(s: CaptureSummary) = state.snapshot.config.accessKeys.firstOrNull {
        it.enabled && it.id == s.apiKeyId && (it.version ?: it.id) == s.keyVersion
    }
    private fun remaining(s: CaptureSummary) = s.remainingMs(state.snapshot.config.captureHours, wallTime())
    private fun check(s: CaptureSummary): String {
        if (!running()) throw GatewayFailure(409, "请先启动服务")
        if (remaining(s) <= 0 || captures.summaries.value.none { it.id == s.id }) throw GatewayFailure(410, "原记录已过期或不存在")
        return owner(s)?.name ?: throw GatewayFailure(409, "原 API Key 已停用、删除或更换")
    }

    suspend fun preview(id: String): ReplaySelection = withContext(Dispatchers.IO) {
        val traffic = captures.preview(id)?.traffic ?: throw GatewayFailure(410, "原记录已过期或不存在")
        val excerpt = StringBuilder()
        val content = ReplayContent(traffic.protocol(), excerpt)
        traffic.replayBody(content)
        val source = traffic.summary.copy(hasTools = content.hasTools)
        ReplaySelection(source, check(source), excerpt.toString().trim(), replaces = pending.value?.token)
    }

    @Synchronized fun arm(preview: ReplaySelection) {
        val name = check(preview.source)
        if (selection.value?.token != preview.replaces) throw GatewayFailure(409, "待回放响应已变更，请重新确认")
        watch?.cancel()
        val token = UUID.randomUUID().toString()
        val lifetime = minOf(300_000, remaining(preview.source))
        selection.value = ReplaySelection(preview.source, name, token = token, expires = elapsed() + lifetime)
        watch = CoroutineScope(Dispatchers.Default).launch {
            val policy = state.state.map { it.config.accessKeys to it.config.captureHours }.distinctUntilChanged()
            combine(policy, captures.summaries) { _, _ -> Unit }.collectLatest {
                delay(refresh(token))
                cancelReplay(token)
            }
        }
    }

    @Synchronized private fun refresh(token: String): Long {
        val ticket = selection.value?.takeIf { it.token == token } ?: return 0
        val owner = runCatching { check(ticket.source) }.getOrNull() ?: return 0
        val now = elapsed()
        val expires = minOf(ticket.expires, now + remaining(ticket.source))
        selection.value = ticket.copy(keyName = owner, expires = expires)
        return expires - now
    }

    @Synchronized fun cancelReplay(token: String) {
        if (selection.value?.token != token) return
        watch?.cancel()
        watch = null
        selection.value = null
    }

    internal fun reset() { selection.value?.let { cancelReplay(it.token) } }

    @Synchronized internal fun claim(key: LocalAccessKey, record: InvocationRecord, socketReader: Job): CaptureSummary? {
        val t = selection.value ?: return null
        val s = t.source
        if (!running() || elapsed() >= t.expires || remaining(s) <= 0 || owner(s) == null) {
            cancelReplay(t.token)
            return null
        }
        if (key.id != s.apiKeyId || (key.version ?: key.id) != s.keyVersion ||
            record.protocol.label != s.protocolKind || record.model != s.model || record.delivery != s.delivery) return null
        // The socket reader can finish while validation waits for this lock,
        // before its completion callback gets to cancel the request job.
        if (!socketReader.isActive) throw CancellationException("Client disconnected")
        cancelReplay(t.token)
        return s
    }

    internal suspend fun read(s: CaptureSummary) = withContext(Dispatchers.IO) {
        val traffic = captures.preview(s.id)?.traffic ?: throw GatewayFailure(410, "待回放响应已过期或无法读取")
        val stored = traffic.summary
        if (owner(stored) == null || stored.invocationId != s.invocationId || stored.apiKeyId != s.apiKeyId ||
            stored.keyVersion != s.keyVersion || stored.model != s.model || stored.delivery != s.delivery ||
            stored.protocolKind != s.protocolKind)
            throw GatewayFailure(410, "原记录或 API Key 已变更")
        val content = ReplayContent(traffic.protocol())
        val body = traffic.replayBody(content)
        if (content.hasTools != s.hasTools) throw GatewayFailure(410, "原响应已变更，请重新确认")
        check(stored)
        body
    }

    internal val captureBudget: Long get() = state.snapshot.config.captureLimitMB * 1024L * 1024

    @Synchronized internal fun reserve(id: String, job: Job): Boolean {
        val config = state.snapshot.config
        if (!running() || jobs.size >= 4 || !job.isActive || !config.saveCaptures || !config.keepReceiving) return false
        jobs[id] = job
        detached.value = jobs.keys.toSet()
        return true
    }

    @Synchronized internal fun release(id: String) {
        if (jobs.remove(id) != null) detached.value = jobs.keys.toSet()
    }

    @Synchronized fun stopReceiving(id: String) { jobs[id]?.cancel() }
}

// Only the active transport may continue, never a new attempt or a continuation.
internal class ReplayReceiver(private val manager: ResponseReplay, private val id: String, private val job: Job) {
    private var submitted = false
    private var timeout: Job? = null
    private var recoverable = true
    private var retainedBytes = 0L
    private var roundBytes = 0L
    private var upstreamBytes = 0
    private var clientBytes = 0L
    private var clientCopies = 1
    @Volatile var detached = false
        private set

    // Request data, headers and committed chunk previews survive all retries.
    @Synchronized fun retain(bytes: Long) {
        retainedBytes += bytes
        checkBudget()
    }

    // Only the active attempt can detach. A retry replaces a previous wire
    // and may fit even if the previous attempt was too large.
    @Synchronized fun prepareTransport(retainedBytes: Long) {
        roundBytes = retainedBytes
        upstreamBytes = 0
    }

    private fun fitsCapture() = recoverable && clientBytes <= CAPTURE_FIELD_LIMIT &&
        retainedBytes + roundBytes + upstreamBytes + clientBytes * clientCopies < manager.captureBudget

    private fun checkBudget() {
        if (detached && !fitsCapture()) job.cancel(CancellationException("无法完整保存响应"))
    }

    @Synchronized fun upstreamProgress(bytes: Int, copies: Int) {
        // A truncated UTF-8 preview may lose a partial code point before its marker.
        upstreamBytes = minOf(bytes, CAPTURE_FIELD_LIMIT - 3) * copies
        checkBudget()
    }

    @Synchronized fun clientProgress(raw: CaptureBuffer) {
        clientBytes = raw.size.toLong()
        if (raw.truncated) recoverable = false
        checkBudget()
    }

    @Synchronized fun submitted() { submitted = true }
    @Synchronized fun endTransport(): Boolean {
        submitted = false
        return detached
    }

    // For non-streaming requests the final JSON does not exist until the last frame.
    // Only count output guaranteed to survive conversion, never dropped audio or metadata.
    @Synchronized fun buffered(protocol: ApiProtocol, chunk: GenerationChunk) {
        if (!recoverable || clientBytes > CAPTURE_FIELD_LIMIT) return
        // A successful synchronous capture uses the same JSON for both
        // clientRawResponse and clientMergedResponse.
        clientCopies = 2
        for (part in chunk.parts) {
            val media = part["inlineData"]
            val text = part["text"].text ?: when (protocol) {
                ApiProtocol.GEMINI, ApiProtocol.INTERACTIONS -> media["data"].text
                ApiProtocol.OPENAI, ApiProtocol.RESPONSES -> media["data"].text?.takeIf {
                    part["thought"].boolean != true && media["mimeType"].text?.startsWith("image/", true) == true
                }
                else -> null
            }
            // Chat can replace whitespace-only visible output with a finish message.
            if (protocol == ApiProtocol.OPENAI && part["thought"].boolean != true && text.isNullOrBlank()) continue
            if (text != null) clientBytes += text.utf8Size()
        }
        checkBudget()
    }

    @Synchronized fun cannotSave() {
        recoverable = false
        checkBudget()
    }
    @Synchronized fun disconnect(): Boolean {
        if (detached) return true
        if (!submitted || !fitsCapture() || !manager.reserve(id, job)) return false
        detached = true
        timeout = CoroutineScope(job).launch { delay(600_000); job.cancel() }
        return true
    }
    @Synchronized fun finish() {
        submitted = false
        timeout?.cancel()
        manager.release(id)
    }
}
