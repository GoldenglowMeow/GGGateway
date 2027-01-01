package com.gggateway.gateway

import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.RequestBody
import okio.Buffer
import okio.BufferedSink
import okio.HashingSink
import okio.blackholeSink
import okio.buffer

internal object WireEncoder {
    private object RequestSlot {
        const val MODEL = 0
        const val CONTENTS = 1
        const val SAFETY = 2
        const val CONFIG = 3
        const val PROOF = 4
        const val SYSTEM = 5
        const val TOOLS = 6
        const val REQUEST_FLAG = 10
        const val PREVIOUS_RESPONSE_ID = 11
        const val TOOL_CONFIG = 13
        const val CHECKPOINT = 16
    }

    private object ConfigSlot {
        const val STOP = 1
        const val MAX_TOKENS = 3
        const val TEMPERATURE = 4
        const val TOP_P = 5
        const val TOP_K = 6
        const val RESPONSE_MIME_TYPE = 7
        const val RESPONSE_SCHEMA = 8
        const val PRESENCE_PENALTY = 9
        const val FREQUENCY_PENALTY = 10
        const val IMAGE_OUTPUT = 14
        const val THINKING = 16
        const val MEDIA_RESOLUTION = 17
        const val CONTINUE_OUTPUT = 45
    }

    private object PartSlot {
        const val TEXT = 1
        const val INLINE_DATA = 2
        const val DRIVE_FILE = 5
        const val FILE_DATA = 6
        const val EXECUTABLE_CODE = 7
        const val CODE_RESULT = 8
        const val FUNCTION_CALL = 10
        const val FUNCTION_RESPONSE = 11
        const val THOUGHT = 12
        const val THOUGHT_SIGNATURE = 14
    }

    private object SchemaSlot {
        const val TYPE = 0
        const val FORMAT = 1
        const val DESCRIPTION = 2
        const val NULLABLE = 3
        const val ENUM_VALUES = 4
        const val ITEMS = 5
        const val PROPERTIES = 6
        const val REQUIRED = 7
        const val MIN_PROPERTIES = 8
        const val MAX_PROPERTIES = 9
        const val MINIMUM = 10
        const val MAXIMUM = 11
        const val MIN_LENGTH = 12
        const val MAX_LENGTH = 13
        const val PATTERN = 14
        const val EXAMPLE = 15
        const val ONE_OF = 16
        const val ANY_OF = 17
        const val ALL_OF = 18
        const val NOT = 19
        const val MAX_ITEMS = 20
        const val MIN_ITEMS = 21
        const val PROPERTY_ORDERING = 22
    }

    const val CONFIG = RequestSlot.CONFIG
    const val PROOF = RequestSlot.PROOF
    const val REQUEST_FLAG = RequestSlot.REQUEST_FLAG
    const val CHECKPOINT = RequestSlot.CHECKPOINT
    const val MAX_TOKENS = ConfigSlot.MAX_TOKENS
    const val CONTINUE_OUTPUT = ConfigSlot.CONTINUE_OUTPUT

    fun encode(body: JsonObject, model: String, capabilities: Set<Int>? = null): JsonArray {
        val caps = capabilities ?: Catalog.fallbackCapabilities(model)
        val contents = body["contents"].items.mapNotNull { content(it, caps) }
        if (contents.isEmpty()) throw GatewayFailure(400, "没有有效的对话内容")
        val settings = body["safetySettings"].items.mapNotNull(::safety)
        val tools = encodeTools(body["tools"].items, body["toolConfig"])
        return wire(
            RequestSlot.MODEL to value("models/$model"),
            RequestSlot.CONTENTS to JsonArray(contents),
            RequestSlot.SAFETY to JsonArray(settings).takeIf { it.isNotEmpty() },
            RequestSlot.CONFIG to config(body["generationConfig"], caps),
            RequestSlot.SYSTEM to content(body["systemInstruction"], caps, system = true),
            RequestSlot.TOOLS to JsonArray(tools).takeIf { it.isNotEmpty() },
            // The caller, not the account pool, owns this conversation ID.
            RequestSlot.PREVIOUS_RESPONSE_ID to value((body["previousResponseId"] ?: body["previous_response_id"]).text?.trim()?.takeIf(String::isNotEmpty)),
            RequestSlot.TOOL_CONFIG to toolConfig(tools, body["toolConfig"]),
        )
    }

    private val wireContentType = "application/json+protobuf; charset=utf-8".toMediaType()

    // Keep the zero-copy snapshot, but let only the gateway replay a generation.
    // OkHttp otherwise follows a 503 with Retry-After: 0 even with network retries off.
    fun requestBody(request: JsonArray, oneShot: Boolean = false): RequestBody {
        val buffer = Buffer()
        writeJsonParts(request, { buffer.writeUtf8(it) }, largeStrings = true, depthLimit = MAX_JSON_NESTING_DEPTH + 32)
        val bytes = buffer.snapshot()
        return object : RequestBody() {
            override fun contentType() = wireContentType
            override fun contentLength() = bytes.size.toLong()
            override fun isOneShot() = oneShot
            override fun writeTo(sink: BufferedSink) { sink.write(bytes) }
        }
    }

    fun contentDigest(request: JsonArray): String {
        val hash = HashingSink.sha256(blackholeSink())
        hash.buffer().use { sink ->
            var first = true
            for (turn in request.at(RequestSlot.CONTENTS).items) {
                for (part in turn[0].items) {
                    if (!first) sink.writeByte(32)
                    first = false
                    val text = digestFragment(part)
                    var start = 0
                    while (start < text.length) {
                        var end = minOf(start + 16_384, text.length)
                        if (end < text.length && text[end - 1].isHighSurrogate() && text[end].isLowSurrogate()) end--
                        sink.writeUtf8(text, start, end)
                        start = end
                    }
                }
            }
        }
        return hash.hash.hex()
    }

    private fun digestFragment(part: JsonElement): String = when {
        part[PartSlot.TEXT].text != null -> part[PartSlot.TEXT].text.orEmpty()
        part[PartSlot.INLINE_DATA] is JsonArray -> part[PartSlot.INLINE_DATA][1].text.orEmpty()
        part[PartSlot.DRIVE_FILE] is JsonArray -> part[PartSlot.DRIVE_FILE][0].text.orEmpty()
        else -> ""
    }

    fun promptSample(request: JsonArray): String {
        for (content in request.at(RequestSlot.CONTENTS).items.asReversed()) {
            val role = content[1].text?.trim()?.lowercase() ?: "user"
            if (role != "user") continue
            for (part in content[0].items.asReversed()) {
                val text = part[PartSlot.TEXT].text?.trim()
                if (!text.isNullOrEmpty()) return text.takeUtf16Safe(256)
            }
        }
        return ""
    }

    private fun toolConfig(tools: List<JsonElement>, config: JsonElement?): JsonArray? {
        val search = tools.any { it[3].present != null }
        val grouped = tools.any { it[1].present != null || it[10].present != null }
        val builtins = search || tools.any { it[0].present != null || it[7].present != null }
        val include = grouped && builtins || config["includeServerSideToolInvocations"].boolean == true ||
            config["include_server_side_tool_invocations"].boolean == true
        val zone = if (search) config["retrievalConfig"]["timeZone"].text ?: config["retrieval_config"]["time_zone"].text
            ?: java.util.TimeZone.getDefault().id else null
        return wire(0 to zone?.let { wire(2 to value(it)) }, 2 to value(1.takeIf { include })).takeIf { it.isNotEmpty() }
    }

    private fun speaker(role: String) = if (role.equals("model", true) || role.equals("assistant", true)) "model" else "user"

    // Use the same defaults and part filtering as the wire. A removed signature
    // may leave an empty user turn that must not suppress the current tool proof.
    fun startsUserTurn(node: JsonElement): Boolean {
        val parts = node["parts"].items
        return speaker(node["role"].text.orEmpty().trim()) == "user" &&
            parts.none { it["functionResponse"] is JsonObject } && parts.any { encodePart(it) != null }
    }

    private fun content(node: JsonElement?, caps: Set<Int>, system: Boolean = false): JsonArray? {
        val parts = node["parts"].items.mapNotNull { part(it, caps) }
        if (parts.isEmpty()) return null
        val role = node["role"].text?.trim().orEmpty()
        return wireList(JsonArray(parts), value(if (system && role.isNotEmpty()) role else speaker(role)))
    }

    private fun part(node: JsonElement, caps: Set<Int>): JsonArray? {
        val encoded = encodePart(node) ?: return null
        val data = node["inlineData"].present ?: node["fileData"].present
        val thought = node["thought"].boolean == true
        if (data == null && !thought) return encoded
        val slots = encoded.toMutableList()
        if (thought) slots.setSlot(PartSlot.THOUGHT, JsonPrimitive(1))
        if (data != null) {
            val resolution = node["mediaResolution"]
            if (108 in caps) mediaResolution(resolution, perPart = true)?.takeIf { (it.integer ?: 0) > 0 }?.let {
                slots.setSlot(19, wireList(it))
            }
            val video = node["videoMetadata"].present ?: data["videoMetadata"].present ?: data["video_metadata"].present
            if (video != null) {
                offsets(video, true)?.let { slots.setSlot(15, it) }
            } else if (110 in caps) {
                val document = node["documentMetadata"]
                val sheet = node["spreadsheetMetadata"]
                when {
                    document.present != null -> {
                        val pages = wire(0 to value((document["startPage"] ?: document["start_page"]).integer?.takeIf { it > 0 }),
                            1 to value((document["endPage"] ?: document["end_page"]).integer?.takeIf { it > 0 }),
                            2 to layers(document, listOf("PAGE_IMAGE", "PAGE_TEXT")))
                        if (pages.isNotEmpty()) slots.setSlot(44, pages)
                    }
                    sheet.present != null -> {
                        val cells = wire(0 to value((sheet["visibleCells"] ?: sheet["visible_cells"]).text?.trim()?.takeIf(String::isNotEmpty)),
                            1 to value((sheet["sheetIndex"] ?: sheet["sheet_index"]).integer?.takeIf { it > 0 }),
                            2 to layers(sheet, listOf("DATA", "FORMULAS", "VISUAL")))
                        if (cells.isNotEmpty()) slots.setSlot(45, cells)
                    }
                    else -> offsets(node["audioMetadata"], false)?.let { slots.setSlot(46, it) }
                }
            }
        }
        return JsonArray(slots)
    }

    private fun layers(node: JsonElement?, names: List<String>): JsonArray? {
        val codes = (node["contentLayers"] ?: node["content_layers"]).items.mapNotNull { entry ->
            names.indexOf(entry.text?.uppercase()).takeIf { it >= 0 }?.let { JsonPrimitive(it + 1) }
        }
        return JsonArray(codes).takeIf { it.isNotEmpty() }
    }

    private fun offsets(node: JsonElement?, video: Boolean): JsonArray? {
        if (node !is JsonObject) return null
        fun time(input: JsonElement?, start: Boolean): JsonArray? {
            val seconds = input.number ?: input.text?.removeSuffix("s")?.toDoubleOrNull() ?: return null
            if (!seconds.isFinite() || seconds < 0 || seconds >= 1e12 || (!start && seconds == 0.0)) return null
            if (video) return wireList(value(Math.round(seconds)))
            val nanos = Math.round((seconds - seconds.toLong()) * 1e9)
            return wire(0 to value(seconds.toLong() + nanos / 1_000_000_000),
                1 to value((nanos % 1_000_000_000).takeIf { it > 0 }))
        }
        return wire(0 to time(node["startOffset"] ?: node["start_offset"], true),
            1 to time(node["endOffset"] ?: node["end_offset"], false),
            2 to value(node["fps"].number?.takeIf { video && it > 0 })).takeIf { it.isNotEmpty() }
    }

    private fun encodePart(node: JsonElement): JsonArray? {
        val signature = value(node["thoughtSignature"].text?.takeIf { it.isNotEmpty() })
        (node["inlineData"] as? JsonObject)?.let { return wire(PartSlot.INLINE_DATA to inline(it), PartSlot.THOUGHT_SIGNATURE to signature) }
        (node["fileData"] as? JsonObject)?.let {
            return wire(
                PartSlot.FILE_DATA to wireList(value("video/*"), value(it["fileUri"].text.orEmpty().trim())),
                PartSlot.THOUGHT_SIGNATURE to signature,
            )
        }
        // Built-in tool events stay distinct from functions a client must run.
        val call = node["toolCall"].present ?: node["tool_call"].present
        val event = call ?: node["toolResponse"].present ?: node["tool_response"].present
        if (event != null) {
            val name = event["toolName"].text ?: event["tool_name"].text
                ?: (event["toolType"] ?: event["tool_type"]).text?.lowercase() ?: return null
            val inner = wire(1 to value(name), 2 to struct(event[if (call != null) "args" else "response"]), 3 to event["id"])
            return wire((if (call != null) 25 else 26) to inner, PartSlot.THOUGHT_SIGNATURE to signature)
        }
        (node["functionCall"] as? JsonObject)?.let {
            return wire(
                PartSlot.FUNCTION_CALL to wire(
                    0 to value(it["name"].text.orEmpty()),
                    1 to struct(it["args"]),
                    2 to value(it["id"].text?.takeIf(String::isNotEmpty)),
                ),
                PartSlot.THOUGHT_SIGNATURE to signature,
            )
        }
        (node["functionResponse"] as? JsonObject)?.let {
            val parts = it["parts"].items.mapNotNull { entry -> (entry["inlineData"] as? JsonObject)?.let { wireList(inline(it)) } }
            return wire(
                PartSlot.FUNCTION_RESPONSE to wire(
                    0 to value(it["name"].text.orEmpty()),
                    1 to struct(it["response"]),
                    2 to value(it["id"].text?.takeIf(String::isNotEmpty)),
                    3 to value((it["willContinue"] ?: it["will_continue"]).boolean?.let { flag -> if (flag) 1 else 0 }),
                    7 to JsonArray(parts).takeIf { parts.isNotEmpty() },
                ),
                PartSlot.THOUGHT_SIGNATURE to signature,
            )
        }
        (node["executableCode"] as? JsonObject)?.let {
            return wire(
                PartSlot.EXECUTABLE_CODE to wireList(
                    value(if (it["language"].text?.trim().equals("PYTHON", true)) 1 else 0),
                    value(it["code"].text.orEmpty()),
                ),
                PartSlot.THOUGHT_SIGNATURE to signature,
            )
        }
        (node["codeExecutionResult"] as? JsonObject)?.let {
            val outcome = when (it["outcome"].text?.trim()?.uppercase()) {
                "OUTCOME_FAILED" -> 2
                "OUTCOME_DEADLINE_EXCEEDED" -> 3
                else -> 1
            }
            return wire(
                PartSlot.CODE_RESULT to wireList(value(outcome), value(it["output"].text.orEmpty())),
                PartSlot.THOUGHT_SIGNATURE to signature,
            )
        }
        val thought = node["thought"].boolean == true
        val text = node["text"].text
        if (text == null && signature == null && !thought) return null
        return wire(
            PartSlot.TEXT to value(text.orEmpty()),
            PartSlot.THOUGHT to value(1.takeIf { thought }),
            PartSlot.THOUGHT_SIGNATURE to signature,
        )
    }

    private fun inline(data: JsonObject) = wireList(value(data["mimeType"].text ?: data["mime_type"].text.orEmpty()), value(data["data"].text.orEmpty()))

    private fun struct(data: JsonElement?, depth: Int = 0): JsonArray = wireList(JsonArray(data.fields.toSortedMap().map { (key, field) ->
        wireList(value(key), scalar(field, depth + 1))
    }))

    private fun scalar(node: JsonElement, depth: Int = 0): JsonArray {
        if (depth >= 64) throw GatewayFailure(400, "Tool data is nested too deeply")
        return when (node) {
            JsonNull -> wireList(value(0))
            is JsonObject -> wire(4 to struct(node, depth))
            is JsonArray -> wire(5 to wireList(JsonArray(node.map { scalar(it, depth + 1) })))
            is JsonPrimitive -> when {
                node.isString -> wire(2 to node)
                node.content == "true" || node.content == "false" -> wire(3 to node)
                isValidStrictJsonNumber(node) -> wire(1 to node)
                else -> wire(2 to JsonPrimitive(node.content))
            }
        }
    }

    private val categories = listOf("HARASSMENT", "HATE_SPEECH", "SEXUALLY_EXPLICIT", "DANGEROUS_CONTENT")
    private val thresholds = listOf("BLOCK_LOW_AND_ABOVE", "BLOCK_MEDIUM_AND_ABOVE", "BLOCK_ONLY_HIGH", "BLOCK_NONE", "OFF")
    private fun safety(node: JsonElement): JsonArray? {
        val category = categories.indexOf(node["category"].text?.trim()?.uppercase()?.removePrefix("HARM_CATEGORY_"))
        val threshold = thresholds.indexOf(node["threshold"].text?.trim()?.uppercase())
        if (category < 0 || threshold < 0) return null
        return wire(2 to value(category + 7), 3 to value(threshold + 1))
    }

    private fun config(node: JsonElement?, caps: Set<Int>): JsonArray? {
        val stop = node["stopSequences"].items.filter { !it.text.isNullOrEmpty() }
        val schema = if (node["responseMimeType"].text == "application/json") {
            (node["responseSchema"] as? JsonObject) ?: (node["responseJsonSchema"] as? JsonObject)
        } else null
        val modalities = node["responseModalities"].items.mapNotNull { it.text?.uppercase() }
        val image = if ("IMAGE" in modalities) wire(0 to value(2), 1 to value(1.takeIf { "TEXT" in modalities })) else null
        return wire(
            ConfigSlot.STOP to JsonArray(stop).takeIf { stop.isNotEmpty() },
            ConfigSlot.MAX_TOKENS to number(node["maxOutputTokens"]),
            ConfigSlot.TEMPERATURE to number(node["temperature"]),
            ConfigSlot.TOP_P to number(node["topP"]),
            ConfigSlot.TOP_K to number(node["topK"]).takeUnless { node["topK"].wholeInt == 0 },
            ConfigSlot.RESPONSE_MIME_TYPE to value(node["responseMimeType"].text?.takeIf(String::isNotEmpty)),
            ConfigSlot.RESPONSE_SCHEMA to schema?.takeIf { it.isNotEmpty() }?.let { schema(ToolSchema.clean(it)) },
            ConfigSlot.PRESENCE_PENALTY to number(node["presencePenalty"]),
            ConfigSlot.FREQUENCY_PENALTY to number(node["frequencyPenalty"]),
            // The web client sets config field 14 for capability 18 on non-audio requests.
            13 to value(1.takeIf { 18 in caps && "AUDIO" !in modalities }),
            ConfigSlot.IMAGE_OUTPUT to image,
            ConfigSlot.THINKING to thinking(node["thinkingConfig"].present ?: node["thinking_config"]),
            ConfigSlot.MEDIA_RESOLUTION to mediaResolution(node["mediaResolution"]),
        ).takeIf { it.isNotEmpty() }
    }

    private fun mediaResolution(node: JsonElement?, perPart: Boolean = false): JsonElement? {
        val level = node["level"] ?: node
        val code = level.wholeInt ?: when (level.text?.trim()?.uppercase()?.removePrefix("MEDIA_RESOLUTION_")) {
            "UNSPECIFIED" -> 0
            "LOW" -> 1
            "MEDIUM" -> 2
            "HIGH" -> 3
            "ULTRA_HIGH" -> 4
            else -> return null
        }
        return value(code.takeIf { it in 0..3 || perPart && it == 4 })
    }

    private val thinkingLevels = mapOf("LOW" to 1, "MEDIUM" to 2, "HIGH" to 3, "MINIMAL" to 4, "XHIGH" to 6)
    private fun thinking(node: JsonElement?): JsonArray? {
        val level = thinkingLevels[node["thinkingLevel"].text?.trim()?.uppercase() ?: node["thinking_level"].text?.trim()?.uppercase()]
        val budget = node["thinkingBudget"].wholeInt ?: node["thinking_budget"].wholeInt
        val include = node["includeThoughts"].boolean ?: node["include_thoughts"].boolean
        val mode = include?.let { if (it && (level != null || budget != 0)) 1 else 0 }
        return wire(0 to value(mode), 1 to value(budget?.takeIf { level == null && it >= -1 }), 3 to value(level)).takeIf { it.isNotEmpty() }
    }

    private fun encodeTools(tools: List<JsonElement>, configuration: JsonElement?): List<JsonElement> = buildList {
        val builtin = JsonArray(emptyList())
        val functions = mutableListOf<JsonArray>()
        val callConfig = configuration["functionCallingConfig"].present ?: configuration["function_calling_config"]
        val allowed = ((callConfig["allowedFunctionNames"] as? JsonArray) ?: callConfig["allowed_function_names"]).items.mapNotNull { it.text?.trim() }.toSet()
        val disabled = callConfig["mode"].text?.trim().equals("NONE", true)
        var hasSearch = false
        for (tool in tools) {
            if (tool["codeExecution"].present != null) add(wire(0 to builtin))
            if (!hasSearch && tool["googleSearch"].present != null) {
                add(wire(3 to wire(1 to wireList(builtin))))
                hasSearch = true
            }
            if (tool["googleMaps"].present != null) add(wire(10 to builtin))
            if (tool["urlContext"].present != null) add(wire(7 to builtin))
            if (disabled) continue
            val declarations = (tool["functionDeclarations"] as? JsonArray) ?: (tool["function_declarations"] as? JsonArray)
            declarations?.mapNotNullTo(functions) { declaration ->
                val name = declaration["name"].text?.trim()?.takeIf(String::isNotEmpty) ?: return@mapNotNullTo null
                if (allowed.isNotEmpty() && name !in allowed) return@mapNotNullTo null
                val parameters = ToolSchema.parameters(declaration)
                wire(0 to value(name), 1 to value(declaration["description"].text?.takeIf(String::isNotEmpty)),
                    2 to parameters?.let { schema(ToolSchema.clean(it, tool = true), tool = true, root = true) })
            }
        }
        if (functions.isNotEmpty()) add(wire(1 to JsonArray(functions)))
    }

    private val types = listOf("", "STRING", "NUMBER", "INTEGER", "BOOLEAN", "ARRAY", "OBJECT")
    private fun schema(node: JsonObject, tool: Boolean = false, root: Boolean = false): JsonArray {
        val enums = node["enum"].items
        val name = node["type"].text?.trim()?.uppercase()
        if (name == "NULL") throw GatewayFailure(400, "Schema 不支持单独的 NULL 类型，请指定具体类型并设置 nullable。")
        val type = name?.let { types.indexOf(it).coerceAtLeast(0) } ?: when {
            node["properties"] is JsonObject -> 6
            node["items"] is JsonObject -> 5
            enums.isEmpty() -> 0
            enums.all { it.text == null && it.boolean != null } -> 4
            enums.all { it.text == null && it.long != null } -> 3
            enums.all { it.text == null && it.number != null } -> 2
            else -> 1
        }
        val properties = node["properties"].fields
        val order = node["propertyOrdering"].items.mapNotNull { it.text }.filter { it in properties }.distinct()
        val names = order + properties.keys.filterNot { it in order }.sorted()
        val encodedProperties = names.mapNotNull { name -> (properties[name] as? JsonObject)?.let { wireList(value(name), schema(it, tool)) } }
        val items = (node["items"] as? JsonObject)?.let { schema(it, tool) }
            ?: wireList(value(if (tool) 1 else 0)).takeIf { type == 5 }
        fun branches(key: String) = JsonArray(node[key].items.filterIsInstance<JsonObject>().map { schema(it, tool) }).takeIf { it.isNotEmpty() }
        val one = branches("oneOf")
        val any = branches("anyOf")
        val all = branches("allOf")
        val inferred = (one ?: any ?: all)?.firstOrNull()?.at(0)?.integer
        val fallback = when {
            !tool -> 0
            root || node["properties"] != null -> 6
            items != null -> 5
            else -> 1
        }
        return wire(
            SchemaSlot.TYPE to value(if (type == 0) inferred ?: fallback else type),
            SchemaSlot.FORMAT to value(node["format"].text),
            SchemaSlot.DESCRIPTION to value(node["description"].text),
            SchemaSlot.NULLABLE to value(node["nullable"].boolean),
            SchemaSlot.ENUM_VALUES to JsonArray(enums.map {
                JsonPrimitive(if (tool) ToolSchema.enumValue(it) else it.text ?: it.toString())
            }).takeIf { enums.isNotEmpty() },
            SchemaSlot.ITEMS to items,
            SchemaSlot.PROPERTIES to JsonArray(encodedProperties).takeIf { it.isNotEmpty() },
            SchemaSlot.REQUIRED to node["required"],
            SchemaSlot.MIN_PROPERTIES to number(node["minProperties"]),
            SchemaSlot.MAX_PROPERTIES to number(node["maxProperties"]),
            SchemaSlot.MINIMUM to number(node["minimum"]),
            SchemaSlot.MAXIMUM to number(node["maximum"]),
            SchemaSlot.MIN_LENGTH to number(node["minLength"]),
            SchemaSlot.MAX_LENGTH to number(node["maxLength"]),
            SchemaSlot.PATTERN to value(node["pattern"].text),
            SchemaSlot.EXAMPLE to node["example"].present?.let { scalar(it) },
            SchemaSlot.ONE_OF to one,
            SchemaSlot.ANY_OF to any,
            SchemaSlot.ALL_OF to all,
            SchemaSlot.NOT to (node["not"] as? JsonObject)?.let { schema(it, tool) },
            SchemaSlot.MAX_ITEMS to number(node["maxItems"]),
            SchemaSlot.MIN_ITEMS to number(node["minItems"]),
            SchemaSlot.PROPERTY_ORDERING to JsonArray(order.map(::JsonPrimitive)).takeIf { it.isNotEmpty() },
        )
    }

    private fun number(node: JsonElement?): JsonElement? = (node as? JsonPrimitive)?.takeIf(::isValidStrictJsonNumber)
}
