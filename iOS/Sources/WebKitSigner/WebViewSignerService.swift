import Combine
import Foundation
import WebKit
import UIKit

@MainActor
final class AccountSignerInstance: NSObject, ObservableObject {
    enum SignerError: LocalizedError {
        case serviceNotRunning
        case notLoggedIn
        case authRequired(String)
        case verificationRequired(String)
        case regionUnsupported(String)
        case bootstrapping(String)
        case jsFailure(String)
        case pageTimeout
        case navigationFailed(String)
        case webContentTerminated

        var errorDescription: String? {
            switch self {
            case .serviceNotRunning:
                return "请在「概览」启动服务后连接账号。"
            case .notLoggedIn:
                return "该账号尚未登录 Google AI Studio，请先网页登录或导入 Cookie。"
            case .authRequired(let msg):
                return msg
            case .verificationRequired(let msg):
                return msg
            case .regionUnsupported(let msg):
                return msg
            case .bootstrapping(let msg):
                return msg
            case .jsFailure(let msg):
                return "页面签名失败：\(msg)"
            case .pageTimeout:
                return "页面响应超时。"
            case .navigationFailed(let message):
                return "页面加载失败：\(message)"
            case .webContentTerminated:
                return "网页进程已退出。"
            }
        }
    }

    let accountID: UUID
    let signerMode: SignerMode
    private var dataStore: WKWebsiteDataStore?
    private var webView: WKWebView?
    let webViewHosts: SignerWebViewHosts

    @Published private(set) var isSignerReady = false
    @Published private(set) var isBootstrapping = false
    @Published private(set) var currentURLString = ""
    @Published private(set) var lastStatusMessage = "等待初始化"

    var onSessionUpdated: ((StoredSession) -> Void)?
    var onRefresh: ((UUID) -> Void)?
    var onIdle: (() -> Void)?
    var onRegionPaused: ((String) -> Void)?
    var onVerificationRequired: ((String) -> Void)?
    var isRawCaptureEnabled: (() -> Bool)?
    var resolveAccountLabel: (() -> String)?
    var hasPendingWork: Bool { workQueue.hasWork }

    private let logger = DiagnosticLogger.shared
    private var session: StoredSession
    fileprivate var loginRevision: UUID?
    private let workQueue = SignerWorkQueue()
    private var initializationTask: Task<Void, Error>?
    private var navigationTask: Task<Void, Error>?
    private var currentNavigation: WKNavigation?
    private var navigationCompletion: PendingCallback<Void>?
    private var nextNavigationCompletion: PendingCallback<Void>?
    private var didCommitCurrentNavigation = false
    private let refresh: SignerRefresh
    private var isNetworkingEnabled = false
    private var pageFailure: Error?
    private var needsPageReload: Bool { pageFailure != nil }
    private var cookieReadRevision = UUID()
    private var pageCalls: [UUID: PendingCallback<JavaScriptReply>] = [:]
    private var waaShellLoaded = false
    // A transient failure in one WebView must not change another account's mode.
    private enum ShellSource { case untested, archive, network }
    private var shellSource = ShellSource.untested
    private var waaScriptDigest: String?
    private var waaExpiresAt: Date?

    private struct JavaScriptReply: @unchecked Sendable {
        // WebKit creates the reply on the main actor, where it is also consumed.
        let value: Any?
    }

    nonisolated static let safariUserAgent: String = {
        let ver = ProcessInfo.processInfo.operatingSystemVersion
        let major = ver.majorVersion
        let minor = ver.minorVersion
        let cpuToken = major >= 26 ? "18_7" : "\(major)_\(minor)"
        return "Mozilla/5.0 (iPhone; CPU iPhone OS \(cpuToken) like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/\(major).\(minor) Mobile/15E148 Safari/604.1"
    }()

    init(profile: AccountProfile, signerMode: SignerMode = .waaBridge, refreshRevision: UUID? = nil) {
        self.refresh = SignerRefresh(value: refreshRevision)
        self.accountID = profile.id
        self.loginRevision = profile.modelCatalogRevision
        self.signerMode = signerMode
        self.session = profile.session
        let dataStore = WKWebsiteDataStore(forIdentifier: profile.websiteIdentifier)
        self.dataStore = dataStore

        let userContentController = WKUserContentController()
        if signerMode == .fullPage {
            let script = WKUserScript(
                source: PlaygroundHookScript.source,
                injectionTime: .atDocumentStart,
                forMainFrameOnly: true,
                in: .page
            )
            userContentController.addUserScript(script)
        }

        let webConfig = WKWebViewConfiguration()
        webConfig.websiteDataStore = dataStore
        webConfig.userContentController = userContentController
        webConfig.allowsInlineMediaPlayback = true

        let wv = WKWebView(frame: CGRect(x: 0, y: 0, width: 1280, height: 800), configuration: webConfig)
        wv.customUserAgent = Self.safariUserAgent
        self.webView = wv
        self.webViewHosts = SignerWebViewHosts(webView: wv)

        super.init()

        if signerMode == .fullPage {
            userContentController.add(WeakScriptHandler(delegate: self), contentWorld: .page, name: PlaygroundHookScript.scriptMessageHandlerName)
        }
        wv.navigationDelegate = self
        workQueue.onIdle = { [weak self] in self?.onIdle?() }
    }

    func enableNetworking() {
        guard !isNetworkingEnabled, webView != nil else { return }
        isNetworkingEnabled = true
        initializationTask = workQueue.submit { [self] in
            do {
                try requireNetworking()
                try await restorePersistedCookiesToStoreIfNeeded()
                try requireNetworking()
                if signerMode == .fullPage {
                    await syncCookiesFromStore()
                    try requireNetworking()
                }
                if session.hasSAPISID {
                    switch signerMode {
                    case .waaBridge:
                        try await prepareWAABridge(forceReset: false, reloadShell: false, reason: .warmup)
                    case .fullPage:
                        try loadPage()
                    }
                } else {
                    lastStatusMessage = "未登录"
                }
            } catch {
                if isNetworkingEnabled, !Task.isCancelled {
                    lastStatusMessage = error.localizedDescription
                    logger.warn("Session", "[\(accountID.uuidString.prefix(6))] 预热失败：\(lastStatusMessage)")
                }
            }
        }
    }

    func disableNetworking(clearPage: Bool = true, reason: Error = SignerError.serviceNotRunning) {
        guard isNetworkingEnabled else { return }
        isNetworkingEnabled = false
        cookieReadRevision = UUID()
        initializationTask?.cancel()
        initializationTask = nil
        cancelNavigationWork()
        currentNavigation = nil
        refresh.cancel()
        waaShellLoaded = false
        waaScriptDigest = nil
        waaExpiresAt = nil
        invalidatePage(with: reason)
        isSignerReady = false
        webView?.stopLoading()
        if clearPage { webView?.loadHTMLString("", baseURL: nil) }
    }

    func discardPage() {
        disableNetworking(clearPage: false)
        webView?.navigationDelegate = nil
        webView?.stopLoading()
        webViewHosts.releaseWebView()
        webView = nil
        dataStore = nil
    }

    private func requireNetworking() throws {
        try Task.checkCancellation()
        guard isNetworkingEnabled else { throw SignerError.serviceNotRunning }
    }

    private func callPage(
        _ source: String, arguments: [String: Any] = [:], timeout: Duration = .seconds(20)
    ) async throws -> Any? {
        try requireNetworking()
        guard let webView else { throw SignerError.serviceNotRunning }
        if let pageFailure { throw pageFailure }
        let id = UUID()
        let reply = PendingCallback<JavaScriptReply>()
        pageCalls[id] = reply
        defer { pageCalls.removeValue(forKey: id) }
        webView.callAsyncJavaScript(source, arguments: arguments, in: nil, in: .page) { result in
            reply.resolve(result.map { JavaScriptReply(value: $0) })
        }
        do {
            return try await reply.value(
                deadline: .now + timeout, timeoutError: SignerError.pageTimeout
            ).value
        } catch SignerError.pageTimeout {
            invalidatePage(with: SignerError.pageTimeout)
            webView.stopLoading()
            logger.warn("Session", lastStatusMessage)
            throw SignerError.pageTimeout
        } catch is CancellationError {
            if isNetworkingEnabled, pageCalls[id] != nil {
                invalidatePage(with: CancellationError())
                webView.stopLoading()
            }
            throw CancellationError()
        }
    }

    private func invalidatePage(with error: Error) {
        isSignerReady = false
        didCommitCurrentNavigation = false
        pageFailure = error
        navigationCompletion?.resolve(.failure(error))
        navigationCompletion = nil
        nextNavigationCompletion?.resolve(.failure(error))
        if error is CancellationError {
            lastStatusMessage = "等待重新加载页面"
        } else if case SignerError.webContentTerminated = error {
            lastStatusMessage = session.hasSAPISID ? "已登录（空闲）" : "未登录"
        } else {
            lastStatusMessage = error.localizedDescription
        }
        for call in pageCalls.values { call.resolve(.failure(error)) }
        pageCalls.removeAll()
    }

    func updateTier(_ tier: AccountTier) {
        if tier != .unknown {
            session.accountTier = tier
        }
    }

    func loadTemporaryChatPage() {
        _ = workQueue.submit { [self] in try loadPage() }
    }

    private func loadPage() throws {
        try requireNetworking()
        let authIdx = session.authUserIndex.isEmpty ? "0" : session.authUserIndex
        guard let url = PlaygroundHookScript.temporaryChatURL(authUserIndex: authIdx) else {
            throw SignerError.bootstrapping("无法打开 AI Studio 页面。")
        }
        logger.info("Session", "[\(accountID.uuidString.prefix(6))] 加载 AI Studio 页面")
        cancelNavigationWork()
        lastStatusMessage = "正在加载页面..."
        isSignerReady = false
        didCommitCurrentNavigation = false
        currentNavigation = nil
        navigationCompletion?.resolve(.failure(CancellationError()))
        navigationCompletion = nil
        guard let navigation = webView?.load(URLRequest(url: url)) else {
            let error = SignerError.bootstrapping("无法打开 AI Studio 页面。")
            invalidatePage(with: error)
            throw error
        }
        trackNavigation(navigation)
    }

    private func trackNavigation(_ navigation: WKNavigation) {
        guard currentNavigation !== navigation else { return }
        // SSO and page redirects can replace the WKNavigation before the original load finishes.
        if navigationCompletion == nil { navigationCompletion = PendingCallback() }
        currentNavigation = navigation
        pageFailure = nil
        isSignerReady = false
        didCommitCurrentNavigation = false
    }

    private func waitForNavigation(_ completion: PendingCallback<Void>) async throws {
        do {
            try await completion.value(deadline: .now + .seconds(12), timeoutError: SignerError.pageTimeout)
        } catch SignerError.pageTimeout {
            if completion === navigationCompletion || completion === nextNavigationCompletion {
                invalidatePage(with: SignerError.pageTimeout)
                webView?.stopLoading()
            }
            throw SignerError.pageTimeout
        } catch is CancellationError {
            if isNetworkingEnabled, completion === navigationCompletion {
                if webView?.isLoading == true {
                    navigationCompletion = PendingCallback()
                } else {
                    invalidatePage(with: CancellationError())
                }
            }
            throw CancellationError()
        }
        try requireNetworking()
        if let pageFailure { throw pageFailure }
    }

    private func cancelNavigationWork() {
        navigationTask?.cancel()
        navigationTask = nil
    }

    static func googleCookies(from dataStore: WKWebsiteDataStore) async -> [AuthCookieRecord] {
        let now = Date()
        guard let allCookies = try? await readCookies(from: dataStore) else { return [] }
        return allCookies.filter { cookie in
            guard StoredSession.isGoogleCookieDomain(cookie.domain) else { return false }
            if let exp = cookie.expiresDate, exp <= now {
                return false
            }
            return true
        }
        .map { AuthCookieRecord(httpCookie: $0) }
    }

    private static func readCookies(from dataStore: WKWebsiteDataStore) async throws -> [HTTPCookie] {
        let reply = PendingCallback<[HTTPCookie]>()
        dataStore.httpCookieStore.getAllCookies { reply.resolve(.success($0)) }
        return try await reply.value(deadline: .now + .seconds(10), timeoutError: SignerError.pageTimeout)
    }

    static func updateCookieStore(
        _ cookies: [HTTPCookie], in dataStore: WKWebsiteDataStore,
        isCurrent: () -> Bool = { true }
    ) async throws {
        let deadline = ContinuousClock.now + .seconds(10)
        let store = dataStore.httpCookieStore
        for cookie in cookies {
            try Task.checkCancellation()
            guard isCurrent() else { throw CancellationError() }
            guard .now < deadline else { throw SignerError.pageTimeout }
            let reply = PendingCallback<Void>()
            store.setCookie(cookie) { reply.resolve(.success(())) }
            try await reply.value(deadline: deadline, timeoutError: SignerError.pageTimeout)
        }
    }

    private func syncCookiesFromStore() async {
        guard isNetworkingEnabled, let dataStore else { return }
        let readRevision = UUID()
        cookieReadRevision = readRevision
        let records = await Self.googleCookies(from: dataStore)
        if !Task.isCancelled, cookieReadRevision == readRevision { applyCookies(records, source: "WebKit 同步") }
    }

    func applyCookies(_ records: [AuthCookieRecord], source: String?) {
        cookieReadRevision = UUID()
        guard !records.isEmpty, records != session.cookies else { return }
        guard let accepted = session.acceptingSyncedCookies(records) else {
            if session.hasSAPISID {
                logger.warn("Session", "[\(accountID.uuidString.prefix(6))] 忽略不含 SAPISID 的 Cookie 同步结果（共 \(records.count) 条），保留现有登录态")
            }
            return
        }
        var updated = session
        updated.cookies = accepted
        updated.updatedAt = Date()
        if updated.authUserIndex.isEmpty {
            updated.authUserIndex = "0"
        }
        LoginCookies.change(source, accountID: accountID, from: session, to: updated)
        session = updated
        onSessionUpdated?(updated)
    }

    func drainPendingWork() async throws {
        if hasPendingWork { try await workQueue.run { try Task.checkCancellation() } }
    }

    func bootstrapSigner(forceReset: Bool = false, reloadPage: Bool = false) async throws {
        try requireNetworking()
        if !forceReset && !reloadPage {
            try await workQueue.run { [self] in
                try requireNetworking()
                switch signerMode {
                case .waaBridge:
                    let expired = waaExpiresAt.map { Date() >= $0 } ?? true
                    if !isSignerReady || expired || session.needsWAAMetadata() {
                        try await prepareWAABridge(forceReset: false, reloadShell: false)
                    }
                case .fullPage:
                    if !isSignerReady { try await preparePage(forceReset: false, reloadPage: false) }
                }
            }
            return
        }

        try await refresh.run(after: refresh.value, on: workQueue) { [self] in
            switch signerMode {
            case .waaBridge:
                try await prepareWAABridge(forceReset: forceReset, reloadShell: reloadPage)
            case .fullPage:
                try await preparePage(forceReset: forceReset, reloadPage: reloadPage)
            }
        }
        try requireNetworking()
    }

    func signDigest(
        _ digest: String, promptSample: String = "", refreshSession: Bool, previousRevision: UUID?, requestID: String
    ) async throws -> (proof: String, session: StoredSession, revision: UUID?) {
        try requireNetworking()
        if refreshSession {
            try await refresh.run(after: previousRevision, on: workQueue) { [self] in
                switch signerMode {
                case .waaBridge:
                    logger.info("Session", "[\(requestID)] 重建 WAA 桥接并刷新会话")
                    try await prepareWAABridge(forceReset: true, reloadShell: true, reason: .refresh, requestID: requestID)
                case .fullPage:
                    logger.info("Session", "[\(requestID)] 重载账号网页并刷新会话")
                    try await preparePage(forceReset: true, reloadPage: true)
                }
            }
            logger.debug("Session", "[\(requestID)] 会话刷新完成，继续签名")
        }

        return try await workQueue.run { [self] in
            try requireNetworking()
            switch signerMode {
            case .waaBridge:
                let expired = waaExpiresAt.map { Date() >= $0 } ?? true
                do {
                    if !isSignerReady || expired || session.needsWAAMetadata() {
                        try await prepareWAABridge(forceReset: false, reloadShell: false, reason: .beforeSigning, requestID: requestID)
                    }
                    return try await signWAABridge(digest, promptSample: promptSample, requestID: requestID)
                } catch is CancellationError {
                    throw CancellationError()
                } catch let error as URLError {
                    try requireNetworking()
                    throw error
                } catch {
                    switch error as? SignerError {
                    case .serviceNotRunning?, .notLoggedIn?, .authRequired?, .verificationRequired?, .regionUnsupported?:
                        throw error
                    default:
                        break
                    }
                    try requireNetworking()
                    logger.warn("Session", "[\(requestID)] WAA 签名异常，重建空壳后重试：\(error.localizedDescription)")
                    try await prepareWAABridge(forceReset: true, reloadShell: true, reason: .rebuild, requestID: requestID)
                    return try await signWAABridge(digest, promptSample: promptSample, requestID: requestID)
                }
            case .fullPage:
                if !isSignerReady {
                    try await preparePage(forceReset: false, reloadPage: false)
                }

                do {
                    return try await signPage(digest)
                } catch {
                    try requireNetworking()
                    logger.warn("Session", "[\(requestID)] 签名异常，重载页面后重新签名：\(error.localizedDescription)")
                    try await preparePage(forceReset: true, reloadPage: true)
                    return try await signPage(digest)
                }
            }
        }
    }

    private func loadWAAShell() async throws {
        try requireNetworking()
        let authIdx = session.authUserIndex.isEmpty ? "0" : session.authUserIndex
        let baseURL = PlaygroundHookScript.temporaryChatURL(authUserIndex: authIdx)
            ?? URL(string: "https://aistudio.google.com/prompts/new_chat")!
        if shellSource != .network {
            do {
                let data = try WAAShellArchive.data(for: baseURL)
                try await navigateWAAShell(baseURL: baseURL, archive: data)
                if shellSource == .archive { return }
                let result = try await callPage(
                    WAAShellArchive.probe, arguments: ["frameURL": WAAShellArchive.frameURL], timeout: .seconds(3)
                )
                try requireNetworking()
                if result as? Bool == true {
                    // WebKit consumes an archived subframe on first use.
                    try await navigateWAAShell(baseURL: baseURL, archive: data)
                    shellSource = .archive
                    return
                }
                logger.warn("Session", "WebKit 未载入 WAA 本地子页面，沿用网络加载")
            } catch is CancellationError {
                throw CancellationError()
            } catch SignerError.webContentTerminated {
                throw SignerError.webContentTerminated
            } catch {
                try requireNetworking()
                logger.warn("Session", "WAA 本地空壳加载失败，沿用网络加载")
            }
            shellSource = .network
        }
        try await navigateWAAShell(baseURL: baseURL, archive: nil)
    }

    private func navigateWAAShell(baseURL: URL, archive: Data?) async throws {
        try requireNetworking()
        guard let webView else { throw SignerError.serviceNotRunning }
        cancelNavigationWork()
        waaShellLoaded = false
        waaScriptDigest = nil
        waaExpiresAt = nil
        isSignerReady = false
        didCommitCurrentNavigation = false
        currentNavigation = nil
        navigationCompletion?.resolve(.failure(CancellationError()))
        navigationCompletion = nil
        let started: WKNavigation?
        if let archive {
            started = webView.load(archive, mimeType: WAAShellArchive.mimeType, characterEncodingName: "UTF-8", baseURL: baseURL)
        } else {
            started = webView.loadHTMLString(WAAShellBridge.shellHTML, baseURL: baseURL)
        }
        guard let navigation = started else {
            let error = SignerError.bootstrapping("无法初始化 WAA 空壳页面。")
            invalidatePage(with: error)
            throw error
        }
        currentURLString = baseURL.absoluteString
        trackNavigation(navigation)
        if let navigationCompletion { try await waitForNavigation(navigationCompletion) }
        waaShellLoaded = true
    }

    private func recordWAACreateExchange(_ exchange: WAANetworkClient.WAARawExchange) {
        guard isRawCaptureEnabled?() == true else { return }
        let label = resolveAccountLabel?() ?? String(accountID.uuidString.prefix(6))
        RawTrafficStore.shared.saveCapture(
            category: .control,
            method: "POST",
            clientPath: "/$rpc/Waa/Create",
            protocolKind: .debug,
            model: "Waa/Create",
            accountLabel: label,
            stream: false,
            httpStatus: exchange.statusCode,
            durationMs: exchange.elapsedMs,
            clientRequestBody: exchange.requestBody,
            upstreamRawResponse: exchange.rawResponseBody,
            clientRawResponse: exchange.decodedResponseBody,
            clientMergedResponse: exchange.decodedResponseBody,
            errorMessage: exchange.errorMessage
        )
    }

    private func ingestResponseCookies(_ headers: [String: String], url: URL) async {
        guard isNetworkingEnabled, let dataStore,
              headers.keys.contains(where: { $0.caseInsensitiveCompare("Set-Cookie") == .orderedSame }) else {
            return
        }
        let parsed = HTTPCookie.cookies(withResponseHeaderFields: headers, for: url)
            .filter { StoredSession.isGoogleCookieDomain($0.domain) }
        guard !parsed.isEmpty, let update = session.mergingResponseCookies(parsed) else { return }
        applyCookies(update.merged, source: LoginCookies.responseSource(url, applied: update.applied))
        try? await Self.updateCookieStore(
            update.applied, in: dataStore, isCurrent: { [self] in self.isNetworkingEnabled }
        )
    }

    private enum WAAPreparation: String {
        case warmup = "预热"
        case refresh = "刷新"
        case beforeSigning = "签名前准备"
        case rebuild = "异常重建"
    }

    /// Optional metadata failures are recoverable. A cancellation or a specific
    /// account refusal must reach the caller without committing any candidate.
    private func metadataFailure(_ error: Error) throws -> String {
        try requireNetworking()
        if error is CancellationError { throw error }
        if let network = error as? URLError {
            if network.code == .cancelled { throw network }
            return "URLError \(network.code.rawValue)"
        }
        guard let failure = error as? WAAError else { return "请求异常" }
        switch failure {
        case .unsupportedRegion(let message):
            onRegionPaused?(message)
            lastStatusMessage = message
            throw SignerError.regionUnsupported(message)
        case .verificationRequired(let message):
            onVerificationRequired?(message)
            lastStatusMessage = message
            throw SignerError.verificationRequired(message)
        case .authRequired(let message):
            lastStatusMessage = message
            throw SignerError.authRequired(message)
        case .notSignedIn:
            throw SignerError.notLoggedIn
        case .httpFailure(_, let code, _):
            return "HTTP \(code)"
        default:
            return "响应格式异常"
        }
    }

    private func prepareWAABridge(
        forceReset: Bool, reloadShell: Bool, reason: WAAPreparation = .refresh, requestID: String? = nil
    ) async throws {
        try requireNetworking()
        guard session.hasSAPISID else { throw SignerError.notLoggedIn }
        isBootstrapping = true
        defer { isBootstrapping = false }
        var reuseVM = !forceReset && !reloadShell && isSignerReady && waaShellLoaded &&
            !needsPageReload && (waaExpiresAt ?? .distantPast) > Date()
        if !reuseVM { lastStatusMessage = "正在初始化 WAA 桥接..." }

        let diagnostics = UpstreamDiagnostics(accountID: accountID, requestID: requestID, revision: loginRevision)
        let network = WAANetworkClient(diagnostics: diagnostics)
        logger.debug("Session", "\(diagnostics.prefix) 开始准备 WAA 桥接（\(reason.rawValue)）")
        var refreshMaterial: (hash: String, previousSnapshot: String)?
        if !reuseVM, !forceReset, !reloadShell, waaShellLoaded, isSignerReady, let currentDigest = waaScriptDigest {
            if let raw = try? await callWAAScript(
                .renew, diagnostics: diagnostics, arguments: ["digest": "", "promptSample": ""]
            ), let snap = raw as? String, !snap.isEmpty {
                refreshMaterial = (currentDigest, snap)
            }
        }

        if forceReset || reloadShell { isSignerReady = false }
        let needsMetadata = forceReset || reloadShell || session.needsWAAMetadata()
        let onResponseCookies: @Sendable (WAACookieBatch) async -> Void = { [weak self] batch in
            await self?.ingestResponseCookies(batch.headers, url: batch.url)
        }

        var pending: (terms: WAAPendingTermsAcceptance, id: String, context: String, pageMissing: Bool)?
        if needsMetadata {
            let visitID = WAAProtocol.makeVisitToken()
            var pageMissing = true
            do {
                let pageMeta = try await network.fetchPageMetadata(
                    session: session, userAgent: Self.safariUserAgent, onResponseCookies: onResponseCookies
                )
                try requireNetworking()

                var updated = session
                if updated.applyWAAPage(pageMeta) {
                    reuseVM = false
                    refreshMaterial = nil
                    isSignerReady = false
                    waaShellLoaded = false
                }
                pageMissing = updated.apiKey.isEmpty
                commitMetadata(updated)
            } catch {
                let reason = try metadataFailure(error)
                logger.warn("Session", "\(diagnostics.prefix) 读取 AI Studio 页面元数据失败（\(reason)），60 秒后下次调用再获取")
            }

            let effectiveAPIKey = session.apiKey.isEmpty ? PlaygroundHookScript.defaultAPIKey : session.apiKey
            var contextFailure = "上下文为空"
            var result: WAALoggingContextResult?
            do {
                result = try await network.fetchLoggingContext(
                    session: session,
                    apiKey: effectiveAPIKey,
                    visitID: visitID,
                    userAgent: Self.safariUserAgent,
                    onResponseCookies: onResponseCookies
                )
            } catch {
                contextFailure = try metadataFailure(error)
            }

            try requireNetworking()
            var updated = session
            if let result, let terms = result.pendingTerms {
                // Commit neither header until the terms call succeeds.
                isSignerReady = false
                updated.clearWAAContext()
                pending = (terms, visitID, result.extensionHeader, pageMissing)
            } else {
                updated.applyWAAContext(visitID: visitID, context: result?.extensionHeader, pageMissing: pageMissing)
                if result?.extensionHeader.isEmpty != false {
                    let fallback = updated.hasWAAContext ? "沿用上一组访问上下文" : "暂不附带上下文"
                    logger.warn("Session", "\(diagnostics.prefix) GetLoggingContext 失败（\(contextFailure)），\(fallback)，条款状态未知，60 秒后下次调用再获取")
                }
            }
            commitMetadata(updated)
        }

        let challenge: WAASessionChallenge?
        if reuseVM && !needsPageReload && waaShellLoaded && (waaExpiresAt ?? .distantPast) > Date() {
            challenge = nil
        } else {
            if reloadShell || !waaShellLoaded || needsPageReload || shellSource == .archive {
                try await loadWAAShell()
            }
            challenge = try await initializeWAAVM(
                network: network, diagnostics: diagnostics,
                refreshMaterial: refreshMaterial, onResponseCookies: onResponseCookies
            )
        }

        if let pending {
            let pendingTerms = pending.terms
            do {
                let rawProof = try await callWAAScript(
                    .sign, diagnostics: diagnostics,
                    arguments: ["digest": pendingTerms.signingDigest, "promptSample": ""]
                )
                try requireNetworking()
                if let pageFailure { throw pageFailure }
                guard let termsProof = rawProof as? String, termsProof.hasPrefix("!"),
                      let acceptBody = pendingTerms.payloadData(proof: termsProof) else {
                    throw SignerError.jsFailure("WAA 签名结果无效")
                }
                _ = try await network.submitAcceptTerms(
                    session: session,
                    apiKey: session.apiKey.isEmpty ? PlaygroundHookScript.defaultAPIKey : session.apiKey,
                    visitID: pending.id,
                    loggingExtensionHeader: pending.context,
                    body: acceptBody,
                    userAgent: Self.safariUserAgent,
                    onResponseCookies: onResponseCookies
                )
                try requireNetworking()
                var updated = session
                updated.applyWAAContext(visitID: pending.id, context: pending.context, pageMissing: pending.pageMissing)
                commitMetadata(updated)
                logger.info("Session", "[\(accountID.uuidString.prefix(6))] 已自动确认 AI Studio 使用条款")
            } catch let error as WAAError {
                switch error {
                case .unsupportedRegion(let msg):
                    onRegionPaused?(msg)
                    lastStatusMessage = msg
                    throw SignerError.regionUnsupported(msg)
                case .verificationRequired(let msg):
                    onVerificationRequired?(msg)
                    lastStatusMessage = msg
                    throw SignerError.verificationRequired(msg)
                case .authRequired(let msg):
                    lastStatusMessage = msg
                    throw SignerError.authRequired(msg)
                default:
                    let detail = "自动确认 AI Studio 使用条款失败：\(error.localizedDescription)"
                    lastStatusMessage = detail
                    logger.warn("Session", "[\(accountID.uuidString.prefix(6))] \(detail)")
                    throw SignerError.bootstrapping(detail)
                }
            } catch let error as SignerError {
                switch error {
                case .serviceNotRunning, .notLoggedIn, .authRequired, .verificationRequired, .regionUnsupported, .webContentTerminated:
                    throw error
                default:
                    let detail = "自动确认 AI Studio 使用条款失败：\(error.localizedDescription)"
                    lastStatusMessage = detail
                    logger.warn("Session", "[\(accountID.uuidString.prefix(6))] \(detail)")
                    throw SignerError.bootstrapping(detail)
                }
            } catch is CancellationError {
                throw CancellationError()
            } catch {
                try requireNetworking()
                let detail = "自动确认 AI Studio 使用条款失败：\(error.localizedDescription)"
                lastStatusMessage = detail
                logger.warn("Session", "[\(accountID.uuidString.prefix(6))] \(detail)")
                throw SignerError.bootstrapping(detail)
            }
        }

        try requireNetworking()
        if let pageFailure { throw pageFailure }
        guard waaShellLoaded else { throw SignerError.webContentTerminated }

        if let challenge {
            waaScriptDigest = challenge.scriptDigest
            waaExpiresAt = Date().addingTimeInterval(WAAProtocol.vmLifetime)
            let frameSource = shellSource == .archive ? "本地" : "网络"
            logger.info("Session", "\(diagnostics.prefix) WAA 桥接已就绪（解释器 \(challenge.scriptDigest.prefix(8))，progLen=\(challenge.bytecode.count)，子页面=\(frameSource)）")
        }
        isSignerReady = true
        lastStatusMessage = "WAA 桥接已就绪"

        if forceReset || reloadShell {
            let revision = refresh.didRefresh()
            onRefresh?(revision)
        }
    }

    private func initializeWAAVM(
        network: WAANetworkClient, diagnostics: UpstreamDiagnostics,
        refreshMaterial: (hash: String, previousSnapshot: String)?,
        onResponseCookies: @escaping @Sendable (WAACookieBatch) async -> Void
    ) async throws -> WAASessionChallenge {
        func fetchChallengeAndInterpreter(
            refresh: (hash: String, previousSnapshot: String)?
        ) async throws -> (challenge: WAASessionChallenge, interpreterSource: String) {
            let challengeResult: (challenge: WAASessionChallenge, responseHeaders: [String: String])
            do {
                challengeResult = try await network.createChallenge(
                    session: session,
                    refresh: refresh,
                    userAgent: Self.safariUserAgent,
                    onResponseCookies: onResponseCookies,
                    onRawExchange: { [weak self] exchange in
                        await self?.recordWAACreateExchange(exchange)
                    }
                )
            } catch let error as WAAError {
                switch error {
                case .unsupportedRegion(let msg):
                    onRegionPaused?(msg)
                    lastStatusMessage = msg
                    throw SignerError.regionUnsupported(msg)
                case .verificationRequired(let msg):
                    onVerificationRequired?(msg)
                    lastStatusMessage = msg
                    throw SignerError.verificationRequired(msg)
                case .authRequired(let msg):
                    lastStatusMessage = msg
                    throw SignerError.authRequired(msg)
                case .notSignedIn:
                    lastStatusMessage = SignerError.notLoggedIn.localizedDescription
                    throw SignerError.notLoggedIn
                default:
                    lastStatusMessage = error.localizedDescription
                    throw SignerError.bootstrapping(error.localizedDescription)
                }
            }
            try requireNetworking()

            let challenge = challengeResult.challenge
            let interpreterSource: String
            do {
                interpreterSource = try await network.loadInterpreter(
                    for: challenge, session: session, userAgent: Self.safariUserAgent
                )
            } catch is CancellationError {
                throw CancellationError()
            } catch let error as URLError {
                try requireNetworking()
                lastStatusMessage = error.localizedDescription
                throw error
            } catch {
                try requireNetworking()
                lastStatusMessage = error.localizedDescription
                throw SignerError.bootstrapping(error.localizedDescription)
            }
            try requireNetworking()
            return (challenge, interpreterSource)
        }

        let challenge: WAASessionChallenge
        let interpreterSource: String
        if let refreshMaterial {
            do {
                (challenge, interpreterSource) = try await fetchChallengeAndInterpreter(refresh: refreshMaterial)
            } catch is CancellationError {
                throw CancellationError()
            } catch let error as URLError {
                try requireNetworking()
                throw error
            } catch {
                switch error as? SignerError {
                case .serviceNotRunning?, .notLoggedIn?, .authRequired?, .verificationRequired?, .regionUnsupported?:
                    throw error
                default:
                    break
                }
                try requireNetworking()
                waaScriptDigest = nil
                logger.warn("Session", "[\(accountID.uuidString.prefix(6))] WAA 增量续签不可用，回退全量拉取 Challenge：\(error.localizedDescription)")
                (challenge, interpreterSource) = try await fetchChallengeAndInterpreter(refresh: nil)
            }
        } else {
            (challenge, interpreterSource) = try await fetchChallengeAndInterpreter(refresh: nil)
        }

        let flags = WAAProtocol.decodeBootstrapFlags(challenge.bootstrapPayload)
        let initArgs: [String: Any] = [
            "frameURL": WAAShellArchive.frameURL,
            "scriptDigest": challenge.scriptDigest,
            "interpreterSource": interpreterSource,
            "entryGlobal": challenge.entryGlobal,
            "bytecode": challenge.bytecode,
            "flagIDs": flags.ids,
            "flagBuckets": flags.buckets,
            "persistedToken": flags.persistedToken ?? ""
        ]
        if shellSource == .archive {
            do {
                let response = try await callWAAScript(.initialize, diagnostics: diagnostics, arguments: initArgs)
                try requireNetworking()
                if let pageFailure { throw pageFailure }
                if (response as? [String: Any])?["localFrame"] as? Bool == true {
                    return challenge
                }
            } catch is CancellationError {
                throw CancellationError()
            } catch SignerError.webContentTerminated {
                throw SignerError.webContentTerminated
            } catch {
                try requireNetworking()
            }
            // Reuse the already loaded challenge. Never issue an extra generation
            // request or leave a local-only failure stuck across later attempts.
            shellSource = .network
            logger.warn("Session", "\(diagnostics.prefix) WAA 本地子页面未就绪，切回网络加载")
            try await loadWAAShell()
        }
        _ = try await callWAAScript(.initialize, diagnostics: diagnostics, arguments: initArgs)
        try requireNetworking()
        if let pageFailure { throw pageFailure }
        return challenge
    }

    private static var applicationState: String {
        switch UIApplication.shared.applicationState {
        case .active: "active"
        case .background: "background"
        case .inactive: "inactive"
        @unknown default: "unknown"
        }
    }

    private func callWAAScript(
        _ step: WAAScriptStep, diagnostics: UpstreamDiagnostics, arguments: [String: Any]
    ) async throws -> Any? {
        let started = ContinuousClock.now
        let initialState = Self.applicationState
        let timeoutSeconds = step == .renew ? 15 : 20
        func report(_ message: String) {
            let duration = started.duration(to: .now).wholeMilliseconds
            let current = Self.applicationState
            let appState = initialState == current ? current : "\(initialState)→\(current)"
            logger.warn("Session", "\(diagnostics.prefix) \(message) elapsedMs=\(duration) appState=\(appState)")
        }

        let raw: Any?
        do {
            raw = try await callPage(
                step == .initialize ? WAAShellBridge.initVMScript : WAAShellBridge.snapshotScript,
                arguments: arguments, timeout: .seconds(timeoutSeconds)
            )
        } catch SignerError.pageTimeout {
            report("\(step.rawValue)等待 WebKit 返回超时（\(timeoutSeconds) 秒）")
            throw SignerError.pageTimeout
        } catch SignerError.webContentTerminated {
            report("\(step.rawValue)期间网页进程退出")
            throw SignerError.webContentTerminated
        } catch {
            if !Task.isCancelled, (error as NSError).domain == WKError.errorDomain {
                report(step.webKitFailure(error as NSError))
            }
            throw error
        }
        if let message = step.failure(in: raw) {
            report(message)
            throw SignerError.jsFailure(message)
        }
        return raw
    }

    private func signWAABridge(
        _ digest: String, promptSample: String, requestID: String
    ) async throws -> (proof: String, session: StoredSession, revision: UUID?) {
        try requireNetworking()
        guard session.hasSAPISID else { throw SignerError.notLoggedIn }
        let raw = try await callWAAScript(
            .sign, diagnostics: UpstreamDiagnostics(accountID: accountID, requestID: requestID),
            arguments: ["digest": digest, "promptSample": promptSample]
        )
        try requireNetworking()
        if let pageFailure { throw pageFailure }
        guard let proof = raw as? String, proof.hasPrefix("!") else {
            throw SignerError.jsFailure("WAA 签名结果无效")
        }
        return (proof, session, refresh.value)
    }

    private func signPage(_ digest: String) async throws -> (proof: String, session: StoredSession, revision: UUID?) {
        try requireNetworking()
        guard session.hasSAPISID else { throw SignerError.notLoggedIn }
        let signingNavigation = currentNavigation
        let raw = try await callPage(
            "if (!window.__ggSignerBridge) { throw new Error('页面脚本未就绪'); } return await window.__ggSignerBridge.signDigest(digest);",
            arguments: ["digest": digest]
        )
        try requireNetworking()
        if let pageFailure { throw pageFailure }
        guard currentNavigation === signingNavigation else { throw SignerError.navigationFailed("页面已跳转。") }
        guard let dict = raw as? [String: Any],
              let proof = dict["proof"] as? String, proof.hasPrefix("!") else {
            throw SignerError.jsFailure("签名结果无效")
        }
        applySignMetadata(dict)
        await syncCookiesFromStore()
        try requireNetworking()
        return (proof, session, refresh.value)
    }

    private func preparePage(forceReset: Bool, reloadPage: Bool) async throws {
        try requireNetworking()
        guard session.hasSAPISID else { throw SignerError.notLoggedIn }
        isBootstrapping = true
        defer { isBootstrapping = false }

        let host = webView?.url?.host
        let needReload = reloadPage || needsPageReload
            || (navigationCompletion == nil && host != "aistudio.google.com" && host != "accounts.google.com")
        if needReload {
            if reloadPage && !session.templateHeaders.isEmpty {
                var cleared = session
                cleared.templateHeaders = [:]
                cleared.waaMetadata = nil
                session = cleared
                onSessionUpdated?(cleared)
            }
            try loadPage()
        }
        if let navigationCompletion {
            try await waitForNavigation(navigationCompletion)
            await syncCookiesFromStore()
        }

        try requireNetworking()
        let navigationBeforeBootstrap = currentNavigation
        let raw = try await callPage(
            "if (!window.__ggSignerBridge) { return { ok: false, error: '页面尚未准备完成' }; } return await window.__ggSignerBridge.bootstrap(forceReset);",
            arguments: ["forceReset": forceReset || needReload], timeout: PlaygroundHookScript.bootstrapTimeout
        )
        try requireNetworking()
        guard var status = raw as? [String: Any] else {
            throw SignerError.bootstrapping("页面初始化返回为空")
        }
        if status["navigating"] as? Bool == true {
            if let pageFailure { throw pageFailure }
            if currentNavigation === navigationBeforeBootstrap {
                let completion = PendingCallback<Void>()
                nextNavigationCompletion = completion
                defer { nextNavigationCompletion = nil }
                try await waitForNavigation(completion)
            } else if let navigationCompletion {
                try await waitForNavigation(navigationCompletion)
            }
            await syncCookiesFromStore()
            try requireNetworking()
            let retry = try await callPage(
                "if (!window.__ggSignerBridge) { return { ok: false, error: '页面尚未完成加载' }; } return await window.__ggSignerBridge.bootstrap(false);",
                timeout: PlaygroundHookScript.bootstrapTimeout
            )
            try requireNetworking()
            guard let updated = retry as? [String: Any] else {
                throw SignerError.bootstrapping("跳转后页面初始化失败")
            }
            status = updated
        } else if currentNavigation !== navigationBeforeBootstrap {
            throw SignerError.navigationFailed("页面已跳转。")
        }

        if let pageFailure { throw pageFailure }
        applyJSStatus(status)
        await syncCookiesFromStore()
        try requireNetworking()
        guard status["ok"] as? Bool == true else {
            throw SignerError.bootstrapping((status["error"] as? String) ?? "页面初始化失败")
        }
        if forceReset || reloadPage {
            let revision = refresh.didRefresh()
            onRefresh?(revision)
        }
    }

    private func restorePersistedCookiesToStoreIfNeeded() async throws {
        guard let dataStore else { throw SignerError.serviceNotRunning }
        let storeCookies = try await Self.readCookies(from: dataStore)
        var live = StoredSession()
        live.cookies = storeCookies.map(AuthCookieRecord.init(httpCookie:))
        guard !live.hasSAPISID, session.hasSAPISID else { return }
        try await Self.updateCookieStore(session.cookies.compactMap { $0.toHTTPCookie() }, in: dataStore)
    }

    private func applyJSStatus(_ dict: [String: Any]) {
        if let href = dict["href"] as? String { currentURLString = href }
        if let ready = dict["signerReady"] as? Bool { isSignerReady = ready }
        applySignMetadata(dict)
        if let err = dict["lastError"] as? String, !err.isEmpty {
            lastStatusMessage = err
        } else if isSignerReady {
            lastStatusMessage = "页面会话已就绪"
        }
    }

    private func commitMetadata(_ updated: StoredSession) {
        guard updated != session else { return }
        var committed = updated
        committed.updatedAt = Date()
        session = committed
        onSessionUpdated?(committed)
    }

    private func applySignMetadata(_ dict: [String: Any]) {
        var updated = session
        if let apiKey = dict["apiKey"] as? String, !apiKey.isEmpty { updated.apiKey = apiKey }
        updated.updatePageIdentity(index: dict["authuser"] as? String, email: dict["email"] as? String)
        if let headers = dict["templateHeaders"] as? [String: Any] {
            updated.applyPageTemplate(headers)
        }
        if updated != session {
            updated.waaMetadata = nil
            commitMetadata(updated)
        }
    }
}

extension AccountSignerInstance: WKNavigationDelegate, WKScriptMessageHandler {
    func webView(_ webView: WKWebView, didStartProvisionalNavigation navigation: WKNavigation!) {
        guard isNetworkingEnabled, let navigation else { return }
        trackNavigation(navigation)
    }

    func webView(_ webView: WKWebView, didCommit navigation: WKNavigation!) {
        guard isNetworkingEnabled, currentNavigation === navigation else { return }
        didCommitCurrentNavigation = webView.url?.host == "aistudio.google.com"
    }

    func webView(_ webView: WKWebView, didFinish navigation: WKNavigation!) {
        guard isNetworkingEnabled, !needsPageReload, currentNavigation === navigation, let navigationCompletion else { return }
        self.navigationCompletion = nil
        navigationCompletion.resolve(.success(()))
        nextNavigationCompletion?.resolve(.success(()))
        if signerMode == .fullPage {
            currentURLString = webView.url?.absoluteString ?? ""
        }
        // The queued work uses the current page, including a redirect started by bootstrap itself.
        guard signerMode == .fullPage, !isBootstrapping, navigationTask == nil else { return }
        navigationTask = workQueue.submit { [weak self] in
            guard let self else { return }
            defer { if !Task.isCancelled { self.navigationTask = nil } }
            guard self.isNetworkingEnabled, !self.needsPageReload else { return }
            await self.syncCookiesFromStore()
            try self.requireNetworking()
            if !self.needsPageReload, let webView = self.webView, !webView.isLoading, !self.isSignerReady, self.session.hasSAPISID,
               webView.url?.host == "aistudio.google.com", webView.url?.path.contains("/prompts") == true {
                try await self.preparePage(forceReset: false, reloadPage: false)
            }
        }
    }

    func webView(_ webView: WKWebView, didFailProvisionalNavigation navigation: WKNavigation!, withError error: Error) {
        failNavigation(navigation, error: error)
    }

    func webView(_ webView: WKWebView, didFail navigation: WKNavigation!, withError error: Error) {
        failNavigation(navigation, error: error)
    }

    private func failNavigation(_ navigation: WKNavigation?, error: Error) {
        guard isNetworkingEnabled, currentNavigation === navigation, navigationCompletion != nil else { return }
        let failure = error as NSError
        guard failure.domain != NSURLErrorDomain || failure.code != NSURLErrorCancelled else { return }
        invalidatePage(with: SignerError.navigationFailed(error.localizedDescription))
        logger.warn("Session", "[\(accountID.uuidString.prefix(6))] \(lastStatusMessage)")
    }

    func webViewWebContentProcessDidTerminate(_ webView: WKWebView) {
        guard isNetworkingEnabled else { return }
        let shortID = String(accountID.uuidString.prefix(6))
        let hadActiveWork = hasPendingWork || navigationCompletion != nil || !pageCalls.isEmpty
        cancelNavigationWork()
        currentNavigation = nil
        waaShellLoaded = false
        waaScriptDigest = nil
        waaExpiresAt = nil
        invalidatePage(with: SignerError.webContentTerminated)
        if hadActiveWork {
            logger.warn("Session", "[\(shortID)] 网页进程在执行期间退出，等待自动重建")
        } else {
            logger.info("Session", "[\(shortID)] 网页子进程已空闲回收（下次调用自动唤醒）")
        }
    }

    nonisolated func userContentController(_ userContentController: WKUserContentController, didReceive message: WKScriptMessage) {
        MainActor.assumeIsolated {
            guard self.isNetworkingEnabled, !self.needsPageReload, self.didCommitCurrentNavigation,
                  message.name == PlaygroundHookScript.scriptMessageHandlerName,
                  let dict = message.body as? [String: Any] else {
                return
            }
            self.applyJSStatus(dict)
            if let type = dict["type"] as? String, type == "signerReady" {
                self.logger.info("Session", "[\(self.accountID.uuidString.prefix(6))] 页面会话已就绪")
            }
        }
    }
}

@MainActor
final class WebViewSignerPool: ObservableObject {
    @Published private(set) var poolState: AccountPoolState
    @Published private(set) var isAccountStorageUnavailable: Bool
    @Published private(set) var activeHostWebViews: [(id: UUID, hosts: SignerWebViewHosts)] = []

    var accounts: [AccountProfile] { poolState.accounts }
    var regionPauseMessage: String? { poolState.regionPauseMessage }
    private(set) var isNetworkingEnabled = false
    var isUpstreamNetworkingAllowed: Bool { isNetworkingEnabled && regionPauseMessage == nil }
    var onRegionPauseTriggered: ((String) -> Void)?
    var onAccountSessionInvalidated: ((UUID?) -> Void)?

    private let store = SessionStore.shared
    private let poolWriter: AccountPoolWriter
    private let logger = DiagnosticLogger.shared
    private var config: ProxyConfig
    private var instances: [UUID: AccountSignerInstance] = [:]
    private var signerStatusObservers: [UUID: AnyCancellable] = [:]
    private let liveSigners = NSHashTable<AccountSignerInstance>.weakObjects()
    private var lruOrder: [UUID] = []
    private var signingPins: [ObjectIdentifier: Int] = [:]
    private var signingWaiters: [UUID: AsyncStream<Void>.Continuation] = [:]
    private var roundRobinCursor: Int
    private var cooldownExpiry: Date?
    private var cooldownTask: Task<Void, Never>?
    private var refreshRevisions: [UUID: UUID] = [:]
    @Published private var credentialEdits: [UUID: UUID] = [:]
    var editingAccountIDs: AnyPublisher<Set<UUID>, Never> {
        $credentialEdits.map { Set($0.keys) }.eraseToAnyPublisher()
    }
    private var committingEdits: Set<UUID> = []
    private var deferredEditEnds: Set<UUID> = []
    private var websiteDeletesInProgress: Set<UUID> = []
    private var cookieWriteQueues: [UUID: SignerWorkQueue] = [:]

    private static let waaBridgeMaxActiveWebViews = 6

    private var webViewLimit: Int {
        switch config.signerMode {
        case .waaBridge:
            return Self.waaBridgeMaxActiveWebViews
        case .fullPage:
            return min(ProxyConfig.activeWebViewRange.upperBound, max(ProxyConfig.activeWebViewRange.lowerBound, config.maxActiveWebViews))
        }
    }

    init(config: ProxyConfig) {
        self.config = config
        self.poolWriter = AccountPoolWriter(
            write: { try await SessionStore.shared.saveAccountPoolAndWait($0) },
            enqueue: { SessionStore.shared.saveAccountPool($0) }
        )
        let savedPool = store.loadAccountPool()
        var loaded = savedPool ?? AccountPoolState()
        let now = Date()
        for i in loaded.accounts.indices {
            loaded.accounts[i].pruneExpiredCooldowns(now: now)
        }
        self.poolState = loaded
        self.isAccountStorageUnavailable = savedPool == nil
        self.roundRobinCursor = max(0, store.loadRoundRobinCursor())
        scheduleCooldownExpiration()
        retryWebsiteDeletes()
    }

    @discardableResult
    func recoverAccountStorageIfNeeded(recoverCorruptData: Bool = false) -> Bool {
        guard isAccountStorageUnavailable else {
            retryWebsiteDeletes()
            return true
        }
        guard var loaded = store.loadAccountPool(recoverCorruptData: recoverCorruptData) else { return false }
        let now = Date()
        for index in loaded.accounts.indices {
            loaded.accounts[index].pruneExpiredCooldowns(now: now)
        }
        roundRobinCursor = max(0, store.loadRoundRobinCursor())
        poolState = loaded
        isAccountStorageUnavailable = false
        scheduleCooldownExpiration()
        retryWebsiteDeletes()
        if isUpstreamNetworkingAllowed { warmFirstAccount() }
        logger.info("Session", "已恢复读取保存的账号。")
        return true
    }

    func setNetworkingEnabled(_ enabled: Bool) {
        guard enabled != isNetworkingEnabled else { return }
        if enabled { recoverAccountStorageIfNeeded() }
        isNetworkingEnabled = enabled
        if enabled {
            warmFirstAccount()
        } else {
            for signer in liveSigners.allObjects {
                signer.disableNetworking()
            }
            instances.removeAll()
            signerStatusObservers.removeAll()
            lruOrder.removeAll()
            refreshRevisions.removeAll()
            wakeSigningWaiters()
        }
        rebuildHostWebViews()
    }

    private func warmFirstAccount() {
        guard isUpstreamNetworkingAllowed else { return }
        let enabledAccounts = accounts.filter { $0.isEnabled && !isEditingCredentials(for: $0.id) }
        if let first = enabledAccounts.first(where: \.hasUsableLogin)
            ?? enabledAccounts.first(where: { $0.loginRequired != true }) {
            _ = signer(for: first.id)
        }
    }

    func updateConfig(_ newConfig: ProxyConfig) {
        let oldLimit = webViewLimit
        let oldMode = config.signerMode
        let removeDaily = config.retryPolicy.dailyCooldown && !newConfig.retryPolicy.dailyCooldown
        self.config = newConfig
        if removeDaily {
            let now = Date()
            var accounts = poolState.accounts
            for index in accounts.indices {
                accounts[index].cooldowns = accounts[index].cooldowns.filter { !$0.value.daily }
                accounts[index].cooldownClearedAt = now
            }
            poolState.accounts = accounts
            scheduleCooldownExpiration()
            persistPool()
        }
        if oldMode != newConfig.signerMode {
            logger.info("Session", "签名模式已切换为：\(newConfig.signerMode.displayName)")
            let detached = Array(instances.values)
            instances.removeAll()
            signerStatusObservers.removeAll()
            lruOrder.removeAll()
            refreshRevisions.removeAll()
            for inst in detached where signingPins[ObjectIdentifier(inst)] == nil {
                inst.disableNetworking()
            }
            rebuildHostWebViews()
            wakeSigningWaiters()
            if isUpstreamNetworkingAllowed { warmFirstAccount() }
        } else if oldLimit != webViewLimit {
            trimLRUIfNeeded()
        }
    }

    func profile(for id: UUID) -> AccountProfile? {
        poolState.accounts.first { $0.id == id }
    }

    func dataStore(for id: UUID) -> WKWebsiteDataStore {
        WKWebsiteDataStore(forIdentifier: profile(for: id)?.websiteIdentifier ?? id)
    }

    func isEditingCredentials(for id: UUID) -> Bool {
        credentialEdits[id] != nil
    }

    func matchesSession(for id: UUID, revision: UUID?, authUserIndex: String? = nil) -> Bool {
        guard !isEditingCredentials(for: id), let account = profile(for: id) else { return false }
        return account.modelCatalogRevision == revision && (authUserIndex == nil || account.session.authUserIndex == authUserIndex)
    }

    private func cookieWriteQueue(for id: UUID) -> SignerWorkQueue {
        if let queue = cookieWriteQueues[id] { return queue }
        let queue = SignerWorkQueue()
        cookieWriteQueues[id] = queue
        return queue
    }

    func ingestSetCookieHeaders(
        _ headers: [String: String], for id: UUID, revision: UUID?, url: URL, authUserIndex: String? = nil,
        allowWhenStopped: Bool = false
    ) async {
        guard (allowWhenStopped || isNetworkingEnabled), matchesSession(for: id, revision: revision, authUserIndex: authUserIndex),
              headers.keys.contains(where: { $0.caseInsensitiveCompare("Set-Cookie") == .orderedSame }) else { return }
        let parsed = HTTPCookie.cookies(withResponseHeaderFields: headers, for: url)
            .filter { StoredSession.isGoogleCookieDomain($0.domain) }
        guard !parsed.isEmpty else { return }

        do {
            try await cookieWriteQueue(for: id).run { [self] in
                let isCurrent = {
                    (allowWhenStopped || self.isNetworkingEnabled)
                        && self.matchesSession(for: id, revision: revision, authUserIndex: authUserIndex)
                }
                guard !Task.isCancelled, isCurrent(),
                      let idx = poolState.accounts.firstIndex(where: { $0.id == id }) else { return }
                // Merge response Set-Cookie directly into the authoritative session cookies rather than
                // reading back from a cold/unattached WKWebsiteDataStore(forIdentifier:), which on iOS
                // may have dropped login cookies like SAPISID before any WKWebView attaches.
                guard let update = poolState.accounts[idx].session.mergingResponseCookies(parsed) else { return }
                let source = LoginCookies.responseSource(url, applied: update.applied)
                if let signer = instances[id] {
                    signer.applyCookies(update.merged, source: source)
                } else if poolState.accounts[idx].session.cookies != update.merged {
                    let before = poolState.accounts[idx].session
                    poolState.accounts[idx].session.cookies = update.merged
                    poolState.accounts[idx].session.updatedAt = Date()
                    LoginCookies.change(source, accountID: id, from: before, to: poolState.accounts[idx].session)
                    persistPool()
                }
                let dataStore = dataStore(for: id)
                try await AccountSignerInstance.updateCookieStore(update.applied, in: dataStore, isCurrent: isCurrent)
            }
        } catch is CancellationError {
            return
        } catch {
            logger.warn("Session", error.localizedDescription)
        }
    }

    func signer(for id: UUID, pin: Bool = false) -> AccountSignerInstance {
        if let existing = instances[id] {
            if pin { signingPins[ObjectIdentifier(existing), default: 0] += 1 }
            touchLRU(id)
            if isUpstreamNetworkingAllowed && !isEditingCredentials(for: id) {
                existing.enableNetworking()
            }
            return existing
        }
        let profile = poolState.accounts.first(where: { $0.id == id })
            ?? AccountProfile(id: id, label: "账号", isEnabled: true)

        let inst = AccountSignerInstance(profile: profile, signerMode: config.signerMode, refreshRevision: refreshRevisions[id])
        inst.onSessionUpdated = { [weak self, weak inst] newSession in
            guard let self, let inst, self.instances[id] === inst, !self.isEditingCredentials(for: id) else { return }
            self.updateSession(for: id, session: newSession)
        }
        inst.onRefresh = { [weak self, weak inst] revision in
            if let self, let inst, self.instances[id] === inst {
                self.refreshRevisions[id] = revision
            }
        }
        inst.onRegionPaused = { [weak self, weak inst] message in
            guard let self, let inst, self.instances[id] === inst else { return }
            self.pauseUpstreamForRegion(message: message)
        }
        inst.onVerificationRequired = { [weak self, weak inst] message in
            guard let self, let inst, self.instances[id] === inst, !self.isEditingCredentials(for: id),
                  let current = self.profile(for: id) else { return }
            self.markVerificationRequired(for: id, revision: current.modelCatalogRevision, message: message)
        }
        inst.onIdle = { [weak self] in self?.trimLRUIfNeeded() }
        inst.isRawCaptureEnabled = { [weak self] in self?.config.rawCaptureEnabled ?? false }
        inst.resolveAccountLabel = { [weak self] in self?.profile(for: id)?.label ?? profile.label }
        instances[id] = inst
        signerStatusObservers[id] = inst.objectWillChange.sink { [weak self, weak inst] _ in
            guard let self, let inst, self.instances[id] === inst else { return }
            self.objectWillChange.send()
        }
        if pin { signingPins[ObjectIdentifier(inst), default: 0] += 1 }
        liveSigners.add(inst)
        if isUpstreamNetworkingAllowed && !isEditingCredentials(for: id) {
            inst.enableNetworking()
        }
        touchLRU(id)
        trimLRUIfNeeded()
        return inst
    }

    func acquireSigningPage(for id: UUID) async throws -> AccountSignerInstance {
        while isNetworkingEnabled {
            try Task.checkCancellation()
            if let message = regionPauseMessage {
                throw AccountSignerInstance.SignerError.regionUnsupported(message)
            }
            guard profile(for: id) != nil, !isEditingCredentials(for: id) else {
                throw AccountSignerInstance.SignerError.notLoggedIn
            }
            if instances[id] != nil || instances.count < webViewLimit || instances.values.contains(where: canEvict) {
                return signer(for: id, pin: true)
            }

            await waitForSigningStateChange()
        }
        throw AccountSignerInstance.SignerError.serviceNotRunning
    }

    func releaseSigningPage(_ signer: AccountSignerInstance) {
        let id = ObjectIdentifier(signer)
        if let count = signingPins[id], count > 1 {
            signingPins[id] = count - 1
        } else {
            signingPins.removeValue(forKey: id)
            if instances[signer.accountID] !== signer {
                signer.disableNetworking()
            }
        }
        trimLRUIfNeeded()
    }

    func isInstanceReady(_ id: UUID) -> Bool {
        instances[id]?.isSignerReady ?? false
    }

    func isInstanceBootstrapping(_ id: UUID) -> Bool {
        instances[id]?.isBootstrapping ?? false
    }

    func statusMessage(for id: UUID) -> String {
        if isNetworkingEnabled, let inst = instances[id] {
            return inst.lastStatusMessage
        }
        if let p = profile(for: id) {
            return p.session.hasSAPISID ? "已登录（空闲）" : "未登录"
        }
        return "未登录"
    }

    // MARK: - Pool Management

    @discardableResult
    func addAccount(label: String, session: StoredSession) async throws -> AccountProfile {
        guard recoverAccountStorageIfNeeded(recoverCorruptData: true) else {
            throw SessionStore.AccountStorageError.unavailable
        }
        let id = UUID()
        let nextIndex = poolState.accounts.count + 1
        let cleanLabel = DiagnosticRedaction.looksLikeCookie(label) ? "" : DiagnosticRedaction.sanitizeAccountLabel(label)
        let effectiveLabel = cleanLabel.isEmpty ? "账号 \(nextIndex)" : cleanLabel
        let profile = AccountProfile(
            id: id,
            label: effectiveLabel,
            isEnabled: true,
            session: session
        )
        // A fresh store is initialized from the committed snapshot on first use.
        try await commitPool { $0.accounts.append(profile) }
        logger.info("Pool", "已添加账号：\(profile.label)")
        return profile
    }

    func addAccount(label: String, importedCookies rawInput: String, authUserIndex: UInt?) async throws -> AccountProfile {
        var session = StoredSession()
        session.cookies = try CookieImport.parse(rawInput)
        session.authUserIndex = authUserIndex.map { String($0) } ?? "0"
        session.updatedAt = Date()
        guard session.hasSAPISID else {
            throw CookieImport.ImportError.missingSAPISID
        }
        let account = try await addAccount(label: label, session: session)
        LoginCookies.log("手动导入", accountID: account.id, session: session)
        return account
    }

    func deleteAccount(id: UUID) async throws {
        guard profile(for: id) != nil else { return }
        let edit = try await beginCredentialEdit(for: id, clearPage: false)
        defer { endCredentialEdit(for: id, edit: edit) }
        let signerIDs = autoreleasepool {
            liveSigners.allObjects.filter { $0.accountID == id }.map { ObjectIdentifier($0) }
        }
        // Credential editing blocks new signing leases while existing leases are draining.
        while signerIDs.contains(where: { signingPins[$0] != nil }) {
            try Task.checkCancellation()
            await waitForSigningStateChange()
        }
        try await commitPool { $0.removeAccount(id: id) }
        discardAccountPages(id)
        if poolState.accounts.isEmpty {
            roundRobinCursor = 0
            store.saveRoundRobinCursor(0)
        }
        scheduleCooldownExpiration()
        retryWebsiteDeletes()
        logger.info("Pool", "已移除账号")
    }

    private func discardAccountPages(_ id: UUID) {
        autoreleasepool {
            for signer in liveSigners.allObjects where signer.accountID == id {
                signer.discardPage()
            }
            instances.removeValue(forKey: id)
            signerStatusObservers.removeValue(forKey: id)
        }
        lruOrder.removeAll { $0 == id }
        refreshRevisions.removeValue(forKey: id)
        cookieWriteQueues.removeValue(forKey: id)
        onAccountSessionInvalidated?(id)
        wakeSigningWaiters()
        rebuildHostWebViews()
    }

    private func retryWebsiteDeletes() {
        guard !isAccountStorageUnavailable, !poolState.pendingWebsiteDeletes.isEmpty else { return }
        for id in poolState.unusedWebsiteStores where websiteDeletesInProgress.insert(id).inserted {
            Task { [weak self] in
                await Task.yield()
                guard let self else { return }
                defer { self.websiteDeletesInProgress.remove(id) }
                guard self.poolState.unusedWebsiteStores.contains(id) else { return }
                do {
                    try await WKWebsiteDataStore.remove(forIdentifier: id)
                    self.poolState.pendingWebsiteDeletes.remove(id)
                    self.persistPool()
                } catch {
                    self.logger.warn("Session", "网页数据清理失败，将在下次启动或回到前台时重试。")
                }
            }
        }
    }

    func renameAccount(id: UUID, label: String) async throws {
        guard !DiagnosticRedaction.looksLikeCookie(label) else { return }
        let trimmed = DiagnosticRedaction.sanitizeAccountLabel(label)
        guard !trimmed.isEmpty else { return }
        try await commitPool { state in
            guard let idx = state.accounts.firstIndex(where: { $0.id == id }) else { return }
            state.accounts[idx].label = trimmed
        }
    }

    func setAccountEnabled(id: UUID, enabled: Bool) {
        guard let idx = poolState.accounts.firstIndex(where: { $0.id == id }) else { return }
        poolState.accounts[idx].isEnabled = enabled
        if !enabled { onAccountSessionInvalidated?(id) }
        persistPool()
    }

    func moveAccountToTop(id: UUID) {
        guard let idx = poolState.accounts.firstIndex(where: { $0.id == id }), idx > 0 else { return }
        moveAccounts(from: IndexSet(integer: idx), to: 0)
    }

    func moveAccounts(from indices: IndexSet, to destination: Int) {
        var state = poolState
        guard state.moveAccounts(from: indices, to: destination) else { return }
        poolState = state
        roundRobinCursor = 0
        store.saveRoundRobinCursor(0)
        persistPool()
    }

    func importManualCookies(for id: UUID, rawInput: String, authUserIndex: UInt? = nil) async throws {
        let parsed = try CookieImport.parse(rawInput)
        let edit = try await beginCredentialEdit(for: id)
        defer { endCredentialEdit(for: id, edit: edit) }
        try Task.checkCancellation()
        guard let profile = profile(for: id), credentialEdits[id] == edit else { throw CancellationError() }
        var session = profile.session
        session.replaceLoginCookies(parsed, authUserIndex: authUserIndex)
        try await commitCredentialSession(session, for: id, edit: edit)
        LoginCookies.log("手动导入", accountID: id, session: session)
    }

    func beginCredentialEdit(for id: UUID, clearPage: Bool = true) async throws -> UUID {
        guard !isEditingCredentials(for: id), profile(for: id) != nil else {
            throw AccountSignerInstance.SignerError.bootstrapping("该账号暂时无法更新登录。")
        }
        let edit = UUID()
        credentialEdits[id] = edit
        onAccountSessionInvalidated?(id)
        for signer in liveSigners.allObjects where signer.accountID == id {
            signer.disableNetworking(clearPage: clearPage)
        }
        do {
            // Finish any cookie write already sent to WebKit before changing the login.
            try await cookieWriteQueue(for: id).run { try Task.checkCancellation() }
            let signers = autoreleasepool { liveSigners.allObjects.filter { $0.accountID == id } }
            for signer in signers {
                try await signer.drainPendingWork()
            }
            guard credentialEdits[id] == edit else { throw CancellationError() }
            return edit
        } catch {
            endCredentialEdit(for: id, edit: edit)
            throw error
        }
    }

    func endCredentialEdit(for id: UUID, edit: UUID) {
        guard credentialEdits[id] == edit else { return }
        if committingEdits.contains(edit) {
            deferredEditEnds.insert(edit)
            return
        }
        credentialEdits.removeValue(forKey: id)
        if isUpstreamNetworkingAllowed { instances[id]?.enableNetworking() }
        trimLRUIfNeeded()
    }

    func finishInteractiveLogin(for id: UUID, edit: UUID, draft: StoredSession, authUserIndex: UInt?) async throws -> Bool {
        guard !Task.isCancelled, credentialEdits[id] == edit, draft.hasSAPISID,
              let profile = profile(for: id) else {
            return false
        }
        var session = profile.session
        session.replaceLoginCookies(draft.cookies, authUserIndex: authUserIndex, email: draft.email)
        try await commitCredentialSession(session, for: id, edit: edit)
        LoginCookies.log("网页登录保存", accountID: id, session: session)
        endCredentialEdit(for: id, edit: edit)
        return true
    }

    func clearAccountSession(for id: UUID) async throws {
        let edit = try await beginCredentialEdit(for: id)
        defer { endCredentialEdit(for: id, edit: edit) }
        try await commitCredentialSession(StoredSession(), for: id, edit: edit)
    }

    private func commitCredentialSession(_ session: StoredSession, for id: UUID, edit: UUID) async throws {
        guard credentialEdits[id] == edit, committingEdits.insert(edit).inserted else { throw CancellationError() }
        defer {
            committingEdits.remove(edit)
            if deferredEditEnds.remove(edit) != nil { endCredentialEdit(for: id, edit: edit) }
        }
        let revision = UUID()
        let website = UUID()
        let now = Date()
        // The current WebKit store remains untouched until the new session and
        // old store's pending deletion have been committed in one snapshot.
        try await commitPool {
            $0.replaceSession(for: id, with: session, revision: revision, store: website, at: now)
        }
        discardAccountPages(id)
        scheduleCooldownExpiration()
        retryWebsiteDeletes()
    }

    func clearCooldowns(for id: UUID) {
        guard let idx = poolState.accounts.firstIndex(where: { $0.id == id }) else { return }
        poolState.accounts[idx].cooldowns.removeAll()
        poolState.accounts[idx].cooldownClearedAt = Date()
        scheduleCooldownExpiration()
        persistPool()
    }

    func markLoginRequired(for id: UUID, revision: UUID?) {
        guard matchesSession(for: id, revision: revision),
              let idx = poolState.accounts.firstIndex(where: { $0.id == id }),
              poolState.accounts[idx].loginRequired != true else { return }
        poolState.accounts[idx].loginRequired = true
        persistPool()
        logger.warn("Pool", "[\(poolState.accounts[idx].label)] 认证失败，请重新登录 Google 账号。")
    }

    func clearLoginRequired(for id: UUID) {
        guard let idx = poolState.accounts.firstIndex(where: { $0.id == id }),
              poolState.accounts[idx].loginRequired == true else { return }
        poolState.accounts[idx].loginRequired = nil
        persistPool()
    }

    func markVerificationRequired(for id: UUID, revision: UUID?, message: String) {
        guard matchesSession(for: id, revision: revision), let idx = poolState.accounts.firstIndex(where: { $0.id == id }),
              poolState.accounts[idx].verificationRequiredMessage != message else { return }
        poolState.accounts[idx].verificationRequiredMessage = message
        persistPool()
        logger.warn("Pool", "[\(poolState.accounts[idx].label)] 需要验证 Google 账号")
    }

    func clearVerificationRequired(for id: UUID) {
        guard let idx = poolState.accounts.firstIndex(where: { $0.id == id }),
              poolState.accounts[idx].verificationRequiredMessage != nil else { return }
        poolState.accounts[idx].verificationRequiredMessage = nil
        persistPool()
    }

    func pauseUpstreamForRegion(message: String, notifyClient: Bool = true) {
        let wasPaused = poolState.regionPauseMessage != nil
        poolState.regionPauseMessage = message
        persistPool()
        if !wasPaused {
            logger.warn("Pool", "当前出口地区不受支持，已暂停上游调用")
        }
        let reason = AccountSignerInstance.SignerError.regionUnsupported(message)
        for signer in liveSigners.allObjects {
            signer.disableNetworking(reason: reason)
        }
        instances.removeAll()
        signerStatusObservers.removeAll()
        lruOrder.removeAll()
        refreshRevisions.removeAll()
        wakeSigningWaiters()
        rebuildHostWebViews()
        onAccountSessionInvalidated?(nil)
        if notifyClient {
            onRegionPauseTriggered?(message)
        }
    }

    func resumeUpstreamAfterRegionPause() {
        guard poolState.regionPauseMessage != nil else { return }
        poolState.regionPauseMessage = nil
        persistPool()
        logger.info("Pool", "已恢复上游调用")
        if isNetworkingEnabled {
            warmFirstAccount()
            rebuildHostWebViews()
        }
    }

    func updateTier(for id: UUID, tier: AccountTier) {
        guard tier != .unknown, let idx = poolState.accounts.firstIndex(where: { $0.id == id }) else { return }
        if poolState.accounts[idx].session.accountTier != tier {
            poolState.accounts[idx].session.accountTier = tier
            instances[id]?.updateTier(tier)
            persistPool()
        }
    }

    // MARK: - Scheduling, Routing & Cooldowns

    func setAccountsForTesting(_ accounts: [AccountProfile]) {
        poolState.accounts = accounts
    }

    enum CandidateSelection {
        case ready([AccountProfile])
        case allInCooldown(retryAfterSeconds: Int)
        case allRequireVerification(message: String)
        case tierNotSatisfied(requiredTier: AccountTier, requiresPaidPlan: Bool)
        case noLoggedInAccounts
    }

    func selectCandidates(
        for upstreamModel: String, catalogAccountIDs: Set<UUID> = [],
        onSkip: ((String, String) -> Void)? = nil
    ) -> CandidateSelection {
        let spec = PlaygroundModelSpec(
            displayModel: upstreamModel,
            upstreamModel: upstreamModel,
            thinkingLevel: nil,
            catalogAccountIDs: catalogAccountIDs,
            minimumTier: PlaygroundModelCatalog.builtInMinimumTier(for: upstreamModel),
            requiresPaidPlan: PlaygroundModelCatalog.builtInRequiresPaidPlan(for: upstreamModel)
        )
        return selectCandidates(for: spec, onSkip: onSkip)
    }

    func selectCandidates(
        for spec: PlaygroundModelSpec,
        onSkip: ((String, String) -> Void)? = nil
    ) -> CandidateSelection {
        let now = Date()
        if let cooldownExpiry, cooldownExpiry <= now { pruneExpiredCooldowns(now: now) }
        let upstreamModel = spec.upstreamModel

        let enabledLoggedIn = poolState.accounts.filter { account in
            guard account.isEnabled else { return false }
            let reason: String
            if !account.hasUsableLogin {
                guard account.loginRequired == true else { return false }
                reason = "需重新登录"
            } else if isEditingCredentials(for: account.id) {
                reason = "正在更新登录"
            } else {
                return true
            }
            onSkip?(account.label, reason)
            return false
        }
        guard !enabledLoggedIn.isEmpty else {
            return .noLoggedInAccounts
        }

        let tierEligible = enabledLoggedIn.filter { account in
            guard spec.allows(account) else {
                onSkip?(account.label, spec.requiredTierDisplayLabel(for: account.id) ?? "账号等级不满足要求")
                return false
            }
            return true
        }
        guard !tierEligible.isEmpty else {
            let rejectedPolicies = enabledLoggedIn.map { spec.policy(for: $0.id) }
            let requiredTier = spec.minimumTier ?? rejectedPolicies.compactMap(\.minimumTier).first ?? .pro
            let requiresPaidPlan = spec.requiresPaidPlan || rejectedPolicies.contains(where: \.requiresPaidPlan)
            return .tierNotSatisfied(
                requiredTier: requiredTier,
                requiresPaidPlan: requiresPaidPlan
            )
        }

        let verified = tierEligible.filter { account in
            guard account.verificationRequiredMessage != nil else { return true }
            onSkip?(account.label, "需要验证")
            return false
        }
        if verified.isEmpty, let message = tierEligible.first?.verificationRequiredMessage {
            return .allRequireVerification(message: message)
        }

        let healthy = verified.filter { account in
            guard let cooldown = account.activeCooldown(for: upstreamModel, now: now) else { return true }
            if let onSkip {
                onSkip(account.label, "\(upstreamModel) 冷却至 \(cooldown.until.formatted())")
            }
            return false
        }
        guard !healthy.isEmpty else {
            let earliest = verified
                .compactMap { $0.activeCooldown(for: upstreamModel, now: now)?.until }
                .min() ?? now.addingTimeInterval(30)
            let secs = max(1, Int(ceil(earliest.timeIntervalSince(now))))
            return .allInCooldown(retryAfterSeconds: secs)
        }

        var listed: [AccountProfile] = [], unknown: [AccountProfile] = [], unlisted: [AccountProfile] = []
        for account in healthy {
            if spec.catalogAccountIDs.contains(account.id) { listed.append(account) }
            else if spec.knownCatalogIDs.contains(account.id) { unlisted.append(account) }
            else { unknown.append(account) }
        }
        let groups = [listed, unknown, unlisted].filter { !$0.isEmpty }
        let basePool = groups[0]
        let fallback = groups.dropFirst().flatMap { $0 }

        switch config.routingStrategy {
        case .fillFirst:
            return .ready(basePool + fallback)
        case .roundRobin:
            guard basePool.count > 1 else { return .ready(basePool + fallback) }
            let start = roundRobinCursor % basePool.count
            roundRobinCursor = (start + 1) % basePool.count
            store.saveRoundRobinCursor(roundRobinCursor)
            let rotated = Array(basePool[start...]) + Array(basePool[..<start])
            return .ready(rotated + fallback)
        }
    }

    @discardableResult
    func markCooldown(accountID: UUID, revision: UUID?, scopeKey: String, until: Date, reason: String) -> Bool {
        guard matchesSession(for: accountID, revision: revision), let idx = poolState.accounts.firstIndex(where: { $0.id == accountID }) else { return false }
        guard config.retryPolicy.dailyCooldown || !CooldownEntry(until: until, reason: reason).daily else { return false }
        if let existing = poolState.accounts[idx].cooldowns[scopeKey], existing.until >= until { return false }
        poolState.accounts[idx].cooldowns[scopeKey] = CooldownEntry(until: until, reason: reason)
        scheduleCooldownExpiration()
        persistPool()
        let duration = max(0, until.timeIntervalSinceNow)
        logger.warn("Pool", "[\(poolState.accounts[idx].label)] 进入冷却 \(Int(duration))s (\(scopeKey)): \(reason)")
        return true
    }

    func recordOutcome(accountID: UUID, revision: UUID?, success: Bool) {
        guard matchesSession(for: accountID, revision: revision), let idx = poolState.accounts.firstIndex(where: { $0.id == accountID }) else { return }
        poolState.accounts[idx].lastUsedAt = Date()
        if success {
            poolState.accounts[idx].successCount += 1
        } else {
            poolState.accounts[idx].failureCount += 1
        }
    }

    var primaryActiveTier: AccountTier {
        let tiers = poolState.accounts
            .filter { $0.isEnabled && $0.hasUsableLogin }
            .map { $0.session.accountTier }
        if tiers.contains(.ultra) { return .ultra }
        if tiers.contains(.ultraTrial) { return .ultraTrial }
        if tiers.contains(.pro) { return .pro }
        if tiers.contains(.proTrial) { return .proTrial }
        if tiers.contains(.free) { return .free }
        return .unknown
    }

    func secondaryAccountStatus(for account: AccountProfile, isReady: Bool, isBootstrapping: Bool) -> String? {
        guard account.isEnabled, account.hasUsableLogin, account.verificationRequiredMessage == nil,
              account.activeCooldown(for: "") == nil else {
            return nil
        }
        if isBootstrapping {
            let msg = statusMessage(for: account.id)
            if msg == "未登录" || msg == "已登录（空闲）" { return nil }
            return msg
        }
        if isReady {
            return config.signerMode == .waaBridge ? "WAA 桥接活跃" : "网页会话活跃"
        }
        return "空闲"
    }

    var hasAnyLoggedInAccount: Bool {
        poolState.accounts.contains { $0.isEnabled && $0.hasUsableLogin }
    }

    var enabledHealthyCount: Int {
        let now = Date()
        return poolState.accounts.filter { $0.isAccountAvailable(now: now) }.count
    }

    // MARK: - Private

    func pruneExpiredCooldowns(now: Date = Date()) {
        var accounts = poolState.accounts
        var changed = false
        for index in accounts.indices {
            let count = accounts[index].cooldowns.count
            accounts[index].pruneExpiredCooldowns(now: now)
            changed = changed || accounts[index].cooldowns.count != count
        }
        if changed {
            poolState.accounts = accounts
            persistPool()
        }
        scheduleCooldownExpiration()
    }

    private func scheduleCooldownExpiration() {
        let next = poolState.accounts.lazy.flatMap { $0.cooldowns.values }.map(\.until).min()
        guard next != cooldownExpiry else { return }
        cooldownTask?.cancel()
        cooldownTask = nil
        cooldownExpiry = next
        guard let next else { return }
        cooldownTask = Task { [weak self] in
            do {
                while Date() < next {
                    try await Task.sleep(for: .seconds(max(0, next.timeIntervalSinceNow) + 0.05))
                }
            } catch { return }
            guard let self, !Task.isCancelled, cooldownExpiry == next else { return }
            cooldownExpiry = nil
            cooldownTask = nil
            pruneExpiredCooldowns()
        }
    }

    private func updateSession(for id: UUID, session: StoredSession) {
        guard let idx = poolState.accounts.firstIndex(where: { $0.id == id }) else { return }
        if !isEditingCredentials(for: id), session.invalidatesCredentialRevision(comparedTo: poolState.accounts[idx].session) {
            poolState.accounts[idx].modelCatalogRevision = UUID()
            instances[id]?.loginRevision = poolState.accounts[idx].modelCatalogRevision
        }
        poolState.accounts[idx].session = session
        persistPool()
    }

    private func persistPool() {
        guard !isAccountStorageUnavailable else { return }
        poolWriter.save(poolState)
    }

    private func commitPool(_ change: @escaping AccountPoolWriter.Change) async throws {
        guard !isAccountStorageUnavailable else { throw SessionStore.AccountStorageError.unavailable }
        try await poolWriter.commit(read: { self.poolState }, publish: { self.poolState = $0 }, change: change)
    }

    private func touchLRU(_ id: UUID) {
        lruOrder.removeAll { $0 == id }
        lruOrder.append(id)
    }

    private func trimLRUIfNeeded() {
        while instances.count > webViewLimit,
              let index = lruOrder.firstIndex(where: { id in
                  instances[id].map(canEvict) ?? false
              }) {
            let oldest = lruOrder.remove(at: index)
            instances.removeValue(forKey: oldest)?.disableNetworking()
            signerStatusObservers.removeValue(forKey: oldest)
        }
        rebuildHostWebViews()
        wakeSigningWaiters()
    }

    private func canEvict(_ signer: AccountSignerInstance) -> Bool {
        signingPins[ObjectIdentifier(signer)] == nil && !signer.hasPendingWork && !isEditingCredentials(for: signer.accountID)
    }

    private func waitForSigningStateChange() async {
        let token = UUID()
        let (stream, continuation) = AsyncStream<Void>.makeStream()
        signingWaiters[token] = continuation
        for await _ in stream { break }
        signingWaiters.removeValue(forKey: token)?.finish()
    }

    private func wakeSigningWaiters() {
        let waiters = signingWaiters.values
        signingWaiters.removeAll()
        for waiter in waiters { waiter.finish() }
    }

    private func rebuildHostWebViews() {
        let hosts: [(id: UUID, hosts: SignerWebViewHosts)] = isNetworkingEnabled ? accounts.compactMap { account in
            instances[account.id].map { (account.id, $0.webViewHosts) }
        } : []
        if !hosts.elementsEqual(activeHostWebViews, by: { $0.id == $1.id && $0.hosts === $1.hosts }) {
            activeHostWebViews = hosts
        }
    }
}

private final class WeakScriptHandler: NSObject, WKScriptMessageHandler {
    weak var delegate: WKScriptMessageHandler?
    init(delegate: WKScriptMessageHandler) { self.delegate = delegate }
    func userContentController(_ userContentController: WKUserContentController, didReceive message: WKScriptMessage) {
        delegate?.userContentController(userContentController, didReceive: message)
    }
}
