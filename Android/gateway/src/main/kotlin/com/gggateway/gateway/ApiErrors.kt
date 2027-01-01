package com.gggateway.gateway

import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonNull
import okhttp3.internal.http2.StreamResetException
import java.io.EOFException
import java.io.InterruptedIOException
import java.net.ConnectException
import java.net.SocketException
import java.net.SocketTimeoutException
import java.net.UnknownHostException
import java.util.Locale
import javax.net.ssl.SSLException

open class GatewayFailure(val status: Int, message: String, val rpcStatus: String? = null, retryAfter: Long? = null) : Exception(message) {
    var retryAfter: Long? = retryAfter
        internal set
}

internal fun accountCooldownFailure(retryAfterSeconds: Long): GatewayFailure {
    val seconds = retryAfterSeconds.coerceAtLeast(1)
    val duration = when {
        seconds < 60 -> "$seconds 秒"
        seconds < 3_600 -> {
            val rest = seconds % 60
            "${seconds / 60} 分钟" + if (rest == 0L) "" else " $rest 秒"
        }
        else -> {
            // Round up the displayed minutes only. Retry-After stays in seconds.
            val minutes = (seconds - 1) / 60 + 1
            val rest = minutes % 60
            "${minutes / 60} 小时" + if (rest == 0L) "" else " $rest 分钟"
        }
    }
    return GatewayFailure(429, "所有可用账号都在冷却中，请在 ${duration}后重试，或在「账号」页清除冷却。", retryAfter = seconds)
}

class RegionPaused(message: String) : GatewayFailure(403, message, "PERMISSION_DENIED")

class VerificationRequiredFailure(message: String) : GatewayFailure(403, message, "PERMISSION_DENIED")

class AuthRequiredFailure(message: String) : GatewayFailure(401, message, "UNAUTHENTICATED")

class NonRetryableFailure(status: Int, message: String) : GatewayFailure(status, message)

internal class UnexpectedUpstreamResponse(message: String) : GatewayFailure(502, message)

internal enum class UpstreamFailureKind {
    AUTH, VERIFICATION, REGION, HIGH_DEMAND, ROUTING, TEMPORARY_LIMIT, DAILY_LIMIT, INVALID_REQUEST, UNMAPPED, OTHER
}

internal class UpstreamFailure(status: Int, body: String, retryAfter: Long? = null, val rpcCode: Int? = null) : GatewayFailure(
    if (status == 499 || status in 300..399) 502 else status,
    when {
        status in 300..399 -> "上游返回了不支持的重定向"
        status == 499 && body.isNotBlank() -> "上游 HTTP 499 · " + message(body, status)
        else -> message(body, status)
    },
    rpcName(body), retryAfter,
) {
    private val metadata = parse(body)
    private val details = metadata.second?.get(2)?.items ?: metadata.first?.get("details").items
    private val normalized = message.orEmpty().trim().replace(Regex("\\s+"), " ").lowercase(Locale.ROOT)
    private val sentence = normalized.trimEnd('.')
    private val quotas = if (status == 429) parseQuotas() else emptyList()

    val kind = when {
        status == 499 || status in 300..399 || (rpcCode != null && rpcCode !in 1..16) -> UpstreamFailureKind.UNMAPPED
        status in setOf(400, 403) && sentence in setOf("region not supported", "user location is not supported for the api use") -> UpstreamFailureKind.REGION
        status == 403 && normalized.startsWith("your account must be verified before it can continue using the gemini api") -> UpstreamFailureKind.VERIFICATION
        status == 401 && "unauthorized_client" in normalized -> UpstreamFailureKind.INVALID_REQUEST
        status == 401 || status == 403 && sentence == "the caller does not have permission" -> UpstreamFailureKind.AUTH
        status == 503 && normalized.startsWith("this model is currently experiencing high demand") -> UpstreamFailureKind.HIGH_DEMAND
        status == 404 && normalized.startsWith("ambiguous request for service") -> UpstreamFailureKind.ROUTING
        quotas.isNotEmpty() -> UpstreamFailureKind.DAILY_LIMIT
        status == 429 && (listOf("per minute", "reached your usage limit for this model", "resets in ").any { it in normalized } ||
            hasRateLimitDetail()) -> UpstreamFailureKind.TEMPORARY_LIMIT
        else -> UpstreamFailureKind.OTHER
    }

    private fun matchingQuotas(model: String): List<Quota> {
        val canonical = Catalog.canonicalUpstreamModel(model)
        return quotas.filter { !it.model.isNullOrBlank() && Catalog.canonicalUpstreamModel(it.model) == canonical }
    }

    fun hitsDailyRequestLimit(model: String): Boolean =
        matchingQuotas(model).any { "日请求" in it.reason }

    fun hitsDailyTokenLimit(model: String): Boolean =
        matchingQuotas(model).any { "日 token" in it.reason.lowercase(Locale.ROOT) }

    fun cooldown(model: String, now: Long = System.currentTimeMillis()): Cooldown? = when {
        status == 429 && kind != UpstreamFailureKind.TEMPORARY_LIMIT -> {
            val matching = matchingQuotas(model)
            if (matching.isNotEmpty()) {
                val combinedReason = matching.map { it.reason }.distinct().joinToString(" · ")
                val validResets = matching.filter { it.until in (now + 1)..(now + 172_800_000) }
                val until = if (validResets.isNotEmpty()) validResets.maxOf { it.until } else now + 60_000
                Cooldown(until, combinedReason)
            } else {
                Cooldown(now + 60_000, "配额或速率受限 (HTTP 429)")
            }
        }
        status in 500..599 && retryCause(model, signing = false) == RetryCause.SERVICE -> Cooldown(now + 15_000, "上游服务异常 (HTTP $status)")
        else -> null
    }

    private data class Quota(val model: String?, val until: Long, val reason: String)

    private fun hasRateLimitDetail(): Boolean {
        val geminiDetailType = "type.googleapis.com/google.internal.alkali.applications.makersuite.v1.GeminiApiErrorDetails"
        for (detail in details) {
            if (detail[1][0].text == "RATE_LIMIT_EXCEEDED" || detail["reason"].text == "RATE_LIMIT_EXCEEDED") return true
            if (detail[0].text == geminiDetailType) {
                val slots = detail[1].items
                for (idx in listOf(28, 29)) {
                    val arr = slots.getOrNull(idx)?.get(0)?.items.orEmpty()
                    if (arr.any { v ->
                            v[4].text?.lowercase(Locale.ROOT)?.contains("perminute") == true ||
                                v[1].text?.lowercase(Locale.ROOT)?.contains("per minute") == true
                        }) return true
                }
            }
        }
        return false
    }

    private fun parseQuotas(): List<Quota> {
        val detailType = "type.googleapis.com/google.internal.alkali.applications.makersuite.v1.GeminiApiErrorDetails"
        fun violationTitle(violation: JsonElement): String? {
            val quotaId = violation[4].text?.trim().orEmpty()
            if (quotaId.isNotEmpty()) {
                when (quotaId) {
                    "GenerateRequestsPerProjectPerUserPerModelPerDay" -> return "日请求额度已用尽"
                    "GenerateContentTokensPerProjectPerUserPerModelPerDay" -> return "日 token 额度已用尽"
                }
                val lowerId = quotaId.lowercase(Locale.ROOT)
                if ("perday" !in lowerId) return null
                return when {
                    "token" in lowerId -> "日 token 额度已用尽"
                    "request" in lowerId -> "日请求额度已用尽"
                    else -> null
                }
            }
            val desc = violation[1].text.orEmpty().lowercase(Locale.ROOT)
            if ("per day" !in desc || "per minute" in desc) return null
            val metric = violation[3].text.orEmpty().lowercase(Locale.ROOT)
            return when {
                "generate_content_tokens_per_model_per_user" in metric -> "日 token 额度已用尽"
                "generate_requests_per_model_per_user" in metric -> "日请求额度已用尽"
                else -> null
            }
        }

        return buildList {
            for (detail in details) {
                if (detail[0].text != detailType) continue
                val slots = detail[1].items
                // A response can contain violations for several models in separate groups.
                val groups = slots.indices.filter { idx -> slots[idx][0].items.any { violationTitle(it) != null } }
                for (idx in groups) {
                    val violations = slots[idx][0].items
                    val rawSeconds = slots.getOrNull(idx + 4)?.get(0).long
                        ?: if (groups.size == 1) ((idx + 1) until slots.size).firstNotNullOfOrNull { i ->
                            slots[i][0].long?.takeIf { it > 1_700_000_000L }
                        } else null
                    val seconds = rawSeconds?.takeIf { it in 0..Long.MAX_VALUE / 1000 } ?: 0L
                    for (violation in violations) {
                        val title = violationTitle(violation) ?: continue
                        val model = violation[5].items.firstOrNull { it[0].text == "model" }?.get(1).text
                        val limit = violation[6].long
                        add(Quota(model, seconds * 1000, if (limit == null) title else "$title（$limit）"))
                    }
                }
            }
        }
    }

    companion object {
        private fun parse(raw: String): Pair<JsonElement?, JsonElement?> {
            val body = raw.trim().removePrefix(")]}'").trimStart().let { if (it.startsWith("[,")) "[null," + it.drop(2) else it }
            val json = runCatching { parseJson(body) }.getOrNull()
            val rpc = json?.takeIf { it[0].integer != null && it[1].text != null }
                ?: json.items.firstOrNull { it[0].integer != null && it[1].text != null }
            return json["error"] to rpc
        }

        private fun message(raw: String, status: Int): String {
            val (error, rpc) = parse(raw)
            return (error["message"].text ?: rpc[1].text)?.takeIf(String::isNotBlank) ?: raw.trim().ifEmpty { "Upstream HTTP $status" }
        }

        internal fun httpStatusForRpcCode(code: Int): Int = when (code) {
            1 -> 503 // CANCELLED (upstream cancelled, distinct from local client 499)
            2 -> 500 // UNKNOWN
            3 -> 400 // INVALID_ARGUMENT
            4 -> 504 // DEADLINE_EXCEEDED
            5 -> 404 // NOT_FOUND
            6 -> 409 // ALREADY_EXISTS
            7 -> 403 // PERMISSION_DENIED
            8 -> 429 // RESOURCE_EXHAUSTED
            9 -> 400 // FAILED_PRECONDITION
            10 -> 409 // ABORTED
            11 -> 400 // OUT_OF_RANGE
            12 -> 501 // UNIMPLEMENTED
            13 -> 500 // INTERNAL
            14 -> 503 // UNAVAILABLE
            15 -> 500 // DATA_LOSS
            16 -> 401 // UNAUTHENTICATED
            else -> 502
        }

        internal fun fromRpcStatus(code: Int, rawStatusJson: String, retryAfter: Long? = null): UpstreamFailure =
            UpstreamFailure(httpStatusForRpcCode(code), rawStatusJson, retryAfter, code)

        private fun rpcName(raw: String): String? {
            val (error, rpc) = parse(raw)
            return error["status"].text ?: when (rpc[0].integer) {
                1 -> "CANCELLED"
                2 -> "UNKNOWN"
                3 -> "INVALID_ARGUMENT"
                4 -> "DEADLINE_EXCEEDED"
                5 -> "NOT_FOUND"
                6 -> "ALREADY_EXISTS"
                7 -> "PERMISSION_DENIED"
                8 -> "RESOURCE_EXHAUSTED"
                9 -> "FAILED_PRECONDITION"
                10 -> "ABORTED"
                11 -> "OUT_OF_RANGE"
                12 -> "UNIMPLEMENTED"
                13 -> "INTERNAL"
                14 -> "UNAVAILABLE"
                15 -> "DATA_LOSS"
                16 -> "UNAUTHENTICATED"
                else -> null
            }
        }
    }
}

internal fun classifyUpstreamTransportFailure(error: Throwable, hadOutput: Boolean = false): GatewayFailure {
    val chain = generateSequence(error) { it.cause }.take(8).toList()
    val detail = (error.message?.takeIf(String::isNotBlank)
        ?: chain.firstNotNullOfOrNull { it.message?.takeIf(String::isNotBlank) }
        ?: error.javaClass.simpleName).trim()
    val lower = detail.lowercase(Locale.ROOT)
    val fakeIpRegex = Regex("""\b198\.1[89]\.\d{1,3}\.\d{1,3}\b""")

    if (chain.any { it is SocketTimeoutException } ||
        (chain.any { it is InterruptedIOException } && ("timeout" in lower || "timed out" in lower))
    ) {
        return GatewayFailure(504, "上游连接或等待响应超时（$detail）")
    }

    val streamReset = chain.filterIsInstance<StreamResetException>().firstOrNull()
    if (streamReset != null) {
        val raw = streamReset.message?.takeIf(String::isNotBlank) ?: "stream was reset: ${streamReset.errorCode}"
        val message = when {
            hadOutput -> "Google 上游在生成中途重置了响应流（$raw）"
            streamReset.errorCode.name == "CANCEL" -> "Google 上游主动取消了本次请求（$raw）"
            else -> "Google 上游重置了 HTTP/2 连接流（$raw）"
        }
        return GatewayFailure(502, message)
    }

    if (fakeIpRegex.containsMatchIn(detail) && (chain.any { it is ConnectException || it is SocketException } || "failed to connect" in lower)) {
        return GatewayFailure(502, "无法连接代理 Fake-IP（$detail），请检查代理是否运行、关闭虚拟 DNS 或将本应用加入代理分流。")
    }

    if (chain.any { it is UnknownHostException }) {
        return GatewayFailure(502, "无法解析上游域名，请检查网络连接或代理配置（$detail）")
    }

    if ("software caused connection abort" in lower || "network is unreachable" in lower || "no route to host" in lower) {
        return GatewayFailure(502, "本机网络中断，常见于后台省电限制、切网或代理重启（$detail）")
    }

    if (chain.any { it is SSLException }) {
        return GatewayFailure(502, "上游 TLS 安全连接失败，请检查代理节点或系统时间（$detail）")
    }

    if (chain.any { it is EOFException } || "unexpected end of stream" in lower || "connection reset" in lower || "broken pipe" in lower) {
        val message = if (hadOutput) {
            "上游或代理在生成中途意外断开连接（$detail）"
        } else {
            "上游或代理连接意外中断（$detail）"
        }
        return GatewayFailure(502, message)
    }

    if (chain.any { it is ConnectException }) {
        return GatewayFailure(502, "无法连接到上游服务器，请检查代理节点是否可用（$detail）")
    }

    return GatewayFailure(502, "上游连接失败：$detail")
}

internal class InteractionGenerationFailure(status: Int, val code: String, message: String) : GatewayFailure(status, message)
internal class UnsupportedRoute(message: String) : GatewayFailure(404, message)

internal fun interactionError(failure: GatewayFailure) = objectOf(
    "code" to value((failure as? InteractionGenerationFailure)?.code ?: when (failure.status) {
        400 -> "invalid_request"
        401 -> "authentication"
        403 -> "permission_denied"
        404 -> if (failure.message?.startsWith("Unknown model:") == true) "model_not_found" else "not_found"
        408 -> "request_timeout"
        413 -> "request_entity_too_large"
        417 -> "expectation_failed"
        429 -> "rate_limit_exceeded"
        431 -> "request_header_fields_too_large"
        499 -> "cancelled"
        501 -> "unimplemented"
        502 -> "bad_gateway"
        503 -> "service_unavailable"
        504 -> "deadline_exceeded"
        else -> "api_error"
    }),
    "message" to value(failure.message.orEmpty()),
)

internal fun clientError(protocol: ApiProtocol, failure: GatewayFailure): JsonElement {
    val type = when (failure.status) {
        400, 404 -> "invalid_request_error"
        401, 403 -> "authentication_error"
        429 -> "rate_limit_error"
        else -> "api_error"
    }
    val message = failure.message.orEmpty()
    return when (protocol) {
        ApiProtocol.INTERACTIONS -> objectOf("error" to interactionError(failure))
        ApiProtocol.GEMINI -> {
            val status = failure.rpcStatus ?: when (failure.status) {
                400 -> "INVALID_ARGUMENT"
                401 -> "UNAUTHENTICATED"
                403 -> "PERMISSION_DENIED"
                404 -> "NOT_FOUND"
                429 -> "RESOURCE_EXHAUSTED"
                500 -> "INTERNAL"
                502, 503 -> "UNAVAILABLE"
                504 -> "DEADLINE_EXCEEDED"
                else -> "UNKNOWN"
            }
            objectOf("error" to objectOf("code" to value(failure.status), "message" to value(message), "status" to value(status)))
        }
        else -> objectOf("error" to objectOf("message" to value(message), "type" to value(type), "param" to JsonNull,
            "code" to (value("model_not_found".takeIf {
                (protocol == ApiProtocol.OPENAI || protocol == ApiProtocol.RESPONSES) && failure.status == 404 &&
                    failure !is UnsupportedRoute && (failure as? UpstreamFailure)?.kind != UpstreamFailureKind.ROUTING
            }) ?: JsonNull)))
    }
}
