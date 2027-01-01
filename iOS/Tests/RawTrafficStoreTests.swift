import Foundation
import XCTest
@testable import GGGateway

final class RawTrafficStoreTests: XCTestCase {
    func testResponseModesSkipADuplicateMergeAndSingleFragment() {
        let body = #"{"status":200}"#
        let response = CapturedResponse(merged: body, chunks: [body, CaptureText.truncationNotice], raw: body)
        XCTAssertEqual(response.modes, [.raw])
        XCTAssertEqual(response.mode(preferred: .merged), .raw)
        XCTAssertEqual(response.text(for: .raw, round: 1), body)

        let noBody = CapturedResponse(merged: "", chunks: [body], raw: "")
        XCTAssertEqual(noBody.modes, [.fragments])
        XCTAssertEqual(noBody.fragments, [body])
    }

    func testResponseModesPreserveDistinctFragmentsAndRawRounds() {
        let response = CapturedResponse(
            merged: #"{"text":"AB"}"#, chunks: [#"{"text":"A"}"#, #"{"text":"B"}"#, CaptureText.truncationNotice], raw: "",
            rounds: [
                RawCaptureUpstreamRound(number: 1, wireBody: "first request", rawResponse: "first response"),
                RawCaptureUpstreamRound(number: 2, wireBody: "second request", rawResponse: "second response")
            ]
        )
        XCTAssertEqual(response.modes, [.merged, .fragments, .raw])
        XCTAssertEqual(response.fragments.count, 2)
        XCTAssertTrue(response.hasTruncatedFragments)
        XCTAssertEqual(response.text(for: .raw, round: 2), "second response")
        XCTAssertTrue(response.text(for: .fragments, round: 1).contains("# 分片 2"))

        let interrupted = CapturedResponse(merged: "", chunks: response.fragments, raw: "data: error")
        XCTAssertEqual(interrupted.modes, [.fragments, .raw])
        XCTAssertEqual(interrupted.mode(preferred: .merged), .raw)
    }

    func testCaptureSyntaxHighlightsSSEAndJSONWithoutChangingText() {
        let source = "event: response\n" + #"data: {"text":"你好🌿 \"true\"","value":-1.25e+3,"ok":false,"items":[null,100]}"#
        let runs = CaptureSyntax.runs(in: source)
        XCTAssertEqual(runs.map(\.text).joined(), source)
        let colored = runs.filter { $0.kind != nil }
        XCTAssertEqual(colored.map(\.text), [
            "event:", "data:", #""text""#, #""你好🌿 \"true\"""#, #""value""#, "-1.25e+3", #""ok""#, "false", #""items""#, "null", "100"
        ])
        XCTAssertEqual(colored.compactMap(\.kind), [.marker, .marker, .key, .string, .key, .scalar, .key, .scalar, .key, .scalar, .scalar])
    }

    func testOversizedSavePreservesPriorCaptureAndItsIndex() async throws {
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: directory) }
        let store = RawTrafficStore(directory: directory, maxStorageMB: 1, retentionHours: 24)
        store.saveCapture(
            category: .chat, method: "POST", clientPath: "/v1/chat/completions", protocolKind: .openAI,
            model: "test", stream: false, httpStatus: 200, durationMs: 10,
            clientRequestBody: "", clientRawResponse: "first", errorMessage: nil
        )
        _ = await store.loadEntry(id: "flush")
        let files = try FileManager.default.contentsOfDirectory(at: directory, includingPropertiesForKeys: nil)
        let file = try XCTUnwrap(files.first { $0.pathExtension == "json" })
        let sidecar = file.deletingPathExtension().appendingPathExtension("summary")
        XCTAssertTrue(FileManager.default.fileExists(atPath: sidecar.path))
        #if os(iOS)
        XCTAssertEqual(try directory.resourceValues(forKeys: [.isExcludedFromBackupKey]).isExcludedFromBackup, true)
        #if !targetEnvironment(simulator)
        for url in [file, sidecar] {
            let attributes = try FileManager.default.attributesOfItem(atPath: url.path)
            XCTAssertEqual(attributes[.protectionKey] as? String, FileProtectionType.completeUntilFirstUserAuthentication.rawValue)
        }
        #endif
        #endif

        let oversized = String(repeating: "日", count: 400_000)
        store.saveCapture(
            category: .chat, method: "POST", clientPath: "/v1/chat/completions", protocolKind: .openAI,
            model: "test", stream: true, httpStatus: 200, durationMs: 10,
            clientRequestBody: oversized, clientRawResponse: oversized, clientMergedResponse: oversized, errorMessage: nil
        )
        let id = file.deletingPathExtension().lastPathComponent
        let saved = await store.loadEntry(id: id)
        XCTAssertEqual(saved?.clientRawResponse, "first")
        XCTAssertEqual(try FileManager.default.contentsOfDirectory(atPath: directory.path).count, 2)

        // A previous version wrote only the JSON file.
        try FileManager.default.removeItem(at: sidecar)
        let reopened = RawTrafficStore(directory: directory, maxStorageMB: 1, retentionHours: 24)
        let migrated = await reopened.loadEntry(id: id)
        XCTAssertEqual(migrated?.clientRawResponse, "first")
        XCTAssertTrue(FileManager.default.fileExists(atPath: sidecar.path))
        await reopened.clearAll()
        XCTAssertTrue(try FileManager.default.contentsOfDirectory(atPath: directory.path).isEmpty)
    }

    func testCorruptCapturesAndOrphanedSummariesAreCleanedUp() async throws {
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: directory) }
        let broken = directory.appendingPathComponent("broken.json")
        let sidecar = directory.appendingPathComponent("broken.summary")
        let orphan = directory.appendingPathComponent("orphan.summary")
        for url in [broken, sidecar, orphan] {
            try Data("{".utf8).write(to: url)
        }

        let store = RawTrafficStore(directory: directory, maxStorageMB: 1, retentionHours: 24)
        let missing = await store.loadEntry(id: "broken")
        XCTAssertNil(missing)
        XCTAssertTrue(try FileManager.default.contentsOfDirectory(atPath: directory.path).isEmpty)

        store.saveCapture(
            category: .chat, method: "POST", clientPath: "/v1/chat/completions", protocolKind: .openAI,
            model: "test", stream: false, httpStatus: 200, durationMs: 10,
            clientRequestBody: "", clientRawResponse: "body", errorMessage: nil
        )
        _ = await store.loadEntry(id: "flush")
        let file = try XCTUnwrap(FileManager.default.contentsOfDirectory(at: directory, includingPropertiesForKeys: nil).first { $0.pathExtension == "json" })
        let id = file.deletingPathExtension().lastPathComponent
        let size = try Data(contentsOf: file).count
        try Data(repeating: 0x7B, count: size).write(to: file, options: .atomic)
        let corrupt = await store.loadEntryData(id: id)
        XCTAssertNil(corrupt)
        XCTAssertTrue(try FileManager.default.contentsOfDirectory(atPath: directory.path).isEmpty)

        try Data("{}".utf8).write(to: orphan)
        await store.clearAll()
        XCTAssertFalse(FileManager.default.fileExists(atPath: orphan.path))
    }

    func testPreviewAndSelectedRequestRoundTripAcrossUTF8Boundaries() async throws {
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: directory) }
        let store = RawTrafficStore(directory: directory, maxStorageMB: 8, retentionHours: 24)
        let base = String(repeating: "a", count: CaptureFile.previewBytes + 3)
        let tail = String(repeating: "🙂中\n\\\"/\u{0001}", count: 18_000)
        let client = base + tail
        let first = base + "图" + tail
        let last = base + "照片" + tail
        store.saveCapture(
            category: .chat, method: "POST", clientPath: "/test", protocolKind: .openAI, model: "test",
            stream: true, httpStatus: 200, durationMs: 42, clientRequestBody: client, upstreamWireBody: last,
            upstreamRounds: [
                .init(number: 1, wireBody: first, rawResponse: "first"),
                .init(number: 7, wireBody: last, rawResponse: "last")
            ], clientRawResponse: "ok", errorMessage: nil
        )
        _ = await store.loadEntry(id: "flush")
        let file = try XCTUnwrap(try FileManager.default.contentsOfDirectory(at: directory, includingPropertiesForKeys: nil)
            .first { $0.pathExtension == "json" })
        let id = file.deletingPathExtension().lastPathComponent
        let reopened = RawTrafficStore(directory: directory, maxStorageMB: 8, retentionHours: 24)
        let loaded = await reopened.loadPreview(id: id)
        let preview = try XCTUnwrap(loaded)
        XCTAssertLessThanOrEqual(preview.clientRequestBody.utf8.count, CaptureFile.previewBytes + 4)
        XCTAssertFalse(preview.clientRequestBody.contains("\u{fffd}"))
        XCTAssertEqual(preview.upstreamRounds?.map(\.rawResponse), ["first", "last"])
        let clientCopy = await reopened.fullRequest(id: id, key: CaptureFile.client, prefix: preview.clientRequestBody)
        XCTAssertEqual(clientCopy, client)
        for round in try XCTUnwrap(preview.upstreamRounds) {
            let copy = await reopened.fullRequest(id: id, key: CaptureFile.round(round.number), prefix: round.wireBody)
            XCTAssertEqual(copy, round.number == 1 ? first : last)
        }
        let full = await reopened.loadEntry(id: id)
        XCTAssertEqual(full?.upstreamWireBody, last)
        XCTAssertEqual(full?.clientRequestBody, client)
        let exported = await reopened.loadEntryData(id: id)
        let json = try JSONSerialization.jsonObject(with: XCTUnwrap(exported)) as? [String: Any]
        XCTAssertEqual(json?["upstreamWireBody"] as? String, last)
        XCTAssertEqual(json?["clientRequestBody"] as? String, client)
        XCTAssertNil(json?["requestTails"])
        XCTAssertTrue(try FileManager.default.contentsOfDirectory(atPath: directory.path).allSatisfy { !$0.hasSuffix(".pending") })
    }

    private func largeCapture(in directory: URL) async throws -> (RawTrafficStore, URL) {
        let store = RawTrafficStore(directory: directory, maxStorageMB: 4, retentionHours: 24)
        store.saveCapture(
            category: .chat, method: "POST", clientPath: "/test", protocolKind: .openAI, model: "test",
            stream: true, httpStatus: 200, durationMs: 42, clientRequestBody: String(repeating: "A", count: 200_000),
            clientRawResponse: "ok", errorMessage: nil
        )
        _ = await store.loadEntry(id: "flush")
        let files = try FileManager.default.contentsOfDirectory(at: directory, includingPropertiesForKeys: nil)
        return (store, try XCTUnwrap(files.first { $0.pathExtension == "json" }))
    }

    func testTruncatedTailCannotSurviveIndexRebuildAsAValidPreview() async throws {
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: directory) }
        let (_, file) = try await largeCapture(in: directory)
        let data = try Data(contentsOf: file)
        let newline = try XCTUnwrap(data.firstIndex(of: 10))
        try data.prefix(newline + 32).write(to: file)
        let reopened = RawTrafficStore(directory: directory, maxStorageMB: 4, retentionHours: 24)
        let preview = await reopened.loadPreview(id: file.deletingPathExtension().lastPathComponent)
        XCTAssertNil(preview)
        XCTAssertTrue(try FileManager.default.contentsOfDirectory(atPath: directory.path).isEmpty)
    }

    func testCopyValidatesDamagedTailWithoutRemovingValidCaptureOnReadFailure() async throws {
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: directory) }
        let (store, file) = try await largeCapture(in: directory)
        let id = file.deletingPathExtension().lastPathComponent
        let preview = await store.loadPreview(id: id)
        let prefix = try XCTUnwrap(preview).clientRequestBody
        let wrongRound = await store.fullRequest(id: id, key: CaptureFile.round(7), prefix: prefix)
        XCTAssertNil(wrongRound)
        let moved = file.appendingPathExtension("unavailable")
        try FileManager.default.moveItem(at: file, to: moved)
        let unreadable = await store.fullRequest(id: id, key: CaptureFile.client, prefix: prefix)
        XCTAssertNil(unreadable)
        try FileManager.default.moveItem(at: moved, to: file)
        let restored = await store.fullRequest(id: id, key: CaptureFile.client, prefix: prefix)
        XCTAssertEqual(restored?.utf8.count, 200_000)

        // Keep valid JSON and the closing braces, but remove the required client tail.
        var damaged = try Data(contentsOf: file)
        let key = try XCTUnwrap(damaged.range(of: Data(#""client":"#.utf8)))
        damaged.replaceSubrange(key, with: Data(#""broken":"#.utf8))
        try damaged.write(to: file)
        let failedCopy = await store.fullRequest(id: id, key: CaptureFile.client, prefix: prefix)
        XCTAssertNil(failedCopy)
        XCTAssertTrue(try FileManager.default.contentsOfDirectory(atPath: directory.path).isEmpty)
        let removed = await store.loadPreview(id: id)
        XCTAssertNil(removed)
    }

    func testCancelledExportCleansUpBeforePresentationAndKeepsOtherExport() async throws {
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: false)
        defer { try? FileManager.default.removeItem(at: directory) }
        let first = try await CaptureExportFile.prepare("keep", filename: "same.txt", root: directory)
        let (stream, ready) = AsyncStream<URL>.makeStream()
        let pending = Task<Void, Error> {
            defer { ready.finish() }
            let file = try await CaptureExportFile.prepare("discard", filename: "same.txt", root: directory)
            defer { withExtendedLifetime(file) {} }
            ready.yield(file.url)
            try await Task.sleep(for: .seconds(30))
        }
        var iterator = stream.makeAsyncIterator()
        let value = await iterator.next()
        let second = try XCTUnwrap(value)
        XCTAssertNotEqual(first.url, second)
        pending.cancel()
        do {
            try await pending.value
            XCTFail("Expected cancellation before presentation")
        } catch is CancellationError {}
        XCTAssertFalse(FileManager.default.fileExists(atPath: second.deletingLastPathComponent().path))
        XCTAssertEqual(try String(contentsOf: first.url, encoding: .utf8), "keep")
    }

    func testEscapingCanExceedBudgetWithoutEvictingEarlierCapture() async throws {
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: directory) }
        let store = RawTrafficStore(directory: directory, maxStorageMB: 1, retentionHours: 24)
        for body in ["retained", String(repeating: "\"", count: 700_000)] {
            store.saveCapture(category: .chat, method: "POST", clientPath: "/test", protocolKind: .openAI,
                              model: "test", stream: false, httpStatus: 200, durationMs: 1,
                              clientRequestBody: body, clientRawResponse: "", errorMessage: nil)
        }
        _ = await store.loadEntry(id: "flush")
        let files = try FileManager.default.contentsOfDirectory(at: directory, includingPropertiesForKeys: nil)
        XCTAssertEqual(files.count, 2)
        let file = try XCTUnwrap(files.first { $0.pathExtension == "json" })
        let preview = await store.loadPreview(id: file.deletingPathExtension().lastPathComponent)
        XCTAssertEqual(preview?.clientRequestBody, "retained")
    }

    func testLargeRequestBodiesStayCompleteWhenSaved() async throws {
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: directory) }
        let collector = UpstreamCaptureCollector()
        let image = String(repeating: "/9j/", count: 180_000)
        let clientBody = "{\"contents\":[{\"parts\":[{\"inlineData\":{\"mimeType\":\"image/jpeg\",\"data\":\"\(image)\"}},{\"text\":\"图里的文字\"}]}]}"
        let wire = "[[\"image/jpeg\",\"\(image)\"],\"图里的文字\"]"
        collector.setWireBody(wire)
        collector.appendUpstreamData(Data("first response".utf8))
        collector.finishRound()
        collector.setWireBody(wire)
        let response = String(repeating: "é", count: CaptureText.fieldByteLimit / 2) + "🙂"
        collector.appendUpstreamData(Data(response.utf8))
        let snapshot = collector.snapshot()
        let store = RawTrafficStore(directory: directory, maxStorageMB: 5, retentionHours: 24)
        store.saveCapture(
            invocationID: "sample-invocation",
            category: .chat, method: "POST", clientPath: "/v1/chat/completions", protocolKind: .openAI,
            model: "test", stream: true, httpStatus: 200, durationMs: 10,
            clientRequestBody: clientBody, upstreamWireBody: snapshot.wireBody, upstreamRawResponse: snapshot.upstreamRawResponse,
            upstreamRounds: snapshot.upstreamRounds,
            clientRawResponse: "", errorMessage: nil
        )
        _ = await store.loadEntry(id: "flush")
        let file = try XCTUnwrap(FileManager.default.contentsOfDirectory(at: directory, includingPropertiesForKeys: nil).first { $0.pathExtension == "json" })
        let diskBytes = try Data(contentsOf: file).count
        let saved = await store.loadEntry(id: file.deletingPathExtension().lastPathComponent)
        XCTAssertEqual(saved?.invocationID, "sample-invocation")
        XCTAssertEqual(saved?.byteSize, diskBytes)
        XCTAssertEqual(store.summaries.first?.byteSize, diskBytes)
        XCTAssertEqual(saved?.clientRequestBody, clientBody)
        XCTAssertEqual(saved?.upstreamWireBody, wire)
        XCTAssertEqual(saved?.upstreamRounds?.map(\.wireBody), [wire, wire])
        XCTAssertEqual(saved?.upstreamRawResponse, snapshot.upstreamRawResponse)
        XCTAssertLessThanOrEqual(snapshot.upstreamRawResponse.utf8.count, CaptureText.fieldByteLimit)
        XCTAssertEqual(snapshot.upstreamRawResponse.components(separatedBy: CaptureText.truncationNotice).count, 2)
        XCTAssertFalse(snapshot.upstreamRawResponse.contains("\u{FFFD}"))
        let secondary = CaptureText.limited(snapshot.upstreamRawResponse, to: 1_024)
        XCTAssertEqual(secondary.components(separatedBy: CaptureText.truncationNotice).count, 2)
    }
}
