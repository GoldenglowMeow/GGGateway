import Foundation
import struct NIOCore.CircularBuffer

enum AsyncChannelReceive<Element: Sendable>: Sendable {
    case element(Element)
    case closed
    case timedOut
}

/// Single-lock async queue where buffer, close state, and active waiter share one lock,
/// so concurrent push() and deadline timeout/cancellation can never drop an element.
final class AsyncBufferedChannel<Element: Sendable>: @unchecked Sendable {
    private let lock = NSLock()
    // Slow downstream writes can let many frames accumulate. Pop in O(1).
    private var buffer = CircularBuffer<Element>()
    private var isClosed = false
    private var nextWaiterID: UInt64 = 0
    private var waiter: (id: UInt64, continuation: CheckedContinuation<AsyncChannelReceive<Element>, Error>)?

    func push(_ element: Element, replacingPending: Bool = false) {
        let cont: CheckedContinuation<AsyncChannelReceive<Element>, Error>? = lock.withLock {
            guard !isClosed else { return nil }
            if replacingPending { buffer = CircularBuffer() }
            if let current = waiter {
                waiter = nil
                return current.continuation
            }
            buffer.append(element)
            return nil
        }
        cont?.resume(returning: .element(element))
    }

    func close(discardPending: Bool = false) {
        let cont: CheckedContinuation<AsyncChannelReceive<Element>, Error>? = lock.withLock {
            isClosed = true
            if discardPending { buffer = CircularBuffer() }
            let current = waiter
            waiter = nil
            return current?.continuation
        }
        cont?.resume(returning: .closed)
    }

    private func finishWaiter(id: UInt64, result: Result<AsyncChannelReceive<Element>, Error>) {
        let cont: CheckedContinuation<AsyncChannelReceive<Element>, Error>? = lock.withLock {
            guard let current = waiter, current.id == id else { return nil }
            waiter = nil
            return current.continuation
        }
        cont?.resume(with: result)
    }

    func receive(deadline: ContinuousClock.Instant?) async throws -> AsyncChannelReceive<Element> {
        try Task.checkCancellation()
        let (immediate, waiterID) = lock.withLock { () -> (AsyncChannelReceive<Element>?, UInt64) in
            if let value = buffer.popFirst() { return (.element(value), 0) }
            if isClosed {
                return (.closed, 0)
            }
            nextWaiterID &+= 1
            return (nil, nextWaiterID)
        }
        if let immediate { return immediate }

        let timer: Task<Void, Never>? = if let deadline {
            Task.detached { [weak self] in
                do { try await ContinuousClock().sleep(until: deadline) } catch { return }
                self?.finishWaiter(id: waiterID, result: .success(.timedOut))
            }
        } else {
            nil
        }
        defer { timer?.cancel() }

        return try await withTaskCancellationHandler {
            try await withCheckedThrowingContinuation { continuation in
                let immediateResult: Result<AsyncChannelReceive<Element>, Error>? = lock.withLock {
                    if Task.isCancelled {
                        return .failure(CancellationError())
                    }
                    if let value = buffer.popFirst() { return .success(.element(value)) }
                    if isClosed {
                        return .success(.closed)
                    }
                    if let deadline, ContinuousClock.now >= deadline {
                        return .success(.timedOut)
                    }
                    waiter = (waiterID, continuation)
                    return nil
                }
                if let immediateResult {
                    continuation.resume(with: immediateResult)
                }
            }
        } onCancel: {
            finishWaiter(id: waiterID, result: .failure(CancellationError()))
        }
    }
}
