import XCTest
@testable import GGGateway

final class GeminiToolSchemaCleanerTests: XCTestCase {
    func testCyclesStopAtTheCurrentBranchAndSiblingsStillResolve() {
        let reference: JSONValue = .object(["$ref": .string("#/$defs/parent")])
        let child: JSONValue = .object(["$ref": .string("#/$defs/child")])
        let schema: JSONValue = .object([
            "$defs": .object([
                "parent": .object(["properties": .object(["child": child, "other": child])]),
                "child": .object(["properties": .object(["back": reference, "self": child])])
            ]),
            "properties": .object(["a": reference, "b": reference])
        ])
        let cleaned = GeminiToolSchemaCleaner.clean(schema)
        for name in ["a", "b"] {
            let parent = cleaned["properties"]?[name]?["properties"]
            for branch in ["child", "other"] {
                let properties = parent?[branch]?["properties"]
                XCTAssertEqual(properties?["back"], .object([:]))
                XCTAssertEqual(properties?["self"], .object([:]))
            }
        }
    }

    func testRepeatedAcyclicReferencesHaveAnExpansionBudget() throws {
        var definitions: [String: JSONValue] = ["n0": .object(["type": .string("string")])]
        for index in 1...18 {
            let child = JSONValue.object(["$ref": .string("#/$defs/n\(index - 1)")])
            definitions["n\(index)"] = .object(["properties": .object(["left": child, "right": child])])
        }
        let cleaned = GeminiToolSchemaCleaner.clean(.object([
            "$defs": .object(definitions),
            "$ref": .string("#/$defs/n18")
        ]))
        XCTAssertEqual(cleaned["type"], .string("OBJECT"))
        XCTAssertLessThan(try cleaned.encodedData().count, 128 * 1024)
    }

    func testRequiredNamesAreFilteredWithinUnionBranchesAndNestedSchemas() throws {
        let schema = try JSONValue.parse("""
            {"allOf":[{"anyOf":[
              {"properties":{"args":{"properties":{"mime_type":{"type":"string"}},
                "required":["mime_type","missing"]}},"required":["args","missing"]},
              {"type":"array","items":{"properties":{"top_k":{"type":"integer"}},
                "required":["top_k","missing"]},"required":["missing"]}
            ]}]}
            """)
        let cleaned = GeminiToolSchemaCleaner.clean(schema)
        let alternatives = try XCTUnwrap(cleaned["anyOf"]?.arrayValue)
        XCTAssertEqual(alternatives.count, 2)
        XCTAssertEqual(alternatives.first?["required"], .array([.string("args")]))
        XCTAssertEqual(alternatives.first?["properties"]?["args"]?["required"], .array([.string("mime_type")]))
        XCTAssertNil(alternatives.last?["required"])
        XCTAssertEqual(alternatives.last?["items"]?["required"], .array([.string("top_k")]))
    }

    func testAllOfMergedPropertiesUseTheExpansionBudgetOnce() {
        let field: JSONValue = .object(["type": .string("string")])
        let properties = Dictionary(uniqueKeysWithValues: (0..<2_500).map { ("field\($0)", field) })
        let schema: JSONValue = .object([
            "allOf": .array([.object(["properties": .object(properties)])]),
            "properties": .object(["local": field])
        ])
        XCTAssertEqual(GeminiToolSchemaCleaner.clean(schema)["properties"]?.objectValue?.count, 2_501)
    }

    func testNullableVariantsAndAllOfPropertiesSurviveWireEncoding() throws {
        let schema = try JSONValue.parse("""
            {
              "allOf": [
                {"properties":{"first":{"anyOf":[{"type":"string"},{"type":"null"}]}},"required":["first","second"]},
                {"properties":{"second":{"type":["string","null"]},"values":{"type":"array","items":{}},
                 "mode":{"enum":["one","two"]}},"required":["mode"]}
              ]
            }
            """)
        let cleaned = GeminiToolSchemaCleaner.clean(schema)
        XCTAssertEqual(cleaned["required"], .array([.string("first"), .string("second"), .string("mode")]))
        let properties = cleaned["properties"]
        XCTAssertEqual(properties?["first"]?["nullable"], .bool(true))
        XCTAssertEqual(properties?["second"]?["nullable"], .bool(true))
        let body: JSONValue = .object([
            "contents": .array([.object(["role": .string("user"), "parts": .array([.object(["text": .string("Hi")])])])]),
            "tools": .array([.object(["functionDeclarations": .array([.object([
                "name": .string("test"), "parameters": cleaned
            ])])])])
        ])
        let wire = JSONValue.array(try MakerSuiteWireEncoder.encodeRequest(body, upstreamModel: "gemini-4-neon"))
        let encoded = try XCTUnwrap(wire[MakerSuiteWireEncoder.RequestSlot.tools]?[0]?[1]?[0]?[2])
        let fields = try XCTUnwrap(encoded[MakerSuiteWireEncoder.SchemaSlot.properties]?.arrayValue)
        let values = fields.first { $0[0] == .string("values") }?[1]
        XCTAssertEqual(values?[MakerSuiteWireEncoder.SchemaSlot.items]?[0], .int(0))
        let mode = fields.first { $0[0] == .string("mode") }?[1]
        XCTAssertEqual(mode?[0], .int(1))
        XCTAssertEqual(fields.first { $0[0] == .string("first") }?[1]?[MakerSuiteWireEncoder.SchemaSlot.nullable], .bool(true))
    }

    func testCleanToolSchemaStripsUnsupportedKeywordsAndKeepsObjectAdditionalProperties() throws {
        let raw = try JSONValue.parse(#"""
            {
              "$schema": "https://json-schema.org/draft/2020-12/schema",
              "$id": "https://example.com/tool.json",
              "$comment": "generated",
              "$defs": {"Unused": {"type": "string"}},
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
                    "$comment": "nested"
                  }
                },
                "additionalProperties": {"type": "boolean"},
                "const": {"type": "string"},
                "$ref": {"type": "string"}
              },
              "required": ["a", "additionalProperties", "const", "$ref", "missing"]
            }
            """#)
        let cleaned = GeminiToolSchemaCleaner.cleanToolSchema(raw)
        XCTAssertEqual(cleaned["type"], .string("OBJECT"))
        for unsupported in [
            "$schema", "$id", "$comment", "$defs", "definitions", "additionalProperties",
            "propertyNames", "patternProperties", "unevaluatedProperties",
            "dependentRequired", "dependentSchemas", "if", "then", "else", "not",
            "contentEncoding", "contentMediaType"
        ] {
            XCTAssertNil(cleaned[unsupported], "Expected unsupported keyword removed: \(unsupported)")
        }
        let props = try XCTUnwrap(cleaned["properties"])
        XCTAssertEqual(props["b"]?["type"], .string("OBJECT"))
        XCTAssertNil(props["b"]?["additionalProperties"])
        let metaAdditional = try XCTUnwrap(props["metadata"]?["additionalProperties"])
        XCTAssertEqual(metaAdditional["type"], .string("STRING"))
        XCTAssertEqual(metaAdditional["nullable"], .bool(true))
        XCTAssertNil(metaAdditional["additionalProperties"])
        XCTAssertNil(metaAdditional["$comment"])
        XCTAssertEqual(props["additionalProperties"]?["type"], .string("BOOLEAN"))
        XCTAssertEqual(props["const"]?["type"], .string("STRING"))
        XCTAssertEqual(props["$ref"]?["type"], .string("STRING"))
        XCTAssertEqual(cleaned["required"], .array([.string("a"), .string("additionalProperties"), .string("const"), .string("$ref")]))
        XCTAssertEqual(cleaned, GeminiToolSchemaCleaner.cleanToolSchema(cleaned))
    }

    func testCleanToolSchemaExpandsRefsFoldsUnionsMergesAllOfAndHandlesConstEnumTypes() throws {
        let raw = try JSONValue.parse(#"""
            {
              "$defs": {
                "Base": {"$ref": "#/definitions/Leaf"},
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
              "allOf": [
                {"required": ["confirmed", "payload", "missing"]},
                {
                  "type": "object",
                  "properties": {
                    "linked": {"$ref": "#/$defs/Base", "description": "override desc"},
                    "escaped": {"$ref": "#/$defs/a~1b~0c"},
                    "target": {
                      "oneOf": [
                        {"type": "string"},
                        {"type": "object"},
                        {"type": "object", "properties": {"k": {"type": "string"}}, "required": ["k", "ghost"]},
                        {"type": "null"}
                      ]
                    },
                    "literalStrings": {"anyOf": [{"const": "fast"}, {"const": "accurate"}, {"type": "null"}]},
                    "literalInts": {"oneOf": [{"const": 1}, {"const": 2}]},
                    "confirmed": {"const": true, "description": "Must confirm"},
                    "intEnum": {"type": "integer", "enum": [1, 2, 3], "description": "Priority"},
                    "nullableStrEnum": {"type": "string", "enum": ["a", "b", null]},
                    "nullableInt": {"type": ["integer", "null"]},
                    "payload": {"type": "json"},
                    "tags": {"type": "array"},
                    "emptyItems": {"type": "array", "items": {}},
                    "untyped": {"description": "any value"}
                  }
                }
              ]
            }
            """#)
        let cleaned = GeminiToolSchemaCleaner.cleanToolSchema(raw)
        XCTAssertEqual(cleaned["type"], .string("OBJECT"))
        XCTAssertEqual(cleaned["required"], .array([.string("confirmed"), .string("payload")]))

        let props = try XCTUnwrap(cleaned["properties"])
        XCTAssertEqual(props["linked"]?["type"], .string("OBJECT"))
        XCTAssertEqual(props["linked"]?["description"], .string("override desc"))
        XCTAssertEqual(props["linked"]?["required"], .array([.string("id")]))
        XCTAssertEqual(props["escaped"]?["type"], .string("INTEGER"))

        XCTAssertEqual(props["target"]?["type"], .string("OBJECT"))
        XCTAssertEqual(props["target"]?["nullable"], .bool(true))
        XCTAssertNil(props["target"]?["oneOf"])
        XCTAssertNil(props["target"]?["anyOf"])
        XCTAssertEqual(props["target"]?["required"], .array([.string("k")]))

        XCTAssertEqual(props["literalStrings"]?["type"], .string("STRING"))
        XCTAssertEqual(props["literalStrings"]?["nullable"], .bool(true))
        XCTAssertEqual(props["literalStrings"]?["enum"], .array([.string("fast"), .string("accurate")]))

        XCTAssertEqual(props["literalInts"]?["type"], .string("INTEGER"))
        XCTAssertNil(props["literalInts"]?["enum"])
        XCTAssertTrue(props["literalInts"]?["description"]?.stringValue?.contains("1, 2") == true)

        XCTAssertEqual(props["confirmed"]?["type"], .string("BOOLEAN"))
        XCTAssertNil(props["confirmed"]?["const"])
        XCTAssertNil(props["confirmed"]?["enum"])
        XCTAssertEqual(props["confirmed"]?["description"], .string("Must confirm (Allowed value: true)"))

        XCTAssertEqual(props["intEnum"]?["type"], .string("INTEGER"))
        XCTAssertNil(props["intEnum"]?["enum"])
        XCTAssertEqual(props["intEnum"]?["description"], .string("Priority (Allowed values: 1, 2, 3)"))

        XCTAssertEqual(props["nullableStrEnum"]?["type"], .string("STRING"))
        XCTAssertEqual(props["nullableStrEnum"]?["nullable"], .bool(true))
        XCTAssertEqual(props["nullableStrEnum"]?["enum"], .array([.string("a"), .string("b")]))

        XCTAssertEqual(props["nullableInt"]?["type"], .string("INTEGER"))
        XCTAssertEqual(props["nullableInt"]?["nullable"], .bool(true))
        XCTAssertEqual(props["payload"]?["type"], .string("OBJECT"))
        XCTAssertEqual(props["tags"]?["type"], .string("ARRAY"))
        XCTAssertEqual(props["tags"]?["items"]?["type"], .string("STRING"))
        XCTAssertEqual(props["emptyItems"]?["items"]?["type"], .string("STRING"))
        XCTAssertEqual(props["untyped"]?["type"], .string("STRING"))

        XCTAssertEqual(cleaned, GeminiToolSchemaCleaner.cleanToolSchema(cleaned))
    }

    func testCleanToolSchemaDepthAndCycleProtectionAreIdempotent() throws {
        let cyclic = try JSONValue.parse(#"""
            {
              "type": "object",
              "$defs": {
                "A": {"type": "object", "properties": {"b": {"$ref": "#/$defs/B"}}},
                "B": {"type": "object", "properties": {"a": {"$ref": "#/$defs/A"}, "self": {"$ref": "#/$defs/B"}}}
              },
              "properties": {"root": {"$ref": "#/$defs/A"}}
            }
            """#)
        let cleanedCyclic = GeminiToolSchemaCleaner.cleanToolSchema(cyclic)
        XCTAssertEqual(cleanedCyclic["properties"]?["root"]?["properties"]?["b"]?["properties"]?["a"]?["type"], .string("OBJECT"))
        XCTAssertEqual(cleanedCyclic["properties"]?["root"]?["properties"]?["b"]?["properties"]?["self"]?["type"], .string("OBJECT"))
        XCTAssertEqual(cleanedCyclic, GeminiToolSchemaCleaner.cleanToolSchema(cleanedCyclic))

        var deep: JSONValue = .object(["type": .string("string")])
        for _ in 0..<40 {
            deep = .object(["type": .string("object"), "properties": .object(["next": deep])])
        }
        let cleanedDeep = GeminiToolSchemaCleaner.cleanToolSchema(deep)
        var cursor: JSONValue? = cleanedDeep
        var observedDepth = 0
        while let next = cursor?["properties"]?["next"], next.objectValue != nil {
            cursor = next
            observedDepth += 1
        }
        XCTAssertEqual(observedDepth, GeminiToolSchemaCleaner.maxDepth)
        XCTAssertEqual(cursor?["type"], .string("STRING"))
        XCTAssertEqual(cleanedDeep, GeminiToolSchemaCleaner.cleanToolSchema(cleanedDeep))
    }

    func testNativeAndOpenAIEntriesSanitizeToolSchemasWithoutTouchingNonSchemaFields() throws {
        let spec = try XCTUnwrap(PlaygroundModelCatalog.resolve("pg-gemini-4-neon"))
        let dirtySchema = #"""
            {
              "$schema": "https://json-schema.org/draft/2020-12/schema",
              "type": "object",
              "additionalProperties": false,
              "properties": {
                "limit": {"type": ["integer", "null"]},
                "confirmed": {"const": true, "description": "confirm action"},
                "level": {"type": "integer", "enum": [1, 2]},
                "data": {"type": "json"},
                "tags": {"type": "array"}
              },
              "required": ["confirmed", "ghost"]
            }
            """#

        let nativeRaw = try JSONValue.parse("""
            {
              "systemInstruction": {"parts": [{"text": "Keep additionalProperties and const in text"}]},
              "contents": [
                {"role": "user", "parts": [{"text": "run"}]},
                {"role": "model", "parts": [{"functionCall": {"name": "exec", "args": {"additionalProperties": false, "const": true}}}]},
                {"role": "user", "parts": [{"functionResponse": {"name": "exec", "response": {"$schema": "keep-me"}}}]}
              ],
              "tools": [
                {"googleSearch": {}},
                {"functionDeclarations": [{"name": "exec", "description": "Execute", "parametersJsonSchema": \(dirtySchema)}]}
              ]
            }
            """)
        let nativeCleaned = try APIConverters.prepareNativeGeminiRequest(nativeRaw, spec: spec)
        XCTAssertEqual(nativeCleaned["systemInstruction"]?["parts"]?[0]?["text"], .string("Keep additionalProperties and const in text"))
        XCTAssertEqual(nativeCleaned["contents"]?[1]?["parts"]?[0]?["functionCall"]?["args"]?["additionalProperties"], .bool(false))
        XCTAssertEqual(nativeCleaned["contents"]?[2]?["parts"]?[0]?["functionResponse"]?["response"]?["$schema"], .string("keep-me"))
        let nativeDecl = try XCTUnwrap(nativeCleaned["tools"]?[1]?["functionDeclarations"]?[0])
        XCTAssertNil(nativeDecl["parametersJsonSchema"])
        let nativeParams = try XCTUnwrap(nativeDecl["parameters"])
        XCTAssertEqual(nativeParams["properties"]?["confirmed"]?["type"], .string("BOOLEAN"))
        XCTAssertEqual(nativeParams["properties"]?["confirmed"]?["description"], .string("confirm action (Allowed value: true)"))
        XCTAssertNil(nativeParams["properties"]?["level"]?["enum"])
        XCTAssertEqual(nativeParams["properties"]?["data"]?["type"], .string("OBJECT"))
        XCTAssertEqual(nativeParams["properties"]?["tags"]?["items"]?["type"], .string("STRING"))
        XCTAssertEqual(nativeParams["required"], .array([.string("confirmed")]))

        let wire = JSONValue.array(try MakerSuiteWireEncoder.encodeRequest(nativeCleaned, upstreamModel: spec.upstreamModel))
        let wireTools = try XCTUnwrap(wire[MakerSuiteWireEncoder.RequestSlot.tools]?.arrayValue)
        let fnTool = try XCTUnwrap(wireTools.first { $0[1]?.arrayValue != nil })
        let wireSchema = try XCTUnwrap(fnTool[1]?[0]?[2])
        let wireProps = try XCTUnwrap(wireSchema[MakerSuiteWireEncoder.SchemaSlot.properties]?.arrayValue)
        let confirmedWire = try XCTUnwrap(wireProps.first { $0[0] == .string("confirmed") }?[1])
        XCTAssertEqual(confirmedWire[MakerSuiteWireEncoder.SchemaSlot.type], .int(4))
        let levelWire = try XCTUnwrap(wireProps.first { $0[0] == .string("level") }?[1])
        XCTAssertEqual(levelWire[MakerSuiteWireEncoder.SchemaSlot.type], .int(3))
        XCTAssertNil(levelWire[MakerSuiteWireEncoder.SchemaSlot.enumValues])

        let openAIRaw = try JSONValue.parse("""
            {
              "model": "pg-gemini-4-neon",
              "messages": [
                {"role": "system", "content": "Keep additionalProperties: false"},
                {"role": "user", "content": "run"},
                {"role": "assistant", "tool_calls": [{"id": "call_1", "type": "function", "function": {"name": "exec", "arguments": "{\\"additionalProperties\\":false}"}}]},
                {"role": "tool", "tool_call_id": "call_1", "name": "exec", "content": "{\\"$schema\\":\\"keep-me\\"}"}
              ],
              "tools": [{"type": "function", "function": {"name": "exec", "description": "Execute", "strict": true, "parameters": \(dirtySchema)}}]
            }
            """)
        let openAICleaned = try APIConverters.openAIToGeminiRequest(openAIRaw, spec: spec)
        XCTAssertEqual(openAICleaned["contents"]?[1]?["parts"]?[0]?["functionCall"]?["args"]?["additionalProperties"], .bool(false))
        XCTAssertEqual(openAICleaned["contents"]?[2]?["parts"]?[0]?["functionResponse"]?["response"]?["$schema"], .string("keep-me"))
        XCTAssertEqual(openAICleaned["tools"]?[0]?["functionDeclarations"]?[0]?["parameters"], nativeParams)

        let uncleanedNative = try APIConverters.prepareNativeGeminiRequest(nativeRaw, spec: spec, cleanToolSchemas: false)
        XCTAssertEqual(uncleanedNative["tools"]?[1]?["functionDeclarations"]?[0]?["parametersJsonSchema"]?["additionalProperties"], .bool(false))
        let uncleanedOpenAI = try APIConverters.openAIToGeminiRequest(openAIRaw, spec: spec, cleanToolSchemas: false)
        XCTAssertEqual(uncleanedOpenAI["tools"]?[0]?["functionDeclarations"]?[0]?["parameters"]?["additionalProperties"], .bool(false))
    }

}
