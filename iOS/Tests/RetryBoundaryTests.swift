import Foundation
import XCTest
@testable import GGGateway

final class RetryBoundaryTests: XCTestCase {
    func testSignatureAndOrdinaryFinishAreProvisionalButBlocksAndContentCommit() {
        let signature = GeminiPartDecoded(text: "", thoughtSignature: "pending")
        XCTAssertFalse(GeminiDecodedChunk(parts: [signature]).commitsOutput)
        XCTAssertFalse(GeminiDecodedChunk(finishReason: "STOP").commitsOutput)
        XCTAssertTrue(GeminiDecodedChunk(finishReason: "SAFETY").commitsOutput)
        XCTAssertTrue(GeminiDecodedChunk(promptFeedback: .init(blockReason: "OTHER", blockReasonMessage: "")).commitsOutput)
        let content: [GeminiPartDecoded] = [
            .init(text: "visible"), .init(text: "reasoning", thought: true),
            .init(inlineData: ("image/png", "AA==")), .init(fileData: ("text/plain", "fixture")),
            .init(functionCall: ("call", "function", .object([:]))),
            .init(functionResponse: ("call", "function", .object([:]))),
            .init(serverTool: .object([:])), .init(executableCode: ("PYTHON", "pass")),
            .init(codeExecutionResult: ("OUTCOME_OK", "ok"))
        ]
        for part in content {
            XCTAssertTrue(GeminiDecodedChunk(parts: [part]).commitsOutput)
        }
    }

    func testExplicitBlockEndsContinuation() throws {
        let settings = MakerSuiteOutputContinuation(totalLimit: 65536, defaultLimit: 65536, wire: [])
        var round = MakerSuiteOutputContinuation.Round(settings)
        _ = try round.process(GeminiDecodedChunk(finishReason: "CONTINUATION", continuationToken: "cursor"))
        let blocked = try round.process(GeminiDecodedChunk(finishReason: "SAFETY"))
        XCTAssertEqual(blocked?.finishReason, "SAFETY")
        XCTAssertTrue(blocked?.commitsOutput == true)
        XCTAssertNil(try round.nextToken())
    }

    func testRepeatedDailyDetailsAndIndependentResetGroups() {
        let type = "type.googleapis.com/google.internal.alkali.applications.makersuite.v1.GeminiApiErrorDetails"
        func violation(_ model: String, _ id: String) -> JSONValue {
            .array([.array([.array([.null, .null, .null, .null, .string(id),
                .array([.array([.string("model"), .string(model)])])])])])
        }
        let requests = MakerSuiteHTTPError.DailyQuota.Metric.requests.rawValue
        let tokens = MakerSuiteHTTPError.DailyQuota.Metric.tokens.rawValue
        var first = Array(repeating: JSONValue.null, count: 33)
        first[28] = violation("gemini-4-carbon", requests)
        first[32] = .array([.int(1_800_000_900)])
        var second = Array(repeating: JSONValue.null, count: 34)
        second[28] = violation("gemini-4-carbon", tokens)
        second[29] = violation("gemini-4-neon", requests)
        second[33] = .array([.int(1_800_001_800)])
        let details: [JSONValue] = [.array([.string(type), .array(first)]), .array([.string(type), .array(second)])]
        let raw = JSONValue.array([.int(8), .string("Quota exceeded"), .array(details)]).encodedString()
        let failure = MakerSuiteHTTPError(statusCode: 429, rawBody: raw)
        XCTAssertEqual(failure.retryCause(for: "gemini-4-neon"), .daily)
        XCTAssertEqual(failure.retryCause(for: "other"), .rate)
        XCTAssertEqual(failure.matchingDailyQuotas(for: "gemini-4-neon").count, 1)
        let now = Date(timeIntervalSince1970: 1_800_000_000)
        XCTAssertEqual(failure.modelCooldown(for: "gemini-4-neon", now: now)?.until, now.addingTimeInterval(1800))
        XCTAssertEqual(failure.modelCooldown(for: "gemini-4-carbon", now: now)?.until, now.addingTimeInterval(900))
    }

    func testRedirectAndWaitHintsPreserveErrorPolicy() {
        let redirect = MakerSuiteHTTPError(statusCode: 302, rawBody: "")
        XCTAssertEqual(redirect.retryCause(for: "gemini-4-neon"), .other)
        XCTAssertEqual(MakerSuiteClient.UpstreamError.httpError(redirect).statusCode, 502)
        let error = MakerSuiteClient.UpstreamError.responseFailure(status: 502, message: "Invalid response", retryAfter: 120)
        XCTAssertEqual(error.retryAfterSeconds, 120)
        XCTAssertEqual(error.statusCode, 502)
    }
}
