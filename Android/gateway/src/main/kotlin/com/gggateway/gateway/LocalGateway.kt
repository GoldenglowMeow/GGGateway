@file:OptIn(kotlinx.serialization.ExperimentalSerializationApi::class, kotlinx.coroutines.ExperimentalCoroutinesApi::class)

package com.gggateway.gateway

import io.ktor.http.ContentType
import io.ktor.http.HttpHeaders
import io.ktor.http.HttpMethod
import io.ktor.http.HttpStatusCode
import io.ktor.server.application.ApplicationCall
import io.ktor.server.application.ApplicationCallPipeline
import io.ktor.server.application.call
import io.ktor.server.application.serverConfig
import io.ktor.server.cio.CIOApplicationEngine
import io.ktor.server.engine.EmbeddedServer
import io.ktor.server.engine.connector
import io.ktor.server.engine.embeddedServer
import io.ktor.server.request.httpMethod
import io.ktor.server.request.path
import io.ktor.server.request.receiveChannel
import io.ktor.server.response.header
import io.ktor.server.response.respondBytesWriter
import io.ktor.server.response.respondText
import io.ktor.utils.io.ByteWriteChannel
import io.ktor.utils.io.jvm.javaio.toOutputStream
import io.ktor.utils.io.readAvailable
import io.ktor.utils.io.writeStringUtf8
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.CoroutineExceptionHandler
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.DisposableHandle
import kotlinx.coroutines.Job
import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.TimeoutCancellationException
import kotlinx.coroutines.cancelAndJoin
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.launch
import kotlinx.coroutines.job
import kotlinx.coroutines.runInterruptible
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withContext
import kotlinx.coroutines.withTimeout
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.decodeFromStream
import java.io.ByteArrayInputStream
import java.io.ByteArrayOutputStream
import java.io.IOException
import java.net.BindException
import java.net.Inet6Address
import java.net.InetAddress
import java.util.UUID

private const val REQUEST_BODY_LIMIT = 32 * 1024 * 1024
private const val REQUEST_HEADER_LIMIT = 64 * 1024
private const val RESPONSE_WRITE_SLICE = 64 * 1024

enum class GatewayPhase { STOPPED, STARTING, RUNNING }

fun interface StreamPower { fun acquire(): AutoCloseable }

class LocalGateway(
    private val state: GatewayState,
    val upstream: PlaygroundClient,
    val invocations: InvocationStore,
    val logs: RuntimeLogStore,
    val captures: RawTrafficStore,
    private val streamPower: StreamPower = StreamPower { AutoCloseable {} },
    private val elapsedTime: () -> Long = { System.nanoTime() / 1_000_000L },
    private val sseKeepaliveIntervalMs: Long = 25_000L,
    private val ssePreHeaderKeepaliveMs: Long = 100_000L,
    private val lanPublisher: LanPublisher = LanPublisher(),
    private val streamBufferLimitBytes: Long = StreamBufferPool.REQUEST_LIMIT,
) {
    private val lifecycle = Mutex()
    private val listeners = mutableListOf<EmbeddedServer<GatewayCioEngine, CIOApplicationEngine.Configuration>>()
    private val status = MutableStateFlow(GatewayPhase.STOPPED)
    private val startedAt = MutableStateFlow<Long?>(null)
    private val requests = mutableSetOf<Job>()
    private var publication: Job? = null
    val lanNameStatus = lanPublisher.status
    val lanAddresses = lanPublisher.addresses
    val phase = status.asStateFlow()
    val replay = ResponseReplay(state, captures, { status.value == GatewayPhase.RUNNING }, elapsedTime)
    val runningSince = startedAt.asStateFlow()
    @Volatile private var generation = 0L
    @Volatile var boundPort: Int? = null
        private set
    val tunnelOriginToken: String = ByteArray(32).also { java.security.SecureRandom().nextBytes(it) }
        .joinToString("") { "%02x".format(it) }
    private val signatures = ThoughtSignatures()

    companion object {
        const val TUNNEL_ORIGIN_HEADER = "X-GG-Tunnel-Origin"
        internal const val CORS_ORIGIN = "*"
    }

    suspend fun start() {
        val session = lifecycle.withLock {
            if (status.value != GatewayPhase.STOPPED) return
            status.value = GatewayPhase.STARTING
            val id = ++generation
            val config = state.snapshot.config
            upstream.enable()
            try {
                val bindHost = if (config.allowLan) "0.0.0.0" else "127.0.0.1"
                open(bindHost, config.port, id)
                boundPort = config.port
                if (config.ipv6Loopback) {
                    try { open("::1", config.port, id) } catch (error: Exception) {
                        currentCoroutineContext().ensureActive()
                        if (!config.allowLan || !error.isBindException()) {
                            logs.log("HTTP", "IPv6 回环监听失败：${error.message}", LogLevel.WARN)
                        }
                    }
                }
                if (config.allowLan) {
                    val lan = preferredLanIPv4()?.let { " · 局域网 http://$it:${config.port}" } ?: "（已开启局域网访问）"
                    logs.log("HTTP", "本地服务已启动：${config.baseUrl}$lan")
                } else {
                    logs.log("HTTP", "本地服务已启动：${config.baseUrl}")
                }
                id
            } catch (error: Exception) {
                withContext(NonCancellable) { stopLocked() }
                throw error
            }
        }
        try {
            upstream.refreshAll()
            lifecycle.withLock {
                if (session == generation && status.value == GatewayPhase.STARTING) {
                    startedAt.value = elapsedTime()
                    status.value = GatewayPhase.RUNNING
                    if (state.snapshot.config.allowLan) {
                        publication = CoroutineScope(lanPublisher.dispatcher).launch { lanPublisher.run(state, logs) }
                    }
                }
            }
        } catch (error: Exception) {
            withContext(NonCancellable) {
                lifecycle.withLock { if (session == generation) stopLocked() }
            }
            throw error
        }
    }

    suspend fun stop() = lifecycle.withLock { stopLocked() }

    private suspend fun stopLocked() = withContext(NonCancellable) {
        val active = status.value != GatewayPhase.STOPPED
        generation++
        status.value = GatewayPhase.STOPPED
        replay.reset()
        startedAt.value = null
        boundPort = null
        // Release blocked upstream reads before awaiting any publication cleanup.
        val previousPublication = publication
        previousPublication?.cancel()
        publication = null
        val pending = synchronized(requests) { requests.toList().also { requests.clear() } }
        withContext(cleanupDispatcher) {
            pending.forEach { it.cancel() }
            try {
                listeners.forEach { runCatching { it.stop(0, 1000) } }
                listeners.clear()
            } finally {
                upstream.stop()
            }
        }
        previousPublication?.join()
        if (active) logs.log("HTTP", "本地服务已停止")
    }

    private suspend fun open(address: String, port: Int, id: Long) {
        val listenerConfig = serverConfig {
            parentCoroutineContext = CoroutineExceptionHandler { _, error ->
                if (!error.isBindException()) {
                    logs.log("HTTP", "监听 $address:$port 异常：${error.message ?: error.javaClass.simpleName}", LogLevel.ERROR)
                }
            }
            module {
                intercept(ApplicationCallPipeline.Call) {
                    val job = currentCoroutineContext().job
                    val accepted = synchronized(requests) { id == generation && requests.add(job) }
                    if (accepted) try {
                        route(call, port, id)
                    } finally {
                        synchronized(requests) { requests.remove(job) }
                    }
                    finish()
                }
            }
        }
        val server = embeddedServer(GatewayCio, listenerConfig) {
            connector { host = address; this.port = port }
            connectionIdleTimeoutSeconds = 1_830
            reuseAddress = true
        }
        try {
            withContext(Dispatchers.IO) {
                server.start(wait = false)
                withTimeout(5000) { server.engine.resolvedConnectors() }
            }
            listeners.add(server)
        } catch (error: Exception) {
            withContext(NonCancellable + Dispatchers.IO) { server.stop(0, 500) }
            if (error is CancellationException) {
                currentCoroutineContext().ensureActive()
                val cause = generateSequence(error.cause) { it.cause }.take(8)
                    .firstOrNull { it is Exception && it !is CancellationException }
                throw (cause as? Exception ?: IOException("无法监听 $address:$port", error))
            }
            throw error
        }
    }

    private suspend fun route(call: ApplicationCall, port: Int, id: Long) {
        val method = call.request.httpMethod
        val rawPath = call.request.path()
        val config = state.snapshot.config
        val path = GatewayRoutePath.canonical(rawPath, config.compatibleRoutes)
        val protocol = ApiProtocol.infer(path)
        val safePath = diagnosticField(rawPath, 1024)
        call.response.header(HttpHeaders.CacheControl, "no-store")
        try {
            val contentLength = try { validateRequestHeaders(call) } catch (error: GatewayFailure) {
                call.response.header(HttpHeaders.Connection, "close")
                throw error
            }
            val hasApiKey = LocalApiKey.valid(LocalApiKey.normalize(config.apiKey))
            val cors = allowCrossOrigin(call, port, config.allowLan, config.ipv6Loopback, hasApiKey)
            if (cors) {
                call.response.header(HttpHeaders.AccessControlAllowOrigin, CORS_ORIGIN)
                call.response.header(HttpHeaders.Vary, "Origin")
                call.response.header(HttpHeaders.AccessControlExposeHeaders, "Retry-After")
            }
            if (method == HttpMethod.Options) {
                if (cors) {
                    call.response.header(HttpHeaders.AccessControlAllowMethods, "GET, POST, OPTIONS")
                    call.response.header(HttpHeaders.AccessControlAllowHeaders, "*, Authorization")
                    if (call.request.headers["Access-Control-Request-Private-Network"]?.trim().equals("true", ignoreCase = true)) {
                        call.response.header("Access-Control-Allow-Private-Network", "true")
                    }
                } else call.response.header(HttpHeaders.Allow, "GET, POST, OPTIONS")
                call.respondText("", status = HttpStatusCode.NoContent)
                return
            }
            val query = call.request.queryParameters.entries().mapNotNull { (key, values) -> values.firstOrNull()?.let { key to it } }.toMap()
            val key = authenticatedKey(call, query["key"], config) ?: throw GatewayFailure(401, "Invalid API key")
            if (status.value != GatewayPhase.RUNNING) throw GatewayFailure(503, "本地服务正在启动，正在加载模型目录。")
            val catalog = upstream.catalog()
            if (method == HttpMethod.Get && path.trimEnd('/') in setOf("/v1/models", "/v1beta/models")) {
                val payload = try { catalog.list(protocol, query, config.modelListing) } catch (error: IllegalArgumentException) { throw GatewayFailure(400, error.message.orEmpty()) }
                call.json(payload)
                return
            }
            if (method == HttpMethod.Post && (GatewayRoutePath.usesBodyModel(path) || target(path) != null)) {
                invoke(call, protocol, path, safePath, query, catalog, id, contentLength, key)
                return
            }
            throw UnsupportedRoute("Unsupported route: ${method.value} $safePath")
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (_: ClientDisconnected) {
            return
        } catch (error: GatewayFailure) {
            if (call.response.isCommitted) return
            val payload = clientError(protocol, error)
            if (error.retryAfter != null) call.response.header(HttpHeaders.RetryAfter, error.retryAfter.toString())
            try { call.json(payload, error.status) } catch (_: ClientDisconnected) { return }
            val isModelList = method == HttpMethod.Get && path.trimEnd('/') in setOf("/v1/models", "/v1beta/models")
            if (protocol != ApiProtocol.DEBUG && error.status != 401 && !isModelList) {
                captureControl(port, method.value, safePath, protocol, error.status, payload)
            }
        } catch (error: Exception) {
            logs.log("HTTP", "${method.value} $safePath：${error.message}", LogLevel.WARN)
            if (!call.response.isCommitted) {
                try { call.json(clientError(protocol, GatewayFailure(500, "Local gateway error")), 500) }
                catch (_: ClientDisconnected) { return }
            }
        }
    }

    private fun target(path: String): MatchResult? = GatewayRoutePath.parseGeminiAction(path)

    private suspend fun invoke(call: ApplicationCall, protocol: ApiProtocol, path: String, safePath: String,
        query: Map<String, String>, catalog: Catalog, id: Long, contentLength: Long?, key: LocalAccessKey) {
        val target = target(path)
        val requestedDelivery = target?.let {
            when {
                it.groupValues[2] == "generateContent" -> Delivery.ONE
                query["alt"].equals("sse", true) -> Delivery.SSE
                else -> Delivery.JSON_ARRAY
            }
        }
        val acceptsSse = call.request.headers.getAll(HttpHeaders.Accept).orEmpty()
            .any { header -> header.split(',').any { it.substringBefore(';').trim().equals("text/event-stream", true) } }
        val trace = InvocationTrace(invocations, InvocationRecord(path = safePath, protocol = protocol,
            apiKeyId = key.id, apiKeyName = key.name,
            model = diagnosticField(target?.groupValues?.get(1).orEmpty(), 256),
            delivery = (requestedDelivery ?: if (acceptsSse) Delivery.SSE else Delivery.ONE).label,
            status = InvocationStatus.ACTIVE))
        val capturesOn = state.snapshot.config.saveCaptures
        var capture: RequestCapture? = null
        var response: ResponseConversion? = null
        var code = 200
        var end = InvocationStatus.SUCCESS
        var errorMessage: String? = null
        var clientResponse: String? = null
        val requestJob = currentCoroutineContext().job
        val socketReader = call.attributes[ClientSocketReadJob]
        val receiver = if (capturesOn && state.snapshot.config.keepReceiving)
            ReplayReceiver(replay, trace.record.id, requestJob) else null
        fun interrupted() {
            val stopped = !isLive(id) && receiver?.detached != true
            code = if (stopped) 503 else 499
            end = if (stopped) InvocationStatus.ERROR else InvocationStatus.CANCELLED
            errorMessage = if (stopped) "本地服务已停止。" else "Client disconnected"
        }
        var completed = false
        var disconnect: DisposableHandle? = null
        try {
            try {
                if (capturesOn) {
                    val headers = call.request.headers.entries()
                        .filterNot { (key, _) -> key.equals(TUNNEL_ORIGIN_HEADER, ignoreCase = true) }
                        .joinToString("\n") { (key, fields) -> "$key: ${fields.joinToString(", ")}" }
                    capture = RequestCapture(DiagnosticRedaction.sanitize(headers), protocol, receiver)
                }
                val request = readRequest(call, contentLength, trace.record.id.takeIf { capturesOn }, receiver)
                fun armDisconnect() {
                    disconnect?.dispose()
                    disconnect = socketReader.invokeOnCompletion {
                        if (receiver?.disconnect() != true) requestJob.cancel(CancellationException("Client disconnected"))
                    }
                }
                fun disarmDisconnect() {
                    disconnect?.dispose()
                    disconnect = null
                }
                armDisconnect()
                currentCoroutineContext().ensureActive()
                if (protocol == ApiProtocol.INTERACTIONS && call.request.headers.getAll("Api-Revision")
                        .orEmpty().any { it.trim() == "2026-05-07" }) {
                    throw GatewayFailure(400, "Api-Revision 2026-05-07 已停用，请升级 SDK 并使用 steps 格式。")
                }
                val name = target?.groupValues?.get(1)
                    ?: request["model"].text?.takeIf(String::isNotBlank)
                    ?: if (protocol.stateless) throw GatewayFailure(400, "model is required") else "pg-${Playground.BOOTSTRAP_MODEL}"
                val delivery = requestedDelivery ?: if (request["stream"].boolean == true) Delivery.SSE else Delivery.ONE
                val spec = catalog.resolve(name)
                val safeName = diagnosticField(spec?.requestId ?: name, 256)
                trace.update { it.copy(model = safeName, delivery = delivery.label) }
                if (protocol.stateless && spec == null) StatelessRequest.validate(request)
                if (spec == null) throw GatewayFailure(404, "Unknown model: $safeName")
                val body = RequestConversion.gemini(protocol, request, spec, signatures) { repaired, discarded ->
                    logs.log("Request", "[${trace.record.id}] 历史工具参数已修复 $repaired 组，回退为空对象 $discarded 组", LogLevel.DEBUG)
                }
                val search = body.hasGroundingTools()
                val wire = WireEncoder.encode(body, spec.model.name, spec.model.wireCapabilities)
                val thinkingConfig = body["generationConfig"]["thinkingConfig"]
                val thinkingLevel = thinkingConfig["thinkingLevel"].text
                val thinkingDisabled = thinkingLevel == null && thinkingConfig["thinkingBudget"].integer == 0
                val safeUpstreamModel = diagnosticField(spec.model.name, 256)
                trace.update { it.copy(upstreamModel = safeUpstreamModel, thinking = thinkingLevel,
                    imageInput = body["contents"].items.any { content -> content["parts"].items.any { part ->
                        val mime = part["inlineData"]["mimeType"].text ?: part["fileData"]["mimeType"].text
                        mime?.startsWith("image/") == true
                    } }) }
                trace.resolved(safeName, safeUpstreamModel, thinkingLevel ?: spec.thinking, thinkingDisabled)
                currentCoroutineContext().ensureActive()
                val original = replay.claim(key, trace.record, socketReader)
                if (original != null) {
                    capture = null
                    trace.update { it.copy(replayOf = original.id, upstreamModel = "") }
                    trace.event("匹配待回放响应", original.invocationId ?: original.id)
                    val bodyText = replay.read(original)
                    ensureLive(id)
                    call.response.header(HttpHeaders.CacheControl, "no-store")
                    if (delivery != Delivery.ONE) call.response.header("X-Accel-Buffering", "no")
                    val mime = if (delivery == Delivery.SSE) ContentType.Text.EventStream else ContentType.Application.Json
                    disarmDisconnect()
                    writingResponse { call.respondBytesWriter(mime, HttpStatusCode.OK) { writeFrame(bodyText) } }
                    trace.event("回放完成", "已返回保存的响应")
                    return
                }
                val conversion = ResponseConversion(protocol, spec, delivery != Delivery.ONE, request["stream_options"]["include_usage"].boolean ?: true,
                    search, capturesOn, signatures, request) {
                    logs.log("HTTP", "[${trace.record.id}] OpenAI 搜索引用超出限制，已省略部分标注。", LogLevel.WARN)
                }
                response = conversion
                currentCoroutineContext().ensureActive()
                streamPower.acquire().use {
                    if (delivery == Delivery.ONE) {
                        upstream.generate(spec, wire, catalog, trace, capture) {
                            receiver?.buffered(protocol, it)
                            conversion.accept(it) {}
                        }
                        ensureLive(id)
                        conversion.checkGeneration()
                        val payload = conversion.clientResponse() ?: throw GatewayFailure(502, "上游响应为空。")
                        if (capturesOn) {
                            clientResponse = capturedJson(payload)
                            capture?.replay?.accept(payload)
                        }
                        trace.returningBufferedResponse()
                        disarmDisconnect()
                        completed = true
                        if (receiver?.detached != true) call.json(payload)
                        trace.observeClientResponse(payload)
                        ensureLive(id)
                        conversion.commitSignatures()
                    } else {
                        val streaming = streamGeneration(call, id, protocol, delivery, spec, wire, catalog, trace, capture, conversion,
                            armDisconnect = ::armDisconnect, disarmDisconnect = ::disarmDisconnect)
                        code = streaming.status
                        errorMessage = streaming.message
                        end = if (code == 200) InvocationStatus.SUCCESS else InvocationStatus.ERROR
                        completed = streaming.complete
                    }
                }
            } catch (error: Exception) {
                if (error is CancellationException || error is ClientDisconnected) throw error
                ensureLive(id)
                val failure = error as? GatewayFailure ?: GatewayFailure(if (error is IllegalArgumentException) 400 else 502,
                    error.message ?: "Generation failed")
                code = failure.status
                end = InvocationStatus.ERROR
                errorMessage = failure.message
                if (!call.response.isCommitted && receiver?.detached != true) {
                    disconnect?.dispose()
                    if (failure.retryAfter != null) call.response.header(HttpHeaders.RetryAfter, failure.retryAfter.toString())
                    val payload = clientError(protocol, failure)
                    if (capturesOn) clientResponse = capturedJson(payload)
                    call.json(payload, code)
                    trace.observeClientResponse(payload)
                }
            }
        } catch (cancelled: CancellationException) {
            interrupted()
            throw cancelled
        } catch (_: ClientDisconnected) {
            interrupted()
        } finally {
            val completedMs = trace.durationMs
            disconnect?.dispose()
            receiver?.finish()
            if (receiver?.detached == true) {
                if (!isLive(id)) trace.event("本地服务已停止", "已停止继续接收")
                val failure = errorMessage?.takeIf { code != 499 && code != 200 }?.let { "HTTP $code $it" }
                interrupted()
                if (code == 499 && failure != null) errorMessage = "Client disconnected · $failure"
            }
            if (response?.skippedAudio == true) {
                logs.log("HTTP", "[${trace.record.id}] OpenAI 接口暂不支持音频输出，已略过内联音频。", LogLevel.WARN)
            }
            val captured = capture
            withContext(NonCancellable) {
                if (capturesOn && captured == null) captures.discardStage(trace.record.id)
                val raw = clientResponse ?: captured?.clientRaw?.text().orEmpty()
                val saved = completed && (code == 200 || code == 499 && receiver != null) &&
                    captured?.replay?.complete(trace.record.delivery, raw) == true
                val captureId = if (captured != null) runCatching {
                    val last = captured.lastRound
                    val summary = CaptureSummary(id = trace.record.id, invocationId = trace.record.id, category = CaptureCategory.CHAT,
                        method = "POST", clientPath = safePath, protocolKind = protocol.label, model = trace.record.model,
                        apiKeyId = key.id, keyVersion = key.version ?: key.id, delivery = trace.record.delivery,
                        responseSaved = saved, hasTools = captured.replay.hasTools,
                        responseTruncated = raw.endsWith(TRUNCATION),
                        accountLabel = trace.record.accountLabel, stream = trace.record.stream, httpStatus = code,
                        durationMs = completedMs, errorMessage = errorMessage?.let(DiagnosticRedaction::sanitize)?.takeUtf16Safe(2048))
                    captures.saveStaged(CapturedTraffic(summary = summary, clientRequestHeaders = captured.headers,
                        upstreamWireBody = last?.wireBody.orEmpty(), upstreamRawResponse = last?.rawResponse.orEmpty(),
                        upstreamRounds = captured.allRounds, upstreamChunks = captured.upstreamChunks,
                        upstreamMergedResponse = capturedJson(response?.mergedGemini()),
                        clientRawResponse = raw, clientChunks = captured.clientChunks,
                        clientMergedResponse = clientResponse ?: capturedJson(response?.clientResponse())), captured.wireBodies)
                }.onFailure { logs.log("Capture", "请求与响应数据保存失败（${it.javaClass.simpleName}）", LogLevel.WARN) }.getOrNull() else null
                if (saved && captureId != null) {
                    trace.update { it.copy(responseSaved = true) }
                    if (code == 499) trace.event("响应已保存", "客户端断开后已收全响应")
                }
                trace.finish(end, code, errorMessage, captureId, response?.groundingSources ?: 0, completedMs)
                if (end != InvocationStatus.SUCCESS) logs.log("Request", "[${trace.record.id.take(6)}] HTTP $code $errorMessage", LogLevel.WARN)
            }
        }
    }

    private data class StreamOutcome(val status: Int, val message: String?, val complete: Boolean)

    private suspend fun streamGeneration(
        call: ApplicationCall, id: Long, protocol: ApiProtocol, delivery: Delivery, spec: ModelSpec, wire: JsonArray, catalog: Catalog,
        trace: InvocationTrace, capture: RequestCapture?, conversion: ResponseConversion,
        armDisconnect: () -> Unit, disarmDisconnect: () -> Unit,
    ): StreamOutcome {
        var failure: GatewayFailure? = null
        var terminalDelivered = false
        var upstreamComplete = false
        val messages = StreamBufferPool.shared.Queue(streamBufferLimitBytes)
        try {
            coroutineScope {
                val producer = launch {
                    try {
                        val emit = messages::send
                        upstream.generate(spec, wire, catalog, trace, capture) { conversion.accept(it, emit) }
                        conversion.checkGeneration()
                    } catch (error: CancellationException) {
                        // A cancelled child does not cancel its parent. Never report that as a clean EOF.
                        messages.close(GatewayFailure(499, error.message ?: "请求已取消"))
                        throw error
                    } catch (error: Exception) {
                        messages.close(error as? GatewayFailure ?: GatewayFailure(502, error.message ?: "Generation failed"))
                    } finally {
                        messages.close()
                    }
                }
                try {
                    val config = state.snapshot.config
                    val fromTunnel = isFromLocalTunnel(call)
                    val preHeaderKeepaliveMs =
                        if (fromTunnel && config.tunnelPreHeaderKeepalive && ssePreHeaderKeepaliveMs > 0L) {
                            ssePreHeaderKeepaliveMs
                        } else 0L

                    // Keep the real HTTP error until the first tunnel heartbeat, for SSE and JSON streams.
                    val first = messages.receive(preHeaderKeepaliveMs)
                    val committedEarly = first == StreamRead.TimedOut
                    if (first is StreamRead.Failed) throw first.error
                    val finishImmediately = first == StreamRead.End
                    var firstEvent = (first as? StreamRead.Frame)?.event
                    val immediateFinish = if (finishImmediately) {
                        disarmDisconnect()
                        ensureLive(id)
                        buildList { conversion.finish(::add) }.ifEmpty { throw GatewayFailure(502, "上游响应为空。") }
                    } else emptyList()
                    ensureLive(id)
                    messages.overflow?.let { throw it }
                    val contentType = if (delivery == Delivery.SSE) ContentType.Text.EventStream else ContentType.Application.Json
                    call.response.header("X-Accel-Buffering", "no")
                    val receiver = capture?.receiver
                    val owner = currentCoroutineContext().job
                    var started = false
                    var finished = false
                    suspend fun consume(channel: ByteWriteChannel?) {
                        started = true
                        suspend fun deliver(block: suspend ByteWriteChannel.() -> Unit) {
                            if (channel == null || receiver?.detached == true) return
                            try { block(channel) } catch (error: Exception) {
                                currentCoroutineContext().ensureActive()
                                if (error !is IOException && error !is CancellationException || receiver?.disconnect() != true) throw error
                            }
                        }
                        var any = false
                        var arrayStarted = false
                        suspend fun framing(frame: String) {
                            deliver { writeFrame(frame) }
                            capture?.clientRaw?.append(frame)
                            receiver?.clientProgress(capture.clientRaw)
                        }
                        if (delivery == Delivery.JSON_ARRAY) framing("[")
                        // Heartbeats affect JSON delimiters, never usage, first content or capture samples.
                        suspend fun keepalive() {
                            if (receiver?.detached == true) return
                            if (delivery == Delivery.SSE) {
                                deliver { writeFrame(": keepalive\n\n") }
                            } else {
                                val empty = JSON_PULSE
                                framing((if (arrayStarted) "," else "") + empty)
                                arrayStarted = true
                            }
                        }
                        suspend fun write(event: OutputEvent) {
                            ensureLive(id)
                            if (event.event != null && retainedJsonBytes(event.body, RESPONSE_WRITE_SLICE.toLong()) > RESPONSE_WRITE_SLICE) {
                                // A Responses terminal event repeats the complete output. Stream
                                // large strings directly instead of materializing a second SSE body.
                                deliver {
                                    writeWithDeadline {
                                        runInterruptible(Dispatchers.IO) {
                                            val output = toOutputStream().writer().buffered(RESPONSE_WRITE_SLICE)
                                            output.write("event: ${event.event}\ndata: ")
                                            writeJsonParts(event.body, output::write, largeStrings = true,
                                                depthLimit = MAX_JSON_NESTING_DEPTH + 32)
                                            output.write("\n\n")
                                            output.flush()
                                        }
                                    }
                                }
                                capture?.typedChunk(event)
                            } else {
                                val json = event.body.toString()
                                val payload = if (delivery == Delivery.SSE) event.sse(json)
                                else (if (arrayStarted) "," else "") + json
                                deliver { writeFrame(payload) }
                                capture?.clientChunk(payload, json)
                            }
                            receiver?.clientProgress(capture.clientRaw)
                            if (capture?.clientRaw?.truncated == false) capture.replay.accept(event.body, event.event)
                            trace.observeClientResponse(event.body)
                            any = true
                            arrayStarted = true
                        }
                        suspend fun writeStreamEvent(event: OutputEvent) {
                            val terminal = delivery == Delivery.SSE && event.isTerminal(protocol)
                            val watchRemainingUpstream = terminal && protocol == ApiProtocol.GEMINI
                            if (terminal) {
                                // Pause callback strictly across the terminal flush so a loopback close cannot race before terminalDelivered is set.
                                ensureLive(id)
                                disarmDisconnect()
                            }
                            write(event)
                            if (terminal && receiver?.detached != true) {
                                receiver?.endTransport()
                                terminalDelivered = true
                                if (watchRemainingUpstream) {
                                    // Re-arm immediately so a hanging upstream still cancels on peer close while preserving 200.
                                    armDisconnect()
                                    ensureLive(id)
                                }
                            }
                        }
                        if (committedEarly) {
                            ensureLive(id)
                            keepalive()
                        }
                        if (!finishImmediately) {
                            firstEvent?.let { writeStreamEvent(it) }
                            firstEvent = null
                            while (true) {
                                // Pre-header keepalive pulses ONLY until the first real event arrives (`!any`);
                                // once real output starts, mid-stream heartbeats are governed strictly by `config.sseKeepalive`.
                                val waitKeepaliveMs =
                                    if (sseKeepaliveIntervalMs > 0L &&
                                        (config.sseKeepalive || (committedEarly && !any))
                                    ) sseKeepaliveIntervalMs else 0L
                                when (val message = messages.receive(waitKeepaliveMs)) {
                                    StreamRead.TimedOut -> {
                                        ensureLive(id)
                                        keepalive()
                                    }
                                    StreamRead.End -> break
                                    is StreamRead.Failed -> {
                                        failure = message.error
                                        break
                                    }
                                    is StreamRead.Frame -> writeStreamEvent(message.event)
                                }
                            }
                        }
                        // A Gemini client can close after STOP while usage frames
                        // are still pending. Keep HTTP 200 without offering a partial replay.
                        upstreamComplete = failure == null
                        disarmDisconnect()
                        ensureLive(id)
                        val error = failure
                        if (error != null) {
                            if (receiver?.detached == true) {
                                finished = true
                                return
                            }
                            conversion.streamError(error) { write(it) }
                        } else if (!finishImmediately) {
                            conversion.finish { writeStreamEvent(it) }
                            if (committedEarly && !any) {
                                val emptyError = GatewayFailure(502, "上游响应为空。")
                                failure = emptyError
                                conversion.streamError(emptyError) { write(it) }
                            }
                        } else {
                            for (event in immediateFinish) writeStreamEvent(event)
                        }
                        if (delivery == Delivery.JSON_ARRAY) {
                            framing("]")
                            if (failure == null && receiver?.detached != true) {
                                receiver?.endTransport()
                                terminalDelivered = true
                            }
                        } else if (protocol == ApiProtocol.OPENAI) {
                            framing("data: [DONE]\n\n")
                        } else if (protocol == ApiProtocol.INTERACTIONS) {
                            framing("event: done\ndata: [DONE]\n\n")
                        }
                        finished = true
                    }
                    if (receiver?.detached == true) consume(null)
                    else try {
                        writingResponse {
                            call.respondBytesWriter(contentType, HttpStatusCode.OK) {
                                if (receiver == null) consume(this)
                                else withContext(owner) { consume(this@respondBytesWriter) }
                            }
                        }
                    } catch (error: Exception) {
                        currentCoroutineContext().ensureActive()
                        if (error !is ClientDisconnected && error !is CancellationException ||
                            started && !finished || receiver?.disconnect() != true) throw error
                        if (!started) consume(null)
                    }
                } finally {
                    producer.cancel()
                    messages.cancel()
                    withContext(NonCancellable) { producer.cancelAndJoin() }
                }
            }
        } catch (error: ClientDisconnected) {
            messages.overflow?.let { throw it }
            if (!terminalDelivered || failure != null || !isLive(id)) throw error
        } catch (cancelled: CancellationException) {
            if (!terminalDelivered || failure != null || !isLive(id)) throw cancelled
        } finally {
            messages.overflow?.let {
                logs.log("HTTP", "[${trace.record.id}] 响应缓冲超限，当前请求 ${it.requestBytes} B，全部请求 ${it.totalBytes} B，新增 ${it.incomingBytes} B", LogLevel.WARN)
            }
        }
        if (!isLive(id)) throw CancellationException("本地服务已停止。")
        if (!terminalDelivered) currentCoroutineContext().ensureActive()
        if (failure == null) conversion.commitSignatures()
        return StreamOutcome(failure?.status ?: 200, failure?.message, upstreamComplete && failure == null)
    }

    private fun isLive(id: Long): Boolean = id == generation && status.value != GatewayPhase.STOPPED

    private fun OutputEvent.isTerminal(protocol: ApiProtocol): Boolean = when (protocol) {
        ApiProtocol.GEMINI -> !body["candidates"][0]["finishReason"].text.isNullOrBlank() ||
            body["promptFeedback"].promptBlockReason != null
        ApiProtocol.RESPONSES -> event in setOf("response.completed", "response.incomplete", "response.failed")
        ApiProtocol.INTERACTIONS -> event == "interaction.completed" || event == "error"
        else -> !body["choices"][0]["finish_reason"].text.isNullOrBlank()
    }

    private suspend fun ensureLive(id: Long) {
        currentCoroutineContext().ensureActive()
        if (id != generation) throw CancellationException("本地服务已停止。")
    }

    private suspend fun writingResponse(write: suspend () -> Unit) {
        try { write() } catch (error: IOException) {
            if (error is ClientDisconnected) throw error
            throw ClientDisconnected(error)
        }
    }

    private suspend fun ByteWriteChannel.writeFrame(frame: String) = writeWithDeadline {
        // Bound each write so CIO can apply backpressure before the entire response is queued.
        var start = 0
        while (start < frame.length) {
            var end = minOf(frame.length, start + RESPONSE_WRITE_SLICE)
            if (end < frame.length && frame[end - 1].isHighSurrogate() && frame[end].isLowSurrogate()) end--
            writeStringUtf8(frame.substring(start, end))
            flush()
            closedCause?.let { throw ClientDisconnected(it) }
            start = end
        }
    }

    private suspend fun ByteWriteChannel.writeWithDeadline(write: suspend ByteWriteChannel.() -> Unit) {
        try {
            withTimeout(30_000) { write() }
        } catch (error: TimeoutCancellationException) {
            throw ClientDisconnected(error)
        } catch (error: IOException) {
            if (error is ClientDisconnected) throw error
            throw ClientDisconnected(error)
        }
    }

    private fun validateRequestHeaders(call: ApplicationCall): Long? {
        val headers = call.request.headers
        var bytes = 2
        for ((name, values) in headers.entries()) {
            val fieldBytes = name.toByteArray().size + 4
            for (value in values) {
                bytes += fieldBytes + value.toByteArray().size
                if (bytes > REQUEST_HEADER_LIMIT) throw GatewayFailure(431, "Request headers exceed 64 KiB")
            }
        }
        if (headers.getAll(HttpHeaders.Host).orEmpty().size != 1) throw GatewayFailure(400, "Expected one Host header")
        if (headers.getAll(HttpHeaders.Origin).orEmpty().size > 1) throw GatewayFailure(400, "Multiple Origin headers are not allowed")
        val lengths = headers.getAll(HttpHeaders.ContentLength).orEmpty()
        val encodings = headers.getAll(HttpHeaders.TransferEncoding).orEmpty()
        if (lengths.size > 1 || encodings.size > 1 || lengths.isNotEmpty() && encodings.isNotEmpty()) {
            throw GatewayFailure(400, "Ambiguous request body framing")
        }
        if (encodings.any { !it.equals("chunked", true) }) throw GatewayFailure(400, "Unsupported Transfer-Encoding")
        val length = lengths.singleOrNull()?.let { raw ->
            if (raw.isEmpty() || raw.any { it !in '0'..'9' }) throw GatewayFailure(400, "Invalid Content-Length")
            raw.toLongOrNull() ?: throw GatewayFailure(400, "Invalid Content-Length")
        }
        if (length != null && length > REQUEST_BODY_LIMIT) throw GatewayFailure(413, "Request body exceeds 32 MB")
        val expectations = headers.getAll(HttpHeaders.Expect).orEmpty()
        if (expectations.size > 1 || expectations.any { !it.equals("100-continue", true) }) {
            throw GatewayFailure(417, "Unsupported Expect header")
        }
        return length
    }

    private class RequestBody : ByteArrayOutputStream() {
        fun open() = ByteArrayInputStream(buf, 0, count)
        fun exceedsNestingDepth(maxDepth: Int = MAX_JSON_NESTING_DEPTH): Boolean =
            exceedsJsonNestingDepth(buf, count, maxDepth)
    }

    private suspend fun readRequest(call: ApplicationCall, length: Long?, captureId: String?, receiver: ReplayReceiver?): JsonObject {
        val body = readBody(call, length)
        if (captureId != null) {
            try {
                val staged = body.open().use { captures.stageRequest(captureId, it, body.size()) }
                if (staged) receiver?.retain(body.size().toLong()) else receiver?.cannotSave()
            } catch (error: IOException) {
                receiver?.cannotSave()
                logs.log("Capture", "原始请求保存失败（${error.javaClass.simpleName}）", LogLevel.WARN)
            }
        }
        if (body.exceedsNestingDepth()) {
            throw GatewayFailure(400, "JSON nesting depth exceeds limit")
        }
        return try {
            val decoded = body.open().use { gatewayJson.decodeFromStream<JsonObject>(it) }
            sanitizeJsonLoneSurrogates(decoded) as JsonObject
        } catch (_: IllegalArgumentException) {
            throw GatewayFailure(400, "Request body must be a JSON object")
        }
    }

    private suspend fun readBody(call: ApplicationCall, length: Long?): RequestBody {
        return try {
            withTimeout(30_000) {
                val channel = call.receiveChannel()
                val result = RequestBody()
                val bytes = ByteArray(65536)
                while (true) {
                    val read = channel.readAvailable(bytes, 0, bytes.size)
                    if (read < 0) break
                    if (read > REQUEST_BODY_LIMIT - result.size()) throw GatewayFailure(413, "Request body exceeds 32 MB")
                    if (read > 0) result.write(bytes, 0, read)
                }
                if (length != null && length != result.size().toLong()) throw GatewayFailure(400, "Incomplete request body")
                result
            }
        } catch (_: TimeoutCancellationException) {
            throw GatewayFailure(408, "Request read timed out")
        } catch (error: IOException) {
            throw ClientDisconnected(error)
        }
    }

    private suspend fun captureControl(port: Int, method: String, path: String, protocol: ApiProtocol, status: Int, json: JsonElement) {
        if (!state.snapshot.config.saveCaptures || boundPort != port) return
        val response = capturedJson(json)
        captures.save(CapturedTraffic(CaptureSummary(UUID.randomUUID().toString(), category = CaptureCategory.CONTROL,
            method = method, clientPath = path, protocolKind = protocol.label, httpStatus = status), clientRawResponse = response, clientMergedResponse = response))
    }

    private fun authenticatedKey(call: ApplicationCall, queryKey: String?, config: GatewayConfig): LocalAccessKey? {
        val keys = config.accessKeys
        if (keys.isEmpty()) {
            if (config.allowLan || config.cloudflareTunnelEnabled ||
                !isLoopbackIpAddress(call.request.local.localAddress) ||
                !isLoopbackIpAddress(call.request.local.remoteAddress) || isFromLocalTunnel(call)
            ) return null
            return LocalAccessKey(LocalAccessKey.LOCAL, "本机免密", "", false)
        }
        val headers = call.request.headers
        for (header in headers.getAll(HttpHeaders.Authorization).orEmpty()) {
            if (header.startsWith("Bearer ", true)) keys.matchingKey(header.substring(7))?.let { return it }
        }
        for (name in listOf("x-api-key", "x-goog-api-key")) {
            for (value in headers.getAll(name).orEmpty()) keys.matchingKey(value)?.let { return it }
        }
        return keys.matchingKey(queryKey)
    }

    private fun isFromLocalTunnel(call: ApplicationCall): Boolean {
        if (!isLoopbackIpAddress(call.request.local.remoteAddress)) return false
        val provided = call.request.headers[TUNNEL_ORIGIN_HEADER]?.trim() ?: return false
        return java.security.MessageDigest.isEqual(
            tunnelOriginToken.toByteArray(Charsets.UTF_8),
            provided.toByteArray(Charsets.UTF_8),
        )
    }

    private fun diagnosticField(value: String, limit: Int): String = DiagnosticRedaction.sanitize(value.takeUtf16Safe(limit * 2))
        .filterNot(Char::isISOControl).takeUtf16Safe(limit)

    private fun allowCrossOrigin(
        call: ApplicationCall,
        port: Int,
        allowLan: Boolean,
        allowIpv6Loopback: Boolean,
        hasApiKey: Boolean,
    ): Boolean {
        val localIp = call.request.local.localAddress
        val remoteIp = call.request.local.remoteAddress
        val localV6 = parseIPv6Address(localIp)
        val remoteV6 = parseIPv6Address(remoteIp)
        if (localV6 != null || remoteV6 != null) {
            if (!allowIpv6Loopback) throw GatewayFailure(403, "IPv6 access is disabled")
            if ((localV6 != null && !localV6.isLoopbackAddress) || (remoteV6 != null && !remoteV6.isLoopbackAddress)) {
                throw GatewayFailure(403, "Only IPv6 loopback is allowed")
            }
        }
        if (!allowLan && (!isLoopbackIpAddress(localIp) || !isLoopbackIpAddress(remoteIp))) {
            throw GatewayFailure(403, "Only loopback connections are allowed")
        }
        val host = call.request.headers[HttpHeaders.Host]?.lowercase() ?: throw GatewayFailure(400, "Missing Host header")
        val config = state.snapshot.config
        val activeName = lanNameStatus.value.hostname?.takeIf {
            config.mdnsEnabled && it == config.lanHostLabel + ".local" && phase.value == GatewayPhase.RUNNING
        }
        if (!isAllowedLocalHost(host, port, allowLan, allowIpv6Loopback, activeName)) {
            throw GatewayFailure(403, if (allowLan) "Host is not allowed" else "Only loopback hosts are allowed")
        }
        val origin = call.request.headers[HttpHeaders.Origin]
        val site = call.request.headers["sec-fetch-site"]?.lowercase()
        if (origin == null && site !in setOf("same-site", "cross-site")) return false
        val expectedHost = if (port == 80) host.removeSuffix(":80") else host
        if (origin.equals("http://$expectedHost", true)) return false
        if (!hasApiKey || origin.isNullOrBlank()) {
            throw GatewayFailure(403, "Cross-origin request denied")
        }
        return true
    }

    private suspend fun ApplicationCall.json(value: JsonElement, status: Int = 200) {
        writingResponse {
            respondBytesWriter(ContentType.Application.Json, HttpStatusCode.fromValue(status)) {
                writeWithDeadline {
                    runInterruptible(Dispatchers.IO) {
                        val output = toOutputStream().writer().buffered(RESPONSE_WRITE_SLICE)
                        writeJsonParts(value, output::write)
                        output.flush()
                    }
                }
            }
        }
    }
}

private fun Throwable.isBindException(): Boolean = generateSequence(this) { it.cause }.take(8).any { it is BindException }

private fun parseIPv6Address(raw: String): Inet6Address? {
    val trimmed = raw.trim().removePrefix("[").removeSuffix("]").substringBefore('%')
    if (':' !in trimmed || !trimmed.all { it in '0'..'9' || it in 'a'..'f' || it in 'A'..'F' || it == ':' || it == '.' }) {
        return null
    }
    return runCatching { InetAddress.getByName(trimmed) as? Inet6Address }.getOrNull()
}

internal fun isLoopbackIpAddress(raw: String): Boolean {
    val trimmed = raw.trim().removePrefix("[").removeSuffix("]").substringBefore('%')
    if (trimmed.isEmpty()) return false
    if (':' in trimmed) {
        if (!trimmed.all { it in '0'..'9' || it in 'a'..'f' || it in 'A'..'F' || it == ':' || it == '.' }) return false
        return runCatching { InetAddress.getByName(trimmed).isLoopbackAddress }.getOrDefault(false)
    }
    val parts = trimmed.split('.')
    if (parts.size != 4) return false
    for (i in 0..3) {
        val part = parts[i]
        if (part.isEmpty() || part.length > 3 || (part.length > 1 && part[0] == '0')) return false
        if (!part.all { it in '0'..'9' }) return false
        val value = part.toIntOrNull() ?: return false
        if (value !in 0..255) return false
        if (i == 0 && value != 127) return false
    }
    return true
}

internal fun isAllowedLocalHost(
    host: String, port: Int, allowLan: Boolean, allowIpv6Loopback: Boolean = true, publishedHost: String? = null,
): Boolean {
    val portSuffix = ":$port"
    val hostname = when {
        host.endsWith(portSuffix) -> host.removeSuffix(portSuffix)
        port == 80 -> host
        else -> return false
    }
    if (hostname == "localhost" || hostname == "127.0.0.1") return true
    if (hostname == "[::1]") return allowIpv6Loopback
    if (!allowLan) return false
    if (publishedHost != null && hostname.all { it.code < 128 } &&
        hostname.removeSuffix(".").lowercase() == publishedHost) return true
    return isPrivateLanIPv4(hostname)
}

fun isPrivateLanIPv4(host: String): Boolean {
    val parts = host.split('.')
    if (parts.size != 4) return false
    val octets = IntArray(4)
    for (i in 0..3) {
        val part = parts[i]
        if (part.isEmpty() || part.length > 3 || (part.length > 1 && part[0] == '0')) return false
        if (!part.all { it in '0'..'9' }) return false
        val value = part.toIntOrNull() ?: return false
        if (value !in 0..255) return false
        octets[i] = value
    }
    val a = octets[0]
    val b = octets[1]
    return a == 10 ||
        (a == 172 && b in 16..31) ||
        (a == 192 && b == 168) ||
        (a == 169 && b == 254) ||
        (a == 100 && b in 64..127)
}
