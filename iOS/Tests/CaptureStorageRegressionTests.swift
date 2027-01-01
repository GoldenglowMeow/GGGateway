import Foundation
import XCTest
@testable import GGGateway

final class CaptureStorageRegressionTests: XCTestCase {
    func testBoundedCaptureAdmissionReleasesBothLimits() {
        var budget = CaptureWriteBudget(byteLimit: 10, countLimit: 2)
        XCTAssertTrue(budget.reserve(11))
        XCTAssertFalse(budget.reserve(1))
        XCTAssertFalse(budget.reserve(11))
        budget.release(11)
        XCTAssertTrue(budget.reserve(6))
        XCTAssertFalse(budget.reserve(11))
        XCTAssertFalse(budget.reserve(5))
        XCTAssertTrue(budget.reserve(4))
        XCTAssertFalse(budget.reserve(0))
        budget.release(6)
        budget.release(4)
        XCTAssertEqual(budget.bytes, 0)
        XCTAssertEqual(budget.count, 0)
        XCTAssertTrue(budget.reserve(10))
    }

    func testIndexRestoresFractionalTimeAndLegacyMillisecondIDs() throws {
        let encoder = JSONEncoder()
        encoder.dateEncodingStrategy = .iso8601
        let decoder = JSONDecoder()
        decoder.dateDecodingStrategy = .iso8601
        let start = Date(timeIntervalSince1970: 1_800_000_000)
        func summary(_ ms: Int) -> RawCaptureSummary {
            RawCaptureSummary(
                id: "1800000000\(ms)-abc", invocationID: nil,
                createdAt: start.addingTimeInterval(Double(ms) / 1000 + 0.000125),
                category: .chat, method: "POST", clientPath: "/test", protocolKind: "Gemini",
                model: "test", accountLabel: "", stream: false, httpStatus: 200, durationMs: 1, byteSize: 1,
                errorMessage: nil
            )
        }
        let newest = summary(900)
        let encoded = try encoder.encode(newest)
        let restored = try decoder.decode(RawCaptureSummary.self, from: encoded)
        XCTAssertEqual(restored.createdAt, newest.createdAt)
        var legacy = try XCTUnwrap(JSONSerialization.jsonObject(with: encoded) as? [String: Any])
        legacy.removeValue(forKey: "creationSeconds")
        let older = summary(100)
        let legacyNewest = try decoder.decode(RawCaptureSummary.self, from: JSONSerialization.data(withJSONObject: legacy))
        XCTAssertEqual(legacyNewest.createdAt.timeIntervalSince1970, 1_800_000_000.9, accuracy: 0.000001)
        XCTAssertEqual([older, legacyNewest].sorted(by: RawCaptureSummary.newer).first?.id, newest.id)
    }
}
