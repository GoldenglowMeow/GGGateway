package com.gggateway.gateway

object DiagnosticRedaction {
    private const val HEADERS = "authorization|proxy-authorization|cookie|set-cookie|x-api-key|x-goog-api-key|x-gg-tunnel-origin"
    private const val SENSITIVE_COOKIES =
        "SID(?:CC|TS|RTS)?|HSID|SSID|LSID|APISID|SAPISID|__Secure-(?:[13]P)?(?:APISID|SID(?:CC|TS|RTS)?)"
    private val patterns = listOf(
        Regex("""(?i)("(?:$HEADERS)"[ \t]*:[ \t]*")(?:[^"\\\r\n]|\\[^\r\n])*(?=")"""),
        Regex("""(?im)(?<![\w-])((?:$HEADERS)[ \t]*:[ \t]*)[^\r\n]+"""),
        Regex("""(?i)(?<![\w-])((?:$SENSITIVE_COOKIES)[ \t]*=[ \t]*)(?:"[^"\r\n]*"|'[^'\r\n]*'|[^;\s"',\]}]+)"""),
        Regex("""(?i)("name"\s*:\s*"(?:$SENSITIVE_COOKIES)"[^{}]{0,256}?"value"\s*:\s*")(?:[^"\\\r\n]|\\[^\r\n])*(?=")"""),
        Regex("""(?i)("name"\s*:\s*"(?:$SENSITIVE_COOKIES)"[^{}]{0,256}?"value"\s*:\s*")(?![^"\r\n]*")[^"\r\n]+"""),
        Regex("""(?i)(?<![\w-])((?:Bearer|SAPISID(?:[13]P)?HASH)[ \t]+)(?:<[^<>\s]+>|[A-Za-z0-9._~+/=-]+)"""),
        Regex("""(?i)([?&](?:amp;)?key=)[^&#\s"'<>\\\]}]+"""),
        Regex("""(?i)((?:--token|service\s+install)[ \t]+)(?:eyJ[A-Za-z0-9+/_-]{16,}={0,2})"""),
        Regex("""()(?<![A-Za-z0-9+/_-])eyJ(?:h|0|z)Ijoi[A-Za-z0-9+/_-]{24,}={0,2}(?![A-Za-z0-9+/_-])"""),
    )
    // Each pattern above requires a header delimiter, cookie assignment,
    // a bearer/hash scheme, or a token prefix. Most status messages have none.
    private val redactionCandidate = Regex("""(?i)[:=]|Bearer|SAPISID|eyJ""")
    private val reverseJsonCookiePattern =
        Regex("""(?i)("value"\s*:\s*")(?:[^"\\\r\n]|\\[^\r\n])*("[^{}]{0,256}?"name"\s*:\s*"(?:$SENSITIVE_COOKIES)")""")
    private val cookieLikePattern = Regex(
        """(?i)(?:(?<![\w-])(?:$SENSITIVE_COOKIES)\s*=|"name"\s*:\s*"(?:$SENSITIVE_COOKIES)"|(?:^|\s)cookie\s*:\s*[^;\r\n]+=|"domain"\s*:\s*"[^"]*google\.com"|"expirationDate"\s*:|"httpOnly"\s*:\s*(?:true|false)|"sameSite"\s*:\s*"|(?:^|\s)\.?google\.com\s+(?:TRUE|FALSE)\s+/)""",
    )

    fun sanitize(text: String): String {
        if (!redactionCandidate.containsMatchIn(text)) return text
        val redacted = patterns.fold(text) { current, regex -> regex.replace(current) { "${it.groupValues[1]}<redacted>" } }
        return reverseJsonCookiePattern.replace(redacted) { "${it.groupValues[1]}<redacted>${it.groupValues[2]}" }
    }

    fun looksLikeCookie(text: String): Boolean = cookieLikePattern.containsMatchIn(text)

    fun sanitizeAccountLabel(text: String): String =
        text.replace(Regex("[\r\n\t]+"), " ").replace(Regex(" {2,}"), " ").trim().take(80)
}
