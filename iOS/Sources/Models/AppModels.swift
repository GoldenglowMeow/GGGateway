import Foundation

enum AccountTier: String, Codable, CaseIterable, Sendable {
    case unknown
    case free
    case proTrial
    case pro
    case ultraTrial
    case ultra

    static let quotaTiers: [AccountTier] = [.free, .pro, .ultra]

    var isTrial: Bool {
        self == .proTrial || self == .ultraTrial
    }

    var quotaTier: AccountTier {
        switch self {
        case .pro, .proTrial: return .pro
        case .ultra, .ultraTrial: return .ultra
        case .free, .unknown: return .free
        }
    }

    var displayName: String {
        switch self {
        case .unknown: return "未知"
        case .free: return "Free"
        case .proTrial: return "ProTrial"
        case .pro: return "Pro"
        case .ultraTrial: return "UltraTrial"
        case .ultra: return "Ultra"
        }
    }

    init(rawOrLegacy value: String) {
        switch value.trimmingCharacters(in: .whitespacesAndNewlines).lowercased() {
        case "free", "plus": self = .free
        case "protrial", "pro_trial", "pro-trial": self = .proTrial
        case "pro": self = .pro
        case "ultratrial", "ultra_trial", "ultra-trial": self = .ultraTrial
        case "ultra": self = .ultra
        default: self = .unknown
        }
    }

    init(from decoder: Decoder) throws {
        let container = try decoder.singleValueContainer()
        let raw = (try? container.decode(String.self)) ?? ""
        self.init(rawOrLegacy: raw)
    }

    func encode(to encoder: Encoder) throws {
        var container = encoder.singleValueContainer()
        try container.encode(rawValue)
    }

    init(tierCode: Int, isPaid: Bool = true) {
        switch tierCode {
        case 0, 3: self = .free
        case 1: self = isPaid ? .pro : .proTrial
        case 2: self = isPaid ? .ultra : .ultraTrial
        default: self = .unknown
        }
    }

    func mergingHeaderTier(_ headerTier: AccountTier) -> AccountTier {
        guard headerTier != .unknown else { return self }
        if isTrial && quotaTier == headerTier.quotaTier { return self }
        return headerTier
    }

    static func parseBenefitTierResponse(_ raw: String) -> AccountTier? {
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        let cleaned = trimmed.hasPrefix(")]}'")
            ? String(trimmed.dropFirst(4)).trimmingCharacters(in: .whitespacesAndNewlines)
            : trimmed
        guard let parsed = try? JSONValue.parse(cleaned),
              let arr = parsed.arrayValue else {
            return nil
        }
        guard let first = arr.first, !first.isNull else {
            return .free
        }
        guard let code = first.protoIntValue else {
            return nil
        }
        let isPaid: Bool
        if arr.count > 2, !arr[2].isNull {
            if let b = arr[2].boolValue {
                isPaid = b
            } else if let n = arr[2].protoIntValue {
                isPaid = n != 0
            } else {
                isPaid = true
            }
        } else {
            isPaid = true
        }
        let tier = AccountTier(tierCode: code, isPaid: isPaid)
        return tier == .unknown ? nil : tier
    }

    init(headerValue: String) {
        switch headerValue.trimmingCharacters(in: .whitespacesAndNewlines).uppercased() {
        case "TIER0": self = .free
        case "TIER1": self = .pro
        case "TIER2": self = .ultra
        default: self = .unknown
        }
    }

    var headerValue: String? {
        switch self {
        case .pro, .proTrial: return "TIER1"
        case .ultra, .ultraTrial: return "TIER2"
        case .free, .unknown: return nil
        }
    }
}

enum SignerMode: String, Codable, CaseIterable, Identifiable, Sendable {
    case waaBridge = "waa-bridge"
    case fullPage = "full-page"

    var id: String { rawValue }

    var displayName: String {
        switch self {
        case .waaBridge: return "轻量 WAA 桥接"
        case .fullPage: return "完整网页兼容"
        }
    }
}

enum RoutingStrategy: String, Codable, CaseIterable, Identifiable, Sendable {
    case fillFirst = "fill-first"
    case roundRobin = "round-robin"

    var id: String { rawValue }

    var displayName: String {
        switch self {
        case .fillFirst: return "粘性调度"
        case .roundRobin: return "轮询调度"
        }
    }
}

enum AppAppearanceMode: String, Codable, CaseIterable, Identifiable, Sendable {
    case system
    case light
    case dark

    var id: String { rawValue }

    var displayName: String {
        switch self {
        case .system: return "跟随系统"
        case .light: return "浅色"
        case .dark: return "深色"
        }
    }
}

enum KeepAliveMode: String, Codable, CaseIterable, Identifiable, Sendable {
    case silentAudio
    case pictureInPicture
    case location

    var id: Self { self }

    var displayName: String {
        switch self {
        case .silentAudio: return "无声音频"
        case .pictureInPicture: return "画中画"
        case .location: return "定位服务"
        }
    }
}

struct ModelListing: Codable, Equatable, Sendable {
    var thinking = false
    var search = false
    var combined = false
}

// A missing or malformed display switch must not discard the other settings.
extension ModelListing {
    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        thinking = (try? c.decode(Bool.self, forKey: .thinking)) ?? false
        search = (try? c.decode(Bool.self, forKey: .search)) ?? false
        combined = (try? c.decode(Bool.self, forKey: .combined)) ?? false
    }
}

struct ProxyConfig: Codable, Equatable, Sendable {
    var port: UInt16 = 18080
    var bindIPv6Loopback: Bool = true
    var allowLANAccess: Bool = false
    var mdnsEnabled = false
    var mdnsName: String?
    var lanHostLabel: String { mdnsName ?? LANName.initial }
    var compatibleRoutes: Bool = true
    var modelListing = ModelListing()
    var sseKeepaliveEnabled: Bool = true
    var tunnelPreHeaderKeepaliveEnabled: Bool = true
    var cloudflareTunnelEnabled: Bool = false
    var cloudflareTunnelConnections: Int = 1
    var localAPIKey: String = ""
    private(set) var apiKeys: [LocalAccessKey] = []
    var accessKeys: [LocalAccessKey] {
        if !apiKeys.isEmpty { return apiKeys }
        let value = LocalAPIKey.normalized(localAPIKey)
        return value.isEmpty ? [] : [LocalAccessKey(id: "default", name: LocalAccessKey.defaultName, value: value)]
    }

    mutating func setAccessKeys(_ keys: [LocalAccessKey]) {
        let existing = accessKeys
        apiKeys = keys.map { key in
            var updated = key
            if let old = existing.first(where: { $0.id == key.id }) {
                updated.version = old.value == key.value ? old.version : UUID().uuidString
            }
            return updated
        }
        localAPIKey = keys.first(where: \.enabled)?.value ?? ""
    }
    var keepAliveEnabled: Bool = true
    var keepAliveMode: KeepAliveMode = .silentAudio
    var hasAcceptedLocationKeepAliveDisclosure = false
    var upstreamProxyHint: String = ""
    var retainInvocationHistory: Bool = true
    var invocationMaxStorageMB: Int = 100
    var invocationRetentionDays: Int = 30
    var retainRuntimeLogs: Bool = true
    var runtimeLogMaxStorageMB: Int = 100
    var runtimeLogRetentionDays: Int = 30
    var rawCaptureEnabled: Bool = false
    var keepReceiving = false
    var rawCaptureMaxStorageMB: Int = 200
    var rawCaptureRetentionHours: Int = 168
    var routingStrategy: RoutingStrategy = .fillFirst
    var retryPolicy = RetryPolicy()
    var autoRetryEnabled: Bool = false
    var autoRetryCount: Int = 1
    var autoRetryIntervalMilliseconds: Int = 5_000
    var maxActiveWebViews: Int = 2
    var signerMode: SignerMode = .waaBridge
    var appearanceMode: AppAppearanceMode = .system

    static let `default` = ProxyConfig()
    static let autoRetryCountRange = 1...10
    static let autoRetryIntervalMillisecondsRange = 0...60_000
    static let activeWebViewRange = 1...4
    static let cloudflareTunnelConnectionsRange = 1...4

    enum CodingKeys: String, CodingKey {
        case port, bindIPv6Loopback, allowLANAccess, mdnsEnabled, mdnsName, compatibleRoutes, modelListing, localAPIKey, apiKeys, keepAliveEnabled
        case sseKeepaliveEnabled, tunnelPreHeaderKeepaliveEnabled, cloudflareTunnelEnabled, cloudflareTunnelConnections
        case keepAliveMode, hasAcceptedLocationKeepAliveDisclosure
        case upstreamProxyHint, rawCaptureEnabled, keepReceiving
        case retainInvocationHistory, invocationMaxStorageMB, invocationRetentionDays
        case retainRuntimeLogs, runtimeLogMaxStorageMB, runtimeLogRetentionDays
        case rawCaptureMaxStorageMB, rawCaptureRetentionHours
        case routingStrategy, maxActiveWebViews, signerMode
        case retryPolicy, autoRetryEnabled, autoRetryCount, autoRetryIntervalMilliseconds
        case appearanceMode
    }

    init() {}

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        port = try c.decodeIfPresent(UInt16.self, forKey: .port) ?? 18080
        bindIPv6Loopback = try c.decodeIfPresent(Bool.self, forKey: .bindIPv6Loopback) ?? true
        allowLANAccess = try c.decodeIfPresent(Bool.self, forKey: .allowLANAccess) ?? false
        mdnsEnabled = try c.decodeIfPresent(Bool.self, forKey: .mdnsEnabled) ?? false
        mdnsName = try c.decodeIfPresent(String.self, forKey: .mdnsName).flatMap(LANName.normalize)
        modelListing = (try? c.decode(ModelListing.self, forKey: .modelListing)) ?? ModelListing()
        compatibleRoutes = try c.decodeIfPresent(Bool.self, forKey: .compatibleRoutes) ?? Self.default.compatibleRoutes
        sseKeepaliveEnabled = try c.decodeIfPresent(Bool.self, forKey: .sseKeepaliveEnabled) ?? Self.default.sseKeepaliveEnabled
        tunnelPreHeaderKeepaliveEnabled = try c.decodeIfPresent(Bool.self, forKey: .tunnelPreHeaderKeepaliveEnabled) ?? Self.default.tunnelPreHeaderKeepaliveEnabled
        cloudflareTunnelEnabled = try c.decodeIfPresent(Bool.self, forKey: .cloudflareTunnelEnabled) ?? Self.default.cloudflareTunnelEnabled
        let rawConnections = try c.decodeIfPresent(Int.self, forKey: .cloudflareTunnelConnections) ?? Self.default.cloudflareTunnelConnections
        cloudflareTunnelConnections = min(Self.cloudflareTunnelConnectionsRange.upperBound, max(Self.cloudflareTunnelConnectionsRange.lowerBound, rawConnections))
        localAPIKey = LocalAPIKey.normalized(try c.decodeIfPresent(String.self, forKey: .localAPIKey) ?? "")
        if c.contains(.apiKeys) {
            let keys = try c.decode([LocalAccessKey].self, forKey: .apiKeys)
            if !keys.isEmpty {
                guard LocalAccessKey.problem(keys, required: true) == nil else {
                    throw DecodingError.dataCorruptedError(forKey: .apiKeys, in: c, debugDescription: "API Key 配置无效")
                }
                apiKeys = keys
                localAPIKey = keys.first(where: \.enabled)?.value ?? ""
            }
        }
        keepAliveEnabled = try c.decodeIfPresent(Bool.self, forKey: .keepAliveEnabled) ?? Self.default.keepAliveEnabled
        keepAliveMode = (try? c.decode(String.self, forKey: .keepAliveMode))
            .flatMap(KeepAliveMode.init(rawValue:)) ?? Self.default.keepAliveMode
        hasAcceptedLocationKeepAliveDisclosure = try c.decodeIfPresent(Bool.self, forKey: .hasAcceptedLocationKeepAliveDisclosure) ?? false
        upstreamProxyHint = try c.decodeIfPresent(String.self, forKey: .upstreamProxyHint) ?? ""
        retainInvocationHistory = try c.decodeIfPresent(Bool.self, forKey: .retainInvocationHistory) ?? true
        let invocationStorage = try c.decodeIfPresent(Int.self, forKey: .invocationMaxStorageMB) ?? Self.default.invocationMaxStorageMB
        invocationMaxStorageMB = min(1_024, max(1, invocationStorage))
        invocationRetentionDays = min(180, max(1, try c.decodeIfPresent(Int.self, forKey: .invocationRetentionDays) ?? 30))
        retainRuntimeLogs = try c.decodeIfPresent(Bool.self, forKey: .retainRuntimeLogs) ?? Self.default.retainRuntimeLogs
        runtimeLogMaxStorageMB = try c.decodeIfPresent(Int.self, forKey: .runtimeLogMaxStorageMB) ?? Self.default.runtimeLogMaxStorageMB
        runtimeLogRetentionDays = try c.decodeIfPresent(Int.self, forKey: .runtimeLogRetentionDays) ?? Self.default.runtimeLogRetentionDays
        keepReceiving = try c.decodeIfPresent(Bool.self, forKey: .keepReceiving) ?? false
        rawCaptureEnabled = try c.decodeIfPresent(Bool.self, forKey: .rawCaptureEnabled) ?? false
        rawCaptureMaxStorageMB = try c.decodeIfPresent(Int.self, forKey: .rawCaptureMaxStorageMB) ?? Self.default.rawCaptureMaxStorageMB
        rawCaptureRetentionHours = try c.decodeIfPresent(Int.self, forKey: .rawCaptureRetentionHours) ?? Self.default.rawCaptureRetentionHours
        routingStrategy = (try? c.decode(String.self, forKey: .routingStrategy))
            .flatMap(RoutingStrategy.init(rawValue:)) ?? Self.default.routingStrategy
        retryPolicy = try c.decodeIfPresent(RetryPolicy.self, forKey: .retryPolicy) ?? RetryPolicy()
        retryPolicy.normalize()
        autoRetryEnabled = (try? c.decode(Bool.self, forKey: .autoRetryEnabled)) ?? Self.default.autoRetryEnabled
        let retries = (try? c.decode(Int.self, forKey: .autoRetryCount)) ?? Self.default.autoRetryCount
        autoRetryCount = min(Self.autoRetryCountRange.upperBound, max(Self.autoRetryCountRange.lowerBound, retries))

        let delay = (try? c.decode(Int.self, forKey: .autoRetryIntervalMilliseconds)) ?? Self.default.autoRetryIntervalMilliseconds
        let delayRange = Self.autoRetryIntervalMillisecondsRange
        autoRetryIntervalMilliseconds = min(delayRange.upperBound, max(delayRange.lowerBound, delay))
        let savedWebViews = try c.decodeIfPresent(Int.self, forKey: .maxActiveWebViews) ?? 2
        maxActiveWebViews = min(Self.activeWebViewRange.upperBound, max(Self.activeWebViewRange.lowerBound, savedWebViews))
        signerMode = (try? c.decode(String.self, forKey: .signerMode))
            .flatMap(SignerMode.init(rawValue:)) ?? Self.default.signerMode
        appearanceMode = (try? c.decode(String.self, forKey: .appearanceMode))
            .flatMap(AppAppearanceMode.init(rawValue:)) ?? Self.default.appearanceMode
    }
}

struct AuthCookieRecord: Codable, Equatable, Identifiable, Sendable {
    var id: String { "\(domain)|\(path)|\(name)" }
    let name: String
    let value: String
    let domain: String
    let path: String
    let expiresAt: TimeInterval?
    let isSecure: Bool
    let isHTTPOnly: Bool
    // Older snapshots never recorded host-only scope. Preserve their existing semantics.
    let hostOnly: Bool?

    private func isExpired(at now: Date) -> Bool {
        guard let expiresAt else { return false }
        return !expiresAt.isFinite || expiresAt <= now.timeIntervalSince1970
    }

    func isUsable(at now: Date) -> Bool {
        !name.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
            && !value.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
            && !isExpired(at: now)
    }

    func toHTTPCookie() -> HTTPCookie? {
        guard isUsable(at: Date()) else { return nil }
        var props: [HTTPCookiePropertyKey: Any] = [
            .name: name,
            .value: value,
            .domain: domain,
            .path: path.isEmpty ? "/" : path
        ]
        if isSecure {
            props[.secure] = "TRUE"
        }
        if let expiresAt {
            props[.expires] = Date(timeIntervalSince1970: expiresAt)
        }
        return HTTPCookie(properties: props)
    }

    init(
        name: String,
        value: String,
        domain: String = ".google.com",
        path: String = "/",
        expiresAt: TimeInterval? = nil,
        isSecure: Bool = true,
        isHTTPOnly: Bool = false,
        hostOnly: Bool? = nil
    ) {
        self.name = name
        self.value = value
        self.domain = domain
        self.path = path
        self.expiresAt = expiresAt
        self.isSecure = isSecure
        self.isHTTPOnly = isHTTPOnly
        self.hostOnly = hostOnly
    }

    init(httpCookie: HTTPCookie) {
        self.name = httpCookie.name
        self.value = httpCookie.value
        self.domain = httpCookie.domain
        self.path = httpCookie.path
        self.expiresAt = httpCookie.expiresDate?.timeIntervalSince1970
        self.isSecure = httpCookie.isSecure
        self.isHTTPOnly = httpCookie.isHTTPOnly
        self.hostOnly = nil
    }
}

struct StoredSession: Codable, Equatable, Sendable {
    var cookies: [AuthCookieRecord] = []
    var apiKey: String = ""
    var authUserIndex: String = "0"
    var email: String = ""
    var templateHeaders: [String: String] = [:]
    // Absent on legacy sessions and headers captured by the full-page signer.
    var waaMetadata: WAAMetadataStatus?
    var accountTier: AccountTier = .unknown
    var updatedAt: Date?

    enum CodingKeys: String, CodingKey {
        case cookies, apiKey, authUserIndex, email, templateHeaders, waaMetadata, accountTier, updatedAt
    }

    init() {}

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        cookies = try c.decodeIfPresent([AuthCookieRecord].self, forKey: .cookies) ?? []
        apiKey = try c.decodeIfPresent(String.self, forKey: .apiKey) ?? ""
        authUserIndex = try c.decodeIfPresent(String.self, forKey: .authUserIndex) ?? "0"
        email = try c.decodeIfPresent(String.self, forKey: .email) ?? ""
        templateHeaders = try c.decodeIfPresent([String: String].self, forKey: .templateHeaders) ?? [:]
        waaMetadata = try? c.decode(WAAMetadataStatus.self, forKey: .waaMetadata)
        accountTier = (try? c.decode(String.self, forKey: .accountTier))
            .map(AccountTier.init(rawOrLegacy:)) ?? .unknown
        updatedAt = try c.decodeIfPresent(Date.self, forKey: .updatedAt)
    }

    var maskedEmail: String {
        Self.maskEmail(email)
    }

    static func maskEmail(_ raw: String) -> String {
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return "" }
        return String(trimmed.map { ($0 == "@" || $0 == ".") ? $0 : "*" })
    }

    var hasSAPISID: Bool { sapisidValues != nil }

    func hasEstablishedIdentityChange(index: String, mail: String) -> Bool {
        let changedEmail = !email.isEmpty && !mail.isEmpty && email.caseInsensitiveCompare(mail) != .orderedSame
        // A newly imported login may discover its index and email for the first time.
        let established = !email.isEmpty || authUserIndex != "0" || waaMetadata != nil || hasWAAContext
        return changedEmail || (established && index != authUserIndex)
    }

    func invalidatesCredentialRevision(comparedTo previous: StoredSession) -> Bool {
        previous.hasEstablishedIdentityChange(index: authUserIndex, mail: email) || (previous.hasSAPISID && !hasSAPISID)
    }

    mutating func replaceLoginCookies(_ records: [AuthCookieRecord], authUserIndex: UInt?, email: String? = nil) {
        let index = authUserIndex.map(String.init) ?? self.authUserIndex
        self = StoredSession()
        self.authUserIndex = index
        self.email = email?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        cookies = records
        updatedAt = Date()
    }

    func effectiveCookies(
        for url: URL,
        fallbackHost: String = "alkalimakersuite-pa.clients6.google.com",
        now: Date = Date()
    ) -> [AuthCookieRecord] {
        let host = url.host ?? fallbackHost
        let path = URLComponents(url: url, resolvingAgainstBaseURL: false)?.path ?? url.path
        return effectiveCookies(forHost: host, forPath: path, now: now)
    }

    func effectiveCookies(
        forHost targetHost: String = "alkalimakersuite-pa.clients6.google.com",
        forPath targetPath: String = "/",
        now: Date = Date()
    ) -> [AuthCookieRecord] {
        let host = targetHost.lowercased()
        let requestPath = Self.normalizedCookiePath(targetPath)

        let matching = cookies.filter { cookie in
            guard cookie.isUsable(at: now) else { return false }
            let dom = cookie.domain.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
            guard !dom.isEmpty else { return false }
            let base = dom.hasPrefix(".") ? String(dom.dropFirst()) : dom
            guard host == base || (cookie.hostOnly != true && host.hasSuffix("." + base)) else { return false }
            let cookiePath = Self.normalizedCookiePath(cookie.path)
            return Self.pathMatches(cookiePath: cookiePath, requestPath: requestPath)
        }

        // 路径越精确优先；同路径下域名越精确优先；同域名下过期时间更晚优先（Session cookie 次之）
        let sorted = matching.sorted { a, b in
            let pa = Self.normalizedCookiePath(a.path).count
            let pb = Self.normalizedCookiePath(b.path).count
            if pa != pb { return pa > pb }
            let da = a.domain.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
            let db = b.domain.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
            let la = (da.hasPrefix(".") ? da.dropFirst() : da[...]).count
            let lb = (db.hasPrefix(".") ? db.dropFirst() : db[...]).count
            if la != lb { return la > lb }
            let ea = a.expiresAt.flatMap { $0 > 0 ? $0 : nil } ?? -.infinity
            let eb = b.expiresAt.flatMap { $0 > 0 ? $0 : nil } ?? -.infinity
            return ea > eb
        }

        var seen = Set<String>()
        var result: [AuthCookieRecord] = []
        for c in sorted where seen.insert(c.name).inserted {
            result.append(c)
        }
        return result
    }

    private static func normalizedCookiePath(_ raw: String) -> String {
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        if trimmed.isEmpty { return "/" }
        return trimmed.hasPrefix("/") ? trimmed : "/" + trimmed
    }

    private static func pathMatches(cookiePath: String, requestPath: String) -> Bool {
        if cookiePath == requestPath { return true }
        if cookiePath.hasSuffix("/") {
            return requestPath.hasPrefix(cookiePath)
        }
        return requestPath.hasPrefix(cookiePath + "/")
    }

    var sapisidValues: (sapisid: String, sapisid1p: String, sapisid3p: String)? {
        Self.sapisidValues(in: effectiveCookies())
    }

    struct ResponseCookieUpdate: Equatable, Sendable {
        let merged: [AuthCookieRecord]
        let applied: [HTTPCookie]
    }

    private static let sapisidCookieNames: Set<String> = [
        "SAPISID", "__Secure-1PAPISID", "__Secure-3PAPISID"
    ]

    static func isGoogleCookieDomain(_ domain: String) -> Bool {
        var d = domain.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        while d.hasPrefix(".") { d.removeFirst() }
        while d.hasSuffix(".") { d.removeLast() }
        guard !d.isEmpty else { return false }
        return d == "google.com" || d.hasSuffix(".google.com")
            || d == "gstatic.com" || d.hasSuffix(".gstatic.com")
            || d == "googleusercontent.com" || d.hasSuffix(".googleusercontent.com")
    }

    func hasUsableSAPISID(in candidateCookies: [AuthCookieRecord], now: Date = Date()) -> Bool {
        var candidate = self
        candidate.cookies = candidateCookies
        return Self.sapisidValues(in: candidate.effectiveCookies(now: now)) != nil
    }

    func mergingResponseCookies(_ incoming: [HTTPCookie], now: Date = Date()) -> ResponseCookieUpdate? {
        let googleCookies = incoming.filter { Self.isGoogleCookieDomain($0.domain) }
        guard !googleCookies.isEmpty else { return nil }
        let merged = WAAProtocol.mergeCookies(googleCookies, into: cookies, now: now)
        if !hasUsableSAPISID(in: cookies, now: now) || hasUsableSAPISID(in: merged, now: now) {
            return ResponseCookieUpdate(merged: merged, applied: googleCookies)
        }
        // Keep persisted session and WKHTTPCookieStore strictly consistent: drop only
        // SAPISID-wiping entries while still applying sibling rotated cookies from the response.
        let nonDestructive = googleCookies.filter { cookie in
            !(Self.sapisidCookieNames.contains(cookie.name) && !AuthCookieRecord(httpCookie: cookie).isUsable(at: now))
        }
        guard !nonDestructive.isEmpty else { return nil }
        let safeMerged = WAAProtocol.mergeCookies(nonDestructive, into: cookies, now: now)
        guard hasUsableSAPISID(in: safeMerged, now: now) else { return nil }
        return ResponseCookieUpdate(merged: safeMerged, applied: nonDestructive)
    }

    func acceptingSyncedCookies(_ records: [AuthCookieRecord], now: Date = Date()) -> [AuthCookieRecord]? {
        guard !records.isEmpty, records != cookies else { return nil }
        if hasUsableSAPISID(in: cookies, now: now) && !hasUsableSAPISID(in: records, now: now) {
            return nil
        }
        return records
    }

    static func sapisidValues(in cookies: [AuthCookieRecord]) -> (sapisid: String, sapisid1p: String, sapisid3p: String)? {
        let baseCookie = cookies.first { $0.name == "SAPISID" }?.value
        let firstParty = cookies.first { $0.name == "__Secure-1PAPISID" }?.value
        let thirdParty = cookies.first { $0.name == "__Secure-3PAPISID" }?.value
        guard let base = baseCookie ?? firstParty ?? thirdParty else { return nil }
        return (base, firstParty ?? base, thirdParty ?? base)
    }
}

struct CooldownEntry: Codable, Equatable, Sendable {
    var daily: Bool { reason.contains("日请求") || reason.lowercased().contains("日 token") }
    let until: Date
    let reason: String
}

struct AccountProfile: Identifiable, Codable, Equatable, Sendable {
    let id: UUID
    var label: String
    var isEnabled: Bool = true
    var session: StoredSession = StoredSession()
    var modelCatalogRevision: UUID?
    // Older accounts use their stable account ID as the WebKit store ID.
    var webDataStoreID: UUID?
    var websiteIdentifier: UUID { webDataStoreID ?? id }
    var cooldowns: [String: CooldownEntry] = [:]
    var cooldownClearedAt: Date?
    var lastUsedAt: Date?
    var successCount: Int = 0
    var failureCount: Int = 0
    var verificationRequiredMessage: String?
    var loginRequired: Bool?

    var hasUsableLogin: Bool { session.hasSAPISID && loginRequired != true }
    var canLoadCatalog: Bool { isEnabled && hasUsableLogin && verificationRequiredMessage == nil }

    mutating func resetLoginRestrictions(at date: Date = Date()) {
        loginRequired = nil
        verificationRequiredMessage = nil
        cooldowns.removeAll()
        cooldownClearedAt = date
    }

    func activeCooldown(for upstreamModel: String, now: Date = Date()) -> CooldownEntry? {
        if let global = cooldowns["*"], global.until > now {
            return global
        }
        if !upstreamModel.isEmpty, let scoped = cooldowns[upstreamModel], scoped.until > now {
            return scoped
        }
        return nil
    }

    func activeModelCooldowns(now: Date = Date()) -> [(model: String, entry: CooldownEntry)] {
        cooldowns
            .filter { $0.key != "*" && $0.value.until > now }
            .map { (model: $0.key, entry: $0.value) }
            .sorted { $0.model < $1.model }
    }

    func isAccountAvailable(now: Date = Date()) -> Bool {
        isEnabled && hasUsableLogin && verificationRequiredMessage == nil
            && activeCooldown(for: "", now: now) == nil
    }

    mutating func pruneExpiredCooldowns(now: Date = Date()) {
        cooldowns = cooldowns.filter { $0.value.until > now }
    }

    func supportsTierPriority(for upstreamModel: String) -> Bool {
        let tier = session.accountTier
        if tier == .unknown { return true }
        switch upstreamModel {
        case "gemini-4-neon":
            return tier == .pro || tier == .ultra
        case "gemini-3.1-pro-preview":
            return tier == .pro || tier == .proTrial || tier == .ultra || tier == .ultraTrial
        case "gemini-4-carbon":
            return tier == .ultra
        default:
            return true
        }
    }
}

extension AccountProfile {
    private enum CodingKeys: String, CodingKey {
        case id, label, isEnabled, session, modelCatalogRevision, webDataStoreID
        case cooldowns, cooldownClearedAt, lastUsedAt, successCount, failureCount, verificationRequiredMessage, loginRequired
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        id = try c.decode(UUID.self, forKey: .id)
        label = try c.decodeIfPresent(String.self, forKey: .label) ?? "账号"
        isEnabled = try c.decodeIfPresent(Bool.self, forKey: .isEnabled) ?? true
        session = try c.decodeIfPresent(StoredSession.self, forKey: .session) ?? StoredSession()
        modelCatalogRevision = try c.decodeIfPresent(UUID.self, forKey: .modelCatalogRevision)
        webDataStoreID = try c.decodeIfPresent(UUID.self, forKey: .webDataStoreID)
        cooldowns = try c.decodeIfPresent([String: CooldownEntry].self, forKey: .cooldowns) ?? [:]
        cooldownClearedAt = try c.decodeIfPresent(Date.self, forKey: .cooldownClearedAt)
        lastUsedAt = try c.decodeIfPresent(Date.self, forKey: .lastUsedAt)
        successCount = try c.decodeIfPresent(Int.self, forKey: .successCount) ?? 0
        failureCount = try c.decodeIfPresent(Int.self, forKey: .failureCount) ?? 0
        verificationRequiredMessage = try c.decodeIfPresent(String.self, forKey: .verificationRequiredMessage)
        loginRequired = try c.decodeIfPresent(Bool.self, forKey: .loginRequired)
    }
}

struct AccountPoolState: Codable, Equatable, Sendable {
    var accounts: [AccountProfile] = []
    var regionPauseMessage: String?
    var pendingWebsiteDeletes: Set<UUID> = []

    var unusedWebsiteStores: Set<UUID> {
        pendingWebsiteDeletes.subtracting(accounts.map(\.websiteIdentifier))
    }

    mutating func replaceSession(for id: UUID, with session: StoredSession, revision: UUID, store: UUID, at date: Date) {
        guard let index = accounts.firstIndex(where: { $0.id == id }) else { return }
        pendingWebsiteDeletes.insert(accounts[index].websiteIdentifier)
        accounts[index].webDataStoreID = store
        accounts[index].modelCatalogRevision = revision
        accounts[index].session = session
        accounts[index].resetLoginRestrictions(at: date)
    }

    mutating func removeAccount(id: UUID) {
        guard let index = accounts.firstIndex(where: { $0.id == id }) else { return }
        pendingWebsiteDeletes.insert(accounts.remove(at: index).websiteIdentifier)
    }

    @discardableResult
    mutating func moveAccounts(from indices: IndexSet, to destination: Int) -> Bool {
        guard !indices.isEmpty, indices.allSatisfy(accounts.indices.contains),
              (0...accounts.count).contains(destination) else { return false }
        let moved = indices.map { accounts[$0] }
        var updated = accounts.enumerated().compactMap { indices.contains($0.offset) ? nil : $0.element }
        let index = destination - indices.prefix { $0 < destination }.count
        updated.insert(contentsOf: moved, at: index)
        guard updated.map(\.id) != accounts.map(\.id) else { return false }
        accounts = updated
        return true
    }
}

extension AccountPoolState {
    private enum CodingKeys: String, CodingKey {
        case accounts, regionPauseMessage, pendingWebsiteDeletes
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        accounts = try c.decodeIfPresent([AccountProfile].self, forKey: .accounts) ?? []
        regionPauseMessage = try c.decodeIfPresent(String.self, forKey: .regionPauseMessage)
        pendingWebsiteDeletes = try c.decodeIfPresent(Set<UUID>.self, forKey: .pendingWebsiteDeletes) ?? []
    }
}

struct ModelTierPolicy: Hashable, Sendable {
    let minimumTier: AccountTier?
    let requiresPaidPlan: Bool
    var thinkingLevels: [String]? = nil

    func allows(tier: AccountTier, thinkingLevel: String? = nil) -> Bool {
        if let thinkingLevel, let thinkingLevels, !thinkingLevels.contains(thinkingLevel) { return false }
        guard tier != .unknown else { return true }
        if requiresPaidPlan && tier.isTrial { return false }
        guard let minimumTier else { return true }
        switch minimumTier.quotaTier {
        case .ultra:
            return tier == .ultra || tier == .ultraTrial
        case .pro:
            return tier == .pro || tier == .proTrial || tier == .ultra || tier == .ultraTrial
        default:
            return true
        }
    }

    var requiredDisplayLabel: String? {
        guard let minimumTier else { return nil }
        return requiresPaidPlan ? "需付费 \(minimumTier.displayName)" : "需 \(minimumTier.displayName)"
    }
}

struct PlaygroundModelSpec: Identifiable, Hashable, Sendable {
    var id: String { displayModel }
    let displayModel: String
    let upstreamModel: String
    let thinkingLevel: String?
    var googleSearch = false
    var catalogAccountIDs: Set<UUID> = []
    var knownCatalogIDs: Set<UUID> = []
    var minimumTier: AccountTier? = nil
    var requiresPaidPlan: Bool = false
    var accountPolicies: [UUID: ModelTierPolicy] = [:]
    var defaultOutputTokenLimit: Int64?
    var continuedOutputTokenLimit: Int64?
    var supportedThinkingLevels: [String]?
    var defaultThinkingLevel: String?
    var wireCapabilities: Set<Int>?
    var defaultTemperature: Double?
    var defaultTopP: Double?
    var defaultTopK: Int?

    var resolvedDefaultThinkingLevel: String? {
        let supported = effectiveThinkingLevels
        if let defaultThinkingLevel, supported.contains(defaultThinkingLevel) { return defaultThinkingLevel }
        return PlaygroundModelCatalog.fallbackThinkingDefault(for: upstreamModel).flatMap { supported.contains($0) ? $0 : nil }
    }

    var defaultPolicy: ModelTierPolicy {
        ModelTierPolicy(minimumTier: minimumTier, requiresPaidPlan: requiresPaidPlan)
    }

    func policy(for accountID: UUID) -> ModelTierPolicy {
        accountPolicies[accountID] ?? defaultPolicy
    }

    func allows(_ account: AccountProfile) -> Bool {
        let tier = account.session.accountTier
        if let own = accountPolicies[account.id] { return own.allows(tier: tier, thinkingLevel: thinkingLevel) }
        if PlaygroundModelCatalog.baseModels.contains(where: { $0.upstreamModel == upstreamModel }) {
            if let thinkingLevel, !PlaygroundModelCatalog.supportsThinkingVariant(thinkingLevel, for: upstreamModel) { return false }
            let builtIn = ModelTierPolicy(minimumTier: PlaygroundModelCatalog.builtInMinimumTier(for: upstreamModel),
                                          requiresPaidPlan: PlaygroundModelCatalog.builtInRequiresPaidPlan(for: upstreamModel))
            return defaultPolicy.allows(tier: tier) && builtIn.allows(tier: tier)
        }
        return !knownCatalogIDs.contains(account.id) && defaultPolicy.allows(tier: tier)
    }

    func allows(tier: AccountTier) -> Bool {
        defaultPolicy.allows(tier: tier)
    }

    var requiredTierDisplayLabel: String? {
        defaultPolicy.requiredDisplayLabel
    }

    func requiredTierDisplayLabel(for accountID: UUID) -> String? {
        policy(for: accountID).requiredDisplayLabel ?? requiredTierDisplayLabel
    }

    var effectiveThinkingLevels: [String] {
        let raw = supportedThinkingLevels ?? PlaygroundModelCatalog.fallbackThinkingLevels(for: upstreamModel)
        let allowed = Set(raw.map { $0.trimmingCharacters(in: .whitespacesAndNewlines).uppercased() })
        return PlaygroundCatalogModel.canonicalThinkingLevels.filter { allowed.contains($0) }
    }

    var supportsThinkingLevelControl: Bool {
        !effectiveThinkingLevels.isEmpty
    }

    func supportsThinkingLevel(_ level: String) -> Bool {
        effectiveThinkingLevels.contains(level.trimmingCharacters(in: .whitespacesAndNewlines).uppercased())
    }

    func thinkingLevel(forBudget budget: Int) -> String? {
        if budget < 0 { return resolvedDefaultThinkingLevel }
        let supported = effectiveThinkingLevels
        // Round budgets down across gaps without changing explicit level handling.
        // MAX is an intent, not a wire code.
        let target = PlaygroundModelCatalog.thinkingBudgetTarget(budget, for: upstreamModel)
        if target == "MAX" { return supported.last }
        guard let rank = PlaygroundModelCatalog.thinkingLevelRank(target) else { return nil }
        return supported.last { (PlaygroundModelCatalog.thinkingLevelRank($0) ?? Int.max) <= rank } ?? supported.first
    }

    func clampThinkingLevel(_ level: String) -> String? {
        let supported = effectiveThinkingLevels
        guard !supported.isEmpty else { return nil }
        let normalized = level.trimmingCharacters(in: .whitespacesAndNewlines).uppercased()
        if supported.contains(normalized) { return normalized }
        guard let rank = PlaygroundModelCatalog.thinkingLevelRank(normalized) else { return nil }
        let ranked = supported.compactMap { candidate in
            PlaygroundModelCatalog.thinkingLevelRank(candidate).map { (candidate, $0) }
        }
        guard let lowest = ranked.first, let highest = ranked.last else { return nil }
        if rank < lowest.1 { return lowest.0 }
        if rank > highest.1 { return highest.0 }
        return ranked.min { abs($0.1 - rank) < abs($1.1 - rank) }?.0
    }
}

enum PlaygroundModelCatalog {
    struct BaseSpec: Identifiable, Hashable, Sendable {
        var id: String { displayModel }
        var displayModel: String { "pg-" + upstreamModel }
        let upstreamModel: String
        let title: String
        let inputLimit: Int64
        var thinkingLevels: [String] { PlaygroundModelCatalog.fallbackThinkingLevels(for: upstreamModel) }
    }

    static let baseModels: [BaseSpec] = [
        BaseSpec(upstreamModel: "gemini-4-neon", title: "Gemini 4 Neon", inputLimit: 1_048_576),
        BaseSpec(upstreamModel: "gemini-helium", title: "Gemini Helium", inputLimit: 1_048_576),
        BaseSpec(upstreamModel: "gemini-4-hydrogen", title: "Gemini 4 Hydrogen", inputLimit: 1_048_576),
        BaseSpec(upstreamModel: "gemini-4-carbon", title: "Gemini 4 Carbon", inputLimit: 1_048_576),
        BaseSpec(upstreamModel: "gemini-3.8-flash", title: "Gemini 3.8 Flash", inputLimit: 1_048_576),
        BaseSpec(upstreamModel: "gemini-3.5-flash-lite", title: "Gemini 3.5 Flash Lite", inputLimit: 1_048_576),
        BaseSpec(upstreamModel: "gemini-3.1-pro-preview", title: "Gemini 3.1 Pro Preview", inputLimit: 1_048_576),
        BaseSpec(upstreamModel: "gemini-3.6-flash", title: "Gemini 3.6 Flash", inputLimit: 1_048_576),
        BaseSpec(upstreamModel: "gemini-3.1-flash-lite", title: "Gemini 3.1 Flash Lite", inputLimit: 1_048_576),
        BaseSpec(upstreamModel: "gemini-3-flash-preview", title: "Gemini 3 Flash Preview", inputLimit: 1_048_576),
        BaseSpec(upstreamModel: "gemini-robotics-er-2-preview", title: "Gemini Robotics-ER 2 Preview", inputLimit: 131_072),
        BaseSpec(upstreamModel: "gemma-4-26b-a4b-it", title: "Gemma 4 26B A4B IT", inputLimit: 262_144),
        BaseSpec(upstreamModel: "gemma-4-31b-it", title: "Gemma 4 31B IT", inputLimit: 262_144),
    ]

    static let thinkingSuffixes: [(suffix: String, level: String)] = [
        ("-minimal", "MINIMAL"),
        ("-low", "LOW"),
        ("-medium", "MEDIUM"),
        ("-high", "HIGH"),
        ("-xhigh", "XHIGH")
    ]

    // Only used for level-only models. Flash is the fallback profile.
    static func thinkingBudgetTarget(_ budget: Int, for model: String) -> String {
        if model == "gemma-4-26b-a4b-it" || model == "gemma-4-31b-it" {
            return budget <= 1024 ? "MINIMAL" : "HIGH"
        }
        let (minimalMax, lowMax, mediumMax): (Int, Int, Int)
        if model == "gemini-3.1-pro-preview" {
            (minimalMax, lowMax, mediumMax) = (0, 1000, 10_000)
        } else if model.hasSuffix("-flash-lite") || model.contains("-flash-lite-") {
            (minimalMax, lowMax, mediumMax) = (128, 1000, 6000)
        } else {
            (minimalMax, lowMax, mediumMax) = (100, 3500, 10_000)
        }
        return switch budget {
        case ...minimalMax: "MINIMAL"
        case ...lowMax: "LOW"
        case ...mediumMax: "MEDIUM"
        case ...20_000: "HIGH"
        case ...40_000: "XHIGH"
        default: "MAX"
        }
    }

    static func thinkingLevelRank(_ level: String) -> Int? {
        switch level.trimmingCharacters(in: .whitespacesAndNewlines).uppercased() {
        case "MINIMAL": return 0
        case "LOW": return 1
        case "MEDIUM": return 2
        case "HIGH": return 3
        case "XHIGH": return 4
        case "MAX": return 5
        default: return nil
        }
    }

    // AI Studio ListModels, 1224. Only use these for a missing or invalid live default.
    static func fallbackThinkingDefault(for model: String) -> String? {
        switch model {
        case "gemini-4-neon", "gemini-helium", "gemini-4-hydrogen", "gemini-3.1-pro-preview", "gemini-3-flash-preview", "gemini-robotics-er-2-preview", "gemma-4-26b-a4b-it", "gemma-4-31b-it": return "HIGH"
        case "gemini-4-carbon", "gemini-3.8-flash", "gemini-3.6-flash": return "MEDIUM"
        case "gemini-3.5-flash-lite", "gemini-3.1-flash-lite": return "MINIMAL"
        default: return nil
        }
    }

    static func fallbackCapabilities(for model: String) -> Set<Int> {
        guard fallbackThinkingDefault(for: model) != nil else { return [] }
        var codes: Set<Int> = [52]
        if !model.hasPrefix("gemma-") {
            codes.insert(108)
            if !model.hasSuffix("-flash-lite") { codes.insert(18) }
        }
        if fallbackContinuationLimit(for: model) != nil { codes.insert(110) }
        return codes
    }

    static func fallbackThinkingLevels(for upstreamModel: String) -> [String] {
        let lower = upstreamModel.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        switch lower {
        case "gemini-helium":
            return ["MINIMAL", "LOW", "MEDIUM", "HIGH", "XHIGH"]
        case "gemini-4-hydrogen", "gemini-4-neon":
            return ["LOW", "MEDIUM", "HIGH", "XHIGH"]
        case "gemma-4-26b-a4b-it", "gemma-4-31b-it":
            return ["MINIMAL", "HIGH"]
        case "gemini-3-flash-preview", "gemini-3.1-flash-lite", "gemini-3.5-flash-lite", "gemini-3.6-flash", "gemini-robotics-er-2-preview":
            return ["MINIMAL", "LOW", "MEDIUM", "HIGH"]
        default:
            if lower.hasPrefix("gemini-3") || lower.hasPrefix("gemini-4") {
                return ["LOW", "MEDIUM", "HIGH"]
            }
            return []
        }
    }

    static func supportsXHighThinking(_ upstreamModel: String) -> Bool {
        fallbackThinkingLevels(for: upstreamModel).contains("XHIGH")
    }

    static func supportsThinkingLevelControl(_ upstreamModel: String) -> Bool {
        !fallbackThinkingLevels(for: upstreamModel).isEmpty
    }

    static func supportsThinkingVariant(_ level: String, for upstreamModel: String) -> Bool {
        let normalized = level.trimmingCharacters(in: .whitespacesAndNewlines).uppercased()
        return fallbackThinkingLevels(for: upstreamModel).contains(normalized)
    }

    private struct ParsedModelName {
        let displayModel: String
        let baseName: String
        let upstreamModel: String
        let thinkingLevel: String?
        let googleSearch: Bool
    }

    static func isExcludedAlias(_ upstreamModel: String) -> Bool {
        upstreamModel.trimmingCharacters(in: .whitespacesAndNewlines).lowercased().hasSuffix("-latest")
    }

    static func canonicalUpstreamModel(_ rawName: String) -> String {
        parseModelName(rawName)?.upstreamModel ?? rawName.trimmingCharacters(in: .whitespacesAndNewlines)
    }

    static func canonicalDisplayModel(_ rawName: String) -> String {
        let upstream = canonicalUpstreamModel(rawName)
        guard !upstream.isEmpty else { return "" }
        return upstream.hasPrefix("pg-") ? upstream : "pg-\(upstream)"
    }

    private static func parseModelName(_ rawName: String) -> ParsedModelName? {
        var name = rawName.trimmingCharacters(in: .whitespacesAndNewlines)
        if name.hasPrefix("models/") {
            name = String(name.dropFirst("models/".count))
        }
        guard !name.isEmpty else { return nil }

        var search = false
        var thinking: (suffix: String, level: String)?
        while true {
            if name.hasSuffix("-search") {
                guard !search else { return nil }
                search = true
                name.removeLast("-search".count)
            } else if let item = thinkingSuffixes.first(where: { name.hasSuffix($0.suffix) }) {
                guard thinking == nil else { return nil }
                thinking = item
                name.removeLast(item.suffix.count)
            } else {
                break
            }
        }

        let upstreamModel = name.hasPrefix("pg-") ? String(name.dropFirst(3)) : name
        guard !upstreamModel.isEmpty else { return nil }
        return ParsedModelName(
            displayModel: name + (search ? "-search" : "") + (thinking?.suffix ?? ""),
            baseName: name,
            upstreamModel: upstreamModel,
            thinkingLevel: thinking?.level,
            googleSearch: search
        )
    }

    private static func isBuiltInModelName(_ baseName: String) -> Bool {
        baseModels.contains(where: {
            $0.displayModel == baseName || $0.upstreamModel == baseName
        })
    }

    static func builtInMinimumTier(for upstreamModel: String) -> AccountTier? {
        switch canonicalUpstreamModel(upstreamModel) {
        case "gemini-4-neon", "gemini-3.1-pro-preview": return .pro
        case "gemini-4-carbon": return .ultra
        default: return nil
        }
    }

    static func builtInRequiresPaidPlan(for upstreamModel: String) -> Bool {
        switch canonicalUpstreamModel(upstreamModel) {
        case "gemini-4-neon", "gemini-4-carbon": return true
        default: return false
        }
    }

    static func resolve(_ rawName: String, catalogModels: [PlaygroundCatalogModel]) -> PlaygroundModelSpec? {
        guard let parsed = parseModelName(rawName),
              !isExcludedAlias(parsed.upstreamModel),
              let model = catalogModels.first(where: { $0.upstreamModel == parsed.upstreamModel }) else {
            return nil
        }
        if let level = parsed.thinkingLevel, !model.supportsThinkingVariant(level) {
            return nil
        }
        return PlaygroundModelSpec(
            displayModel: parsed.displayModel,
            upstreamModel: parsed.upstreamModel,
            thinkingLevel: parsed.thinkingLevel,
            googleSearch: parsed.googleSearch,
            minimumTier: model.minimumTier,
            requiresPaidPlan: model.requiresPaidPlan,
            defaultOutputTokenLimit: model.resolvedOutputTokenLimit,
            continuedOutputTokenLimit: model.continuedOutputTokenLimit,
            supportedThinkingLevels: model.effectiveThinkingLevels,
            defaultThinkingLevel: model.defaultThinkingLevel,
            wireCapabilities: model.wireCapabilities,
            defaultTemperature: model.defaultTemperature,
            defaultTopP: model.defaultTopP,
            defaultTopK: model.defaultTopK
        )
    }

    static func resolve(_ rawName: String, discoveredEntries: [PlaygroundCatalogEntry]) -> PlaygroundModelSpec? {
        guard let parsed = parseModelName(rawName), !isExcludedAlias(parsed.upstreamModel) else { return nil }
        let known = discoveredEntries.reduce(into: Set<UUID>()) { $0.formUnion($1.accountPolicies.keys) }
        if let entry = discoveredEntries.first(where: { $0.model.upstreamModel == parsed.upstreamModel }) {
            if entry.requiredTier != nil, !isBuiltInModelName(parsed.baseName) {
                return nil
            }
            if let level = parsed.thinkingLevel, !entry.model.supportsThinkingVariant(level) {
                return nil
            }
            return PlaygroundModelSpec(
                displayModel: parsed.displayModel,
                upstreamModel: parsed.upstreamModel,
                thinkingLevel: parsed.thinkingLevel,
                googleSearch: parsed.googleSearch,
                catalogAccountIDs: entry.requiredTier == nil ? entry.accountIDs : [],
                knownCatalogIDs: known,
                minimumTier: entry.requiredTier ?? entry.model.minimumTier,
                requiresPaidPlan: entry.model.requiresPaidPlan,
                accountPolicies: entry.accountPolicies,
                defaultOutputTokenLimit: entry.model.resolvedOutputTokenLimit,
                continuedOutputTokenLimit: entry.model.continuedOutputTokenLimit,
                supportedThinkingLevels: entry.model.effectiveThinkingLevels,
                defaultThinkingLevel: entry.model.defaultThinkingLevel,
                wireCapabilities: entry.model.wireCapabilities,
                defaultTemperature: entry.model.defaultTemperature,
                defaultTopP: entry.model.defaultTopP,
                defaultTopK: entry.model.defaultTopK
            )
        }
        guard var builtIn = resolve(rawName) else { return nil }
        builtIn.knownCatalogIDs = known
        return builtIn
    }

    static func resolve(_ rawName: String, availableModels: Set<String>? = nil) -> PlaygroundModelSpec? {
        guard let parsed = parseModelName(rawName), !isExcludedAlias(parsed.upstreamModel) else { return nil }
        if let availableModels {
            guard availableModels.contains(parsed.upstreamModel) else { return nil }
        } else {
            guard isBuiltInModelName(parsed.baseName) else { return nil }
        }
        if let level = parsed.thinkingLevel, !supportsThinkingVariant(level, for: parsed.upstreamModel) {
            return nil
        }

        return PlaygroundModelSpec(
            displayModel: parsed.displayModel,
            upstreamModel: parsed.upstreamModel,
            thinkingLevel: parsed.thinkingLevel,
            googleSearch: parsed.googleSearch,
            minimumTier: builtInMinimumTier(for: parsed.upstreamModel),
            requiresPaidPlan: builtInRequiresPaidPlan(for: parsed.upstreamModel),
            defaultOutputTokenLimit: fallbackOutputTokenLimit(for: parsed.upstreamModel),
            continuedOutputTokenLimit: fallbackContinuationLimit(for: parsed.upstreamModel),
            supportedThinkingLevels: fallbackThinkingLevels(for: parsed.upstreamModel),
            defaultThinkingLevel: fallbackThinkingDefault(for: parsed.upstreamModel)
        )
    }

    static func fallbackOutputTokenLimit(for model: String) -> Int64? {
        switch model {
        case "gemini-4-carbon", "gemma-4-26b-a4b-it", "gemma-4-31b-it": return 32_768
        case "gemini-robotics-er-2-preview": return 65_536
        default: return baseModels.contains { $0.upstreamModel == model } ? 65_536 : nil
        }
    }

    private static func fallbackContinuationLimit(for model: String) -> Int64? {
        switch model {
        case "gemini-4-carbon", "gemini-4-neon", "gemini-4-hydrogen", "gemini-helium": return 1_048_576
        default: return nil
        }
    }

    static func listDisplayModels(for tier: AccountTier) -> [String] {
        var out: [String] = []
        for spec in baseModels {
            switch spec.upstreamModel {
            case "gemini-4-neon":
                if tier != .unknown && tier != .pro && tier != .ultra { continue }
            case "gemini-3.1-pro-preview":
                if tier != .unknown && tier != .pro && tier != .proTrial && tier != .ultra && tier != .ultraTrial { continue }
            case "gemini-4-carbon":
                if tier != .unknown && tier != .ultra { continue }
            default:
                break
            }
            out.append(spec.displayModel)
        }
        return out
    }
}

enum APIProtocolKind: String, Codable, Sendable {
    case openAI = "OpenAI"
    case responses = "Responses"
    case gemini = "Gemini"
    case interactions = "Interactions"
    case debug = "Debug"
}

enum RequestStatus: String, Codable, Sendable {
    case active
    case success
    case error
    case cancelled
}
