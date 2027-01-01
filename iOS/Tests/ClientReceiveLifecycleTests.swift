import Foundation
import XCTest
@testable import GGGateway

final class ClientReceiveLifecycleTests: XCTestCase {
    private func receiving(requestBytes: Int = 0) throws -> ClientDisconnectWatch {
        let watch = ClientDisconnectWatch(slots: ReceiveSlots())
        watch.configure(requestBytes: requestBytes, storageMB: 1) { _ in }
        watch.identify("request")
        try watch.arm()
        return watch
    }

    func testDisconnectDuringSetupOrUploadCannotStartARequestLater() throws {
        let watch = try receiving()
        let upload = try watch.prepareTransport(wireBytes: 32)
        let cancelled = expectation(description: "cancel queued transport")
        watch.bindUpstreamCancellation { cancelled.fulfill() }
        XCTAssertTrue(upload.canSend)
        XCTAssertTrue(watch.markPeerClosed())
        wait(for: [cancelled], timeout: 1)
        XCTAssertFalse(upload.canSend)
        upload.didSend()
        XCTAssertFalse(watch.detach())
        XCTAssertThrowsError(try watch.prepareTransport(wireBytes: 32))

        let stalled = try receiving()
        let queued = try stalled.prepareTransport(wireBytes: 32)
        XCTAssertTrue(stalled.markPeerClosed(.writeFailed))
        XCTAssertFalse(queued.canSend)
    }

    func testOnlyCurrentUploadMayDetachAndDetachedFailureCannotRetry() throws {
        let watch = try receiving()
        defer { watch.finish() }
        let first = try watch.prepareTransport(wireBytes: 32)
        first.didSend()
        XCTAssertTrue(watch.finishTransport())
        let retry = try watch.prepareTransport(wireBytes: 32)
        first.didSend()
        XCTAssertFalse(watch.detach())
        retry.didSend()
        XCTAssertFalse(watch.markPeerClosed())
        XCTAssertTrue(watch.isDetached)
        XCTAssertFalse(watch.finishTransport())
        XCTAssertThrowsError(try watch.prepareTransport(wireBytes: 32))
    }

    func testTerminalDeliveryWinsOverSimultaneousOrLaterClose() throws {
        for closeDuringWrite in [true, false] {
            let watch = try receiving()
            try watch.prepareTransport(wireBytes: 32).didSend()
            watch.disarm()
            if closeDuringWrite { XCTAssertFalse(watch.markPeerClosed(.connectionFailed)) }
            XCTAssertTrue(watch.delivered())
            if closeDuringWrite {
                XCTAssertThrowsError(try watch.arm())
            } else {
                try watch.arm()
                XCTAssertTrue(watch.markPeerClosed())
            }
            XCTAssertFalse(watch.isDetached)
            XCTAssertFalse(watch.detach())
        }

        let detached = try receiving()
        defer { detached.finish() }
        try detached.prepareTransport(wireBytes: 32).didSend()
        detached.disarm()
        XCTAssertFalse(detached.markPeerClosed(.writeFailed))
        XCTAssertFalse(detached.delivered(), "a skipped write does not prove delivery")
    }

    func testServiceStopPreservesOriginalDisconnect() throws {
        let watch = try receiving()
        defer { watch.finish() }
        try ClientDisconnectWatch.$current.withValue(watch) {
            XCTAssertEqual(ClientDisconnectWatch.interruptedStatus(serviceStopped: true), 503)
            try watch.prepareTransport(wireBytes: 32).didSend()
            XCTAssertFalse(watch.markPeerClosed())
            XCTAssertEqual(ClientDisconnectWatch.interruptedStatus(serviceStopped: true), 499)
            XCTAssertEqual(ClientDisconnectWatch.interruptedStatus(serviceStopped: false), 499)
        }
    }

    func testBothResponseBodiesCountAgainstCaptureBudget() throws {
        let watch = ClientDisconnectWatch(slots: ReceiveSlots())
        defer { watch.finish() }
        watch.configure(requestBytes: 2496 * 1024, storageMB: 5) { _ in }
        watch.identify("large")
        try watch.arm()
        try watch.prepareTransport(wireBytes: 2496 * 1024).didSend()
        try watch.checkCapture(bytes: 100 * 1024)
        try watch.checkUpstream(retainedResponseBytes: 100 * 1024)
        XCTAssertTrue(watch.markPeerClosed())
        XCTAssertFalse(watch.isDetached)
    }

    func testRetryReplacesAttemptButContinuationRetainsPreviousResponse() throws {
        let rounds = UpstreamCaptureCollector()
        let watch = try receiving(requestBytes: (1 << 20) - 26)
        defer { watch.finish() }
        rounds.setWireBody("failed")
        try watch.prepareTransport(wireBytes: rounds.retainedWireBytes).didSend()
        rounds.appendUpstreamData(Data(repeating: 65, count: 100))
        try watch.checkUpstream(retainedResponseBytes: rounds.retainedResponseBytes)
        try watch.endTransport()

        rounds.beginAttempt()
        rounds.setWireBody("first")
        try watch.prepareTransport(wireBytes: rounds.retainedWireBytes,
                                   retainedResponseBytes: rounds.retainedResponseBytes).didSend()
        rounds.appendUpstreamData(Data("12345678".utf8))
        try watch.endTransport()
        rounds.finishRound()
        rounds.setWireBody("next")
        XCTAssertEqual(rounds.retainedResponseBytes, 8)
        try watch.prepareTransport(wireBytes: rounds.retainedWireBytes,
                                   retainedResponseBytes: rounds.retainedResponseBytes).didSend()
        try watch.checkCapture(bytes: 7)
        XCTAssertFalse(watch.markPeerClosed())
        XCTAssertTrue(watch.isDetached)
        rounds.appendUpstreamData(Data("more".utf8))
        XCTAssertEqual(rounds.retainedResponseBytes, 10)
        XCTAssertThrowsError(try watch.checkUpstream(retainedResponseBytes: rounds.retainedResponseBytes))
    }

    func testChunkPreviewsConsumeStorageButNotTheClientFieldLimit() throws {
        var capture = ResponseCaptureBuffer()
        capture.appendClientFrame("x") { "1234" }
        XCTAssertEqual(capture.retainedChunkBytes, 4)
        let watch = try receiving(requestBytes: (1 << 20) - 12)
        defer { watch.finish() }
        try watch.prepareTransport(wireBytes: 7).didSend()
        try watch.checkCapture(bytes: capture.clientByteCount, chunks: capture.retainedChunkBytes)
        XCTAssertTrue(watch.markPeerClosed())
        XCTAssertFalse(watch.isDetached)
    }

    func testCaptureLimitStopsOnlyDisconnectedRequests() throws {
        let tooLarge = try receiving(requestBytes: 1 << 20)
        try tooLarge.prepareTransport(wireBytes: 10).didSend()
        XCTAssertTrue(tooLarge.markPeerClosed())

        let rounds = UpstreamCaptureCollector()
        rounds.setWireBody("first")
        rounds.finishRound()
        rounds.setWireBody("second")
        XCTAssertEqual(rounds.retainedWireBytes, 11)
        let outOfSpace = try receiving(requestBytes: (1 << 20) - 10)
        try outOfSpace.prepareTransport(wireBytes: rounds.retainedWireBytes).didSend()
        XCTAssertTrue(outOfSpace.markPeerClosed())

        var buffer = ResponseCaptureBuffer(maxBytes: 4 * 32)
        buffer.appendClientFrame(String(repeating: "x", count: 32))
        let online = try receiving()
        try online.prepareTransport(wireBytes: 32).didSend()
        let detached = try receiving()
        defer { detached.finish() }
        try detached.prepareTransport(wireBytes: 32).didSend()
        let cancelled = expectation(description: "stop oversized detached response")
        detached.bindUpstreamCancellation { cancelled.fulfill() }
        XCTAssertFalse(detached.markPeerClosed())
        try detached.checkCapture(bytes: buffer.clientByteCount, truncated: buffer.clientDataTruncated)
        buffer.appendClientFrame("x")
        try online.checkCapture(bytes: buffer.clientByteCount, truncated: buffer.clientDataTruncated)
        XCTAssertTrue(online.markPeerClosed())
        XCTAssertThrowsError(try detached.checkCapture(bytes: buffer.clientByteCount, truncated: buffer.clientDataTruncated))
        wait(for: [cancelled], timeout: 1)
    }

    func testRelayCannotTurnCancelledContinuationIntoSuccessfulEOF() async throws {
        for emitted in [false, true] {
            let watch = try receiving()
            defer { watch.finish() }
            try watch.prepareTransport(wireBytes: 32).didSend()
            let (stream, continuation) = GenerationStream.makeStream()
            let relay = GenerationRelay(stream, preHeaderDeadline: nil, interval: .zero, keepalive: false)
            defer { relay.cancel() }
            if emitted {
                let part = GeminiDecodedChunk(parts: [.init(text: "partial")], hasCandidate: true)
                continuation.yield(try StreamBufferBudget().enqueue(part))
                guard case .element = try await relay.receive(headersSent: false, committedEarly: false, emittedAny: false)
                else { return XCTFail("missing partial output") }
            }
            XCTAssertFalse(watch.markPeerClosed())
            do {
                try watch.endTransport()
                XCTFail("continuation must be blocked")
            } catch {
                continuation.finish(throwing: error)
            }
            do {
                _ = try await relay.receive(headersSent: emitted, committedEarly: false, emittedAny: emitted)
                XCTFail("missing cancellation")
            } catch is CancellationError {}
        }
    }

    func testBufferedCaptureCountsOnlyRetainedDataAndStoresBoundedWirePrefix() throws {
        var capture = ResponseCaptureBuffer(maxBytes: 4 * 512)
        let payload = String(repeating: "a", count: 1 << 20)
        let audio = GeminiDecodedChunk(parts: [.init(inlineData: ("audio/mpeg", payload))], hasCandidate: true)
        XCTAssertEqual(capture.countBufferedContent(audio, kind: .openAI), 0)
        let image = GeminiDecodedChunk(parts: [.init(inlineData: ("image/png", payload))], finishReason: "STOP", hasCandidate: true)
        XCTAssertEqual(capture.countBufferedContent(image, kind: .gemini), payload.utf8.count)
        let json = image.toGeminiJSONValue()
        let data = try json.encodedData()
        let prefix = ResponseCaptureBuffer.ClientBody(data, limit: capture.fieldLimit)
        XCTAssertEqual(prefix.data, data.prefix(capture.fieldLimit))
        XCTAssertTrue(prefix.truncated)
        let preview = capture.captureClientResponse(json, raw: prefix)
        XCTAssertTrue(preview.contains("STOP"))
        XCTAssertLessThanOrEqual(preview.utf8.count, capture.fieldLimit)
        XCTAssertTrue(capture.clientRawResponse.hasSuffix(CaptureText.truncationNotice))
    }
}
