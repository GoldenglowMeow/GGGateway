package com.gggateway.app

import android.content.Intent
import android.net.Uri
import android.os.PowerManager
import android.provider.Settings
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.imePadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.LazyListScope
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.derivedStateOf
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.focus.onFocusChanged
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.layout.Layout
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.platform.LocalFocusManager
import androidx.compose.ui.platform.LocalUriHandler
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.rememberTextMeasurer
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.LifecycleEventObserver
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import com.gggateway.gateway.Appearance
import com.gggateway.gateway.CloudflareTunnelPhase
import com.gggateway.gateway.CloudflareTunnelStatus
import com.gggateway.gateway.CloudflareTunnelToken
import com.gggateway.gateway.GatewayConfig
import com.gggateway.gateway.GatewayPhase
import com.gggateway.gateway.InvocationStatus
import com.gggateway.gateway.LanName
import com.gggateway.gateway.LanNamePhase
import com.gggateway.gateway.LocalAccessKey
import com.gggateway.gateway.LocalApiKey
import com.gggateway.gateway.OverlayStyle
import com.gggateway.gateway.ReleaseUpdateCoordinator
import com.gggateway.gateway.RetryAction
import com.gggateway.gateway.RetryCause
import com.gggateway.gateway.RetryInterval
import com.gggateway.gateway.RetryPolicy
import com.gggateway.gateway.SignerMode

private enum class SettingsTone {
    MUTED,
    POSITIVE,
    WARNING,
    DANGER,
    ACCENT,
}

private data class SettingsSummary(
    val text: String,
    val tone: SettingsTone = SettingsTone.MUTED,
    val showDot: Boolean = false,
    val monospacedDigits: Boolean = false,
)

private enum class ClearData(val label: String, val detail: String) {
    INVOCATIONS("清空调用记录", "将清空已结束的调用记录。"),
    LOGS("清空运行日志", "将清空本次和历史启动批次的运行日志。"),
    CAPTURES("清空请求和响应数据", "将清空已保存的请求与响应。"),
}

private val settingsPagePadding = PaddingValues(start = 16.dp, end = 16.dp, top = 8.dp, bottom = 20.dp)
private val settingsGroupSpacing = Arrangement.spacedBy(22.dp)

@Composable
internal fun SettingsScreen(runtime: BridgeRuntime, nav: BridgeNavigation, config: GatewayConfig) {
    val scope = rememberCoroutineScope()
    val toast = LocalToast.current
    val context = LocalContext.current
    val shortVersion = remember(context) {
        "v${context.installedPackageInfo().versionName ?: "—"}"
    }
    val storageIssue by runtime.storageFailure.collectAsStateWithLifecycle()
    val needsRecovery by runtime.settingsRecoveryRequired.collectAsStateWithLifecycle()
    val phase by runtime.gateway.phase.collectAsStateWithLifecycle()
    val requested by runtime.serviceRequested.collectAsStateWithLifecycle()
    val tunnelStatus by runtime.tunnelStatus.collectAsStateWithLifecycle()
    val support by runtime.signers.webViewSupport.collectAsStateWithLifecycle()
    val overlayGranted by runtime.overlayPermissionGranted.collectAsStateWithLifecycle()
    val batteryExempt = rememberBatteryOptimizationExempt()
    val quotaState by runtime.quotas.state.collectAsStateWithLifecycle()
    val invocationBytes by runtime.invocations.savedBytes.collectAsStateWithLifecycle()
    val logBytes by runtime.logs.savedBytes.collectAsStateWithLifecycle()
    val captureBytes by runtime.captures.savedBytes.collectAsStateWithLifecycle()
    val updateStatus by runtime.updateChecker.status.collectAsStateWithLifecycle()

    var showReset by remember { mutableStateOf(false) }
    var recovering by remember { mutableStateOf(false) }

    fun save(change: (GatewayConfig) -> GatewayConfig) {
        scope.perform(runtime) { runtime.saveConfig(change) }
    }

    fun recover(reset: Boolean) {
        recovering = true
        scope.perform(runtime) {
            try {
                runtime.recoverSettings(reset)
                toast(if (reset) "已重置本地设置" else "已恢复本地设置")
            } finally {
                recovering = false
            }
        }
    }

    val validKey = LocalApiKey.normalize(config.apiKey).takeIf { !needsRecovery && LocalApiKey.valid(it) }
    val accessSummary = remember(config, phase, tunnelStatus, needsRecovery, validKey) {
        buildAccessSummary(config, phase, tunnelStatus, needsRecovery, validKey != null)
    }
    val backgroundSummary = remember(config.floatingOverlay, config.overlayStyle, config.hideFromRecents, overlayGranted, batteryExempt) {
        buildBackgroundSummary(config.floatingOverlay, config.overlayStyle, config.hideFromRecents, overlayGranted, batteryExempt)
    }
    val signingRetrySummary = remember(support, config.signerMode, config.autoRetry, config.retryCount) {
        buildSigningRetrySummary(support, config.signerMode, config.autoRetry, config.retryCount)
    }
    val quotaSummary = SettingsSummary(runtime.quotas.sourceLabelFor(quotaState))
    val invocationSummary = remember(config.retainInvocations, invocationBytes) {
        buildRetainedDataSummary(config.retainInvocations, invocationBytes)
    }
    val logSummary = remember(config.retainLogs, logBytes) {
        buildRetainedDataSummary(config.retainLogs, logBytes)
    }
    val captureSummary = remember(config.saveCaptures, captureBytes) {
        buildCaptureSummary(config.saveCaptures, captureBytes)
    }
    val aboutSummary = remember(updateStatus, shortVersion, runtime.updateChecker.isEnabled) {
        val available = if (runtime.updateChecker.isEnabled) updateStatus as? ReleaseUpdateCoordinator.Status.Available else null
        if (available != null && !available.checkFailed && !available.skipped) {
            SettingsSummary("发现新版本 v${available.version}", tone = SettingsTone.ACCENT)
        } else {
            SettingsSummary(shortVersion, monospacedDigits = true)
        }
    }

    LazyColumn(
        Modifier.fillMaxSize().imePadding(),
        contentPadding = tabListPadding(top = 10.dp),
        verticalArrangement = settingsGroupSpacing,
    ) {
        storageIssue?.let { problem ->
            settingsSection("本地设置") {
                Text(problem, Modifier.padding(vertical = 8.dp), color = MaterialTheme.colorScheme.error)
                if (needsRecovery) {
                    val stopped = phase == GatewayPhase.STOPPED && !requested
                    if (!stopped) SettingsDescription("停止本地服务后即可恢复设置。")
                    Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                        GatewayAction(onClick = { recover(false) }, enabled = stopped && !recovering) {
                            Text(if (recovering) "处理中" else "重试读取")
                        }
                        GatewayAction(
                            onClick = { showReset = true },
                            enabled = stopped && !recovering,
                            tone = MaterialTheme.colorScheme.error,
                        ) { Text("重置设置") }
                    }
                }
            }
        }

        settingsGroupSection("服务与运行") {
            SettingsNavigationRow(
                icon = BridgeIcons.Server,
                title = "服务与接入",
                summary = accessSummary,
                onClick = { nav.open(Page.SettingsAccess) },
            )
            SettingsGroupDivider(hasIcon = true)
            SettingsNavigationRow(
                icon = BridgeIcons.MoonStars,
                title = "后台运行",
                summary = backgroundSummary,
                onClick = { nav.open(Page.SettingsBackground) },
            )
            SettingsGroupDivider(hasIcon = true)
            SettingsNavigationRow(
                icon = BridgeIcons.Bolt,
                title = "签名与重试",
                summary = signingRetrySummary,
                onClick = { nav.open(Page.SettingsSigningRetry) },
            )
            SettingsGroupDivider(hasIcon = true)
            SettingsNavigationRow(
                icon = BridgeIcons.Chart,
                title = "模型配额",
                summary = quotaSummary,
                onClick = { nav.open(Page.QuotaSettings) },
            )
        }

        settingsGroupSection("数据") {
            SettingsNavigationRow(
                icon = BridgeIcons.ListDoc,
                title = "调用记录",
                summary = invocationSummary,
                onClick = { nav.open(Page.SettingsInvocations) },
            )
            SettingsGroupDivider(hasIcon = true)
            SettingsNavigationRow(
                icon = BridgeIcons.Terminal,
                title = "运行日志",
                summary = logSummary,
                onClick = { nav.open(Page.SettingsLogs) },
            )
            SettingsGroupDivider(hasIcon = true)
            SettingsNavigationRow(
                icon = BridgeIcons.Swap,
                title = "请求与响应",
                summary = captureSummary,
                onClick = { nav.open(Page.SettingsCaptures) },
            )
        }

        settingsGroupSection("通用") {
            SettingsMenuRow(
                icon = BridgeIcons.Paintbrush,
                title = "外观",
                value = config.appearance,
                values = Appearance.entries,
                label = { it.label },
                onSelect = { mode -> save { it.copy(appearance = mode) } },
            )
            SettingsGroupDivider(hasIcon = true)
            SettingsNavigationRow(
                icon = BridgeIcons.InfoCircle,
                title = "关于",
                summary = aboutSummary,
                onClick = { nav.open(Page.SettingsAbout) },
            )
        }
    }

    if (showReset) {
        GatewayDialog(
            onDismissRequest = { showReset = false },
            title = { Text("重置本地设置？") },
            text = { Text("重置会清除已保存的账号和本地设置，并生成新的 API Key。") },
            dismissButton = { TextButton(onClick = { showReset = false }) { Text("取消") } },
            confirmButton = {
                GatewayAction(tone = MaterialTheme.colorScheme.error, onClick = { showReset = false; recover(true) }) {
                    Text("重置", color = MaterialTheme.colorScheme.error)
                }
            },
        )
    }
}

@Composable
internal fun SettingsAccessScreen(runtime: BridgeRuntime, nav: BridgeNavigation, config: GatewayConfig) {
    val scope = rememberCoroutineScope()
    val toast = LocalToast.current
    val context = LocalContext.current
    val needsRecovery by runtime.settingsRecoveryRequired.collectAsStateWithLifecycle()
    val phase by runtime.gateway.phase.collectAsStateWithLifecycle()
    val tunnelStatus by runtime.tunnelStatus.collectAsStateWithLifecycle()
    val lanIp = rememberLanAddress(runtime, config.allowLan, phase)
    val key = LocalApiKey.normalize(config.apiKey).takeIf { !needsRecovery && LocalApiKey.valid(it) }
    val tunnelRowSummary = remember(config.cloudflareTunnelEnabled, phase, tunnelStatus) {
        buildTunnelRowSummary(config.cloudflareTunnelEnabled, phase, tunnelStatus)
    }

    fun save(change: (GatewayConfig) -> GatewayConfig) {
        scope.perform(runtime) { runtime.saveConfig(change) }
    }

    LazyColumn(
        Modifier.fillMaxSize().imePadding(),
        contentPadding = settingsPagePadding,
        verticalArrangement = settingsGroupSpacing,
    ) {
        settingsSection(
            "本地服务",
            "允许局域网访问后，同一网络（含 Wi-Fi、个人热点、Tailscale 等私网 IPv4）的设备可通过局域网地址与 API Key 接入。连接使用明文 HTTP，请仅在可信网络开启。\n" +
                "兼容非标准请求路径后，地址多填或漏填 /v1、/v1beta 时仍可调用。流式空闲心跳可防止模型长时间思考或停顿时连接被代理断开。",
        ) {
            NumberSetting("服务端口", config.port, GatewayConfig.PORT_RANGE, step = 0) { port ->
                save { it.copy(port = port) }
            }
            HorizontalDivider(thickness = 0.5.dp)
            ToggleSetting(
                "允许局域网访问", config.allowLan,
                subtitle = if (config.allowLan && lanIp != null) "http://$lanIp:${config.port}" else null,
                subtitleMonospaced = true,
            ) { enabled ->
                if (enabled && key == null) {
                    save { it.ensureAccessKey().copy(allowLan = true) }
                    toast("已开启局域网访问并自动生成 API Key")
                } else {
                    save { it.copy(allowLan = enabled) }
                }
            }
            HorizontalDivider(thickness = 0.5.dp)
            if (config.allowLan) {
                val status by runtime.gateway.lanNameStatus.collectAsStateWithLifecycle()
                ToggleSetting("局域网域名（mDNS）", config.mdnsEnabled, subtitle = "允许局域网内的设备通过 .local 域名访问服务") { enabled ->
                    save { it.copy(mdnsEnabled = enabled) }
                }
                if (config.mdnsEnabled) {
                    LanNameEditor(config, status.phase) { label ->
                        save { current -> current.copy(mdnsName = label.takeUnless { it == current.mdnsDefault }) }
                    }
                }
                HorizontalDivider(thickness = 0.5.dp)
            }
            ToggleSetting("兼容 localhost 访问", config.ipv6Loopback) { enabled ->
                save { it.copy(ipv6Loopback = enabled) }
            }
            HorizontalDivider(thickness = 0.5.dp)
            ToggleSetting("兼容非标准请求路径", config.compatibleRoutes) { enabled ->
                save { it.copy(compatibleRoutes = enabled) }
            }
            HorizontalDivider(thickness = 0.5.dp)
            ToggleSetting("流式空闲心跳", config.sseKeepalive) { enabled ->
                save { it.copy(sseKeepalive = enabled) }
            }
        }

        settingsGroupSection("API Key") {
            val keys = config.accessKeys
            fun edit(item: LocalAccessKey?) {
                nav.keyDraft = item?.value ?: LocalApiKey.generate()
                nav.keyNameDraft = item?.name ?: if (keys.isEmpty()) LocalAccessKey.DEFAULT_NAME else
                    generateSequence(keys.size + 1) { it + 1 }.map { "API Key $it" }.first { name -> keys.none { it.name == name } }
                nav.open(Page.Key(item?.id))
            }
            if (needsRecovery || keys.isEmpty()) {
                Text(if (needsRecovery) "暂不可用" else "未设置，仅限本机免密调用",
                    Modifier.padding(15.dp), color = MaterialTheme.colorScheme.onSurfaceVariant)
                SettingsGroupDivider()
            } else {
                keys.forEach { item ->
                    Row(
                        Modifier.fillMaxWidth().padding(horizontal = 15.dp, vertical = 10.dp),
                        verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp),
                    ) {
                        Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(3.dp)) {
                            Text(item.name, maxLines = 2, overflow = TextOverflow.Ellipsis)
                            Text(maskedApiKey(item.value), style = MaterialTheme.typography.bodySmall,
                                fontFamily = FontFamily.Monospace, maxLines = 1, overflow = TextOverflow.MiddleEllipsis,
                                color = MaterialTheme.colorScheme.onSurfaceVariant)
                        }
                        IconButton(onClick = {
                            copyText(context, "API Key", item.value, sensitive = true)
                            toast("已复制 API Key")
                        }) { Icon(BridgeIcons.Copy, "复制" + item.name, Modifier.size(19.dp), tint = MaterialTheme.colorScheme.primary) }
                        GatewayAction(onClick = { edit(item) }) { Text("编辑") }
                        GatewaySwitch(item.enabled, { enabled ->
                            if (!enabled && keys.count { it.enabled } == 1) toast("请至少保留一个已启用的 API Key")
                            else save { cfg ->
                                cfg.withAccessKeys(cfg.accessKeys.map { if (it.id == item.id) it.copy(enabled = enabled) else it })
                            }
                        }, "启用" + item.name)
                    }
                    SettingsGroupDivider()
                }
            }
            GatewayActionRow("添加 API Key", BridgeIcons.Plus, enabled = !needsRecovery) { edit(null) }
        }

        settingsSection("模型列表", "仅影响客户端拉取的模型列表。关闭后仍可手动使用后缀。") {
            val listing = config.modelListing
            ToggleSetting("列出思考档位后缀", listing.thinking) { enabled ->
                save { it.copy(modelListing = it.modelListing.copy(thinking = enabled)) }
            }
            HorizontalDivider(thickness = 0.5.dp)
            ToggleSetting("列出 Google 搜索后缀", listing.search) { enabled ->
                save { it.copy(modelListing = it.modelListing.copy(search = enabled)) }
            }
            if (listing.thinking && listing.search) {
                HorizontalDivider(thickness = 0.5.dp)
                ToggleSetting("列出组合后缀", listing.combined) { enabled ->
                    save { it.copy(modelListing = it.modelListing.copy(combined = enabled)) }
                }
            }
        }

        settingsGroupSection("隧道") {
            SettingsNavigationRow(
                icon = BridgeIcons.Globe,
                title = "Cloudflare Tunnel",
                summary = tunnelRowSummary,
                onClick = { nav.open(Page.SettingsTunnel) },
            )
        }
    }
}

@Composable
private fun LanNameEditor(config: GatewayConfig, phase: LanNamePhase, apply: (String) -> Unit) {
    var editing by rememberSaveable(config.lanHostLabel) { mutableStateOf(false) }
    var draft by rememberSaveable(config.lanHostLabel) { mutableStateOf(config.lanHostLabel) }
    if (!editing) {
        SettingValueRow("域名") {
            Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(10.dp)) {
                Text(
                    config.lanHostLabel + ".local", Modifier.weight(1f, fill = false),
                    fontFamily = FontFamily.Monospace, textAlign = TextAlign.End,
                    style = MaterialTheme.typography.bodyMedium,
                )
                GatewayAction(onClick = { draft = config.lanHostLabel; editing = true }) { Text("编辑") }
            }
        }
        val hint = phase.hint
        if (phase != LanNamePhase.STOPPED && hint != null) {
            Text(hint, style = MaterialTheme.typography.bodySmall,
                color = if (phase.warning) MaterialTheme.colorScheme.tertiary else MaterialTheme.colorScheme.onSurfaceVariant)
        }
        return
    }
    val normalized = LanName.normalize(draft)
    GatewayEditor(
        value = draft, onValueChange = { draft = it },
        title = "域名", suffix = ".local", isError = normalized == null,
        keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Ascii, imeAction = ImeAction.Done),
    )
    if (normalized == null) {
        Text("使用 1–63 个英文字母、数字或连字符，首尾不能是连字符。", style = MaterialTheme.typography.bodySmall,
            color = MaterialTheme.colorScheme.error)
    }
    FlowRow(
        Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.SpaceBetween,
        itemVerticalAlignment = Alignment.CenterVertically,
    ) {
        TextButton(onClick = { draft = config.mdnsDefault }) { Text("恢复默认") }
        Row(horizontalArrangement = Arrangement.spacedBy(6.dp)) {
            GatewayAction(onClick = { editing = false }, tone = MaterialTheme.colorScheme.onSurfaceVariant) { Text("取消") }
            GatewayAction(enabled = normalized != null, onClick = {
                normalized?.let(apply)
                editing = false
            }) { Text("应用") }
        }
    }
}

@Composable
internal fun SettingsTunnelScreen(runtime: BridgeRuntime, nav: BridgeNavigation, config: GatewayConfig) {
    val scope = rememberCoroutineScope()
    val toast = LocalToast.current
    val context = LocalContext.current
    val needsRecovery by runtime.settingsRecoveryRequired.collectAsStateWithLifecycle()
    val phase by runtime.gateway.phase.collectAsStateWithLifecycle()
    val tunnelStatus by runtime.tunnelStatus.collectAsStateWithLifecycle()
    val hasValidTunnelToken = remember(config.cloudflareTunnelToken) {
        config.cloudflareTunnelToken.isNotBlank() &&
            runCatching { CloudflareTunnelToken.parse(config.cloudflareTunnelToken) }.isSuccess
    }
    val key = LocalApiKey.normalize(config.apiKey).takeIf { !needsRecovery && LocalApiKey.valid(it) }

    fun save(change: (GatewayConfig) -> GatewayConfig) {
        scope.perform(runtime) { runtime.saveConfig(change) }
    }

    LazyColumn(
        Modifier.fillMaxSize().imePadding(),
        contentPadding = settingsPagePadding,
        verticalArrangement = settingsGroupSpacing,
    ) {
        settingsSection("隧道状态", "通过自己的 Cloudflare Tunnel 提供公网 HTTPS 访问（需先设置 API Key）。") {
            ToggleSetting("启用 Cloudflare Tunnel", config.cloudflareTunnelEnabled) { enabled ->
                if (!enabled) {
                    save { it.copy(cloudflareTunnelEnabled = false) }
                } else if (!hasValidTunnelToken) {
                    toast("请先配置 Tunnel Token")
                    nav.tunnelTokenDraft = config.cloudflareTunnelToken
                    nav.open(Page.CloudflareTunnel)
                } else if (key == null) {
                    save { it.ensureAccessKey().copy(cloudflareTunnelEnabled = true) }
                    toast("已开启公网隧道并自动生成 API Key")
                } else {
                    save { it.copy(cloudflareTunnelEnabled = true) }
                }
            }
            if (config.cloudflareTunnelEnabled) {
                val connSummary = if (tunnelStatus.targetConnections > 1) {
                    "（${tunnelStatus.activeConnections}/${tunnelStatus.targetConnections}）"
                } else ""
                val publicUrl = tunnelStatus.publicUrl(phase == GatewayPhase.RUNNING)
                val statusText = when {
                    phase != GatewayPhase.RUNNING -> "本地服务启动后自动连接"
                    tunnelStatus.routingError != null -> "路由配置错误，已暂停转发 · ${tunnelStatus.routingError}"
                    tunnelStatus.phase == CloudflareTunnelPhase.CONNECTED -> {
                        val address = publicUrl ?: tunnelStatus.wildcardHint ?: "请在 Cloudflare 配置公网域名"
                        "已连接$connSummary · ${tunnelStatus.location} · $address"
                    }
                    tunnelStatus.phase == CloudflareTunnelPhase.FAILED ->
                        tunnelStatus.error ?: "连接失败"
                    else ->
                        tunnelStatus.error?.let { "${tunnelStatus.phase.label} · $it" } ?: "${tunnelStatus.phase.label}…"
                }
                Row(
                    Modifier.fillMaxWidth().padding(bottom = 6.dp),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    Text(
                        statusText,
                        modifier = Modifier.weight(1f),
                        style = MaterialTheme.typography.bodySmall,
                        color = if (phase == GatewayPhase.RUNNING && (tunnelStatus.routingError != null || tunnelStatus.phase == CloudflareTunnelPhase.FAILED)) {
                            MaterialTheme.colorScheme.error
                        } else {
                            MaterialTheme.colorScheme.onSurfaceVariant
                        },
                    )
                    if (publicUrl != null) {
                        IconButton(onClick = {
                            copyText(context, "公网地址", publicUrl)
                            toast("已复制公网地址")
                        }) { Icon(BridgeIcons.Copy, "复制公网地址") }
                    } else if (phase == GatewayPhase.RUNNING &&
                        (tunnelStatus.phase == CloudflareTunnelPhase.FAILED || tunnelStatus.phase == CloudflareTunnelPhase.RECONNECTING)
                    ) {
                        GatewayAction(onClick = {
                            runCatching { runtime.tunnel.start(config.cloudflareTunnelToken, config.cloudflareTunnelConnections) }
                                .onFailure(runtime::report)
                        }) { Text("重试") }
                    }
                }
            }
        }

        settingsSection("隧道凭据", "请在 Cloudflare 后台将公网域名指向 http://127.0.0.1:${config.port}。") {
            Row(
                Modifier.fillMaxWidth().padding(vertical = 6.dp),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(2.dp)) {
                    Text("Tunnel Token")
                    Text(
                        when {
                            needsRecovery -> "暂不可用"
                            hasValidTunnelToken -> maskedTunnelToken(config.cloudflareTunnelToken)
                            else -> "未配置"
                        },
                        style = MaterialTheme.typography.bodyMedium, maxLines = 1, overflow = TextOverflow.MiddleEllipsis,
                        fontFamily = if (!needsRecovery && hasValidTunnelToken) FontFamily.Monospace else null,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                }
                GatewayAction(
                    onClick = {
                        nav.tunnelTokenDraft = config.cloudflareTunnelToken
                        nav.open(Page.CloudflareTunnel)
                    },
                    enabled = !needsRecovery,
                ) { Text(if (hasValidTunnelToken) "编辑" else "配置") }
            }
        }

        settingsSection("连接参数") {
            ChoiceSetting(
                title = "隧道连接数",
                value = config.cloudflareTunnelConnections.coerceIn(1, 4),
                values = listOf(1, 2, 3, 4),
                label = { count -> if (count == 1) "1 条（默认）" else "$count 条" },
            ) { selected -> save { it.copy(cloudflareTunnelConnections = selected) } }
            SettingsDescription("默认 1 条更省电，增加连接数更稳定。")
            HorizontalDivider(thickness = 0.5.dp)
            ToggleSetting("隧道首包前保活", config.tunnelPreHeaderKeepalive) { enabled ->
                save { it.copy(tunnelPreHeaderKeepalive = enabled) }
            }
            SettingsDescription("仅对隧道流式请求生效，等待首包时间较长时提前保活，防止 Cloudflare 超时断开。")
        }
    }
}

@Composable
internal fun SettingsBackgroundScreen(runtime: BridgeRuntime, config: GatewayConfig) {
    val scope = rememberCoroutineScope()
    fun save(change: (GatewayConfig) -> GatewayConfig) {
        scope.perform(runtime) { runtime.saveConfig(change) }
    }

    LazyColumn(
        Modifier.fillMaxSize(),
        contentPadding = settingsPagePadding,
        verticalArrangement = settingsGroupSpacing,
    ) {
        settingsSection("电池优化") {
            BatteryOptimizationSetting(runtime)
        }
        settingsSection(
            "悬浮窗保活",
            if (config.hideFromRecents) "若锁屏或切后台后仍被系统清理，建议开启自启动。"
            else "若锁屏或切后台后仍被系统清理，建议同时在多任务界面锁定应用并开启自启动。",
        ) {
            FloatingOverlaySetting(
                runtime = runtime,
                enabled = config.floatingOverlay,
                style = config.overlayStyle,
                onEnabledChange = { enabled -> save { it.copy(floatingOverlay = enabled) } },
                onStyleChange = { style -> save { it.copy(overlayStyle = style) } },
            )
        }
        settingsSection("多任务界面", "隐藏后仍可通过桌面图标打开应用。") {
            ToggleSetting("在最近任务中隐藏", config.hideFromRecents) { enabled ->
                save { it.copy(hideFromRecents = enabled) }
            }
        }
    }
}

@Composable
internal fun SettingsSigningRetryScreen(runtime: BridgeRuntime, nav: BridgeNavigation, config: GatewayConfig) {
    val scope = rememberCoroutineScope()
    val support by runtime.signers.webViewSupport.collectAsStateWithLifecycle()
    val fullPage = support?.fullPage == true
    val mode = if (fullPage) config.signerMode else SignerMode.WAA_BRIDGE

    fun save(change: (GatewayConfig) -> GatewayConfig) {
        scope.perform(runtime) { runtime.saveConfig(change) }
    }

    val policy = config.retryPolicy
    fun update(change: (RetryPolicy) -> RetryPolicy) = save { it.copy(retryPolicy = change(it.retryPolicy)) }
    val modified = config.autoRetry || config.retryCount != 1 || config.retryIntervalMs != 5_000 || policy != RetryPolicy()

    LazyColumn(
        Modifier.fillMaxSize().imePadding(),
        contentPadding = settingsPagePadding,
        verticalArrangement = settingsGroupSpacing,
    ) {
        settingsSection("签名模式") {
            if (fullPage) {
                ChoiceSetting("签名模式", mode, SignerMode.entries, { it.label }) { selected ->
                    save { it.copy(signerMode = selected) }
                }
            } else {
                val label = when {
                    support == null -> "正在检查"
                    support?.signerIssue != null -> "不可用"
                    else -> mode.label
                }
                SettingsInfoRow("签名模式", label)
            }
            val summary = support?.let {
                if (fullPage) mode.summary else it.signerIssue ?: "当前系统 WebView 仅支持轻量 WAA 桥接模式。"
            }
            summary?.let { SettingsDescription(it) }
            if (mode == SignerMode.FULL_PAGE) {
                HorizontalDivider(thickness = 0.5.dp)
                ChoiceSetting("最大活跃网页数", config.activeWebViews, (1..4).toList(), { "$it 个" }) { count ->
                    save { it.copy(activeWebViews = count) }
                }
            }
        }

        settingsSection("自动重试", if (config.autoRetry) {
            val waits = (1..minOf(config.retryCount, 3)).joinToString("、") { "${policy.waitMs(config.retryIntervalMs, it)}" }
            val prefix = if (config.retryCount > 3) "前三次" else ""
            "每个账号最多重试 ${config.retryCount} 次，${prefix}依次等待 $waits 毫秒。"
        } else null) {
            ToggleSetting("同账号重试", config.autoRetry) { enabled -> save { it.copy(autoRetry = enabled) } }
            if (config.autoRetry) {
                HorizontalDivider(thickness = 0.5.dp)
                NumberSetting("重试次数", config.retryCount, 1..10, unit = "次") { count -> save { it.copy(retryCount = count) } }
                HorizontalDivider(thickness = 0.5.dp)
                NumberSetting("重试间隔", config.retryIntervalMs, 0..60_000, unit = "毫秒", step = 100) { ms ->
                    save { it.copy(retryIntervalMs = ms) }
                }
                HorizontalDivider(thickness = 0.5.dp)
                ChoiceSetting("间隔策略", policy.interval, RetryInterval.entries, { it.label }) { value ->
                    update { it.copy(interval = value) }
                }
            }
        }
        settingsSection("账号切换", if (policy.switchAccounts) "按调度顺序切换，首次选中的账号也计入上限。" else "同一次调用只使用一个账号。") {
            ToggleSetting("失败后自动切号", policy.switchAccounts) { enabled -> update { it.copy(switchAccounts = enabled) } }
            if (policy.switchAccounts) {
                HorizontalDivider(thickness = 0.5.dp)
                RetryLimit("最多尝试账号数", policy.maxAccounts, 2..9999, "个", listOf(2, 3, 5, 10)) { value ->
                    update { it.copy(maxAccounts = value) }
                }
            }
        }
        settingsGroupSection("错误处理", if (policy.refresh) "一次调用中，每个账号最多刷新一次会话。" else null) {
            GatewayNavigationRow(BridgeIcons.Bolt, "处理策略", summary = {
                Text(if (policy.rules.isEmpty()) "默认" else "已自定义", color = MaterialTheme.colorScheme.onSurfaceVariant)
            }) { nav.open(Page.SettingsRetryRules) }
            SettingsGroupDivider()
            Box(Modifier.padding(horizontal = 14.dp)) {
                ToggleSetting("认证失败时刷新会话", policy.refresh) { enabled -> update { it.copy(refresh = enabled) } }
            }
        }
        settingsSection("自动冷却", if (policy.dailyCooldown)
            "每日额度耗尽后，暂停使用该账号的对应模型，直至额度刷新。关闭此项会解除已有的每日额度冷却。"
        else "收到每日额度耗尽提示后，仍可使用该账号调用对应模型。") {
            ToggleSetting("额度耗尽后自动冷却", policy.dailyCooldown) { enabled -> update { it.copy(dailyCooldown = enabled) } }
            HorizontalDivider(thickness = 0.5.dp)
            RetryLimit("其他限流", policy.rateSeconds, 1..86_400, "秒", listOf(10, 30, 60, 300), "不冷却") { value ->
                update { it.copy(rateSeconds = value) }
            }
            HorizontalDivider(thickness = 0.5.dp)
            RetryLimit("上游服务异常", policy.serviceSeconds, 1..86_400, "秒", listOf(5, 15, 30, 60), "不冷却") { value ->
                update { it.copy(serviceSeconds = value) }
            }
        }
        settingsSection("高级", "包括首次尝试、重试、切号和刷新会话后的重发。自动续写不计入上限。") {
            RetryLimit("总尝试次数上限", policy.maxAttempts, 1..9999, "次", listOf(3, 5, 10, 20)) { value ->
                update { it.copy(maxAttempts = value) }
            }
        }
        item {
            RetryReset("恢复默认重试与冷却设置", modified) {
                save { it.copy(autoRetry = false, retryCount = 1, retryIntervalMs = 5_000, retryPolicy = RetryPolicy()) }
            }
        }
    }
}

@Composable
private fun RetryLimit(
    title: String, value: Int, range: IntRange, unit: String, presets: List<Int>, zero: String = "不限", change: (Int) -> Unit,
) {
    var custom by remember { mutableStateOf(false) }
    ChoiceSetting(title, value, (presets + value + 0).distinct().sorted() + -1,
        { when (it) { -1 -> "自定义…"; 0 -> zero; else -> "$it $unit" } }) {
        if (it == -1) custom = true else change(it)
    }
    if (custom) {
        var input by remember { mutableStateOf(value.takeIf { it > 0 }?.toString().orEmpty()) }
        val number = input.toIntOrNull()?.takeIf { it in range }
        fun apply() { if (number != null) { custom = false; change(number) } }
        GatewayDialog(onDismissRequest = { custom = false }, title = { Text(title) }, text = {
            Column {
                Text("范围 ${range.first}–${range.last} $unit")
                GatewayNumber(title, input, { input = it.take(8) }, modifier = Modifier.fillMaxWidth(),
                    isError = input.isNotEmpty() && number == null, onDone = ::apply)
            }
        }, dismissButton = { TextButton(onClick = { custom = false }) { Text("取消") } },
            confirmButton = { GatewayAction(enabled = number != null, onClick = ::apply) { Text("保存") } })
    }
}

@Composable
private fun RetryReset(title: String, enabled: Boolean, reset: () -> Unit) {
    var confirm by remember { mutableStateOf(false) }
    GatewayCard(contentPadding = 0.dp) {
        GatewayActionRow(title, BridgeIcons.Refresh, enabled = enabled) { confirm = true }
    }
    if (confirm) GatewayDialog(
        onDismissRequest = { confirm = false }, title = { Text("$title？") },
        dismissButton = { TextButton(onClick = { confirm = false }) { Text("取消") } },
        confirmButton = { GatewayAction(onClick = { confirm = false; reset() }) { Text("恢复默认") } },
    )
}

@Composable
internal fun SettingsRetryRulesScreen(runtime: BridgeRuntime, config: GatewayConfig) {
    val scope = rememberCoroutineScope()
    val policy = config.retryPolicy
    var explanation by remember { mutableStateOf<RetryCause?>(null) }
    fun update(change: (RetryPolicy) -> RetryPolicy) {
        scope.perform(runtime) { runtime.saveConfig { it.copy(retryPolicy = change(it.retryPolicy)) } }
    }
    LazyColumn(Modifier.fillMaxSize(), contentPadding = settingsPagePadding, verticalArrangement = settingsGroupSpacing) {
        settingsSection("按错误类型处理", "仅在输出内容前重试或切号。没有其他可用账号时，返回错误。") {
            RetryCause.entries.forEachIndexed { index, cause ->
                if (index != 0) HorizontalDivider(thickness = 0.5.dp)
                val action = policy.action(cause)
                val canSend = policy.maxAttempts != 1
                val retry = action.retry && config.autoRetry && canSend
                val switch = action.switch && policy.switchAccounts && canSend
                fun label(a: RetryAction, refresh: Boolean = policy.refresh): String = when {
                    cause == RetryCause.AUTH && refresh -> if (a.switch) "刷新会话后切号" else "仅刷新会话"
                    cause == RetryCause.VERIFY -> if (a.switch) "标记并切号" else "标记并返回错误"
                    else -> a.label
                }
                val effective = label(RetryAction.entries.first { it.retry == retry && it.switch == switch }, policy.refresh && canSend)
                ChoiceSetting(cause.label, action, RetryAction.entries.filter { cause.canRetry || !it.retry },
                    { label(it) }, onInfo = { explanation = cause }) { selected -> update { it.withRule(cause, selected) } }
                if (effective != label(action)) SettingsDescription("当前生效 · $effective")
            }
        }
        item { RetryReset("恢复默认处理策略", policy.rules.isNotEmpty()) { update { it.copy(rules = emptyMap()) } } }
    }
    explanation?.let { cause ->
        GatewayDialog(onDismissRequest = { explanation = null }, title = { Text(cause.label) },
            text = { Text(cause.explanation) }, confirmButton = { TextButton(onClick = { explanation = null }) { Text("好") } })
    }
}

@Composable
internal fun SettingsInvocationsScreen(runtime: BridgeRuntime, config: GatewayConfig) {
    val scope = rememberCoroutineScope()
    val toast = LocalToast.current
    val bytes by runtime.invocations.savedBytes.collectAsStateWithLifecycle()
    val count by runtime.invocations.savedCount.collectAsStateWithLifecycle()
    val invocations = runtime.invocations.visible.collectAsStateWithLifecycle()
    val hasCompleted by remember {
        derivedStateOf { invocations.value.values.any { it.status != InvocationStatus.ACTIVE } }
    }
    var confirmClear by remember { mutableStateOf(false) }

    fun save(change: (GatewayConfig) -> GatewayConfig) {
        scope.perform(runtime) { runtime.saveConfig(change) }
    }

    LazyColumn(
        Modifier.fillMaxSize(),
        contentPadding = settingsPagePadding,
        verticalArrangement = settingsGroupSpacing,
    ) {
        settingsSection(
            "保存策略",
            "本周期调用按额度刷新周期统计。关闭保留后，新记录仅在本次 App 启动期间可见。超过保留时间或存储上限的旧记录会自动清理。",
        ) {
            ToggleSetting("保留调用记录", config.retainInvocations) { enabled ->
                save { it.copy(retainInvocations = enabled) }
            }
            HorizontalDivider(thickness = 0.5.dp)
            ChoiceSetting("存储上限", config.invocationLimitMB, listOf(10, 20, 50, 100, 200, 500), { "$it MB" }) { mb ->
                save { it.copy(invocationLimitMB = mb) }
            }
            HorizontalDivider(thickness = 0.5.dp)
            ChoiceSetting("保留时间", config.invocationDays, listOf(1, 3, 7, 14, 30, 60, 90, 180), { "$it 天" }) { days ->
                save { it.copy(invocationDays = days) }
            }
        }
        settingsGroupSection("存储占用") {
            Column(Modifier.padding(15.dp), verticalArrangement = Arrangement.spacedBy(10.dp)) {
                StorageUsageRows(count = count.toLong(), bytes = bytes, limitMB = config.invocationLimitMB)
            }
            SettingsGroupDivider()
            GatewayActionRow(ClearData.INVOCATIONS.label, BridgeIcons.Trash,
                enabled = bytes > 0 || hasCompleted, tone = MaterialTheme.colorScheme.error) { confirmClear = true }
        }
    }

    if (confirmClear) {
        ClearStorageConfirmDialog(
            target = ClearData.INVOCATIONS,
            onDismiss = { confirmClear = false },
            onConfirm = {
                confirmClear = false
                scope.perform(runtime) {
                    runtime.invocations.clearCompleted()
                    toast("已${ClearData.INVOCATIONS.label}")
                }
            },
        )
    }
}

@Composable
internal fun SettingsLogsScreen(runtime: BridgeRuntime, nav: BridgeNavigation, config: GatewayConfig) {
    val scope = rememberCoroutineScope()
    val toast = LocalToast.current
    val bytes by runtime.logs.savedBytes.collectAsStateWithLifecycle()
    val count by runtime.logs.savedCount.collectAsStateWithLifecycle()
    val logs = runtime.logs.latest.collectAsStateWithLifecycle()
    val hasLogs by remember { derivedStateOf { logs.value.isNotEmpty() } }
    var confirmClear by remember { mutableStateOf(false) }

    fun save(change: (GatewayConfig) -> GatewayConfig) {
        scope.perform(runtime) { runtime.saveConfig(change) }
    }

    LazyColumn(
        Modifier.fillMaxSize(),
        contentPadding = settingsPagePadding,
        verticalArrangement = settingsGroupSpacing,
    ) {
        settingsSection(
            "保存策略",
            "按 App 启动批次保存。关闭保留后，新日志仅在本次 App 启动期间可见。超过保留时间或存储上限的旧日志会自动清理。",
        ) {
            ToggleSetting("保留运行日志", config.retainLogs) { enabled ->
                save { it.copy(retainLogs = enabled) }
            }
            HorizontalDivider(thickness = 0.5.dp)
            ChoiceSetting("存储上限", config.logLimitMB, listOf(20, 50, 100, 200, 500, 1024, config.logLimitMB).distinct().sorted(), { "$it MB" }) { mb ->
                save { it.copy(logLimitMB = mb) }
            }
            HorizontalDivider(thickness = 0.5.dp)
            ChoiceSetting("保留时间", config.logDays, listOf(1, 7, 14, 30, 60, 90, config.logDays).distinct().sorted(), { "$it 天" }) { days ->
                save { it.copy(logDays = days) }
            }
        }
        settingsGroupSection("存储占用") {
            Column(Modifier.padding(15.dp), verticalArrangement = Arrangement.spacedBy(10.dp)) {
                StorageUsageRows(count = count, bytes = bytes, limitMB = config.logLimitMB)
            }
            SettingsGroupDivider()
            GatewayActionRow(ClearData.LOGS.label, BridgeIcons.Trash,
                enabled = bytes > 0 || hasLogs, tone = MaterialTheme.colorScheme.error) { confirmClear = true }
        }
    }

    if (confirmClear) {
        ClearStorageConfirmDialog(
            target = ClearData.LOGS,
            onDismiss = { confirmClear = false },
            onConfirm = {
                confirmClear = false
                scope.perform(runtime) {
                    runtime.logs.clear(all = true)
                    nav.selectedLogLaunchId = null
                    nav.invalidateLogPages()
                    toast("已${ClearData.LOGS.label}")
                }
            },
        )
    }
}

@Composable
internal fun SettingsCapturesScreen(runtime: BridgeRuntime, config: GatewayConfig) {
    val scope = rememberCoroutineScope()
    val toast = LocalToast.current
    val captureIndex by runtime.captures.summaries.collectAsStateWithLifecycle()
    val bytes by runtime.captures.savedBytes.collectAsStateWithLifecycle()
    var confirmClear by remember { mutableStateOf(false) }

    fun save(change: (GatewayConfig) -> GatewayConfig) {
        scope.perform(runtime) { runtime.saveConfig(change) }
    }

    LazyColumn(
        Modifier.fillMaxSize(),
        contentPadding = settingsPagePadding,
        verticalArrangement = settingsGroupSpacing,
    ) {
        settingsSection(
            "保存策略",
            "开启后保存请求与响应报文，可在「记录 → 请求与响应」查看。超过存储或保留上限时，最旧的记录会自动清理。",
        ) {
            ToggleSetting("保存请求与响应", config.saveCaptures) { enabled ->
                save { it.copy(saveCaptures = enabled) }
            }
            if (config.saveCaptures) {
                HorizontalDivider(thickness = 0.5.dp)
                ToggleSetting("客户端断开后继续接收", config.keepReceiving,
                    "仅接收已发出的请求，最多 10 分钟，仍可能消耗额度。客户端主动停止也可能触发。") { enabled ->
                    save { it.copy(keepReceiving = enabled) }
                }
            }
            HorizontalDivider(thickness = 0.5.dp)
            ChoiceSetting("存储上限", config.captureLimitMB, listOf(5, 10, 20, 50, 100, 200, 500, 1024, config.captureLimitMB).distinct().sorted(), { "$it MB" }) { mb ->
                save { it.copy(captureLimitMB = mb) }
            }
            HorizontalDivider(thickness = 0.5.dp)
            ChoiceSetting("保留时间", config.captureHours, listOf(1, 6, 24, 72, 168, 336, 720, config.captureHours).distinct().sorted(), ::retentionHours) { hours ->
                save { it.copy(captureHours = hours) }
            }
        }
        settingsGroupSection("存储占用") {
            Column(Modifier.padding(15.dp), verticalArrangement = Arrangement.spacedBy(10.dp)) {
                StorageUsageRows(count = captureIndex.size.toLong(), bytes = bytes, limitMB = config.captureLimitMB)
            }
            SettingsGroupDivider()
            GatewayActionRow(ClearData.CAPTURES.label, BridgeIcons.Trash,
                enabled = captureIndex.isNotEmpty() || bytes > 0, tone = MaterialTheme.colorScheme.error) { confirmClear = true }
        }
    }

    if (confirmClear) {
        ClearStorageConfirmDialog(
            target = ClearData.CAPTURES,
            onDismiss = { confirmClear = false },
            onConfirm = {
                confirmClear = false
                scope.perform(runtime) {
                    runtime.captures.clear()
                    toast("已${ClearData.CAPTURES.label}")
                }
            },
        )
    }
}

@Composable
internal fun SettingsAboutScreen(runtime: BridgeRuntime) {
    val context = LocalContext.current
    val about = remember(context) {
        val info = context.installedPackageInfo()
        "v${info.versionName ?: "—"} (${androidx.core.content.pm.PackageInfoCompat.getLongVersionCode(info)})"
    }

    LazyColumn(
        Modifier.fillMaxSize(),
        contentPadding = settingsPagePadding,
        verticalArrangement = settingsGroupSpacing,
    ) {
        settingsSection("应用信息") {
            SettingsInfoRow(stringResource(R.string.app_name), about, monospaced = true)
            runtime.updateChecker.repositoryUrl?.let { repoUrl ->
                HorizontalDivider(thickness = 0.5.dp)
                AboutRepositoryRow(repoUrl)
            }
        }
        if (runtime.updateChecker.isEnabled) {
            settingsSection("软件更新") {
                AboutUpdateRows(runtime.updateChecker)
            }
        }
    }
}

@Composable
private fun ClearStorageConfirmDialog(target: ClearData, onDismiss: () -> Unit, onConfirm: () -> Unit) {
    GatewayDialog(
        onDismissRequest = onDismiss,
        title = { Text(target.label) },
        text = { Text(target.detail) },
        dismissButton = { TextButton(onClick = onDismiss) { Text("取消") } },
        confirmButton = {
            GatewayAction(onClick = onConfirm, tone = MaterialTheme.colorScheme.error) {
                Text("清空")
            }
        },
    )
}

@Composable
private fun AboutRepositoryRow(repoUrl: String) {
    val uriHandler = LocalUriHandler.current
    val toast = LocalToast.current
    Row(
        Modifier.fillMaxWidth()
            .clickable { runCatching { uriHandler.openUri(repoUrl) }.onFailure { toast("无法打开页面") } }
            .heightIn(min = 48.dp).padding(vertical = 6.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(10.dp),
    ) {
        Icon(
            BridgeIcons.GitHub,
            contentDescription = null,
            modifier = Modifier.size(18.dp),
            tint = MaterialTheme.colorScheme.onSurface,
        )
        Text("GitHub", Modifier.weight(1f))
        Icon(
            BridgeIcons.Chevron,
            contentDescription = null, modifier = Modifier.size(16.dp),
            tint = MaterialTheme.colorScheme.outline,
        )
    }
}

@Composable
private fun AboutUpdateRows(checker: AppUpdateChecker) {
    val uriHandler = LocalUriHandler.current
    val toast = LocalToast.current
    val autoCheck by checker.autoCheckEnabled.collectAsStateWithLifecycle()
    val status by checker.status.collectAsStateWithLifecycle()
    val checking = status == ReleaseUpdateCoordinator.Status.Checking

    ToggleSetting("自动检查更新", autoCheck) { checker.setAutoCheckEnabled(it) }
    HorizontalDivider(thickness = 0.5.dp)

    Row(
        Modifier.fillMaxWidth()
            .clickable(enabled = !checking) { checker.check(manual = true) }
            .heightIn(min = 48.dp).padding(vertical = 6.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        Text(
            "检查更新",
            Modifier.weight(1f),
            color = if (checking) MaterialTheme.colorScheme.onSurfaceVariant else MaterialTheme.colorScheme.primary,
        )
        when (val current = status) {
            ReleaseUpdateCoordinator.Status.Checking -> CircularProgressIndicator(Modifier.size(16.dp), strokeWidth = 2.dp)
            ReleaseUpdateCoordinator.Status.Current -> Text(
                "已是最新版本",
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
            ReleaseUpdateCoordinator.Status.Failed -> Text(
                "检查失败",
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
            is ReleaseUpdateCoordinator.Status.Available -> Text(
                when {
                    current.checkFailed -> "检查失败"
                    current.skipped -> "已跳过 v${current.version}"
                    else -> "发现新版本 v${current.version}"
                },
                style = MaterialTheme.typography.bodySmall,
                color = if (!current.checkFailed && !current.skipped) {
                    MaterialTheme.colorScheme.primary
                } else {
                    MaterialTheme.colorScheme.onSurfaceVariant
                },
            )
            ReleaseUpdateCoordinator.Status.Idle -> Unit
        }
    }

    val available = status as? ReleaseUpdateCoordinator.Status.Available
    if (available != null) {
        Row(
            Modifier.fillMaxWidth()
                .clickable { runCatching { uriHandler.openUri(available.url) }.onFailure { toast("无法打开下载页") } }
                .heightIn(min = 48.dp).padding(vertical = 6.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            Text("查看新版 v${available.version}", Modifier.weight(1f), color = MaterialTheme.colorScheme.primary)
            Icon(
                BridgeIcons.Chevron,
                contentDescription = null, modifier = Modifier.size(16.dp),
                tint = MaterialTheme.colorScheme.outline,
            )
        }
    }
}

private fun buildAccessSummary(
    config: GatewayConfig,
    phase: GatewayPhase,
    tunnelStatus: CloudflareTunnelStatus,
    needsRecovery: Boolean,
    hasValidKey: Boolean,
): SettingsSummary {
    if (needsRecovery) return SettingsSummary("暂不可用", tone = SettingsTone.DANGER, showDot = true)
    if ((config.allowLan || config.cloudflareTunnelEnabled) && !hasValidKey) {
        return SettingsSummary("缺少 API Key", tone = SettingsTone.DANGER, showDot = true)
    }
    if (config.cloudflareTunnelEnabled) {
        if (phase != GatewayPhase.RUNNING) {
            return SettingsSummary("${config.port} · 隧道", monospacedDigits = true)
        }
        if (tunnelStatus.routingError != null) return SettingsSummary("隧道配置错误", tone = SettingsTone.DANGER, showDot = true)
        return when (tunnelStatus.phase) {
            CloudflareTunnelPhase.CONNECTED -> {
                val suffix = if (tunnelStatus.targetConnections > 1) {
                    " ${tunnelStatus.activeConnections}/${tunnelStatus.targetConnections}"
                } else ""
                SettingsSummary("${config.port} · 隧道$suffix", tone = SettingsTone.POSITIVE, showDot = true, monospacedDigits = true)
            }
            CloudflareTunnelPhase.CONNECTING -> SettingsSummary("隧道连接中", tone = SettingsTone.WARNING, showDot = true)
            CloudflareTunnelPhase.RECONNECTING -> SettingsSummary("隧道重连中", tone = SettingsTone.WARNING, showDot = true)
            CloudflareTunnelPhase.FAILED -> SettingsSummary("隧道失败", tone = SettingsTone.DANGER, showDot = true)
            CloudflareTunnelPhase.STOPPED -> SettingsSummary("${config.port} · 隧道", monospacedDigits = true)
        }
    }
    return SettingsSummary(
        if (config.allowLan) "${config.port} · 局域网" else "${config.port} · 仅本机",
        monospacedDigits = true,
    )
}

private fun buildTunnelRowSummary(
    enabled: Boolean,
    phase: GatewayPhase,
    tunnelStatus: CloudflareTunnelStatus,
): SettingsSummary {
    if (!enabled) return SettingsSummary("未开启")
    if (phase != GatewayPhase.RUNNING) return SettingsSummary("等待服务")
    if (tunnelStatus.routingError != null) return SettingsSummary("隧道配置错误", tone = SettingsTone.DANGER, showDot = true)
    return when (tunnelStatus.phase) {
        CloudflareTunnelPhase.CONNECTED -> {
            val suffix = if (tunnelStatus.targetConnections > 1) {
                " ${tunnelStatus.activeConnections}/${tunnelStatus.targetConnections}"
            } else ""
            SettingsSummary("已连接$suffix", tone = SettingsTone.POSITIVE, showDot = true, monospacedDigits = true)
        }
        CloudflareTunnelPhase.CONNECTING -> SettingsSummary("连接中", tone = SettingsTone.WARNING, showDot = true)
        CloudflareTunnelPhase.RECONNECTING -> SettingsSummary("重连中", tone = SettingsTone.WARNING, showDot = true)
        CloudflareTunnelPhase.FAILED -> SettingsSummary("连接失败", tone = SettingsTone.DANGER, showDot = true)
        CloudflareTunnelPhase.STOPPED -> SettingsSummary("等待服务")
    }
}

private fun buildBackgroundSummary(
    overlayEnabled: Boolean,
    overlayStyle: OverlayStyle,
    hideFromRecents: Boolean,
    overlayGranted: Boolean,
    batteryExempt: Boolean,
): SettingsSummary {
    if (overlayEnabled && !overlayGranted) {
        return SettingsSummary("悬浮窗未授权", tone = SettingsTone.DANGER, showDot = true)
    }
    val overlayName = if (overlayStyle == OverlayStyle.ORB) "悬浮球" else "隐藏窗"
    return when {
        overlayEnabled && batteryExempt -> SettingsSummary("$overlayName · 电池无限制", tone = SettingsTone.POSITIVE, showDot = true)
        overlayEnabled -> SettingsSummary(overlayName, tone = SettingsTone.POSITIVE, showDot = true)
        batteryExempt -> SettingsSummary("电池无限制", tone = SettingsTone.POSITIVE, showDot = true)
        hideFromRecents -> SettingsSummary("已隐藏任务卡片")
        else -> SettingsSummary("默认")
    }
}

private fun buildSigningRetrySummary(
    support: WebViewSupport?,
    configuredMode: SignerMode,
    autoRetry: Boolean,
    retryCount: Int,
): SettingsSummary {
    if (support == null) return SettingsSummary("检查中")
    if (support.signerIssue != null) return SettingsSummary("签名不可用", tone = SettingsTone.DANGER, showDot = true)
    val effectiveMode = if (support.fullPage) configuredMode else SignerMode.WAA_BRIDGE
    val signerPart = if (effectiveMode == SignerMode.FULL_PAGE) "完整网页" else "WAA"
    val retryPart = if (autoRetry) "重试 $retryCount 次" else "不重试"
    return SettingsSummary("$signerPart · $retryPart", monospacedDigits = true)
}

private fun buildRetainedDataSummary(retained: Boolean, bytes: Long): SettingsSummary {
    val sizeText = usedMegabytes(bytes)
    return if (retained) {
        SettingsSummary(sizeText, monospacedDigits = true)
    } else if (bytes > 0L) {
        SettingsSummary("仅本次 · $sizeText", monospacedDigits = true)
    } else {
        SettingsSummary("仅本次")
    }
}

private fun buildCaptureSummary(enabled: Boolean, bytes: Long): SettingsSummary {
    val sizeText = usedMegabytes(bytes)
    return if (enabled) {
        val text = if (bytes > 0L) "已开启 · $sizeText" else "已开启"
        SettingsSummary(text, tone = SettingsTone.ACCENT, showDot = true, monospacedDigits = true)
    } else if (bytes > 0L) {
        SettingsSummary("已关闭 · $sizeText", monospacedDigits = true)
    } else {
        SettingsSummary("已关闭")
    }
}

@Composable
private fun rememberBatteryOptimizationExempt(): Boolean {
    val context = LocalContext.current
    val owner = LocalLifecycleOwner.current
    val power = remember(context) { context.getSystemService(PowerManager::class.java) }
    var exempt by remember(context) { mutableStateOf(power?.isIgnoringBatteryOptimizations(context.packageName) == true) }
    DisposableEffect(owner, power, context) {
        val observer = LifecycleEventObserver { _, event ->
            if (event == Lifecycle.Event.ON_RESUME) {
                exempt = power?.isIgnoringBatteryOptimizations(context.packageName) == true
            }
        }
        owner.lifecycle.addObserver(observer)
        onDispose { owner.lifecycle.removeObserver(observer) }
    }
    return exempt
}

@Composable
private fun toneColor(tone: SettingsTone): Color = when (tone) {
    SettingsTone.MUTED -> MaterialTheme.colorScheme.onSurfaceVariant
    SettingsTone.POSITIVE -> positive()
    SettingsTone.WARNING -> MaterialTheme.colorScheme.tertiary
    SettingsTone.DANGER -> MaterialTheme.colorScheme.error
    SettingsTone.ACCENT -> MaterialTheme.colorScheme.primary
}

@Composable
private fun SettingsSummaryText(summary: SettingsSummary) {
    val color = toneColor(summary.tone)
    val baseStyle = MaterialTheme.typography.bodyMedium
    val textStyle = if (summary.monospacedDigits) {
        baseStyle.copy(fontFeatureSettings = "tnum")
    } else {
        baseStyle
    }
    Row(
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(5.dp),
    ) {
        if (summary.showDot) {
            Box(Modifier.size(6.dp).background(color, CircleShape))
        }
        Text(
            text = summary.text,
            style = textStyle,
            color = color,
            fontWeight = if (summary.tone == SettingsTone.MUTED) FontWeight.Normal else FontWeight.Medium,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
    }
}

@Composable
private fun SettingsNavigationRow(
    icon: ImageVector,
    title: String,
    summary: SettingsSummary,
    onClick: () -> Unit,
) {
    GatewayNavigationRow(icon, title, summary = { SettingsSummaryText(summary) }, onClick = onClick)
}

@Composable
private fun <T> SettingsMenuRow(
    icon: ImageVector,
    title: String,
    value: T,
    values: List<T>,
    label: (T) -> String,
    onSelect: (T) -> Unit,
) {
    ChoiceSetting(title, value, values, label, icon = icon, change = onSelect)
}

@Composable
private fun SettingsGroupDivider(hasIcon: Boolean = false) {
    HorizontalDivider(
        modifier = Modifier.padding(start = if (hasIcon) 54.dp else 14.dp, end = 14.dp),
        thickness = 0.5.dp,
        color = MaterialTheme.colorScheme.outlineVariant,
    )
}

private fun LazyListScope.settingsGroupSection(title: String, description: String? = null, content: @Composable () -> Unit) {
    item(key = "group-$title") {
        Column(verticalArrangement = Arrangement.spacedBy(6.dp)) {
            SectionTitle(title, Modifier.padding(start = 14.dp))
            GatewayCard(contentPadding = 0.dp, spacing = 0.dp, shape = MaterialTheme.shapes.extraLarge, content = content)
            description?.let { SettingsDescription(it, footer = true) }
        }
    }
}

private fun LazyListScope.settingsSection(title: String, description: String? = null, content: @Composable () -> Unit) {
    item(key = title) {
        Column(verticalArrangement = Arrangement.spacedBy(6.dp)) {
            SectionTitle(title, Modifier.padding(start = 14.dp))
            GatewayCard(contentPadding = 0.dp, shape = MaterialTheme.shapes.extraLarge) {
                Column(Modifier.padding(horizontal = 14.dp, vertical = 5.dp),
                    verticalArrangement = Arrangement.spacedBy(2.dp)) {
                    content()
                }
            }
            description?.let { SettingsDescription(it, footer = true) }
        }
    }
}

@Composable
private fun SettingsDescription(text: String, footer: Boolean = false) {
    Text(
        text,
        if (footer) Modifier.padding(horizontal = 14.dp) else Modifier.padding(bottom = 6.dp),
        style = MaterialTheme.typography.bodySmall.copy(lineHeight = 17.sp, letterSpacing = 0.sp),
        color = MaterialTheme.colorScheme.onSurfaceVariant,
    )
}

@Composable
internal fun ToggleSetting(
    title: String,
    value: Boolean,
    subtitle: String? = null,
    subtitleMonospaced: Boolean = false,
    change: (Boolean) -> Unit,
) {
    Column(Modifier.fillMaxWidth().heightIn(min = 48.dp).padding(vertical = 7.dp),
        verticalArrangement = Arrangement.spacedBy(2.dp, Alignment.CenterVertically)) {
        Row(Modifier.fillMaxWidth(), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(10.dp)) {
            Text(title, Modifier.weight(1f))
            GatewaySwitch(checked = value, label = title, onCheckedChange = change)
        }
        if (subtitle != null) {
            Text(
                subtitle, style = MaterialTheme.typography.bodySmall.copy(letterSpacing = 0.sp),
                fontFamily = if (subtitleMonospaced) FontFamily.Monospace else null,
                autoSize = if (subtitleMonospaced) FitSingleLine(12, 10) else null,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
        }
    }
}

@Composable
internal fun <T> ChoiceSetting(
    title: String, value: T, values: List<T>, label: (T) -> String,
    icon: ImageVector? = null, onInfo: (() -> Unit)? = null, change: (T) -> Unit,
) {
    var expanded by remember { mutableStateOf(false) }
    val colors = MaterialTheme.colorScheme
    val inGroup = icon != null
    Row(
        Modifier.fillMaxWidth().clickable { expanded = true }
            .heightIn(min = if (inGroup) 54.dp else 48.dp)
            .padding(horizontal = if (inGroup) 14.dp else 0.dp, vertical = 6.dp),
        verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(10.dp),
    ) {
        if (icon != null) GatewayRowIcon(icon)
        Row(Modifier.weight(1f), verticalAlignment = Alignment.CenterVertically) {
            Text(title, modifier = Modifier.weight(1f, fill = false), style = MaterialTheme.typography.bodyLarge)
            if (onInfo != null) IconButton(onClick = onInfo, modifier = Modifier.size(34.dp)) {
                Icon(BridgeIcons.InfoCircle, "$title 说明", Modifier.size(17.dp), tint = colors.primary)
            }
        }
        Box {
            Row(
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(4.dp),
            ) {
                Text(label(value), style = MaterialTheme.typography.bodyMedium.copy(fontFeatureSettings = "tnum"),
                    color = colors.primary, fontWeight = FontWeight.Medium, modifier = Modifier.widthIn(max = 172.dp),
                    maxLines = 2, overflow = TextOverflow.Ellipsis)
                Icon(BridgeIcons.Select, null, Modifier.size(15.dp), tint = colors.primary)
            }
            GatewayMenu(expanded, onDismissRequest = { expanded = false }) {
                for (choice in values) {
                    val selected = choice == value
                    DropdownMenuItem(
                        text = {
                            Text(label(choice), color = if (selected) colors.primary else colors.onSurface,
                                fontWeight = if (selected) FontWeight.SemiBold else FontWeight.Normal)
                        },
                        trailingIcon = if (selected) ({ Icon(BridgeIcons.Check, null, Modifier.size(17.dp), tint = colors.primary) }) else null,
                        onClick = { expanded = false; change(choice) },
                    )
                }
            }
        }
    }
}

@Composable
private fun SettingsInfoRow(
    title: String,
    value: String,
    monospaced: Boolean = false,
    icon: ImageVector? = null,
    tone: SettingsTone = SettingsTone.MUTED,
) {
    Box(Modifier.fillMaxWidth().heightIn(min = 48.dp).padding(vertical = 6.dp), contentAlignment = Alignment.Center) {
        SettingValueRow(title) {
            val color = toneColor(tone)
            Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(5.dp)) {
                if (icon != null) Icon(icon, contentDescription = null, modifier = Modifier.size(17.dp), tint = color)
                Text(value, style = MaterialTheme.typography.bodyMedium,
                    fontFamily = if (monospaced) FontFamily.Monospace else null,
                    color = color)
            }
        }
    }
}

@Composable
private fun SettingValueRow(title: String, controls: @Composable () -> Unit) {
    // Measure the value independently of the title so an address or stepper can wrap as a unit.
    Layout(
        modifier = Modifier.fillMaxWidth(),
        content = {
            Text(title, style = MaterialTheme.typography.bodyLarge)
            Box { controls() }
        },
    ) { children, constraints ->
        val loose = constraints.copy(minWidth = 0, minHeight = 0)
        val label = children[0].measure(loose)
        val value = children[1].measure(loose)
        val wrap = label.width + 8.dp.roundToPx() + value.width > constraints.maxWidth
        val height = if (wrap) label.height + value.height else maxOf(label.height, value.height)
        layout(constraints.maxWidth, height) {
            label.placeRelative(0, if (wrap) 0 else (height - label.height) / 2)
            value.placeRelative(constraints.maxWidth - value.width, if (wrap) label.height else (height - value.height) / 2)
        }
    }
}

@Composable
private fun NumberSetting(title: String, value: Int, range: IntRange, unit: String? = null, step: Int = 1, save: (Int) -> Unit) {
    var draft by remember(value) { mutableStateOf(value.toString()) }
    var focused by remember { mutableStateOf(false) }
    val focus = LocalFocusManager.current
    val number = draft.trim().toIntOrNull()
    val valid = number != null && number in range
    val changed = draft != value.toString()
    fun applyDraft() {
        if (changed && valid) save(number)
    }
    Column {
        val fieldStyle = MaterialTheme.typography.bodyLarge.copy(fontFeatureSettings = "tnum")
        val maxDigits = rememberTextMeasurer().measure(range.last.toString(), style = fieldStyle).size.width
        val numericWidth = with(LocalDensity.current) { maxOf(48.dp, maxDigits.toDp() + 8.dp) }
        SettingValueRow(title) {
            Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(6.dp)) {
                GatewayNumber(
                    title, draft, { draft = it.take(8) },
                    modifier = Modifier.width(numericWidth).onFocusChanged {
                        if (focused && !it.isFocused) draft = value.toString()
                        focused = it.isFocused
                    },
                    isError = !valid, onDone = ::applyDraft,
                )
                if (unit != null) Text(unit, color = MaterialTheme.colorScheme.onSurfaceVariant,
                    style = MaterialTheme.typography.bodyMedium)
                if (step == 0) {
                    GatewayAction(onClick = { applyDraft(); focus.clearFocus() }, enabled = changed && valid) { Text("应用") }
                } else {
                    Box(Modifier.width(90.dp), contentAlignment = Alignment.CenterEnd) {
                        if (changed) {
                            GatewayAction(onClick = { applyDraft(); focus.clearFocus() }, enabled = valid) { Text("保存") }
                        } else {
                            Stepper(
                                title, value > range.first, value < range.last,
                                onStep = { direction ->
                                    focus.clearFocus()
                                    save((value + direction * step).coerceIn(range))
                                },
                            )
                        }
                    }
                }
            }
        }
        if (focused || !valid) {
            Text("范围 ${range.first}–${range.last} ${unit.orEmpty()}",
                color = if (valid) MaterialTheme.colorScheme.onSurfaceVariant else MaterialTheme.colorScheme.error,
                style = MaterialTheme.typography.bodySmall)
        }
    }
}

@Composable
private fun Stepper(title: String, canDecrease: Boolean, canIncrease: Boolean, onStep: (Int) -> Unit) {
    val colors = MaterialTheme.colorScheme
    Box(Modifier.fillMaxWidth(), contentAlignment = Alignment.Center) {
        Box(Modifier.fillMaxWidth().height(34.dp).background(colors.surfaceContainerLow, RoundedCornerShape(11.dp)))
        Row(verticalAlignment = Alignment.CenterVertically) {
            IconButton(onClick = { onStep(-1) }, enabled = canDecrease, modifier = Modifier.weight(1f)) {
                Icon(BridgeIcons.Minus, "减少$title", Modifier.size(18.dp))
            }
            Box(Modifier.width(1.dp).height(16.dp).background(strongBorderColor()))
            IconButton(onClick = { onStep(1) }, enabled = canIncrease, modifier = Modifier.weight(1f)) {
                Icon(BridgeIcons.Plus, "增加$title", Modifier.size(19.dp))
            }
        }
    }
}

@Composable
private fun BatteryOptimizationSetting(runtime: BridgeRuntime) {
    val context = LocalContext.current
    val exempt = rememberBatteryOptimizationExempt()
    SettingsInfoRow(
        title = "当前状态",
        value = if (exempt) "已忽略" else "系统默认",
        icon = if (exempt) BridgeIcons.CheckCircle else BridgeIcons.AlertCircle,
        tone = if (exempt) SettingsTone.POSITIVE else SettingsTone.WARNING,
    )
    if (!exempt) {
        SettingsDescription("锁屏后若连接中断，可允许应用忽略电池优化。")
    }
    GatewayAction(
        onClick = {
            val settings = Intent(Settings.ACTION_IGNORE_BATTERY_OPTIMIZATION_SETTINGS)
            runCatching {
                if (exempt) context.startActivity(settings)
                else {
                    val request = Intent(Settings.ACTION_REQUEST_IGNORE_BATTERY_OPTIMIZATIONS, Uri.fromParts("package", context.packageName, null))
                    runCatching { context.startActivity(request) }.getOrElse { context.startActivity(settings) }
                }
            }.onFailure(runtime::report)
        },
        modifier = Modifier.fillMaxWidth(),
    ) { Text("设置电池优化") }
}

@Composable
private fun FloatingOverlaySetting(
    runtime: BridgeRuntime,
    enabled: Boolean,
    style: OverlayStyle,
    onEnabledChange: (Boolean) -> Unit,
    onStyleChange: (OverlayStyle) -> Unit,
) {
    val context = LocalContext.current
    val owner = LocalLifecycleOwner.current
    val granted by runtime.overlayPermissionGranted.collectAsStateWithLifecycle()
    var pendingEnable by rememberSaveable { mutableStateOf(false) }

    fun openOverlayPermission() {
        val packageIntent = Intent(Settings.ACTION_MANAGE_OVERLAY_PERMISSION, Uri.fromParts("package", context.packageName, null))
        val fallbackIntent = Intent(Settings.ACTION_MANAGE_OVERLAY_PERMISSION)
        runCatching {
            runCatching { context.startActivity(packageIntent) }.getOrElse { context.startActivity(fallbackIntent) }
        }.onFailure(runtime::report)
    }

    DisposableEffect(owner, context, runtime) {
        val observer = LifecycleEventObserver { _, event ->
            if (event == Lifecycle.Event.ON_RESUME) {
                runtime.refreshOverlayPermission()
                val allowed = Settings.canDrawOverlays(context)
                if (pendingEnable) {
                    pendingEnable = false
                    if (allowed) onEnabledChange(true)
                }
            }
        }
        owner.lifecycle.addObserver(observer)
        onDispose { owner.lifecycle.removeObserver(observer) }
    }

    ToggleSetting("悬浮窗保活", enabled) { want ->
        if (!want) {
            pendingEnable = false
            onEnabledChange(false)
        } else if (Settings.canDrawOverlays(context)) {
            runtime.refreshOverlayPermission()
            onEnabledChange(true)
        } else {
            pendingEnable = true
            openOverlayPermission()
        }
    }
    FunctionChoices(
        options = OverlayStyle.entries,
        selection = style,
        title = { it.label },
        icon = {
            when (it) {
                OverlayStyle.ORB -> BridgeIcons.Visible
                OverlayStyle.STEALTH_DOT -> BridgeIcons.Hidden
            }
        },
        modifier = Modifier.padding(top = 2.dp, bottom = 6.dp),
        onSelect = onStyleChange,
    )
    if (enabled && !granted) {
        Text(
            "未授予悬浮窗权限，服务运行时无法显示悬浮窗。",
            style = MaterialTheme.typography.bodySmall,
            color = MaterialTheme.colorScheme.error,
        )
        GatewayAction(onClick = { pendingEnable = true; openOverlayPermission() }, modifier = Modifier.fillMaxWidth()) {
            Text("前往授予悬浮窗权限")
        }
    } else {
        val hint = when (style) {
            OverlayStyle.ORB -> "状态悬浮球可拖动，闲置 3 秒后自动贴边半隐藏。"
            OverlayStyle.STEALTH_DOT -> "隐藏窗口位于屏幕右上角，几乎不可见。"
        }
        SettingsDescription(if (enabled) hint else "开启后可降低服务在后台被系统冻结或清理的概率。$hint")
    }
}

private fun retentionHours(hours: Int): String = if (hours % 24 == 0) "${hours / 24} 天" else "$hours 小时"

@Composable
private fun StorageUsageRows(count: Long, bytes: Long, limitMB: Int) {
    DetailValue("已保存", "${number(count)} 条", monospaced = true)
    DetailValue("已占用", "${usedMegabytes(bytes)} / $limitMB MB", monospaced = true)
    StorageUsageBar(bytes = bytes, limitMB = limitMB)
}

@Composable
private fun StorageUsageBar(bytes: Long, limitMB: Int) {
    val limitBytes = (limitMB.coerceAtLeast(1)).toDouble() * 1024.0 * 1024.0
    val rawRatio = if (bytes <= 0L) 0f else (bytes.toDouble() / limitBytes).toFloat()
    val ratio = rawRatio.coerceIn(0f, 1f)
    val fillColor = when {
        rawRatio >= 0.95f -> MaterialTheme.colorScheme.error
        rawRatio >= 0.80f -> MaterialTheme.colorScheme.tertiary
        else -> MaterialTheme.colorScheme.primary
    }
    val shape = RoundedCornerShape(3.dp)
    Box(
        modifier = Modifier
            .fillMaxWidth()
            .height(6.dp)
            .clip(shape)
            .background(progressTrackColor()),
    ) {
        if (ratio > 0f) {
            Box(
                modifier = Modifier
                    .fillMaxWidth(ratio.coerceAtLeast(0.015f))
                    .fillMaxHeight()
                    .clip(shape)
                    .background(fillColor),
            )
        }
    }
}

private fun usedMegabytes(bytes: Long): String {
    if (bytes <= 0L) return "0 MB"
    val mb = maxOf(0.01, bytes.toDouble() / (1024.0 * 1024.0))
    return if (mb < 10.0) {
        String.format(java.util.Locale.ROOT, "%.2f MB", mb)
    } else {
        String.format(java.util.Locale.ROOT, "%.1f MB", mb)
    }
}

private fun GatewayConfig.keyEditProblem(id: String?, name: String, key: String): String? {
    if (name.isBlank()) return "请填写名称"
    if (key.isEmpty()) return "请填写 API Key"
    if (id != null && accessKeys.none { it.id == id }) return "API Key 已变更，请重新打开"
    if (key.length > 512 && accessKeys.none { it.id == id && it.value == key }) return "API Key 不能超过 512 个字符"
    return LocalAccessKey.problem(
        accessKeys.filterNot { it.id == id } + LocalAccessKey(id ?: "new", name, key, true), required = true
    )
}

@Composable
internal fun KeyEditorToolbar(runtime: BridgeRuntime, nav: BridgeNavigation, config: GatewayConfig, id: String?) {
    val toast = LocalToast.current
    val key = LocalApiKey.normalize(nav.keyDraft)
    val name = nav.keyNameDraft.trim()
    val canSave = config.keyEditProblem(id, name, key) == null && !nav.pageBusy
    GatewayAction(onClick = {
        nav.pageBusy = true
        runtime.scope.perform(runtime) {
            try {
                runtime.saveConfig { current ->
                    val keys = current.accessKeys
                    current.withAccessKeys(if (id == null) keys + LocalAccessKey.create(name, key)
                        else keys.map { if (it.id == id) it.copy(name = name, value = key) else it })
                }
                nav.pageBusy = false
                nav.back()
                toast("已保存 API Key")
            } finally { nav.pageBusy = false }
        }
    }, enabled = canSave) { Text("保存") }
}

@Composable
internal fun KeyEditor(runtime: BridgeRuntime, nav: BridgeNavigation, config: GatewayConfig, id: String?) {
    val context = LocalContext.current
    val toast = LocalToast.current
    val normalized = LocalApiKey.normalize(nav.keyDraft)
    val name = nav.keyNameDraft.trim()
    val errorText = config.keyEditProblem(id, name, normalized)
    var deleting by remember { mutableStateOf(false) }
    val remaining = config.accessKeys.filterNot { it.id == id }
    val deleteProblem = LocalAccessKey.problem(remaining, config.allowLan || config.cloudflareTunnelEnabled)
    Column(Modifier.fillMaxSize().imePadding().verticalScroll(rememberScrollState()).padding(16.dp),
        verticalArrangement = Arrangement.spacedBy(10.dp)) {
        GatewayEditor(nav.keyNameDraft, { nav.keyNameDraft = it }, "名称", enabled = !nav.pageBusy)
        GatewayEditor(
            value = nav.keyDraft, onValueChange = { nav.keyDraft = it },
            title = "API Key", minLines = 3, maxLines = 8,
            keyboardOptions = KeyboardOptions(autoCorrectEnabled = false),
            enabled = !nav.pageBusy,
            textStyle = MaterialTheme.typography.bodyMedium.copy(fontFamily = FontFamily.Monospace),
        )
        if (errorText != null) {
            Text(errorText, color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall)
        }
        Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.spacedBy(8.dp)) {
            GatewayAction(onClick = { nav.keyDraft = LocalApiKey.generate() }, enabled = !nav.pageBusy, modifier = Modifier.weight(1f)) {
                Text("生成随机 Key")
            }
            GatewayAction(
                onClick = { copyText(context, "API Key", normalized, sensitive = true); toast("已复制 API Key") },
                enabled = LocalApiKey.valid(normalized), modifier = Modifier.weight(1f),
            ) {
                Icon(BridgeIcons.Copy, null, Modifier.size(16.dp))
                Text("复制", Modifier.padding(start = 6.dp))
            }
        }
        if (id != null) {
            GatewayAction(tone = MaterialTheme.colorScheme.error, modifier = Modifier.fillMaxWidth(),
                enabled = !nav.pageBusy, onClick = { if (deleteProblem == null) deleting = true else toast(deleteProblem) }) {
                Text("删除 API Key")
            }
        }
    }
    if (deleting && id != null) GatewayDialog(
        onDismissRequest = { deleting = false },
        title = { Text("删除 API Key？") },
        text = { Text(if (remaining.isEmpty()) "删除最后一个 API Key 后，本机应用无需 API Key 即可调用。"
            else "使用此 API Key 的客户端将无法继续调用。") },
        dismissButton = { TextButton(onClick = { deleting = false }) { Text("取消") } },
        confirmButton = {
            GatewayAction(tone = MaterialTheme.colorScheme.error, onClick = {
                deleting = false
                nav.pageBusy = true
                runtime.scope.perform(runtime) {
                    try {
                        runtime.saveConfig { current -> current.withAccessKeys(current.accessKeys.filterNot { it.id == id }) }
                        nav.pageBusy = false
                        nav.back()
                        toast("已删除 API Key")
                    } finally { nav.pageBusy = false }
                }
            }) { Text("删除") }
        },
    )
}

private fun maskedTunnelToken(token: String): String {
    val clean = token.trim()
    if (clean.length <= 12) return "••••••••"
    return "${clean.take(6)}••••••${clean.takeLast(4)}"
}

@Composable
internal fun CloudflareTunnelToolbar(runtime: BridgeRuntime, nav: BridgeNavigation) {
    val toast = LocalToast.current
    val draft = nav.tunnelTokenDraft.trim()
    val parsed = remember(draft) {
        if (draft.isEmpty()) null else runCatching { CloudflareTunnelToken.parse(draft) }.getOrNull()
    }
    val canSave = (draft.isEmpty() || parsed != null) && !nav.pageBusy
    GatewayAction(
        onClick = {
            nav.pageBusy = true
            runtime.scope.perform(runtime) {
                try {
                    if (draft.isEmpty()) {
                        runtime.saveConfig { it.copy(cloudflareTunnelEnabled = false, cloudflareTunnelToken = "") }
                        toast("已清除 Tunnel Token")
                    } else {
                        val token = requireNotNull(parsed)
                        runtime.saveConfig {
                            it.copy(cloudflareTunnelToken = token.rawToken)
                        }
                        toast("已保存 Tunnel Token")
                    }
                    nav.tunnelTokenDraft = ""
                    nav.pageBusy = false
                    nav.back()
                } finally {
                    nav.pageBusy = false
                }
            }
        },
        enabled = canSave,
    ) { Text("保存") }
}

@Composable
internal fun CloudflareTunnelEditor(runtime: BridgeRuntime, nav: BridgeNavigation, config: GatewayConfig) {
    val draft = nav.tunnelTokenDraft.trim()
    val parsedResult = remember(draft) {
        if (draft.isEmpty()) null else runCatching { CloudflareTunnelToken.parse(draft) }
    }
    val parsed = parsedResult?.getOrNull()
    val parseError = parsedResult?.exceptionOrNull()?.message

    Column(Modifier.fillMaxSize().imePadding().verticalScroll(rememberScrollState()).padding(16.dp),
        verticalArrangement = Arrangement.spacedBy(10.dp)) {
        GatewayEditor(
            value = nav.tunnelTokenDraft,
            onValueChange = { nav.tunnelTokenDraft = it },
            title = "Tunnel Token 或安装命令", minLines = 8, maxLines = 14,
            keyboardOptions = KeyboardOptions(autoCorrectEnabled = false),
            isError = parseError != null,
            enabled = !nav.pageBusy,
            textStyle = MaterialTheme.typography.bodyMedium.copy(fontFamily = FontFamily.Monospace),
        )
        if (parseError != null) {
            Text(parseError, color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall)
        } else if (parsed != null) {
            Text(
                "已识别隧道 ID：${parsed.tunnelId}",
                color = MaterialTheme.colorScheme.primary,
                style = MaterialTheme.typography.bodySmall,
            )
        }
        Text(
            "支持直接粘贴 Token（eyJ...）或完整 cloudflared 安装命令。请在 Cloudflare 后台将公网域名指向 http://127.0.0.1:${config.port}；使用 v2rayNG / Clash 若连不上，请开启仅用于路由（routeOnly）或跳过探测 h2.cftunnel.com。",
            style = MaterialTheme.typography.bodySmall,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
        )
        if (draft.isNotEmpty()) {
            GatewayAction(
                onClick = { nav.tunnelTokenDraft = "" },
                enabled = !nav.pageBusy,
                tone = MaterialTheme.colorScheme.error,
                modifier = Modifier.fillMaxWidth(),
            ) { Text("清除 Token") }
        }
    }
}
