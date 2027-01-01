import Foundation
import XCTest
@testable import GGGateway

final class AccountLifecycleTests: XCTestCase {
    private enum Failure: Error { case storage }

    @MainActor private final class MemoryPool {
        var state = AccountPoolState()
        var saved: [AccountPoolState] = []
        let started = PendingCallback<Void>()
        let release = PendingCallback<Void>()
        var fail = false

        private(set) var writer: AccountPoolWriter!

        init() {
            writer = AccountPoolWriter(write: { [unowned self] candidate in
                started.resolve(.success(()))
                try await release.value()
                if fail { throw Failure.storage }
                saved.append(candidate)
            }, enqueue: { [unowned self] in saved.append($0) })
        }

        func commit(_ change: @escaping AccountPoolWriter.Change) async throws {
            try await writer.commit(read: { self.state }, publish: { self.state = $0 }, change: change)
        }
    }

    @MainActor
    func testFailedEditKeepsPreviousSessionAndConcurrentChanges() async throws {
        let pool = MemoryPool()
        var previous = StoredSession()
        previous.email = "old@example.invalid"
        let account = AccountProfile(id: UUID(), label: "original", session: previous)
        pool.state.accounts = [account]
        pool.fail = true
        let edit = Task {
            let revision = UUID(), store = UUID(), now = Date()
            try await pool.commit {
                $0.replaceSession(for: account.id, with: StoredSession(), revision: revision, store: store, at: now)
            }
        }
        try await pool.started.value()
        pool.state.accounts[0].isEnabled = false
        pool.writer.save(pool.state)
        XCTAssertTrue(pool.saved.isEmpty)
        pool.release.resolve(.success(()))
        do { try await edit.value; XCTFail("failed write reported success") }
        catch Failure.storage {}
        XCTAssertEqual(pool.saved, [pool.state])
        XCTAssertFalse(pool.state.accounts[0].isEnabled)
        XCTAssertEqual(pool.state.accounts[0].session, previous)
        XCTAssertEqual(pool.state.accounts[0].websiteIdentifier, account.id)
        XCTAssertTrue(pool.state.unusedWebsiteStores.isEmpty)
    }

    @MainActor
    func testQueuedEditsMergeWithNewerStateAndCancelBeforeSaving() async throws {
        let pool = MemoryPool()
        let first = AccountProfile(id: UUID(), label: "first")
        let second = AccountProfile(id: UUID(), label: "second")
        let third = AccountProfile(id: UUID(), label: "third")
        pool.state.accounts = [first]
        let saving = Task { try await pool.commit { $0.accounts.append(second) } }
        try await pool.started.value()
        let cancelled = Task { try await pool.commit { $0.removeAccount(id: first.id) } }
        cancelled.cancel()
        let queued = Task { try await pool.commit { $0.accounts.append(third) } }
        pool.state.accounts[0].session.accountTier = .ultra
        pool.writer.save(pool.state)
        XCTAssertEqual(pool.state.accounts.count, 1)
        pool.release.resolve(.success(()))
        try await saving.value
        do { try await cancelled.value; XCTFail("cancelled edit saved") }
        catch is CancellationError {}
        try await queued.value
        XCTAssertEqual(pool.state.accounts.map(\.id), [first.id, second.id, third.id])
        XCTAssertEqual(pool.state.accounts.first?.session.accountTier, .ultra)
        XCTAssertEqual(pool.saved.last, pool.state)
        XCTAssertTrue(pool.saved.allSatisfy { $0.accounts.first?.id == first.id })
    }

    func testLoginReplacementAndDeletionSurviveRestartWithoutReusingOldStores() throws {
        let id = UUID(), replacement = UUID(), revision = UUID()
        let legacy = Data("""
        {"accounts":[{"id":"\(id.uuidString)","label":"A","loginRequired":true}]}
        """.utf8)
        var pool = try JSONDecoder().decode(AccountPoolState.self, from: legacy)
        XCTAssertEqual(pool.accounts.first?.websiteIdentifier, id)
        XCTAssertTrue(pool.pendingWebsiteDeletes.isEmpty)
        var draft = StoredSession()
        draft.email = "new@example.invalid"
        pool.replaceSession(for: id, with: draft, revision: revision, store: replacement, at: Date())
        let restored = try JSONDecoder().decode(AccountPoolState.self, from: JSONEncoder().encode(pool))
        XCTAssertEqual(restored.accounts.first?.websiteIdentifier, replacement)
        XCTAssertEqual(restored.accounts.first?.modelCatalogRevision, revision)
        XCTAssertEqual(restored.accounts.first?.session.email, draft.email)
        XCTAssertNil(restored.accounts.first?.loginRequired)
        XCTAssertEqual(restored.unusedWebsiteStores, [id])
        pool.pendingWebsiteDeletes.insert(replacement)
        XCTAssertEqual(pool.unusedWebsiteStores, [id])
        pool.removeAccount(id: id)
        let deleted = try JSONDecoder().decode(AccountPoolState.self, from: JSONEncoder().encode(pool))
        XCTAssertTrue(deleted.accounts.isEmpty)
        XCTAssertEqual(deleted.unusedWebsiteStores, [id, replacement])
    }

    func testEstablishedIndexChangeInvalidatesOldOutcomesAndTier() {
        var original = StoredSession()
        original.email = "first@example.invalid"
        original.accountTier = .ultra
        original.applyWAAContext(visitID: "previous", context: "previous", pageMissing: false)
        var changed = original
        changed.updatePageIdentity(index: "1", email: nil)
        XCTAssertTrue(changed.invalidatesCredentialRevision(comparedTo: original))
        XCTAssertFalse(changed.hasWAAContext)
        XCTAssertEqual(changed.accountTier, .unknown)
        XCTAssertTrue(changed.email.isEmpty)
        var firstDiscovery = StoredSession()
        firstDiscovery.updatePageIdentity(index: "1", email: "hello@example.invalid")
        XCTAssertFalse(firstDiscovery.invalidatesCredentialRevision(comparedTo: StoredSession()))
    }

    func testPartialPageTemplatesCannotInheritUnrelatedMetadata() {
        let visit = "x-aistudio-visit-id", context = "x-goog-ext-519733851-bin"
        for next in [[visit: "second"], [context: "second"], [:], [visit: "second", context: "second"]] {
            var session = StoredSession()
            session.templateHeaders = ["x-unrelated": "keep"]
            session.applyWAAContext(visitID: "first", context: "first", pageMissing: false)
            session.applyPageTemplate(next)
            XCTAssertEqual(session.templateHeaders[visit], next[visit])
            XCTAssertEqual(session.templateHeaders[context], next[visit] == nil ? nil : next[context])
            XCTAssertEqual(session.templateHeaders["x-unrelated"], "keep")
            XCTAssertNil(session.waaMetadata)
        }
    }

    func testCatalogEligibilityTracksVerification() {
        var account = AccountProfile(id: UUID(), label: "test")
        account.session.cookies = [AuthCookieRecord(name: "SAPISID", value: "fixture")]
        account.verificationRequiredMessage = "pending"
        XCTAssertFalse(account.canLoadCatalog)
        account.verificationRequiredMessage = nil
        XCTAssertTrue(account.canLoadCatalog)
    }
}
