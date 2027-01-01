package com.gggateway.gateway

import java.io.IOException
import java.nio.file.Files
import java.time.Instant
import kotlin.test.Test
import kotlin.test.assertEquals
import kotlin.test.assertFailsWith
import kotlin.test.assertFalse
import kotlin.test.assertTrue

class QuotaCycleTest {
    private val flash = "gemini-3.8-flash"
    private val neon = "gemini-4-neon"
    private val account = Account(id = "a", label = "A", tier = AccountTier.FREE, signedIn = true)
    private val store = ModelQuotaStore()

    @Test fun sortingUsesTransitiveScoresForPoolAndSingle() {
        // With pairwise tolerance the first three values compare equal in
        // adjacent pairs only, and the longer sequence can break TimSort.
        for (tokens in listOf(
            listOf(120000, 120400, 120800),
            listOf(122972, 122241, 120757, 121814, 122563, 122168, 121501, 120830,
                120678, 120947, 122626, 120790, 120398, 121488, 122697, 120907,
                120353, 120831, 121831, 122807, 122364, 120345, 122369, 122061,
                121208, 122854, 120335, 122609, 120711, 120077, 120527, 121037),
        )) {
            val accounts = tokens.indices.map { account.copy(id = "a$it") }
            val records = accounts.mapIndexed { i, a ->
                InvocationRecord(accountId = a.id, model = flash, status = InvocationStatus.SUCCESS,
                    quotaAttempts = listOf(QuotaAttempt(a.id, flash, countedCall = true, tokens = tokens[i].toLong())))
            }
            val usage = ModelQuotaStore.aggregateUsage(records)
            for (scope in listOf(null, "a0")) {
                val row = store.computeModelStats(listOf(flash), Catalog.merge(accounts), accounts,
                    usageByAccount = usage, period = QuotaPeriod.CURRENT, scopedAccountId = scope).first.single()
                val expected = if (scope == null) tokens.sortedDescending() else listOf(tokens.first())
                assertEquals(expected, row.perAccount.map { it.tokens.toInt() })
                assertEquals(if (scope == null) accounts.size else 1, row.calls)
            }
        }
    }

    @Test fun poolHighlightsOnlyTheSharedRestriction() {
        val accounts = listOf(account, account.copy(id = "b"))
        val req = ModelCycleUsage(calls = 2, tokens = 19, hitRequestLimit = true, lastRequestLimitAt = 10)
        val tok = ModelCycleUsage(calls = 2, tokens = 19, hitTokenLimit = true, lastTokenLimitAt = 10)
        val both = req.copy(hitTokenLimit = true, lastTokenLimitAt = 10)
        fun check(first: ModelCycleUsage, second: ModelCycleUsage, expected: QuotaRestrictionKind) {
            val usage = mapOf("a" to mapOf(flash to first), "b" to mapOf(flash to second))
            val row = store.computeModelStats(listOf(flash), Catalog.merge(accounts), accounts,
                usageByAccount = usage, period = QuotaPeriod.CURRENT, scopedAccountId = null).first.single()
            assertEquals(expected, row.restriction)
            assertEquals(0, row.remainingRequests)
        }
        assertTrue(QuotaRestrictionKind.REQUESTS.restrictsRequests)
        assertFalse(QuotaRestrictionKind.REQUESTS.restrictsTokens)
        assertFalse(QuotaRestrictionKind.MIXED.restrictsTokens)
        assertFalse(QuotaRestrictionKind.MIXED.restrictsRequests)
        check(req, req, QuotaRestrictionKind.REQUESTS)
        check(tok, both, QuotaRestrictionKind.TOKENS)
        check(both, both, QuotaRestrictionKind.BOTH)
        check(tok, req, QuotaRestrictionKind.MIXED)
    }

    @Test fun partialDirectoryUsesTheSameBuiltInFallbackAsRequests() {
        val pro = account.copy(tier = AccountTier.PRO, models = listOf(CatalogModel(flash)))
        val catalog = Catalog.merge(listOf(pro))
        val usage = ModelCycleUsage(calls = 1, tokens = 19)
        for (scope in listOf(null, pro.id)) {
            val row = store.computeModelStats(listOf(neon), catalog, listOf(pro),
                usageByAccount = mapOf(pro.id to mapOf(neon to usage)), period = QuotaPeriod.CURRENT, scopedAccountId = scope).first.single()
            assertEquals(50, row.capRequests)
            assertEquals(49, row.remainingRequests)
        }
        for (blocked in listOf(pro.copy(enabled = false), pro.copy(tier = AccountTier.FREE),
            pro.copy(models = listOf(CatalogModel(neon, minimumTier = AccountTier.ULTRA))))) {
            assertEquals(0, store.accountStat(blocked, neon, usage, QuotaPeriod.CURRENT, catalog).remainingRequests)
        }
        assertFalse(store.accountStat(pro, "retired", usage, QuotaPeriod.CURRENT, catalog).isEligible)
    }

    @Test fun selectorUsesTheSameCycleTierAndDeletedAccountsAsTheDetails() {
        val prior = mapOf(flash to ModelCycleUsage(calls = 2, lastKnownTier = AccountTier.ULTRA))
        val usage = mapOf(account.id to prior, "deleted" to prior)
        fun choices(period: QuotaPeriod) = ModelQuotaStore.cycleAccounts(listOf(account), usage, emptyMap(), emptyMap(), period)
        assertEquals(listOf(AccountTier.ULTRA, AccountTier.ULTRA), choices(QuotaPeriod.PREVIOUS).map { it.tier })
        assertEquals(AccountTier.FREE, choices(QuotaPeriod.CURRENT).first().tier)
        val deleted = ModelQuotaStore.cycleAccounts(emptyList(), mapOf("deleted" to prior), emptyMap(), emptyMap(), QuotaPeriod.PREVIOUS)
        assertEquals("deleted", deleted.single().id)
        assertFalse(deleted.single().enabled)
    }

    @Test fun participationUsesAttemptDatesAndDeduplicatesRetries() {
        val record = InvocationRecord(
            startedAt = 10, accountId = "final", model = flash, status = InvocationStatus.SUCCESS,
            quotaAttempts = listOf(
                QuotaAttempt("prior", flash, startedAt = 10, hitRequestLimit = true),
                QuotaAttempt("b", flash, startedAt = 20, hitTokenLimit = true),
                QuotaAttempt("b", flash, startedAt = 22, countedCall = true, tokens = 19),
                QuotaAttempt("b", flash, startedAt = 23, recovered = true),
            ),
        )
        assertEquals(setOf("prior"), record.participantAccountIds(10, 20))
        assertEquals(setOf("b", "final"), record.participantAccountIds(20, 30))
        assertEquals(setOf("final"), record.copy(quotaAttempts = null).participantAccountIds(10, 20))
        for (id in listOf("prior", "b", "final")) {
            assertEquals(record.matchesScope(20, 30, setOf(id)), id in record.participantAccountIds(20, 30))
        }
        val usage = ModelQuotaStore.aggregateUsage(listOf(record))
        assertEquals(1, usage.values.sumOf { it[flash]?.calls ?: 0 })
        assertEquals(19L, usage.values.sumOf { it[flash]?.tokens ?: 0L })
    }

    @Test fun dailyDenialsStayInTheirOwnCyclesAcrossRetries() {
        val dir = Files.createTempDirectory("quota-day").toFile()
        try {
            val midnight = QuotaDay.start(Instant.now()).toEpochMilli()
            for (sameMetric in listOf(true, false)) {
                var time = midnight - 2000
                val trace = InvocationTrace(InvocationStore(dir) { GatewayConfig() },
                    InvocationRecord(accountId = account.id, startedAt = time, model = flash)).also { it.wallClockMs = { time } }
                trace.enableQuotaTracking()
                trace.select(account, RoutingStrategy.STICKY)
                trace.recordDailyQuotaHit(account.id, flash, hitRequests = true, hitTokens = false)
                time += 5000
                trace.recordDailyQuotaHit(account.id, flash, hitRequests = sameMetric, hitTokens = !sameMetric)
                trace.select(account.copy(id = "b"), RoutingStrategy.STICKY)
                trace.recordUpstreamCallAccepted("b", flash)
                val records = listOf(trace.record)
                val prior = ModelQuotaStore.aggregateUsage(records, untilExclusive = midnight)
                val current = ModelQuotaStore.aggregateUsage(records, since = midnight)
                assertEquals(midnight - 2000, prior[account.id]?.get(flash)?.lastRequestLimitAt)
                assertEquals(sameMetric, current[account.id]?.get(flash)?.hitRequestLimit)
                assertEquals(!sameMetric, current[account.id]?.get(flash)?.hitTokenLimit)
                assertEquals(1, current["b"]?.get(flash)?.calls)
            }
        } finally {
            dir.deleteRecursively()
        }
    }

    @Test fun unreadableQuotaSettingsAreRetriedBeforeAnyWrite() {
        val dir = Files.createTempDirectory("quota-storage").toFile()
        try {
            val file = dir.resolve("quota.json")
            val original = ModelQuotaCap(251, 1000000)
            ModelQuotaStore(file).setCap(original, neon, AccountTier.PRO)
            val intact = file.readText()
            val broken = intact.take(12)
            file.writeText(broken)
            val reopened = ModelQuotaStore(file)
            val preview = store.previewImport("""{"Pro":{"pg-gemini-3.8-flash":[7,8]}}""")
            assertTrue(reopened.readFailed.value)
            assertFailsWith<IOException> { reopened.setCap(original, flash, AccountTier.PRO) }
            assertFailsWith<IOException> { reopened.restoreDefault(neon, AccountTier.PRO) }
            assertFailsWith<IOException> { reopened.applyImport(preview) }
            assertFailsWith<IOException> { reopened.restoreAllDefaults() }
            assertEquals(broken, file.readText())
            file.writeText(intact)
            reopened.applyImport(preview)
            assertFalse(reopened.readFailed.value)
            val recovered = ModelQuotaStore(file)
            assertEquals(original, recovered.cap(neon, AccountTier.PRO))
            assertEquals(7, recovered.cap(flash, AccountTier.PRO).maxRequests)
        } finally {
            dir.deleteRecursively()
        }
    }
}
