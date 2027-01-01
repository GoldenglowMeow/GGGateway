import Combine
import SwiftUI
import UIKit

enum SettingsRoute: Hashable {
    case access
    case tunnel
    case background
    case signingRetry
    case quota
    case invocations
    case logs
    case captures
    case about
}

private enum SettingsTone {
    case muted
    case positive
    case warning
    case danger
    case accent

    var color: Color {
        switch self {
        case .muted: return AppTheme.textSecondary
        case .positive: return AppTheme.success
        case .warning: return AppTheme.warning
        case .danger: return AppTheme.danger
        case .accent: return AppTheme.accent
        }
    }
}

private struct SettingsSummary {
    let text: String
    var tone: SettingsTone = .muted
    var showDot: Bool = false
    var monospacedDigits: Bool = false
}

struct SettingsView: View {
    @EnvironmentObject private var container: AppContainer
    @EnvironmentObject private var quotaStore: ModelQuotaStore
    @EnvironmentObject private var updateChecker: AppUpdateChecker
    @EnvironmentObject private var server: LocalHTTPServer
    @EnvironmentObject private var tunnel: CloudflareTunnelClient
    @EnvironmentObject private var keepAlive: BackgroundKeepAlive

    private var currentAPIKey: String { LocalAPIKey.normalized(container.config.localAPIKey) }

    private var shortVersionText: String {
        "v\(Bundle.main.gatewayShortVersion ?? "0.1.0")"
    }

    var body: some View {
        Form {
            serviceAndRuntimeSection
            dataSection
            generalSection
        }
        .tint(AppTheme.accent)
        .scrollContentBackground(.hidden)
        .background(AppTheme.background.ignoresSafeArea())
        .navigationTitle("设置")
        .toolbarTitleDisplayMode(.inlineLarge)
        .navigationDestination(for: SettingsRoute.self) { route in
            destinationView(for: route)
        }
    }

    @ViewBuilder
    private func destinationView(for route: SettingsRoute) -> some View {
        switch route {
        case .access:
            SettingsAccessView()
        case .tunnel:
            SettingsTunnelView()
        case .background:
            SettingsBackgroundView()
        case .signingRetry:
            SettingsSigningRetryView()
        case .quota:
            QuotaSettingsView()
        case .invocations:
            SettingsInvocationsView()
        case .logs:
            SettingsLogsView()
        case .captures:
            SettingsCapturesView()
        case .about:
            SettingsAboutView()
        }
    }

    private var serviceAndRuntimeSection: some View {
        Section("服务与运行") {
            NavigationLink(value: SettingsRoute.access) {
                SettingsRowContent(icon: "server.rack", title: "服务与接入", summary: accessSummary)
            }
            .listRowBackground(AppTheme.surface)

            NavigationLink(value: SettingsRoute.background) {
                SettingsRowContent(icon: "moon.stars", title: "后台运行", summary: backgroundSummary)
            }
            .listRowBackground(AppTheme.surface)

            NavigationLink(value: SettingsRoute.signingRetry) {
                SettingsRowContent(icon: "bolt", title: "签名与重试", summary: signingRetrySummary)
            }
            .listRowBackground(AppTheme.surface)

            NavigationLink(value: SettingsRoute.quota) {
                SettingsRowContent(
                    icon: "chart.bar",
                    title: "模型配额",
                    summary: SettingsSummary(text: quotaStore.sourceLabel)
                )
            }
            .listRowBackground(AppTheme.surface)
        }
    }

    private var dataSection: some View {
        Section("数据") {
            NavigationLink(value: SettingsRoute.invocations) {
                HStack(spacing: 12) {
                    SettingsRowIcon(systemImage: "list.bullet.rectangle")
                    Text("调用记录")
                        .foregroundStyle(AppTheme.textPrimary)
                        .lineLimit(1)
                    Spacer(minLength: 8)
                    InvocationSummaryValue(
                        store: container.invocations,
                        retained: container.config.retainInvocationHistory
                    )
                }
            }
            .listRowBackground(AppTheme.surface)

            NavigationLink(value: SettingsRoute.logs) {
                HStack(spacing: 12) {
                    SettingsRowIcon(systemImage: "terminal")
                    Text("运行日志")
                        .foregroundStyle(AppTheme.textPrimary)
                        .lineLimit(1)
                    Spacer(minLength: 8)
                    RuntimeLogSummaryValue(
                        logger: container.logger,
                        retained: container.config.retainRuntimeLogs
                    )
                }
            }
            .listRowBackground(AppTheme.surface)

            NavigationLink(value: SettingsRoute.captures) {
                HStack(spacing: 12) {
                    SettingsRowIcon(systemImage: "arrow.left.arrow.right")
                    Text("请求与响应")
                        .foregroundStyle(AppTheme.textPrimary)
                        .lineLimit(1)
                    Spacer(minLength: 8)
                    RawCaptureSummaryValue(
                        store: container.rawCaptures,
                        enabled: container.config.rawCaptureEnabled
                    )
                }
            }
            .listRowBackground(AppTheme.surface)
        }
    }

    private var generalSection: some View {
        Section("通用") {
            Picker(selection: $container.config.appearanceMode) {
                ForEach(AppAppearanceMode.allCases) { mode in
                    Text(mode.displayName).tag(mode)
                }
            } label: {
                HStack(spacing: 12) {
                    SettingsRowIcon(systemImage: "paintbrush")
                    Text("外观")
                        .foregroundStyle(AppTheme.textPrimary)
                }
            }
            .pickerStyle(.menu)
            .listRowBackground(AppTheme.surface)

            NavigationLink(value: SettingsRoute.about) {
                SettingsRowContent(icon: "info.circle", title: "关于", summary: aboutSummary)
            }
            .listRowBackground(AppTheme.surface)
        }
    }

    private var accessSummary: SettingsSummary {
        let config = container.config
        if (config.allowLANAccess || config.cloudflareTunnelEnabled) && currentAPIKey.isEmpty {
            return SettingsSummary(text: "缺少 API Key", tone: .danger, showDot: true)
        }
        if config.cloudflareTunnelEnabled {
            guard server.isRunning else {
                return SettingsSummary(text: "\(config.port) · 隧道", monospacedDigits: true)
            }
            if tunnel.status.routingError != nil { return SettingsSummary(text: "隧道配置错误", tone: .danger, showDot: true) }
            switch tunnel.status.phase {
            case .connected:
                let suffix = tunnel.status.targetConnections > 1
                    ? " \(tunnel.status.activeConnections)/\(tunnel.status.targetConnections)"
                    : ""
                return SettingsSummary(
                    text: "\(config.port) · 隧道\(suffix)",
                    tone: .positive,
                    showDot: true,
                    monospacedDigits: true
                )
            case .connecting:
                return SettingsSummary(text: "隧道连接中", tone: .warning, showDot: true)
            case .reconnecting:
                return SettingsSummary(text: "隧道重连中", tone: .warning, showDot: true)
            case .failed:
                return SettingsSummary(text: "隧道失败", tone: .danger, showDot: true)
            case .stopped:
                return SettingsSummary(text: "\(config.port) · 隧道", monospacedDigits: true)
            }
        }
        return SettingsSummary(
            text: config.allowLANAccess ? "\(config.port) · 局域网" : "\(config.port) · 仅本机",
            monospacedDigits: true
        )
    }

    private var backgroundSummary: SettingsSummary {
        guard container.config.keepAliveEnabled else {
            return SettingsSummary(text: "已关闭")
        }
        let mode = container.config.keepAliveMode
        let location = keepAlive.location
        if mode == .location {
            if location.locationServicesDisabled {
                return SettingsSummary(text: "定位已关闭", tone: .danger, showDot: true)
            }
            if location.needsSystemSettingsUpgrade {
                return SettingsSummary(text: "定位未授权", tone: .danger, showDot: true)
            }
            if location.isAwaitingAuthorization {
                return SettingsSummary(text: "等待授权", tone: .warning, showDot: true)
            }
            if !location.isAuthorized {
                return SettingsSummary(text: "待授定位权限", tone: .warning, showDot: true)
            }
        }
        if keepAlive.isRunning {
            return SettingsSummary(text: mode.displayName, tone: .positive, showDot: true)
        }
        if keepAlive.isStarting {
            return SettingsSummary(text: "正在启动", tone: .warning, showDot: true)
        }
        if keepAlive.isWaitingForForeground {
            return SettingsSummary(text: "需回到前台", tone: .warning, showDot: true)
        }
        if keepAlive.canStartPictureInPicture {
            return SettingsSummary(text: "画中画 · 待切后台")
        }
        return SettingsSummary(text: mode.displayName)
    }

    private var signingRetrySummary: SettingsSummary {
        let signerPart = container.config.signerMode == .fullPage ? "完整网页" : "WAA"
        let retryPart = container.config.autoRetryEnabled ? "重试 \(container.config.autoRetryCount) 次" : "不重试"
        return SettingsSummary(text: "\(signerPart) · \(retryPart)", monospacedDigits: true)
    }

    private var aboutSummary: SettingsSummary {
        if updateChecker.isEnabled,
           case let .available(version, _, isSkipped, checkFailed) = updateChecker.status,
           !checkFailed, !isSkipped {
            return SettingsSummary(text: "发现新版本 v\(version)", tone: .accent)
        }
        return SettingsSummary(text: shortVersionText, monospacedDigits: true)
    }
}

// MARK: - Level-2: 服务与接入

private struct SettingsAccessView: View {
    private enum Field: Hashable { case port, mdns }

    @EnvironmentObject private var container: AppContainer
    @EnvironmentObject private var server: LocalHTTPServer
    @EnvironmentObject private var tunnel: CloudflareTunnelClient
    @FocusState private var focusedField: Field?

    @State private var portDraft = ""
    @State private var editingName = false
    @State private var nameDraft = ""
    @State private var editingKey: LocalAccessKey?
    @State private var toastMessage: TransientMessage?

    private var currentAPIKey: String { LocalAPIKey.normalized(container.config.localAPIKey) }

    var body: some View {
        Form {
            localServerSection
            apiKeySection
            modelListSection
            tunnelSection
        }
        .tint(AppTheme.accent)
        .scrollContentBackground(.hidden)
        .background(AppTheme.background.ignoresSafeArea())
        .scrollDismissesKeyboard(.interactively)
        .navigationTitle("服务与接入")
        .navigationBarTitleDisplayMode(.inline)
        .toolbar {
            if focusedField != nil {
                ToolbarItem(placement: .topBarTrailing) {
                    Button("完成") { focusedField = nil }
                }
            }
        }
        .onSubmit { focusedField = nil }
        .onChange(of: focusedField) { previous, _ in
            if previous == .port && !container.configSaveFailed { portDraft = String(container.config.port) }
        }
        .onDisappear {
            portDraft = String(container.config.port)
            editingName = false
            focusedField = nil
        }
        .onChange(of: container.config.port, initial: true) { _, port in
            portDraft = String(port)
        }
        .navigationDestination(item: $editingKey) { item in
            APIKeyEditorView(item: item, adding: !container.config.accessKeys.contains { $0.id == item.id }) { keys in
                guard container.updateConfig({ $0.setAccessKeys(keys) }) else { return false }
                showToast(keys.contains { $0.id == item.id } ? "已保存 API Key" : "已删除 API Key")
                return true
            }
        }
        .gatewayToast($toastMessage)
    }

    private var localServerSection: some View {
        Section {
            LabeledContent("服务端口") {
                HStack {
                    TextField("服务端口", text: $portDraft, prompt: Text("18080"))
                        .keyboardType(.numberPad)
                        .multilineTextAlignment(.trailing)
                        .monospacedDigit()
                        .focused($focusedField, equals: .port)
                    Button("应用", action: applyPort)
                        .buttonStyle(.bordered)
                }
            }
            .listRowBackground(AppTheme.surface)

            Toggle(isOn: Binding(
                get: { container.config.allowLANAccess },
                set: { enabled in
                    if enabled && currentAPIKey.isEmpty {
                        if container.updateConfig({
                            $0.setAccessKeys([LocalAccessKey(name: LocalAccessKey.defaultName)])
                            $0.allowLANAccess = true
                        }) {
                            showToast("已开启局域网访问并自动生成 API Key")
                        }
                    } else if container.config.allowLANAccess != enabled {
                        container.config.allowLANAccess = enabled
                    }
                }
            )) {
                VStack(alignment: .leading, spacing: 3) {
                    Text("允许局域网访问")
                    if container.config.allowLANAccess, let lanIP = server.lanAddress {
                        Text(verbatim: "http://\(lanIP):\(container.config.port)")
                            .font(.caption.monospaced())
                            .foregroundStyle(AppTheme.textSecondary)
                    }
                }
            }
            .listRowBackground(AppTheme.surface)

            if container.config.allowLANAccess {
                lanNameSettings
            }

            Toggle("兼容 localhost 访问", isOn: $container.config.bindIPv6Loopback)
                .listRowBackground(AppTheme.surface)

            Toggle("兼容非标准请求路径", isOn: $container.config.compatibleRoutes)
                .listRowBackground(AppTheme.surface)

            Toggle("流式空闲心跳", isOn: $container.config.sseKeepaliveEnabled)
                .listRowBackground(AppTheme.surface)
        } header: {
            Text("本地服务")
        } footer: {
            Text("「允许局域网访问」开启后，同局域网设备（含 Wi-Fi、个人热点、Tailscale 等私网 IPv4）可通过局域网地址与 API Key 接入；「兼容非标准请求路径」可在地址多填或漏填 /v1、/v1beta 时正常调用；「流式空闲心跳」在模型长时间思考或停顿时定时保活，防止流式连接被代理断开。")
        }
    }

    private var lanNameSettings: some View {
        VStack(alignment: .leading, spacing: 8) {
            Toggle(isOn: $container.config.mdnsEnabled) {
                VStack(alignment: .leading, spacing: 3) {
                    Text("局域网域名（mDNS）")
                    Text("允许局域网内的设备通过 .local 域名访问服务").font(.caption).foregroundStyle(AppTheme.textSecondary)
                }
            }
            if container.config.mdnsEnabled {
                if editingName {
                    let normalized = LANName.normalize(nameDraft)
                    HStack(spacing: 3) {
                        Text("域名")
                        TextField("域名前缀", text: $nameDraft)
                            .textInputAutocapitalization(.never).autocorrectionDisabled()
                            .keyboardType(.asciiCapable).multilineTextAlignment(.trailing)
                            .focused($focusedField, equals: .mdns)
                        Text(".local").foregroundStyle(AppTheme.textSecondary)
                    }
                    if normalized == nil {
                        Text("使用 1–63 个英文字母、数字或连字符，首尾不能是连字符。")
                            .font(.caption).foregroundStyle(AppTheme.danger)
                    }
                    HStack {
                        Button("恢复默认") { nameDraft = LANName.initial }.buttonStyle(.borderless)
                        Spacer()
                        Button("取消") { editingName = false }.buttonStyle(.bordered)
                        Button("应用") {
                            guard let normalized else { return }
                            if container.updateConfig({ $0.mdnsName = normalized == LANName.initial ? nil : normalized }) {
                                editingName = false
                            }
                        }
                        .buttonStyle(.bordered)
                        .disabled(normalized == nil)
                    }
                } else {
                    HStack {
                        Text("域名").fixedSize()
                        Spacer(minLength: 4)
                        Text(verbatim: container.config.lanHostLabel + ".local")
                            .font(.subheadline.monospaced()).lineLimit(1).truncationMode(.middle)
                        Button("编辑") {
                            nameDraft = container.config.lanHostLabel
                            editingName = true
                            focusedField = .mdns
                        }
                        .buttonStyle(.bordered)
                    }
                    if server.mdnsState != .stopped, let hint = server.mdnsState.message {
                        Text(hint).font(.caption)
                            .foregroundStyle(server.mdnsState.needsAttention ? AppTheme.warning : AppTheme.textSecondary)
                    }
                }
            }
        }
        .onChange(of: container.config.mdnsEnabled) { _, _ in editingName = false }
        .listRowBackground(AppTheme.surface)
    }

    private var apiKeySection: some View {
        let keys = container.config.accessKeys
        return Section {
            if keys.isEmpty {
                Text("未设置，仅限本机免密调用")
                    .foregroundStyle(AppTheme.textSecondary)
                    .listRowBackground(AppTheme.surface)
            }
            ForEach(keys) { item in
                HStack(spacing: 8) {
                    VStack(alignment: .leading, spacing: 3) {
                        Text(item.name).lineLimit(2)
                        Text(ClientConnection.masked(item.value))
                            .foregroundStyle(AppTheme.textSecondary)
                            .font(.caption.monospaced())
                            .lineLimit(1)
                            .truncationMode(.middle)
                    }
                    .frame(maxWidth: .infinity, alignment: .leading)
                    Button {
                        focusedField = nil
                        UIPasteboard.general.string = item.value
                        showToast("已复制 API Key")
                    } label: {
                        Image(systemName: "doc.on.doc")
                            .frame(minWidth: 40, minHeight: 44)
                            .contentShape(Rectangle())
                    }
                    .accessibilityLabel("复制" + item.name)
                    .buttonStyle(.borderless)
                    Button("编辑") {
                        focusedField = nil
                        editingKey = item
                    }
                    .buttonStyle(.bordered)
                    .fixedSize(horizontal: true, vertical: false)
                    Toggle("启用" + item.name, isOn: Binding(
                        get: { item.enabled },
                        set: { enabled in
                            var updated = container.config.accessKeys
                            guard let i = updated.firstIndex(where: { $0.id == item.id }) else { return }
                            updated[i].enabled = enabled
                            if let problem = LocalAccessKey.problem(updated, required: true) {
                                showToast(problem)
                            } else {
                                container.updateConfig { $0.setAccessKeys(updated) }
                            }
                        }
                    ))
                    .labelsHidden()
                    .fixedSize()
                }
                .listRowBackground(AppTheme.surface)
            }
            Button("添加 API Key", systemImage: "plus") {
                focusedField = nil
                var n = keys.count + 1
                while keys.contains(where: { $0.name == "API Key \(n)" }) { n += 1 }
                editingKey = LocalAccessKey(name: keys.isEmpty ? LocalAccessKey.defaultName : "API Key \(n)")
            }
            .listRowBackground(AppTheme.surface)
        } header: {
            Text("API Key")
        }
    }

    private var modelListSection: some View {
        Section {
            Toggle("列出思考档位后缀", isOn: $container.config.modelListing.thinking)
                .listRowBackground(AppTheme.surface)
            Toggle("列出 Google 搜索后缀", isOn: $container.config.modelListing.search)
                .listRowBackground(AppTheme.surface)
            if container.config.modelListing.thinking && container.config.modelListing.search {
                Toggle("列出组合后缀", isOn: $container.config.modelListing.combined)
                    .listRowBackground(AppTheme.surface)
            }
        } header: {
            Text("模型列表")
        } footer: {
            Text("仅影响客户端拉取的模型列表。关闭后仍可手动使用后缀。")
        }
    }

    private var tunnelSection: some View {
        Section("隧道") {
            NavigationLink(value: SettingsRoute.tunnel) {
                SettingsRowContent(icon: "globe", title: "Cloudflare Tunnel", summary: tunnelRowSummary)
            }
            .listRowBackground(AppTheme.surface)
        }
    }

    private var tunnelRowSummary: SettingsSummary {
        guard container.config.cloudflareTunnelEnabled else {
            return SettingsSummary(text: "未开启")
        }
        guard server.isRunning else {
            return SettingsSummary(text: "等待服务")
        }
        if tunnel.status.routingError != nil { return SettingsSummary(text: "隧道配置错误", tone: .danger, showDot: true) }
        switch tunnel.status.phase {
        case .connected:
            let suffix = tunnel.status.targetConnections > 1
                ? " \(tunnel.status.activeConnections)/\(tunnel.status.targetConnections)"
                : ""
            return SettingsSummary(text: "已连接\(suffix)", tone: .positive, showDot: true, monospacedDigits: true)
        case .connecting:
            return SettingsSummary(text: "连接中", tone: .warning, showDot: true)
        case .reconnecting:
            return SettingsSummary(text: "重连中", tone: .warning, showDot: true)
        case .failed:
            return SettingsSummary(text: "连接失败", tone: .danger, showDot: true)
        case .stopped:
            return SettingsSummary(text: "等待服务")
        }
    }

    private func applyPort() {
        let input = portDraft.trimmingCharacters(in: .whitespacesAndNewlines)
        guard let port = UInt16(input), port > 1024 else {
            focusedField = nil
            portDraft = String(container.config.port)
            showToast("请输入大于 1024 的有效端口号")
            return
        }
        guard container.updateConfig({ $0.port = port }) else { return }
        focusedField = nil
        portDraft = String(port)
        showToast("已更新端口为 \(port)")
    }

    private func showToast(_ message: String) {
        withAnimation(.snappy) { toastMessage = TransientMessage(text: message) }
    }
}

// MARK: - Level-3: Cloudflare Tunnel

private struct SettingsTunnelView: View {
    @EnvironmentObject private var container: AppContainer
    @EnvironmentObject private var server: LocalHTTPServer
    @EnvironmentObject private var tunnel: CloudflareTunnelClient

    @State private var showsTunnelTokenEditor = false
    @State private var toastMessage: TransientMessage?

    private var currentAPIKey: String { LocalAPIKey.normalized(container.config.localAPIKey) }

    var body: some View {
        Form {
            statusSection
            tokenSection
            connectionSection
        }
        .tint(AppTheme.accent)
        .scrollContentBackground(.hidden)
        .background(AppTheme.background.ignoresSafeArea())
        .navigationTitle("Cloudflare Tunnel")
        .navigationBarTitleDisplayMode(.inline)
        .navigationDestination(isPresented: $showsTunnelTokenEditor) {
            CloudflareTunnelEditorView(token: container.cloudflareTunnelToken, port: container.config.port) { rawInput in
                try container.saveCloudflareTunnelToken(rawInput)
                showToast(rawInput.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty ? "已清除 Tunnel Token" : "已保存 Tunnel Token")
            }
        }
        .gatewayToast($toastMessage)
    }

    private var statusSection: some View {
        Section {
            VStack(alignment: .leading, spacing: 8) {
                Toggle("启用 Cloudflare Tunnel", isOn: Binding(
                    get: { container.config.cloudflareTunnelEnabled },
                    set: { enabled in
                        if !enabled {
                            container.config.cloudflareTunnelEnabled = false
                        } else if !container.hasValidCloudflareTunnelToken {
                            showToast("请先配置 Tunnel Token")
                            showsTunnelTokenEditor = true
                        } else if currentAPIKey.isEmpty {
                            if container.updateConfig({
                                $0.setAccessKeys([LocalAccessKey(name: LocalAccessKey.defaultName)])
                                $0.cloudflareTunnelEnabled = true
                            }) {
                                showToast("已开启公网隧道并自动生成 API Key")
                            }
                        } else {
                            container.config.cloudflareTunnelEnabled = true
                        }
                    }
                ))
                if container.config.cloudflareTunnelEnabled {
                    tunnelStatusRow
                }
            }
            .listRowBackground(AppTheme.surface)
        } header: {
            Text("隧道状态")
        } footer: {
            Text("通过自己的 Cloudflare Tunnel 提供公网 HTTPS 访问（需先设置 API Key）。")
        }
    }

    private var tunnelStatusRow: some View {
        let connSummary = tunnel.status.targetConnections > 1
            ? "（\(tunnel.status.activeConnections)/\(tunnel.status.targetConnections)）"
            : ""
        let publicURL = tunnel.status.publicURL(running: server.isRunning && !server.isStarting)
        let statusText: String = {
            guard server.isRunning else { return "本地服务启动后自动连接" }
            if let error = tunnel.status.routingError { return "路由配置错误，已暂停转发 · \(error)" }
            switch tunnel.status.phase {
            case .connected:
                let address = publicURL ?? tunnel.status.wildcardHint ?? "请在 Cloudflare 配置公网域名"
                return "已连接\(connSummary) · \(tunnel.status.location) · \(address)"
            case .failed:
                return tunnel.status.error ?? "连接失败"
            default:
                if let err = tunnel.status.error, !err.isEmpty {
                    return "\(tunnel.status.phase.label) · \(err)"
                }
                return "\(tunnel.status.phase.label)…"
            }
        }()
        return HStack(spacing: 8) {
            Text(statusText)
                .font(.footnote)
                .foregroundStyle((tunnel.status.routingError != nil || tunnel.status.phase == .failed) && server.isRunning ? AppTheme.danger : AppTheme.textSecondary)
                .frame(maxWidth: .infinity, alignment: .leading)
            if let publicURL {
                Button("复制公网地址", systemImage: "doc.on.doc") {
                    UIPasteboard.general.string = publicURL
                    showToast("已复制公网地址")
                }
                .labelStyle(.iconOnly)
                .buttonStyle(.borderless)
            } else if server.isRunning, (tunnel.status.phase == .failed || tunnel.status.phase == .reconnecting) {
                Button("重试") {
                    container.retryCloudflareTunnel()
                }
                .buttonStyle(.bordered)
            }
        }
    }

    private var tokenSection: some View {
        Section {
            HStack {
                VStack(alignment: .leading, spacing: 5) {
                    Text("Tunnel Token")
                    Text(container.hasValidCloudflareTunnelToken ? maskedTunnelToken(container.cloudflareTunnelToken) : "未配置")
                        .foregroundStyle(.secondary)
                        .font(container.hasValidCloudflareTunnelToken ? .system(.body, design: .monospaced) : .body)
                }
                Spacer()
                Button(container.hasValidCloudflareTunnelToken ? "编辑" : "配置") {
                    showsTunnelTokenEditor = true
                }
                .buttonStyle(.bordered)
            }
            .listRowBackground(AppTheme.surface)
        } header: {
            Text("隧道凭据")
        } footer: {
            Text(verbatim: "请在 Cloudflare 后台将公网域名指向 http://127.0.0.1:\(container.config.port)。")
        }
    }

    private var connectionSection: some View {
        Section {
            Picker("隧道连接数", selection: $container.config.cloudflareTunnelConnections) {
                Text("1 条（默认）").tag(1)
                Text("2 条").tag(2)
                Text("3 条").tag(3)
                Text("4 条").tag(4)
            }
            .listRowBackground(AppTheme.surface)

            Toggle("隧道首包前保活", isOn: $container.config.tunnelPreHeaderKeepaliveEnabled)
                .listRowBackground(AppTheme.surface)
        } header: {
            Text("连接参数")
        } footer: {
            Text("「隧道连接数」默认 1 条更省电，增加连接数更稳定。「隧道首包前保活」仅对隧道流式请求生效，等待首包时间较长时提前保活，防止 Cloudflare 超时断开。")
        }
    }

    private func showToast(_ message: String) {
        withAnimation(.snappy) { toastMessage = TransientMessage(text: message) }
    }

    private func maskedTunnelToken(_ token: String) -> String {
        let trimmed = token.trimmingCharacters(in: .whitespacesAndNewlines)
        guard trimmed.count > 12 else { return "••••••••" }
        return "\(trimmed.prefix(6))••••\(trimmed.suffix(4))"
    }
}

// MARK: - Level-2: 后台运行

private struct SettingsBackgroundView: View {
    @EnvironmentObject private var container: AppContainer
    @EnvironmentObject private var server: LocalHTTPServer
    @EnvironmentObject private var keepAlive: BackgroundKeepAlive
    @Environment(\.openURL) private var openURL

    private static let locationPrivacyMessage = "使用定位服务进行后台保活需要定位权限。应用不会使用或发送您的位置信息。"

    var body: some View {
        let location = keepAlive.location
        let selected = container.config.keepAliveMode
        Form {
            Section {
                VStack(alignment: .leading, spacing: 8) {
                    Toggle("后台保持运行", isOn: Binding(
                        get: { container.config.keepAliveEnabled },
                        set: { container.setKeepAliveEnabledByUser($0) }
                    ))
                    LabeledContent("运行状态") {
                        DotStatusText(title: keepAliveStatus, color: keepAlive.isRunning ? AppTheme.success : AppTheme.textMuted)
                    }
                    .font(.subheadline)
                    if let error = selected == .location ? location.lastError : keepAlive.lastError, !error.isEmpty {
                        Text(error)
                            .font(.caption)
                            .foregroundStyle(AppTheme.danger)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                }
                .listRowBackground(AppTheme.surface)

                FunctionChoices(
                    options: KeepAliveMode.allCases,
                    selection: Binding(
                        get: { container.config.keepAliveMode },
                        set: { container.setKeepAliveModeByUser($0) }
                    ),
                    title: \.displayName,
                    icon: keepAliveIcon
                )
                .padding(.vertical, 4)
                .listRowBackground(AppTheme.surface)

                if selected == .location {
                    VStack(alignment: .leading, spacing: 8) {
                        LabeledContent("定位权限") {
                            Text(location.authorizationDescription)
                                .foregroundStyle(AppTheme.textSecondary)
                        }
                        if location.needsSystemSettingsUpgrade && !location.locationServicesDisabled {
                            Button("打开系统设置", action: openAppSettings)
                                .buttonStyle(.borderless)
                        } else if !location.isAuthorized && !location.locationServicesDisabled {
                            Button("授予定位权限", action: container.requestLocationKeepAliveAuthorization)
                                .disabled(!container.canShowLocationPrivacyHelp || location.isAwaitingAuthorization)
                                .buttonStyle(.borderless)
                        }
                    }
                    .listRowBackground(AppTheme.surface)

                    Button("定位隐私说明", action: container.showLocationPrivacyHelp)
                        .disabled(!container.canShowLocationPrivacyHelp)
                        .listRowBackground(AppTheme.surface)
                } else if selected == .pictureInPicture, keepAlive.videoLayer != nil {
                    Button("进入画中画", systemImage: "pip.enter") {
                        keepAlive.startPictureInPicture()
                    }
                    .disabled(!keepAlive.canStartPictureInPicture || keepAlive.isStarting || keepAlive.isRunning)
                    .listRowBackground(AppTheme.surface)
                }
            } header: {
                Text("后台保活")
            } footer: {
                Text(keepAliveExplanation(selected))
            }
        }
        .tint(AppTheme.accent)
        .scrollContentBackground(.hidden)
        .background(AppTheme.background.ignoresSafeArea())
        .navigationTitle("后台运行")
        .navigationBarTitleDisplayMode(.inline)
        .alert(container.locationAlert?.title ?? "", isPresented: Binding(
            get: { container.locationAlert != nil },
            set: { if !$0 { container.locationAlert = nil } }
        ), presenting: container.locationAlert) { alert in
            switch alert {
            case .disclosure(let action):
                Button("继续使用") { container.acceptLocationDisclosure(action) }
                Button("不使用", role: .cancel) {}
            case .privacyHelp:
                Button("返回", role: .cancel) {}
            case .permission(let servicesDisabled):
                if servicesDisabled {
                    Button("好", role: .cancel) {}
                } else {
                    Button("去系统设置", action: openAppSettings)
                    Button("取消", role: .cancel) {}
                }
            }
        } message: { alert in
            switch alert {
            case .disclosure, .privacyHelp:
                Text(Self.locationPrivacyMessage)
            case .permission(let servicesDisabled):
                Text(servicesDisabled
                     ? "请在系统设置的「隐私与安全性」中打开「定位服务」。"
                     : "请打开系统设置，将本 App 的定位权限设为「使用 App 期间」。")
            }
        }
    }

    private func openAppSettings() {
        guard let url = URL(string: UIApplication.openSettingsURLString) else { return }
        openURL(url)
    }

    private var keepAliveStatus: String {
        if keepAlive.location.isAwaitingAuthorization { return "等待授权" }
        if keepAlive.isRunning { return "运行中" }
        if keepAlive.isStarting { return "正在启动" }
        if keepAlive.isWaitingForForeground { return "回到前台后重试" }
        if container.config.keepAliveEnabled && !server.isRunning && !server.isStarting { return "等待服务运行" }
        if keepAlive.canStartPictureInPicture { return "切到后台可自动开启" }
        if keepAlive.videoLayer != nil { return "正在准备画中画" }
        return "未运行"
    }

    private func keepAliveIcon(_ mode: KeepAliveMode) -> String {
        switch mode {
        case .silentAudio: return "speaker.wave.2"
        case .pictureInPicture: return "pip"
        case .location: return "location"
        }
    }

    private func keepAliveExplanation(_ mode: KeepAliveMode) -> String {
        switch mode {
        case .silentAudio: return "播放无声音频以维持后台运行。"
        case .pictureInPicture: return "切到后台时可以自动开启画中画。"
        case .location: return "使用定位服务维持后台运行。"
        }
    }
}

// MARK: - Level-2: 签名与重试

private struct SettingsSigningRetryView: View {
    private enum Field: Hashable { case retryCount, retryInterval }

    @EnvironmentObject private var container: AppContainer
    @FocusState private var focusedField: Field?

    @State private var confirmReset = false
    @State private var retryCountDraft = ""
    @State private var retryIntervalDraft = ""
    @State private var toastMessage: TransientMessage?

    var body: some View {
        Form {
            signerSection
            retrySection
            switchingSection
            coolingSection
            attemptSection
        }
        .tint(AppTheme.accent)
        .scrollContentBackground(.hidden)
        .background(AppTheme.background.ignoresSafeArea())
        .scrollDismissesKeyboard(.interactively)
        .navigationTitle("签名与重试")
        .navigationBarTitleDisplayMode(.inline)
        .toolbar {
            if focusedField != nil {
                ToolbarItem(placement: .topBarTrailing) {
                    Button("完成") { focusedField = nil }
                }
            }
        }
        .onSubmit { focusedField = nil }
        .onChange(of: focusedField) { previous, _ in
            finishEditing(previous)
        }
        .onDisappear {
            finishEditing(focusedField)
            focusedField = nil
        }
        .gatewayToast($toastMessage)
    }

    private var signerSection: some View {
        Section {
            Picker("签名模式", selection: $container.config.signerMode) {
                ForEach(SignerMode.allCases) { mode in
                    Text(mode.displayName).tag(mode)
                }
            }
            .listRowBackground(AppTheme.surface)

            if container.config.signerMode == .fullPage {
                Stepper(value: $container.config.maxActiveWebViews, in: ProxyConfig.activeWebViewRange) {
                    LabeledContent("最大活跃网页数", value: "\(container.config.maxActiveWebViews) 个")
                }
                .listRowBackground(AppTheme.surface)
            }
        } header: {
            Text("签名模式")
        } footer: {
            Text(container.config.signerMode == .waaBridge
                 ? "轻量模式只运行签名脚本，内存占用更低，支持并发多账号。"
                 : "完整网页兼容模式会在后台保持 AI Studio 网页实例，可按需调整最大活跃网页数。")
        }
    }

    private var retrySection: some View {
        let config = container.config
        return Section {
            Toggle("同账号重试", isOn: $container.config.autoRetryEnabled)
            if config.autoRetryEnabled {
                retryNumberRow(
                    "重试次数", unit: "次", field: .retryCount, draft: $retryCountDraft,
                    value: $container.config.autoRetryCount, range: ProxyConfig.autoRetryCountRange
                )
                retryNumberRow(
                    "重试间隔", unit: "毫秒", field: .retryInterval, draft: $retryIntervalDraft,
                    value: $container.config.autoRetryIntervalMilliseconds,
                    range: ProxyConfig.autoRetryIntervalMillisecondsRange, step: 100
                )
                Picker("间隔策略", selection: $container.config.retryPolicy.interval) {
                    ForEach(RetryInterval.allCases, id: \.self) { Text($0.label).tag($0) }
                }
            }
        } header: {
            Text("自动重试")
        } footer: {
            if config.autoRetryEnabled {
                let waits = (1...min(3, max(1, config.autoRetryCount))).map {
                    String(config.retryPolicy.waitMs(base: config.autoRetryIntervalMilliseconds, number: $0) ?? 0)
                }.joined(separator: "、")
                Text("每个账号最多重试 \(config.autoRetryCount) 次，\(config.autoRetryCount > 3 ? "前三次" : "")依次等待 \(waits) 毫秒。")
            }
        }
        .listRowBackground(AppTheme.surface)
    }

    @ViewBuilder private var switchingSection: some View {
        let policy = container.config.retryPolicy
        Section {
            Toggle("失败后自动切号", isOn: $container.config.retryPolicy.switchAccounts)
            if policy.switchAccounts {
                RetryLimitRow(title: "最多尝试账号数", value: $container.config.retryPolicy.maxAccounts,
                              unit: "个", range: 2...9999, presets: [2, 3, 5, 10])
            }
        } header: {
            Text("账号切换")
        } footer: {
            Text(policy.switchAccounts ? "按调度顺序切换，首次选中的账号也计入上限。" : "同一次调用只使用一个账号。")
        }
        .listRowBackground(AppTheme.surface)
        Section {
            NavigationLink {
                SettingsRetryRulesView()
            } label: {
                LabeledContent("处理策略", value: policy.rules.isEmpty ? "默认" : "已自定义")
            }
            Toggle("认证失败时刷新会话", isOn: $container.config.retryPolicy.refresh)
        } header: {
            Text("错误处理")
        } footer: {
            if policy.refresh { Text("一次调用中，每个账号最多刷新一次会话。") }
        }
        .listRowBackground(AppTheme.surface)
    }

    private var coolingSection: some View {
        Section {
            Toggle("额度耗尽后自动冷却", isOn: $container.config.retryPolicy.dailyCooldown)
            RetryLimitRow(title: "其他限流", value: $container.config.retryPolicy.rateSeconds, unit: "秒",
                          range: 1...86_400, presets: [10, 30, 60, 300], zero: "不冷却")
            RetryLimitRow(title: "上游服务异常", value: $container.config.retryPolicy.serviceSeconds, unit: "秒",
                          range: 1...86_400, presets: [5, 15, 30, 60], zero: "不冷却")
        } header: {
            Text("自动冷却")
        } footer: {
            Text(container.config.retryPolicy.dailyCooldown
                 ? "每日额度耗尽后，暂停使用该账号的对应模型，直至额度刷新。关闭此项会解除已有的每日额度冷却。"
                 : "收到每日额度耗尽提示后，仍可使用该账号调用对应模型。")
        }
        .listRowBackground(AppTheme.surface)
    }

    @ViewBuilder private var attemptSection: some View {
        Section {
            RetryLimitRow(title: "总尝试次数上限", value: $container.config.retryPolicy.maxAttempts, unit: "次",
                          range: 1...9999, presets: [3, 5, 10, 20])
        } header: {
            Text("高级")
        } footer: {
            Text("包括首次尝试、重试、切号和刷新会话后的重发。自动续写不计入上限。")
        }
        .listRowBackground(AppTheme.surface)
        let config = container.config
        let defaults = ProxyConfig.default
        Section {
            Button("恢复默认重试与冷却设置") { focusedField = nil; confirmReset = true }
                .disabled(config.retryPolicy == defaults.retryPolicy && config.autoRetryEnabled == defaults.autoRetryEnabled
                          && config.autoRetryCount == defaults.autoRetryCount
                          && config.autoRetryIntervalMilliseconds == defaults.autoRetryIntervalMilliseconds)
                .alert("恢复默认重试与冷却设置？", isPresented: $confirmReset) {
                    Button("取消", role: .cancel) {}
                    Button("恢复默认") {
                        var next = container.config
                        next.retryPolicy = defaults.retryPolicy
                        next.autoRetryEnabled = defaults.autoRetryEnabled
                        next.autoRetryCount = defaults.autoRetryCount
                        next.autoRetryIntervalMilliseconds = defaults.autoRetryIntervalMilliseconds
                        container.config = next
                    }
                }
        }
        .listRowBackground(AppTheme.surface)
    }

    private func retryNumberRow(
        _ title: String, unit: String, field: Field, draft: Binding<String>,
        value: Binding<Int>, range: ClosedRange<Int>, step: Int = 1
    ) -> some View {
        let stepperValue = Binding(
            get: {
                if focusedField == field,
                   let number = Int(draft.wrappedValue.trimmingCharacters(in: .whitespacesAndNewlines)),
                   range.contains(number) {
                    return number
                }
                return value.wrappedValue
            },
            set: { number in
                if value.wrappedValue != number { value.wrappedValue = number }
                draft.wrappedValue = String(value.wrappedValue)
                focusedField = nil
            }
        )
        let increment: (() -> Void)? = stepperValue.wrappedValue < range.upperBound ? {
            stepperValue.wrappedValue = min(range.upperBound, stepperValue.wrappedValue + step)
        } : nil
        let decrement: (() -> Void)? = stepperValue.wrappedValue > range.lowerBound ? {
            stepperValue.wrappedValue = max(range.lowerBound, stepperValue.wrappedValue - step)
        } : nil

        return LabeledContent {
            HStack(spacing: 6) {
                TextField(title, text: draft)
                    .keyboardType(.numberPad)
                    .multilineTextAlignment(.trailing)
                    .monospacedDigit()
                    .frame(minWidth: 44)
                    .focused($focusedField, equals: field)
                Text(unit)
                    .foregroundStyle(.secondary)
                Stepper(title, onIncrement: increment, onDecrement: decrement)
                    .labelsHidden()
                    .controlSize(.small)
                    .accessibilityValue("\(stepperValue.wrappedValue) \(unit)")
            }
        } label: {
            Text(title)
            if focusedField == field {
                Text("范围 \(range.lowerBound)–\(range.upperBound) \(unit)").font(.caption).foregroundStyle(.secondary)
            }
        }
        .onChange(of: value.wrappedValue, initial: true) { _, number in
            if focusedField != field {
                draft.wrappedValue = String(number)
            }
        }
    }

    private func finishEditing(_ field: Field?) {
        switch field {
        case .retryCount:
            commitRetryNumber(
                "重试次数", unit: "次", draft: $retryCountDraft,
                value: $container.config.autoRetryCount, range: ProxyConfig.autoRetryCountRange
            )
        case .retryInterval:
            commitRetryNumber(
                "重试间隔", unit: "毫秒", draft: $retryIntervalDraft,
                value: $container.config.autoRetryIntervalMilliseconds, range: ProxyConfig.autoRetryIntervalMillisecondsRange
            )
        case .none:
            break
        }
    }

    private func commitRetryNumber(
        _ title: String, unit: String, draft: Binding<String>, value: Binding<Int>, range: ClosedRange<Int>
    ) {
        let input = draft.wrappedValue.trimmingCharacters(in: .whitespacesAndNewlines)
        if let number = Int(input), range.contains(number) {
            if value.wrappedValue != number { value.wrappedValue = number }
        } else if !input.isEmpty {
            withAnimation(.snappy) {
                toastMessage = TransientMessage(text: "\(title)范围为 \(range.lowerBound)–\(range.upperBound) \(unit)")
            }
        }
        draft.wrappedValue = String(value.wrappedValue)
    }
}

private struct RetryLimitRow: View {
    let title: String
    @Binding var value: Int
    let unit: String
    let range: ClosedRange<Int>
    let presets: [Int]
    var zero = "不限"
    @State private var custom = false
    @State private var input = ""

    private func label(_ n: Int) -> String { n == 0 ? zero : "\(n) \(unit)" }

    var body: some View {
        LabeledContent(title) {
            Menu {
                Picker(title, selection: $value) {
                    ForEach(Set([0, value] + presets).sorted(), id: \.self) { n in
                        Text(label(n)).tag(n)
                    }
                }
                Button("自定义…") {
                    input = value == 0 ? "" : String(value)
                    custom = true
                }
            } label: {
                HStack(spacing: 4) {
                    Text(label(value)).monospacedDigit()
                    Image(systemName: "chevron.up.chevron.down").font(.caption)
                }
            }
            .foregroundStyle(AppTheme.accent)
            .alert(title, isPresented: $custom) {
                TextField(title, text: $input).keyboardType(.numberPad)
                Button("取消", role: .cancel) {}
                Button("保存") {
                    if let n = Int(input), range.contains(n) { value = n }
                }
                .disabled(!range.contains(Int(input) ?? -1))
            } message: {
                Text("范围 \(range.lowerBound)–\(range.upperBound) \(unit)")
            }
        }
    }
}

private struct SettingsRetryRulesView: View {
    @EnvironmentObject private var container: AppContainer
    @State private var info: RetryCause?
    @State private var reset = false

    var body: some View {
        Form {
            Section {
                ForEach(RetryCause.allCases, id: \.self) { cause in
                    ruleRow(cause)
                }
            } header: {
                Text("按错误类型处理")
            } footer: {
                Text("仅在输出内容前重试或切号。没有其他可用账号时，返回错误。")
            }
            .listRowBackground(AppTheme.surface)
            Section {
                Button("恢复默认处理策略") { reset = true }
                    .disabled(container.config.retryPolicy.rules.isEmpty)
                    .alert("恢复默认处理策略？", isPresented: $reset) {
                        Button("取消", role: .cancel) {}
                        Button("恢复默认") { container.config.retryPolicy.rules.removeAll() }
                    }
            }
            .listRowBackground(AppTheme.surface)
        }
        .tint(AppTheme.accent)
        .scrollContentBackground(.hidden)
        .background(AppTheme.background.ignoresSafeArea())
        .navigationTitle("处理策略")
        .navigationBarTitleDisplayMode(.inline)
        .alert(info?.label ?? "", isPresented: Binding(get: { info != nil }, set: { if !$0 { info = nil } })) {
            Button("好", role: .cancel) {}
        } message: {
            Text(info?.explanation ?? "")
        }
    }

    private func ruleRow(_ cause: RetryCause) -> some View {
        let policy = container.config.retryPolicy
        let current = policy[cause]
        let canSend = policy.maxAttempts != 1
        let retry = canSend && current.retries && container.config.autoRetryEnabled
        let change = canSend && current.switches && policy.switchAccounts
        let effective: RetryAction = retry ? (change ? .retrySwitch : .retry) : (change ? .switchAccount : .stop)
        func label(_ action: RetryAction, refresh: Bool) -> String {
            if cause == .auth && refresh { return action.switches ? "刷新会话后切号" : "仅刷新会话" }
            if cause == .verify { return action.switches ? "标记并切号" : "标记并返回错误" }
            return action.label
        }
        let actual = label(effective, refresh: policy.refresh && canSend)
        let selected = label(current, refresh: policy.refresh)
        return VStack(alignment: .leading, spacing: 4) {
            HStack(spacing: 4) {
                Text(cause.label)
                Button { info = cause } label: { Image(systemName: "info.circle") }
                    .buttonStyle(.borderless)
                    .accessibilityLabel("\(cause.label)说明")
                Spacer(minLength: 4)
                Picker(cause.label, selection: Binding(
                    get: { container.config.retryPolicy[cause] }, set: { container.config.retryPolicy[cause] = $0 }
                )) {
                    ForEach(RetryAction.allCases.filter { cause.canRetry || !$0.retries }, id: \.self) { action in
                        Text(label(action, refresh: policy.refresh)).tag(action)
                    }
                }
                .labelsHidden()
                .pickerStyle(.menu)
            }
            if selected != actual { Text("当前生效 · \(actual)").font(.footnote).foregroundStyle(.secondary) }
        }
    }
}

// MARK: - Level-2: 数据（调用记录 / 运行日志 / 请求与响应）

private struct SettingsInvocationsView: View {
    @EnvironmentObject private var container: AppContainer

    var body: some View {
        Form {
            Section {
                Toggle("保留调用记录", isOn: $container.config.retainInvocationHistory)
                    .listRowBackground(AppTheme.surface)

                Picker("存储上限", selection: $container.config.invocationMaxStorageMB) {
                    ForEach([10, 20, 50, 100, 200, 500], id: \.self) { size in
                        Text("\(size) MB").tag(size)
                    }
                }
                .listRowBackground(AppTheme.surface)

                Picker("保留时间", selection: $container.config.invocationRetentionDays) {
                    ForEach([7, 30, 90, 180], id: \.self) { days in
                        Text("\(days) 天").tag(days)
                    }
                }
                .listRowBackground(AppTheme.surface)
            } header: {
                Text("保存策略")
            } footer: {
                Text("本周期调用按额度刷新周期统计。关闭后，新记录仅在本次 App 启动期间可见。超过保留时间或存储上限的旧记录会自动清理。")
            }

            Section("存储占用") {
                InvocationStorageUsage(
                    store: container.invocations,
                    limitMB: container.config.invocationMaxStorageMB
                )
            }
        }
        .tint(AppTheme.accent)
        .scrollContentBackground(.hidden)
        .background(AppTheme.background.ignoresSafeArea())
        .navigationTitle("调用记录")
        .navigationBarTitleDisplayMode(.inline)
    }
}

private struct SettingsLogsView: View {
    @EnvironmentObject private var container: AppContainer
    @State private var showsClearConfirmation = false
    @State private var toastMessage: TransientMessage?

    var body: some View {
        Form {
            Section {
                Toggle("保留运行日志", isOn: $container.config.retainRuntimeLogs)
                    .listRowBackground(AppTheme.surface)

                Picker("存储上限", selection: $container.config.runtimeLogMaxStorageMB) {
                    ForEach([20, 50, 100, 200, 500, 1_024], id: \.self) { size in
                        Text("\(size) MB").tag(size)
                    }
                }
                .listRowBackground(AppTheme.surface)

                Picker("保留时间", selection: $container.config.runtimeLogRetentionDays) {
                    ForEach([1, 7, 14, 30, 60, 90], id: \.self) { days in
                        Text("\(days) 天").tag(days)
                    }
                }
                .listRowBackground(AppTheme.surface)
            } header: {
                Text("保存策略")
            } footer: {
                Text("按 App 启动批次保存。关闭后，新日志仅在本次 App 启动期间可见。超过保留时间或存储上限的旧日志会自动清理。")
            }

            Section("存储占用") {
                RuntimeLogStorageUsage(
                    logger: container.logger,
                    limitMB: container.config.runtimeLogMaxStorageMB
                ) {
                    showsClearConfirmation = true
                }
            }
        }
        .tint(AppTheme.accent)
        .scrollContentBackground(.hidden)
        .background(AppTheme.background.ignoresSafeArea())
        .navigationTitle("运行日志")
        .navigationBarTitleDisplayMode(.inline)
        .confirmationDialog("清空运行日志？", isPresented: $showsClearConfirmation, titleVisibility: .visible) {
            Button("清空运行日志", role: .destructive) {
                Task {
                    let cleared = await container.logger.clearAll()
                    withAnimation(.snappy) {
                        toastMessage = TransientMessage(text: cleared ? "已清空运行日志" : "有运行日志未能清空")
                    }
                }
            }
            Button("取消", role: .cancel) {}
        } message: {
            Text("将清空本次和历史启动批次的运行日志。")
        }
        .gatewayToast($toastMessage)
    }
}

private struct SettingsCapturesView: View {
    @EnvironmentObject private var container: AppContainer
    @State private var showsClearConfirmation = false
    @State private var toastMessage: TransientMessage?

    var body: some View {
        Form {
            Section {
                Toggle("保存请求与响应", isOn: $container.config.rawCaptureEnabled)
                    .listRowBackground(AppTheme.surface)

                if container.config.rawCaptureEnabled {
                    Toggle(isOn: $container.config.keepReceiving) {
                        VStack(alignment: .leading, spacing: 4) {
                            Text("客户端断开后继续接收")
                            Text("仅接收已发出的请求，最多 10 分钟，仍可能消耗额度。客户端主动停止也可能触发。")
                                .font(.caption).foregroundStyle(AppTheme.textSecondary)
                        }
                    }
                    .listRowBackground(AppTheme.surface)
                }
                Picker("存储上限", selection: $container.config.rawCaptureMaxStorageMB) {
                    ForEach([5, 10, 20, 50, 100, 200, 500, 1_024], id: \.self) { size in
                        Text("\(size) MB").tag(size)
                    }
                }
                .listRowBackground(AppTheme.surface)

                Picker("保留时间", selection: $container.config.rawCaptureRetentionHours) {
                    Text("1 小时").tag(1)
                    Text("6 小时").tag(6)
                    Text("24 小时").tag(24)
                    Text("3 天").tag(72)
                    Text("7 天").tag(168)
                    Text("14 天").tag(336)
                    Text("30 天").tag(720)
                }
                .listRowBackground(AppTheme.surface)
            } header: {
                Text("保存策略")
            } footer: {
                Text("开启后保存请求与响应报文，可在「记录 → 请求与响应」查看。超过存储或保留上限时，最旧的记录会自动清理。")
            }

            Section("存储占用") {
                RawCaptureStorageUsage(
                    store: container.rawCaptures,
                    limitMB: container.config.rawCaptureMaxStorageMB
                ) {
                    showsClearConfirmation = true
                }
            }
        }
        .tint(AppTheme.accent)
        .scrollContentBackground(.hidden)
        .background(AppTheme.background.ignoresSafeArea())
        .navigationTitle("请求与响应")
        .navigationBarTitleDisplayMode(.inline)
        .confirmationDialog("清空请求和响应数据？", isPresented: $showsClearConfirmation, titleVisibility: .visible) {
            Button("清空请求和响应数据", role: .destructive) {
                Task {
                    let success = await container.rawCaptures.clearAll()
                    withAnimation(.snappy) {
                        toastMessage = TransientMessage(text: success ? "已清空请求和响应数据" : "未能全部清空请求和响应数据，请重试")
                    }
                }
            }
            Button("取消", role: .cancel) {}
        }
        .gatewayToast($toastMessage)
    }
}

// MARK: - Level-2: 关于

private struct SettingsAboutView: View {
    @EnvironmentObject private var updateChecker: AppUpdateChecker

    private var appVersionText: String {
        let version = Bundle.main.gatewayShortVersion ?? "0.1.0"
        let build = Bundle.main.infoDictionary?["CFBundleVersion"] as? String ?? "1"
        return "v\(version) (\(build))"
    }

    var body: some View {
        Form {
            Section("应用信息") {
                LabeledContent("GG Gateway", value: appVersionText)
                    .monospacedDigit()
                    .listRowBackground(AppTheme.surface)

                if let repositoryURL = updateChecker.repositoryURL {
                    Link(destination: repositoryURL) {
                        HStack(spacing: 10) {
                            GitHubMarkIcon()
                                .fill(Color.primary)
                                .frame(width: 18, height: 18)
                            Text("GitHub")
                                .foregroundStyle(Color.primary)
                            Spacer()
                            Image(systemName: "arrow.up.right")
                                .font(.footnote.weight(.semibold))
                                .foregroundStyle(AppTheme.textSecondary)
                        }
                    }
                    .alignmentGuide(.listRowSeparatorLeading) { $0[.leading] }
                    .listRowBackground(AppTheme.surface)
                }
            }

            if updateChecker.isEnabled {
                Section("软件更新") {
                    Toggle("自动检查更新", isOn: $updateChecker.autoCheckEnabled)
                        .listRowBackground(AppTheme.surface)

                    VStack(alignment: .leading, spacing: 10) {
                        Button {
                            Task { await updateChecker.check(manual: true) }
                        } label: {
                            HStack {
                                Text("检查更新")
                                Spacer()
                                switch updateChecker.status {
                                case .checking:
                                    ProgressView()
                                case .current:
                                    Text("已是最新版本").foregroundStyle(AppTheme.textSecondary)
                                case .failed:
                                    Text("检查失败").foregroundStyle(AppTheme.textSecondary)
                                case let .available(version, _, isSkipped, checkFailed):
                                    Text(checkFailed ? "检查失败" : (isSkipped ? "已跳过 v\(version)" : "发现新版本 v\(version)"))
                                        .foregroundStyle(!checkFailed && !isSkipped ? AppTheme.accent : AppTheme.textSecondary)
                                case .idle:
                                    EmptyView()
                                }
                            }
                            .contentShape(Rectangle())
                        }
                        .buttonStyle(.borderless)
                        .disabled(updateChecker.status == .checking)

                        if case let .available(version, url, _, _) = updateChecker.status {
                            Link(destination: url) {
                                Label("查看新版 v\(version)", systemImage: "arrow.up.right.square")
                            }
                            .buttonStyle(.borderless)
                        }
                    }
                    .listRowBackground(AppTheme.surface)
                }
            }
        }
        .tint(AppTheme.accent)
        .scrollContentBackground(.hidden)
        .background(AppTheme.background.ignoresSafeArea())
        .navigationTitle("关于")
        .navigationBarTitleDisplayMode(.inline)
    }
}

// MARK: - Shared Settings Components

private struct SettingsRowIcon: View {
    let systemImage: String

    var body: some View {
        Image(systemName: systemImage)
            .font(.system(size: 15, weight: .medium))
            .foregroundStyle(AppTheme.accent)
            .frame(width: 30, height: 30)
            .background(AppTheme.accentSoft, in: RoundedRectangle(cornerRadius: 8, style: .continuous))
            .accessibilityHidden(true)
    }
}

private struct SettingsSummaryLabel: View {
    let summary: SettingsSummary

    var body: some View {
        HStack(spacing: 5) {
            if summary.showDot {
                Circle()
                    .fill(summary.tone.color)
                    .frame(width: 6, height: 6)
            }
            Text(summary.text)
                .font(summary.monospacedDigits ? .subheadline.monospacedDigit() : .subheadline)
                .fontWeight(summary.tone == .muted ? .regular : .medium)
                .foregroundStyle(summary.tone.color)
                .lineLimit(1)
                .truncationMode(.tail)
        }
    }
}

private struct SettingsRowContent: View {
    let icon: String
    let title: String
    let summary: SettingsSummary

    var body: some View {
        HStack(spacing: 12) {
            SettingsRowIcon(systemImage: icon)
            Text(title)
                .foregroundStyle(AppTheme.textPrimary)
                .lineLimit(1)
            Spacer(minLength: 8)
            SettingsSummaryLabel(summary: summary)
        }
    }
}

private func formatStorageMB(_ bytes: Int64) -> String {
    guard bytes > 0 else { return "0 MB" }
    let mb = max(0.01, Double(bytes) / (1024.0 * 1024.0))
    if mb < 10 {
        return String(format: "%.2f MB", locale: Locale(identifier: "en_US_POSIX"), mb)
    }
    return String(format: "%.1f MB", locale: Locale(identifier: "en_US_POSIX"), mb)
}

private struct InvocationSummaryValue: View {
    let store: InvocationStore
    let retained: Bool
    @State private var savedBytes: Int64 = 0

    var body: some View {
        SettingsSummaryLabel(summary: summary)
            .onReceive(store.$history.map { Int64($0.savedBytes) }.removeDuplicates()) { bytes in
                savedBytes = bytes
            }
    }

    private var summary: SettingsSummary {
        let size = formatStorageMB(savedBytes)
        if retained {
            return SettingsSummary(text: size, monospacedDigits: true)
        }
        return savedBytes > 0
            ? SettingsSummary(text: "仅本次 · \(size)", monospacedDigits: true)
            : SettingsSummary(text: "仅本次")
    }
}

private struct RuntimeLogSummaryValue: View {
    let logger: DiagnosticLogger
    let retained: Bool
    @State private var savedBytes: Int64 = 0

    var body: some View {
        SettingsSummaryLabel(summary: summary)
            .onReceive(logger.$history.map(\.totalBytes).removeDuplicates()) { bytes in
                savedBytes = bytes
            }
    }

    private var summary: SettingsSummary {
        let size = formatStorageMB(savedBytes)
        if retained {
            return SettingsSummary(text: size, monospacedDigits: true)
        }
        return savedBytes > 0
            ? SettingsSummary(text: "仅本次 · \(size)", monospacedDigits: true)
            : SettingsSummary(text: "仅本次")
    }
}

private struct RawCaptureSummaryValue: View {
    let store: RawTrafficStore
    let enabled: Bool
    @State private var totalBytes: Int64 = 0

    var body: some View {
        SettingsSummaryLabel(summary: summary)
            .onReceive(store.$totalBytes.removeDuplicates()) { bytes in
                totalBytes = bytes
            }
    }

    private var summary: SettingsSummary {
        let size = formatStorageMB(totalBytes)
        if enabled {
            return SettingsSummary(
                text: totalBytes > 0 ? "已开启 · \(size)" : "已开启",
                tone: .accent,
                showDot: true,
                monospacedDigits: true
            )
        }
        return totalBytes > 0
            ? SettingsSummary(text: "已关闭 · \(size)", monospacedDigits: true)
            : SettingsSummary(text: "已关闭")
    }
}

private struct StorageUsageRows: View {
    let savedCount: Int
    let savedBytes: Int64
    let limitMB: Int

    var body: some View {
        VStack(alignment: .leading, spacing: 10) {
            LabeledContent("已保存", value: "\(savedCount.formatted()) 条")
                .monospacedDigit()
            LabeledContent("已占用", value: "\(formatStorageMB(savedBytes)) / \(limitMB) MB")
                .monospacedDigit()
            StorageUsageBar(savedBytes: savedBytes, limitMB: limitMB)
        }
        .padding(.vertical, 2)
        .listRowBackground(AppTheme.surface)
    }
}

private struct StorageUsageBar: View {
    let savedBytes: Int64
    let limitMB: Int

    private var rawRatio: Double {
        guard savedBytes > 0 else { return 0 }
        let limitBytes = Double(max(1, limitMB)) * 1024.0 * 1024.0
        return Double(savedBytes) / limitBytes
    }

    private var clampedRatio: CGFloat {
        CGFloat(min(1, max(0, rawRatio)))
    }

    private var fillColor: Color {
        if rawRatio >= 0.95 { return AppTheme.danger }
        if rawRatio >= 0.80 { return AppTheme.warning }
        return AppTheme.accent
    }

    var body: some View {
        GeometryReader { proxy in
            let width = proxy.size.width
            ZStack(alignment: .leading) {
                Capsule(style: .continuous)
                    .fill(AppTheme.progressTrack)
                if clampedRatio > 0 {
                    Capsule(style: .continuous)
                        .fill(fillColor)
                        .frame(width: max(width * max(clampedRatio, 0.015), 4))
                }
            }
        }
        .frame(height: 6)
        .accessibilityHidden(true)
    }
}

private struct InvocationStorageUsage: View {
    let store: InvocationStore
    let limitMB: Int
    @State private var savedCount = 0
    @State private var savedBytes: Int64 = 0
    @State private var hasInMemoryLatest = false
    @State private var showsClear = false

    private struct UsageSnapshot: Equatable {
        let count: Int
        let bytes: Int
        let hasLatest: Bool
    }

    var body: some View {
        Group {
            StorageUsageRows(savedCount: savedCount, savedBytes: savedBytes, limitMB: limitMB)
            Button("清空调用记录", role: .destructive) { showsClear = true }
                .disabled(savedBytes == 0 && !hasInMemoryLatest)
                .listRowBackground(AppTheme.surface)
                .confirmationDialog("清空调用记录？", isPresented: $showsClear, titleVisibility: .visible) {
                    Button("清空调用记录", role: .destructive) { store.clear() }
                    Button("取消", role: .cancel) {}
                }
        }
        .onReceive(store.$history.map {
            UsageSnapshot(count: $0.savedCount, bytes: $0.savedBytes, hasLatest: !$0.latest.isEmpty)
        }.removeDuplicates()) { snapshot in
            savedCount = snapshot.count
            savedBytes = Int64(snapshot.bytes)
            hasInMemoryLatest = snapshot.hasLatest
        }
    }
}

private struct RuntimeLogStorageUsage: View {
    let logger: DiagnosticLogger
    let limitMB: Int
    let onClear: () -> Void
    @State private var savedCount = 0
    @State private var bytes: Int64 = 0
    @State private var hasLiveEntries = false

    private struct HistorySnapshot: Equatable {
        let count: Int
        let bytes: Int64
    }

    var body: some View {
        Group {
            StorageUsageRows(savedCount: savedCount, savedBytes: bytes, limitMB: limitMB)
            Button("清空运行日志", role: .destructive, action: onClear)
                .disabled(bytes == 0 && !hasLiveEntries)
                .listRowBackground(AppTheme.surface)
        }
        .onReceive(logger.$history.map {
            HistorySnapshot(count: $0.totalCount, bytes: $0.totalBytes)
        }.removeDuplicates()) { snapshot in
            savedCount = snapshot.count
            bytes = snapshot.bytes
        }
        .onReceive(logger.$entries.map { !$0.isEmpty }.removeDuplicates()) { hasLiveEntries = $0 }
    }
}

private struct RawCaptureStorageUsage: View {
    let store: RawTrafficStore
    let limitMB: Int
    let onClear: () -> Void
    @State private var savedCount = 0
    @State private var totalBytes: Int64 = 0

    var body: some View {
        Group {
            StorageUsageRows(savedCount: savedCount, savedBytes: totalBytes, limitMB: limitMB)
            Button("清空请求和响应数据", role: .destructive, action: onClear)
                .disabled(savedCount == 0 && totalBytes == 0)
                .listRowBackground(AppTheme.surface)
        }
        .onReceive(store.$summaries.map(\.count).removeDuplicates()) { savedCount = $0 }
        .onReceive(store.$totalBytes.removeDuplicates()) { totalBytes = $0 }
    }
}

// MARK: - Editors

private struct APIKeyEditorView: View {
    @Environment(\.dismiss) private var dismiss
    @EnvironmentObject private var container: AppContainer
    @State private var draft: LocalAccessKey
    @State private var deleting = false
    private let original: LocalAccessKey
    let adding: Bool
    let onSave: ([LocalAccessKey]) -> Bool

    init(item: LocalAccessKey, adding: Bool, onSave: @escaping ([LocalAccessKey]) -> Bool) {
        self.original = item
        _draft = State(initialValue: item)
        self.adding = adding
        self.onSave = onSave
    }

    var body: some View {
        let keys = container.config.accessKeys
        let remaining = keys.filter { $0.id != original.id }
        let required = container.config.allowLANAccess || container.config.cloudflareTunnelEnabled
        let value = LocalAPIKey.normalized(draft.value)
        let name = draft.name.trimmingCharacters(in: .whitespacesAndNewlines)
        let updated = LocalAccessKey(id: original.id, name: name, value: value, enabled: original.enabled)
        let next = adding ? keys + [updated] : keys.map { $0.id == updated.id ? updated : $0 }
        let error = name.isEmpty ? "请填写名称" : value.isEmpty ? "请填写 API Key"
            : value != original.value && value.utf8.count > 512 ? "API Key 不能超过 512 个字符"
            : LocalAccessKey.problem(next, required: required)
        let deleteError = LocalAccessKey.problem(remaining, required: required)
        Form {
            Section("名称") {
                TextField("名称", text: $draft.name)
                    .listRowBackground(AppTheme.surface)
            }
            Section {
                TextEditor(text: $draft.value)
                    .font(.body.monospaced())
                    .textInputAutocapitalization(.never)
                    .autocorrectionDisabled()
                    .frame(minHeight: 82)
                    .listRowBackground(AppTheme.surface)
                HStack {
                    Button("生成随机 Key", systemImage: "wand.and.stars") { draft.value = LocalAPIKey.generate() }
                    Spacer()
                    Button("复制", systemImage: "doc.on.doc") { UIPasteboard.general.string = value }
                        .disabled(value.isEmpty || !LocalAPIKey.isValid(value))
                }
                .buttonStyle(.borderless)
                .listRowBackground(AppTheme.surface)
            } header: {
                Text("API Key")
            } footer: {
                if let error { Text(error).foregroundStyle(AppTheme.danger) }
            }
            if !adding {
                Section {
                    Button("删除 API Key", role: .destructive) { deleting = true }
                        .disabled(deleteError != nil)
                        .listRowBackground(AppTheme.surface)
                        .confirmationDialog("删除 API Key？", isPresented: $deleting, titleVisibility: .visible) {
                            Button("删除", role: .destructive) {
                                if deleteError == nil && onSave(remaining) { dismiss() }
                            }
                            Button("取消", role: .cancel) {}
                        } message: {
                            Text(remaining.isEmpty ? "删除最后一个 API Key 后，本机应用无需 API Key 即可调用。"
                                : "使用此 API Key 的客户端将无法继续调用。")
                        }
                } footer: {
                    if let deleteError { Text(deleteError) }
                }
            }
        }
        .tint(AppTheme.accent)
        .scrollContentBackground(.hidden)
        .background(AppTheme.background.ignoresSafeArea())
        .navigationTitle(adding ? "添加 API Key" : "编辑 API Key")
        .navigationBarTitleDisplayMode(.inline)
        .toolbar(.hidden, for: .tabBar)
        .toolbar {
            ToolbarItem(placement: .topBarTrailing) {
                Button("保存") { if onSave(next) { dismiss() } }
                    .fontWeight(.semibold)
                    .disabled(error != nil)
            }
        }
    }
}

private struct CloudflareTunnelEditorView: View {
    @Environment(\.dismiss) private var dismiss
    @State private var draft: String
    @State private var errorMessage: String?
    let port: UInt16
    let onSave: (String) throws -> Void

    init(token: String, port: UInt16, onSave: @escaping (String) throws -> Void) {
        _draft = State(initialValue: token)
        self.port = port
        self.onSave = onSave
    }

    private var parsedPreview: CloudflareTunnelToken? {
        try? CloudflareTunnelToken.parse(draft)
    }

    var body: some View {
        Form {
            Section {
                TextEditor(text: $draft)
                    .font(.system(.footnote, design: .monospaced))
                    .textInputAutocapitalization(.never)
                    .autocorrectionDisabled()
                    .frame(minHeight: 140)
            } header: {
                Text("Tunnel Token")
            } footer: {
                Text(verbatim: "支持直接粘贴 Token（eyJ...）或完整 cloudflared 安装命令。请在 Cloudflare 后台将公网域名指向 http://127.0.0.1:\(port)；若代理客户端或节点开启了流量嗅探导致连不上，请跳过探测 h2.cftunnel.com、关闭覆盖目标地址，或将隧道边缘网段设为直连。")
            }

            if let parsed = parsedPreview {
                Section("识别结果") {
                    LabeledContent("Tunnel ID", value: parsed.tunnelID.uuidString.lowercased())
                        .font(.footnote.monospaced())
                }
            }

            if !draft.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                Section {
                    Button("清除 Token", role: .destructive) {
                        draft = ""
                    }
                }
            }
        }
        .navigationTitle("Cloudflare Tunnel")
        .navigationBarTitleDisplayMode(.inline)
        .toolbar(.hidden, for: .tabBar)
        .toolbar {
            ToolbarItem(placement: .topBarTrailing) {
                Button("保存") {
                    do {
                        try onSave(draft)
                        dismiss()
                    } catch {
                        errorMessage = error.localizedDescription
                    }
                }
                .fontWeight(.semibold)
                .disabled(!draft.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty && parsedPreview == nil)
            }
        }
        .alert("无法保存 Token", isPresented: Binding(
            get: { errorMessage != nil },
            set: { if !$0 { errorMessage = nil } }
        )) {
            Button("好", role: .cancel) {}
        } message: {
            Text(errorMessage ?? "")
        }
    }
}
