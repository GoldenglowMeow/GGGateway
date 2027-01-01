import Foundation

enum RetryInterval: String, Codable, CaseIterable, Sendable {
    case fixed, linear, exponential

    var label: String {
        switch self {
        case .fixed: "固定间隔"
        case .linear: "线性递增"
        case .exponential: "指数退避"
        }
    }
}

enum RetryAction: String, Codable, CaseIterable, Sendable {
    case retrySwitch, retry, switchAccount = "switch", stop = "return"

    var label: String {
        switch self {
        case .retrySwitch: "重试后切号"
        case .retry: "仅重试"
        case .switchAccount: "直接切号"
        case .stop: "返回错误"
        }
    }
    var retries: Bool { self == .retrySwitch || self == .retry }
    var switches: Bool { self == .retrySwitch || self == .switchAccount }
}

enum RetryCause: String, CaseIterable, Sendable {
    case demand, temporary, daily, rate, service, timeout, disconnect, signing, auth, verify, other

    var defaultAction: RetryAction {
        switch self {
        case .demand, .temporary, .service: .retrySwitch
        case .timeout, .disconnect: .retry
        case .other: .stop
        default: .switchAccount
        }
    }
    var canRetry: Bool { self != .auth && self != .verify }
    var label: String {
        switch self {
        case .demand: "模型高负载"
        case .temporary: "临时限流"
        case .daily: "每日额度耗尽"
        case .rate: "其他限流"
        case .service: "上游服务异常"
        case .timeout: "上游连接超时"
        case .disconnect: "上游连接中断"
        case .signing: "签名失败"
        case .auth: "认证失败"
        case .verify: "账号需要验证"
        case .other: "其他上游错误"
        }
    }
    var explanation: String {
        switch self {
        case .demand: "AI Studio 明确提示模型当前需求过高或服务暂时繁忙。"
        case .temporary: "上游提示每分钟限流，或只提示用量上限和相对重置时间，未明确给出每日额度信息。若上游要求等待超过 60 秒，将跳过同账号重试。"
        case .daily: "上游明确指出当前账号在这个模型的每日请求次数或 Token 已用完。以实际返回为准。"
        case .rate: "上游返回 429，但无法确定是临时限流还是当前模型的每日额度耗尽。"
        case .service: "AI Studio 返回可重试的 5xx 错误，或出现特定的服务路由异常。提示模型繁忙的 503 归入「模型高负载」。服务路由异常不会触发冷却。"
        case .timeout: "连接上游或等待响应时超时，或上游返回 408。上游返回的 HTTP 504 归入上游服务异常。"
        case .disconnect: "无法连接上游，或在完整返回前连接中断。已经产生内容后不会重复生成。"
        case .signing: "发送请求前无法完成签名。"
        case .auth: "上游返回 401 或明确提示没有调用权限。启用刷新会话后，每个账号最多刷新一次。"
        case .verify: "上游明确要求验证账号。完成验证后，请在账号页恢复使用。"
        case .other: "上游返回了无法归类的错误，或未返回有效的生成结果。默认直接返回错误，不触发冷却。明确的请求错误不受此项影响。"
        }
    }
}

struct RetryPolicy: Codable, Equatable, Sendable {
    var interval: RetryInterval = .fixed
    var switchAccounts = true
    var maxAccounts = 0
    var maxAttempts = 0
    var refresh = true
    var dailyCooldown = true
    var rateSeconds = 60
    var serviceSeconds = 15
    var rules: [String: RetryAction] = [:]

    subscript(cause: RetryCause) -> RetryAction {
        get {
            guard let action = rules[cause.rawValue], cause.canRetry || !action.retries else { return cause.defaultAction }
            return action
        }
        set { rules[cause.rawValue] = newValue == cause.defaultAction ? nil : newValue }
    }

    mutating func normalize() {
        if !(2...9999).contains(maxAccounts) { maxAccounts = 0 }
        maxAttempts = min(9999, max(0, maxAttempts))
        rateSeconds = min(86_400, max(0, rateSeconds))
        serviceSeconds = min(86_400, max(0, serviceSeconds))
    }

    func canAttempt(_ used: Int) -> Bool { maxAttempts == 0 || used < maxAttempts }
    func canSwitch(_ used: Int) -> Bool { switchAccounts && (maxAccounts == 0 || used < maxAccounts) }

    func waitMs(base: Int, number: Int, retryAfter: Int = 0) -> Int? {
        guard retryAfter <= 60 else { return nil }
        let factor = switch interval {
        case .fixed: 1
        case .linear: number
        case .exponential: 1 << min(9, max(0, number - 1))
        }
        return max(min(60_000, base * factor), max(0, retryAfter) * 1000)
    }
}

// URLSession and the HTTP/2 transport report headers on different queues.
final class RetryAfterHint: @unchecked Sendable {
    private let lock = NSLock()
    private var seconds = 0
    var value: Int { lock.withLock { seconds } }

    func receive(_ headers: [String: String], now: Date = Date()) {
        guard let raw = headers.first(where: { $0.key.caseInsensitiveCompare("Retry-After") == .orderedSame })?.value
            .trimmingCharacters(in: .whitespacesAndNewlines) else { return }
        let delay: Int
        if let n = Int(raw) { delay = max(0, n) }
        else {
            let formatter = DateFormatter()
            formatter.locale = Locale(identifier: "en_US_POSIX")
            formatter.timeZone = .gmt
            formatter.dateFormat = "EEE, dd MMM yyyy HH:mm:ss zzz"
            guard let date = formatter.date(from: raw) else { return }
            delay = max(0, Int(ceil(date.timeIntervalSince(now))))
        }
        lock.withLock { seconds = delay }
    }
}
