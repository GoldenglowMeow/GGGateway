package com.gggateway.gateway

import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.withContext
import kotlinx.serialization.Serializable
import java.io.ByteArrayOutputStream
import java.io.File
import java.io.FileNotFoundException
import java.io.IOException
import java.io.RandomAccessFile
import java.time.Instant
import java.util.PriorityQueue
import java.util.UUID

private val segmentPattern = Regex("([0-9]{4}-[0-9]{2}-[0-9]{2})-([0-9]{5})\\.jsonl")

@Serializable(with = InvocationStatusSerializer::class)
enum class InvocationStatus(val label: String) { ACTIVE("进行中"), SUCCESS("成功"), ERROR("失败"), CANCELLED("已取消") }

internal object InvocationStatusSerializer :
    StoredEnumSerializer<InvocationStatus>("InvocationStatus", InvocationStatus.entries, InvocationStatus.ERROR)

@Serializable
data class InvocationEvent(val offsetMs: Long = 0, val title: String = "", val detail: String = "")

@Serializable
data class QuotaAttempt(
    val accountId: String = "",
    val upstreamModel: String = "",
    val accountLabel: String = "",
    val tier: AccountTier = AccountTier.UNKNOWN,
    val startedAt: Long? = null,
    val countedCall: Boolean = false,
    val tokens: Long = 0L,
    val hitRequestLimit: Boolean = false,
    val hitTokenLimit: Boolean = false,
    val recovered: Boolean = false,
)

@Serializable
data class InvocationRecord(
    val id: String = UUID.randomUUID().toString(),
    val startedAt: Long = System.currentTimeMillis(),
    val method: String = "POST",
    val path: String = "",
    val protocol: ApiProtocol = ApiProtocol.DEBUG,
    val model: String = "",
    val upstreamModel: String = "",
    val delivery: String = "非流式",
    val status: InvocationStatus = InvocationStatus.ERROR,
    val accountId: String? = null,
    val accountLabel: String = "",
    val tier: AccountTier = AccountTier.UNKNOWN,
    val httpStatus: Int? = null,
    val error: String? = null,
    val retryCount: Int = 0,
    val refreshCount: Int = 0,
    val switchCount: Int = 0,
    val continued: Int = 0,
    val durationMs: Long? = null,
    val ttftMs: Long? = null,
    val signingMs: Long? = null,
    val generationStartMs: Long? = null,
    val generationStartTokens: Long? = null,
    val generationEndMs: Long? = null,
    val inputTokens: Long? = null,
    val toolInputTokens: Long = 0,
    val cacheTokens: Long = 0,
    val outputTokens: Long? = null,
    val thinkingTokens: Long = 0,
    val totalTokens: Long? = null,
    val finishReason: String? = null,
    val tools: List<String> = emptyList(),
    val toolCallCount: Int? = null,
    val groundingSources: Int = 0,
    val blocked: Boolean = false,
    val imageInput: Boolean = false,
    val captureId: String? = null,
    val thinking: String? = null,
    val quotaAttempts: List<QuotaAttempt>? = null,
    val events: List<InvocationEvent> = emptyList(),
    val clientFinishReason: String? = null,
    val errorStatus: String? = null,
    val apiKeyId: String = LocalAccessKey.UNKNOWN,
    val apiKeyName: String = "",
    val replayOf: String? = null,
    val responseSaved: Boolean = false,
) {
    val inputTotal: Long? get() = inputTokens?.let { Usage.count(it, toolInputTokens) }
    val outputTotal: Long? get() = outputTokens?.let { Usage.count(it, thinkingTokens) }
    val effectiveQuotaTokens: Long
        get() {
            val split = Usage.count(inputTotal ?: 0L, outputTotal ?: 0L)
            return maxOf(split, (totalTokens ?: 0L).coerceAtLeast(0L))
        }
    val latestActivityAt: Long
        get() = maxOf(startedAt, quotaAttempts?.maxOfOrNull { it.startedAt ?: startedAt } ?: startedAt)

    // A retry can switch accounts, models or quota periods. All predicates must
    // match the same attempt, including the final account if it wasn't charged.
    private inline fun anyScopedAttempt(
        since: Long, untilExclusive: Long, accounts: Set<String>, match: (String?, String) -> Boolean,
    ): Boolean {
        val raw = upstreamModel.ifBlank { model }
        val attempts = quotaAttempts
        if (attempts.isNullOrEmpty()) {
            return startedAt in since until untilExclusive &&
                (accounts.isEmpty() || accountId in accounts) && match(accountId, raw)
        }
        var finalCovered = false
        var latest = startedAt
        for (attempt in attempts) {
            val time = attempt.startedAt ?: startedAt
            latest = maxOf(latest, time)
            if (attempt.accountId == accountId) finalCovered = true
            if (time in since until untilExclusive && (accounts.isEmpty() || attempt.accountId in accounts) &&
                match(attempt.accountId, attempt.upstreamModel.ifBlank { raw })) return true
        }
        return !finalCovered && !accountId.isNullOrBlank() && latest in since until untilExclusive &&
            (accounts.isEmpty() || accountId in accounts) && match(accountId, raw)
    }

    fun matchesScope(
        since: Long = Long.MIN_VALUE,
        untilExclusive: Long = Long.MAX_VALUE,
        accounts: Set<String> = emptySet(),
        models: Set<String> = emptySet(),
    ): Boolean = anyScopedAttempt(since, untilExclusive, accounts) { _, raw ->
        models.isEmpty() || raw in models || Catalog.canonicalUpstreamModel(raw) in models
    }

    // A request can appear in more than one account's history, but retries
    // and continuation attempts must never duplicate it within one account.
    fun participantAccountIds(since: Long = Long.MIN_VALUE, untilExclusive: Long = Long.MAX_VALUE): Set<String> = buildSet {
        anyScopedAttempt(since, untilExclusive, emptySet()) { id, _ ->
            if (!id.isNullOrBlank()) add(id)
            false
        }
    }

    fun modelsInScope(since: Long, untilExclusive: Long, accounts: Set<String>): Set<String> = buildSet {
        anyScopedAttempt(since, untilExclusive, accounts) { _, raw ->
            Catalog.canonicalUpstreamModel(raw).takeIf(String::isNotEmpty)?.let(::add)
            false
        }
    }

    val stream: Boolean get() = delivery != Delivery.ONE.label
    val today: Boolean get() = QuotaDay.key(Instant.ofEpochMilli(startedAt)) == QuotaDay.key()
    val tokensPerSecond: Double? get() = speedSample()?.let { (tokens, ms) -> tokens * 1_000.0 / ms }
    internal fun speedSample(): Pair<Long, Long>? {
        val total = outputTotal ?: return null
        if (status != InvocationStatus.SUCCESS || total <= 0) return null
        val startMs = generationStartMs
        val startTokens = generationStartTokens
        if (startMs != null && startTokens != null) {
            val endMs = generationEndMs ?: startMs
            if (startMs < 0 || endMs <= startMs || startTokens < 0 || total <= startTokens) return null
            val elapsed = endMs - startMs
            return if (elapsed >= 100) (total - startTokens) to elapsed else null
        }
        val first = ttftMs ?: return null
        val end = durationMs ?: return null
        if (!stream || first < 0 || end <= first) return null
        val elapsed = end - first
        return if (elapsed >= 100) total to elapsed else null
    }
}

data class InvocationCounts(val total: Int, val success: Int, val errors: Int, val active: Int, val averageSpeed: Double?) {
    companion object {
        fun calculate(records: List<InvocationRecord>): InvocationCounts {
            val totals = InvocationTotals()
            records.forEach(totals::add)
            return totals.counts
        }
    }
}

data class HistoricalFilterOptions(
    val apiKeyIds: Set<String> = emptySet(),
    val accountLabels: Map<String, String> = emptyMap(),
    val models: List<String> = emptyList(),
) {
    internal fun withNewestRecord(record: InvocationRecord): HistoricalFilterOptions {
        val nextLabels = LinkedHashMap(accountLabels)
        val nextModels = LinkedHashSet<String>(models.size + 4)
        record.upstreamModel.ifBlank { record.model }.takeIf(String::isNotBlank)?.let(nextModels::add)
        record.accountId?.takeIf(String::isNotBlank)?.let { id ->
            val label = record.accountLabel.trim()
            if (label.isNotEmpty()) nextLabels[id] = label else nextLabels.putIfAbsent(id, "历史账号")
        }
        record.quotaAttempts?.forEach { att ->
            if (att.accountId.isNotBlank()) {
                val label = att.accountLabel.trim()
                if (label.isNotEmpty()) nextLabels[att.accountId] = label else nextLabels.putIfAbsent(att.accountId, "历史账号")
            }
            att.upstreamModel.takeIf(String::isNotBlank)?.let(nextModels::add)
        }
        nextModels.addAll(models)
        val nextKeyIds = if (record.apiKeyId in apiKeyIds) apiKeyIds else apiKeyIds + record.apiKeyId
        return HistoricalFilterOptions(apiKeyIds = nextKeyIds, accountLabels = nextLabels, models = nextModels.toList())
    }
}

class InvocationStore(private val dir: File, private val config: () -> GatewayConfig) {
    companion object {
        const val STORAGE_LIMIT_MB = 100
    }

    private data class RecordPosition(val offset: Long, val length: Int)
    private data class SegmentCache(
        val bytes: Long,
        val modified: Long,
        val summaries: MutableList<InvocationRecord>,
        val locations: MutableMap<String, RecordPosition> = hashMapOf(),
    ) {
        val count: Int get() = summaries.size
    }

    private val lock = Any()
    private val memory = ArrayDeque<InvocationRecord>()
    private var memoryBytes = 0L
    private var lastPrunedDay: String? = null

    private fun InvocationRecord.retainedBytes(): Long {
        val fields = 2L * (id.length + path.length + model.length + upstreamModel.length + accountLabel.length +
            (error?.length ?: 0) + tools.sumOf { it.length })
        val timeline = events.sumOf { 96L + 2L * (it.title.length + it.detail.length) }
        val attempts = quotaAttempts.orEmpty().sumOf { 160L + 2L * (it.accountId.length + it.upstreamModel.length + it.accountLabel.length) }
        return 768L + fields + timeline + attempts
    }

    private inline fun removeFromMemory(crossinline discard: (InvocationRecord) -> Boolean) =
        memory.removeAll { row -> discard(row).also { if (it) memoryBytes -= row.retainedBytes() } }

    private val checkedSegments = mutableMapOf<File, SegmentCache>()
    private val recentOrder = compareBy<InvocationRecord> { it.startedAt }.thenBy { it.id }
    private var diskRecent: List<InvocationRecord>? = null
    private var diskRecentLimit = 0
    private var cachedFilterOptions: HistoricalFilterOptions? = null
    private val recording = MutableStateFlow<Map<String, InvocationRecord>>(emptyMap())
    val visible = recording.asStateFlow()
    // A completed append may overlap a read. Explicit clear must invalidate
    // in-flight pages immediately even if writes continue without a pause.
    private val clears = MutableStateFlow(0L)
    val clearRevision = clears.asStateFlow()
    private val version = MutableStateFlow(0L)
    val revision = version.asStateFlow()
    private val storage = MutableStateFlow(0L)
    val savedBytes = storage.asStateFlow()
    private val storedCount = MutableStateFlow(0)
    val savedCount = storedCount.asStateFlow()

    fun publish(record: InvocationRecord) = recording.update { it + (record.id to record) }

    suspend fun finish(record: InvocationRecord) = withContext(Dispatchers.IO) {
        synchronized(lock) {
            val settings = config()
            val cutoff = QuotaDay.retentionStart(Instant.now(), settings.invocationDays)
            val cutoffTime = cutoff.toEpochMilli()
            var retainedRecord = record.latestActivityAt >= cutoffTime
            val expiredInMemory = removeFromMemory { it.latestActivityAt < cutoffTime }
            val maxMemory = 8L * MEBIBYTE
            val bytes = record.retainedBytes()
            if (retainedRecord && bytes <= maxMemory) {
                memory.addFirst(record)
                memoryBytes += bytes
            } else if (!settings.retainInvocations) {
                retainedRecord = false
            }
            var evictedInMemory = false
            while (memory.size > 2048 || memoryBytes > maxMemory) {
                memoryBytes -= memory.removeLast().retainedBytes()
                evictedInMemory = true
            }
            if (expiredInMemory || evictedInMemory) {
                cachedFilterOptions = null
            }
            recording.update { current ->
                val active = current.values.filter { it.status == InvocationStatus.ACTIVE && it.id != record.id }
                val completed = memory.take(128)
                (active + completed).associateBy { it.id }
            }
            val cutoffDay = QuotaDay.key(cutoff)
            if (settings.retainInvocations || lastPrunedDay != cutoffDay) {
                runCatching {
                    val files = segments().toMutableList()
                    val budgetBytes = settings.invocationLimitMB.coerceIn(1, 1024) * MEBIBYTE
                    if (settings.retainInvocations && retainedRecord) {
                        val line = gatewayJson.encodeToString(record)
                        val length = line.toByteArray().size
                        if (length + 1L <= budgetBytes) {
                            appendEncoded(record, line, length, files)
                        } else {
                            retainedRecord = false
                            removeFromMemory { it.id == record.id }
                            recording.update { rows -> rows - record.id }
                        }
                    }
                    pruneDiskLocked(cutoffDay, files)
                }
            }
            if (retainedRecord) {
                cachedFilterOptions = cachedFilterOptions?.withNewestRecord(record)
            }
            version.update { it + 1 }
        }
    }

    suspend fun query(since: Long, accountId: String? = null): List<InvocationRecord> =
        queryRange(since = since, untilExclusive = Long.MAX_VALUE, accountId = accountId)

    suspend fun queryRange(
        since: Long,
        untilExclusive: Long = Long.MAX_VALUE,
        accountId: String? = null,
        includeActive: Boolean = true,
    ): List<InvocationRecord> = withContext(Dispatchers.IO) {
        if (untilExclusive <= since) return@withContext emptyList()
        val accounts = setOfNotNull(accountId)
        val context = currentCoroutineContext()
        synchronized(lock) {
            val startDay = QuotaDay.key(Instant.ofEpochMilli(since.coerceAtLeast(0L)))
            val found = linkedMapOf<String, InvocationRecord>()
            segments().asReversed().filter { seg ->
                seg.name.take(10) >= startDay
            }.forEach { segment ->
                val summaries = segmentCache(segment)?.summaries ?: return@forEach
                for (record in summaries) {
                    context.ensureActive()
                    if (record.matchesScope(since = since, untilExclusive = untilExclusive, accounts = accounts)) {
                        found[record.id] = record
                    }
                }
            }
            for (record in memory + recording.value.values) {
                if (!includeActive && record.status == InvocationStatus.ACTIVE) continue
                if (record.matchesScope(since = since, untilExclusive = untilExclusive, accounts = accounts)) {
                    found[record.id] = record
                }
            }
            found.values.sortedByDescending { it.startedAt }
        }
    }

    suspend fun historicalFilterOptions(): HistoricalFilterOptions = withContext(Dispatchers.IO) {
        val context = currentCoroutineContext()
        synchronized(lock) {
            cachedFilterOptions?.let { return@synchronized it }
            val labels = linkedMapOf<String, String>()
            val models = linkedSetOf<String>()
            val keyIds = linkedSetOf<String>()
            fun collect(record: InvocationRecord) {
                keyIds.add(record.apiKeyId)
                record.accountId?.takeIf(String::isNotBlank)?.let { id ->
                    labels.putIfAbsent(id, record.accountLabel.ifBlank { "历史账号" })
                }
                record.upstreamModel.ifBlank { record.model }.takeIf(String::isNotBlank)?.let(models::add)
                record.quotaAttempts?.forEach { att ->
                    if (att.accountId.isNotBlank()) {
                        labels.putIfAbsent(att.accountId, att.accountLabel.ifBlank { "历史账号" })
                    }
                    att.upstreamModel.takeIf(String::isNotBlank)?.let(models::add)
                }
            }
            for (record in memory) {
                context.ensureActive()
                collect(record)
            }
            for (segment in segments().asReversed()) {
                val summaries = segmentCache(segment)?.summaries ?: continue
                for (record in summaries.asReversed()) {
                    context.ensureActive()
                    collect(record)
                }
            }
            HistoricalFilterOptions(apiKeyIds = keyIds, accountLabels = labels, models = models.toList()).also {
                cachedFilterOptions = it
            }
        }
    }

    suspend fun prune(at: Instant = Instant.now()) = withContext(Dispatchers.IO) {
        synchronized(lock) {
            val cutoff = QuotaDay.retentionStart(at, config().invocationDays)
            val cutoffTime = cutoff.toEpochMilli()
            pruneDiskLocked(QuotaDay.key(cutoff))
            if (removeFromMemory { it.latestActivityAt < cutoffTime }) {
                cachedFilterOptions = null
            }
            recording.update { records -> records.filterValues { it.status == InvocationStatus.ACTIVE || it.latestActivityAt >= cutoffTime } }
            version.update { it + 1 }
        }
    }

    suspend fun clearCompleted() = withContext(Dispatchers.IO) {
        synchronized(lock) {
            // An unreadable directory is not an empty archive. Keep the current
            // cache and counters intact if we cannot establish what is on disk.
            dir.checkedFiles().filter { segmentPattern.matches(it.name) }.forEach { it.delete() }
            val remaining = dir.checkedFiles().filter { segmentPattern.matches(it.name) }
            memory.clear()
            memoryBytes = 0
            checkedSegments.clear()
            diskRecent = null
            cachedFilterOptions = null
            storage.value = remaining.sumOf { it.length() }
            storedCount.value = remaining.sumOf { segmentCache(it)?.count ?: 0 }
            recording.update { rows -> rows.filterValues { it.status == InvocationStatus.ACTIVE } }
            version.update { it + 1 }
            clears.value++
            if (remaining.isNotEmpty()) throw IOException("有部分调用记录无法删除。")
        }
    }

    suspend fun recent(limit: Int = 5): List<InvocationRecord> = withContext(Dispatchers.IO) {
        if (limit <= 0) return@withContext emptyList()
        synchronized(lock) {
            val saved = diskRecent?.takeIf { diskRecentLimit >= limit } ?: readRecent(limit).also {
                diskRecent = it
                diskRecentLimit = limit
            }
            (recording.value.values + memory + saved).distinctBy { it.id }.sortedWith(recentOrder.reversed()).take(limit)
        }
    }

    suspend fun contains(id: String): Boolean = withContext(Dispatchers.IO) {
        synchronized(lock) {
            recording.value.containsKey(id) || memory.any { it.id == id } ||
                segments().asReversed().any { segmentCache(it)?.locations?.containsKey(id) == true }
        }
    }

    suspend fun detail(id: String): InvocationRecord? = withContext(Dispatchers.IO) {
        val (segment, position, input) = synchronized(lock) {
            recording.value[id]?.let { return@withContext it }
            memory.firstOrNull { it.id == id }?.let { return@withContext it }
            segments().asReversed().firstNotNullOfOrNull { segment ->
                val location = segmentCache(segment)?.locations?.get(id) ?: return@firstNotNullOfOrNull null
                try { Triple(segment, location, RandomAccessFile(segment, "r")) }
                catch (_: FileNotFoundException) { null }
            }
        } ?: return@withContext null
        val record = input.use {
            it.seek(position.offset)
            val line = ByteArray(position.length)
            it.readFully(line)
            readRecord(line.decodeToString())
        }
        // A selected segment may have been cleared or evicted while decoding.
        record?.takeIf { it.id == id && synchronized(lock) { checkedSegments[segment]?.locations?.get(id) === position } }
    }

    private fun segments() = dir.files().filter { segmentPattern.matches(it.name) }.sortedBy { it.name }

    private fun readRecord(line: String): InvocationRecord? =
        runCatching { gatewayJson.decodeFromString<InvocationRecord>(line) }.getOrNull()?.let {
            if (it.status == InvocationStatus.ACTIVE) it.copy(status = InvocationStatus.ERROR) else it
        }

    private fun readRecent(limit: Int): List<InvocationRecord> {
        val latest = PriorityQueue(recentOrder)
        for (file in segments().asReversed()) {
            val oldest = latest.peek()
            if (latest.size >= limit && oldest != null &&
                file.name.take(10) < QuotaDay.key(Instant.ofEpochMilli(oldest.startedAt))) break
            val summaries = segmentCache(file)?.summaries ?: continue
            for (record in summaries) {
                if (latest.any { it.id == record.id }) continue
                if (latest.size == limit) {
                    if (recentOrder.compare(record, latest.peek()) <= 0) continue
                    latest.remove()
                }
                latest.add(record)
            }
        }
        return latest.sortedWith(recentOrder.reversed())
    }

    private fun appendEncoded(record: InvocationRecord, encodedLine: String, length: Int, files: MutableList<File>) {
        dir.mkdirs()
        val day = QuotaDay.key(Instant.ofEpochMilli(record.latestActivityAt))
        val existing = files.lastOrNull { it.name.startsWith(day) }
        val segment = if (existing != null && existing.length() < MEBIBYTE) existing else {
            val number = existing?.name?.substringAfterLast('-')?.substringBefore('.')?.toIntOrNull() ?: 0
            dir.resolve("$day-${(number + 1).toString().padStart(5, '0')}.jsonl")
        }
        val previous = if (segment.exists()) segmentCache(segment) else SegmentCache(0L, 0L, mutableListOf())
        val summary = record.copy(events = emptyList())
        segment.appendJsonLines(listOf(encodedLine))
        if (segment != existing) {
            // A late completion may belong to a previous quota day.
            val insertion = files.binarySearchBy(segment.name) { it.name }
            if (insertion < 0) files.add(-insertion - 1, segment)
        }
        if (previous != null) {
            // Summaries never escape the store lock. Append in place instead of
            // copying an entire 1 MiB segment's index for every completed request.
            previous.summaries.add(summary)
            val size = segment.length()
            previous.locations[summary.id] = RecordPosition(size - length - 1L, length)
            checkedSegments[segment] = previous.copy(bytes = size, modified = segment.lastModified())
        }
        diskRecent = diskRecent?.let { prevRecent ->
            (listOf(summary) + prevRecent.filterNot { it.id == record.id })
                .sortedWith(recentOrder.reversed()).take(diskRecentLimit)
        }
    }

    private fun segmentCache(segment: File): SegmentCache? {
        val size = segment.length()
        val modified = segment.lastModified()
        checkedSegments[segment]?.takeIf { it.bytes == size && it.modified == modified }?.let { return it }
        return runCatching {
            val cache = SegmentCache(size, modified, mutableListOf())
            // Count bytes, not UTF-16 characters. A damaged or unterminated line
            // must not shift the offsets of subsequent valid rows.
            segment.inputStream().use { input ->
                val chunk = ByteArray(64 * 1024)
                val line = ByteArrayOutputStream()
                var offset = 0L
                fun finishLine() {
                    if (line.size() > 0) readRecord(line.toString("UTF-8"))?.let { row ->
                        cache.summaries.add(row.copy(events = emptyList()))
                        cache.locations[row.id] = RecordPosition(offset, line.size())
                    }
                    offset += line.size() + 1L
                    line.reset()
                }
                while (true) {
                    val n = input.read(chunk)
                    if (n < 0) break
                    var start = 0
                    for (i in 0 until n) if (chunk[i] == 10.toByte()) {
                        line.write(chunk, start, i - start)
                        finishLine()
                        start = i + 1
                    }
                    line.write(chunk, start, n - start)
                }
                if (line.size() > 0) finishLine()
            }
            cache.also { checkedSegments[segment] = it }
        }.getOrNull()
    }

    private fun pruneDiskLocked(cutoffDay: String, segments: List<File> = segments()) {
        var budget = config().invocationLimitMB.coerceIn(1, 1024) * MEBIBYTE
        var retainedBytes = 0L
        var retainedCount = 0
        val needEvictedIds = memory.isNotEmpty() || recording.value.values.any { it.status != InvocationStatus.ACTIVE }
        val evictedIds = hashSetOf<String>()
        checkedSegments.keys.retainAll(segments.toSet())
        for (segment in segments.asReversed()) {
            val size = segment.length()
            val expired = segment.name.take(10) < cutoffDay
            val stats = if (!expired && size > 0L && budget > 0L) segmentCache(segment) else null
            val corrupt = stats?.count == 0
            if (expired || size == 0L || corrupt || size > budget) {
                if (!expired && !corrupt && size > budget) budget = 0
                val cachedSummaries = if (needEvictedIds) {
                    (stats ?: checkedSegments[segment] ?: if (size > 0L) segmentCache(segment) else null)?.summaries
                } else {
                    null
                }
                if (segment.delete()) {
                    cachedSummaries?.forEach { evictedIds.add(it.id) }
                    checkedSegments.remove(segment)
                    diskRecent = null
                    cachedFilterOptions = null
                } else if (segment.exists()) {
                    retainedBytes += size
                    retainedCount += (stats ?: segmentCache(segment))?.count ?: 0
                    budget = (budget - size).coerceAtLeast(0)
                }
            } else {
                budget -= size
                retainedBytes += size
                retainedCount += stats?.count ?: 0
            }
        }
        if (evictedIds.isNotEmpty()) {
            removeFromMemory { it.id in evictedIds }
            recording.update { rows ->
                rows.filterValues { it.status == InvocationStatus.ACTIVE || it.id !in evictedIds }
            }
        }
        lastPrunedDay = cutoffDay
        storage.value = retainedBytes
        storedCount.value = retainedCount
    }
}
