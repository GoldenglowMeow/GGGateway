import Foundation

final class ReceiveSlots: @unchecked Sendable {
    private let lock = NSLock()
    private var count = 0

    func acquire() -> Bool {
        lock.withLock {
            guard count < 4 else { return false }
            count += 1
            return true
        }
    }

    func release() { lock.withLock { count -= 1 } }
}

// Keep observing the downstream connection separately from service cancellation.
// A disconnect may keep one submitted transport alive, never the next round.
final class ClientDisconnectWatch: @unchecked Sendable {
    @TaskLocal static var current: ClientDisconnectWatch?

    // Transport callbacks run on NIO event loops or URLSession's delegate
    // queue. Bind them explicitly so a late callback cannot arm the next try.
    struct Transport: Sendable {
        fileprivate let watch: ClientDisconnectWatch
        fileprivate let attempt: UInt

        var canSend: Bool {
            watch.lock.withLock { watch.attempt == attempt && !watch.peerClosed && !watch.detached }
        }

        func didSend() { try? watch.beginTransport(attempt) }
    }

    enum DisconnectSignal { case eof, connectionFailed, writeFailed }
    private enum Observation { case readingRequest, receiving, flushing }
    private let lock = NSLock()
    private var observation = Observation.readingRequest
    private var peerClosed = false
    private var mayContinue = false
    private var attempt: UInt = 0
    private var submitted = false
    private var detached = false
    private var captureBudget = Int.max
    private var responseBudget = Int.max
    private var upstreamBytes = 0
    private var chunkBytes = 0
    private var clientTruncated = false
    private var capturedBytes = 0
    private var cancelUpstream: (@Sendable () -> Void)?
    private var onDetach: (@Sendable (String) -> Void)?
    private var requestID: String?
    private let slots: ReceiveSlots
    init(slots: ReceiveSlots) { self.slots = slots }
    var isDetached: Bool { lock.withLock { detached } }

    static func interruptedStatus(serviceStopped: Bool) -> Int {
        serviceStopped && current?.isDetached != true ? 503 : 499
    }

    func identify(_ id: String) { lock.withLock { requestID = id } }

    func bindUpstreamCancellation(_ cancel: @escaping @Sendable () -> Void) {
        let stop = lock.withLock {
            if peerClosed && !detached { return true }
            cancelUpstream = cancel
            return false
        }
        if stop { cancel() }
    }

    func stopUpstream() {
        let cancel = lock.withLock {
            defer { cancelUpstream = nil }
            return cancelUpstream
        }
        cancel?()
    }

    func configure(requestBytes: Int = 0, storageMB: Int = Int.max, onDetach: @escaping @Sendable (String) -> Void) {
        lock.withLock {
            let unit = 1024 * 1024
            captureBudget = min(max(storageMB, 1), Int.max / unit) * unit - requestBytes
            mayContinue = captureBudget > 0
            self.onDetach = onDetach
        }
    }

    func prepareTransport(wireBytes: Int, retainedResponseBytes: Int = 0) throws -> Transport {
        try lock.withLock {
            guard !detached && !peerClosed else { throw CancellationError() }
            submitted = false
            attempt &+= 1
            responseBudget = captureBudget - wireBytes
            upstreamBytes = retainedResponseBytes
            return Transport(watch: self, attempt: attempt)
        }
    }

    // Called only for a completed upload or an actual upstream response.
    func beginTransport(_ number: UInt? = nil) throws {
        try lock.withLock {
            guard !detached && !peerClosed, number == nil || number == attempt else { throw CancellationError() }
            submitted = true
        }
    }

    // Even after a disconnect, failures still need normal quota/cooldown
    // processing. Only the decision to start another attempt is gated.
    func finishTransport() -> Bool {
        lock.withLock {
            attempt &+= 1
            submitted = false
            return !detached && !peerClosed
        }
    }

    func endTransport() throws {
        guard finishTransport() else { throw CancellationError() }
    }

    // Only the active transport and retained earlier rounds count. The client
    // output survives retries, but a failed attempt's upstream bytes do not.
    private var fitsCapture: Bool {
        !clientTruncated && capturedBytes <= CaptureText.fieldByteLimit &&
            responseBudget > 0 && upstreamBytes + chunkBytes < responseBudget - capturedBytes
    }

    func checkCapture(bytes: Int, truncated: Bool = false, chunks: Int = 0) throws {
        try updateBudget {
            capturedBytes = bytes
            chunkBytes = max(chunkBytes, chunks)
            if truncated { clientTruncated = true }
        }
    }

    func checkUpstream(retainedResponseBytes: Int) throws {
        try updateBudget { upstreamBytes = retainedResponseBytes }
    }

    private func updateBudget(_ update: () -> Void) throws {
        let stop = lock.withLock {
            update()
            return detached && !fitsCapture
        }
        if stop {
            stopUpstream()
            throw CancellationError()
        }
    }

    // The client has received the terminal event or the entire response.
    // A close during tail reads or FIN teardown must not change its status.
    @discardableResult
    func delivered() -> Bool {
        lock.withLock {
            mayContinue = false
            submitted = false
            attempt &+= 1
            return !detached
        }
    }

    func arm() throws {
        let shouldCancel = lock.withLock {
            observation = .receiving
            return peerClosed && !detached
        }
        if shouldCancel {
            stopUpstream()
            throw CancellationError()
        }
    }

    func disarm() { lock.withLock { observation = .flushing } }

    func markPeerClosed(_ signal: DisconnectSignal = .eof) -> Bool {
        let stop = lock.withLock {
            peerClosed = true
            // While flushing a terminal frame, the write result decides
            // whether delivery succeeded. arm() will observe a pending EOF.
            switch observation {
            case .readingRequest: return signal != .eof
            case .flushing where signal != .writeFailed: return false
            case .flushing, .receiving:
                if detachLocked() { return false }
                mayContinue = false
                return true
            }
        }
        if stop { stopUpstream() }
        return stop
    }

    func detach() -> Bool {
        lock.withLock { detachLocked() }
    }

    private func detachLocked() -> Bool {
        if detached { return true }
        guard mayContinue, submitted, fitsCapture,
              let requestID, slots.acquire() else { return false }
        detached = true
        onDetach?(requestID)
        return true
    }

    func finish() {
        lock.withLock {
            if detached { slots.release() }
            mayContinue = false
            peerClosed = true
            submitted = false
            detached = false
            onDetach = nil
            cancelUpstream = nil
        }
    }
}
