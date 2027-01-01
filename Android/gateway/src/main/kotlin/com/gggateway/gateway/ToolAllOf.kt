package com.gggateway.gateway

import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive

// Fold raw tool parameters before filtering unsupported keywords or converting
// enum values to wire strings. A failed fold leaves the whole group intact.
internal class ToolAllOf(private var work: Int) {
    fun fold(node: JsonObject, branches: List<JsonElement>, depth: Int): JsonObject? {
        if (branches.isEmpty() || branches.size > work || depth >= 24) return null
        val parent = node - "allOf"
        // A single reference wrapped for a description needs no intersection.
        if (branches.size == 1 && parent.keys.all { it in annotations }) {
            val child = branches.first() as? JsonObject ?: return null
            return JsonObject(child + parent)
        }
        val parts = mutableListOf(JsonObject(parent))
        for (branch in branches) parts.add(branch as? JsonObject ?: return null)
        return intersect(parts, depth)
    }

    private fun intersect(parts: List<JsonObject>, depth: Int): JsonObject? {
        if (parts.size == 1) return parts.first()
        if (depth >= 24 || parts.size > work) return null
        work -= parts.size
        val out = mutableMapOf<String, JsonElement>()
        val fields = mutableMapOf<String, MutableList<JsonObject>>()
        val items = mutableListOf<JsonObject>()
        val names = mutableMapOf<String, MutableSet<JsonElement>>()
        for (part in parts) for ((key, field) in part) {
            when (key) {
                "type" -> {
                    val kind = field.text?.trim()?.uppercase() ?: return null
                    if (kind.isEmpty() || kind == "NULL" || (key in out && out[key].text != kind)) return null
                    out[key] = JsonPrimitive(kind)
                }
                "properties" -> {
                    if (field !is JsonObject || field.size > work) return null
                    work -= field.size
                    for ((name, child) in field) {
                        fields.getOrPut(name) { mutableListOf() }.add(child as? JsonObject ?: return null)
                    }
                    out[key] = JsonObject(emptyMap())
                }
                "items" -> items.add(field as? JsonObject ?: return null)
                "required", "propertyOrdering" -> names.getOrPut(key) { linkedSetOf() }.addAll(field.items)
                "minimum", "maximum", "minLength", "maxLength", "minItems", "maxItems", "minProperties", "maxProperties" -> {
                    val number = field.number ?: return null
                    if (field.text != null || kotlin.math.abs(number) >= 9_007_199_254_740_992.0) return null
                    val old = out[key].number
                    if (old == null || (if (key.startsWith("min")) number > old else number < old)) out[key] = field
                }
                "const", "enum" -> {
                    val values = if (key == "const") listOf(field) else field.items
                    if (values.isEmpty() || values.size > work || values.any { it == JsonNull || it !is JsonPrimitive }) return null
                    work -= values.size
                    val previous = out["enum"] as? JsonArray
                    if (previous == null) out["enum"] = JsonArray(values)
                    else {
                        val keys = values.mapTo(hashSetOf(), ::literalKey)
                        val common = previous.filter { literalKey(it) in keys }
                        if (common.isEmpty()) return null
                        out["enum"] = JsonArray(common)
                    }
                }
                "description", "format", "pattern", "title", "\$schema" -> {
                    if (field.text == null || (key in out && out[key] != field)) return null
                    out[key] = field
                }
                "\$defs", "definitions", "example" -> if (out.put(key, field) != null) return null
                else -> return null
            }
        }
        for ((min, max) in bounds) {
            val lo = out[min].number ?: continue
            val hi = out[max].number ?: continue
            if (lo > hi) return null
        }
        out["type"].text?.let { type ->
            for (literal in out["enum"].items) {
                val kind = ToolSchema.literalType(literal)
                if (kind != type && !(type == "NUMBER" && kind == "INTEGER")) return null
            }
        }
        for ((key, set) in names) out[key] = JsonArray(set.toList())
        if (fields.isNotEmpty()) out["properties"] = JsonObject(fields.mapValues { intersect(it.value, depth + 1) ?: return null })
        if (items.isNotEmpty()) out["items"] = intersect(items, depth + 1) ?: return null
        if ("type" !in out && "enum" !in out) {
            when {
                "minimum" in out || "maximum" in out -> out["type"] = JsonPrimitive("NUMBER")
                "minItems" in out || "maxItems" in out -> out["type"] = JsonPrimitive("ARRAY")
                "minProperties" in out || "maxProperties" in out -> out["type"] = JsonPrimitive("OBJECT")
            }
        }
        return JsonObject(out)
    }

    private fun literalKey(v: JsonElement) = if (v.text != null) v.toString() else ToolSchema.enumValue(v)

    private companion object {
        val annotations = setOf("description", "title", "\$schema", "\$defs", "definitions")
        val bounds = listOf("minimum" to "maximum", "minItems" to "maxItems", "minLength" to "maxLength", "minProperties" to "maxProperties")
    }
}
