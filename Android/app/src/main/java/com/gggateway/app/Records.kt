package com.gggateway.app

import android.app.DatePickerDialog
import android.app.TimePickerDialog
import android.view.ContextThemeWrapper
import androidx.activity.compose.BackHandler
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.IntrinsicSize
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.imePadding
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.LazyListScope
import androidx.compose.foundation.lazy.LazyListState
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.selection.toggleable
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.CornerSize
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.TextAutoSize
import androidx.compose.foundation.text.selection.SelectionContainer
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.FilledTonalButton
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.VerticalDivider
import androidx.compose.material3.rememberModalBottomSheetState
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.SideEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableLongStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.produceState
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.saveable.Saver
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.saveable.rememberSaveableStateHolder
import androidx.compose.runtime.setValue
import androidx.compose.runtime.snapshotFlow
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.draw.drawWithCache
import androidx.compose.ui.focus.FocusRequester
import androidx.compose.ui.focus.focusRequester
import androidx.compose.ui.geometry.Size
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.drawOutline
import androidx.compose.ui.graphics.drawscope.Stroke
import androidx.compose.ui.graphics.drawscope.translate
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.platform.LocalFocusManager
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.heading
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.AnnotatedString
import androidx.compose.ui.text.SpanStyle
import androidx.compose.ui.text.buildAnnotatedString
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.LineBreak
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.text.withStyle
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.lifecycle.repeatOnLifecycle
import com.gggateway.gateway.AccountTier
import com.gggateway.gateway.ApiProtocol
import com.gggateway.gateway.CaptureCategory
import com.gggateway.gateway.CapturePreview
import com.gggateway.gateway.CaptureSummary
import com.gggateway.gateway.Catalog
import com.gggateway.gateway.CaptureDay
import com.gggateway.gateway.InvocationArchive
import com.gggateway.gateway.InvocationTotals
import com.gggateway.gateway.customInvocationRange
import com.gggateway.gateway.groupCaptures
import com.gggateway.gateway.matchesText
import com.gggateway.gateway.visibleInvocations
import com.gggateway.gateway.InvocationEvent
import com.gggateway.gateway.InvocationRecord
import com.gggateway.gateway.InvocationStatus
import com.gggateway.gateway.LocalAccessKey
import com.gggateway.gateway.LogLaunch
import com.gggateway.gateway.LogLevel
import com.gggateway.gateway.ModelQuotaStore
import com.gggateway.gateway.QuotaDay
import com.gggateway.gateway.RuntimeLog
import com.gggateway.gateway.RuntimeLogFilter
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.delay
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.flow.conflate
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.map
import kotlinx.coroutines.withContext
import java.time.Instant
import java.time.LocalDate
import java.time.LocalDateTime
import java.time.ZoneId
import java.util.Locale
import kotlin.math.roundToLong

internal enum class RecordSection(val label: String) { CALLS("调用记录"), CAPTURES("请求与响应"), LOGS("运行日志") }

// Two adjacent 48 dp touch targets leave a 10 dp gap between the visible controls.
private val recordControlInset = 5.dp

internal enum class HistoryRange(val label: String, val window: Long? = null) {
    CURRENT_CYCLE("本额度周期"),
    PREVIOUS_CYCLE("上一额度周期"),
    LAST_24_HOURS("近 24 小时", 86_400_000L),
    ALL("全部时间"),
    CUSTOM("自定义"),
}

private enum class InvocationFilter(val label: String) {
    ALL("全部"), SUCCESS("成功"), FAILURE("失败");

    fun matches(status: InvocationStatus): Boolean = when (this) {
        ALL -> true
        SUCCESS -> status == InvocationStatus.SUCCESS
        FAILURE -> status == InvocationStatus.ERROR || status == InvocationStatus.CANCELLED
    }
}

private class FilteredArchive(val archive: InvocationArchive, val result: RecordResult)

private class RecordResult(
    val shown: List<InvocationRecord>,
    val counts: Map<InvocationFilter, Int>,
    val dayCounts: Map<LocalDate, Int>,
    val totals: InvocationTotals,
) {
    val statistics get() = invocationStatistics(totals)
}

private data class RecordQuery(
    val start: Long, val end: Long,
    val accounts: Set<String>, val models: Set<String>, val protocols: Set<ApiProtocol>,
    val keyIds: Set<String>, val currentKeys: Set<String>,
    val status: InvocationFilter, val search: String,
) {
    fun includesKey(id: String) = keyIds.isEmpty() || id in keyIds ||
        (LocalAccessKey.DELETED in keyIds && !id.startsWith("@") && id !in currentKeys)

    fun run(
        records: List<InvocationRecord>, base: RecordResult? = null,
        limit: Int = Int.MAX_VALUE, checkActive: () -> Unit = {},
    ): RecordResult {
        val rows = mutableListOf<InvocationRecord>()
        val days = base?.dayCounts?.toMutableMap() ?: mutableMapOf()
        val totals = base?.totals?.copy() ?: InvocationTotals()
        val zone = ZoneId.systemDefault()
        var total = base?.counts?.get(InvocationFilter.ALL) ?: 0
        var success = base?.counts?.get(InvocationFilter.SUCCESS) ?: 0
        var failed = base?.counts?.get(InvocationFilter.FAILURE) ?: 0
        for ((index, record) in records.withIndex()) {
            if (index % 128 == 0) checkActive()
            if (!includesKey(record.apiKeyId) || protocols.isNotEmpty() && record.protocol !in protocols) continue
            if (!record.matchesScope(start, end, accounts, models)) continue
            if (search.isNotEmpty() && !record.matchesText(search, invocationStatusLabel(record))) continue
            total++
            if (record.status == InvocationStatus.SUCCESS) success++
            if (InvocationFilter.FAILURE.matches(record.status)) failed++
            if (!status.matches(record.status)) continue
            rows += record
            totals.add(record)
            val day = Instant.ofEpochMilli(record.startedAt).atZone(zone).toLocalDate()
            days[day] = (days[day] ?: 0) + 1
        }
        checkActive()
        val counts = mapOf(InvocationFilter.ALL to total, InvocationFilter.SUCCESS to success, InvocationFilter.FAILURE to failed)
        val shown = if (base == null) rows else visibleInvocations(base.shown, rows, limit)
        return RecordResult(shown, counts, days, totals)
    }

    fun modelCounts(
        rows: List<InvocationRecord>, initial: Map<String, Int> = emptyMap(), checkActive: () -> Unit = {},
    ): Map<String, Int> {
        val counts = initial.toMutableMap()
        for ((index, record) in rows.withIndex()) {
            if (index % 128 == 0) checkActive()
            if (!includesKey(record.apiKeyId) || protocols.isNotEmpty() && record.protocol !in protocols) continue
            for (id in record.modelsInScope(start, end, accounts)) counts[id] = (counts[id] ?: 0) + 1
        }
        return counts
    }
}

@Composable
internal fun RecordsToolbar(runtime: BridgeRuntime, nav: BridgeNavigation) {
    val section = nav.recordSection
    val searching = section in nav.recordSearches
    IconButton(onClick = {
        nav.focusRecordSearch = !searching
        if (searching) nav.recordSearches.remove(section) else nav.recordSearches[section] = ""
    }) {
        if (searching) Icon(BridgeIcons.Close, "退出搜索") else Icon(BridgeIcons.Search, "搜索${section.label}")
    }
    if (section == RecordSection.LOGS) {
        RuntimeLogsToolbar(runtime, nav)
        return
    }
    val calls = section == RecordSection.CALLS
    val scope = rememberCoroutineScope()
    var confirm by rememberSaveable(section) { mutableStateOf(false) }
    val canClear = if (calls) {
        val visible by runtime.invocations.visible.collectAsStateWithLifecycle()
        val bytes by runtime.invocations.savedBytes.collectAsStateWithLifecycle()
        bytes > 0 || visible.values.any { it.status != InvocationStatus.ACTIVE }
    } else {
        val captures by runtime.captures.summaries.collectAsStateWithLifecycle()
        captures.isNotEmpty()
    }
    val action = if (calls) "清空调用记录" else "清空请求和响应数据"
    IconButton(onClick = { confirm = true }, enabled = canClear) {
        Icon(BridgeIcons.Trash, action)
    }
    if (confirm) GatewayDialog(
        onDismissRequest = { confirm = false },
        title = { Text("$action？") },
        dismissButton = { TextButton(onClick = { confirm = false }) { Text("取消") } },
        confirmButton = {
            GatewayAction(tone = MaterialTheme.colorScheme.error, onClick = {
                confirm = false
                scope.perform(runtime) {
                    if (calls) runtime.invocations.clearCompleted() else runtime.captures.clear()
                }
            }) { Text("清空") }
        },
    )
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
internal fun RecordsScreen(runtime: BridgeRuntime, nav: BridgeNavigation) {
    val section = nav.recordSection
    val query = nav.recordSearches[section]
    val callsState = key(nav.recordsRevision) { rememberSaveableStateHolder() }
    val diagnosticsState = rememberSaveableStateHolder()
    val focus = LocalFocusManager.current
    Column(Modifier.fillMaxSize().padding(horizontal = 16.dp).imePadding()) {
        GatewaySegments(RecordSection.entries, section, { it.label }, trackInset = recordControlInset) {
            focus.clearFocus()
            if (section != it && query.isNullOrEmpty()) nav.recordSearches.remove(section)
            nav.recordSection = it
        }
        if (section != RecordSection.LOGS) PendingReplay(runtime, nav)
        if (query != null) key(section) {
            val requester = remember { FocusRequester() }
            val prompt = when (section) {
                RecordSection.CALLS -> "搜索模型、账号、请求 ID、报错"
                RecordSection.CAPTURES -> "搜索模型、路径、协议或账号"
                RecordSection.LOGS -> "搜索日志"
            }
            GatewaySearch(query, { if (section in nav.recordSearches) nav.recordSearches[section] = it }, prompt,
                Modifier.padding(vertical = recordControlInset).focusRequester(requester))
            LaunchedEffect(requester) {
                if (nav.focusRecordSearch) {
                    nav.focusRecordSearch = false
                    requester.requestFocus()
                }
            }
            BackHandler { nav.recordSearches.remove(section) }
        }
        when (section) {
            RecordSection.CALLS -> key(nav.recordsRevision) {
                callsState.SaveableStateProvider(section.name) { InvocationList(runtime, nav, query.orEmpty()) }
            }
            RecordSection.CAPTURES -> diagnosticsState.SaveableStateProvider(section.name) {
                CaptureList(runtime, nav, query.orEmpty())
            }
            RecordSection.LOGS -> diagnosticsState.SaveableStateProvider(section.name) {
                RuntimeLogs(runtime, nav, query.orEmpty())
            }
        }
    }
}

private fun <T> Set<T>.toggleChoice(item: T?): Set<T> = when {
    item == null -> emptySet()
    item in this -> this - item
    else -> this + item
}

// An empty selection must also survive returning from a preset account/model link.
private val filterIDsSaver = Saver<Set<String>, ArrayList<String>>(save = { ArrayList(it) }, restore = { it.toSet() })
private val filterProtocolsSaver = Saver<Set<ApiProtocol>, ArrayList<String>>(
    save = { options -> options.mapTo(arrayListOf()) { it.name } },
    restore = { names -> ApiProtocol.entries.filterTo(mutableSetOf()) { it.name in names } },
)

private data class ActiveFilterChip(
    val id: String,
    val title: String,
    val monospaced: Boolean = false,
    val onRemove: () -> Unit,
)

@OptIn(ExperimentalLayoutApi::class, ExperimentalMaterial3Api::class)
@Composable
private fun InvocationList(runtime: BridgeRuntime, nav: BridgeNavigation, query: String) {
    val preferences by runtime.state.state.collectAsStateWithLifecycle()
    val quota = quotaTime()
    val currentStart = QuotaDay.start(quota).toEpochMilli()
    val previousStart = QuotaDay.previousStart(quota).toEpochMilli()

    var range by rememberSaveable { mutableStateOf(nav.initialRecordRange) }
    var customStartMs by rememberSaveable { mutableLongStateOf(currentStart) }
    var customEndMs by rememberSaveable { mutableLongStateOf(System.currentTimeMillis()) }
    var selectedAccounts by rememberSaveable(stateSaver = filterIDsSaver) { mutableStateOf(setOfNotNull(nav.todayAccount)) }
    var selectedKeys by rememberSaveable(stateSaver = filterIDsSaver) { mutableStateOf(emptySet<String>()) }
    val currentKeys = remember(preferences.config.accessKeys) { preferences.config.accessKeys.associate { it.id to it.name } }
    LaunchedEffect(currentKeys) {
        selectedKeys = selectedKeys.filterTo(mutableSetOf()) { it.startsWith("@") || it in currentKeys }
    }
    var selectedProtocols by rememberSaveable(stateSaver = filterProtocolsSaver) { mutableStateOf(emptySet<ApiProtocol>()) }
    var selectedModels by rememberSaveable(stateSaver = filterIDsSaver) {
        mutableStateOf(setOfNotNull(nav.initialRecordModel?.let(Catalog::canonicalUpstreamModel)?.takeIf(String::isNotEmpty)))
    }
    var status by rememberSaveable { mutableStateOf(InvocationFilter.ALL) }
    var showFilterSheet by rememberSaveable { mutableStateOf(false) }
    var limit by rememberSaveable(range, customStartMs, customEndMs, selectedAccounts, selectedProtocols, selectedKeys, selectedModels, status, query) { mutableIntStateOf(50) }

    val (customLo, customHiExclusive) = customInvocationRange(customStartMs, customEndMs)
    val (since, untilExclusive) = remember(range, currentStart, previousStart, customLo, customHiExclusive) {
        when (range) {
            HistoryRange.CURRENT_CYCLE -> currentStart to Long.MAX_VALUE
            HistoryRange.PREVIOUS_CYCLE -> previousStart to currentStart
            // Cache by calendar boundary, then apply the exact rolling cutoff below.
            HistoryRange.LAST_24_HOURS -> (currentStart - 86_400_000L).coerceAtLeast(0L) to Long.MAX_VALUE
            HistoryRange.ALL -> 0L to Long.MAX_VALUE
            HistoryRange.CUSTOM -> customLo to customHiExclusive
        }
    }

    val records = historyRange(runtime, nav, since = since, untilExclusive = untilExclusive)
    val archivedRevision by runtime.invocations.revision.collectAsStateWithLifecycle()
    val historicalOptions by produceState(com.gggateway.gateway.HistoricalFilterOptions(), archivedRevision) {
        value = runtime.invocations.historicalFilterOptions()
    }
    val cutoff = range.window?.let { window ->
        fun deadlinesFor(rows: List<InvocationRecord>) =
            rows.flatMap { rec ->
                buildList {
                    add(rec.startedAt + window + 1)
                    rec.quotaAttempts?.forEach { att ->
                        att.startedAt?.let { add(it + window + 1) }
                    }
                }
            }
        val saved = remember(records.archive, window) { deadlinesFor(records.archive.records) }
        val live = remember(records.additions, window) { deadlinesFor(records.additions) }
        val deadlines = remember(saved, live) { saved + live }
        deadlineClock(deadlines) - window
    } ?: since

    val accountLabels = remember(records, historicalOptions.accountLabels, preferences.accounts) {
        buildMap {
            putAll(records.archive.labelsWith(records.additions))
            historicalOptions.accountLabels.forEach { (id, label) -> putIfAbsent(id, label) }
            preferences.accounts.forEach { put(it.id, it.label) }
        }
    }
    val keyOptions = remember(currentKeys, historicalOptions.apiKeyIds, records) {
        buildMap<String, String> {
            putAll(currentKeys)
            fun observeKey(id: String) {
                when (id) {
                    LocalAccessKey.UNKNOWN -> put(id, "未记录")
                    LocalAccessKey.LOCAL -> put(id, "本机免密")
                    !in currentKeys -> put(LocalAccessKey.DELETED, "已删除的 API Key")
                }
            }
            historicalOptions.apiKeyIds.forEach(::observeKey)
            records.live.forEach { if (it.status == InvocationStatus.ACTIVE) observeKey(it.apiKeyId) }
        }
    }
    val filter = RecordQuery(cutoff, untilExclusive, selectedAccounts, selectedModels, selectedProtocols,
        selectedKeys, currentKeys.keys, status, query.trim())
    // A new filter supersedes the old one immediately. Keep the last matching
    // archive during a refresh and merge only rows absent from *that* snapshot.
    val archive = records.archive
    val previous = remember(filter) { mutableStateOf<FilteredArchive?>(null) }
    val base = if (archive.records.size < 256) {
        val immediate = remember(archive, filter) { FilteredArchive(archive, filter.run(archive.records)) }
        SideEffect { previous.value = immediate }
        immediate
    } else {
        val currentArchive by rememberUpdatedState(archive)
        LaunchedEffect(filter) {
            snapshotFlow { currentArchive }.conflate().collect { committed ->
                previous.value = withContext(Dispatchers.Default) {
                    FilteredArchive(committed, filter.run(committed.records) { ensureActive() })
                }
            }
        }
        previous.value
    }
    val result = remember(base, records.live, filter, limit) {
        base?.let { filter.run(it.archive.additions(records.live), it.result, limit) }
    }
    val shown = result?.shown.orEmpty()
    val today = quota.atZone(ZoneId.systemDefault()).toLocalDate()
    val dayGroups = remember(shown) { groupByLocalDay(shown) { localDay(it.startedAt) } }

    val activeChips = remember(range, customStartMs, customEndMs, selectedAccounts, accountLabels, selectedModels, selectedProtocols, selectedKeys, keyOptions) {
        buildList {
            if (range != HistoryRange.CURRENT_CYCLE) {
                val rangeTitle = if (range == HistoryRange.CUSTOM) {
                    val s = QuotaDay.monthDayHourMinute(Instant.ofEpochMilli(minOf(customStartMs, customEndMs)))
                    val e = QuotaDay.monthDayHourMinute(Instant.ofEpochMilli(maxOf(customStartMs, customEndMs)))
                    "$s – $e"
                } else {
                    range.label
                }
                add(ActiveFilterChip("range", rangeTitle) {
                    range = HistoryRange.CURRENT_CYCLE
                })
            }
            if (selectedAccounts.isNotEmpty()) {
                val label = selectedAccounts.singleOrNull()?.let { accountLabels[it] ?: "已选账号" }
                add(ActiveFilterChip("acc", label ?: "${selectedAccounts.size} 个账号") { selectedAccounts = emptySet() })
            }
            if (selectedModels.isNotEmpty()) {
                val label = selectedModels.singleOrNull()?.let(Catalog::canonicalDisplayModel)
                add(ActiveFilterChip("model", label ?: "${selectedModels.size} 个模型", monospaced = label != null) {
                    selectedModels = emptySet()
                })
            }
            if (selectedKeys.isNotEmpty()) {
                val label = selectedKeys.singleOrNull()?.let { keyOptions[it] ?: "API Key" } ?: "${selectedKeys.size} 个 API Key"
                add(ActiveFilterChip("apiKey", label) { selectedKeys = emptySet() })
            }
            if (selectedProtocols.isNotEmpty()) {
                val label = selectedProtocols.singleOrNull()?.label ?: "${selectedProtocols.size} 种协议"
                add(ActiveFilterChip("proto", label) { selectedProtocols = emptySet() })
            }
        }
    }
    val activeFilterCount = activeChips.size
    val filtered = activeFilterCount > 0 || status != InvocationFilter.ALL || query.isNotEmpty()
    val colors = MaterialTheme.colorScheme

    Column(Modifier.fillMaxSize()) {
        Row(
            Modifier.fillMaxWidth().padding(bottom = 2.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            GatewaySegments(
                InvocationFilter.entries, status,
                label = { category -> "${category.label} ${number(result?.counts?.getValue(category) ?: 0)}" },
                modifier = Modifier.weight(1f), compact = true,
            ) { status = it }
            Surface(
                onClick = { showFilterSheet = true },
                shape = RoundedCornerShape(9.dp),
                color = if (activeFilterCount > 0) colors.primaryContainer else colors.surfaceVariant,
                contentColor = if (activeFilterCount > 0) colors.primary else colors.onSurface,
                modifier = Modifier.heightIn(min = 34.dp),
            ) {
                Row(
                    Modifier.padding(horizontal = 8.dp, vertical = 5.dp),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(5.dp),
                ) {
                    Icon(BridgeIcons.Filter, contentDescription = null, modifier = Modifier.size(15.dp))
                    Text("筛选", style = MaterialTheme.typography.labelMedium, fontWeight = FontWeight.SemiBold)
                    if (activeFilterCount > 0) {
                        Box(
                            Modifier
                                .heightIn(min = 18.dp)
                                .widthIn(min = 18.dp)
                                .background(colors.primary, CircleShape)
                                .padding(horizontal = 5.dp),
                            contentAlignment = Alignment.Center,
                        ) {
                            Text(
                                "$activeFilterCount",
                                style = MaterialTheme.typography.labelSmall.copy(fontFeatureSettings = "tnum"),
                                fontWeight = FontWeight.Bold,
                                color = colors.onPrimary,
                            )
                        }
                    }
                }
            }
        }
        val scroll = rememberSaveable(
            range, customStartMs, customEndMs, selectedAccounts, selectedProtocols, selectedKeys, selectedModels, status, query,
            saver = LazyListState.Saver,
        ) { LazyListState() }
        LazyColumn(Modifier.weight(1f), state = scroll, contentPadding = tabListPadding(horizontal = 0.dp, top = 0.dp)) {
            if (activeChips.isNotEmpty()) item(key = "inv-filters") {
                FlowRow(
                    modifier = Modifier.padding(bottom = 8.dp),
                    horizontalArrangement = Arrangement.spacedBy(6.dp),
                    verticalArrangement = Arrangement.spacedBy(6.dp),
                    itemVerticalAlignment = Alignment.CenterVertically,
                ) {
                    activeChips.forEach { chip ->
                        Row(
                            Modifier
                                .heightIn(min = 28.dp)
                                .clip(CircleShape)
                                .background(colors.primaryContainer)
                                .clickable(role = Role.Button, onClickLabel = "移除筛选", onClick = chip.onRemove)
                                .padding(start = 10.dp, end = 5.dp, top = 4.dp, bottom = 4.dp),
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.spacedBy(4.dp),
                        ) {
                            Text(
                                chip.title, modifier = Modifier.weight(1f, fill = false),
                                style = if (chip.monospaced) {
                                    MaterialTheme.typography.labelSmall.copy(fontFamily = FontFamily.Monospace)
                                } else {
                                    MaterialTheme.typography.labelMedium
                                },
                                color = colors.primary,
                                fontWeight = FontWeight.Medium,
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
                            )
                            Box(
                                Modifier.size(18.dp).background(colors.primary.copy(alpha = 0.16f), CircleShape),
                                contentAlignment = Alignment.Center,
                            ) {
                                Icon(BridgeIcons.Close, null, Modifier.size(11.dp), tint = colors.primary)
                            }
                        }
                    }
                    if (activeChips.size > 1) {
                        Box(
                            Modifier
                                .heightIn(min = 28.dp)
                                .clip(CircleShape)
                                .clickable(role = Role.Button) {
                                    range = HistoryRange.CURRENT_CYCLE
                                    selectedAccounts = emptySet()
                                    selectedModels = emptySet()
                                    selectedProtocols = emptySet()
                                    selectedKeys = emptySet()
                                }
                                .padding(horizontal = 8.dp, vertical = 4.dp),
                            contentAlignment = Alignment.Center,
                        ) {
                            Text(
                                if (activeChips.size >= 3) "清除" else "全部清除",
                                style = MaterialTheme.typography.labelMedium,
                                fontWeight = FontWeight.SemiBold,
                                color = colors.onSurfaceVariant,
                            )
                        }
                    }
                }
            }
            if (result == null) {
                item { EmptyContent("正在加载调用记录…") }
                return@LazyColumn
            }
            item(key = "inv-statistics") {
                Column(Modifier.padding(bottom = 6.dp), verticalArrangement = Arrangement.spacedBy(10.dp)) {
                    InvocationStatistics(result.statistics)
                    val prefix = if (range == HistoryRange.CURRENT_CYCLE) "本额度周期 · " else ""
                    Text(
                        "${prefix}共 ${number(result.totals.counts.total)} 条",
                        modifier = Modifier.fillMaxWidth().padding(horizontal = 2.dp),
                        style = MaterialTheme.typography.bodySmall.copy(fontFeatureSettings = "tnum"),
                        color = colors.onSurfaceVariant,
                    )
                }
            }
            if (shown.isEmpty()) item { EmptyContent(if (filtered) "没有符合当前筛选的调用记录" else "暂无调用记录") }
            dayGroups.forEachIndexed { index, group ->
                stickyHeader(key = "inv-day-$index-${group.day}") {
                    StickyDateHeader(dayHeader(group.day, today), count = result.dayCounts[group.day])
                }
                groupedRows(group.items, key = { it.id }) { record -> InvocationRow(runtime, record, { nav.open(Page.Invocation(record.id)) }) }
                if (index < dayGroups.lastIndex) {
                    item(key = "inv-gap-$index-${group.day}") { Spacer(Modifier.height(6.dp)) }
                }
            }
            if (result.totals.counts.total > limit) item { GatewayAction(onClick = { limit += 50 }, modifier = Modifier.fillMaxWidth()) { Text("加载更多") } }
        }
    }

    if (showFilterSheet) {
        val accountTiers = remember(records, preferences.accounts) {
            buildMap<String, AccountTier> {
                putAll(records.archive.tiersWith(records.additions))
                preferences.accounts.forEach { if (it.tier != AccountTier.UNKNOWN) put(it.id, it.tier) }
            }
        }
        val accountOptions = remember(accountLabels, selectedAccounts, preferences.accounts) {
            val ordered = preferences.accounts.map { it.id } +
                accountLabels.keys.filter { id -> preferences.accounts.none { it.id == id } }.sortedBy { accountLabels[it].orEmpty() }
            (ordered + selectedAccounts).distinct()
        }
        val archivedCounts by key(archive, cutoff, untilExclusive, selectedAccounts, selectedProtocols, selectedKeys, currentKeys) {
            produceState<Map<String, Int>>(emptyMap()) {
                value = withContext(Dispatchers.Default) {
                    filter.modelCounts(archive.records) { ensureActive() }
                }
            }
        }
        val modelCounts = remember(records.additions, archivedCounts, filter) {
            filter.modelCounts(records.additions, archivedCounts)
        }
        val allKnownModels = remember(preferences.accounts, historicalOptions.models, modelCounts, selectedModels) {
            val catalog = Catalog.merge(preferences.accounts).entries.map { it.model.name }
            ModelQuotaStore.orderedUniqueUpstreamModels(
                catalog + historicalOptions.models + modelCounts.keys + selectedModels,
                emptyMap(), emptyList(), excludeAliases = false,
            )
        }
        InvocationFilterSheet(
            quotaInstant = quota,
            range = range,
            customStartMs = customStartMs,
            customEndMs = customEndMs,
            selectedAccounts = selectedAccounts,
            accountOptions = accountOptions,
            accountLabels = accountLabels,
            accountTiers = accountTiers,
            selectedModels = selectedModels,
            allKnownModels = allKnownModels,
            modelCounts = modelCounts,
            selectedProtocols = selectedProtocols,
            selectedKeys = selectedKeys,
            keyOptions = keyOptions,
            onSelectKey = { selectedKeys = selectedKeys.toggleChoice(it) },
            activeFilterCount = activeFilterCount,
            onSelectRange = { next ->
                if (next == HistoryRange.CUSTOM && range != HistoryRange.CUSTOM) {
                    customStartMs = currentStart
                    customEndMs = System.currentTimeMillis()
                }
                range = next
            },
            onChangeCustomStart = { customStartMs = it },
            onChangeCustomEnd = { customEndMs = it },
            onSelectAccount = { selectedAccounts = selectedAccounts.toggleChoice(it) },
            onSelectModel = { selectedModels = selectedModels.toggleChoice(it) },
            onSelectProtocol = { selectedProtocols = selectedProtocols.toggleChoice(it) },
            onReset = {
                range = HistoryRange.CURRENT_CYCLE
                selectedAccounts = emptySet()
                selectedModels = emptySet()
                selectedProtocols = emptySet()
                selectedKeys = emptySet()
            },
            onDismiss = { showFilterSheet = false },
        )
    }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun InvocationFilterSheet(
    quotaInstant: Instant,
    range: HistoryRange,
    customStartMs: Long,
    customEndMs: Long,
    selectedAccounts: Set<String>,
    accountOptions: List<String>,
    accountLabels: Map<String, String>,
    accountTiers: Map<String, AccountTier>,
    selectedModels: Set<String>,
    allKnownModels: List<String>,
    modelCounts: Map<String, Int>,
    selectedProtocols: Set<ApiProtocol>,
    selectedKeys: Set<String>,
    keyOptions: Map<String, String>,
    onSelectKey: (String?) -> Unit,
    activeFilterCount: Int,
    onSelectRange: (HistoryRange) -> Unit,
    onChangeCustomStart: (Long) -> Unit,
    onChangeCustomEnd: (Long) -> Unit,
    onSelectAccount: (String?) -> Unit,
    onSelectModel: (String?) -> Unit,
    onSelectProtocol: (ApiProtocol?) -> Unit,
    onReset: () -> Unit,
    onDismiss: () -> Unit,
) {
    val sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true)
    val context = LocalContext.current
    val dark = isBridgeDarkTheme()
    val pickerContext = remember(context, dark) {
        ContextThemeWrapper(context, if (dark) R.style.GatewayPickerDark else R.style.GatewayPickerLight)
    }
    val colors = MaterialTheme.colorScheme
    var modelSearch by rememberSaveable { mutableStateOf("") }
    var showAllKeys by rememberSaveable { mutableStateOf(false) }
    var showAllAccounts by rememberSaveable { mutableStateOf(false) }
    var showAllModels by rememberSaveable { mutableStateOf(false) }

    fun pickDateTime(initialMillis: Long, onPicked: (Long) -> Unit) {
        val zone = ZoneId.systemDefault()
        val initial = Instant.ofEpochMilli(initialMillis).atZone(zone)
        DatePickerDialog(
            pickerContext,
            { _, year, monthZeroBased, dayOfMonth ->
                TimePickerDialog(
                    pickerContext,
                    { _, hourOfDay, minute ->
                        val picked = LocalDateTime.of(year, monthZeroBased + 1, dayOfMonth, hourOfDay, minute)
                            .atZone(zone)
                            .toInstant()
                            .toEpochMilli()
                        onPicked(picked)
                    },
                    initial.hour,
                    initial.minute,
                    true,
                ).show()
            },
            initial.year,
            initial.monthValue - 1,
            initial.dayOfMonth,
        ).show()
    }

    ModalBottomSheet(
        onDismissRequest = onDismiss,
        sheetState = sheetState,
        containerColor = colors.background,
    ) {
        Column(Modifier.fillMaxWidth().navigationBarsPadding().imePadding().padding(horizontal = 16.dp)) {
            Row(
                Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.SpaceBetween,
            ) {
                GatewayAction(onClick = { modelSearch = ""; onReset() },
                    enabled = activeFilterCount > 0 || modelSearch.isNotEmpty()) { Text("重置") }
                Text("筛选", style = MaterialTheme.typography.titleMedium, fontWeight = FontWeight.SemiBold)
                GatewayAction(onClick = onDismiss) { Text("完成", fontWeight = FontWeight.SemiBold) }
            }

            Column(
                Modifier.fillMaxWidth().verticalScroll(rememberScrollState()).padding(top = 8.dp, bottom = 24.dp),
                verticalArrangement = Arrangement.spacedBy(16.dp),
            ) {
                Column(verticalArrangement = Arrangement.spacedBy(6.dp)) {
                    SectionTitle("时间")
                    Surface(
                        modifier = Modifier.fillMaxWidth(),
                        shape = MaterialTheme.shapes.large,
                        color = colors.surface,
                        border = BorderStroke(1.dp, colors.outlineVariant),
                    ) {
                        Column(Modifier.fillMaxWidth()) {
                            HistoryRange.entries.forEachIndexed { idx, item ->
                                if (idx > 0) HorizontalDivider(Modifier.padding(start = 14.dp), color = colors.outlineVariant)
                                val subtitle = when (item) {
                                    HistoryRange.CURRENT_CYCLE -> {
                                        val s = QuotaDay.monthDayHourMinute(QuotaDay.start(quotaInstant))
                                        val e = QuotaDay.monthDayHourMinute(QuotaDay.next(quotaInstant))
                                        "$s – $e"
                                    }
                                    HistoryRange.PREVIOUS_CYCLE -> {
                                        val s = QuotaDay.monthDayHourMinute(QuotaDay.previousStart(quotaInstant))
                                        val e = QuotaDay.monthDayHourMinute(QuotaDay.start(quotaInstant))
                                        "$s – $e"
                                    }
                                    HistoryRange.LAST_24_HOURS -> {
                                        val s = QuotaDay.monthDayHourMinute(Instant.ofEpochMilli(System.currentTimeMillis() - 86_400_000L))
                                        "$s 起"
                                    }
                                    HistoryRange.CUSTOM -> {
                                        val s = QuotaDay.monthDayHourMinute(Instant.ofEpochMilli(minOf(customStartMs, customEndMs)))
                                        val e = QuotaDay.monthDayHourMinute(Instant.ofEpochMilli(maxOf(customStartMs, customEndMs)))
                                        "$s – $e"
                                    }
                                    else -> null
                                }
                                Row(
                                    modifier = Modifier
                                        .fillMaxWidth()
                                        .clickable { onSelectRange(item) }
                                        .padding(horizontal = 14.dp, vertical = 11.dp),
                                    verticalAlignment = Alignment.CenterVertically,
                                    horizontalArrangement = Arrangement.SpaceBetween,
                                ) {
                                    Column(verticalArrangement = Arrangement.spacedBy(2.dp)) {
                                        Text(item.label, style = MaterialTheme.typography.bodyMedium)
                                        if (subtitle != null) {
                                            Text(
                                                subtitle,
                                                style = MaterialTheme.typography.labelSmall.copy(fontFeatureSettings = "tnum"),
                                                color = colors.onSurfaceVariant,
                                            )
                                        }
                                    }
                                    if (range == item) {
                                        Icon(BridgeIcons.Check, "已选中", Modifier.size(18.dp), tint = colors.primary)
                                    }
                                }
                            }

                            if (range == HistoryRange.CUSTOM) {
                                HorizontalDivider(Modifier.padding(start = 14.dp), color = colors.outlineVariant)
                                Row(
                                    Modifier
                                        .fillMaxWidth()
                                        .clickable { pickDateTime(customStartMs, onChangeCustomStart) }
                                        .padding(horizontal = 14.dp, vertical = 11.dp),
                                    horizontalArrangement = Arrangement.SpaceBetween,
                                    verticalAlignment = Alignment.CenterVertically,
                                ) {
                                    Text("开始", style = MaterialTheme.typography.bodyMedium)
                                    Text(
                                        QuotaDay.monthDayHourMinute(Instant.ofEpochMilli(customStartMs)),
                                        style = MaterialTheme.typography.bodySmall.copy(fontFamily = FontFamily.Monospace),
                                        color = colors.primary,
                                        fontWeight = FontWeight.Medium,
                                    )
                                }
                                HorizontalDivider(Modifier.padding(start = 14.dp), color = colors.outlineVariant)
                                Row(
                                    Modifier
                                        .fillMaxWidth()
                                        .clickable { pickDateTime(customEndMs, onChangeCustomEnd) }
                                        .padding(horizontal = 14.dp, vertical = 11.dp),
                                    horizontalArrangement = Arrangement.SpaceBetween,
                                    verticalAlignment = Alignment.CenterVertically,
                                ) {
                                    Text("结束", style = MaterialTheme.typography.bodyMedium)
                                    Text(
                                        QuotaDay.monthDayHourMinute(Instant.ofEpochMilli(customEndMs)),
                                        style = MaterialTheme.typography.bodySmall.copy(fontFamily = FontFamily.Monospace),
                                        color = colors.primary,
                                        fontWeight = FontWeight.Medium,
                                    )
                                }
                            }
                        }
                    }
                }

                if (accountOptions.isNotEmpty()) {
                    FilterOptions("账号", selectedAccounts.size) {
                        FilterChoice("全部账号", selectedAccounts.isEmpty(), { onSelectAccount(null) }, reset = true)
                        val visible = if (showAllAccounts) accountOptions else accountOptions.filterIndexed { index, id ->
                            index < 5 || id in selectedAccounts
                        }
                        visible.forEach { id ->
                            FilterChoice(accountLabels[id] ?: "历史账号", id in selectedAccounts, { onSelectAccount(id) },
                                tier = accountTiers[id])
                        }
                        if (visible.size < accountOptions.size) {
                            ExpandFilterOptions("显示其余 ${accountOptions.size - visible.size} 个账号") { showAllAccounts = true }
                        }
                    }
                }
                FilterOptions("API Key", selectedKeys.size) {
                    FilterChoice("全部 API Key", selectedKeys.isEmpty(), { onSelectKey(null) }, reset = true)
                    val visible = keyOptions.entries.filterIndexed { index, item ->
                        showAllKeys || index < 5 || item.key in selectedKeys
                    }
                    visible.forEach { (id, name) ->
                        FilterChoice(name, id in selectedKeys, { onSelectKey(id) })
                    }
                    if (visible.size < keyOptions.size) {
                        ExpandFilterOptions("显示其余 ${keyOptions.size - visible.size} 个 API Key") { showAllKeys = true }
                    }
                }
                val q = modelSearch.trim()
                val matches = allKnownModels.filter {
                    q.isEmpty() || Catalog.canonicalDisplayModel(it).contains(q, ignoreCase = true)
                }
                val used = matches.filter { it in modelCounts }.sortedByDescending { modelCounts[it] }
                val unused = matches.filterNot { it in modelCounts }
                val visible = if (showAllModels || q.isNotEmpty()) unused else unused.filter { it in selectedModels }
                FilterOptions("模型", selectedModels.size, search = {
                    if (allKnownModels.size > 6 || modelSearch.isNotEmpty()) {
                        GatewaySearch(modelSearch, { modelSearch = it }, "搜索模型")
                    }
                }) {
                    FilterChoice("全部模型", selectedModels.isEmpty(), { onSelectModel(null) }, reset = true)
                    for (id in used + visible) {
                        FilterChoice(Catalog.canonicalDisplayModel(id), id in selectedModels, { onSelectModel(id) },
                            model = true, count = modelCounts[id])
                    }
                    if (unused.size > visible.size) {
                        ExpandFilterOptions("显示其余 ${unused.size - visible.size} 个未调用的模型") { showAllModels = true }
                    }
                    if (q.isNotEmpty() && matches.isEmpty()) EmptyContent("没有匹配的模型")
                }
                FilterOptions("协议", selectedProtocols.size) {
                    FilterChoice("全部协议", selectedProtocols.isEmpty(), { onSelectProtocol(null) }, reset = true)
                    for (option in ApiProtocol.entries.filterNot { it == ApiProtocol.DEBUG }) {
                        FilterChoice(option.label, option in selectedProtocols, { onSelectProtocol(option) })
                    }
                }
            }
        }
    }
}

@Composable
private fun FilterOptions(title: String, count: Int, search: @Composable () -> Unit = {}, rows: @Composable () -> Unit) {
    Column(verticalArrangement = Arrangement.spacedBy(6.dp)) {
        Row(Modifier.fillMaxWidth(), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.SpaceBetween) {
            SectionTitle(title)
            Text(if (count == 0) "可多选" else "已选 $count 项", style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant)
        }
        search()
        GatewayCard(contentPadding = 0.dp, spacing = 0.dp, content = rows)
    }
}

@Composable
private fun FilterChoice(
    title: String, selected: Boolean, toggle: () -> Unit, reset: Boolean = false,
    tier: AccountTier? = null, model: Boolean = false, count: Int? = null,
) {
    val colors = MaterialTheme.colorScheme
    if (!reset) HorizontalDivider(Modifier.padding(start = 14.dp), thickness = 0.5.dp, color = colors.outlineVariant)
    val action = if (reset) Modifier.clickable(role = Role.Button, onClick = toggle)
        else Modifier.toggleable(value = selected, role = Role.Checkbox, onValueChange = { toggle() })
    Row(Modifier.fillMaxWidth().then(action).heightIn(min = 46.dp).padding(horizontal = 14.dp, vertical = 9.dp),
        verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(7.dp)) {
        Row(Modifier.weight(1f), horizontalArrangement = Arrangement.spacedBy(6.dp),
            verticalAlignment = Alignment.CenterVertically) {
            Text(title, Modifier.weight(1f, fill = false),
                style = if (model) MaterialTheme.typography.bodySmall.copy(fontFamily = FontFamily.Monospace)
                    else MaterialTheme.typography.bodyMedium,
                autoSize = if (model) FitSingleLine(12, 10) else null,
                color = if (model && count == null && !selected) colors.onSurfaceVariant else colors.onSurface,
                maxLines = 2, overflow = TextOverflow.Ellipsis)
            if (tier != null && tier != AccountTier.UNKNOWN) Badge(tier.label, tierColor(tier))
        }
        if (count != null) Text("${number(count)} 次", style = MaterialTheme.typography.labelSmall,
            color = colors.onSurfaceVariant)
        Box(Modifier.size(18.dp).then(if (selected) Modifier.background(colors.primary, CircleShape)
            else Modifier.border(1.25.dp, strongBorderColor(), CircleShape)), contentAlignment = Alignment.Center) {
            if (selected) Icon(BridgeIcons.Check, if (reset) "已选中" else null, Modifier.size(14.dp), tint = colors.onPrimary)
        }
    }
}

@Composable
private fun ExpandFilterOptions(title: String, expand: () -> Unit) {
    val colors = MaterialTheme.colorScheme
    HorizontalDivider(Modifier.padding(start = 14.dp), thickness = 0.5.dp, color = colors.outlineVariant)
    Row(Modifier.fillMaxWidth().clickable(onClick = expand).heightIn(min = 44.dp).padding(horizontal = 14.dp),
        horizontalArrangement = Arrangement.SpaceBetween, verticalAlignment = Alignment.CenterVertically) {
        Text(title, Modifier.weight(1f), style = MaterialTheme.typography.bodySmall, color = colors.primary)
        Icon(BridgeIcons.Down, null, Modifier.size(16.dp), tint = colors.primary)
    }
}

private data class DayGroup<K, T>(val day: K, val items: List<T>)

private fun <K, T> groupByLocalDay(items: List<T>, dayOf: (T) -> K): List<DayGroup<K, T>> {
    val result = mutableListOf<Pair<K, MutableList<T>>>()
    for (item in items) {
        val day = dayOf(item)
        val last = result.lastOrNull()
        if (last != null && last.first == day) {
            last.second.add(item)
        } else {
            result.add(day to mutableListOf(item))
        }
    }
    return result.map { (day, bucket) -> DayGroup(day, bucket) }
}

@Composable
private fun StickyDateHeader(title: String, count: Int? = null) {
    val colors = MaterialTheme.colorScheme
    Row(
        Modifier.fillMaxWidth().background(colors.background).padding(top = 8.dp, bottom = 6.dp).semantics { heading() },
        horizontalArrangement = Arrangement.SpaceBetween,
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Text(title, style = MaterialTheme.typography.labelMedium, fontWeight = FontWeight.SemiBold, color = colors.onSurfaceVariant)
        if (count != null) {
            Text(
                "${number(count)} 条",
                style = MaterialTheme.typography.labelSmall.copy(fontFeatureSettings = "tnum"),
                color = colors.onSurfaceVariant.copy(alpha = 0.8f),
            )
        }
    }
}

private fun <T> LazyListScope.groupedRows(records: List<T>, key: (T) -> Any, row: @Composable (T) -> Unit) {
    itemsIndexed(records, key = { _, record -> key(record) }) { index, record ->
        val first = index == 0
        val last = index == records.lastIndex
        val colors = MaterialTheme.colorScheme
        val cardShape = MaterialTheme.shapes.large
        val square = CornerSize(0.dp)
        val shape = cardShape.copy(
            topStart = if (first) cardShape.topStart else square,
            topEnd = if (first) cardShape.topEnd else square,
            bottomStart = if (last) cardShape.bottomStart else square,
            bottomEnd = if (last) cardShape.bottomEnd else square,
        )
        Column(Modifier.fillMaxWidth().clip(shape).background(colors.surface).drawWithCache {
            val stroke = Stroke(2.dp.toPx())
            // Extend the outline beyond adjoining rows so only the outer group edges remain visible.
            val top = if (first) 0f else stroke.width
            val bottom = if (last) 0f else stroke.width
            val outline = shape.createOutline(Size(size.width, size.height + top + bottom), layoutDirection, this)
            onDrawWithContent {
                drawContent()
                translate(top = -top) { drawOutline(outline, colors.outlineVariant, style = stroke) }
            }
        }) {
            row(record)
            if (!last) HorizontalDivider(Modifier.padding(horizontal = 12.dp), thickness = 0.5.dp, color = colors.outlineVariant)
        }
    }
}


private fun invocationStatistics(totals: InvocationTotals): List<Triple<String, String, String>> {
    val counts = totals.counts
    val cancelled = totals.cancelled
    val ttft = totals.averageFirstMs?.roundToLong()
    val input = totals.input
    val output = totals.output
    val cached = totals.cached
    val thinking = totals.thinking
    val success = percentage(counts.success.toDouble(), (counts.success + counts.errors).toDouble())
    val speed = generationSpeed(counts.averageSpeed)
    return listOf(
        Triple("调用", "${number(counts.total)} 次", if (cancelled > 0) "成功率 $success · 取消 ${number(cancelled)}" else "成功率 $success"),
        Triple("平均首字", duration(ttft), "生成均速 $speed"),
        Triple("输入 Token", compactTokens(input.toLong()), "缓存命中 ${percentage(cached, input)}"),
        Triple("输出 Token", compactTokens(output.toLong()), "含思考 ${percentage(thinking, output)}"),
    )
}

@Composable
private fun InvocationStatistics(stats: List<Triple<String, String, String>>) {
    Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
        stats.chunked(2).forEach { row ->
            Row(Modifier.height(IntrinsicSize.Min), horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                row.forEach { (title, value, note) -> StatCard(title, value, note, Modifier.weight(1f).fillMaxHeight()) }
            }
        }
    }
}

@Composable
private fun StatCard(title: String, value: String, note: String?, modifier: Modifier) = GatewayCard(modifier, contentPadding = 10.dp, spacing = 2.dp) {
    Text(title, style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
    Text(value, modifier = Modifier.fillMaxWidth(), style = MaterialTheme.typography.titleMedium.copy(fontFeatureSettings = "tnum"),
        fontWeight = FontWeight.SemiBold, autoSize = TextAutoSize.StepBased(minFontSize = 11.sp, maxFontSize = 16.sp), maxLines = 1,
        overflow = TextOverflow.Ellipsis)
    if (note != null) Text(note, style = MaterialTheme.typography.labelSmall.copy(fontFeatureSettings = "tnum", lineBreak = LineBreak.Heading),
        color = MaterialTheme.colorScheme.onSurfaceVariant)
}

private fun compactTokens(count: Long): String {
    val sign = if (count < 0) "-" else ""
    val value = kotlin.math.abs(count).toDouble()
    if (value < 1_000.0) return "$sign${value.toLong()}"
    val units = arrayOf("K", "M", "B", "T")
    var scaled = value / 1_000.0
    var unitIndex = 0
    while (scaled >= 999.5 && unitIndex < units.lastIndex) {
        scaled /= 1_000.0
        unitIndex++
    }
    val formatted = when {
        scaled >= 100.0 -> String.format(Locale.US, "%.0f", scaled)
        scaled >= 10.0 -> String.format(Locale.US, "%.1f", scaled).removeSuffix(".0")
        else -> String.format(Locale.US, "%.2f", scaled).trimEnd('0').trimEnd('.')
    }
    return "$sign$formatted${units[unitIndex]}"
}
private fun generationSpeed(value: Double?): String = value?.let { "${number(it.roundToLong())} t/s" } ?: "—"

private val InvocationRecord.cachedInput: Long get() = cacheTokens.coerceIn(0L, inputTokens?.coerceAtLeast(0L) ?: 0L)

private fun percentage(count: Double, total: Double): String =
    if (total > 0.0) String.format(Locale.ROOT, "%.1f", count / total * 100.0).removeSuffix(".0") + "%" else "—"

private fun isStreamingDelivery(delivery: String): Boolean =
    delivery == "SSE" || delivery == "JSON 流" || delivery == "流式"

private fun deliveryShortLabel(delivery: String): String =
    if (isStreamingDelivery(delivery)) "流式" else "非流"

private fun deliveryDetailLabel(delivery: String): String = when (delivery) {
    "SSE" -> "流式（SSE）"
    "JSON 流" -> "流式（JSON 流）"
    "流式" -> "流式"
    else -> "非流"
}

@Composable
private fun deliveryTagColor(delivery: String): Color =
    if (isStreamingDelivery(delivery)) thinkingColor() else tierColor(AccountTier.PRO)

@Composable
private fun RecordModelName(name: String, modifier: Modifier, maxLines: Int = 2) {
    Text(
        name, modifier, style = MaterialTheme.typography.titleSmall.copy(lineBreak = LineBreak.Heading),
        fontFamily = FontFamily.Monospace, fontWeight = FontWeight.SemiBold,
        autoSize = FitSingleLine(preferred = 14, minimum = 11),
        maxLines = maxLines, overflow = TextOverflow.Ellipsis,
    )
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun InvocationRow(runtime: BridgeRuntime, record: InvocationRecord, open: () -> Unit, compact: Boolean = false) {
    Column(Modifier.fillMaxWidth().clickable(role = Role.Button, onClick = open).padding(horizontal = 12.dp, vertical = 11.dp),
        verticalArrangement = Arrangement.spacedBy(6.dp)) {
        Row(Modifier.fillMaxWidth(), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(7.dp)) {
            InvocationStatusTag(record)
            RecordModelName(record.model.ifBlank { record.path }, Modifier.weight(1f))
            Text(
                if (compact) compactRowTime(record.startedAt) else localTime(record.startedAt),
                style = MaterialTheme.typography.labelSmall.copy(fontFeatureSettings = "tnum"),
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
        }
        FlowRow(
            Modifier.fillMaxWidth(),
            verticalArrangement = Arrangement.spacedBy(4.dp),
            horizontalArrangement = Arrangement.spacedBy(5.dp),
        ) {
            Badge(record.protocol.label, MaterialTheme.colorScheme.primary)
            Badge(deliveryShortLabel(record.delivery), deliveryTagColor(record.delivery))
            if (record.accountLabel.isNotBlank()) {
                SecondaryTag(record.accountLabel)
            }
            if (record.tier != AccountTier.UNKNOWN) {
                Badge(record.tier.label, tierColor(record.tier))
            }
        }
        val error = record.error
        if (!error.isNullOrBlank()) {
            Text(error, maxLines = if (compact) 1 else 2, overflow = TextOverflow.Ellipsis,
                color = invocationErrorTextColor(record), style = MaterialTheme.typography.bodySmall)
        } else if (!compact && (record.inputTotal != null || record.outputTotal != null)) {
            val inputNote = buildList {
                if (record.cachedInput > 0) {
                    add("缓存 ${number(record.cachedInput)}")
                    add(percentage(record.cachedInput.toDouble(), (record.inputTotal ?: 0L).toDouble()))
                }
                if (record.toolInputTokens > 0) add("工具 ${number(record.toolInputTokens)}")
            }.joinToString(" · ").takeIf(String::isNotEmpty)
            val outputNote = record.thinkingTokens.takeIf { it > 0 }?.let { "思考 ${number(it)}" }
            Row(Modifier.fillMaxWidth().height(IntrinsicSize.Min), horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                InvocationTokenCell("输入", record.inputTotal, inputNote, if (record.cachedInput > 0) positive() else toolInputColor(), Modifier.weight(1f))
                VerticalDivider(color = MaterialTheme.colorScheme.outlineVariant)
                InvocationTokenCell("输出", record.outputTotal, outputNote, MaterialTheme.colorScheme.primary, Modifier.weight(1f))
            }
        }
        InvocationTimingLine(record, compact)
        val recovered = if (record.httpStatus == 499 && record.responseSaved) currentCapture(runtime, record.captureId) else null
        InvocationTags(record, recovered, schedulingOnly = compact)
    }
}

@Composable
private fun InvocationTimingLine(record: InvocationRecord, compact: Boolean) {
    val active = record.status == InvocationStatus.ACTIVE
    val elapsedSeconds = if (active && record.durationMs == null) {
        val owner = LocalLifecycleOwner.current
        val startedAt = record.startedAt
        val seconds by produceState((System.currentTimeMillis() - startedAt).coerceAtLeast(0) / 1000, owner, startedAt) {
            owner.lifecycle.repeatOnLifecycle(Lifecycle.State.STARTED) {
                while (true) {
                    val elapsed = (System.currentTimeMillis() - startedAt).coerceAtLeast(0)
                    value = elapsed / 1000
                    delay(1000 - elapsed % 1000)
                }
            }
        }
        seconds
    } else null
    val timings = buildList {
        if (compact && record.error == null) {
            val input = record.inputTotal
            val output = record.outputTotal
            if (input != null && output != null) add("输入 ${number(input)} · 输出 ${number(output)}")
        }
        record.ttftMs?.let { add("首字 ${duration(it)}") }
        if (record.stream && record.ttftMs == null && active) add("等待首字")
        record.durationMs?.let { add("耗时 ${duration(it)}") }
        elapsedSeconds?.let { add("已用 ${it}s") }
        if (!compact) record.tokensPerSecond?.let { add(generationSpeed(it)) }
    }
    val generating = !compact && record.stream && active && record.ttftMs != null
    if (timings.isEmpty() && !generating) return
    val colors = MaterialTheme.colorScheme
    Text(
        buildAnnotatedString {
            append(timings.joinToString(" · "))
            if (generating) {
                if (timings.isNotEmpty()) append(" · ")
                withStyle(SpanStyle(color = colors.primary)) { append("生成中") }
            }
        },
        style = MaterialTheme.typography.labelSmall.copy(fontFeatureSettings = "tnum"),
        color = colors.onSurfaceVariant,
    )
}

@Composable
private fun invocationErrorTextColor(record: InvocationRecord): Color =
    if (record.status == InvocationStatus.CANCELLED) MaterialTheme.colorScheme.onSurfaceVariant else MaterialTheme.colorScheme.error

@Composable
private fun InvocationTokenCell(title: String, count: Long?, note: String?, tone: Color, modifier: Modifier) {
    Column(modifier, verticalArrangement = Arrangement.spacedBy(2.dp)) {
        val style = MaterialTheme.typography.bodySmall.copy(fontFeatureSettings = "tnum")
        Row(horizontalArrangement = Arrangement.spacedBy(4.dp)) {
            Text(title, style = style, color = MaterialTheme.colorScheme.onSurfaceVariant)
            Text(count?.let(::number) ?: "—", style = style, fontWeight = FontWeight.SemiBold)
        }
        note?.let { Text(it, style = MaterialTheme.typography.labelSmall.copy(fontFeatureSettings = "tnum"), color = tone) }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun InvocationTags(record: InvocationRecord, capture: CaptureSummary?, schedulingOnly: Boolean = false) {
    val tags = buildList {
        if (record.replayOf != null) add("本地回放")
        if (record.responseSaved && record.httpStatus == 499 && capture?.responseSaved == true) add("响应已保存")
        if (record.retryCount > 0) add("重试 ×${record.retryCount}")
        if (record.refreshCount > 0) add("刷新会话 ×${record.refreshCount}")
        if (record.switchCount > 0) add("切号 ×${record.switchCount}")
        if (record.continued > 0) add("续写 ${record.continued} 轮")
        if (!schedulingOnly) {
            val toolCount = record.toolCallCount ?: record.tools.size
            if (toolCount > 0) add("工具 ×$toolCount")
            if (record.groundingSources > 0) add("搜索来源 ${record.groundingSources}")
            if (record.imageInput) add("图片输入")
            if (record.blocked) add("内容拦截")
        }
    }
    if (tags.isNotEmpty()) {
        FlowRow(
            horizontalArrangement = Arrangement.spacedBy(5.dp),
            verticalArrangement = Arrangement.spacedBy(5.dp),
        ) {
            tags.forEach { Badge(it, if (it == "内容拦截") pendingAccountColor() else MaterialTheme.colorScheme.primary) }
        }
    }
}

private fun isCancelledInvocation(record: InvocationRecord): Boolean =
    record.status == InvocationStatus.CANCELLED || record.httpStatus == 499

private fun invocationStatusLabel(record: InvocationRecord): String =
    if (isCancelledInvocation(record)) {
        "取消"
    } else {
        record.httpStatus?.toString() ?: if (record.status == InvocationStatus.ACTIVE && record.stream) {
            deliveryShortLabel(record.delivery)
        } else record.status.label
    }

@Composable
private fun InvocationStatusTag(record: InvocationRecord) {
    val label = invocationStatusLabel(record)
    val fixedBox = isCancelledInvocation(record) || record.httpStatus != null || label.length <= 2
    StatusCodeBadge(label, invocationColor(record), fixedThreeDigitSize = fixedBox)
}

@Composable
private fun invocationColor(record: InvocationRecord) = when {
    record.status == InvocationStatus.CANCELLED -> MaterialTheme.colorScheme.onSurfaceVariant
    record.httpStatus == 429 || record.blocked -> pendingAccountColor()
    record.status == InvocationStatus.SUCCESS -> positive()
    record.status == InvocationStatus.ACTIVE -> MaterialTheme.colorScheme.primary
    else -> MaterialTheme.colorScheme.error
}

@Composable
private fun currentCapture(runtime: BridgeRuntime, id: String?): CaptureSummary? {
    if (id == null) return null
    val index by runtime.captures.summaries.collectAsStateWithLifecycle()
    val summary = remember(index, id) { index.firstOrNull { it.id == id } }
    return summary?.takeIf { it.remainingMs(runtime.state.snapshot.config.captureHours) > 0 }
}

@Composable
internal fun InvocationScreen(runtime: BridgeRuntime, nav: BridgeNavigation, id: String) {
    val version by runtime.invocations.revision.collectAsStateWithLifecycle()
    val live by runtime.invocations.visible.collectAsStateWithLifecycle()
    val preferences by runtime.state.state.collectAsStateWithLifecycle()
    val context = LocalContext.current
    val toast = LocalToast.current
    var loaded by remember(id) { mutableStateOf(false) }
    val saved by produceState<InvocationRecord?>(null, id, version) {
        value = runtime.invocations.detail(id)
        loaded = true
    }
    val record = live[id] ?: saved
    if (record == null) {
        if (!loaded) Box(Modifier.fillMaxSize(), contentAlignment = Alignment.Center) { CircularProgressIndicator() }
        else EmptyContent("找不到这条调用记录")
        return
    }
    val capture = currentCapture(runtime, record.replayOf ?: record.captureId)
    SelectionContainer {
        InvocationDetail(runtime, record, capture, preferences.config.saveCaptures, nav, copyId = {
            runCatching { copyText(context, "请求 ID", record.id) }.onSuccess { toast("已复制请求 ID") }.onFailure(runtime::report)
        })
    }
}

@Composable
private fun InvocationDetail(runtime: BridgeRuntime, record: InvocationRecord, capture: CaptureSummary?, saveCaptures: Boolean, nav: BridgeNavigation,
    copyId: () -> Unit) {
    LazyColumn(contentPadding = PaddingValues(start = 16.dp, end = 16.dp, top = 10.dp, bottom = 16.dp),
        verticalArrangement = Arrangement.spacedBy(16.dp)) {
        item {
            GatewayCard {
                Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                    InvocationStatusTag(record)
                    Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(4.dp)) {
                        RecordModelName(record.model.ifBlank { record.path }, Modifier.fillMaxWidth(), maxLines = Int.MAX_VALUE)
                        Text(
                            fullDateTime(record.startedAt),
                            style = MaterialTheme.typography.bodySmall.copy(fontFeatureSettings = "tnum"),
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                        )
                        val accountTier = record.tier.takeUnless { it == AccountTier.UNKNOWN }?.label.orEmpty()
                        val meta = listOf(
                            record.protocol.label,
                            deliveryDetailLabel(record.delivery),
                            record.accountLabel,
                            accountTier,
                        ).filter { it.isNotBlank() }.joinToString(" · ")
                        if (meta.isNotEmpty()) {
                            Text(meta, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                        }
                    }
                }
                InvocationTags(record, capture)
                record.error?.let { Text(it, color = invocationErrorTextColor(record), style = MaterialTheme.typography.bodySmall) }
                when {
                    record.replayOf != null -> {
                        val original = record.replayOf.orEmpty()
                        Text("原请求 ID  $original", style = MaterialTheme.typography.bodySmall)
                        if (capture != null) CompactJumpTonalButton("查看原记录") { nav.open(Page.Capture(original)) }
                        else Text("原记录已过期或不存在", style = MaterialTheme.typography.bodySmall)
                    }
                    capture != null -> ReplayActions(runtime, capture, "查看请求与响应") { nav.open(Page.Capture(capture.id)) }
                    record.status == InvocationStatus.ACTIVE -> {
                        val receiving by runtime.gateway.replay.receiving.collectAsStateWithLifecycle()
                        if (record.id in receiving) CompactJumpTonalButton("停止接收") { runtime.gateway.replay.stopReceiving(record.id) }
                        else if (saveCaptures) Text("请求完成后可查看保存的请求与响应。", style = MaterialTheme.typography.bodySmall)
                    }
                    saveCaptures -> Text(
                        "此请求暂无请求与响应记录。",
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                }
            }
        }
        item { InvocationMetrics(record) }
        if (record.events.isNotEmpty()) item { InvocationTimeline(record.events) }
        if (record.inputTotal != null || record.outputTotal != null) item { TokenComposition(record) }
        item {
            Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                SectionTitle("请求信息")
                GatewayCard {
                    Row(Modifier.fillMaxWidth(), verticalAlignment = Alignment.CenterVertically) {
                        Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(4.dp)) {
                            Text("请求 ID", style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                            Text(record.id, style = MaterialTheme.typography.bodySmall.copy(lineBreak = LineBreak.Heading),
                                fontFamily = FontFamily.Monospace, autoSize = FitSingleLine(12, 10))
                        }
                        IconButton(onClick = copyId) { Icon(BridgeIcons.Copy, "复制请求 ID", Modifier.size(20.dp), tint = MaterialTheme.colorScheme.primary) }
                    }
                    if (record.apiKeyName.isNotBlank()) DetailValue("API Key 名称", record.apiKeyName)
                    DetailValue("路径", record.path, monospaced = true)
                    if (record.model.isNotBlank()) DetailValue("客户端模型", record.model, monospaced = true)
                    if (record.upstreamModel.isNotEmpty()) DetailValue("上游模型", record.upstreamModel, monospaced = true)
                    if (record.upstreamModel.isNotBlank()) DetailValue("思考配置", record.thinking ?: "模型默认")
                    if (record.accountLabel.isNotEmpty()) {
                        val account = buildList {
                            add(record.accountLabel)
                            if (record.tier != AccountTier.UNKNOWN) add(record.tier.label)
                            if (record.switchCount > 0) add("尝试 ${record.switchCount + 1} 个")
                        }.joinToString(" · ")
                        DetailValue(if (record.status == InvocationStatus.SUCCESS) "命中账号" else "最后尝试账号", account)
                    }
                    if (record.refreshCount > 0) DetailValue("刷新会话", "${record.refreshCount} 次", monospaced = true)
                    DetailValue("重试 / 续写", "${record.retryCount} 次 / ${record.continued} 轮", monospaced = true)
                    record.finishReason?.let { DetailValue("上游结束原因", it, monospaced = true) }
                    record.clientFinishReason?.takeIf { it != record.finishReason }?.let { DetailValue("客户端结束原因", it, monospaced = true) }
                    record.errorStatus?.let { DetailValue("错误类型", it, monospaced = true) }
                    if (record.tools.isNotEmpty()) DetailValue("工具", record.tools.joinToString(" · "), monospaced = true)
                    if (record.groundingSources > 0) DetailValue("搜索来源", "${record.groundingSources} 个", monospaced = true)
                }
            }
        }
    }
}

@Composable
private fun InvocationMetrics(record: InvocationRecord) {
    val metrics = listOf(
        "首字" to duration(record.ttftMs),
        "总耗时" to duration(record.durationMs),
        "生成速度" to generationSpeed(record.tokensPerSecond),
    )
    if (LocalDensity.current.fontScale >= 1.5f) {
        Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
            metrics.forEach { (title, value) -> StatCard(title, value, null, Modifier.fillMaxWidth()) }
        }
    } else {
        Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.spacedBy(8.dp)) {
            metrics.forEach { (title, value) -> StatCard(title, value, null, Modifier.weight(1f)) }
        }
    }
}

@Composable
private fun InvocationTimeline(events: List<InvocationEvent>) {
    val colors = MaterialTheme.colorScheme
    val connectorColor = strongBorderColor()
    Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
        Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.SpaceBetween, verticalAlignment = Alignment.CenterVertically) {
            SectionTitle("调度与执行时间线")
            Text("相对收到请求", style = MaterialTheme.typography.labelSmall, color = colors.onSurfaceVariant)
        }
        GatewayCard(contentPadding = 12.dp, spacing = 0.dp) {
            events.forEachIndexed { index, event ->
                val (icon, tone) = timelineStyle(event.title)
                val hasNext = index < events.lastIndex
                Row(Modifier.fillMaxWidth().heightIn(min = if (hasNext) 48.dp else 27.dp).height(IntrinsicSize.Min),
                    horizontalArrangement = Arrangement.spacedBy(10.dp)) {
                    Column(Modifier.width(27.dp).fillMaxHeight(), horizontalAlignment = Alignment.CenterHorizontally) {
                        Box(Modifier.size(27.dp).background(tone.copy(alpha = 0.12f), CircleShape), contentAlignment = Alignment.Center) {
                            Icon(icon, contentDescription = null, modifier = Modifier.size(15.dp), tint = tone)
                        }
                        if (hasNext) {
                            Box(Modifier.width(1.dp).weight(1f).background(connectorColor))
                        }
                    }
                    Column(Modifier.weight(1f).padding(top = 3.dp, bottom = if (hasNext) 12.dp else 2.dp),
                        verticalArrangement = Arrangement.spacedBy(4.dp)) {
                        Text(event.timelineTitle, style = MaterialTheme.typography.bodyMedium, fontSize = 13.sp, fontWeight = FontWeight.SemiBold)
                        val detail = event.timelineDetail
                        if (detail.isNotBlank()) Text(detail, style = MaterialTheme.typography.bodySmall, color = colors.onSurfaceVariant)
                    }
                    Text("+${duration(event.offsetMs)}", Modifier.padding(top = 4.dp),
                        style = MaterialTheme.typography.labelSmall.copy(fontFeatureSettings = "tnum"), color = colors.onSurfaceVariant)
                }
            }
        }
    }
}

// 事件原名还用于区分成功、取消和失败。只统一展示文案，已有记录同样适用。
private val InvocationEvent.timelineTitle: String
    get() = when (title) {
        "选中账号" -> "选择账号"
        "网页签名" -> "签名完成"
        "收到首包", "收到上游首段响应" -> "首段响应"
        "长输出续写" -> "自动续写"
        "请求完成", "请求取消", "请求失败" -> "请求结束"
        else -> title
    }

private val InvocationEvent.timelineDetail: String
    get() = detail.ifBlank {
        when (title) {
            "收到首包" -> "收到上游首段内容"
            "收到上游首段响应" -> title
            else -> ""
        }
    }

@Composable
private fun timelineStyle(title: String): Pair<ImageVector, Color> {
    val colors = MaterialTheme.colorScheme
    return when (title) {
        "收到请求" -> BridgeIcons.Priority to colors.onSurfaceVariant
        "解析模型" -> BridgeIcons.Processor to colors.onSurfaceVariant
        "选中账号", "选择账号" -> BridgeIcons.PersonCircle to colors.primary
        "切换账号" -> BridgeIcons.Swap to colors.primary
        "重试" -> BridgeIcons.Refresh to pendingAccountColor()
        "跳过账号" -> BridgeIcons.Skip to pendingAccountColor()
        "模型冷却" -> BridgeIcons.Clock to pendingAccountColor()
        "签名完成", "网页签名" -> BridgeIcons.Signature to colors.primary
        "收到首包", "收到上游首段响应", "首段响应" -> BridgeIcons.Bolt to colors.primary
        "长输出续写", "自动续写" -> BridgeIcons.Append to colors.primary
        "工具调用" -> BridgeIcons.Tools to colors.primary
        "搜索来源" -> BridgeIcons.Search to colors.primary
        "请求完成", "请求结束" -> BridgeIcons.Check to positive()
        "请求取消" -> BridgeIcons.Close to colors.onSurfaceVariant
        "请求失败", "上游尝试失败" -> BridgeIcons.AlertCircle to colors.error
        else -> BridgeIcons.InfoCircle to colors.onSurfaceVariant
    }
}

@Composable
private fun TokenComposition(record: InvocationRecord) {
    val cached = record.cachedInput
    val hasToolInput = record.toolInputTokens > 0
    val rows = listOfNotNull(Triple("未缓存输入", (record.inputTokens ?: 0).coerceAtLeast(0) - cached, MaterialTheme.colorScheme.primary),
        Triple("缓存命中", cached, positive()),
        Triple("工具输入", record.toolInputTokens, toolInputColor()).takeIf { hasToolInput },
        Triple("思考", record.thinkingTokens.coerceAtLeast(0), thinkingColor()),
        Triple("输出正文", (record.outputTokens ?: 0).coerceAtLeast(0), tierColor(AccountTier.PRO)))
    val total = rows.sumOf { it.second.toDouble() }
    val tenths = remember(rows) {
        if (total == 0.0) return@remember emptyList()
        val exact = rows.map { it.second / total * 1000.0 }
        val rounded = exact.map { it.toInt() }.toMutableList()
        exact.indices.sortedByDescending { exact[it] - rounded[it] }.take((1000 - rounded.sum()).coerceAtLeast(0))
            .forEach { rounded[it]++ }
        rounded
    }
    Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
        SectionTitle("Token 构成")
        GatewayCard {
            Row(Modifier.fillMaxWidth().height(IntrinsicSize.Min), horizontalArrangement = Arrangement.spacedBy(10.dp)) {
                val cacheRate = percentage(cached.toDouble(), (record.inputTotal ?: 0L).toDouble())
                val thoughtRate = percentage(record.thinkingTokens.coerceAtLeast(0).toDouble(), (record.outputTotal ?: 0L).toDouble())
                val cacheNote = "缓存命中率 $cacheRate" + if (hasToolInput) " · 含工具输入" else ""
                InvocationTokenTotal("输入", record.inputTotal, cacheNote, Modifier.weight(1f))
                VerticalDivider(color = MaterialTheme.colorScheme.outlineVariant)
                InvocationTokenTotal("输出", record.outputTotal, "思考占比 $thoughtRate", Modifier.weight(1f))
            }
            if (total > 0.0) Row(Modifier.fillMaxWidth().height(8.dp).clip(CircleShape)) {
                rows.filter { it.second > 0 }.forEach { (_, count, color) ->
                    Box(Modifier.weight((count / total).toFloat()).fillMaxHeight().background(color))
                }
            }
            rows.forEachIndexed { index, (label, count, color) ->
                Row(Modifier.fillMaxWidth(), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                    DotStatusText(label, color, Modifier.weight(1f))
                    Text(number(count), style = MaterialTheme.typography.bodySmall.copy(fontFeatureSettings = "tnum"))
                    if (total > 0.0) Text(percentage(tenths[index].toDouble(), 1000.0),
                        style = MaterialTheme.typography.labelSmall.copy(fontFeatureSettings = "tnum"),
                        color = MaterialTheme.colorScheme.onSurfaceVariant)
                }
            }
        }
    }
}

@Composable
private fun InvocationTokenTotal(title: String, count: Long?, note: String, modifier: Modifier) {
    Column(modifier, verticalArrangement = Arrangement.spacedBy(3.dp)) {
        Text(title, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
        Text(count?.let(::number) ?: "—", Modifier.fillMaxWidth(), style = MaterialTheme.typography.titleMedium.copy(fontFeatureSettings = "tnum"),
            fontWeight = FontWeight.SemiBold, autoSize = TextAutoSize.StepBased(minFontSize = 11.sp, maxFontSize = 16.sp), maxLines = 1,
            overflow = TextOverflow.Ellipsis)
        Text(note, style = MaterialTheme.typography.labelSmall.copy(fontFeatureSettings = "tnum"), color = MaterialTheme.colorScheme.onSurfaceVariant)
    }
}

@Composable
private fun CaptureList(runtime: BridgeRuntime, nav: BridgeNavigation, search: String) {
    val armed by runtime.gateway.replay.pending.collectAsStateWithLifecycle()
    val summary by runtime.captures.summaries.collectAsStateWithLifecycle()
    val preferences by runtime.state.state.collectAsStateWithLifecycle()
    var category by rememberSaveable { mutableStateOf<CaptureCategory?>(CaptureCategory.CHAT) }
    val bytes by runtime.captures.savedBytes.collectAsStateWithLifecycle()
    val currentSummary by rememberUpdatedState(summary)
    val zone = ZoneId.systemDefault()
    val grouped by key(category, search, zone) {
        val selected = category
        produceState<List<CaptureDay>?>(null) {
            snapshotFlow { currentSummary }.conflate().collect { entries ->
                value = withContext(Dispatchers.Default) {
                    groupCaptures(entries, selected, search, zone) { ensureActive() }
                }
            }
        }
    }
    val dayGroups = if (summary.isEmpty()) emptyList() else grouped.orEmpty()
    val count = dayGroups.sumOf { it.items.size }
    val today = LocalDate.now()
    LazyColumn(contentPadding = tabListPadding(horizontal = 0.dp, top = 0.dp)) {
        item {
            Column(Modifier.padding(bottom = 4.dp), verticalArrangement = Arrangement.spacedBy(6.dp)) {
                GatewaySegments<CaptureCategory?>(CaptureCategory.entries + listOf(null), category, { it?.label ?: "全部" }) {
                    category = it
                }
                Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.SpaceBetween) {
                    val style = MaterialTheme.typography.labelSmall.copy(fontFeatureSettings = "tnum")
                    val color = MaterialTheme.colorScheme.onSurfaceVariant
                    Text("共 ${number(count)} 条", style = style, color = color)
                    Text("${memory(bytes)} / ${preferences.config.captureLimitMB} MB", style = style, color = color)
                }
            }
        }
        if (grouped != null && dayGroups.isEmpty()) item {
            Column(Modifier.fillMaxWidth().padding(horizontal = 16.dp, vertical = 36.dp),
                verticalArrangement = Arrangement.spacedBy(9.dp), horizontalAlignment = Alignment.CenterHorizontally) {
                val saving = preferences.config.saveCaptures
                val colors = MaterialTheme.colorScheme
                Icon(BridgeIcons.Inbox, contentDescription = null, modifier = Modifier.size(36.dp), tint = colors.outline)
                Text(if (saving) "当前分类下暂无请求与响应" else "请求与响应保存已关闭",
                    style = MaterialTheme.typography.titleSmall, textAlign = TextAlign.Center, fontWeight = FontWeight.Medium)
                Text(if (saving) "发送请求后会在这里展示原始报文" else "可在「设置 → 请求与响应」中开启保存。",
                    style = MaterialTheme.typography.bodySmall, color = colors.onSurfaceVariant, textAlign = TextAlign.Center)
            }
        }
        dayGroups.forEachIndexed { index, group ->
            val keyDay = group.day?.toString() ?: "unknown"
            stickyHeader(key = "cap-day-$index-$keyDay") {
                StickyDateHeader(group.day?.let { dayHeader(it, today) } ?: "未知日期", count = group.items.size)
            }
            groupedRows(group.items, key = { it.id }) { entry -> CaptureRow(entry, armed?.source?.id == entry.id) { nav.open(Page.Capture(entry.id)) } }
            if (index < dayGroups.lastIndex) {
                item(key = "cap-gap-$index-$keyDay") { Spacer(Modifier.height(6.dp)) }
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun CaptureRow(entry: CaptureSummary, waiting: Boolean, open: () -> Unit) {
    Column(
        Modifier.fillMaxWidth().clickable(role = Role.Button, onClick = open).padding(horizontal = 12.dp, vertical = 11.dp),
        verticalArrangement = Arrangement.spacedBy(5.dp),
    ) {
        val secondary = MaterialTheme.colorScheme.onSurfaceVariant
        val smallNumbers = MaterialTheme.typography.labelSmall.copy(fontFeatureSettings = "tnum")
        Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.spacedBy(7.dp), verticalAlignment = Alignment.CenterVertically) {
            CaptureStatusTag(entry.httpStatus)
            RecordModelName(entry.model.ifBlank { entry.clientPath }, Modifier.weight(1f))
            Text(displayLogTime(entry.createdAt), style = smallNumbers, color = secondary)
        }
        FlowRow(
            Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.spacedBy(5.dp),
            verticalArrangement = Arrangement.spacedBy(4.dp),
        ) {
            if (waiting) Badge("待回放", MaterialTheme.colorScheme.primary)
            if (entry.responseSaved && entry.httpStatus == 499) Badge("响应已保存", MaterialTheme.colorScheme.primary)
            if (entry.protocolKind.isNotBlank()) Badge(entry.protocolKind, MaterialTheme.colorScheme.primary)
            if (entry.category == CaptureCategory.CHAT) {
                val streamColor = if (entry.stream) thinkingColor() else tierColor(AccountTier.PRO)
                Badge(if (entry.stream) "流式" else "非流", streamColor)
            } else {
                Badge("其他", secondary)
            }
            if (entry.accountLabel.isNotBlank()) {
                SecondaryTag(entry.accountLabel)
            }
        }
        Text(
            "${duration(entry.durationMs)} · ${memory(entry.byteSize)}",
            style = smallNumbers,
            color = secondary,
        )
    }
}

@Composable
private fun CaptureStatusTag(code: Int, showsProtocol: Boolean = false) {
    val colors = MaterialTheme.colorScheme
    val tone = when (code) {
        in 200..399 -> positive()
        429 -> pendingAccountColor()
        0, 499 -> colors.onSurfaceVariant
        else -> colors.error
    }
    val label = when {
        code == 499 -> "取消"
        code == 0 -> "—"
        showsProtocol -> "HTTP $code"
        else -> code.toString()
    }
    StatusCodeBadge(label, tone, fixedThreeDigitSize = !showsProtocol)
}

@Composable
private fun SecondaryTag(text: String, modifier: Modifier = Modifier) {
    val color = MaterialTheme.colorScheme.onSurfaceVariant
    Surface(modifier, shape = RoundedCornerShape(6.dp), color = color.badgeBackground()) {
        Text(
            text,
            modifier = Modifier.padding(horizontal = 6.dp, vertical = 3.dp),
            style = MaterialTheme.typography.labelSmall,
            color = color,
            fontWeight = FontWeight.SemiBold,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
    }
}

private fun displayLogTime(timestamp: String, date: Boolean = false): String =
    runCatching { localTime(Instant.parse(timestamp).toEpochMilli(), date) }.getOrDefault(timestamp)

private fun displayFullDateTime(timestamp: String): String =
    runCatching { fullDateTime(Instant.parse(timestamp).toEpochMilli()) }.getOrDefault(timestamp)

private const val clipboardCharacterLimit = 150_000

private data class LogClearTarget(val launchId: Long?)

@Composable
private fun RuntimeLogsToolbar(runtime: BridgeRuntime, nav: BridgeNavigation) {
    val context = LocalContext.current
    val resolver = context.applicationContext.contentResolver
    val toast = LocalToast.current
    val scope = rememberCoroutineScope()
    var clear by remember { mutableStateOf<LogClearTarget?>(null) }
    var copying by remember { mutableStateOf(false) }
    var waitingForExport by rememberSaveable { mutableStateOf(false) }
    var exportBatch by rememberSaveable { mutableStateOf<Long?>(null) }
    var exportLevel by rememberSaveable { mutableStateOf<LogLevel?>(null) }
    var exportTerm by rememberSaveable { mutableStateOf("") }

    val exportLogs = rememberLauncherForActivityResult(ActivityResultContracts.CreateDocument("text/plain")) { uri ->
        val target = exportBatch
        val filter = RuntimeLogFilter(exportLevel, exportTerm)
        waitingForExport = false
        exportBatch = null
        exportTerm = ""
        if (uri != null) runtime.scope.perform(runtime) {
            copying = true
            try {
                val exported = withContext(Dispatchers.IO) {
                    val stream = resolver.openOutputStream(uri) ?: error("无法保存日志文件。")
                    stream.bufferedWriter().use { writer -> runtime.logs.writeTo(target, filter, writer) }
                }
                toast(if (exported == 0) "没有符合条件的日志" else if (filter.active) "已保存筛选日志" else "已保存日志")
            } finally { copying = false }
        }
    }
    val selected = nav.selectedLogLaunchId
    val filter = RuntimeLogFilter(nav.logsLevel, nav.logsQuery.trim())
    val hasLiveLogs by remember(runtime) { runtime.logs.latest.map { it.isNotEmpty() }.distinctUntilChanged() }
        .collectAsStateWithLifecycle(initialValue = false)
    val enabled = (selected != null || hasLiveLogs) && !copying && !waitingForExport
    fun startExport() {
        waitingForExport = true
        exportBatch = selected ?: runtime.logs.launchId
        exportLevel = filter.minimum
        exportTerm = filter.term
        try {
            exportLogs.launch("gggateway-logs-$exportBatch.txt")
        } catch (error: Exception) {
            waitingForExport = false
            exportBatch = null
            exportTerm = ""
            toast(error.message ?: "无法导出日志文件")
        }
    }
    IconButton(enabled = enabled, onClick = {
        scope.perform(runtime) {
            copying = true
            try {
                if (runtime.logs.page(selected, limit = 1, filter = filter).isEmpty()) {
                    toast("没有符合条件的日志")
                } else {
                    startExport()
                }
            } finally { copying = false }
        }
    }) {
        Icon(BridgeIcons.Export, if (filter.active) "导出筛选后的日志" else "导出日志文件")
    }
    IconButton(enabled = enabled, onClick = {
        scope.perform(runtime) {
            copying = true
            try {
                val buffer = StringBuilder()
                var copied = 0
                val complete = runtime.logs.visit(selected, filter) { entry ->
                    val line = entry.dumpLine()
                    if (line.length + buffer.length + 1 > clipboardCharacterLimit) false
                    else {
                        buffer.appendLine(line)
                        copied++
                        true
                    }
                }
                when {
                    !complete -> {
                        toast("日志较大，可完整保存为文件")
                        startExport()
                    }
                    copied == 0 -> toast("暂无日志")
                    else -> {
                        copyText(context, "运行日志", buffer.toString(), sensitive = true)
                        toast(if (filter.active) "已复制 $copied 条筛选日志" else "已复制 $copied 条日志")
                    }
                }
            } finally { copying = false }
        }
    }) { Icon(BridgeIcons.Copy, if (filter.active) "复制筛选后的日志" else "复制当前批次日志") }
    IconButton(enabled = enabled, onClick = { clear = LogClearTarget(selected) }) { Icon(BridgeIcons.Trash, "清空所选批次的日志") }
    clear?.let { target ->
        GatewayDialog(onDismissRequest = { clear = null }, title = { Text("清空所选启动批次的日志？") },
            dismissButton = { TextButton(onClick = { clear = null }) { Text("取消") } }, confirmButton = {
                GatewayAction(tone = MaterialTheme.colorScheme.error, onClick = {
                    clear = null
                    scope.perform(runtime) {
                        runtime.logs.clear(target.launchId)
                        if (nav.selectedLogLaunchId == target.launchId) nav.selectedLogLaunchId = null
                        nav.invalidateLogPages()
                    }
                }) { Text("清空") }
            })
    }
}

@Composable
private fun LogLaunchPicker(history: List<LogLaunch>, selected: Long?, onSelect: (Long?) -> Unit) {
    val colors = MaterialTheme.colorScheme
    val timeStyle = MaterialTheme.typography.bodyMedium.copy(fontFeatureSettings = "tnum")
    val value = selected?.let { fullDateTime(it) } ?: "本次启动"
    val shape = RoundedCornerShape(10.dp)
    var expanded by remember { mutableStateOf(false) }
    Box(Modifier.fillMaxWidth()) {
        Row(
            Modifier.fillMaxWidth().clip(shape)
                .clickable(role = Role.Button, onClickLabel = "选择启动批次") { expanded = true }
                .padding(vertical = recordControlInset)
                .background(colors.surface, shape).border(1.dp, colors.outlineVariant, shape)
                .heightIn(min = 48.dp - recordControlInset * 2)
                .padding(horizontal = 12.dp, vertical = 6.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            Text(value, Modifier.weight(1f), style = timeStyle, color = colors.onSurfaceVariant)
            Icon(BridgeIcons.Down, null, Modifier.size(15.dp), tint = colors.outline)
        }
        GatewayMenu(expanded, onDismissRequest = { expanded = false }) {
            @Composable
            fun option(id: Long?, label: String) {
                val checked = id == selected
                DropdownMenuItem(
                    text = {
                        Text(label, style = timeStyle, color = if (checked) colors.primary else colors.onSurface,
                            fontWeight = if (checked) FontWeight.SemiBold else FontWeight.Normal)
                    },
                    trailingIcon = if (checked) ({ Icon(BridgeIcons.Check, "已选中", Modifier.size(17.dp), tint = colors.primary) }) else null,
                    onClick = { expanded = false; if (!checked) onSelect(id) },
                )
            }
            option(null, "本次启动")
            HorizontalDivider(color = colors.outlineVariant)
            history.forEach { option(it.id, fullDateTime(it.started.toEpochMilli())) }
        }
    }
}

@Composable
private fun RuntimeLogs(runtime: BridgeRuntime, nav: BridgeNavigation, search: String) {
    val selected = nav.selectedLogLaunchId
    val revision by runtime.logs.archiveRevision.collectAsStateWithLifecycle()
    val reload = nav.logListRevision
    val level = nav.logsLevel
    val filter = RuntimeLogFilter(level, search.trim())
    var count by rememberSaveable(selected, reload, filter) { mutableIntStateOf(600) }
    val launches by key(reload, revision) {
        produceState<List<LogLaunch>?>(null) { value = runtime.logs.launches() }
    }
    val live = if (selected == null) runtime.logs.latest.collectAsStateWithLifecycle().value else emptyList()
    // The live window is unfiltered. For a search, page the matching rows
    // on disk too, refreshing only when a whole live window has rolled over.
    val window = (live.lastOrNull()?.id ?: 0L) / 600
    var loadFailed by remember(selected, reload, filter) { mutableStateOf(false) }
    val archived = if (selected == null && count == 600 && !filter.active) emptyList() else key(selected, reload, revision, filter) {
        produceState<List<RuntimeLog>?>(null, count, window) {
            if (filter.term.isNotEmpty()) delay(150)
            try {
                value = runtime.logs.page(selected, limit = count, filter = filter)
                loadFailed = false
            } catch (_: java.io.IOException) {
                loadFailed = true
            }
        }.value
    }
    LaunchedEffect(selected, launches) {
        if (selected != null && launches?.none { it.id == selected } == true) nav.selectedLogLaunchId = null
    }
    val days by remember(runtime) { runtime.state.state.map { it.config.logDays }.distinctUntilChanged() }
        .collectAsStateWithLifecycle(initialValue = runtime.state.snapshot.config.logDays)
    val deadlines = remember(archived, days) { archived.orEmpty().mapNotNull { it.expirationTime(days) } }
    val now = deadlineClock(deadlines)
    val saved = remember(archived, days, now) {
        archived.orEmpty().filter { it.expirationTime(days)?.let { time -> time > now } != false }
    }
    val logs = remember(live, saved, filter) {
        val recent = live.asReversed().filter(filter::matches)
        if (saved.isEmpty()) recent else (recent + saved).distinctBy { it.id }.sortedByDescending { it.id }
    }
    LazyColumn(contentPadding = tabListPadding(horizontal = 0.dp, top = 0.dp)) {
        item {
            Column(Modifier.padding(bottom = 12.dp - recordControlInset)) {
                GatewaySegments(listOf(null, LogLevel.INFO, LogLevel.WARN, LogLevel.ERROR), level, { filter ->
                    when (filter) {
                        null -> "全部"
                        LogLevel.ERROR -> "ERROR"
                        else -> "$filter+"
                    }
                }, trackInset = recordControlInset) { nav.logsLevel = it }
                val history = launches.orEmpty()
                if (history.isNotEmpty()) {
                    LogLaunchPicker(history, selected) { nav.selectedLogLaunchId = it }
                }
            }
        }
        groupedRows(logs, key = { it.id }) { entry -> RuntimeLogRow(entry) }
        if (loadFailed) item {
            GatewayAction(onClick = nav::invalidateLogPages, modifier = Modifier.fillMaxWidth()) { Text("读取日志失败，点击重试") }
        } else if (archived == null) item {
            Box(Modifier.fillMaxWidth().padding(14.dp), contentAlignment = Alignment.Center) {
                CircularProgressIndicator(Modifier.size(20.dp))
            }
        } else if (logs.isEmpty()) item { EmptyContent("暂无日志") }
        else if (logs.size >= count) item { GatewayAction(onClick = { count += 600 }, modifier = Modifier.fillMaxWidth()) { Text("加载更早的日志") } }
    }
}

@Composable
private fun RuntimeLogRow(entry: RuntimeLog) {
    val colors = MaterialTheme.colorScheme
    val levelTone = when (entry.level) {
        LogLevel.DEBUG -> colors.onSurfaceVariant
        LogLevel.INFO -> positive()
        LogLevel.WARN -> pendingAccountColor()
        LogLevel.ERROR -> colors.error
    }
    Column(Modifier.fillMaxWidth().padding(horizontal = 12.dp, vertical = 8.dp), verticalArrangement = Arrangement.spacedBy(4.dp)) {
        Row(horizontalArrangement = Arrangement.spacedBy(7.dp), verticalAlignment = Alignment.CenterVertically) {
            val style = MaterialTheme.typography.labelSmall.copy(fontFamily = FontFamily.Monospace, fontFeatureSettings = "tnum")
            Text(displayLogTime(entry.timestamp), style = style, color = colors.onSurfaceVariant)
            Badge(entry.level.name, levelTone)
            if (entry.category.isNotBlank()) SecondaryTag(entry.category, Modifier.weight(1f, fill = false))
        }
        SelectionContainer {
            Text(entry.message, style = MaterialTheme.typography.bodySmall, fontFamily = FontFamily.Monospace)
        }
    }
}

private enum class CaptureSide(val label: String) { REQUEST("请求"), UPSTREAM("上游响应"), CLIENT("返回客户端") }
private enum class CaptureFormat(val label: String) { MERGED("合并结果"), FRAGMENTS("流式分片"), RAW("原始报文") }
private const val captureTruncationNotice = "[内容过长，已截断]"

@OptIn(ExperimentalMaterial3Api::class)
@Composable
internal fun CaptureScreen(runtime: BridgeRuntime, nav: BridgeNavigation, id: String) {
    val context = LocalContext.current
    val resolver = context.applicationContext.contentResolver
    val toast = LocalToast.current
    val export = rememberLauncherForActivityResult(ActivityResultContracts.CreateDocument("text/plain")) { uri ->
        val pending = nav.captureExport?.takeIf { it.captureId == id }
        if (pending != null) nav.captureExport = null
        if (uri != null && pending != null) runtime.scope.perform(runtime) {
            fun destination() = resolver.openOutputStream(uri)?.bufferedWriter() ?: error("无法保存文件。")
            if (pending.wireIndex != null) {
                check(runtime.captures.exportWireRequest(id, pending.wireIndex, ::destination)) { "找不到已保存的上游请求。" }
            } else if (pending.readClientRequest) {
                check(runtime.captures.exportClientRequest(id, pending.content, pending.requestLine, ::destination)) { "找不到已保存的请求。" }
            } else {
                withContext(Dispatchers.IO) { destination().use { it.write(pending.content) } }
            }
            toast("已保存文件")
        }
    }
    var loading by remember(id) { mutableStateOf(true) }
    val capture by produceState<CapturePreview?>(null, id) {
        value = runtime.captures.preview(id)
        loading = false
    }
    val entry = if (currentCapture(runtime, id) != null) capture?.traffic else null
    if (entry == null) {
        if (loading) Box(Modifier.fillMaxSize(), contentAlignment = Alignment.Center) { CircularProgressIndicator() }
        else EmptyContent("找不到已保存的请求与响应")
        return
    }
    var side by rememberSaveable { mutableStateOf(CaptureSide.REQUEST) }
    var preferred by rememberSaveable(side) { mutableStateOf(if (side == CaptureSide.CLIENT) CaptureFormat.MERGED else CaptureFormat.RAW) }
    var prefersWire by rememberSaveable { mutableStateOf(false) }
    var preferredRound by rememberSaveable { mutableIntStateOf(entry.upstreamRounds.firstOrNull()?.number ?: 1) }
    val wireRounds = remember(entry) { entry.upstreamRounds.filter { it.wireBody.isNotBlank() } }
    val responseRounds = remember(entry) { entry.upstreamRounds.filter { it.rawResponse.isNotBlank() } }
    val hasWire = entry.upstreamWireBody.isNotBlank() || wireRounds.isNotEmpty()
    val showWire = prefersWire && hasWire
    val clientRequest = side == CaptureSide.REQUEST && !showWire
    val rounds = when (side) {
        CaptureSide.REQUEST -> if (showWire) wireRounds else emptyList()
        CaptureSide.UPSTREAM -> responseRounds
        CaptureSide.CLIENT -> emptyList()
    }
    val round = rounds.firstOrNull { it.number == preferredRound } ?: rounds.firstOrNull()
    val wireIndex = if (side == CaptureSide.REQUEST && showWire) {
        round?.let { entry.upstreamRounds.indexOf(it) } ?: -1
    } else null
    val requestTruncated = (clientRequest && capture?.clientRequestTruncated == true) ||
        (wireIndex != null && capture?.truncatedWireIndices?.contains(wireIndex) == true)
    val requestLine = remember(entry.summary.method, entry.summary.clientPath) {
        listOf(entry.summary.method, entry.summary.clientPath).filter(String::isNotBlank).joinToString(" ")
    }
    val preview = remember(entry, side, showWire, round, requestLine) {
        when (side) {
            CaptureSide.REQUEST -> if (showWire) round?.wireBody ?: entry.upstreamWireBody
                else buildList {
                    if (requestLine.isNotEmpty()) add(requestLine)
                    if (entry.clientRequestHeaders.isNotBlank()) add("--- 请求头 ---\n${entry.clientRequestHeaders}")
                    if (entry.clientRequestBody.isNotBlank()) add("--- 请求体 ---\n${entry.clientRequestBody}")
                }.joinToString("\n\n")
            CaptureSide.UPSTREAM -> round?.rawResponse ?: entry.upstreamRawResponse
            CaptureSide.CLIENT -> entry.clientRawResponse
        }
    }
    val merged = when (side) { CaptureSide.REQUEST -> ""; CaptureSide.UPSTREAM -> entry.upstreamMergedResponse; CaptureSide.CLIENT -> entry.clientMergedResponse }
    val chunks = when (side) { CaptureSide.REQUEST -> emptyList(); CaptureSide.UPSTREAM -> entry.upstreamChunks; CaptureSide.CLIENT -> entry.clientChunks }
    val fragments = remember(chunks) { chunks.filter { it.isNotBlank() && it.trim() != captureTruncationNotice } }
    val fragmentLimitReached = remember(chunks) { chunks.any { it.trim() == captureTruncationNotice } }
    val fragmentsTruncated = remember(fragments, fragmentLimitReached) {
        fragmentLimitReached || fragments.any { it.trimEnd().endsWith(captureTruncationNotice) }
    }
    val modes = remember(preview, merged, fragments, fragmentLimitReached, entry.summary.stream) {
        buildList {
            if (merged.isNotBlank() && merged.trim() != preview.trim()) add(CaptureFormat.MERGED)
            if (fragments.size > 1 || fragmentLimitReached || entry.summary.stream && fragments.singleOrNull()?.trim()?.let { it != preview.trim() } == true) {
                add(CaptureFormat.FRAGMENTS)
            }
            if (preview.isNotBlank()) add(CaptureFormat.RAW)
            if (isEmpty() && fragments.isNotEmpty()) add(CaptureFormat.FRAGMENTS)
        }
    }
    val format = preferred.takeIf { it in modes } ?: CaptureFormat.RAW.takeIf { it in modes } ?: modes.firstOrNull()
    val text = when (format) {
        CaptureFormat.MERGED -> merged
        CaptureFormat.RAW -> preview
        else -> ""
    }
    fun exportText(): String = if (format == CaptureFormat.FRAGMENTS) buildString {
        fragments.forEachIndexed { index, fragment ->
            if (index > 0) append("\n\n")
            append("# 分片 ${index + 1}\n")
            append(fragment)
        }
        if (fragmentLimitReached) {
            if (isNotEmpty()) append("\n\n")
            append(captureTruncationNotice)
        }
    } else text
    val copySize = if (format == CaptureFormat.FRAGMENTS) remember(fragments, fragmentLimitReached) {
        fragments.withIndex().sumOf { (index, fragment) -> fragment.length + "# 分片 ${index + 1}\n".length + 2 } +
            if (fragmentLimitReached) captureTruncationNotice.length + 2 else 0
    } else text.length
    fun copyCapture(label: String, value: String, message: String) {
        runCatching { copyText(context, label, value, sensitive = true) }.onSuccess { toast(message) }.onFailure(runtime::report)
    }
    Column(Modifier.fillMaxSize().padding(horizontal = 16.dp)) {
        CaptureHeader(runtime, entry.summary) { invocation -> nav.open(Page.Invocation(invocation)) }
        GatewaySegments(CaptureSide.entries, side, { it.label }) { side = it }
        LazyColumn(contentPadding = PaddingValues(bottom = 16.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
            item {
                if (side == CaptureSide.REQUEST && hasWire) {
                    GatewaySegments(listOf(false, true), showWire, { if (it) "发往上游" else "客户端请求" }) { prefersWire = it }
                }
                if (round != null && format == CaptureFormat.RAW && rounds.size > 1) {
                    ChoiceSetting("上游轮次", round.number, rounds.map { it.number }, { "第 $it 轮" }) { preferredRound = it }
                }
                if (modes.size > 1 && format != null) {
                    GatewaySegments(modes, format, { mode ->
                        if (mode == CaptureFormat.FRAGMENTS && fragments.isNotEmpty()) "${mode.label} (${fragments.size})" else mode.label
                    }) { preferred = it }
                }
            }
            if (text.isEmpty() && format != CaptureFormat.FRAGMENTS) item { EmptyContent("没有保存该部分的数据") }
            else {
                item {
                    Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.spacedBy(8.dp, Alignment.End)) {
                        if (!requestTruncated && copySize <= clipboardCharacterLimit) GatewayAction(onClick = {
                            copyCapture("请求与响应", exportText(), "已复制")
                        }) { Text(if (format == CaptureFormat.FRAGMENTS) "复制全部分片" else "复制") }
                        GatewayAction(enabled = nav.captureExport == null, onClick = {
                            nav.captureExport = if (clientRequest) CaptureExport(
                                id,
                                entry.clientRequestHeaders,
                                readClientRequest = true,
                                requestLine = requestLine,
                            ) else if (wireIndex != null) {
                                CaptureExport(id, "", wireIndex = wireIndex)
                            } else CaptureExport(id, exportText())
                            runCatching { export.launch("gggateway-capture-${entry.summary.id.take(8)}.txt") }.onFailure {
                                nav.captureExport = null
                                runtime.report(it)
                            }
                        }) { Text("存为文件") }
                    }
                }
                if (format == CaptureFormat.FRAGMENTS) {
                    itemsIndexed(fragments) { index, fragment ->
                        val label = "分片 ${index + 1}"
                        GatewayCard {
                            Row(Modifier.fillMaxWidth(), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.SpaceBetween) {
                                Text(label, style = MaterialTheme.typography.titleSmall)
                                IconButton(onClick = { copyCapture(label, fragment, "已复制$label") }) { Icon(BridgeIcons.Copy, "复制$label") }
                            }
                            CaptureCode(fragment)
                        }
                    }
                    if (fragmentsTruncated) item {
                        Text("部分分片已截断", style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                    }
                } else item { GatewayCard { CaptureCode(text, requestTruncated) } }
            }
        }
    }
}

@Composable
private fun CompactJumpTonalButton(
    text: String,
    icon: ImageVector? = null,
    onClick: () -> Unit,
) {
    val colors = MaterialTheme.colorScheme
    FilledTonalButton(
        onClick = onClick,
        modifier = Modifier.fillMaxWidth().heightIn(min = 34.dp),
        shape = RoundedCornerShape(9.dp),
        contentPadding = PaddingValues(horizontal = 12.dp, vertical = 0.dp),
        colors = ButtonDefaults.filledTonalButtonColors(
            containerColor = colors.primaryContainer,
            contentColor = colors.primary,
        ),
    ) {
        if (icon != null) {
            Icon(icon, contentDescription = null, modifier = Modifier.size(15.dp))
            Spacer(Modifier.width(5.dp))
        }
        Text(
            text,
            style = MaterialTheme.typography.labelMedium,
            fontWeight = FontWeight.SemiBold,
        )
    }
}

@Composable
private fun CaptureHeader(runtime: BridgeRuntime, summary: CaptureSummary, openInvocation: (String) -> Unit) {
    val secondary = MaterialTheme.colorScheme.onSurfaceVariant
    val style = MaterialTheme.typography.bodySmall.copy(fontFeatureSettings = "tnum")
    Column(Modifier.padding(vertical = 6.dp), verticalArrangement = Arrangement.spacedBy(6.dp)) {
        Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.spacedBy(7.dp), verticalAlignment = Alignment.CenterVertically) {
            CaptureStatusTag(summary.httpStatus, showsProtocol = true)
            Text(summary.protocolKind, Modifier.weight(1f), style = style, color = secondary,
                maxLines = 1, overflow = TextOverflow.Ellipsis)
            Text(duration(summary.durationMs), style = style, color = secondary)
            Text(memory(summary.byteSize), style = style, color = secondary)
        }
        Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.SpaceBetween, verticalAlignment = Alignment.CenterVertically) {
            Text(displayFullDateTime(summary.createdAt), style = MaterialTheme.typography.labelSmall.copy(fontFeatureSettings = "tnum"),
                color = secondary)
            if (summary.accountLabel.isNotBlank()) {
                Text(
                    summary.accountLabel,
                    style = MaterialTheme.typography.labelSmall,
                    color = secondary,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }
        }
        summary.invocationId?.let { id ->
            val revision by runtime.invocations.revision.collectAsStateWithLifecycle()
            val available by key(id) {
                produceState(false, revision) { value = runtime.invocations.contains(id) }
            }
            ReplayActions(runtime, summary, "查看对应调用", canOpen = available) { openInvocation(id) }
        }
    }
}

private val codeTokens = Regex(""""(?:[^"\\]|\\.)*"\s*(?=:)|"(?:[^"\\]|\\.)*"|\b(?:true|false|null)\b|(?<![\w])-?\d+(?:\.\d+)?(?:[eE][+-]?\d+)?""")
private val captureMarkerTokens = Regex("""(?m)^(?:--- [^\n]+ ---|(?:data|event|id|retry):|:[^\n]*)$|(?m)^(?:data|event|id|retry):""")

@Composable
private fun CaptureCode(text: String, previewLimited: Boolean = false) {
    val key = captureSyntaxKeyColor()
    val string = captureSyntaxStringColor()
    val scalar = captureSyntaxScalarColor()
    val marker = MaterialTheme.colorScheme.onSurfaceVariant
    val sample = remember(text) {
        val prefix = text.take(24_000)
        if (prefix.lastOrNull()?.isHighSurrogate() == true) prefix.dropLast(1) else prefix
    }
    val highlighted by produceState(AnnotatedString(sample), sample, key, string, scalar, marker) {
        value = withContext(Dispatchers.Default) {
            AnnotatedString.Builder(sample).apply {
                for (token in codeTokens.findAll(sample)) {
                    val isKey = sample.getOrNull(token.range.last + 1) == ':'
                    val color = if (isKey) key else if (token.value.startsWith('"')) string else scalar
                    addStyle(SpanStyle(color = color), token.range.first, token.range.last + 1)
                }
                for (token in captureMarkerTokens.findAll(sample)) {
                    addStyle(SpanStyle(color = marker), token.range.first, token.range.last + 1)
                }
            }.toAnnotatedString()
        }
    }
    if (previewLimited || sample.length < text.length) Text("仅显示预览，可将已保存的数据导出为文件。",
        style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
    SelectionContainer { Text(highlighted, fontFamily = FontFamily.Monospace, style = MaterialTheme.typography.bodySmall) }
}

@Composable
private fun ReplayActions(runtime: BridgeRuntime, source: CaptureSummary, title: String, canOpen: Boolean = true, open: () -> Unit) {
    val replay = runtime.gateway.replay
    val current by replay.pending.collectAsStateWithLifecycle()
    val waiting = current?.takeIf { it.source.id == source.id }
    val scope = rememberCoroutineScope()
    var preview by remember(source.id) { mutableStateOf<com.gggateway.gateway.ReplaySelection?>(null) }
    var busy by remember(source.id) { mutableStateOf(false) }
    Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.spacedBy(10.dp)) {
        if (canOpen) Box(Modifier.weight(1f)) { CompactJumpTonalButton(title, onClick = open) }
        if (source.responseSaved && !source.keyVersion.isNullOrBlank() && source.apiKeyId != LocalAccessKey.LOCAL) Box(Modifier.weight(1f)) {
            CompactJumpTonalButton(if (waiting != null) "取消回放" else if (busy) "正在读取…" else "回放响应") {
                if (waiting != null) replay.cancelReplay(waiting.token)
                else if (!busy) scope.perform(runtime) {
                    busy = true
                    try { preview = replay.preview(source.id) } finally { busy = false }
                }
            }
        }
    }
    if (!source.responseSaved && source.keyVersion != null && source.category == CaptureCategory.CHAT) {
        Text(if (source.responseTruncated) "响应已截断，无法回放" else "生成失败或未保存完整响应，无法回放",
            style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
    }
    preview?.let { item ->
        ReplaySheet(item, current?.takeIf { it.token == item.replaces }, false, { preview = null }) {
            preview = null
            scope.perform(runtime) { replay.arm(item) }
        }
    }
}

@Composable
internal fun PendingReplay(runtime: BridgeRuntime, nav: BridgeNavigation) {
    val replay = runtime.gateway.replay
    val selection by replay.pending.collectAsStateWithLifecycle()
    val item = selection ?: return
    var show by remember(item.token) { mutableStateOf(false) }
    val seconds by produceState(300L, item.token, item.expires) {
        while (true) {
            value = ((item.expires - android.os.SystemClock.elapsedRealtime() + 999) / 1000).coerceIn(0, 300)
            if (value == 0L) {
                replay.cancelReplay(item.token)
                break
            }
            delay(1000)
        }
    }
    val clock = "%d:%02d".format(seconds / 60, seconds % 60)
    Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.spacedBy(10.dp), verticalAlignment = Alignment.CenterVertically) {
        Box(Modifier.weight(1f)) { CompactJumpTonalButton("待回放  $clock") { show = true } }
        TextButton(onClick = { replay.cancelReplay(item.token) }) { Text("取消回放") }
    }
    if (show) ReplaySheet(item, null, true, { show = false }, cancel = { replay.cancelReplay(item.token) }) {
        show = false
        nav.open(Page.Capture(item.source.id))
    }
}

@OptIn(androidx.compose.material3.ExperimentalMaterial3Api::class)
@Composable
private fun ReplaySheet(
    item: com.gggateway.gateway.ReplaySelection, replace: com.gggateway.gateway.ReplaySelection?,
    waiting: Boolean, close: () -> Unit, cancel: () -> Unit = close, confirm: () -> Unit,
) {
    val record = item.source
    ModalBottomSheet(onDismissRequest = close, sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true)) {
        Column(Modifier.fillMaxWidth().verticalScroll(rememberScrollState()).padding(horizontal = 20.dp).padding(bottom = 22.dp),
            verticalArrangement = Arrangement.spacedBy(12.dp)) {
            Text(if (waiting) "待回放响应" else "回放响应", style = MaterialTheme.typography.titleLarge)
            GatewayCard {
                if (item.excerpt.isNotBlank()) Text(item.excerpt, maxLines = 3, overflow = TextOverflow.Ellipsis)
                Text(displayFullDateTime(record.createdAt), style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant)
                Text(record.model, style = MaterialTheme.typography.titleSmall)
                Text("API Key · " + item.keyName)
                Text(record.protocolKind + " · " + record.delivery)
            }
            Text(if (waiting) "等待下一条匹配的请求。" else "仅向下一条符合条件的请求回放一次，最长等待 5 分钟，原记录过期后自动取消。")
            if (replace != null) Text("将替换待回放的 " + replace.source.model + " · " + displayFullDateTime(replace.source.createdAt))
            if (record.hasTools) Text("响应包含工具调用，客户端可能再次执行。", color = pendingAccountColor())
            Row(horizontalArrangement = Arrangement.spacedBy(12.dp)) {
                Box(Modifier.weight(1f)) { CompactJumpTonalButton(if (waiting) "取消回放" else "取消", onClick = cancel) }
                Box(Modifier.weight(1f)) {
                    CompactJumpTonalButton(if (waiting) "查看原记录" else if (item.replaces == null) "确认回放" else "确认替换", onClick = confirm)
                }
            }
        }
    }
}
