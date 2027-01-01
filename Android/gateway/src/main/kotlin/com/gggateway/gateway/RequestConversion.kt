package com.gggateway.gateway

import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import okhttp3.HttpUrl.Companion.toHttpUrlOrNull
import okio.utf8Size
import java.util.Locale
import java.util.UUID

internal class ThoughtSignatures(private val byteLimit: Long = 32L * 1024 * 1024) {
    private data class Entry(val signature: String, val expiration: Long, val bytes: Long)
    private var retainedBytes = 0L
    private val entries = LinkedHashMap<Pair<String, String>, Entry>(64, 0.75f, true)

    @Synchronized
    fun put(model: String, id: String, signature: String?) {
        if (id.isBlank() || signature.isNullOrBlank()) return
        val next = Entry(signature, System.currentTimeMillis() + 7_200_000, signature.utf8Size())
        val old = entries.put(model to id, next)
        retainedBytes += next.bytes - (old?.bytes ?: 0L)
        // The soft limit only evicts older calls, never the incoming signature.
        while (entries.size > 1 && (entries.size > 512 || retainedBytes > byteLimit)) {
            retainedBytes -= entries.remove(entries.keys.first())!!.bytes
        }
    }

    // Only the owning response can mutate this staging cache.
    fun commitTo(target: ThoughtSignatures) {
        for ((key, entry) in entries) target.put(key.first, key.second, entry.signature)
    }

    @Synchronized
    fun get(model: String, id: String): String? {
        val key = model to id
        val entry = entries[key] ?: return null
        if (entry.expiration > System.currentTimeMillis()) return entry.signature
        entries.remove(key)
        retainedBytes -= entry.bytes
        return null
    }
}

internal object RequestConversion {
    private const val UNSUPPORTED_FILE_URI_MESSAGE =
        "不支持通过 file_data 传入外部链接或文件 URI，请改用 inline_data（Base64）传入"

    private fun budgetValue(raw: JsonElement?): Int? {
        val present = raw.present ?: return null
        return present.wholeInt?.takeIf { it >= -1 }
            ?: throw GatewayFailure(400, "thinkingBudget 必须是大于或等于 -1 的整数")
    }

    fun gemini(
        protocol: ApiProtocol, raw: JsonObject, spec: ModelSpec, signatures: ThoughtSignatures,
        onRecovered: ((Int, Int) -> Unit)? = null,
    ): JsonObject {
        val converted = when (protocol) {
            ApiProtocol.GEMINI -> normalize(raw, GeminiContext.REQUEST)
            ApiProtocol.RESPONSES, ApiProtocol.INTERACTIONS -> StatelessRequest(protocol, raw, spec.googleSearch).convert(onRecovered)
            else -> messages(raw, spec, onRecovered)
        }
        val contents = converted["contents"].items
        if (contents.isEmpty()) throw GatewayFailure(400, "No valid conversation messages found")
        if (protocol == ApiProtocol.GEMINI || protocol.stateless) {
            validateGeminiMedia(contents, converted["systemInstruction"])
        }
        val config = converted["generationConfig"].fields.toMutableMap()
        config.remove("presencePenalty")
        config.remove("frequencyPenalty")
        // Client settings take precedence over ListModels and built-in defaults.
        fun sampling(key: String, fallback: Double) {
            val raw = config[key]
            if (raw?.text != null || raw.number == null) config[key] = JsonPrimitive(raw.protocolNumber ?: fallback)
        }
        sampling("temperature", spec.model.defaultTemperature ?: 1.0)
        sampling("topP", spec.model.defaultTopP ?: 0.95)
        config["topK"] = JsonPrimitive(config["topK"].wholeInt ?: spec.model.defaultTopK ?: 64)
        val maxTokens = config.remove("maxOutputTokens").wholeInt ?: spec.model.resolvedOutputLimit
        if (maxTokens != null) config["maxOutputTokens"] = JsonPrimitive(maxTokens)
        val thinking = (config.remove("thinkingConfig").present ?: config.remove("thinking_config")).fields.toMutableMap()
        if (thinking["includeThoughts"].boolean == null) thinking["includeThoughts"] = requireNotNull(value(true))
        val requestedLevel = (thinking.remove("thinkingLevel").text ?: thinking.remove("thinking_level").text)?.trim()?.uppercase()
        val aliasBudget = thinking.remove("thinking_budget")
        val budget = if (spec.thinking == null) budgetValue(thinking["thinkingBudget"].present ?: aliasBudget) else null
        if (budget != null) {
            thinking["thinkingBudget"] = requireNotNull(value(budget))
        }
        val suffixLevel = spec.thinking
        val explicitlyDisabled = requestedLevel == "NONE" || budget == 0
        if (suffixLevel != null) {
            if (spec.model.supportsThinkingLevelControl) {
                val resolved = spec.model.clampThinkingLevel(suffixLevel) ?: suffixLevel
                thinking["thinkingLevel"] = requireNotNull(value(resolved))
                thinking.remove("thinkingBudget")
            } else {
                legacyThinkingBudget(suffixLevel)?.let { thinking["thinkingBudget"] = requireNotNull(value(it)) }
            }
        } else if (explicitlyDisabled) {
            val lowestLevel = spec.model.effectiveThinkingLevels.firstOrNull()
            if (lowestLevel != null) {
                thinking["thinkingLevel"] = requireNotNull(value(lowestLevel))
                thinking.remove("thinkingBudget")
            } else {
                thinking["includeThoughts"] = requireNotNull(value(false))
                thinking["thinkingBudget"] = requireNotNull(value(0))
            }
        } else if (spec.model.supportsThinkingLevelControl) {
            val resolved = requestedLevel?.let(spec.model::clampThinkingLevel)
            if (resolved != null) {
                thinking["thinkingLevel"] = requireNotNull(value(resolved))
                thinking.remove("thinkingBudget")
            }
        } else if (requestedLevel != null && budget == null) {
            legacyThinkingBudget(requestedLevel)?.let { thinking["thinkingBudget"] = requireNotNull(value(it)) }
        }
        if (thinking["thinkingLevel"].text == null && spec.model.supportsThinkingLevelControl) {
            val caps = spec.model.wireCapabilities ?: Catalog.fallbackCapabilities(spec.model.name)
            if (budget != null && budget >= -1 && 52 in caps && 35 !in caps) {
                thinking.remove("thinkingBudget")
                spec.model.thinkingLevelForBudget(budget)?.let { thinking["thinkingLevel"] = requireNotNull(value(it)) }
            } else if (budget == null) {
                spec.model.resolvedDefaultThinkingLevel?.let { thinking["thinkingLevel"] = requireNotNull(value(it)) }
            }
        }
        config["thinkingConfig"] = JsonObject(thinking)
        val result = converted.fields.toMutableMap()
        result["contents"] = JsonArray(inject(contents, spec.model, signatures))
        result["generationConfig"] = JsonObject(config)
        if (spec.googleSearch && !protocol.stateless) {
            val tools = converted["tools"].items
            if (tools.none { it["googleSearch"].present != null }) {
                result["tools"] = JsonArray(tools + objectOf("googleSearch" to JsonObject(emptyMap())))
            }
        }
        return JsonObject(result)
    }

    private fun messages(request: JsonObject, spec: ModelSpec, onRecovered: ((Int, Int) -> Unit)?): JsonObject {
        val recovery = ToolArgumentRecovery()
        val messages = request["messages"].items
        if (messages.isEmpty()) throw GatewayFailure(400, "messages must be a non-empty array")
        val systemParts = mutableListOf<JsonObject>()
        val systemText = mutableListOf<String>()
        fun flushSystemText() {
            if (systemText.isEmpty()) return
            systemParts.add(text(systemText.joinToString("\n\n")))
            systemText.clear()
        }
        val contents = mutableListOf<JsonObject>()
        var toolParts = mutableListOf<JsonElement>()
        fun flushToolParts() {
            if (toolParts.isEmpty()) return
            contents.add(content("user", toolParts))
            toolParts = mutableListOf()
        }
        val namesById = mutableMapOf<String, String>()
        val onlySystem = messages.all { it["role"].text?.trim()?.lowercase() in setOf("system", "developer") }
        var collectingSystem = true
        for (message in messages) {
            val role = message["role"].text.orEmpty().trim().lowercase()
            if (collectingSystem && !onlySystem && role in setOf("system", "developer")) {
                for (part in openAIContent(message["content"])) {
                    if (part["inlineData"] != null) {
                        flushSystemText()
                        systemParts.add(part)
                    } else part["text"].text?.takeIf(String::isNotBlank)?.let(systemText::add)
                }
                continue
            }
            collectingSystem = false
            val body = message["content"]
            if (role == "tool") {
                val id = message["tool_call_id"].text.orEmpty()
                val name = message["name"].text?.trim()?.takeIf(String::isNotEmpty) ?: namesById[id] ?: "tool"
                toolParts.addAll(toolResult(id, name, body))
                continue
            }
            val parts = openAIContent(body).toMutableList().apply {
                for (tool in message["tool_calls"].items) {
                    val name = tool["function"]["name"].text?.trim()?.takeIf(String::isNotEmpty) ?: continue
                    val id = tool["id"].text.orEmpty()
                    if (id.isNotEmpty()) namesById[id] = name
                    val args = tool["function"]["arguments"]
                    val parsed = recovery.parse(args)
                    val extraGoogle = tool["extra_content"]["google"].present ?: tool["extraContent"]["google"]
                    val signature = (
                        extraGoogle["thought_signature"].text
                            ?: extraGoogle["thoughtSignature"].text
                            ?: tool["thought_signature"].text
                            ?: tool["thoughtSignature"].text
                    )?.trim()?.takeIf(String::isNotEmpty)?.takeUnless(::isVertexSignature)
                    add(functionCall(name, id, parsed, signature))
                }
            }
            if (parts.isEmpty()) continue
            flushToolParts()
            contents.add(content(if (role in setOf("assistant", "model")) "model" else "user", parts))
        }
        flushToolParts()
        flushSystemText()
        val (tools, calling) = tools(request)
        val format = request["response_format"]
        val stop = request["stop"]
        val stops = stop.text?.let { listOfNotNull(value(it.takeIf(String::isNotEmpty))) } ?: stop.items.filter { !it.text.isNullOrEmpty() }
        val config = objectOf("temperature" to request["temperature"].present, "topP" to request["top_p"].present, "topK" to request["top_k"].present,
            "maxOutputTokens" to (request["max_completion_tokens"].present ?: request["max_tokens"].present),
            "stopSequences" to JsonArray(stops).takeIf { stops.isNotEmpty() },
            "responseMimeType" to value("application/json".takeIf { format["type"].text in setOf("json_object", "json_schema") }),
            "responseSchema" to format["json_schema"]["schema"].present,
            "thinkingConfig" to thinking(request, spec))
        if (recovery.repaired + recovery.discarded > 0) onRecovered?.invoke(recovery.repaired, recovery.discarded)
        return objectOf("contents" to JsonArray(contents), "generationConfig" to config,
            "systemInstruction" to content("user", systemParts).takeIf { systemParts.isNotEmpty() },
            "tools" to JsonArray(tools).takeIf { tools.isNotEmpty() }, "toolConfig" to calling)
    }

    private fun content(role: String, parts: List<JsonElement>) = objectOf("role" to value(role), "parts" to JsonArray(parts))
    private fun text(text: String) = objectOf("text" to value(text))
    private fun inline(mime: String, data: String) = objectOf("inlineData" to objectOf("mimeType" to value(mime), "data" to value(data)))

    private fun openAIContent(content: JsonElement?): List<JsonObject> {
        val simple = content.text ?: content["text"].text
        if (simple != null) return listOf(text(simple)).takeUnless { simple.isEmpty() }.orEmpty()
        return content.items.mapNotNull { block ->
            when (block["type"].text) {
                "text", "input_text" -> block["text"].text?.takeIf(String::isNotEmpty)?.let(::text)
                "image_url", "input_image" -> {
                    val image = block["image_url"]
                    val part = dataUri(image["url"].text ?: image.text)
                        ?: throw GatewayFailure(400, "请使用 Base64 data URL 传入图片")
                    when (val detail = (image["detail"].text ?: block["detail"].text)?.trim()?.lowercase()) {
                        "low", "high" -> JsonObject(part + objectOf("mediaResolution" to value(detail)))
                        else -> part
                    }
                }
                "file", "input_file" -> inlineFile(block["file"] as? JsonObject ?: block)
                "input_audio" -> {
                    val audio = block["input_audio"]
                    val data = audio["data"].text?.trim()?.takeIf(String::isNotEmpty) ?: return@mapNotNull null
                    dataUri(data) ?: if (isInlinePayload(data)) inline(audioMime(audio), data)
                        else throw GatewayFailure(400, "请使用 Base64 数据或 data URL 传入音频")
                }
                else -> null
            }
        }
    }

    private fun inlineFile(file: JsonElement): JsonObject {
        fun invalid(): Nothing = throw GatewayFailure(400, "请使用 file_data 传入 Base64 文件，不支持文件 ID 或外部链接")
        val payload = file["file_data"].text ?: file["data"].text
            ?: (file["file_url"].text ?: file["uri"].text)?.takeIf { it.startsWith("data:") }
            ?: invalid()
        if (payload.startsWith("data:")) return dataUri(payload) ?: invalid()
        if (!isInlinePayload(payload)) invalid()
        val mime = (file["mime_type"].text ?: file["mimeType"].text)?.trim()?.takeIf(String::isNotEmpty)
            ?: if (file["filename"].text?.endsWith(".pdf", ignoreCase = true) == true) "application/pdf" else "application/octet-stream"
        return inline(mime, payload)
    }

    private fun isSupportedFileUri(raw: String?): Boolean {
        val trimmed = raw?.trim().orEmpty()
        if (trimmed.isEmpty()) return false
        val parsed = trimmed.toHttpUrlOrNull() ?: return false
        if (parsed.username.isNotEmpty() || parsed.password.isNotEmpty()) return false
        return when (parsed.host.lowercase(Locale.ROOT)) {
            "youtube.com", "www.youtube.com", "m.youtube.com", "youtu.be" ->
                parsed.encodedPath.isNotEmpty() && parsed.encodedPath != "/"
            else -> false
        }
    }

    private fun validateGeminiParts(parts: List<JsonElement>, inResult: Boolean = false) {
        for (part in parts) {
            if (part["fileData"].present != null) {
                val fileObj = part["fileData"] as? JsonObject
                    ?: throw GatewayFailure(400, UNSUPPORTED_FILE_URI_MESSAGE)
                if (inResult || !isSupportedFileUri(fileObj["fileUri"].text)) {
                    throw GatewayFailure(400, UNSUPPORTED_FILE_URI_MESSAGE)
                }
            }
            val nested = part["functionResponse"]["parts"].items
            if (nested.isNotEmpty()) validateGeminiParts(nested, inResult = true)
        }
    }

    private fun validateGeminiMedia(contents: List<JsonElement>, systemInstruction: JsonElement?) {
        for (content in contents) {
            validateGeminiParts(content["parts"].items)
        }
        if (systemInstruction != null) {
            validateGeminiParts(systemInstruction["parts"].items)
        }
    }

    internal fun audioMime(audio: JsonElement?): String {
        val mime = (audio["mime_type"].text ?: audio["mimeType"].text)?.trim()?.takeIf(String::isNotEmpty)
        val format = audio["format"].text?.trim()?.lowercase()?.takeIf(String::isNotEmpty) ?: "wav"
        return mime ?: "audio/$format"
    }

    // Exclude links and malformed data URLs without decoding the entire attachment.
    internal fun isInlinePayload(data: String) = data.isNotBlank() && ':' !in data

    internal fun dataUri(url: String?): JsonObject? {
        if (url == null || !url.startsWith("data:")) return null
        val comma = url.indexOf(',')
        if (comma < 12 || comma == url.lastIndex) return null
        val header = url.substring(5, comma)
        if (!header.endsWith(";base64")) return null
        val data = url.substring(comma + 1)
        if (!isInlinePayload(data)) return null
        return inline(header.removeSuffix(";base64").ifBlank { "application/octet-stream" }, data)
    }

    private fun functionCall(name: String, id: String, args: JsonObject?, thoughtSignature: String? = null) = objectOf(
        "functionCall" to objectOf(
            "name" to value(name),
            "id" to value(id.takeIf(String::isNotEmpty)),
            "args" to (args ?: JsonObject(emptyMap())),
        ),
        "thoughtSignature" to value(thoughtSignature),
    )

    private fun toolResult(id: String, name: String, body: JsonElement?): List<JsonObject> {
        val input = if (body is JsonArray) {
            value(body.mapNotNull { it["text"].text?.takeIf(String::isNotEmpty) }.joinToString("\n"))
        } else body.present
        val string = input.text
        val parsed = string?.takeIf(String::isNotBlank)?.let(::parseStrictJsonOrNull) ?: input
        val response = parsed as? JsonObject ?: objectOf("result" to (parsed ?: value("")))
        val media = openAIContent(body).filter { it["inlineData"] != null }
        return listOf(objectOf("functionResponse" to objectOf("name" to value(name), "id" to value(id.takeIf(String::isNotEmpty)), "response" to response))) + media
    }

    private fun thinking(request: JsonObject, spec: ModelSpec): JsonObject {
        val extra = request["extra_body"]
        val google = extra["google"]["thinking_config"].present ?: extra["google"]["thinkingConfig"]
        val candidates = listOf(request, extra, google)
        val explicit = request["thinking"].present ?: extra["thinking"]
        val type = explicit["type"].text?.trim()?.lowercase()
        val level = candidates.firstNotNullOfOrNull { it["thinking_level"].text ?: it["thinkingLevel"].text }
        val include = candidates.firstNotNullOfOrNull { it["include_thoughts"].boolean ?: it["includeThoughts"].boolean }
        val effort = candidates.firstNotNullOfOrNull { it["reasoning_effort"].text ?: it["reasoning"]["effort"].text }
        if (spec.thinking != null) {
            return objectOf("includeThoughts" to value(include ?: true))
        }
        val budget = if (explicit is JsonObject) null else budgetValue(
            candidates.firstNotNullOfOrNull { it["thinking_budget"].present ?: it["thinkingBudget"].present }
        )
        val supportsLevels = spec.model.supportsThinkingLevelControl
        val lowestLevel = spec.model.effectiveThinkingLevels.firstOrNull()

        fun control(raw: String): JsonObject {
            val normalized = raw.trim().uppercase()
            if (normalized == "NONE") {
                return if (lowestLevel != null) {
                    objectOf("includeThoughts" to value(include ?: true), "thinkingLevel" to value(lowestLevel))
                } else {
                    objectOf("includeThoughts" to value(false), "thinkingBudget" to value(0))
                }
            }
            if (supportsLevels) {
                val resolvedLevel = spec.model.clampThinkingLevel(normalized)
                return objectOf("includeThoughts" to value(include ?: true), "thinkingLevel" to value(resolvedLevel))
            }
            return objectOf("includeThoughts" to value(include ?: true), "thinkingBudget" to value(legacyThinkingBudget(normalized)))
        }

        val hasThinkingObject = explicit is JsonObject
        return when {
            type == "disabled" -> control("none")
            type == "enabled" -> {
                val tokens = budgetValue(explicit["budget_tokens"].present ?: explicit["budgetTokens"])
                if (tokens == 0 && lowestLevel != null) {
                    objectOf("includeThoughts" to value(include ?: true), "thinkingLevel" to value(lowestLevel))
                } else if (tokens == null && supportsLevels) {
                    control(if (spec.model.supportsThinkingVariant("HIGH")) "high" else spec.model.effectiveThinkingLevels.last())
                } else {
                    objectOf("includeThoughts" to value(include ?: (tokens != 0)), "thinkingBudget" to value(tokens ?: 1024))
                }
            }
            type == "adaptive" -> control(effort ?: "high")
            hasThinkingObject -> objectOf("includeThoughts" to value(include ?: true))
            level != null -> control(level)
            budget != null -> if (budget == 0 && lowestLevel != null) {
                objectOf("includeThoughts" to value(include ?: true), "thinkingLevel" to value(lowestLevel))
            } else {
                objectOf("includeThoughts" to value(include ?: (budget != 0)), "thinkingBudget" to value(budget))
            }
            effort != null -> control(effort)
            else -> objectOf("includeThoughts" to value(include ?: true))
        }
    }

    private fun legacyThinkingBudget(level: String): Int? = when (level) {
        "MINIMAL" -> 1
        "LOW" -> 1024
        "MEDIUM" -> 16_000
        "HIGH", "XHIGH", "MAX" -> 32_000
        else -> null
    }

    private fun tools(request: JsonObject): Pair<List<JsonObject>, JsonObject?> {
        val choice = ToolChoice.parse(request["tool_choice"])
        var search = request["web_search_options"] is JsonObject
        val declarations = request["tools"].items.mapNotNull { tool ->
            val type = tool["type"].text.orEmpty().trim().lowercase()
            if (type == "google_search" || type == "web_search" || type == "web_search_preview" ||
                tool["googleSearch"].present != null || tool["google_search"].present != null) {
                search = true
                return@mapNotNull null
            }
            if (type != "function") return@mapNotNull null
            val fields = tool["function"]
            val name = fields["name"].text?.trim()?.takeIf(String::isNotEmpty) ?: return@mapNotNull null
            if (choice?.permits("fn:$name") == false) return@mapNotNull null
            objectOf("name" to value(name), "description" to value(fields["description"].text),
                "parameters" to ToolSchema.parameters(fields))
        }
        val tools = buildList {
            if (search && choice?.permits("googleSearch") != false) add(objectOf("googleSearch" to objectOf()))
            if (declarations.isNotEmpty()) add(objectOf("functionDeclarations" to JsonArray(declarations)))
        }
        return tools to choice?.config(declarations)
    }

    internal fun requiresFunctionCallSignature(model: CatalogModel): Boolean {
        val lower = model.name.trim().lowercase(Locale.ROOT)
        if (!lower.startsWith("gemini-")) return false
        if (lower.startsWith("gemini-3") || lower.startsWith("gemini-4") || lower == "gemini-helium" || lower.startsWith("gemini-helium-")) {
            return true
        }
        if (lower.startsWith("gemini-1") || lower.startsWith("gemini-2") || lower.startsWith("gemini-omni")) {
            return false
        }
        model.thinkingLevels?.let { return it.isNotEmpty() }
        return true
    }

    // AI Studio can't reuse Vertex signatures. Treat them as missing before tool-call fallback.
    private fun isVertexSignature(signature: String?) = signature?.trimStart()?.startsWith("AY89") == true

    private fun inject(contents: List<JsonElement>, model: CatalogModel, signatures: ThoughtSignatures): List<JsonElement> {
        val lastUser = contents.indexOfLast(WireEncoder::startsUserTurn)
        val requires = requiresFunctionCallSignature(model)
        return contents.mapIndexed { index, content ->
            if (content !is JsonObject) return@mapIndexed content
            var first = true
            val parts = content["parts"].items.map { part ->
                val call = part["functionCall"]
                if (call !is JsonObject || part !is JsonObject) return@map part
                val fallback = first && requires && index > lastUser
                first = false
                if (!part["thoughtSignature"].text.isNullOrBlank()) return@map part
                val signature = signatures.get(model.name, call["id"].text.orEmpty())?.takeUnless(::isVertexSignature)
                    ?: "context_engineering_is_the_way_to_go".takeIf { fallback }
                if (signature != null) JsonObject(part + ("thoughtSignature" to requireNotNull(value(signature)))) else part
            }
            JsonObject(content + ("parts" to JsonArray(parts)))
        }
    }

    private enum class GeminiContext(val aliases: Map<String, String> = emptyMap()) {
        REQUEST(mapOf("system_instruction" to "systemInstruction", "safety_settings" to "safetySettings", "generation_config" to "generationConfig", "tool_config" to "toolConfig")),
        GENERATION(mapOf("stop_sequences" to "stopSequences", "max_output_tokens" to "maxOutputTokens", "top_p" to "topP", "top_k" to "topK",
            "response_mime_type" to "responseMimeType", "response_schema" to "responseSchema", "response_json_schema" to "responseJsonSchema",
            "response_modalities" to "responseModalities", "media_resolution" to "mediaResolution", "thinking_config" to "thinkingConfig")),
        THINKING(mapOf("include_thoughts" to "includeThoughts", "thinking_level" to "thinkingLevel", "thinking_budget" to "thinkingBudget")),
        CONTENT, RESPONSE,
        PART(mapOf("inline_data" to "inlineData", "file_data" to "fileData", "function_call" to "functionCall", "function_response" to "functionResponse",
            "executable_code" to "executableCode", "code_execution_result" to "codeExecutionResult", "thought_signature" to "thoughtSignature",
            "media_resolution" to "mediaResolution", "video_metadata" to "videoMetadata", "document_metadata" to "documentMetadata",
            "spreadsheet_metadata" to "spreadsheetMetadata", "audio_metadata" to "audioMetadata")),
        MEDIA(mapOf("mime_type" to "mimeType", "file_uri" to "fileUri")),
        TOOL(mapOf("function_declarations" to "functionDeclarations", "google_search" to "googleSearch", "code_execution" to "codeExecution",
            "google_maps" to "googleMaps", "url_context" to "urlContext")),
        DECLARATION(mapOf("parameters_json_schema" to "parametersJsonSchema")),
        TOOL_CONFIG(mapOf("function_calling_config" to "functionCallingConfig")),
        FUNCTION_CALLING(mapOf("allowed_function_names" to "allowedFunctionNames"));

        fun child(key: String): GeminiContext? = when (this) {
            REQUEST -> when (key) {
                "generationConfig" -> GENERATION
                "contents", "systemInstruction" -> CONTENT
                "tools" -> TOOL
                "toolConfig" -> TOOL_CONFIG
                else -> null
            }
            GENERATION -> THINKING.takeIf { key == "thinkingConfig" }
            CONTENT, RESPONSE -> PART.takeIf { key == "parts" }
            PART -> when (key) { "inlineData", "fileData" -> MEDIA; "functionResponse" -> RESPONSE; else -> null }
            TOOL -> DECLARATION.takeIf { key == "functionDeclarations" }
            TOOL_CONFIG -> FUNCTION_CALLING.takeIf { key == "functionCallingConfig" }
            else -> null
        }
    }

    private fun normalize(raw: JsonObject, context: GeminiContext): JsonObject = JsonObject(buildMap {
        for ((key, field) in raw) {
            val canonical = context.aliases[key] ?: key
            if (canonical != key && raw[canonical].present != null) continue
            if (context == GeminiContext.PART && canonical == "thoughtSignature" &&
                (field.text.isNullOrBlank() || isVertexSignature(field.text))) continue
            if (canonical == key && field.present == null && context.aliases.any { it.value == key && raw[it.key].present != null }) continue
            val child = context.child(canonical)
            put(canonical, when {
                child == null -> field
                field is JsonObject -> normalize(field, child)
                field is JsonArray -> JsonArray(field.map { if (it is JsonObject) normalize(it, child) else it })
                else -> field
            })
        }
    })
}

internal fun toolCallId() = "call_" + UUID.randomUUID().toString().replace("-", "").take(24)
