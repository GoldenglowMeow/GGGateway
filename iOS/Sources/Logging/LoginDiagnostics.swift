import Foundation

/// A fixed set of presence bits, never the values, domains, arbitrary names or digests.
struct LoginCookies: Equatable, Sendable {
    private static let names = ["SID", "__Secure-1PSID", "__Secure-3PSID", "HSID", "SSID",
                                "SAPISID", "__Secure-1PAPISID", "__Secure-3PAPISID"]
    private var bits = 0

    init(header: String?) {
        guard let header else { return }
        for item in header.split(separator: ";") {
            guard let separator = item.firstIndex(of: "="),
                  item[item.index(after: separator)...].contains(where: { !$0.isWhitespace }) else { continue }
            include(item[..<separator].trimmingCharacters(in: .whitespaces))
        }
    }

    init(session: StoredSession) {
        for cookie in session.effectiveCookies(for: MakerSuiteClient.generateURL, fallbackHost: "alkalimakersuite-pa.clients6.google.com") {
            include(cookie.name)
        }
    }

    private mutating func include(_ name: String) {
        if let index = Self.names.firstIndex(of: name) { bits |= 1 << index }
    }

    var summary: String {
        if bits == 0 { return "八项均无" }
        if bits == (1 << Self.names.count) - 1 { return "八项齐全" }
        return "缺 " + Self.names.enumerated().compactMap { bits & (1 << $0.offset) == 0 ? $0.element : nil }.joined(separator: ",")
    }

    // Skip ordinary SIDCC refreshes. Do not copy URL text or server-supplied names into the log.
    static func responseSource(_ url: URL, applied: [HTTPCookie]) -> String? {
        guard applied.contains(where: { names.contains($0.name) }) else { return nil }
        let endpoint: UpstreamDiagnostics.Endpoint
        switch url {
        case MakerSuiteClient.generateURL: endpoint = .generate
        case MakerSuiteClient.listModelsURL: endpoint = .models
        case MakerSuiteClient.benefitTierURL: endpoint = .tier
        case WAAProtocol.loggingContextURL: endpoint = .logging
        case WAAProtocol.acceptTermsURL: endpoint = .terms
        case WAAProtocol.createURL: endpoint = .challenge
        default: endpoint = .page
        }
        return endpoint.rawValue + " 响应回写"
    }

    static func change(_ stage: String?, accountID: UUID, from before: StoredSession, to after: StoredSession) {
        guard let stage else { return }
        let old = Self(session: before)
        let new = Self(session: after)
        guard old != new || stage != "WebKit 同步" else { return }
        DiagnosticLogger.shared.debug("Session", "[\(accountID.uuidString.prefix(6))] 认证诊断 \(stage) · 生成接口 [\(old.summary)] → [\(new.summary)]")
    }

    static func log(_ stage: String, accountID: UUID?, session: StoredSession) {
        let index = UInt(session.authUserIndex).map(String.init) ?? "?"
        let account = accountID.map { String($0.uuidString.prefix(6)) } ?? "新账号"
        DiagnosticLogger.shared.debug("Session", "[\(account)] 认证诊断 \(stage) · user=\(index) [\(Self(session: session).summary)]")
    }
}

/// Keep only the last successful observation per account, credential revision and endpoint.
/// Compare with the baseline at dispatch, even if a concurrent request finishes first.
final class LoginDiagnostics: @unchecked Sendable {
    static let shared = LoginDiagnostics()
    typealias Observation = @Sendable (Int, String?) -> Void

    private static func failureKind(_ message: String?) -> String {
        let text = message?.prefix(4096).lowercased() ?? ""
        if text.contains("missing required authentication credential") { return "missing" }
        if text.contains("invalid authentication credential") { return "invalid" }
        if text.contains("unauthorized_client") { return "unauthorized_client" }
        return "other"
    }

    private struct Scope: Hashable {
        let account: UUID
        let revision: UUID?
        let endpoint: UpstreamDiagnostics.Endpoint
    }

    private struct Snapshot: Equatable {
        let cookies: LoginCookies
        let auth: Bool
        let index: UInt?
        var summary: String {
            "\(cookies.summary) auth=\(auth ? "有" : "无") user=\(index.map(String.init) ?? "?")"
        }
    }

    private struct Baseline {
        var success: Snapshot?
        var failed = false
    }

    private let lock = NSLock()
    private var history: [Scope: Baseline] = [:]
    private let emit: @Sendable (LogLevel, String) -> Void

    init(emit: @escaping @Sendable (LogLevel, String) -> Void = { DiagnosticLogger.shared.log($0, category: "Session", $1) }) {
        self.emit = emit
    }

    func begin(_ request: URLRequest, endpoint: UpstreamDiagnostics.Endpoint, diagnostics: UpstreamDiagnostics) -> Observation {
        let key = Scope(account: diagnostics.accountID, revision: diagnostics.revision, endpoint: endpoint)
        let sent = Snapshot(cookies: LoginCookies(header: request.value(forHTTPHeaderField: "Cookie")),
                            auth: !(request.value(forHTTPHeaderField: "Authorization") ?? "").isEmpty,
                            index: request.value(forHTTPHeaderField: "x-goog-authuser").flatMap(UInt.init))
        let previous = lock.withLock { history[key]?.success }
        return { [self] status, message in
            guard status == 401 || (200..<300).contains(status) else { return }
            let changed = lock.withLock {
                if history[key] == nil, history.count >= 256, let evicted = history.keys.first {
                    history.removeValue(forKey: evicted)
                }
                if status == 401 {
                    history[key, default: Baseline()].failed = true
                    return true
                }
                let old = history.updateValue(Baseline(success: sent), forKey: key)
                return old?.success != sent || old?.failed == true
            }
            guard changed else { return }
            let prefix = "\(diagnostics.prefix) 认证诊断 \(endpoint.rawValue) \(status) · "
            if status == 401 {
                emit(.warn, prefix + "上次成功[\(previous?.summary ?? "无记录")] 本次发出[\(sent.summary)] 类型=\(Self.failureKind(message))")
            } else {
                emit(.debug, prefix + "成功[\(sent.summary)]")
            }
        }
    }
}
