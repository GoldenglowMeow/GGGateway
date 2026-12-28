package com.gggateway.gateway

import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import kotlin.test.Test
import kotlin.test.assertContains
import kotlin.test.assertEquals
import kotlin.test.assertFalse
import kotlin.test.assertNotNull
import kotlin.test.assertNull
import kotlin.test.assertTrue

class ToolSchemaTest {
    @Test fun stripsUnsupportedKeywordsAndKeepsRecursivelyCleanedObjectAdditionalProperties() {
        val raw = parseJson(
            """
            {
              "${'$'}schema": "https://json-schema.org/draft/2020-12/schema",
              "${'$'}id": "https://example.com/tool.json",
              "${'$'}comment": "generated",
              "${'$'}defs": {"Unused": {"type": "string"}},
              "definitions": {"AlsoUnused": {"type": "number"}},
              "type": "object",
              "additionalProperties": false,
              "propertyNames": {"pattern": "^[a-z]+$"},
              "patternProperties": {"^x-": {"type": "string"}},
              "unevaluatedProperties": false,
              "dependentRequired": {"a": ["b"]},
              "dependentSchemas": {"a": {"required": ["b"]}},
              "if": {"properties": {"a": {"const": "x"}}},
              "then": {"required": ["b"]},
              "else": {},
              "not": {"type": "null"},
              "contentEncoding": "base64",
              "contentMediaType": "application/json",
              "properties": {
                "a": {"type": "string", "additionalProperties": false},
                "b": {"type": "object", "additionalProperties": true},
                "metadata": {
                  "type": "object",
                  "additionalProperties": {
                    "type": ["string", "null"],
                    "additionalProperties": false,
                    "${'$'}comment": "nested"
                  }
                },
                "additionalProperties": {"type": "boolean"},
                "const": {"type": "string"},
                "${'$'}ref": {"type": "string"}
              },
              "required": ["a", "additionalProperties", "const", "${'$'}ref", "missing"]
            }
            """.trimIndent(),
        ) as JsonObject

        val cleaned = ToolSchema.cleanToolSchema(raw)
        assertEquals("OBJECT", cleaned["type"].text)
        for (unsupported in listOf(
            "\$schema", "\$id", "\$comment", "\$defs", "definitions", "additionalProperties",
            "propertyNames", "patternProperties", "unevaluatedProperties",
            "dependentRequired", "dependentSchemas", "if", "then", "else", "not",
            "contentEncoding", "contentMediaType",
        )) {
            assertFalse(unsupported in cleaned, "Unsupported keyword should be removed: $unsupported")
        }

        val props = cleaned["properties"] as JsonObject
        assertEquals("OBJECT", props["b"]["type"].text)
        assertNull(props["b"]["additionalProperties"])

        val metadataAdditional = props["metadata"]["additionalProperties"] as? JsonObject
        assertNotNull(metadataAdditional)
        assertEquals("STRING", metadataAdditional["type"].text)
        assertEquals(true, metadataAdditional["nullable"].boolean)
        assertNull(metadataAdditional["additionalProperties"])
        assertNull(metadataAdditional["\$comment"])

        // Business properties whose names happen to match schema keywords are preserved.
        assertEquals("BOOLEAN", props["additionalProperties"]["type"].text)
        assertEquals("STRING", props["const"]["type"].text)
        assertEquals("STRING", props["\$ref"]["type"].text)
        assertEquals(listOf("a", "additionalProperties", "const", "\$ref"), cleaned["required"].items.map { it.text })
        assertEquals(cleaned, ToolSchema.cleanToolSchema(cleaned))
    }

    @Test fun expandsLocalRefsFromDefsAndDefinitionsIncludingChainedAndSiblingRefs() {
        val raw = parseJson(
            """
            {
              "type": "object",
              "${'$'}defs": {
                "Base": {"${'$'}ref": "#/definitions/Leaf"},
                "a/b~c": {"type": "integer", "description": "escaped pointer"}
              },
              "definitions": {
                "Leaf": {
                  "type": "object",
                  "properties": {"id": {"type": "string"}},
                  "required": ["id", "ghost"],
                  "additionalProperties": false
                }
              },
              "properties": {
                "first": {"${'$'}ref": "#/${'$'}defs/Base", "description": "override desc"},
                "second": {"${'$'}ref": "#/${'$'}defs/Base"},
                "escaped": {"${'$'}ref": "#/${'$'}defs/a~1b~0c"},
                "dangling": {"${'$'}ref": "#/${'$'}defs/DoesNotExist"}
              },
              "required": ["first", "second", "escaped", "dangling"]
            }
            """.trimIndent(),
        ) as JsonObject

        val cleaned = ToolSchema.cleanToolSchema(raw)
        val props = cleaned["properties"] as JsonObject
        assertEquals("OBJECT", props["first"]["type"].text)
        assertEquals("override desc", props["first"]["description"].text)
        assertEquals("STRING", props["first"]["properties"]["id"]["type"].text)
        assertEquals(listOf("id"), props["first"]["required"].items.map { it.text })
        assertEquals("OBJECT", props["second"]["type"].text)
        assertEquals("STRING", props["second"]["properties"]["id"]["type"].text)
        assertEquals("INTEGER", props["escaped"]["type"].text)
        assertEquals("escaped pointer", props["escaped"]["description"].text)
        assertEquals("STRING", props["dangling"]["type"].text)
        assertNull(props["dangling"]["\$ref"])
        assertEquals(cleaned, ToolSchema.cleanToolSchema(cleaned))
    }

    @Test fun foldsOneOfAndAnyOfPreferringObjectBranchWithPropertiesAndSettingNullable() {
        val raw = parseJson(
            """
            {
              "type": "object",
              "properties": {
                "target": {
                  "oneOf": [
                    {"type": "string"},
                    {"type": "object"},
                    {"type": "object", "properties": {"id": {"type": "string"}, "count": {"type": "integer"}}, "required": ["id", "missing"]},
                    {"type": "null"}
                  ]
                },
                "optionalStr": {
                  "anyOf": [{"type": "string"}, {"const": null}]
                },
                "literalStrings": {
                  "anyOf": [{"const": "fast"}, {"const": "accurate"}, {"type": "null"}]
                },
                "literalInts": {
                  "oneOf": [{"const": 1}, {"const": 2}]
                },
                "mixedPrimitive": {
                  "anyOf": [{"type": "string"}, {"type": "integer"}]
                }
              }
            }
            """.trimIndent(),
        ) as JsonObject

        val cleaned = ToolSchema.cleanToolSchema(raw)
        val props = cleaned["properties"] as JsonObject

        val target = props["target"] as JsonObject
        assertEquals("OBJECT", target["type"].text)
        assertEquals(true, target["nullable"].boolean)
        assertNull(target["oneOf"])
        assertNull(target["anyOf"])
        assertEquals(setOf("id", "count"), target["properties"].fields.keys)
        assertEquals(listOf("id"), target["required"].items.map { it.text })

        val optionalStr = props["optionalStr"] as JsonObject
        assertEquals("STRING", optionalStr["type"].text)
        assertEquals(true, optionalStr["nullable"].boolean)
        assertNull(optionalStr["anyOf"])

        val literalStrings = props["literalStrings"] as JsonObject
        assertEquals("STRING", literalStrings["type"].text)
        assertEquals(true, literalStrings["nullable"].boolean)
        assertEquals(listOf("fast", "accurate"), literalStrings["enum"].items.map { it.text })

        val literalInts = props["literalInts"] as JsonObject
        assertEquals("INTEGER", literalInts["type"].text)
        assertNull(literalInts["enum"])
        assertContains(literalInts["description"].text.orEmpty(), "1, 2")

        val mixedPrimitive = props["mixedPrimitive"] as JsonObject
        assertEquals("STRING", mixedPrimitive["type"].text)
        assertNull(mixedPrimitive["anyOf"])

        assertEquals(cleaned, ToolSchema.cleanToolSchema(cleaned))
    }

    @Test fun mergesAllOfAndHandlesTypesJsonMissingTypesAndArrayItems() {
        val raw = parseJson(
            """
            {
              "allOf": [
                {"required": ["payload", "itemsList", "missingField"]},
                {
                  "type": "object",
                  "properties": {
                    "payload": {"type": "json"},
                    "nullableInt": {"type": ["integer", "null"]},
                    "nullableStr": {"type": ["string", "null"]},
                    "multiType": {"type": ["string", "integer", "null"]},
                    "itemsList": {"type": "array"},
                    "emptyItemsArray": {"type": "array", "items": {}},
                    "tupleArray": {"type": "array", "items": [{"type": "integer"}, {"type": "object", "properties": {"k": {"type": "string"}}}]},
                    "untypedLeaf": {"description": "any value"},
                    "implicitObj": {"properties": {"x": {}}},
                    "implicitMap": {"additionalProperties": true}
                  }
                }
              ]
            }
            """.trimIndent(),
        ) as JsonObject

        val cleaned = ToolSchema.cleanToolSchema(raw)
        assertEquals("OBJECT", cleaned["type"].text)
        assertEquals(listOf("payload", "itemsList"), cleaned["required"].items.map { it.text })

        val props = cleaned["properties"] as JsonObject
        assertEquals("OBJECT", props["payload"]["type"].text)
        assertEquals("INTEGER", props["nullableInt"]["type"].text)
        assertEquals(true, props["nullableInt"]["nullable"].boolean)
        assertEquals("STRING", props["nullableStr"]["type"].text)
        assertEquals(true, props["nullableStr"]["nullable"].boolean)
        assertEquals("STRING", props["multiType"]["type"].text)
        assertEquals(true, props["multiType"]["nullable"].boolean)
        assertNull(props["multiType"]["anyOf"])

        assertEquals("ARRAY", props["itemsList"]["type"].text)
        assertEquals("STRING", props["itemsList"]["items"]["type"].text)
        assertEquals("ARRAY", props["emptyItemsArray"]["type"].text)
        assertEquals("STRING", props["emptyItemsArray"]["items"]["type"].text)
        assertEquals("ARRAY", props["tupleArray"]["type"].text)
        assertEquals("OBJECT", props["tupleArray"]["items"]["type"].text)
        assertEquals("STRING", props["tupleArray"]["items"]["properties"]["k"]["type"].text)

        assertEquals("STRING", props["untypedLeaf"]["type"].text)
        assertEquals("OBJECT", props["implicitObj"]["type"].text)
        assertEquals("STRING", props["implicitObj"]["properties"]["x"]["type"].text)
        assertEquals("OBJECT", props["implicitMap"]["type"].text)
        assertNull(props["implicitMap"]["additionalProperties"])

        assertEquals(cleaned, ToolSchema.cleanToolSchema(cleaned))
    }

    @Test fun convertsConstAndNonStringEnumToDescriptionWithoutBreakingStringEnums() {
        val raw = parseJson(
            """
            {
              "type": "object",
              "properties": {
                "confirmed": {"const": true, "description": "Must be true"},
                "typedConst": {"type": "boolean", "const": true},
                "intConst": {"const": 7},
                "strConst": {"const": "confirm"},
                "intEnum": {"type": "integer", "enum": [1, 2, 3], "description": "Priority"},
                "boolEnum": {"enum": [true, false]},
                "mixedEnum": {"enum": ["auto", 1, false]},
                "strEnum": {"type": "string", "enum": ["low", "high"]},
                "nullableStrEnum": {"type": "string", "enum": ["a", "b", null]}
              }
            }
            """.trimIndent(),
        ) as JsonObject

        val cleaned = ToolSchema.cleanToolSchema(raw)
        val props = cleaned["properties"] as JsonObject

        assertEquals("BOOLEAN", props["confirmed"]["type"].text)
        assertNull(props["confirmed"]["const"])
        assertNull(props["confirmed"]["enum"])
        assertEquals("Must be true (Allowed value: true)", props["confirmed"]["description"].text)

        assertEquals("BOOLEAN", props["typedConst"]["type"].text)
        assertNull(props["typedConst"]["const"])
        assertEquals("Allowed value: true", props["typedConst"]["description"].text)

        assertEquals("INTEGER", props["intConst"]["type"].text)
        assertNull(props["intConst"]["const"])
        assertEquals("Allowed value: 7", props["intConst"]["description"].text)

        assertEquals("STRING", props["strConst"]["type"].text)
        assertNull(props["strConst"]["const"])
        assertEquals("Allowed value: \"confirm\"", props["strConst"]["description"].text)

        assertEquals("INTEGER", props["intEnum"]["type"].text)
        assertNull(props["intEnum"]["enum"])
        assertEquals("Priority (Allowed values: 1, 2, 3)", props["intEnum"]["description"].text)

        assertEquals("BOOLEAN", props["boolEnum"]["type"].text)
        assertNull(props["boolEnum"]["enum"])
        assertEquals("Allowed values: true, false", props["boolEnum"]["description"].text)

        assertEquals("STRING", props["mixedEnum"]["type"].text)
        assertNull(props["mixedEnum"]["enum"])
        assertContains(props["mixedEnum"]["description"].text.orEmpty(), "\"auto\", 1, false")

        assertEquals("STRING", props["strEnum"]["type"].text)
        assertEquals(listOf("low", "high"), props["strEnum"]["enum"].items.map { it.text })

        assertEquals("STRING", props["nullableStrEnum"]["type"].text)
        assertEquals(true, props["nullableStrEnum"]["nullable"].boolean)
        assertEquals(listOf("a", "b"), props["nullableStrEnum"]["enum"].items.map { it.text })

        // Verify strict idempotency: description notes must not duplicate on re-clean.
        assertEquals(cleaned, ToolSchema.cleanToolSchema(cleaned))
    }

    @Test fun enforcesRecursionDepthCycleProtectionAndIdempotency() {
        // 1. Direct & mutual cycles.
        val cyclic = parseJson(
            """
            {
              "type": "object",
              "${'$'}defs": {
                "A": {"type": "object", "properties": {"b": {"${'$'}ref": "#/${'$'}defs/B"}}},
                "B": {"type": "object", "properties": {"a": {"${'$'}ref": "#/${'$'}defs/A"}, "self": {"${'$'}ref": "#/${'$'}defs/B"}}}
              },
              "properties": {"root": {"${'$'}ref": "#/${'$'}defs/A"}}
            }
            """.trimIndent(),
        ) as JsonObject
        val cleanedCyclic = ToolSchema.cleanToolSchema(cyclic)
        assertEquals("OBJECT", cleanedCyclic["properties"]["root"]["type"].text)
        assertEquals("OBJECT", cleanedCyclic["properties"]["root"]["properties"]["b"]["properties"]["a"]["type"].text)
        assertEquals("OBJECT", cleanedCyclic["properties"]["root"]["properties"]["b"]["properties"]["self"]["type"].text)
        assertTrue(cleanedCyclic.toString().length < 2_000)
        assertEquals(cleanedCyclic, ToolSchema.cleanToolSchema(cleanedCyclic))

        // 2. Exponential DAG stays within expansion budget.
        val defs = linkedMapOf<String, JsonElement>("n0" to objectOf("type" to value("string")))
        for (i in 1..18) {
            val child = objectOf("\$ref" to value("#/\$defs/n${i - 1}"))
            defs["n$i"] = objectOf("type" to value("object"), "properties" to objectOf("l" to child, "r" to child))
        }
        val dag = objectOf("\$defs" to JsonObject(defs), "\$ref" to value("#/\$defs/n18"))
        val cleanedDag = ToolSchema.cleanToolSchema(dag)
        assertEquals("OBJECT", cleanedDag["type"].text)
        assertTrue(cleanedDag.toString().length < 128 * 1024)

        // 3. 40-level deep nesting stops at MAX_DEPTH and remains idempotent.
        var deep: JsonObject = objectOf("type" to value("string"))
        repeat(40) {
            deep = objectOf("type" to value("object"), "properties" to objectOf("next" to deep))
        }
        val cleanedDeep = ToolSchema.cleanToolSchema(deep)
        var cursor: JsonElement? = cleanedDeep
        var observedDepth = 0
        while (cursor["properties"]["next"] is JsonObject) {
            cursor = cursor["properties"]["next"]
            observedDepth++
        }
        assertEquals(ToolSchema.MAX_DEPTH, observedDepth)
        assertEquals("STRING", cursor["type"].text)
        assertEquals(cleanedDeep, ToolSchema.cleanToolSchema(cleanedDeep))
    }

    @Test fun sanitizesBothGeminiNativeAndOpenAIEntriesWithoutTouchingNonSchemaFields() {
        val spec = ModelSpec("pg-gemini-4-neon", CatalogModel("gemini-4-neon"))
        val dirtyToolSchema = """
            {
              "${'$'}schema": "https://json-schema.org/draft/2020-12/schema",
              "type": "object",
              "additionalProperties": false,
              "properties": {
                "limit": {"type": ["integer", "null"]},
                "tag": {"type": ["string", "null"]},
                "confirmed": {"const": true, "description": "confirm action"},
                "level": {"type": "integer", "enum": [1, 2]},
                "data": {"type": "json"},
                "items": {"type": "array"}
              },
              "required": ["confirmed", "ghost"]
            }
        """.trimIndent()

        // 1. Gemini native (:streamGenerateContent style with parametersJsonSchema).
        val nativeRaw = parseJson(
            """
            {
              "systemInstruction": {"parts": [{"text": "Keep additionalProperties and const in prompt text"}]},
              "contents": [
                {"role": "user", "parts": [{"text": "run"}]},
                {"role": "model", "parts": [{"functionCall": {"name": "exec", "args": {"additionalProperties": false, "const": true, "type": ["a", "null"]}}}]},
                {"role": "user", "parts": [{"functionResponse": {"name": "exec", "response": {"${'$'}schema": "keep-me", "oneOf": [1, 2]}}}]}
              ],
              "tools": [
                {"googleSearch": {}},
                {
                  "functionDeclarations": [
                    {
                      "name": "exec",
                      "description": "Execute action",
                      "parametersJsonSchema": $dirtyToolSchema
                    }
                  ]
                }
              ]
            }
            """.trimIndent(),
        ) as JsonObject

        val nativeGemini = RequestConversion.gemini(ApiProtocol.GEMINI, nativeRaw, spec, ThoughtSignatures())
        assertEquals(
            "Keep additionalProperties and const in prompt text",
            nativeGemini["systemInstruction"]["parts"].at(0)["text"].text,
        )
        val callArgs = nativeGemini["contents"].at(1)["parts"].at(0)["functionCall"]["args"] as JsonObject
        assertEquals(false, callArgs["additionalProperties"].boolean)
        assertEquals(true, callArgs["const"].boolean)
        assertEquals(listOf("a", "null"), callArgs["type"].items.map { it.text })
        val fnResp = nativeGemini["contents"].at(2)["parts"].at(0)["functionResponse"]["response"] as JsonObject
        assertEquals("keep-me", fnResp["\$schema"].text)
        assertEquals(listOf(1, 2), fnResp["oneOf"].items.map { it.integer })

        val nativeDecl = nativeGemini["tools"].at(1)["functionDeclarations"].at(0) as JsonObject
        assertNull(nativeDecl["parametersJsonSchema"])
        val nativeParams = nativeDecl["parameters"] as JsonObject
        assertEquals("OBJECT", nativeParams["type"].text)
        assertNull(nativeParams["additionalProperties"])
        assertNull(nativeParams["\$schema"])
        assertEquals("INTEGER", nativeParams["properties"]["limit"]["type"].text)
        assertEquals(true, nativeParams["properties"]["limit"]["nullable"].boolean)
        assertEquals("BOOLEAN", nativeParams["properties"]["confirmed"]["type"].text)
        assertEquals("confirm action (Allowed value: true)", nativeParams["properties"]["confirmed"]["description"].text)
        assertEquals("INTEGER", nativeParams["properties"]["level"]["type"].text)
        assertNull(nativeParams["properties"]["level"]["enum"])
        assertEquals("OBJECT", nativeParams["properties"]["data"]["type"].text)
        assertEquals("STRING", nativeParams["properties"]["items"]["items"]["type"].text)
        assertEquals(listOf("confirmed"), nativeParams["required"].items.map { it.text })

        // Verify encoded MakerSuite wire schema has valid types and no enum on non-STRING fields.
        val nativeWire = WireEncoder.encode(nativeGemini, spec.model.name)
        val wireFnTool = nativeWire.at(6).items.first { it.at(1) is JsonArray }
        val wireSchema = wireFnTool.at(1).at(0).at(2) as JsonArray
        assertEquals(6, wireSchema.at(0).integer) // OBJECT
        val wireProps = wireSchema.at(6).items.associate { it.at(0).text!! to (it.at(1) as JsonArray) }
        assertEquals(4, wireProps.getValue("confirmed").at(0).integer) // BOOLEAN, not TYPE_UNSPECIFIED
        assertEquals("confirm action (Allowed value: true)", wireProps.getValue("confirmed").at(2).text)
        assertEquals(3, wireProps.getValue("level").at(0).integer) // INTEGER
        assertNull(wireProps.getValue("level").at(4).present) // No ENUM_VALUES on INTEGER
        assertEquals(6, wireProps.getValue("data").at(0).integer) // OBJECT (from "json")
        assertEquals(5, wireProps.getValue("items").at(0).integer) // ARRAY
        assertEquals(1, wireProps.getValue("items").at(5).at(0).integer) // items: STRING

        // 2. OpenAI (/v1/chat/completions style with tools[].function.parameters).
        val openAiRaw = parseJson(
            """
            {
              "model": "pg-gemini-4-neon",
              "messages": [
                {"role": "system", "content": "System mentions additionalProperties: false"},
                {"role": "user", "content": "run"},
                {"role": "assistant", "tool_calls": [{"id": "call_1", "type": "function", "function": {"name": "exec", "arguments": "{\"additionalProperties\":false,\"const\":true}"}}]},
                {"role": "tool", "tool_call_id": "call_1", "name": "exec", "content": "{\"${'$'}schema\":\"keep-me\"}"}
              ],
              "tools": [
                {
                  "type": "function",
                  "function": {
                    "name": "exec",
                    "description": "Execute action",
                    "strict": true,
                    "parameters": $dirtyToolSchema
                  }
                }
              ]
            }
            """.trimIndent(),
        ) as JsonObject

        val openAiGemini = RequestConversion.gemini(ApiProtocol.OPENAI, openAiRaw, spec, ThoughtSignatures())
        assertEquals("System mentions additionalProperties: false", openAiGemini["systemInstruction"]["parts"].at(0)["text"].text)
        assertEquals(false, openAiGemini["contents"].at(1)["parts"].at(0)["functionCall"]["args"]["additionalProperties"].boolean)
        assertEquals("keep-me", openAiGemini["contents"].at(2)["parts"].at(0)["functionResponse"]["response"]["\$schema"].text)

        val openAiDecl = openAiGemini["tools"].at(0)["functionDeclarations"].at(0) as JsonObject
        assertEquals(nativeParams, openAiDecl["parameters"])

        // 3. When cleanToolSchemas = false, raw schema is left untouched.
        val uncleanedNative = RequestConversion.gemini(ApiProtocol.GEMINI, nativeRaw, spec, ThoughtSignatures(), cleanToolSchemas = false)
        val uncleanedDecl = uncleanedNative["tools"].at(1)["functionDeclarations"].at(0) as JsonObject
        assertNotNull(uncleanedDecl["parametersJsonSchema"])
        assertEquals(false, uncleanedDecl["parametersJsonSchema"]["additionalProperties"].boolean)
        assertEquals(true, uncleanedDecl["parametersJsonSchema"]["properties"]["confirmed"]["const"].boolean)

        val uncleanedOpenAi = RequestConversion.gemini(ApiProtocol.OPENAI, openAiRaw, spec, ThoughtSignatures(), cleanToolSchemas = false)
        val uncleanedOpenAiDecl = uncleanedOpenAi["tools"].at(0)["functionDeclarations"].at(0) as JsonObject
        assertEquals(false, uncleanedOpenAiDecl["parameters"]["additionalProperties"].boolean)
        assertEquals(true, uncleanedOpenAiDecl["parameters"]["properties"]["confirmed"]["const"].boolean)
    }
}
