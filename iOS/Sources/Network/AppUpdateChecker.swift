import Combine
import Foundation

struct AppReleaseVersion: Comparable {
    let text: String
    private let components: [Int]

    init?(_ text: String) {
        let parts = text.split(separator: ".", omittingEmptySubsequences: false)
        guard parts.count == 3, parts.allSatisfy({ part in
            !part.isEmpty && part.utf8.allSatisfy { (48...57).contains($0) }
        }) else { return nil }
        let numbers = parts.compactMap { Int($0) }
        guard numbers.count == parts.count else { return nil }
        self.text = text
        components = numbers
    }

    static func < (lhs: Self, rhs: Self) -> Bool {
        lhs.components.lexicographicallyPrecedes(rhs.components)
    }

    static func == (lhs: Self, rhs: Self) -> Bool {
        lhs.components == rhs.components
    }
}

struct AppReleaseSource {
    private struct Release: Decodable {
        struct Asset: Decodable {
            let name: String
            let state: String
            let size: Int
        }

        let tagName: String
        let draft: Bool
        let prerelease: Bool
        let assets: [Asset]
    }

    let repository: String
    let installedVersion: AppReleaseVersion

    static func isValidRepository(_ repository: String) -> Bool {
        repository.range(of: #"^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9_.-]+$"#, options: .regularExpression) != nil
            && !repository.hasSuffix("/.")
            && !repository.hasSuffix("/..")
    }

    static func repositoryURL(for repository: String) -> URL? {
        guard isValidRepository(repository) else { return nil }
        return URL(string: "https://github.com/\(repository)")
    }

    init?(repository: String, installedVersion: String) {
        guard Self.isValidRepository(repository),
              let version = AppReleaseVersion(installedVersion) else { return nil }
        self.repository = repository
        self.installedVersion = version
    }

    var repositoryURL: URL? {
        Self.repositoryURL(for: repository)
    }

    func releaseURL(for version: AppReleaseVersion) -> URL? {
        URL(string: "https://github.com/\(repository)/releases/tag/ios-v\(version.text)")
    }

    private static let pageSize = 30

    private static func newestVersion(in releases: [Release]) -> AppReleaseVersion? {
        var newest: AppReleaseVersion?
        for release in releases where !release.draft && !release.prerelease && release.tagName.hasPrefix("ios-v") {
            guard let version = AppReleaseVersion(String(release.tagName.dropFirst("ios-v".count))),
                  newest.map({ version > $0 }) ?? true,
                  release.assets.contains(where: {
                      $0.name == "GGGateway-iOS-v\(version.text).ipa" && $0.state == "uploaded" && $0.size > 0
                  }) else { continue }
            newest = version
        }
        return newest
    }

    func latestVersion(load: (Int) async throws -> Data) async throws -> AppReleaseVersion {
        let decoder = JSONDecoder()
        decoder.keyDecodingStrategy = .convertFromSnakeCase
        for page in 1...10 {
            try Task.checkCancellation()
            let data = try await load(page)
            let releases = try decoder.decode([Release].self, from: data)
            if let available = Self.newestVersion(in: releases) { return max(available, installedVersion) }
            if releases.count < Self.pageSize { return installedVersion }
        }
        throw URLError(.cannotParseResponse)
    }

    func latestVersion() async throws -> AppReleaseVersion {
        let config = URLSessionConfiguration.ephemeral
        config.httpShouldSetCookies = false
        config.httpCookieStorage = nil
        config.timeoutIntervalForRequest = 10
        config.timeoutIntervalForResource = 15
        let session = URLSession(configuration: config)
        defer { session.finishTasksAndInvalidate() }

        var endpoint = URLComponents()
        endpoint.scheme = "https"
        endpoint.host = "api.github.com"
        endpoint.path = "/repos/\(repository)/releases"
        let deadline = ProcessInfo.processInfo.systemUptime + config.timeoutIntervalForResource
        return try await latestVersion { page in
            let remaining = deadline - ProcessInfo.processInfo.systemUptime
            guard remaining > 0 else { throw URLError(.timedOut) }
            endpoint.queryItems = [
                URLQueryItem(name: "per_page", value: String(Self.pageSize)),
                URLQueryItem(name: "page", value: String(page))
            ]
            guard let url = endpoint.url else { throw URLError(.badURL) }
            var request = URLRequest(url: url)
            request.timeoutInterval = min(remaining, config.timeoutIntervalForRequest)
            request.setValue("application/vnd.github+json", forHTTPHeaderField: "Accept")
            request.setValue("2022-11-28", forHTTPHeaderField: "X-GitHub-Api-Version")
            request.setValue("GGGateway/\(installedVersion.text)", forHTTPHeaderField: "User-Agent")
            let (data, response) = try await session.data(for: request)
            guard let http = response as? HTTPURLResponse, http.statusCode == 200 else {
                throw URLError(.badServerResponse)
            }
            return data
        }
    }
}

@MainActor
final class AppUpdateChecker: ObservableObject {
    struct Prompt: Equatable {
        let version: String
        let installedVersion: String
        let url: URL
    }

    enum Status: Equatable {
        case idle
        case checking
        case current
        case available(version: String, url: URL, isSkipped: Bool, checkFailed: Bool = false)
        case failed
    }

    private static let autoCheckKey = "GGGateway.UpdateAutoCheck"
    private static let checkIntervalSeconds: TimeInterval = 24 * 60 * 60

    @Published private(set) var status: Status = .idle
    @Published private(set) var activePrompt: Prompt?
    @Published var autoCheckEnabled: Bool {
        didSet {
            guard !isResetting, autoCheckEnabled != oldValue else { return }
            defaults.set(autoCheckEnabled, forKey: Self.autoCheckKey)
            if autoCheckEnabled {
                Task { await check(manual: false) }
            }
        }
    }

    let repositoryURL: URL?
    private let source: AppReleaseSource?
    private let defaults: UserDefaults
    private let now: () -> TimeInterval
    private let fetchLatest: (AppReleaseSource) async throws -> AppReleaseVersion
    private var sessionIgnoredVersion: AppReleaseVersion?
    private var isResetting = false
    private var generation: UInt64 = 0
    private var failedAt: TimeInterval?

    var isEnabled: Bool { source != nil }

    convenience init(bundle: Bundle = .main, defaults: UserDefaults = .standard) {
        let rawRepository = (bundle.object(forInfoDictionaryKey: "GGReleaseRepository") as? String ?? "")
            .trimmingCharacters(in: .whitespacesAndNewlines)
        let source = AppReleaseSource(
            repository: rawRepository,
            installedVersion: bundle.gatewayShortVersion ?? ""
        )
        self.init(
            source: source,
            repositoryURL: AppReleaseSource.repositoryURL(for: rawRepository),
            defaults: defaults
        )
    }

    init(
        source: AppReleaseSource?,
        repositoryURL: URL? = nil,
        defaults: UserDefaults = .standard,
        now: @escaping () -> TimeInterval = { Date().timeIntervalSince1970 },
        fetchLatest: ((AppReleaseSource) async throws -> AppReleaseVersion)? = nil
    ) {
        self.source = source
        self.repositoryURL = repositoryURL ?? source?.repositoryURL
        self.defaults = defaults
        self.now = now
        self.fetchLatest = fetchLatest ?? { try await $0.latestVersion() }
        self.autoCheckEnabled = defaults.object(forKey: Self.autoCheckKey) as? Bool ?? true
        if let source, let cached = cachedVersion(for: source) {
            self.status = makeStatus(for: cached, source: source)
        }
    }

    func ignoreForSession(version: String) {
        if let parsed = AppReleaseVersion(version) {
            if let existing = sessionIgnoredVersion {
                if parsed > existing { sessionIgnoredVersion = parsed }
            } else {
                sessionIgnoredVersion = parsed
            }
        }
        if activePrompt?.version == version {
            activePrompt = nil
        }
    }

    func skip(version: String) {
        guard let source, let parsed = AppReleaseVersion(version) else { return }
        if let existing = skippedVersion(for: source), existing >= parsed {
            // Keep existing higher/equal skipped version.
        } else {
            defaults.set(parsed.text, forKey: skippedKey(source.repository))
        }
        if activePrompt?.version == version {
            activePrompt = nil
        }
        if case let .available(currentText, _, _, checkFailed) = status,
           let current = AppReleaseVersion(currentText) {
            status = makeStatus(for: current, source: source, checkFailed: checkFailed)
        }
    }

    func resetPreferences() {
        guard let source else { return }
        generation &+= 1
        failedAt = nil
        isResetting = true
        defer { isResetting = false }
        defaults.removeObject(forKey: Self.autoCheckKey)
        defaults.removeObject(forKey: checkTimeKey(source.repository))
        defaults.removeObject(forKey: versionKey(source.repository))
        defaults.removeObject(forKey: skippedKey(source.repository))
        sessionIgnoredVersion = nil
        activePrompt = nil
        status = .idle
        autoCheckEnabled = true
    }

    func check(manual: Bool = false) async {
        guard let source, status != .checking else { return }
        if !manual && !autoCheckEnabled { return }

        let timeKey = checkTimeKey(source.repository)
        let timestamp = now()
        let last = defaults.double(forKey: timeKey)
        let backingOff = failedAt.map { timestamp >= $0 && timestamp - $0 < 15 * 60 } ?? false
        if !manual && (backingOff || (last > 0 && timestamp >= last && timestamp - last < Self.checkIntervalSeconds)) {
            presentCachedIfEligible(source: source)
            return
        }

        let requestGeneration = generation
        let previous = status
        status = .checking
        do {
            let version = try await fetchLatest(source)
            guard requestGeneration == generation else { return }
            defaults.set(version.text, forKey: versionKey(source.repository))
            defaults.set(timestamp, forKey: timeKey)
            failedAt = nil
            status = makeStatus(for: version, source: source)
            presentIfEligible(version: version, source: source, manual: manual)
        } catch {
            guard requestGeneration == generation else { return }
            if Task.isCancelled {
                status = previous
                return
            }
            failedAt = timestamp
            if case let .available(version, url, isSkipped, _) = previous {
                status = .available(
                    version: version,
                    url: url,
                    isSkipped: isSkipped,
                    checkFailed: manual
                )
                if !manual {
                    presentCachedIfEligible(source: source)
                }
            } else {
                status = manual ? .failed : previous
            }
        }
    }

    private func checkTimeKey(_ repository: String) -> String {
        "GGGateway.UpdateCheckTime.\(repository)"
    }

    private func versionKey(_ repository: String) -> String {
        "GGGateway.UpdateVersion.\(repository)"
    }

    private func skippedKey(_ repository: String) -> String {
        "GGGateway.UpdateSkippedVersion.\(repository)"
    }

    private func cachedVersion(for source: AppReleaseSource) -> AppReleaseVersion? {
        defaults.string(forKey: versionKey(source.repository)).flatMap(AppReleaseVersion.init)
    }

    private func skippedVersion(for source: AppReleaseSource) -> AppReleaseVersion? {
        defaults.string(forKey: skippedKey(source.repository)).flatMap(AppReleaseVersion.init)
    }

    private func isSkipped(_ version: AppReleaseVersion, source: AppReleaseSource) -> Bool {
        guard let skipped = skippedVersion(for: source) else { return false }
        return version <= skipped
    }

    private func makeStatus(
        for version: AppReleaseVersion,
        source: AppReleaseSource,
        checkFailed: Bool = false
    ) -> Status {
        guard version > source.installedVersion, let url = source.releaseURL(for: version) else {
            return .current
        }
        return .available(
            version: version.text,
            url: url,
            isSkipped: isSkipped(version, source: source),
            checkFailed: checkFailed
        )
    }

    private func presentCachedIfEligible(source: AppReleaseSource) {
        guard let cached = cachedVersion(for: source) else { return }
        presentIfEligible(version: cached, source: source, manual: false)
    }

    private func presentIfEligible(version: AppReleaseVersion, source: AppReleaseSource, manual: Bool) {
        guard version > source.installedVersion, let url = source.releaseURL(for: version) else {
            activePrompt = nil
            return
        }
        if !manual && !autoCheckEnabled {
            return
        }
        if isSkipped(version, source: source) {
            return
        }
        if !manual, let ignored = sessionIgnoredVersion, version <= ignored {
            return
        }
        activePrompt = Prompt(
            version: version.text,
            installedVersion: source.installedVersion.text,
            url: url
        )
    }
}
