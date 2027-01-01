import Foundation
import XCTest
@testable import GGGateway

final class RecordStorageTests: XCTestCase {
    private func temporaryDirectory() throws -> URL {
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString, isDirectory: true)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true)
        addTeardownBlock { try? FileManager.default.removeItem(at: directory) }
        return directory
    }

    private func capture(createdAt: Date = .now, body: String = "{}") -> RawCaptureEntry {
        RawCaptureEntry(
            id: "\(Int64(createdAt.timeIntervalSince1970 * 1000))-11223344", invocationID: "call", createdAt: createdAt,
            category: .chat, method: "POST", clientPath: "/chat", protocolKind: "OpenAI", model: "test",
            accountLabel: "example", stream: false, httpStatus: 200, durationMs: 42, clientRequestHeaders: "",
            clientRequestBody: body, upstreamWireBody: "", upstreamRawResponse: "", upstreamRounds: nil,
            upstreamChunks: [], upstreamMergedResponse: "", clientRawResponse: "{}", clientChunks: [],
            clientMergedResponse: "", errorMessage: nil, byteSize: 0
        )
    }

    private func write(_ entry: RawCaptureEntry, to directory: URL) throws -> URL {
        let url = directory.appendingPathComponent("\(entry.id).json")
        let encoder = JSONEncoder()
        encoder.dateEncodingStrategy = .iso8601
        try encoder.encode(entry).write(to: url)
        return url
    }

    private func invocation(_ id: String, at date: Date, account: UUID) -> RequestRecord {
        var row = RequestRecord(
            id: id, startedAt: date, quotaDay: InvocationDay.key(at: date), protocolKind: .openAI, path: "/chat",
            model: "test", upstreamModel: "test", thinkingLevel: nil, disableThinking: false,
            delivery: .sse, clientUserAgent: nil
        )
        row.accountID = account
        return row
    }

    func testExpiredClearTargetCannotSwitchToCurrentLaunch() {
        let current = UUID()
        let previous = RuntimeLogLaunch(id: UUID(), startedAt: .now)
        let target = LogClearTarget(selectedLaunch: previous.id, currentLaunch: current)
        XCTAssertTrue(target.isAvailable(current: current, history: RuntimeLogHistory(launches: [previous])))
        XCTAssertFalse(target.isAvailable(current: current, history: RuntimeLogHistory()))
        XCTAssertEqual(target, .logs(previous.id))
        XCTAssertEqual(LogClearTarget(selectedLaunch: nil, currentLaunch: current), .logs(current))
        XCTAssertNotEqual(target, .captures)
    }

    func testLiveWindowCannotReintroduceArchivedLogsPastTheCutoff() async throws {
        let directory = try temporaryDirectory()
        let store = RuntimeLogStore(directory: directory)
        store.updatePolicy(isEnabled: true, maxStorageMB: 20, retentionDays: 30)
        let rows = [
            LogEntry(id: 1, timestamp: Date().addingTimeInterval(-172_800), level: .info, category: "test", message: "old"),
            LogEntry(id: 2, timestamp: .now, level: .info, category: "test", message: "fresh")
        ]
        rows.forEach(store.append)
        store.updatePolicy(isEnabled: true, maxStorageMB: 20, retentionDays: 1)
        let filter = RuntimeLogFilter(levels: [.info], query: "")
        let launch = store.currentLaunch.id
        let page = await store.page(launchID: launch, beforeID: nil, filter: filter, limit: 300)
        XCTAssertEqual(page.entries.map(\.id), [2])
        let url = directory.appendingPathComponent("export.txt")
        let count = try await store.export(to: url, launchID: launch, filter: filter, live: rows)
        XCTAssertEqual(count, 1)
        XCTAssertFalse(try String(contentsOf: url, encoding: .utf8).contains("old"))
    }

    func testReadOnlyDirectoryRetainsItsSummaryAndBytesAfterFailedClear() async throws {
        let directory = try temporaryDirectory()
        let item = capture()
        _ = try write(item, to: directory)
        let store = RawTrafficStore(directory: directory, maxStorageMB: 5, retentionHours: 1)
        _ = await store.loadPreview(id: item.id)
        let before = await MainActor.run { store.totalBytes }
        XCTAssertGreaterThan(before, 0)
        let manager = FileManager.default
        try manager.setAttributes([.posixPermissions: 0o500], ofItemAtPath: directory.path)
        defer { try? manager.setAttributes([.posixPermissions: 0o700], ofItemAtPath: directory.path) }
        guard !manager.isWritableFile(atPath: directory.path) else { throw XCTSkip("Directory is still writable") }
        let removed = await store.clearAll()
        XCTAssertFalse(removed)
        let entry = await store.loadEntry(id: item.id)
        XCTAssertNotNil(entry)
        let after = await MainActor.run { store.totalBytes }
        XCTAssertEqual(before, after)
    }

    func testFailedClearReportsFailureAndCanBeRetried() async throws {
        let directory = try temporaryDirectory()
        let item = capture()
        _ = try write(item, to: directory)
        let store = RawTrafficStore(directory: directory, maxStorageMB: 5, retentionHours: 1)
        let before = await store.loadPreview(id: item.id)
        XCTAssertNotNil(before)
        // Simulate a path that cannot be removed as an ordinary file. Never
        // remove directories recursively even if their names match a sidecar.
        let blocked = directory.appendingPathComponent("blocked.summary", isDirectory: true)
        try FileManager.default.createDirectory(at: blocked, withIntermediateDirectories: true)
        let first = await store.clearAll()
        XCTAssertFalse(first)
        XCTAssertTrue(FileManager.default.fileExists(atPath: blocked.path))
        let after = await store.contains(id: item.id)
        XCTAssertFalse(after)
        try FileManager.default.removeItem(at: blocked)
        let retried = await store.clearAll()
        XCTAssertTrue(retried)
        let bytes = await MainActor.run { store.totalBytes }
        XCTAssertEqual(bytes, 0)
    }

    func testIdleCaptureExpiresWithoutAWriteAndShortPreviewsCannotBeCopied() async throws {
        let directory = try temporaryDirectory()
        let item = capture(createdAt: Date().addingTimeInterval(-3_598))
        let url = try write(item, to: directory)
        let store = RawTrafficStore(directory: directory, maxStorageMB: 5, retentionHours: 1)
        let initial = await store.loadPreview(id: item.id)
        XCTAssertNotNil(initial)
        try await Task.sleep(for: .seconds(3))
        XCTAssertFalse(FileManager.default.fileExists(atPath: url.path))
        let preview = await store.loadPreview(id: item.id)
        let data = await store.loadEntryData(id: item.id)
        let copy = await store.fullRequest(id: item.id, key: CaptureFile.client, prefix: "{}")
        XCTAssertNil(preview)
        XCTAssertNil(data)
        XCTAssertNil(copy)
    }

    func testRecoveredPolicyPreservesFilesAndCountsRebuiltSummary() async throws {
        let directory = try temporaryDirectory()
        let item = capture(body: String(repeating: "a", count: 1_100_000))
        let url = try write(item, to: directory)
        let store = RawTrafficStore(directory: directory, maxStorageMB: 1, retentionHours: 1, pruneOnLoad: false)
        store.pruneExpired()
        _ = await store.loadPreview(id: "barrier")
        XCTAssertTrue(FileManager.default.fileExists(atPath: url.path))
        await store.updatePolicy(maxStorageMB: 2, retentionHours: 1)
        let loaded = await store.loadEntry(id: item.id)
        XCTAssertEqual(loaded?.clientRequestBody, item.clientRequestBody)
        let bytes = try XCTUnwrap(url.resourceValues(forKeys: [.fileSizeKey]).fileSize)
        let sidecar = url.deletingPathExtension().appendingPathExtension("summary")
        let summaryBytes = try XCTUnwrap(sidecar.resourceValues(forKeys: [.fileSizeKey]).fileSize)
        let reported = await MainActor.run { store.totalBytes }
        XCTAssertEqual(loaded?.byteSize, bytes)
        XCTAssertEqual(reported, Int64(bytes + summaryBytes))
    }

    func testSidecarWhichExceedsQuotaDoesNotEvictSmallerNeighbours() async throws {
        let directory = try temporaryDirectory()
        let older = capture(createdAt: Date().addingTimeInterval(-10))
        _ = try write(older, to: directory)
        let now = Date()
        let sample = try write(capture(createdAt: now, body: ""), to: directory)
        let overhead = try XCTUnwrap(sample.resourceValues(forKeys: [.fileSizeKey]).fileSize)
        let item = capture(createdAt: now, body: String(repeating: "a", count: 1_048_576 - overhead - 16))
        _ = try write(item, to: directory)
        let store = RawTrafficStore(directory: directory, maxStorageMB: 1, retentionHours: 1)
        let missing = await store.loadPreview(id: item.id)
        let retained = await store.loadPreview(id: older.id)
        XCTAssertNil(missing)
        XCTAssertNotNil(retained)
    }

    func testMissingUpstreamDataHasNoShareableValue() {
        let item = capture()
        XCTAssertNil(item.requestField(upstream: true, selectedRound: 1))
        XCTAssertEqual(item.requestField(upstream: false, selectedRound: 1)?.body, "{}")
        let empty = CapturedResponse(merged: "", chunks: [], raw: "")
        XCTAssertNil(empty.mode(preferred: .raw))
        let response = CapturedResponse(merged: "", chunks: [], raw: "{}")
        XCTAssertEqual(response.mode(preferred: .raw), .raw)
    }

    func testLiveModelMembershipAndExpirationFollowAttemptsButIgnoreTokenProgress() async {
        let store = InvocationStore(directory: nil, retain: false, retentionDays: 30)
        let first = UUID()
        let final = UUID()
        let date = Date().addingTimeInterval(-1_000)
        var row = invocation("live", at: date, account: first)
        let initial = InvocationModelScope(row)
        row.inputTokens = 100
        XCTAssertEqual(initial, InvocationModelScope(row))
        let filter = InvocationHistoryFilter(range: .last24Hours, accountID: final, model: "other")
        let before = await store.modelSummary(filter, live: [row])
        XCTAssertTrue(before.counts.isEmpty)
        row.accountID = final
        row.accountLabel = "Second"
        row.quotaAttempts = [
            QuotaAttemptRecord(accountID: first, accountLabel: "First", upstreamModel: "test", startedAt: date),
            QuotaAttemptRecord(accountID: final, accountLabel: "Second", upstreamModel: "test", startedAt: date)
        ]
        XCTAssertNotEqual(initial, InvocationModelScope(row))
        let after = await store.modelSummary(filter, live: [row, row])
        XCTAssertEqual(after.counts, ["test": 1])
        XCTAssertEqual(after.nextExpiration, date.addingTimeInterval(86_400))
        let search = await store.query(InvocationHistoryFilter(range: .all, text: "FIRST"), live: [row])
        XCTAssertEqual(search.records.map(\.id), ["live"])
    }

    func testResetLeavesExternalStatusAndSearchUntouched() {
        for status: RequestStatus? in [nil, .error, .success] {
            var filter = InvocationHistoryFilter(
                range: .custom, customStart: Date(), customEnd: Date(),
                accountID: UUID(), model: "test", status: status, text: "original"
            )
            filter.protocolKinds = [.openAI]
            XCTAssertGreaterThan(filter.activeFilterCount, 0)
            filter.resetFiltersKeepingSearch()
            XCTAssertEqual(filter, InvocationHistoryFilter(status: status, text: "original"))
            XCTAssertEqual(filter.activeFilterCount, 0)
            filter.resetFiltersKeepingSearch()
            XCTAssertEqual(filter.status, status)
            XCTAssertEqual(filter.text, "original")
        }
    }

    func testVisiblePrefixPreservesCountsAndACompletedRowReplacesItsLiveCounterpart() async {
        let account = UUID()
        let now = Date()
        let store = InvocationStore(directory: nil, retain: false, retentionDays: 30)
        var saved = invocation("saved", at: now, account: account)
        saved.status = .success
        store.append(saved)
        let exists = await store.contains(id: saved.id)
        XCTAssertTrue(exists)
        let filter = InvocationHistoryFilter(range: .all)
        let base = await store.query(filter)
        let live = invocation("live", at: now.addingTimeInterval(1), account: account)
        let duplicate = invocation("saved", at: now, account: account)
        let preview = base.merging(live: [duplicate, live, live], filter: filter, limit: 1)
        XCTAssertEqual(preview.records.map(\.id), ["live"])
        XCTAssertEqual(preview.statistics.counts.total, 2)
        XCTAssertEqual(preview.counts.succeeded, 1)
        XCTAssertEqual(preview.dayCounts.values.reduce(0, +), 2)
        let next = base.merging(live: [duplicate, live], filter: filter, limit: 2)
        XCTAssertEqual(next.records.map(\.id), ["live", "saved"])
        store.clear()
        let stillExists = await store.contains(id: saved.id)
        XCTAssertFalse(stillExists)
    }

    func testCaptureGroupingUsesTheSelectedCalendarAndLocalMidnight() async throws {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = try XCTUnwrap(TimeZone(identifier: "America/Los_Angeles"))
        let midnight = try XCTUnwrap(ISO8601DateFormatter().date(from: "2026-03-02T08:00:00Z"))
        func row(_ id: String, seconds: TimeInterval, category: RawCaptureCategory = .chat) -> RawCaptureSummary {
            RawCaptureSummary(
                id: id, invocationID: nil, createdAt: midnight.addingTimeInterval(seconds), category: category,
                method: "POST", clientPath: "/chat", protocolKind: "OpenAI", model: "test", accountLabel: "",
                stream: false, httpStatus: 200, durationMs: 1, byteSize: 100, errorMessage: nil
            )
        }
        let query = CaptureQuery(category: .chat, search: " TEST ", calendar: calendar)
        let groups = try await query.groups([row("first", seconds: 0), row("skip", seconds: 0, category: .control), row("second", seconds: -1)])
        XCTAssertEqual(groups.map(\.day), [midnight, calendar.startOfDay(for: midnight.addingTimeInterval(-1))])
        XCTAssertEqual(groups.flatMap(\.items).map(\.id), ["first", "second"])
    }
}
