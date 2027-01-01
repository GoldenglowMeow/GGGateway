import Foundation

/// Shared by the OpenAI and Gemini handlers. Keep the stream's cancellation
/// hook and the channel's timeout-safe receive as separate stages.
struct GenerationRelay: Sendable {
    private let channel: AsyncBufferedChannel<Result<QueuedFrame<GeminiDecodedChunk>, Error>>
    private let producer: Task<Void, Never>
    private let preHeaderDeadline: ContinuousClock.Instant?
    private let interval: Duration
    private let keepalive: Bool

    init(_ upstream: GenerationStream, preHeaderDeadline: ContinuousClock.Instant?, interval: Duration, keepalive: Bool) {
        self.preHeaderDeadline = preHeaderDeadline
        self.interval = interval
        self.keepalive = keepalive
        let channel = AsyncBufferedChannel<Result<QueuedFrame<GeminiDecodedChunk>, Error>>()
        self.channel = channel
        self.producer = Task {
            defer { channel.close() }
            do {
                for try await pending in upstream {
                    try Task.checkCancellation()
                    channel.push(.success(pending))
                }
            } catch {
                // A detached handler is still running when the upstream
                // attempt is cancelled. Only a clean EOF can finalize a reply.
                channel.push(.failure(error), replacingPending: error is StreamBufferBudget.Overflow)
            }
        }
    }

    func receive(
        headersSent: Bool, committedEarly: Bool, emittedAny: Bool,
        lastWrite: ContinuousClock.Instant? = nil
    ) async throws -> AsyncChannelReceive<GeminiDecodedChunk> {
        let deadline: ContinuousClock.Instant?
        if !headersSent {
            deadline = preHeaderDeadline
        } else if interval > .zero && (keepalive || (committedEarly && !emittedAny)) {
            // Metadata can arrive repeatedly without producing a client frame.
            // An already busy queue must not starve a due heartbeat either.
            let next = (lastWrite ?? .now) + interval
            if next <= .now {
                try Task.checkCancellation()
                return .timedOut
            }
            deadline = next
        } else {
            deadline = nil
        }
        switch try await channel.receive(deadline: deadline) {
        case .closed: return .closed
        case .timedOut: return .timedOut
        case .element(let result): return .element(try result.get().read())
        }
    }

    func cancel() {
        producer.cancel()
        channel.close(discardPending: true)
    }
}


/// Heartbeats can open a JSON array, but never count as generated content.
struct GeminiStreamFrames {
    let sse: Bool
    private(set) var started = false

    mutating func item(_ encoded: String) -> String {
        if sse { return "data: \(encoded)\n\n" }
        defer { started = true }
        return (started ? "," : "[") + encoded
    }

    mutating func heartbeat() -> String {
        if sse { return ": keepalive\n\n" }
        return item(#"{"candidates":[{"content":{"role":"model","parts":[{"text":""}]},"index":0}]}"#)
    }

    var end: String { sse ? "" : (started ? "]" : "[]") }

    func error(_ encoded: String) -> String {
        var copy = self
        let last = copy.item(encoded)
        return last + copy.end
    }
}
