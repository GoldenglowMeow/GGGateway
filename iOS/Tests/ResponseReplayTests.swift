import Foundation
import XCTest
@testable import GGGateway

final class ResponseReplayTests: XCTestCase {
    @MainActor
    func testOneShotSelectionIsBoundToTheOriginalKeyAndStream() async throws {
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: directory) }
        let store = RawTrafficStore(directory: directory, maxStorageMB: 1, retentionHours: 24)
        let replay = ResponseReplay(captures: store)
        var key = LocalAccessKey(name: "client")
        let body = "data: {\"choices\":[{\"delta\":{\"content\":\"hello\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"
        let metadata = ReplayMetadata(keyID: key.id, keyVersion: key.id, delivery: .sse, complete: true, hasTools: false)
        store.saveCapture(invocationID: "original", category: .chat, method: "POST", clientPath: "/v1/chat/completions",
                          protocolKind: .openAI, model: "model-search-high", stream: true, httpStatus: 499, durationMs: 42,
                          clientRequestBody: "{}", clientRawResponse: ": keepalive\n\n" + body, errorMessage: nil, replay: metadata)
        _ = await store.loadEntry(id: "flush")
        let source = try XCTUnwrap(store.summaries.first)
        let entry = await store.loadPreview(id: source.id)
        XCTAssertEqual(try entry?.replayBody(for: source), body)
        replay.update(running: true, keys: [key])
        let preview = try await replay.preview(source)
        XCTAssertEqual(preview.excerpt, "hello")
        try replay.arm(preview)
        let ticket = try XCTUnwrap(replay.pending)
        func record(_ delivery: RequestRecord.Delivery) -> RequestRecord {
            RequestRecord(id: "new", startedAt: .now, quotaDay: "", protocolKind: .openAI, path: "", model: source.model,
                          upstreamModel: "", thinkingLevel: nil, disableThinking: false, delivery: delivery,
                          clientUserAgent: nil, apiKeyID: key.id)
        }
        XCTAssertNil(replay.claim(ticket.id, record: record(.sync), version: key.id))
        XCTAssertNil(replay.claim(ticket.id, record: record(.sse), version: "wrong"))
        key.name = "renamed"
        replay.update(running: true, keys: [key])
        XCTAssertEqual(replay.pending?.keyName, key.name)
        XCTAssertEqual(replay.claim(ticket.id, record: record(.sse), version: key.id), source)
        XCTAssertNil(replay.claim(ticket.id, record: record(.sse), version: key.id))
        try replay.arm(preview)
        key.version = UUID().uuidString
        replay.update(running: true, keys: [key])
        XCTAssertNil(replay.pending)
        XCTAssertThrowsError(try replay.arm(preview))
    }

    @MainActor
    func testOldRecordsAreIneligibleAndHeartbeatsAreNotReplayed() async throws {
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: directory) }
        let store = RawTrafficStore(directory: directory, maxStorageMB: 1, retentionHours: 24)
        let meta = ReplayMetadata(keyID: "one", keyVersion: "one", delivery: .jsonStream, complete: true, hasTools: false)
        var frames = GeminiStreamFrames(sse: false)
        let output = #"{"candidates":[{"finishReason":"STOP"}]}"#
        let pulse = String(frames.heartbeat().dropFirst())
        let nested = #"{"candidates":[{"content":{"parts":[{"functionCall":{"args":{"items":[\#(pulse),{"text":"a\"b,[]"}]}}}]}}]}"#
        frames = GeminiStreamFrames(sse: false)
        let raw = frames.heartbeat() + frames.heartbeat() + frames.item(nested) + frames.item(output) + frames.heartbeat() + frames.end
        for id in ["old", "new"] {
            store.saveCapture(invocationID: id, category: .chat, method: "POST", clientPath: "/",
                              protocolKind: .gemini, model: "model", stream: true, httpStatus: 200, durationMs: 42,
                              clientRequestBody: "{}", clientRawResponse: raw, errorMessage: nil, replay: id == "old" ? nil : meta)
        }
        _ = await store.loadEntry(id: "flush")
        let old = try XCTUnwrap(store.summaries.first { $0.invocationID == "old" })
        let oldEntry = await store.loadPreview(id: old.id)
        let original = try XCTUnwrap(oldEntry)
        XCTAssertThrowsError(try original.replayBody(for: old))
        let new = try XCTUnwrap(store.summaries.first { $0.invocationID == "new" })
        let entry = await store.loadPreview(id: new.id)
        XCTAssertEqual(try entry?.replayBody(for: new), "[" + nested + "," + output + "]")
    }

    func testUnspecifiedPromptFeedbackNeedsAnActualTerminalFrame() {
        let partial = #"{"promptFeedback":{"blockReason":"BLOCK_REASON_UNSPECIFIED"}}"#
        let terminal = #"{"candidates":[{"finishReason":"STOP"}]}"#
        let blocked = #"{"promptFeedback":{"blockReason":"SAFETY"}}"#
        let examples: [(String, RequestRecord.Delivery)] = [
            (partial, .sync), ("data: \(partial)\n\n", .sse), ("[\(partial)]", .jsonStream)
        ]
        for (raw, delivery) in examples {
            XCTAssertFalse(ReplayMetadata.isComplete(raw, protocolKind: .gemini, delivery: delivery))
            XCTAssertFalse(ReplayMetadata.isComplete(raw, protocolKind: .gemini, delivery: delivery,
                                                     finish: "BLOCK_REASON_UNSPECIFIED"))
            XCTAssertTrue(ReplayMetadata.isComplete(raw.replacingOccurrences(of: partial, with: blocked),
                                                    protocolKind: .gemini, delivery: delivery))
        }
        let sse = "data: \(partial)\n\ndata: \(terminal)\n\n"
        XCTAssertTrue(ReplayMetadata.isComplete(sse, protocolKind: .gemini, delivery: .sse))
    }

    func testSharedStatelessReplay() throws {
        let url = try XCTUnwrap(Bundle(for: Self.self).url(forResource: "stateless-replay", withExtension: "json"))
        let cases = try XCTUnwrap(JSONValue.parse(Data(contentsOf: url)).arrayValue)
        for row in cases {
            let label = try XCTUnwrap(row["name"]?.stringValue)
            let kind = try XCTUnwrap(APIProtocolKind(rawValue: row["protocol"]?.stringValue ?? ""))
            let raw = try XCTUnwrap(row["raw"]?.stringValue)
            let valid = try XCTUnwrap(row["valid"]?.boolValue)
            XCTAssertEqual(ReplayMetadata.isComplete(raw, protocolKind: kind, delivery: .sse), valid, label)
        }
    }

    func testProtocolTerminalFieldsAndIncompleteResponses() {
        for status in ["completed", "incomplete", "failed", "in_progress"] {
            let raw = "{\"status\":\"\(status)\"}"
            let allowed = status == "completed" || status == "incomplete"
            for finish in [nil, status] {
                XCTAssertEqual(ReplayMetadata.isComplete(raw, protocolKind: .responses, delivery: .sync, finish: finish), allowed)
            }
        }
        XCTAssertTrue(ReplayMetadata.isComplete(#"{"status":"requires_action"}"#, protocolKind: .interactions, delivery: .sync))
        XCTAssertFalse(ReplayMetadata.isComplete("data: {}\n\ndata: [DONE]\n\n", protocolKind: .openAI, delivery: .sse))
        let missing = #"{"candidates":[{"content":{"parts":[{"functionCall":{"args":{"finishReason":"STOP"}}}]}}]}"#
        let terminal = #"{"candidates":[{"finishReason":"MAX_TOKENS"}]}"#
        let block = #"{"promptFeedback":{"blockReason":"SAFETY"}}"#
        for body in [missing, terminal, block] {
            for (raw, mode) in [(body, RequestRecord.Delivery.sync), ("[\(body)]", .jsonStream), ("data: \(body)\n\n", .sse)] {
                XCTAssertEqual(ReplayMetadata.isComplete(raw, protocolKind: .gemini, delivery: mode), body != missing)
            }
        }
    }

    @MainActor
    func testRetentionBoundsPendingReplayBeforePhysicalPrune() async throws {
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: directory) }
        let store = RawTrafficStore(directory: directory, maxStorageMB: 1, retentionHours: 2)
        let key = LocalAccessKey(name: "client")
        let meta = ReplayMetadata(keyID: key.id, keyVersion: key.id, delivery: .sync, complete: true, hasTools: false)
        store.saveCapture(invocationID: "original", category: .chat, method: "POST", clientPath: "/",
                          protocolKind: .responses, model: "model", stream: false, httpStatus: 200, durationMs: 42,
                          clientRequestBody: "{}", clientRawResponse: #"{"status":"completed"}"#, errorMessage: nil, replay: meta)
        _ = await store.loadEntry(id: "flush")
        let source = try XCTUnwrap(store.summaries.first)
        var clock = source.createdAt.addingTimeInterval(3_598)
        let replay = ResponseReplay(captures: store, now: { clock })
        replay.update(running: true, keys: [key])
        let preview = try await replay.preview(source)
        store.updatePolicy(maxStorageMB: 1, retentionHours: 1)
        try replay.arm(preview)
        let item = try XCTUnwrap(replay.pending)
        XCTAssertLessThanOrEqual(item.expires, ContinuousClock.now + .seconds(2))
        clock = source.createdAt.addingTimeInterval(3_600)
        let record = RequestRecord(id: "new", startedAt: .now, quotaDay: "", protocolKind: .responses, path: "", model: source.model,
                                   upstreamModel: "", thinkingLevel: nil, disableThinking: false, delivery: .sync,
                                   clientUserAgent: nil, apiKeyID: key.id)
        XCTAssertNil(replay.claim(item.id, record: record, version: key.id))
        XCTAssertNil(replay.pending)
        XCTAssertThrowsError(try replay.arm(preview))
        do {
            _ = try await replay.preview(source)
            XCTFail("expired capture should not be previewed")
        } catch ReplayError.unavailable {}
        XCTAssertTrue(store.summaries.contains { $0.id == source.id })
    }

    func testOnlySubmittedTransportCanDetachAndSlotsAreReleased() throws {
        let slots = ReceiveSlots()
        let watches = (0..<5).map { _ in ClientDisconnectWatch(slots: slots) }
        for watch in watches {
            watch.configure { _ in }
            watch.identify(UUID().uuidString)
            XCTAssertFalse(watch.detach())
            try watch.beginTransport()
        }
        for watch in watches.prefix(4) {
            XCTAssertTrue(watch.detach())
            XCTAssertTrue(watch.detach())
            XCTAssertThrowsError(try watch.endTransport())
            XCTAssertThrowsError(try watch.beginTransport())
        }
        XCTAssertFalse(watches[4].detach())
        watches[0].finish()
        XCTAssertTrue(watches[4].detach())
        for watch in watches { watch.finish() }
    }
}
