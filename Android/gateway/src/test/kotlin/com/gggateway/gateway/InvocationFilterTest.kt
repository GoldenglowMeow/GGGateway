package com.gggateway.gateway

import kotlin.test.Test
import kotlin.test.assertEquals
import kotlin.test.assertFalse
import kotlin.test.assertTrue

class InvocationFilterTest {
    private val first = "gemini-4-neon"
    private val second = "gemini-4-carbon"
    private val record = InvocationRecord(
        startedAt = 10, accountId = "b", upstreamModel = second,
        quotaAttempts = listOf(
            QuotaAttempt("a", first, startedAt = 10),
            QuotaAttempt("a", first, startedAt = 12),
            QuotaAttempt("b", second, startedAt = 25),
        ),
    )

    @Test fun matchingUsesOneAttemptForAccountTimeAndModel() {
        assertTrue(record.matchesScope(10, 26, setOf("b", "c"), setOf("unrelated", second)))
        assertFalse(record.matchesScope(10, 25, setOf("b", "c"), setOf(first, second)))
        assertFalse(record.matchesScope(10, 26, setOf("a", "c"), setOf(second, "unrelated")))
        assertEquals(setOf(first), record.modelsInScope(10, 25, emptySet()))
        assertEquals(setOf(first, second), record.modelsInScope(10, 26, setOf("a", "b")))
    }

    @Test fun emptyFiltersIncludeUnassignedCallsAndSingleRequestVariants() {
        val early = InvocationRecord(startedAt = 10, model = "pg-gemini-4-neon-high")
        assertTrue(early.matchesScope())
        assertTrue(early.matchesScope(models = setOf(first, second)))
        assertFalse(early.matchesScope(accounts = setOf("a", "b")))
        val finalOnly = record.copy(accountId = "c", upstreamModel = "gemini-4-hydrogen")
        assertTrue(finalOnly.matchesScope(25, 30, setOf("c"), setOf("gemini-4-hydrogen")))
        assertFalse(finalOnly.matchesScope(10, 25, setOf("c")))
    }
}
