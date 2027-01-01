import Foundation
import XCTest
@testable import GGGateway

final class StreamingResourceTests: XCTestCase {
    private func sample(title: String, spans: Int = 520) throws -> GeminiDecodedChunk {
        let sources: [JSONValue] = (0..<8).map { index in
            .array([.array([.string("https://example.invalid/\(index)"), .string(title)])])
        }
        let ids = JSONValue.array((0..<8).map { .int(Int64($0)) } + [.int(0)])
        let supports: [JSONValue] = (0..<spans).map { index in
            .array([.array([.int(0), .int(Int64(index)), .int(Int64(index + 1)), .string("x")]), ids])
        }
        let metadata = try XCTUnwrap(GeminiGroundingMetadata(wire: .array([.null, .array(sources), .array(supports)])))
        return GeminiDecodedChunk(
            parts: [
                GeminiPartDecoded(text: String(repeating: "x", count: spans)),
                GeminiPartDecoded(functionCall: ("call", "lookup", .object([:])))
            ],
            finishReason: "STOP",
            usageMetadata: GeminiUsageMetadata(promptTokenCount: 2, candidatesTokenCount: 1, totalTokenCount: 3),
            groundingMetadata: metadata, hasCandidate: true
        )
    }

    func testAnnotationLimitsApplyAfterExpansionAndPreserveToolsAndUsage() throws {
        for title in ["short", String(repeating: "猫\n\"", count: 256)] {
            let input = try sample(title: title)
            let native = input.toGeminiJSONValue()
            XCTAssertEqual(native["candidates"]?[0]?["groundingMetadata"]?["groundingSupports"]?.arrayValue?.count, 520)
            var syncWarnings = 0
            let sync = APIConverters.openAINonStreamResponse(
                from: native, requestedModel: "sample", upstreamModel: "sample",
                onAnnotationsTruncated: { syncWarnings += 1 }
            )
            let message = try XCTUnwrap(sync["choices"]?[0]?["message"])
            let notes = try XCTUnwrap(message["annotations"]?.arrayValue)
            XCTAssertEqual(syncWarnings, 1)
            XCTAssertEqual(message["content"], .string(String(repeating: "x", count: 520)))
            XCTAssertEqual(message["tool_calls"]?[0]?["id"], .string("call"))
            XCTAssertEqual(sync["usage"]?["total_tokens"], .int(3))
            if title == "short" { XCTAssertEqual(notes.count, 4096) }
            else { XCTAssertTrue((1..<4096).contains(notes.count)) }
            XCTAssertLessThanOrEqual(try JSONValue.array(notes).encodedData().count, 4 * 1024 * 1024)
            XCTAssertEqual(notes[0]["url_citation"]?["url"], .string("https://example.invalid/0"))
            XCTAssertEqual(notes[1]["url_citation"]?["url"], .string("https://example.invalid/1"))
            XCTAssertEqual(notes[8]["url_citation"]?["start_index"], .int(1))

            var streamWarnings = 0
            let converter = APIConverters.OpenAIStreamConverter(
                requestedModel: "sample", upstreamModel: "sample", includeGrounding: true
            )
            let delta = try XCTUnwrap(converter.convert(input)?["choices"]?[0]?["delta"])
            XCTAssertEqual(delta["content"], message["content"])
            XCTAssertEqual(delta["tool_calls"]?[0]?["id"], .string("call"))
            let terminal = try XCTUnwrap(converter.finish(onAnnotationsTruncated: { streamWarnings += 1 }))
            XCTAssertEqual(terminal["choices"]?[0]?["delta"]?["annotations"], .array(notes))
            XCTAssertEqual(terminal["choices"]?[0]?["finish_reason"], .string("tool_calls"))
            XCTAssertNil(converter.finish(onAnnotationsTruncated: { streamWarnings += 1 }))
            XCTAssertEqual(streamWarnings, 1)
            XCTAssertEqual(converter.trailingUsageChunkIfNeeded()?["usage"], sync["usage"])
        }
    }

    func testExactly4096DistinctReferencesDoNotWarn() throws {
        let chunk = try sample(title: "short", spans: 512)
        let result = APIConverters.openAINonStreamResponse(
            from: chunk.toGeminiJSONValue(), requestedModel: "sample", upstreamModel: "sample",
            onAnnotationsTruncated: { XCTFail("No unique citation was dropped") }
        )
        XCTAssertEqual(result["choices"]?[0]?["message"]?["annotations"]?.arrayValue?.count, 4_096)
    }

    func testAnnotationOffsetsRemainCorrectForOutOfOrderUnicodeSegments() throws {
        let metadata = try JSONValue.parse(#"[null,[[["https://example.invalid","title"]]],[[[1,1,5,"🐈"],[0,0]],[[1,2,5],[0]],[[1,5,8,"猫"],[0]],[[1,0,1,"a"],[0]]]]"#)
        let chunk = GeminiDecodedChunk(
            parts: [GeminiPartDecoded(text: "字"), GeminiPartDecoded(text: "a🐈猫")],
            groundingMetadata: GeminiGroundingMetadata(wire: metadata), hasCandidate: true
        )
        let result = APIConverters.openAINonStreamResponse(
            from: chunk.toGeminiJSONValue(), requestedModel: "sample", upstreamModel: "sample"
        )
        let notes = try XCTUnwrap(result["choices"]?[0]?["message"]?["annotations"]?.arrayValue)
        XCTAssertEqual(notes.compactMap { $0["url_citation"]?["start_index"]?.intValue }, [2, 3, 1])
        XCTAssertEqual(notes.compactMap { $0["url_citation"]?["end_index"]?.intValue }, [3, 4, 2])
    }

    func testShortDecodedPartsConsumeTheirBackingStorageAndOverflowReleasesPendingFrames() throws {
        let chunk = GeminiDecodedChunk(
            parts: Array(repeating: GeminiPartDecoded(text: "x"), count: 256), hasCandidate: true, wireByteCount: 3_000
        )
        XCTAssertGreaterThanOrEqual(chunk.queuedByteCount, 256 * MemoryLayout<GeminiPartDecoded>.stride + 3_000)
        let pool = StreamBufferBudget.Pool()
        let budget = StreamBufferBudget(pool: pool, limit: 2 * chunk.queuedByteCount - 1)
        let pending = try budget.enqueue(chunk)
        XCTAssertEqual(pool.currentBytes, chunk.queuedByteCount)
        XCTAssertThrowsError(try budget.enqueue(chunk)) { XCTAssertTrue($0 is StreamBufferBudget.Overflow) }
        XCTAssertEqual(pool.currentBytes, 0)
        XCTAssertThrowsError(try pending.read())
    }

    func testUsageFramesCannotPostponeHeartbeatOrDisappearOnTimeout() async throws {
        let (source, sender) = GenerationStream.makeStream()
        let relay = GenerationRelay(source, preHeaderDeadline: nil, interval: .seconds(25), keepalive: true)
        defer { sender.finish(); relay.cancel() }
        let converter = APIConverters.OpenAIStreamConverter(requestedModel: "sample", upstreamModel: "sample")
        let budget = StreamBufferBudget()
        for n in 1...2 {
            sender.yield(try budget.enqueue(GeminiDecodedChunk(usageMetadata: GeminiUsageMetadata(totalTokenCount: n))))
        }
        let first = try await relay.receive(headersSent: true, committedEarly: false, emittedAny: true, lastWrite: .now)
        guard case .element(let metadata) = first else { return XCTFail("Missing usage") }
        XCTAssertNil(converter.convert(metadata))
        let pulse = try await relay.receive(
            headersSent: true, committedEarly: false, emittedAny: true, lastWrite: .now - .seconds(26)
        )
        guard case .timedOut = pulse else { return XCTFail("An overdue heartbeat must precede queued metadata") }
        let next = try await relay.receive(headersSent: true, committedEarly: false, emittedAny: true, lastWrite: .now)
        guard case .element(let remaining) = next else { return XCTFail("Missing queued usage") }
        XCTAssertEqual(remaining.usageMetadata?.totalTokenCount, 2)
    }
}
