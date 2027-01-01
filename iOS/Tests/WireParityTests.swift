import Foundation
import XCTest
@testable import GGGateway

final class WireParityTests: XCTestCase {
    private func fixture(_ name: String) throws -> Data {
        let url = try XCTUnwrap(Bundle(for: WireParityTests.self).url(forResource: name, withExtension: "json"))
        return try Data(contentsOf: url)
    }


    func testSharedHistoricalToolArguments() throws {
        for (i, row) in try XCTUnwrap(JSONValue.parse(fixture("tool-arguments")).arrayValue).enumerated() {
            var recovery = ToolArgumentRecovery()
            XCTAssertEqual(recovery.parse(row["input"]), row["expected"], "arguments \(i)")
            switch row["outcome"]?.stringValue {
            case "discarded": XCTAssertEqual(recovery.discarded, 1, "arguments \(i)")
            case "repaired": XCTAssertEqual(recovery.repaired, 1, "arguments \(i)")
            case "unchanged": XCTAssertEqual(recovery.repaired + recovery.discarded, 0, "arguments \(i)")
            default: break
            }
        }
    }

    func testAudioFallbackIsDeferredAcrossFramesAndPreservesTools() throws {
        let audio = GeminiPartDecoded(inlineData: ("audio/wav", "QUJD"))
        let tool = GeminiPartDecoded(functionCall: ("call_1", "lookup", .object([:])))
        let image = GeminiPartDecoded(inlineData: ("image/png", "RA=="))
        let cases: [([GeminiPartDecoded], String)] = [
            ([], "模型返回了音频内容，当前 OpenAI 接口暂不支持音频输出。"),
            ([tool], ""),
            ([.init(text: "ok"), image], "ok![image](data:image/png;base64,RA==)")
        ]
        for (tail, expected) in cases {
            let frame = GeminiDecodedChunk(parts: [audio] + tail, finishReason: "STOP", hasCandidate: true)
            let native = frame.toGeminiJSONValue()
            XCTAssertEqual(native["candidates"]?[0]?["content"]?["parts"]?[0], audio.toJSONValue())
            var warnings = 0
            let sync = APIConverters.openAINonStreamResponse(from: native, requestedModel: "m", upstreamModel: "m",
                onAudioSkipped: { warnings += 1 })
            XCTAssertEqual(warnings, 1)
            XCTAssertEqual(sync["choices"]?[0]?["message"]?["content"]?.stringValue, expected)
            let stream = APIConverters.OpenAIStreamConverter(requestedModel: "m", upstreamModel: "m")
            let first = stream.convert(.init(parts: [audio], hasCandidate: true))
            XCTAssertNil(first?["choices"]?[0]?["delta"]?["content"])
            let last = stream.convert(.init(parts: tail, finishReason: "STOP", hasCandidate: true))
            let content = [first, last, stream.finalContentIfNeeded(), stream.finish()].compactMap { $0?["choices"]?[0]?["delta"]?["content"]?.stringValue }.joined()
            XCTAssertEqual(content, expected)
            XCTAssertTrue(stream.skippedAudio)
        }
    }

    private func wire(_ spec: PlaygroundModelSpec) throws -> JSONValue {
        let input = try JSONValue.parse(fixture("wire-request"))
        let converted = try APIConverters.prepareNativeGeminiRequest(input, spec: spec)
        return .array(try MakerSuiteWireEncoder.encodeRequest(converted, upstreamModel: spec.upstreamModel, capabilities: spec.wireCapabilities))
    }

    func testCommonRequestCases() throws {
        let cases = try XCTUnwrap(JSONValue.parse(fixture("request-cases")).arrayValue)
        for (index, row) in cases.enumerated() {
            let raw = try XCTUnwrap(row["body"])
            let spec = try XCTUnwrap(PlaygroundModelCatalog.resolve(raw["model"]?.stringValue ?? "pg-gemini-3.8-flash"))
            let label = "case \(index)"
            func encode() throws -> JSONValue {
                let cache = ThoughtSignatureCache()
                for (id, sig) in row["cachedSignatures"]?.objectValue ?? [:] {
                    cache.set(upstreamModel: spec.upstreamModel, toolCallID: id, signature: try XCTUnwrap(sig.stringValue))
                }
                let body = try raw["contents"] == nil
                    ? APIConverters.openAIToGeminiRequest(raw, spec: spec, cache: cache)
                    : APIConverters.prepareNativeGeminiRequest(raw, spec: spec, cache: cache)
                return .array(try MakerSuiteWireEncoder.encodeRequest(body, upstreamModel: spec.upstreamModel))
            }
            if row["error"] != nil {
                XCTAssertThrowsError(try encode(), label) { error in
                    XCTAssertTrue(error is APIConverters.ConversionError || error is MakerSuiteWireEncoder.EncodeError)
                }
                continue
            }
            let wire = try encode()
            if let expected = row["signatures"]?.arrayValue {
                var turns = try XCTUnwrap(wire[1]?.arrayValue)
                if let system = wire[5], !system.isNull { turns.insert(system, at: 0) }
                let signatures = turns.map { turn in JSONValue.array((turn[0]?.arrayValue ?? []).map { $0[14] ?? .null }) }
                XCTAssertEqual(signatures, expected, label)
            }
            for literal in row["preserve"]?.arrayValue ?? [] {
                XCTAssertTrue(wire.encodedString().contains(literal.encodedString()), label)
            }
            if let schema = row["responseSchema"] {
                XCTAssertEqual(wire[3]?[8], schema, label)
            }
            if let level = row["mediaResolution"] { XCTAssertEqual(wire[3]?[17], level, label) }
            if let thinking = row["thinking"] { XCTAssertEqual(wire[3]?[16], thinking, label) }
            if let turns = row["turns"] { XCTAssertEqual(wire[1], turns, label) }
            if let system = row["systemTurn"] { XCTAssertEqual(wire[5], system, label) }
            if let expected = row["functions"] {
                let names = (wire[6]?.arrayValue ?? []).flatMap { $0[1]?.arrayValue ?? [] }.compactMap { $0[0] }
                XCTAssertEqual(.array(names), expected, label)
            }
            if let count = row["search"]?.intValue {
                XCTAssertEqual(wire[6]?.arrayValue?.filter { $0[3]?.isNull == false }.count ?? 0, count, label)
            }
            if let level = row["level"] {
                XCTAssertEqual(wire[3]?[16]?[3], level, label)
                XCTAssertEqual(wire[3]?[16]?[1], .null, label)
            }
            for (j, v) in (row["sampling"]?.arrayValue ?? []).enumerated() {
                XCTAssertEqual(wire[3]?[4 + j]?.doubleValue, v.doubleValue, label)
            }
        }
    }

    func testCommonUpstreamErrors() throws {
        let cases = try XCTUnwrap(JSONValue.parse(fixture("upstream-errors")).arrayValue)
        let model = "gemini-4-neon"
        for row in cases {
            let code = try XCTUnwrap(row["http"]?.intValue)
            let failure = MakerSuiteHTTPError(statusCode: code, rawBody: try XCTUnwrap(row["body"]).encodedString())
            let cause = failure.retryCause(for: model)
            var policy = RetryPolicy()
            let action = cause.map { policy[$0] } ?? .stop
            XCTAssertEqual(row["category"]?.stringValue, cause?.label, "HTTP \(code)")
            XCTAssertEqual(row["retry"]?.boolValue, action.retries)
            XCTAssertEqual(row["switch"]?.boolValue, action.switches)
            if cause == nil {
                XCTAssertEqual(MakerSuiteRetryAction(failure: failure, hasOutput: false, authRefreshUsed: false,
                                                    retriesRemaining: 2, action: .retrySwitch), .rejectRequest)
            }
            let cool = row["cooldown"]?.boolValue == true
            XCTAssertEqual(cool, failure.modelCooldown(for: model, policy: policy) != nil)
            policy.dailyCooldown = false
            XCTAssertEqual(cool && cause != .daily, failure.modelCooldown(for: model, policy: policy) != nil)
        }
    }

    func testSharedRetryExchanges() throws {
        struct Exchange: Decodable {
            let name: String
            let http: Int
            let body: String?
            let after: Int?
            let limit: Int?
            let failures: Int?
            let rules: [String: RetryAction]?
            let accounts: String
        }
        let model = "gemini-4-neon"
        let cases = try JSONDecoder().decode([Exchange].self, from: fixture("retry-exchanges"))
        for row in cases {
            let policy = RetryPolicy(maxAttempts: row.limit ?? 0, rules: row.rules ?? [:])
            let body = row.body ?? ""
            var failure: MakerSuiteHTTPError?
            var cause: RetryCause?
            if (200..<300).contains(row.http) {
                let decoder = WireStreamDecoder()
                var round = MakerSuiteOutputContinuation.Round(
                    MakerSuiteOutputContinuation(totalLimit: 65536, defaultLimit: 65536, wire: []))
                do {
                    for part in try decoder.feed(Data(body.utf8)) { _ = try round.process(part) }
                    try decoder.finish()
                    _ = try round.nextToken()
                    XCTFail("Expected initial failure for \(row.name)")
                } catch let error as WireStreamDecoder.DecodeError {
                    if case .upstreamStatus(let response) = error { failure = response }
                    cause = error.retryCause(for: model)
                } catch is MakerSuiteOutputContinuation.ContinuationError {
                    XCTAssertEqual(row.accounts, "A", row.name)
                    continue
                }
            } else {
                failure = MakerSuiteHTTPError(statusCode: row.http, rawBody: body)
                cause = failure?.retryCause(for: model)
            }
            let action = cause.map { policy[$0] } ?? .stop
            let hint = RetryAfterHint()
            if let delay = row.after { hint.receive(["Retry-After": String(delay)]) }
            let wait = policy.waitMs(base: 0, number: 1, retryAfter: hint.value)
            var path = "A"
            for attempt in 1...(row.failures ?? 1) {
                let canSend = policy.canAttempt(attempt)
                let decision = MakerSuiteRetryAction(failure: failure, hasOutput: false, authRefreshUsed: false,
                                                     retriesRemaining: canSend && wait != nil && attempt == 1 ? 1 : 0,
                                                     action: action, allowRefresh: canSend && policy.refresh && wait != nil)
                if decision == .retrySameAccount {
                    path.append("A")
                } else {
                    if canSend && decision.allowsSwitch(action) { path.append("B") }
                    break
                }
            }
            XCTAssertEqual(path, row.accounts, row.name)
        }
    }

    func testSharedWAAMetadataRecovery() throws {
        let rows = try XCTUnwrap(JSONValue.parse(fixture("waa-metadata")).arrayValue)
        let now = Date(timeIntervalSince1970: 1_800_000_000)
        for row in rows {
            let name = try XCTUnwrap(row["name"]?.stringValue)
            var session = StoredSession()
            session.apiKey = "key"
            session.email = "first@example.invalid"
            session.templateHeaders = ["x-unrelated": "kept"]
            if row["cold"]?.boolValue != true {
                session.applyWAAContext(visitID: "old", context: "CAE=", pageMissing: false, now: now)
            }
            let missing = row["pageMissing"]?.boolValue == true
            if !missing {
                let page = WAAPageMetadata(
                    apiKey: "key", email: row["email"]?.stringValue ?? "",
                    authUserIndex: String(row["index"]?.intValue ?? 0),
                    finalURL: try XCTUnwrap(URL(string: "https://example.invalid")), cookieBatches: []
                )
                _ = session.applyWAAPage(page)
            }
            let ext = row["reply"]?.stringValue.flatMap { text in
                try? WAAProtocol.serializeLoggingContextExtension(Data(text.utf8)).base64EncodedString()
            }
            session.applyWAAContext(visitID: "new", context: ext, pageMissing: missing, now: now)
            let saved = try JSONEncoder().encode(session)
            var restored = try JSONDecoder().decode(StoredSession.self, from: saved)
            let pair = row["pair"]?.stringValue
            XCTAssertEqual(restored.templateHeaders["x-aistudio-visit-id"], pair == "previous" ? "old" : "new", name)
            XCTAssertEqual(restored.templateHeaders["x-goog-ext-519733851-bin"],
                           pair == "previous" ? "CAE=" : (pair == "new" ? "CAI=" : nil), name)
            XCTAssertEqual(restored.templateHeaders["x-unrelated"], "kept", name)
            XCTAssertFalse(restored.needsWAAMetadata(now: now.addingTimeInterval(59)), name)
            XCTAssertEqual(restored.needsWAAMetadata(now: now.addingTimeInterval(60)), row["retry"]?.boolValue, name)
            restored.applyWAAContext(visitID: "ok", context: "CAI=", pageMissing: false, now: now.addingTimeInterval(60))
            XCTAssertFalse(restored.needsWAAMetadata(now: now.addingTimeInterval(120)), name)
            XCTAssertEqual(restored.templateHeaders["x-aistudio-visit-id"], "ok", name)
        }
    }

    func testCommonCookieImports() throws {
        let cases = try XCTUnwrap(JSONValue.parse(fixture("cookie-import")).arrayValue)
        for (index, row) in cases.enumerated() {
            let input = try XCTUnwrap(row["input"])
            let cookies = try? CookieImport.parse(input.stringValue ?? input.encodedString())
            XCTAssertEqual(cookies != nil, row["valid"]?.boolValue, "case \(index)")
        }
    }

    func testDefaultsAndWireFields() throws {
        let rows = try PlaygroundCatalogModel.parseListModels(fixture("wire-catalog"))
        let spec = try XCTUnwrap(PlaygroundModelCatalog.resolve("pg-gemini-4-neon", catalogModels: rows))
        XCTAssertEqual(spec.resolvedDefaultThinkingLevel, "XHIGH")
        XCTAssertEqual(PlaygroundModelCatalog.resolve("pg-gemini-4-carbon")?.resolvedDefaultThinkingLevel, "MEDIUM")
        XCTAssertEqual(PlaygroundModelCatalog.resolve("pg-gemini-3.1-flash-lite")?.resolvedDefaultThinkingLevel, "MINIMAL")
        let body = try wire(spec)
        let config = try XCTUnwrap(body[3])
        XCTAssertEqual(config[16]?[3], .int(6))
        XCTAssertNil(config[18])
        XCTAssertEqual(config[13], .int(1))
        XCTAssertEqual(config[14], .array([.int(2), .int(1)]))
        XCTAssertEqual(body[13]?[2], .int(1))
        XCTAssertEqual(body[10], .null)
        XCTAssertEqual(body[11], .null)
        let parts = try XCTUnwrap(body[1]?[0]?[0]?.arrayValue)
        XCTAssertEqual(parts[0][6]?[0], .string("video/*"))
        XCTAssertEqual(parts[0][15]?[0]?[0], .int(2))
        XCTAssertEqual(parts[1][7]?[1], .string("print(7)"))
        XCTAssertEqual(parts[2][8]?[1], .string("7"))
        XCTAssertEqual(parts[3][19]?[0], .int(3))
        XCTAssertEqual(parts[4][11]?[3], .int(1))
        let schema = try XCTUnwrap(config[8])
        XCTAssertEqual(schema[16]?.arrayValue?.count, 2)
        XCTAssertEqual(schema[17], .null)
        XCTAssertEqual(schema[19]?[14], .string("c"))
        XCTAssertEqual(schema[15]?[2], .string("x"))
        XCTAssertEqual(schema[4], .array([.string("a")]))
        XCTAssertEqual(schema[3], .bool(true))
    }

    func testUltraHighResolutionIsPerPartAndRequiresCapability108() throws {
        let spec = try XCTUnwrap(PlaygroundModelCatalog.resolve("pg-gemini-4-neon"))
        for level in [#""MEDIA_RESOLUTION_ULTRA_HIGH""#, "4"] {
            let input = try JSONValue.parse(#"""
                {"contents":[{"parts":[{"inlineData":{"mimeType":"image/png","data":"eA=="},
                "mediaResolution":{"level":\#(level)}}]}],"generationConfig":{"mediaResolution":\#(level)}}
                """#)
            let request = try APIConverters.prepareNativeGeminiRequest(input, spec: spec)
            func encode(_ caps: Set<Int>) throws -> JSONValue {
                .array(try MakerSuiteWireEncoder.encodeRequest(request, upstreamModel: spec.upstreamModel, capabilities: caps))
            }
            let wire = try encode([108])
            XCTAssertEqual(wire[1]?[0]?[0]?[0]?[19], .array([.int(4)]))
            XCTAssertNil(wire[3]?[17])
            XCTAssertNil(try encode([])[1]?[0]?[0]?[0]?[19])
        }
    }

    func testExplicitThinkingAndBudget() throws {
        var spec = try XCTUnwrap(PlaygroundModelCatalog.resolve("pg-gemini-4-neon"))
        let body = try JSONValue.parse(#"{"contents":[{"parts":[{"text":"x"}]}],"generationConfig":{"thinkingConfig":{"thinkingBudget":8192,"includeThoughts":false}}}"#)
        let converted = try APIConverters.prepareNativeGeminiRequest(body, spec: spec)
        let thinking = converted["generationConfig"]?["thinkingConfig"]
        XCTAssertEqual(thinking?["thinkingLevel"], .string("MEDIUM"))
        XCTAssertEqual(thinking?["includeThoughts"], .bool(false))
        spec.wireCapabilities = [35, 52]
        let numeric = try APIConverters.prepareNativeGeminiRequest(body, spec: spec)
        XCTAssertEqual(numeric["generationConfig"]?["thinkingConfig"]?["thinkingBudget"], .int(8192))
        spec.supportedThinkingLevels = []
        XCTAssertNil(spec.resolvedDefaultThinkingLevel)
    }

    func testGenerationDefaultsFromCatalogCacheAndClient() throws {
        var row = [JSONValue](repeating: .null, count: 65)
        row[0] = .string("models/gemini-3.8-flash")
        row[6] = .int(42_000)
        row[7] = .array([.string("generateContent")])
        row[8] = .double(0)
        row[9] = .double(0.71)
        row[10] = .int(17)
        row[64] = .array([.int(1), .int(52), .int(64)])
        let rows = try PlaygroundCatalogModel.parseListModels(JSONValue.array([.array([.array(row)])]).encodedData())
        let cached = try JSONDecoder().decode([PlaygroundCatalogModel].self, from: JSONEncoder().encode(rows))
        let spec = try XCTUnwrap(PlaygroundModelCatalog.resolve("pg-gemini-3.8-flash", catalogModels: cached))
        let native = try JSONValue.parse(#"{"contents":[{"parts":[{"text":"x"}]}]}"#)
        let openAI = try JSONValue.parse(#"{"messages":[{"role":"user","content":"x"}]}"#)
        func config(_ converted: JSONValue) throws -> JSONValue {
            let wire = try MakerSuiteWireEncoder.encodeRequest(converted, upstreamModel: spec.upstreamModel)
            return wire[3]
        }
        for body in [
            try APIConverters.prepareNativeGeminiRequest(native, spec: spec),
            try APIConverters.openAIToGeminiRequest(openAI, spec: spec)
        ] {
            let c = try config(body)
            XCTAssertEqual(c[3], .int(42_000))
            XCTAssertEqual(c[4]?.doubleValue, 0)
            XCTAssertEqual(c[5]?.doubleValue, 0.71)
            XCTAssertEqual(c[6], .int(17))
        }
        let custom = try JSONValue.parse(#"{"messages":[{"role":"user","content":"x"}],"max_tokens":123,"temperature":0.3,"top_p":0,"top_k":0}"#)
        let c = try config(APIConverters.openAIToGeminiRequest(custom, spec: spec))
        XCTAssertEqual(c[3], .int(123))
        XCTAssertEqual(c[4]?.doubleValue, 0.3)
        XCTAssertEqual(c[5]?.doubleValue, 0)
        XCTAssertEqual(c[6], .null)
        for name in ["gemini-3.8-flash", "gemini-robotics-er-2-preview", "gemma-4-31b-it", "gemini-4-carbon"] {
            let fallback = PlaygroundModelSpec(displayModel: "pg-\(name)", upstreamModel: name, thinkingLevel: nil)
            let body = try APIConverters.prepareNativeGeminiRequest(native, spec: fallback)
            let c = try MakerSuiteWireEncoder.encodeRequest(body, upstreamModel: name)[3]
            XCTAssertEqual(c[3], .int(name.hasPrefix("gemma-") || name.hasSuffix("carbon") ? 32_768 : 65_536))
            XCTAssertEqual(c[4]?.doubleValue, 1)
            XCTAssertEqual(c[5]?.doubleValue, 0.95)
            XCTAssertEqual(c[6], .int(64))
        }
        XCTAssertNil(PlaygroundModelCatalog.resolve("pg-gemini-3.8-flash")?.continuedOutputTokenLimit)
    }

    func testSchemaNeedsJSONAndRejectsOnlyStandaloneNullTypes() throws {
        let spec = try XCTUnwrap(PlaygroundModelCatalog.resolve("pg-gemini-3.8-flash"))
        func config(_ mime: String, _ schema: String) throws -> JSONValue {
            let body = try JSONValue.parse(#"{"contents":[{"parts":[{"text":"x"}]}],"generationConfig":{"responseMimeType":"\#(mime)","responseSchema":\#(schema)}}"#)
            let request = try APIConverters.prepareNativeGeminiRequest(body, spec: spec)
            return try MakerSuiteWireEncoder.encodeRequest(request, upstreamModel: spec.upstreamModel)[3]
        }
        let unsupported = #"{"type":"object","properties":{"x":{"type":"null"}}}"#
        XCTAssertEqual(try config("text/plain", unsupported)[8], .null)
        XCTAssertThrowsError(try config("application/json", unsupported)) { XCTAssertTrue($0 is MakerSuiteWireEncoder.EncodeError) }
        let nullable = try config("application/json", #"{"anyOf":[{"type":"string"},{"type":"null"}]}"#)[8]
        XCTAssertEqual(nullable?[0], .int(1))
        XCTAssertEqual(nullable?[3], .bool(true))
        let tool = try JSONValue.parse(#"{"contents":[{"parts":[{"text":"x"}]}],"tools":[{"functionDeclarations":[{"name":"f","parameters":\#(unsupported)}]}]}"#)
        let request = try APIConverters.prepareNativeGeminiRequest(tool, spec: spec)
        XCTAssertThrowsError(try MakerSuiteWireEncoder.encodeRequest(request, upstreamModel: spec.upstreamModel))
    }

    func testThinkingBudgetWireLevels() throws {
        // Budget -> GenerateContent level code (not the ListModels enum).
        let cases = try JSONDecoder().decode([String: [Int: Int64]].self, from: fixture("thinking-levels"))
        XCTAssertFalse(cases.isEmpty)
        for (name, budgets) in cases {
            let spec = PlaygroundModelSpec(displayModel: "pg-\(name)", upstreamModel: name, thinkingLevel: nil)
            for (budget, expected) in budgets {
                let native = try JSONValue.parse(#"{"contents":[{"parts":[{"text":"x"}]}],"generationConfig":{"thinkingConfig":{"thinkingBudget":\#(budget)}}}"#)
                let openAI = try JSONValue.parse(#"{"messages":[{"role":"user","content":"x"}],"thinking_budget":\#(budget)}"#)
                for (entry, request) in [
                    ("Gemini", try APIConverters.prepareNativeGeminiRequest(native, spec: spec)),
                    ("OpenAI", try APIConverters.openAIToGeminiRequest(openAI, spec: spec))
                ] {
                    let wire = JSONValue.array(try MakerSuiteWireEncoder.encodeRequest(request, upstreamModel: name))
                    let config = try XCTUnwrap(wire[3]?[16])
                    let label = "\(name) \(entry) budget=\(budget)"
                    XCTAssertEqual(config[1], .null, label)
                    XCTAssertEqual(config[3], .int(expected), label)
                }
            }
        }
    }

    func testThinkingBudgetFallback() throws {
        XCTAssertEqual(PlaygroundModelCatalog.thinkingBudgetTarget(40_000, for: "gemini-helium"), "XHIGH")
        XCTAssertEqual(PlaygroundModelCatalog.thinkingBudgetTarget(40_001, for: "gemini-helium"), "MAX")
        let spec = PlaygroundModelSpec(
            displayModel: "pg-gemini-future", upstreamModel: "gemini-future", thinkingLevel: nil,
            supportedThinkingLevels: ["LOW", "XHIGH"], wireCapabilities: [52]
        )
        func checkLevel(_ config: String, _ expected: Int64) throws {
            let body = try JSONValue.parse(#"{"contents":[{"parts":[{"text":"x"}]}],"generationConfig":{"thinkingConfig":\#(config)}}"#)
            let request = try APIConverters.prepareNativeGeminiRequest(body, spec: spec)
            let wire = JSONValue.array(try MakerSuiteWireEncoder.encodeRequest(request, upstreamModel: spec.upstreamModel, capabilities: spec.wireCapabilities))
            XCTAssertEqual(wire[3]?[16]?[1], .null)
            XCTAssertEqual(wire[3]?[16]?[3], .int(expected))
        }
        try checkLevel(#"{"thinkingBudget":12000}"#, 1) // Round down if HIGH is missing.
        try checkLevel(#"{"thinkingBudget":1,"thinkingLevel":"MAX"}"#, 6)
        try checkLevel(#"{"thinkingBudget":32000,"thinkingLevel":"LOW"}"#, 1)
    }

    func testResponseMetadataAndCode() throws {
        let decoder = WireStreamDecoder()
        let chunks = try decoder.feed(fixture("wire-response"))
        try decoder.finish()
        let result = MakerSuiteWireDecoder.mergeChunks(chunks)
        let candidate = try XCTUnwrap(result["candidates"]?[0])
        let parts = try XCTUnwrap(candidate["content"]?["parts"]?.arrayValue)
        XCTAssertEqual(parts.count, 4)
        XCTAssertEqual(parts.first?["executableCode"]?["code"], .string("print(7)"))
        XCTAssertEqual(parts.dropFirst().first?["codeExecutionResult"]?["output"], .string("7"))
        XCTAssertEqual(parts.dropFirst(2).first?["functionResponse"]?["willContinue"], .bool(true))
        XCTAssertEqual(parts.last?["toolCall"]?["id"], .string("s"))
        XCTAssertEqual(candidate["safetyRatings"]?[0]?["probability"], .string("LOW"))
        XCTAssertEqual(candidate["citationMetadata"]?["citationSources"]?[0]?["license"], .string("cc"))
        XCTAssertEqual(result["usageMetadata"]?["candidatesTokensDetails"]?[0]?["tokenCount"], .int(2))
    }
}
