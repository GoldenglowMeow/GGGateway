import Foundation
import XCTest
@testable import GGGateway

final class ProtocolFidelityTests: XCTestCase {
    private func encode(_ json: String, model: String = "pg-gemini-3.8-flash") throws -> JSONValue {
        let request = try JSONValue.parse(json)
        let spec = try XCTUnwrap(PlaygroundModelCatalog.resolve(model))
        let cache = ThoughtSignatureCache()
        let body = try request["contents"] == nil
            ? APIConverters.openAIToGeminiRequest(request, spec: spec, cache: cache)
            : APIConverters.prepareNativeGeminiRequest(request, spec: spec, cache: cache)
        return .array(try MakerSuiteWireEncoder.encodeRequest(body, upstreamModel: spec.upstreamModel))
    }

    func testNullBuiltinsAreAbsentAlongsideRealDeclarations() throws {
        for key in ["codeExecution", "code_execution", "googleMaps", "google_maps", "urlContext", "url_context", "googleSearch", "google_search"] {
            let wire = try encode(#"{"contents":[{"parts":[{"text":"q"}]}],"tools":[{"\#(key)":null,"functionDeclarations":[{"name":"f"}]}]}"#)
            XCTAssertEqual(wire[6]?.arrayValue?.count, 1, key)
            XCTAssertEqual(wire[6]?[0]?[1]?[0]?[0], .string("f"), key)
            XCTAssertNil(wire[13], key)
        }
        let enabled = try encode(#"{"contents":[{"parts":[{"text":"q"}]}],"tools":[{"codeExecution":{},"googleMaps":{},"urlContext":{},"googleSearch":{}}]}"#)
        XCTAssertEqual(enabled[6]?.arrayValue?.count, 4)
    }

    func testOnlyTransmittedUserTurnsResetTheToolFallback() throws {
        func history(_ tail: String) throws -> JSONValue {
            try encode(#"""
            {"contents":[{"parts":[{"text":"q"}]},
              {"role":"model","parts":[{"function_call":{"name":"f","id":"a"},"thought_signature":"AY89-foreign"}]},
              {"role":"user","parts":[{"functionResponse":{"name":"f","id":"a","response":{}}}]},\#(tail)]}
            """#)
        }
        for tail in [#"{"role":"user","parts":[{}]}"#, #"{"role":"user","parts":[{"thoughtSignature":" AY89-x"}]}"#] {
            let turns = try history(tail)[1]
            XCTAssertEqual(turns?.arrayValue?.count, 3)
            XCTAssertEqual(turns?[1]?[0]?[0]?[14], .string("context_engineering_is_the_way_to_go"))
        }
        let turns = try history(#"{"parts":[{"text":"next"}]}"#)[1]
        XCTAssertEqual(turns?[3]?[1], .string("user"))
        XCTAssertNil(turns?[1]?[0]?[0]?[14])
    }

    func testNestedAttachmentsMustBeInlineAndAudioIsPreserved() throws {
        let file = #"{"file_data":{"file_uri":"https://youtu.be/demo"}}"#
        let top = try encode(#"{"contents":[{"parts":[\#(file)]}]}"#)
        XCTAssertEqual(top[1]?[0]?[0]?[0]?[6]?[1], .string("https://youtu.be/demo"))
        XCTAssertThrowsError(try encode(#"{"contents":[{"parts":[{"function_response":{"name":"f","parts":[\#(file)]}}]}]}"#)) {
            XCTAssertTrue($0.localizedDescription.contains("inline_data"))
        }
        let audio = try encode(#"""
        {"messages":[{"role":"tool","name":"f","tool_call_id":"a","content":[
          {"type":"text","text":"ok"},{"type":"input_audio","input_audio":{"data":"eA==","format":"WAV"}}]}]}
        """#)
        XCTAssertEqual(audio[1]?[0]?[0]?[1]?[2], .array([.string("audio/wav"),.string("eA==")]))
    }

    func testUnsignedToolNumbersStayNumericAndExact() throws {
        let wire = try encode(#"""
        {"messages":[{"role":"user","content":"lookup"},
          {"role":"assistant","tool_calls":[{"id":"a","function":{"name":"f","arguments":"{\"id\":18446744073709551615}"}}]},
          {"role":"tool","tool_call_id":"a","content":"{\"id\":9223372036854775809}"}]}
        """#)
        let call = try XCTUnwrap(wire[1]?[1]?[0]?[0]?[10]?[1]?[0]?[0]?[1]?[1])
        let result = try XCTUnwrap(wire[1]?[2]?[0]?[0]?[11]?[1]?[0]?[0]?[1]?[1])
        XCTAssertEqual(call.encodedString(), "18446744073709551615")
        XCTAssertEqual(result.encodedString(), "9223372036854775809")
        XCTAssertNil(call.int64Value)
        XCTAssertNil(result.protoIntValue)
        let candidate = JSONValue.array([try XCTUnwrap(wire[1]?[1]), .int(1)])
        let frame = JSONValue.array([.array([candidate])])
        let decoder = WireStreamDecoder()
        let chunks = try decoder.feed(JSONValue.array([.array([frame])]).encodedData())
        try decoder.finish()
        XCTAssertEqual(chunks.first?.parts.first?.functionCall?.args["id"], call)

        let raw = #"{"id":18446744073709551615,"i":9007199254740993,"d":1.25,"s":"18446744073709551615","a":0,"b":1,"c":2,"pad":"\#(String(repeating: "x", count: 1024))"}"#
        let parsed = try JSONValue.parseGeneration(Data(raw.utf8))
        XCTAssertEqual(parsed["id"], .uint(.max))
        XCTAssertEqual(parsed["i"], .int(9_007_199_254_740_993))
        XCTAssertEqual(parsed["d"], .double(1.25))
        XCTAssertEqual(parsed["s"], .string("18446744073709551615"))
    }

    func testMultiTypeAndNullableConstraintsSurviveEncoding() throws {
        let wire = try encode(#"""
        {"contents":[{"parts":[{"text":"q"}]}],"generationConfig":{"responseMimeType":"application/json",
          "responseSchema":{"properties":{"a":{"type":["integer","string","null"]},
            "b":{"anyOf":[{"type":"integer"},{"type":"null"}],"minimum":5,"maximum":8,"description":"code"}}}}}
        """#)
        let properties = try XCTUnwrap(wire[3]?[8]?[6])
        XCTAssertEqual(properties[0]?[1]?[17]?.arrayValue?.compactMap { $0[0]?.intValue }, [3, 1])
        XCTAssertEqual(properties[0]?[1]?[3], .bool(true))
        XCTAssertEqual(properties[1]?[1]?[2], .string("code"))
        XCTAssertEqual(properties[1]?[1]?[10], .int(5))
        XCTAssertEqual(properties[1]?[1]?[11], .int(8))
    }

    func testCatalogNumericDefaultsAndZeroContinuationLimit() throws {
        var row = Array(repeating: JSONValue.null, count: 96)
        row[0] = .string("models/demo")
        row[7] = .array([.string("generateContent")])
        row[8] = .string("0")
        row[9] = .string("0.37")
        row[10] = .string("17")
        row[64] = .array([.int(1)])
        row[95] = .int(1)
        let data = Data(JSONValue.array([.array([.array(row)])]).encodedString().utf8)
        let model = try XCTUnwrap(PlaygroundCatalogModel.parseListModels(data).first)
        XCTAssertEqual(model.defaultTemperature, 0)
        XCTAssertEqual(model.defaultTopP, 0.37)
        XCTAssertEqual(model.defaultTopK, 17)
        XCTAssertFalse(model.isAvailable(to: .proTrial))
        XCTAssertFalse(model.isAvailable(to: .ultraTrial))
        let wire = try encode(#"{"messages":[{"role":"user","content":"q"}],"max_completion_tokens":0}"#, model: "pg-gemini-4-neon")
        XCTAssertEqual(wire[3]?[3], .int(0))
        XCTAssertNil(MakerSuiteOutputContinuation(totalLimit: 65536, defaultLimit: 65536, wire: try XCTUnwrap(wire.arrayValue)))
    }

    func testLegacyResultThoughtAndStringUsage() throws {
        let decoder = WireStreamDecoder()
        let data = Data(#"[[[[[[[[null,null,null,null,["lookup",[[]],"a"]],[null,null,null,null,null,null,null,null,null,null,["lookup",[[]],"b"],null,1]],"model"],1]],null,["5","3","8",null,[["1","5"]]]]]]"#.utf8)
        let chunks = try decoder.feed(data)
        try decoder.finish()
        let value = MakerSuiteWireDecoder.mergeChunks(chunks)
        let parts = try XCTUnwrap(value["candidates"]?[0]?["content"]?["parts"])
        XCTAssertEqual(parts[0]?["functionResponse"]?["id"], .string("a"))
        XCTAssertEqual(parts[1]?["thought"], .bool(true))
        XCTAssertEqual(value["usageMetadata"]?["totalTokenCount"], .int(8))
        XCTAssertEqual(value["usageMetadata"]?["promptTokensDetails"]?[0]?["tokenCount"], .int(5))
    }
}
