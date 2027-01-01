package com.gggateway.gateway

import kotlinx.serialization.json.JsonObject
import kotlin.test.Test
import kotlin.test.assertEquals
import kotlin.test.assertFailsWith

class ToolSchemaParityTest {
    private val spec = requireNotNull(Catalog.merge(emptyList()).resolve("pg-gemini-3.8-flash"))

    @Test fun toolParametersAcrossAllClients() {
        val raw = checkNotNull(javaClass.getResourceAsStream("/tool-schemas.json")).bufferedReader().use { it.readText() }
        for (row in parseJson(raw).items) {
            val params = objectOf("type" to value("object"), "properties" to objectOf("arg" to row["schema"]), "\$defs" to row["defs"])
            for (proto in ApiProtocol.entries.filterNot { it == ApiProtocol.DEBUG }) for (key in listOf("parameters", "parametersJsonSchema", "parameters_json_schema")) {
                val label = "$proto $key ${row["name"].text}"
                val fn = objectOf("name" to value("f"), "parameters" to objectOf(), key to params)
                val body = when (proto) {
                    ApiProtocol.OPENAI -> objectOf(
                        "messages" to wireList(objectOf("role" to value("user"), "content" to value("hi"))),
                        "tools" to wireList(objectOf("type" to value("function"), "function" to fn)))
                    ApiProtocol.GEMINI -> objectOf(
                        "contents" to wireList(objectOf("parts" to wireList(objectOf("text" to value("hi"))))),
                        "tools" to wireList(objectOf("functionDeclarations" to wireList(fn))))
                    else -> objectOf("model" to value(spec.requestId), "input" to value("hi"),
                        "tools" to wireList(JsonObject(fn + objectOf("type" to value("function")))))
                }
                fun encode() = WireEncoder.encode(RequestConversion.gemini(proto, body, spec, ThoughtSignatures()), spec.model.name)
                if (row["error"] != null) {
                    assertEquals(row["error"].integer, assertFailsWith<GatewayFailure>(label) { encode() }.status, label)
                } else {
                    assertEquals(row["wire"], encode()[6][0][1][0][2][6][0][1], label)
                }
            }
        }
    }

    @Test fun toolFallbackDoesNotAffectResponseSchema() {
        val body = parseJson("""{"contents":[{"parts":[{"text":"hi"}]}],"generationConfig":{
            "responseMimeType":"application/json","responseSchema":{"type":"array","items":{}}}}""") as JsonObject
        assertEquals(0, WireEncoder.encode(body, spec.model.name)[3][8][5][0].integer)
    }
}
