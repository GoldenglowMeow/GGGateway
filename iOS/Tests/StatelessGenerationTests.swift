import Foundation
import XCTest
@testable import GGGateway

final class StatelessGenerationTests: XCTestCase {
    private let model = "pg-gemini-3.8-flash"

    private func convert(_ body: JSONValue, kind: APIProtocolKind) throws -> JSONValue {
        let request = try StatelessRequest(body, kind: kind)
        let spec = try XCTUnwrap(PlaygroundModelCatalog.resolve(request.model))
        return try request.geminiRequest(spec: spec, cache: ThoughtSignatureCache())
    }

    private func writer(_ kind: APIProtocolKind, stream: Bool = true, limit: Int = 1_048_576,
                        cache: ThoughtSignatureCache = ThoughtSignatureCache(), search: Bool = false) throws -> StatelessResponse {
        var body: JSONValue = .object(["model": .string(model), "input": .string("hi"), "stream": .bool(stream)])
        if search { body["tools"] = .array([.object(["type": .string("google_search")])]) }
        let request = try StatelessRequest(body, kind: kind)
        let spec = try XCTUnwrap(PlaygroundModelCatalog.resolve(model))
        return StatelessResponse(request: request, spec: spec, cache: cache, limit: limit)
    }

    private func append(_ chunk: GeminiDecodedChunk, to out: StatelessResponse,
                        capture: inout ResponseCaptureBuffer) throws -> [StatelessResponse.Event] {
        capture.appendUpstreamChunk(chunk, forMerge: true)
        return try out.append(chunk, capturedBy: capture)
    }

    func testWireSearchAliasAndSparseUsageRoundTrip() throws {
        let url = try XCTUnwrap(Bundle(for: Self.self).url(forResource: "wire-search-response", withExtension: "json"))
        let decoder = WireStreamDecoder()
        let chunks = try decoder.feed(Data(contentsOf: url))
        try decoder.finish()
        XCTAssertEqual(chunks.first?.parts.first?.serverTool?["toolCall"]?["toolType"], .string("GOOGLE_SEARCH_WEB"))
        let native = MakerSuiteWireDecoder.mergeChunks(chunks)
        XCTAssertEqual(native["usageMetadata"]?["totalTokenCount"], .int(105))
        for kind in [APIProtocolKind.responses, .interactions] {
            let out = try writer(kind, stream: false)
            for chunk in chunks { _ = try out.append(chunk) }
            _ = try out.finish()
            let items = try XCTUnwrap(out.response?[kind == .responses ? "output" : "steps"])
            let usage = try XCTUnwrap(out.response?["usage"])
            XCTAssertEqual(usage["total_tokens"], .int(105))
            XCTAssertEqual(items[0]?["id"], .string("s1"))
            if kind == .responses {
                XCTAssertEqual(items[0]?["type"], .string("web_search_call"))
                XCTAssertEqual(items[0]?["action"]?["query"], .string("cats"))
            } else {
                XCTAssertEqual(items[0]?["type"], .string("google_search_call"))
                XCTAssertEqual(items[0]?["arguments"]?["queries"]?[0], .string("cats"))
                XCTAssertEqual(items[1]?["call_id"], .string("s1"))
                XCTAssertEqual(items[1]?["result"]?[0]?["title"], .string("result"))
                XCTAssertEqual(items[1]?["is_error"], .bool(false))
                XCTAssertEqual(usage["output_tokens_by_modality"], .array([
                    .object(["modality": .string("text"), "tokens": .int(2)]),
                    .object(["modality": .string("image"), "tokens": .int(3)])
                ]))
            }
            let history = try convert(.object(["model": .string(model), "input": items]), kind: kind)
            XCTAssertEqual(history["contents"]?[0]?["parts"]?[0]?["toolCall"]?["id"], .string("s1"))
        }
    }

    func testGeneratedImagesKeepTheirFormatInHistory() throws {
        for stream in [false, true] {
            for (mime, format) in [("image/jpeg", "jpeg"), ("image/JPG; quality=80", "jpeg"),
                                   ("image/webp", "webp"), ("image/png", "png")] {
                let out = try writer(.responses, stream: stream)
                var events = try out.append(.init(parts: [.init(inlineData: (mime, "AQID"))],
                                                  finishReason: "STOP", hasCandidate: true))
                events += try out.finish()
                let item = try XCTUnwrap(out.response?["output"]?[0])
                XCTAssertEqual(item["output_format"], .string(format))
                if stream {
                    XCTAssertEqual(events.first { $0.name == "response.output_item.done" }?.payload["item"], item)
                    XCTAssertEqual(events.last?.payload["response"]?["output"]?[0], item)
                }
                let history = try convert(.object(["model": .string(model), "input": .array([item, .string("next")])]),
                                          kind: .responses)
                let blob = try XCTUnwrap(history["contents"]?[0]?["parts"]?[0]?["inlineData"])
                XCTAssertEqual(blob["mimeType"], .string("image/" + format))
                XCTAssertEqual(blob["data"], .string("AQID"))
            }
        }
    }

    func testBuiltinResultsMatchByToolAndExplicitID() throws {
        func part(_ tool: String, result: Bool = false, id: String? = nil) -> GeminiPartDecoded {
            var entry: JSONValue = .object(["toolType": .string(tool)])
            entry["id"] = id.map(JSONValue.string)
            return GeminiPartDecoded(serverTool: .object([result ? "toolResponse" : "toolCall": entry]))
        }
        let parts = [
            part("GOOGLE_MAPS"), part("URL_CONTEXT"), part("URL_CONTEXT", result: true), part("GOOGLE_MAPS", result: true),
            part("GOOGLE_SEARCH_WEB", id: "a"), part("GOOGLE_SEARCH", id: "b"),
            part("GOOGLE_SEARCH", result: true, id: "b"), part("GOOGLE_SEARCH_WEB", result: true),
            part("URL_CONTEXT"), part("URL_CONTEXT"), part("URL_CONTEXT", result: true), part("URL_CONTEXT", result: true)
        ]
        for stream in [false, true] {
            let out = try writer(.interactions, stream: stream)
            var starts: [JSONValue] = []
            for part in parts {
                let events = try out.append(.init(parts: [part], hasCandidate: true))
                starts += events.filter { $0.name == "step.start" }.compactMap { $0.payload["step"] }
            }
            _ = try out.finish()
            let steps = stream ? starts : try XCTUnwrap(out.response?["steps"]?.arrayValue)
            guard steps.count == parts.count else { return XCTFail("Missing built-in steps") }
            for (call, result) in [(0, 3), (1, 2), (4, 7), (5, 6), (8, 10), (9, 11)] {
                let id = try XCTUnwrap(steps[call]["id"])
                XCTAssertEqual(steps[result]["call_id"], id)
            }
            XCTAssertNotEqual(steps[8]["id"], steps[9]["id"])
            XCTAssertEqual(steps[6]["call_id"], .string("b"))
        }
    }

    func testInteractionsBoundUnmatchedBuiltinIDsAndReleaseCompletedIDs() throws {
        let out = try writer(.interactions)
        func step(_ id: String, result: Bool = false) -> GeminiDecodedChunk {
            let tool: JSONValue = .object(["toolType": .string("GOOGLE_MAPS"), "id": .string(id)])
            let part = GeminiPartDecoded(serverTool: .object([result ? "toolResponse" : "toolCall": tool]))
            return GeminiDecodedChunk(parts: [part], hasCandidate: true)
        }
        let large = String(repeating: "a", count: 4 * 1024 * 1024)
        _ = try out.append(step(large))
        _ = try out.append(step(large, result: true))
        _ = try out.append(step("current"))
        XCTAssertThrowsError(try out.append(step(large))) { XCTAssertEqual(($0 as? HTTPRequestError)?.status, 502) }
    }

    func testStatelessAnnotationsUseOneBudgetInTextOrder() throws {
        let sources: [JSONValue] = (0..<8).map { .array([.array([.string("https://example.invalid/\($0)")])]) }
        let ids = JSONValue.array((0..<8).map { .int(Int64($0)) })
        let supports = [2, 0].flatMap { part in
            (0..<260).map { offset -> JSONValue in
                let segment: JSONValue = .array([.int(Int64(part)), .int(Int64(offset)), .int(Int64(offset + 1)), .string("x")])
                return .array([segment, ids])
            }
        }
        let metadata = try XCTUnwrap(GeminiGroundingMetadata(wire: .array([.null, .array(sources), .array(supports)])))
        let text = GeminiPartDecoded(text: String(repeating: "x", count: 260))
        let chunk = GeminiDecodedChunk(parts: [text, .init(functionCall: ("call", "lookup", .object([:]))), text],
                                       finishReason: "STOP", groundingMetadata: metadata, hasCandidate: true)
        for kind in [APIProtocolKind.responses, .interactions] {
            let out = try writer(kind)
            var events = try out.append(chunk)
            events += try out.finish()
            let notes: [JSONValue]
            if kind == .responses {
                let items = events.filter { $0.name == "response.output_item.done" }.compactMap { $0.payload["item"] }
                XCTAssertEqual(out.response?["output"], .array(items))
                notes = items.compactMap { $0["content"]?[0]?["annotations"] }
            } else {
                notes = events.compactMap { $0.payload["delta"]?["annotations"] }
            }
            XCTAssertEqual(notes.compactMap { $0.arrayValue?.count }, [2080, 2016])
        }
    }

    func testGroundingIsEmittedBeforeTheFirstTextItemCloses() throws {
        let metadata = try XCTUnwrap(GeminiGroundingMetadata(wire: JSONValue.parse(
            #"[null,[[["https://example.invalid","ref"]]],[[[0,0,3,"猫"],[0]]]]"#
        )))
        for kind in [APIProtocolKind.responses, .interactions] {
            for stream in [false, true] {
                for middle in [GeminiPartDecoded(inlineData: ("image/jpeg", "AQID")),
                               GeminiPartDecoded(functionCall: ("call", "lookup", .object([:])))] {
                    let out = try writer(kind, stream: stream)
                    var capture = ResponseCaptureBuffer(coalesceSignedTail: true)
                    let chunk = GeminiDecodedChunk(parts: [.init(text: "猫"), middle, .init(text: "tail")],
                                                   finishReason: "STOP", groundingMetadata: metadata, hasCandidate: true)
                    var events = try append(chunk, to: out, capture: &capture)
                    events += try out.finish(capturedBy: capture)
                    let items = try XCTUnwrap(out.response?[kind == .responses ? "output" : "steps"])
                    let note = try XCTUnwrap(items[0]?["content"]?[0]?["annotations"]?[0])
                    XCTAssertEqual(note["end_index"], kind == .responses ? .int(1) : .int(3))
                    guard stream else { continue }
                    let emitted = try XCTUnwrap(events.firstIndex {
                        $0.payload["annotation"] == note || $0.payload["delta"]?["annotations"]?[0] == note
                    })
                    let done = try XCTUnwrap(events.firstIndex { $0.name == "response.output_item.done" || $0.name == "step.stop" })
                    XCTAssertLessThan(emitted, done)
                    if kind == .responses { XCTAssertEqual(events[done].payload["item"], items[0]) }
                }
            }
        }
    }

    func testResponsesRetainLateCitationsForClosedMessages() throws {
        let metadata = try XCTUnwrap(GeminiGroundingMetadata(wire: JSONValue.parse(
            #"[null,[[["https://example.invalid","ref"]]],[[[0,0,3,"猫"],[0]],[[2,0,3,"犬"],[0]]]]"#
        )))
        let out = try writer(.responses, search: true)
        let first = try out.append(.init(parts: [.init(text: "猫"), .init(inlineData: ("image/png", "AQID"))],
                                         hasCandidate: true))
        let closed = try XCTUnwrap(first.first { $0.name == "response.output_item.done" }?.payload["item"])
        XCTAssertEqual(closed["content"]?[0]?["annotations"], .array([]))
        _ = try out.append(.init(parts: [.init(text: "犬")], hasCandidate: true))
        _ = try out.append(.init(finishReason: "STOP", groundingMetadata: metadata, hasCandidate: true))
        let events = try out.finish()
        let items = try XCTUnwrap(events.last?.payload["response"]?["output"]?.arrayValue)
        XCTAssertEqual(items.count, 3)
        XCTAssertEqual(items.first?["id"], closed["id"])
        XCTAssertEqual(items.dropFirst().first?["type"], .string("image_generation_call"))
        for item in [items.first, items.last] {
            let notes = try XCTUnwrap(item?["content"]?[0]?["annotations"]?.arrayValue)
            XCTAssertEqual(notes.count, 1)
            XCTAssertEqual(notes.first?["url"], .string("https://example.invalid"))
            XCTAssertEqual(notes.first?["end_index"], .int(1))
        }
        XCTAssertFalse(events.contains { $0.payload["output_index"] == .int(0) })
    }

    func testInteractionsUseEffectiveToolsForStreamedSources() throws {
        let metadata = try XCTUnwrap(GeminiGroundingMetadata(wire: JSONValue.parse(
            #"[null,[[["https://example.invalid","ref"]]],[[[0,0,1,"x"],[0]]]]"#
        )))
        for tool in ["url_context", "google_maps", "google_search"] {
            let body: JSONValue = .object(["model": .string(model), "stream": .bool(true), "input": .array([
                .object(["type": .string("system_input"), "added_tools": .array([.object(["type": .string(tool)])])]),
                .object(["type": .string("user_input"), "content": .string("go")])
            ])])
            let spec = try XCTUnwrap(PlaygroundModelCatalog.resolve(model))
            let request = try StatelessRequest(body, kind: .interactions)
            let out = StatelessResponse(request: request, spec: spec, cache: ThoughtSignatureCache())
            out.configureCitations(for: try convert(body, kind: .interactions))
            _ = try out.append(.init(parts: [.init(text: "x")], hasCandidate: true))
            _ = try out.append(.init(finishReason: "STOP", groundingMetadata: metadata, hasCandidate: true))
            let notes = try out.finish().compactMap { $0.payload["delta"]?["annotations"]?[0] }
            XCTAssertEqual(notes.first?["url"], .string("https://example.invalid"), tool)
        }
        XCTAssertFalse(APIConverters.hasGroundingTools(in: .object(["tools": .array([.object(["codeExecution": .object([:])])])])))
    }

    func testConfirmedBlockSurvivesOrdinaryStopAndUnspecifiedFeedback() throws {
        let blocked = GeminiPromptFeedback(blockReason: "SAFETY", blockReasonMessage: "blocked")
        let empty = GeminiPromptFeedback(blockReason: "BLOCK_REASON_UNSPECIFIED", blockReasonMessage: "")
        for feedback in [blocked, nil] {
            let chunks = [
                GeminiDecodedChunk(finishReason: "SAFETY", finishMessage: "blocked", promptFeedback: feedback, hasCandidate: true),
                GeminiDecodedChunk(finishReason: "STOP", promptFeedback: empty, hasCandidate: true)
            ]
            let native = MakerSuiteWireDecoder.mergeChunks(chunks)
            XCTAssertEqual(native["candidates"]?[0]?["finishReason"], .string("SAFETY"))
            XCTAssertEqual(native["candidates"]?[0]?["finishMessage"], .string("blocked"))
            XCTAssertEqual(native["promptFeedback"]?["blockReason"], feedback.map { .string($0.blockReason) })
            let chat = APIConverters.openAINonStreamResponse(from: native, requestedModel: model, upstreamModel: model)
            let stream = APIConverters.OpenAIStreamConverter(requestedModel: model, upstreamModel: model)
            for chunk in chunks { _ = stream.convert(chunk) }
            XCTAssertEqual(chat["choices"]?[0]?["finish_reason"], .string("content_filter"))
            XCTAssertEqual(stream.finish()?["choices"]?[0]?["finish_reason"], .string("content_filter"))
            for streamed in [false, true] {
                let out = try writer(.responses, stream: streamed)
                let interaction = try writer(.interactions, stream: streamed)
                for chunk in chunks {
                    _ = try out.append(chunk)
                    _ = try interaction.append(chunk)
                }
                let events = try out.finish()
                if streamed { XCTAssertEqual(events.last?.name, "response.incomplete") }
                XCTAssertEqual(out.response?["incomplete_details"]?["reason"], .string("content_filter"))
                XCTAssertThrowsError(try interaction.finish()) { XCTAssertTrue($0 is StatelessResponse.InteractionError) }
            }
        }
    }

    func testSharedRequests() throws {
        let url = try XCTUnwrap(Bundle(for: Self.self).url(forResource: "stateless-requests", withExtension: "json"))
        let cases = try XCTUnwrap(JSONValue.parse(Data(contentsOf: url)).arrayValue)
        for row in cases {
            let label = try XCTUnwrap(row["name"]?.stringValue)
            let kind: APIProtocolKind = row["protocol"] == .string("responses") ? .responses : .interactions
            let raw = try XCTUnwrap(row["body"])
            if row["error"] == .int(400) {
                XCTAssertThrowsError(try convert(raw, kind: kind), label) { error in
                    XCTAssertTrue(error is APIConverters.ConversionError, label)
                }
                continue
            }
            let converted = try convert(raw, kind: kind)
            let parts = try XCTUnwrap(converted["contents"]?.arrayValue).flatMap { $0["parts"]?.arrayValue ?? [] }
            if let texts = row["texts"] { XCTAssertEqual(.array(parts.compactMap { $0["text"] }), texts, label) }
            if let system = row["system"] { XCTAssertEqual(converted["systemInstruction"]?["parts"]?[0]?["text"], system, label) }
            if let search = row["search"]?.intValue {
                XCTAssertEqual(converted["tools"]?.arrayValue?.filter { $0["googleSearch"] != nil }.count ?? 0, search, label)
            }
            if let calls = row["calls"] {
                XCTAssertEqual(.array(parts.compactMap { $0["functionCall"]?["name"] }), calls, label)
            }
            if let results = row["results"] {
                XCTAssertEqual(.array(parts.compactMap { $0["functionResponse"]?["name"] }), results, label)
            }
            if let images = row["images"]?.intValue {
                XCTAssertEqual(parts.filter { $0["inlineData"]?["mimeType"]?.stringValue?.hasPrefix("image/") == true }.count, images, label)
            }
            let spec = try XCTUnwrap(PlaygroundModelCatalog.resolve(raw["model"]?.stringValue ?? ""))
            let wire = try MakerSuiteWireEncoder.encodeRequest(converted, upstreamModel: spec.upstreamModel)
            if let expected = row["turns"] { XCTAssertEqual(wire[1], expected, label) }
            if let expected = row["stops"] { XCTAssertEqual(wire[3][1], expected, label) }
            if let expected = row["thinking"] { XCTAssertEqual(wire[3][16], expected, label) }
            if let expected = row["responseMimeType"] { XCTAssertEqual(wire[3][7], expected, label) }
            if let expected = row["responseSchema"] { XCTAssertEqual(wire[3][8], expected, label) }
            if let expected = row["functionResponse"] { XCTAssertEqual(wire[1][2]?[0]?[0]?[11], expected, label) }
            if let expected = row["tools"] {
                let slots = [0: "codeExecution", 3: "googleSearch", 7: "urlContext", 10: "googleMaps"]
                var names: [JSONValue] = []
                for item in JSONValue.array(wire)[6]?.arrayValue ?? [] {
                    for (slot, name) in slots where item[slot]?.isNull == false { names.append(.string(name)) }
                    names += item[1]?.arrayValue?.compactMap { $0[0] } ?? []
                }
                XCTAssertEqual(.array(names), expected, label)
            }
            for (index, expected) in (row["layers"]?.arrayValue ?? []).enumerated() {
                let part = wire[1][0]?[0]?[index]
                XCTAssertEqual(part?[44 + index]?[2], expected, label)
            }
            if let proof = row["textSignature"] { XCTAssertEqual(wire[1][1]?[0]?[0]?[14], proof, label) }
        }
    }

    func testRoutingAndProtocolErrors() {
        XCTAssertEqual(ClientConnection.protocols, [.openAI, .gemini, .responses, .interactions])
        for (path, kind) in [("/v1/responses", APIProtocolKind.responses), ("/v1/interactions", .interactions),
                             ("/v1beta/interactions", .interactions)] {
            XCTAssertTrue(GatewayRoutePath.usesBodyModel(path))
            XCTAssertEqual(ClientAPIError.inferredProtocolKind(path: path), kind)
            XCTAssertTrue(ClientConnection.protocols.contains(kind))
            XCTAssertEqual(GatewayRoutePath.canonical("/prefix/" + path + "/", compatible: true), path)
            XCTAssertEqual(GatewayRoutePath.canonical("/prefix" + path, compatible: false), "/prefix" + path)
            XCTAssertFalse(GatewayRoutePath.usesBodyModel(path + "/id"))
            XCTAssertEqual(ClientAPIError.inferredProtocolKind(path: path + "/id"), kind)
            let missing = ClientAPIError.response(kind: kind, status: 404, message: "Unsupported route")
            XCTAssertEqual(missing["error"]?["code"], kind == .interactions ? .string("not_found") : .null)
        }
        let responses = ClientAPIError.response(kind: .responses, status: 400, message: "x")
        let interactions = ClientAPIError.response(kind: .interactions, status: 400, message: "x")
        XCTAssertEqual(responses["error"]?["type"], .string("invalid_request_error"))
        XCTAssertEqual(interactions["error"], .object(["code": .string("invalid_request"), "message": .string("x")]))
        for (status, code) in [(401, "authentication"), (403, "permission_denied"), (404, "not_found"),
                               (413, "request_entity_too_large"), (429, "rate_limit_exceeded"), (500, "api_error"),
                               (502, "bad_gateway"), (503, "service_unavailable"), (504, "deadline_exceeded")] {
            XCTAssertEqual(ClientAPIError.response(kind: .interactions, status: status, message: "x")["error"]?["code"], .string(code))
        }
    }

    func testStatelessValidationPrecedesModelLookup() throws {
        var body: JSONValue = .object(["input": .string("Hi"), "model": .string(model), "store": .bool(true)])
        XCTAssertThrowsError(try StatelessRequest(body, kind: .interactions)) { error in
            let payload = ClientAPIError.response(kind: .interactions, status: 400, message: error.localizedDescription)
            XCTAssertEqual(payload["error"]?["code"], .string("invalid_request"))
            XCTAssertTrue(payload["error"]?["message"]?.stringValue?.contains("store") == true)
        }
        body["store"] = .bool(false)
        XCTAssertThrowsError(try StatelessRequest(body, kind: .interactions, apiRevision: "2026-05-07"))
        XCTAssertNoThrow(try StatelessRequest(body, kind: .interactions, apiRevision: "2026-07-14"))
        XCTAssertNoThrow(try StatelessRequest(body, kind: .responses, apiRevision: "2026-05-07"))
    }

    func testSettingsAndTypedToolReplay() throws {
        let body = try JSONValue.parse(#"""
        {"model":"models/pg-gemini-3.8-flash","input":[
          {"role":"developer","content":[{"type":"input_text","text":"developer"}]},
          {"role":"user","content":"start"},
          {"type":"function_call","call_id":"c","name":"read","arguments":"{\"n\":9007199254740993}","extra_content":{"google":{"thought_signature":"sig"}}},
          {"type":"function_call_output","call_id":"c","output":[{"type":"input_text","text":"ok"},{"type":"input_image","image_url":"data:image/png;base64,QQ=="}]},
          {"role":"user","content":"next"}],
         "tools":[{"type":"function","name":"read","parameters":{"type":"object","additionalProperties":false}}],
         "tool_choice":{"type":"function","name":"read"},"max_output_tokens":400,
         "reasoning":{"effort":"high","summary":"none"},"text":{"format":{"type":"json_schema","name":"r","schema":{"type":"object","title":"drop"}}}}
        """#)
        let parsed = try convert(body, kind: .responses)
        XCTAssertEqual(parsed["systemInstruction"]?["parts"]?[0]?["text"], .string("developer"))
        XCTAssertEqual(parsed["contents"]?[1]?["parts"]?[0]?["thoughtSignature"], .string("sig"))
        XCTAssertEqual(parsed["contents"]?[1]?["parts"]?[0]?["functionCall"]?["args"]?["n"], .int(9_007_199_254_740_993))
        XCTAssertEqual(parsed["contents"]?[2]?["parts"]?[0]?["functionResponse"]?["parts"]?[0]?["inlineData"]?["data"], .string("QQ=="))
        XCTAssertEqual(parsed["contents"]?[3]?["parts"]?[0]?["text"], .string("next"))
        XCTAssertEqual(parsed["generationConfig"]?["responseMimeType"], .string("application/json"))
        XCTAssertNil(parsed["generationConfig"]?["responseSchema"]?["title"])
        XCTAssertEqual(parsed["generationConfig"]?["maxOutputTokens"], .int(400))
        XCTAssertEqual(parsed["generationConfig"]?["thinkingConfig"]?["includeThoughts"], .bool(false))
        XCTAssertEqual(parsed["toolConfig"]?["functionCallingConfig"]?["allowedFunctionNames"], .array([.string("read")]))
        XCTAssertNil(parsed["tools"]?[0]?["functionDeclarations"]?[0]?["parameters"]?["additionalProperties"])
    }

    func testInteractionConfigAndMultimodalReplay() throws {
        let parsed = try convert(JSONValue.parse(#"""
        {"model":"pg-gemini-3.8-flash","input":[
          {"role":"user","content":[{"type":"audio","data":"AQID","mime_type":"audio/wav"},{"type":"document","data":"AQID","mime_type":"application/pdf"}]},
          {"type":"thought","signature":"first"},{"type":"function_call","name":"f","arguments":{},"id":"a"},
          {"type":"function_call","name":"f","arguments":{},"id":"b"},
          {"type":"function_result","call_id":"b","result":"{}"},{"type":"function_result","call_id":"a","result":"{}"}],
         "generation_config":{"max_output_tokens":100,"thinking_summaries":"none","tool_choice":{"allowed_tools":{"mode":"any","tools":["f"]}}},
         "response_format":{"type":"text","mime_type":"application/json","schema":{"type":"object"}}}
        """#), kind: .interactions)
        XCTAssertEqual(parsed["contents"]?[0]?["parts"]?[0]?["inlineData"]?["mimeType"], .string("audio/wav"))
        XCTAssertEqual(parsed["contents"]?[1]?["parts"]?[0]?["thoughtSignature"], .string("first"))
        XCTAssertEqual(parsed["contents"]?[1]?["parts"]?.arrayValue?.count, 2)
        XCTAssertEqual(parsed["contents"]?[2]?["parts"]?[0]?["functionResponse"]?["id"], .string("b"))
        XCTAssertEqual(parsed["generationConfig"]?["maxOutputTokens"], .int(100))
        XCTAssertEqual(parsed["generationConfig"]?["responseMimeType"], .string("application/json"))
        XCTAssertEqual(parsed["generationConfig"]?["thinkingConfig"]?["includeThoughts"], .bool(false))
        XCTAssertEqual(parsed["toolConfig"]?["functionCallingConfig"]?["mode"], .string("ANY"))
    }

    func testResponsesEventsAndLateUsage() throws {
        let out = try writer(.responses)
        var events = try out.append(.init(parts: [.init(text: "why", thought: true), .init(text: "你")], hasCandidate: true))
        events += try out.append(.init(parts: [.init(text: "好")], finishReason: "STOP", hasCandidate: true))
        events += try out.append(.init(usageMetadata: .init(promptTokenCount: 6, candidatesTokenCount: 3, thoughtsTokenCount: 1,
                                                            toolUsePromptTokenCount: 2, cachedContentTokenCount: 4)))
        events += try out.finish()
        XCTAssertEqual(events.map(\.name), [
            "response.created", "response.in_progress", "response.output_item.added", "response.reasoning_summary_part.added",
            "response.reasoning_summary_text.delta", "response.reasoning_summary_text.done", "response.reasoning_summary_part.done",
            "response.output_item.done", "response.output_item.added", "response.content_part.added", "response.output_text.delta",
            "response.output_text.delta", "response.output_text.done", "response.content_part.done", "response.output_item.done", "response.completed"
        ])
        for (n, event) in events.enumerated() {
            XCTAssertEqual(event.payload["sequence_number"]?.intValue, n)
            XCTAssertEqual(event.payload["type"], .string(event.name))
            XCTAssertTrue(event.frame.hasPrefix("event: \(event.name)\ndata: {"))
        }
        let full = try XCTUnwrap(events.last?.payload["response"])
        XCTAssertEqual(full["id"], events.first?.payload["response"]?["id"])
        XCTAssertEqual(full["output"]?[1]?["id"], events[10].payload["item_id"])
        XCTAssertEqual(full["output"]?[1]?["content"]?[0]?["text"], .string("你好"))
        XCTAssertEqual(full["output"]?[1], events[14].payload["item"])
        XCTAssertEqual(full["usage"]?["input_tokens"], .int(8))
        XCTAssertEqual(full["usage"]?["output_tokens"], .int(4))
        XCTAssertEqual(full["usage"]?["total_tokens"], .int(12))
        XCTAssertEqual(full["usage"]?["input_tokens_details"]?["cached_tokens"], .int(4))
        XCTAssertTrue(try out.finish().isEmpty)
    }

    func testParallelCallsRoundTripToFreshRequest() throws {
        for kind in [APIProtocolKind.responses, .interactions] {
            for stream in [false, true] {
                let staged = ThoughtSignatureCache()
                let out = try writer(kind, stream: stream, cache: staged)
                let chunk = GeminiDecodedChunk(parts: [
                    .init(thoughtSignature: "sig", functionCall: (nil, "f", .object(["n": .int(4)]))),
                    .init(functionCall: ("call_2", "g", .object([:])))
                ], finishReason: "STOP", hasCandidate: true)
                var capture = ResponseCaptureBuffer(coalesceSignedTail: true)
                var events = try append(chunk, to: out, capture: &capture)
                events += try out.finish(capturedBy: capture)
                let result = try XCTUnwrap(out.response)
                let items = try XCTUnwrap(result[kind == .responses ? "output" : "steps"]?.arrayValue)
                let calls = items.filter { $0["type"] == .string("function_call") }
                XCTAssertEqual(calls.count, 2)
                let ids = try calls.map { try XCTUnwrap(($0["call_id"] ?? $0["id"])?.stringValue) }
                XCTAssertNotEqual(ids[0], ids[1])
                XCTAssertEqual(staged.get(upstreamModel: "gemini-3.8-flash", toolCallID: ids[0]), "sig")
                if stream {
                    if kind == .responses {
                        XCTAssertEqual(events.filter { $0.name == "response.function_call_arguments.done" }.count, 2)
                    } else {
                        XCTAssertEqual(events.last?.name, "interaction.completed")
                        XCTAssertNil(events.last?.payload["interaction"]?["steps"])
                        XCTAssertEqual(events.last?.payload["interaction"]?["status"], .string("requires_action"))
                        XCTAssertEqual(events.filter { $0.name == "step.start" }.count, 3)
                        XCTAssertEqual(events.filter { $0.name == "step.stop" }.count, 3)
                    }
                } else { XCTAssertTrue(events.isEmpty) }
                let results = ids.map { id in
                    JSONValue.object(["type": .string(kind == .responses ? "function_call_output" : "function_result"),
                                      "call_id": .string(id), kind == .responses ? "output" : "result": .string("ok")])
                }
                let history: JSONValue = .array([.string("start")] + items + results)
                let request = try convert(.object(["model": .string(model), "input": history]), kind: kind)
                XCTAssertEqual(request["contents"]?[1]?["parts"]?[0]?["thoughtSignature"], .string("sig"))
                XCTAssertEqual(request["contents"]?[2]?["parts"]?[1]?["functionResponse"]?["name"], .string("g"))
            }
        }
    }

    func testInteractionDeltasAndUsage() throws {
        let out = try writer(.interactions)
        var events = try out.append(.init(parts: [.init(text: "Reason", thought: true, thoughtSignature: "signature"),
                                                   .init(text: "Answer"), .init(inlineData: ("image/png", "AQID"))],
                                          finishReason: "STOP", usageMetadata: .init(promptTokenCount: 8, candidatesTokenCount: 3,
                                                                                     thoughtsTokenCount: 2), hasCandidate: true))
        events += try out.finish()
        let deltas = events.filter { $0.name == "step.delta" }.compactMap { $0.payload["delta"] }
        XCTAssertEqual(deltas.map { $0["type"]?.stringValue }, ["thought_summary", "thought_signature", "text", "image"])
        XCTAssertEqual(deltas.first?["content"]?["text"], .string("Reason"))
        XCTAssertEqual(deltas.last?["data"], .string("AQID"))
        XCTAssertEqual(events.last?.payload["interaction"]?["usage"]?["total_thought_tokens"], .int(2))
        XCTAssertEqual(events.last?.payload["interaction"]?["usage"]?["total_output_tokens"], .int(3))
        XCTAssertEqual(events.last?.payload["interaction"]?["id"], events.first?.payload["interaction"]?["id"])
        XCTAssertEqual(StatelessResponse.interactionDone, "event: done\ndata: [DONE]\n\n")
    }

    func testInteractionStreamsArgumentsOnlyWhenRequested() throws {
        let args: JSONValue = .object(["key": .string("value")])
        let url = try XCTUnwrap(Bundle(for: Self.self).url(forResource: "interaction-arguments", withExtension: "json"))
        let cases = try XCTUnwrap(JSONValue.parse(Data(contentsOf: url)).arrayValue)
        for row in cases {
            let label = try XCTUnwrap(row["name"]?.stringValue)
            let steps = try XCTUnwrap(row["steps"]?.arrayValue).compactMap(\.stringValue)
            let enabled = steps.contains("step.delta")
            var body = try XCTUnwrap(row["request"]?.objectValue)
            body["model"] = .string(model)
            body["input"] = .string("hi")
            body["stream"] = .bool(true)
            let request = try StatelessRequest(.object(body), kind: .interactions)
            let out = StatelessResponse(request: request, spec: try XCTUnwrap(PlaygroundModelCatalog.resolve(model)),
                                        cache: ThoughtSignatureCache())
            var capture = ResponseCaptureBuffer(coalesceSignedTail: true)
            let chunk = GeminiDecodedChunk(parts: [.init(functionCall: ("call_1", "f", args))], hasCandidate: true)
            let events = try append(chunk, to: out, capture: &capture)
            XCTAssertEqual(events.map(\.name).filter { $0.hasPrefix("step.") }, steps, label)
            let start = try XCTUnwrap(events.first { $0.name == "step.start" }?.payload["step"])
            let deltas = events.filter { $0.payload["delta"]?["type"] == .string("arguments_delta") }
            XCTAssertEqual(start["arguments"], enabled ? .object([:]) : args)
            XCTAssertEqual(deltas.count, enabled ? 1 : 0)
            if enabled { XCTAssertEqual(deltas.first?.payload["delta"]?["arguments"], .string(args.encodedString())) }
            _ = try out.finish(capturedBy: capture)
            XCTAssertEqual(out.response?["steps"]?[0]?["arguments"], args)
        }
    }

    func testGroundingUsesProtocolSpecificOffsets() throws {
        let metadata = try XCTUnwrap(GeminiGroundingMetadata(wire: JSONValue.parse(
            #"[null,[[["https://example.com","site"]]],[[[0,3,7,"🙂"],[0]]]]"#
        )))
        for kind in [APIProtocolKind.responses, .interactions] {
            let out = try writer(kind, search: true)
            var capture = ResponseCaptureBuffer(coalesceSignedTail: true)
            _ = try append(.init(parts: [.init(text: "你🙂")], hasCandidate: true), to: out, capture: &capture)
            _ = try append(.init(finishReason: "STOP", groundingMetadata: metadata, hasCandidate: true), to: out, capture: &capture)
            let events = try out.finish(capturedBy: capture)
            let response = try XCTUnwrap(out.response)
            let first = response[kind == .responses ? "output" : "steps"]?[0]?["content"]?[0]
            let citation = try XCTUnwrap(first?["annotations"]?[0])
            XCTAssertEqual(citation["type"], .string("url_citation"))
            XCTAssertEqual(citation["url"], .string("https://example.com"))
            XCTAssertEqual(citation["start_index"], kind == .responses ? .int(1) : .int(3))
            XCTAssertEqual(citation["end_index"], kind == .responses ? .int(2) : .int(7))
            XCTAssertTrue(events.contains {
                $0.payload["annotation"] == citation || $0.payload["delta"]?["annotations"]?[0] == citation
            })
        }
    }

    func testMalformedToolArgumentsAreRecoveredWithoutLosingTheirCalls() throws {
        let request = try StatelessRequest(.object(["model": .string(model), "input": .array([
            .object(["type": .string("function_call"), "call_id": .string("a"), "name": .string("read"),
                     "arguments": .string(#"{"v":4"#)]),
            .object(["type": .string("function_call"), "call_id": .string("b"), "name": .string("read"),
                     "arguments": .string("invalid")])
        ])]), kind: .responses)
        var counts: [Int] = []
        let body = try request.geminiRequest(spec: XCTUnwrap(PlaygroundModelCatalog.resolve(model)), cache: ThoughtSignatureCache()) {
            counts = [$0, $1]
        }
        XCTAssertEqual(counts, [1, 1])
        XCTAssertEqual(body["contents"]?[0]?["parts"]?[0]?["functionCall"]?["args"]?["v"], .int(4))
        XCTAssertEqual(body["contents"]?[0]?["parts"]?[1]?["functionCall"]?["args"], .object([:]))
    }

    func testInteractionStreamReleasesEmittedDataWhenCaptureIsOff() throws {
        let request = try StatelessRequest(.object(["model": .string(model), "input": .string("hi"), "stream": .bool(true)]),
                                           kind: .interactions)
        let out = StatelessResponse(request: request, spec: try XCTUnwrap(PlaygroundModelCatalog.resolve(model)),
                                    cache: ThoughtSignatureCache())
        let events = try out.append(.init(parts: [.init(inlineData: ("audio/L16;rate=24000;channels=1", "AQID"))],
                                          finishReason: "STOP", hasCandidate: true))
        let audio = try XCTUnwrap(events.first { $0.name == "step.delta" }?.payload["delta"])
        XCTAssertEqual(audio["data"], .string("AQID"))
        XCTAssertEqual(audio["sample_rate"], .int(24_000))
        let text = String(repeating: "text", count: 100_000)
        _ = try out.append(.init(parts: [.init(text: text)], hasCandidate: true))
        let followup = try out.append(.init(parts: [.init(text: "tail"), .init(functionCall: ("call_1", "f", .object(["v": .string(text)])))],
                                            finishReason: "STOP", hasCandidate: true))
        XCTAssertEqual(followup.first?.payload["delta"]?["text"], .string("tail"))
        XCTAssertEqual(followup.first?.payload["index"], .int(1))
        XCTAssertTrue(out.merger.parts.isEmpty)
        _ = try out.finish()
        XCTAssertEqual(out.status, "requires_action")
        XCTAssertNil(out.response?["steps"])
    }

    func testInteractionCaptureLimitNeverTerminatesTheStream() throws {
        let out = try writer(.interactions, limit: 64)
        var capture = ResponseCaptureBuffer(maxBytes: 4 * 1_024, coalesceSignedTail: true)
        let first = try append(.init(parts: [.init(text: "a", thought: true), .init(text: "b")], hasCandidate: true),
                               to: out, capture: &capture)
        XCTAssertFalse(out.previewWasTruncated)
        XCTAssertEqual(first.last?.payload["index"], .int(1))
        let large = String(repeating: "🙂", count: 500)
        let next = try append(.init(parts: [.init(text: large), .init(functionCall: ("c", "read", .object([:])))],
                                    hasCandidate: true), to: out, capture: &capture)
        XCTAssertTrue(capture.mergeWasTruncated)
        XCTAssertTrue(out.previewWasTruncated)
        XCTAssertEqual(next.first?.payload["delta"]?["text"], .string(large))
        XCTAssertEqual(next.first?.payload["index"], .int(1))
        XCTAssertEqual(next.last?.payload["index"], .int(2))
        let final = try append(.init(parts: [.init(text: "tail")], finishReason: "STOP", hasCandidate: true),
                               to: out, capture: &capture)
        XCTAssertEqual(final.last?.payload["index"], .int(3))
        XCTAssertEqual(final.last?.payload["delta"]?["text"], .string("tail"))
        _ = try append(.init(usageMetadata: .init(promptTokenCount: 6, candidatesTokenCount: 8)), to: out, capture: &capture)
        let terminal = try out.finish(capturedBy: capture)
        XCTAssertEqual(terminal.last?.name, "interaction.completed")
        XCTAssertEqual(terminal.last?.payload["interaction"]?["status"], .string("requires_action"))
        XCTAssertEqual(terminal.last?.payload["interaction"]?["usage"]?["total_tokens"], .int(14))
        XCTAssertTrue(out.merger.parts.isEmpty)
        XCTAssertNil(out.response?["steps"])
        let preview = capture.describe(out.response, truncated: out.previewWasTruncated)
        XCTAssertTrue(preview.hasSuffix(CaptureText.truncationNotice))
        XCTAssertTrue(preview.contains("requires_action"))
        XCTAssertLessThanOrEqual(preview.utf8.count, 1_024)
    }

    func testInteractionCaptureBorrowsMergedTextAndBoundsClientSteps() throws {
        let out = try writer(.interactions)
        var capture = ResponseCaptureBuffer(maxBytes: 4 * 1_024, coalesceSignedTail: true)
        for text in ["segment ", "two"] {
            _ = try append(.init(parts: [.init(text: text)], hasCandidate: true), to: out, capture: &capture)
        }
        let terminal = try out.finish(capturedBy: capture)
        XCTAssertNil(terminal.last?.payload["interaction"]?["steps"])
        XCTAssertTrue(out.merger.parts.isEmpty)
        XCTAssertEqual(out.response?["steps"]?[0]?["content"]?[0]?["text"], .string("segment two"))
        XCTAssertFalse(out.previewWasTruncated)

        let expanded = try writer(.interactions)
        var small = ResponseCaptureBuffer(maxBytes: 4 * 100, coalesceSignedTail: true)
        let calls = [GeminiPartDecoded(functionCall: ("a", "f", .object([:]))),
                     GeminiPartDecoded(functionCall: ("b", "g", .object([:])))]
        _ = try append(.init(parts: calls, hasCandidate: true), to: expanded, capture: &small)
        XCTAssertFalse(small.mergeWasTruncated)
        XCTAssertTrue(expanded.previewWasTruncated)
        _ = try expanded.finish(capturedBy: small)
        XCTAssertEqual(expanded.status, "requires_action")
        XCTAssertNil(expanded.response?["steps"])
    }

    func testIncompleteBlockedEmptyAndFailedStreams() throws {
        for kind in [APIProtocolKind.responses, .interactions] {
            let empty = try writer(kind)
            XCTAssertThrowsError(try empty.finish())
            let bounded = try writer(kind, stream: kind == .responses, limit: 64)
            XCTAssertThrowsError(try bounded.append(.init(parts: [.init(text: String(repeating: "a", count: 100))], hasCandidate: true)))
            let blocked = try writer(kind)
            _ = try blocked.append(.init(promptFeedback: .init(blockReason: "SAFETY", blockReasonMessage: "blocked")))
            if kind == .interactions {
                XCTAssertThrowsError(try blocked.finish()) { error in
                    XCTAssertEqual((error as? StatelessResponse.InteractionError)?.status, 400)
                    XCTAssertEqual((error as? StatelessResponse.InteractionError)?.code, "safety")
                }
                let malformed = try writer(kind)
                _ = try malformed.append(.init(finishReason: "MALFORMED_FUNCTION_CALL", hasCandidate: true))
                XCTAssertThrowsError(try malformed.finish()) { error in
                    XCTAssertEqual((error as? StatelessResponse.InteractionError)?.status, 502)
                    XCTAssertEqual((error as? StatelessResponse.InteractionError)?.code, "malformed_function_call")
                }
            } else {
                _ = try blocked.finish()
                XCTAssertEqual(blocked.status, "incomplete")
            }
            let length = try writer(kind)
            _ = try length.append(.init(parts: [.init(text: "short")], finishReason: "MAX_TOKENS", hasCandidate: true))
            let events = try length.finish()
            XCTAssertEqual(length.status, "incomplete")
            if kind == .responses {
                XCTAssertEqual(events.last?.name, "response.incomplete")
                XCTAssertEqual(length.response?["incomplete_details"]?["reason"], .string("max_output_tokens"))
                XCTAssertEqual(blocked.response?["incomplete_details"]?["reason"], .string("content_filter"))
            }
            let failure = try writer(kind)
            _ = try failure.append(.init(parts: [.init(text: "partial")], hasCandidate: true))
            let frames = failure.failureFrames(ClientAPIError.response(kind: kind, status: 502, message: "aborted").encodedString())
            XCTAssertTrue(frames.contains { $0.hasPrefix(kind == .responses ? "event: response.failed" : "event: error") })
            XCTAssertFalse(frames.contains { $0.contains(".completed") })
        }
    }

    func testErrorAfterKeepaliveAndAbnormalFinish() throws {
        let response = try writer(.responses)
        let frames = response.failureFrames(ClientAPIError.response(kind: .responses, status: 429, message: "wait").encodedString())
        XCTAssertEqual(frames.map { String($0.prefix(while: { $0 != "\n" })) },
                       ["event: response.created", "event: response.in_progress", "event: response.failed"])
        for stream in [false, true] {
            let interaction = try writer(.interactions, stream: stream)
            _ = try interaction.append(.init(parts: [.init(text: "partial")], finishReason: "OTHER", hasCandidate: true))
            XCTAssertThrowsError(try interaction.finish()) { error in
                XCTAssertEqual((error as? StatelessResponse.InteractionError)?.status, 502)
                XCTAssertEqual((error as? StatelessResponse.InteractionError)?.code, "api_error")
            }
        }
    }

    func testInterruptedStreamClosesPartialItemBeforeFailure() throws {
        let out = try writer(.responses)
        let text = String(repeating: "分片🙂\n", count: 1_024)
        let sent = try out.append(.init(parts: [.init(text: text)], hasCandidate: true))
        let failure = ClientAPIError.response(kind: .responses, status: 502, message: "aborted").encodedString()
        let frames = out.failureFrames(failure)
        let names = ["response.output_text.done", "response.content_part.done", "response.output_item.done", "response.failed"]
        var payloads: [JSONValue] = []
        for (index, frame) in frames.enumerated() {
            guard names.indices.contains(index) else { return XCTFail("Unexpected extra frame") }
            let prefix = "event: \(names[index])\ndata: "
            XCTAssertTrue(frame.hasPrefix(prefix))
            let payload = try JSONValue.parse(String(frame.dropFirst(prefix.count)))
            XCTAssertEqual(payload["sequence_number"]?.intValue, sent.count + index)
            XCTAssertEqual(payload["type"], .string(names[index]))
            payloads.append(payload)
        }
        guard payloads.count == names.count else { return XCTFail("Missing closing events") }
        XCTAssertEqual(payloads[0]["text"], .string(text))
        XCTAssertEqual(payloads[1]["part"]?["text"], .string(text))
        XCTAssertEqual(payloads[2]["item"]?["status"], .string("incomplete"))
        XCTAssertEqual(payloads[2]["item"]?["content"]?[0], payloads[1]["part"])
        XCTAssertEqual(payloads[3]["response"]?["output"]?[0], payloads[2]["item"])
        XCTAssertEqual(payloads[3]["response"]?["id"], sent.first?.payload["response"]?["id"])
        XCTAssertEqual(payloads[3]["response"]?["status"], .string("failed"))

        let interaction = try writer(.interactions)
        _ = try interaction.append(.init(parts: [.init(text: "partial")], hasCandidate: true))
        let ending = Array(interaction.failureFrames(failure))
        XCTAssertEqual(ending.count, 2)
        XCTAssertTrue(ending.first?.hasPrefix("event: error\n") == true)
        XCTAssertEqual(ending.last, StatelessResponse.interactionDone)
    }

    func testSignedTextWithLateGrounding() throws {
        let metadata = try XCTUnwrap(GeminiGroundingMetadata(wire: JSONValue.parse(
            #"[null,[[["https://example.com","site"]]],[[[0,3,7,"🙂"],[0]]]]"#
        )))
        for stream in [false, true] {
            for tail in [false, true] {
                let out = try writer(.interactions, stream: stream, search: true)
                let text = GeminiPartDecoded(text: "你🙂", thoughtSignature: tail ? nil : "proof")
                var events = try out.append(.init(parts: [text], hasCandidate: true))
                if stream { XCTAssertTrue(events.contains { $0.payload["delta"]?["text"] == .string("你🙂") }) }
                if tail {
                    events += try out.append(.init(parts: [.init(text: "", thoughtSignature: "proof")], hasCandidate: true))
                }
                events += try out.append(.init(finishReason: "STOP", groundingMetadata: metadata, hasCandidate: true))
                events += try out.finish()
                if stream {
                    let deltas = events.compactMap { $0.payload["delta"] }
                    XCTAssertEqual(deltas.compactMap { $0["type"]?.stringValue }, ["text", "text_annotation_delta", "thought_signature"])
                    XCTAssertEqual(deltas.last?["signature"], .string("proof"))
                } else {
                    let steps = try XCTUnwrap(out.response?["steps"])
                    XCTAssertEqual(steps[0]?["content"]?[0]?["annotations"]?[0]?["url"], .string("https://example.com"))
                    XCTAssertEqual(steps[1]?["signature"], .string("proof"))
                }
            }
        }
    }
}
