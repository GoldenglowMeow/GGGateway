import Foundation
import XCTest
@testable import GGGateway

final class ToolSchemaParityTests: XCTestCase {
    private let model = "pg-gemini-3.8-flash"

    func testSharedToolSchemasAcrossClients() throws {
        let url = try XCTUnwrap(Bundle(for: Self.self).url(forResource: "tool-schemas", withExtension: "json"))
        let cases = try XCTUnwrap(JSONValue.parse(Data(contentsOf: url)).arrayValue)
        let spec = try XCTUnwrap(PlaygroundModelCatalog.resolve(model))
        for row in cases {
            var parameters: JSONValue = .object([
                "type": .string("object"), "properties": .object(["arg": try XCTUnwrap(row["schema"])])
            ])
            parameters["$defs"] = row["defs"]
            for kind in [APIProtocolKind.openAI, .gemini, .responses, .interactions] {
                for key in ["parameters", "parametersJsonSchema", "parameters_json_schema"] {
                    let label = "\(kind) \(key) \(row["name"]?.stringValue ?? "")"
                    var fn: JSONValue = .object(["name": .string("f"), "parameters": .object([:])])
                    fn[key] = parameters
                    var body: JSONValue = .object(["model": .string(model)])
                    let converted: JSONValue
                    switch kind {
                    case .openAI:
                        body["messages"] = .array([.object(["role": .string("user"), "content": .string("hi")])])
                        body["tools"] = .array([.object(["type": .string("function"), "function": fn])])
                        converted = try APIConverters.openAIToGeminiRequest(body, spec: spec)
                    case .gemini:
                        body["contents"] = .array([.object(["parts": .array([.object(["text": .string("hi")])])])])
                        body["tools"] = .array([.object(["functionDeclarations": .array([fn])])])
                        converted = try APIConverters.prepareNativeGeminiRequest(body, spec: spec)
                    default:
                        fn["type"] = .string("function")
                        body["tools"] = .array([fn])
                        body["input"] = .string("hi")
                        converted = try StatelessRequest(body, kind: kind).geminiRequest(spec: spec)
                    }
                    func encode() throws -> JSONValue {
                        .array(try MakerSuiteWireEncoder.encodeRequest(converted, upstreamModel: spec.upstreamModel))
                    }
                    if row["error"] != nil {
                        XCTAssertThrowsError(try encode(), label) { XCTAssertTrue($0 is MakerSuiteWireEncoder.EncodeError) }
                    } else {
                        let schema = try encode()[6]?[0]?[1]?[0]?[2]
                        XCTAssertEqual(schema?[6]?[0]?[1], row["wire"], label)
                    }
                }
            }
        }
    }

    func testToolFallbackDoesNotAffectResponseSchema() throws {
        let request = try JSONValue.parse(#"{"contents":[{"parts":[{"text":"hi"}]}],"generationConfig":{"responseMimeType":"application/json","responseSchema":{"type":"array","items":{}}}}"#)
        let spec = try XCTUnwrap(PlaygroundModelCatalog.resolve(model))
        let body = try APIConverters.prepareNativeGeminiRequest(request, spec: spec)
        let wire = try MakerSuiteWireEncoder.encodeRequest(body, upstreamModel: spec.upstreamModel)
        XCTAssertEqual(wire[3][8]?[5]?[0], .int(0))
    }
}
