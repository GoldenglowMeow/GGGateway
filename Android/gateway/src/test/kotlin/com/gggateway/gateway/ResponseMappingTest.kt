package com.gggateway.gateway

import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlin.test.Test
import kotlin.test.assertEquals
import kotlin.test.assertFalse
import kotlin.test.assertNotNull
import kotlin.test.assertNull
import kotlin.test.assertTrue

class ResponseMappingTest {
    private val model = CatalogModel("gemini-3.8-flash")
    private val spec = ModelSpec(model.id, model)
    private val typed = listOf(ApiProtocol.INTERACTIONS, ApiProtocol.RESPONSES)
    private val image = objectOf("inlineData" to objectOf("mimeType" to value("image/jpeg"), "data" to value("AQID")))
    private val call = objectOf("functionCall" to objectOf("id" to value("c"), "name" to value("lookup"),
        "args" to objectOf("q" to value("cats"))))

    private fun converter(protocol: ApiProtocol, stream: Boolean, request: JsonObject = objectOf(),
        grounding: Boolean = false) = ResponseConversion(protocol, spec, stream, true, grounding, false, ThoughtSignatures(), request)

    @Test fun sharedSearchToolAndUsageFramesRoundTrip() = runBlocking {
        val raw = checkNotNull(javaClass.getResourceAsStream("/wire-search-response.json")).use { it.readBytes() }
        for (protocol in typed) {
            val out = converter(protocol, false)
            WireDecoder().consume(raw.inputStream()) { out.accept(it) {} }
            val result = assertNotNull(out.clientResponse())
            val items = result[if (protocol == ApiProtocol.RESPONSES) "output" else "steps"]
            val usage = result["usage"]
            assertEquals(105L, usage["total_tokens"].long)
            assertEquals("s1", items[0]["id"].text)
            if (protocol == ApiProtocol.RESPONSES) {
                assertEquals("web_search_call", items[0]["type"].text)
                assertEquals("cats", items[0]["action"]["query"].text)
            } else {
                assertEquals("google_search_call", items[0]["type"].text)
                assertEquals("cats", items[0]["arguments"]["queries"][0].text)
                assertEquals("s1", items[1]["call_id"].text)
                assertEquals("result", items[1]["result"][0]["title"].text)
                assertEquals(false, items[1]["is_error"].boolean)
                assertEquals(mapOf("text" to 2, "image" to 3),
                    usage["output_tokens_by_modality"].items.associate {
                        assertNotNull(it["modality"].text) to assertNotNull(it["tokens"].integer)
                    })
            }
            val history = objectOf("model" to value(model.id), "input" to items)
            val native = RequestConversion.gemini(protocol, history, spec, ThoughtSignatures())
            assertEquals("s1", native["contents"][0]["parts"][0]["toolCall"]["id"].text)
        }
    }

    @Test fun sparseCountsKeepServerTotalsAndDoNotRepeatThePrompt() {
        val initial = Usage(input = 100, cached = 20, total = 150)
        val merged = initial.merge(Usage(output = 5, tools = 3, thoughts = 1))
        assertEquals(150L, merged.total)
        assertEquals(156L, merged.appendRound(Usage(input = 120, output = 1, tools = 2, thoughts = 3)).total)
        assertEquals(109L, initial.copy(total = 0).merge(Usage(output = 5, tools = 3, thoughts = 1)).total)
        assertEquals(Long.MAX_VALUE, Usage(input = Long.MAX_VALUE).merge(Usage(output = 5)).total)
    }

    @Test fun geminiUsageTrailerCannotReplaceAConfirmedBlock() = runBlocking {
        val longModel = CatalogModel("gemini-4-neon", outputLimit = 65_536, continuationLimit = 1_048_576)
        val plan = assertNotNull(OutputContinuation.create(longModel, JsonArray(emptyList())))
        for (continuation in listOf(null, plan)) {
            val round = OutputRound(continuation, null)
            val out = converter(ApiProtocol.GEMINI, true)
            val events = mutableListOf<OutputEvent>()
            val block = GenerationChunk(finish = "SAFETY", usage = Usage(input = 8))
            val trailer = GenerationChunk(finish = "STOP", feedback = objectOf("blockReason" to value("BLOCK_REASON_UNSPECIFIED")),
                usage = Usage(output = 2))
            for (chunk in listOf(block, trailer)) out.accept(round.process(chunk)) { events.add(it) }
            out.finish { events.add(it) }
            assertEquals(listOf("SAFETY"), events.mapNotNull { it.body["candidates"][0]["finishReason"].text })
            assertNull(events.last().body["promptFeedback"])
            assertEquals(10L, events.last().body["usageMetadata"]["totalTokenCount"].long)
            assertNull(round.next())
        }
    }

    @Test fun statelessFinishDiagnosticsAreNotModelText() = runBlocking {
        val diagnostic = "upstream diagnostic"
        val blocked = GenerationChunk(feedback = objectOf("blockReason" to value("SAFETY"),
            "blockReasonMessage" to value(diagnostic)))
        val limited = GenerationChunk(finish = "MAX_TOKENS", finishMessage = diagnostic)
        val failed = GenerationChunk(finish = "OTHER", finishMessage = diagnostic)
        for (stream in listOf(false, true)) {
            for (chunk in listOf(blocked, limited, failed)) {
                val out = converter(ApiProtocol.RESPONSES, stream)
                val events = mutableListOf<OutputEvent>()
                out.accept(chunk) { events.add(it) }
                if (stream) out.finish { events.add(it) }
                val body = if (stream) events.last().body["response"] else out.clientResponse()
                assertEquals(0, body["output"].items.size)
                assertFalse(events.any { it.event == "response.output_text.delta" })
                if (chunk == failed) assertEquals(diagnostic, body["error"]["message"].text)
                else assertEquals(if (chunk == blocked) "content_filter" else "max_output_tokens",
                    body["incomplete_details"]["reason"].text)
            }
            val out = converter(ApiProtocol.INTERACTIONS, stream)
            val events = mutableListOf<OutputEvent>()
            out.accept(limited) { events.add(it) }
            if (stream) {
                out.finish { events.add(it) }
                assertFalse(events.any { it.event == "step.start" })
                assertEquals("incomplete", events.last().body["interaction"]["status"].text)
            } else {
                assertEquals(0, out.clientResponse()["steps"].items.size)
            }
        }
    }

    @Test fun interactionSignaturePrecedesMediaButFollowsText() = runBlocking {
        val signature = value("image-proof")
        val file = objectOf("fileData" to objectOf("mimeType" to value("image/jpeg"), "fileUri" to value("gs://example/image")))
        for (content in listOf(image, file, objectOf("text" to value("caption")))) {
            val text = content["text"] != null
            val part = JsonObject(content + objectOf("thoughtSignature" to signature))
            val chunk = GenerationChunk(parts = listOf(part), finish = "STOP")
            val plain = converter(ApiProtocol.INTERACTIONS, false)
            plain.accept(chunk) {}
            val steps = assertNotNull(plain.clientResponse())["steps"].items
            val order = if (text) listOf("model_output", "thought") else listOf("thought", "model_output")
            assertEquals(order, steps.map { it["type"].text })
            assertEquals(signature, steps.single { it["type"].text == "thought" }["signature"])

            val streamed = converter(ApiProtocol.INTERACTIONS, true)
            val events = mutableListOf<OutputEvent>()
            streamed.accept(chunk) { events.add(it) }
            streamed.finish { events.add(it) }
            assertEquals(order, events.filter { it.event == "step.start" }.map { it.body["step"]["type"].text })
            assertEquals(listOf(0, 1), events.filter { it.event == "step.stop" }.map { it.body["index"].integer })
            val proof = events.single { it.body["delta"]["type"].text == "thought_signature" }
            assertEquals(order.indexOf("thought"), proof.body["index"].integer)
            assertEquals(signature, proof.body["delta"]["signature"])
        }
    }

    @Test fun responseFailureClosesPartialItemsBeforeFailure() = runBlocking {
        for (thought in listOf(false, true)) {
            val events = mutableListOf<OutputEvent>()
            val out = converter(ApiProtocol.RESPONSES, true)
            out.accept(GenerationChunk(parts = listOf(call, objectOf("text" to value("part"), "thought" to value(thought))))) {
                events.add(it)
            }
            out.streamError(GatewayFailure(502, "interrupted")) { events.add(it) }
            val closing = if (thought) listOf("response.reasoning_summary_text.done", "response.reasoning_summary_part.done")
                else listOf("response.output_text.done", "response.content_part.done")
            assertEquals(closing + listOf("response.output_item.done", "response.failed"), events.takeLast(4).map { it.event })
            assertEquals(events.indices.toList(), events.map { it.body["sequence_number"].integer })
            val output = events.last().body["response"]["output"].items
            assertEquals(listOf("completed", "incomplete"), output.map { it["status"].text })
            assertEquals(output, events.filter { it.event == "response.output_item.done" }.map { it.body["item"] })
        }
    }

    @Test fun completeToolsAndImagesKeepTheirStatusAtTheOutputLimit() = runBlocking {
        for (part in listOf(image, call)) {
            val out = converter(ApiProtocol.RESPONSES, true)
            val events = mutableListOf<OutputEvent>()
            out.accept(GenerationChunk(parts = listOf(part), finish = "MAX_TOKENS")) { events.add(it) }
            out.finish { events.add(it) }
            val item = events.single { it.event == "response.output_item.done" }.body["item"]
            assertEquals("completed", item["status"].text)
            assertEquals("response.incomplete", events.last().event)
            assertEquals(item, events.last().body["response"]["output"][0])
        }
    }

    @Test fun argumentStreamingAcceptsBothConfigSpellings() = runBlocking {
        val raw = checkNotNull(javaClass.getResourceAsStream("/interaction-arguments.json")).bufferedReader().use { it.readText() }
        for (case in parseJson(raw).items) {
            val label = case["name"].text!!
            val steps = case["steps"].items.map { it.text!! }
            val out = converter(ApiProtocol.INTERACTIONS, true, case["request"] as JsonObject)
            val events = mutableListOf<OutputEvent>()
            out.accept(GenerationChunk(parts = listOf(call), finish = "STOP")) { events.add(it) }
            out.finish { events.add(it) }
            assertEquals(steps, events.mapNotNull { it.event }.filter { it.startsWith("step.") }, label)
            val start = events.single { it.event == "step.start" }.body["step"]
            if ("step.delta" in steps) {
                assertEquals(objectOf(), start["arguments"], label)
                val delta = events.single { it.event == "step.delta" }.body["delta"]
                assertEquals("arguments_delta", delta["type"].text, label)
                assertEquals("cats", parseJson(delta["arguments"].text!!)["q"].text, label)
            } else assertEquals("cats", start["arguments"]["q"].text, label)
        }
    }

    @Test fun citationsAreAvailableWhenEachTextCloses() = runBlocking {
        val source = wireList(wireList(wireList(value("https://example.invalid"), value("site"))))
        val supports = wireList(wireList(wireList(value(0), value(0), value(3), value("猫")), wireList(value(0))))
        for (protocol in typed) for (middle in listOf(image, call)) for (stream in listOf(false, true)) {
            val events = mutableListOf<OutputEvent>()
            val out = converter(protocol, stream, grounding = stream)
            out.accept(GenerationChunk(parts = listOf(objectOf("text" to value("猫")), middle, objectOf("text" to value("tail"))),
                grounding = wireList(null, source, supports), finish = "STOP")) { events.add(it) }
            out.finish { events.add(it) }
            if (stream) {
                val annotation = events.single { it.body["annotation"] != null || it.body["delta"]["type"].text == "text_annotation_delta" }
                assertEquals(0, (annotation.body["index"] ?: annotation.body["output_index"]).integer)
                assertTrue(events.indexOf(annotation) < events.indexOfFirst { it.event == "response.output_item.done" || it.event == "step.stop" })
                if (protocol == ApiProtocol.RESPONSES) {
                    assertEquals(events.last().body["response"]["output"].items,
                        events.filter { it.event == "response.output_item.done" }.map { it.body["item"] })
                }
            } else {
                val items = out.clientResponse()[if (protocol == ApiProtocol.INTERACTIONS) "steps" else "output"]
                val note = items[0]["content"][0]["annotations"][0]
                assertEquals(if (protocol == ApiProtocol.INTERACTIONS) 3 else 1, note["end_index"].integer)
            }
        }
    }

    @Test fun citationRetentionUsesFinalNativeTools() {
        for (type in listOf("url_context", "google_maps", "google_search")) {
            val tool = objectOf("type" to value(type))
            val change = objectOf("type" to value("system_input"), "added_tools" to wireList(tool))
            val raw = objectOf("model" to value(model.id), "input" to wireList(change, value("ask")))
            val native = RequestConversion.gemini(ApiProtocol.INTERACTIONS, raw, spec, ThoughtSignatures())
            assertTrue(native.hasGroundingTools(), type)
        }
        assertFalse(objectOf("tools" to wireList(objectOf("functionDeclarations" to wireList()))).hasGroundingTools())
    }

    @Test fun delayedReferencesKeepOriginalOrderAndAreEmittedOnlyOnce() {
        val table = Grounding()
        val refs = wireList(wireList(wireList(value(0), value(0), value(1)), wireList(value(1), value(0))))
        assertNull(table.add(wireList(null, null, refs)))
        val sources = wireList(wireList(wireList(value("a"))), wireList(wireList(value("b"))))
        val resolved = table.add(wireList(null, sources))
        assertEquals(listOf(1, 0), resolved["groundingSupports"][0]["groundingChunkIndices"].items.map { it.integer })
        assertNull(table.add(wireList(null, sources, refs)))
        assertEquals(2, table.sourceCount)
        assertEquals(1, table.json()["groundingSupports"].items.size)
    }
}
