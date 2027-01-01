package com.gggateway.gateway

import okhttp3.Call
import okhttp3.Connection
import okhttp3.EventListener
import okhttp3.Handshake
import okhttp3.Headers
import okhttp3.Protocol
import okhttp3.Request
import okhttp3.Response
import java.io.IOException
import java.io.InterruptedIOException
import java.net.InetAddress
import java.net.InetSocketAddress
import java.net.Proxy
import java.net.SocketTimeoutException
import java.net.UnknownHostException
import javax.net.ssl.SSLException
import kotlin.coroutines.AbstractCoroutineContextElement
import kotlin.coroutines.CoroutineContext

/** Local IDs only. Neither request headers nor an account's label are used in trace fields. */
class UpstreamDiagnostics(
    private val logs: RuntimeLogStore,
    private val accountId: String,
    requestId: String? = null,
    private val revision: String = "",
) : AbstractCoroutineContextElement(Key) {
    companion object Key : CoroutineContext.Key<UpstreamDiagnostics> {
        private val localId = Regex("[A-Za-z0-9_-]{1,64}")
    }

    private val prefix = "[" + (accountId.takeIf(localId::matches)?.take(6) ?: "?") + "]" +
        (requestId?.takeIf(localId::matches)?.let { " [$it]" } ?: "")

    @Volatile private var lastStep = "准备签名"
    @Volatile private var network: UpstreamTimings? = null

    fun step(name: String) {
        network = null
        lastStep = name
    }

    fun warn(message: String) = logs.log("Session", "$prefix $message", LogLevel.WARN)

    internal fun loginRequest(endpoint: String, request: Request, timing: UpstreamTimings): (Int, Headers, String?, Int?) -> Unit {
        val finish = logs.loginDiagnostics.begin(accountId, revision, endpoint, request)
        return { http, headers, failure, rpcCode ->
            val status = if (http in 200..299 && rpcCode == 16) 401 else http
            finish(status)?.let { summary ->
                val response = if (status != 401) "" else {
                    val fields = headers.values("Set-Cookie").mapNotNull(LoginCookies::writeName).distinct()
                    val source = if (http == 401) "HTTP 401" else "HTTP $http 后收到 RPC 16"
                    " 来源=$source 类型=${loginFailureKind(failure)} 响应涉及[${fields.joinToString(",").ifEmpty { "无" }}]"
                }
                // Keep the observed status, snapshot and timings together even in filtered exports.
                logs.log("Session", "$prefix 认证诊断 $endpoint $status · $summary$response · ${timing.summary()}",
                    if (status == 401) LogLevel.WARN else LogLevel.DEBUG)
            }
        }
    }

    fun timeout(description: String, elapsedMs: Long, appState: String) {
        val detail = network?.summary() ?: ""
        warn("$description，最后步骤=$lastStep elapsedMs=$elapsedMs appState=$appState $detail".trimEnd())
    }

    internal fun begin(endpoint: String, timing: UpstreamTimings) {
        lastStep = endpoint
        network = timing
    }

    internal fun end(timing: UpstreamTimings) {
        if (network === timing) network = null
    }

    internal fun failure(endpoint: String, timing: UpstreamTimings, error: IOException) {
        logs.log("UpstreamNet", "$prefix " + timing.failure(endpoint, error), LogLevel.WARN)
    }
}

/** One listener per call. Callbacks and cancellation may run on different threads. */
internal class UpstreamTimings(
    private val onRelease: ((Call) -> Unit)? = null,
    private val now: () -> Long = { System.nanoTime() / 1_000_000L },
) : EventListener() {
    private enum class Phase(val label: String, val field: String? = null) {
        UNKNOWN("阶段未知"), SIGN("签名", "sign"), TIER("检查账号等级", "tier"), PREPARE("准备请求", "prepare"),
        SESSION("读取会话", "session"), DISPATCH("等待调度或连接", "dispatch"), CONNECTION("等待连接", "acquire"),
        DNS("DNS 解析", "dns"), TCP("建立 TCP 连接", "connect"),
        PROXY("建立代理连接", "connect"), TLS("TLS 握手", "tls"), SEND("发送请求", "send"),
        WAIT("等待上游响应头", "wait"), RECEIVE("接收上游响应", "receive"),
    }
    private val started = now()
    private var since = started
    private var phase = Phase.UNKNOWN
    private val durations = LongArray(Phase.entries.size) { -1 }
    private var reused: Boolean? = null
    private var protocol: Protocol? = null
    private var proxy: Boolean? = null
    private var attempt = 0
    private var round = 0
    private var refresh = false
    private var headersAt: Long? = null
    private var readAt: Long? = null
    private var firstReadMs: Long? = null

    private fun advance(next: Phase) {
        if (phase == next) return
        val time = now()
        durations[phase.ordinal] = durations[phase.ordinal].coerceAtLeast(0) + (time - since).coerceAtLeast(0)
        since = time
        phase = next
    }

    fun generation(attempt: Int, round: Int, refresh: Boolean, signing: Boolean) {
        this.attempt = attempt
        this.round = round
        this.refresh = refresh
        advance(if (signing) Phase.SIGN else Phase.PREPARE)
    }

    fun checkingTier() = advance(Phase.TIER)
    fun preparing() = advance(Phase.PREPARE)
    fun readingSession() = advance(Phase.SESSION)

    @Synchronized override fun callStart(call: Call) = advance(Phase.DISPATCH)
    @Synchronized override fun dnsStart(call: Call, domainName: String) = advance(Phase.DNS)
    @Synchronized override fun dnsEnd(call: Call, domainName: String, inetAddressList: List<InetAddress>) = advance(Phase.CONNECTION)
    @Synchronized override fun connectStart(call: Call, inetSocketAddress: InetSocketAddress, proxy: Proxy) {
        reused = false
        this.proxy = proxy.type() != Proxy.Type.DIRECT
        advance(if (this.proxy == true) Phase.PROXY else Phase.TCP)
    }
    @Synchronized override fun secureConnectStart(call: Call) = advance(Phase.TLS)
    @Synchronized override fun secureConnectEnd(call: Call, handshake: Handshake?) = advance(Phase.CONNECTION)
    @Synchronized override fun connectEnd(call: Call, inetSocketAddress: InetSocketAddress, proxy: Proxy, protocol: Protocol?) {
        this.protocol = protocol
        advance(Phase.CONNECTION)
    }
    @Synchronized override fun connectionAcquired(call: Call, connection: Connection) {
        if (reused == null) reused = true
        protocol = connection.protocol()
        proxy = connection.route().proxy.type() != Proxy.Type.DIRECT
        advance(Phase.SEND)
    }
    override fun connectionReleased(call: Call, connection: Connection) { onRelease?.invoke(call) }
    @Synchronized override fun requestHeadersStart(call: Call) = advance(Phase.SEND)
    @Synchronized override fun requestHeadersEnd(call: Call, request: Request) {
        if (request.body == null) advance(Phase.WAIT)
    }
    @Synchronized override fun requestBodyStart(call: Call) = advance(Phase.SEND)
    @Synchronized override fun requestBodyEnd(call: Call, byteCount: Long) {
        // A queued call, a connection attempt or a partial upload must still cancel on disconnect.
        call.request().tag(ReplayReceiver::class.java)?.submitted()
        if (phase != Phase.RECEIVE) advance(Phase.WAIT)
    }
    @Synchronized override fun responseHeadersEnd(call: Call, response: Response) {
        if (response.code < 200) return
        advance(Phase.RECEIVE)
        headersAt = since
    }

    // Both sub-intervals are part of receiveMs. OkHttp's first read may
    // include an EOF, so this is not a claim about the first model token.
    @Synchronized fun readingBody() {
        readAt = now()
    }

    @Synchronized override fun responseBodyStart(call: Call) {
        readAt?.let { firstReadMs = (now() - it).coerceAtLeast(0) }
    }

    @Synchronized fun summary(): String {
        val time = now()
        return buildString {
            if (attempt > 0) append("attempt=$attempt round=$round refresh=$refresh ")
            append("phase=").append(phase.label)
            append(" taskMs=").append((time - started).coerceAtLeast(0))
            append(" proto=").append(protocol?.toString() ?: "unknown")
            append(" reused=").append(reused ?: "unknown")
            append(" proxy=").append(proxy ?: "unknown")
            for (p in Phase.entries) {
                val key = p.field ?: continue
                var duration = durations[p.ordinal]
                if (p == phase) duration = duration.coerceAtLeast(0) + (time - since).coerceAtLeast(0)
                if (duration >= 0) append(" ").append(key).append("Ms=").append(duration)
            }
            val headers = headersAt
            val read = readAt
            if (headers != null && read != null) append(" beforeReadMs=").append((read - headers).coerceAtLeast(0))
            firstReadMs?.let { append(" firstReadMs=").append(it) }
        }
    }

    @Synchronized fun failure(endpoint: String, error: IOException): String {
        val causes = generateSequence<Throwable>(error) { it.cause }.take(8).toList()
        val timeout = causes.any { it is SocketTimeoutException || it is InterruptedIOException &&
            (it.message?.contains("timeout", true) == true || it.message?.contains("timed out", true) == true) }
        val reason = when {
            timeout -> "超时"
            causes.any { it is UnknownHostException } -> "失败（DNS 解析）"
            causes.any { it is SSLException } -> "失败（TLS）"
            else -> "中断"
        }
        // Do not copy IOException.message. It may contain a proxy URL or its credentials.
        return "上游传输$reason endpoint=$endpoint " + summary() + " error=" + error.javaClass.simpleName
    }
}
