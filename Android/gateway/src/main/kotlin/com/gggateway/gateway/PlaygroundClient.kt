package com.gggateway.gateway

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.async
import kotlinx.coroutines.awaitAll
import kotlinx.coroutines.awaitCancellation
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.delay
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import kotlinx.coroutines.suspendCancellableCoroutine
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.Semaphore
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.sync.withPermit
import kotlinx.coroutines.withContext
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import okhttp3.Call
import okhttp3.Callback
import okhttp3.ConnectionPool
import okhttp3.CookieJar
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.Response
import java.io.IOException
import java.io.InputStream
import java.time.Instant
import java.time.ZoneId
import java.time.format.DateTimeFormatter
import java.util.Locale
import java.util.UUID
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.TimeUnit
import javax.net.SocketFactory
import kotlin.coroutines.resumeWithException
import kotlin.math.ceil

class PlaygroundClient(
    private val state: GatewayState,
    private val signer: AccountSigner,
    private val logs: RuntimeLogStore,
    private val captures: RawTrafficStore,
    private val rpcBase: String = Playground.RPC,
    private val onRegionPaused: (suspend (String) -> Unit)? = null,
    private val socketFactory: SocketFactory? = null,
) {
    private val connectionPool = ConnectionPool()
    internal val http = OkHttpClient.Builder().connectionPool(connectionPool).cookieJar(CookieJar.NO_COOKIES)
        .apply { socketFactory?.let(::socketFactory) }
        .followRedirects(false).followSslRedirects(false).retryOnConnectionFailure(false)
        .connectTimeout(15, TimeUnit.SECONDS).writeTimeout(300, TimeUnit.SECONDS).readTimeout(1_800, TimeUnit.SECONDS)
        .callTimeout(1_800, TimeUnit.SECONDS).pingInterval(30, TimeUnit.SECONDS)
        .eventListenerFactory { call ->
            call.request().tag(UpstreamTimings::class.java) ?: newTimings()
        }.build()

    private fun newTimings() = UpstreamTimings(onRelease = { evictIfPaused() })

    private fun evictIfPaused() {
        if (!enabled || state.snapshot.regionPause != null) {
            connectionPool.evictAll()
        }
    }

    internal val metadataClient = http.newBuilder()
        .writeTimeout(12, TimeUnit.SECONDS)
        .readTimeout(12, TimeUnit.SECONDS)
        .callTimeout(12, TimeUnit.SECONDS)
        .build()
    private class ActiveCall(val accountId: String) {
        @Volatile var accountCancelled = false
    }

    private class AccountUnavailable : Exception()

    private val active = ConcurrentHashMap<Call, ActiveCall>()
    @Volatile var enabled = false
        private set

    fun enable() { enabled = true }
    suspend fun stop() {
        enabled = false
        tierReads.clear()
        catalogReads.clear()
        withContext(NonCancellable + cleanupDispatcher) {
            active.keys.forEach { runCatching { it.cancel() } }
            http.connectionPool.evictAll()
        }
    }

    suspend fun cancelAllForRegion() {
        tierReads.clear()
        catalogReads.clear()
        withContext(NonCancellable + cleanupDispatcher) {
            active.keys.forEach { runCatching { it.cancel() } }
            http.connectionPool.evictAll()
        }
    }

    private val enableLock = Mutex()

    // A re-enable must not start a new generation between publishing the
    // disabled state and marking the old calls as cancelled.
    suspend fun setAccountEnabled(id: String, enabled: Boolean) = enableLock.withLock {
        state.updateAccount(id) { it.copy(enabled = enabled) }
        if (!enabled) cancelAccount(id)
    }

    fun cancelAccount(account: String) {
        tierReads.keys.removeIf { it.first == account }
        catalogReads.keys.removeIf { it.first == account }
        val toCancel = ArrayList<Call>()
        active.forEach { (call, request) ->
            if (request.accountId == account) {
                request.accountCancelled = true
                toCancel.add(call)
            }
        }
        cancelCallsOffMain(toCancel)
    }

    internal fun catalog(): Catalog = Catalog.merge(
        state.snapshot.accounts.filter { signer.supportsAccount(it) && !signer.isEditing(it.id) },
    )

    suspend fun refreshAll() = coroutineScope {
        val semaphore = Semaphore(4)
        state.snapshot.accounts.filter { it.enabled && it.signedIn && signer.supportsAccount(it) && !signer.isEditing(it.id) }.map { account ->
            async { semaphore.withPermit { refresh(account.id) } }
        }.awaitAll()
    }

    // A login revision separates replacements. Within that revision, a slow
    // startup or post-login probe must not replace a more recent observation.
    private val tierReads = ConcurrentHashMap<Pair<String, String>, Any>()
    private val catalogReads = ConcurrentHashMap<Pair<String, String>, Any>()

    suspend fun refresh(id: String, allowDisabled: Boolean = false): Boolean {
        if (!enabled || state.snapshot.regionPause != null) return false
        val account = state.account(id)?.takeIf {
            it.signedIn && (allowDisabled || it.enabled) && signer.supportsAccount(it) && !signer.isEditing(id)
        } ?: return false
        val key = id to account.revision
        val token = Any()
        catalogReads[key] = token
        var readingModels = false
        fun canPublish(current: Account) = enabled && state.snapshot.regionPause == null && catalogReads[key] === token &&
            current.authUser == account.authUser && current.verification == account.verification &&
            (!current.loginRequired || account.loginRequired) && (allowDisabled || current.enabled) && !signer.isEditing(id)
        try {
            readTier(account, allowDisabled = allowDisabled)
            val latest = currentAccount(account, allowDisabled)?.takeIf(::canPublish) ?: return false
            // Tier responses may have updated the session. Read it again for the next request.
            val session = signer.material(latest)
            readingModels = true
            val models = Catalog.parse(control(latest, session, "ListModels", allowDisabled = allowDisabled))
            var published = false
            state.updateAccount(id, account.revision) {
                if (!canPublish(it)) return@updateAccount it
                published = true
                it.copy(models = models)
            }
            if (published) logs.log("Upstream", "[${account.label}] 已载入 ${models.size} 个文本模型")
            return published
        } catch (error: CancellationException) {
            throw error
        } catch (error: Exception) {
            if (error is AccountUnavailable || error is RegionPaused || currentAccount(account, allowDisabled) == null) return false
            if (readingModels && error is UpstreamFailure && error.kind == UpstreamFailureKind.VERIFICATION) {
                state.updateAccount(id, account.revision) {
                    if (canPublish(it)) it.copy(verification = error.message) else it
                }
            }
            logs.log("Upstream", "[${account.label}] 模型目录加载失败：${error.message}", LogLevel.WARN)
            return false
        } finally {
            catalogReads.remove(key, token)
        }
    }

    suspend fun probeTier(id: String): AccountTier {
        if (state.snapshot.regionPause != null) return AccountTier.UNKNOWN
        val account = state.account(id)?.takeIf {
            it.signedIn && signer.supportsAccount(it) && !signer.isEditing(id)
        } ?: return AccountTier.UNKNOWN
        return try {
            readTier(account, allowDisabled = true, requireEnabled = false)
        } catch (error: CancellationException) {
            throw error
        } catch (error: Exception) {
            if (error is AccountUnavailable || error is RegionPaused || currentAccount(account, allowDisabled = true) == null) {
                return AccountTier.UNKNOWN
            }
            logs.log("Upstream", "[${account.label}] 账号等级检测失败：${error.message}", LogLevel.WARN)
            AccountTier.UNKNOWN
        }
    }

    private suspend fun readTier(
        account: Account, signed: SessionMaterial? = null, allowDisabled: Boolean = false, requireEnabled: Boolean = true,
    ): AccountTier {
        val key = account.id to account.revision
        val token = Any()
        tierReads[key] = token
        fun canPublish(current: Account) = (enabled || !requireEnabled) && state.snapshot.regionPause == null && tierReads[key] === token &&
            current.authUser == account.authUser && current.loginRequired == account.loginRequired &&
            current.verification == account.verification && (allowDisabled || current.enabled) && !signer.isEditing(account.id)
        try {
            val session = signed ?: signer.material(account, allowOffline = !requireEnabled)
            val tier = fetchAccountTier(account, session, allowDisabled, requireEnabled)
            if (tier == AccountTier.UNKNOWN) return tier
            var applied = false
            state.updateAccount(account.id, account.revision) {
                if (!canPublish(it) || it.tier != account.tier) return@updateAccount it
                applied = true
                it.copy(tier = tier, loginRequired = false)
            }
            if (!applied) return AccountTier.UNKNOWN
            logs.log("Upstream", "[${account.label}] 检测到等级：${tier.label}")
            return tier
        } catch (error: UpstreamFailure) {
            // Generation failures are handled by the invocation's own policy.
            if (signed == null && error.kind == UpstreamFailureKind.VERIFICATION) {
                state.updateAccount(account.id, account.revision) {
                    if (canPublish(it)) it.copy(verification = error.message) else it
                }
            }
            throw error
        } finally {
            tierReads.remove(key, token)
        }
    }

    private suspend fun fetchAccountTier(
        account: Account,
        session: SessionMaterial,
        allowDisabled: Boolean = false,
        requireEnabled: Boolean = true,
    ): AccountTier = try {
        val result = control(account, session, "GetAiStudioBenefitTier", allowDisabled = allowDisabled, requireEnabled = requireEnabled)
        AccountTier.parseBenefitTier(result).also { tier ->
            if (tier == AccountTier.UNKNOWN) {
                val diagnostics = currentCoroutineContext()[UpstreamDiagnostics] ?: UpstreamDiagnostics(logs, account.id)
                diagnostics.warn("GetAiStudioBenefitTier 返回了无法识别的账号等级，沿用已有等级")
            }
        }
    } catch (error: UpstreamFailure) {
        if (error.kind == UpstreamFailureKind.VERIFICATION) throw error
        val diagnostics = currentCoroutineContext()[UpstreamDiagnostics] ?: UpstreamDiagnostics(logs, account.id)
        diagnostics.warn("GetAiStudioBenefitTier 返回 HTTP " + error.status + "，沿用已有等级")
        AccountTier.UNKNOWN
    } catch (error: Exception) {
        if (error is CancellationException || error is RegionPaused) throw error
        AccountTier.UNKNOWN
    }

    private suspend fun resolveTierIfUnknown(account: Account, session: SessionMaterial) {
        val current = currentAccount(account) ?: return
        if (current.tier != AccountTier.UNKNOWN) return
        readTier(current, signed = session)
    }

    private suspend fun control(
        account: Account,
        session: SessionMaterial,
        method: String,
        allowDisabled: Boolean = false,
        requireEnabled: Boolean = true,
    ): String {
        val started = System.nanoTime()
        return exchange(
            account,
            session,
            method,
            JsonArray(emptyList()),
            metadataClient,
            allowDisabled = allowDisabled,
            requireEnabled = requireEnabled,
        ) { call, response ->
            val raw = response.body?.byteStream()?.use { readBounded(it, 8 * 1024 * 1024) }.orEmpty()
            val durationMs = ((System.nanoTime() - started) / 1_000_000L).coerceAtLeast(0L)
            if (state.snapshot.config.saveCaptures) captures.save(CapturedTraffic(CaptureSummary(
                id = UUID.randomUUID().toString(), category = CaptureCategory.CONTROL, method = "POST",
                clientPath = "/\$rpc/MakerSuiteService/$method", protocolKind = ApiProtocol.DEBUG.label,
                model = method, accountLabel = account.label, httpStatus = response.code, durationMs = durationMs),
                clientRequestBody = "[]", upstreamRawResponse = raw, clientRawResponse = raw))
            requireSuccess(call, response, raw)
            acceptCookies(account, method, response, allowDisabled = allowDisabled, allowOffline = !requireEnabled)
            raw
        }
    }

    internal suspend fun generate(
        spec: ModelSpec, wire: JsonArray, catalog: Catalog, trace: InvocationTrace, capture: RequestCapture?,
        emit: suspend (GenerationChunk) -> Unit,
    ) {
        ensureEnabled()
        trace.enableQuotaTracking()
        val settings = state.snapshot.config
        val model = spec.model.name
        val now = System.currentTimeMillis()
        val snapshotAccounts = state.snapshot.accounts
        val unsupported = snapshotAccounts.filterNot(signer::supportsAccount).mapTo(HashSet()) { it.id }
        val catalogEntry = catalog.requestEntry(model)
        fun skipReason(account: Account, at: Long): String? = when {
            !account.enabled -> "已停用"
            !account.signedIn -> "未登录"
            account.loginRequired -> "需重新登录"
            signer.isEditing(account.id) -> "正在更新登录"
            account.id in unsupported || !signer.supportsAccount(account) -> "当前 WebView 不支持"
            account.verification != null -> "需要验证"
            else -> account.cooldown(model, at)?.let { "$model 冷却至 ${formatCooldownTime(it.until, at)}" }
                ?: if (!catalogEntry.acceptsRequest(account, catalog.usesDefaults, spec.thinking)) "不支持 $model" else null
        }
        for (acc in snapshotAccounts) {
            if (!acc.enabled || (!acc.signedIn && !acc.loginRequired)) continue
            skipReason(acc, now)?.let { trace.skipped(acc.label, it) }
        }
        val candidates = state.candidates(catalog, model, now, spec.thinking) { it in unsupported || signer.isEditing(it) }
        fun eligible(account: Account): Boolean = currentAccount(account)?.let {
            it.available && it.cooldown(model) == null && catalogEntry.acceptsRequest(it, catalog.usesDefaults, spec.thinking)
        } == true
        if (candidates.isEmpty()) throw unavailable(catalog, catalogEntry, model, spec.thinking)
        val digest = WireEncoder.contentDigest(wire)
        val promptSample = WireEncoder.promptSample(wire)
        var last: GatewayFailure? = null
        var freshConnection = false
        val policy = settings.retryPolicy
        var accountsUsed = 0
        var totalAttempts = 0
        for (candidate in candidates) {
            if (!policy.canAttempt(totalAttempts) || accountsUsed > 0 && !policy.canSwitch(accountsUsed)) break
            val account = candidate.takeIf(::eligible) ?: run {
                val latest = state.account(candidate.id) ?: candidate
                trace.skipped(candidate.label, skipReason(latest, System.currentTimeMillis()) ?: "账号状态已变更")
                continue
            }
            accountsUsed++
            var retries = 0
            trace.select(account, settings.routing)
            val diagnostics = UpstreamDiagnostics(logs, account.id, trace.record.id, account.revision)
            val continuation = OutputContinuation.create(spec.model, wire)
            var responseId: String? = null
            var cachedProof: String? = null
            var refreshed = false
            var reload = false
            var attempt = 0
            // Only a completed continuation may pass its uncommitted metadata to the next round.
            var carried = emptyList<GenerationChunk>()
            var carriedBytes = 0L
            while (true) {
                ensureEnabled()
                val continuingAtStart = continuation != null && continuation.number > 1
                if (!eligible(account)) {
                    if (continuingAtStart) throw GatewayFailure(503, "账号状态已变更，本次调用已停止。")
                    val latest = state.account(account.id) ?: account
                    trace.skipped(account.label, skipReason(latest, System.currentTimeMillis()) ?: "账号状态已变更")
                    break
                }
                var roundProduced = false
                var signing = true
                var retryAfterHint: Long? = null
                attempt++
                totalAttempts++
                try {
                    val reuseProof = continuingAtStart && cachedProof != null && !reload
                    var timing = newTimings()
                    timing.generation(totalAttempts, continuation?.number ?: 1, reload, signing = !reuseProof)
                    val proof = if (reuseProof) {
                        cachedProof!!
                    } else {
                        val begin = System.nanoTime()
                        val signed = withContext(diagnostics) {
                            val result = signer.sign(account, digest, reload, promptSample)
                            timing.checkingTier()
                            trace.signed((System.nanoTime() - begin) / 1_000_000L)
                            resolveTierIfUnknown(account, result.session)
                            result
                        }
                        cachedProof = signed.proof
                        signed.proof
                    }
                    signing = false
                    do {
                        timing.preparing()
                        var earlyUsage: Usage? = null
                        var accepted = (continuation?.number ?: 1) > 1
                        val pending = ArrayList(carried)
                        var metadataBytes = carriedBytes
                        var pendingFinish: GenerationChunk? = null
                        suspend fun flushPrelude() {
                            for (meta in pending) {
                                trace.observe(meta)
                                capture?.upstreamChunk(meta.gemini())
                                emit(meta)
                            }
                            pending.clear()
                            carried = emptyList()
                            carriedBytes = 0L
                            metadataBytes = 0L
                        }
                        ensureEnabled()
                        if (!eligible(account)) throw AccountUnavailable()
                        val request = (continuation?.request(wire) ?: wire).toMutableList()
                        request.setSlot(WireEncoder.PROOF, JsonPrimitive(proof))
                        if (continuation != null && continuation.number > 1) trace.continued(continuation.number, continuation.roundLimit)
                        val raw = capture?.beginRound(continuation?.number ?: 1, JsonArray(request))
                        val round = OutputRound(continuation, responseId)
                        try {
                            timing.readingSession()
                            val material = signer.material(account)
                            timing.preparing()
                            val body = JsonArray(request)
                            logs.log(
                                "Upstream",
                                "发起第 $attempt 次上游请求 account=[${account.label}] model=$model proofLen=${proof.length} sampleLen=${promptSample.length}",
                                LogLevel.DEBUG,
                            )
                            // After a transport failure the other idle sockets may also
                            // belong to the old network. Isolate only this failover call.
                            val client = if (freshConnection) {
                                freshConnection = false
                                http.newBuilder().connectionPool(ConnectionPool(0, 1, TimeUnit.SECONDS)).build()
                            } else http
                            exchange(
                                account, material, "GenerateContent", body, client, { eligible(account) },
                                receiver = capture?.receiver,
                                diagnostics = diagnostics, timing = timing, onTransportFailure = { freshConnection = true },
                            ) { call, response ->
                                retryAfterHint = retryAfterSeconds(response.header("Retry-After"))
                                if (!response.isSuccessful) {
                                    timing.readingBody()
                                    // A damaged error body must not turn a known 401/429/5xx into a disconnect.
                                    val error = response.body?.byteStream()?.let { input ->
                                        try {
                                            readBounded(input, 1024 * 1024, keepPartialOnError = true)
                                        } finally {
                                            currentCoroutineContext().ensureActive()
                                            ensureCallActive(call, account)
                                        }
                                    }.orEmpty()
                                    raw?.append(error)
                                    requireSuccess(call, response, error)
                                }
                                acceptCookies(account, "GenerateContent", response)
                                val tier = AccountTier.fromHeader(response.header("x-google-ai-studio-user-tier"))
                                if (tier != AccountTier.UNKNOWN) state.updateAccount(account.id, account.revision) {
                                    if (it.enabled && !signer.isEditing(account.id)) it.copy(tier = it.tier.mergingHeaderTier(tier)) else it
                                }
                                timing.readingBody()
                                val stream = response.body?.byteStream() ?: throw UnexpectedUpstreamResponse("上游响应为空。")
                                // Drain the round before deciding whether a later frame supplied a continuation checkpoint.
                                WireDecoder(retryAfterHint).consume(raw?.wrap(stream) ?: stream) { original ->
                                    ensureCallActive(call, account)
                                    val chunk = round.process(original)
                                    if (!accepted && (original.hasOutput || (original.usage?.total ?: 0) > 0)) {
                                        val liveAcc = state.account(account.id) ?: account
                                        trace.recordUpstreamCallAccepted(account.id, model, liveAcc.label, liveAcc.tier)
                                        accepted = true
                                    }
                                    if (!roundProduced && !chunk.commitsOutput) {
                                        chunk.usage?.let {
                                            earlyUsage = earlyUsage?.merge(it) ?: it
                                            trace.chargeEarlyUsage(it)
                                        }
                                        // Don't commit a failed attempt's prelude to a client or a subsequent account.
                                        if (chunk.finish != null) {
                                            pendingFinish = GenerationChunk(finish = chunk.finish, finishMessage = chunk.finishMessage,
                                                responseId = chunk.responseId)
                                        }
                                        if (chunk.parts.isNotEmpty() || chunk.hasMetadata || chunk.grounding != null) {
                                            val cap = 4L * 1024 * 1024
                                            metadataBytes += retainedJsonBytes(chunk.gemini(), cap) +
                                                (chunk.grounding?.let { retainedJsonBytes(it, cap) } ?: 0L)
                                            if (metadataBytes <= cap && pending.size < 256) {
                                                pending.add(chunk.copy(usage = null, finish = null, finishMessage = null))
                                            } else if (chunk.parts.isNotEmpty()) {
                                                throw NonRetryableFailure(502, "上游返回的前置签名过多。")
                                            }
                                        }
                                    } else {
                                        roundProduced = true
                                        if (pending.isNotEmpty()) flushPrelude()
                                        if (chunk.finish != null || chunk.promptBlocked) pendingFinish = null
                                        val outgoing = chunk.copy(usage = chunk.usage ?: earlyUsage)
                                        earlyUsage = null
                                        trace.observe(outgoing)
                                        capture?.upstreamChunk(outgoing.gemini())
                                        emit(outgoing)
                                    }
                                }
                            }
                        } finally {
                            if (raw != null) capture.finishRound(raw)
                        }
                        responseId = round.responseId
                        val next = round.next()
                        if (next == null) {
                            (round.lengthFinish() ?: pendingFinish)?.let { tail ->
                                roundProduced = true
                                flushPrelude()
                                val terminal = tail.copy(usage = tail.usage ?: earlyUsage ?: round.cumulativeUsage)
                                trace.observe(terminal)
                                capture?.upstreamChunk(terminal.gemini())
                                emit(terminal)
                            }
                            break
                        }
                        if (capture?.receiver?.endTransport() == true) {
                            throw CancellationException("客户端已断开，未继续续写。")
                        }
                        continuation?.advance(next, round.cumulativeUsage)
                        carried = pending
                        carriedBytes = metadataBytes
                        roundProduced = false
                        retryAfterHint = null
                        reload = false
                        timing = newTimings()
                        timing.generation(totalAttempts, continuation?.number ?: 1, refresh = false, signing = false)
                    } while (true)
                    currentCoroutineContext().ensureActive()
                    ensureEnabled()
                    if (currentAccount(account) == null) throw AccountUnavailable()
                    trace.recordQuotaRecovery(account.id, model)
                    state.updateAccount(account.id, account.revision, persist = false) {
                        if (it.enabled && !signer.isEditing(account.id)) it.copy(successes = saturatingIncrement(it.successes)) else it
                    }
                    return
                } catch (error: CancellationException) {
                    throw error
                } catch (error: Exception) {
                    currentCoroutineContext().ensureActive()
                    val detached = capture?.receiver?.endTransport() == true
                    if (error is ClientDisconnected || error is RegionPaused || error is StreamBufferOverflow || error is ResponseMergeOverflow) throw error
                    ensureEnabled()
                    val continuingOutput = continuation != null && continuation.number > 1
                    if (error is AccountUnavailable || currentAccount(account) == null) {
                        if (detached || roundProduced || continuingOutput) throw GatewayFailure(503, "账号状态已变更，本次调用已停止。")
                        val latest = state.account(account.id) ?: account
                        trace.skipped(account.label, skipReason(latest, System.currentTimeMillis()) ?: "账号状态已变更")
                        break
                    }
                    val failure = error as? GatewayFailure ?: classifyUpstreamTransportFailure(error, hadOutput = roundProduced)
                    if (failure.retryAfter == null) failure.retryAfter = retryAfterHint
                    trace.attemptFailed(account.label, failure.message.orEmpty().ifBlank { "HTTP ${failure.status}" })
                    if (failure is UpstreamFailure && failure.kind == UpstreamFailureKind.REGION) {
                        pauseForRegion()
                    }
                    last = failure
                    logs.log("Upstream", "[${account.label}] HTTP ${failure.status} ${failure.message}", LogLevel.WARN)
                    if (failure is UpstreamFailure && failure.kind == UpstreamFailureKind.INVALID_REQUEST) {
                        throw GatewayFailure(400, failure.message.orEmpty(), "INVALID_ARGUMENT", failure.retryAfter)
                    }
                    val cause = failure.retryCause(model, signing) ?: throw failure
                    if (cause == RetryCause.DAILY && failure is UpstreamFailure) {
                        val liveAcc = state.account(account.id) ?: account
                        trace.recordDailyQuotaHit(
                            accountId = account.id, upstreamModel = model,
                            hitRequests = failure.hitsDailyRequestLimit(model),
                            hitTokens = failure.hitsDailyTokenLimit(model),
                            accountLabel = liveAcc.label, tier = liveAcc.tier,
                        )
                    }
                    if (failure.status == 421) freshConnection = true
                    val action = policy.action(cause)
                    val canAttempt = policy.canAttempt(totalAttempts)
                    val canReplay = !detached && !roundProduced && canAttempt &&
                        !(continuingOutput && (cause == RetryCause.DAILY || signing))
                    val retryAfter = failure.retryAfter ?: retryAfterHint
                    val refresh = policy.refresh && !refreshed && cause == RetryCause.AUTH
                    if (canReplay && (refresh || settings.autoRetry && action.retry && retries < settings.retryCount)) {
                        val wait = policy.waitMs(if (refresh) 0 else settings.retryIntervalMs, retries + 1, retryAfter)
                        if (wait != null) {
                            delay(wait)
                            if (!eligible(account)) {
                                if (continuingOutput || !action.switch) throw failure
                                val latest = state.account(account.id) ?: account
                                trace.skipped(account.label, skipReason(latest, System.currentTimeMillis()) ?: "账号状态已变更")
                                break
                            }
                            reload = refresh
                            if (refresh) {
                                refreshed = true
                                trace.refreshSession(account.label)
                            } else {
                                retries++
                                trace.retry("${account.label} · 等待 $wait ms 后重试（HTTP ${failure.status}）")
                            }
                            continue
                        }
                        trace.skipped(account.label, "上游要求等待超过 60 秒，跳过同账号重试")
                    }
                    val newCooldown = policy.cooldown(failure, cause, model)
                    val newVerification = when {
                        failure is VerificationRequiredFailure -> failure.message
                        failure is UpstreamFailure && failure.kind == UpstreamFailureKind.VERIFICATION -> failure.message
                        else -> null
                    }
                    val marksLoginRequired = cause == RetryCause.AUTH && failure.status == 401
                    val durableStateChanged = marksLoginRequired || newVerification != null || newCooldown != null
                    var appliedCooldownUntil: Long? = null
                    state.updateAccount(account.id, account.revision, persist = durableStateChanged) { current ->
                        if (!current.enabled || signer.isEditing(account.id)) return@updateAccount current
                        var result = current.copy(failures = saturatingIncrement(current.failures))
                        if (marksLoginRequired) result = result.copy(loginRequired = true)
                        if (newVerification != null) result = result.copy(verification = newVerification)
                        if (newCooldown != null && (!newCooldown.daily || state.snapshot.config.retryPolicy.dailyCooldown)) {
                            val existing = result.cooldowns[model]
                            if (existing == null || existing.until < newCooldown.until) {
                                result = result.copy(cooldowns = result.cooldowns + (model to newCooldown))
                                appliedCooldownUntil = newCooldown.until
                            } else {
                                appliedCooldownUntil = existing.until
                            }
                        }
                        result
                    }
                    appliedCooldownUntil?.let { until ->
                        trace.cooledDown(account.label, model, formatCooldownTime(until))
                    }
                    if (detached || roundProduced || continuingOutput || !canAttempt || !action.switch || !policy.canSwitch(accountsUsed)) throw failure
                    break
                }
            }
        }
        ensureEnabled()
        throw last ?: unavailable(catalog, catalogEntry, model, spec.thinking)
    }

    private fun unavailable(catalog: Catalog, entry: CatalogEntry?, model: String, thinking: String?): GatewayFailure {
        val configured = state.snapshot.accounts.filter { it.enabled && it.signedIn }
        val accounts = configured.filter(signer::supportsAccount)
        if (accounts.isEmpty() && configured.isNotEmpty()) {
            return GatewayFailure(503, "当前系统 WebView 无法读取已保存账号的登录状态，请重新登录或导入 Cookie。")
        }
        val relevant = accounts.filter { entry.acceptsRequest(it, catalog.usesDefaults, thinking) }
        val usable = relevant.filterNot { signer.isEditing(it.id) }
        val retryAt = usable.filter { it.available }.mapNotNull { it.cooldown(model)?.until }.minOrNull()
        if (retryAt != null) return accountCooldownFailure(ceil((retryAt - System.currentTimeMillis()) / 1000.0).toLong())
        val required = entry?.model?.minimumTier.takeIf { relevant.isEmpty() && accounts.isNotEmpty() }
        if (required == AccountTier.UNKNOWN) return GatewayFailure(403, "暂时无法识别此模型的账号等级要求。")
        if (required != null) {
            if (entry?.model?.effectiveRequiresPaidPlan == true) {
                return GatewayFailure(403, "此模型需要付费 ${required.label} 账号（试用订阅不可用）。")
            }
            return GatewayFailure(403, "此模型需要 ${required.label} 账号。")
        }
        val verification = usable.firstNotNullOfOrNull { it.verification }
        if (verification != null) return GatewayFailure(403, verification)
        if (usable.any { it.loginRequired }) return GatewayFailure(503, "账号登录已失效，请重新登录 Google 账号。")
        if (accounts.isNotEmpty()) return GatewayFailure(503, "此模型暂无可用账号。")
        return GatewayFailure(503, "暂无可用账号，请先添加并登录 Google 账号。")
    }

    private suspend fun acceptCookies(
        account: Account,
        endpoint: String,
        response: Response,
        allowDisabled: Boolean = false,
        allowOffline: Boolean = false,
    ) {
        val headers = response.headers.values("Set-Cookie")
        if (headers.isNotEmpty() && currentAccount(account, allowDisabled) != null) {
            signer.acceptCookies(account, "$rpcBase/$endpoint", headers, allowOffline = allowOffline)
        }
    }

    private suspend fun pauseForRegion(excludingCall: Call? = null): Nothing {
        val message = Playground.REGION_PAUSE_NOTICE
        state.update { it.copy(regionPause = message) }
        withContext(NonCancellable + cleanupDispatcher) {
            active.keys.filterNot { it == excludingCall }.forEach { runCatching { it.cancel() } }
            http.connectionPool.evictAll()
        }
        onRegionPaused?.invoke(message)
        logs.log("Upstream", message, LogLevel.ERROR)
        throw RegionPaused(message)
    }

    private suspend fun requireSuccess(call: Call, response: Response, body: String) {
        if (response.isSuccessful) return
        val failure = UpstreamFailure(response.code, body, retryAfterSeconds(response.header("Retry-After")))
        if (failure.kind == UpstreamFailureKind.REGION) {
            pauseForRegion(excludingCall = call)
        }
        throw failure
    }

    private fun ensureEnabled(requireEnabled: Boolean = true) {
        if (requireEnabled && !enabled) throw GatewayFailure(503, "本地服务已停止。")
        state.snapshot.regionPause?.let { throw RegionPaused(it) }
    }

    private fun currentAccount(account: Account, allowDisabled: Boolean = false): Account? = state.account(account.id)?.takeIf {
        it.revision == account.revision && (allowDisabled || it.enabled) && it.signedIn && signer.supportsAccount(it) && !signer.isEditing(account.id)
    }

    private fun ensureCallActive(call: Call, account: Account, allowDisabled: Boolean = false, requireEnabled: Boolean = true) {
        ensureEnabled(requireEnabled)
        if (active[call]?.accountCancelled == true || currentAccount(account, allowDisabled) == null) throw AccountUnavailable()
    }

    private fun saturatingIncrement(value: Int): Int = if (value < Int.MAX_VALUE) value + 1 else Int.MAX_VALUE

    private suspend fun <T> exchange(account: Account, session: SessionMaterial, endpoint: String, wire: JsonArray,
        client: OkHttpClient, canUse: () -> Boolean = { true }, allowDisabled: Boolean = false,
        requireEnabled: Boolean = true, diagnostics: UpstreamDiagnostics? = null, timing: UpstreamTimings = newTimings(),
        onTransportFailure: () -> Unit = {}, receiver: ReplayReceiver? = null,
        process: suspend (Call, Response) -> T): T = withContext(Dispatchers.IO) {
        ensureEnabled(requireEnabled)
        val latestAccount = currentAccount(account, allowDisabled) ?: throw AccountUnavailable()
        if (!canUse()) throw AccountUnavailable()
        val isGeneration = endpoint == "GenerateContent"
        val request = Request.Builder().url("$rpcBase/$endpoint")
            .tag(UpstreamTimings::class.java, timing)
            .tag(ReplayReceiver::class.java, receiver)
            .post(WireEncoder.requestBody(wire, oneShot = isGeneration)).apply {
                session.headers(accountTier = latestAccount.tier, includeTier = isGeneration)
                    .forEach { (key, value) -> header(key, value) }
            }.build()
        val call = client.newCall(request)
        val activeCall = ActiveCall(account.id)
        active[call] = activeCall
        val watcher = launch(cleanupDispatcher, start = CoroutineStart.UNDISPATCHED) {
            try {
                awaitCancellation()
            } finally {
                cancelCallOffMain(call)
            }
        }
        try {
            ensureCallActive(call, account, allowDisabled, requireEnabled)
            if (!canUse()) throw AccountUnavailable()
            val context = diagnostics ?: currentCoroutineContext()[UpstreamDiagnostics]
                ?: UpstreamDiagnostics(logs, account.id, revision = account.revision)
            val login = context.loginRequest(endpoint, request, timing)
            val response = await(call)
            response.use { upstream ->
                ensureCallActive(call, account, allowDisabled, requireEnabled)
                try {
                    process(call, upstream).also {
                        ensureCallActive(call, account, allowDisabled, requireEnabled)
                        if (upstream.isSuccessful) login(upstream.code, upstream.headers, null, null)
                    }
                } catch (failure: Exception) {
                    // A 200 stream can end with an UNAUTHENTICATED RPC status.
                    val error = failure as? UpstreamFailure
                    if (upstream.code == 401 || (upstream.isSuccessful && error?.rpcCode == 16)) {
                        login(upstream.code, upstream.headers, error?.message, error?.rpcCode)
                    }
                    throw failure
                }
            }
        } catch (error: Exception) {
            if (error is StreamBufferOverflow) throw error
            if (error !is CancellationException && activeCall.accountCancelled) throw AccountUnavailable()
            if (error !is CancellationException && currentCoroutineContext().isActive &&
                error !is ClientDisconnected && error !is AccountUnavailable &&
                error !is GatewayFailure && error !is RegionPaused
            ) {
                if (error is IOException && enabled && state.snapshot.regionPause == null) {
                    onTransportFailure()
                    val context = diagnostics ?: currentCoroutineContext()[UpstreamDiagnostics] ?: UpstreamDiagnostics(logs, account.id)
                    context.failure(endpoint, timing, error)
                }
            }
            throw error
        } finally {
            withContext(NonCancellable + cleanupDispatcher) {
                runCatching { call.cancel() }
                watcher.cancel()
                active.remove(call)
                // OkHttp handles a failed exchange. Leave unrelated idle connections
                // available for other accounts and for failover.
                evictIfPaused()
            }
        }
    }

    private suspend fun await(call: Call): Response = suspendCancellableCoroutine { continuation ->
        continuation.invokeOnCancellation { cancelCallOffMain(call) }
        call.enqueue(object : Callback {
            override fun onFailure(call: Call, e: IOException) { continuation.resumeWithException(e) }
            override fun onResponse(call: Call, response: Response) {
                continuation.resume(response) { _, value, _ -> closeResponseOffMain(value) }
            }
        })
    }
    private fun formatCooldownTime(untilMs: Long, nowMs: Long = System.currentTimeMillis()): String {
        val zone = ZoneId.systemDefault()
        val nowDate = Instant.ofEpochMilli(nowMs).atZone(zone).toLocalDate()
        val target = Instant.ofEpochMilli(untilMs).atZone(zone)
        return if (target.toLocalDate() == nowDate) {
            COOLDOWN_TIME_FORMAT.format(target)
        } else {
            COOLDOWN_DATE_TIME_FORMAT.format(target)
        }
    }

    private companion object {
        val COOLDOWN_TIME_FORMAT: DateTimeFormatter = DateTimeFormatter.ofPattern("HH:mm:ss", Locale.ROOT)
        val COOLDOWN_DATE_TIME_FORMAT: DateTimeFormatter = DateTimeFormatter.ofPattern("M/d HH:mm", Locale.ROOT)
    }
}

internal fun readBounded(source: InputStream, cap: Int, keepPartialOnError: Boolean = false): String {
    val buffer = CaptureBuffer(cap)
    val bytes = ByteArray(32 * 1024)
    try {
        while (buffer.size < cap) {
            val count = source.read(bytes, 0, minOf(bytes.size, cap - buffer.size))
            if (count < 0) return buffer.text()
            buffer.append(bytes, length = count)
        }
        val extra = source.read()
        if (extra >= 0) buffer.append(byteArrayOf(extra.toByte()))
    } catch (error: IOException) {
        if (!keepPartialOnError) throw error
    }
    return buffer.text()
}

internal class ClientDisconnected(cause: Throwable) : IOException("Client disconnected", cause)
