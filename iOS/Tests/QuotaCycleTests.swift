import Foundation
import XCTest
@testable import GGGateway

@MainActor
final class QuotaCycleTests: XCTestCase {
    private let flash = "gemini-3.8-flash"
    private let neon = "gemini-4-neon"

    private func profile(_ label: String, _ tier: AccountTier = .free) -> AccountProfile {
        var session = StoredSession()
        session.cookies = [AuthCookieRecord(name: "SAPISID", value: "fixture")]
        session.accountTier = tier
        return AccountProfile(id: UUID(), label: label, session: session)
    }

    private func withStore(_ body: (ModelQuotaStore, UserDefaults) throws -> Void) throws {
        let suite = "com.gggateway.tests.\(UUID().uuidString)"
        let defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }
        try body(ModelQuotaStore(userDefaults: defaults), defaults)
    }

    func testTierAndSuffixArePerAccountAndPausedListIsEmpty() async throws {
        let first = profile("A", .pro), second = profile("B", .pro)
        let full = PlaygroundCatalogModel(upstreamModel: neon, displayName: "Neon", thinkingLevels: ["LOW", "HIGH", "XHIGH"])
        var limited = full
        limited.thinkingLevels = ["LOW", "HIGH"]
        for reverse in [false, true] {
            let entries = PlaygroundCatalogEntry.merged([(first, [reverse ? limited : full]), (second, [reverse ? full : limited])])
            let spec = try XCTUnwrap(PlaygroundModelCatalog.resolve("pg-\(neon)-search-xhigh", discoveredEntries: entries))
            XCTAssertEqual(spec.allows(first), !reverse)
            XCTAssertEqual(spec.allows(second), reverse)
            let entry = try XCTUnwrap(entries.first)
            XCTAssertTrue(entry.schedulableAccounts(in: [first, second], paused: true).isEmpty)
            XCTAssertEqual(entry.schedulableAccounts(in: [first, second], paused: false).count, 2)
        }
        let refreshed = PlaygroundCatalogEntry.merged([(first, [limited])])
        XCTAssertNil(PlaygroundModelCatalog.resolve("pg-\(neon)-xhigh", discoveredEntries: refreshed))
    }

    func testNearEqualScoresUseAConsistentOrder() async throws {
        try withStore { store, _ in
            for tokens in [
                [120000, 120400, 120800],
                [122972, 122241, 120757, 121814, 122563, 122168, 121501, 120830,
                 120678, 120947, 122626, 120790, 120398, 121488, 122697, 120907,
                 120353, 120831, 121831, 122807, 122364, 120345, 122369, 122061,
                 121208, 122854, 120335, 122609, 120711, 120077, 120527, 121037]
            ] {
                let accounts = tokens.indices.map { profile("A\($0)") }
                let usage = Dictionary(uniqueKeysWithValues: zip(accounts, tokens).map {
                    ($0.id, [flash: ModelCycleUsage(calls: 1, tokens: $1)])
                })
                for selected in [nil, accounts.first?.id] {
                    let result = store.computeModelStats(models: [flash], accounts: accounts, usageByAccount: usage,
                                                         period: .current, scopedAccountID: selected)
                    let row = try XCTUnwrap(result.used.first)
                    let expected = selected == nil ? tokens.sorted(by: >) : [tokens[0]]
                    XCTAssertEqual(row.perAccount.map(\.tokens), expected)
                    XCTAssertEqual(row.calls, selected == nil ? accounts.count : 1)
                }
            }
        }
    }

    func testHistoricalTierAndDirectBuiltInAllowance() async throws {
        try withStore { store, _ in
            let a = profile("A", .pro), deleted = UUID()
            let prior = [flash: ModelCycleUsage(calls: 2, lastKnownTier: .ultra)]
            let choices = ModelQuotaStore.cycleAccounts(accounts: [a], usage: [a.id: prior, deleted: prior],
                                                       labels: [:], tiers: [:], period: .previous)
            XCTAssertEqual(choices.map(\.session.accountTier), [.ultra, .ultra])
            XCTAssertEqual(choices.last?.isEnabled, false)
            XCTAssertEqual(a.session.accountTier, .pro)
            let partial = [PlaygroundCatalogModel(upstreamModel: flash, displayName: "Flash")]
            let entries = PlaygroundCatalogEntry.merged([(a, partial)])
            for selected in [nil, a.id] {
                let rows = store.computeModelStats(models: [neon], catalogEntries: entries, usesDefaults: false,
                    accountModels: [a.id: partial], accounts: [a], usageByAccount: [a.id: [neon: ModelCycleUsage(calls: 1)]],
                    period: .current, scopedAccountID: selected)
                let row = try XCTUnwrap(rows.used.first)
                XCTAssertEqual(row.capRequests, 50)
                XCTAssertEqual(row.remainingRequests, 49)
            }
        }
    }

    func testSharedAndMixedPoolLimits() async throws {
        try withStore { store, _ in
            XCTAssertTrue(QuotaRestrictionKind.requests.restrictsRequests)
            XCTAssertFalse(QuotaRestrictionKind.requests.restrictsTokens)
            XCTAssertFalse(QuotaRestrictionKind.mixed.restrictsRequests)
            XCTAssertFalse(QuotaRestrictionKind.mixed.restrictsTokens)
            let a = profile("A"), b = profile("B")
            let req = ModelCycleUsage(calls: 2, tokens: 19, hitRequestLimit: true, lastRequestLimitAt: .now)
            let tok = ModelCycleUsage(calls: 2, tokens: 19, hitTokenLimit: true, lastTokenLimitAt: .now)
            let both = ModelCycleUsage(calls: 2, tokens: 19, hitRequestLimit: true, hitTokenLimit: true,
                                       lastRequestLimitAt: .now, lastTokenLimitAt: .now)
            for (first, second, expected) in [(req, req, QuotaRestrictionKind.requests), (tok, both, .tokens),
                                              (req, tok, .mixed), (both, both, .both)] {
                let rows = store.computeModelStats(models: [flash], accounts: [a, b],
                    usageByAccount: [a.id: [flash: first], b.id: [flash: second]], period: .current, scopedAccountID: nil)
                let row = try XCTUnwrap(rows.used.first)
                XCTAssertEqual(row.restriction, expected)
                XCTAssertEqual(row.remainingRequests, 0)
            }
        }
    }

    func testParticipantCountsAgreeWithHistoryWithoutChangingCharges() async throws {
        let a = UUID(), b = UUID(), final = UUID()
        let midnight = InvocationDay.interval(at: .now).start
        let start = midnight.addingTimeInterval(-2), today = midnight.addingTimeInterval(3)
        let day = InvocationDay.key(at: today), previous = InvocationDay.key(at: start)
        var record = RequestRecord(id: "retry", startedAt: start, quotaDay: previous, protocolKind: .openAI,
            path: "/v1/chat/completions", model: flash, upstreamModel: flash, thinkingLevel: nil,
            disableThinking: false, delivery: .sync, clientUserAgent: nil, accountID: final, status: .success)
        record.quotaAttempts = [
            QuotaAttemptRecord(accountID: a, upstreamModel: flash, startedAt: start, quotaDay: previous, hitRequestLimit: true),
            QuotaAttemptRecord(accountID: b, upstreamModel: flash, startedAt: midnight, quotaDay: day, hitTokenLimit: true),
            QuotaAttemptRecord(accountID: b, upstreamModel: flash, startedAt: today, quotaDay: day, countedCall: true, tokens: 19)
        ]
        let live = InvocationHistory(day: day)
        var saved = live
        saved.countParticipants(record)
        XCTAssertEqual(live.todayCounts(live: [record, record], at: start).total, 1)
        XCTAssertEqual(live.todayCounts(live: [record], at: today).total, 0)
        XCTAssertEqual(live.todayCounts(accountID: a, live: [record], at: start).total, 1)
        for id in [a, b, final] {
            let filter = InvocationHistoryFilter(range: .currentCycle, accountID: id)
            let expected = filter.matches(record, now: today, day: day, previousDay: previous) ? 1 : 0
            XCTAssertEqual(expected, id == a ? 0 : 1)
            XCTAssertEqual(live.todayCounts(accountID: id, live: [record, record], at: today).total, expected)
            XCTAssertEqual(saved.todayCounts(accountID: id, live: [], at: today).total, expected)
        }
        var usage: [UUID: [String: ModelCycleUsage]] = [:]
        ModelCycleUsage.apply(record, into: &usage)
        XCTAssertEqual(usage[b]?[flash]?.calls, 1)
        XCTAssertEqual(usage[b]?[flash]?.tokens, 19)
        XCTAssertEqual(usage[a]?[flash]?.calls, 0)
    }

    func testDenialsAndRecoveryHaveIndependentQuotaDays() async throws {
        let a = profile("A")
        let midnight = InvocationDay.interval(at: .now).start
        let previous = midnight.addingTimeInterval(-2), current = midnight.addingTimeInterval(3)
        for sameMetric in [false, true] {
            let trace = InvocationTrace(RequestRecord(
                id: "retry", startedAt: previous, quotaDay: InvocationDay.key(at: previous),
                protocolKind: .openAI, path: "/v1/chat/completions", model: flash, upstreamModel: flash,
                thinkingLevel: nil, disableThinking: false, delivery: .sync, clientUserAgent: nil
            ))
            trace.enableQuotaTracking()
            trace.select(a, strategy: .fillFirst, at: previous)
            trace.recordUpstreamCallAccepted(accountID: a.id, upstreamModel: flash, at: previous)
            trace.recordDailyQuotaHit(accountID: a.id, upstreamModel: flash, hitRequestLimit: true,
                                      hitTokenLimit: false, at: previous.addingTimeInterval(1))
            trace.recordDailyQuotaHit(accountID: a.id, upstreamModel: flash, hitRequestLimit: sameMetric,
                                      hitTokenLimit: !sameMetric, at: current)
            trace.recordUpstreamCallAccepted(accountID: a.id, upstreamModel: flash, at: current.addingTimeInterval(1))
            trace.recordQuotaRecovery(accountID: a.id, upstreamModel: flash, at: current.addingTimeInterval(1))
            let record = trace.complete(status: .success, code: 200, errorStatus: nil, error: nil)
            func usage(at date: Date) throws -> ModelCycleUsage {
                var map: [UUID: [String: ModelCycleUsage]] = [:]
                ModelCycleUsage.apply(record, targetDay: InvocationDay.key(at: date), into: &map)
                return try XCTUnwrap(map[a.id]?[flash])
            }
            let earlier = try usage(at: previous), latest = try usage(at: current)
            XCTAssertEqual(earlier.calls, 1)
            XCTAssertTrue(earlier.hasUnrecoveredRequestLimit(after: .distantPast))
            XCTAssertEqual(latest.calls, 0)
            XCTAssertEqual(latest.hitRequestLimit, sameMetric)
            XCTAssertEqual(latest.hitTokenLimit, !sameMetric)
            XCTAssertFalse(latest.hasUnrecoveredRequestLimit(after: .distantPast))
            XCTAssertFalse(latest.hasUnrecoveredTokenLimit(after: .distantPast))
        }
    }

    func testQuotaReadFailureProtectsUnrelatedModelsUntilRecovery() async throws {
        try withStore { store, defaults in
            let key = ModelQuotaStore.defaultsKey
            let original = ModelQuotaCap(maxRequests: 251, maxTokens: 10_000_000)
            try store.setCap(original, for: neon, tier: .pro)
            let data = try XCTUnwrap(defaults.data(forKey: key))
            var object = try XCTUnwrap(JSONSerialization.jsonObject(with: data) as? [String: Any])
            object.removeValue(forKey: "isImported")
            let legacy = try JSONSerialization.data(withJSONObject: object)
            defaults.set(legacy, forKey: key)
            let compatible = ModelQuotaStore(userDefaults: defaults)
            XCTAssertEqual(compatible.cap(for: neon, tier: .pro), original)
            let preview = try compatible.previewImport(jsonString: #"{"Pro":{"pg-gemini-3.8-flash":[7,8]}}"#, knownModels: [])
            let broken = Data("{".utf8)
            defaults.set(broken, forKey: key)
            let reopened = ModelQuotaStore(userDefaults: defaults)
            XCTAssertTrue(reopened.readFailed)
            XCTAssertThrowsError(try reopened.setCap(original, for: flash, tier: .pro))
            XCTAssertThrowsError(try reopened.applyImport(preview))
            XCTAssertThrowsError(try reopened.restoreDefault(for: flash, tier: .pro))
            XCTAssertThrowsError(try reopened.restoreAllDefaults())
            XCTAssertEqual(defaults.data(forKey: key), broken)
            defaults.set(legacy, forKey: key)
            try reopened.applyImport(preview)
            XCTAssertFalse(reopened.readFailed)
            let restored = ModelQuotaStore(userDefaults: defaults)
            XCTAssertEqual(restored.cap(for: neon, tier: .pro), original)
            XCTAssertEqual(restored.cap(for: flash, tier: .pro).maxRequests, 7)
        }
    }
}
