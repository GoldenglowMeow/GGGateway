package com.gggateway.gateway

import java.io.File
import java.io.IOException
import java.nio.file.Files
import java.time.Instant
import java.util.UUID
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import kotlin.test.Test
import kotlin.test.assertEquals
import kotlin.test.assertFailsWith
import kotlin.test.assertNotNull
import kotlin.test.assertNull
import kotlin.test.assertTrue
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.async
import kotlinx.coroutines.cancelAndJoin
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout

class StorageRecoveryTest {
    private fun fixture(block: suspend (File, CoroutineScope) -> Unit) = runBlocking {
        val root = Files.createTempDirectory("store-recovery").toFile()
        val job = SupervisorJob()
        try {
            block(root, CoroutineScope(Dispatchers.IO + job))
        } finally {
            job.cancelAndJoin()
            root.deleteRecursively()
        }
    }

    @Test fun unreadableSettingsNeverApplyFallbackLogRetention() = fixture { dir, scope ->
        val old = Instant.now().minusSeconds(40L * 86400)
        val file = dir.resolve("${old.toEpochMilli()}-000000000001.jsonl")
        file.writeText(gatewayJson.encodeToString(RuntimeLog(1, old.toString(), message = "old")) + "\n")
        assertTrue(file.setLastModified(old.toEpochMilli()))
        var settings: GatewayConfig? = null
        val logs = RuntimeLogStore(dir, { settings ?: GatewayConfig() }, scope, policyAvailable = { settings != null })
        logs.log("App", "waiting")
        logs.prune()
        logs.page(null)
        assertTrue(file.exists())
        settings = GatewayConfig(logDays = 90)
        logs.prune()
        assertTrue(file.exists())
        assertEquals(1L, logs.savedCount.value)
        settings = GatewayConfig()
        logs.prune()
        assertEquals(0L, logs.savedCount.value)
    }

    @Test fun failedDeletesKeepReadableRowsAndReportPartialFailure() = fixture { root, scope ->
        // Do not rely on process permissions (tests can run as root).
        val dir = object : File(root.path) {
            override fun listFiles(): Array<File>? = super.listFiles()?.map {
                object : File(it.path) { override fun delete() = false }
            }?.toTypedArray()
        }
        val config = GatewayConfig(saveCaptures = true)
        val captures = RawTrafficStore(dir) { config }
        val id = UUID.randomUUID().toString()
        assertEquals(id, captures.save(CapturedTraffic(CaptureSummary(id), clientRequestBody = "probe")))
        assertFailsWith<IOException> { captures.clear() }
        assertEquals(id, captures.summaries.value.single().id)
        assertEquals("probe", captures.detail(id)?.clientRequestBody)
        val logs = RuntimeLogStore(dir, { config }, scope)
        logs.log("App", "first")
        logs.page(null)
        assertFailsWith<IOException> { logs.clear(all = true) }
        assertEquals(1L, logs.savedCount.value)
        assertEquals("first", logs.page(null).single().message)
    }

    @Test fun logExportDoesNotBlockFlushAndDoesNotIncludeNewRows() = fixture { dir, scope ->
        val logs = RuntimeLogStore(dir, { GatewayConfig() }, scope)
        logs.log("App", "seed")
        val entered = CompletableDeferred<Unit>()
        val release = CountDownLatch(1)
        val exported = mutableListOf<Long>()
        val writer = scope.async {
            logs.visit(null) {
                exported.add(it.id)
                entered.complete(Unit)
                check(release.await(10, TimeUnit.SECONDS))
                true
            }
        }
        try {
            withTimeout(5_000) { entered.await() }
            repeat(3) { batch ->
                repeat(900) { logs.log("App", "row-$batch-$it") }
                assertEquals(1L + (batch + 1) * 900, logs.page(null, limit = 1).first().id)
            }
            assertEquals(2701L, logs.savedCount.value)
        } finally {
            release.countDown()
        }
        assertTrue(writer.await())
        assertEquals(listOf(1L), exported)
    }

    @Test fun pendingLogsStayBoundedAndReportOverflow() = fixture { dir, _ ->
        // A stopped writer simulates a storage pause without timing assumptions.
        val stopped = SupervisorJob().also { it.cancel() }
        val config = GatewayConfig()
        val logs = RuntimeLogStore(dir, { config }, CoroutineScope(stopped + Dispatchers.IO))
        repeat(5_000) { logs.log("App", "line $it") }
        assertTrue(logs.page(null).any { it.level == LogLevel.WARN && "已省略" in it.message })
        assertTrue(logs.savedCount.value in 1L..4096L)
    }

    @Test fun slowWriteReportsOnlyEntriesThatWereActuallyLost() = fixture { root, scope ->
        for (failFirstWrite in listOf(false, true)) {
            val entered = CompletableDeferred<Int>()
            val resume = CountDownLatch(1)
            val logs = RuntimeLogStore(root.resolve("batch-$failFirstWrite"), { GatewayConfig() }, scope) { file, lines ->
                if (entered.complete(lines.size)) {
                    check(resume.await(10, TimeUnit.SECONDS))
                    if (failFirstWrite) throw IOException("simulated write failure")
                }
                file.appendText(lines.joinToString("\n", postfix = "\n"))
            }
            val submitted: Int
            try {
                repeat(256) { logs.log("Test", "start-$it") }
                val batch = withTimeout(5_000) { entered.await() }
                // Force part of the current disk batch out of the pending queue.
                submitted = 4096 + minOf(batch, 4)
                repeat(submitted - 256) { logs.log("Test", "more-$it") }
            } finally {
                resume.countDown()
            }
            val rows = mutableListOf<RuntimeLog>()
            assertTrue(logs.visit(null) { rows.add(it); true })
            val retained = rows.filter { it.category == "Test" }.map { it.id }.toSet().size
            val warnings = rows.filter { it.category == "Storage" && "已省略" in it.message }
            if (failFirstWrite) {
                assertTrue(retained < submitted)
                assertTrue("已省略 ${submitted - retained} 条" in warnings.single().message)
            } else {
                assertEquals(submitted, retained)
                assertTrue(warnings.isEmpty())
            }
        }
    }

    @Test fun byteOffsetsSurviveUnicodeBrokenLinesAndReopen() = fixture { dir, _ ->
        val settings = GatewayConfig()
        val record = InvocationRecord(status = InvocationStatus.SUCCESS,
            events = listOf(InvocationEvent(title = "首字", detail = "🙂".repeat(18_000))))
        val file = dir.resolve("${QuotaDay.key()}-00001.jsonl")
        file.writeText("已损坏\n\r\n" + gatewayJson.encodeToString(record) + "\r\n{partial")
        val store = InvocationStore(dir) { settings }
        store.prune()
        assertEquals(record, store.detail(record.id))
        val next = record.copy(id = "next", events = listOf(InvocationEvent(title = "完成")))
        store.finish(next)
        val reopened = InvocationStore(dir) { settings }
        reopened.prune()
        assertEquals(next, reopened.detail("next"))
        assertEquals(record, reopened.detail(record.id))
        reopened.clearCompleted()
        assertNull(reopened.detail(record.id))
    }

    @Test fun knownOversizeRequestSkipsStagingWithoutPublishingEmptyCapture() = fixture { dir, _ ->
        val store = RawTrafficStore(dir) { GatewayConfig(saveCaptures = true, captureLimitMB = 1) }
        val id = UUID.randomUUID().toString()
        store.stageRequest(id, byteArrayOf(1).inputStream(), 2 * 1024 * 1024)
        assertTrue(dir.listFiles().orEmpty().isEmpty())
        assertNull(store.saveStaged(CapturedTraffic(CaptureSummary(id))))
        assertTrue(store.summaries.value.isEmpty())
        assertNotNull(store.save(CapturedTraffic(CaptureSummary(id), clientRequestBody = "ok")))
    }
}
