import Foundation

typealias UpstreamByteStream = AsyncThrowingStream<QueuedFrame<Data>, Error>
typealias GenerationStream = AsyncThrowingStream<QueuedFrame<GeminiDecodedChunk>, Error>

extension GeminiDecodedChunk {
    /// Wire bytes cover string payloads, including long signatures, but a short
    /// text part still occupies an entire decoded struct in the backing array.
    var queuedByteCount: Int {
        var storage = parts.capacity * MemoryLayout<GeminiPartDecoded>.stride
        for part in parts {
            if let call = part.functionCall { storage += Self.containerBytes(call.args) }
            if let response = part.functionResponse { storage += Self.containerBytes(response.response) }
            if let tool = part.serverTool { storage += Self.containerBytes(tool) }
            if !part.functionResponseParts.isEmpty { storage += Self.containerBytes(.array(part.functionResponseParts)) }
        }
        if !ratings.isEmpty { storage += Self.containerBytes(.array(ratings)) }
        if !citations.isEmpty { storage += Self.containerBytes(.array(citations)) }
        let payload = max(wireByteCount, groundingMetadata?.estimatedByteCount ?? 0)
        return RequestRecord.add(payload, storage + 512)
    }

    private static func containerBytes(_ value: JSONValue) -> Int {
        switch value {
        case .array(let array):
            return array.reduce(array.capacity * MemoryLayout<JSONValue>.stride) { $0 + containerBytes($1) }
        case .object(let object):
            let slots = object.capacity * (MemoryLayout<String>.stride + MemoryLayout<JSONValue>.stride)
            return object.values.reduce(slots) { $0 + containerBytes($1) }
        default:
            return 0
        }
    }
}

/// Both queues pass the same single-use handle. The request owns the payloads
/// so it can discard them even while the response writer is blocked.
final class QueuedFrame<Value: Sendable>: Sendable {
    private let budget: StreamBufferBudget

    private let id: UInt64

    fileprivate init(budget: StreamBufferBudget, id: UInt64) {
        self.budget = budget
        self.id = id
    }

    /// Taking a frame transfers its payload out of the queue. In particular,
    /// raw bytes no longer count against their own decoded output.
    func read() throws -> Value {
        try withExtendedLifetime(self) { try budget.take(id) }
    }

    deinit { budget.discard(id) }
}

final class StreamBufferBudget: @unchecked Sendable {
    struct Overflow: LocalizedError, Sendable {
        let requestBytes: Int
        let totalBytes: Int
        let incomingBytes: Int
        var errorDescription: String? { "本地响应缓冲区已满，已中止本次请求。" }
    }

    final class Pool: @unchecked Sendable {
        static let shared = Pool()
        fileprivate let lock = NSLock()
        fileprivate let limit: Int
        fileprivate var used = 0

        init(limit: Int = 128 * 1024 * 1024) { self.limit = limit }

        var currentBytes: Int { lock.withLock { used } }
    }

    // Only the payload is held here, never the handle that owns this budget.
    // The same lock protects the payloads and both byte counters.
    private struct Entry {
        let value: any Sendable
        let bytes: Int
    }

    private let pool: Pool
    private let limit: Int
    private var nextID: UInt64 = 0
    private var pending: [UInt64: Entry] = [:]
    private var used = 0
    private var overflow: Overflow?

    init(pool: Pool = .shared, limit: Int = 64 * 1024 * 1024) {
        self.pool = pool
        self.limit = limit
    }

    var failure: Overflow? { pool.lock.withLock { overflow } }

    func enqueue(_ data: Data) throws -> QueuedFrame<Data> {
        try reserve(data, bytes: data.count + 128)
    }

    func enqueue(_ chunk: GeminiDecodedChunk) throws -> QueuedFrame<GeminiDecodedChunk> {
        try reserve(chunk, bytes: chunk.queuedByteCount)
    }

    private func reserve<Value: Sendable>(_ value: Value, bytes: Int) throws -> QueuedFrame<Value> {
        var discarded: [UInt64: Entry] = [:]
        // Destruction of a large backlog must not block other requests on the pool lock.
        defer { withExtendedLifetime(discarded) {} }
        let id = try pool.lock.withLock {
            if let overflow { throw overflow }
            guard bytes <= limit - used, bytes <= pool.limit - pool.used else {
                let error = Overflow(requestBytes: used, totalBytes: pool.used, incomingBytes: bytes)
                overflow = error
                swap(&pending, &discarded)
                pool.used -= used
                used = 0
                throw error
            }
            nextID &+= 1
            pending[nextID] = Entry(value: value, bytes: bytes)
            used += bytes
            pool.used += bytes
            return nextID
        }
        return QueuedFrame(budget: self, id: id)
    }

    fileprivate func take<Value: Sendable>(_ id: UInt64) throws -> Value {
        let entry = try pool.lock.withLock {
            if let overflow { throw overflow }
            return removeLocked(id)
        }
        guard let value = entry?.value as? Value else { throw CancellationError() }
        return value
    }

    fileprivate func discard(_ id: UInt64) {
        _ = pool.lock.withLock { removeLocked(id) }
    }

    private func removeLocked(_ id: UInt64) -> Entry? {
        guard let entry = pending.removeValue(forKey: id) else { return nil }
        used -= entry.bytes
        pool.used -= entry.bytes
        return entry
    }
}
