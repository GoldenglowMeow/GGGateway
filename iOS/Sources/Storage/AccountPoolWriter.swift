import Foundation

/// User edits run in order. Other accounts can continue to change during a
/// Keychain write. Hold their snapshots until the result of the edit is known.
@MainActor
final class AccountPoolWriter {
    typealias Change = @MainActor (inout AccountPoolState) -> Void
    private let queue = SignerWorkQueue()
    private let write: @MainActor (AccountPoolState) async throws -> Void
    private let enqueue: @MainActor (AccountPoolState) -> Void
    private var committing = false
    private var needsSave = false

    init(
        write: @escaping @MainActor (AccountPoolState) async throws -> Void,
        enqueue: @escaping @MainActor (AccountPoolState) -> Void
    ) {
        self.write = write
        self.enqueue = enqueue
    }

    func save(_ state: AccountPoolState) {
        if committing { needsSave = true }
        else { enqueue(state) }
    }

    func commit(
        read: @escaping @MainActor () -> AccountPoolState,
        publish: @escaping @MainActor (AccountPoolState) -> Void,
        change: @escaping Change
    ) async throws {
        try Task.checkCancellation()
        let job = queue.submit { [self] in
            var candidate = read()
            change(&candidate)
            committing = true
            defer {
                committing = false
                if needsSave {
                    needsSave = false
                    enqueue(read())
                }
            }
            try await write(candidate)
            // Reapply just the confirmed edit, preserving intervening updates
            // and the latest account order. Never publish a stale whole pool.
            var latest = read()
            change(&latest)
            publish(latest)
        }
        // A queued edit can be cancelled. Once writing starts, the caller must
        // observe its real outcome before tearing down the edited account.
        try await withTaskCancellationHandler {
            try await job.value
        } onCancel: {
            job.cancel()
        }
    }
}
