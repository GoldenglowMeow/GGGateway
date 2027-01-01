import Combine
import Foundation

enum RawCaptureCategory: String, Codable, CaseIterable, Sendable {
    case chat
    case control

    var displayName: String {
        switch self {
        case .chat: return "对话请求"
        case .control: return "其他请求"
        }
    }
}

struct RawCaptureSummary: Identifiable, Codable, Equatable, Sendable {
    let id: String
    let invocationID: String?
    let createdAt: Date
    // Keep the original ISO date for older versions. It loses fractional
    // seconds, so the sidecar also records the exact capture time.
    private let creationSeconds: TimeInterval
    let category: RawCaptureCategory
    let method: String
    let clientPath: String
    let protocolKind: String
    let model: String
    let accountLabel: String
    let stream: Bool
    let httpStatus: Int
    let durationMs: Int
    var byteSize: Int
    let replay: ReplayMetadata?
    var errorMessage: String?

    var formattedSize: String {
        ByteCountFormatter.string(fromByteCount: Int64(byteSize), countStyle: .file)
    }

    init(
        id: String,
        invocationID: String?,
        createdAt: Date,
        category: RawCaptureCategory,
        method: String,
        clientPath: String,
        protocolKind: String,
        model: String,
        accountLabel: String,
        stream: Bool,
        httpStatus: Int,
        durationMs: Int,
        byteSize: Int,
        errorMessage: String?,
        replay: ReplayMetadata? = nil
    ) {
        self.id = id
        self.invocationID = invocationID
        self.createdAt = createdAt
        creationSeconds = createdAt.timeIntervalSinceReferenceDate
        self.category = category
        self.method = method
        self.clientPath = clientPath
        self.protocolKind = protocolKind
        self.model = model
        self.accountLabel = accountLabel
        self.stream = stream
        self.httpStatus = httpStatus
        self.durationMs = durationMs
        self.replay = replay
        self.byteSize = byteSize
        self.errorMessage = errorMessage
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        id = try c.decode(String.self, forKey: .id)
        invocationID = try c.decodeIfPresent(String.self, forKey: .invocationID)
        let date = try c.decode(Date.self, forKey: .createdAt)
        if let precise = try c.decodeIfPresent(TimeInterval.self, forKey: .creationSeconds),
           abs(precise - date.timeIntervalSinceReferenceDate) < 1 {
            createdAt = Date(timeIntervalSinceReferenceDate: precise)
        } else {
            createdAt = Self.restoreDate(date, id: id)
        }
        creationSeconds = createdAt.timeIntervalSinceReferenceDate
        category = try c.decode(RawCaptureCategory.self, forKey: .category)
        method = try c.decode(String.self, forKey: .method)
        clientPath = try c.decode(String.self, forKey: .clientPath)
        protocolKind = try c.decode(String.self, forKey: .protocolKind)
        model = try c.decode(String.self, forKey: .model)
        accountLabel = try c.decodeIfPresent(String.self, forKey: .accountLabel) ?? ""
        stream = try c.decode(Bool.self, forKey: .stream)
        httpStatus = try c.decode(Int.self, forKey: .httpStatus)
        durationMs = try c.decode(Int.self, forKey: .durationMs)
        byteSize = try c.decodeIfPresent(Int.self, forKey: .byteSize) ?? 0
        replay = try c.decodeIfPresent(ReplayMetadata.self, forKey: .replay)
        errorMessage = try c.decodeIfPresent(String.self, forKey: .errorMessage)
    }

    static func restoreDate(_ date: Date, id: String) -> Date {
        guard date.timeIntervalSince1970.rounded(.down) == date.timeIntervalSince1970,
              let separator = id.firstIndex(of: "-"), let milliseconds = Int64(id[..<separator]),
              date.timeIntervalSince1970.rounded(.down) == Double(milliseconds / 1_000) else { return date }
        return Date(timeIntervalSince1970: Double(milliseconds) / 1_000)
    }

    static func newer(_ lhs: Self, _ rhs: Self) -> Bool {
        lhs.createdAt == rhs.createdAt ? lhs.id > rhs.id : lhs.createdAt > rhs.createdAt
    }
}

struct RawCaptureEntry: Identifiable, Codable, Sendable {
    let id: String
    let invocationID: String?
    let createdAt: Date
    let category: RawCaptureCategory
    let method: String
    let clientPath: String
    let protocolKind: String
    let model: String
    let accountLabel: String
    let stream: Bool
    let httpStatus: Int
    let durationMs: Int
    let clientRequestHeaders: String
    var clientRequestBody: String
    var upstreamWireBody: String
    let upstreamRawResponse: String
    var upstreamRounds: [RawCaptureUpstreamRound]?
    let upstreamChunks: [String]
    let upstreamMergedResponse: String
    let clientRawResponse: String
    let clientChunks: [String]
    let clientMergedResponse: String
    let errorMessage: String?
    var byteSize: Int
    let replay: ReplayMetadata?

    init(
        id: String,
        invocationID: String?,
        createdAt: Date,
        category: RawCaptureCategory,
        method: String,
        clientPath: String,
        protocolKind: String,
        model: String,
        accountLabel: String,
        stream: Bool,
        httpStatus: Int,
        durationMs: Int,
        clientRequestHeaders: String,
        clientRequestBody: String,
        upstreamWireBody: String,
        upstreamRawResponse: String,
        upstreamRounds: [RawCaptureUpstreamRound]?,
        upstreamChunks: [String],
        upstreamMergedResponse: String,
        clientRawResponse: String,
        clientChunks: [String],
        clientMergedResponse: String,
        errorMessage: String?,
        byteSize: Int,
        replay: ReplayMetadata? = nil
    ) {
        self.id = id
        self.invocationID = invocationID
        self.createdAt = createdAt
        self.category = category
        self.method = method
        self.clientPath = clientPath
        self.protocolKind = protocolKind
        self.model = model
        self.accountLabel = accountLabel
        self.stream = stream
        self.httpStatus = httpStatus
        self.durationMs = durationMs
        self.clientRequestHeaders = clientRequestHeaders
        self.clientRequestBody = clientRequestBody
        self.upstreamWireBody = upstreamWireBody
        self.upstreamRawResponse = upstreamRawResponse
        self.upstreamRounds = upstreamRounds
        self.upstreamChunks = upstreamChunks
        self.upstreamMergedResponse = upstreamMergedResponse
        self.clientRawResponse = clientRawResponse
        self.clientChunks = clientChunks
        self.clientMergedResponse = clientMergedResponse
        self.errorMessage = errorMessage
        self.replay = replay
        self.byteSize = byteSize
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        id = try c.decode(String.self, forKey: .id)
        invocationID = try c.decodeIfPresent(String.self, forKey: .invocationID)
        createdAt = RawCaptureSummary.restoreDate(try c.decode(Date.self, forKey: .createdAt), id: id)
        category = try c.decode(RawCaptureCategory.self, forKey: .category)
        method = try c.decode(String.self, forKey: .method)
        clientPath = try c.decode(String.self, forKey: .clientPath)
        protocolKind = try c.decode(String.self, forKey: .protocolKind)
        model = try c.decode(String.self, forKey: .model)
        accountLabel = try c.decodeIfPresent(String.self, forKey: .accountLabel) ?? ""
        stream = try c.decode(Bool.self, forKey: .stream)
        httpStatus = try c.decode(Int.self, forKey: .httpStatus)
        durationMs = try c.decode(Int.self, forKey: .durationMs)
        clientRequestHeaders = try c.decodeIfPresent(String.self, forKey: .clientRequestHeaders) ?? ""
        let tails = try CaptureFile.RequestTails(from: decoder)
        clientRequestBody = try tails.restore(c.decode(String.self, forKey: .clientRequestBody), key: CaptureFile.client)
        upstreamRawResponse = try c.decodeIfPresent(String.self, forKey: .upstreamRawResponse) ?? ""
        upstreamRounds = try c.decodeIfPresent([RawCaptureUpstreamRound].self, forKey: .upstreamRounds)?.map { round in
            let body = try tails.restore(round.wireBody, key: CaptureFile.round(round.number))
            return RawCaptureUpstreamRound(number: round.number, wireBody: body, rawResponse: round.rawResponse)
        }
        let wire = try c.decodeIfPresent(String.self, forKey: .upstreamWireBody) ?? ""
        upstreamWireBody = wire.isEmpty ? upstreamRounds?.last?.wireBody ?? "" : try tails.restore(wire, key: CaptureFile.upstream)
        upstreamChunks = try c.decodeIfPresent([String].self, forKey: .upstreamChunks) ?? []
        upstreamMergedResponse = try c.decodeIfPresent(String.self, forKey: .upstreamMergedResponse) ?? ""
        clientRawResponse = try c.decode(String.self, forKey: .clientRawResponse)
        clientChunks = try c.decodeIfPresent([String].self, forKey: .clientChunks) ?? []
        clientMergedResponse = try c.decodeIfPresent(String.self, forKey: .clientMergedResponse) ?? ""
        replay = try c.decodeIfPresent(ReplayMetadata.self, forKey: .replay)
        errorMessage = try c.decodeIfPresent(String.self, forKey: .errorMessage)
        byteSize = try c.decodeIfPresent(Int.self, forKey: .byteSize) ?? 0
    }
}

// Reserve before dispatch so pending closures cannot retain unbounded requests.
// The storage queue and callers share only this small accounting state.
struct CaptureWriteBudget {
    let byteLimit: Int
    let countLimit: Int
    private(set) var bytes = 0
    private(set) var count = 0

    init(byteLimit: Int = 96 * 1024 * 1024, countLimit: Int = 128) {
        self.byteLimit = byteLimit
        self.countLimit = countLimit
    }

    mutating func reserve(_ cost: Int) -> Bool {
        // A single large capture can use the idle writer exclusively. Its
        // request tails are written in chunks under the normal disk limit.
        // Charge its full cost so no other capture queues behind it.
        guard cost >= 0, count < countLimit, count == 0 || cost <= byteLimit - bytes else { return false }
        bytes += cost
        count += 1
        return true
    }

    mutating func release(_ cost: Int) {
        bytes -= cost
        count -= 1
    }
}

final class RawTrafficStore: ObservableObject, @unchecked Sendable {
    static let shared: RawTrafficStore = {
        let config = ProxyConfigStore.shared.current
        let directory = FileManager.default.urls(for: .applicationSupportDirectory, in: .userDomainMask)
            .first?.appendingPathComponent("GGGateway", isDirectory: true)
            .appendingPathComponent("RawCaptures", isDirectory: true)
        return RawTrafficStore(
            directory: directory, maxStorageMB: config?.rawCaptureMaxStorageMB ?? ProxyConfig.default.rawCaptureMaxStorageMB,
            retentionHours: config?.rawCaptureRetentionHours ?? ProxyConfig.default.rawCaptureRetentionHours,
            pruneOnLoad: config != nil
        )
    }()

    // The disk queue may prune later. Replay must honour the current policy
    // even while a capture still exists on disk.
    @Published private(set) var captureLifetime: TimeInterval
    @Published private(set) var summaries: [RawCaptureSummary] = []
    @Published private(set) var totalBytes: Int64 = 0
    @Published private(set) var revision: UInt64 = 0

    private struct StoredCapture {
        let url: URL
        let summary: RawCaptureSummary
        // byteSize still validates the body of legacy and current files.
        let storageBytes: Int64

        init(url: URL, summary: RawCaptureSummary) {
            self.url = url
            self.summary = summary
            let sidecar = RawTrafficStore.metadataURL(beside: url)
            let bytes = (try? sidecar.resourceValues(forKeys: [.fileSizeKey]).fileSize) ?? 0
            storageBytes = Int64(summary.byteSize) + Int64(bytes)
        }
    }

    private let queue = DispatchQueue(label: "com.gggateway.app.raw-capture-store", qos: .utility)
    private let admission = NSLock()
    private var budget = CaptureWriteBudget()
    private var clearGeneration: UInt64 = 0
    private var lastBusyNotice: UInt64?
    private var maxStorageBytes: Int64
    private var retentionSeconds: TimeInterval
    private let directory: URL?
    private var hasPolicy: Bool
    private var expiration: Date?
    private var timer: DispatchSourceTimer?
    private var stored: [StoredCapture] = []
    private var lastPublished: ([RawCaptureSummary], Int64) = ([], 0)
    private let maxChunksCount = 500

    private let encoder: JSONEncoder = {
        let e = JSONEncoder()
        e.outputFormatting = [.withoutEscapingSlashes]
        e.dateEncodingStrategy = .iso8601
        return e
    }()

    private let decoder: JSONDecoder = {
        let d = JSONDecoder()
        d.dateDecodingStrategy = .iso8601
        return d
    }()

    init(directory: URL?, maxStorageMB: Int, retentionHours: Int, pruneOnLoad: Bool = true) {
        self.directory = directory
        maxStorageBytes = Self.storageBytes(for: maxStorageMB)
        let seconds = TimeInterval(max(1, retentionHours)) * 3600
        retentionSeconds = seconds
        captureLifetime = seconds
        hasPolicy = pruneOnLoad
        // Loading may remove oversized files. Wait for the recovered settings
        // instead of applying the fallback quota to an existing archive.
        if pruneOnLoad {
            queue.async {
                self.stored = self.loadIndex()
                self.publish(self.prune())
            }
        }
    }

    @MainActor
    func updatePolicy(maxStorageMB: Int, retentionHours: Int) {
        let bytes = Self.storageBytes(for: maxStorageMB)
        let seconds = TimeInterval(max(1, retentionHours)) * 3600
        if captureLifetime != seconds { captureLifetime = seconds }
        queue.async {
            guard !self.hasPolicy || self.maxStorageBytes != bytes || self.retentionSeconds != seconds else { return }
            self.maxStorageBytes = bytes
            self.retentionSeconds = seconds
            if !self.hasPolicy {
                self.hasPolicy = true
                self.stored = self.loadIndex()
            }
            self.publish(self.prune())
        }
    }

    func saveCapture(
        invocationID: String? = nil,
        category: RawCaptureCategory,
        method: String,
        clientPath: String,
        protocolKind: APIProtocolKind,
        model: String,
        accountLabel: String = "",
        stream: Bool,
        httpStatus: Int,
        durationMs: Int,
        clientRequestHeaders: String = "",
        clientRequestBody: String,
        upstreamWireBody: String = "",
        upstreamRawResponse: String = "",
        upstreamRounds: [RawCaptureUpstreamRound]? = nil,
        upstreamChunks: [String] = [],
        upstreamMergedResponse: String = "",
        clientRawResponse: String,
        clientChunks: [String] = [],
        clientMergedResponse: String = "",
        errorMessage: String?,
        replay: ReplayMetadata? = nil
    ) {
        let now = Date()
        let wire = upstreamRounds?.last?.wireBody == upstreamWireBody ? "" : upstreamWireBody
        let requestBytes = (upstreamRounds ?? []).reduce(clientRequestBody.utf8.count + wire.utf8.count) {
            $0 + $1.wireBody.utf8.count
        }
        let fixed = [method, clientPath, model, accountLabel, clientRequestHeaders, upstreamRawResponse,
                     upstreamMergedResponse, clientRawResponse, clientMergedResponse, errorMessage ?? "", invocationID ?? ""]
        var estimate = fixed.reduce(requestBytes + 1024) { $0 + $1.utf8.count }
        estimate += upstreamChunks.reduce(0) { $0 + $1.utf8.count + 32 }
        estimate += clientChunks.reduce(0) { $0 + $1.utf8.count + 32 }
        estimate += (upstreamRounds ?? []).reduce(0) { $0 + $1.rawResponse.utf8.count + 64 }
        let cost = estimate
        var warn = false
        let generation: UInt64? = admission.withLock {
            guard budget.reserve(cost) else {
                let tick = DispatchTime.now().uptimeNanoseconds
                if lastBusyNotice.map({ tick &- $0 >= 10_000_000_000 }) ?? true {
                    lastBusyNotice = tick
                    warn = true
                }
                return nil
            }
            return clearGeneration
        }
        guard let generation else {
            if warn { DiagnosticLogger.shared.warn("Capture", "请求与响应超出待写入容量，已跳过本次保存。") }
            return
        }
        queue.async { [self] in
            defer { admission.withLock { budget.release(cost) } }
            guard admission.withLock({ generation == clearGeneration }) else { return }
            guard hasPolicy, requestBytes <= maxStorageBytes else { return }

            let id = "\(Int64(now.timeIntervalSince1970 * 1000))-\(UUID().uuidString.prefix(8))"

            let trimmedUpChunks = upstreamChunks.prefix(maxChunksCount).map { CaptureText.limited($0, to: 64 * 1024) }
            let trimmedCliChunks = clientChunks.prefix(maxChunksCount).map { CaptureText.limited($0, to: 64 * 1024) }
            let trimmedRounds = upstreamRounds?.map { round in
                RawCaptureUpstreamRound(
                    number: round.number,
                    wireBody: round.wireBody,
                    rawResponse: CaptureText.limited(round.rawResponse, to: CaptureText.fieldByteLimit)
                )
            }

            let entry = RawCaptureEntry(
                id: id,
                invocationID: invocationID,
                createdAt: now,
                category: category,
                method: method,
                clientPath: clientPath,
                protocolKind: protocolKind.rawValue,
                model: model,
                accountLabel: accountLabel,
                stream: stream,
                httpStatus: httpStatus,
                durationMs: durationMs,
                clientRequestHeaders: CaptureText.limited(clientRequestHeaders, to: 16 * 1024),
                clientRequestBody: clientRequestBody,
                upstreamWireBody: wire,
                upstreamRawResponse: CaptureText.limited(upstreamRawResponse, to: CaptureText.fieldByteLimit),
                upstreamRounds: trimmedRounds,
                upstreamChunks: trimmedUpChunks,
                upstreamMergedResponse: CaptureText.limited(upstreamMergedResponse, to: CaptureText.fieldByteLimit),
                clientRawResponse: CaptureText.limited(clientRawResponse, to: CaptureText.fieldByteLimit),
                clientChunks: trimmedCliChunks,
                clientMergedResponse: CaptureText.limited(clientMergedResponse, to: CaptureText.fieldByteLimit),
                errorMessage: errorMessage.map(DiagnosticRedaction.sanitize),
                byteSize: 0, replay: replay
            )

            let diskSize: Int
            guard let directory else { return }
            let url = directory.appendingPathComponent("\(id).json")
            do {
                try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true)
                try Self.excludeFromBackup(directory)
                guard let size = try CaptureFile.write(entry, to: url, limit: maxStorageBytes, encoder: encoder) else { return }
                diskSize = size
            } catch {
                let failure = error as NSError
                DiagnosticLogger.shared.warn("Capture", "保存请求与响应失败（\(failure.domain) \(failure.code)）。")
                return
            }
            let summary = Self.summary(for: entry, diskSize: diskSize)
            self.saveMetadata(summary, beside: url)
            let insertion = self.stored.firstIndex { RawCaptureSummary.newer(summary, $0.summary) } ?? self.stored.endIndex
            self.stored.insert(StoredCapture(url: url, summary: summary), at: insertion)
            self.publish(self.prune())
        }
    }

    func loadEntry(id: String) async -> RawCaptureEntry? {
        await readCapture(id: id, preview: false)
    }

    func loadPreview(id: String) async -> RawCaptureEntry? {
        await readCapture(id: id, preview: true)
    }

    // Queue only. A timer can be delayed by suspension or another disk operation.
    private func currentIndex(id: String) -> Int? {
        guard let index = stored.firstIndex(where: { $0.summary.id == id }) else { return nil }
        guard stored[index].summary.createdAt.addingTimeInterval(retentionSeconds) > Date() else {
            publish(prune())
            return nil
        }
        return index
    }

    func contains(id: String) async -> Bool {
        await withCheckedContinuation { continuation in
            queue.async { continuation.resume(returning: self.currentIndex(id: id) != nil) }
        }
    }

    func fullRequest(id: String, key: String, prefix: String, heading: String = "") async -> String? {
        let length = prefix.utf8.count
        return await withCheckedContinuation { continuation in
            queue.async { [self] in
                guard let index = currentIndex(id: id) else {
                    continuation.resume(returning: nil)
                    return
                }
                guard length > CaptureFile.previewBytes, length <= CaptureFile.previewBytes + 4 else {
                    continuation.resume(returning: heading + prefix)
                    return
                }
                guard let data = try? Data(contentsOf: stored[index].url, options: .mappedIfSafe) else {
                    continuation.resume(returning: nil)
                    return
                }
                var full = try? CaptureFile.fullText(in: data, key: key, prefix: prefix)
                if full == nil, let entry = validatedEntry(at: index, data: data) {
                    // A legacy file or an unknown selection doesn't imply damage.
                    switch key {
                    case CaptureFile.client: full = entry.clientRequestBody
                    case CaptureFile.upstream: full = entry.upstreamWireBody
                    default: full = entry.upstreamRounds?.first { CaptureFile.round($0.number) == key }?.wireBody
                    }
                }
                continuation.resume(returning: full.map { heading.isEmpty ? $0 : heading + $0 })
            }
        }
    }

    func loadEntryData(id: String) async -> Data? {
        guard let entry = await loadEntry(id: id) else { return nil }
        let export = JSONEncoder()
        export.dateEncodingStrategy = .iso8601
        export.outputFormatting = [.withoutEscapingSlashes]
        return try? export.encode(entry)
    }

    private func readCapture(id: String, preview: Bool) async -> RawCaptureEntry? {
        await withCheckedContinuation { continuation in
            queue.async { [self] in
                guard let index = currentIndex(id: id) else {
                    continuation.resume(returning: nil)
                    return
                }
                let record = stored[index]
                if preview, var entry = try? CaptureFile.preview(at: record.url, decoder: decoder), entry.id == id {
                    entry.byteSize = record.summary.byteSize
                    continuation.resume(returning: entry)
                    return
                }
                // Small and older captures use the original single-object encoding.
                // A failed preview alone must never delete a valid capture.
                guard let data = try? Data(contentsOf: record.url, options: .mappedIfSafe) else {
                    continuation.resume(returning: nil)
                    return
                }
                continuation.resume(returning: validatedEntry(at: index, data: data))
            }
        }
    }

    // Called on queue only, after the file read succeeded. Never evict on an
    // I/O error, a failed preview or a missing selected round alone.
    private func validatedEntry(at index: Int, data: Data) -> RawCaptureEntry? {
        let record = stored[index]
        guard var entry = try? decoder.decode(RawCaptureEntry.self, from: data),
              entry.id == record.summary.id else {
            if Self.removeCapture(record.url) {
                stored.remove(at: index)
                publish(prune())
            }
            return nil
        }
        entry.byteSize = data.count
        return entry
    }

    @discardableResult
    func clearAll() async -> Bool {
        admission.withLock { clearGeneration &+= 1 }
        return await withCheckedContinuation { continuation in
            queue.async { [self] in
                guard let directory else {
                    continuation.resume(returning: true)
                    return
                }
                do {
                    let extensions: Set<String> = ["json", "summary", "pending"]
                    let files = try Self.captureFiles(in: directory)
                    for url in files where extensions.contains(url.pathExtension) {
                        _ = Self.removeFile(url)
                    }
                    let remaining = try Self.captureFiles(in: directory).filter { extensions.contains($0.pathExtension) }
                    let names = Set(remaining.map(\.lastPathComponent))
                    stored = stored.compactMap {
                        names.contains($0.url.lastPathComponent) ? StoredCapture(url: $0.url, summary: $0.summary) : nil
                    }
                    let bytes = remaining.reduce(Int64(0)) {
                        $0 + Int64((try? $1.resourceValues(forKeys: [.fileSizeKey]).fileSize) ?? 0)
                    }
                    let cutoff = Date().addingTimeInterval(-retentionSeconds)
                    publish((stored.compactMap { $0.summary.createdAt > cutoff ? $0.summary : nil }, bytes))
                    scheduleExpiration(after: cutoff)
                    continuation.resume(returning: remaining.isEmpty)
                } catch {
                    // Enumeration failed. Keep the known index rather than report a successful clear.
                    continuation.resume(returning: false)
                }
            }
        }
    }

    func pruneExpired() {
        queue.async { self.publish(self.prune()) }
    }

    // MARK: - Private

    private func loadIndex() -> [StoredCapture] {
        guard let directory, FileManager.default.fileExists(atPath: directory.path) else { return [] }

        try? Self.excludeFromBackup(directory)
        guard let fileURLs = try? Self.captureFiles(in: directory) else { return [] }
        for file in fileURLs where file.pathExtension == "pending" { _ = Self.removeFile(file) }
        #if os(iOS)
        for url in fileURLs where url.pathExtension == "json" || url.pathExtension == "summary" {
            try? FileManager.default.setAttributes(
                [.protectionKey: FileProtectionType.completeUntilFirstUserAuthentication],
                ofItemAtPath: url.path
            )
        }
        #endif

        var captures: [StoredCapture] = []
        let bodyURLs = Set(fileURLs.filter { $0.pathExtension == "json" })
        for url in fileURLs where url.pathExtension == "summary"
            && !bodyURLs.contains(url.deletingPathExtension().appendingPathExtension("json")) {
            _ = Self.removeFile(url)
        }
        for url in bodyURLs {
            guard let values = try? url.resourceValues(forKeys: [.fileSizeKey, .contentModificationDateKey]),
                  let diskSize = values.fileSize else { continue }
            if diskSize > maxStorageBytes, Self.removeCapture(url) { continue }
            let metadataURL = Self.metadataURL(beside: url)
            if let bodyModified = values.contentModificationDate,
               let metadataModified = try? metadataURL.resourceValues(forKeys: [.contentModificationDateKey]).contentModificationDate,
               metadataModified >= bodyModified,
               let data = try? Data(contentsOf: metadataURL),
               let summary = try? decoder.decode(RawCaptureSummary.self, from: data),
               summary.id == url.deletingPathExtension().lastPathComponent,
               summary.byteSize == diskSize {
                captures.append(StoredCapture(url: url, summary: summary))
                continue
            }
            // Recover a missing/corrupt sidecar without parsing large request tails.
            if let entry = try? CaptureFile.preview(at: url, decoder: decoder),
               entry.id == url.deletingPathExtension().lastPathComponent {
                let summary = Self.summary(for: entry, diskSize: diskSize)
                saveMetadata(summary, beside: url)
                captures.append(StoredCapture(url: url, summary: summary))
                continue
            }
            // Older files lack a sidecar. Decode only their metadata and cache it for the next launch.
            guard let data = try? Data(contentsOf: url, options: .mappedIfSafe) else { continue }
            guard var summary = try? decoder.decode(RawCaptureSummary.self, from: data),
                  summary.id == url.deletingPathExtension().lastPathComponent else {
                _ = Self.removeCapture(url)
                continue
            }
            summary.byteSize = diskSize
            summary.errorMessage = summary.errorMessage.map(DiagnosticRedaction.sanitize)
            saveMetadata(summary, beside: url)
            captures.append(StoredCapture(url: url, summary: summary))
        }
        return captures.sorted { RawCaptureSummary.newer($0.summary, $1.summary) }
    }

    private static func captureFiles(in directory: URL) throws -> [URL] {
        do {
            return try FileManager.default.contentsOfDirectory(
                at: directory, includingPropertiesForKeys: [.fileSizeKey, .contentModificationDateKey], options: [.skipsHiddenFiles]
            )
        } catch CocoaError.fileReadNoSuchFile {
            return []
        }
    }

    private static func excludeFromBackup(_ directory: URL) throws {
        var directory = directory
        var values = URLResourceValues()
        values.isExcludedFromBackup = true
        try directory.setResourceValues(values)
    }

    private static func metadataURL(beside url: URL) -> URL {
        url.deletingPathExtension().appendingPathExtension("summary")
    }

    private func saveMetadata(_ summary: RawCaptureSummary, beside url: URL) {
        guard let data = try? encoder.encode(summary) else { return }
        try? data.write(to: Self.metadataURL(beside: url), options: [.atomic, .completeFileProtectionUntilFirstUserAuthentication])
    }

    private static func removeCapture(_ url: URL) -> Bool {
        guard removeFile(url) else { return false }
        _ = removeFile(metadataURL(beside: url))
        return true
    }

    private static func summary(for entry: RawCaptureEntry, diskSize: Int) -> RawCaptureSummary {
        RawCaptureSummary(
            id: entry.id, invocationID: entry.invocationID, createdAt: entry.createdAt, category: entry.category, method: entry.method,
            clientPath: entry.clientPath, protocolKind: entry.protocolKind, model: entry.model,
            accountLabel: entry.accountLabel, stream: entry.stream, httpStatus: entry.httpStatus,
            durationMs: entry.durationMs, byteSize: diskSize, errorMessage: entry.errorMessage, replay: entry.replay
        )
    }

    private func scheduleExpiration(after cutoff: Date) {
        // Use the same cutoff as the published snapshot. A record that expired
        // while pruning other files needs an immediate wake-up.
        let deadline = stored.last { $0.summary.createdAt > cutoff }?.summary.createdAt.addingTimeInterval(retentionSeconds)
        guard expiration != deadline else { return }
        timer?.cancel()
        timer = nil
        expiration = deadline
        guard let deadline else { return }
        let source = DispatchSource.makeTimerSource(queue: queue)
        source.schedule(wallDeadline: .now() + max(0, deadline.timeIntervalSinceNow))
        source.setEventHandler { [weak self] in
            guard let self, self.expiration == deadline else { return }
            self.timer?.cancel()
            self.timer = nil
            self.expiration = nil
            self.publish(self.prune())
        }
        source.activate()
        timer = source
    }

    private func prune() -> ([RawCaptureSummary], Int64) {
        let cutoff = Date().addingTimeInterval(-retentionSeconds)
        stored.removeAll {
            ($0.summary.createdAt <= cutoff || $0.storageBytes > maxStorageBytes) && Self.removeCapture($0.url)
        }
        // An expired or oversized file whose deletion failed still consumes
        // disk space. Do not evict healthy neighbours to compensate for it.
        var retained: Int64 = 0
        var total: Int64 = 0
        var visible: [RawCaptureSummary] = []
        stored.removeAll { item in
            let current = item.summary.createdAt > cutoff
            let eligible = current && item.storageBytes <= maxStorageBytes
            if eligible {
                if item.storageBytes > maxStorageBytes - retained {
                    retained = maxStorageBytes
                    if Self.removeCapture(item.url) { return true }
                } else {
                    retained += item.storageBytes
                }
            }
            total += item.storageBytes
            if current { visible.append(item.summary) }
            return false
        }
        scheduleExpiration(after: cutoff)
        return (visible, total)
    }

    private static func storageBytes(for megabytes: Int) -> Int64 {
        let scale: Int64 = 1024 * 1024
        return min(Int64(max(1, megabytes)), Int64.max / scale) * scale
    }

    private static func removeFile(_ url: URL) -> Bool {
        do {
            // Never recurse into an unexpected directory named like a capture.
            guard try url.resourceValues(forKeys: [.isRegularFileKey]).isRegularFile == true else { return false }
            try FileManager.default.removeItem(at: url)
            return true
        } catch let error as CocoaError where error.code == .fileNoSuchFile || error.code == .fileReadNoSuchFile {
            return true
        } catch {
            return false
        }
    }

    private func publish(_ snapshot: ([RawCaptureSummary], Int64)) {
        let summariesChanged = snapshot.0 != lastPublished.0
        let sizeChanged = snapshot.1 != lastPublished.1
        guard summariesChanged || sizeChanged else { return }
        lastPublished = snapshot
        DispatchQueue.main.async { [weak self] in
            if summariesChanged {
                self?.summaries = snapshot.0
                self?.revision &+= 1
            }
            if sizeChanged { self?.totalBytes = snapshot.1 }
        }
    }
}
