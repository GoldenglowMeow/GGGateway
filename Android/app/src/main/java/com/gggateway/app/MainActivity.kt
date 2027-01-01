package com.gggateway.app

import android.Manifest
import android.app.Activity
import android.app.ActivityManager
import android.content.ClipData
import android.content.ClipDescription
import android.content.ClipboardManager
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.os.Build
import android.os.Bundle
import android.os.PersistableBundle
import androidx.activity.ComponentActivity
import androidx.activity.compose.BackHandler
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.compose.setContent
import androidx.activity.enableEdgeToEdge
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.isSystemInDarkTheme
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.WindowInsetsSides
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.only
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.selection.selectableGroup
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Scaffold
import androidx.compose.material3.ScaffoldDefaults
import androidx.compose.material3.Snackbar
import androidx.compose.material3.SnackbarHost
import androidx.compose.material3.SnackbarHostState
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.SideEffect
import androidx.compose.runtime.compositionLocalOf
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateListOf
import androidx.compose.runtime.mutableStateMapOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.produceState
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.saveable.rememberSaveableStateHolder
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.alpha
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.Shape
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.platform.LocalUriHandler
import androidx.compose.ui.platform.LocalView
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.clearAndSetSemantics
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.heading
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import androidx.core.view.WindowCompat
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.LifecycleEventObserver
import androidx.lifecycle.ViewModel
import androidx.lifecycle.ViewModelProvider
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import com.gggateway.gateway.Account
import com.gggateway.gateway.AccountTier
import com.gggateway.gateway.Appearance
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.map
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import java.time.Instant
import java.time.LocalDate
import java.time.ZoneId
import java.time.format.DateTimeFormatter
import java.util.Locale
import java.util.UUID

class MainActivity : ComponentActivity() {
    override fun onStart() {
        super.onStart()
        (application as BridgeApplication).startedActivities++
    }

    override fun onStop() {
        (application as BridgeApplication).startedActivities--
        super.onStop()
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        enableEdgeToEdge()
        val bridge = application as BridgeApplication
        val navigation = ViewModelProvider(this)[BridgeNavigationModel::class.java].navigation
        setContent {
            val runtime by produceState<BridgeRuntime?>(null) { value = withContext(Dispatchers.IO) { bridge.runtime } }
            val active = runtime
            if (active == null) {
                val colors = bridgeColors(isSystemInDarkTheme())
                Box(Modifier.fillMaxSize().background(colors.background), contentAlignment = Alignment.Center) {
                    CircularProgressIndicator(Modifier.size(28.dp), color = colors.primary, strokeWidth = 2.5.dp)
                }
            } else {
                LaunchedEffect(active) { syncRecentTask(active) }
                BridgeApp(active, navigation)
            }
        }
    }

    // Keep observing while the activity is stopped: the preference can finish saving
    // just after the user presses Home. Only touch the task hosting this activity.
    private suspend fun syncRecentTask(runtime: BridgeRuntime) {
        val currentTask = taskId
        val manager = getSystemService(ActivityManager::class.java)
        withContext(Dispatchers.IO) {
            var initial = true
            runtime.state.state.map { it.config.hideFromRecents }.distinctUntilChanged().collect { hide ->
                val defaultLaunch = initial && !hide
                initial = false
                try {
                    for (task in manager?.appTasks.orEmpty()) {
                        val info = task.taskInfo ?: continue
                        @Suppress("DEPRECATION")
                        val recentId = if (Build.VERSION.SDK_INT >= 29) info.taskId else info.id
                        if (recentId != currentTask) continue
                        if (!defaultLaunch || info.baseIntent.flags and Intent.FLAG_ACTIVITY_EXCLUDE_FROM_RECENTS != 0) {
                            task.setExcludeFromRecents(hide)
                        }
                        return@collect
                    }
                } catch (error: CancellationException) {
                    throw error
                } catch (_: RuntimeException) {
                    // A task can disappear between listing it and updating its flags.
                }
                if (!defaultLaunch) {
                    runtime.report(IllegalStateException("系统未能更改最近任务中的显示状态。"))
                }
            }
        }
    }
}

internal enum class MainTab(val title: String, val icon: ImageVector) {
    DASHBOARD("概览", BridgeIcons.Overview),
    ACCOUNTS("账号", BridgeIcons.Accounts),
    RECORDS("记录", BridgeIcons.Records),
    SETTINGS("设置", BridgeIcons.Settings),
}

internal fun Account.needsAttention(storageUnavailable: Boolean): Boolean =
    enabled && (!available || storageUnavailable)

internal sealed interface Page {
    val title: String
    data object Models : Page { override val title = "模型目录" }
    data class Model(val id: String) : Page { override val title = "模型详情" }
    data object Add : Page { override val title = "添加账号" }
    data class Login(
        val accountId: String?, val label: String, val confirmedResetRevision: String? = null,
        val requestId: String = UUID.randomUUID().toString(),
    ) : Page { override val title = "网页登录" }
    data class Import(val accountId: String?, val label: String) : Page { override val title = "导入 Cookie" }
    data class Web(val accountId: String, val requestId: String = UUID.randomUUID().toString()) : Page { override val title = "账号网页" }
    data class Invocation(val id: String) : Page { override val title = "调用详情" }
    data class Capture(val id: String) : Page { override val title = "请求与响应" }
    data class Key(val id: String?) : Page { override val title = if (id == null) "添加 API Key" else "编辑 API Key" }
    data object CloudflareTunnel : Page { override val title = "Cloudflare Tunnel" }
    data object SettingsAccess : Page { override val title = "服务与接入" }
    data object SettingsTunnel : Page { override val title = "Cloudflare Tunnel" }
    data object SettingsBackground : Page { override val title = "后台运行" }
    data object SettingsRetryRules : Page { override val title = "处理策略" }
    data object SettingsSigningRetry : Page { override val title = "签名与重试" }
    data object SettingsInvocations : Page { override val title = "调用记录" }
    data object SettingsLogs : Page { override val title = "运行日志" }
    data object SettingsCaptures : Page { override val title = "请求与响应" }
    data object SettingsAbout : Page { override val title = "关于" }
    data object QuotaSettings : Page { override val title = "配额上限" }
    data class QuotaEdit(val upstreamModel: String, val tier: AccountTier) : Page { override val title = "编辑上限" }
}

internal data class CaptureExport(
    val captureId: String,
    val content: String,
    val readClientRequest: Boolean = false,
    val requestLine: String = "",
    val wireIndex: Int? = null,
)

internal class BridgeNavigation {
    private val history = mutableStateListOf<Page>()
    var tab by mutableStateOf(MainTab.DASHBOARD)
    var accountSegment by mutableStateOf(AccountSegment.ACCOUNTS)
    var quotaAccountId by mutableStateOf<String?>(null)
    var quotaRevision by mutableIntStateOf(0)
        private set
    var todayAccount by mutableStateOf<String?>(null)
    var recordSection by mutableStateOf(RecordSection.CALLS)
    var selectedLogLaunchId by mutableStateOf<Long?>(null)
    val historyPages = HistoryPages()
    val recordSearches = mutableStateMapOf<RecordSection, String>()
    val logsQuery: String get() = recordSearches[RecordSection.LOGS].orEmpty()
    var focusRecordSearch = false
    var logsLevel by mutableStateOf<com.gggateway.gateway.LogLevel?>(null)
    var logListRevision by mutableIntStateOf(0)
        private set
    var initialRecordRange by mutableStateOf(HistoryRange.CURRENT_CYCLE)
    var initialRecordModel by mutableStateOf<String?>(null)
    var recordsRevision by mutableIntStateOf(0)
    var sorting by mutableStateOf(false)
    var showEmail by mutableStateOf(false)
    var pageBusy by mutableStateOf(false)
    var keyDraft by mutableStateOf("")
    var keyNameDraft by mutableStateOf("")
    var tunnelTokenDraft by mutableStateOf("")
    var cookieDraft by mutableStateOf("")
    var quotaEditCanSave by mutableStateOf(false)
    var quotaEditSave by mutableStateOf<(() -> Unit)?>(null)
    var captureExport by mutableStateOf<CaptureExport?>(null)
    var pendingRelogin by mutableStateOf<Page.Login?>(null)
        private set
    private var onExit: (Page) -> Unit = {}
    val page: Page? get() = history.lastOrNull()
    fun contains(page: Page) = page in history

    fun open(page: Page) {
        val previous = history.indexOfFirst { it.sameDestination(page) }
        if (previous < 0) history.add(page)
        else while (history.lastIndex > previous) pop()
    }

    fun openLogin(account: Account, confirmReset: Boolean) {
        val route = Page.Login(account.id, account.label, confirmedResetRevision = account.revision.takeIf { confirmReset })
        if (confirmReset) pendingRelogin = route else open(route)
    }

    fun resolveRelogin(confirmed: Boolean) {
        val route = pendingRelogin ?: return
        pendingRelogin = null
        if (confirmed) open(route)
    }

    private fun Page.sameDestination(other: Page): Boolean = when {
        this is Page.Login && other is Page.Login -> accountId == other.accountId && label == other.label
        this is Page.Web && other is Page.Web -> accountId == other.accountId
        else -> this == other
    }

    fun bind(runtime: BridgeRuntime) {
        onExit = { page ->
            when (page) {
                is Page.Login -> runtime.scope.perform(runtime) { runtime.signers.cancelLogin(page.requestId) }
                is Page.Web -> runtime.scope.perform(runtime) { runtime.signers.closePage(page.requestId) }
                else -> Unit
            }
        }
    }
    fun back() {
        if (!pageBusy) pop()
    }
    private fun pop() {
        if (history.isEmpty()) return
        val removed = history.removeAt(history.lastIndex)
        if (removed is Page.Key) {
            keyDraft = ""
            keyNameDraft = ""
        }
        if (removed == Page.CloudflareTunnel) tunnelTokenDraft = ""
        if (removed is Page.Import) cookieDraft = ""
        if (removed is Page.QuotaEdit) {
            quotaEditCanSave = false
            quotaEditSave = null
        }
        if (removed is Page.Capture && captureExport?.captureId == removed.id) captureExport = null
        onExit(removed)
    }
    fun closeAccountWeb() {
        if (page is Page.Web) {
            pageBusy = false
            pop()
        }
    }
    fun close() {
        pendingRelogin = null
        while (history.isNotEmpty()) pop()
    }
    fun accountAdded() {
        pageBusy = false
        back()
        if (page == Page.Add) back()
    }
    fun select(tab: MainTab) {
        if (this.tab != tab) {
            sorting = false
            focusRecordSearch = false
        }
        this.tab = tab
    }
    fun calls(account: String? = null) {
        openFilteredRecords(
            range = HistoryRange.CURRENT_CYCLE,
            account = account,
            model = null,
        )
    }
    fun openFilteredRecords(
        range: HistoryRange = HistoryRange.CURRENT_CYCLE,
        account: String? = null,
        model: String? = null,
    ) {
        recordSearches.remove(RecordSection.CALLS)
        focusRecordSearch = false
        todayAccount = account
        initialRecordRange = range
        initialRecordModel = model
        recordSection = RecordSection.CALLS
        select(MainTab.RECORDS)
        recordsRevision++
    }
    fun openAccounts() {
        accountSegment = AccountSegment.ACCOUNTS
        sorting = false
        select(MainTab.ACCOUNTS)
    }

    fun openQuotas(accountId: String? = null) {
        quotaRevision++
        quotaAccountId = accountId
        accountSegment = AccountSegment.MODELS
        sorting = false
        select(MainTab.ACCOUNTS)
    }
    fun invalidateLogPages() {
        logListRevision++
    }
    fun logs() {
        recordSection = RecordSection.LOGS
        select(MainTab.RECORDS)
    }
}

internal class BridgeNavigationModel : ViewModel() {
    val navigation = BridgeNavigation()
    override fun onCleared() { navigation.close() }
}

internal val LocalToast = compositionLocalOf<(String) -> Unit> { {} }

@OptIn(ExperimentalMaterial3Api::class)
@Composable
internal fun BridgeApp(runtime: BridgeRuntime, nav: BridgeNavigation) {
    val settings by runtime.state.state.collectAsStateWithLifecycle()
    val overviewKey = remember(runtime) { OverviewKeyPreference(runtime.context) }
    // Keep the fallback even when a key is disabled and re-enabled in Settings.
    LaunchedEffect(settings.config.accessKeys) {
        if (!runtime.settingsRecoveryRequired.value) overviewKey.reconcile(settings.config.accessKeys)
    }
    val webView by runtime.signers.webViewSupport.collectAsStateWithLifecycle()
    val unsupportedAccountIds = remember(settings.accounts, webView) {
        if (webView == null) emptySet()
        else settings.accounts.filterNot(runtime.signers::supportsAccount).mapTo(HashSet()) { it.id }
    }
    val catalogAccounts = remember(settings.accounts, unsupportedAccountIds) {
        settings.accounts.filter { it.id !in unsupportedAccountIds }
    }
    val attention = remember(settings.accounts, unsupportedAccountIds) {
        settings.accounts.count { it.needsAttention(it.id in unsupportedAccountIds) }
    }
    val phase by runtime.gateway.phase.collectAsStateWithLifecycle()
    val transition by runtime.transitioning.collectAsStateWithLifecycle()
    val requested by runtime.serviceRequested.collectAsStateWithLifecycle()
    val displayPhase = serviceDisplayPhase(requested, transition, phase)
    val issue by runtime.issue.collectAsStateWithLifecycle()
    val updatePrompt by runtime.updateChecker.activePrompt.collectAsStateWithLifecycle()
    val uriHandler = LocalUriHandler.current
    val scope = rememberCoroutineScope()
    val snackbar = remember { SnackbarHostState() }
    val tabState = rememberSaveableStateHolder()
    LaunchedEffect(nav.page) {
        // Retain parent filters and scroll only while the route is on the stack.
        if (!nav.contains(Page.Models)) tabState.removeState(Page.Models.title)
        if (!nav.contains(Page.QuotaSettings)) tabState.removeState(Page.QuotaSettings.title)
    }
    val toast: (String) -> Unit = remember(scope, snackbar) {
        { message -> scope.launch { snackbar.currentSnackbarData?.dismiss(); snackbar.showSnackbar(message) } }
    }
    LaunchedEffect(runtime) { nav.bind(runtime) }
    LaunchedEffect(requested, settings.config.signerMode, nav.page) {
        if (!requested || settings.config.signerMode != com.gggateway.gateway.SignerMode.FULL_PAGE) nav.closeAccountWeb()
    }
    val lifecycleOwner = LocalLifecycleOwner.current
    DisposableEffect(lifecycleOwner, runtime) {
        val observer = LifecycleEventObserver { _, event ->
            if (event == Lifecycle.Event.ON_RESUME) {
                runtime.refreshOverlayPermission()
                runtime.refreshRetention()
                runtime.updateChecker.check()
            }
        }
        lifecycleOwner.lifecycle.addObserver(observer)
        onDispose { lifecycleOwner.lifecycle.removeObserver(observer) }
    }
    val context = LocalContext.current
    var requestedNotifications by rememberSaveable { mutableStateOf(false) }
    val notifications = rememberLauncherForActivityResult(ActivityResultContracts.RequestPermission()) { runtime.setServiceRequested(true) }
    val startService = {
        if (Build.VERSION.SDK_INT >= 33 && !requestedNotifications &&
            context.checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) != PackageManager.PERMISSION_GRANTED) {
            requestedNotifications = true
            notifications.launch(Manifest.permission.POST_NOTIFICATIONS)
        } else runtime.setServiceRequested(true)
    }
    val toggle = { if (requested) runtime.setServiceRequested(false) else startService() }
    val dark = when (settings.config.appearance) { Appearance.SYSTEM -> isSystemInDarkTheme(); Appearance.LIGHT -> false; Appearance.DARK -> true }
    val colors = remember(dark) { bridgeColors(dark) }
    val showingDashboard = nav.page == null && nav.tab == MainTab.DASHBOARD
    val view = LocalView.current
    SideEffect {
        val window = (context as? Activity)?.window ?: return@SideEffect
        WindowCompat.getInsetsController(window, view).apply {
            isAppearanceLightStatusBars = !dark
            isAppearanceLightNavigationBars = !dark
        }
    }
    val login = nav.page as? Page.Login
    var pendingLoginExit by rememberSaveable { mutableStateOf<String?>(null) }
    val confirmLoginExit = login != null && pendingLoginExit == login.requestId
    fun requestBack(systemBack: Boolean) {
        if (nav.pageBusy || confirmLoginExit) return
        if (login != null && nav.page === login) {
            val browser = runtime.signers.loginPage(login.requestId)
            if (browser != null) {
                // A redirect can set the login cookie before onPageFinished arrives.
                if (!browser.hasLogin.value) browser.updateLoginStatus()
                if (browser.hasLogin.value) {
                    pendingLoginExit = login.requestId
                    return
                }
                if (systemBack && browser.goBack()) return
            }
        }
        if (nav.page != null) nav.back() else nav.sorting = false
    }
    BackHandler(nav.page != null || nav.sorting) { requestBack(systemBack = true) }
    MaterialTheme(colorScheme = colors, shapes = bridgeShapes) {
        CompositionLocalProvider(LocalToast provides toast) {
            Scaffold(
                contentWindowInsets = if (showingDashboard) {
                    ScaffoldDefaults.contentWindowInsets.only(WindowInsetsSides.Horizontal + WindowInsetsSides.Bottom)
                } else ScaffoldDefaults.contentWindowInsets,
                topBar = {
                    if (!showingDashboard) GatewayTopBar(
                        detail = nav.page != null,
                        title = {
                            val page = nav.page
                            val title = when (page) {
                                is Page.Login -> accountPageTitle(page.title, page.label)
                                is Page.Import -> accountPageTitle(page.title, page.label)
                                is Page.Web -> accountPageTitle(page.title, settings.accounts.firstOrNull { it.id == page.accountId }?.label)
                                is Page.Capture -> {
                                    val captures by runtime.captures.summaries.collectAsStateWithLifecycle()
                                    captures.firstOrNull { it.id == page.id }?.model?.takeIf(String::isNotBlank) ?: page.title
                                }
                                null -> if (nav.tab == MainTab.ACCOUNTS) "账号池" else nav.tab.title
                                else -> page.title
                            }
                            Text(
                                title, maxLines = 1, overflow = TextOverflow.Ellipsis,
                                fontSize = if (page == null) 27.sp else 17.sp,
                                fontWeight = if (page == null) FontWeight.Bold else FontWeight.SemiBold,
                            )
                        },
                        navigationIcon = {
                            when (nav.page) {
                                is Page.QuotaEdit -> GatewayAction(onClick = nav::back, enabled = !nav.pageBusy,
                                    tone = MaterialTheme.colorScheme.onSurfaceVariant) { Text("取消") }
                                null -> Unit
                                else -> GatewayBackButton(enabled = !nav.pageBusy) { requestBack(systemBack = false) }
                            }
                        },
                        actions = {
                            when (val page = nav.page) {
                                Page.Models -> CatalogToolbar(catalogAccounts, displayPhase)
                                is Page.Key -> KeyEditorToolbar(runtime, nav, settings.config, page.id)
                                Page.CloudflareTunnel -> CloudflareTunnelToolbar(runtime, nav)
                                is Page.Invocation -> IconButton(onClick = {
                                    copyText(context, "请求 ID", page.id)
                                    toast("已复制请求 ID")
                                }) {
                                    Icon(BridgeIcons.Copy, "复制请求 ID")
                                }
                                is Page.QuotaEdit -> GatewayAction(
                                    onClick = { nav.quotaEditSave?.invoke() },
                                    enabled = nav.quotaEditCanSave && !nav.pageBusy,
                                ) {
                                    Text("保存", fontWeight = FontWeight.SemiBold)
                                }
                                null -> when (nav.tab) {
                                    MainTab.ACCOUNTS -> AccountToolbar(nav, settings.accounts.size)
                                    MainTab.RECORDS -> RecordsToolbar(runtime, nav)
                                    else -> Unit
                                }
                                else -> Unit
                            }
                        },
                    )
                },
                bottomBar = {
                    if (nav.page == null) GatewayTabBar(nav.tab, attention, nav::select)
                },
                snackbarHost = {
                    SnackbarHost(snackbar) { data ->
                        Snackbar(snackbarData = data, shape = MaterialTheme.shapes.medium)
                    }
                },
            ) { padding ->
                GatewayPageBody(padding, showTabs = nav.page == null) {
                    when (val page = nav.page) {
                        Page.Models -> tabState.SaveableStateProvider(Page.Models.title) {
                            ModelDirectory(runtime, nav, catalogAccounts, displayPhase, startService)
                        }
                        is Page.Model -> ModelDetail(catalogAccounts, page.id, settings.regionPause != null)
                        Page.Add -> AddAccountScreen(runtime, nav, settings.accounts.size)
                        is Page.Login -> LoginScreen(runtime, nav, page)
                        is Page.Import -> CookieScreen(runtime, nav, page)
                        is Page.Web -> AccountWebScreen(runtime, nav, page)
                        is Page.Invocation -> InvocationScreen(runtime, nav, page.id)
                        is Page.Capture -> CaptureScreen(runtime, nav, page.id)
                        is Page.Key -> KeyEditor(runtime, nav, settings.config, page.id)
                        Page.CloudflareTunnel -> CloudflareTunnelEditor(runtime, nav, settings.config)
                        Page.SettingsAccess -> SettingsAccessScreen(runtime, nav, settings.config)
                        Page.SettingsTunnel -> SettingsTunnelScreen(runtime, nav, settings.config)
                        Page.SettingsBackground -> SettingsBackgroundScreen(runtime, settings.config)
                        Page.SettingsSigningRetry -> SettingsSigningRetryScreen(runtime, nav, settings.config)
                        Page.SettingsRetryRules -> SettingsRetryRulesScreen(runtime, settings.config)
                        Page.SettingsInvocations -> SettingsInvocationsScreen(runtime, settings.config)
                        Page.SettingsLogs -> SettingsLogsScreen(runtime, nav, settings.config)
                        Page.SettingsCaptures -> SettingsCapturesScreen(runtime, settings.config)
                        Page.SettingsAbout -> SettingsAboutScreen(runtime)
                        Page.QuotaSettings -> tabState.SaveableStateProvider(Page.QuotaSettings.title) {
                            QuotaSettingsScreen(runtime, nav, catalogAccounts)
                        }
                        is Page.QuotaEdit -> QuotaEditScreen(runtime, nav, page)
                        null -> tabState.SaveableStateProvider(nav.tab.name) {
                            when (nav.tab) {
                                MainTab.DASHBOARD -> Dashboard(runtime, nav, displayPhase, settings, overviewKey, unsupportedAccountIds, toggle)
                                MainTab.ACCOUNTS -> AccountsScreen(runtime, nav, phase, settings, unsupportedAccountIds, catalogAccounts)
                                MainTab.RECORDS -> RecordsScreen(runtime, nav)
                                MainTab.SETTINGS -> SettingsScreen(runtime, nav, settings.config)
                            }
                        }
                    }
                }
            }
            issue?.let { message ->
                GatewayDialog(onDismissRequest = { runtime.issue.value = null }, title = { Text("操作失败") }, text = { Text(message) },
                    confirmButton = { GatewayAction(onClick = { runtime.issue.value = null }) { Text("返回") } })
            }
            nav.pendingRelogin?.let { route ->
                GatewayDialog(
                    onDismissRequest = { nav.resolveRelogin(confirmed = false) },
                    title = { Text("重新登录") },
                    text = { Text("重新登录会先清除「${route.label}」当前的网页登录状态。") },
                    dismissButton = { TextButton(onClick = { nav.resolveRelogin(confirmed = false) }) { Text("取消") } },
                    confirmButton = { GatewayAction(onClick = { nav.resolveRelogin(confirmed = true) }) { Text("重新登录") } },
                )
            }
            if (confirmLoginExit && issue == null) {
                val newAccount = login.accountId == null
                GatewayDialog(
                    onDismissRequest = { pendingLoginExit = null },
                    title = { Text(if (newAccount) "新账号尚未保存" else "登录状态尚未保存") },
                    text = { Text(if (newAccount) "直接退出将不会添加刚登录的账号。确定退出吗？" else "直接退出将不会保存本次登录。确定退出吗？") },
                    dismissButton = { TextButton(onClick = { pendingLoginExit = null }) { Text("留在此页") } },
                    confirmButton = {
                        GatewayAction(tone = MaterialTheme.colorScheme.error, onClick = {
                            pendingLoginExit = null
                            if (nav.page === login) nav.back()
                        }) { Text("直接退出") }
                    },
                )
            }
            val prompt = updatePrompt
            if (issue == null && nav.pendingRelogin == null && !confirmLoginExit && prompt != null) {
                GatewayDialog(
                    onDismissRequest = { runtime.updateChecker.ignoreForSession(prompt.version) },
                    title = { Text("发现新版本") },
                    text = { Text("检测到新版本 v${prompt.version}（当前版本 v${prompt.installedVersion}）。") },
                    confirmButton = {
                        val compactPadding = PaddingValues(horizontal = 10.dp, vertical = 8.dp)
                        FlowRow(
                            Modifier.fillMaxWidth(),
                            horizontalArrangement = Arrangement.spacedBy(4.dp, Alignment.End),
                            verticalArrangement = Arrangement.spacedBy(2.dp),
                        ) {
                            TextButton(
                                onClick = { runtime.updateChecker.skip(prompt.version) },
                                contentPadding = compactPadding,
                                colors = ButtonDefaults.textButtonColors(contentColor = MaterialTheme.colorScheme.onSurfaceVariant),
                            ) {
                                Text("跳过此版本", maxLines = 1, softWrap = false)
                            }
                            TextButton(
                                onClick = { runtime.updateChecker.ignoreForSession(prompt.version) },
                                contentPadding = compactPadding,
                            ) {
                                Text("本次忽略", maxLines = 1, softWrap = false)
                            }
                            GatewayAction(
                                onClick = {
                                    runtime.updateChecker.ignoreForSession(prompt.version)
                                    runCatching { uriHandler.openUri(prompt.url) }.onFailure { toast("无法打开下载页") }
                                },
                            ) {
                                Text("前往下载", fontWeight = FontWeight.SemiBold, maxLines = 1, softWrap = false)
                            }
                        }
                    },
                )
            }
        }
    }
}

private fun accountPageTitle(action: String, label: String?): String =
    label?.takeIf(String::isNotBlank)?.let { "$action · $it" } ?: action

@Composable
internal fun SectionTitle(title: String, modifier: Modifier = Modifier) = Text(
    title, style = MaterialTheme.typography.titleSmall, fontWeight = FontWeight.Medium,
    color = MaterialTheme.colorScheme.onSurfaceVariant, modifier = modifier.semantics { heading() },
)

@Composable
internal fun SectionAction(title: String, icon: ImageVector, onClick: () -> Unit) {
    Row(
        Modifier.clip(MaterialTheme.shapes.small).clickable(role = Role.Button, onClick = onClick)
            .heightIn(min = 26.dp).padding(horizontal = 2.dp),
        horizontalArrangement = Arrangement.spacedBy(3.dp), verticalAlignment = Alignment.CenterVertically,
    ) {
        Icon(icon, null, Modifier.size(15.dp), tint = MaterialTheme.colorScheme.primary)
        Text(title, style = MaterialTheme.typography.labelMedium, fontSize = 13.sp,
            color = MaterialTheme.colorScheme.primary, fontWeight = FontWeight.SemiBold)
    }
}

@Composable
internal fun GatewayCard(
    modifier: Modifier = Modifier,
    contentPadding: Dp = 14.dp,
    spacing: Dp = 10.dp,
    shape: Shape = MaterialTheme.shapes.large,
    content: @Composable () -> Unit,
) {
    Surface(modifier.fillMaxWidth(), shape = shape, color = MaterialTheme.colorScheme.surface,
        border = BorderStroke(1.dp, MaterialTheme.colorScheme.outlineVariant)) {
        Column(Modifier.padding(contentPadding), verticalArrangement = Arrangement.spacedBy(spacing)) { content() }
    }
}

@Composable
internal fun <T> FunctionChoices(
    options: List<T>,
    selection: T,
    title: (T) -> String,
    icon: (T) -> ImageVector,
    modifier: Modifier = Modifier,
    horizontal: Boolean = false,
    onSelect: (T) -> Unit,
) {
    val colors = MaterialTheme.colorScheme
    FlowRow(
        modifier.fillMaxWidth().selectableGroup(),
        horizontalArrangement = Arrangement.spacedBy(8.dp),
        verticalArrangement = Arrangement.spacedBy(8.dp),
        maxItemsInEachRow = if (!horizontal && LocalDensity.current.fontScale >= 1.6f) 1 else Int.MAX_VALUE,
    ) {
        for (option in options) {
            val selected = option == selection
            val tone = if (selected) colors.primary else colors.onSurfaceVariant
            Surface(
                selected = selected,
                onClick = { if (!selected) onSelect(option) },
                modifier = Modifier.weight(1f),
                shape = MaterialTheme.shapes.medium,
                color = if (selected) colors.primaryContainer else colors.surfaceContainerLow,
                contentColor = tone,
                border = if (selected) BorderStroke(1.dp, tone.copy(alpha = 0.75f)) else BorderStroke(1.dp, colors.outlineVariant),
            ) {
                val content: @Composable () -> Unit = {
                    Icon(icon(option), contentDescription = null, modifier = Modifier.size(17.dp))
                    Text(title(option), style = MaterialTheme.typography.labelLarge, textAlign = TextAlign.Center,
                        fontWeight = if (selected) FontWeight.SemiBold else FontWeight.Medium)
                }
                if (horizontal) {
                    Row(Modifier.heightIn(min = 42.dp).padding(horizontal = 8.dp, vertical = 6.dp),
                        horizontalArrangement = Arrangement.spacedBy(6.dp, Alignment.CenterHorizontally),
                        verticalAlignment = Alignment.CenterVertically) { content() }
                } else {
                    Box {
                        Column(Modifier.fillMaxWidth().heightIn(min = 58.dp).padding(horizontal = 4.dp, vertical = 6.dp),
                            verticalArrangement = Arrangement.spacedBy(4.dp, Alignment.CenterVertically),
                            horizontalAlignment = Alignment.CenterHorizontally) { content() }
                        if (selected) {
                            Icon(BridgeIcons.CheckCircle, contentDescription = null,
                                modifier = Modifier.align(Alignment.TopEnd).padding(5.dp).size(13.dp))
                        }
                    }
                }
            }
        }
    }
}

@Composable
internal fun Badge(text: String, color: Color = MaterialTheme.colorScheme.primary) {
    Surface(shape = RoundedCornerShape(6.dp), color = color.badgeBackground()) {
        Text(text, Modifier.padding(horizontal = 6.dp, vertical = 3.dp), style = MaterialTheme.typography.labelSmall,
            color = color, fontWeight = FontWeight.SemiBold, maxLines = 1, overflow = TextOverflow.Ellipsis)
    }
}

@Composable
internal fun StatusCodeBadge(
    text: String,
    color: Color = MaterialTheme.colorScheme.primary,
    fixedThreeDigitSize: Boolean = true,
) {
    if (!fixedThreeDigitSize) {
        Badge(text, color)
        return
    }
    val referenceStyle = MaterialTheme.typography.labelSmall.copy(fontFeatureSettings = "tnum")
    val displayStyle = if (text.all { it.code < 128 }) {
        referenceStyle
    } else {
        referenceStyle.copy(
            fontSize = referenceStyle.fontSize * 0.88f,
            letterSpacing = 0.sp,
        )
    }
    Surface(
        shape = RoundedCornerShape(6.dp),
        color = color.badgeBackground(),
        modifier = Modifier.clearAndSetSemantics { contentDescription = text },
    ) {
        Box(Modifier.padding(horizontal = 6.dp, vertical = 3.dp), contentAlignment = Alignment.Center) {
            Text(
                "799",
                modifier = Modifier.alpha(0f),
                style = referenceStyle,
                fontWeight = FontWeight.SemiBold,
                maxLines = 1,
                softWrap = false,
            )
            Box(Modifier.matchParentSize(), contentAlignment = Alignment.Center) {
                Text(
                    text,
                    style = displayStyle,
                    color = color,
                    fontWeight = FontWeight.SemiBold,
                    maxLines = 1,
                    softWrap = false,
                    textAlign = TextAlign.Center,
                )
            }
        }
    }
}

@Composable
internal fun DotStatusText(text: String, color: Color, modifier: Modifier = Modifier) {
    Row(modifier.semantics(mergeDescendants = true) {}, verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(5.dp)) {
        Box(Modifier.size(6.dp).background(color, CircleShape))
        Text(text, style = MaterialTheme.typography.labelSmall, color = color, fontWeight = FontWeight.Medium,
            maxLines = 1, overflow = TextOverflow.Ellipsis)
    }
}

@Composable
internal fun EmptyContent(text: String) = Box(Modifier.fillMaxWidth().padding(vertical = 32.dp), contentAlignment = Alignment.Center) {
    Text(text, color = MaterialTheme.colorScheme.onSurfaceVariant)
}

@Composable
internal fun DetailValue(label: String, value: String, monospaced: Boolean = false) {
    Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.spacedBy(12.dp)) {
        val style = MaterialTheme.typography.bodySmall
        Text(label, Modifier.weight(1f), color = MaterialTheme.colorScheme.onSurfaceVariant, style = style)
        Text(value, Modifier.weight(2f), style = style, textAlign = TextAlign.End,
            fontFamily = if (monospaced) FontFamily.Monospace else null)
    }
}

internal fun maskedApiKey(key: String?): String {
    if (key == null) return "未设置"
    val prefix = if (key.startsWith("gemini-")) "gemini-" else ""
    return prefix + if (key.length - prefix.length > 12) "••••••${key.takeLast(4)}" else "••••••••"
}

internal fun CoroutineScope.perform(runtime: BridgeRuntime, action: suspend () -> Unit) = launch(Dispatchers.Main.immediate) {
    try { action() } catch (error: CancellationException) { throw error } catch (error: Exception) { runtime.report(error) }
}

internal fun copyText(context: Context, label: String, text: String, sensitive: Boolean = false) {
    val data = ClipData.newPlainText(label, text)
    if (sensitive) data.description.extras = PersistableBundle().apply {
        val key = if (Build.VERSION.SDK_INT >= 33) ClipDescription.EXTRA_IS_SENSITIVE else "android.content.extra.IS_SENSITIVE"
        putBoolean(key, true)
    }
    context.getSystemService(ClipboardManager::class.java).setPrimaryClip(data)
}

internal fun Context.installedPackageInfo() = if (Build.VERSION.SDK_INT >= 33) {
    packageManager.getPackageInfo(packageName, PackageManager.PackageInfoFlags.of(0))
} else {
    @Suppress("DEPRECATION")
    packageManager.getPackageInfo(packageName, 0)
}

private val timeFormat = DateTimeFormatter.ofPattern("HH:mm:ss", Locale.ROOT)
private val detailedFormat = DateTimeFormatter.ofPattern("MM-dd HH:mm:ss", Locale.ROOT)
private val fullDateTimeFormat = DateTimeFormatter.ofPattern("yyyy-MM-dd HH:mm:ss", Locale.ROOT)
private val compactDateTimeFormat = DateTimeFormatter.ofPattern("MM-dd HH:mm", Locale.ROOT)
internal fun localTime(millis: Long, date: Boolean = false): String = (if (date) detailedFormat else timeFormat)
    .format(Instant.ofEpochMilli(millis).atZone(ZoneId.systemDefault()))
internal fun fullDateTime(millis: Long): String =
    fullDateTimeFormat.format(Instant.ofEpochMilli(millis).atZone(ZoneId.systemDefault()))
internal fun compactRowTime(millis: Long, today: LocalDate = LocalDate.now()): String {
    val zoned = Instant.ofEpochMilli(millis).atZone(ZoneId.systemDefault())
    return (if (zoned.toLocalDate() == today) timeFormat else compactDateTimeFormat).format(zoned)
}
internal fun localDay(millis: Long): LocalDate =
    Instant.ofEpochMilli(millis).atZone(ZoneId.systemDefault()).toLocalDate()
internal fun dayHeader(day: LocalDate, today: LocalDate = LocalDate.now()): String {
    val shortDate = "${day.monthValue}月${day.dayOfMonth}日"
    return when {
        day == today -> "今天 · $shortDate"
        day == today.minusDays(1) -> "昨天 · $shortDate"
        day.year == today.year -> shortDate
        else -> "${day.year}年$shortDate"
    }
}
internal fun number(value: Number) = java.text.NumberFormat.getIntegerInstance().format(value)
internal fun duration(ms: Long?): String = when {
    ms == null -> "—"
    ms < 1_000 -> "$ms ms"
    else -> String.format(Locale.ROOT, "%.2f s", ms / 1000.0)
}
internal fun memory(bytes: Long) = if (bytes < 1024) "$bytes B" else if (bytes < 1024 * 1024)
    String.format(Locale.ROOT, "%.1f KB", bytes / 1024.0) else String.format(Locale.ROOT, "%.1f MB", bytes / (1024.0 * 1024))
