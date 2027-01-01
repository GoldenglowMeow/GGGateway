@file:OptIn(kotlinx.serialization.ExperimentalSerializationApi::class)

package com.gggateway.gateway

import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.withContext
import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.decodeFromStream
import kotlinx.serialization.json.encodeToJsonElement
import java.io.BufferedInputStream
import java.io.File
import java.io.FileNotFoundException
import java.io.FilterOutputStream
import java.io.IOException
import java.io.InputStream
import java.io.OutputStream
import java.io.Writer
import java.time.Instant
import java.util.UUID

@Serializable(with = CaptureCategorySerializer::class)
enum class CaptureCategory(val label: String, internal val diskName: String) {
    CHAT("对话请求", "chat"), CONTROL("其他请求", "control")
}

internal object CaptureCategorySerializer :
    StoredEnumSerializer<CaptureCategory>("CaptureCategory", CaptureCategory.entries, CaptureCategory.CONTROL, CaptureCategory::diskName)

@Serializable
data class CaptureSummary(
    val id: String = "",
    @SerialName("invocationID") val invocationId: String? = null,
    val createdAt: String = "",
    val category: CaptureCategory = CaptureCategory.CONTROL,
    val method: String = "",
    val clientPath: String = "",
    val protocolKind: String = "",
    val model: String = "",
    val accountLabel: String = "",
    val stream: Boolean = false,
    val httpStatus: Int = 0,
    val durationMs: Long = 0,
    val byteSize: Long = 0,
    val errorMessage: String? = null,
    val apiKeyId: String? = null,
    val keyVersion: String? = null,
    val delivery: String? = null,
    val responseSaved: Boolean = false,
    val hasTools: Boolean = false,
    val responseTruncated: Boolean = false,
) {
    @kotlinx.serialization.Transient
    val timestamp: Instant? = runCatching { Instant.parse(createdAt) }.getOrNull()

    fun remainingMs(hours: Int, now: Long = System.currentTimeMillis()): Long = runCatching {
        val expires = timestamp?.plusSeconds(hours * 3600L) ?: return 0
        Math.subtractExact(expires.toEpochMilli(), now)
    }.getOrDefault(0)
}

@Serializable
data class CaptureRound(val number: Int = 1, val wireBody: String = "", val rawResponse: String = "")

@Serializable
data class CapturedTraffic(
    val summary: CaptureSummary = CaptureSummary(),
    val clientRequestHeaders: String = "",
    val clientRequestBody: String = "",
    val upstreamWireBody: String = "",
    val upstreamRawResponse: String = "",
    val upstreamRounds: List<CaptureRound> = emptyList(),
    val upstreamChunks: List<String> = emptyList(),
    val upstreamMergedResponse: String = "",
    val clientRawResponse: String = "",
    val clientChunks: List<String> = emptyList(),
    val clientMergedResponse: String = "",
)

class RawTrafficStore(private val dir: File, private val config: () -> GatewayConfig) {
    private val lock = Any()
    private val newestFirst = compareByDescending<CaptureSummary> { it.timestamp }.thenByDescending { it.id }
    private val rejectedStages = mutableSetOf<String>()
    private val records = MutableStateFlow<List<CaptureSummary>>(emptyList())
    val summaries = records.asStateFlow()
    // The summary's byteSize describes the JSON body and validates the sidecar.
    // Keep sidecar lengths separate so old indexes remain readable.
    private val metadataBytes = mutableMapOf<String, Long>()
    private val storage = MutableStateFlow(0L)
    val savedBytes = storage.asStateFlow()

    suspend fun load() = withContext(Dispatchers.IO) {
        synchronized(lock) {
            dir.mkdirs()
            val files = dir.files()
            metadataBytes.clear()
            val summaries = files.filter { it.extension == "json" }.mapNotNull { source ->
                val id = source.nameWithoutExtension
                if (file(id) == null) return@mapNotNull null
                val sidecar = dir.resolve("$id.summary")
                val indexed = readSummary(sidecar)?.takeIf {
                    it.id == id && it.byteSize == source.length() && sidecar.lastModified() >= source.lastModified()
                }
                val summary = indexed ?: extractSummary(source)?.takeIf { it.id.isEmpty() || it.id == id } ?: CaptureSummary()
                normalize(summary, id, source).also {
                    if (indexed == null) runCatching { writeSummary(it.id, gatewayJson.encodeToString(it).toByteArray()) }
                    metadataBytes[id] = sidecar.length()
                }
            }
            for (source in files) {
                if (source.extension in setOf("tmp", "request") ||
                    source.extension == "summary" && file(source.nameWithoutExtension)?.isFile != true) source.delete()
            }
            records.value = summaries.sortedWith(newestFirst)
            pruneLocked()
        }
    }

    internal suspend fun stageRequest(id: String, body: InputStream, length: Int? = null): Boolean = withContext(Dispatchers.IO) {
        val staged = requireNotNull(stagedRequest(id))
        val budget = config().captureLimitMB * MEBIBYTE
        if (length != null && length >= budget) {
            synchronized(lock) { rejectedStages.add(id) }
            return@withContext false
        }
        dir.mkdirs()
        try {
            CaptureQuotaStream(staged.outputStream(), budget).use { body.copyTo(it) }
        } catch (error: IOException) {
            staged.delete()
            synchronized(lock) { rejectedStages.add(id) }
            throw error
        }
        true
    }

    suspend fun save(entry: CapturedTraffic): String? = save(entry, null)

    internal suspend fun discardStage(id: String) = withContext(Dispatchers.IO) {
        synchronized(lock) {
            rejectedStages.remove(id)
            stagedRequest(id)?.delete()
        }
    }

    internal suspend fun saveStaged(entry: CapturedTraffic, wireBodies: List<JsonArray> = emptyList()): String? =
        save(entry, stagedRequest(entry.summary.id), wireBodies)

    private suspend fun save(entry: CapturedTraffic, staged: File?, wireBodies: List<JsonArray> = emptyList()): String? = withContext(Dispatchers.IO) {
        try {
            synchronized(lock) {
                if (staged != null && rejectedStages.remove(entry.summary.id)) return@synchronized null
                val settings = config()
                if (!settings.saveCaptures) return@synchronized null
                val budget = settings.captureLimitMB * MEBIBYTE
                if ((staged?.length() ?: 0) > budget) return@synchronized null
                val detail = file(entry.summary.id) ?: return@synchronized null
                dir.mkdirs()
                val temp = dir.resolve("${entry.summary.id}.tmp")
                try {
                    val initialSummary = normalize(entry.summary, entry.summary.id, temp, fallback = Instant.now())
                    val json = gatewayJson.encodeToJsonElement(entry.copy(summary = initialSummary))
                    CaptureQuotaStream(temp.outputStream(), budget).bufferedWriter().use { output ->
                        staged?.takeIf { it.isFile }?.bufferedReader().use { body ->
                            writeJsonParts(json, { output.write(it) }, requestBody = body, wireBodies = wireBodies)
                        }
                    }
                    val bytes = temp.length()
                    val summary = initialSummary.copy(byteSize = bytes)
                    val metadata = gatewayJson.encodeToString(summary).toByteArray()
                    if (bytes + metadata.size > budget) return@synchronized null
                    atomicReplace(temp, detail)
                    runCatching { writeSummary(summary.id, metadata) }
                    metadataBytes[summary.id] = dir.resolve("${summary.id}.summary").length()
                    val next = records.value.toMutableList()
                    next.removeAll { it.id == summary.id }
                    val insertion = next.binarySearch(summary, newestFirst)
                    next.add(if (insertion < 0) -insertion - 1 else insertion, summary)
                    records.value = next
                    pruneLocked()
                    summary.id.takeIf { detail.isFile }
                } catch (_: IOException) {
                    null
                } finally {
                    temp.delete()
                }
            }
        } finally {
            staged?.delete()
        }
    }

    suspend fun detail(id: String): CapturedTraffic? = withContext(Dispatchers.IO) {
        synchronized(lock) {
            val source = file(id)?.takeIf { it.isFile } ?: return@synchronized null
            runCatching { source.inputStream().buffered().use { gatewayJson.decodeFromStream<CapturedTraffic>(it) } }.getOrNull()
                ?.let { it.copy(summary = normalize(it.summary, id, source)) }
        }
    }

    suspend fun preview(id: String): CapturePreview? = withContext(Dispatchers.IO) {
        val source = file(id) ?: return@withContext null
        val context = currentCoroutineContext()
        runCatching { source.inputStream().use { it.readPreview(context::ensureActive) } }.getOrNull()?.let {
            it.copy(traffic = it.traffic.copy(summary = normalize(it.traffic.summary, id, source)))
        }
    }

    suspend fun exportWireRequest(id: String, roundIndex: Int, destination: () -> Writer): Boolean = withContext(Dispatchers.IO) {
        val source = file(id) ?: return@withContext false
        val context = currentCoroutineContext()
        val input = try { source.inputStream() } catch (_: FileNotFoundException) { return@withContext false }
        input.use {
            val reader = it.openWireBody(roundIndex, context::ensureActive) ?: return@withContext false
            destination().use { writer -> reader.copyTo(writer) }
        }
        true
    }

    suspend fun exportClientRequest(
        id: String,
        headers: String,
        requestLine: String = "",
        destination: () -> Writer,
    ): Boolean = withContext(Dispatchers.IO) {
        val source = file(id) ?: return@withContext false
        val input = try { source.inputStream() } catch (_: FileNotFoundException) { return@withContext false }
        val context = currentCoroutineContext()
        input.use {
            val body = it.openClientRequestBody(context::ensureActive)
            val first = body?.read() ?: -1
            if (requestLine.isBlank() && headers.isBlank() && first < 0) return@withContext false
            destination().use { output ->
                var wrote = false
                if (requestLine.isNotBlank()) {
                    output.write(requestLine)
                    wrote = true
                }
                if (headers.isNotBlank()) {
                    if (wrote) output.write("\n\n")
                    if (requestLine.isNotBlank()) output.write("--- 请求头 ---\n")
                    output.write(headers)
                    wrote = true
                }
                if (first >= 0) {
                    if (wrote) output.write("\n\n")
                    if (requestLine.isNotBlank()) output.write("--- 请求体 ---\n")
                    output.write(first)
                    requireNotNull(body).copyTo(output)
                }
            }
        }
        true
    }

    suspend fun clear() = withContext(Dispatchers.IO) {
        synchronized(lock) {
            val extensions = setOf("json", "summary", "tmp")
            dir.checkedFiles().filter { it.extension in extensions }.forEach { it.delete() }
            val remaining = dir.checkedFiles().filter { it.extension in extensions }
            val ids = remaining.filter { it.extension == "json" }.mapTo(hashSetOf()) { it.nameWithoutExtension }
            records.value = records.value.filter { it.id in ids }
            metadataBytes.clear()
            remaining.filter { it.extension == "summary" }.forEach { metadataBytes[it.nameWithoutExtension] = it.length() }
            storage.value = remaining.sumOf { it.length() }
            if (remaining.isNotEmpty()) throw IOException("有部分请求与响应无法删除，请重试。")
        }
    }

    suspend fun prune() = withContext(Dispatchers.IO) { synchronized(lock) { pruneLocked() } }

    private fun file(id: String): File? = id.takeIf { it.length == 36 && runCatching { UUID.fromString(it).toString() == it }.getOrDefault(false) }
        ?.let { dir.resolve("$it.json") }

    private fun stagedRequest(id: String): File? = file(id)?.resolveSibling("$id.request")

    private fun normalize(summary: CaptureSummary, id: String, source: File,
        fallback: Instant = Instant.ofEpochMilli(source.lastModified())): CaptureSummary {
        val timestamp = summary.timestamp ?: fallback
        val error = summary.errorMessage?.let(DiagnosticRedaction::sanitize)?.takeUtf16Safe(2048)
        return summary.copy(id = id, createdAt = timestamp.toString(), byteSize = source.length(), errorMessage = error)
    }

    private fun readSummary(source: File): CaptureSummary? = if (source.length() in 1..65_536) {
        runCatching { gatewayJson.decodeFromString<CaptureSummary>(source.readText()) }.getOrNull()
    } else null

    private fun writeSummary(id: String, data: ByteArray) {
        val temp = dir.resolve("$id.summary.tmp")
        try {
            temp.writeBytes(data)
            atomicReplace(temp, dir.resolve("$id.summary"))
        } finally {
            temp.delete()
        }
    }

    private val summaryPrefix = Regex("""^\s*\{\s*"summary"\s*:\s*(?=\{)""")

    private fun extractSummary(source: File): CaptureSummary? = runCatching {
        source.inputStream().buffered().use(::readSummaryPrefix)
    }.getOrNull()

    // Captures start with a summary object. Leave the stream at the first byte of the remaining fields.
    private fun readSummaryPrefix(source: BufferedInputStream): CaptureSummary? {
        val buffer = ByteArray(65_536)
        source.mark(buffer.size)
        val length = source.read(buffer)
        if (length <= 0) return null
        val prefix = String(buffer, 0, length, Charsets.ISO_8859_1)
        val start = summaryPrefix.find(prefix)?.range?.last?.plus(1) ?: return null
        var depth = 0
        var quoted = false
        var escaped = false
        for (index in start until prefix.length) {
            val char = prefix[index]
            if (quoted) {
                if (escaped) escaped = false
                else if (char == '\\') escaped = true
                else if (char == '"') quoted = false
            } else when (char) {
                '"' -> quoted = true
                '{' -> depth++
                '}' -> if (--depth == 0) {
                    val summary = gatewayJson.decodeFromString<CaptureSummary>(String(buffer, start, index + 1 - start, Charsets.UTF_8))
                    source.reset()
                    source.skip(index + 1L)
                    return summary
                }
            }
        }
        return null
    }

    private fun delete(id: String): Boolean {
        val detail = file(id) ?: return false
        if (detail.exists() && !detail.delete()) return false
        val sidecar = dir.resolve("$id.summary")
        if (sidecar.delete() || !sidecar.exists()) metadataBytes.remove(id)
        return true
    }

    private fun pruneLocked() {
        val settings = config()
        val cutoff = Instant.now().minusSeconds(settings.captureHours * 3600L)
        val budget = settings.captureLimitMB * MEBIBYTE
        var remaining = budget
        val next = records.value.filter { entry ->
            val current = entry.timestamp?.let { it >= cutoff } == true
            val cost = entry.byteSize + (metadataBytes[entry.id] ?: 0L)
            if (current && cost <= remaining) {
                remaining -= cost
                true
            } else {
                // A file too large for the entire quota cannot have disqualified any of its neighbours.
                if (current && cost <= budget) remaining = 0
                if (delete(entry.id)) false
                else {
                    remaining = (remaining - cost).coerceAtLeast(0)
                    true
                }
            }
        }
        storage.value = next.sumOf { it.byteSize } + metadataBytes.values.sum()
        if (next != records.value) records.value = next
    }
}

private class CaptureQuotaStream(output: OutputStream, private var remaining: Long) : FilterOutputStream(output) {
    override fun write(byte: Int) {
        reserve(1)
        out.write(byte)
    }

    override fun write(bytes: ByteArray, offset: Int, length: Int) {
        reserve(length)
        out.write(bytes, offset, length)
    }

    private fun reserve(length: Int) {
        if (length > remaining) throw IOException("Capture exceeds storage quota")
        remaining -= length
    }
}
