import XCTest
@testable import GGGateway

final class ResponseCaptureBufferTests: XCTestCase {
    func testStatelessPreviewPreservesPrettyPrintedPrefixAndTruncation() {
        let text = JSONValue.string(String(repeating: "中🙂\n\\\"/", count: 500))
        let message = JSONValue.object(["type": .string("message"), "content": .array([.object(["text": text])])])
        let calls = (0..<90).map { JSONValue.object(["id": .int(Int64($0)), "arguments": .string("🙂工具")]) }
        let values: [JSONValue] = [
            .object(["object": .string("response"), "output": .array([message])]),
            .object(["object": .string("response"), "output": .array(calls + [message])]),
            .object(["object": .string("response"), "instructions": text, "output": .array([message])]),
            .object(["object": .string("interaction"), "steps": .array([message]), "status": .string("completed")])
        ]
        for value in values {
            let full = value.encodedString(pretty: true)
            for limit in [0, 7, 32, 175, 512, 513, 514, 515, full.utf8.count - 1, full.utf8.count, full.utf8.count + 1] {
                var capture = ResponseCaptureBuffer(maxBytes: 4 * limit)
                let expected = capture.describe(value, preencoded: full)
                XCTAssertEqual(capture.describe(value), expected)
                XCTAssertEqual(capture.describe(value, truncated: true), capture.describe(value, truncated: true, preencoded: full))
                XCTAssertEqual(capture.captureClientResponse(value), expected)
                XCTAssertEqual(capture.clientRawResponse, CaptureText.limited(full, to: limit))
            }
        }
    }

    func testNonStreamingMergeBudgetIncludesNestedDataAndKeepsLongFields() {
        XCTAssertEqual(MakerSuiteChunkMerger.responseByteLimit, 64 << 20)
        var merged = MakerSuiteChunkMerger.response(coalesceSignedTail: false, limit: 40)
        merged.append(.init(parts: [.init(text: "1234")], hasCandidate: true))
        merged.append(.init(parts: [.init(text: "5678")], hasCandidate: true))
        XCTAssertFalse(merged.wasTruncated)
        XCTAssertEqual(merged.buildJSONValue()["candidates"]?[0]?["content"]?["parts"]?[0]?["text"], .string("12345678"))
        merged.append(.init(parts: [.init(text: "x")], hasCandidate: true))
        XCTAssertTrue(merged.wasTruncated)

        var tool = MakerSuiteChunkMerger.response(coalesceSignedTail: true, limit: 2 << 20)
        let payload = JSONValue.object(["data": .string(String(repeating: "A", count: 3 << 20))])
        tool.append(.init(parts: [.init(functionCall: (nil, "f", payload))], hasCandidate: true))
        XCTAssertTrue(tool.wasTruncated)

        var response = MakerSuiteChunkMerger.response(coalesceSignedTail: true)
        let message = String(repeating: "m", count: 2048)
        response.append(.init(finishReason: "SAFETY", finishMessage: message, hasCandidate: true))
        XCTAssertFalse(response.wasTruncated)
        XCTAssertEqual(response.buildJSONValue()["candidates"]?[0]?["finishMessage"], .string(message))
    }

    func testCitationBudgetIgnoresHeavyNonTextFields() {
        var index = MakerSuiteChunkMerger(coalesceSignedTail: true, maxBytes: 120, maxParts: 3)
        let payload = String(repeating: "A", count: 1024)
        index.appendCitationContext(.init(parts: [
            .init(text: payload, thought: true, thoughtSignature: payload),
            .init(inlineData: ("image/png", payload)), .init(text: "visible")
        ], hasCandidate: true))
        XCTAssertFalse(index.wasTruncated)
        index.appendCitationContext(.init(parts: [.init(text: payload)], hasCandidate: true))
        XCTAssertTrue(index.wasTruncated)
    }

    func testLongStreamsStopRetainingAndFormattingChunksAtTheBudget() {
        let budget = 2_048
        let fieldLimit = budget / 4
        let part = GeminiPartDecoded(text: String(repeating: "中🙂", count: 35))
        let chunk = GeminiDecodedChunk(parts: [part], hasCandidate: true, wireByteCount: 280)
        var capture = ResponseCaptureBuffer(maxBytes: budget)
        var formattedClientChunks = 0

        for _ in 0..<1_000 {
            capture.appendUpstreamChunk(chunk, forMerge: true)
            capture.appendClientFrame("data: \(part.text ?? "")\n\n") {
                formattedClientChunks += 1
                return part.text ?? ""
            }
        }

        let client = capture.clientRawResponse
        XCTAssertLessThanOrEqual(client.utf8.count, fieldLimit)
        XCTAssertTrue(client.contains("已截断"))
        XCTAssertFalse(client.contains("\u{FFFD}"))
        XCTAssertLessThan(formattedClientChunks, 10)
        for chunks in [capture.upstreamChunks, capture.clientChunks] {
            XCTAssertLessThanOrEqual(chunks.reduce(0) { $0 + $1.utf8.count }, fieldLimit)
            XCTAssertTrue(chunks.contains { $0.contains("已截断") })
        }
        XCTAssertTrue(capture.mergeWasTruncated)
        XCTAssertNotNil(capture.mergedUpstream())
        let description = capture.describe(capture.mergedUpstream(), truncated: capture.mergeWasTruncated)
        XCTAssertTrue(description.contains("已截断"))
        XCTAssertLessThanOrEqual(description.utf8.count, fieldLimit)
    }

    func testManySmallStreamChunksMergeIncrementallyWithout500ChunkTruncation() throws {
        var capture = ResponseCaptureBuffer(maxBytes: 64 * 1024, coalesceSignedTail: false)
        for _ in 0..<800 {
            capture.appendUpstreamChunk(
                GeminiDecodedChunk(parts: [GeminiPartDecoded(text: "ab")], hasCandidate: true, wireByteCount: 64),
                forMerge: true
            )
        }
        capture.appendUpstreamChunk(
            GeminiDecodedChunk(
                finishReason: "STOP",
                usageMetadata: GeminiUsageMetadata(promptTokenCount: 10, candidatesTokenCount: 800, totalTokenCount: 810),
                responseID: "resp-1",
                hasCandidate: true,
                wireByteCount: 64
            ),
            forMerge: true
        )

        XCTAssertFalse(capture.mergeWasTruncated)
        let merged = try XCTUnwrap(capture.mergedUpstream())
        let parts = merged["candidates"]?[0]?["content"]?["parts"]?.arrayValue ?? []
        XCTAssertEqual(parts.count, 1)
        XCTAssertEqual(parts[0]["text"], .string(String(repeating: "ab", count: 800)))
        XCTAssertEqual(merged["candidates"]?[0]?["finishReason"], .string("STOP"))
        XCTAssertEqual(merged["usageMetadata"]?["totalTokenCount"], .int(810))
    }

    func testTruncatedMergeStillRetainsFinalFinishReasonAndUsageMetadata() throws {
        var capture = ResponseCaptureBuffer(maxBytes: 2_048, coalesceSignedTail: true)
        let bigChunk = GeminiDecodedChunk(
            parts: [GeminiPartDecoded(text: String(repeating: "x", count: 300))],
            hasCandidate: true,
            wireByteCount: 320
        )
        capture.appendUpstreamChunk(bigChunk, forMerge: true)
        capture.appendUpstreamChunk(bigChunk, forMerge: true)
        capture.appendUpstreamChunk(
            GeminiDecodedChunk(
                finishReason: "STOP",
                usageMetadata: GeminiUsageMetadata(promptTokenCount: 12, candidatesTokenCount: 99, totalTokenCount: 111),
                responseID: "resp-truncated",
                hasCandidate: true,
                wireByteCount: 64
            ),
            forMerge: true
        )

        XCTAssertTrue(capture.mergeWasTruncated)
        let merged = try XCTUnwrap(capture.mergedUpstream())
        XCTAssertEqual(merged["candidates"]?[0]?["finishReason"], .string("STOP"))
        XCTAssertEqual(merged["usageMetadata"]?["totalTokenCount"], .int(111))
        XCTAssertEqual(merged["responseId"], .string("resp-truncated"))

        // Persisted Gemini merged capture must stay within fieldLimit AND keep finishReason/usage/responseId intact.
        let persistedGemini = capture.describe(merged, truncated: capture.mergeWasTruncated)
        XCTAssertLessThanOrEqual(persistedGemini.utf8.count, 512)
        XCTAssertTrue(persistedGemini.hasSuffix(CaptureText.truncationNotice))
        let geminiJSON = try JSONValue.parse(Data(persistedGemini.dropLast(CaptureText.truncationNotice.count).utf8))
        XCTAssertEqual(geminiJSON["candidates"]?[0]?["finishReason"], .string("STOP"))
        XCTAssertEqual(geminiJSON["usageMetadata"]?["totalTokenCount"], .int(111))
        XCTAssertEqual(geminiJSON["responseId"], .string("resp-truncated"))

        // Persisted OpenAI merged capture must also preserve finish_reason and usage within fieldLimit.
        let openAIResp = APIConverters.openAINonStreamResponse(
            from: merged,
            requestedModel: "pg-gemini-4-neon",
            upstreamModel: "gemini-4-neon"
        )
        let persistedOpenAI = capture.describe(openAIResp, truncated: capture.mergeWasTruncated)
        XCTAssertLessThanOrEqual(persistedOpenAI.utf8.count, 512)
        XCTAssertTrue(persistedOpenAI.hasSuffix(CaptureText.truncationNotice))
        let openAIJSON = try JSONValue.parse(Data(persistedOpenAI.dropLast(CaptureText.truncationNotice.count).utf8))
        XCTAssertEqual(openAIJSON["choices"]?[0]?["finish_reason"], .string("stop"))
        XCTAssertEqual(openAIJSON["usage"]?["total_tokens"], .int(111))
    }

    func testEmptySlotGroundingAndOversizedScalarsRespectMergeBudget() throws {
        let emptySlotGrounding = try XCTUnwrap(GeminiGroundingMetadata(wire: .array([
            .null,
            .array([.array([]), .array([]), .array([]), .array([])])
        ])))
        XCTAssertGreaterThan(emptySlotGrounding.estimatedByteCount, 0)

        var capture = ResponseCaptureBuffer(maxBytes: 2_048, coalesceSignedTail: false)
        for _ in 0..<200 {
            capture.appendUpstreamChunk(
                GeminiDecodedChunk(groundingMetadata: emptySlotGrounding, hasCandidate: true, wireByteCount: 32),
                forMerge: true
            )
        }
        XCTAssertTrue(capture.mergeWasTruncated, "Empty-slot grounding frames must count against the merge budget")

        var scalarCapture = ResponseCaptureBuffer(maxBytes: 2_048, coalesceSignedTail: false)
        scalarCapture.appendUpstreamChunk(
            GeminiDecodedChunk(
                finishReason: "SAFETY",
                finishMessage: String(repeating: "m", count: 4_000),
                promptFeedback: GeminiPromptFeedback(blockReason: "SAFETY", blockReasonMessage: String(repeating: "b", count: 4_000)),
                responseID: String(repeating: "r", count: 2_000),
                hasCandidate: true,
                wireByteCount: 64
            ),
            forMerge: true
        )
        XCTAssertTrue(scalarCapture.mergeWasTruncated)
        let merged = try XCTUnwrap(scalarCapture.mergedUpstream())
        let finishMsgLen = merged["candidates"]?[0]?["finishMessage"]?.stringValue?.utf8.count ?? 0
        let blockMsgLen = merged["promptFeedback"]?["blockReasonMessage"]?.stringValue?.utf8.count ?? 0
        let responseIDLen = merged["responseId"]?.stringValue?.utf8.count ?? 0
        XCTAssertLessThanOrEqual(finishMsgLen, 512)
        XCTAssertLessThanOrEqual(blockMsgLen, 512)
        XCTAssertLessThanOrEqual(responseIDLen, 256)
    }

    func testOversizedGroundingDropsGroundingBeforeBodyAndManyPartsTrimLogarithmically() throws {
        // 1. Oversized groundingMetadata with short body text must drop grounding first so body + metadata survive intact.
        let capture = ResponseCaptureBuffer(maxBytes: 2_048) // fieldLimit = 512
        let hugeGrounding: JSONValue = .object([
            "webSearchQueries": .array((0..<30).map { .string("very-long-search-query-\($0)") })
        ])
        let geminiWithHugeGrounding: JSONValue = .object([
            "candidates": .array([.object([
                "index": .int(0),
                "content": .object([
                    "role": .string("model"),
                    "parts": .array([.object(["text": .string("keep this body text")])])
                ]),
                "finishReason": .string("STOP"),
                "groundingMetadata": hugeGrounding
            ])]),
            "usageMetadata": .object(["totalTokenCount": .int(42)])
        ])
        let persistedGrounding = capture.describe(geminiWithHugeGrounding)
        XCTAssertLessThanOrEqual(persistedGrounding.utf8.count, 512)
        XCTAssertTrue(persistedGrounding.hasSuffix(CaptureText.truncationNotice))
        let parsedGrounding = try JSONValue.parse(Data(persistedGrounding.dropLast(CaptureText.truncationNotice.count).utf8))
        XCTAssertEqual(parsedGrounding["candidates"]?[0]?["content"]?["parts"]?[0]?["text"], .string("keep this body text"))
        XCTAssertEqual(parsedGrounding["candidates"]?[0]?["finishReason"], .string("STOP"))
        XCTAssertEqual(parsedGrounding["usageMetadata"]?["totalTokenCount"], .int(42))

        // 2. Many separate parts (e.g. non-stream merged response with 1,000 parts) trim quickly via binary search
        //    while keeping finishReason and usageMetadata intact.
        let manyParts: [JSONValue] = (0..<1_000).map { idx in
            .object(["functionCall": .object(["name": .string("tool_\(idx)"), "args": .object([:])])])
        }
        let geminiManyParts: JSONValue = .object([
            "candidates": .array([.object([
                "index": .int(0),
                "content": .object(["role": .string("model"), "parts": .array(manyParts)]),
                "finishReason": .string("STOP")
            ])]),
            "usageMetadata": .object(["totalTokenCount": .int(999)])
        ])
        let persistedMany = capture.describe(geminiManyParts)
        XCTAssertLessThanOrEqual(persistedMany.utf8.count, 512)
        XCTAssertTrue(persistedMany.hasSuffix(CaptureText.truncationNotice))
        let parsedMany = try JSONValue.parse(Data(persistedMany.dropLast(CaptureText.truncationNotice.count).utf8))
        XCTAssertEqual(parsedMany["candidates"]?[0]?["finishReason"], .string("STOP"))
        XCTAssertEqual(parsedMany["usageMetadata"]?["totalTokenCount"], .int(999))
        let keptParts = parsedMany["candidates"]?[0]?["content"]?["parts"]?.arrayValue ?? []
        XCTAssertGreaterThan(keptParts.count, 0)
        XCTAssertEqual(keptParts[0]["functionCall"]?["name"], .string("tool_0"))
    }
}
