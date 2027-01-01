package com.gggateway.gateway

import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject

internal object ToolSchema {
    private val boundNames = setOf("minimum", "maximum", "minLength", "maxLength", "minItems", "maxItems", "minProperties", "maxProperties")
    private val schemaFields = setOf("type", "format", "description", "nullable", "enum", "items", "properties", "required",
        "minProperties", "maxProperties", "minimum", "maximum", "minLength", "maxLength", "minItems", "maxItems", "pattern",
        "example", "not", "anyOf", "oneOf", "allOf", "propertyOrdering")

    fun clean(root: JsonObject, tool: Boolean = false): JsonObject =
        filterRequired(Resolver(root, tool).clean(root, 0, emptySet()))

    fun parameters(declaration: JsonElement?): JsonObject? =
        parameterKeys.firstNotNullOfOrNull { (declaration[it] as? JsonObject)?.takeIf(JsonObject::isNotEmpty) }

    private val parameterKeys = listOf("parameters", "parametersJsonSchema", "parameters_json_schema")

    fun literalType(v: JsonElement): String = when {
        v is JsonObject -> "OBJECT"
        v is JsonArray -> "ARRAY"
        v.text != null -> "STRING"
        v.boolean != null -> "BOOLEAN"
        v.long != null || v.number?.let { it % 1.0 == 0.0 && it >= Long.MIN_VALUE.toDouble() && it < Long.MAX_VALUE.toDouble() } == true -> "INTEGER"
        else -> "NUMBER"
    }

    fun enumValue(v: JsonElement): String {
        v.text?.let { return it }
        if (v.long == null) v.number?.let {
            if (kotlin.math.abs(it) < 9_007_199_254_740_992.0 && it % 1.0 == 0.0) return it.toLong().toString()
        }
        return v.toString()
    }

    // Nested examples may not reach the model. Keep the caller's own example.
    private fun describeLiteral(node: MutableMap<String, JsonElement>, literal: JsonElement) {
        val prefix = node["description"].text?.takeIf { it.isNotEmpty() }?.plus(" ").orEmpty()
        node["description"] = requireNotNull(value("${prefix}The value must be exactly $literal."))
        if (literal is JsonArray && literal.isNotEmpty() && node["items"].fields.isEmpty()) {
            val type = literalType(literal.first())
            if (literal.all { it != JsonNull && literalType(it) == type }) node["items"] = objectOf("type" to value(type))
        }
    }

    // The wire enum slot stores strings. Split unlike literals so that a
    // number, a boolean and a string with the same spelling remain distinct.
    private fun normalizeLiterals(raw: JsonObject, node: MutableMap<String, JsonElement>) {
        if (raw["additionalProperties"].present != null && node["type"] == null &&
            node["properties"] == null && node["items"] == null) node["type"] = requireNotNull(value("OBJECT"))
        val source = raw["const"]?.let { listOf(it) } ?: node["enum"].items
        if (source.isEmpty()) return
        val values = if (JsonNull in source) {
            node["nullable"] = requireNotNull(value(true))
            source.filterNot { it == JsonNull }
        } else source
        node.remove("enum")
        if (values.isEmpty()) {
            node["type"] = requireNotNull(value("NULL"))
            return
        }
        val numbers = values.any { literalType(it) == "NUMBER" }
        fun kind(v: JsonElement) = literalType(v).let { if (numbers && it == "INTEGER") "NUMBER" else it }
        val first = kind(values.first())
        if ((values.size == 1 || first != "ARRAY" && first != "OBJECT") && values.all { kind(it) == first }) {
            if (node["type"].present == null) node["type"] = requireNotNull(value(first))
            if (first == "OBJECT" || first == "ARRAY") {
                describeLiteral(node, values.first())
            } else node["enum"] = JsonArray(values)
            return
        }
        val choices = JsonArray(values.groupBy(::kind).flatMap { (type, group) ->
            if (type == "ARRAY" || type == "OBJECT") group.map {
                val branch = objectOf("type" to value(type)).toMutableMap()
                describeLiteral(branch, it)
                JsonObject(branch)
            } else listOf(objectOf("type" to value(type), "enum" to JsonArray(group)))
        })
        if (node["anyOf"].present == null) node["anyOf"] = choices
        else node["allOf"] = JsonArray(node["allOf"].items + objectOf("type" to value(first), "anyOf" to choices))
    }

    private fun filterRequired(schema: JsonObject): JsonObject {
        val result = schema.toMutableMap()
        val properties = schema["properties"] as? JsonObject
        if (properties != null) {
            result["properties"] = JsonObject(properties.mapValues { filterRequired(it.value as JsonObject) })
        }
        val required = schema["required"].items.filter { it.text in properties.orEmpty() }.distinct()
        if (required.isEmpty()) result.remove("required") else result["required"] = JsonArray(required)
        (schema["items"] as? JsonObject)?.let { result["items"] = filterRequired(it) }
        for (key in listOf("anyOf", "oneOf", "allOf")) {
            (schema[key] as? JsonArray)?.let { result[key] = JsonArray(it.filterIsInstance<JsonObject>().map(::filterRequired)) }
        }
        (schema["not"] as? JsonObject)?.let { result["not"] = filterRequired(it) }
        return JsonObject(result)
    }

    private class Resolver(val root: JsonObject, val tool: Boolean) {
        private fun typeName(name: String): String = name.trim().uppercase().let {
            if (tool && it == "JSON") "OBJECT" else it
        }

        private var remaining = 4096

        fun clean(input: JsonObject, depth: Int, references: Set<String>): JsonObject {
            if (depth >= 24 || remaining-- <= 0) return JsonObject(emptyMap())
            val node = if (tool && input["allOf"] is JsonArray) {
                val branches = input["allOf"].items
                ToolAllOf(remaining).fold(input, branches, depth + 1)?.also { remaining -= branches.size } ?: input
            } else input
            val ref = node["\$ref"].text
            val refTarget = ref?.takeIf { it.startsWith("#/") && it !in references }?.let(::resolve)
            val branchRefs = if (refTarget != null) references + ref else references
            val result = node.filterKeys { it in schemaFields }.toMutableMap()
            if (result["propertyOrdering"].present == null) {
                node["property_ordering"].present?.let { result["propertyOrdering"] = it }
            }
            for (key in boundNames) {
                val field = result[key] ?: continue
                val raw = field.text ?: continue
                if (field.protocolNumber != null) parseStrictJsonOrNull(raw.trim())?.let { result[key] = it }
            }
            val properties = result.remove("properties") as? JsonObject
            if (properties != null) {
                result["properties"] = JsonObject(buildMap {
                    for ((name, property) in properties) {
                        if (remaining <= 0) break
                        if (property is JsonObject) put(name, clean(property, depth + 1, references))
                    }
                })
            }
            if (node["items"] is JsonObject) result["items"] = clean(node["items"] as JsonObject, depth + 1, references)
            else result.remove("items")

            if (tool) normalizeLiterals(node, result)
            val unionOptions = listOf("oneOf", "anyOf").associateWith { result.remove(it).items }
            (result.remove("not") as? JsonObject)?.let { if (remaining > 0) result["not"] = clean(it, depth + 1, references) }
            val enums = result["enum"].items
            if (JsonNull in enums) {
                result["nullable"] = requireNotNull(value(true))
                result["enum"] = JsonArray(enums.filter { it != JsonNull })
            }
            val types = result["type"].items.mapNotNull { it.text?.let(::typeName) }
            if (types.isNotEmpty()) {
                val concrete = types.filter { it != "NULL" }.distinct()
                if ("NULL" in types && concrete.isNotEmpty()) result["nullable"] = requireNotNull(value(true))
                when (concrete.size) {
                    0 -> result["type"] = requireNotNull(value("NULL"))
                    1 -> result["type"] = requireNotNull(value(concrete.first()))
                    else -> {
                        result.remove("type")
                        result["anyOf"] = JsonArray(concrete.map { objectOf("type" to value(it)) })
                    }
                }
            } else {
                result["type"].text?.let(::typeName)?.let { result["type"] = requireNotNull(value(it)) }
            }

            for ((key, options) in unionOptions) {
                val branches = buildList {
                    for (option in options) {
                        if (remaining <= 0) break
                        if (option is JsonObject) add(clean(option, depth + 1, references))
                    }
                }
                if (branches.isEmpty()) continue
                val concrete = branches.filterNot { it["type"].text == "NULL" }
                if (concrete.size < branches.size && concrete.isNotEmpty()) result["nullable"] = requireNotNull(value(true))
                when (concrete.size) {
                    0 -> result["type"] = requireNotNull(value("NULL"))
                    1 -> merge(result, concrete.first())
                    else -> result[key] = JsonArray(concrete)
                }
            }
            result.values.removeAll { it == JsonNull }
            if (refTarget != null && remaining > 0) merge(result, clean(refTarget, depth + 1, branchRefs))
            val constraints = mutableListOf<JsonObject>()
            for (option in result.remove("allOf").items) {
                if (remaining <= 0) break
                if (option !is JsonObject) continue
                val child = clean(option, depth + 1, references)
                if (tool || option["type"].text != null) constraints += child else merge(result, child)
            }
            if (constraints.isNotEmpty()) result["allOf"] = JsonArray(constraints)
            return JsonObject(result)
        }

        private fun resolve(pointer: String): JsonObject? = pointer.removePrefix("#/").split('/').fold(root as JsonElement?) { parent, component ->
            val key = component.replace("~1", "/").replace("~0", "~")
            if (parent is JsonArray) key.toIntOrNull()?.let { parent.getOrNull(it) } else parent[key]
        } as? JsonObject

        private fun merge(target: MutableMap<String, JsonElement>, branch: JsonObject) {
            for ((key, field) in branch) {
                when (key) {
                    "properties" -> {
                        val properties = target[key].fields.toMutableMap()
                        for ((name, property) in field.fields) {
                            val current = properties[name] as? JsonObject
                            properties[name] = if (current == null) property else JsonObject(current.toMutableMap().apply {
                                merge(this, property as JsonObject)
                            })
                        }
                        target[key] = JsonObject(properties)
                    }
                    "items" -> {
                        val current = target[key] as? JsonObject
                        target[key] = if (current == null) field else JsonObject(current.toMutableMap().apply { merge(this, field as JsonObject) })
                    }
                    in boundNames -> {
                        val current = target[key]
                        if (current == null) {
                            target[key] = field
                            continue
                        }
                        val old = current.toString().toBigDecimalOrNull()
                        val next = field.toString().toBigDecimalOrNull() ?: continue
                        if (old == null || (if (key.startsWith("min")) next > old else next < old)) target[key] = field
                    }
                    "required" -> target[key] = JsonArray((target[key].items + field.items).distinct())
                    else -> target.putIfAbsent(key, field)
                }
            }
        }
    }
}
