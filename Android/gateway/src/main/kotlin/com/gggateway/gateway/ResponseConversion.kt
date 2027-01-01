package com.gggateway.gateway

import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import okio.utf8Size
import java.time.Instant
import java.util.UUID

internal const val AUDIO_ONLY_MESSAGE = "模型返回了音频内容，当前 OpenAI 接口暂不支持音频输出。"

internal enum class Delivery(val label: String) { ONE("非流式"), SSE("SSE"), JSON_ARRAY("JSON 流") }

internal data class OutputEvent(val body: JsonElement, val event: String? = null) {
    fun sse(json: String) = if (event == null) "data: $json\n\n" else "event: $event\ndata: $json\n\n"
}

internal fun retainedJsonBytes(value: JsonElement, limit: Long, depth: Int = 0, utf8: Boolean = false): Long {
    if (depth >= 128) return limit + 1
    // Count the retained tree without serializing large strings or copying the part.
    var size = 32L
    when (value) {
        is JsonPrimitive -> size += if (utf8) value.content.utf8Size() else 2L * value.content.length
        is JsonArray -> for (item in value) {
            size += retainedJsonBytes(item, limit, depth + 1, utf8)
            if (size > limit) break
        }
        is JsonObject -> for ((key, field) in value) {
            size += 32L + (if (utf8) key.utf8Size() else 2L * key.length) + retainedJsonBytes(field, limit, depth + 1, utf8)
            if (size > limit) break
        }
    }
    return size
}

internal class ResponseMergeOverflow : GatewayFailure(502, "合并响应超过 64 MiB 或部件数量上限，请改用流式请求")

internal class PartBuffer(
    private val coalesceSignedTail: Boolean,
    private val limit: Long = 64L * 1024 * 1024,
    private val partLimit: Int = 65_536,
    private val visibleTextOnly: Boolean = false,
) {
    private data class TextPart(val text: StringBuilder, val thought: Boolean, var signature: String?)
    private var pending: TextPart? = null
    private val parts = mutableListOf<JsonObject>()
    private var bytes = 0L
    var overflow = false
        private set

    // As soon as a new group starts, the preceding group is immutable.
    val lastIndex: Int get() = if (pending == null) parts.lastIndex else parts.size
    fun completed(index: Int): JsonObject = parts[index]

    fun reserve(cost: Long): Boolean {
        if (overflow) return false
        if (cost > limit - bytes) {
            overflow = true
            pending = null
            parts.clear()
            return false
        }
        bytes += cost
        return true
    }

    fun append(part: JsonObject) {
        if (overflow) return
        val rawText = part["text"].text
        val rawSignature = part["thoughtSignature"].text
        val thought = part["thought"].boolean == true
        val textOnly = rawText != null && part.keys.all { it == "text" || it == "thought" || it == "thoughtSignature" }
        val text = if (visibleTextOnly && thought && textOnly) "" else rawText
        val signature = when {
            rawSignature.isNullOrEmpty() -> null
            visibleTextOnly -> "1"
            else -> rawSignature
        }
        val sanitizedPart = if (visibleTextOnly && !textOnly) {
            // Preserve offsets following rendered media without retaining their payloads.
            val width = openAIMediaWidth(part)
            if (width > 0) objectOf("renderedLength" to value(width)) else objectOf()
        } else part
        val active = pending
        val merge = textOnly && active != null && active.thought == thought && active.signature.isNullOrEmpty() &&
            (coalesceSignedTail || signature.isNullOrEmpty())
        val cost = if (textOnly) text!!.utf8Size() + (signature?.utf8Size() ?: 0L) + (if (merge) 0L else 32L)
            else retainedJsonBytes(sanitizedPart, limit, utf8 = true)
        if (!reserve(cost)) return
        if (merge) {
            active.text.append(text)
            active.signature = signature
            return
        }
        flush()
        if (parts.size >= partLimit) {
            overflow = true
            parts.clear()
            return
        }
        if (textOnly) pending = TextPart(StringBuilder(text!!), thought, signature) else parts.add(sanitizedPart)
    }

    fun result(): List<JsonObject> {
        flush()
        return parts.toList()
    }

    fun flush() {
        pending?.let {
            parts.add(
                objectOf(
                    "text" to value(it.text.toString()),
                    "thought" to value(true.takeIf { _ -> it.thought }),
                    "thoughtSignature" to value(it.signature.takeUnless { _ -> visibleTextOnly }),
                ),
            )
        }
        pending = null
    }
}

internal fun JsonObject.hasGroundingTools(): Boolean = this["tools"].items.any {
    it["googleSearch"].present != null || it["googleMaps"].present != null || it["urlContext"].present != null
}

internal class ResponseConversion(
    private val protocol: ApiProtocol,
    private val spec: ModelSpec,
    private val stream: Boolean,
    private val includeUsage: Boolean,
    private val includeGrounding: Boolean,
    private val capture: Boolean,
    private val signatures: ThoughtSignatures,
    request: JsonObject = objectOf(),
    private val onAnnotationsTruncated: () -> Unit = {},
) {
    private val typed = if (protocol.stateless) StatelessOutput(protocol, spec.requestId, request) else null
    private val id = "chatcmpl-" + UUID.randomUUID().toString().replace("-", "").take(24)
    private val created = Instant.now().epochSecond
    private val buffered = when {
        protocol == ApiProtocol.RESPONSES -> PartBuffer(coalesceSignedTail = true)
        !stream -> PartBuffer(protocol == ApiProtocol.OPENAI || protocol.stateless)
        capture -> PartBuffer(protocol == ApiProtocol.OPENAI || protocol.stateless, CAPTURE_FIELD_LIMIT.toLong(), CAPTURE_CHUNK_COUNT)
        else -> null
    }
    private fun citationContext() = PartBuffer(coalesceSignedTail = true, limit = 4L * 1024 * 1024,
        partLimit = 4_096, visibleTextOnly = true)

    private var citationsBuffer = if (stream && includeGrounding &&
        (protocol == ApiProtocol.OPENAI || protocol == ApiProtocol.INTERACTIONS)) {
        citationContext()
    } else null
    private val grounding = Grounding(indexParts = protocol.stateless)
    private val streamAnnotationBudget = AnnotationBudget()
    private var sawPart = false
    private var sawGrounding = false
    private var warnedAnnotations = false
    private var ratings: JsonArray? = null
    private val citations = mutableListOf<JsonObject>()
    private var feedback: JsonObject? = null
    private var promptBlocked = false
    private var blockMessage: String? = null
    private var responseId: String? = null
    private var reason: String? = null
    private var finishMessage: String? = null
    var usage: Usage? = null
        private set
    private val toolProofs = ThoughtSignatures()
    private var pendingProof: String? = null
    private val pendingBuiltins = mutableMapOf<String, ArrayDeque<String>>()
    private var toolCount = 0
    private var started = false
    private var geminiStarted = false
    private var hasText = false
    var skippedAudio = false
        private set

    val groundingSources: Int get() = grounding.sourceCount
    val upstreamFinish: String? get() = reason
    val blocked: Boolean get() = promptBlocked || isSafetyFinish(reason)
    private val visibleFinishMessage: String?
        get() = if (blocked) blockMessage ?: "内容被拦截（${feedback["blockReason"].text?.takeIf { promptBlocked } ?: reason}）。"
        else finishMessage?.trim()?.takeIf(String::isNotEmpty) ?: AUDIO_ONLY_MESSAGE.takeIf { skippedAudio }

    private fun warnAnnotationsOnce() {
        if (warnedAnnotations) return
        warnedAnnotations = true
        onAnnotationsTruncated()
    }

    private fun openAIAnnotations(parts: List<JsonObject>): List<JsonObject> {
        if (!includeGrounding) return emptyList()
        if (grounding.omittedReferences) warnAnnotationsOnce()
        return annotations(grounding.json(), parts, protocol, onTruncated = ::warnAnnotationsOnce)
    }

    // Both done events and buffered output spend the same budget in native part order,
    // even if the upstream lists the supports for the last part first.
    private fun typedAnnotations(parts: List<JsonObject>): Map<Int, List<JsonObject>> {
        if (!sawGrounding) return emptyMap()
        val budget = AnnotationBudget()
        val notes = mutableMapOf<Int, List<JsonObject>>()
        for ((index, part) in parts.withIndex()) {
            if (budget.truncated) break
            val entries = annotationsForPart(index, part, budget)
            if (entries.isNotEmpty()) notes[index] = entries
        }
        return notes
    }

    private fun annotationsForPart(index: Int, part: JsonObject, budget: AnnotationBudget): List<JsonObject> {
        if (grounding.omittedReferences) warnAnnotationsOnce()
        val metadata = grounding.forPart(index) ?: return emptyList()
        return annotations(metadata, listOf(part), protocol, firstPart = index, budget = budget, onTruncated = ::warnAnnotationsOnce)
    }

    private fun streamAnnotations(index: Int): List<JsonObject> {
        val source = if (protocol == ApiProtocol.RESPONSES) buffered else citationsBuffer
        if (!sawGrounding || source == null || source.overflow || streamAnnotationBudget.truncated) return emptyList()
        return annotationsForPart(index, source.completed(index), streamAnnotationBudget)
    }

    suspend fun accept(chunk: GenerationChunk, emit: suspend (OutputEvent) -> Unit) {
        chunk.usage?.let { usage = usage?.merge(it) ?: it }
        chunk.responseId?.let { if (responseId == null) responseId = it }
        if (chunk.promptBlocked) {
            promptBlocked = true
            chunk.feedback["blockReasonMessage"].text?.takeIf(String::isNotBlank)?.let { blockMessage = it.trim() }
        }
        chunk.feedback?.let { if (chunk.promptBlocked || !promptBlocked) feedback = it }
        chunk.finish?.let {
            if (isSafetyFinish(it) || !isSafetyFinish(reason)) reason = it
            if (isSafetyFinish(it)) chunk.finishMessage?.takeIf(String::isNotBlank)?.let { message -> blockMessage = message.trim() }
        }
        if (!blocked) chunk.finishMessage?.let { finishMessage = it }
        if (chunk.hasMetadata && (buffered != null || protocol == ApiProtocol.GEMINI && !geminiStarted)) {
            chunk.ratings?.let { ratings = it }
            citations.addAll(chunk.citations.take(256 - citations.size))
        }
        if (!stream || protocol == ApiProtocol.RESPONSES) {
            val merged = requireNotNull(buffered)
            val fields = listOfNotNull(chunk.feedback, chunk.ratings, chunk.grounding)
            for (field in fields) {
                if (!merged.reserve(retainedJsonBytes(field, 64L * 1024 * 1024, utf8 = true))) throw ResponseMergeOverflow()
            }
            if (!merged.reserve(chunk.finishMessage?.utf8Size() ?: 0)) throw ResponseMergeOverflow()
            for (citation in chunk.citations) {
                if (!merged.reserve(retainedJsonBytes(citation, 64L * 1024 * 1024, utf8 = true))) throw ResponseMergeOverflow()
            }
        }
        val newGrounding = chunk.grounding?.let {
            sawGrounding = true
            if (stream && protocol == ApiProtocol.INTERACTIONS && !sawPart && citationsBuffer == null) {
                citationsBuffer = citationContext()
            }
            if (citationsBuffer?.reserve(retainedJsonBytes(it, 4L * 1024 * 1024, utf8 = true)) == false) null
            else grounding.add(it, emitDelta = stream && protocol == ApiProtocol.GEMINI)
        }
        val parts = chunk.parts.map(::preparePart)
        if (parts.isNotEmpty()) sawPart = true
        parts.forEach { part ->
            if ((protocol == ApiProtocol.OPENAI || protocol == ApiProtocol.RESPONSES) && part.isInlineAudio()) skippedAudio = true
            buffered?.append(part)
            citationsBuffer?.append(part)
            if (buffered?.overflow == true && (!stream || protocol == ApiProtocol.RESPONSES)) throw ResponseMergeOverflow()
            if (typed != null && stream) typed.part(part, buffered, ::streamAnnotations, emit)
        }
        if (!stream || typed != null) return
        when (protocol) {
            ApiProtocol.GEMINI -> {
                val hasContent = parts.isNotEmpty() || chunk.finish != null || chunk.promptBlocked || newGrounding != null
                if (hasContent || geminiStarted && (chunk.usage != null || chunk.hasMetadata)) {
                    val frameUsage = chunk.usage ?: usage.takeUnless { geminiStarted }
                    val frame = if (geminiStarted) chunk else chunk.copy(ratings = ratings, citations = citations.toList())
                    geminiStarted = true
                    emit(OutputEvent(frame.copy(parts = parts, grounding = null, usage = frameUsage).gemini(newGrounding)))
                }
            }
            else -> for (part in parts) openAIPart(part, emit)
        }
    }

    suspend fun finish(emit: suspend (OutputEvent) -> Unit) {
        if (typed != null && stream) {
            if (protocol == ApiProtocol.INTERACTIONS) {
                if (sawGrounding && citationsBuffer?.overflow == true) warnAnnotationsOnce()
                citationsBuffer?.flush()
                typed.finishInteraction(usage, reason, toolCount > 0, ::streamAnnotations, emit)
            } else typed.finish(requireNotNull(clientResponse()), emit)
            return
        }
        if (stream) when (protocol) {
            ApiProtocol.GEMINI -> Unit
            else -> {
                startOpenAI(emit)
                if (sawGrounding && citationsBuffer?.overflow == true) warnAnnotationsOnce()
                val context = citationsBuffer
                val citations = if (context?.overflow == false) {
                    openAIAnnotations(context.result())
                } else emptyList()
                if (citations.isNotEmpty()) emit(OutputEvent(openAIChunk(objectOf("annotations" to JsonArray(citations)))))
                if (!hasText && toolCount == 0 && !visibleFinishMessage.isNullOrBlank()) {
                    emit(OutputEvent(openAIChunk(objectOf("content" to value(visibleFinishMessage)))))
                }
                emit(OutputEvent(openAIChunk(JsonObject(emptyMap()), openAIStop())))
                if (includeUsage && usage != null) emit(OutputEvent(objectOf(*openAIFields("chat.completion.chunk"),
                    "choices" to JsonArray(emptyList()), "usage" to openAIUsage(usage))))
            }
        }
    }

    fun commitSignatures() = toolProofs.commitTo(signatures)

    // Check only after the common retry/continuation loop has settled. Before
    // the first frame this is an HTTP error, afterwards it is a typed SSE error.
    fun checkGeneration() {
        if (protocol != ApiProtocol.INTERACTIONS) return
        val finish = feedback["blockReason"].text.takeIf { promptBlocked } ?: reason ?: return
        if (finish == "STOP" || finish == "MAX_TOKENS" || finish == "FINISH_REASON_UNSPECIFIED") return
        val restricted = blocked || finish == "IMAGE_OTHER"
        val code = when {
            restricted && finish in setOf("OTHER", "ESCALATION", "MODEL_ARMOR") -> "content_blocked"
            finish == "OTHER" -> "api_error"
            else -> finish.lowercase()
        }
        throw InteractionGenerationFailure(if (restricted) 400 else 502, code, visibleFinishMessage ?: "Generation ended with $finish")
    }

    suspend fun streamError(error: GatewayFailure, emit: suspend (OutputEvent) -> Unit) {
        if (typed == null) return emit(OutputEvent(clientError(protocol, error)))
        val partial = if (protocol == ApiProtocol.RESPONSES && buffered?.overflow == false) buffered.result() else emptyList()
        typed.error(error, partial, usage, typedAnnotations(partial), emit)
    }

    fun mergedGemini(): JsonObject? {
        if (buffered?.overflow == true || stream && buffered == null) return null
        return GenerationChunk(buffered?.result().orEmpty(), reason, if (isSafetyFinish(reason)) blockMessage else finishMessage,
            feedback, usage, responseId, ratings = ratings, citations = citations).gemini(grounding.json())
    }

    fun clientResponse(): JsonObject? {
        if (buffered?.overflow == true || buffered == null) return null
        val parts = buffered.result()
        if (typed != null) {
            return typed.response(parts, usage, reason, blocked, finishMessage, skippedAudio, typedAnnotations(parts))
        }
        return when (protocol) {
            ApiProtocol.GEMINI -> mergedGemini()
            else -> {
                val content = parts.mapNotNull { if (it["thought"].boolean == true) null else visibleText(it) }.joinToString("")
                val reasoning = parts.mapNotNull { if (it["thought"].boolean == true) it["text"].text else null }.joinToString("")
                val tools = parts.filter { it["functionCall"] is JsonObject }.map { openAITool(it, null) }
                val citations = openAIAnnotations(parts)
                val text = if (content.isBlank() && tools.isEmpty()) visibleFinishMessage.orEmpty() else content
                val message = objectOf("role" to value("assistant"), "content" to value(text),
                    "reasoning_content" to value(reasoning.takeIf(String::isNotEmpty)), "tool_calls" to JsonArray(tools).takeIf { it.isNotEmpty() },
                    "annotations" to JsonArray(citations).takeIf { it.isNotEmpty() })
                objectOf(*openAIFields("chat.completion"), "choices" to wireList(objectOf("index" to value(0), "message" to message,
                    "finish_reason" to value(openAIStop()))), "usage" to openAIUsage(usage))
            }
        }
    }

    private fun preparePart(part: JsonObject): JsonObject {
        if (typed != null && part["functionCall"] == null) {
            val signature = part["thoughtSignature"].text
            pendingProof = signature?.takeIf { part["thought"].boolean == true || part["text"].text == "" }
            val key = when {
                part["toolCall"] != null -> "toolCall"
                part["toolResponse"] != null -> "toolResponse"
                protocol == ApiProtocol.INTERACTIONS && part["executableCode"] != null -> "executableCode"
                protocol == ApiProtocol.INTERACTIONS && part["codeExecutionResult"] != null -> "codeExecutionResult"
                else -> return part
            }
            val tool = part[key] as? JsonObject ?: return part
            val name = if (key == "executableCode" || key == "codeExecutionResult") "code_execution"
                else tool.statelessToolName() ?: return part
            if (protocol == ApiProtocol.RESPONSES && name != "google_search") return part
            val pending = pendingBuiltins.getOrPut(name) { ArrayDeque() }
            val existing = tool["id"].text?.takeIf(String::isNotBlank)
            val id = if (key == "toolCall" || key == "executableCode") {
                (existing ?: toolCallId()).also {
                    if (pending.size >= 4096) throw ResponseMergeOverflow()
                    pending.addLast(it)
                }
            } else existing?.also { pending.remove(it) } ?: pending.removeFirstOrNull() ?: toolCallId()
            return JsonObject(part + (key to JsonObject(tool + objectOf("id" to value(id)))))
        }
        val call = part["functionCall"] as? JsonObject ?: return part
        val previousId = call["id"].text?.takeIf(String::isNotBlank)
        val id = previousId ?: toolCallId()
        val signature = part["thoughtSignature"].text?.takeIf(String::isNotBlank) ?: pendingProof
        pendingProof = null
        signature?.let {
            toolProofs.put(spec.model.name, id, it)
        }
        if (!stream || protocol == ApiProtocol.GEMINI || protocol.stateless) toolCount++
        if (protocol == ApiProtocol.RESPONSES) return JsonObject(part + objectOf(
            "thoughtSignature" to value(signature), "functionCall" to JsonObject(call + objectOf("id" to value(id)))))
        if (previousId != null || protocol == ApiProtocol.GEMINI) return part
        return JsonObject(part + ("functionCall" to JsonObject(call + ("id" to requireNotNull(value(id))))))
    }

    private fun openAIFields(type: String) = arrayOf("id" to value(id), "object" to value(type), "created" to value(created), "model" to value(spec.requestId))

    private fun openAIChunk(delta: JsonObject, finish: String? = null) = objectOf(*openAIFields("chat.completion.chunk"),
        "choices" to wireList(objectOf("index" to value(0), "delta" to delta, "finish_reason" to (value(finish) ?: JsonNull))))

    private fun openAITool(part: JsonObject, index: Int?): JsonObject {
        val signature = part["thoughtSignature"].text?.trim()?.takeIf(String::isNotEmpty)
        return objectOf(
            "id" to value(part["functionCall"]["id"].text),
            "type" to value("function"),
            "index" to value(index),
            "function" to objectOf(
                "name" to value(part["functionCall"]["name"].text),
                "arguments" to value(part["functionCall"]["args"]?.toString() ?: "{}"),
            ),
            "extra_content" to signature?.let {
                objectOf("google" to objectOf("thought_signature" to value(it)))
            },
        )
    }

    private suspend fun startOpenAI(emit: suspend (OutputEvent) -> Unit) {
        if (!started) {
            started = true
            emit(OutputEvent(openAIChunk(objectOf("role" to value("assistant"), "content" to value("")))))
        }
    }

    private suspend fun openAIPart(part: JsonObject, emit: suspend (OutputEvent) -> Unit) {
        val delta = when {
            part["functionCall"] is JsonObject -> objectOf("tool_calls" to wireList(openAITool(part, toolCount++)))
            part["thought"].boolean == true -> part["text"].text?.takeIf(String::isNotEmpty)?.let { objectOf("reasoning_content" to value(it)) }
            else -> visibleText(part)?.takeIf(String::isNotEmpty)?.let {
                if (it.isNotBlank()) hasText = true
                objectOf("content" to value(it))
            }
        }
        if (delta != null) {
            startOpenAI(emit)
            emit(OutputEvent(openAIChunk(delta)))
        }
    }

    private fun openAIStop() = when {
        blocked -> "content_filter"
        reason == "MAX_TOKENS" -> "length"
        toolCount > 0 -> "tool_calls"
        else -> "stop"
    }

    private fun openAIUsage(usage: Usage?): JsonObject {
        val count = usage ?: Usage()
        return objectOf("prompt_tokens" to value(Usage.count(count.input, count.tools)), "completion_tokens" to value(Usage.count(count.output, count.thoughts)),
            "total_tokens" to value(count.total), "completion_tokens_details" to objectOf("reasoning_tokens" to value(count.thoughts)),
            "prompt_tokens_details" to objectOf("cached_tokens" to value(count.cached)).takeIf { count.cached > 0 })
    }
}

internal fun visibleText(part: JsonObject): String? {
    part["text"].text?.let { return it }
    part["executableCode"]["code"].text?.let { return "\n```python\n$it\n```\n" }
    part["codeExecutionResult"]["output"].text?.let { return "\n```\n$it\n```\n" }
    val mime = part["inlineData"]["mimeType"].text?.trim()
    if (mime != null && mime.startsWith("image/", ignoreCase = true)) {
        part["inlineData"]["data"].text?.let { return "![image](data:$mime;base64,$it)" }
    }
    return part["fileData"]["fileUri"].text
}
