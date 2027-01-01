package com.gggateway.gateway

import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject

// Some SDKs send both spellings and set the unused one to JSON null.
internal val JsonObject.interactionConfig: JsonElement?
    get() = this["generation_config"].present ?: this["generationConfig"].present

/** Convert client-supplied items/steps straight to the common generation request. */
internal class StatelessRequest(protocol: ApiProtocol, private val raw: JsonObject, search: Boolean = false) {
    private val active = linkedMapOf<String, JsonElement>().apply {
        if (search || raw["web_search_options"] is JsonObject) put("googleSearch", objectOf())
    }
    private val responses = protocol == ApiProtocol.RESPONSES
    private val config = if (responses) raw else raw.interactionConfig
    private val instructions = mutableListOf<String>()
    private val turns = mutableListOf<JsonObject>()
    private val calls = mutableMapOf<String, String>()
    private val recovery = ToolArgumentRecovery()
    private val parts = mutableListOf<JsonObject>()
    private var speaker = ""
    private var results = false
    private var pendingSignature: JsonElement? = null

    private fun invalid(message: String): Nothing = throw GatewayFailure(400, message)
    private fun JsonElement?.required(field: String) = text?.takeIf(String::isNotBlank) ?: invalid("$field is required")
    private fun option(vararg keys: String) =
        keys.firstNotNullOfOrNull { config[it].present } ?: keys.firstNotNullOfOrNull { raw[it].present }

    companion object {
        fun validate(raw: JsonObject) {
            for (field in listOf("store", "background")) {
                if (raw[field].present != null && raw[field] != value(false)) {
                    throw GatewayFailure(400, "$field must be false for stateless requests")
                }
            }
            for (field in listOf("previous_response_id", "previous_interaction_id", "conversation", "previousResponseId",
                "previousInteractionId", "continuation_token", "continuationToken", "agent", "agent_config", "agentConfig", "environment", "prompt")) {
                if (raw[field].present != null) throw GatewayFailure(400, "$field is unsupported. Send the full history in input")
            }
            if (raw["stream"].present != null && (raw["stream"].text != null || raw["stream"].boolean == null)) {
                throw GatewayFailure(400, "stream must be a boolean")
            }
            if (raw["tools"].present != null && raw["tools"] !is JsonArray) throw GatewayFailure(400, "tools must be an array")
            if (raw["input"].items.any { it["type"].text == "item_reference" || it["id"].present != null && it.fields.size == 1 }) {
                throw GatewayFailure(400, "item_reference is unsupported. Include the full item in input")
            }
        }
    }

    fun convert(onRecovered: ((Int, Int) -> Unit)? = null): JsonObject {
        validate(raw)
        raw["model"].required("model")
        val system = if (responses) raw["instructions"] else raw["system_instruction"].present ?: raw["systemInstruction"]
        system.present?.let { addInstructions(it) }
        updateTools(raw["tools"], remove = false)
        val input = raw["input"]
        when {
            input != null && input.text != null -> item(input)
            input is JsonArray && input.isNotEmpty() -> input.forEach { item(it) }
            input is JsonObject -> item(input)
            else -> invalid("input must be a non-empty string or array")
        }
        flushSignature()
        flush()
        if (turns.isEmpty()) invalid("input must contain conversation content")
        if (recovery.repaired + recovery.discarded > 0) onRecovered?.invoke(recovery.repaired, recovery.discarded)
        if (config != null && config !is JsonObject) invalid("generation_config must be an object")
        val choice = ToolChoice.parse(option("tool_choice", "toolChoice"))
        if (choice != null) active.keys.removeAll { !choice.permits(it) }
        val tools = mutableListOf<JsonObject>()
        val functions = mutableListOf<JsonObject>()
        for ((key, tool) in active) {
            if (key.startsWith("fn:")) {
                val fields = tool["function"].present ?: tool
                functions += objectOf("name" to value(key.drop(3)),
                    "description" to fields["description"].present, "parameters" to ToolSchema.parameters(fields))
            } else if (key != "image_generation") tools += objectOf(key to objectOf())
        }
        if (functions.isNotEmpty()) tools += objectOf("functionDeclarations" to JsonArray(functions))
        return objectOf(
            "contents" to JsonArray(turns),
            "systemInstruction" to objectOf("role" to value("user"),
                "parts" to wireList(text(instructions.joinToString("\n\n")))).takeIf { instructions.isNotEmpty() },
            "generationConfig" to generation(),
            "tools" to JsonArray(tools).takeIf { tools.isNotEmpty() },
            "toolConfig" to choice?.config(functions),
        )
    }

    // At a turn boundary a standalone signature can close the preceding answer.
    private fun flushSignature() {
        val proof = pendingSignature ?: return
        pendingSignature = null
        val prior = parts.lastOrNull()
        if (speaker == "model" && prior != null && prior["text"] != null &&
            prior["thought"].boolean != true && prior["thoughtSignature"] == null) {
            parts[parts.lastIndex] = JsonObject(prior + ("thoughtSignature" to proof))
        } else {
            add("model", objectOf("thoughtSignature" to proof))
        }
    }

    private fun flush() {
        if (parts.isEmpty()) return
        turns.add(objectOf("role" to value(speaker), "parts" to JsonArray(parts.toList())))
        parts.clear()
    }

    // A group of parallel calls and the corresponding results each form one turn.
    private fun add(role: String, part: JsonObject) {
        // A preceding thought may sign text, a built-in, an image or a function.
        // Preserve a distinct signature already supplied on the target part.
        val proof = pendingSignature?.takeIf {
            role == "model" && (part["thoughtSignature"] == null || part["thoughtSignature"] == it)
        }
        if (proof != null) pendingSignature = null else flushSignature()
        val result = part["functionResponse"] != null
        if (speaker != role || results != result) flush()
        speaker = role
        results = result
        parts.add(if (proof == null) part else JsonObject(part + ("thoughtSignature" to proof)))
    }

    private fun addInstructions(content: JsonElement?) {
        for (part in blocks(content)) {
            val instruction = part.text ?: part["text"].text ?: invalid("System instructions must contain text")
            if (instruction.isNotBlank()) instructions.add(instruction)
        }
    }

    private fun blocks(content: JsonElement?): List<JsonElement> = when {
        content is JsonArray && content.isNotEmpty() -> content
        content != null && (content is JsonObject || content.text != null) -> listOf(content)
        else -> invalid("A message must include content")
    }

    private fun emptyText(node: JsonElement) = node.text == "" || node["text"].text == ""

    private fun item(node: JsonElement, inheritedRole: String? = null) {
        val type = node["type"].text
        if (!responses && type == "system_input") {
            updateTools(node["removed_tools"], remove = true)
            updateTools(node["added_tools"], remove = false)
            if ((node["content"].present == null || node["content"] == JsonArray(emptyList())) &&
                (node["added_tools"].present != null || node["removed_tools"].present != null)) return
        }
        val role = node["role"].text ?: when (type) {
            "user_input" -> "user"
            "model_output" -> "model"
            "system_input" -> "system"
            else -> null
        }
        when {
            type == "item_reference" || (node["id"].present != null && node.fields.size == 1) ->
                invalid("item_reference is unsupported. Include the full item in input")
            role != null || type == "message" -> {
                val content = node["content"]
                when (role) {
                    "developer", "system" -> addInstructions(content)
                    "tool" -> addResult(node)
                    "user", "model", "assistant" -> {
                        val current = if (role == "user") "user" else "model"
                        val items = blocks(content)
                        if (node["id"].present != null && items.all(::emptyText)) invalid("Include the full message in input")
                        for (block in items) {
                            if (block["role"].present != null || block["type"].text in setOf("message", "user_input", "model_output")) {
                                invalid("Nested messages are unsupported")
                            }
                            item(block, current)
                        }
                    }
                    else -> invalid("Unsupported input role")
                }
            }
            type == "function_call" -> {
                val name = node["name"].required("function_call.name").trim()
                val id = (node["call_id"].present ?: node["id"]).required("function_call ID")
                if (id in calls) invalid("Duplicate function_call ID")
                calls[id] = name
                val parsed = recovery.parse(node["arguments"].present ?: node["args"])
                add("model", objectOf("functionCall" to objectOf("name" to value(name), "id" to value(id), "args" to parsed),
                    "thoughtSignature" to signature(node)))
            }
            type == "function_call_output" || type == "function_result" -> addResult(node)
            type == "reasoning" || type == "thought" -> {
                flushSignature()
                val entries = listOf(node["summary"], node["content"], node["text"]).firstNotNullOfOrNull { summary ->
                    val blocks = if (summary is JsonObject || summary.text != null) listOfNotNull(summary) else summary.items
                    blocks.filterNot(::emptyText).takeIf { it.isNotEmpty() }
                }.orEmpty()
                val signature = signature(node)
                if (entries.isEmpty() && node["encrypted_content"].present != null) {
                    invalid("encrypted_content is unsupported. Include a readable reasoning summary")
                }
                if (entries.isEmpty() && node["id"].present != null && signature == null && node["summary"] !is JsonArray) {
                    invalid("Include the full thought or reasoning item in input")
                }
                for (entry in entries) {
                    add("model", JsonObject(contentPart(entry) + objectOf("thought" to value(true))))
                }
                pendingSignature = signature
            }
            type == "code_execution_call" || type == "code_execution_result" -> {
                val step = if (type == "code_execution_call") {
                    objectOf("executableCode" to (node["arguments"] as? JsonObject ?: invalid("Missing code execution arguments")))
                } else {
                    val result = node["result"].present ?: invalid("Missing code execution result")
                    objectOf("codeExecutionResult" to objectOf(
                        "outcome" to value(if (node["is_error"].boolean == true) "OUTCOME_FAILED" else "OUTCOME_OK"),
                        "output" to value(result.text ?: result.toString())))
                }
                add("model", JsonObject(step + objectOf("thoughtSignature" to signature(node))))
            }
            type != null && type in setOf("google_search_call", "web_search_call", "google_search_result",
                "google_maps_call", "google_maps_result", "url_context_call", "url_context_result") -> {
                val result = type.endsWith("_result")
                val name = if (type == "web_search_call") "google_search" else type.substringBeforeLast('_')
                val detail = if (result) node["result"] else node["arguments"].present ?: node["action"]
                if (detail.present == null || !result && detail !is JsonObject) invalid("Include the full tool item in input")
                val data = if (result) objectOf("result" to detail, "is_error" to node["is_error"].present,
                    "search_suggestions" to node["search_suggestions"].present) else detail
                add("model", objectOf((if (result) "toolResponse" else "toolCall") to objectOf(
                    "toolName" to value(name), "id" to (node["call_id"] ?: node["id"]),
                    (if (result) "response" else "args") to data), "thoughtSignature" to signature(node)))
            }
            else -> {
                val current = inheritedRole ?: if (type in setOf("output_text", "image_generation_call", "refusal")) "model" else "user"
                val part = contentPart(node)
                if (part["text"].text == "") return
                val proof = signature(node).takeIf { current == "model" }
                add(current, if (proof == null) part else JsonObject(part + ("thoughtSignature" to proof)))
            }
        }
    }

    private fun signature(node: JsonElement): JsonElement? {
        val google = node["extra_content"]["google"].present ?: node["extraContent"]["google"]
        return value((node["signature"].text ?: node["thought_signature"].text ?: node["thoughtSignature"].text
            ?: google["thought_signature"].text ?: google["thoughtSignature"].text)
            ?.trim()?.takeIf { it.isNotEmpty() && !it.startsWith("AY89") })
    }

    private fun text(body: String) = objectOf("text" to value(body))

    private fun contentPart(node: JsonElement): JsonObject {
        node.text?.let { return text(it) }
        return when (val type = node["type"].text) {
            "text", "input_text", "output_text", "summary_text", "reasoning_text", null ->
                text(node["text"].text ?: invalid("Expected an input text block"))
            "refusal" -> text(node["refusal"].required("refusal"))
            "input_image", "image_url" -> {
                val part = RequestConversion.dataUri(node["image_url"]["url"].text ?: node["image_url"].text)
                    ?: invalid("input_image requires a Base64 data URL")
                val detail = (node["image_url"]["detail"].text ?: node["detail"].text)?.trim()?.lowercase()
                JsonObject(part + objectOf("mediaResolution" to value(detail?.takeIf { it == "low" || it == "high" })))
            }
            "input_audio", "input_file", "image", "image_generation_call", "audio", "video", "document" -> {
                val media = node["input_audio"].present ?: node
                val uri = media["uri"].text ?: media["file_url"].text
                val payload = media["data"].text ?: media["file_data"].text ?: media["result"].text
                    ?: uri?.takeIf { it.startsWith("data:") }
                val inline = RequestConversion.dataUri(payload)
                if (inline == null && payload != null && !RequestConversion.isInlinePayload(payload)) invalid("Malformed Base64 media data")
                val requested = (media["mime_type"].text ?: media["mimeType"].text)?.trim()?.takeIf(String::isNotEmpty)
                var mime = inline["inlineData"]["mimeType"].text ?: requested ?: when (type) {
                    "input_audio", "audio" -> RequestConversion.audioMime(media)
                    "input_file" -> if (media["filename"].text?.endsWith(".pdf", true) == true) "application/pdf" else "application/octet-stream"
                    "image", "image_generation_call" -> "image/" + (media["output_format"].text ?: "png")
                    "video" -> "video/mp4"
                    "document" -> "application/pdf"
                    else -> invalid("$type requires mime_type")
                }
                if (type == "audio" && ';' !in mime) {
                    media["sample_rate"].wholeInt?.takeIf { it > 0 }?.let { mime += ";rate=$it" }
                    media["channels"].wholeInt?.takeIf { it > 0 }?.let { mime += ";channels=$it" }
                }
                val data = when {
                    payload != null -> objectOf("inlineData" to objectOf("mimeType" to value(mime),
                        "data" to (inline["inlineData"]["data"] ?: value(payload))))
                    uri != null && type == "video" -> objectOf("fileData" to objectOf("mimeType" to value("video/*"), "fileUri" to value(uri)))
                    else -> invalid("$type requires inline Base64 data")
                }
                JsonObject(data + objectOf("mediaResolution" to media["resolution"].present,
                    "audioMetadata" to media["processing"].present.takeIf { type == "audio" },
                    "videoMetadata" to media["processing"].present.takeIf { type == "video" },
                    "documentMetadata" to media["processing"]["page_options"].present,
                    "spreadsheetMetadata" to media["processing"]["spreadsheet_options"].present))
            }
            else -> invalid("Unsupported input item or content type")
        }
    }

    private fun addResult(node: JsonElement) {
        val id = (node["call_id"].present ?: node["tool_call_id"]).required("call_id")
        val name = calls.remove(id) ?: invalid("Include the matching function_call before its result in input")
        if (node["name"].text?.trim()?.let { it.isNotEmpty() && it != name } == true) invalid("function_result.name does not match the call")
        val rawResult = node["output"].present ?: node["result"].present ?: node["content"].present ?: invalid("Function result is required")
        val blocks = if (rawResult is JsonArray) rawResult.map(::contentPart) else emptyList()
        val media = blocks.filter { it["inlineData"] != null }
        if (blocks.any { it["fileData"] != null }) invalid("Function results require inline media")
        val body = if (rawResult is JsonArray) value(blocks.mapNotNull { it["text"].text }.joinToString("\n")) else rawResult
        val parsed = body.text?.let(::parseStrictJsonOrNull) ?: body
        val response = when {
            node["is_error"].boolean == true -> objectOf("error" to parsed)
            parsed is JsonObject -> parsed
            else -> objectOf("result" to parsed)
        }
        add("user", objectOf("functionResponse" to objectOf("name" to value(name), "id" to value(id), "response" to response,
            "parts" to JsonArray(media).takeIf { it.isNotEmpty() })))
    }

    private fun generation(): JsonObject {
        val format = if (responses) raw["text"]["format"] else option("response_format", "responseFormat")
        val formats = if (format is JsonArray) format else listOfNotNull(format.present)
        fun formatType(item: JsonElement?): String? {
            if (responses) return item["type"].text
            return (item["type"].text ?: item.text)?.lowercase()
                ?: "text".takeIf { item["schema"] is JsonObject || item["json_schema"]["schema"] is JsonObject }
        }
        val text = formats.firstOrNull { formatType(it) in setOf("text", "json", "json_schema", "json_object") }
        val directSchema = if (responses) null else formats.firstOrNull {
            it is JsonObject && formatType(it) in setOf(null, "object", "array", "string", "integer", "number", "boolean")
        }
        val nestedSchema = if (responses) null else text["json_schema"]["schema"].present
        val schema = text["schema"].present ?: nestedSchema ?: directSchema ?: option("response_schema", "responseSchema")
        if (responses && text["type"].text == "json_schema" && schema !is JsonObject) invalid("text.format.schema is required")
        val requestedMime = text["mime_type"].text ?: text["mimeType"].text ?: option("response_mime_type", "responseMimeType").text
        val mime = requestedMime?.takeIf(String::isNotBlank)
            ?: "application/json".takeIf { schema != null || formatType(text) in setOf("json", "json_schema", "json_object") }
        val modalities = when {
            "image_generation" in active ->
                wireList(value("TEXT"), value("IMAGE"))
            responses -> null
            else -> JsonArray(formats.mapNotNull {
                when (val kind = formatType(it)) {
                    "text", "json", "json_schema", "json_object" -> value("TEXT")
                    "image", "audio", "video" -> value(kind.uppercase())
                    else -> null
                }
            }).takeIf { it.isNotEmpty() }
        }
        val reasoning = option("reasoning")
        val thinking = option("thinking_config", "thinkingConfig")
        val google = option("extra_body")["google"]
        val extra = google["thinking_config"].present ?: google["thinkingConfig"]
        fun control(key: String, alias: String) = option(key, alias) ?: thinking[key].present ?: thinking[alias].present
            ?: extra[key].present ?: extra[alias].present
        val level = control("thinking_level", "thinkingLevel").text ?: reasoning["effort"].text ?: option("reasoning_effort").text
        val summary = option("thinking_summaries", "thinkingSummaries").text ?: reasoning["summary"].text
        val includeThoughts = summary?.trim()?.takeIf(String::isNotEmpty)?.let { !it.equals("none", ignoreCase = true) }
            ?: control("include_thoughts", "includeThoughts").boolean
        val stops = option("stop_sequences", "stopSequences", "stop")
        return objectOf(
            "temperature" to option("temperature"), "topP" to option("top_p", "topP"), "topK" to option("top_k", "topK"),
            "maxOutputTokens" to option("max_output_tokens", "maxOutputTokens"),
            "mediaResolution" to option("media_resolution", "mediaResolution"),
            "stopSequences" to if (stops.text == null) stops else wireList(stops),
            "responseMimeType" to value(mime), "responseSchema" to schema,
            "responseModalities" to (modalities ?: option("response_modalities", "responseModalities")),
            "thinkingConfig" to objectOf("thinkingLevel" to value(level),
                "thinkingBudget" to control("thinking_budget", "thinkingBudget"),
                "includeThoughts" to value(includeThoughts)),
        )
    }

    private fun updateTools(tools: JsonElement?, remove: Boolean) {
        if (tools.present == null) return
        if (tools !is JsonArray) invalid("tools must be an array")
        for (tool in tools) {
            val key = ToolChoice.toolKey(tool, remove)
            if (remove) active.remove(key) else active[key] = tool
        }
    }
}

// Both Chat and stateless requests can restrict built-ins as well as named
// functions. A missing list leaves all tools available, an empty list leaves none.
internal class ToolChoice private constructor(private val mode: String, private val allowed: Set<String>?) {
    fun permits(key: String) = mode != "NONE" && (allowed == null || key in allowed)

    fun config(functions: List<JsonElement>): JsonObject {
        val names = if (allowed == null) null else functions.mapNotNull { it["name"] }
        return objectOf("functionCallingConfig" to objectOf("mode" to value(mode),
            "allowedFunctionNames" to names?.takeIf { it.isNotEmpty() }?.let(::JsonArray)))
    }

    companion object {
        private fun invalid(message: String): Nothing = throw GatewayFailure(400, message)

        fun toolKey(tool: JsonElement, selector: Boolean): String {
            val raw = tool["type"].text
            val type = if (selector) raw?.trim()?.lowercase() else raw
            return when (type) {
                "google_search", "web_search", "web_search_preview" -> "googleSearch"
                "code_execution" -> "codeExecution"
                "google_maps" -> "googleMaps"
                "url_context" -> "urlContext"
                "image_generation" -> type
                "function", null -> {
                    if (type == null && !selector) invalid("Unsupported tool type")
                    val name = (tool.text ?: tool["function"]["name"].text ?: tool["name"].text)?.trim()
                    if (name.isNullOrEmpty()) invalid("Missing tool name")
                    "fn:$name"
                }
                else -> invalid("Unsupported tool type")
            }
        }

        fun parse(choice: JsonElement?): ToolChoice? {
            if (choice.present == null) return null
            val options = choice["allowed_tools"] ?: choice
            val type = choice["type"].text?.trim()?.lowercase()
            when (type) {
                "auto", "none" -> return ToolChoice(type.uppercase(), null)
                "required" -> return ToolChoice("ANY", null)
            }
            val single = if (type == null) choice["function"] != null else type != "allowed_tools"
            val list = when {
                single -> listOf(requireNotNull(choice))
                type == "allowed_tools" || choice["allowed_tools"] != null || options["tools"] != null ->
                    options["tools"] as? JsonArray ?: invalid("allowed_tools.tools must be an array")
                else -> null
            }
            val requested = if (single) "any" else options.text ?: options["mode"].text ?: "auto".takeIf { list != null }
            val mode = when (requested?.trim()?.lowercase()) {
                "none" -> "NONE"
                "required", "any" -> "ANY"
                "validated" -> "VALIDATED"
                "auto" -> "AUTO"
                else -> invalid("Unsupported tool_choice")
            }
            return ToolChoice(mode, list?.mapTo(mutableSetOf()) { toolKey(it, true) })
        }
    }
}
