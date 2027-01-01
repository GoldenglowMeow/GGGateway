package com.gggateway.gateway

import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.ensureActive
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import java.io.ByteArrayOutputStream
import java.io.InputStream

private val modalityNames = listOf("", "TEXT", "IMAGE", "VIDEO", "AUDIO", "DOCUMENT")
private val usageDetailKeys = mapOf(4 to "promptTokensDetails", 5 to "cacheTokensDetails",
    6 to "candidatesTokensDetails", 8 to "toolUsePromptTokensDetails")

private fun decodeUsageDetails(raw: JsonArray): Map<Int, Map<String, Long>> = buildMap {
    for (slot in usageDetailKeys.keys) {
        if (raw.at(slot).items.isEmpty()) continue
        val counts = mutableMapOf<String, Long>()
        for (pair in raw.at(slot).items) {
            val name = modalityNames.getOrNull(pair[0].integer ?: 0)?.takeIf(String::isNotEmpty) ?: continue
            val n = pair[1].long?.takeIf { it >= 0 } ?: continue
            counts[name] = maxOf(counts[name] ?: 0L, n)
        }
        if (counts.isNotEmpty()) put(slot, counts)
    }
}

private fun decodeRatings(raw: JsonElement?): JsonArray? {
    if (raw.items.isEmpty()) return null
    val categories = listOf("HARASSMENT", "HATE_SPEECH", "SEXUALLY_EXPLICIT", "DANGEROUS_CONTENT")
    val probabilities = listOf("HARM_PROBABILITY_UNSPECIFIED", "NEGLIGIBLE", "LOW", "MEDIUM", "HIGH")
    return JsonArray(raw.items.asSequence().mapNotNull { item ->
        val category = categories.getOrNull((item[2].integer ?: 0) - 7) ?: return@mapNotNull null
        val probability = probabilities.getOrNull(item[3].integer ?: -1) ?: return@mapNotNull null
        objectOf("category" to value("HARM_CATEGORY_$category"), "probability" to value(probability))
    }.take(4).toList()).takeIf { it.isNotEmpty() }
}

private fun decodeCitations(raw: JsonElement?): List<JsonObject> = raw[0].items.asSequence().mapNotNull { item ->
    val url = item[2].text?.takeIf { it.isNotEmpty() && it.length <= 8192 } ?: return@mapNotNull null
    objectOf("uri" to value(url), "startIndex" to value(item[0].integer), "endIndex" to value(item[1].integer),
        "license" to value(item[3].text?.takeIf { it.length <= 512 }))
}.take(256).toList()

internal data class Usage(
    val input: Long = 0,
    val output: Long = 0,
    val cached: Long = 0,
    val thoughts: Long = 0,
    val tools: Long = 0,
    val total: Long = 0,
    val details: Map<Int, Map<String, Long>> = emptyMap(),
) {
    fun merge(other: Usage): Usage {
        val mergedInput = maxOf(input, other.input)
        val mergedOutput = maxOf(output, other.output)
        val mergedTools = maxOf(tools, other.tools)
        val mergedThoughts = maxOf(thoughts, other.thoughts)
        val known = count(count(mergedInput, mergedTools), count(mergedOutput, mergedThoughts))
        val mergedDetails = when {
            other.details.isEmpty() -> details
            details.isEmpty() -> other.details
            else -> details.toMutableMap().apply {
                for ((slot, counts) in other.details) {
                    val previous = get(slot)
                    this[slot] = if (previous == null) counts else previous.toMutableMap().apply {
                        for ((key, n) in counts) this[key] = maxOf(get(key) ?: 0L, n)
                    }
                }
            }
        }
        return Usage(mergedInput, mergedOutput, maxOf(cached, other.cached), mergedThoughts, mergedTools,
            maxOf(total, other.total, known), mergedDetails)
    }

    fun appendRound(round: Usage): Usage {
        val merged = details.toMutableMap()
        for (slot in listOf(6, 8)) {
            val next = round.details[slot] ?: continue
            val values = merged[slot].orEmpty().toMutableMap()
            for ((key, n) in next) values[key] = count(values[key] ?: 0L, n)
            merged[slot] = values
        }
        val previous = maxOf(total, count(count(input, tools), count(output, thoughts)))
        return copy(output = count(output, round.output), thoughts = count(thoughts, round.thoughts),
            tools = count(tools, round.tools), total = count(count(count(previous, round.output), round.thoughts), round.tools),
            details = merged)
    }

    fun json(): JsonObject {
        val summary = objectOf("promptTokenCount" to value(input), "candidatesTokenCount" to value(output), "totalTokenCount" to value(total),
        "cachedContentTokenCount" to value(cached.takeIf { it > 0 }), "thoughtsTokenCount" to value(thoughts.takeIf { it > 0 }),
        "toolUsePromptTokenCount" to value(tools.takeIf { it > 0 }))

        if (details.isEmpty()) return summary
        return JsonObject(summary + details.entries.associate { (slot, counts) ->
            usageDetailKeys.getValue(slot) to JsonArray(counts.map { (key, n) ->
                objectOf("modality" to value(key), "tokenCount" to value(n))
            })
        })
    }

    companion object {
        fun count(a: Long, b: Long): Long = if (Long.MAX_VALUE - a < b) Long.MAX_VALUE else a + b

        fun decode(raw: JsonElement?): Usage? {
            if (raw !is JsonArray) return null
            fun at(index: Int) = raw.at(index).long?.coerceAtLeast(0) ?: 0L
            val details = decodeUsageDetails(raw)
            if (details.isEmpty() && listOf(0, 1, 2, 3, 7, 9).none { raw.at(it).long != null }) return null
            val input = at(0)
            val output = at(1)
            val tools = at(7)
            val thoughts = at(9)
            val total = maxOf(at(2), count(count(input, output), count(thoughts, tools)))
            return Usage(input, output, at(3), thoughts, tools, total, details)
        }
    }
}

internal val JsonElement?.promptBlockReason: String?
    get() = this["blockReason"].text?.takeIf { it.isNotBlank() && it != "BLOCK_REASON_UNSPECIFIED" }

internal data class GenerationChunk(
    val parts: List<JsonObject> = emptyList(),
    val finish: String? = null,
    val finishMessage: String? = null,
    val feedback: JsonObject? = null,
    val usage: Usage? = null,
    val responseId: String? = null,
    val grounding: JsonArray? = null,
    val checkpoint: String? = null,
    val ratings: JsonArray? = null,
    val citations: List<JsonObject> = emptyList(),
) {
    val hasMetadata: Boolean get() = ratings != null || citations.isNotEmpty()
    val promptBlocked: Boolean get() = feedback.promptBlockReason != null
    val hasOutput: Boolean get() = parts.isNotEmpty() || finish != null || promptBlocked
    // A standalone signature or normal terminal marker can still be followed by an RPC error.
    val commitsOutput: Boolean get() = promptBlocked || isSafetyFinish(finish) || parts.any { part ->
        !part["text"].text.isNullOrEmpty() || part.keys.any { it != "thoughtSignature" && it != "thought" && it != "text" }
    }

    fun gemini(groundingJson: JsonObject? = null): JsonObject {
        val candidate = if (parts.isNotEmpty() || finish != null || groundingJson != null || hasMetadata) objectOf(
            "content" to objectOf("role" to value("model"), "parts" to JsonArray(parts)).takeIf { parts.isNotEmpty() },
            "finishReason" to value(finish), "finishMessage" to value(finishMessage), "index" to value(0),
            "safetyRatings" to ratings,
            "citationMetadata" to objectOf("citationSources" to JsonArray(citations)).takeIf { citations.isNotEmpty() },
            "groundingMetadata" to groundingJson,
        ) else null
        return objectOf("candidates" to candidate?.let { wireList(it) }, "promptFeedback" to feedback,
            "usageMetadata" to usage?.json(), "responseId" to value(responseId))
    }
}

private val safetyFinishReasons = setOf("SAFETY", "RECITATION", "LANGUAGE", "BLOCKLIST",
    "PROHIBITED_CONTENT", "SPII", "IMAGE_SAFETY", "IMAGE_PROHIBITED_CONTENT", "IMAGE_RECITATION", "ESCALATION", "MODEL_ARMOR")

internal fun isSafetyFinish(reason: String?): Boolean = reason != null && reason in safetyFinishReasons

internal class WireDecoder(private val retryAfter: Long? = null) {
    private var generation: Int? = null
    private var sawTerminal = false
    private var chunks = 0

    suspend fun consume(source: InputStream, emit: suspend (GenerationChunk) -> Unit) {
        val input = FrameInput(source)
        var first = next(input)
        if (first == ')'.code) {
            for (character in "]}'") expect(input.read(), character)
            first = next(input)
        }
        if (first < 0) throw UnexpectedUpstreamResponse("上游未返回有效的生成结果。")
        expect(first, '[')
        var batch = next(input)
        if (batch == ','.code) {
            // Sparse JSPB error envelope: [,[code,"message",...]]
            batch = next(input)
        }
        if (batch in '0'.code..'9'.code || batch == '-'.code) {
            handleRpcStatusTrailer(input.arrayText(batch))
            throw UnexpectedUpstreamResponse("上游未返回有效的生成结果。")
        }
        while (batch != ']'.code) {
            if (batch == 'n'.code) {
                for (character in "ull") expect(input.read(), character)
            } else {
                expect(batch, '[')
                var frame = next(input)
                if (frame in '0'.code..'9'.code || frame == '-'.code) {
                    handleRpcStatusTrailer(input.arrayText(frame))
                } else {
                    while (frame != ']'.code) {
                        expect(frame, '[')
                        currentCoroutineContext().ensureActive()
                        val raw = parseArray(input.arrayText())
                        decode(raw)?.let {
                            if (it.finish != null || it.promptBlocked) sawTerminal = true
                            emit(it)
                        }
                        chunks++
                        val separator = next(input)
                        if (separator == ']'.code) break
                        expect(separator, ',')
                        frame = next(input)
                        expect(frame, '[')
                    }
                }
            }
            val separator = next(input)
            if (separator == ']'.code) break
            expect(separator, ',')
            batch = next(input)
            if (batch == ']'.code) expect(batch, '[')
        }
        if (next(input) != -1) throw UnexpectedUpstreamResponse("上游返回了无效的 MakerSuite 数据流。")
        if (chunks == 0 || !sawTerminal) throw UnexpectedUpstreamResponse("上游未返回有效的生成结果。")
    }

    private fun handleRpcStatusTrailer(text: String) {
        val array = parseArray(text)
        val code = array.at(0).integer ?: throw UnexpectedUpstreamResponse("上游返回了无效的 MakerSuite 数据流。")
        if (code != 0) {
            throw UpstreamFailure.fromRpcStatus(code, text, retryAfter)
        }
    }

    private fun next(input: FrameInput): Int {
        while (true) {
            val byte = input.read()
            if (byte != 0x20 && byte != 0x09 && byte != 0x0d && byte != 0x0a) return byte
        }
    }

    private fun expect(actual: Int, expected: Char) {
        if (actual < 0) throw GatewayFailure(502, "上游在返回完整生成结果前结束了响应。")
        if (actual != expected.code) throw UnexpectedUpstreamResponse("上游返回了无效的 MakerSuite 数据流。")
    }

    private fun parseArray(text: String): JsonArray = parseStrictJsonOrNull(text) as? JsonArray
        ?: throw UnexpectedUpstreamResponse("上游返回了无法解析的响应分片。")

    // Framing and envelope parsing share a cursor. Carry the quote/escape state
    // across refills, including when a UTF-8 code point straddles the boundary.
    private class FrameInput(private val source: InputStream) {
        private val buffer = ByteArray(65_536)
        private var position = 0
        private var limit = 0

        private fun refill(): Boolean {
            position = 0
            limit = source.read(buffer)
            return limit > 0
        }

        fun read(): Int {
            if (position >= limit && !refill()) return -1
            return buffer[position++].toInt() and 0xff
        }

        // The '[' has already been consumed. For status trailers we also consumed
        // the first digit (and possibly whitespace) while looking at the envelope.
        suspend fun arrayText(firstDigit: Int? = null): String {
            val maxBytes = 16 * 1024 * 1024
            var depth = 1
            var quoted = false
            var escaped = false
            var start = position - 1
            var accumulated: ByteArrayOutputStream? = null
            if (firstDigit != null) {
                accumulated = ByteArrayOutputStream().apply {
                    write('['.code)
                    write(firstDigit)
                }
                start = position
            }
            while (true) {
                val remaining = maxBytes - (accumulated?.size() ?: 0)
                val end = minOf(limit, start + remaining)
                while (position < end) {
                    val byte = buffer[position++].toInt()
                    when {
                        escaped -> escaped = false
                        quoted && byte == '\\'.code -> escaped = true
                        byte == '"'.code -> quoted = !quoted
                        quoted -> Unit
                        byte == '['.code || byte == '{'.code -> if (++depth > MAX_JSON_NESTING_DEPTH) overLimit()
                        byte == ']'.code || byte == '}'.code -> if (--depth == 0) {
                            if (accumulated == null) return buffer.decodeToString(start, position)
                            accumulated.write(buffer, start, position - start)
                            return accumulated.toString("UTF-8")
                        }
                    }
                }
                currentCoroutineContext().ensureActive()
                if (position - start >= remaining) overLimit()
                if (accumulated == null) accumulated = ByteArrayOutputStream(maxOf(256, (position - start) * 2))
                accumulated.write(buffer, start, position - start)
                if (!refill()) throw GatewayFailure(502, "上游响应分片不完整。")
                start = position
            }
        }

        private fun overLimit(): Nothing = throw NonRetryableFailure(502, "上游响应分片超出处理上限。")
    }

    internal fun decode(frame: JsonArray): GenerationChunk? {
        val generationId = (frame.at(4) as? JsonArray)?.let { it.at(1).integer ?: 0 }
        val candidate = frame.at(0)[0]
        val parts = candidate[0][0].items.mapNotNull(::decodePart)
        val reason = candidate[1].integer?.takeIf { it > 0 }?.let { finishReasons[it] ?: "UNKNOWN_FINISH_REASON_$it" }
        val feedback = frame.at(1)[0].integer?.takeIf { it >= 0 }?.let {
            objectOf("blockReason" to value(blockReasons.getOrNull(it) ?: "UNKNOWN_BLOCK_REASON_$it"),
                "blockReasonMessage" to value(frame.at(1)[2].text?.takeIf(String::isNotEmpty)),
                "safetyRatings" to decodeRatings(frame.at(1)[1]))
        }
        if (generationId != null && generation != null && generationId != generation) return null
        val chunk = GenerationChunk(parts, reason, candidate[3].text?.takeIf(String::isNotEmpty), feedback, Usage.decode(frame.at(2)),
            frame.at(7).text?.takeIf(String::isNotEmpty), candidate[7] as? JsonArray, candidate[8].text?.takeIf(String::isNotEmpty),
            decodeRatings(candidate[4]), decodeCitations(candidate[6]))
        if (generationId != null && generation == null) {
            if (!chunk.hasOutput) return null
            generation = generationId
        }
        return chunk.takeIf { it.hasOutput || it.hasMetadata || it.usage != null || feedback != null || it.grounding != null || it.checkpoint != null || it.responseId != null }
    }

    private fun decodePart(part: JsonElement): JsonObject? {
        if (part !is JsonArray || part.isEmpty() || part.size == 2 && part.at(0) is JsonArray && part.at(1).text != null) return null
        val thought = part.at(12).integer == 1 || part.at(12).boolean == true ||
            (part.at(12).present == null && part.at(0).boolean == true)
        val signature = value(part.at(14).text?.takeIf(String::isNotEmpty))
        fun objectPart(name: String, detail: JsonObject) = objectOf(name to detail, "thoughtSignature" to signature,
            "thought" to value(true.takeIf { thought }))
        for (slot in 25..26) {
            val event = part.at(slot)
            val name = event[1].text ?: continue
            val key = if (slot == 25) "args" else "response"
            return objectPart(if (slot == 25) "toolCall" else "toolResponse", objectOf(
                "id" to value(event[3].text), "toolType" to value(name.uppercase()), key to decodeStruct(event[2])))
        }
        (part.at(2) as? JsonArray)?.takeIf { it.size >= 2 }?.let {
            return objectPart("inlineData", objectOf("mimeType" to value(it.at(0).text.orEmpty()), "data" to value(it.at(1).text.orEmpty())))
        }
        ((part.at(10) as? JsonArray) ?: (part.at(3) as? JsonArray))?.let { call ->
            call.at(0).text?.takeIf(String::isNotEmpty)?.let { name ->
                return objectPart("functionCall", objectOf("name" to value(name), "args" to decodeStruct(call.at(1)), "id" to value(call.at(2).text)))
            }
        }
        ((part.at(11) as? JsonArray) ?: (part.at(4) as? JsonArray))?.let { response ->
            response.at(0).text?.let { name ->
                val inlineParts = response.at(7).items.mapNotNull { item -> item[0][0].text?.let { mime ->
                    objectOf("inlineData" to objectOf("mimeType" to value(mime), "data" to value(item[0][1].text.orEmpty())))
                } }
                return objectPart("functionResponse", objectOf("name" to value(name), "response" to decodeStruct(response.at(1)),
                    "id" to value(response.at(2).text),
                    "willContinue" to value(response.at(3).boolean ?: response.at(3).integer?.let { it == 1 }), "parts" to JsonArray(inlineParts).takeIf { it.isNotEmpty() }))
            }
        }
        part.at(6)[1].text?.let { uri -> return objectPart("fileData", objectOf("mimeType" to value(part.at(6)[0].text.orEmpty()), "fileUri" to value(uri))) }
        part.at(7)[1].text?.let { code -> return objectPart("executableCode", objectOf("language" to value(if (part.at(7)[0].integer == 1) "PYTHON" else "LANGUAGE_UNSPECIFIED"), "code" to value(code))) }
        part.at(8)[1].text?.let { output ->
            val outcome = when (part.at(8)[0].integer) { 2 -> "OUTCOME_FAILED"; 3 -> "OUTCOME_DEADLINE_EXCEEDED"; else -> "OUTCOME_OK" }
            return objectPart("codeExecutionResult", objectOf("outcome" to value(outcome), "output" to value(output)))
        }
        val text = part.at(1).text.orEmpty()
        if (text.isEmpty() && signature == null && !thought) return null
        return objectOf("text" to value(text), "thought" to value(true.takeIf { thought }), "thoughtSignature" to signature)
    }

    private fun decodeStruct(data: JsonElement?): JsonObject = when (data) {
        is JsonObject -> data
        else -> JsonObject(buildMap {
            for (entry in data.at(0).items) entry[0].text?.let { put(it, decodeScalar(entry[1])) }
        })
    }

    private fun decodeScalar(data: JsonElement?): JsonElement {
        if (data !is JsonArray) return data ?: JsonNull
        val flag = data.at(3).boolean ?: data.at(3).integer?.takeIf { it == 0 || it == 1 }?.let { it == 1 }
        return value(flag) ?: data.at(1).present ?: value(data.at(2).text) ?: data.at(4).present?.let(::decodeStruct)
            ?: (data.at(5) as? JsonArray)?.let { JsonArray(it.at(0).items.map(::decodeScalar)) } ?: JsonNull
    }

    companion object {
        private val blockReasons = listOf("BLOCK_REASON_UNSPECIFIED", "SAFETY", "OTHER", "BLOCKLIST", "PROHIBITED_CONTENT", "IMAGE_SAFETY")
        private val finishReasons = mapOf(1 to "STOP", 2 to "MAX_TOKENS", 3 to "SAFETY", 4 to "RECITATION", 5 to "OTHER",
            6 to "LANGUAGE", 7 to "BLOCKLIST", 8 to "PROHIBITED_CONTENT", 9 to "SPII", 10 to "MALFORMED_FUNCTION_CALL",
            11 to "IMAGE_SAFETY", 12 to "UNEXPECTED_TOOL_CALL", 13 to "TOO_MANY_TOOL_CALLS", 14 to "IMAGE_PROHIBITED_CONTENT",
            15 to "IMAGE_OTHER", 16 to "NO_IMAGE", 17 to "IMAGE_RECITATION", 18 to "MISSING_THOUGHT_SIGNATURE", 22 to "CONTINUATION")
    }
}
