import Foundation
import SwiftUI
import UIKit

@main
struct GGGatewayApp: App {
    private let isTestHost: Bool = {
        let environment = ProcessInfo.processInfo.environment
        return environment["XCTestBundlePath"] != nil || environment["XCTestConfigurationFilePath"] != nil
    }()

    var body: some Scene {
        WindowGroup {
            if isTestHost {
                Color.clear
            } else {
                ApplicationRoot()
            }
        }
    }
}

private struct ApplicationRoot: View {
    @State private var state: ProxyConfigStore.State = .waitingForUnlock
    @State private var confirmation: ProxyConfigStore.Action?
    @State private var retryFailed = false
    @Environment(\.scenePhase) private var scenePhase

    var body: some View {
        Group {
            switch state {
            case .waitingForUnlock:
                ProgressView("请解锁设备以读取设置")
                    .onAppear { load() }
            case .needsRecovery(let hasBackup):
                recoveryView(hasBackup: hasBackup)
            case .ready(let config):
                LoadedApplication(config: config)
            }
        }
        .onChange(of: scenePhase) { _, phase in
            if phase == .active, case .waitingForUnlock = state { load() }
        }
        .onReceive(NotificationCenter.default.publisher(for: UIApplication.protectedDataDidBecomeAvailableNotification)) { _ in
            if case .waitingForUnlock = state { load() }
        }
    }

    private func load(_ action: ProxyConfigStore.Action = .read) {
        let result = ProxyConfigStore.shared.load(
            protectedDataAvailable: UIApplication.shared.isProtectedDataAvailable, action: action
        )
        if case .needsRecovery = state, case .needsRecovery = result { retryFailed = true }
        state = result
    }

    private func recoveryView(hasBackup: Bool) -> some View {
        ScrollView {
            VStack(spacing: 18) {
                Image(systemName: "exclamationmark.triangle")
                    .font(.system(size: 44))
                    .foregroundStyle(AppTheme.accent)
                    .accessibilityHidden(true)
                Text("无法读取本地设置").font(.title2.bold())
                Text("原设置已保留，账号不受影响。恢复设置前，服务和记录清理已暂停。")
                    .foregroundStyle(AppTheme.textSecondary)
                Button("重新读取") { load() }
                    .buttonStyle(.borderedProminent)
                if retryFailed {
                    Text("仍然无法读取设置。").font(.footnote).foregroundStyle(AppTheme.textSecondary)
                }
                if hasBackup {
                    Button("恢复上次可用的设置") { confirmation = .restore }
                        .buttonStyle(.bordered)
                }
                Button("重置设置", role: .destructive) { confirmation = .reset }
                    .buttonStyle(.bordered)
            }
            .multilineTextAlignment(.center)
            .frame(maxWidth: 360)
            .padding(28)
            .frame(maxWidth: .infinity)
        }
        .defaultScrollAnchor(.center)
        .background(AppTheme.background.ignoresSafeArea())
        .tint(AppTheme.accent)
        .controlSize(.large)
        .alert(confirmation == .reset ? "重置设置？" : "恢复上次可用的设置？",
               isPresented: Binding(get: { confirmation != nil }, set: { if !$0 { confirmation = nil } }),
               presenting: confirmation) { action in
            Button("取消", role: .cancel) {}
            if action == .reset {
                Button("重置", role: .destructive) { load(.reset) }
            } else {
                Button("恢复") { load(.restore) }
            }
        } message: { action in
            Text(action == .reset
                 ? "将恢复默认设置并生成新的 API Key。请在客户端更新 API Key。已登录的账号会保留。"
                 : "将使用上次保存的端口、API Key 和访问设置。请在启动服务前确认。")
        }
    }
}

private struct LoadedApplication: View {
    @StateObject private var container: AppContainer

    init(config: ProxyConfig) {
        _container = StateObject(wrappedValue: AppContainer(initialConfig: config))
    }
    @Environment(\.scenePhase) private var scenePhase

    var body: some View {
        RootView()
            .environmentObject(container)
            .environmentObject(container.quotaStore)
            .environmentObject(container.updateChecker)
            .environmentObject(container.server)
            .environmentObject(container.tunnel)
            .environmentObject(container.pool)
            .environmentObject(container.keepAlive)
            .environmentObject(container.logger)
            .environmentObject(container.rawCaptures)
            .environmentObject(container.invocations)
            .alert("未能保存设置", isPresented: $container.configSaveFailed) {
                Button("好", role: .cancel) {}
            } message: {
                Text("本次更改未生效，原设置已保留。请重试。如果问题持续，请重启 App 检查本地设置。")
            }
            .onChange(of: scenePhase, initial: true) { _, newPhase in
                if newPhase == .active {
                    container.handleDidBecomeActive()
                } else if newPhase == .background {
                    container.handleDidEnterBackground()
                }
            }
    }
}
