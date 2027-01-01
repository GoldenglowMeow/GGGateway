package com.gggateway.gateway

import java.time.ZonedDateTime
import java.time.format.DateTimeFormatter
import kotlinx.serialization.Serializable

@Serializable
enum class RetryInterval(val label: String) {
    FIXED("固定间隔"), LINEAR("线性递增"), EXPONENTIAL("指数退避")
}

@Serializable
enum class RetryAction(val label: String, val retry: Boolean, val switch: Boolean) {
    RETRY_SWITCH("重试后切号", true, true), RETRY("仅重试", true, false),
    SWITCH("直接切号", false, true), RETURN("返回错误", false, false)
}

@Serializable
enum class RetryCause(val label: String, val default: RetryAction, val explanation: String) {
    DEMAND("模型高负载", RetryAction.RETRY_SWITCH, "AI Studio 明确提示模型当前需求过高或服务暂时繁忙。"),
    TEMPORARY("临时限流", RetryAction.RETRY_SWITCH, "上游提示每分钟限流，或只提示用量上限和相对重置时间，未明确给出每日额度信息。若上游要求等待超过 60 秒，将跳过同账号重试。"),
    DAILY("每日额度耗尽", RetryAction.SWITCH, "上游明确指出当前账号在这个模型的每日请求次数或 Token 已用完。以实际返回为准。"),
    RATE("其他限流", RetryAction.SWITCH, "上游返回 429，但无法确定是临时限流还是当前模型的每日额度耗尽。"),
    SERVICE("上游服务异常", RetryAction.RETRY_SWITCH, "AI Studio 返回可重试的 5xx 错误，或出现特定的服务路由异常。提示模型繁忙的 503 归入「模型高负载」。服务路由异常不会触发冷却。"),
    TIMEOUT("上游连接超时", RetryAction.RETRY, "连接上游或等待响应时超时，或上游返回 408。上游返回的 HTTP 504 归入上游服务异常。"),
    DISCONNECT("上游连接中断", RetryAction.RETRY, "无法连接上游，或在完整返回前连接中断。已经产生内容后不会重复生成。"),
    SIGNING("签名失败", RetryAction.SWITCH, "发送请求前无法完成签名。"),
    AUTH("认证失败", RetryAction.SWITCH, "上游返回 401 或明确提示没有调用权限。启用刷新会话后，每个账号最多刷新一次。"),
    VERIFY("账号需要验证", RetryAction.SWITCH, "上游明确要求验证账号。完成验证后，请在账号页恢复使用。"),
    OTHER("其他上游错误", RetryAction.RETURN, "上游返回了无法归类的错误，或未返回有效的生成结果。默认直接返回错误，不触发冷却。明确的请求错误不受此项影响。");

    val canRetry: Boolean get() = this != AUTH && this != VERIFY
}

@Serializable
data class RetryPolicy(
    val interval: RetryInterval = RetryInterval.FIXED,
    val switchAccounts: Boolean = true,
    val maxAccounts: Int = 0,
    val maxAttempts: Int = 0,
    val refresh: Boolean = true,
    val dailyCooldown: Boolean = true,
    val rateSeconds: Int = 60,
    val serviceSeconds: Int = 15,
    val rules: Map<RetryCause, RetryAction> = emptyMap(),
) {
    fun action(cause: RetryCause): RetryAction = rules[cause]?.takeIf { cause.canRetry || !it.retry } ?: cause.default
    fun withRule(cause: RetryCause, action: RetryAction): RetryPolicy =
        copy(rules = if (action == cause.default) rules - cause else rules + (cause to action))

    fun normalized() = copy(
        maxAccounts = maxAccounts.takeIf { it in 2..9999 } ?: 0,
        maxAttempts = maxAttempts.coerceIn(0, 9999),
        rateSeconds = rateSeconds.coerceIn(0, 86_400), serviceSeconds = serviceSeconds.coerceIn(0, 86_400),
    )

    fun canAttempt(used: Int) = maxAttempts == 0 || used < maxAttempts
    fun canSwitch(used: Int) = switchAccounts && (maxAccounts == 0 || used < maxAccounts)

    fun waitMs(base: Int, number: Int, retryAfter: Long? = null): Long? {
        if ((retryAfter ?: 0L) > 60L) return null
        val factor = when (interval) {
            RetryInterval.FIXED -> 1
            RetryInterval.LINEAR -> number
            RetryInterval.EXPONENTIAL -> 1 shl (number - 1).coerceIn(0, 9)
        }
        return maxOf((base.toLong() * factor).coerceIn(0, 60_000), (retryAfter ?: 0L).coerceAtLeast(0) * 1000)
    }
}

internal fun retryAfterSeconds(header: String?, now: Long = System.currentTimeMillis()): Long? {
    val value = header?.trim()?.takeIf(String::isNotEmpty) ?: return null
    value.toLongOrNull()?.let { return it.coerceAtLeast(0) }
    return runCatching {
        val time = ZonedDateTime.parse(value, DateTimeFormatter.RFC_1123_DATE_TIME).toInstant().toEpochMilli()
        ((time - now + 999) / 1000).coerceAtLeast(0)
    }.getOrNull()
}

internal fun GatewayFailure.retryCause(model: String, signing: Boolean): RetryCause? = when {
    this is NonRetryableFailure -> null
    this is UnexpectedUpstreamResponse -> RetryCause.OTHER
    this is AuthRequiredFailure -> RetryCause.AUTH
    this is VerificationRequiredFailure -> RetryCause.VERIFY
    this is UpstreamFailure -> when (kind) {
        UpstreamFailureKind.AUTH -> RetryCause.AUTH
        UpstreamFailureKind.VERIFICATION -> RetryCause.VERIFY
        UpstreamFailureKind.HIGH_DEMAND -> RetryCause.DEMAND
        UpstreamFailureKind.ROUTING -> RetryCause.SERVICE
        UpstreamFailureKind.UNMAPPED -> RetryCause.OTHER
        UpstreamFailureKind.REGION, UpstreamFailureKind.INVALID_REQUEST -> null
        UpstreamFailureKind.TEMPORARY_LIMIT -> RetryCause.TEMPORARY
        UpstreamFailureKind.DAILY_LIMIT ->
            if (hitsDailyRequestLimit(model) || hitsDailyTokenLimit(model)) RetryCause.DAILY else RetryCause.RATE
        UpstreamFailureKind.OTHER -> when (status) {
            400, 404, 405, 406, 407, in 410..417, 422, 426, 428, 431, 501, 505, 511 -> null
            408 -> RetryCause.TIMEOUT
            421 -> RetryCause.DISCONNECT
            429 -> RetryCause.RATE
            in 500..599 -> RetryCause.SERVICE
            else -> RetryCause.OTHER
        }
    }
    status == 401 -> RetryCause.AUTH
    status == 504 -> RetryCause.TIMEOUT
    signing -> RetryCause.SIGNING
    status == 502 -> RetryCause.DISCONNECT
    else -> null
}

internal fun RetryPolicy.cooldown(failure: GatewayFailure, cause: RetryCause?, model: String, now: Long = System.currentTimeMillis()): Cooldown? =
    when (cause) {
        RetryCause.DAILY -> if (dailyCooldown) (failure as? UpstreamFailure)?.cooldown(model, now) else null
        RetryCause.RATE -> rateSeconds.takeIf { it > 0 }?.let { Cooldown(now + it * 1000L, "配额或速率受限 (HTTP 429)") }
        RetryCause.SERVICE -> serviceSeconds.takeIf { it > 0 && failure.status in 500..599 }
            ?.let { Cooldown(now + it * 1000L, "上游服务异常 (HTTP ${failure.status})") }
        else -> null
    }
