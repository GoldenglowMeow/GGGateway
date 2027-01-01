package com.gggateway.gateway

import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import okio.utf8Size

/** Recovery is restricted to history. Never pass an unparsed string to a tool. */
internal class ToolArgumentRecovery {
    var repaired = 0
        private set
    var discarded = 0
        private set

    fun parse(value: JsonElement?): JsonObject {
        if (value is JsonObject) return value
        val raw = value.text?.trim()
        if (value.present == null || raw == "") return JsonObject(emptyMap())
        if (raw != null) {
            val parsed = parseStrictJsonOrNull(raw)
            if (parsed is JsonObject) return parsed
            if (raw.utf8Size() <= 1_048_576) {
                val fixed = closeObject(parsed.text?.trim() ?: raw)
                val result = fixed?.let(::parseStrictJsonOrNull) as? JsonObject
                if (result != null) {
                    repaired++
                    return result
                }
            }
        }
        discarded++
        return JsonObject(emptyMap())
    }

    private fun closeObject(raw: String): String? {
        if (!raw.startsWith('{')) return null
        val out = StringBuilder(raw.length)
        val stack = StringBuilder()
        var quoted = false
        var escaped = false
        var last = -1
        fun trimComma() {
            if (last >= 0 && out[last] == ',') out.setLength(last)
        }
        for (c in raw) {
            if (quoted) {
                if (escaped) escaped = false else if (c == '\\') escaped = true else if (c == '"') quoted = false
            } else when (c) {
                '"' -> quoted = true
                ',' -> if (last < 0 || out[last] in "[{:,") return null
                '[', '{' -> {
                    if (stack.length >= 128) return null
                    stack.append(if (c == '[') ']' else '}')
                }
                ']', '}' -> {
                    if (stack.lastOrNull() != c) return null
                    stack.setLength(stack.length - 1)
                    trimComma()
                }
                ' ', '\r', '\n', '\t' -> { out.append(c); continue }
            }
            last = out.length
            out.append(c)
        }
        if (quoted) return null
        if (stack.isNotEmpty()) trimComma()
        return out.append(stack.reverse()).toString()
    }
}
