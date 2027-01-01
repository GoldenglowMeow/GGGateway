import Combine
import SwiftUI
import UIKit

struct LogsView: View {
    @EnvironmentObject private var container: AppContainer
    @EnvironmentObject private var logger: DiagnosticLogger
    @EnvironmentObject private var rawCaptures: RawTrafficStore

    @Binding var selectedSection: LogSection
    @Binding var invocationFilter: InvocationHistoryFilter
    @State private var clearTarget: LogClearTarget?
    @State private var captureGroups: [CaptureDay] = []
    @State private var loadedCaptureQuery: CaptureQuery?
    @State private var selectedCapture: RawCaptureSummary?
    @State private var selectedLevel: LevelFilter = .all
    @State private var captureFilter: CaptureFilter = .chat
    @State private var searchSection: LogSection
    @State private var isClosingSearch = false
    @State private var runtimeSearchText = ""
    @State private var captureSearchText = ""
    @State private var copiedHint: TransientMessage?
    @State private var selectedLaunchID: UUID?
    @State private var archive: ArchivedLogs?
    @State private var isExportingLogs = false
    @State private var exportedLogItem: ExportedLogFile?

    private struct ExportedLogFile: Identifiable {
        let id = UUID()
        let url: URL
        let count: Int
    }

    init(selectedSection: Binding<LogSection>, invocationFilter: Binding<InvocationHistoryFilter>) {
        _selectedSection = selectedSection
        _invocationFilter = invocationFilter
        _searchSection = State(initialValue: selectedSection.wrappedValue)
    }

    private struct RuntimeQuery: Hashable {
        let launchID: UUID
        let historyRevision: Int
        let filter: RuntimeLogFilter
    }

    private struct ArchivedLogs {
        let query: RuntimeQuery
        let generation = UUID()
        var liveBoundary: Int64?
        var entriesToShow = 300
        var page = RuntimeLogPage()
        var requestID: UUID?
    }

    private var accentColor: Color { AppTheme.accent }

    enum LogSection: String, CaseIterable, Identifiable {
        case calls = "调用记录"
        case captures = "请求与响应"
        case runtime = "运行日志"
        var id: String { rawValue }
    }

    enum CaptureFilter: String, CaseIterable, Identifiable {
        case chat = "对话请求"
        case control = "其他请求"
        case all = "全部"
        var id: String { rawValue }

        var category: RawCaptureCategory? {
            switch self {
            case .chat: return .chat
            case .control: return .control
            case .all: return nil
            }
        }
    }

    enum LevelFilter: String, CaseIterable, Identifiable {
        case all = "全部"
        case info = "INFO+"
        case warn = "WARN+"
        case error = "ERROR"
        var id: String { rawValue }

        func matches(_ level: LogLevel) -> Bool {
            switch self {
            case .all: return true
            case .info: return level != .debug
            case .warn: return level == .warn || level == .error
            case .error: return level == .error
            }
        }
    }

    private var previousLaunches: [RuntimeLogLaunch] {
        logger.history.launches.filter { $0.id != logger.archive.currentLaunch.id }
    }

    private var runtimeQuery: RuntimeQuery {
        RuntimeQuery(
            launchID: selectedLaunchID ?? logger.archive.currentLaunch.id,
            historyRevision: logger.history.revision,
            filter: RuntimeLogFilter(
                levels: Set(LogLevel.allCases.filter(selectedLevel.matches)),
                query: runtimeSearchText.trimmingCharacters(in: .whitespacesAndNewlines)
            )
        )
    }

    private var filteredEntries: [LogEntry] {
        let query = runtimeQuery
        let cutoff = Date().addingTimeInterval(-logLifetime)
        let saved = archive?.query == query ? (archive?.page.entries ?? []).filter { $0.timestamp >= cutoff } : []
        guard selectedLaunchID == nil else { return saved }
        let live = logger.entries.filter { $0.timestamp >= cutoff }
        let entries = live.reversed().filter(query.filter.matches)
        guard let firstID = live.first?.id else { return saved }
        return entries + saved.filter { $0.id < firstID }
    }

    private var logLifetime: TimeInterval {
        TimeInterval(max(1, container.config.runtimeLogRetentionDays)) * 86_400
    }

    private var archivedExpiration: Date? {
        guard selectedSection == .runtime, archive?.query == runtimeQuery else { return nil }
        return archive?.page.entries.lazy.map(\.timestamp).min()?.addingTimeInterval(logLifetime)
    }

    private var captureQuery: CaptureQuery {
        CaptureQuery(category: captureFilter.category, search: captureSearchText)
    }

    private func followCaptures(_ query: CaptureQuery) async {
        let (snapshots, continuation) = AsyncStream<[RawCaptureSummary]>.makeStream(bufferingPolicy: .bufferingNewest(1))
        let observation = rawCaptures.$summaries.sink { continuation.yield($0) }
        defer {
            observation.cancel()
            continuation.finish()
        }
        for await rows in snapshots {
            guard let groups = try? await query.groups(rows), !Task.isCancelled, captureQuery == query else { return }
            captureGroups = groups
            loadedCaptureQuery = query
        }
    }

    private var currentSearch: Binding<String> {
        let section = searchSection
        let target: Binding<String>
        switch section {
        case .calls: target = $invocationFilter.text
        case .runtime: target = $runtimeSearchText
        case .captures: target = $captureSearchText
        }
        return Binding(get: { target.wrappedValue }, set: { text in
            guard !isClosingSearch, selectedSection == section, searchSection == section else { return }
            target.wrappedValue = text
        })
    }

    var body: some View {
        let history = selectedSection == .runtime ? previousLaunches : []
        VStack(spacing: 0) {
            SectionPicker(selection: $selectedSection, searchSection: $searchSection, isClosingSearch: $isClosingSearch)
                .padding(.horizontal, 16)
                .padding(.bottom, selectedSection == .calls ? 8 : 10)

            if selectedSection != .runtime {
                ReplayNotice(replay: container.server.replay).padding(.horizontal, 16)
            }
            if selectedSection == .calls {
                InvocationRecordsView(filter: $invocationFilter)
            } else {
                diagnosticsBody(history: history)
            }
        }
        .navigationTitle("记录")
        .toolbarTitleDisplayMode(.inlineLarge)
        .task(id: archivedExpiration) {
            guard let deadline = archivedExpiration else { return }
            do {
                while Date() < deadline {
                    try await Task.sleep(for: .seconds(max(0, deadline.timeIntervalSinceNow) + 0.05))
                }
            } catch { return }
            guard !Task.isCancelled else { return }
            let cutoff = Date().addingTimeInterval(-logLifetime)
            archive?.page.entries.removeAll { $0.timestamp < cutoff }
            if archive?.page.entries.isEmpty == true { logger.archive.pruneExpired() }
        }
        .task(id: selectedSection == .runtime ? runtimeQuery : nil) {
            guard selectedSection == .runtime else { return }
            let query = runtimeQuery
            let initialLive = logger.entries
            await loadArchivedLogs(for: query)
            if query.launchID == logger.archive.currentLaunch.id {
                await followLiveBoundary(for: query, initialLive: initialLive)
            }
        }
        .onChange(of: previousLaunches) { _, launches in
            if let selectedLaunchID, !launches.contains(where: { $0.id == selectedLaunchID }) {
                self.selectedLaunchID = nil
            }
        }
        .searchable(
            text: currentSearch,
            placement: .navigationBarDrawer(displayMode: .always),
            prompt: searchSection == .calls ? "搜索模型、账号、请求 ID、报错" : (searchSection == .runtime ? "搜索日志" : "搜索模型、路径或协议")
        )
        .toolbar {
            ToolbarItemGroup(placement: .primaryAction) {
                if selectedSection == .runtime {
                    Button {
                        Task { await exportRuntimeLogsToFile() }
                    } label: {
                        if isExportingLogs {
                            ProgressView().controlSize(.small)
                        } else {
                            Image(systemName: "square.and.arrow.up")
                        }
                    }
                    .disabled(isExportingLogs)
                    .accessibilityLabel("导出日志文件")

                    Button {
                        let dump = filteredEntries.reversed().map(\.exportLine).joined(separator: "\n")
                        if dump.isEmpty {
                            showCopied("暂无日志")
                        } else {
                            UIPasteboard.general.string = dump
                            showCopied("已复制 \(filteredEntries.count) 条日志")
                        }
                    } label: {
                        Image(systemName: "doc.on.doc")
                    }
                    .accessibilityLabel("复制当前日志")
                }
                if selectedSection != .calls {
                    Button(role: .destructive) {
                        clearTarget = selectedSection == .runtime
                            ? LogClearTarget(selectedLaunch: selectedLaunchID, currentLaunch: logger.archive.currentLaunch.id)
                            : .captures
                    } label: {
                        Image(systemName: "trash")
                    }
                    .accessibilityLabel(selectedSection == .runtime ? "清空日志" : "清空请求和响应数据")
                }
            }
        }
        .confirmationDialog(
            clearTarget == .captures ? "清空请求和响应数据？" : "清空所选启动批次的日志？",
            isPresented: Binding(get: { clearTarget != nil }, set: { if !$0 { clearTarget = nil } }),
            titleVisibility: .visible, presenting: clearTarget
        ) { target in
            Button(target == .captures ? "清空请求和响应数据" : "清空日志", role: .destructive) {
                guard target.isAvailable(current: logger.archive.currentLaunch.id, history: logger.history) else {
                    showCopied("所选启动批次已清理")
                    return
                }
                switch target {
                case let .logs(id):
                    logger.clear(launchID: id)
                    if archive?.query.launchID == id { archive = nil }
                case .captures:
                    Task {
                        if !(await rawCaptures.clearAll()) { showCopied("未能全部清空请求和响应数据，请重试") }
                    }
                }
            }
            Button("取消", role: .cancel) {}
        }
        .overlay(alignment: .bottom) {
            if let hint = copiedHint {
                Text(hint.text)
                    .font(.footnote.weight(.medium))
                    .foregroundStyle(AppTheme.textPrimary)
                    .padding(.horizontal, 14)
                    .padding(.vertical, 8)
                    .background(AppTheme.tertiarySurface, in: Capsule())
                    .overlay(Capsule().strokeBorder(AppTheme.strongBorder, lineWidth: 1))
                    .padding(.bottom, 16)
            }
        }
        .dismissMessage($copiedHint)
        .background(AppTheme.background.ignoresSafeArea())
        .sheet(item: $selectedCapture) { RawCaptureDetailSheet(summary: $0).appPresentationTheme() }
        .sheet(item: $exportedLogItem, onDismiss: {
            cleanupExportedLogFile()
        }) { item in
            ActivityShareSheet(items: [item.url])
                .ignoresSafeArea()
        }
    }

    @State private var pendingCleanupURL: URL?

    private func cleanupExportedLogFile() {
        if let url = pendingCleanupURL {
            try? FileManager.default.removeItem(at: url)
            pendingCleanupURL = nil
        }
    }

    private func exportRuntimeLogsToFile() async {
        guard !isExportingLogs else { return }
        isExportingLogs = true
        defer { isExportingLogs = false }

        let query = runtimeQuery
        let stamp = Self.exportFilenameStamp.format(Date())
        let filename = "gggateway-logs-\(stamp)-\(UUID().uuidString.prefix(6)).txt"
        let fileURL = FileManager.default.temporaryDirectory.appendingPathComponent(filename)
        do {
            cleanupExportedLogFile()
            let count = try await logger.archive.export(
                to: fileURL, launchID: query.launchID, filter: query.filter, live: logger.entries
            )
            guard count > 0 else {
                showCopied("暂无可导出的日志")
                return
            }
            pendingCleanupURL = fileURL
            exportedLogItem = ExportedLogFile(url: fileURL, count: count)
        } catch {
            showCopied("导出失败：\(error.localizedDescription)")
        }
    }

    fileprivate static let exportFilenameStamp = Date.VerbatimFormatStyle(
        format: "\(year: .padded(4))\(month: .twoDigits)\(day: .twoDigits)-\(hour: .twoDigits(clock: .twentyFourHour, hourCycle: .zeroBased))\(minute: .twoDigits)\(second: .twoDigits)",
        locale: Locale(identifier: "en_US_POSIX"), timeZone: .autoupdatingCurrent, calendar: Calendar(identifier: .gregorian)
    )

    private struct SectionPicker: View {
        @Environment(\.dismissSearch) private var dismissSearch
        @Environment(\.isSearching) private var isSearching
        @Binding var selection: LogSection
        @Binding var searchSection: LogSection
        @Binding var isClosingSearch: Bool

        var body: some View {
            Picker("视图", selection: $selection) {
                ForEach(LogSection.allCases) { section in
                    Text(section.rawValue).tag(section)
                }
            }
            .pickerStyle(.segmented)
            .onChange(of: selection, initial: true) { _, section in
                guard searchSection != section, !isClosingSearch else { return }
                if isSearching {
                    isClosingSearch = true
                    dismissSearch()
                } else {
                    searchSection = section
                }
            }
            .onChange(of: isSearching, initial: true) { _, searching in
                guard !searching, isClosingSearch else { return }
                searchSection = selection
                isClosingSearch = false
            }
        }
    }

    private struct LaunchPicker: View {
        let history: [RuntimeLogLaunch]
        @Binding var selection: UUID?

        var body: some View {
            let selected = history.first { $0.id == selection }
            let value = selected.map { GatewayTime.fullDateTime($0.startedAt) } ?? "本次启动"
            Menu {
                Picker("启动批次", selection: $selection) {
                    Text("本次启动").tag(nil as UUID?)
                    ForEach(history) { launch in
                        Text(GatewayTime.fullDateTime(launch.startedAt)).tag(Optional(launch.id))
                    }
                }
                .pickerStyle(.inline)
            } label: {
                HStack(spacing: 8) {
                    Text(value)
                        .font(.footnote.weight(.semibold))
                        .foregroundStyle(AppTheme.textPrimary)
                        .multilineTextAlignment(.leading)
                        .fixedSize(horizontal: false, vertical: true)
                    Spacer(minLength: 0)
                    Image(systemName: "chevron.down")
                        .font(.caption2.weight(.semibold))
                        .foregroundStyle(AppTheme.textMuted)
                }
                .padding(.leading, 16)
                .padding(.trailing, 14)
                .padding(.vertical, 6)
                .frame(maxWidth: .infinity, minHeight: 36)
                .background(AppTheme.surface, in: Capsule())
                .overlay(Capsule().strokeBorder(AppTheme.hairline))
                .padding(.vertical, 4)
                .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .menuIndicator(.hidden)
            .accessibilityLabel("App 启动批次")
            .accessibilityValue(Text(value))
        }
    }

    private func diagnosticsBody(history: [RuntimeLogLaunch]) -> some View {
        VStack(spacing: 0) {
            VStack(spacing: 0) {
                if selectedSection == .runtime {
                    Picker("级别", selection: $selectedLevel) {
                        ForEach(LevelFilter.allCases) { f in
                            Text(f.rawValue).tag(f)
                        }
                    }
                    .pickerStyle(.segmented)
                    if !history.isEmpty {
                        // Four points on each side of the capsule belong to its tap target.
                        LaunchPicker(history: history, selection: $selectedLaunchID)
                            .padding(.top, 6)
                    }
                } else {
                    Picker("请求类型", selection: $captureFilter) {
                        ForEach(CaptureFilter.allCases) { f in
                            Text(f.rawValue).tag(f)
                        }
                    }
                    .pickerStyle(.segmented)
                }
            }
            .padding(.horizontal, 16)
            .padding(.bottom, history.isEmpty ? 12 : 8)
            .background(AppTheme.background)

            if selectedSection == .runtime {
                runtimeLogsList
            } else {
                rawCapturesView
                    .task(id: captureQuery) { await followCaptures(captureQuery) }
                    .onDisappear {
                        captureGroups = []
                        loadedCaptureQuery = nil
                    }
            }
        }
    }

    @ViewBuilder
    private var runtimeLogsList: some View {
        let entries = filteredEntries
        let state = archive?.query == runtimeQuery ? archive : nil
        if entries.isEmpty && state?.requestID == nil && state?.page.hasMore != true {
            ContentUnavailableView("暂无日志", systemImage: "doc.text.magnifyingglass")
                .frame(maxWidth: .infinity, maxHeight: .infinity)
                .background(AppTheme.background)
        } else {
            let shape = RoundedRectangle(cornerRadius: AppTheme.cardRadius)
            let firstID = entries.first?.id
            ScrollView {
                LazyVStack(alignment: .leading, spacing: 0) {
                    ForEach(entries) { entry in
                        runtimeLogRow(entry)
                            .overlay(alignment: .top) {
                                if entry.id != firstID { Divider() }
                            }
                    }
                    if state?.requestID != nil {
                        ProgressView().frame(maxWidth: .infinity, minHeight: 44)
                    } else if state?.page.hasMore == true {
                        Button {
                            let query = runtimeQuery
                            Task { await loadArchivedLogs(for: query, older: true) }
                        } label: {
                            Text("加载更早的日志")
                                .frame(maxWidth: .infinity, minHeight: 44)
                                .contentShape(Rectangle())
                        }
                    }
                }
                .padding(.horizontal, 12)
                .background(AppTheme.surface, in: shape)
                .overlay(shape.strokeBorder(AppTheme.hairline))
                .padding(.horizontal, 16)
                .padding(.bottom, 16)
            }
            .background(AppTheme.background)
            .refreshable { await loadArchivedLogs(for: runtimeQuery) }
        }
    }

    private func runtimeLogRow(_ entry: LogEntry) -> some View {
        VStack(alignment: .leading, spacing: 5) {
            FlowWrapLayout(horizontalSpacing: 7, verticalSpacing: 4) {
                Text(entry.formattedTime)
                    .font(.system(.caption2, design: .monospaced))
                    .foregroundStyle(AppTheme.textMuted)
                    .padding(.vertical, 3)
                    .fixedSize()
                GatewayTag(title: entry.level.rawValue, color: color(for: entry.level))
                if !entry.category.isEmpty {
                    GatewayTag(title: entry.category, color: AppTheme.textSecondary, truncates: true)
                }
            }
            Text(entry.message)
                .font(.system(.caption, design: .monospaced))
                .foregroundStyle(AppTheme.textPrimary)
                .textSelection(.enabled)
                .fixedSize(horizontal: false, vertical: true)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(.vertical, 9)
    }

    private func loadArchivedLogs(for query: RuntimeQuery, older: Bool = false) async {
        let requestID = UUID()
        let beforeID: Int64?
        if older {
            guard var state = archive, state.query == query, state.requestID == nil,
                  state.page.hasMore, let oldest = state.page.entries.last else { return }
            beforeID = oldest.id
            state.requestID = requestID
            archive = state
        } else {
            let isCurrentLaunch = query.launchID == logger.archive.currentLaunch.id
            beforeID = isCurrentLaunch ? logger.entries.first?.id : nil
            archive = ArchivedLogs(query: query, liveBoundary: isCurrentLaunch ? (beforeID ?? 1) : nil, requestID: requestID)
        }

        let page = await logger.archive.page(
            launchID: query.launchID, beforeID: beforeID, filter: query.filter, limit: 300
        )
        guard var state = archive, state.requestID == requestID else { return }
        guard !Task.isCancelled else {
            state.requestID = nil
            archive = state
            return
        }
        state.requestID = nil
        state.page.entries.append(contentsOf: page.entries)
        if older { state.entriesToShow += 300 }
        state.page.hasMore = page.hasMore
        archive = state
    }

    private func followLiveBoundary(for query: RuntimeQuery, initialLive: [LogEntry]) async {
        let (snapshots, continuation) = AsyncStream<[LogEntry]>.makeStream(bufferingPolicy: .bufferingNewest(1))
        let observation = logger.$entries.sink { continuation.yield($0) }
        defer {
            observation.cancel()
            continuation.finish()
        }

        var previous = initialLive
        for await current in snapshots {
            await fillArchiveGap(for: query, previous: previous, current: current)
            previous = current
        }
    }

    private func fillArchiveGap(for query: RuntimeQuery, previous: [LogEntry], current: [LogEntry]) async {
        guard let state = archive, state.query == query, let oldBoundary = state.liveBoundary,
              let newBoundary = current.first?.id, newBoundary > oldBoundary else { return }

        let missing: [LogEntry]
        var hasUnloadedGap = false
        if container.config.retainRuntimeLogs, let first = previous.first, let last = previous.last,
           first.id <= oldBoundary, last.id >= newBoundary - 1 {
            let cutoff = Date().addingTimeInterval(-logLifetime)
            missing = previous.reversed().filter {
                $0.id >= oldBoundary && $0.id < newBoundary && $0.timestamp >= cutoff && query.filter.matches($0)
            }
        } else {
            var before = newBoundary
            var pages: [LogEntry] = []
            let limit = state.entriesToShow + 1
            while pages.count < limit, !Task.isCancelled {
                let page = await logger.archive.page(
                    launchID: query.launchID, beforeID: before, afterID: oldBoundary - 1,
                    filter: query.filter, limit: min(300, limit - pages.count)
                )
                guard archive?.generation == state.generation else { return }
                pages.append(contentsOf: page.entries)
                hasUnloadedGap = page.hasMore
                guard page.hasMore, let last = page.entries.last else { break }
                before = last.id
            }
            missing = pages
        }
        guard !Task.isCancelled, var updated = archive, updated.generation == state.generation else { return }
        if hasUnloadedGap {
            updated.page.entries = Array(missing.prefix(updated.entriesToShow))
            updated.page.hasMore = true
            updated.requestID = nil
        } else if !missing.isEmpty {
            let ids = Set(missing.map(\.id))
            updated.page.entries.removeAll { ids.contains($0.id) }
            updated.page.entries.insert(contentsOf: missing, at: 0)
            if updated.requestID == nil, updated.page.entries.count > updated.entriesToShow {
                updated.page.entries.removeLast(updated.page.entries.count - updated.entriesToShow)
                updated.page.hasMore = true
            }
        }
        updated.liveBoundary = newBoundary
        archive = updated
    }

    @ViewBuilder
    private var rawCapturesView: some View {
        let dayGroups = rawCaptures.summaries.isEmpty ? [] : captureGroups
        if loadedCaptureQuery != captureQuery {
            ProgressView("正在读取请求与响应")
                .frame(maxWidth: .infinity, maxHeight: .infinity)
        } else if dayGroups.isEmpty {
            VStack(spacing: 10) {
                Spacer()
                Image(systemName: "tray")
                    .font(.largeTitle)
                    .foregroundStyle(AppTheme.textMuted)
                Text(container.config.rawCaptureEnabled ? "当前分类下暂无请求与响应" : "请求与响应保存已关闭")
                    .font(.subheadline.weight(.medium))
                    .foregroundStyle(AppTheme.textPrimary)
                Text(container.config.rawCaptureEnabled ? "发送请求后会在这里展示原始报文" : "可在「设置 → 请求与响应」中开启保存。")
                    .font(.caption)
                    .foregroundStyle(AppTheme.textSecondary)
                Spacer()
            }
            .frame(maxWidth: .infinity, maxHeight: .infinity)
            .background(AppTheme.background)
        } else {
            let count = dayGroups.reduce(0) { $0 + $1.items.count }
            ScrollView {
                LazyVStack(alignment: .leading, spacing: 0, pinnedViews: [.sectionHeaders]) {
                    HStack {
                        Text("共 \(count.formatted()) 条")
                            .font(.caption)
                            .foregroundStyle(AppTheme.textSecondary)
                        Spacer()
                        Text("\(ByteCountFormatter.string(fromByteCount: rawCaptures.totalBytes, countStyle: .file)) / \(container.config.rawCaptureMaxStorageMB) MB")
                            .font(.caption2.monospacedDigit())
                            .foregroundStyle(AppTheme.textMuted)
                    }
                    .padding(.horizontal, 16)
                    .padding(.top, 2)
                    .padding(.bottom, 4)

                    ForEach(dayGroups) { group in
                        Section {
                            LazyVStack(alignment: .leading, spacing: 0) {
                                ForEach(group.items) { item in
                                    if item.id != group.items.first?.id { Divider().padding(.horizontal, 12) }
                                    Button {
                                        selectedCapture = item
                                    } label: {
                                        rawCaptureRow(item)
                                            .padding(12)
                                            .frame(maxWidth: .infinity, alignment: .leading)
                                            .contentShape(Rectangle())
                                    }
                                    .buttonStyle(.plain)
                                }
                            }
                            .background(AppTheme.surface, in: RoundedRectangle(cornerRadius: AppTheme.cardRadius))
                            .overlay(RoundedRectangle(cornerRadius: AppTheme.cardRadius).strokeBorder(AppTheme.hairline))
                            .padding(.horizontal, 16)
                            .padding(.bottom, 6)
                        } header: {
                            StickyDateHeader(
                                title: GatewayTime.dayHeader(group.day),
                                count: group.items.count
                            )
                        }
                    }
                }
                .padding(.bottom, 16)
            }
            .background(AppTheme.background)
        }
    }

    private func rawCaptureRow(_ item: RawCaptureSummary) -> some View {
        VStack(alignment: .leading, spacing: 6) {
            HStack(alignment: .firstTextBaseline, spacing: 7) {
                CaptureStatusTagView(code: item.httpStatus)
                Text(item.model.isEmpty ? item.clientPath : item.model)
                    .font(.system(.footnote, design: .monospaced).weight(.semibold))
                    .foregroundStyle(AppTheme.textPrimary)
                    .lineLimit(1)
                    .truncationMode(.tail)
                Spacer(minLength: 4)
                Text(GatewayTime.clockTime(item.createdAt))
                    .font(.caption2.monospacedDigit())
                    .foregroundStyle(AppTheme.textSecondary)
                    .fixedSize()
            }
            HStack(spacing: 5) {
                ReplayBadge(replay: container.server.replay, source: item)
                GatewayTag(title: item.protocolKind, color: accentColor)
                    .fixedSize()
                if item.category == .chat {
                    GatewayTag(
                        title: item.stream ? "流式" : "非流",
                        color: item.stream ? AppTheme.thinking : AppTheme.tierColor(for: .pro)
                    )
                    .fixedSize()
                } else {
                    GatewayTag(title: "其他", color: AppTheme.textSecondary)
                        .fixedSize()
                }
                if !item.accountLabel.isEmpty {
                    GatewayTag(title: item.accountLabel, color: AppTheme.textSecondary, truncates: true)
                }
            }
            HStack(spacing: 10) {
                Text(GatewayTime.latency(item.durationMs))
                Text(item.formattedSize)
            }
            .font(.caption2.monospacedDigit())
            .foregroundStyle(AppTheme.textMuted)
        }
    }

    private func showCopied(_ msg: String) {
        copiedHint = TransientMessage(text: msg)
    }

    private func color(for level: LogLevel) -> Color {
        switch level {
        case .debug: return AppTheme.textSecondary
        case .info: return AppTheme.success
        case .warn: return AppTheme.warning
        case .error: return AppTheme.danger
        }
    }
}

private struct RawCaptureDetailSheet: View {
    let summary: RawCaptureSummary
    @Environment(\.dismiss) private var dismiss

    var body: some View {
        NavigationStack {
            RawCaptureDetailView(summary: summary)
                .toolbar {
                    ToolbarItem(placement: .cancellationAction) {
                        Button("关闭") { dismiss() }
                    }
                }
        }
        .presentationDetents([.large])
        .presentationDragIndicator(.visible)
    }
}

private struct CaptureStatusTagView: View {
    let code: Int
    var showsProtocol: Bool = false

    var body: some View {
        let color: Color = switch code {
        case 200..<400: AppTheme.success
        case 429: AppTheme.warning
        case 0, 499: AppTheme.textSecondary
        default: AppTheme.danger
        }
        let label: String = switch code {
        case 499: "取消"
        case 0: "—"
        default: showsProtocol ? "HTTP \(code)" : "\(code)"
        }
        StatusCodeTag(title: label, color: color, fixedThreeDigitSize: !showsProtocol)
    }
}

struct RawCaptureDetailView: View {
    @EnvironmentObject private var container: AppContainer
    @EnvironmentObject private var invocations: InvocationStore
    @EnvironmentObject private var rawCaptures: RawTrafficStore
    private struct DetailTarget: Equatable {
        let id: String
        let revision: UInt64
    }

    @State private var availableInvocationID: String?
    let summary: RawCaptureSummary
    var linksToInvocation = true

    @State private var entry: RawCaptureEntry?
    @State private var contentTask: Task<Void, Never>?
    @State private var selectedTab: DetailTab = .request
    @State private var requestSource: RequestSource = .client
    @State private var upstreamMode: CapturedResponse.Mode = .raw
    @State private var clientMode: CapturedResponse.Mode = .merged
    @State private var selectedUpstreamRound = 1
    @State private var copiedHint: TransientMessage?
    @State private var exportedCaptureItem: CaptureExportFile?

    enum DetailTab: String, CaseIterable, Identifiable {
        case request = "请求"
        case upstream = "上游响应"
        case client = "返回客户端"
        var id: String { rawValue }
    }

    enum RequestSource: String, CaseIterable, Identifiable {
        case client = "客户端请求"
        case upstreamWire = "发往上游"
        var id: String { rawValue }
    }

    var body: some View {
        let displayedResponse = entry.flatMap(response(for:))
        let selection = selectedTab == .upstream ? $upstreamMode : $clientMode
        let mode = displayedResponse?.mode(preferred: selection.wrappedValue)
        let canShare = entry.map { selectedTab == .request ? requestField($0) != nil : mode != nil } ?? false
        let rounds = availableRounds(response: displayedResponse, mode: mode)
        VStack(spacing: 0) {
            VStack(spacing: 10) {
                HStack {
                    CaptureStatusTagView(code: summary.httpStatus, showsProtocol: true)
                    Text(summary.protocolKind)
                    Spacer()
                    Text(GatewayTime.latency(summary.durationMs))
                    Text(summary.formattedSize)
                }
                .font(.caption.monospacedDigit())
                .foregroundStyle(AppTheme.textSecondary)
                HStack {
                    Text(GatewayTime.fullDateTime(summary.createdAt))
                        .font(.caption2.monospacedDigit())
                        .foregroundStyle(AppTheme.textSecondary)
                    Spacer()
                    if !summary.accountLabel.isEmpty {
                        Text(summary.accountLabel)
                            .font(.caption2)
                            .foregroundStyle(AppTheme.textSecondary)
                            .lineLimit(1)
                    }
                }
                HStack(spacing: 12) {
                    if linksToInvocation, let id = summary.invocationID, id == availableInvocationID {
                        NavigationLink {
                            InvocationDetailView(id: id, linksToCapture: false)
                        } label: {
                            Label("查看对应调用", systemImage: "list.bullet.rectangle")
                                .font(.footnote.weight(.semibold))
                                .frame(maxWidth: .infinity)
                        }
                        .buttonStyle(.bordered)
                    }
                    ReplayButton(replay: container.server.replay, source: summary)
                }
                ReplayUnavailable(source: summary)
                Picker("视图", selection: $selectedTab) {
                    ForEach(DetailTab.allCases) { tab in
                        Text(tab.rawValue).tag(tab)
                    }
                }
                .pickerStyle(.segmented)

                if selectedTab == .request, let entry, !entry.upstreamWireBody.isEmpty || entry.upstreamRounds != nil {
                    Picker("请求来源", selection: $requestSource) {
                        ForEach(RequestSource.allCases) { src in
                            Text(src.rawValue).tag(src)
                        }
                    }
                    .pickerStyle(.segmented)
                }

                if let response = displayedResponse, let mode, response.modes.count > 1 {
                    Picker("响应视图", selection: Binding(get: { mode }, set: { selection.wrappedValue = $0 })) {
                        ForEach(response.modes, id: \.self) { option in
                            Text(modeLabel(option, fragmentCount: response.fragments.count)).tag(option)
                        }
                    }
                    .pickerStyle(.segmented)
                }

                if rounds.count > 1 {
                    if rounds.count <= 4 {
                        roundPicker(rounds)
                            .pickerStyle(.segmented)
                    } else {
                        roundPicker(rounds)
                            .pickerStyle(.menu)
                    }
                }
            }
            .padding()
            .background(AppTheme.background)

            Divider()

            ScrollView {
                if let entry {
                    if mode == .fragments, let response = displayedResponse {
                        fragmentsContent(response)
                    } else {
                        CaptureCodeText(text: contentText(for: entry, response: displayedResponse, mode: mode, previewRequest: true))
                            .padding()
                    }
                } else {
                    Text("加载中或该记录已被自动清理...")
                        .font(.footnote)
                        .foregroundStyle(.secondary)
                        .padding()
                }
            }
            .background(AppTheme.secondarySurface)
        }
        .navigationTitle(summary.model)
        .navigationBarTitleDisplayMode(.inline)
        .toolbar {
            ToolbarItemGroup(placement: .primaryAction) {
                Button {
                    if let entry {
                        prepareContent(entry, response: displayedResponse, mode: mode, export: true)
                    }
                } label: {
                    Image(systemName: "square.and.arrow.up")
                }
                .disabled(!canShare || contentTask != nil)
                .accessibilityLabel("导出当前内容为文件")

                Button {
                    if let entry {
                        prepareContent(entry, response: displayedResponse, mode: mode, export: false)
                    }
                } label: {
                    Image(systemName: "doc.on.doc")
                }
                .disabled(!canShare || contentTask != nil)
                .accessibilityLabel("复制当前内容")
            }
        }
        .task(id: DetailTarget(id: summary.id, revision: rawCaptures.revision)) {
            if entry?.id != summary.id {
                entry = nil
                let loaded = await rawCaptures.loadPreview(id: summary.id)
                if !Task.isCancelled { entry = loaded }
            } else {
                let available = await rawCaptures.contains(id: summary.id)
                if !Task.isCancelled && !available {
                    cancelContentTask()
                    entry = nil
                }
            }
        }
        .task(id: invocations.history.revision) {
            guard linksToInvocation, let id = summary.invocationID else { return }
            let available = await invocations.contains(id: id)
            if !Task.isCancelled { availableInvocationID = available ? id : nil }
        }
        .onDisappear { cancelContentTask() }
        .onChange(of: summary.id) { _, _ in cancelContentTask() }
        .sheet(item: $exportedCaptureItem) { item in
            ActivityShareSheet(items: [item.url])
                .ignoresSafeArea()
        }
        .overlay(alignment: .bottom) {
            if let hint = copiedHint {
                Text(hint.text)
                    .font(.footnote.weight(.medium))
                    .padding(.horizontal, 14)
                    .padding(.vertical, 8)
                    .background(.ultraThinMaterial, in: Capsule())
                    .padding(.bottom, 16)
            }
        }
        .dismissMessage($copiedHint)
    }

    private func cancelContentTask() {
        contentTask?.cancel()
        contentTask = nil
    }

    private func prepareContent(
        _ entry: RawCaptureEntry, response: CapturedResponse?, mode: CapturedResponse.Mode?, export: Bool
    ) {
        // Snapshot the selected tab and round before the asynchronous disk read.
        guard contentTask == nil else { return }
        let request = selectedTab == .request ? requestField(entry) : nil
        let responseText = response.flatMap { value in mode.map { value.text(for: $0, round: selectedUpstreamRound) } }
        guard request != nil || responseText != nil else { return }
        contentTask = Task { @MainActor in
            defer { if !Task.isCancelled { contentTask = nil } }
            guard !Task.isCancelled else { return }
            let text: String
            if let request {
                let body = await rawCaptures.fullRequest(
                    id: entry.id, key: request.key, prefix: request.body, heading: request.heading
                )
                guard !Task.isCancelled else { return }
                guard let body else {
                    copiedHint = TransientMessage(text: "无法读取完整请求，记录可能已被清理")
                    return
                }
                text = body
            } else {
                guard let responseText, await rawCaptures.contains(id: entry.id), !Task.isCancelled else { return }
                text = responseText
            }
            if export {
                await exportCurrentContentToFile(text)
            } else {
                UIPasteboard.general.string = text
                copiedHint = TransientMessage(text: "已复制当前内容")
            }
        }
    }

    private func exportCurrentContentToFile(_ text: String) async {
        guard !text.isEmpty else {
            copiedHint = TransientMessage(text: "暂无可导出的内容")
            return
        }
        let rawName = summary.model.isEmpty ? summary.clientPath : summary.model
        let safeChars = rawName.map { ($0.isASCII && ($0.isLetter || $0.isNumber || $0 == "-" || $0 == "_")) ? $0 : "-" }
        let trimmed = String(safeChars).trimmingCharacters(in: CharacterSet(charactersIn: "-")).prefix(32)
        let slug = trimmed.isEmpty ? "capture" : String(trimmed)
        let stamp = LogsView.exportFilenameStamp.format(summary.createdAt)
        let filename = "gggateway-capture-\(slug)-\(stamp).txt"
        do {
            let file = try await CaptureExportFile.prepare(text, filename: filename)
            guard !Task.isCancelled else { return }
            exportedCaptureItem = file
        } catch {
            guard !Task.isCancelled else { return }
            copiedHint = TransientMessage(text: "导出失败：\(error.localizedDescription)")
        }
    }

    private func roundPicker(_ rounds: [RawCaptureUpstreamRound]) -> some View {
        Picker("上游轮次", selection: Binding(
            get: { rounds.first(where: { $0.number == selectedUpstreamRound })?.number ?? rounds.first?.number ?? 1 },
            set: { selectedUpstreamRound = $0 }
        )) {
            ForEach(rounds, id: \.number) { round in
                Text("第 \(round.number) 轮").tag(round.number)
            }
        }
    }

    private func modeLabel(_ mode: CapturedResponse.Mode, fragmentCount: Int) -> String {
        switch mode {
        case .merged: return "合并结果"
        case .fragments: return "流式分片 (\(fragmentCount))"
        case .raw: return "原始报文"
        }
    }

    private func response(for entry: RawCaptureEntry) -> CapturedResponse? {
        switch selectedTab {
        case .request:
            return nil
        case .upstream:
            return CapturedResponse(
                merged: entry.upstreamMergedResponse, chunks: entry.upstreamChunks,
                raw: entry.upstreamRawResponse, rounds: entry.upstreamRounds ?? []
            )
        case .client:
            return CapturedResponse(merged: entry.clientMergedResponse, chunks: entry.clientChunks, raw: entry.clientRawResponse)
        }
    }

    private func availableRounds(response: CapturedResponse?, mode: CapturedResponse.Mode?) -> [RawCaptureUpstreamRound] {
        if selectedTab == .request, requestSource == .upstreamWire { return entry?.upstreamRounds ?? [] }
        if mode == .raw { return response?.rawRounds ?? [] }
        return []
    }

    private func fragmentsContent(_ response: CapturedResponse) -> some View {
        LazyVStack(alignment: .leading, spacing: 10) {
            ForEach(Array(response.fragments.enumerated()), id: \.offset) { index, fragment in
                VStack(alignment: .leading, spacing: 6) {
                    HStack {
                        Text("分片 \(index + 1)")
                            .font(.caption2.weight(.semibold))
                            .foregroundStyle(.secondary)
                        Spacer()
                        Button("复制") {
                            UIPasteboard.general.string = fragment
                            copiedHint = TransientMessage(text: "已复制分片 \(index + 1)")
                        }
                        .font(.caption2)
                    }
                    CaptureCodeText(text: fragment, style: .caption2)
                }
                .padding(10)
                .background(AppTheme.surface, in: RoundedRectangle(cornerRadius: 12, style: .continuous))
                .overlay(RoundedRectangle(cornerRadius: 12, style: .continuous).strokeBorder(AppTheme.hairline, lineWidth: 0.5))
            }
            if response.hasTruncatedFragments {
                Text("部分分片已截断")
                    .font(.footnote)
                    .foregroundStyle(.secondary)
            }
        }
        .padding()
    }

    private func contentText(
        for entry: RawCaptureEntry, response: CapturedResponse?, mode: CapturedResponse.Mode?, previewRequest: Bool = false
    ) -> String {
        if let response, let mode { return response.text(for: mode, round: selectedUpstreamRound) }
        if selectedTab == .upstream { return "未记录上游响应" }
        if selectedTab == .client { return "未记录客户端响应" }

        guard let request = requestField(entry) else { return "未保存上游请求体" }
        if previewRequest, request.body.utf8.count > CaptureFile.previewBytes {
            let prefix = CaptureText.decodePrefix(request.body.utf8.prefix(CaptureFile.previewBytes))
            return request.heading + prefix + "\n\n[仅显示预览，可复制或导出完整请求]"
        }
        return request.heading + request.body
    }

    private func requestField(_ entry: RawCaptureEntry) -> (key: String, heading: String, body: String)? {
        entry.requestField(upstream: requestSource == .upstreamWire, selectedRound: selectedUpstreamRound)
    }
}

private struct ActivityShareSheet: UIViewControllerRepresentable {
    let items: [Any]

    func makeUIViewController(context: Context) -> UIActivityViewController {
        UIActivityViewController(activityItems: items, applicationActivities: nil)
    }

    func updateUIViewController(_ uiViewController: UIActivityViewController, context: Context) {}
}
