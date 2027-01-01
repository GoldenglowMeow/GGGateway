package com.gggateway.gateway

import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import java.time.Instant
import java.util.UUID

private typealias Emit = suspend (OutputEvent) -> Unit

internal fun JsonElement.statelessToolName(): String? =
    when (val type = (this["toolType"].text ?: this["toolName"].text)?.lowercase()) {
        "search", "google_search", "google_search_web" -> "google_search"
        "google_maps", "url_context" -> type
        else -> null
    }

/** Both representations read the original merged parts. SSE deltas use the same group boundaries and IDs. */
internal class StatelessOutput(protocol: ApiProtocol, private val model: String, request: JsonObject) {
    private val responses = protocol == ApiProtocol.RESPONSES
    private val token = UUID.randomUUID().toString().replace("-", "")
    private val id = (if (responses) "resp_" else "v1_") + token
    private val created = Instant.now()
    private val streamArguments = !responses && request.interactionConfig.let { config ->
        (config["stream_function_call_arguments"].present ?: config["streamFunctionCallArguments"]).boolean == true
    }
    private val options = if (!responses) objectOf() else objectOf(
        "store" to value(false), "background" to value(false), "previous_response_id" to JsonNull,
        "instructions" to (request["instructions"] ?: JsonNull), "max_output_tokens" to (request["max_output_tokens"] ?: JsonNull),
        "metadata" to (request["metadata"].present ?: objectOf()), "parallel_tool_calls" to (request["parallel_tool_calls"].present ?: value(true)),
        "tools" to (request["tools"].present ?: wireList()), "tool_choice" to (request["tool_choice"].present ?: value("auto")),
        "text" to (request["text"].present ?: objectOf("format" to objectOf("type" to value("text")))),
        "reasoning" to (request["reasoning"].present ?: objectOf("effort" to JsonNull, "summary" to JsonNull)),
        "temperature" to (request["temperature"].present ?: value(1)), "top_p" to (request["top_p"].present ?: value(1)),
        "truncation" to value("disabled"), "user" to (request["user"].present ?: JsonNull),
    )
    private var sequence = 0
    private var index = 0
    private var activePart: Int? = null
    private var interactionGroup = -1
    private var previousThought: Boolean? = null
    private var textSignature: JsonElement? = null
    private var endedAt: Instant? = null
    private var failed: JsonObject? = null

    private fun usage(count: Usage): JsonObject = if (responses) {
        objectOf("input_tokens" to value(Usage.count(count.input, count.tools)),
            "input_tokens_details" to objectOf("cached_tokens" to value(count.cached)),
            "output_tokens" to value(Usage.count(count.output, count.thoughts)),
            "output_tokens_details" to objectOf("reasoning_tokens" to value(count.thoughts)),
            "total_tokens" to value(count.total))
    } else {
        fun breakdown(slot: Int) = count.details[slot]?.let { entries ->
            JsonArray(entries.map { (modality, tokens) -> objectOf("modality" to value(modality.lowercase()), "tokens" to value(tokens)) })
        }
        objectOf("total_input_tokens" to value(count.input), "total_output_tokens" to value(count.output),
            "input_tokens_by_modality" to breakdown(4), "cached_tokens_by_modality" to breakdown(5),
            "output_tokens_by_modality" to breakdown(6), "tool_use_tokens_by_modality" to breakdown(8),
            "total_thought_tokens" to value(count.thoughts), "total_tool_use_tokens" to value(count.tools),
            "total_cached_tokens" to value(count.cached), "total_tokens" to value(count.total))
    }

    private fun envelope(status: String, output: List<JsonObject> = emptyList(), count: Usage? = null,
        incomplete: String? = null, error: JsonObject? = null): JsonObject {
        val time = if (status == "in_progress") created else endedAt ?: Instant.now().also { endedAt = it }
        return if (responses) JsonObject(options + objectOf(
            "object" to value("response"), "id" to value(id), "model" to value(model),
            "created_at" to value(created.epochSecond), "status" to value(status),
            "completed_at" to (value(time.epochSecond.takeIf { status == "completed" }) ?: JsonNull),
            "output" to JsonArray(output), "error" to (error ?: JsonNull),
            "incomplete_details" to (incomplete?.let { objectOf("reason" to value(it)) } ?: JsonNull),
            "usage" to (count?.let(::usage) ?: JsonNull),
        )) else objectOf(
            "object" to value("interaction"), "id" to value(id), "model" to value(model),
            "created" to value(created.toString()), "updated" to value(time.toString()), "status" to value(status),
            "steps" to JsonArray(output), "usage" to count?.let(::usage), "error" to error,
        )
    }

    fun response(parts: List<JsonObject>, count: Usage?, finish: String?, blocked: Boolean,
        message: String?, skippedAudio: Boolean, notes: Map<Int, List<JsonObject>>): JsonObject {
        failed?.let { return it }
        val incomplete = when {
            blocked -> "content_filter"
            finish == "MAX_TOKENS" -> "max_output_tokens"
            else -> null
        }
        val unsuccessful = finish != null && finish !in setOf("", "STOP", "FINISH_REASON_UNSPECIFIED")
        val output = mutableListOf<JsonObject>()
        for ((i, part) in parts.withIndex()) {
            // Tools and images close immediately. A terminal error can only interrupt open text.
            val unfinished = i == parts.lastIndex && part["text"] != null && (incomplete != null || unsuccessful)
            output.addAll(items(part, i, notes[i].orEmpty(), unfinished))
        }
        val status = when {
            incomplete != null -> "incomplete"
            unsuccessful -> "failed"
            !responses && output.any { it["type"].text == "function_call" } -> "requires_action"
            else -> "completed"
        }
        // A finish diagnostic describes the status. Only a completed audio-only
        // Responses reply needs the compatibility message in place of its media.
        val error = if (status == "failed") objectOf("code" to value("server_error"),
            "message" to value(message?.takeIf(String::isNotBlank) ?: finish)) else null
        if (responses && skippedAudio && status == "completed" &&
            output.none { it["type"].text in setOf("message", "function_call", "image_generation_call") }) {
            output.addAll(items(objectOf("text" to value(AUDIO_ONLY_MESSAGE)), parts.size))
        }
        return envelope(status, output, count ?: Usage(), incomplete, error)
    }

    // Interactions places a separate thought before a call or media, but after its signed text.
    private fun interactionSteps(step: JsonObject, signature: JsonElement?, afterText: Boolean = false): List<JsonObject> {
        if (signature == null) return listOf(step)
        val thought = objectOf("type" to value("thought"), "signature" to signature)
        return if (afterText) listOf(step, thought) else listOf(thought, step)
    }

    private fun items(part: JsonObject, i: Int, notes: List<JsonObject> = emptyList(), incomplete: Boolean = false): List<JsonObject> {
        val call = part["functionCall"]
        val signature = part["thoughtSignature"].present
        val status = value(if (incomplete) "incomplete" else "completed")
        val key = "${token}_$i"
        if (call != null) {
            val args = call["args"].present ?: objectOf()
            if (responses) return listOf(objectOf("type" to value("function_call"), "id" to value("fc_$key"), "status" to status,
                "call_id" to call["id"], "name" to call["name"], "arguments" to value(args.toString()),
                "extra_content" to signature?.let { objectOf("google" to objectOf("thought_signature" to it)) }))
            return interactionSteps(
                objectOf("type" to value("function_call"), "id" to call["id"], "name" to call["name"], "arguments" to args),
                signature,
            )
        }
        if (!responses) {
            part["executableCode"]?.let { code ->
                val args = objectOf("language" to value(code["language"].text?.lowercase() ?: "python"), "code" to code["code"])
                return listOf(objectOf("type" to value("code_execution_call"), "id" to code["id"],
                    "arguments" to args, "signature" to signature))
            }
            part["codeExecutionResult"]?.let { result ->
                val error = result["outcome"].text?.let { it != "OUTCOME_OK" } == true
                return listOf(objectOf("type" to value("code_execution_result"), "call_id" to result["id"],
                    "result" to value(result["output"].text.orEmpty()), "signature" to signature, "is_error" to value(true).takeIf { error }))
            }
        }
        val builtIn = part["toolCall"] ?: part["toolResponse"]
        if (builtIn != null) {
            val name = builtIn.statelessToolName() ?: return emptyList()
            if (responses && name != "google_search") return emptyList()
            val arguments = builtIn["args"]
            if (responses) {
                if (arguments == null) return emptyList()
                val query = arguments["query"] ?: arguments["queries"][0]
                return listOf(objectOf("type" to value("web_search_call"), "id" to (builtIn["id"] ?: value("ws_$key")), "status" to status,
                    "extra_content" to signature?.let { objectOf("google" to objectOf("thought_signature" to it)) },
                    "action" to objectOf("type" to value("search"), "query" to query, "queries" to arguments["queries"])))
            }
            val result = builtIn["response"]
            val searchArgs = if (name == "google_search" && arguments["query"].text != null && arguments["queries"] == null)
                objectOf("queries" to wireList(arguments["query"])) else arguments
            return listOf(if (arguments != null) objectOf("type" to value("${name}_call"),
                "id" to builtIn["id"], "arguments" to searchArgs, "signature" to signature)
            else objectOf("type" to value("${name}_result"), "call_id" to builtIn["id"],
                "result" to (result["result"] ?: result["results"] ?: wireList()), "signature" to signature,
                "is_error" to (result["is_error"] ?: result["isError"]),
                "search_suggestions" to (result["search_suggestions"] ?: result["searchSuggestions"])))
        }
        val thought = part["thought"].boolean == true
        val media = part["inlineData"] ?: part["fileData"]
        if (responses && part["inlineData"] != null) {
            val mime = media["mimeType"].text.orEmpty().lowercase()
            if (thought || !mime.startsWith("image/")) return emptyList()
            val format = mime.substringAfter('/').substringBefore(';').let { if (it == "jpg") "jpeg" else it }
            return listOf(objectOf("type" to value("image_generation_call"), "id" to value("ig_$key"), "status" to status,
                "result" to media["data"], "output_format" to value(format),
                "extra_content" to signature?.let { objectOf("google" to objectOf("thought_signature" to it)) }))
        }
        val block = if (!responses && media != null) {
            val mime = media["mimeType"].text.orEmpty()
            val type = mime.substringBefore('/').lowercase().takeIf { it in setOf("image", "audio", "video") } ?: "document"
            val parameters = if (type == "audio") mime.split(';').drop(1).associate {
                it.substringBefore('=').trim() to it.substringAfter('=').trim().toIntOrNull()?.takeIf { n -> n > 0 }
            } else emptyMap()
            objectOf("type" to value(type), "mime_type" to value(mime.substringBefore(';').lowercase()),
                "data" to media["data"], "uri" to media["fileUri"],
                "sample_rate" to value(parameters["rate"]), "channels" to value(parameters["channels"]))
        } else {
            val text = visibleText(part)
            if (text.isNullOrEmpty()) {
                return if (!responses && signature != null) listOf(objectOf("type" to value("thought"), "signature" to signature))
                else emptyList()
            }
            val type = when {
                !responses -> "text"
                thought -> "summary_text"
                else -> "output_text"
            }
            objectOf("type" to value(type), "text" to value(text), "logprobs" to wireList().takeIf { responses && !thought },
                "annotations" to JsonArray(notes).takeIf { !thought && (responses || notes.isNotEmpty()) })
        }
        if (!responses && !thought) {
            val output = objectOf("type" to value("model_output"), "content" to wireList(block))
            return interactionSteps(output, signature, afterText = media == null)
        }
        return listOf(when {
            !responses -> objectOf("type" to value("thought"), "summary" to wireList(block), "signature" to signature)
            thought -> objectOf("type" to value("reasoning"), "id" to value("rs_$key"), "status" to status, "summary" to wireList(block))
            else -> objectOf("type" to value("message"), "id" to value("msg_$key"), "role" to value("assistant"),
                "status" to status, "content" to wireList(block))
        })
    }

    private fun event(type: String, vararg fields: Pair<String, JsonElement?>): OutputEvent {
        val serial = sequence++
        val body = if (responses) objectOf("type" to value(type), "sequence_number" to value(serial), *fields)
            else objectOf("event_type" to value(type), "event_id" to value("evt_${token}_$serial"), *fields)
        return OutputEvent(body, type)
    }

    private suspend fun start(emit: Emit) {
        if (sequence != 0) return
        val initial = envelope("in_progress")
        if (responses) {
            emit(event("response.created", "response" to initial))
            emit(event("response.in_progress", "response" to initial))
        } else {
            emit(event("interaction.created", "interaction" to JsonObject(initial - "steps")))
            emit(event("interaction.status_update", "interaction_id" to value(id), "status" to value("in_progress")))
        }
    }

    // Interactions ends with metadata only. Track text boundaries without
    // retaining a second copy of the output, including large inline media.
    private fun interactionIndex(part: JsonObject): Int {
        val thought = if (part["text"].text == null) null else part["thought"].boolean == true
        if (thought == null || thought != previousThought) interactionGroup++
        previousThought = thought.takeIf { part["thoughtSignature"].text.isNullOrEmpty() }
        return interactionGroup
    }

    suspend fun part(part: JsonObject, buffer: PartBuffer?, annotations: (Int) -> List<JsonObject>, emit: Emit) {
        val group = if (responses) requireNotNull(buffer).lastIndex else interactionIndex(part)
        val previous = activePart
        if (previous != null && previous != group) {
            val notes = annotations(previous)
            val item = if (responses) items(requireNotNull(buffer).completed(previous), previous, notes).last() else objectOf()
            close(item, emit, notes)
        }
        // A signed text tail must not close the step before grounding arrives.
        val signedText = !responses && part["thought"].boolean != true && part["text"].text != null &&
            part["thoughtSignature"].present != null && (previous == group || part["text"].text != "")
        if (signedText) textSignature = part["thoughtSignature"]
        if (previous == group && part["text"].text == "" && part["thought"].boolean != true) return
        val incoming = items(if (signedText) JsonObject(part - "thoughtSignature") else part, group)
        for ((position, item) in incoming.withIndex()) {
            start(emit)
            if (activePart == null) {
                open(item, emit)
                activePart = group
            }
            delta(item, emit)
            if (position != incoming.lastIndex || part["text"].text == null) close(item, emit)
        }
    }

    suspend fun finish(response: JsonObject, emit: Emit) {
        start(emit)
        val output = response["output"].items
        while (index < output.size) {
            val item = output[index] as JsonObject
            if (activePart == null) {
                open(item, emit)
                delta(item, emit)
            }
            close(item, emit)
        }
        emit(event("response.${response["status"].text}", "response" to response))
    }

    suspend fun finishInteraction(count: Usage?, finish: String?, calls: Boolean,
        annotations: (Int) -> List<JsonObject>, emit: Emit) {
        start(emit)
        activePart?.let { close(objectOf(), emit, annotations(it)) }
        val status = when {
            finish == "MAX_TOKENS" -> "incomplete"
            calls -> "requires_action"
            else -> "completed"
        }
        val interaction = envelope(status, count = count ?: Usage())
        emit(event("interaction.completed", "interaction" to JsonObject(interaction - "steps")))
    }

    suspend fun error(failure: GatewayFailure, partial: List<JsonObject>, count: Usage?,
        notes: Map<Int, List<JsonObject>>, emit: Emit) {
        if (responses) start(emit)
        val error = if (!responses) interactionError(failure) else objectOf("code" to value(if (failure.status == 429) "rate_limit_exceeded" else "server_error"),
            "message" to value(failure.message ?: "Generation failed"))
        val output = partial.flatMapIndexed { i, part -> items(part, i, notes[i].orEmpty(), incomplete = i == activePart) }
        if (responses && activePart != null) {
            output.getOrNull(index)?.let { close(it, emit) }
        }
        val response = envelope("failed", output, count ?: Usage(), error = error)
        failed = response
        emit(if (responses) event("response.failed", "response" to response) else event("error", "error" to error))
    }

    private fun itemEvent(type: String, item: JsonObject, vararg fields: Pair<String, JsonElement?>): OutputEvent =
        event("response.$type", "output_index" to value(index), "item_id" to item["id"], *fields)

    private suspend fun open(item: JsonObject, emit: Emit) {
        val type = item["type"].text
        if (!responses) {
            val step = when (type) {
                "model_output", "thought" -> objectOf("type" to item["type"])
                "function_call" -> if (streamArguments) JsonObject(item + ("arguments" to objectOf())) else item
                "google_search_call", "google_search_result", "google_maps_call", "google_maps_result",
                "url_context_call", "url_context_result", "code_execution_call", "code_execution_result" -> objectOf("type" to item["type"], "id" to item["id"], "call_id" to item["call_id"])
                else -> item
            }
            emit(event("step.start", "index" to value(index), "step" to step))
            return
        }
        val initial = when (type) {
            "message" -> JsonObject(item + objectOf("content" to wireList(), "status" to value("in_progress")))
            "reasoning" -> JsonObject(item + objectOf("summary" to wireList(), "status" to value("in_progress")))
            "image_generation_call" -> JsonObject(item + objectOf("result" to JsonNull, "status" to value("in_progress")))
            "function_call" -> JsonObject(item + objectOf("arguments" to value(""), "status" to value("in_progress")))
            else -> JsonObject(item + objectOf("status" to value("in_progress")))
        }
        emit(event("response.output_item.added", "output_index" to value(index), "item" to initial))
        when (type) {
            "message" -> emit(itemEvent("content_part.added", item, "content_index" to value(0),
                "part" to objectOf("type" to value("output_text"), "text" to value(""), "annotations" to wireList(), "logprobs" to wireList())))
            "reasoning" -> emit(itemEvent("reasoning_summary_part.added", item, "summary_index" to value(0),
                "part" to objectOf("type" to value("summary_text"), "text" to value(""))))
        }
    }

    private suspend fun delta(item: JsonObject, emit: Emit) {
        val content = item["content"][0]
        val summary = item["summary"][0]
        when (item["type"].text) {
            "message" -> emit(itemEvent("output_text.delta", item, "content_index" to value(0),
                "delta" to content["text"], "logprobs" to wireList()))
            "reasoning" -> emit(itemEvent("reasoning_summary_text.delta", item, "summary_index" to value(0), "delta" to summary["text"]))
            "function_call" -> if (responses) {
                emit(itemEvent("function_call_arguments.delta", item, "delta" to item["arguments"]))
            } else if (streamArguments) {
                emit(event("step.delta", "index" to value(index), "delta" to objectOf("type" to value("arguments_delta"),
                    "arguments" to value(item["arguments"].toString()))))
            }
            "model_output" -> emit(event("step.delta", "index" to value(index), "delta" to content))
            "google_search_call", "google_search_result", "google_maps_call", "google_maps_result",
                "url_context_call", "url_context_result", "code_execution_call", "code_execution_result" -> emit(event("step.delta", "index" to value(index),
                "delta" to JsonObject(item - "id" - "call_id")))
            "image_generation_call", "web_search_call" -> {
                val type = item["type"].text
                val action = if (type == "web_search_call") "searching" else "generating"
                for (state in listOf("in_progress", action, "completed")) emit(itemEvent("$type.$state", item))
            }
            "thought" -> {
                if (summary != null) emit(event("step.delta", "index" to value(index),
                    "delta" to objectOf("type" to value("thought_summary"), "content" to summary)))
                if (item["signature"] != null) emit(event("step.delta", "index" to value(index),
                    "delta" to objectOf("type" to value("thought_signature"), "signature" to item["signature"])))
            }
        }
    }

    private suspend fun close(item: JsonObject, emit: Emit, annotations: List<JsonElement>? = null) {
        val content = item["content"][0]
        val notes = annotations ?: content["annotations"].items
        if (responses) {
            when (item["type"].text) {
                "message" -> {
                    for ((i, note) in notes.withIndex()) emit(itemEvent("output_text.annotation.added", item,
                        "content_index" to value(0), "annotation_index" to value(i), "annotation" to note))
                    emit(itemEvent("output_text.done", item, "content_index" to value(0),
                        "text" to content["text"], "logprobs" to wireList()))
                    emit(itemEvent("content_part.done", item, "content_index" to value(0), "part" to content))
                }
                "reasoning" -> {
                    val summary = item["summary"][0]
                    emit(itemEvent("reasoning_summary_text.done", item, "summary_index" to value(0), "text" to summary["text"]))
                    emit(itemEvent("reasoning_summary_part.done", item, "summary_index" to value(0), "part" to summary))
                }
                "function_call" -> emit(itemEvent("function_call_arguments.done", item,
                    "arguments" to item["arguments"], "name" to item["name"]))
            }
            emit(event("response.output_item.done", "output_index" to value(index), "item" to item))
        } else {
            if (notes.isNotEmpty()) emit(event("step.delta", "index" to value(index),
                "delta" to objectOf("type" to value("text_annotation_delta"), "annotations" to JsonArray(notes))))
            emit(event("step.stop", "index" to value(index)))
        }
        index++
        activePart = null
        textSignature?.let { signature ->
            textSignature = null
            val thought = objectOf("type" to value("thought"), "signature" to signature)
            open(thought, emit)
            delta(thought, emit)
            emit(event("step.stop", "index" to value(index)))
            index++
        }
    }
}
