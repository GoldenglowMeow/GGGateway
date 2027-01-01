import Combine
import Foundation
import Network
import Security

@MainActor
final class LocalHTTPServer: ObservableObject {
    let replay = ResponseReplay()
    private let receiveSlots = ReceiveSlots()
    @Published private(set) var receiving: [String: UUID] = [:]
    private var receiveTimers: [UUID: Task<Void, Never>] = [:]

    func stopReceiving(_ id: String) {
        guard let connectionID = receiving[id], let active = connections[connectionID] else { return }
        active.task.cancel()
        active.watch.stopUpstream()
        active.connection.cancel()
    }

    private func startedReceiving(_ id: String, connectionID: UUID) {
        guard connections[connectionID] != nil, let trace = invocationTraces[id] else { return }
        receiving[id] = connectionID
        if !config.rawCaptureEnabled || !config.keepReceiving { stopReceiving(id) }
        trace.add(.other, "客户端断开，继续接收响应")
        receiveTimers[connectionID] = Task { [weak self] in
            do { try await Task.sleep(for: .seconds(600)) } catch { return }
            self?.stopReceiving(id)
        }
    }

    @Published private(set) var isRunning = false
    @Published private(set) var isStarting = false
    @Published private(set) var boundPort: UInt16 = 18080
    @Published private(set) var lanAddress: String?
    @Published private(set) var mdnsState: LANNameState = .stopped
    private lazy var namePublisher = LANNamePublisher { [weak self] state in
        if self?.mdnsState != state { self?.mdnsState = state }
    }
    @Published private(set) var lastError: String?
    @Published private(set) var liveInvocations: [RequestRecord] = []
    @Published private(set) var startedAt: Date?
    var activeRequestCount: Int { invocationTraces.count }

    let invocations: InvocationStore
    private var invocationTraces: [String: InvocationTrace] = [:]

    private var ipv4Listener: NWListener?
    private var ipv6Listener: NWListener?
    private var pathMonitor: NWPathMonitor?
    private var listenerID: UUID?
    private var connections: [UUID: (connection: NWConnection, task: Task<Void, Never>, watch: ClientDisconnectWatch)] = [:]
    private let queue = DispatchQueue(label: "com.gggateway.app.localhttp", qos: .userInitiated)
    private let logger = DiagnosticLogger.shared
    private var config: ProxyConfig
    private let upstream: MakerSuiteClient
    private let pool: WebViewSignerPool
    private var catalogObserver: AnyCancellable?
    private var catalogTask: Task<Void, Never>?
    private var requestedCatalogs: Set<CatalogAccount> = []
    private var pendingCatalogs: Set<CatalogAccount> = []
    @Published private var cachedCatalogs: [UUID: CachedCatalog] = [:]
    private static let modelCacheKey = "GGGateway.accountModelCatalogs"

    nonisolated static let tunnelOriginHeader = "x-gg-tunnel-origin"
    nonisolated let tunnelOriginToken: String
    private nonisolated let sseKeepaliveInterval: Duration
    private nonisolated let ssePreHeaderKeepalive: Duration

    private struct CatalogAccount: Hashable, Sendable {
        let id: UUID
        let revision: UUID?
        let authUserIndex: String

        init(_ account: AccountProfile) {
            id = account.id
            revision = account.modelCatalogRevision
            authUserIndex = account.session.authUserIndex
        }
    }

    private struct CachedCatalog: Codable {
        let revision: UUID?
        let authUserIndex: String?
        let models: [PlaygroundCatalogModel]

        func matches(_ account: CatalogAccount) -> Bool {
            revision == account.revision && (authUserIndex ?? "0") == account.authUserIndex
        }
    }

    init(
        config: ProxyConfig,
        pool: WebViewSignerPool,
        upstream: MakerSuiteClient,
        invocations: InvocationStore,
        sseKeepaliveInterval: Duration = .seconds(25),
        ssePreHeaderKeepalive: Duration = .seconds(100)
    ) {
        var tokenBytes = [UInt8](repeating: 0, count: 32)
        _ = SecRandomCopyBytes(kSecRandomDefault, tokenBytes.count, &tokenBytes)
        self.tunnelOriginToken = tokenBytes.map { String(format: "%02x", $0) }.joined()
        self.sseKeepaliveInterval = sseKeepaliveInterval
        self.ssePreHeaderKeepalive = ssePreHeaderKeepalive
        self.invocations = invocations
        self.config = config
        self.pool = pool
        self.upstream = upstream
        self.boundPort = config.port
        if let data = UserDefaults.standard.data(forKey: Self.modelCacheKey) {
            cachedCatalogs = (try? JSONDecoder().decode([UUID: CachedCatalog].self, from: data)) ?? [:]
        }
        catalogObserver = pool.$poolState.combineLatest(pool.editingAccountIDs)
            .map { state, editing in
                guard state.regionPauseMessage == nil else { return Set<CatalogAccount>() }
                return Set(state.accounts.filter { $0.canLoadCatalog && !editing.contains($0.id) }.map(CatalogAccount.init))
            }
            .removeDuplicates()
            .receive(on: DispatchQueue.main)
            .sink { [weak self] current in
                self?.requestedCatalogs.formIntersection(current)
                self?.scheduleCatalogRefresh()
            }
        syncLANAddressMonitor()
    }

    func refreshLANAddress() {
        let link = config.allowLANAccess ? LocalBrowserAccess.preferredLANLink() : nil
        lanAddress = link?.ip
        let publish = isRunning && effectiveAllowLANAccess && config.mdnsEnabled
        namePublisher.sync(label: publish ? config.lanHostLabel : nil, link: link)
    }

    private func syncLANAddressMonitor() {
        refreshLANAddress()
        guard config.allowLANAccess else {
            pathMonitor?.cancel()
            pathMonitor = nil
            return
        }
        guard pathMonitor == nil else { return }
        let monitor = NWPathMonitor()
        monitor.pathUpdateHandler = { [weak self] _ in
            Task { @MainActor in
                self?.refreshLANAddress()
            }
        }
        monitor.start(queue: queue)
        pathMonitor = monitor
    }

    func updateConfig(_ newConfig: ProxyConfig, restartIfRunning: Bool = true) {
        let oldEffectiveLAN = effectiveAllowLANAccess
        let newEffectiveLAN = newConfig.allowLANAccess && !LocalAPIKey.normalized(newConfig.localAPIKey).isEmpty
        let needsRestart = newConfig.port != config.port
            || newConfig.bindIPv6Loopback != config.bindIPv6Loopback
            || newEffectiveLAN != oldEffectiveLAN
        self.config = newConfig
        replay.update(running: isRunning, keys: newConfig.accessKeys)
        if !newConfig.keepReceiving || !newConfig.rawCaptureEnabled {
            for id in receiving.keys { stopReceiving(id) }
        }
        syncLANAddressMonitor()
        if !isRunning, !isStarting, boundPort != newConfig.port {
            boundPort = newConfig.port
        }
        if restartIfRunning && (isRunning || isStarting) && needsRestart {
            start()
        }
    }

    func start() {
        stop()
        lastError = nil
        refreshLANAddress()
        let portValue = config.port
        guard let nwPort = NWEndpoint.Port(rawValue: portValue) else {
            lastError = "无效端口号: \(portValue)"
            return
        }

        let effectiveAllowLAN = effectiveAllowLANAccess
        let bindLabel = effectiveAllowLAN ? "0.0.0.0" : "127.0.0.1"
        let id = UUID()
        do {
            let params4 = NWParameters.tcp
            params4.allowLocalEndpointReuse = true
            params4.requiredLocalEndpoint = NWEndpoint.hostPort(
                host: .ipv4(effectiveAllowLAN ? .any : .loopback),
                port: nwPort
            )

            let listener4 = try NWListener(using: params4)
            listenerID = id
            listener4.stateUpdateHandler = { [weak self] state in
                Task { @MainActor in
                    guard let self, self.listenerID == id else { return }
                    switch state {
                    case .ready:
                        self.boundPort = portValue
                        self.lastError = nil
                        self.pool.setNetworkingEnabled(true)
                        if self.pool.regionPauseMessage == nil {
                            self.logger.info("Models", "正在加载账号模型目录")
                        } else {
                            self.logger.warn("Models", "当前处于地区暂停状态，暂不预热账号或加载模型目录")
                        }
                        self.scheduleCatalogRefresh()
                    case .failed(let err):
                        self.stop()
                        self.lastError = "监听 \(bindLabel):\(portValue) 失败：\(err.localizedDescription)"
                        self.logger.error("HTTP", self.lastError ?? "监听失败")
                    case .cancelled:
                        self.stop()
                    default:
                        break
                    }
                }
            }
            listener4.newConnectionHandler = { [weak self] connection in
                Task { @MainActor in
                    guard let self else {
                        connection.cancel()
                        return
                    }
                    self.accept(connection, listenerID: id, port: portValue)
                }
            }
            self.ipv4Listener = listener4
            isStarting = true
            listener4.start(queue: queue)
        } catch {
            lastError = "无法启动 \(bindLabel):\(portValue)：\(error.localizedDescription)"
            logger.error("HTTP", lastError ?? "")
            return
        }

        if config.bindIPv6Loopback {
            do {
                let params6 = NWParameters.tcp
                params6.allowLocalEndpointReuse = true
                params6.requiredLocalEndpoint = NWEndpoint.hostPort(host: .ipv6(.loopback), port: nwPort)
                let listener6 = try NWListener(using: params6)
                listener6.stateUpdateHandler = { [weak self] state in
                    if case .failed(let err) = state {
                        self?.logger.warn("HTTP", "IPv6 [::1]:\(portValue) 伴随监听失败（不影响 127.0.0.1）：\(err.localizedDescription)")
                    }
                }
                listener6.newConnectionHandler = { [weak self] connection in
                    Task { @MainActor in
                    guard let self else {
                        connection.cancel()
                        return
                    }
                    self.accept(connection, listenerID: id, port: portValue)
                }
                }
                listener6.start(queue: queue)
                self.ipv6Listener = listener6
            } catch {
                logger.warn("HTTP", "IPv6 [::1] 监听未开启：\(error.localizedDescription)")
            }
        }
    }

    func stop() {
        let hadListener = listenerID != nil
        listenerID = nil
        namePublisher.stop()
        isRunning = false
        replay.update(running: false, keys: [])
        receiveTimers.values.forEach { $0.cancel() }
        receiveTimers.removeAll()
        receiving.removeAll()
        isStarting = false
        for connection in connections.values {
            connection.task.cancel()
            connection.connection.cancel()
        }
        connections.removeAll()
        catalogTask?.cancel()
        catalogTask = nil
        pendingCatalogs.removeAll()
        requestedCatalogs.removeAll()
        upstream.cancelActiveCallsForServiceStop()
        pool.setNetworkingEnabled(false)
        ipv4Listener?.cancel()
        ipv4Listener = nil
        ipv6Listener?.cancel()
        ipv6Listener = nil
        startedAt = nil
        if boundPort != config.port { boundPort = config.port }
        if hadListener {
            logger.info("HTTP", "本地 HTTP 服务已停止")
        }
    }

    // MARK: - Model Catalog

    private var catalogAccounts: [AccountProfile] {
        pool.accounts.filter {
            $0.canLoadCatalog && !pool.isEditingCredentials(for: $0.id)
        }
    }

    var modelCatalog: (entries: [PlaygroundCatalogEntry], usesDefaults: Bool) {
        guard isRunning else { return ([], false) }
        let entries = discoveredModels()
        if !entries.isEmpty { return (entries, false) }
        return (defaultCatalogEntries(for: catalogAccounts), true)
    }

    var quotaCatalogSnapshot: (entries: [PlaygroundCatalogEntry], usesDefaults: Bool, accountModels: [UUID: [PlaygroundCatalogModel]]) {
        var accountModels: [UUID: [PlaygroundCatalogModel]] = [:]
        for account in pool.accounts where account.session.hasSAPISID {
            guard let cache = cachedCatalogs[account.id], cache.matches(CatalogAccount(account)) else { continue }
            accountModels[account.id] = cache.models.filter { !PlaygroundModelCatalog.isExcludedAlias($0.upstreamModel) }
        }
        let entries = discoveredModels()
        if !entries.isEmpty { return (entries, false, accountModels) }
        return (defaultCatalogEntries(for: catalogAccounts), true, accountModels)
    }

    private func defaultCatalogEntries(for accounts: [AccountProfile]) -> [PlaygroundCatalogEntry] {
        PlaygroundModelCatalog.baseModels.compactMap { base in
            PlaygroundModelCatalog.resolve(base.displayModel).map { spec in
                let modes: Set<Int>
                let requiresPaidPlan: Bool
                if accounts.isEmpty {
                    modes = []
                    requiresPaidPlan = false
                } else {
                    switch spec.upstreamModel {
                    case "gemini-4-neon":
                        modes = [3]
                        requiresPaidPlan = true
                    case "gemini-3.1-pro-preview":
                        modes = [3]
                        requiresPaidPlan = false
                    case "gemini-4-carbon":
                        modes = [4]
                        requiresPaidPlan = true
                    default:
                        modes = []
                        requiresPaidPlan = false
                    }
                }
                let model = PlaygroundCatalogModel(
                    upstreamModel: spec.upstreamModel, displayName: base.title, inputTokenLimit: base.inputLimit,
                    outputTokenLimit: spec.defaultOutputTokenLimit, continuedOutputTokenLimit: spec.continuedOutputTokenLimit,
                    accessModes: modes, thinkingLevels: spec.supportedThinkingLevels, requiresPaidPlan: requiresPaidPlan
                )
                var entry = PlaygroundCatalogEntry(model: model)
                for account in accounts {
                    entry.add(model, accountID: account.id, tier: account.session.accountTier)
                }
                return entry
            }
        }
    }

    func refreshModelCatalog(for id: UUID) async {
        guard let account = pool.profile(for: id), account.session.hasSAPISID, !pool.isEditingCredentials(for: id) else { return }
        if !account.isEnabled || account.loginRequired == true {
            _ = await upstream.fetchBenefitTier(for: id, confirmingLogin: account.loginRequired == true)
            guard let current = pool.profile(for: id), current.isEnabled, current.hasUsableLogin else { return }
        }
        requestedCatalogs.remove(CatalogAccount(account))
        scheduleCatalogRefresh()
        await catalogTask?.value
    }

    private func enqueueCatalogAccounts() {
        let current = pool.regionPauseMessage == nil ? Set(catalogAccounts.map(CatalogAccount.init)) : []
        requestedCatalogs.formIntersection(current)
        pendingCatalogs.formIntersection(current)
        pendingCatalogs.formUnion(current.subtracting(requestedCatalogs))
        requestedCatalogs.formUnion(current)

        let currentAccounts = Dictionary(uniqueKeysWithValues: pool.accounts.map { ($0.id, CatalogAccount($0)) })
        let validCatalogs = cachedCatalogs.filter { id, cache in
            currentAccounts[id].map { cache.matches($0) } ?? false
        }
        if validCatalogs.count != cachedCatalogs.count {
            cachedCatalogs = validCatalogs
            saveModelCatalogCache()
        }
    }

    private func scheduleCatalogRefresh() {
        guard let id = listenerID, pool.isNetworkingEnabled else { return }
        enqueueCatalogAccounts()
        guard catalogTask == nil, isStarting || !pendingCatalogs.isEmpty else { return }
        catalogTask = Task { [weak self] in
            guard let self else { return }
            await self.loadModelCatalogs(listener: id)
        }
    }

    private func loadModelCatalogs(listener id: UUID) async {
        while listenerID == id && !Task.isCancelled {
            enqueueCatalogAccounts()
            let batch = catalogAccounts.filter { pendingCatalogs.contains(CatalogAccount($0)) }.prefix(2)
            if batch.isEmpty { break }
            pendingCatalogs.subtract(batch.map(CatalogAccount.init))
            await withTaskGroup(of: Void.self) { group in
                for account in batch {
                    group.addTask { [weak self] in
                        guard let self else { return }
                        await self.loadModelCatalog(for: account, listener: id)
                    }
                }
            }
        }
        guard listenerID == id, !Task.isCancelled else { return }
        catalogTask = nil
        if isStarting {
            let models = discoveredModels()
            if models.isEmpty {
                logger.warn("Models", "没有可用的账号模型目录，使用内置模型列表")
            } else {
                let availableCount = models.filter { $0.requiredTier == nil }.count
                logger.info("Models", "账号模型目录已就绪，共 \(models.count) 个模型，\(availableCount) 个满足账号等级要求")
            }
            startedAt = Date()
            isRunning = true
            replay.update(running: true, keys: config.accessKeys)
            isStarting = false
            refreshLANAddress()
            if effectiveAllowLANAccess {
                let lanHint = lanAddress.map { " · 局域网 http://\($0):\(boundPort)" } ?? "（已开启局域网访问）"
                logger.info("HTTP", "本地服务已启动：http://127.0.0.1:\(boundPort)\(lanHint)")
            } else {
                logger.info("HTTP", "本地服务已启动：http://127.0.0.1:\(boundPort)")
            }
        }
    }

    private func loadModelCatalog(for account: AccountProfile, listener id: UUID) async {
        let target = CatalogAccount(account)
        guard listenerID == id, !Task.isCancelled,
              let current = pool.profile(for: account.id), current.isEnabled, current.hasUsableLogin,
              CatalogAccount(current) == target else { return }
        _ = await upstream.fetchBenefitTier(for: account.id)
        do {
            let models = try await upstream.fetchModelCatalog(for: account)
            guard listenerID == id, !Task.isCancelled,
                  let current = pool.profile(for: account.id),
                  CatalogAccount(current) == target else { return }
            if models.isEmpty {
                logger.warn("Models", "[\(account.label)] ListModels 没有可接入的模型")
            } else {
                logger.info("Upstream", "[\(current.label)] 已载入 \(models.count) 个文本模型")
            }
            cachedCatalogs[account.id] = CachedCatalog(revision: target.revision, authUserIndex: target.authUserIndex, models: models)
            saveModelCatalogCache()
        } catch is CancellationError {
            return
        } catch {
            guard listenerID == id, !Task.isCancelled, pool.regionPauseMessage == nil else { return }
            logger.warn("Models", "[\(account.label)] 加载模型失败：\(error.localizedDescription)")
        }
    }

    private func saveModelCatalogCache() {
        if let data = try? JSONEncoder().encode(cachedCatalogs) {
            UserDefaults.standard.set(data, forKey: Self.modelCacheKey)
        }
    }

    private func discoveredModels() -> [PlaygroundCatalogEntry] {
        let directories = catalogAccounts.compactMap { account -> (AccountProfile, [PlaygroundCatalogModel])? in
            guard let cache = cachedCatalogs[account.id], cache.matches(CatalogAccount(account)) else { return nil }
            let models = cache.models.filter { !PlaygroundModelCatalog.isExcludedAlias($0.upstreamModel) }
            return models.isEmpty ? nil : (account, models)
        }
        return PlaygroundCatalogEntry.merged(directories)
    }

    private func resolveModel(_ name: String) -> PlaygroundModelSpec? {
        PlaygroundModelCatalog.resolve(name, discoveredEntries: discoveredModels())
    }

    // MARK: - Connection Lifecycle

    private func accept(_ connection: NWConnection, listenerID: UUID, port: UInt16) {
        guard self.listenerID == listenerID else {
            connection.cancel()
            return
        }
        let id = UUID()
        let watch = ClientDisconnectWatch(slots: receiveSlots)
        let handlerTask = Task { [weak self] in
            defer {
                connection.stateUpdateHandler = nil
                watch.finish()
                if let timer = self?.receiveTimers.removeValue(forKey: id) {
                    timer.cancel()
                    self?.receiving = self?.receiving.filter { $0.value != id } ?? [:]
                }
                connection.cancel()
                self?.connections.removeValue(forKey: id)
            }
            await self?.handleConnection(connection, port: port, listenerID: listenerID, id: id, watch: watch)
        }
        connections[id] = (connection, handlerTask, watch)
        connection.stateUpdateHandler = { state in
            switch state {
            case .cancelled, .failed:
                if watch.markPeerClosed(.connectionFailed) { handlerTask.cancel() }
            default: break
            }
        }
        connection.start(queue: queue)
    }

    private func handleConnection(_ connection: NWConnection, port: UInt16, listenerID: UUID,
                                  id: UUID, watch: ClientDisconnectWatch) async {
        let deadline = ContinuousClock.now + .seconds(30)
        var parser = HTTPWireParser { try await Self.receivePacket(connection, deadline: deadline) }
        var parsingKind = APIProtocolKind.openAI
        do {
            guard let head = try await parser.readHead() else { return }
            let effectivePath = GatewayRoutePath.canonical(head.path, compatible: config.compatibleRoutes)
            if GatewayRoutePath.usesBodyModel(effectivePath) {
                parsingKind = ClientAPIError.inferredProtocolKind(path: effectivePath)
            }
            let corsEnabled = try LocalBrowserAccess.allowsCORS(
                for: head, port: port, hasAPIKey: hasLocalAPIKey, allowLANAccess: effectiveAllowLANAccess,
                publishedHost: mdnsState.hostname
            )
            let headRequest = head.request(body: Data())
            if headRequest.method != "OPTIONS", !validateLocalAuth(headRequest) {
                await LocalBrowserAccess.$corsEnabled.withValue(corsEnabled) {
                    await sendJSON(
                        connection, status: 401,
                        value: ClientAPIError.response(kind: ClientAPIError.inferredProtocolKind(path: effectivePath), status: 401, message: "Invalid API key")
                    )
                }
                return
            }
            if parser.needsContinue(head) {
                try await sendBytes(connection, data: Data("HTTP/1.1 100 Continue\r\n\r\n".utf8))
            }
            let request = head.request(body: try await parser.readBody(head))
            try Task.checkCancellation()
            let isGeneration = request.method == "POST"
                && (GatewayRoutePath.usesBodyModel(effectivePath) || GatewayRoutePath.parseGeminiAction(effectivePath) != nil)
            let disconnectWatch = isGeneration ? watch : nil
            if isGeneration && config.rawCaptureEnabled && config.keepReceiving {
                watch.configure(requestBytes: request.body.count, storageMB: config.rawCaptureMaxStorageMB) { [weak self] requestID in
                    Task { @MainActor in self?.startedReceiving(requestID, connectionID: id) }
                }
            }
            Self.observePeerClosure(connection, watch: disconnectWatch)
            let routeCORS = try LocalBrowserAccess.allowsCORS(
                for: head, port: port, hasAPIKey: hasLocalAPIKey, allowLANAccess: effectiveAllowLANAccess,
                publishedHost: mdnsState.hostname
            )
            await ClientDisconnectWatch.$current.withValue(disconnectWatch) {
                await LocalBrowserAccess.$corsEnabled.withValue(routeCORS) {
                    await route(request, effectivePath: effectivePath, connection: connection, listenerID: listenerID)
                }
            }
        } catch let error as HTTPRequestError where !Task.isCancelled {
            let payload = ClientAPIError.response(kind: parsingKind, status: error.status, message: error.message)
            await sendJSON(connection, status: error.status, value: payload)
        } catch {
            connection.cancel()
        }
    }

    private nonisolated static func observePeerClosure(_ connection: NWConnection, watch: ClientDisconnectWatch?) {
        connection.receive(minimumIncompleteLength: 1, maximumLength: 4096) { _, _, isComplete, error in
            if error != nil {
                if watch?.markPeerClosed() ?? true {
                    connection.cancel()
                }
            } else if isComplete {
                if watch?.markPeerClosed() == true {
                    connection.cancel()
                }
            } else {
                Self.observePeerClosure(connection, watch: watch)
            }
        }
    }

    private nonisolated static func receivePacket(
        _ connection: NWConnection, deadline: ContinuousClock.Instant
    ) async throws -> Data? {
        let timeout = HTTPRequestError(status: 408, message: "Request read timed out")
        try Task.checkCancellation()
        guard ContinuousClock.now < deadline else { throw timeout }
        let reply = PendingCallback<Data?>()
        connection.receive(minimumIncompleteLength: 1, maximumLength: 65536) { data, _, isComplete, error in
            if let error {
                reply.resolve(.failure(error))
            } else if let data, !data.isEmpty {
                reply.resolve(.success(data))
            } else {
                reply.resolve(.success(isComplete ? nil : Data()))
            }
        }
        return try await reply.value(deadline: deadline, timeoutError: timeout)
    }

    // MARK: - Routing

    private var hasLocalAPIKey: Bool {
        !LocalAPIKey.normalized(config.localAPIKey).isEmpty
    }

    private var effectiveAllowLANAccess: Bool {
        config.allowLANAccess && hasLocalAPIKey
    }

    private func route(_ req: ParsedHTTPRequest, effectivePath: String, connection: NWConnection, listenerID: UUID) async {
        if req.method == "OPTIONS" {
            let allowPrivateNetwork = LocalBrowserAccess.allowsPrivateNetwork(for: req.headers)
            let extra = allowPrivateNetwork ? ["Access-Control-Allow-Private-Network: true"] : []
            await sendRaw(
                connection, status: 204, statusText: "No Content", contentType: "text/plain", body: Data(), extraHeaders: extra
            )
            return
        }

        let kind = ClientAPIError.inferredProtocolKind(path: effectivePath)
        guard let key = authenticatedKey(req) else {
            await rejectRequest(req, connection: connection, kind: kind, status: 401, message: "Invalid API key")
            return
        }

        var req = req
        req.apiKeyID = key.id
        req.apiKeyName = key.name
        req.apiKeyVersion = key.version ?? key.id

        if req.method == "GET" && (effectivePath == "/v1/models" || effectivePath == "/v1/models/") {
            await handleModelList(req, kind: .openAI, connection: connection)
            return
        }

        if req.method == "GET" && (effectivePath == "/v1beta/models" || effectivePath == "/v1beta/models/") {
            await handleModelList(req, kind: .gemini, connection: connection)
            return
        }

        guard isRunning else {
            await rejectRequest(req, connection: connection, kind: kind, status: 503, message: "本地服务正在启动，正在加载模型目录。")
            return
        }

        if req.method == "POST" && GatewayRoutePath.usesBodyModel(effectivePath) {
            await handleBodyGeneration(req, kind: kind, connection: connection, listenerID: listenerID)
            return
        }

        if req.method == "POST", let geminiTarget = GatewayRoutePath.parseGeminiAction(effectivePath) {
            let sse = req.query["alt"]?.lowercased() == "sse"
            await handleGeminiNative(
                req, modelName: geminiTarget.model, isStream: geminiTarget.isStream, sseFormat: sse,
                connection: connection, listenerID: listenerID
            )
            return
        }

        let errMsg = "Unsupported route: \(req.method) \(req.path)"
        await rejectRequest(req, connection: connection, kind: kind, status: 404, message: errMsg)
    }

    private func handleModelList(_ req: ParsedHTTPRequest, kind: APIProtocolKind, connection: NWConnection) async {
        let status: Int
        let payload: JSONValue
        if isRunning {
            let models = modelCatalog.entries.filter { $0.requiredTier == nil }.map(\.model)
            do {
                payload = try PlaygroundCatalogModel.listResponse(models, kind: kind, query: req.query, options: config.modelListing)
                status = 200
            } catch {
                status = 400
                payload = ClientAPIError.response(kind: kind, status: status, message: error.localizedDescription)
            }
        } else {
            status = 503
            let message = "本地服务正在启动，正在加载模型目录。"
            payload = ClientAPIError.response(kind: kind, status: status, message: message)
        }
        await sendJSON(connection, status: status, value: payload)
    }

    private nonisolated func rejectRequest(
        _ req: ParsedHTTPRequest, connection: NWConnection, kind: APIProtocolKind, status: Int, message: String,
        code: String? = nil, invocation: InvocationTrace? = nil
    ) async {
        let payload = ClientAPIError.response(kind: kind, status: status, message: message, code: code)
        await sendJSON(connection, status: status, value: payload)
        if kind != .debug {
            await saveControlCaptureIfNeeded(
                req: req, kind: kind, status: status, response: payload, errorMessage: message, invocation: invocation
            )
        }
    }

    private nonisolated func rejectInvocation(
        _ req: ParsedHTTPRequest, connection: NWConnection, kind: APIProtocolKind, status: Int, message: String,
        received: InvocationStart, model: String = "", delivery: RequestRecord.Delivery = .sync, code: String? = nil
    ) async {
        let (trace, _) = await recordStart(req, kind: kind, model: model, delivery: delivery, received: received)
        await rejectRequest(req, connection: connection, kind: kind, status: status, message: message, code: code, invocation: trace)
        await recordFinish(id: trace.id, status: .error, httpStatus: status, errorStatus: code, error: message)
    }

    // MARK: - Chat Completions, Responses and Interactions

    private nonisolated func handleBodyGeneration(
        _ req: ParsedHTTPRequest, kind: APIProtocolKind, connection: NWConnection, listenerID: UUID
    ) async {
        let received = InvocationStart()
        guard let body = try? JSONValue.parseGeneration(req.body) else {
            await rejectInvocation(req, connection: connection, kind: kind, status: 400, message: "Invalid JSON body", received: received)
            return
        }
        let stream = body["stream"]?.boolValue ?? false
        let request: StatelessRequest?
        do {
            request = kind == .openAI ? nil : try StatelessRequest(body, kind: kind, apiRevision: req.headers["api-revision"])
        } catch {
            await rejectInvocation(req, connection: connection, kind: kind, status: 400, message: error.localizedDescription,
                                   received: received, model: body["model"]?.stringValue ?? "", delivery: stream ? .sse : .sync)
            return
        }
        let requestedModel = request?.model ?? body["model"]?.stringValue ?? "pg-gemini-3.8-flash"
        guard let spec = await resolveModel(requestedModel) else {
            let msg = "Unknown model: \(requestedModel)"
            await rejectInvocation(req, connection: connection, kind: kind, status: 404, message: msg, received: received, model: requestedModel, delivery: stream ? .sse : .sync, code: "model_not_found")
            return
        }
        let includeUsage = body["stream_options"]?["include_usage"]?.boolValue ?? true
        guard !Task.isCancelled else { return }
        let (trace, captureEnabled) = await recordStart(
            req, kind: kind, model: spec.displayModel, delivery: stream ? .sse : .sync, received: received, spec: spec
        )
        let recID = trace.id
        let budget = StreamBufferBudget()
        let capture = captureEnabled ? UpstreamCaptureCollector() : nil
        let reqHeadersText = captureEnabled ? formatSanitizedHeaders(req.headers) : ""
        var responseCapture = captureEnabled ? ResponseCaptureBuffer(coalesceSignedTail: true) : nil

        let pendingSignatures = ThoughtSignatureCache()
        let typed = request.map { StatelessResponse(request: $0, spec: spec, cache: pendingSignatures) }
        func warnAboutAnnotations() {
            logger.warn("HTTP", "[\(recID)] OpenAI 搜索引用超出限制，已省略部分标注。")
        }
        func warnAboutAudio() {
            logger.warn("HTTP", "[\(recID)] OpenAI 接口暂不支持音频输出，已略过内联音频。")
        }
        var sseHeadersSent = false
        do {
            func logRecovery(_ repaired: Int, _ discarded: Int) {
                logger.debug("Request", "[\(recID)] 历史工具参数已修复 \(repaired) 组，回退为空对象 \(discarded) 组")
            }
            let geminiBody: JSONValue
            if let request {
                geminiBody = try request.geminiRequest(spec: spec, onRecovered: logRecovery)
            } else {
                geminiBody = try APIConverters.openAIToGeminiRequest(body, spec: spec, onRecovered: logRecovery)
            }
            try ClientDisconnectWatch.current?.arm()
            defer { ClientDisconnectWatch.current?.disarm() }
            try Task.checkCancellation()
            if try await returnReplay(req, body: geminiBody, spec: spec, trace: trace, connection: connection, listenerID: listenerID) {
                return
            }
            let upstreamStream = upstream.streamGenerateContent(
                geminiBody: geminiBody, spec: spec, trace: trace, capture: capture, budget: budget
            )
            if stream {
                typed?.configureCitations(for: geminiBody)
                let hasSearch = APIConverters.hasGroundingTools(in: geminiBody)
                let converter = typed == nil ? APIConverters.OpenAIStreamConverter(
                    requestedModel: spec.displayModel,
                    upstreamModel: spec.upstreamModel,
                    includeUsage: includeUsage,
                    includeGrounding: hasSearch, captureEnabled: captureEnabled, cache: pendingSignatures
                ) : nil
                defer { if converter?.skippedAudio == true { warnAboutAudio() } }
                let relay = await makeGenerationRelay(upstreamStream, request: req, connection: connection)
                defer { relay.cancel() }

                var committedEarly = false
                var emittedAny = false
                var lastWrite: ContinuousClock.Instant?
                while true {
                    let next = try await relay.receive(
                        headersSent: sseHeadersSent, committedEarly: committedEarly, emittedAny: emittedAny, lastWrite: lastWrite
                    )
                    switch next {
                    case .timedOut:
                        if !sseHeadersSent {
                            committedEarly = true
                            try await sendStreamHeaders(connection)
                            sseHeadersSent = true
                        }
                        try await sendBytes(connection, data: Data(": keepalive\n\n".utf8))
                        lastWrite = .now
                    case .closed:
                        break
                    case .element(let chunk):
                        try Task.checkCancellation()
                        responseCapture?.appendUpstreamChunk(chunk, forMerge: true)
                        if let typed {
                            for event in try typed.append(chunk, capturedBy: responseCapture) {
                                if !sseHeadersSent {
                                    try await sendStreamHeaders(connection)
                                    sseHeadersSent = true
                                }
                                try await sendGenerationFrame(event.frame, to: connection, capture: &responseCapture) {
                                    event.payload.encodedString(pretty: true)
                                }
                                lastWrite = .now
                                emittedAny = true
                            }
                        } else if let out = converter?.convert(chunk) {
                            if !sseHeadersSent {
                                try await sendStreamHeaders(connection)
                                sseHeadersSent = true
                            }
                            try await sendGenerationFrame("data: \(out.encodedString())\n\n", to: connection, capture: &responseCapture) {
                                out.encodedString(pretty: true)
                            }
                            lastWrite = .now
                            emittedAny = true
                        }
                    }
                    if case .closed = next { break }
                }
                ClientDisconnectWatch.current?.disarm()
                try Task.checkCancellation()
                var terminalDelivered = false
                if let typed {
                    let events = try typed.finish(capturedBy: responseCapture)
                    if !sseHeadersSent {
                        try await sendStreamHeaders(connection)
                        sseHeadersSent = true
                    }
                    for event in events {
                        try await sendGenerationFrame(event.frame, to: connection, capture: &responseCapture) {
                            event.payload.encodedString(pretty: true)
                        }
                    }
                    trace.setClientFinishReason(typed.status)
                    emittedAny = true
                    terminalDelivered = ClientDisconnectWatch.current?.delivered() ?? true
                }
                if let hint = converter?.finalContentIfNeeded() {
                    if !sseHeadersSent {
                        try await sendStreamHeaders(connection)
                        sseHeadersSent = true
                    }
                    try await sendGenerationFrame("data: \(hint.encodedString())\n\n", to: connection, capture: &responseCapture) {
                        hint.encodedString(pretty: true)
                    }
                    emittedAny = true
                }
                if let stop = converter?.finish(onAnnotationsTruncated: warnAboutAnnotations) {
                    if !sseHeadersSent {
                        try await sendStreamHeaders(connection)
                        sseHeadersSent = true
                    }
                    try await sendGenerationFrame("data: \(stop.encodedString())\n\n", to: connection, capture: &responseCapture) {
                        stop.encodedString(pretty: true)
                    }
                    trace.setClientFinishReason(stop["choices"]?[0]?["finish_reason"]?.stringValue)
                    emittedAny = true
                    terminalDelivered = ClientDisconnectWatch.current?.delivered() ?? true
                }
                if committedEarly && !emittedAny {
                    throw HTTPRequestError(status: 502, message: "上游响应为空。")
                }
                if !sseHeadersSent {
                    try await sendStreamHeaders(connection)
                    sseHeadersSent = true
                }
                do {
                    if let trailingUsage = converter?.trailingUsageChunkIfNeeded() {
                        try await sendGenerationFrame("data: \(trailingUsage.encodedString())\n\n", to: connection, capture: &responseCapture) {
                            trailingUsage.encodedString(pretty: true)
                        }
                    }
                    if kind != .responses {
                        let end = kind == .interactions ? StatelessResponse.interactionDone : "data: [DONE]\n\n"
                        try await sendGenerationFrame(end, to: connection, capture: &responseCapture)
                    }
                    try await finishConnectionGracefully(connection, listenerID: listenerID)
                } catch is CancellationError where terminalDelivered {
                    guard !(await hasStopped(listenerID: listenerID)) else { throw CancellationError() }
                    connection.cancel()
                }
                pendingSignatures.commit(to: .shared)
                await recordFinish(id: recID, status: .success, httpStatus: 200, error: nil)

                let merged = responseCapture?.mergedUpstream()
                let truncated = responseCapture?.mergeWasTruncated == true
                let clientMerged: String?
                if let typed {
                    clientMerged = responseCapture?.describe(typed.response, truncated: typed.previewWasTruncated)
                } else {
                    clientMerged = merged.flatMap { value in
                        responseCapture?.describe(converter?.mergedCapture(from: value), truncated: truncated)
                    }
                }
                await saveChatCaptureIfNeeded(
                    trace: trace, version: req.apiKeyVersion, capture: capture, kind: kind, model: spec.displayModel, accountLabel: trace.accountLabel, stream: true,
                    httpStatus: 200, durationMs: trace.snapshot.durationMs ?? trace.elapsedMs, method: req.method, clientPath: req.path,
                    reqHeaders: reqHeadersText, clientReqBody: req.body,
                    response: responseCapture, upstreamMerged: responseCapture?.describe(merged, truncated: truncated) ?? "",
                    clientMerged: clientMerged,
                    errorMessage: nil
                )
            } else {
                var merger = MakerSuiteChunkMerger.response(coalesceSignedTail: true)
                for try await pending in upstreamStream {
                    try Task.checkCancellation()
                    let chunk = try pending.read()
                    responseCapture?.appendUpstreamChunk(chunk, forMerge: false)
                    if let bytes = responseCapture?.countBufferedContent(chunk, kind: kind) {
                        try ClientDisconnectWatch.current?.checkCapture(bytes: bytes, chunks: responseCapture?.retainedChunkBytes ?? 0)
                    }
                    if let typed { _ = try typed.append(chunk) } else { merger.append(chunk) }
                    guard !merger.wasTruncated else {
                        throw HTTPRequestError(status: 502, message: "合并响应超过 64 MiB 或部件数量上限，请改用流式请求")
                    }
                }
                ClientDisconnectWatch.current?.disarm()
                try Task.checkCancellation()
                let merged = (typed?.merger ?? merger).buildJSONValue()
                let result: JSONValue
                if let typed {
                    _ = try typed.finish()
                    guard let response = typed.response else { throw HTTPRequestError(status: 502, message: "上游响应为空。") }
                    result = response
                } else {
                    result = APIConverters.openAINonStreamResponse(
                        from: merged, requestedModel: spec.displayModel, upstreamModel: spec.upstreamModel,
                        cache: pendingSignatures, onAudioSkipped: warnAboutAudio,
                        onAnnotationsTruncated: warnAboutAnnotations
                    )
                }
                let sent = try await writeJSON(connection, status: 200, value: result, listenerID: listenerID,
                                               captureLimit: responseCapture?.fieldLimit)
                trace.setClientFinishReason(typed?.status ?? result["choices"]?[0]?["finish_reason"]?.stringValue)
                pendingSignatures.commit(to: .shared)
                await recordFinish(id: recID, status: .success, httpStatus: 200, error: nil)
                let clientMerged = responseCapture?.captureClientResponse(result, raw: sent)
                await saveChatCaptureIfNeeded(
                    trace: trace, version: req.apiKeyVersion, capture: capture, kind: kind, model: spec.displayModel, accountLabel: trace.accountLabel, stream: false,
                    httpStatus: 200, durationMs: trace.snapshot.durationMs ?? trace.elapsedMs, method: req.method, clientPath: req.path,
                    reqHeaders: reqHeadersText, clientReqBody: req.body,
                    response: responseCapture, upstreamMerged: responseCapture?.describe(merged) ?? "",
                    clientMerged: clientMerged,
                    errorMessage: nil
                )
            }
        } catch {
            let outcome = await handleGenerationFailure(
                error, budget: budget, id: recID, kind: kind, model: spec.displayModel,
                connection: connection, listenerID: listenerID, capture: &responseCapture,
                streamFrames: sseHeadersSent ? { typed?.failureFrames($0) ?? AnySequence(["data: \($0)\n\n", "data: [DONE]\n\n"]) } : nil
            )
            let upMerged = responseCapture?.describe(
                responseCapture?.mergedUpstream(), truncated: responseCapture?.mergeWasTruncated == true
            ) ?? ""
            await saveChatCaptureIfNeeded(
                trace: trace, version: req.apiKeyVersion, capture: capture, kind: kind, model: spec.displayModel, accountLabel: trace.accountLabel, stream: stream,
                httpStatus: outcome.status, durationMs: trace.snapshot.durationMs ?? trace.elapsedMs, method: req.method, clientPath: req.path,
                reqHeaders: reqHeadersText, clientReqBody: req.body,
                response: responseCapture, upstreamMerged: upMerged,
                errorMessage: outcome.message
            )
        }
    }

    // MARK: - Gemini Native /v1beta/models/{model}:generateContent

    private nonisolated func handleGeminiNative(
        _ req: ParsedHTTPRequest,
        modelName: String,
        isStream: Bool,
        sseFormat: Bool,
        connection: NWConnection,
        listenerID: UUID
    ) async {
        let received = InvocationStart()
        let delivery: RequestRecord.Delivery = isStream ? (sseFormat ? .sse : .jsonStream) : .sync
        guard let body = try? JSONValue.parseGeneration(req.body) else {
            await rejectInvocation(req, connection: connection, kind: .gemini, status: 400, message: "Invalid JSON body", received: received, model: modelName, delivery: delivery)
            return
        }
        guard let spec = await resolveModel(modelName) else {
            let msg = "Unknown model: \(modelName)"
            await rejectInvocation(req, connection: connection, kind: .gemini, status: 404, message: msg, received: received, model: modelName, delivery: delivery)
            return
        }
        guard !Task.isCancelled else { return }
        let (trace, captureEnabled) = await recordStart(
            req, kind: .gemini, model: spec.displayModel, delivery: delivery, received: received, spec: spec
        )
        let recID = trace.id
        let budget = StreamBufferBudget()
        let capture = captureEnabled ? UpstreamCaptureCollector() : nil
        let reqHeadersText = captureEnabled ? formatSanitizedHeaders(req.headers) : ""
        var responseCapture = captureEnabled ? ResponseCaptureBuffer(coalesceSignedTail: false) : nil

        var streamHeadersSent = false
        var frames = GeminiStreamFrames(sse: sseFormat)
        do {
            let geminiBody = try APIConverters.prepareNativeGeminiRequest(body, spec: spec)
            try ClientDisconnectWatch.current?.arm()
            defer { ClientDisconnectWatch.current?.disarm() }
            try Task.checkCancellation()
            if try await returnReplay(req, body: geminiBody, spec: spec, trace: trace, connection: connection, listenerID: listenerID) {
                return
            }
            let upstreamStream = upstream.streamGenerateContent(
                geminiBody: geminiBody, spec: spec, trace: trace, capture: capture, budget: budget
            )
            if isStream {
                var grounding = GeminiGroundingMetadata()
                var terminalDelivered = false
                var clientClosedAfterTerminal = false
                var committedEarly = false
                var emittedAny = false
                var lastWrite: ContinuousClock.Instant?
                let relay = await makeGenerationRelay(upstreamStream, request: req, connection: connection)
                defer { relay.cancel() }

                do {
                    while true {
                        let next = try await relay.receive(
                            headersSent: streamHeadersSent, committedEarly: committedEarly, emittedAny: emittedAny, lastWrite: lastWrite
                        )
                        switch next {
                        case .timedOut:
                            if !streamHeadersSent {
                                committedEarly = true
                                try await sendStreamHeaders(connection, asSSE: sseFormat)
                                streamHeadersSent = true
                            }
                            let heartbeat = frames.heartbeat()
                            if sseFormat {
                                try await sendBytes(connection, data: Data(heartbeat.utf8))
                            } else {
                                try await sendGenerationFrame(heartbeat, to: connection, capture: &responseCapture)
                            }
                            lastWrite = .now
                        case .closed:
                            break
                        case .element(let chunk):
                            try Task.checkCancellation()
                            responseCapture?.appendUpstreamChunk(chunk, forMerge: true)
                            let groundingDelta = chunk.groundingMetadata.flatMap { grounding.streamDelta(merging: $0) }
                            let item = chunk.toGeminiJSONValue(grounding: groundingDelta)
                            guard item.objectValue?.isEmpty == false else { continue }
                            if !streamHeadersSent {
                                try await sendStreamHeaders(connection, asSSE: sseFormat)
                                streamHeadersSent = true
                            }
                            let encoded = item.encodedString()
                            let frame = frames.item(encoded)
                            let finish = item["candidates"]?[0]?["finishReason"]?.stringValue
                                ?? GeminiPromptFeedback.effectiveReason(item["promptFeedback"]?["blockReason"]?.stringValue)
                            let isTerminalSSE = sseFormat && finish?.isEmpty == false
                            if isTerminalSSE {
                                // Pause watch strictly across the terminal flush so a loopback close cannot race before terminalDelivered is set.
                                try Task.checkCancellation()
                                ClientDisconnectWatch.current?.disarm()
                            }
                            try await sendGenerationFrame(frame, to: connection, capture: &responseCapture) {
                                item.encodedString(pretty: true)
                            }
                            if let finish, !finish.isEmpty { trace.setClientFinishReason(finish) }
                            lastWrite = .now
                            emittedAny = true
                            if isTerminalSSE {
                                terminalDelivered = ClientDisconnectWatch.current?.delivered() ?? true
                                // Re-arm immediately so a hanging upstream still cancels on peer close while preserving 200.
                                try ClientDisconnectWatch.current?.arm()
                            }
                        }
                        if case .closed = next { break }
                    }
                    ClientDisconnectWatch.current?.disarm()
                    try Task.checkCancellation()
                } catch is CancellationError where terminalDelivered {
                    guard !(await hasStopped(listenerID: listenerID)) else { throw CancellationError() }
                    connection.cancel()
                    clientClosedAfterTerminal = true
                }
                if committedEarly && !emittedAny {
                    throw HTTPRequestError(status: 502, message: "上游响应为空。")
                }
                if !clientClosedAfterTerminal {
                    if !streamHeadersSent {
                        try await sendStreamHeaders(connection, asSSE: sseFormat)
                        streamHeadersSent = true
                    }
                    if !sseFormat {
                        let end = frames.end
                        try await sendGenerationFrame(end, to: connection, capture: &responseCapture)
                    }
                    try await finishConnectionGracefully(connection, listenerID: listenerID)
                }
                await recordFinish(id: recID, status: .success, httpStatus: 200, error: nil)
                let merged = responseCapture?.describe(
                    responseCapture?.mergedUpstream(), truncated: responseCapture?.mergeWasTruncated == true
                )
                await saveChatCaptureIfNeeded(
                    trace: trace, version: req.apiKeyVersion, capture: capture, kind: .gemini, model: spec.displayModel, accountLabel: trace.accountLabel, stream: true,
                    httpStatus: 200, durationMs: trace.snapshot.durationMs ?? trace.elapsedMs, method: req.method, clientPath: req.path,
                    reqHeaders: reqHeadersText, clientReqBody: req.body,
                    response: responseCapture, upstreamMerged: merged ?? "", clientMerged: merged.flatMap { $0.isEmpty ? nil : $0 },
                    errorMessage: nil, upstreamCompleted: !clientClosedAfterTerminal
                )
            } else {
                var merger = MakerSuiteChunkMerger.response(coalesceSignedTail: false)
                for try await pending in upstreamStream {
                    try Task.checkCancellation()
                    let chunk = try pending.read()
                    responseCapture?.appendUpstreamChunk(chunk, forMerge: false)
                    if let bytes = responseCapture?.countBufferedContent(chunk, kind: .gemini) {
                        try ClientDisconnectWatch.current?.checkCapture(bytes: bytes, chunks: responseCapture?.retainedChunkBytes ?? 0)
                    }
                    merger.append(chunk)
                    guard !merger.wasTruncated else {
                        throw HTTPRequestError(status: 502, message: "合并响应超过 64 MiB 或部件数量上限，请改用流式请求")
                    }
                }
                ClientDisconnectWatch.current?.disarm()
                try Task.checkCancellation()
                let merged = merger.buildJSONValue()
                let sent = try await writeJSON(connection, status: 200, value: merged, listenerID: listenerID,
                                               captureLimit: responseCapture?.fieldLimit)
                trace.setClientFinishReason(merged["candidates"]?[0]?["finishReason"]?.stringValue
                    ?? GeminiPromptFeedback.effectiveReason(merged["promptFeedback"]?["blockReason"]?.stringValue))
                await recordFinish(id: recID, status: .success, httpStatus: 200, error: nil)
                let mergedText = responseCapture?.captureClientResponse(merged, raw: sent) ?? ""
                await saveChatCaptureIfNeeded(
                    trace: trace, version: req.apiKeyVersion, capture: capture, kind: .gemini, model: spec.displayModel, accountLabel: trace.accountLabel, stream: false,
                    httpStatus: 200, durationMs: trace.snapshot.durationMs ?? trace.elapsedMs, method: req.method, clientPath: req.path,
                    reqHeaders: reqHeadersText, clientReqBody: req.body,
                    response: responseCapture, upstreamMerged: mergedText,
                    clientMerged: mergedText.isEmpty ? nil : mergedText,
                    errorMessage: nil
                )
            }
        } catch {
            let outcome = await handleGenerationFailure(
                error, budget: budget, id: recID, kind: .gemini, model: spec.displayModel,
                connection: connection, listenerID: listenerID, capture: &responseCapture,
                streamFrames: streamHeadersSent ? { [frames] message in AnySequence([frames.error(message)]) } : nil
            )
            let upMerged = responseCapture?.describe(
                responseCapture?.mergedUpstream(), truncated: responseCapture?.mergeWasTruncated == true
            ) ?? ""
            await saveChatCaptureIfNeeded(
                trace: trace, version: req.apiKeyVersion, capture: capture, kind: .gemini, model: spec.displayModel, accountLabel: trace.accountLabel, stream: isStream,
                httpStatus: outcome.status, durationMs: trace.snapshot.durationMs ?? trace.elapsedMs, method: req.method, clientPath: req.path,
                reqHeaders: reqHeadersText, clientReqBody: req.body,
                response: responseCapture, upstreamMerged: upMerged,
                errorMessage: outcome.message
            )
        }
    }

    // MARK: - Metrics & Helpers

    private func recordStart(
        _ req: ParsedHTTPRequest, kind: APIProtocolKind, model: String, delivery: RequestRecord.Delivery,
        received: InvocationStart, spec: PlaygroundModelSpec? = nil
    ) -> (InvocationTrace, Bool) {
        let id = UUID().uuidString.lowercased()
        let record = RequestRecord(
            id: id, startedAt: received.date, quotaDay: InvocationDay.key(at: received.date), protocolKind: kind,
            path: CaptureText.limited(DiagnosticRedaction.sanitize(req.path), to: 1_024),
            model: CaptureText.limited(DiagnosticRedaction.sanitize(model), to: 512),
            upstreamModel: spec?.upstreamModel ?? "", thinkingLevel: spec?.thinkingLevel,
            disableThinking: false, delivery: delivery,
            clientUserAgent: req.headers["user-agent"].map { CaptureText.limited(DiagnosticRedaction.sanitize($0), to: 512) },
            apiKeyID: req.apiKeyID, apiKeyName: req.apiKeyName
        )
        let trace = InvocationTrace(record, started: received.instant) { [weak self] id in
            Task { @MainActor in self?.refreshActiveInvocation(id: id) }
        }
        invocationTraces[id] = trace
        if config.rawCaptureEnabled && config.keepReceiving { ClientDisconnectWatch.current?.identify(id) }
        DispatchQueue.main.asyncAfter(deadline: .now() + .milliseconds(25)) { [weak self] in
            self?.ensureActiveInvocationVisible(id: id)
        }
        logger.info(kind.rawValue, "收到请求 [\(id)] model=\(record.model) stream=\(record.stream)")
        return (trace, config.rawCaptureEnabled)
    }

    private nonisolated func saveControlCaptureIfNeeded(
        req: ParsedHTTPRequest,
        kind: APIProtocolKind,
        status: Int,
        response: JSONValue,
        errorMessage: String?,
        invocation: InvocationTrace? = nil
    ) async {
        guard await config.rawCaptureEnabled else { return }
        let responseBody = response.encodedString(pretty: true)
        let reqBody = String(decoding: req.body, as: UTF8.self)
        let reqHeaders = formatSanitizedHeaders(req.headers)
        let method = req.method
        let path = req.path
        let record = invocation?.snapshot
        let model = record?.model ?? ""
        RawTrafficStore.shared.saveCapture(
            invocationID: record?.id,
            category: record == nil ? .control : .chat,
            method: method,
            clientPath: path,
            protocolKind: kind,
            model: model.isEmpty ? "\(method) \(path)" : model,
            stream: record?.stream ?? false,
            httpStatus: status,
            durationMs: invocation?.elapsedMs ?? 0,
            clientRequestHeaders: reqHeaders,
            clientRequestBody: reqBody,
            clientRawResponse: responseBody,
            clientMergedResponse: responseBody,
            errorMessage: errorMessage
        )
    }

    private nonisolated func returnReplay(
        _ req: ParsedHTTPRequest, body: JSONValue, spec: PlaygroundModelSpec, trace: InvocationTrace,
        connection: NWConnection, listenerID: UUID
    ) async throws -> Bool {
        let record = trace.snapshot
        guard let ticket = await replay.match(record, version: req.apiKeyVersion) else { return false }
        // Validate the same wire constraints as a live call before consuming the ticket.
        _ = try MakerSuiteWireEncoder.encodeRequest(body, upstreamModel: spec.upstreamModel, capabilities: spec.wireCapabilities)
        try Task.checkCancellation()
        guard let source = await replay.claim(ticket.id, record: record, version: req.apiKeyVersion) else { return false }
        trace.markReplay(source: source.invocationID ?? source.id, capture: source.id)
        guard let entry = await RawTrafficStore.shared.loadPreview(id: source.id),
              let raw = try? entry.replayBody(for: source),
              await replay.isAvailable(source) else {
            let message = "待回放响应已过期或无法读取"
            await sendJSON(connection, status: 410, value: ClientAPIError.response(kind: record.protocolKind, status: 410, message: message))
            await recordFinish(id: trace.id, status: .error, httpStatus: 410, error: message)
            return true
        }
        try Task.checkCancellation()
        ClientDisconnectWatch.current?.disarm()
        let contentType = record.delivery == .sse ? "text/event-stream" : "application/json"
        try await writeResponse(connection, status: 200, statusText: "OK", contentType: contentType + "; charset=utf-8",
                                body: Data(raw.utf8), retryAfterSeconds: nil, listenerID: listenerID,
                                extraHeaders: ["Cache-Control: no-store", "X-Accel-Buffering: no"])
        trace.add(.other, "回放完成")
        await recordFinish(id: trace.id, status: .success, httpStatus: 200, error: nil)
        return true
    }

    private nonisolated func saveChatCaptureIfNeeded(
        trace: InvocationTrace, version: String?,
        capture: UpstreamCaptureCollector?,
        kind: APIProtocolKind,
        model: String,
        accountLabel: String,
        stream: Bool,
        httpStatus: Int,
        durationMs: Int,
        method: String,
        clientPath: String,
        reqHeaders: String,
        clientReqBody: Data,
        response: ResponseCaptureBuffer?,
        upstreamMerged: String,
        clientMerged: String? = nil,
        errorMessage: String?,
        upstreamCompleted: Bool = true
    ) async {
        let record = trace.snapshot
        guard record.replayOf == nil, let capture, let response, await config.rawCaptureEnabled else { return }
        let invocationID = trace.id
        let snap = capture.snapshot()
        let clientRaw = response.clientRawResponse
        let complete = httpStatus == 200 && upstreamCompleted && !response.clientDataTruncated &&
            ReplayMetadata.isComplete(clientRaw, protocolKind: kind, delivery: record.delivery,
                                      finish: record.clientFinishReason)
        let meta = ReplayMetadata(keyID: record.apiKeyID ?? "", keyVersion: version ?? "", delivery: record.delivery,
                                  complete: complete, hasTools: (record.toolCallCount ?? 0) > 0)
        RawTrafficStore.shared.saveCapture(
            invocationID: invocationID,
            category: .chat,
            method: method,
            clientPath: clientPath,
            protocolKind: kind,
            model: model,
            accountLabel: accountLabel,
            stream: stream,
            httpStatus: record.httpStatus ?? httpStatus,
            durationMs: durationMs,
            clientRequestHeaders: reqHeaders,
            clientRequestBody: String(decoding: clientReqBody, as: UTF8.self),
            upstreamWireBody: snap.wireBody,
            upstreamRawResponse: snap.upstreamRawResponse,
            upstreamRounds: snap.upstreamRounds,
            upstreamChunks: response.upstreamChunks,
            upstreamMergedResponse: upstreamMerged,
            clientRawResponse: clientRaw,
            clientChunks: response.clientChunks,
            clientMergedResponse: clientMerged ?? (stream ? "" : clientRaw),
            errorMessage: record.errorMessage ?? errorMessage, replay: meta
        )
    }

    private nonisolated func makeGenerationRelay(
        _ stream: GenerationStream, request: ParsedHTTPRequest, connection: NWConnection
    ) async -> GenerationRelay {
        let (keepalive, preHeader) = await MainActor.run {
            (config.sseKeepaliveEnabled, config.tunnelPreHeaderKeepaliveEnabled)
        }
        let early = preHeader && ssePreHeaderKeepalive > .zero && isFromLocalTunnel(request, connection: connection)
        return GenerationRelay(stream, preHeaderDeadline: early ? .now + ssePreHeaderKeepalive : nil,
                               interval: sseKeepaliveInterval, keepalive: keepalive)
    }

    private nonisolated func sendGenerationFrame(
        _ frame: String, to connection: NWConnection, capture: inout ResponseCaptureBuffer?,
        captureChunk: (() -> String)? = nil
    ) async throws {
        if ClientDisconnectWatch.current?.isDetached == true {
            try Task.checkCancellation()
        } else {
            try await sendBytes(connection, data: Data(frame.utf8))
        }
        capture?.appendClientFrame(frame, chunk: captureChunk)
        if let capture {
            try ClientDisconnectWatch.current?.checkCapture(bytes: capture.clientByteCount,
                                                            truncated: capture.clientDataTruncated,
                                                            chunks: capture.retainedChunkBytes)
        }
    }

    private nonisolated func handleGenerationFailure(
        _ original: Error, budget: StreamBufferBudget, id: String, kind: APIProtocolKind, model: String, connection: NWConnection, listenerID: UUID,
        capture: inout ResponseCaptureBuffer?, streamFrames: ((String) -> AnySequence<String>)?
    ) async -> (status: Int, message: String) {
        let error: Error
        if let overflow = budget.failure {
            logger.warn("HTTP", "[\(id)] 响应缓冲超限，当前请求 \(overflow.requestBytes) B，全部请求 \(overflow.totalBytes) B，新增 \(overflow.incomingBytes) B")
            error = overflow
        } else {
            error = original
        }
        if !(error is CancellationError), !Task.isCancelled {
            let (status, body, retryAfter) = generationErrorResponse(error, kind: kind)
            var errorStatus: String?
            if case .httpError(let upstream)? = error as? MakerSuiteClient.UpstreamError {
                errorStatus = upstream.kind == .invalidArgument && upstream.rpcStatus != "OUT_OF_RANGE" ? "INVALID_ARGUMENT" : upstream.rpcStatus
            }
            if ClientDisconnectWatch.current?.isDetached == true {
                let message = "客户端已断开，接收失败（HTTP \(status)）：\(error.localizedDescription)"
                logger.warn(kind.rawValue, "[\(id)] \(message)")
                await recordFinish(id: id, status: .cancelled, httpStatus: 499, errorStatus: errorStatus, error: message)
                return (499, message)
            }
            do {
                if let streamFrames {
                    let encoded = body.encodedString()
                    for (index, frame) in streamFrames(encoded).enumerated() {
                        try await sendGenerationFrame(frame, to: connection, capture: &capture, captureChunk: index == 0 ? { encoded } : nil)
                    }
                    try await finishConnectionGracefully(connection, listenerID: listenerID)
                } else {
                    try await writeJSON(connection, status: status, value: body, retryAfterSeconds: retryAfter, listenerID: listenerID)
                    capture?.replaceClientResponse(body.encodedString())
                }
                let message = error.localizedDescription
                logger.error(kind.rawValue, "[\(id)] 请求失败 (\(model)): \(message)")
                await recordFinish(id: id, status: .error, httpStatus: status, errorStatus: errorStatus, error: message)
                return (status, message)
            } catch {
                // A failed client write has already closed the connection.
            }
        }
        connection.cancel()
        if error is StreamBufferBudget.Overflow, ClientDisconnectWatch.current?.isDetached != true {
            await recordFinish(id: id, status: .error, httpStatus: 503, error: error.localizedDescription)
            return (503, error.localizedDescription)
        }
        let stopped: Bool
        if case .serviceNotRunning? = error as? MakerSuiteClient.UpstreamError {
            stopped = true
        } else {
            stopped = await hasStopped(listenerID: listenerID)
        }
        let status = ClientDisconnectWatch.interruptedStatus(serviceStopped: stopped)
        let message = status == 503 ? "本地服务已停止" : "Client disconnected"
        await recordFinish(id: id, status: status == 503 ? .error : .cancelled, httpStatus: status,
                           error: message, stoppedAfterDisconnect: stopped && status == 499)
        return (status, message)
    }

    private func hasStopped(listenerID: UUID) -> Bool {
        !isRunning || self.listenerID != listenerID
    }

    private nonisolated func generationErrorResponse(_ error: Error, kind: APIProtocolKind) -> (Int, JSONValue, Int?) {
        if let failure = error as? StatelessResponse.InteractionError {
            let payload = ClientAPIError.response(kind: kind, status: failure.status, message: failure.message, code: failure.code)
            return (failure.status, payload, nil)
        }
        let upstreamError = error as? MakerSuiteClient.UpstreamError
        let invalidRequest = error is APIConverters.ConversionError || error is MakerSuiteWireEncoder.EncodeError
        let status = error is StreamBufferBudget.Overflow ? 503 : (upstreamError?.statusCode ?? (invalidRequest ? 400 : 502))
        var message = error.localizedDescription
        var upstreamStatus: String?
        if case .httpError(let failure)? = upstreamError {
            upstreamStatus = failure.kind == .invalidArgument && failure.rpcStatus != "OUT_OF_RANGE" ? "INVALID_ARGUMENT" : failure.rpcStatus
            if (status == 400 || status == 404) && failure.kind != .unsupportedRegion {
                message = failure.message
            }
        }
        let payload = ClientAPIError.response(kind: kind, status: status, message: message, upstreamStatus: upstreamStatus)
        return (status, payload, upstreamError?.retryAfterSeconds)
    }

    internal nonisolated func formatSanitizedHeaders(_ headers: [String: String]) -> String {
        let text = headers.keys
            .filter { $0.lowercased() != Self.tunnelOriginHeader }
            .sorted()
            .map { "\($0): \(headers[$0] ?? "")" }
            .joined(separator: "\n")
        return DiagnosticRedaction.sanitize(text)
    }

    private func ensureActiveInvocationVisible(id: String) {
        guard let trace = invocationTraces[id], !liveInvocations.contains(where: { $0.id == id }) else { return }
        liveInvocations.insert(trace.snapshot, at: 0)
    }

    private func refreshActiveInvocation(id: String) {
        guard let trace = invocationTraces[id] else { return }
        let snap = trace.snapshot
        if let index = liveInvocations.firstIndex(where: { $0.id == id }) {
            liveInvocations[index] = snap
        } else {
            liveInvocations.insert(snap, at: 0)
        }
    }

    private func recordFinish(
        id: String, status: RequestStatus, httpStatus: Int, errorStatus: String? = nil, error: String?,
        stoppedAfterDisconnect: Bool = false
    ) {
        guard let trace = invocationTraces.removeValue(forKey: id) else { return }
        if stoppedAfterDisconnect { trace.add(.other, "本地服务已停止，已停止继续接收") }
        let lost = httpStatus == 200 && ClientDisconnectWatch.current?.isDetached == true
        let finished = trace.complete(status: lost ? .cancelled : status, code: lost ? 499 : httpStatus,
                                      errorStatus: errorStatus, error: lost ? "Client disconnected" : error)
        if let index = liveInvocations.firstIndex(where: { $0.id == id }) {
            liveInvocations[index] = finished
        } else {
            liveInvocations.insert(finished, at: 0)
        }
        invocations.append(finished) { [weak self] in
            self?.liveInvocations.removeAll { $0.id == id }
        }
        logger.info("HTTP", "[\(id)] 请求结束 HTTP \(finished.httpStatus ?? httpStatus)")
    }

    func validateLocalAuth(_ req: ParsedHTTPRequest) -> Bool {
        authenticatedKey(req) != nil
    }

    private func authenticatedKey(_ req: ParsedHTTPRequest) -> LocalAccessKey? {
        let keys = config.accessKeys
        if keys.isEmpty {
            return !config.allowLANAccess && !config.cloudflareTunnelEnabled ? LocalAccessKey.local : nil
        }
        if let auth = req.headers["authorization"], auth.lowercased().hasPrefix("bearer "),
           let key = keys.matchingKey(String(auth.dropFirst("bearer ".count))) { return key }
        return keys.matchingKey(req.headers["x-api-key"])
            ?? keys.matchingKey(req.headers["x-goog-api-key"])
            ?? keys.matchingKey(req.query["key"])
    }

    private nonisolated func isFromLocalTunnel(_ req: ParsedHTTPRequest, connection: NWConnection) -> Bool {
        let isLoopback: Bool
        if case .hostPort(let host, _) = connection.endpoint {
            switch host {
            case .ipv4(let addr):
                let bytes = addr.rawValue
                isLoopback = bytes.count == 4 && bytes[0] == 127 && bytes[1] == 0 && bytes[2] == 0 && bytes[3] == 1
            case .ipv6(let addr):
                let bytes = addr.rawValue
                let isV6Loopback = bytes.count == 16 && bytes.prefix(15).allSatisfy { $0 == 0 } && bytes[15] == 1
                let isV4MappedLoopback = bytes.count == 16
                    && bytes.prefix(10).allSatisfy { $0 == 0 }
                    && bytes[10] == 0xff && bytes[11] == 0xff
                    && bytes[12] == 127 && bytes[13] == 0 && bytes[14] == 0 && bytes[15] == 1
                isLoopback = isV6Loopback || isV4MappedLoopback
            case .name(let name, _):
                let lower = name.lowercased()
                isLoopback = lower == "127.0.0.1" || lower == "::1" || lower == "localhost"
            @unknown default:
                isLoopback = false
            }
        } else {
            isLoopback = false
        }
        guard isLoopback else { return false }
        return LocalAPIKey.matches(tunnelOriginToken, candidate: req.headers[Self.tunnelOriginHeader])
    }

    // MARK: - Raw TCP HTTP/1.1 Writing

    private nonisolated func sendJSON(_ connection: NWConnection, status: Int, value: JSONValue, retryAfterSeconds: Int? = nil) async {
        do {
            try await writeJSON(connection, status: status, value: value, retryAfterSeconds: retryAfterSeconds)
        } catch {
            connection.cancel()
        }
    }

    @discardableResult
    private nonisolated func writeJSON(
        _ connection: NWConnection, status: Int, value: JSONValue, retryAfterSeconds: Int? = nil,
        listenerID: UUID? = nil, captureLimit: Int? = nil
    ) async throws -> ResponseCaptureBuffer.ClientBody? {
        let data = (try? value.encodedData()) ?? Data("{}".utf8)
        if let captureLimit {
            try ClientDisconnectWatch.current?.checkCapture(bytes: data.count, truncated: data.count > captureLimit)
        }
        try await writeResponse(
            connection, status: status, statusText: HTTPStatusText.reason(for: status), contentType: "application/json; charset=utf-8",
            body: data, retryAfterSeconds: retryAfterSeconds, listenerID: listenerID
        )
        return captureLimit.map { ResponseCaptureBuffer.ClientBody(data, limit: $0) }
    }

    private nonisolated func sendRaw(
        _ connection: NWConnection, status: Int, statusText: String, contentType: String,
        body: Data, retryAfterSeconds: Int? = nil, extraHeaders: [String] = []
    ) async {
        do {
            try await writeResponse(
                connection, status: status, statusText: statusText, contentType: contentType,
                body: body, retryAfterSeconds: retryAfterSeconds, extraHeaders: extraHeaders
            )
        } catch {
            connection.cancel()
        }
    }

    private nonisolated func writeResponse(
        _ connection: NWConnection, status: Int, statusText: String, contentType: String,
        body: Data, retryAfterSeconds: Int?, listenerID: UUID? = nil, extraHeaders: [String] = []
    ) async throws {
        let retryHeaders = retryAfterSeconds.map { "Retry-After: \($0)\r\n" } ?? ""
        let additionalHeaders = extraHeaders.map { "\($0)\r\n" }.joined()
        let length = status == 204 ? "" : "Content-Length: \(body.count)\r\n"
        let header =
            "HTTP/1.1 \(status) \(statusText)\r\n" +
            "Content-Type: \(contentType)\r\n" +
            length + LocalBrowserAccess.corsHeaders + additionalHeaders + retryHeaders +
            "Connection: close\r\n\r\n"
        try await sendBytes(connection, data: Data(header.utf8))
        if !body.isEmpty { try await sendBytes(connection, data: body) }
        try await finishConnectionGracefully(connection, listenerID: listenerID)
    }

    private nonisolated func sendStreamHeaders(_ connection: NWConnection, asSSE: Bool = true) async throws {
        let contentType = asSSE ? "text/event-stream" : "application/json"
        let header =
            "HTTP/1.1 200 OK\r\n" +
            "Content-Type: \(contentType); charset=utf-8\r\n" +
            "Cache-Control: no-cache\r\n" +
            "X-Accel-Buffering: no\r\n" +
            LocalBrowserAccess.corsHeaders +
            "Connection: close\r\n\r\n"
        try await sendBytes(connection, data: Data(header.utf8))
    }

    private nonisolated func sendSSEData(_ connection: NWConnection, data: String) async throws {
        try await sendBytes(connection, data: Data("data: \(data)\n\n".utf8))
    }

    private nonisolated func sendBytes(
        _ connection: NWConnection, data: Data?, final: Bool = false
    ) async throws {
        try Task.checkCancellation()
        if ClientDisconnectWatch.current?.isDetached == true { return }
        let reply = PendingCallback<Void>()
        connection.send(
            content: data, contentContext: final ? .finalMessage : .defaultMessage, isComplete: true,
            completion: .contentProcessed { error in
                if let error { reply.resolve(.failure(error)) }
                else { reply.resolve(.success(())) }
            }
        )
        do {
            try await reply.value(deadline: .now + .seconds(15), timeoutError: CancellationError())
        } catch {
            if !Task.isCancelled, let watch = ClientDisconnectWatch.current,
               !watch.markPeerClosed(.writeFailed), watch.isDetached {
                connection.cancel()
                return
            }
            connection.cancel()
            throw CancellationError()
        }
    }

    private nonisolated func finishConnectionGracefully(_ connection: NWConnection, listenerID: UUID? = nil) async throws {
        ClientDisconnectWatch.current?.delivered()
        if ClientDisconnectWatch.current?.isDetached == true { try Task.checkCancellation(); return }
        if Task.isCancelled {
            if let listenerID, await hasStopped(listenerID: listenerID) { throw CancellationError() }
            if listenerID == nil { throw CancellationError() }
            connection.cancel()
            return
        }
        let reply = PendingCallback<Void>()
        connection.send(
            content: nil, contentContext: .finalMessage, isComplete: true,
            completion: .contentProcessed { error in
                if let error { reply.resolve(.failure(error)) }
                else { reply.resolve(.success(())) }
            }
        )
        do {
            try await reply.value(deadline: .now + .seconds(5), timeoutError: CancellationError())
        } catch {
            if let listenerID, await hasStopped(listenerID: listenerID) { throw CancellationError() }
            // All response bytes were already sent; tolerate peer-initiated close during FIN teardown.
            connection.cancel()
        }
    }
}
private enum HTTPStatusText {
    static func reason(for code: Int) -> String {
        switch code {
        case 200: return "OK"
        case 204: return "No Content"
        case 400: return "Bad Request"
        case 401: return "Unauthorized"
        case 403: return "Forbidden"
        case 404: return "Not Found"
        case 410: return "Gone"
        case 408: return "Request Timeout"
        case 413: return "Content Too Large"
        case 417: return "Expectation Failed"
        case 429: return "Too Many Requests"
        case 431: return "Request Header Fields Too Large"
        case 500: return "Internal Server Error"
        case 502: return "Bad Gateway"
        case 503: return "Service Unavailable"
        case 504: return "Gateway Timeout"
        case 529: return "Overloaded"
        default: return "Error"
        }
    }
}
