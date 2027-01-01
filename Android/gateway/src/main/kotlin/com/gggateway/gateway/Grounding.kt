package com.gggateway.gateway

import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import okio.utf8Size

internal fun JsonElement.groundingLink(): JsonElement? =
    (0..2).firstNotNullOfOrNull { index -> this[index]?.takeIf { !it[0].text.isNullOrBlank() } }

internal class Grounding(private val indexParts: Boolean = false) {
    private data class Reference(val slot: Int, val confidence: Double?)
    private data class Support(val segment: JsonObject?, val references: List<Reference>)
    private data class Pending(val order: Int, val segment: JsonObject?, val ref: Reference)

    private val slots = mutableListOf<Int?>()
    private val sources = mutableListOf<JsonObject>()
    private val sourceIndices = mutableMapOf<JsonObject, Int>()
    private val queries = linkedSetOf<String>()
    private val supports = linkedSetOf<Support>()
    private val byPart = mutableMapOf<Int, MutableList<Support>>()
    private val waiting = mutableMapOf<Int, MutableList<Pending>>()
    private var referenceOrder = 0
    // Replayed references originally received without a source table keep
    // their cumulative indices, even if a later frame also has fresh sources.
    private val detached = mutableSetOf<Support>()
    private val emitted = mutableMapOf<JsonObject?, MutableSet<Int>>()
    private var entryPoint: JsonObject? = null
    val sourceCount: Int get() = sources.size
    var omittedReferences = false
        private set

    fun add(wire: JsonArray, emitDelta: Boolean = true): JsonObject? {
        val startingSource = sources.size
        val startingSlot = slots.size
        val table = wire.at(1).items
        val refs = wire.at(2).items.take(4096 - supports.size)
        if (table.size > 4096 - slots.size || refs.size < wire.at(2).items.size) omittedReferences = true
        // If any reference is outside this table the whole frame uses stream indices.
        val local = table.isNotEmpty() && refs.none { support ->
            support[1].items.any { (it.integer ?: -1) >= table.size }
        }
        val offset = if (local) slots.size else 0
        val newQueries = mutableListOf<String>()
        val entry = objectOf("renderedContent" to value(wire.at(0)[0].text?.takeIf(String::isNotBlank)),
            "sdkBlob" to value(wire.at(0)[1].text?.takeIf(String::isNotBlank))).takeIf { it.isNotEmpty() }
        val newEntry = entry?.takeUnless { it == entryPoint }
        if (entry != null) entryPoint = entry
        table.take(4096 - slots.size).mapTo(slots) { raw ->
            val link = raw.groundingLink() ?: return@mapTo null
            val uri = link[0].text
            val image = raw[1] === link
            val source = objectOf((if (image) "image" else "web") to objectOf(
                (if (image) "sourceUri" else "uri") to value(uri), "title" to value(link[1].text)))
            sourceIndices.getOrPut(source) { sources.size.also { sources.add(source) } }
        }

        // Only a new reference or a newly arrived slot can change the delta.
        // Preserve the wire order even if the source table resolves several slots at once.
        val ready = linkedMapOf<JsonObject?, MutableMap<Int, Double?>>()
        fun resolve(segment: JsonObject?, ref: Reference) {
            val index = slots[ref.slot] ?: return
            if (emitted[segment]?.contains(index) == true) return
            val refsForSegment = ready.getOrPut(segment) { linkedMapOf() }
            if (refsForSegment[index] == null) refsForSegment[index] = ref.confidence
        }
        if (emitDelta && waiting.isNotEmpty()) {
            val arrived = mutableListOf<Pending>()
            for (slot in startingSlot until slots.size) waiting.remove(slot)?.let(arrived::addAll)
            arrived.sortBy { it.order }
            for (entry in arrived) resolve(entry.segment, entry.ref)
        }
        for (raw in refs) {
            val segment = objectOf("partIndex" to value(raw[0][0].integer), "startIndex" to value(raw[0][1].integer),
                "endIndex" to value(raw[0][2].integer), "text" to value(raw[0][3].text)).takeIf { it.isNotEmpty() }
            val references = raw[1].items.mapIndexedNotNull { index, entry ->
                val slot = entry.integer?.takeIf { it in 0..<4096 } ?: return@mapIndexedNotNull null
                Reference(slot, raw[2][index].number)
            }.distinct()
            if (references.isEmpty()) continue
            val support = Support(segment, references)
            if (table.isEmpty()) detached.add(support)
            val mapped = if (offset > 0 && support !in detached) {
                Support(segment, references.map { it.copy(slot = it.slot + offset) })
            } else support
            if (!supports.add(mapped)) continue
            if (indexParts) byPart.getOrPut(segment["partIndex"].integer ?: 0) { mutableListOf() }.add(mapped)
            if (emitDelta) for (ref in mapped.references) {
                if (ref.slot < slots.size) resolve(segment, ref)
                else if (ref.slot < 4096) waiting.getOrPut(ref.slot) { mutableListOf() }.add(Pending(referenceOrder++, segment, ref))
            }
        }
        for (index in 4..5) for (query in wire.at(index).items) {
            if (queries.size >= 1024) break
            val text = query.text?.takeIf(String::isNotBlank) ?: continue
            if (queries.add(text) && emitDelta) newQueries.add(text)
        }
        if (!emitDelta) return null
        val delta = ready.mapNotNull { (segment, references) ->
            emitted.getOrPut(segment) { mutableSetOf() }.addAll(references.keys)
            supportJson(segment, references)
        }
        return payload(newEntry, sources.drop(startingSource), delta, newQueries)
    }

    fun json(): JsonObject? = payload(entryPoint, sources,
        resolvedSupports(supports), queries.toList())

    fun forPart(index: Int): JsonObject? {
        val matches = byPart[index] ?: return null
        return payload(null, sources, resolvedSupports(matches), emptyList())
    }

    private fun resolvedSupports(records: Collection<Support>): List<JsonObject> {
        val bySegment = linkedMapOf<JsonObject?, MutableMap<Int, Double?>>()
        for (support in records) {
            val references = bySegment.getOrPut(support.segment) { linkedMapOf() }
            for (reference in support.references) {
                val index = slots.getOrNull(reference.slot) ?: continue
                if (references[index] == null) references[index] = reference.confidence
            }
        }
        return bySegment.mapNotNull { (segment, references) -> supportJson(segment, references) }
    }

    private fun supportJson(segment: JsonObject?, references: Map<Int, Double?>): JsonObject? {
        if (references.isEmpty()) return null
        return objectOf("segment" to segment, "groundingChunkIndices" to JsonArray(references.keys.map { requireNotNull(value(it)) }),
            "confidenceScores" to JsonArray(references.values.mapNotNull(::value)).takeIf { it.size == references.size })
    }

    private fun payload(entry: JsonObject?, sources: List<JsonObject>, supports: List<JsonObject>, queries: List<String>) =
        objectOf("searchEntryPoint" to entry, "groundingChunks" to JsonArray(sources).takeIf { it.isNotEmpty() },
            "groundingSupports" to JsonArray(supports).takeIf { it.isNotEmpty() },
            "webSearchQueries" to JsonArray(queries.mapNotNull { value(it) }).takeIf { it.isNotEmpty() }).takeIf { it.isNotEmpty() }
}

internal class AnnotationBudget {
    var remaining = 4L * 1024 * 1024
    var count = 0
    var truncated = false
}

private data class AnnotationKey(val uri: String, val title: String, val start: Int, val end: Int)
private data class TextBoundary(val utf16: Int, val codePoints: Int)

// Upstream offsets are UTF-8 bytes. Walk each referenced part once instead
// of encoding its entire text and decoding every prefix for each citation.
private fun textBoundaries(text: String, offsets: Set<Int>): Map<Int, TextBoundary> {
    val result = mutableMapOf<Int, TextBoundary>()
    var bytes = 0
    var index = 0
    var points = 0
    for (offset in offsets.sorted()) {
        while (bytes < offset && index < text.length) {
            val point = text.codePointAt(index)
            index += Character.charCount(point)
            bytes += when {
                point < 0x80 -> 1
                point < 0x800 -> 2
                point < 0x10000 -> 3
                else -> 4
            }
            points++
        }
        if (bytes == offset) result[offset] = TextBoundary(index, points)
    }
    return result
}

internal fun JsonObject.isInlineAudio() =
    this["inlineData"]["mimeType"].text?.trimStart()?.startsWith("audio/", ignoreCase = true) == true

internal fun openAIMediaWidth(part: JsonObject): Int {
    if (part["thought"].boolean == true) return 0
    fun length(s: String) = s.codePointCount(0, s.length)
    val mime = part["inlineData"]["mimeType"].text?.trim()
    if (mime != null && mime.startsWith("image/", ignoreCase = true)) {
        val data = part["inlineData"]["data"].text ?: return 0
        return "![image](data:;base64,)".length + length(mime) + data.length
    }
    part["executableCode"]["code"].text?.let { return "\n```python\n\n```\n".length + length(it) }
    part["codeExecutionResult"]["output"].text?.let { return "\n```\n\n```\n".length + length(it) }
    return part["fileData"]["fileUri"].text?.let(::length) ?: 0
}

internal fun annotations(
    grounding: JsonElement?, parts: List<JsonObject>,
    protocol: ApiProtocol = ApiProtocol.OPENAI,
    firstPart: Int = 0,
    budget: AnnotationBudget = AnnotationBudget(),
    onTruncated: () -> Unit = {},
): List<JsonObject> {
    if (budget.truncated) return emptyList()
    val sources = grounding["groundingChunks"].items
    val supports = grounding["groundingSupports"].items
    if (sources.isEmpty() || supports.isEmpty()) return emptyList()
    val offsets = mutableMapOf<Int, MutableSet<Int>>()
    for (support in supports) {
        val segment = support["segment"]
        val part = segment["partIndex"].integer ?: 0
        val start = segment["startIndex"].integer ?: 0
        val end = segment["endIndex"].integer ?: continue
        if (part - firstPart in parts.indices && start >= 0 && end > start) {
            offsets.getOrPut(part) { mutableSetOf() }.apply { add(start); add(end) }
        }
    }
    var offset = 0
    val boundaries = mutableMapOf<Int, Map<Int, TextBoundary>>()
    val visible = parts.mapIndexed { relative, part ->
        val index = relative + firstPart
        val text = part["text"].text?.takeUnless { part["thought"].boolean == true }
        if (text == null) offset += part["renderedLength"].integer ?: openAIMediaWidth(part)
        if (text != null) offsets[index]?.let { boundaries[index] = textBoundaries(text, it) }
        text?.let { (it to offset).also { _ -> offset += text.codePointCount(0, text.length) } }
    }
    val seen = hashSetOf<AnnotationKey>()
    val result = mutableListOf<JsonObject>()
    for (support in supports) {
        val segment = support["segment"]
        val part = segment["partIndex"].integer ?: 0
        val (text, partOffset) = visible.getOrNull(part - firstPart) ?: continue
        val start = segment["startIndex"].integer ?: 0
        val end = segment["endIndex"].integer ?: continue
        if (start < 0 || start >= end) continue
        val from = boundaries[part]?.get(start) ?: continue
        val to = boundaries[part]?.get(end) ?: continue
        val expected = segment["text"].text
        if (!expected.isNullOrEmpty() &&
            (expected.length != to.utf16 - from.utf16 || !text.regionMatches(from.utf16, expected, 0, expected.length))) continue
        val lower = partOffset + from.codePoints
        val upper = partOffset + to.codePoints
        for (idx in support["groundingChunkIndices"].items) {
            val source = sources.getOrNull(idx.integer ?: -1)
            val web = source["web"] ?: source["image"]
            val uri = web["uri"].text ?: web["sourceUri"].text ?: continue
            val title = web["title"].text.orEmpty()
            if (!seen.add(AnnotationKey(uri, title, lower, upper))) continue
            budget.remaining -= if (result.isEmpty()) 2 else 1
            if (budget.count >= 4096 || uri.length.toLong() + title.length > budget.remaining) {
                budget.truncated = true
                onTruncated()
                return result
            }
            val note = if (protocol.stateless) {
                val bytes = protocol == ApiProtocol.INTERACTIONS
                objectOf("type" to value("url_citation"), "url" to value(uri), "title" to value(title),
                    "start_index" to value(if (bytes) start else from.codePoints), "end_index" to value(if (bytes) end else to.codePoints))
            } else objectOf("type" to value("url_citation"), "url_citation" to objectOf("url" to value(uri), "title" to value(title),
                "start_index" to value(lower), "end_index" to value(upper)))
            budget.remaining -= note.toString().utf8Size()
            if (budget.remaining < 0) {
                budget.truncated = true
                onTruncated()
                return result
            }
            budget.count++
            result.add(note)
        }
    }
    return result
}
