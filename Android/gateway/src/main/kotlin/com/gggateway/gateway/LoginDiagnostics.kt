package com.gggateway.gateway

import okhttp3.Request

// Emit a fixed label only, never the upstream text (which may echo request data).
internal fun loginFailureKind(message: String?): String = when {
    message == null -> "other"
    message.contains("missing required authentication credential", ignoreCase = true) -> "missing"
    message.contains("invalid authentication credential", ignoreCase = true) -> "invalid"
    message.contains("unauthorized_client", ignoreCase = true) -> "unauthorized_client"
    else -> "other"
}

/** Presence only. Never retain header text, arbitrary cookie names, values, or digests. */
@JvmInline
value class LoginCookies private constructor(private val bits: Int) {
    val summary: String get() = when (bits) {
        0 -> "八项均无"
        (1 shl names.size) - 1 -> "八项齐全"
        else -> "缺 " + names.filterIndexed { i, _ -> bits and (1 shl i) == 0 }.joinToString(",")
    }

    companion object {
        private val names = listOf("SID", "__Secure-1PSID", "__Secure-3PSID", "HSID", "SSID",
            "SAPISID", "__Secure-1PAPISID", "__Secure-3PAPISID")

        fun fromHeader(header: String?): LoginCookies {
            var bits = 0
            // Do not split or copy the values. Repeated names count once.
            if (header != null) {
                var start = 0
                while (start < header.length) {
                    val end = header.indexOf(';', start).takeIf { it >= 0 } ?: header.length
                    var eq = start
                    while (eq < end && header[eq] != '=') eq++
                    if (eq < end && (eq + 1 until end).any { !header[it].isWhitespace() }) {
                        val index = names.indexOf(header.substring(start, eq).trim())
                        if (index >= 0) bits = bits or (1 shl index)
                    }
                    start = end + 1
                }
            }
            return LoginCookies(bits)
        }

        fun writeName(header: String): String? =
            header.substringBefore('=').trim().takeIf { it in names }
    }
}

/** Every exchange captures its own pre-send state, even when requests finish out of order. */
internal class LoginDiagnostics {
    private data class Scope(val id: String, val revision: String, val endpoint: String)
    private data class Snapshot(val cookies: LoginCookies, val auth: Boolean, val index: Int?) {
        fun describe() = "${cookies.summary} auth=${if (auth) "有" else "无"} user=${index ?: "?"}"
    }

    private data class Baseline(val success: Snapshot?, val failed: Boolean)
    private val last = object : LinkedHashMap<Scope, Baseline>(64, 0.75f, true) {
        override fun removeEldestEntry(eldest: MutableMap.MutableEntry<Scope, Baseline>) = size > 256
    }

    fun begin(accountID: String, revision: String, endpoint: String, request: Request): (Int) -> String? {
        val scope = Scope(accountID, revision, endpoint)
        val sent = Snapshot(LoginCookies.fromHeader(request.header("Cookie")),
            !request.header("Authorization").isNullOrBlank(),
            request.header("x-goog-authuser")?.toIntOrNull()?.takeIf { it in 0..9999 })
        val previous = synchronized(last) { last[scope]?.success }
        return { status ->
            when {
                status == 401 -> {
                    synchronized(last) { last[scope] = Baseline(last[scope]?.success, true) }
                    "上次成功[${previous?.describe() ?: "无记录"}] 本次发出[${sent.describe()}]"
                }
                status in 200..299 -> {
                    val old = synchronized(last) { last.put(scope, Baseline(sent, false)) }
                    if (old?.success != sent || old.failed) "成功[${sent.describe()}]" else null
                }
                else -> null
            }
        }
    }
}
