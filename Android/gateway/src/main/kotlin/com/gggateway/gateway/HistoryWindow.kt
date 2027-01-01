package com.gggateway.gateway

import java.time.LocalDate
import java.time.ZoneId

/** A saved invocation range is immutable until the store publishes a new revision.
 * Build its indexes once, off the UI thread. The live window also contains recently
 * finished rows, which bridge the gap while the next range is being loaded. */
class InvocationArchive(
    val records: List<InvocationRecord>,
    val usage: Map<String, Map<String, ModelCycleUsage>> = emptyMap(),
    private val since: Long = Long.MIN_VALUE,
    private val untilExclusive: Long = Long.MAX_VALUE,
) {
    private val ids = HashSet<String>(records.size)
    private val perAccount = mutableMapOf<String?, InvocationTotals>()
    private val labelDates = mutableMapOf<String, Long>()
    private val tierDates = mutableMapOf<String, Long>()
    private val labels = mutableMapOf<String, String>()
    private val tiers = mutableMapOf<String, AccountTier>()
    val accountLabels: Map<String, String> get() = labels
    val accountTiers: Map<String, AccountTier> get() = tiers

    init {
        // queryRange is newest first.
        for (row in records) {
            if (!ids.add(row.id)) continue
            for (id in row.participantAccountIds(since, untilExclusive)) {
                perAccount.getOrPut(id) { InvocationTotals() }.add(row)
            }
            row.forEachAccount { id, label, tier ->
                if (label.isNotBlank() && labels.putIfAbsent(id, label) == null) labelDates[id] = row.startedAt
                if (tier != AccountTier.UNKNOWN && tiers.putIfAbsent(id, tier) == null) tierDates[id] = row.startedAt
            }
        }
    }

    private inline fun InvocationRecord.forEachAccount(visit: (String, String, AccountTier) -> Unit) {
        accountId?.let { visit(it, accountLabel, tier) }
        quotaAttempts?.forEach {
            if (it.accountId.isNotBlank()) visit(it.accountId, it.accountLabel, it.tier)
        }
    }

    // A long-running call can finish after a more recent call from the same
    // account. Never let the older label or tier overwrite a newer one.
    fun labelsWith(additions: List<InvocationRecord>): Map<String, String> = buildMap {
        for (row in additions) row.forEachAccount { id, label, _ ->
            if (label.isNotBlank() && row.startedAt >= (labelDates[id] ?: Long.MIN_VALUE)) putIfAbsent(id, label)
        }
        labels.forEach { (id, value) -> putIfAbsent(id, value) }
    }

    fun tiersWith(additions: List<InvocationRecord>): Map<String, AccountTier> = buildMap {
        for (row in additions) row.forEachAccount { id, _, tier ->
            if (tier != AccountTier.UNKNOWN && row.startedAt >= (tierDates[id] ?: Long.MIN_VALUE)) putIfAbsent(id, tier)
        }
        tiers.forEach { (id, value) -> putIfAbsent(id, value) }
    }

    fun additions(live: Collection<InvocationRecord>): List<InvocationRecord> = live.filterNot { it.id in ids }

    fun accountsWith(additions: List<InvocationRecord>): Map<String?, InvocationCounts> {
        val counts = perAccount.mapValuesTo(mutableMapOf()) { it.value.counts }
        val changed = mutableMapOf<String, InvocationTotals>()
        for (row in additions) {
            for (id in row.participantAccountIds(since, untilExclusive)) {
                changed.getOrPut(id) { perAccount[id]?.copy() ?: InvocationTotals() }.add(row)
            }
        }
        changed.forEach { (id, total) -> counts[id] = total.counts }
        return counts
    }
}

/** Counts and weighted speed can be extended with a few new samples without
 * visiting the archived events again. */
data class InvocationTotals(
    private var total: Int = 0,
    private var success: Int = 0,
    private var errors: Int = 0,
    private var active: Int = 0,
    private var elapsed: Double = 0.0,
    private var generated: Double = 0.0,
    private var firstMs: Double = 0.0,
    private var firstCount: Int = 0,
    var input: Double = 0.0,
    var output: Double = 0.0,
    var cached: Double = 0.0,
    var thinking: Double = 0.0,
) {
    val counts: InvocationCounts get() = InvocationCounts(total, success, errors, active,
        if (elapsed > 0) generated * 1000 / elapsed else null)
    val cancelled: Int get() = total - success - errors - active
    val averageFirstMs: Double? get() = if (firstCount > 0) firstMs / firstCount else null

    fun add(row: InvocationRecord) {
        total++
        when (row.status) {
            InvocationStatus.SUCCESS -> success++
            InvocationStatus.ERROR -> errors++
            InvocationStatus.ACTIVE -> active++
            InvocationStatus.CANCELLED -> Unit
        }
        row.speedSample()?.let { (tokens, ms) ->
            generated += tokens
            elapsed += ms
        }
        if (row.stream && row.status == InvocationStatus.SUCCESS && row.ttftMs != null && row.ttftMs >= 0) {
            firstMs += row.ttftMs
            firstCount++
        }
        input += row.inputTotal ?: 0L
        output += row.outputTotal ?: 0L
        cached += row.cacheTokens.coerceIn(0L, row.inputTokens?.coerceAtLeast(0L) ?: 0L)
        thinking += row.thinkingTokens.coerceAtLeast(0L)
    }
}

fun InvocationRecord.matchesText(term: String, statusLabel: String): Boolean {
    fun String?.hit() = this?.contains(term, ignoreCase = true) == true
    return term.isEmpty() || apiKeyName.hit() || model.hit() || upstreamModel.hit() || accountLabel.hit() ||
        id.hit() || path.hit() || error.hit() || errorStatus.hit() || httpStatus?.toString().hit() ||
        status.label.hit() || statusLabel.hit() || quotaAttempts?.any { it.accountLabel.hit() } == true
}

/** Both inputs are newest first and have already been deduplicated against each other. */
fun visibleInvocations(saved: List<InvocationRecord>, live: List<InvocationRecord>, limit: Int): List<InvocationRecord> {
    if (live.isEmpty()) return saved.take(limit)
    return buildList(minOf(limit, saved.size + live.size)) {
        var i = 0
        var j = 0
        while (size < limit && (i < saved.size || j < live.size)) {
            if (j < live.size && (i == saved.size || live[j].startedAt >= saved[i].startedAt)) add(live[j++])
            else add(saved[i++])
        }
    }
}

/** The picker displays minutes. Include exactly the last displayed minute. */
fun customInvocationRange(startMs: Long, endMs: Long): Pair<Long, Long> {
    fun minute(ms: Long): Long {
        val remainder = Math.floorMod(ms, 60_000L)
        return if (ms < Long.MIN_VALUE + remainder) Long.MIN_VALUE else ms - remainder
    }
    val last = minute(maxOf(startMs, endMs))
    return minute(minOf(startMs, endMs)) to if (last > Long.MAX_VALUE - 60_000L) Long.MAX_VALUE else last + 60_000L
}

class CaptureDay(val day: LocalDate?, val items: List<CaptureSummary>)

fun groupCaptures(
    records: List<CaptureSummary>, category: CaptureCategory?, search: String, zone: ZoneId,
    checkActive: () -> Unit = {},
): List<CaptureDay> {
    val groups = mutableListOf<CaptureDay>()
    var bucket = mutableListOf<CaptureSummary>()
    val term = search.trim()
    for ((index, item) in records.withIndex()) {
        if (index % 128 == 0) checkActive()
        if (category != null && item.category != category) continue
        if (term.isNotEmpty() && !item.clientPath.contains(term, true) && !item.model.contains(term, true) &&
            !item.protocolKind.contains(term, true) && !item.accountLabel.contains(term, true)) continue
        val day = item.timestamp?.atZone(zone)?.toLocalDate()
        if (groups.isEmpty() || groups.last().day != day) {
            bucket = mutableListOf()
            groups.add(CaptureDay(day, bucket))
        }
        bucket.add(item)
    }
    return groups
}
