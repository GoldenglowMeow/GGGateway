package com.gggateway.gateway

internal object GatewayRoutePath {
    private const val MODEL_SEGMENT = "[a-zA-Z0-9._-]{1,160}"
    private val validModel = Regex(MODEL_SEGMENT)
    private val geminiTarget = Regex("^/v1(?:beta)?/models/($MODEL_SEGMENT):(generateContent|streamGenerateContent)$")

    fun parseGeminiAction(path: String): MatchResult? = geminiTarget.matchEntire(path)

    // A resource subpath shares the error format, never the create handler.
    fun usesBodyModel(path: String): Boolean = when (path) {
        "/v1/chat/completions", "/v1/responses", "/v1/interactions", "/v1beta/interactions" -> true
        else -> false
    }

    fun canonical(rawPath: String, compatible: Boolean): String {
        if (!compatible || !rawPath.startsWith("/")) return rawPath
        val collapsed = collapseSlashes(rawPath)
        if (collapsed.endsWith("/models")) {
            return if (isGeminiModelListPath(collapsed)) "/v1beta/models" else "/v1/models"
        }
        if (collapsed.endsWith("/chat/completions")) return "/v1/chat/completions"
        if (collapsed.endsWith("/responses")) return "/v1/responses"
        if (collapsed.endsWith("/interactions")) {
            return if (isGeminiModelListPath(collapsed)) "/v1beta/interactions" else "/v1/interactions"
        }
        rewriteGeminiAction(collapsed)?.let { return it }
        return collapsed
    }

    private fun isGeminiModelListPath(collapsed: String): Boolean {
        val segments = collapsed.split('/')
        for (i in segments.lastIndex - 1 downTo 1) {
            when (segments[i]) {
                "v1beta" -> return true
                "v1" -> return false
            }
        }
        return false
    }

    private fun collapseSlashes(path: String): String {
        val out = StringBuilder(path.length)
        var previousSlash = false
        for (ch in path) {
            if (ch == '/') {
                if (!previousSlash) out.append('/')
                previousSlash = true
            } else {
                out.append(ch)
                previousSlash = false
            }
        }
        if (out.length > 1 && out[out.length - 1] == '/') {
            out.setLength(out.length - 1)
        }
        return out.toString()
    }

    private fun rewriteGeminiAction(collapsed: String): String? {
        val action = when {
            collapsed.endsWith(":streamGenerateContent") -> "streamGenerateContent"
            collapsed.endsWith(":generateContent") -> "generateContent"
            else -> return null
        }
        val lastSlash = collapsed.lastIndexOf('/')
        if (lastSlash < 0) return null
        val tail = collapsed.substring(lastSlash + 1)
        val model = tail.substring(0, tail.length - action.length - 1)
        if (!validModel.matches(model)) return null
        val prefix = collapsed.substring(0, lastSlash)
        return when {
            prefix.endsWith("/v1beta/models") -> "/v1beta/models/$model:$action"
            prefix.endsWith("/v1/models") -> "/v1/models/$model:$action"
            prefix.endsWith("/models") -> "/v1beta/models/$model:$action"
            else -> null
        }
    }
}
