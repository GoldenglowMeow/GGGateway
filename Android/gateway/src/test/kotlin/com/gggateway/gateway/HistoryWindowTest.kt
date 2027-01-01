package com.gggateway.gateway

import java.time.Instant
import java.time.LocalDate
import java.time.ZoneId
import kotlin.test.Test
import kotlin.test.assertEquals
import kotlin.test.assertFailsWith
import kotlin.test.assertFalse
import kotlin.test.assertTrue
import kotlinx.coroutines.CancellationException

class HistoryWindowTest {
    @Test
    fun accountCardsCountParticipationOnceAcrossRetriesAndArchiveHandoff() {
        val row = InvocationRecord(
            startedAt = 10, accountId = "final", status = InvocationStatus.SUCCESS,
            quotaAttempts = listOf(
                QuotaAttempt("before", startedAt = 10, hitRequestLimit = true),
                QuotaAttempt("switched", startedAt = 20, hitTokenLimit = true),
                QuotaAttempt("switched", startedAt = 21, countedCall = true),
            ),
        )
        val empty = InvocationArchive(emptyList(), since = 20, untilExclusive = 30)
        val live = empty.accountsWith(empty.additions(listOf(row)))
        assertEquals(setOf("switched", "final"), live.keys.filterNotNull().toSet())
        assertEquals(1, live["switched"]?.total)
        assertEquals(1, live["final"]?.success)
        val saved = InvocationArchive(listOf(row), since = 20, untilExclusive = 30)
        assertEquals(live, saved.accountsWith(saved.additions(listOf(row))))
        val earlier = InvocationArchive(listOf(row), since = 10, untilExclusive = 20)
        assertEquals("before", earlier.accountsWith(emptyList()).keys.single())
    }

    @Test
    fun callsRemainUniqueThroughCompletionAndArchiveRefresh() {
        val older = InvocationRecord(startedAt = 1, accountId = "a", status = InvocationStatus.SUCCESS)
        val newer = older.copy(id = "newer", startedAt = 3, accountId = "b", status = InvocationStatus.ERROR)
        val inFlight = older.copy(id = "active", startedAt = 2, status = InvocationStatus.ACTIVE)
        val completed = inFlight.copy(status = InvocationStatus.SUCCESS)
        val archive = InvocationArchive(listOf(newer, older))
        val before = archive.additions(listOf(newer, inFlight))
        assertEquals(listOf(inFlight), before)
        assertEquals(listOf(newer, inFlight), visibleInvocations(archive.records, before, limit = 2))
        assertEquals(1, archive.accountsWith(before)["a"]?.active)
        val between = archive.additions(listOf(newer, completed))
        assertEquals(listOf(completed), between)
        assertEquals(2, archive.accountsWith(between)["a"]?.success)
        val next = InvocationArchive(listOf(newer, completed, older))
        assertTrue(next.additions(listOf(newer, completed)).isEmpty())
        assertEquals(archive.accountsWith(between), next.accountsWith(emptyList()))
        assertEquals(listOf(newer, completed), visibleInvocations(next.records, emptyList(), limit = 2))
    }

    @Test
    fun textSearchFindsEarlierAttemptsAndAccountLabelsRemainIndexed() {
        val record = InvocationRecord(accountId = "b", accountLabel = "Second", quotaAttempts = listOf(
            QuotaAttempt("a", accountLabel = "First"),
            QuotaAttempt("b", accountLabel = "Second"),
        ))
        assertTrue(record.matchesText("FIRST", ""))
        assertTrue(record.matchesText("second", ""))
        assertFalse(record.matchesText("third", ""))
        assertEquals(mapOf("a" to "First", "b" to "Second"), InvocationArchive(listOf(record)).accountLabels)
    }

    @Test
    fun aLongRunningCallCannotReplaceNewerAccountMetadataAndUsageIsAddedOnlyOnce() {
        val saved = InvocationRecord(
            startedAt = 3, accountId = "a", accountLabel = "current", tier = AccountTier.PRO,
            status = InvocationStatus.SUCCESS, upstreamModel = "gemini-4-neon", inputTokens = 100L,
        )
        val slow = saved.copy(id = "slow", startedAt = 1, accountLabel = "earlier", tier = AccountTier.FREE)
        val rows = listOf(saved)
        val archive = InvocationArchive(rows, ModelQuotaStore.aggregateUsage(rows))
        val additions = archive.additions(listOf(saved, slow))
        assertEquals("current", archive.labelsWith(additions)["a"])
        assertEquals(AccountTier.PRO, archive.tiersWith(additions)["a"])
        val usage = ModelQuotaStore.aggregateUsage(additions, initial = archive.usage)
        val combined = usage.getValue("a").values.single()
        assertEquals(ModelQuotaStore.aggregateUsage(listOf(saved, slow)), usage)
        assertEquals("current", combined.lastKnownLabel)
        assertEquals(2, combined.calls)
        assertEquals(200L, combined.tokens)
        assertEquals(AccountTier.PRO, combined.lastKnownTier)
        assertEquals(1, archive.usage.getValue("a").values.single().calls)
    }

    @Test
    fun incrementalTotalsUseOnlySuccessfulStreamsForLatencyAndClampCachedTokens() {
        val first = InvocationRecord(status = InvocationStatus.SUCCESS, delivery = "SSE", ttftMs = 20,
            inputTokens = 4, cacheTokens = 8, thinkingTokens = 2)
        val totals = InvocationTotals().apply { add(first) }
        val overlay = totals.copy().apply {
            add(first.copy(status = InvocationStatus.CANCELLED, ttftMs = 1_000))
            add(first.copy(status = InvocationStatus.SUCCESS, ttftMs = 40))
        }
        assertEquals(3, overlay.counts.total)
        assertEquals(1, overlay.cancelled)
        assertEquals(30.0, overlay.averageFirstMs)
        assertEquals(12.0, overlay.cached)
        assertEquals(6.0, overlay.thinking)
        assertEquals(1, totals.counts.total)
        assertEquals(20.0, totals.averageFirstMs)
    }

    @Test
    fun customRangeUsesWholeDisplayedMinutesIncludingAcrossMidnightAndReversedDates() {
        val lastMinute = Instant.parse("2026-03-01T23:59:00Z").toEpochMilli()
        val expected = lastMinute - 60_000 to lastMinute + 60_000
        assertEquals(expected, customInvocationRange(lastMinute - 59_999, lastMinute + 45_000))
        assertEquals(expected, customInvocationRange(lastMinute + 59_999, lastMinute - 1))
        assertEquals(expected, customInvocationRange(lastMinute - 60_000, lastMinute))
    }

    @Test
    fun captureGroupingRespectsTimeZoneCategorySearchAndCancellation() {
        val recent = CaptureSummary("new", createdAt = "2026-03-02T08:00:00Z", category = CaptureCategory.CHAT, model = "Test")
        val older = recent.copy(id = "older", createdAt = "2026-03-02T07:59:59Z")
        val zone = ZoneId.of("America/Los_Angeles")
        val groups = groupCaptures(listOf(recent, older, older.copy(category = CaptureCategory.CONTROL)),
            CaptureCategory.CHAT, "  TEST  ", zone)
        assertEquals(listOf(LocalDate.of(2026, 3, 2), LocalDate.of(2026, 3, 1)), groups.map { it.day })
        assertEquals(listOf(recent, older), groups.flatMap { it.items })
        assertTrue(groupCaptures(listOf(older), null, "absent", zone).isEmpty())
        assertFailsWith<CancellationException> {
            groupCaptures(listOf(recent), null, "", zone) { throw CancellationException() }
        }
    }
}
