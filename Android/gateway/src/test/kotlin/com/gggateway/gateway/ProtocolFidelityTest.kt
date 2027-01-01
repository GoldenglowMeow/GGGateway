package com.gggateway.gateway

import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlin.test.*

class ProtocolFidelityTest {
    private val catalog = Catalog.merge(emptyList())
    private val spec = requireNotNull(catalog.resolve("pg-gemini-3.8-flash"))

    private fun encode(raw: String, target: ModelSpec = spec): JsonArray {
        val request = parseJson(raw) as JsonObject
        val protocol = if ("contents" in request) ApiProtocol.GEMINI else ApiProtocol.OPENAI
        val body = RequestConversion.gemini(protocol, request, target, ThoughtSignatures())
        return WireEncoder.encode(body, target.model.name, target.model.wireCapabilities)
    }

    @Test fun onlyTransmittedUserTurnsResetTheToolFallback() {
        fun history(tail: String) = encode(
            """{"contents":[{"parts":[{"text":"q"}]},
                {"role":"model","parts":[{"function_call":{"name":"f","id":"a"},"thought_signature":"AY89-foreign"}]},
                {"role":"user","parts":[{"functionResponse":{"name":"f","id":"a","response":{}}}]},$tail]}""",
        )
        for (tail in listOf("""{"role":"user","parts":[{}]}""", """{"role":"user","parts":[{"thoughtSignature":" AY89-x"}]}""")) {
            val turns = history(tail)[1]
            assertEquals(3, turns.items.size)
            assertEquals("context_engineering_is_the_way_to_go", turns[1][0][0][14].text)
        }
        val newer = history("""{"parts":[{"text":"next"}]}""")[1]
        assertEquals("user", newer[3][1].text)
        assertNull(newer[1][0][0][14].present)
    }

    @Test fun nullToolsAndAliasesRespectExplicitValues() {
        val wire = encode(
            """{"contents":[{"parts":[{"text":"q"}]}],
               "tools":[{"code_execution":null,"googleMaps":null,"urlContext":null,"googleSearch":null,
                          "functionDeclarations":null,"function_declarations":[{"name":"f"}]}],
               "generationConfig":null,"generation_config":{"max_output_tokens":5,"topP":0,"top_p":0.5}}""",
        )
        assertEquals(1, wire[6].items.size)
        assertEquals("f", wire[6][0][1][0][0].text)
        assertEquals(5, wire[3][3].integer)
        assertEquals(0.0, wire[3][5].number)
    }

    @Test fun nestedAttachmentsMustBeInlineAndAudioIsPreserved() {
        val file = """{"file_data":{"file_uri":"https://youtu.be/demo"}}"""
        assertEquals("https://youtu.be/demo", encode("""{"contents":[{"parts":[$file]}]}""")[1][0][0][0][6][1].text)
        val rejected = assertFailsWith<GatewayFailure> {
            encode("""{"contents":[{"parts":[{"function_response":{"name":"f","parts":[$file]}}]}]}""")
        }
        assertTrue(rejected.message.orEmpty().contains("inline_data"))
        val wire = encode(
            """{"messages":[{"role":"tool","name":"f","tool_call_id":"a","content":[
              {"type":"text","text":"ok"},{"type":"input_audio","input_audio":{"data":"eA==","format":"WAV"}}]}]}""",
        )
        assertEquals("audio/wav", wire[1][0][0][1][2][0].text)
        assertEquals("eA==", wire[1][0][0][1][2][1].text)
    }

    @Test fun explicitZeroDoesNotActivateContinuation() {
        val model = requireNotNull(catalog.resolve("pg-gemini-4-neon"))
        val wire = encode("""{"messages":[{"role":"user","content":"q"}],"max_completion_tokens":0}""", model)
        assertEquals(0, wire[3][3].integer)
        assertNull(OutputContinuation.create(model.model, wire))
    }

    @Test fun multiTypeAndNullableConstraintsSurviveEncoding() {
        val wire = encode(
            """{"contents":[{"parts":[{"text":"q"}]}],"generationConfig":{"responseMimeType":"application/json",
               "responseSchema":{"properties":{"a":{"type":["integer","string","null"]},
                 "b":{"anyOf":[{"type":"integer"},{"type":"null"}],"minimum":5,"maximum":8,"description":"code"}}}}}""",
        )
        val properties = wire[3][8][6]
        assertEquals(listOf(3, 1), properties[0][1][17].items.map { it[0].integer })
        assertEquals(true, properties[0][1][3].boolean)
        assertEquals("code", properties[1][1][2].text)
        assertEquals(5, properties[1][1][10].integer)
        assertEquals(8, properties[1][1][11].integer)
    }
}
