package com.gggateway.gateway

import java.io.File
import java.io.IOException
import java.io.StringWriter
import java.nio.file.Files
import java.time.Instant
import java.util.UUID
import kotlin.test.Test
import kotlin.test.assertEquals
import kotlin.test.assertFailsWith
import kotlin.test.assertFalse
import kotlin.test.assertNotNull
import kotlin.test.assertNull
import kotlin.test.assertTrue
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Job
import kotlinx.coroutines.runBlocking

class StorageRetentionTest {
    private fun fixture(block: suspend (File) -> Unit) = runBlocking {
        val root = Files.createTempDirectory("storage-retention").toFile()
        try {
            block(root)
        } finally {
            root.deleteRecursively()
        }
    }

    @Test
    fun failedEnumerationAndPartialClearKeepRemainingInvocationsDiscoverable() = fixture { root ->
        val settings = GatewayConfig()
        val row = InvocationRecord(status = InvocationStatus.SUCCESS)
        InvocationStore(root) { settings }.finish(row)
        var canRead = true
        var canDelete = false
        val directory = object : File(root.path) {
            override fun listFiles(): Array<File>? {
                if (!canRead) return null
                return super.listFiles()?.map { file ->
                    object : File(file.path) {
                        override fun delete() = canDelete && super.delete()
                    }
                }?.toTypedArray()
            }
        }
        val store = InvocationStore(directory) { settings }
        store.prune()
        canRead = false
        assertFailsWith<IOException> { store.clearCompleted() }
        assertEquals(1, store.savedCount.value)
        canRead = true
        assertFailsWith<IOException> { store.clearCompleted() }
        assertEquals(1, store.savedCount.value)
        assertTrue(store.contains(row.id))
        assertEquals(row.id, store.query(0).single().id)
        canDelete = true
        val beforeClear = store.clearRevision.value
        store.clearCompleted()
        assertTrue(store.clearRevision.value > beforeClear)
        assertFalse(store.contains(row.id))
        assertEquals(0, store.savedCount.value)
        assertTrue(store.query(0).isEmpty())
    }

    @Test
    fun diskHistoryExpiresAcrossDaysEvenWhenNewCallsAreOnlyInMemory() = fixture { root ->
        val oldDay = Instant.now().minusSeconds(2 * 86_400L)
        val old = InvocationRecord(startedAt = oldDay.toEpochMilli(), status = InvocationStatus.SUCCESS)
        root.resolve("${QuotaDay.key(oldDay)}-00001.jsonl").writeText(gatewayJson.encodeToString(old) + "\n")
        val store = InvocationStore(root) { GatewayConfig(retainInvocations = false, invocationDays = 1) }
        store.prune(oldDay)
        assertTrue(store.contains(old.id))
        val fresh = InvocationRecord(status = InvocationStatus.SUCCESS)
        store.finish(fresh)
        assertEquals(listOf(fresh), store.query(0))
        assertFalse(store.contains(old.id))
        assertTrue(store.contains(fresh.id))
        assertEquals(0, store.savedCount.value)
    }

    @Test
    fun archivedRangesExcludeLiveCallsUntilCompletion() = fixture { root ->
        val store = InvocationStore(root) { GatewayConfig() }
        val row = InvocationRecord(status = InvocationStatus.ACTIVE)
        store.publish(row)
        assertEquals(listOf(row), store.query(0))
        assertTrue(store.queryRange(0, includeActive = false).isEmpty())
        val done = row.copy(status = InvocationStatus.SUCCESS)
        store.finish(done)
        assertEquals(listOf(done), store.queryRange(0, includeActive = false))
    }

    @Test
    fun mixedLogSegmentUsesEventTimeAndInvalidatesPreviouslyLoadedPages() = fixture { root ->
        val now = Instant.now()
        val old = now.minusSeconds(11 * 86_400L)
        val launch = old.toEpochMilli()
        val file = root.resolve("$launch-000000000001.jsonl")
        val rows = listOf(RuntimeLog(1, old.toString(), message = "old"), RuntimeLog(2, now.toString(), message = "new"))
        file.writeText(rows.joinToString("\n", postfix = "\n") { gatewayJson.encodeToString(it) })
        assertTrue(file.setLastModified(now.toEpochMilli()))
        root.resolve("line-counts.tsv").writeText("${file.name}\t${file.length()}\t${file.lastModified()}:2\n")
        // Control all archive writes synchronously via prune()/page().
        val scope = CoroutineScope(Job().also { it.cancel() })
        var config = GatewayConfig(logDays = 30)
        val logs = RuntimeLogStore(root, { config }, scope)
        logs.prune()
        assertEquals(2, logs.page(launch).size)
        val revision = logs.archiveRevision.value
        config = GatewayConfig(logDays = 1)
        logs.prune()
        assertTrue(logs.archiveRevision.value > revision)
        assertEquals(1, logs.savedCount.value)
        assertEquals(file.length(), logs.savedBytes.value)
        assertEquals(listOf(rows.last()), logs.page(launch))
        assertTrue(logs.page(launch, limit = 1, filter = RuntimeLogFilter(term = "old")).isEmpty())
        val exported = mutableListOf<RuntimeLog>()
        logs.visit(launch) { exported.add(it) }
        assertEquals(listOf(rows.last()), exported)
        val writer = StringWriter()
        assertEquals(0, logs.writeTo(launch, RuntimeLogFilter(term = "old"), writer))
        assertTrue(writer.toString().isEmpty())
        assertEquals(1, logs.writeTo(launch, RuntimeLogFilter(term = "new"), writer))
        assertEquals(rows.last().dumpLine(), writer.toString().trimEnd())
        assertFalse(file.readText().contains("old"))
        val restarted = RuntimeLogStore(root, { config }, scope)
        restarted.prune()
        assertEquals(listOf(rows.last()), restarted.page(launch))
    }

    @Test
    fun archiveEvictionInvalidatesTheLaunchPickerAndItsRows() = fixture { root ->
        val old = Instant.now().minusSeconds(600)
        val launch = old.toEpochMilli()
        root.resolve("$launch-000000000001.jsonl").writeText(
            gatewayJson.encodeToString(RuntimeLog(1, old.toString(), message = "old")) + "\n",
        )
        val logs = RuntimeLogStore(root, { GatewayConfig(logLimitMB = 1) }, CoroutineScope(Job().also { it.cancel() }))
        logs.prune()
        val revision = logs.archiveRevision.value
        assertEquals(launch, logs.launches().single().id)
        val large = "大".repeat(8000)
        repeat(3) {
            repeat(20) { logs.log("batch", large) }
            logs.page(null, limit = 1)
        }
        assertTrue(logs.archiveRevision.value > revision)
        assertTrue(logs.launches().isEmpty())
        assertTrue(logs.page(launch).isEmpty())
        assertEquals(0, logs.writeTo(launch, RuntimeLogFilter(), StringWriter()))
        logs.visit(launch) { error("evicted row was exported") }
    }

    @Test
    fun sidecarRebuildAndOversizedSaveRespectTheSameStorageBudget() = fixture { root ->
        val settings = GatewayConfig(saveCaptures = true, captureLimitMB = 1)
        val store = RawTrafficStore(root) { settings }
        val id = UUID.randomUUID().toString()
        val item = CapturedTraffic(CaptureSummary(id), clientRequestBody = "{}")
        assertEquals(id, store.save(item))
        val body = root.resolve("$id.json")
        val sidecar = root.resolve("$id.summary")
        assertEquals(body.length(), store.summaries.value.single().byteSize)
        assertTrue(sidecar.length() > 0)
        assertEquals(body.length() + sidecar.length(), store.savedBytes.value)
        assertTrue(sidecar.delete())
        val reopened = RawTrafficStore(root) { settings }
        reopened.load()
        assertTrue(sidecar.length() > 0)
        assertEquals(body.length() + sidecar.length(), reopened.savedBytes.value)
        val oversized = item.copy(summary = CaptureSummary(UUID.randomUUID().toString()),
            clientRequestBody = "x".repeat(1_048_576 - body.length().toInt() - 64))
        assertNull(reopened.save(oversized))
        assertNotNull(reopened.detail(id))
        assertEquals(setOf(body, sidecar), root.listFiles()!!.toSet())
        reopened.clear()
        assertEquals(0L, reopened.savedBytes.value)
    }
}
