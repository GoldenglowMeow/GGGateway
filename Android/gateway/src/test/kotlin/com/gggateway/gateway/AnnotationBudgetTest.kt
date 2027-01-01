package com.gggateway.gateway

import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonPrimitive
import okio.utf8Size
import kotlin.test.Test
import kotlin.test.assertEquals
import kotlin.test.assertTrue

class AnnotationBudgetTest {
    private val spec = ModelSpec("test", CatalogModel("test"))

    private fun sample(title: String, spans: Int = 520): GenerationChunk {
        val sources = JsonArray(List(8) { wireList(wireList(value("https://example.invalid/$it"), value(title))) })
        val indices = JsonArray(List(8) { JsonPrimitive(it) })
        val supports = JsonArray(List(spans) { wireList(wireList(value(0), value(it), value(it + 1), value("x")), indices) })
        return GenerationChunk(
            parts = listOf(
                objectOf("text" to value("x".repeat(spans))),
                objectOf("functionCall" to objectOf("id" to value("call"), "name" to value("lookup"))),
            ),
            finish = "STOP", usage = Usage(input = 2, output = 1, total = 3),
            grounding = wireList(null, sources, supports),
        )
    }

    @Test fun expandedNotesRespectBothLimitsAndPreserveDelivery() = runBlocking {
        for (stream in listOf(false, true)) for (title in listOf("small", "猫\n\"".repeat(256))) {
            var warnings = 0
            val c = ResponseConversion(ApiProtocol.OPENAI, spec, stream, true, true, false, ThoughtSignatures()) { warnings++ }
            val frames = mutableListOf<JsonElement>()
            c.accept(sample(title)) { frames.add(it.body) }
            if (stream) c.finish { frames.add(it.body) } else frames.add(requireNotNull(c.clientResponse()))
            val messages = frames.mapNotNull { it["choices"][0][if (stream) "delta" else "message"] }
            val notes = messages.single { it["annotations"] != null }["annotations"].items
            assertEquals(1, warnings)
            if (title == "small") assertEquals(4096, notes.size) else assertTrue(notes.size in 1..4095)
            assertTrue(JsonArray(notes).toString().utf8Size() <= 4L * 1024 * 1024)
            assertEquals("https://example.invalid/0", notes.first()["url_citation"]["url"].text)
            assertEquals("https://example.invalid/1", notes[1]["url_citation"]["url"].text)
            assertEquals(1, notes[8]["url_citation"]["start_index"].integer)
            assertTrue(messages.any { it["content"].text == "x".repeat(520) })
            assertTrue(messages.any { it["tool_calls"][0]["id"].text == "call" })
            assertTrue(frames.any { it["choices"][0]["finish_reason"].text == "tool_calls" })
            assertEquals(3L, frames.last()["usage"]["total_tokens"].long)
        }
    }

    @Test fun exactLimitAndNativeGroundingDoNotWarn() = runBlocking {
        val c = ResponseConversion(ApiProtocol.OPENAI, spec, false, true, true, false, ThoughtSignatures()) { error("unexpected warning") }
        c.accept(sample("small", spans = 512)) {}
        assertEquals(4096, c.clientResponse()["choices"][0]["message"]["annotations"].items.size)
        val native = ResponseConversion(ApiProtocol.GEMINI, spec, true, true, true, false, ThoughtSignatures()) { error("native warning") }
        native.accept(sample("large".repeat(512))) {
            val supports = it.body["candidates"][0]["groundingMetadata"]["groundingSupports"].items
            assertEquals(520, supports.size)
            assertEquals(8, supports.last()["groundingChunkIndices"].items.size)
        }
    }

    @Test fun statelessCitationsShareABudgetInOutputOrder() = runBlocking {
        val sources = JsonArray(List(8) { wireList(wireList(value("https://example.invalid/$it"))) })
        val indices = JsonArray(List(8) { JsonPrimitive(it) })
        val supports = JsonArray(listOf(2, 0).flatMap { part ->
            List(260) { wireList(wireList(value(part), value(it), value(it + 1), value("x")), indices) }
        })
        val text = objectOf("text" to value("x".repeat(260)))
        val chunk = GenerationChunk(
            parts = listOf(text, objectOf("functionCall" to objectOf("name" to value("lookup"))), text),
            grounding = wireList(null, sources, supports), finish = "STOP",
        )
        for (protocol in listOf(ApiProtocol.INTERACTIONS, ApiProtocol.RESPONSES)) {
            var warnings = 0
            val out = ResponseConversion(protocol, spec, true, true, false, false, ThoughtSignatures()) { warnings++ }
            val frames = mutableListOf<OutputEvent>()
            out.accept(chunk) { frames.add(it) }
            out.finish { frames.add(it) }
            assertEquals(1, warnings)
            val notes = if (protocol == ApiProtocol.INTERACTIONS) {
                frames.mapNotNull { it.body["delta"]["annotations"] }
            } else {
                val items = frames.filter { it.event == "response.output_item.done" }.map { it.body["item"] }
                assertEquals(items, frames.last().body["response"]["output"].items)
                items.mapNotNull { it["content"][0]["annotations"] }
            }
            assertEquals(listOf(2080, 2016), notes.map { it.items.size })
        }
    }

    @Test fun byteOffsetsAreValidatedAndDuplicateCitationsKeepTheirFirstPosition() {
        val source = objectOf("web" to objectOf("uri" to value("https://example.invalid")))
        fun support(start: Int, end: Int, text: String) = objectOf(
            "segment" to objectOf("partIndex" to value(1), "startIndex" to value(start), "endIndex" to value(end), "text" to value(text)),
            "groundingChunkIndices" to wireList(value(0), value(0), value(1)),
        )
        val metadata = objectOf(
            "groundingChunks" to wireList(source, source),
            "groundingSupports" to wireList(support(1, 5, "🐈"), support(2, 5, ""), support(0, 1, "z"), support(0, 1, "a")),
        )
        val result = annotations(metadata, listOf(objectOf("text" to value("猫")), objectOf("text" to value("a🐈")))) {
            error("Unexpected truncation")
        }
        assertEquals(listOf(2, 1), result.map { it["url_citation"]["start_index"].integer })
        assertEquals(listOf(3, 2), result.map { it["url_citation"]["end_index"].integer })
    }
}
