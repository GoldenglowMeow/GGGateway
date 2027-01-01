package com.gggateway.gateway

import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withContext
import kotlinx.serialization.Serializable
import java.security.MessageDigest
import java.security.SecureRandom
import java.time.Instant
import java.time.ZoneId
import java.time.format.DateTimeFormatter
import java.time.temporal.ChronoUnit
import java.util.Locale
import java.util.UUID
import java.util.concurrent.atomic.AtomicInteger

@Serializable(with = ApiProtocolSerializer::class)
enum class ApiProtocol(val label: String) {
    OPENAI("OpenAI"), GEMINI("Gemini"), RESPONSES("Responses"), INTERACTIONS("Interactions"), DEBUG("Debug");

    internal val stateless: Boolean get() = this == RESPONSES || this == INTERACTIONS

    companion object {
        fun infer(path: String): ApiProtocol = when {
            path == "/v1/responses" || path.startsWith("/v1/responses/") -> RESPONSES
            path == "/v1/interactions" || path == "/v1beta/interactions" ||
                path.startsWith("/v1/interactions/") || path.startsWith("/v1beta/interactions/") -> INTERACTIONS
            path.startsWith("/v1beta/") || path.startsWith("/v1/models/") && ':' in path -> GEMINI
            path.startsWith("/v1/chat/") -> OPENAI
            else -> OPENAI
        }
    }
}

internal object ApiProtocolSerializer : StoredEnumSerializer<ApiProtocol>("ApiProtocol", ApiProtocol.entries, ApiProtocol.DEBUG)

@Serializable(with = AccountTierSerializer::class)
enum class AccountTier(val label: String) {
    UNKNOWN("未知"), FREE("Free"), PRO_TRIAL("ProTrial"), PRO("Pro"), ULTRA_TRIAL("UltraTrial"), ULTRA("Ultra");

    val isTrial: Boolean
        get() = this == PRO_TRIAL || this == ULTRA_TRIAL

    val quotaTier: AccountTier
        get() = when (this) {
            PRO, PRO_TRIAL -> PRO
            ULTRA, ULTRA_TRIAL -> ULTRA
            FREE, UNKNOWN -> FREE
        }

    val headerValue: String?
        get() = when (this) {
            PRO, PRO_TRIAL -> "TIER1"
            ULTRA, ULTRA_TRIAL -> "TIER2"
            FREE, UNKNOWN -> null
        }

    fun mergingHeaderTier(headerTier: AccountTier): AccountTier {
        if (headerTier == UNKNOWN) return this
        if (isTrial && quotaTier == headerTier.quotaTier) return this
        return headerTier
    }

    companion object {
        val quotaTiers: List<AccountTier> = listOf(FREE, PRO, ULTRA)

        fun fromCode(code: Int?, isPaid: Boolean = true) = when (code) {
            0, 3 -> FREE
            1 -> if (isPaid) PRO else PRO_TRIAL
            2 -> if (isPaid) ULTRA else ULTRA_TRIAL
            else -> UNKNOWN
        }

        fun parseBenefitTier(raw: String): AccountTier {
            val root = runCatching { parseJson(raw) }.getOrNull() as? kotlinx.serialization.json.JsonArray ?: return UNKNOWN
            val first = root.firstOrNull()
            if (first == null || first is kotlinx.serialization.json.JsonNull) return FREE
            val paidField = root.getOrNull(2)
            val isPaid = when {
                paidField == null || paidField is kotlinx.serialization.json.JsonNull -> true
                paidField.boolean != null -> paidField.boolean!!
                paidField.integer != null -> paidField.integer != 0
                else -> true
            }
            return fromCode(first.integer, isPaid = isPaid)
        }

        fun fromHeader(header: String?) = when (header?.trim()?.uppercase(Locale.ROOT)) {
            "TIER0" -> FREE
            "TIER1" -> PRO
            "TIER2" -> ULTRA
            else -> UNKNOWN
        }

        fun fromRawOrLegacy(raw: String): AccountTier = when (raw.trim().lowercase(Locale.ROOT)) {
            "free", "plus", "tier0" -> FREE
            "protrial", "pro_trial", "pro-trial" -> PRO_TRIAL
            "pro", "tier1" -> PRO
            "ultratrial", "ultra_trial", "ultra-trial" -> ULTRA_TRIAL
            "ultra", "tier2" -> ULTRA
            else -> UNKNOWN
        }
    }
}

internal object AccountTierSerializer : StoredEnumSerializer<AccountTier>("AccountTier", AccountTier.entries, AccountTier.UNKNOWN) {
    override fun deserialize(decoder: kotlinx.serialization.encoding.Decoder): AccountTier {
        val raw = decoder.decodeString()
        val legacy = AccountTier.fromRawOrLegacy(raw)
        if (legacy != AccountTier.UNKNOWN) return legacy
        return AccountTier.entries.firstOrNull { it.name.equals(raw, ignoreCase = true) } ?: AccountTier.UNKNOWN
    }
}

@Serializable
enum class RoutingStrategy(val label: String) { STICKY("粘性调度"), ROUND_ROBIN("轮询调度") }

@Serializable(with = SignerModeSerializer::class)
enum class SignerMode(val label: String, val summary: String) {
    WAA_BRIDGE("轻量 WAA 桥接", "仅在极简空壳 WebView 中运行官方 WAA 签名脚本，内存占用更低、启动更快。"),
    FULL_PAGE("完整网页兼容", "在后台加载完整 AI Studio 网页并挂钩签名，轻量模式异常时可切换回此模式。"),
}

internal object SignerModeSerializer : StoredEnumSerializer<SignerMode>("SignerMode", SignerMode.entries, SignerMode.WAA_BRIDGE)

@Serializable
enum class Appearance(val label: String) { SYSTEM("跟随系统"), LIGHT("浅色"), DARK("深色") }

@Serializable(with = OverlayStyleSerializer::class)
enum class OverlayStyle(val label: String) {
    ORB("状态悬浮球"),
    STEALTH_DOT("隐藏窗口"),
}

internal object OverlayStyleSerializer : StoredEnumSerializer<OverlayStyle>("OverlayStyle", OverlayStyle.entries, OverlayStyle.ORB)

object LocalApiKey {
    private const val ALPHABET = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
    private val random = SecureRandom()
    fun generate() = "gemini-" + buildString(32) { repeat(32) { append(ALPHABET[random.nextInt(ALPHABET.length)]) } }
    fun normalize(key: String) = key.filterNot(Char::isISOControl).trim()
    fun valid(key: String) = key.isNotEmpty() && key.all { it in '!'..'~' }

    fun matches(expected: String, candidate: String?): Boolean {
        val key = normalize(expected)
        return valid(key) && candidate != null && MessageDigest.isEqual(key.toByteArray(), normalize(candidate).toByteArray())
    }
}

@Serializable
data class LocalAccessKey(val id: String, val name: String, val value: String, val enabled: Boolean, val version: String? = null) {
    override fun toString() = "LocalAccessKey(enabled=$enabled)"

    companion object {
        const val DEFAULT_NAME = "默认 API Key"
        const val LOCAL = "@local"
        const val UNKNOWN = "@unknown"
        const val DELETED = "@deleted"
        fun create(name: String, value: String = LocalApiKey.generate()) = LocalAccessKey(UUID.randomUUID().toString(), name, value, true)

        fun problem(keys: List<LocalAccessKey>, required: Boolean): String? {
            if ((required || keys.isNotEmpty()) && keys.none { it.enabled }) return "请至少保留一个已启用的 API Key"
            val ids = mutableSetOf<String>()
            val names = mutableSetOf<String>()
            val values = mutableSetOf<String>()
            for (key in keys) {
                if (key.id.isBlank() || key.id.startsWith("@") || !ids.add(key.id)) return "API Key 配置无效"
                if (key.name.isBlank() || key.name.trim() != key.name || key.name.any(Char::isISOControl) ||
                    key.name.toByteArray().size > 120 || key.name in setOf("本机免密", "未记录", "已删除的 API Key")
                ) return "请检查 API Key 名称"
                if (!LocalApiKey.valid(key.value)) return "API Key 只能使用英文字母、数字和英文符号"
                if (!names.add(key.name) || !values.add(key.value)) return "API Key 或名称已存在"
            }
            if (names.any { it in values }) return "请勿将 API Key 用作名称"
            return null
        }
    }
}

fun List<LocalAccessKey>.enabledKeyOrFirst(preferredId: String?): LocalAccessKey? =
    firstOrNull { it.enabled && it.id == preferredId } ?: firstOrNull { it.enabled }

fun List<LocalAccessKey>.matchingKey(candidate: String?): LocalAccessKey? {
    if (candidate.isNullOrBlank()) return null
    val bytes = LocalApiKey.normalize(candidate).toByteArray()
    return firstOrNull { it.enabled && LocalApiKey.valid(it.value) && MessageDigest.isEqual(it.value.toByteArray(), bytes) }
}

@Serializable
data class ModelListing(
    val thinking: Boolean = false,
    val search: Boolean = false,
    val combined: Boolean = false,
)

@Serializable
data class GatewayConfig(
    val port: Int = DEFAULT_PORT,
    val ipv6Loopback: Boolean = true,
    val allowLan: Boolean = false,
    val mdnsEnabled: Boolean = false,
    val mdnsDefault: String = LanName.generate(),
    val mdnsName: String? = null,
    val compatibleRoutes: Boolean = true,
    val modelListing: ModelListing = ModelListing(),
    val sseKeepalive: Boolean = true,
    val tunnelPreHeaderKeepalive: Boolean = true,
    val cloudflareTunnelEnabled: Boolean = false,
    val cloudflareTunnelToken: String = "",
    val cloudflareTunnelConnections: Int = 1,
    val apiKey: String = LocalApiKey.generate(),
    val apiKeys: List<LocalAccessKey> = emptyList(),
    val routing: RoutingStrategy = RoutingStrategy.STICKY,
    val autoRetry: Boolean = false,
    val retryCount: Int = 1,
    val retryIntervalMs: Int = 5_000,
    val retryPolicy: RetryPolicy = RetryPolicy(),
    val activeWebViews: Int = 2,
    val signerMode: SignerMode = SignerMode.WAA_BRIDGE,
    val retainInvocations: Boolean = true,
    val invocationDays: Int = 30,
    val invocationLimitMB: Int = 100,
    val retainLogs: Boolean = true,
    val logDays: Int = 30,
    val logLimitMB: Int = 100,
    val saveCaptures: Boolean = false,
    val keepReceiving: Boolean = false,
    val captureHours: Int = 168,
    val captureLimitMB: Int = 200,
    val floatingOverlay: Boolean = false,
    val overlayStyle: OverlayStyle = OverlayStyle.ORB,
    val appearance: Appearance = Appearance.SYSTEM,
    val hideFromRecents: Boolean = false,
) {
    // Older versions only know apiKey. Mirror the first enabled value there on every edit.
    @kotlinx.serialization.Transient
    val accessKeys = apiKeys.ifEmpty {
        val original = LocalApiKey.normalize(apiKey)
        if (original.isEmpty()) emptyList() else listOf(LocalAccessKey("default", LocalAccessKey.DEFAULT_NAME, original, true))
    }

    fun ensureAccessKey(): GatewayConfig = if (accessKeys.isEmpty())
        withAccessKeys(listOf(LocalAccessKey.create(LocalAccessKey.DEFAULT_NAME))) else this

    fun withAccessKeys(keys: List<LocalAccessKey>): GatewayConfig {
        LocalAccessKey.problem(keys, allowLan || cloudflareTunnelEnabled)?.let { throw GatewayFailure(400, it) }
        return copy(apiKeys = keys, apiKey = keys.firstOrNull { it.enabled }?.value.orEmpty())
    }

    companion object {
        const val DEFAULT_PORT = 18080
        val PORT_RANGE = 1025..65_535
    }

    fun normalized(): GatewayConfig {
        if (apiKeys.isNotEmpty()) {
            require(LocalAccessKey.problem(apiKeys, required = true) == null) { "API Key 配置无效" }
        }
        val normalizedKey = apiKeys.firstOrNull { it.enabled }?.value ?: LocalApiKey.normalize(apiKey)
        val requiresKey = allowLan || cloudflareTunnelEnabled
        val key = when {
            normalizedKey.isEmpty() && !requiresKey -> ""
            LocalApiKey.valid(normalizedKey) -> normalizedKey
            else -> LocalApiKey.generate()
        }
        val rawTunnel = cloudflareTunnelToken.trim()
        val cleanedTunnel = if (rawTunnel.isEmpty()) "" else (CloudflareTunnelToken.extractRawToken(rawTunnel) ?: rawTunnel)
        val validTunnel = cleanedTunnel.isNotEmpty() && runCatching { CloudflareTunnelToken.parse(cleanedTunnel) }.isSuccess
        return copy(port = port.takeIf { it in PORT_RANGE } ?: DEFAULT_PORT, apiKey = key,
            mdnsDefault = LanName.normalize(mdnsDefault) ?: LanName.generate(),
            mdnsName = mdnsName?.let(LanName::normalize),
            cloudflareTunnelEnabled = cloudflareTunnelEnabled && validTunnel && LocalApiKey.valid(key),
            cloudflareTunnelToken = cleanedTunnel,
            cloudflareTunnelConnections = cloudflareTunnelConnections.coerceIn(1, 4),
            retryPolicy = retryPolicy.normalized(),
            retryCount = retryCount.coerceIn(1, 10), retryIntervalMs = retryIntervalMs.coerceIn(0, 60_000),
            activeWebViews = activeWebViews.coerceIn(1, 4), invocationDays = invocationDays.coerceIn(1, 365),
            invocationLimitMB = invocationLimitMB.coerceIn(1, 1024),
            logDays = logDays.coerceIn(1, 365), logLimitMB = logLimitMB.coerceIn(1, 1024),
            captureHours = captureHours.coerceIn(1, 24 * 365), captureLimitMB = captureLimitMB.coerceIn(1, 1024))
    }

    val lanHostLabel: String get() = mdnsName ?: mdnsDefault
    val baseUrl: String get() = "http://127.0.0.1:$port"
}

@Serializable
data class Cooldown(val until: Long = 0, val reason: String = "") {
    val daily: Boolean get() = "日请求" in reason || reason.contains("日 token", ignoreCase = true)
}

@Serializable
enum class AccountCookieSource { PROFILE, JAR, DEFAULT_WEBVIEW }

@Serializable
data class Account(
    val id: String = UUID.randomUUID().toString(),
    val label: String = "账号",
    val profileId: String = id,
    val enabled: Boolean = true,
    val signedIn: Boolean = false,
    val email: String = "",
    val authUser: Int = 0,
    val tier: AccountTier = AccountTier.UNKNOWN,
    val revision: String = UUID.randomUUID().toString(),
    val verification: String? = null,
    val loginRequired: Boolean = false,
    val successes: Int = 0,
    val failures: Int = 0,
    val cooldowns: Map<String, Cooldown> = emptyMap(),
    val cooldownClearedAt: Long = 0L,
    val models: List<CatalogModel>? = null,
    val cookieSource: AccountCookieSource = AccountCookieSource.PROFILE,
    val storedCookies: List<CookieSeed> = emptyList(),
) {
    val profileName: String get() = "acct_$profileId"
    val available: Boolean get() = enabled && signedIn && !loginRequired && verification == null
    val maskedEmail: String get() = email.map { if (it == '@' || it == '.') it else '*' }.joinToString("")

    fun cooldown(model: String, now: Long = System.currentTimeMillis()): Cooldown? =
        listOfNotNull(cooldowns[""], cooldowns[model]).filter { it.until > now }.maxByOrNull { it.until }

    fun replaceLogin(signedIn: Boolean, email: String = "", authUser: Int = this.authUser): Account = copy(
        signedIn = signedIn, email = email, authUser = authUser, revision = UUID.randomUUID().toString(),
        tier = AccountTier.UNKNOWN, verification = null, loginRequired = false, cooldowns = emptyMap(),
        cooldownClearedAt = System.currentTimeMillis(), models = null,
        storedCookies = emptyList(),
    )
}

@Serializable
data class GatewayPreferences(
    val config: GatewayConfig = GatewayConfig(),
    val accounts: List<Account> = emptyList(),
    val pendingProfileDeletes: Set<String> = emptySet(),
    val regionPause: String? = null,
)

class GatewayState(initial: GatewayPreferences, private val persist: suspend (GatewayPreferences) -> Unit) {
    private val storageLock = Mutex()
    private val cursor = AtomicInteger()
    private val updates = MutableStateFlow(initial)
    val state = updates.asStateFlow()
    val snapshot: GatewayPreferences get() = updates.value

    suspend fun update(persist: Boolean = true, change: (GatewayPreferences) -> GatewayPreferences) = storageLock.withLock {
        val previous = snapshot
        var next = change(previous)
        if (previous.config.accessKeys != next.config.accessKeys && next.config.apiKeys.isNotEmpty()) {
            val existing = previous.config.accessKeys.associateBy { it.id }
            val keys = next.config.apiKeys.map { key ->
                val old = existing[key.id]
                when {
                    old == null -> key
                    old.value != key.value -> key.copy(version = UUID.randomUUID().toString())
                    else -> key.copy(version = old.version)
                }
            }
            next = next.copy(config = next.config.copy(apiKeys = keys))
        }
        if (previous.config.retryPolicy.dailyCooldown && !next.config.retryPolicy.dailyCooldown) {
            val cleared = System.currentTimeMillis()
            next = next.copy(accounts = next.accounts.map { account ->
                account.copy(cooldowns = account.cooldowns.filterValues { !it.daily }, cooldownClearedAt = cleared)
            })
        }
        if (next != previous) withContext(NonCancellable) {
            if (persist) this@GatewayState.persist(next)
            updates.value = next
        }
    }

    suspend fun reloadFromStorage(load: suspend () -> GatewayPreferences) = storageLock.withLock {
        withContext(NonCancellable) {
            updates.value = load()
            cursor.set(0)
        }
    }

    fun account(id: String) = snapshot.accounts.firstOrNull { it.id == id }
    fun matches(account: Account): Boolean = account(account.id)?.revision == account.revision

    suspend fun updateAccount(id: String, revision: String? = null, persist: Boolean = true, change: (Account) -> Account) =
        update(persist = persist) { current ->
            current.copy(accounts = current.accounts.map {
                if (it.id == id && (revision == null || it.revision == revision)) change(it) else it
            })
        }

    suspend fun pruneExpiredCooldowns(now: Long = System.currentTimeMillis()) = update { current ->
        current.copy(accounts = current.accounts.map { account ->
            if (account.cooldowns.values.none { it.until <= now }) account
            else account.copy(cooldowns = account.cooldowns.filterValues { it.until > now })
        })
    }

    suspend fun reorder(accountId: String, destination: Int) {
        update { current ->
            val source = current.accounts.indexOfFirst { it.id == accountId }
            if (source < 0 || destination !in current.accounts.indices || source == destination) return@update current
            current.copy(accounts = current.accounts.toMutableList().apply { add(destination, removeAt(source)) })
        }
        cursor.set(0)
    }

    fun candidates(
        catalog: Catalog, model: String, now: Long = System.currentTimeMillis(),
        thinking: String? = null, excluding: (String) -> Boolean = { false },
    ): List<Account> {
        val current = snapshot
        val entry = catalog.requestEntry(model) ?: return emptyList()
        val allowed = current.accounts.filter {
            it.available && !excluding(it.id) && it.cooldown(model, now) == null && entry.acceptsRequest(it, catalog.usesDefaults, thinking)
        }
        val (listed, rest) = allowed.partition { it.id in entry.accountIds }
        val (unknown, unlisted) = rest.partition { it.models.isNullOrEmpty() }
        val groups = listOf(listed, unknown, unlisted).filter { it.isNotEmpty() }
        val preferred = groups.firstOrNull() ?: return emptyList()
        if (preferred.size == 1 || current.config.routing == RoutingStrategy.STICKY) return groups.flatten()
        val index = Math.floorMod(cursor.getAndIncrement(), preferred.size)
        return preferred.drop(index) + preferred.take(index) + groups.drop(1).flatten()
    }
}

// Allow a missing built-in even after a partial refresh, but never override a known tier restriction.
internal fun CatalogEntry?.acceptsRequest(account: Account, usesDefaults: Boolean, thinking: String? = null): Boolean {
    this ?: return false
    val own = account.models?.firstOrNull { it.name == model.name }
    if (own != null) return own.availableTo(account.tier) && (thinking == null || own.supportsThinkingVariant(thinking))
    if (Catalog.isKnownBuiltInModel(model.name)) {
        return model.availableTo(account.tier) && Catalog.builtInTierAllows(model.name, account.tier) &&
            (thinking == null || Catalog.supportsThinkingVariant(model.name, thinking))
    }
    return if (account.models.isNullOrEmpty()) model.availableTo(account.tier) else accepts(account, usesDefaults)
}

internal fun CatalogEntry?.accepts(account: Account, usesDefaults: Boolean): Boolean {
    this ?: return true
    val directory = account.models?.filterNot { Catalog.isExcludedAlias(it.name) }
    if (!directory.isNullOrEmpty()) return directory.any { it.name == model.name && it.availableTo(account.tier) }
    return (directory == null || usesDefaults) && model.availableTo(account.tier)
}

object QuotaDay {
    private val zone = ZoneId.of("America/Los_Angeles")
    private val clock = DateTimeFormatter.ofPattern("HH:mm", Locale.ROOT)

    fun key(at: Instant = Instant.now()) = at.atZone(zone).toLocalDate().toString()
    fun previousKey(at: Instant = Instant.now()) = at.atZone(zone).toLocalDate().minusDays(1).toString()
    fun start(at: Instant = Instant.now()): Instant = at.atZone(zone).toLocalDate().atStartOfDay(zone).toInstant()
    fun previousStart(at: Instant = Instant.now()): Instant = at.atZone(zone).toLocalDate().minusDays(1).atStartOfDay(zone).toInstant()
    fun next(at: Instant = Instant.now()): Instant = at.atZone(zone).toLocalDate().plusDays(1).atStartOfDay(zone).toInstant()
    internal fun retentionStart(at: Instant, days: Int): Instant =
        at.atZone(zone).toLocalDate().minusDays(days.coerceAtLeast(1).toLong() - 1).atStartOfDay(zone).toInstant()

    fun monthDayHourMinute(at: Instant, localZone: ZoneId = ZoneId.systemDefault()): String {
        val zdt = at.atZone(localZone)
        return "${zdt.monthValue}/${zdt.dayOfMonth} ${clock.format(zdt)}"
    }

    fun cycleRangeText(previous: Boolean, at: Instant = Instant.now(), localZone: ZoneId = ZoneId.systemDefault()): String {
        val windowStart = if (previous) previousStart(at) else start(at)
        val windowEnd = if (previous) start(at) else next(at)
        val startText = monthDayHourMinute(windowStart, localZone)
        val endText = monthDayHourMinute(windowEnd, localZone)
        if (previous) return "$startText – $endText · 已结束"
        val remainingSeconds = ChronoUnit.SECONDS.between(at, windowEnd).coerceAtLeast(0L)
        val hours = remainingSeconds / 3_600
        val minutes = (remainingSeconds % 3_600) / 60
        val resetLabel = if (hours > 0) "$hours 小时 $minutes 分后重置" else "$minutes 分后重置"
        return "$startText – $endText · $resetLabel"
    }

    fun localRefresh(at: Instant = Instant.now(), localZone: ZoneId = ZoneId.systemDefault()): String {
        val reset = next(at).atZone(localZone)
        val day = when (ChronoUnit.DAYS.between(at.atZone(localZone).toLocalDate(), reset.toLocalDate())) {
            0L -> "今日"
            1L -> "明日"
            else -> "后日"
        }
        return "$day ${clock.format(reset)}"
    }
}
