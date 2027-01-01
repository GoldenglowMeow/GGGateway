package com.gggateway.gateway

import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.delay
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.withTimeoutOrNull
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.collectLatest
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import kotlinx.serialization.Serializable
import java.io.FilterInputStream
import java.io.File
import java.io.FileNotFoundException
import java.io.IOException
import java.io.InputStream
import java.io.Writer
import java.nio.file.Files
import java.nio.file.NoSuchFileException
import java.nio.file.StandardOpenOption
import java.time.Instant

@Serializable(with = LogLevelSerializer::class)
enum class LogLevel { DEBUG, INFO, WARN, ERROR }

internal object LogLevelSerializer : StoredEnumSerializer<LogLevel>("LogLevel", LogLevel.entries, LogLevel.INFO)

@Serializable
data class RuntimeLog(
    val id: Long = 0,
    val timestamp: String = "",
    val level: LogLevel = LogLevel.INFO,
    val category: String = "",
    val message: String = "",
) {
    // Older versions can omit the timestamp. Such rows use segment age for pruning.
    @kotlinx.serialization.Transient
    internal val recordedAt = runCatching { Instant.parse(timestamp).toEpochMilli() }.getOrNull()

    fun dumpLine(): String = "[$timestamp] [$level] [$category] $message"

    fun expirationTime(days: Int): Long? = recordedAt?.let { time ->
        val retention = days * 86_400_000L
        if (time >= Long.MAX_VALUE - retention) null else time + retention + 1
    }

    internal fun expired(cutoff: Long): Boolean = recordedAt?.let { it < cutoff } == true
}

data class LogLaunch(val id: Long, val started: Instant)

data class RuntimeLogFilter(val minimum: LogLevel? = null, val term: String = "") {
    val active: Boolean get() = minimum != null || term.isNotEmpty()

    fun matches(entry: RuntimeLog) = (minimum == null || entry.level >= minimum) &&
        (term.isEmpty() || entry.message.contains(term, ignoreCase = true) || entry.category.contains(term, ignoreCase = true))
}

// A StateFlow subscriber can retain any published list. Copy just one page
// and its page table per append, keeping earlier snapshots immutable.
private class RecentLogs(
    private val pages: Array<Array<RuntimeLog?>?> = arrayOfNulls(PAGE_COUNT),
    private val start: Int = 0,
    override val size: Int = 0,
) : AbstractList<RuntimeLog>(), RandomAccess {
    override fun get(index: Int): RuntimeLog {
        if (index !in indices) throw IndexOutOfBoundsException(index.toString())
        val slot = (start + index) % CAPACITY
        return pages[slot / PAGE_SIZE]!![slot % PAGE_SIZE]!!
    }

    fun appended(entry: RuntimeLog): RecentLogs {
        val slot = (start + size) % CAPACITY
        val page = slot / PAGE_SIZE
        val next = pages.copyOf()
        val block = pages[page]?.copyOf() ?: arrayOfNulls<RuntimeLog>(PAGE_SIZE)
        block[slot % PAGE_SIZE] = entry
        next[page] = block
        val first = if (size == CAPACITY) (start + 1) % CAPACITY else start
        return RecentLogs(next, first, minOf(size + 1, CAPACITY))
    }

    private companion object {
        const val PAGE_SIZE = 24
        const val PAGE_COUNT = 25
        const val CAPACITY = PAGE_SIZE * PAGE_COUNT
    }
}

class RuntimeLogStore internal constructor(
    private val dir: File,
    private val config: () -> GatewayConfig,
    scope: CoroutineScope,
    private val policyAvailable: () -> Boolean = { true },
    private val appendBatch: (File, List<String>) -> Unit,
) {
    constructor(dir: File, config: () -> GatewayConfig, scope: CoroutineScope, policyAvailable: () -> Boolean = { true }) :
        this(dir, config, scope, policyAvailable, { file, lines -> file.appendJsonLines(lines) })

    private companion object {
        const val STATS_FILE = "line-counts.tsv"
        const val MAX_PENDING_LOGS = 4096
        const val MAX_PENDING_BYTES = 8L * MEBIBYTE
    }

    private data class LogSegmentStats(
        val bytes: Long, val modified: Long, val count: Long, val oldest: Long, val newest: Long,
    )
    private data class InterruptedLogAppend(val file: File, val initialSize: Long)

    private val lock = Any()
    internal val loginDiagnostics = LoginDiagnostics()
    private val liveLock = Any()
    private val clockStart = System.currentTimeMillis()
    private val logPattern = Regex("([0-9]+)-([0-9]+)\\.jsonl")
    private val segmentStats = mutableMapOf<String, LogSegmentStats>()
    private var interruptedAppend: InterruptedLogAppend? = null
    private var activeSegment: File? = null
    private var nextSegmentTime = Long.MIN_VALUE
    private val expiration = MutableStateFlow<Long?>(null)
    val launchId = files().mapNotNull { it.name.substringBefore('-').toLongOrNull() }.toHashSet().let { taken ->
        generateSequence(clockStart) { it + 1 }.first { it !in taken }
    }
    private var sequence = 0L
    private val pending = ArrayDeque<RuntimeLog>()
    private var pendingBytes = 0L
    private val writeRequests = Channel<Unit>(Channel.CONFLATED)
    private val urgentFlush = Channel<Unit>(Channel.CONFLATED)
    private var dropped = 0L
    // Only removals invalidate old windows. Regular appends are covered by latest.
    private val removals = MutableStateFlow(0L)
    val archiveRevision = removals.asStateFlow()
    private val entries = MutableStateFlow(RecentLogs())
    val latest: StateFlow<List<RuntimeLog>> = entries.asStateFlow()
    private val storage = MutableStateFlow(0L)
    val savedBytes = storage.asStateFlow()
    private val storedCount = MutableStateFlow(0L)
    val savedCount = storedCount.asStateFlow()

    private fun RuntimeLog.estimatedBytes() = 192L + 2L * (category.length + message.length + timestamp.length)

    // Called with liveLock. Small status messages can absorb a burst without
    // allowing a backlog of large diagnostics to exhaust the application heap.
    private fun makeRoom(bytes: Long) {
        while (pending.size >= MAX_PENDING_LOGS || pendingBytes + bytes > MAX_PENDING_BYTES) {
            pendingBytes -= pending.removeFirst().estimatedBytes()
            dropped++
        }
    }

    init {
        scope.launch(Dispatchers.IO) {
            expiration.collectLatest { deadline ->
                if (deadline == null) return@collectLatest
                delay((deadline - System.currentTimeMillis()).coerceAtLeast(0L) + 1)
                synchronized(lock) {
                    if (expiration.value == deadline) pruneLocked()
                }
            }
        }
        scope.launch(Dispatchers.IO) {
            synchronized(lock) {
                loadStatsLocked()
                pruneLocked()
            }
            for (request in writeRequests) {
                withTimeoutOrNull(80) { urgentFlush.receive() }
                synchronized(lock) { runCatching { flushLocked() } }
            }
        }
    }

    fun log(category: String, message: String, level: LogLevel = LogLevel.INFO) {
        val sanitized = DiagnosticRedaction.sanitize(message.takeUtf16Safe(32_768)).takeUtf16Safe(8192)
        synchronized(liveLock) {
            val entry = RuntimeLog(++sequence, Instant.now().toString(), level, category.takeUtf16Safe(128), sanitized)
            entries.value = entries.value.appended(entry)
            if (!policyAvailable()) return
            val settings = config()
            val deadline = (entry.recordedAt ?: clockStart) + settings.logDays * 86_400_000L
            if (deadline < (expiration.value ?: Long.MAX_VALUE)) expiration.value = deadline
            if (settings.retainLogs) {
                makeRoom(entry.estimatedBytes())
                pendingBytes += entry.estimatedBytes()
                pending.addLast(entry)
                if (pending.size == 256) urgentFlush.trySend(Unit)
                writeRequests.trySend(Unit)
            }
        }
    }

    suspend fun launches(): List<LogLaunch> = withContext(Dispatchers.IO) {
        synchronized(lock) { files().mapNotNull { it.name.substringBefore('-').toLongOrNull() }.distinct().sortedDescending()
            .filterNot { it == launchId }.map { LogLaunch(it, Instant.ofEpochMilli(it)) } }
    }

    // Freeze committed lengths so a long search or export never holds the writer lock.
    private fun snapshot(launch: Long?) = synchronized(lock) {
        val target = launch ?: launchId
        val window = if (target == launchId) {
            runCatching { flushLocked() }
            synchronized(liveLock) { (entries.value + pending).distinctBy { it.id }.sortedBy { it.id } }
        } else emptyList()
        Triple(removals.value, window, files().filter { it.name.startsWith("$target-") }.map { it to it.length() })
    }

    suspend fun page(launch: Long?, before: Long? = null, limit: Int = 600,
        filter: RuntimeLogFilter = RuntimeLogFilter()): List<RuntimeLog> = withContext(Dispatchers.IO) {
        val context = currentCoroutineContext()
        val (revision, recent, segments) = snapshot(launch)
        val cutoff = if (policyAvailable()) System.currentTimeMillis() - config().logDays * 86_400_000L else Long.MIN_VALUE
        val merged = linkedMapOf<Long, RuntimeLog>()
        fun include(entry: RuntimeLog) {
            if (!entry.expired(cutoff) && (before == null || entry.id < before) && filter.matches(entry)) merged.putIfAbsent(entry.id, entry)
        }
        recent.forEach(::include)
        for ((file, length) in segments.asReversed()) {
            if (merged.size >= limit || removals.value != revision) break
            try {
                SegmentInput(file.inputStream(), length).bufferedReader().useLines { lines -> lines.forEach { line ->
                    context.ensureActive()
                    runCatching { gatewayJson.decodeFromString<RuntimeLog>(line) }.getOrNull()?.let(::include)
                } }
            } catch (error: FileNotFoundException) {
                // Retention may have removed an old segment during the scan.
                if (file.exists()) throw error
            }
        }
        if (removals.value != revision) emptyList() else merged.values.sortedByDescending { it.id }.take(limit)
    }

    suspend fun visit(launch: Long?, filter: RuntimeLogFilter = RuntimeLogFilter(), accept: (RuntimeLog) -> Boolean): Boolean = withContext(Dispatchers.IO) {
        val context = currentCoroutineContext()
        val (revision, recent, segments) = snapshot(launch)
        val cutoff = if (policyAvailable()) System.currentTimeMillis() - config().logDays * 86_400_000L else Long.MIN_VALUE
        var position = 0
        var lastId: Long? = null
        fun checkSnapshot() {
            context.ensureActive()
            if (removals.value != revision) throw IOException("日志已清理，请重新导出。")
        }
        fun deliver(entry: RuntimeLog): Boolean {
            checkSnapshot()
            if (lastId?.let { entry.id <= it } == true) return true
            lastId = entry.id
            return entry.expired(cutoff) || !filter.matches(entry) || accept(entry)
        }
        for ((file, length) in segments) {
            checkSnapshot()
            val rows = SegmentInput(file.inputStream(), length).bufferedReader().useLines { lines ->
                lines.mapNotNull { line ->
                    checkSnapshot()
                    runCatching { gatewayJson.decodeFromString<RuntimeLog>(line) }.getOrNull()
                }.sortedBy { it.id }.toList()
            }
            for (row in rows) {
                while (position < recent.size && recent[position].id <= row.id) {
                    if (!deliver(recent[position++])) return@withContext false
                }
                if (!deliver(row)) return@withContext false
            }
        }
        while (position < recent.size) {
            if (!deliver(recent[position++])) return@withContext false
        }
        checkSnapshot()
        true
    }

    suspend fun writeTo(launch: Long?, filter: RuntimeLogFilter, writer: Writer): Int {
        var count = 0
        visit(launch, filter) { entry ->
            writer.appendLine(entry.dumpLine())
            count++
            true
        }
        return count
    }

    private class SegmentInput(input: InputStream, private var left: Long) : FilterInputStream(input) {
        override fun read(): Int {
            if (left == 0L) return -1
            return super.read().also { if (it >= 0) left-- }
        }
        override fun read(bytes: ByteArray, offset: Int, length: Int): Int {
            if (length == 0) return 0
            if (left == 0L) return -1
            return super.read(bytes, offset, minOf(length.toLong(), left).toInt()).also { if (it > 0) left -= it }
        }
    }

    suspend fun clear(launch: Long? = null, all: Boolean = false) = withContext(Dispatchers.IO) {
        synchronized(lock) {
            val target = launch ?: launchId
            val selected = dir.checkedFiles().filter { logPattern.matches(it.name) && (all || it.name.startsWith("$target-")) }
            removals.value++
            activeSegment = null
            if (all || target == launchId) synchronized(liveLock) {
                pending.clear()
                pendingBytes = 0
                dropped = 0
                entries.value = RecentLogs()
            }
            for (file in selected) {
                if (file.delete() || !file.exists()) segmentStats.remove(file.name)
            }
            if (all) dir.resolve(STATS_FILE).delete()
            val remaining = dir.checkedFiles().filter { logPattern.matches(it.name) }
            storage.value = remaining.sumOf { it.length() }
            storedCount.value = remaining.sumOf { countForLocked(it) }
            saveStatsLocked()
            if (remaining.any { all || it.name.startsWith("$target-") }) {
                throw IOException("有部分运行日志无法删除，请重试。")
            }
        }
    }

    suspend fun prune() = withContext(Dispatchers.IO) { synchronized(lock) { pruneLocked() } }

    private fun files() = dir.files().filter { logPattern.matches(it.name) }.sortedWith(compareBy(
        { it.name.substringBefore('-').toLongOrNull() ?: 0 },
        { it.name.substringAfter('-').substringBefore('.').toLongOrNull() ?: 0 },
    ))

    private fun flushLocked() {
        if (!policyAvailable()) return
        if (!config().retainLogs) {
            synchronized(liveLock) {
                pending.clear()
                pendingBytes = 0
                dropped = 0
            }
            return
        }
        recoverInterruptedAppend()
        val through = synchronized(liveLock) {
            if (dropped > 0) {
                makeRoom(512)
                val notice = RuntimeLog(++sequence, Instant.now().toString(), LogLevel.WARN, "Storage",
                    "运行日志写入繁忙，已省略 $dropped 条日志。")
                entries.value = entries.value.appended(notice)
                pending.addLast(notice)
                pendingBytes += notice.estimatedBytes()
                dropped = 0
            }
            pending.lastOrNull()?.id
        } ?: return
        // The current segment is the only file this store appends to. Recheck
        // all files on rollover, expiry, recovery or a possible quota eviction.
        val current = activeSegment
        activeSegment = null
        val previous = current?.let { segmentStats[it.name] }
        val fast = current != null && previous != null && hasFreshStatsLocked(current, current.length())
        val files = if (fast) mutableListOf(current) else files().toMutableList()
        while (true) {
            val batch = synchronized(liveLock) { pending.asSequence().takeWhile { it.id <= through }.take(64).toList() }
            if (batch.isEmpty()) break
            append(batch, files)
            synchronized(liveLock) {
                // Producers can evict part of this batch while append is writing it.
                // Only undo those provisional drops after the write succeeds.
                var evictedDuringWrite = batch.size
                while (pending.firstOrNull()?.id?.let { it <= batch.last().id } == true) {
                    pendingBytes -= pending.removeFirst().estimatedBytes()
                    evictedDuringWrite--
                }
                dropped -= evictedDuringWrite.toLong()
            }
        }
        if (fast) {
            val settings = config()
            val updated = segmentStats.getValue(current.name)
            val bytes = storage.value - previous.bytes + updated.bytes
            val cutoff = System.currentTimeMillis() - settings.logDays * 86_400_000L
            if (files.size == 1 && bytes <= settings.logLimitMB * MEBIBYTE && nextSegmentTime >= cutoff) {
                storage.value = bytes
                storedCount.value += updated.count - previous.count
                activeSegment = current
                return
            }
            pruneLocked()
        } else {
            pruneLocked(files)
        }
    }

    private fun recoverInterruptedAppend() {
        val interrupted = interruptedAppend ?: return
        try {
            Files.newByteChannel(interrupted.file.toPath(), StandardOpenOption.WRITE).use { channel ->
                channel.truncate(interrupted.initialSize)
            }
        } catch (_: NoSuchFileException) {
            // Pruning or clearing removed the interrupted segment.
        }
        segmentStats.remove(interrupted.file.name)
        interruptedAppend = null
    }

    private fun append(records: List<RuntimeLog>, files: MutableList<File>) {
        if (records.isEmpty()) return
        dir.mkdirs()
        val last = files.lastOrNull { it.name.startsWith("$launchId-") }
        val rolling = last == null || last.length() >= (MEBIBYTE / 4)
        val next = if (rolling) {
            dir.resolve("$launchId-${records.first().id.toString().padStart(12, '0')}.jsonl")
        } else last!!
        val initialSize = next.length()
        val existed = next.exists()
        val hadFreshStats = !existed || hasFreshStatsLocked(next, initialSize)
        val previous = if (existed && hadFreshStats) segmentStats[next.name] else null
        val previousModification = next.lastModified()
        val lines = records.map { gatewayJson.encodeToString(it) }
        try {
            appendBatch(next, lines)
        } catch (error: IOException) {
            // Recover this segment before retrying the pending batch or rolling to another file.
            interruptedAppend = InterruptedLogAppend(next, initialSize)
            throw error
        }
        val latest = maxOf(previousModification, clockStart)
        if (next.lastModified() < latest) next.setLastModified(latest)
        if (hadFreshStats) {
            val first = records.minOf { it.recordedAt ?: next.lastModified() }
            segmentStats[next.name] = LogSegmentStats(
                next.length(), next.lastModified(), (previous?.count ?: 0L) + records.mapTo(HashSet()) { it.id }.size,
                minOf(previous?.oldest ?: Long.MAX_VALUE, first),
                maxOf(previous?.newest ?: Long.MIN_VALUE, records.maxOf { it.recordedAt ?: next.lastModified() }),
            )
        } else {
            countForLocked(next)
        }
        if (rolling) {
            files.add(next)
            if (last != null) saveStatsLocked()
        }
    }

    private fun pruneLocked(allFiles: List<File> = files()) {
        if (!policyAvailable()) return
        // Never rewrite a segment with an outstanding partial append. Its rollback
        // offset is valid only for the original file.
        if (interruptedAppend != null && runCatching { recoverInterruptedAppend() }.isFailure) return
        val settings = config()
        val retention = settings.logDays * 86_400_000L
        val cutoff = System.currentTimeMillis() - retention
        val budget = settings.logLimitMB * MEBIBYTE
        var remaining = budget
        var bytes = 0L
        var count = 0L
        var changed = false
        var statsDirty = segmentStats.keys.retainAll(allFiles.mapTo(HashSet()) { it.name })
        val (current, archives) = allFiles.asReversed().partition { it.name.startsWith("$launchId-") }
        activeSegment = null
        nextSegmentTime = Long.MAX_VALUE
        for (segment in current + archives) {
            var size = segment.length()
            if (size in 1..budget) {
                if (!hasFreshStatsLocked(segment, size)) {
                    countForLocked(segment)
                    statsDirty = true
                }
                val stats = segmentStats[segment.name]
                if (stats != null && stats.oldest < cutoff) {
                    val trimmed = runCatching { trimExpired(segment, cutoff) }.getOrDefault(false)
                    if (trimmed) {
                        changed = true
                        statsDirty = true
                        size = segment.length()
                        segmentStats.remove(segment.name)
                        if (size > 0) countForLocked(segment)
                    }
                }
            }
            if (size == 0L || size > remaining) {
                if (size in 1..budget) remaining = 0
                if (segment.delete() || !segment.exists()) {
                    if (segmentStats.remove(segment.name) != null) statsDirty = true
                    changed = true
                    continue
                }
            } else if (activeSegment == null && segment.name.startsWith("$launchId-")) {
                activeSegment = segment
            }
            remaining = (remaining - size).coerceAtLeast(0)
            bytes += size
            count += countForLocked(segment)
            // Reads and visible pages enforce the exact per-entry cutoff. Wake
            // the disk writer when a whole segment expires, rather than rewriting
            // the same segment for every line of a high-volume burst.
            val newest = segmentStats[segment.name]?.newest
            if (newest != null && newest >= cutoff) nextSegmentTime = minOf(nextSegmentTime, newest)
        }
        synchronized(liveLock) {
            val rows = entries.value
            if (rows.any { it.expired(cutoff) }) {
                entries.value = rows.filterNot { it.expired(cutoff) }.fold(RecentLogs()) { list, item -> list.appended(item) }
                changed = true
            }
            if (pending.removeAll { it.expired(cutoff) }) pendingBytes = pending.sumOf { it.estimatedBytes() }
            val live = entries.value.minOfOrNull { it.recordedAt ?: Long.MAX_VALUE } ?: Long.MAX_VALUE
            val first = minOf(nextSegmentTime, live)
            expiration.value = if (first < Long.MAX_VALUE - retention) first + retention else null
        }
        if (statsDirty) saveStatsLocked()
        storage.value = bytes
        storedCount.value = count
        if (changed) removals.value++
    }

    // Only boundary segments need a rewrite. Preserve each retained line, including
    // unknown fields, and publish the replacement atomically under the archive lock.
    private fun trimExpired(segment: File, cutoff: Long): Boolean {
        val temp = dir.resolve("${segment.name}.trim")
        val modified = segment.lastModified()
        var removed = false
        try {
            temp.bufferedWriter().use { out ->
                segment.forEachLine { line ->
                    val entry = runCatching { gatewayJson.decodeFromString<RuntimeLog>(line) }.getOrNull()
                    if ((entry?.recordedAt ?: modified) < cutoff) removed = true
                    else out.appendLine(line)
                }
            }
            if (!removed) return false
            if (temp.length() == 0L) return segment.delete()
            temp.setLastModified(modified)
            atomicReplace(temp, segment)
            return true
        } finally {
            temp.delete()
        }
    }

    private fun hasFreshStatsLocked(segment: File, size: Long): Boolean {
        val cached = segmentStats[segment.name] ?: return false
        return cached.bytes == size && cached.modified == segment.lastModified()
    }

    private fun countForLocked(segment: File): Long {
        val size = segment.length()
        val modified = segment.lastModified()
        segmentStats[segment.name]?.takeIf { it.bytes == size && it.modified == modified }?.let { return it.count }
        val stats = runCatching { scanSegment(segment, size, modified) }.getOrNull() ?: return 0L
        segmentStats[segment.name] = stats
        return stats.count
    }

    private fun loadStatsLocked() {
        val index = dir.resolve(STATS_FILE)
        if (!index.isFile) return
        runCatching {
            index.useLines { lines ->
                for (line in lines) {
                    val cols = line.split('\t')
                    if (cols.size != 5) continue
                    val bytes = cols[1].toLongOrNull() ?: continue
                    val modified = cols[2].substringBefore(':').toLongOrNull() ?: continue
                    val count = cols[2].substringAfter(':', "").toLongOrNull() ?: continue
                    val oldest = cols[3].toLongOrNull() ?: continue
                    val newest = cols[4].toLongOrNull() ?: continue
                    segmentStats[cols[0]] = LogSegmentStats(bytes, modified, count, oldest, newest)
                }
            }
        }
    }

    private fun saveStatsLocked() {
        val index = dir.resolve(STATS_FILE)
        if (segmentStats.isEmpty()) {
            index.delete()
            return
        }
        runCatching {
            dir.mkdirs()
            val temp = dir.resolve("$STATS_FILE.tmp")
            try {
                temp.bufferedWriter().use { out ->
                    for ((name, stats) in segmentStats) {
                        out.write("$name\t${stats.bytes}\t${stats.modified}:${stats.count}\t${stats.oldest}\t${stats.newest}\n")
                    }
                }
                atomicReplace(temp, index)
            } finally {
                temp.delete()
            }
        }
    }

    private fun scanSegment(file: File, size: Long, modified: Long): LogSegmentStats {
        val ids = HashSet<Long>()
        var last = Long.MIN_VALUE
        var first = Long.MAX_VALUE
        file.useLines { lines ->
            for (line in lines) {
                if (line.isBlank()) continue
                val entry = runCatching { gatewayJson.decodeFromString<RuntimeLog>(line) }.getOrNull() ?: continue
                ids.add(entry.id)
                last = maxOf(last, entry.recordedAt ?: modified)
                first = minOf(first, entry.recordedAt ?: modified)
            }
        }
        return LogSegmentStats(size, modified, ids.size.toLong(),
            if (ids.isEmpty()) modified else first, if (ids.isEmpty()) modified else last)
    }
}
