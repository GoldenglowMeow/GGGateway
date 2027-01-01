import Combine
import Foundation
import UIKit

private final class TunnelRuntimeSnapshot: @unchecked Sendable {
    private let lock = NSLock()
    private var port: UInt16?
    private var apiKeys: [LocalAccessKey] = []

    func update(port: UInt16?, apiKeys: [LocalAccessKey]) {
        lock.withLock {
            self.port = port
            self.apiKeys = apiKeys
        }
    }

    func currentPort() -> UInt16? {
        lock.withLock { port }
    }

    func currentAPIKeys() -> [LocalAccessKey] {
        lock.withLock { apiKeys }
    }
}

@MainActor
final class AppContainer: ObservableObject {
    @Published private var activeConfig: ProxyConfig
    @Published var configSaveFailed = false

    // SwiftUI bindings and explicit Apply buttons use the same commit point.
    // No observer should see a proposed setting before the store accepts it.
    var config: ProxyConfig {
        get { activeConfig }
        set { updateConfig { $0 = newValue } }
    }

    @discardableResult
    func updateConfig(_ change: (inout ProxyConfig) -> Void) -> Bool {
        var next = activeConfig
        change(&next)
        guard next != activeConfig else { return true }
        guard ProxyConfigStore.shared.save(next) else {
            configSaveFailed = true
            return false
        }
        applySavedConfig(next)
        return true
    }

    private func applySavedConfig(_ next: ProxyConfig) {
        activeConfig = next
        pool.updateConfig(next)
        upstream.updateConfig(next)
        server.updateConfig(next, restartIfRunning: true)
        updateLogStoragePolicies(next)
        keepAlive.sync(mode: next.keepAliveMode, enabled: next.keepAliveEnabled && (server.isRunning || server.isStarting))
        syncTunnelRuntime()
    }

    @Published private(set) var cloudflareTunnelToken: String = ""

    let store = SessionStore.shared
    let quotaStore = ModelQuotaStore()
    let updateChecker = AppUpdateChecker()
    let logger = DiagnosticLogger.shared
    let rawCaptures = RawTrafficStore.shared
    let invocations: InvocationStore
    let pool: WebViewSignerPool
    let upstream: MakerSuiteClient
    let server: LocalHTTPServer
    let tunnel: CloudflareTunnelClient
    let keepAlive: BackgroundKeepAlive

    private let tunnelSnapshot = TunnelRuntimeSnapshot()
    private var activeTunnelToken: String?
    private var activeTunnelConnections: Int = 0

    enum LocationKeepAliveAction {
        case selectMode
        case enable
        case reauthorize
    }

    enum LocationAlert {
        case disclosure(LocationKeepAliveAction)
        case privacyHelp
        case permission(servicesDisabled: Bool)

        var title: String {
            switch self {
            case .disclosure, .privacyHelp: return "定位隐私说明"
            case .permission: return "需要定位权限"
            }
        }
    }

    @Published var locationAlert: LocationAlert?
    @Published private var locationAuthorizationAction: LocationKeepAliveAction?
    private var locationAuthorizationTask: Task<Void, Never>?
    private var cancellables = Set<AnyCancellable>()

    init(initialConfig: ProxyConfig) {
        var initialConfig = initialConfig
        let savedTunnelToken = SessionStore.shared.loadCloudflareTunnelToken()
        let cleanedTunnelToken = CloudflareTunnelToken.extractRawToken(from: savedTunnelToken) ?? ""
        let hasValidTunnelToken = !cleanedTunnelToken.isEmpty && (try? CloudflareTunnelToken.parse(cleanedTunnelToken)) != nil
        let hasValidAPIKey = !LocalAPIKey.normalized(initialConfig.localAPIKey).isEmpty
        var saveFailed = false
        if initialConfig.cloudflareTunnelEnabled && (!hasValidTunnelToken || !hasValidAPIKey) {
            var disabled = initialConfig
            disabled.cloudflareTunnelEnabled = false
            if ProxyConfigStore.shared.save(disabled) {
                initialConfig = disabled
            } else {
                saveFailed = true
            }
        }
        let backgroundKeepAlive = BackgroundKeepAlive()

        self.activeConfig = initialConfig
        self.cloudflareTunnelToken = cleanedTunnelToken
        let signerPool = WebViewSignerPool(config: initialConfig)
        let upstreamClient = MakerSuiteClient(pool: signerPool, config: initialConfig)
        let recordDirectory = FileManager.default.urls(for: .applicationSupportDirectory, in: .userDomainMask).first?
            .appendingPathComponent("GGGateway", isDirectory: true)
            .appendingPathComponent("Invocations", isDirectory: true)
        let invocations = InvocationStore(
            directory: recordDirectory,
            retain: initialConfig.retainInvocationHistory,
            maxStorageMB: initialConfig.invocationMaxStorageMB,
            retentionDays: initialConfig.invocationRetentionDays
        )
        let httpServer = LocalHTTPServer(config: initialConfig, pool: signerPool, upstream: upstreamClient, invocations: invocations)
        let snapshot = self.tunnelSnapshot
        snapshot.update(port: nil, apiKeys: initialConfig.accessKeys)
        let tunnelClient = CloudflareTunnelClient(
            localPortProvider: { snapshot.currentPort() },
            apiKeysProvider: { snapshot.currentAPIKeys() },
            tunnelOriginToken: httpServer.tunnelOriginToken
        )

        self.invocations = invocations
        self.pool = signerPool
        self.upstream = upstreamClient
        self.server = httpServer
        self.tunnel = tunnelClient
        self.keepAlive = backgroundKeepAlive
        self.configSaveFailed = saveFailed

        updateLogStoragePolicies(initialConfig)
        Task(priority: .utility) { await WAAInterpreterCache.shared.pruneDisk() }
        if let legacyFailureFile = FileManager.default.urls(for: .cachesDirectory, in: .userDomainMask).first?
            .appendingPathComponent("GGGateway/last_auth_failure_diag.json") {
            try? FileManager.default.removeItem(at: legacyFailureFile)
        }

        backgroundKeepAlive.location.onAuthorizationResolved = { [weak self] granted in
            self?.finishLocationAuthorization(granted: granted)
        }

        Publishers.CombineLatest(httpServer.$isStarting, httpServer.$isRunning)
            .map { starting, running in starting || running }
            .removeDuplicates()
            .sink { [weak self] serviceActive in
                guard let self else { return }
                self.keepAlive.sync(mode: self.config.keepAliveMode, enabled: serviceActive && self.config.keepAliveEnabled)
            }
            .store(in: &cancellables)
        Publishers.CombineLatest(httpServer.$isRunning, httpServer.$boundPort)
            .removeDuplicates { $0.0 == $1.0 && $0.1 == $1.1 }
            .sink { [weak self] running, port in
                self?.syncTunnelRuntime(serverRunning: running, boundPort: port)
            }
            .store(in: &cancellables)
        httpServer.$isRunning.removeDuplicates().dropFirst().sink { [weak self] _ in
            self?.objectWillChange.send()
        }.store(in: &cancellables)
        NotificationCenter.default.publisher(for: UIApplication.protectedDataDidBecomeAvailableNotification)
            .receive(on: DispatchQueue.main)
            .sink { [weak self] _ in self?.pool.recoverAccountStorageIfNeeded() }
            .store(in: &cancellables)

        logger.info("App", "GG Gateway 本地服务已初始化")
    }

    func setKeepAliveEnabledByUser(_ enabled: Bool) {
        if enabled && config.keepAliveMode == .location {
            guard !config.keepAliveEnabled else { return }
            beginLocationKeepAliveChange(.enable)
            return
        }

        cancelLocationKeepAliveChange()
        if config.keepAliveEnabled != enabled {
            config.keepAliveEnabled = enabled
        }
    }

    func setKeepAliveModeByUser(_ mode: KeepAliveMode) {
        guard mode != config.keepAliveMode else { return }
        if mode == .location {
            beginLocationKeepAliveChange(.selectMode)
            return
        }

        cancelLocationKeepAliveChange()
        config.keepAliveMode = mode
    }

    func acceptLocationDisclosure(_ action: LocationKeepAliveAction) {
        guard locationAuthorizationAction == nil else { return }

        guard updateConfig({ $0.hasAcceptedLocationKeepAliveDisclosure = true }) else { return }
        requestLocationAuthorization(for: action, afterDisclosure: true)
    }

    var canShowLocationPrivacyHelp: Bool { locationAlert == nil && locationAuthorizationAction == nil }

    func showLocationPrivacyHelp() {
        guard canShowLocationPrivacyHelp else { return }
        locationAlert = .privacyHelp
    }

    func requestLocationKeepAliveAuthorization() {
        beginLocationKeepAliveChange(.reauthorize)
    }

    private func beginLocationKeepAliveChange(_ action: LocationKeepAliveAction) {
        guard locationAlert == nil, locationAuthorizationAction == nil else { return }
        if config.hasAcceptedLocationKeepAliveDisclosure {
            requestLocationAuthorization(for: action)
        } else {
            locationAlert = .disclosure(action)
        }
    }

    private func requestLocationAuthorization(for action: LocationKeepAliveAction, afterDisclosure: Bool = false) {
        locationAuthorizationAction = action
        if afterDisclosure {
            // Leave time for the disclosure alert to dismiss before presenting a permission prompt.
            locationAuthorizationTask = Task { [weak self] in
                do { try await Task.sleep(for: .milliseconds(400)) }
                catch { return }
                guard let self, !Task.isCancelled else { return }
                locationAuthorizationTask = nil
                keepAlive.location.requestAuthorization()
            }
        } else {
            keepAlive.location.requestAuthorization()
        }
    }

    private func finishLocationAuthorization(granted: Bool) {
        let action = locationAuthorizationAction
        locationAuthorizationAction = nil
        guard let action else { return }
        if granted {
            switch action {
            case .selectMode: config.keepAliveMode = .location
            case .enable: config.keepAliveEnabled = true
            case .reauthorize:
                keepAlive.sync(mode: config.keepAliveMode, enabled: config.keepAliveEnabled && (server.isRunning || server.isStarting))
            }
        } else if keepAlive.location.needsSystemSettingsUpgrade {
            locationAlert = .permission(servicesDisabled: keepAlive.location.locationServicesDisabled)
        }
    }

    private func cancelLocationKeepAliveChange() {
        if locationAlert != nil {
            locationAlert = nil
        }
        locationAuthorizationTask?.cancel()
        locationAuthorizationTask = nil
        if locationAuthorizationAction != nil {
            locationAuthorizationAction = nil
            keepAlive.location.cancelAuthorizationRequest()
        }
    }

    func toggleService() {
        if server.isRunning || server.isStarting {
            // The server state subscription also stops the tunnel.
            server.stop()
            return
        }
        server.start()
    }

    enum TunnelTokenStorageError: LocalizedError {
        case saveFailed
        case clearFailed
        case settingsFailed

        var errorDescription: String? {
            switch self {
            case .saveFailed: return "无法保存 Tunnel Token，请检查系统钥匙串或设备存储空间。"
            case .clearFailed: return "无法清除 Tunnel Token，请重试。"
            case .settingsFailed: return "无法保存隧道设置，未清除 Tunnel Token。请重试。"
            }
        }
    }

    var hasValidCloudflareTunnelToken: Bool {
        !cloudflareTunnelToken.isEmpty && (try? CloudflareTunnelToken.parse(cloudflareTunnelToken)) != nil
    }

    func saveCloudflareTunnelToken(_ rawInput: String) throws {
        let trimmed = rawInput.trimmingCharacters(in: .whitespacesAndNewlines)
        if trimmed.isEmpty {
            var disabled = config
            disabled.cloudflareTunnelEnabled = false
            let wasEnabled = config.cloudflareTunnelEnabled
            // Never remove credentials while a rejected setting still says to use them.
            if wasEnabled && !ProxyConfigStore.shared.save(disabled) {
                throw TunnelTokenStorageError.settingsFailed
            }
            guard store.saveCloudflareTunnelToken("") else {
                if wasEnabled && !ProxyConfigStore.shared.save(config) {
                    applySavedConfig(disabled)
                }
                throw TunnelTokenStorageError.clearFailed
            }
            cloudflareTunnelToken = ""
            if wasEnabled {
                applySavedConfig(disabled)
            } else {
                syncTunnelRuntime()
            }
            return
        }
        let parsed = try CloudflareTunnelToken.parse(trimmed)
        guard store.saveCloudflareTunnelToken(parsed.rawToken) else {
            throw TunnelTokenStorageError.saveFailed
        }
        cloudflareTunnelToken = parsed.rawToken
        syncTunnelRuntime()
    }

    func retryCloudflareTunnel() {
        guard server.isRunning, config.cloudflareTunnelEnabled, hasValidCloudflareTunnelToken else { return }
        let apiKey = LocalAPIKey.normalized(config.localAPIKey)
        guard !apiKey.isEmpty else { return }
        let desiredConnections = min(
            ProxyConfig.cloudflareTunnelConnectionsRange.upperBound,
            max(ProxyConfig.cloudflareTunnelConnectionsRange.lowerBound, config.cloudflareTunnelConnections)
        )
        tunnelSnapshot.update(port: server.boundPort, apiKeys: config.accessKeys)
        activeTunnelToken = cloudflareTunnelToken
        activeTunnelConnections = desiredConnections
        do {
            try tunnel.start(rawToken: cloudflareTunnelToken, connectionCount: desiredConnections)
        } catch {
            logger.warn("Tunnel", "重启 Cloudflare 隧道失败：\(error.localizedDescription)")
        }
    }

    private func syncTunnelRuntime(serverRunning: Bool? = nil, boundPort: UInt16? = nil) {
        let isRunning = serverRunning ?? server.isRunning
        let port = boundPort ?? server.boundPort
        let apiKey = LocalAPIKey.normalized(config.localAPIKey)
        tunnelSnapshot.update(port: isRunning ? port : nil, apiKeys: config.accessKeys)

        let desiredToken: String? = (isRunning && config.cloudflareTunnelEnabled && !apiKey.isEmpty && hasValidCloudflareTunnelToken)
            ? cloudflareTunnelToken
            : nil
        let desiredConnections = desiredToken == nil
            ? 0
            : min(
                ProxyConfig.cloudflareTunnelConnectionsRange.upperBound,
                max(ProxyConfig.cloudflareTunnelConnectionsRange.lowerBound, config.cloudflareTunnelConnections)
            )
        guard desiredToken != activeTunnelToken || desiredConnections != activeTunnelConnections else { return }
        activeTunnelToken = desiredToken
        activeTunnelConnections = desiredConnections
        if let token = desiredToken {
            do {
                try tunnel.start(rawToken: token, connectionCount: desiredConnections)
            } catch {
                logger.warn("Tunnel", "启动 Cloudflare 隧道失败：\(error.localizedDescription)")
            }
        } else {
            tunnel.requestStop()
        }
    }

    func handleDidBecomeActive() {
        server.refreshLANAddress()
        pool.recoverAccountStorageIfNeeded()
        pool.pruneExpiredCooldowns()
        logger.pruneExpired()
        rawCaptures.pruneExpired()
        invocations.refresh()
        keepAlive.handleDidBecomeActive()
        Task { await updateChecker.check() }
    }

    func handleDidEnterBackground() {
        logger.archive.flush()
        invocations.refresh()
    }

    private func updateLogStoragePolicies(_ config: ProxyConfig) {
        invocations.updatePolicy(
            retain: config.retainInvocationHistory,
            maxStorageMB: config.invocationMaxStorageMB,
            retentionDays: config.invocationRetentionDays
        )
        logger.updatePolicy(
            isEnabled: config.retainRuntimeLogs,
            maxStorageMB: config.runtimeLogMaxStorageMB,
            retentionDays: config.runtimeLogRetentionDays
        )
        rawCaptures.updatePolicy(
            maxStorageMB: config.rawCaptureMaxStorageMB,
            retentionHours: config.rawCaptureRetentionHours
        )
    }

    func refreshAccount(id accountID: UUID, reloadPage: Bool = true) async {
        guard server.isRunning, pool.regionPauseMessage == nil, pool.profile(for: accountID) != nil, !pool.isEditingCredentials(for: accountID) else { return }
        do {
            let signer = pool.signer(for: accountID)
            try await signer.bootstrapSigner(forceReset: reloadPage, reloadPage: reloadPage)
            await server.refreshModelCatalog(for: accountID)
        } catch {
            let name = pool.profile(for: accountID)?.label ?? "账号"
            logger.error("Session", "[\(name)] 刷新会话失败：\(error.localizedDescription)")
        }
    }

    func refreshAfterCredentialUpdate(id accountID: UUID) {
        guard pool.regionPauseMessage == nil, pool.profile(for: accountID) != nil else { return }
        if server.isRunning {
            Task { await refreshAccount(id: accountID, reloadPage: false) }
        } else {
            Task { _ = await upstream.fetchBenefitTier(for: accountID, allowWhenStopped: true) }
        }
    }
}
