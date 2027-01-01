package com.gggateway.gateway

import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlin.test.Test
import kotlin.test.assertEquals
import kotlin.test.assertFailsWith
import kotlin.test.assertFalse
import kotlin.test.assertNotNull
import kotlin.test.assertNull
import kotlin.test.assertTrue

class StatelessApiTest {
    private val model = CatalogModel("gemini-3.8-flash")
    private val spec = ModelSpec(model.id, model)
    private val protocols = listOf(ApiProtocol.RESPONSES, ApiProtocol.INTERACTIONS)
    private fun json(raw: String) = parseJson(raw) as JsonObject

    @Test fun sharedRequests() {
        val raw = checkNotNull(javaClass.getResourceAsStream("/stateless-requests.json")).bufferedReader().use { it.readText() }
        for (case in parseJson(raw).items) {
            val label = case["name"].text.orEmpty()
            val protocol = ApiProtocol.valueOf(case["protocol"].text!!.uppercase())
            val selected = checkNotNull(Catalog.merge(emptyList()).resolve(case["body"]["model"].text!!))
            lateinit var wire: JsonArray
            fun convert(): JsonObject {
                val body = RequestConversion.gemini(protocol, case["body"] as JsonObject, selected, ThoughtSignatures())
                wire = WireEncoder.encode(body, selected.model.name)
                return body
            }
            if (case["error"] != null) {
                assertEquals(case["error"].integer, assertFailsWith<GatewayFailure>(label) { convert() }.status, label)
                continue
            }
            val request = convert()
            case["turns"]?.let { assertEquals(it, wire[1], label) }
            case["stops"]?.let { assertEquals(it, wire[3][1], label) }
            case["thinking"]?.let { assertEquals(it, wire[3][16], label) }
            case["responseMimeType"]?.let { assertEquals(it, wire[3][7], label) }
            case["responseSchema"]?.let { assertEquals(it, wire[3][8], label) }
            case["functionResponse"]?.let { assertEquals(it, wire[1][2][0][0][11], label) }
            case["tools"]?.let { expected ->
                val tools = wire.getOrNull(6).items.flatMap { item ->
                    val slots = mapOf(0 to "codeExecution", 3 to "googleSearch", 7 to "urlContext", 10 to "googleMaps")
                    slots.filterKeys { item[it].present != null }.values + item[1].items.map { it[0].text }
                }
                assertEquals(expected.items.map { it.text }, tools, label)
            }
            case["layers"].items.forEachIndexed { i, expected ->
                assertEquals(expected, wire[1][0][0][i][44 + i][2], label)
            }
            case["textSignature"]?.let { assertEquals(it, wire[1][1][0][0][14], label) }
            val parts = request["contents"].items.flatMap { it["parts"].items }
            case["texts"]?.let { assertEquals(it.items.map { t -> t.text }, parts.mapNotNull { p -> p["text"].text }, label) }
            case["system"]?.let { assertEquals(it.text, request["systemInstruction"]["parts"][0]["text"].text, label) }
            case["search"]?.let { assertEquals(it.integer, request["tools"].items.count { tool -> tool["googleSearch"] != null }, label) }
            case["calls"]?.let { assertEquals(it.items.map { t -> t.text }, parts.mapNotNull { p -> p["functionCall"]["name"].text }, label) }
            case["results"]?.let { assertEquals(it.items.map { t -> t.text }, parts.mapNotNull { p -> p["functionResponse"]["name"].text }, label) }
            case["images"]?.let { assertEquals(it.integer, parts.count { p -> p["inlineData"]["mimeType"].text?.startsWith("image/") == true }, label) }
        }
    }

    @Test fun structuredOutputAndGenerationSettings() {
        val responses = json("""{"model":"x","input":"hi","temperature":0.2,"max_output_tokens":30,"reasoning":{"effort":"high"},
            "text":{"format":{"type":"json_schema","name":"foo","schema":{"type":"object"}}},
            "tools":[{"type":"function","name":"f","parameters":{"type":"object"}}],"tool_choice":{"type":"function","name":"f"}}""")
        val interactions = json("""{"model":"x","input":[{"role":"user","content":"hi"}],
            "generation_config":{"temperature":0.2,"max_output_tokens":30,"thinking_level":"high",
            "tool_choice":{"allowed_tools":{"mode":"any","tools":["f"]}}},
            "response_format":{"type":"text","mime_type":"application/json","schema":{"type":"object"}},
            "tools":[{"type":"function","name":"f","parameters":{"type":"object"}}]}""")
        for ((protocol, raw) in protocols.zip(listOf(responses, interactions))) {
            val request = RequestConversion.gemini(protocol, raw, spec, ThoughtSignatures())
            val config = request["generationConfig"]
            assertEquals(0.2, config["temperature"].number)
            assertEquals(30, config["maxOutputTokens"].integer)
            assertEquals("application/json", config["responseMimeType"].text)
            assertEquals("object", config["responseSchema"]["type"].text)
            assertEquals("HIGH", config["thinkingConfig"]["thinkingLevel"].text)
            assertEquals("f", request["tools"][0]["functionDeclarations"][0]["name"].text)
            assertEquals("ANY", request["toolConfig"]["functionCallingConfig"]["mode"].text)
            assertEquals("f", request["toolConfig"]["functionCallingConfig"]["allowedFunctionNames"][0].text)
        }
    }

    @Test fun malformedArgumentsAreRecoveredWithoutLosingParallelCalls() {
        val request = json("""{"model":"x","input":[{"role":"user","content":"go"},
            {"type":"function_call","call_id":"c1","name":"read","arguments":"{\"n\":1"},
            {"type":"function_call","call_id":"c2","name":"fetch","arguments":"not JSON"}]}""")
        var counts: Pair<Int, Int>? = null
        val body = RequestConversion.gemini(ApiProtocol.RESPONSES, request, spec, ThoughtSignatures()) { repaired, discarded ->
            counts = repaired to discarded
        }
        assertEquals(1 to 1, counts)
        val calls = body["contents"][1]["parts"]
        assertEquals(1, calls[0]["functionCall"]["args"]["n"].integer)
        assertEquals(objectOf(), calls[1]["functionCall"]["args"])
    }

    @Test fun interactionMediaStreamsWithoutHoldingAFullResponse() = runBlocking {
        val out = ResponseConversion(ApiProtocol.INTERACTIONS, spec, true, false, false, false, ThoughtSignatures())
        val events = mutableListOf<OutputEvent>()
        out.accept(GenerationChunk(parts = listOf(json("""{"inlineData":{"mimeType":"image/png","data":"AQID"}}"""),
            json("""{"inlineData":{"mimeType":"audio/wav","data":"BAUG"}}""")), finish = "STOP")) { events.add(it) }
        out.finish { events.add(it) }
        assertEquals(listOf("image", "audio"), events.filter { it.event == "step.delta" }.map { it.body["delta"]["type"].text })
        assertNull(out.mergedGemini())
        assertNull(out.clientResponse())
        assertNull(events.last().body["interaction"]["steps"])
    }

    @Test fun interactionArgumentsAreDeliveredOnlyOnceInEitherMode() = runBlocking {
        for (streamArguments in listOf(false, true)) {
            val request = objectOf("generation_config" to objectOf("stream_function_call_arguments" to value(streamArguments)))
            val out = ResponseConversion(ApiProtocol.INTERACTIONS, spec, true, true, false, false, ThoughtSignatures(), request)
            val events = mutableListOf<OutputEvent>()
            val calls = (1..2).map { json("""{"functionCall":{"id":"id$it","name":"read","args":{"n":$it}}}""") }
            out.accept(GenerationChunk(parts = calls, finish = "STOP")) { events.add(it) }
            out.finish { events.add(it) }
            val starts = events.filter { it.event == "step.start" }.map { it.body["step"] }
            assertEquals(listOf("id1", "id2"), starts.map { it["id"].text })
            val deltas = events.filter { it.body["delta"]["type"].text == "arguments_delta" }
            if (streamArguments) {
                assertTrue(starts.all { it["arguments"] == objectOf() })
                assertEquals(listOf(1, 2), deltas.map { parseJson(it.body["delta"]["arguments"].text!!)["n"].integer })
            } else {
                assertTrue(deltas.isEmpty())
                assertEquals(listOf(1, 2), starts.map { it["arguments"]["n"].integer })
            }
            assertEquals("requires_action", events.last().body["interaction"]["status"].text)
        }
    }

    @Test fun generatedImagesAreNativeResponseItemsAndReplayAsModelInput() = runBlocking {
        val out = ResponseConversion(ApiProtocol.RESPONSES, spec, true, false, false, false, ThoughtSignatures())
        val events = mutableListOf<OutputEvent>()
        out.accept(GenerationChunk(parts = listOf(json("""{"inlineData":{"mimeType":"image/png","data":"AQID"},"thoughtSignature":"image-proof"}""")),
            finish = "STOP")) { events.add(it) }
        out.finish { events.add(it) }
        assertTrue(events.any { it.event == "response.image_generation_call.completed" })
        val item = assertNotNull(events.last().body["response"]["output"][0])
        assertEquals("image_generation_call", item["type"].text)
        assertEquals("AQID", item["result"].text)
        val history = objectOf("model" to value(model.id), "input" to wireList(item, value("describe it")))
        val turn = RequestConversion.gemini(ApiProtocol.RESPONSES, history, spec, ThoughtSignatures())["contents"][0]
        assertEquals("model", turn["role"].text)
        assertEquals("image-proof", turn["parts"][0]["thoughtSignature"].text)
        assertEquals("image/png", turn["parts"][0]["inlineData"]["mimeType"].text)
    }

    @Test fun builtInSearchRemainsDistinctFromClientFunctions() = runBlocking {
        val parts = listOf(json("""{"toolCall":{"toolType":"SEARCH","args":{"query":"example"}}}"""),
            json("""{"toolResponse":{"toolType":"SEARCH","response":{"results":[{"url":"https://example.com"}]}}}"""))
        for (protocol in protocols) {
            val out = ResponseConversion(protocol, spec, false, false, true, false, ThoughtSignatures())
            out.accept(GenerationChunk(parts = parts, finish = "STOP")) {}
            val client = assertNotNull(out.clientResponse())
            assertEquals("completed", client["status"].text)
            if (protocol == ApiProtocol.INTERACTIONS) {
                assertEquals("google_search_call", client["steps"][0]["type"].text)
                assertEquals("google_search_result", client["steps"][1]["type"].text)
                assertEquals(assertNotNull(client["steps"][0]["id"]), client["steps"][1]["call_id"])
            } else {
                assertEquals("web_search_call", client["output"][0]["type"].text)
                assertEquals("example", client["output"][0]["action"]["query"].text)
            }
        }
    }

    @Test fun groundedOutputUsesEachProtocolsIndexUnits() = runBlocking {
        val grounding = wire(1 to wireList(wireList(wireList(value("https://example.com"), value("Example")))),
            2 to wireList(wireList(wireList(value(0), value(0), value(3), value("猫")), wireList(value(0)))))
        for (protocol in protocols) {
            val out = ResponseConversion(protocol, spec, true, true, true, true, ThoughtSignatures())
            val events = mutableListOf<OutputEvent>()
            out.accept(GenerationChunk(parts = listOf(json("""{"text":"猫"}""")))) { events.add(it) }
            out.accept(GenerationChunk(grounding = grounding, finish = "STOP")) { events.add(it) }
            out.finish { events.add(it) }
            val note = if (protocol == ApiProtocol.RESPONSES) {
                events.single { it.event == "response.output_text.annotation.added" }.body["annotation"]
            } else events.single { it.body["delta"]["type"].text == "text_annotation_delta" }.body["delta"]["annotations"][0]
            assertEquals("https://example.com", note["url"].text)
            assertEquals(if (protocol == ApiProtocol.RESPONSES) 1 else 3, note["end_index"].integer)
        }
    }

    @Test fun toolProofsAndResultsSurviveReplayWithoutTheCache() = runBlocking {
        for (protocol in protocols) {
            val responses = protocol == ApiProtocol.RESPONSES
            val out = ResponseConversion(protocol, spec, false, false, false, false, ThoughtSignatures())
            val calls = listOf(json("""{"functionCall":{"name":"f","args":{"n":9007199254740993}},"thoughtSignature":"proof"}"""),
                json("""{"functionCall":{"name":"g","args":{}}}"""))
            out.accept(GenerationChunk(parts = calls, finish = "STOP")) {}
            val result = assertNotNull(out.clientResponse())
            assertEquals(if (responses) "completed" else "requires_action", result["status"].text)
            val items = result[if (responses) "output" else "steps"].items
            val ids = items.filter { it["type"].text == "function_call" }.map { assertNotNull(it[if (responses) "call_id" else "id"].text) }
            assertEquals(2, ids.distinct().size)
            val replies = ids.map { id ->
                if (responses) objectOf("type" to value("function_call_output"), "call_id" to value(id), "output" to value("ok"))
                else objectOf("type" to value("function_result"), "call_id" to value(id), "result" to value("ok"))
            }
            val input = listOf(json("""{"role":"user","content":"go"}""")) + items + replies
            val converted = RequestConversion.gemini(protocol, objectOf("model" to value(model.id), "input" to JsonArray(input)),
                spec, ThoughtSignatures())
            val turns = converted["contents"].items
            assertEquals(3, turns.size)
            assertEquals("proof", turns[1]["parts"][0]["thoughtSignature"].text)
            assertEquals(9007199254740993L, turns[1]["parts"][0]["functionCall"]["args"]["n"].long)
            assertEquals(listOf("f", "g"), turns[2]["parts"].items.map { it["functionResponse"]["name"].text })
            assertEquals(ids, turns[2]["parts"].items.map { it["functionResponse"]["id"].text })
        }
    }

    @Test fun incrementalEventsHaveStableIdsAndReflectFinalUsage() = runBlocking {
        for (protocol in protocols) {
            val out = ResponseConversion(protocol, spec, true, false, false, true, ThoughtSignatures())
            val events = mutableListOf<OutputEvent>()
            out.accept(GenerationChunk(usage = Usage(input = 9))) { events.add(it) }
            assertTrue(events.isEmpty())
            out.accept(GenerationChunk(parts = listOf(json("""{"thought":true,"text":"plan"}"""),
                json("""{"text":"hel"}""")))) { events.add(it) }
            assertTrue(events.any { it.body["delta"].text == "hel" || it.body["delta"]["text"].text == "hel" })
            out.accept(GenerationChunk(parts = listOf(json("""{"text":"lo"}"""),
                json("""{"functionCall":{"name":"f","args":{"x":2}}}""")), finish = "STOP")) { events.add(it) }
            out.accept(GenerationChunk(usage = Usage(9, 2, 4, 3, 5, 19))) { events.add(it) }
            out.finish { events.add(it) }
            val client = assertNotNull(out.clientResponse())
            assertTrue(events.none { it.body["choices"] != null })
            if (protocol == ApiProtocol.RESPONSES) {
                assertEquals("response.created", events.first().event)
                assertEquals("response.completed", events.last().event)
                assertEquals(events.indices.toList(), events.map { it.body["sequence_number"].integer })
                assertEquals(client, events.last().body["response"])
                assertEquals(client["id"], events.first().body["response"]["id"])
                assertEquals("hello", client["output"][1]["content"][0]["text"].text)
                assertEquals(14L, client["usage"]["input_tokens"].long)
                assertEquals(5L, client["usage"]["output_tokens"].long)
                assertEquals(3L, client["usage"]["output_tokens_details"]["reasoning_tokens"].long)
                assertEquals(client["output"].items, events.filter { it.event == "response.output_item.done" }.map { it.body["item"] })
                assertEquals("""{"x":2}""", events.single { it.event == "response.function_call_arguments.delta" }.body["delta"].text)
            } else {
                assertEquals("interaction.created", events.first().event)
                assertEquals("interaction.completed", events.last().event)
                assertNull(events.last().body["interaction"]["steps"])
                assertEquals(client["id"], events.last().body["interaction"]["id"])
                assertEquals("requires_action", events.last().body["interaction"]["status"].text)
                assertEquals(listOf(0, 1, 2), events.filter { it.event == "step.start" }.map { it.body["index"].integer })
                assertEquals(listOf(0, 1, 2), events.filter { it.event == "step.stop" }.map { it.body["index"].integer })
                assertEquals("thought_summary", events.first { it.event == "step.delta" }.body["delta"]["type"].text)
                assertEquals(5L, client["usage"]["total_tool_use_tokens"].long)
                assertEquals(3L, client["usage"]["total_thought_tokens"].long)
            }
        }
    }

    @Test fun terminalAndFailureEventsAreProtocolSpecific() = runBlocking {
        for (protocol in protocols) {
            val out = ResponseConversion(protocol, spec, true, false, false, false, ThoughtSignatures())
            val events = mutableListOf<OutputEvent>()
            out.accept(GenerationChunk(finish = "MAX_TOKENS")) { events.add(it) }
            out.finish { events.add(it) }
            val terminal = events.last()
            val response = terminal.body["response"] ?: terminal.body["interaction"]
            assertEquals("incomplete", response["status"].text)
            if (protocol == ApiProtocol.RESPONSES) {
                assertEquals("response.incomplete", terminal.event)
                assertEquals("max_output_tokens", response["incomplete_details"]["reason"].text)
            }
            val failed = ResponseConversion(protocol, spec, true, false, false, true, ThoughtSignatures())
            failed.accept(GenerationChunk(parts = listOf(json("""{"text":"partial"}""")))) { events.add(it) }
            failed.streamError(GatewayFailure(502, "upstream failed")) { events.add(it) }
            val error = events.last()
            assertEquals(if (protocol == ApiProtocol.RESPONSES) "response.failed" else "error", error.event)
            assertFalse(error.sse(error.body.toString()).contains("[DONE]"))
            assertEquals("failed", failed.clientResponse()["status"].text)
        }
    }

    @Test fun committedFailureAndAbnormalFinish() = runBlocking {
        val events = mutableListOf<OutputEvent>()
        fun output(protocol: ApiProtocol) = ResponseConversion(protocol, spec, true, false, false, false, ThoughtSignatures())
        output(ApiProtocol.RESPONSES).streamError(GatewayFailure(429, "wait")) { events.add(it) }
        assertEquals(listOf("response.created", "response.in_progress", "response.failed"), events.mapNotNull { it.event })
        assertEquals(1, events.map { it.body["response"]["id"].text }.distinct().size)
        assertEquals("rate_limit_exceeded", events.last().body["response"]["error"]["code"].text)
        for (protocol in protocols) {
            val out = output(protocol)
            val chunk = GenerationChunk(parts = listOf(json("""{"text":"partial"}""")), finish = "OTHER")
            out.accept(chunk) { events.add(it) }
            if (protocol == ApiProtocol.INTERACTIONS) {
                val failure = assertFailsWith<InteractionGenerationFailure> { out.checkGeneration() }
                assertEquals("api_error", failure.code)
            } else {
                out.finish { events.add(it) }
                assertEquals("response.failed", events.last().event)
                assertEquals("incomplete", events.last().body["response"]["output"][0]["status"].text)
            }
        }
    }

    @Test fun signedTextWithLateGrounding() = runBlocking {
        val gm = wire(1 to wireList(wireList(wireList(value("https://example.com"), value("site")))),
            2 to wireList(wireList(wireList(value(0), value(3), value(7), value("🙂")), wireList(value(0)))))
        for (stream in listOf(false, true)) for (tail in listOf(false, true)) {
            val out = ResponseConversion(ApiProtocol.INTERACTIONS, spec, stream, false, true, false, ThoughtSignatures())
            val events = mutableListOf<OutputEvent>()
            val text = objectOf("text" to value("你🙂"), "thoughtSignature" to value("proof").takeUnless { tail })
            out.accept(GenerationChunk(parts = listOf(text))) { events.add(it) }
            if (stream) assertTrue(events.any { it.body["delta"]["text"].text == "你🙂" })
            if (tail) out.accept(GenerationChunk(parts = listOf(json("""{"text":"","thoughtSignature":"proof"}""")))) { events.add(it) }
            out.accept(GenerationChunk(finish = "STOP", grounding = gm)) { events.add(it) }
            out.finish { events.add(it) }
            if (stream) {
                val deltas = events.mapNotNull { it.body["delta"] }
                assertEquals(listOf("text", "text_annotation_delta", "thought_signature"), deltas.mapNotNull { it["type"].text })
                assertEquals("proof", deltas.last()["signature"].text)
                assertEquals(listOf(0, 1), events.filter { it.event == "step.stop" }.map { it.body["index"].integer })
            } else {
                val steps = out.clientResponse()["steps"]
                assertEquals("proof", steps[1]["signature"].text)
                assertEquals("https://example.com", steps[0]["content"][0]["annotations"][0]["url"].text)
            }
        }
    }

    @Test fun videoDataUrlKeepsProcessing() {
        fun encode(data: String): JsonArray {
            val body = json("""{"model":"pg-gemini-3.8-flash","input":[{"type":"video","data":"$data",
                "processing":{"start_offset":"5s","end_offset":"10s","fps":2}}]}""")
            val request = RequestConversion.gemini(ApiProtocol.INTERACTIONS, body, spec, ThoughtSignatures())
            return WireEncoder.encode(request, model.name)
        }
        val raw = encode("AQID")
        assertNotNull(raw[1][0][0][0][15].present)
        assertEquals(raw, encode("data:video/mp4;base64,AQID"))
    }

    @Test fun builtinStepIdsAndReplay() = runBlocking {
        val parts = listOf(json("""{"executableCode":{"language":"PYTHON","code":"print(2)"}}"""),
            json("""{"codeExecutionResult":{"outcome":"OUTCOME_OK","output":"2"}}"""),
            json("""{"toolCall":{"toolType":"GOOGLE_MAPS","args":{"query":"Paris"}}}"""),
            json("""{"toolCall":{"toolType":"URL_CONTEXT","args":{"urls":["https://example.com"]}}}"""),
            json("""{"toolResponse":{"toolType":"URL_CONTEXT","response":{"results":[]}}}"""),
            json("""{"toolResponse":{"toolType":"GOOGLE_MAPS","response":{"results":[]}}}"""))
        for (stream in listOf(false, true)) {
            val events = mutableListOf<OutputEvent>()
            val out = ResponseConversion(ApiProtocol.INTERACTIONS, spec, stream, false, true, false, ThoughtSignatures())
            out.accept(GenerationChunk(parts = parts, finish = "STOP")) { events.add(it) }
            out.finish { events.add(it) }
            val steps = if (stream) events.mapNotNull { it.body["step"] } else out.clientResponse()["steps"].items
            assertEquals(listOf("code_execution_call", "code_execution_result", "google_maps_call", "url_context_call",
                "url_context_result", "google_maps_result"), steps.mapNotNull { it["type"].text })
            for ((call, result) in listOf(0 to 1, 2 to 5, 3 to 4)) {
                assertEquals(assertNotNull(steps[call]["id"].text), steps[result]["call_id"].text)
            }
            if (stream) {
                assertEquals(6, events.count { it.event == "step.delta" })
            } else {
                val raw = objectOf("model" to value(model.id), "input" to JsonArray(steps))
                val converted = RequestConversion.gemini(ApiProtocol.INTERACTIONS, raw, spec, ThoughtSignatures())
                val wire = WireEncoder.encode(converted, model.name)[1][0][0]
                assertEquals("print(2)", wire[0][7][1].text)
                assertEquals("2", wire[1][8][1].text)
                assertEquals("google_maps", wire[2][25][1].text)
                assertEquals("url_context", wire[4][26][1].text)
            }
        }
    }
}
