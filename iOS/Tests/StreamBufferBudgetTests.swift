import Foundation
import XCTest
@testable import GGGateway

final class StreamBufferBudgetTests: XCTestCase {
    func testGeminiHeartbeatsPreserveArrayFramingOnSuccessAndError() throws {
        var json = GeminiStreamFrames(sse: false)
        XCTAssertEqual(json.end, "[]")
        let prefix = json.heartbeat()
        let content = json.item(#"{"responseId":"test"}"#)
        let heartbeat = json.heartbeat()
        let rows = try XCTUnwrap(JSONValue.parse(prefix + content + heartbeat + json.end).arrayValue)
        XCTAssertEqual(rows.count, 3)
        XCTAssertEqual(rows.first?["candidates"]?[0]?["content"]?["parts"]?[0]?["text"], .string(""))
        XCTAssertEqual(rows[1]["responseId"], .string("test"))
        let error = try JSONValue.parse(prefix + json.error(#"{"error":{"code":502}}"#))
        XCTAssertEqual(error[1]?["error"]?["code"], .int(502))
        var sse = GeminiStreamFrames(sse: true)
        XCTAssertEqual(sse.heartbeat(), ": keepalive\n\n")
        XCTAssertEqual(sse.error("{}"), "data: {}\n\n")
    }

    func testOneChargeSurvivesTransferAndIsReturnedAfterLastReference() throws {
        let pool = StreamBufferBudget.Pool(limit: 1024)
        let budget = StreamBufferBudget(pool: pool, limit: 1024)
        var pending: QueuedFrame? = try budget.enqueue(GeminiDecodedChunk(wireByteCount: 512))
        var transferred = pending
        pending = nil
        XCTAssertEqual(pool.currentBytes, 1024)
        XCTAssertEqual(try transferred?.read().wireByteCount, 512)
        XCTAssertEqual(pool.currentBytes, 0)
        XCTAssertThrowsError(try transferred?.read())
        transferred = nil
        XCTAssertEqual(pool.currentBytes, 0)
    }

    func testRawReservationIsReleasedBeforeEnqueueingDecodedFrame() throws {
        let pool = StreamBufferBudget.Pool()
        // Keep this test tight enough to detect double counting the same payload.
        let budget = StreamBufferBudget(pool: pool, limit: 32 * 1024 * 1024)
        let raw = try budget.enqueue(Data(count: 16 * 1024 * 1024 - 12))
        let data = try raw.read()
        XCTAssertEqual(pool.currentBytes, 0)
        let decoded = try budget.enqueue(GeminiDecodedChunk(wireByteCount: data.count - 10))
        withExtendedLifetime(raw) {
            XCTAssertEqual(pool.currentBytes, data.count - 10 + 512)
        }
        XCTAssertEqual(try decoded.read().wireByteCount, data.count - 10)
        XCTAssertNil(budget.failure)
    }

    func testOverloadedRequestsFreeTheirBuffersBeforeAnyClientRead() async throws {
        let pool = StreamBufferBudget.Pool()
        let a = StreamBufferBudget(pool: pool)
        let b = StreamBufferBudget(pool: pool)
        let (firstStream, firstSource) = GenerationStream.makeStream()
        let (secondStream, secondSource) = GenerationStream.makeStream()
        let first = GenerationRelay(firstStream, preHeaderDeadline: nil, interval: .zero, keepalive: false)
        let second = GenerationRelay(secondStream, preHeaderDeadline: nil, interval: .zero, keepalive: false)
        defer { first.cancel(); second.cancel() }
        let chunk = GeminiDecodedChunk(wireByteCount: 8 * 1024 * 1024 - 512)
        for _ in 0..<8 {
            firstSource.yield(try a.enqueue(chunk))
            secondSource.yield(try b.enqueue(chunk))
        }
        XCTAssertEqual(pool.currentBytes, 128 * 1024 * 1024)
        XCTAssertThrowsError(try StreamBufferBudget(pool: pool).enqueue(Data([1])))
        XCTAssertThrowsError(try a.enqueue(Data([1])))
        XCTAssertEqual(a.failure?.requestBytes, 64 * 1024 * 1024)
        XCTAssertEqual(a.failure?.totalBytes, 128 * 1024 * 1024)
        XCTAssertEqual(pool.currentBytes, 64 * 1024 * 1024)
        XCTAssertThrowsError(try b.enqueue(chunk))
        XCTAssertEqual(pool.currentBytes, 0)
        // The slow clients and both producers still own their streams.
        let third = StreamBufferBudget(pool: pool)
        let next = try third.enqueue(Data([1]))
        firstSource.finish(throwing: a.failure)
        secondSource.finish(throwing: b.failure)
        for relay in [first, second] {
            do {
                _ = try await relay.receive(headersSent: true, committedEarly: false, emittedAny: true)
                XCTFail("discarded frames must not be delivered")
            } catch is StreamBufferBudget.Overflow {}
        }
        XCTAssertEqual(pool.currentBytes, 129)
        XCTAssertEqual(try next.read(), Data([1]))
        XCTAssertEqual(pool.currentBytes, 0)
    }

    func testNormalEndStillDrainsFramesInOrder() async throws {
        let budget = StreamBufferBudget()
        let (stream, source) = GenerationStream.makeStream()
        let relay = GenerationRelay(stream, preHeaderDeadline: nil, interval: .zero, keepalive: false)
        defer { relay.cancel() }
        for i in 1...100 { source.yield(try budget.enqueue(GeminiDecodedChunk(wireByteCount: i))) }
        source.finish()
        for i in 1...100 {
            guard case .element(let frame) = try await relay.receive(headersSent: true, committedEarly: false, emittedAny: true)
            else { return XCTFail("missing frame") }
            XCTAssertEqual(frame.wireByteCount, i)
        }
        guard case .closed = try await relay.receive(headersSent: true, committedEarly: false, emittedAny: true)
        else { return XCTFail("stream did not end") }
    }

    func testMixedFramesShareLimitAndFailureDoesNotAffectOtherRequests() throws {
        let pool = StreamBufferBudget.Pool(limit: 4096)
        let budget = StreamBufferBudget(pool: pool, limit: 1024)
        let other = StreamBufferBudget(pool: pool, limit: 1024)
        let raw = try budget.enqueue(Data(count: 384))
        let decoded = try budget.enqueue(GeminiDecodedChunk())
        XCTAssertThrowsError(try budget.enqueue(Data([1]))) { error in
            XCTAssertEqual((error as? StreamBufferBudget.Overflow)?.requestBytes, 1024)
        }
        XCTAssertThrowsError(try raw.read())
        XCTAssertThrowsError(try decoded.read())
        XCTAssertEqual(try other.enqueue(Data([2])).read(), Data([2]))
        XCTAssertNil(other.failure)
    }

    func testConcurrentRequestsSharePoolAndCancelledBuffersAreReleased() throws {
        let pool = StreamBufferBudget.Pool(limit: 1024)
        let a = StreamBufferBudget(pool: pool)
        let b = StreamBufferBudget(pool: pool)
        do {
            let frame = try a.enqueue(Data(count: 896))
            XCTAssertThrowsError(try b.enqueue(Data([1]))) { error in
                XCTAssertEqual((error as? StreamBufferBudget.Overflow)?.totalBytes, 1024)
            }
            XCTAssertEqual(try frame.read().count, 896)
            XCTAssertNil(a.failure)
        }
        XCTAssertEqual(pool.currentBytes, 0)
        let c = StreamBufferBudget(pool: pool)
        for _ in 0..<1000 {
            let f = try c.enqueue(Data(count: 896))
            XCTAssertEqual(try f.read().count, 896)
        }
        XCTAssertEqual(pool.currentBytes, 0)
    }

    func testDiscardingAnUnreadStreamFreesItsReservations() throws {
        let pool = StreamBufferBudget.Pool(limit: 4096)
        func abandonStream() throws {
            let budget = StreamBufferBudget(pool: pool)
            let (stream, continuation) = GenerationStream.makeStream()
            for _ in 0..<4 { continuation.yield(try budget.enqueue(GeminiDecodedChunk())) }
            continuation.finish()
            withExtendedLifetime(stream) { XCTAssertEqual(pool.currentBytes, 2048) }
        }
        try abandonStream()
        XCTAssertEqual(pool.currentBytes, 0)
    }

    func testRelayPreservesKeepaliveAndAbortsBeforeDrainingOverloadedBacklog() async throws {
        let budget = StreamBufferBudget(limit: 2048)
        let (stream, continuation) = GenerationStream.makeStream()
        let relay = GenerationRelay(stream, preHeaderDeadline: .now, interval: .milliseconds(1), keepalive: false)
        defer { relay.cancel() }
        guard case .timedOut = try await relay.receive(headersSent: false, committedEarly: false, emittedAny: false)
        else { return XCTFail("missing pre-header deadline") }
        guard case .timedOut = try await relay.receive(headersSent: true, committedEarly: true, emittedAny: false)
        else { return XCTFail("missing pre-content heartbeat") }
        continuation.yield(try budget.enqueue(GeminiDecodedChunk(wireByteCount: 100)))
        guard case .element(let first) = try await relay.receive(headersSent: true, committedEarly: true, emittedAny: false)
        else { return XCTFail("lost first frame") }
        XCTAssertEqual(first.wireByteCount, 100)
        continuation.yield(try budget.enqueue(GeminiDecodedChunk(wireByteCount: 101)))
        XCTAssertThrowsError(try budget.enqueue(Data(count: 2048)))
        continuation.finish(throwing: budget.failure)
        do {
            _ = try await relay.receive(headersSent: true, committedEarly: true, emittedAny: true)
            XCTFail("overflow must stop delivery")
        } catch is StreamBufferBudget.Overflow {}
    }

    func testRelayForwardsErrorsAndCancelsBeforeFirstFrame() async throws {
        enum Expected: Error { case failure }
        let (stream, continuation) = GenerationStream.makeStream()
        let relay = GenerationRelay(stream, preHeaderDeadline: nil, interval: .zero, keepalive: false)
        continuation.finish(throwing: Expected.failure)
        do {
            _ = try await relay.receive(headersSent: false, committedEarly: false, emittedAny: false)
            XCTFail("upstream error was lost")
        } catch Expected.failure {}
        relay.cancel()

        let (second, source) = GenerationStream.makeStream()
        let ended = expectation(description: "upstream cancelled")
        source.onTermination = { if case .cancelled = $0 { ended.fulfill() } }
        let pending = GenerationRelay(second, preHeaderDeadline: nil, interval: .zero, keepalive: false)
        pending.cancel()
        await fulfillment(of: [ended], timeout: 2)
    }
}
