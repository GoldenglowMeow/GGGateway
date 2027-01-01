package com.gggateway.app

import android.content.Context
import android.os.SystemClock
import androidx.compose.animation.AnimatedVisibility
import androidx.compose.animation.core.RepeatMode
import androidx.compose.animation.core.animateFloat
import androidx.compose.animation.core.infiniteRepeatable
import androidx.compose.animation.core.rememberInfiniteTransition
import androidx.compose.animation.core.tween
import androidx.compose.animation.fadeIn
import androidx.compose.animation.fadeOut
import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.BoxWithConstraints
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.WindowInsets
import androidx.compose.foundation.layout.WindowInsetsSides
import androidx.compose.foundation.layout.asPaddingValues
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.offset
import androidx.compose.foundation.layout.only
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.safeDrawing
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.lazy.rememberLazyListState
import androidx.compose.foundation.selection.selectable
import androidx.compose.foundation.selection.selectableGroup
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.TextAutoSize
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.FilledTonalButton
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.VerticalDivider
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.produceState
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.snapshotFlow
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.graphicsLayer
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.layout.FirstBaseline
import androidx.compose.ui.layout.SubcomposeLayout
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.clearAndSetSemantics
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.SpanStyle
import androidx.compose.ui.text.TextStyle
import androidx.compose.ui.text.buildAnnotatedString
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.LineBreak
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.text.withStyle
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.lifecycle.repeatOnLifecycle
import com.gggateway.gateway.Account
import com.gggateway.gateway.AccountTier
import com.gggateway.gateway.Catalog
import com.gggateway.gateway.CatalogEntry
import com.gggateway.gateway.CloudflareTunnelPhase
import com.gggateway.gateway.GatewayPhase
import com.gggateway.gateway.GatewayPreferences
import com.gggateway.gateway.InvocationArchive
import com.gggateway.gateway.InvocationRecord
import com.gggateway.gateway.LocalAccessKey
import com.gggateway.gateway.LocalApiKey
import com.gggateway.gateway.ModelFamily
import com.gggateway.gateway.ModelQuotaStore
import com.gggateway.gateway.QuotaDay
import com.gggateway.gateway.enabledKeyOrFirst
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.conflate
import kotlinx.coroutines.withContext
import java.time.Instant
import java.time.ZoneId
import java.util.Locale

private const val OVERVIEW_HEADER = "overview-header"
private val metricTextSize = TextAutoSize.StepBased(minFontSize = 13.sp, maxFontSize = 20.sp)

private enum class OverviewStatus(val label: String) {
    STOPPED("未运行"), STARTING("启动中"), RUNNING("运行中"), PAUSED("调用已暂停");

    @Composable
    fun tone() = when (this) {
        STOPPED -> MaterialTheme.colorScheme.onSurfaceVariant
        STARTING -> pendingAccountColor()
        RUNNING -> positive()
        PAUSED -> MaterialTheme.colorScheme.error
    }
}

@Composable
internal fun Dashboard(runtime: BridgeRuntime, nav: BridgeNavigation, phase: GatewayPhase,
    preferences: GatewayPreferences, overviewKey: OverviewKeyPreference, unsupportedAccountIds: Set<String>, toggle: () -> Unit) {
    val scope = rememberCoroutineScope()
    val context = LocalContext.current
    val toast = LocalToast.current
    val quota = quotaTime()
    val today = historyRange(runtime, nav, QuotaDay.start(quota).toEpochMilli())
    val recent = recentCalls(runtime, nav)
    val running = phase == GatewayPhase.RUNNING
    val starting = phase == GatewayPhase.STARTING
    val serviceStatus = when {
        running && preferences.regionPause != null -> OverviewStatus.PAUSED
        running -> OverviewStatus.RUNNING
        starting -> OverviewStatus.STARTING
        else -> OverviewStatus.STOPPED
    }
    val port = runtime.gateway.boundPort ?: preferences.config.port
    val host = "http://127.0.0.1:$port"
    val lanIp = rememberLanAddress(runtime, preferences.config.allowLan, phase)
    val version = remember(context) { context.installedPackageInfo().versionName }
    val startedAt by runtime.serviceStartedAt.collectAsStateWithLifecycle()
    val startupFailure by runtime.startupFailure.collectAsStateWithLifecycle()
    val replay by runtime.gateway.replay.pending.collectAsStateWithLifecycle()
    val storageFailure by runtime.storageFailure.collectAsStateWithLifecycle()
    val tunnelStatus by runtime.tunnelStatus.collectAsStateWithLifecycle()
    val overlayGranted by runtime.overlayPermissionGranted.collectAsStateWithLifecycle()
    val needsRecovery by runtime.settingsRecoveryRequired.collectAsStateWithLifecycle()
    val webViewIssue by runtime.webViewSupportIssue.collectAsStateWithLifecycle()
    val accounts = preferences.accounts
    val deadlines = remember(accounts) { accounts.flatMap { account -> account.cooldowns.values.map { it.until } } }
    val now = deadlineClock(deadlines)
    val available = preferences.availableAccountCount(now, unsupportedAccountIds)
    val attention = remember(accounts, unsupportedAccountIds) {
        accounts.filter { it.needsAttention(it.id in unsupportedAccountIds) }
    }

    val list = rememberLazyListState()
    val topInset = WindowInsets.safeDrawing.only(WindowInsetsSides.Top).asPaddingValues().calculateTopPadding()
    val density = LocalDensity.current
    val collapseAt = with(density) { 12.dp.roundToPx() }
    val expandAt = with(density) { 24.dp.roundToPx() }
    var collapsed by rememberSaveable { mutableStateOf(false) }
    LaunchedEffect(list, collapseAt, expandAt) {
        snapshotFlow {
            val layout = list.layoutInfo
            if (layout.visibleItemsInfo.isEmpty()) null
            else layout.visibleItemsInfo.firstOrNull { it.key == OVERVIEW_HEADER }?.let { header ->
                header.offset + header.size - layout.viewportStartOffset
            } ?: Int.MIN_VALUE
        }.collect { bottom ->
            if (bottom != null) collapsed = bottom < (if (collapsed) expandAt else collapseAt)
        }
    }

    Box(Modifier.fillMaxSize()) {
        LazyColumn(state = list, modifier = Modifier.padding(top = topInset).fillMaxSize(),
            contentPadding = tabListPadding(top = 12.dp),
            verticalArrangement = Arrangement.spacedBy(16.dp)) {
            item(key = OVERVIEW_HEADER) {
                OverviewHeader(serviceStatus, startedAt, version, collapsed)
            }
            if (replay != null) item { PendingReplay(runtime, nav) }
            storageFailure?.let { notice ->
                item {
                    DashboardNotice("本地存储不可用", notice, MaterialTheme.colorScheme.error) {
                        GatewayAction(onClick = { nav.select(MainTab.SETTINGS) }) { Text("前往设置") }
                    }
                }
            }
            webViewIssue?.let { notice ->
                item { DashboardNotice("WebView 能力缺失", notice, MaterialTheme.colorScheme.error) }
            }
            startupFailure?.let { notice ->
                item { DashboardNotice("服务启动失败", notice, MaterialTheme.colorScheme.error) }
            }
            preferences.regionPause?.takeIf { running }?.let { notice ->
                item {
                    DashboardNotice("上游调用已暂停", notice, MaterialTheme.colorScheme.error, icon = BridgeIcons.PauseCircle) {
                        FlowRow(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                            GatewayAction(onClick = { scope.perform(runtime) { runtime.resumeUpstream() } }) { Text("恢复调用") }
                            GatewayAction(onClick = nav::logs, tone = MaterialTheme.colorScheme.onSurfaceVariant) { Text("查看日志") }
                        }
                    }
                }
            }
            if (running && attention.isNotEmpty()) {
                item {
                    val detail = attention.take(4).joinToString(" · ") {
                        val status = accountDisplayStatus(it, now, it.id in unsupportedAccountIds)
                        "${it.label} ${status.title}"
                    }
                    DashboardNotice("${attention.size} 个账号需要处理", detail, pendingAccountColor(), icon = BridgeIcons.Warning) {
                        GatewayAction(onClick = { nav.openAccounts() }) { Text("去处理") }
                    }
                }
            }
            if (preferences.config.floatingOverlay && !overlayGranted) {
                item {
                    DashboardNotice(
                        "后台保活异常",
                        "未授予悬浮窗权限，悬浮窗保活未生效。",
                        pendingAccountColor(),
                        icon = BridgeIcons.Warning,
                    ) {
                        GatewayAction(onClick = { nav.open(Page.SettingsBackground) }) { Text("前往设置") }
                    }
                }
            }
            item {
                GatewayCard(contentPadding = 14.dp, spacing = 6.dp) {
                    Row(Modifier.fillMaxWidth(), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(10.dp)) {
                        Column(
                            Modifier.weight(1f).clip(MaterialTheme.shapes.small).clickable(onClickLabel = "复制 Base URL") {
                                copyText(context, "Base URL", host)
                                toast("已复制 Base URL")
                            }.padding(vertical = 3.dp),
                            verticalArrangement = Arrangement.spacedBy(5.dp),
                        ) {
                            Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(5.dp)) {
                                val secondary = MaterialTheme.colorScheme.onSurfaceVariant
                                Icon(BridgeIcons.Copy, null, Modifier.size(13.dp), tint = secondary)
                                Text("Base URL", style = MaterialTheme.typography.labelMedium, color = secondary)
                            }
                            val secondary = MaterialTheme.colorScheme.onSurfaceVariant
                            val accent = MaterialTheme.colorScheme.primary
                            val address = buildAnnotatedString {
                                withStyle(SpanStyle(color = secondary)) { append("http://") }
                                withStyle(SpanStyle(fontWeight = FontWeight.Bold)) { append("127.0.0.1") }
                                withStyle(SpanStyle(color = accent, fontWeight = FontWeight.Bold)) { append(":$port") }
                            }
                            Text(address, maxLines = 1,
                                style = MaterialTheme.typography.titleLarge.copy(fontFeatureSettings = "tnum"),
                                autoSize = TextAutoSize.StepBased(minFontSize = 12.sp, maxFontSize = 20.sp))
                        }
                        val canStop = running || starting
                        GatewayServiceToggleButton(
                            running = running,
                            starting = starting,
                            enabled = canStop || (!needsRecovery && webViewIssue == null),
                            onClick = toggle,
                        )
                    }
                    if (preferences.config.allowLan) {
                        val mdns = preferences.config.mdnsEnabled
                        val status by runtime.gateway.lanNameStatus.collectAsStateWithLifecycle()
                        if (mdns) {
                            HorizontalDivider(thickness = 0.5.dp)
                            val domain = status.hostname?.takeIf { running && it == preferences.config.lanHostLabel + ".local" }
                            OverviewValueRow("局域网域名", domain?.let { "http://$it:$port" }, status.phase.hint ?: "正在发布…",
                                settings = if (status.phase.warning) ({ nav.open(Page.SettingsAccess) }) else null)
                        }
                        HorizontalDivider(thickness = 0.5.dp)
                        val ip = if (mdns && status.hostname != null) status.ip else lanIp
                        OverviewValueRow(if (mdns) "局域网 IP" else "局域网地址", ip?.let { "http://$it:$port" }, "暂无可用局域网地址")
                    }
                    if (preferences.config.cloudflareTunnelEnabled) {
                        HorizontalDivider(thickness = 0.5.dp)
                        val publicUrl = tunnelStatus.publicUrl(running)
                        val tunnelLabel = when {
                            !running -> "服务启动后自动连接"
                            publicUrl != null -> publicUrl
                            tunnelStatus.phase == CloudflareTunnelPhase.CONNECTED ->
                                tunnelStatus.wildcardHint ?: "已连接（未配置域名）"
                            tunnelStatus.phase == CloudflareTunnelPhase.FAILED ->
                                "连接失败"
                            else -> "${tunnelStatus.phase.label}…"
                        }
                        OverviewValueRow("公网地址", publicUrl, tunnelLabel,
                            failed = running && tunnelStatus.phase == CloudflareTunnelPhase.FAILED)
                    }
                    HorizontalDivider(thickness = 0.5.dp)
                    OverviewKeyRow(preferences.config.accessKeys, overviewKey, needsRecovery)
                    HorizontalDivider(thickness = 0.5.dp)
                    Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                        OverviewMetric("可用账号", Modifier.weight(1f)) {
                            OverviewMetricValue("$available/${accounts.size}")
                        }
                        VerticalDivider(Modifier.height(38.dp))
                        OverviewMetric("本周期调用 ›", Modifier.weight(1f).clip(MaterialTheme.shapes.small).clickable { nav.calls() }) {
                            OverviewMetricValue(number(today.size), MaterialTheme.colorScheme.primary)
                        }
                    }
                    QuotaDayCaption(quota, showsCountdown = true)
                }
            }
            item {
                BoxWithConstraints(Modifier.fillMaxWidth()) {
                    val twoAcross = maxWidth >= with(density) { 176.dp + 14.sp.toDp() * 8 }
                    FlowRow(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.spacedBy(8.dp),
                        verticalArrangement = Arrangement.spacedBy(8.dp), maxItemsInEachRow = if (twoAcross) 2 else 1) {
                        DashboardShortcut("添加账号", BridgeIcons.Plus, Modifier.weight(1f),
                            enabled = !needsRecovery) { nav.open(Page.Add) }
                        DashboardShortcut("模型目录", BridgeIcons.Processor, Modifier.weight(1f)) { nav.open(Page.Models) }
                    }
                }
            }
            item {
                val refreshing by runtime.refreshing.collectAsStateWithLifecycle()
                val signerStatuses by runtime.signers.pageStatuses.collectAsStateWithLifecycle()
                val pageStatuses = if (running) signerStatuses else emptyMap()
                Column(verticalArrangement = Arrangement.spacedBy(6.dp)) {
                    Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.SpaceBetween, verticalAlignment = Alignment.CenterVertically) {
                        SectionTitle("账号池")
                        SectionAction("管理", BridgeIcons.Chevron) { nav.openAccounts() }
                    }
                    GatewayCard(contentPadding = 12.dp, spacing = 9.dp) {
                        if (accounts.isEmpty()) {
                            Text("暂无账号", style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                        } else {
                            Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.SpaceBetween,
                                verticalAlignment = Alignment.CenterVertically) {
                                Text("$available / ${accounts.size} 可用",
                                    style = MaterialTheme.typography.bodySmall.copy(fontFeatureSettings = "tnum"),
                                    color = MaterialTheme.colorScheme.onSurface, fontWeight = FontWeight.SemiBold)
                                Text(preferences.config.routing.label, style = MaterialTheme.typography.labelSmall,
                                    color = MaterialTheme.colorScheme.onSurfaceVariant)
                            }
                            PoolHealth(accounts, now, unsupportedAccountIds, showsLegend = false, pageStatuses = pageStatuses)
                            accounts.take(4).forEachIndexed { index, account ->
                                key(account.id) {
                                    HorizontalDivider(thickness = 0.5.dp)
                                    val status = accountDisplayStatus(account, now, account.id in unsupportedAccountIds, pageStatuses[account.id])
                                    AccountActionsMenu(runtime, nav, account, running, refreshing = account.id in refreshing,
                                        includePrimaryActions = true, trigger = { open ->
                                            DashboardAccountRow(account, index + 1, status, open)
                                        })
                                }
                            }
                            if (accounts.size > 4) {
                                GatewayAction(onClick = { nav.openAccounts() }, modifier = Modifier.fillMaxWidth()) {
                                    Text("查看全部 ${accounts.size} 个账号")
                                }
                            }
                        }
                    }
                }
            }
            item {
                Column(verticalArrangement = Arrangement.spacedBy(6.dp)) {
                    Row(Modifier.fillMaxWidth(), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.SpaceBetween) {
                        SectionTitle("最近调用")
                        SectionAction("全部记录", BridgeIcons.Chevron) { nav.calls() }
                    }
                    if (recent.isEmpty()) {
                        GatewayCard {
                            Text("暂无调用记录", style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                        }
                    } else {
                        GatewayCard(contentPadding = 0.dp, spacing = 0.dp) {
                            recent.forEachIndexed { index, record ->
                                key(record.id) {
                                    if (index > 0) HorizontalDivider(Modifier.padding(horizontal = 12.dp), thickness = 0.5.dp)
                                    InvocationRow(runtime, record, { nav.open(Page.Invocation(record.id)) }, compact = true)
                                }
                            }
                        }
                    }
                }
            }
        }
        AnimatedVisibility(visible = collapsed, modifier = Modifier.align(Alignment.TopCenter),
            enter = fadeIn(tween(200)), exit = fadeOut(tween(200))) {
            OverviewCompactBar(serviceStatus, startedAt, topInset)
        }
    }
}

@Composable
private fun OverviewHeader(status: OverviewStatus, startedAt: Long?,
    version: String?, collapsed: Boolean) {
    val semantics = if (collapsed) Modifier.clearAndSetSemantics {} else Modifier
    val hasVersion = !version.isNullOrBlank()
    SubcomposeLayout(Modifier.fillMaxWidth().padding(horizontal = 2.dp).then(semantics)) { constraints ->
        val maxW = constraints.maxWidth
        val gap = 8.dp.roundToPx()
        val rowGap = 4.dp.roundToPx()
        val loose = constraints.copy(minWidth = 0, maxWidth = androidx.compose.ui.unit.Constraints.Infinity, minHeight = 0)
        val bounded = constraints.copy(minWidth = 0, minHeight = 0)

        val statusPlaceable = subcompose("status") {
            OverviewStatusIndicator(status, startedAt, compact = false, pulse = !collapsed)
        }.first().measure(loose)

        val inlinePlaceable = if (hasVersion) {
            subcompose("brandInline") {
                OverviewBrandTitle(version = version)
            }.first().measure(loose)
        } else null

        if (inlinePlaceable != null && inlinePlaceable.width + gap + statusPlaceable.width <= maxW) {
            val h = maxOf(inlinePlaceable.height, statusPlaceable.height)
            layout(maxW, h) {
                inlinePlaceable.placeRelative(0, (h - inlinePlaceable.height) / 2)
                statusPlaceable.placeRelative(maxW - statusPlaceable.width, (h - statusPlaceable.height) / 2)
            }
        } else {
            val brandOnlyUnbounded = subcompose("brandOnly") {
                OverviewBrandTitle(version = null)
            }.first().measure(loose)
            val versionPlaceable = if (hasVersion) {
                subcompose("versionRow") {
                    Text(
                        text = "v$version",
                        style = MaterialTheme.typography.labelMedium.copy(
                            fontWeight = FontWeight.Medium,
                            fontFeatureSettings = "tnum",
                        ),
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                        maxLines = 1,
                    )
                }.first().measure(bounded)
            } else null

            if (brandOnlyUnbounded.width + gap + statusPlaceable.width <= maxW) {
                val topH = maxOf(brandOnlyUnbounded.height, statusPlaceable.height)
                val totalH = if (versionPlaceable != null) topH + rowGap + versionPlaceable.height else topH
                layout(maxW, totalH) {
                    brandOnlyUnbounded.placeRelative(0, (topH - brandOnlyUnbounded.height) / 2)
                    statusPlaceable.placeRelative(maxW - statusPlaceable.width, (topH - statusPlaceable.height) / 2)
                    versionPlaceable?.placeRelative(0, topH + rowGap)
                }
            } else {
                val brandConstrained = subcompose("brandClamped") {
                    OverviewBrandTitle(version = null)
                }.first().measure(bounded)
                val bottomH = maxOf(versionPlaceable?.height ?: 0, statusPlaceable.height)
                val totalH = brandConstrained.height + rowGap + bottomH
                layout(maxW, totalH) {
                    brandConstrained.placeRelative(0, 0)
                    versionPlaceable?.placeRelative(0, brandConstrained.height + rowGap + (bottomH - versionPlaceable.height) / 2)
                    statusPlaceable.placeRelative(maxW - statusPlaceable.width, brandConstrained.height + rowGap + (bottomH - statusPlaceable.height) / 2)
                }
            }
        }
    }
}

@Composable
private fun OverviewCompactBar(status: OverviewStatus, startedAt: Long?, topInset: Dp) {
    Column(Modifier.fillMaxWidth().background(MaterialTheme.colorScheme.surface).padding(top = topInset)) {
        BoxWithConstraints(Modifier.fillMaxWidth().padding(horizontal = 16.dp)) {
            val leadingTitle = LocalDensity.current.fontScale >= 1.2f || maxWidth < 340.dp
            Row(Modifier.fillMaxWidth().heightIn(min = 44.dp), verticalAlignment = Alignment.CenterVertically) {
                if (leadingTitle) {
                    OverviewBrandTitle(Modifier.weight(1f).padding(end = 8.dp), compact = true)
                    OverviewStatusIndicator(status, startedAt, compact = true)
                } else {
                    Box(Modifier.weight(1f))
                    OverviewBrandTitle(compact = true)
                    Box(Modifier.weight(1f), contentAlignment = Alignment.CenterEnd) {
                        OverviewStatusIndicator(status, startedAt, compact = true)
                    }
                }
            }
        }
        HorizontalDivider(thickness = 0.5.dp)
    }
}

@Composable
private fun OverviewBrandTitle(
    modifier: Modifier = Modifier,
    compact: Boolean = false,
    version: String? = null,
) {
    val density = LocalDensity.current
    val textSp = if (compact) 17.sp else 32.sp
    val markSizeDp = with(density) { (textSp * 1.05f).toDp() }
    val overlapDp = with(density) { (textSp * 0.075f).toDp() }
    val baselineShiftPx = with(density) { (textSp * 0.035f).toPx() }
    val label = if (!compact && !version.isNullOrBlank()) "GG Gateway 版本 $version" else "GG Gateway"
    Row(
        modifier = modifier.semantics(mergeDescendants = true) { contentDescription = label },
        verticalAlignment = Alignment.CenterVertically,
    ) {
        GatewayBrandMark(
            modifier = Modifier
                .size(markSizeDp)
                .alignBy { measured -> (measured.measuredHeight - baselineShiftPx).toInt() },
        )
        Text(
            text = "ateway",
            modifier = Modifier
                .alignBy(FirstBaseline)
                .offset(x = -overlapDp),
            color = MaterialTheme.colorScheme.onSurface,
            style = TextStyle(
                fontSize = textSp,
                fontWeight = if (compact) FontWeight.Medium else FontWeight.Normal,
                letterSpacing = if (compact) (-0.2).sp else (-0.7).sp,
            ),
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
        if (!compact && !version.isNullOrBlank()) {
            Spacer(Modifier.width((7.dp - overlapDp).coerceAtLeast(3.dp)))
            Text(
                text = "v$version",
                modifier = Modifier.alignBy(FirstBaseline),
                style = MaterialTheme.typography.labelMedium.copy(
                    fontWeight = FontWeight.Medium,
                    fontFeatureSettings = "tnum",
                ),
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                maxLines = 1,
            )
        }
    }
}

@Composable
private fun OverviewStatusIndicator(status: OverviewStatus, startedAt: Long?, compact: Boolean, pulse: Boolean = false) {
    val tone = status.tone()
    val dotAlpha = if (status == OverviewStatus.RUNNING && pulse) {
        rememberInfiniteTransition(label = "运行状态").animateFloat(initialValue = 1f, targetValue = 0.35f,
            animationSpec = infiniteRepeatable(tween(750), RepeatMode.Reverse), label = "运行指示灯")
    } else null
    Row(verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(if (compact) 5.dp else 6.dp)) {
        Box(Modifier.size(7.dp).graphicsLayer { alpha = dotAlpha?.value ?: 1f }.background(tone, CircleShape))
        if (status == OverviewStatus.RUNNING && startedAt != null) {
            OverviewUptime(startedAt, if (compact) MaterialTheme.colorScheme.onSurfaceVariant else tone, compact)
        } else {
            Text(status.label, color = tone, style = MaterialTheme.typography.labelMedium, maxLines = 1,
                fontWeight = if (compact) FontWeight.Medium else FontWeight.SemiBold)
        }
    }
}

@Composable
private fun OverviewUptime(startedAt: Long, color: Color, compact: Boolean) {
    val owner = LocalLifecycleOwner.current
    val elapsed by produceState(SystemClock.elapsedRealtime() - startedAt, owner, startedAt) {
        owner.lifecycle.repeatOnLifecycle(Lifecycle.State.STARTED) {
            while (true) {
                val ms = (SystemClock.elapsedRealtime() - startedAt).coerceAtLeast(0)
                value = ms
                delay(1_000 - ms % 1_000)
            }
        }
    }
    val clock = countdown((elapsed.coerceAtLeast(0) / 1_000) * 1_000)
    Text(clock, Modifier.clearAndSetSemantics { contentDescription = "运行中，已运行 $clock" },
        color = color, style = MaterialTheme.typography.labelMedium.copy(fontFeatureSettings = "tnum"), maxLines = 1,
        fontWeight = if (compact) FontWeight.Medium else FontWeight.SemiBold)
}

@Composable
private fun OverviewMetric(label: String, modifier: Modifier, value: @Composable () -> Unit) {
    Column(modifier, verticalArrangement = Arrangement.spacedBy(3.dp)) {
        value()
        Text(label, style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
    }
}

@Composable
private fun OverviewMetricValue(value: String, color: Color = MaterialTheme.colorScheme.onSurface) {
    Text(value, maxLines = 1, overflow = TextOverflow.Ellipsis, autoSize = metricTextSize, color = color,
        style = MaterialTheme.typography.titleMedium.copy(fontFeatureSettings = "tnum"), fontWeight = FontWeight.Bold)
}

@Composable
private fun DashboardNotice(title: String, message: String, tone: Color, icon: ImageVector = BridgeIcons.AlertCircle,
    actions: (@Composable () -> Unit)? = null) {
    Surface(Modifier.fillMaxWidth(), shape = MaterialTheme.shapes.large, color = tone.copy(alpha = 0.09f),
        border = BorderStroke(1.dp, tone.copy(alpha = 0.22f))) {
        Row(Modifier.padding(13.dp), horizontalArrangement = Arrangement.spacedBy(8.dp)) {
            Icon(icon, null, tint = tone, modifier = Modifier.size(19.dp))
            Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(4.dp)) {
                Text(title, color = tone, fontWeight = FontWeight.SemiBold, style = MaterialTheme.typography.titleSmall)
                if (message.isNotBlank()) Text(message, color = MaterialTheme.colorScheme.onSurfaceVariant, style = MaterialTheme.typography.bodySmall)
                actions?.invoke()
            }
        }
    }
}

@Composable
private fun DashboardShortcut(title: String, icon: ImageVector, modifier: Modifier, enabled: Boolean = true,
    open: () -> Unit) {
    GatewayCard(modifier.clip(MaterialTheme.shapes.large).clickable(enabled = enabled, onClick = open), contentPadding = 10.dp) {
        Row(Modifier.fillMaxWidth().heightIn(min = 32.dp), verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(9.dp)) {
            val colors = MaterialTheme.colorScheme
            OverviewIcon(icon, enabled = enabled)
            Text(title, Modifier.weight(1f), style = MaterialTheme.typography.bodyMedium, fontWeight = FontWeight.Medium,
                color = if (enabled) colors.onSurface else colors.onSurfaceVariant)
            Icon(BridgeIcons.Chevron, null, Modifier.size(15.dp), tint = colors.outline)
        }
    }
}

@Composable
private fun OverviewIcon(icon: ImageVector, enabled: Boolean = true) {
    val colors = MaterialTheme.colorScheme
    Box(Modifier.size(32.dp).background(if (enabled) colors.primaryContainer else colors.surfaceContainerLow, RoundedCornerShape(9.dp)),
        contentAlignment = Alignment.Center) {
        Icon(icon, null, Modifier.size(18.dp), tint = if (enabled) colors.primary else colors.onSurfaceVariant)
    }
}

@Composable
private fun DashboardAccountRow(account: Account, position: Int, status: AccountDisplayStatus, open: () -> Unit) {
    Row(Modifier.fillMaxWidth().heightIn(min = 44.dp).clickable(onClickLabel = "打开账号操作", onClick = open),
        verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp)) {
        AccountIdentityWithStatus(account, position, status, Modifier.weight(1f))
        Icon(BridgeIcons.More, null, Modifier.size(19.dp), tint = MaterialTheme.colorScheme.onSurfaceVariant)
    }
}

internal class OverviewKeyPreference(context: Context) {
    private val prefs = context.getSharedPreferences("gggateway-overview", Context.MODE_PRIVATE)
    var id by mutableStateOf(prefs.getString("keyId", null))
        private set

    fun reconcile(keys: List<LocalAccessKey>) = select(keys.enabledKeyOrFirst(id)?.id)

    fun select(next: String?) {
        if (id == next) return
        id = next
        prefs.edit().putString("keyId", next).apply()
    }
}

@Composable
private fun OverviewKeyRow(keys: List<LocalAccessKey>, preference: OverviewKeyPreference, needsRecovery: Boolean) {
    val enabled = remember(keys, needsRecovery) {
        if (needsRecovery) emptyList() else keys.filter { it.enabled && LocalApiKey.valid(it.value) }
    }
    val current = enabled.enabledKeyOrFirst(preference.id)
    if (enabled.size < 2 || current == null) {
        OverviewValueRow("API Key", current?.value, if (needsRecovery) "暂不可用" else maskedApiKey(current?.value), sensitive = true)
        return
    }
    val context = LocalContext.current
    val toast = LocalToast.current
    val colors = MaterialTheme.colorScheme
    var expanded by remember(enabled) { mutableStateOf(false) }
    BoxWithConstraints(Modifier.fillMaxWidth()) {
        val stacked = maxWidth < 252.dp || LocalDensity.current.fontScale >= 1.5f
        val picker: @Composable () -> Unit = {
            Row(
                Modifier.clip(RoundedCornerShape(10.dp))
                    .clickable(role = Role.Button, onClickLabel = "切换 API Key") { expanded = !expanded }
                    .background(colors.primary.copy(alpha = if (expanded) 0.17f else 0.11f))
                    .heightIn(min = 30.dp).padding(horizontal = 10.dp),
                verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                Icon(BridgeIcons.Key, null, Modifier.size(15.dp), tint = colors.primary)
                Text(current.name, Modifier.weight(1f, fill = false), style = MaterialTheme.typography.labelLarge,
                    color = colors.primary, maxLines = 1, overflow = TextOverflow.Ellipsis)
                Icon(if (expanded) BridgeIcons.Up else BridgeIcons.Down, null, Modifier.size(14.dp), tint = colors.primary)
            }
        }
        val copy: @Composable () -> Unit = {
            Row(
                Modifier.clip(MaterialTheme.shapes.small)
                    .clickable(role = Role.Button, onClickLabel = "复制「${current.name}」的 API Key") {
                        copyText(context, "API Key", current.value, sensitive = true)
                        toast("已复制「${current.name}」的 API Key")
                    }.heightIn(min = 36.dp),
                verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                Text(maskedApiKey(current.value), Modifier.weight(1f, fill = false),
                    style = MaterialTheme.typography.bodySmall, fontFamily = FontFamily.Monospace,
                    color = colors.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.MiddleEllipsis,
                    autoSize = TextAutoSize.StepBased(minFontSize = 10.sp, maxFontSize = 12.sp))
                Icon(BridgeIcons.Copy, null, Modifier.size(18.dp), tint = colors.primary)
            }
        }
        if (stacked) {
            Column(verticalArrangement = Arrangement.spacedBy(6.dp)) {
                picker()
                copy()
            }
        } else {
            val copyWidth = maxWidth - 116.dp
            Row(Modifier.fillMaxWidth(), verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                Box(Modifier.weight(1f)) { picker() }
                Box(Modifier.widthIn(max = copyWidth)) { copy() }
            }
        }
        val menuWidth = maxWidth.coerceAtMost(338.dp)
        GatewayMenu(expanded, onDismissRequest = { expanded = false }) {
            Column(Modifier.width(menuWidth).padding(horizontal = 6.dp).selectableGroup()) {
                Text("API Key", Modifier.padding(horizontal = 10.dp, vertical = 6.dp),
                    style = MaterialTheme.typography.labelMedium, color = colors.onSurfaceVariant)
                enabled.forEach { item ->
                    val active = item.id == current.id
                    Row(
                        Modifier.fillMaxWidth().clip(RoundedCornerShape(12.dp))
                            .background(if (active) colors.primary.copy(alpha = 0.11f) else Color.Transparent)
                            .selectable(active, role = Role.RadioButton) { preference.select(item.id); expanded = false }
                            .heightIn(min = 44.dp).padding(horizontal = 10.dp, vertical = 6.dp),
                        horizontalArrangement = Arrangement.spacedBy(9.dp), verticalAlignment = Alignment.CenterVertically,
                    ) {
                        Box(Modifier.size(15.dp).border(1.5.dp, if (active) colors.primary else colors.outline, CircleShape),
                            contentAlignment = Alignment.Center) {
                            if (active) Box(Modifier.size(7.dp).background(colors.primary, CircleShape))
                        }
                        FlowRow(Modifier.weight(1f), horizontalArrangement = Arrangement.SpaceBetween,
                            verticalArrangement = Arrangement.spacedBy(3.dp)) {
                            Text(item.name, style = MaterialTheme.typography.bodyMedium,
                                color = if (active) colors.primary else colors.onSurface)
                            Text(maskedApiKey(item.value), style = MaterialTheme.typography.bodySmall,
                                fontFamily = FontFamily.Monospace, maxLines = 1, overflow = TextOverflow.MiddleEllipsis,
                                color = if (active) colors.primary else colors.onSurfaceVariant)
                        }
                    }
                }
            }
        }
    }
}

@Composable
private fun OverviewValueRow(
    label: String, copyValue: String?, fallback: String, sensitive: Boolean = false,
    failed: Boolean = false, settings: (() -> Unit)? = null,
) {
    val context = LocalContext.current
    val toast = LocalToast.current
    val colors = MaterialTheme.colorScheme
    val action = when {
        settings != null -> Modifier.clickable(role = Role.Button, onClickLabel = "服务与接入", onClick = settings)
        copyValue != null -> Modifier.clickable(role = Role.Button, onClickLabel = "复制$label") {
            copyText(context, label, copyValue, sensitive = sensitive)
            toast("已复制$label")
        }
        else -> Modifier
    }
    val value = if (sensitive) fallback else copyValue ?: fallback
    val tone = when {
        failed -> colors.error
        settings != null -> colors.tertiary
        else -> colors.onSurfaceVariant
    }
    Row(
        Modifier.fillMaxWidth().clip(MaterialTheme.shapes.small).then(action).heightIn(min = 36.dp),
        verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(6.dp),
    ) {
        BoxWithConstraints(Modifier.weight(1f)) {
            val stacked = !sensitive && maxWidth < with(LocalDensity.current) { 14.sp.toDp() * 5 + 10.sp.toDp() * 18 }
            if (stacked) {
                Column {
                    Text(label, style = MaterialTheme.typography.labelLarge)
                    Text(value, style = MaterialTheme.typography.bodySmall, color = tone,
                        fontFamily = if (copyValue != null) FontFamily.Monospace else null,
                        maxLines = 2, overflow = TextOverflow.Ellipsis)
                }
            } else {
                Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(6.dp)) {
                    Text(label, style = MaterialTheme.typography.labelLarge)
                    Text(
                        value, modifier = Modifier.weight(1f), fontFamily = if (copyValue != null) FontFamily.Monospace else null,
                        style = MaterialTheme.typography.bodySmall, textAlign = TextAlign.End, color = tone,
                        autoSize = if (copyValue == null) null else TextAutoSize.StepBased(minFontSize = 10.sp, maxFontSize = 12.sp),
                        maxLines = if (copyValue != null) 1 else 2,
                        overflow = if (copyValue != null) TextOverflow.MiddleEllipsis else TextOverflow.Ellipsis,
                    )
                }
            }
        }
        when {
            settings != null -> Icon(BridgeIcons.Chevron, null, Modifier.size(18.dp))
            copyValue != null -> Icon(BridgeIcons.Copy, null, Modifier.size(18.dp), tint = colors.primary)
            else -> Spacer(Modifier.size(18.dp))
        }
    }
}

@Composable
internal fun rememberLanAddress(runtime: BridgeRuntime, enabled: Boolean, phase: GatewayPhase): String? {
    val owner = LocalLifecycleOwner.current
    var address by remember(runtime, enabled) { mutableStateOf<String?>(null) }
    LaunchedEffect(enabled, phase, owner, runtime) {
        if (!enabled) return@LaunchedEffect
        owner.lifecycle.repeatOnLifecycle(Lifecycle.State.STARTED) {
            runtime.gateway.lanAddresses.collect { address = it }
        }
    }
    return address.takeIf { enabled }
}

@Composable
internal fun quotaTime(): Instant {
    val owner = LocalLifecycleOwner.current
    val time by produceState(Instant.now(), owner) {
        owner.lifecycle.repeatOnLifecycle(Lifecycle.State.STARTED) {
            while (true) {
                val now = Instant.now()
                value = now
                val zone = ZoneId.systemDefault()
                val midnight = now.atZone(zone).toLocalDate().plusDays(1).atStartOfDay(zone).toInstant()
                val next = minOf(QuotaDay.next(now), midnight)
                delay((next.toEpochMilli() - now.toEpochMilli()).coerceAtLeast(1) + 50)
            }
        }
    }
    return time
}

@Composable
internal fun deadlineClock(deadlines: List<Long>): Long {
    val owner = LocalLifecycleOwner.current
    val time by produceState(System.currentTimeMillis(), owner, deadlines) {
        owner.lifecycle.repeatOnLifecycle(Lifecycle.State.STARTED) {
            while (true) {
                val now = System.currentTimeMillis()
                value = now
                val next = deadlines.asSequence().filter { it > now }.minOrNull() ?: break
                delay(next - now + 50)
            }
        }
    }
    return time
}

@Composable
internal fun QuotaDayCaption(now: Instant, showsCountdown: Boolean = false) {
    val refresh = QuotaDay.localRefresh(now)
    val tone = MaterialTheme.colorScheme.onSurfaceVariant
    val style = MaterialTheme.typography.bodySmall.copy(fontFeatureSettings = "tnum")
    Row(horizontalArrangement = Arrangement.spacedBy(5.dp), verticalAlignment = Alignment.CenterVertically) {
        Icon(BridgeIcons.Clock, contentDescription = null, modifier = Modifier.size(14.dp), tint = tone)
        if (showsCountdown) {
            CountdownText(QuotaDay.next(now).toEpochMilli(), style, prefix = "距额度刷新 ", suffix = " · $refresh", color = tone)
        } else {
            Text("额度刷新时间 $refresh", style = style, color = tone)
        }
    }
}

@Composable
internal fun CountdownText(until: Long, style: TextStyle, prefix: String = "", suffix: String = "", color: Color = Color.Unspecified) {
    val owner = LocalLifecycleOwner.current
    val now by produceState(System.currentTimeMillis(), until, owner) {
        owner.lifecycle.repeatOnLifecycle(Lifecycle.State.STARTED) {
            while (true) {
                val current = System.currentTimeMillis()
                value = current
                val left = until - current
                if (left <= 0) break
                delay((left - 1) % 1000 + 1)
            }
        }
    }
    Text("$prefix${countdown(until - now)}$suffix", style = style, color = color)
}

internal fun countdown(ms: Long): String {
    val seconds = (ms.coerceAtLeast(0) + 999) / 1000
    return String.format(Locale.ROOT, "%02d:%02d:%02d", seconds / 3600, seconds / 60 % 60, seconds % 60)
}

// Only references to the store's rows live in the navigation model, never in the
// saved-state Bundle. Any append, clear or retention change invalidates all windows.
internal class HistoryPages {
    data class Window(val since: Long, val until: Long, val includeUsage: Boolean)
    private var revision = -1L
    private val windows = linkedMapOf<Window?, InvocationArchive>()

    fun get(version: Long, window: Window?): InvocationArchive? =
        if (version == revision) windows[window] else null

    fun put(version: Long, window: Window?, rows: InvocationArchive) {
        if (revision != version) {
            revision = version
            windows.clear()
        }
        windows[window] = rows
        // Recent and custom history plus two cycles with and without quota summaries.
        if (windows.size > 6) windows.remove(windows.keys.first())
    }
}

@Composable
private fun savedHistory(runtime: BridgeRuntime, nav: BridgeNavigation, window: HistoryPages.Window?): InvocationArchive {
    val store = runtime.invocations
    val revision = store.revision.collectAsStateWithLifecycle().value
    val clear = store.clearRevision.collectAsStateWithLifecycle().value
    val pages = nav.historyPages
    val currentRevision by rememberUpdatedState(revision)
    val emptyArchive = remember(window) {
        InvocationArchive(emptyList(), since = window?.since ?: Long.MIN_VALUE, untilExclusive = window?.until ?: Long.MAX_VALUE)
    }
    val rows by key(window, clear) {
        produceState(pages.get(revision, window) ?: emptyArchive) {
            // Keep making progress during a burst of completions. A stale page
            // may bridge the next read, but must never enter the navigation cache.
            snapshotFlow { currentRevision }.conflate().collect { requested ->
                val result = pages.get(requested, window) ?: withContext(Dispatchers.Default) {
                    if (window == null) return@withContext InvocationArchive(store.recent())
                    val saved = store.queryRange(window.since, window.until, includeActive = false)
                    val usage = if (window.includeUsage) {
                        ModelQuotaStore.aggregateUsage(saved, window.since, window.until)
                    } else emptyMap()
                    InvocationArchive(saved, usage, window.since, window.until)
                }
                if (store.clearRevision.value == clear) {
                    if (store.revision.value == requested) pages.put(requested, window, result)
                    value = result
                }
            }
        }
    }
    return rows
}

internal class HistoryWindow(val archive: InvocationArchive, val live: List<InvocationRecord>) {
    val additions = archive.additions(live)
    val size = archive.records.size + additions.size
}

@Composable
internal fun historyRange(
    runtime: BridgeRuntime, nav: BridgeNavigation, since: Long, untilExclusive: Long = Long.MAX_VALUE,
    includeUsage: Boolean = false,
): HistoryWindow {
    val live by runtime.invocations.visible.collectAsStateWithLifecycle()
    val saved = savedHistory(runtime, nav, HistoryPages.Window(since, untilExclusive, includeUsage))
    return remember(live, saved, since, untilExclusive) {
        HistoryWindow(saved, live.values.filter { it.matchesScope(since = since, untilExclusive = untilExclusive) }
            .sortedByDescending { it.startedAt })
    }
}

@Composable
private fun recentCalls(runtime: BridgeRuntime, nav: BridgeNavigation): List<InvocationRecord> {
    val live by runtime.invocations.visible.collectAsStateWithLifecycle()
    val saved = savedHistory(runtime, nav, null).records
    return remember(live, saved) {
        (live.values.asSequence() + saved).distinctBy { it.id }.sortedByDescending { it.startedAt }.take(5).toList()
    }
}

@Composable
internal fun PoolHealth(
    accounts: List<Account>,
    now: Long,
    unsupportedAccountIds: Set<String>,
    showsLegend: Boolean = true,
    pageStatuses: Map<String, String> = emptyMap(),
) {
    if (accounts.isEmpty()) return
    val statuses = remember(accounts, now, unsupportedAccountIds, pageStatuses) {
        accounts.map { accountDisplayStatus(it, now, it.id in unsupportedAccountIds, pageStatuses[it.id]) }
    }
    BoxWithConstraints(Modifier.fillMaxWidth()) {
        val gap = minOf(3.dp, maxWidth / (statuses.size * 3f))
        Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.spacedBy(gap)) {
            for (status in statuses) {
                Box(Modifier.weight(1f).height(6.dp).background(status.tone(), CircleShape))
            }
        }
    }
    if (!showsLegend) return
    val counts = remember(statuses) { statuses.groupingBy { PoolStatus.from(it) }.eachCount() }
    FlowRow(horizontalArrangement = Arrangement.spacedBy(9.dp), verticalArrangement = Arrangement.spacedBy(4.dp)) {
        for (status in PoolStatus.entries) {
            DotStatusText("${status.label} ${counts[status] ?: 0}", status.displayStatus.tone())
        }
    }
}

private enum class PoolStatus(val label: String, val displayStatus: AccountDisplayStatus) {
    AVAILABLE("可用", AccountDisplayStatus.SIGNED_IN),
    COOLING("冷却", AccountDisplayStatus.COOLDOWN),
    PENDING("待处理", AccountDisplayStatus.VERIFICATION),
    DISABLED("停用", AccountDisplayStatus.DISABLED);

    companion object {
        fun from(status: AccountDisplayStatus) = when (status) {
            AccountDisplayStatus.COOLDOWN -> COOLING
            AccountDisplayStatus.VERIFICATION, AccountDisplayStatus.AUTHENTICATION, AccountDisplayStatus.LOGGED_OUT -> PENDING
            AccountDisplayStatus.DISABLED -> DISABLED
            else -> AVAILABLE
        }
    }
}

internal fun GatewayPreferences.availableAccountCount(now: Long, unsupportedAccountIds: Set<String>): Int =
    if (regionPause != null) 0 else accounts.count {
        it.id !in unsupportedAccountIds && it.available && it.cooldown("", now) == null
    }

private fun tierRequirement(tier: AccountTier, requiresPaidPlan: Boolean = false) = when {
    tier == AccountTier.UNKNOWN -> "等级要求未知"
    requiresPaidPlan -> "需付费 ${tier.label}"
    else -> "需 ${tier.label}"
}

@Composable
internal fun CatalogToolbar(accounts: List<Account>, phase: GatewayPhase) {
    val context = LocalContext.current
    val toast = LocalToast.current
    val entries = remember(accounts) { Catalog.merge(accounts).entries }
    if (phase == GatewayPhase.RUNNING && entries.isNotEmpty()) IconButton(onClick = {
        copyText(context, "模型 ID", entries.joinToString("\n") { it.model.id })
        toast("已复制 ${entries.size} 个模型 ID")
    }) { Icon(BridgeIcons.Copy, "复制全部模型 ID") }
}

@Composable
internal fun ModelDirectory(runtime: BridgeRuntime, nav: BridgeNavigation, accounts: List<Account>, phase: GatewayPhase, startService: () -> Unit) {
    if (phase != GatewayPhase.RUNNING) {
        val needsRecovery by runtime.settingsRecoveryRequired.collectAsStateWithLifecycle()
        val webViewIssue by runtime.webViewSupportIssue.collectAsStateWithLifecycle()
        Column(Modifier.fillMaxSize().padding(16.dp), verticalArrangement = Arrangement.spacedBy(10.dp, Alignment.CenterVertically),
            horizontalAlignment = Alignment.CenterHorizontally) {
            if (phase == GatewayPhase.STARTING) {
                CircularProgressIndicator()
                Text("正在加载模型", style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
            } else {
                Icon(BridgeIcons.Processor, contentDescription = null, modifier = Modifier.size(36.dp),
                    tint = MaterialTheme.colorScheme.onSurfaceVariant)
                Text("服务未运行", style = MaterialTheme.typography.titleMedium, fontWeight = FontWeight.SemiBold)
                Text("启动服务后会加载各账号的模型目录。", style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant)
                FilledTonalButton(
                    onClick = startService,
                    enabled = !needsRecovery && webViewIssue == null,
                    modifier = Modifier.padding(top = 4.dp).widthIn(min = 188.dp).heightIn(min = 48.dp),
                    shape = RoundedCornerShape(12.dp),
                    colors = ButtonDefaults.filledTonalButtonColors(
                        containerColor = MaterialTheme.colorScheme.primaryContainer,
                        contentColor = MaterialTheme.colorScheme.primary,
                    ),
                ) {
                    Icon(BridgeIcons.Play, contentDescription = null, modifier = Modifier.size(18.dp))
                    Text("启动服务", Modifier.padding(start = 6.dp), fontWeight = FontWeight.SemiBold)
                }
            }
        }
        return
    }
    val catalog = remember(accounts) { Catalog.merge(accounts) }
    var query by rememberSaveable { mutableStateOf("") }
    var filter by rememberSaveable { mutableStateOf(ModelFamily.ALL) }
    val toast = LocalToast.current
    val context = LocalContext.current
    val search = query.trim()
    val filtered = remember(catalog, filter, search) {
        catalog.entries.filter { filter.includes(it.model) && (it.model.id.contains(search, true) || it.model.displayName.contains(search, true)) }
    }
    Column(Modifier.fillMaxSize().padding(horizontal = 16.dp)) {
        GatewaySearch(query, { query = it }, "搜索模型名称或 ID")
        FlowRow(
            Modifier.fillMaxWidth().padding(vertical = 12.dp).selectableGroup(),
            horizontalArrangement = Arrangement.spacedBy(7.dp),
            verticalArrangement = Arrangement.spacedBy(6.dp),
        ) {
            ModelFamily.entries.forEach { family ->
                val text = if (family == ModelFamily.ALL) "${family.label} ${catalog.entries.size}" else family.label
                GatewayFilterPill(text, filter == family) { filter = family }
            }
        }
        LazyColumn(verticalArrangement = Arrangement.spacedBy(8.dp), contentPadding = PaddingValues(bottom = 16.dp)) {
            if (catalog.usesDefaults) item {
                Column(verticalArrangement = Arrangement.spacedBy(4.dp)) {
                    val secondary = MaterialTheme.colorScheme.onSurfaceVariant
                    Row(horizontalArrangement = Arrangement.spacedBy(5.dp), verticalAlignment = Alignment.CenterVertically) {
                        Icon(BridgeIcons.InfoCircle, contentDescription = null, modifier = Modifier.size(15.dp), tint = secondary)
                        Text("当前使用内置模型列表", color = secondary, style = MaterialTheme.typography.bodySmall)
                    }
                    Text("获取到账号模型目录后会自动更新。", color = secondary, style = MaterialTheme.typography.labelSmall)
                }
            }
            if (filtered.isEmpty()) item { EmptyContent("没有匹配的模型") }
            items(filtered, key = { it.model.id }) { entry ->
                GatewayCard(Modifier.clip(MaterialTheme.shapes.large).clickable { nav.open(Page.Model(entry.model.id)) }) {
                    Row(verticalAlignment = Alignment.CenterVertically) {
                        Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(3.dp)) {
                            val secondary = MaterialTheme.colorScheme.onSurfaceVariant
                            val limitStyle = MaterialTheme.typography.bodySmall.copy(fontFeatureSettings = "tnum")
                            ModelTitle(entry.model.displayName, entry.requiresTier, entry.model.effectiveRequiresPaidPlan, MaterialTheme.typography.bodyLarge)
                            Text(entry.model.id, style = MaterialTheme.typography.bodySmall.copy(lineBreak = LineBreak.Heading),
                                fontFamily = FontFamily.Monospace, color = secondary, autoSize = FitSingleLine(12, 10))
                            entry.model.inputLimit?.let { Text("输入 ${number(it)}", style = limitStyle, color = secondary) }
                            val outputLimit = entry.model.outputLimit
                            val totalOutput = entry.model.totalOutput
                            val output = when {
                                outputLimit != null && totalOutput != null && totalOutput > outputLimit ->
                                    "单次输出 ${number(outputLimit)} · 总输出 ${number(totalOutput)}"
                                else -> (totalOutput ?: outputLimit)?.let { "输出 ${number(it)}" }
                            }
                            output?.let { Text(it, style = limitStyle, color = secondary) }
                        }
                        IconButton(onClick = { copyText(context, "模型 ID", entry.model.id); toast("已复制模型 ID") }) { Icon(BridgeIcons.Copy, "复制模型 ID") }
                    }
                }
            }
        }
    }
}

@Composable
private fun ModelTitle(name: String, tier: AccountTier?, requiresPaidPlan: Boolean, style: TextStyle) {
    Row(horizontalArrangement = Arrangement.spacedBy(6.dp), verticalAlignment = Alignment.CenterVertically) {
        Text(name, Modifier.weight(1f, fill = false), style = style, fontWeight = FontWeight.SemiBold,
            maxLines = 2, overflow = TextOverflow.Ellipsis)
        tier?.let { Badge(tierRequirement(it, requiresPaidPlan), tierColor(it)) }
    }
}

internal fun CatalogEntry.schedulableAccounts(accounts: List<Account>, regionPaused: Boolean): List<Account> =
    if (regionPaused) emptyList() else accounts.filter {
        it.id in accountIds && it.available && it.cooldown(model.name) == null
    }

@Composable
internal fun ModelDetail(accounts: List<Account>, id: String, regionPaused: Boolean) {
    val context = LocalContext.current
    val toast = LocalToast.current
    val entry = remember(accounts, id) { Catalog.merge(accounts).entries.firstOrNull { it.model.id == id } }
    if (entry == null) { EmptyContent("模型已不可用"); return }
    val model = entry.model
    var includeSearch by rememberSaveable(id) { mutableStateOf(false) }
    val copyId = if (includeSearch) "${model.id}-search" else model.id
    LazyColumn(contentPadding = PaddingValues(16.dp), verticalArrangement = Arrangement.spacedBy(12.dp)) {
        item {
            GatewayCard {
                ModelTitle(model.displayName, entry.requiresTier, model.effectiveRequiresPaidPlan, MaterialTheme.typography.titleLarge)
                Row(Modifier.fillMaxWidth(), verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                    Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(3.dp)) {
                        Text("模型 ID", style = MaterialTheme.typography.labelSmall,
                            color = MaterialTheme.colorScheme.onSurfaceVariant)
                        Text(copyId, fontFamily = FontFamily.Monospace, style = MaterialTheme.typography.bodySmall)
                    }
                    IconButton(onClick = { copyText(context, "模型 ID", copyId); toast("已复制模型 ID") }) {
                        Icon(BridgeIcons.Copy, "复制模型 ID")
                    }
                }
                ToggleSetting("附加 Google 搜索后缀", includeSearch) { includeSearch = it }
                model.version?.let { DetailValue("版本", it) }
                model.description?.trim()?.takeIf { it.isNotEmpty() && !it.equals(model.displayName.trim(), ignoreCase = true) }
                    ?.let { Text(it, style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.onSurfaceVariant) }
                if (entry.accountIds.isNotEmpty()) {
                    val usable = entry.schedulableAccounts(accounts, regionPaused)
                    DetailValue("可调度账号", usable.joinToString(" · ") { it.label }.ifEmpty { "暂无" })
                }
            }
        }
        if (model.inputLimit != null || model.totalOutput != null) item {
            GatewayCard {
                model.inputLimit?.let { DetailValue("输入上限", "${number(it)} tokens") }
                val singleOutput = model.outputLimit
                val totalOutput = model.totalOutput
                if (singleOutput != null && totalOutput != null && totalOutput > singleOutput) {
                    DetailValue("单次输出上限", "${number(singleOutput)} tokens")
                    DetailValue("总输出上限", "${number(totalOutput)} tokens")
                } else {
                    (totalOutput ?: singleOutput)?.let { DetailValue("输出上限", "${number(it)} tokens") }
                }
            }
        }
        val thinkingVariants = model.supportedThinkingVariants()
        if (thinkingVariants.isNotEmpty()) item {
            Column(verticalArrangement = Arrangement.spacedBy(7.dp)) {
                SectionTitle("思考档位")
                GatewayCard {
                    Text("调用时使用下方模型 ID 选择档位。", style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant)
                    thinkingVariants.forEachIndexed { index, (suffix, label) ->
                        if (index > 0) HorizontalDivider(thickness = 0.5.dp)
                        val variant = copyId + suffix
                        Row(Modifier.fillMaxWidth(), verticalAlignment = Alignment.CenterVertically) {
                            Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(4.dp)) {
                                Text(variant, fontFamily = FontFamily.Monospace, style = MaterialTheme.typography.bodySmall)
                                Text(label,
                                    style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                            }
                            IconButton(onClick = { copyText(context, "模型 ID", variant); toast("已复制模型 ID") }) {
                                Icon(BridgeIcons.Copy, "复制 $variant")
                            }
                        }
                    }
                }
            }
        }
    }
}
