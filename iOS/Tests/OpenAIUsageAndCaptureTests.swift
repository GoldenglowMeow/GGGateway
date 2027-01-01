import Foundation
import XCTest
@testable import GGGateway

final class OpenAIUsageAndCaptureTests: XCTestCase {
    private let model = "example"

    func testStreamingAndBufferedUsageIncludeToolInputsExactlyOnce() throws {
        let converter = APIConverters.OpenAIStreamConverter(requestedModel: model, upstreamModel: model)
        let first = GeminiUsageMetadata(promptTokenCount: 100, candidatesTokenCount: 41, thoughtsTokenCount: 12,
                                        toolUsePromptTokenCount: 5, cachedContentTokenCount: 4, totalTokenCount: 158)
        var merger = MakerSuiteChunkMerger()
        for u in [first, first, GeminiUsageMetadata(totalTokenCount: 158)] {
            let frame = GeminiDecodedChunk(usageMetadata: u)
            _ = converter.convert(frame)
            merger.append(frame)
        }
        _ = converter.finish()
        let stream = try XCTUnwrap(converter.trailingUsageChunkIfNeeded()?["usage"])
        let sync = APIConverters.openAINonStreamResponse(from: merger.buildJSONValue(), requestedModel: model, upstreamModel: model)
        XCTAssertEqual(stream, sync["usage"])
        XCTAssertEqual(stream["prompt_tokens"], .int(105))
        XCTAssertEqual(stream["completion_tokens"], .int(53))
        XCTAssertEqual(stream["total_tokens"], .int(158))
        XCTAssertEqual(stream["prompt_tokens_details"]?["cached_tokens"], .int(4))
        XCTAssertEqual(stream["completion_tokens_details"]?["reasoning_tokens"], .int(12))
    }

    func testContinuationOnlyAddsOutputAndNewToolInput() throws {
        var plan = try XCTUnwrap(MakerSuiteOutputContinuation(totalLimit: 65_536, defaultLimit: 65_536, wire: []))
        var first = MakerSuiteOutputContinuation.Round(plan)
        let a = GeminiUsageMetadata(promptTokenCount: 100, candidatesTokenCount: 32, thoughtsTokenCount: 5,
                                    toolUsePromptTokenCount: 2, cachedContentTokenCount: 4, totalTokenCount: 139)
        let b = GeminiUsageMetadata(promptTokenCount: 133, candidatesTokenCount: 9, thoughtsTokenCount: 7,
                                    toolUsePromptTokenCount: 3, cachedContentTokenCount: 33, totalTokenCount: 152)
        _ = try first.process(GeminiDecodedChunk(finishReason: "CONTINUATION", usageMetadata: a,
                                                hasCandidate: true, continuationToken: "YWJj"))
        try plan.advance(with: XCTUnwrap(first.nextToken()), usage: first.usage)
        var second = MakerSuiteOutputContinuation.Round(plan)
        for _ in 0..<2 { _ = try second.process(GeminiDecodedChunk(usageMetadata: b)) }
        let usage = try XCTUnwrap(second.usage)
        XCTAssertEqual(usage.totalInputTokens, 105)
        XCTAssertEqual(usage.cachedContentTokenCount, 4)
        XCTAssertEqual(usage.generatedTokens, 53)
        XCTAssertEqual(usage.totalTokenCount, 158)
        var oversized = GeminiUsageMetadata(promptTokenCount: .max, toolUsePromptTokenCount: 1)
        oversized.addContinuation(b)
        XCTAssertEqual(oversized.effectiveTotal, Int.max)
    }

    func testMergedCaptureReusesStreamIdentityAndCannotWriteSignatures() throws {
        let cache = ThoughtSignatureCache()
        let converter = APIConverters.OpenAIStreamConverter(
            requestedModel: model, upstreamModel: model, captureEnabled: true, cache: cache
        )
        var capture = ResponseCaptureBuffer(coalesceSignedTail: true)
        var sentIDs: [String] = []
        var last: JSONValue?
        for id: String? in [nil, "provided", nil] {
            let part = GeminiPartDecoded(thoughtSignature: "original", functionCall: (id, "tool", .object([:])))
            let chunk = GeminiDecodedChunk(parts: [part], hasCandidate: true)
            capture.appendUpstreamChunk(chunk, forMerge: true)
            let out = try XCTUnwrap(converter.convert(chunk))
            last = out
            let callID = try XCTUnwrap(out["choices"]?[0]?["delta"]?["tool_calls"]?[0]?["id"]?.stringValue)
            sentIDs.append(callID)
            XCTAssertEqual(cache.get(upstreamModel: model, toolCallID: callID), "original")
            cache.set(upstreamModel: model, toolCallID: callID, signature: "newer")
        }
        _ = converter.finish()
        let upstream = try XCTUnwrap(capture.mergedUpstream())
        XCTAssertNil(upstream["candidates"]?[0]?["content"]?["parts"]?[0]?["functionCall"]?["id"])
        let saved = converter.mergedCapture(from: upstream)
        XCTAssertEqual(saved["id"], last?["id"])
        XCTAssertEqual(saved["created"], last?["created"])
        XCTAssertEqual(saved["choices"]?[0]?["message"]?["tool_calls"]?.arrayValue?.compactMap { $0["id"]?.stringValue }, sentIDs)
        XCTAssertEqual(sentIDs[1], "provided")
        XCTAssertNotEqual(sentIDs[0], sentIDs[2])
        for id in sentIDs { XCTAssertEqual(cache.get(upstreamModel: model, toolCallID: id), "newer") }
        XCTAssertEqual(saved, converter.mergedCapture(from: upstream))
    }

    func testSignatureLRUAndExpiry() {
        let cache = ThoughtSignatureCache()
        let now = Date()
        for i in 0..<512 { cache.set(upstreamModel: model, toolCallID: String(i), signature: "s", now: now) }
        XCTAssertEqual(cache.get(upstreamModel: model, toolCallID: "0", now: now), "s")
        cache.set(upstreamModel: model, toolCallID: "512", signature: "new", now: now.addingTimeInterval(1))
        XCTAssertNil(cache.get(upstreamModel: model, toolCallID: "1", now: now))
        XCTAssertEqual(cache.get(upstreamModel: model, toolCallID: "0", now: now), "s")
        XCTAssertNil(cache.get(upstreamModel: "other", toolCallID: "0", now: now))
        XCTAssertEqual(cache.get(upstreamModel: model, toolCallID: "0", now: now.addingTimeInterval(7_199)), "s")
        let later = now.addingTimeInterval(7_200)
        XCTAssertNil(cache.get(upstreamModel: model, toolCallID: "0", now: later))
        XCTAssertEqual(cache.get(upstreamModel: model, toolCallID: "512", now: later), "new")
    }

    func testLongSignatureReplacesPreviousValueEvenAboveSoftBudget() {
        let cache = ThoughtSignatureCache(byteLimit: 10)
        cache.set(upstreamModel: model, toolCallID: "same", signature: "old")
        let signature = String(repeating: "s", count: 262_144) + "tail"
        let part = GeminiPartDecoded(thoughtSignature: signature, functionCall: ("same", "tool", .object([:])))
        let chunk = GeminiDecodedChunk(parts: [part], hasCandidate: true)
        _ = APIConverters.openAINonStreamResponse(from: chunk.toGeminiJSONValue(), requestedModel: model,
                                                   upstreamModel: model, cache: cache)
        XCTAssertTrue(cache.get(upstreamModel: model, toolCallID: "same") == signature)
        cache.set(upstreamModel: model, toolCallID: "same", signature: "aaaa")
        cache.set(upstreamModel: model, toolCallID: "b", signature: "bbbbb")
        XCTAssertEqual(cache.get(upstreamModel: model, toolCallID: "same"), "aaaa")
        cache.set(upstreamModel: model, toolCallID: "c", signature: "ccc")
        XCTAssertNil(cache.get(upstreamModel: model, toolCallID: "b"))
        XCTAssertEqual(cache.get(upstreamModel: model, toolCallID: "same"), "aaaa")
        XCTAssertEqual(cache.get(upstreamModel: model, toolCallID: "c"), "ccc")
    }

    func testStagedSignaturesStayPrivateUntilCommit() {
        let pending = ThoughtSignatureCache()
        let shared = ThoughtSignatureCache()
        let converter = APIConverters.OpenAIStreamConverter(requestedModel: model, upstreamModel: model, cache: pending)
        let call = GeminiPartDecoded(thoughtSignature: "opaque", functionCall: ("call", "lookup", .object([:])))
        _ = converter.convert(.init(parts: [call], hasCandidate: true))
        XCTAssertNil(shared.get(upstreamModel: model, toolCallID: "call"))
        pending.commit(to: shared)
        XCTAssertEqual(shared.get(upstreamModel: model, toolCallID: "call"), "opaque")
        XCTAssertNil(pending.get(upstreamModel: model, toolCallID: "call"))
    }

    func testBlockedMessageMatchesBothDeliveryModes() throws {
        for message in ["", "上游提示"] {
            let frame = GeminiDecodedChunk(finishReason: "SAFETY", finishMessage: message, hasCandidate: true)
            let sync = APIConverters.openAINonStreamResponse(from: frame.toGeminiJSONValue(), requestedModel: model, upstreamModel: model)
            let converter = APIConverters.OpenAIStreamConverter(requestedModel: model, upstreamModel: model)
            XCTAssertNil(converter.convert(frame))
            let event = try XCTUnwrap(converter.finalContentIfNeeded())
            XCTAssertNil(converter.finalContentIfNeeded())
            let terminal = try XCTUnwrap(converter.finish())
            XCTAssertNil(terminal["choices"]?[0]?["delta"]?["content"])
            XCTAssertEqual(terminal["choices"]?[0]?["finish_reason"], .string("content_filter"))
            let expected = JSONValue.string(message.isEmpty ? "内容被拦截（SAFETY）。" : message)
            XCTAssertEqual(sync["choices"]?[0]?["message"]?["content"], expected)
            XCTAssertEqual(event["choices"]?[0]?["delta"]?["content"], expected)
        }
    }
}
