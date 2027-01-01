import SwiftUI

struct ReplayButton: View {
    @ObservedObject var replay: ResponseReplay
    let source: RawCaptureSummary
    @State private var preview: ReplaySelection?
    @State private var loading = false
    @State private var problem: String?

    var body: some View {
        if let meta = source.replay, meta.complete, meta.keyID != LocalAccessKey.local.id {
            Group {
                if let pending = replay.pending, pending.source.id == source.id {
                    Button { replay.cancel(pending.id) } label: {
                        Label("取消回放", systemImage: "xmark").frame(maxWidth: .infinity)
                    }
                } else {
                    Button {
                        guard !loading else { return }
                        loading = true
                        Task {
                            defer { loading = false }
                            do { preview = try await replay.preview(source) }
                            catch { problem = error.localizedDescription }
                        }
                    } label: {
                        Label(loading ? "正在读取…" : "回放响应", systemImage: "arrow.counterclockwise")
                            .frame(maxWidth: .infinity)
                    }
                    .disabled(loading)
                }
            }
            .font(.footnote.weight(.semibold))
            .buttonStyle(.bordered)
            .sheet(item: $preview) { item in
                ReplayPanel(replay: replay, item: item, waiting: false)
            }
            .alert("无法回放", isPresented: Binding(get: { problem != nil }, set: { if !$0 { problem = nil } })) {
                Button("好") { problem = nil }
            } message: { Text(problem ?? "") }
        }
    }
}

struct ReplayNotice: View {
    @ObservedObject var replay: ResponseReplay
    @State private var show = false

    var body: some View {
        if let item = replay.pending {
            HStack(spacing: 12) {
                Button { show = true } label: {
                    TimelineView(.periodic(from: .now, by: 1)) { _ in
                        let seconds = max(0, Int(ContinuousClock.now.duration(to: item.expires).components.seconds))
                        Label(String(format: "待回放  %d:%02d", seconds / 60, seconds % 60), systemImage: "arrow.counterclockwise")
                            .monospacedDigit().frame(maxWidth: .infinity)
                    }
                }
                Button("取消回放") { replay.cancel(item.id) }
            }
            .font(.subheadline.weight(.medium))
            .buttonStyle(.bordered)
            .sheet(isPresented: $show) { ReplayPanel(replay: replay, item: item, waiting: true) }
            .onDisappear { show = false }
        }
    }
}

struct ReplayBadge: View {
    @ObservedObject var replay: ResponseReplay
    let source: RawCaptureSummary
    var body: some View {
        if replay.pending?.source.id == source.id {
            GatewayTag(title: "待回放", color: AppTheme.accent)
        } else if source.httpStatus == 499 && source.replay?.complete == true {
            GatewayTag(title: "响应已保存", color: AppTheme.success)
        }
    }
}

struct ReplayUnavailable: View {
    let source: RawCaptureSummary
    var body: some View {
        if source.replay?.complete == false {
            Text("未保存完整的成功响应，无法回放")
                .font(.caption).foregroundStyle(AppTheme.textSecondary)
        }
    }
}

private struct ReplayPanel: View {
    @Environment(\.dismiss) private var dismiss
    @ObservedObject var replay: ResponseReplay
    let item: ReplaySelection
    let waiting: Bool
    @State private var problem: String?
    @State private var showingSource = false

    var body: some View {
        let source = item.source
        NavigationStack {
            ScrollView {
                VStack(alignment: .leading, spacing: 12) {
                    if !item.excerpt.isEmpty { Text(item.excerpt).lineLimit(3) }
                    Text(GatewayTime.fullDateTime(source.createdAt)).font(.caption).foregroundStyle(AppTheme.textSecondary)
                    VStack(alignment: .leading, spacing: 12) {
                        LabeledContent("API Key", value: item.keyName)
                        LabeledContent("模型", value: source.model)
                        LabeledContent("协议", value: source.protocolKind)
                        LabeledContent("返回方式", value: source.replay?.delivery.displayName ?? "")
                    }
                    .font(.subheadline).padding(14).background(AppTheme.surface, in: RoundedRectangle(cornerRadius: 16))
                    Text(waiting ? "等待下一条匹配的请求。" : "仅向下一条符合条件的请求回放一次，最长等待 5 分钟，原记录过期后自动取消。")
                        .font(.footnote).foregroundStyle(AppTheme.textSecondary)
                    if !waiting, let existing = replay.pending, existing.id == item.replaces {
                        Text("将替换待回放的 \(existing.source.model) · \(GatewayTime.fullDateTime(existing.source.createdAt))")
                            .font(.footnote)
                    }
                    if source.replay?.hasTools == true {
                        Text("响应包含工具调用，客户端可能再次执行。").font(.footnote).foregroundStyle(AppTheme.warning)
                    }
                    if let problem { Text(problem).font(.footnote).foregroundStyle(AppTheme.danger) }
                    HStack(spacing: 12) {
                        Button {
                            if waiting { replay.cancel(item.id) }
                            dismiss()
                        } label: {
                            Text(waiting ? "取消回放" : "取消").frame(maxWidth: .infinity)
                        }.tint(.secondary)
                        Button {
                            if waiting { showingSource = true; return }
                            do {
                                try replay.arm(item)
                                dismiss()
                            }
                            catch { problem = error.localizedDescription }
                        } label: {
                            Text(waiting ? "查看原记录" : (item.replaces == nil ? "确认回放" : "确认替换"))
                                .frame(maxWidth: .infinity)
                        }
                    }
                    .buttonStyle(.bordered).controlSize(.large)
                }
                .padding(16)
            }
            .background(AppTheme.background)
            .navigationTitle(waiting ? "待回放响应" : "回放响应")
            .navigationBarTitleDisplayMode(.inline)
            .navigationDestination(isPresented: $showingSource) { RawCaptureDetailView(summary: source) }
        }
        .onChange(of: replay.pending?.id) { _, id in
            if waiting && id != item.id { dismiss() }
        }
        .presentationDetents([.medium, .large])
        .presentationDragIndicator(.visible)
    }
}
