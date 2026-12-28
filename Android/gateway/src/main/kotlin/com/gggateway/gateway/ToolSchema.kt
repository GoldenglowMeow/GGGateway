package com.gggateway.gateway

import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive

internal object ToolSchema {
    internal const val MAX_DEPTH = 24
    private const val MAX_EXPANDED_NODES = 4096

    private val schemaFields = setOf(
        "type", "format", "description", "nullable", "enum", "items", "properties", "required",
        "minProperties", "maxProperties", "minimum", "maximum", "minLength", "maxLength",
        "minItems", "maxItems", "pattern", "example", "anyOf", "oneOf", "allOf", "propertyOrdering",
    )

    private val validTypes = setOf("STRING", "NUMBER", "INTEGER", "BOOLEAN", "ARRAY", "OBJECT", "NULL")

    /**
     * Cleans a general Gemini schema (such as responseSchema), preserving multi-branch `anyOf`
     * while fixing `const`, non-string `enum`, `type: "json"`, `$ref`, `allOf`, and invalid `required`.
     */
    fun clean(root: JsonObject): JsonObject =
        cleanInternal(root, collapseUnions = false, fillMissingTypes = false, defaultRootObject = false)

    /**
     * Cleans a tool declaration's `parameters` / `parametersJsonSchema` into a Gemini-compatible schema:
     * expands local `$ref`, folds `oneOf`/`anyOf`, merges `allOf`, normalizes `type` (including arrays and `"json"`),
     * converts `const` and non-string `enum` into `description` notes, strips unsupported keywords and boolean
     * `additionalProperties` (keeping & cleaning object-typed `additionalProperties`), fills missing `type` and
     * array `items`, and filters `required` to existing `properties`.
     */
    fun cleanToolSchema(root: JsonObject): JsonObject =
        cleanInternal(root, collapseUnions = true, fillMissingTypes = true, defaultRootObject = true)

    private fun cleanInternal(
        root: JsonObject,
        collapseUnions: Boolean,
        fillMissingTypes: Boolean,
        defaultRootObject: Boolean,
    ): JsonObject {
        val nestedDefs = linkedMapOf<String, JsonObject>()
        collectDefs(root, 0, nestedDefs)
        val resolver = Resolver(
            root = root,
            nestedDefs = nestedDefs,
            collapseUnions = collapseUnions,
            fillMissingTypes = fillMissingTypes,
        )
        val cleaned = resolver.clean(root, depth = 0, references = emptySet())
        return finalize(
            schema = cleaned,
            depth = 0,
            fillMissingTypes = fillMissingTypes,
            isRoot = defaultRootObject,
        )
    }

    private fun collectDefs(node: JsonElement, depth: Int, defs: MutableMap<String, JsonObject>) {
        if (depth >= MAX_DEPTH) return
        when (node) {
            is JsonObject -> {
                for (key in listOf("\$defs", "definitions")) {
                    val map = node[key] as? JsonObject ?: continue
                    for ((name, value) in map) {
                        if (value is JsonObject && name !in defs) defs[name] = value
                    }
                }
                for ((key, value) in node) {
                    if (key != "\$defs" && key != "definitions") collectDefs(value, depth + 1, defs)
                }
            }
            is JsonArray -> for (item in node) collectDefs(item, depth + 1, defs)
            else -> Unit
        }
    }

    private fun finalize(
        schema: JsonObject,
        depth: Int,
        fillMissingTypes: Boolean,
        isRoot: Boolean,
    ): JsonObject {
        if (depth >= MAX_DEPTH + 4) {
            return if (fillMissingTypes) objectOf("type" to value("STRING")) else JsonObject(emptyMap())
        }
        val result = schema.toMutableMap()
        val properties = result["properties"] as? JsonObject
        if (properties != null) {
            result["properties"] = JsonObject(buildMap {
                for ((name, property) in properties) {
                    if (property is JsonObject) {
                        put(name, finalize(property, depth + 1, fillMissingTypes, isRoot = false))
                    }
                }
            })
        } else {
            result.remove("properties")
        }

        val additionalProps = result["additionalProperties"] as? JsonObject
        if (additionalProps != null) {
            result["additionalProperties"] = finalize(additionalProps, depth + 1, fillMissingTypes, isRoot = false)
        } else {
            result.remove("additionalProperties")
        }

        val finalizedProps = result["properties"] as? JsonObject
        val required = result["required"].items
            .filter { it.text != null && it.text in finalizedProps.orEmpty() }
            .distinctBy { it.text }
        if (required.isEmpty()) result.remove("required") else result["required"] = JsonArray(required)

        if ("propertyOrdering" in result) {
            val ordering = result["propertyOrdering"].items
                .filter { it.text != null && it.text in finalizedProps.orEmpty() }
                .distinctBy { it.text }
            if (ordering.isEmpty()) result.remove("propertyOrdering") else result["propertyOrdering"] = JsonArray(ordering)
        }

        (result["items"] as? JsonObject)?.let {
            result["items"] = finalize(it, depth + 1, fillMissingTypes, isRoot = false)
        }

        val anyOf = result["anyOf"] as? JsonArray
        if (anyOf != null) {
            val cleanedBranches = anyOf.mapNotNull { branch ->
                (branch as? JsonObject)?.let { finalize(it, depth + 1, fillMissingTypes, isRoot = false) }
            }
            if (cleanedBranches.isEmpty()) result.remove("anyOf") else result["anyOf"] = JsonArray(cleanedBranches)
        }

        val hasAnyOf = (result["anyOf"] as? JsonArray)?.isNotEmpty() == true
        val currentType = result["type"].text?.let(::normalizeSingleType)
        if (currentType != null) {
            result["type"] = requireNotNull(value(currentType))
        } else {
            result.remove("type")
        }

        if (fillMissingTypes && !hasAnyOf) {
            val inferred = when {
                result["type"].text != null -> result["type"].text!!
                finalizedProps != null || additionalProps != null -> "OBJECT"
                result["items"] is JsonObject -> "ARRAY"
                result["enum"] is JsonArray -> "STRING"
                isRoot -> "OBJECT"
                else -> "STRING"
            }
            result["type"] = requireNotNull(value(inferred))
        } else if (result["type"].text == null && !hasAnyOf) {
            when {
                finalizedProps != null || additionalProps != null -> result["type"] = requireNotNull(value("OBJECT"))
                result["items"] is JsonObject -> result["type"] = requireNotNull(value("ARRAY"))
            }
        }

        if (result["type"].text == "ARRAY") {
            val items = result["items"] as? JsonObject
            if (fillMissingTypes && (items == null || items.isEmpty())) {
                result["items"] = objectOf("type" to value("STRING"))
            }
        }

        if ("enum" in result) {
            val enumItems = result["enum"].items
            val allStrings = enumItems.isNotEmpty() && enumItems.all { it is JsonPrimitive && it.isString }
            if (result["type"].text != "STRING" || !allStrings) {
                result.remove("enum")
                val nonNull = enumItems.filter { it != JsonNull }.distinct()
                if (nonNull.isNotEmpty()) {
                    appendAllowedValues(result, nonNull)
                }
            }
        }

        if ("nullable" in result && result["nullable"].boolean == null) {
            result.remove("nullable")
        }
        result.values.removeAll { it == JsonNull }
        return JsonObject(result)
    }

    private fun normalizeSingleType(raw: String): String? = when (val upper = raw.trim().uppercase()) {
        "JSON" -> "OBJECT"
        in validTypes -> upper
        else -> null
    }

    private fun inferTypeFromValue(element: JsonElement): String = when (element) {
        JsonNull -> "NULL"
        is JsonObject -> "OBJECT"
        is JsonArray -> "ARRAY"
        is JsonPrimitive -> when {
            element.isString -> "STRING"
            element.content == "true" || element.content == "false" -> "BOOLEAN"
            isWholeJsonInteger(element) -> "INTEGER"
            isValidStrictJsonNumber(element) -> "NUMBER"
            else -> "STRING"
        }
    }

    private fun inferTypeFromValues(values: List<JsonElement>): String {
        if (values.isEmpty()) return "STRING"
        val inferred = values.map(::inferTypeFromValue).distinct()
        return when {
            inferred.size == 1 -> inferred.first()
            inferred.toSet() == setOf("INTEGER", "NUMBER") -> "NUMBER"
            else -> "STRING"
        }
    }

    private fun isWholeJsonInteger(primitive: JsonPrimitive): Boolean =
        isValidStrictJsonNumber(primitive) &&
            '.' !in primitive.content &&
            'e' !in primitive.content &&
            'E' !in primitive.content &&
            primitive.long != null

    private fun appendAllowedValues(target: MutableMap<String, JsonElement>, values: List<JsonElement>) {
        if (values.isEmpty()) return
        val note = if (values.size == 1) {
            "Allowed value: ${values.first()}"
        } else {
            "Allowed values: ${values.joinToString(", ")}"
        }
        val existing = target["description"].text?.trim().orEmpty()
        val updated = when {
            existing.isEmpty() -> note
            note in existing -> existing
            else -> "$existing ($note)"
        }
        target["description"] = requireNotNull(value(updated))
    }

    private class Resolver(
        val root: JsonObject,
        val nestedDefs: Map<String, JsonObject>,
        val collapseUnions: Boolean,
        val fillMissingTypes: Boolean,
    ) {
        private var remaining = MAX_EXPANDED_NODES

        fun clean(node: JsonObject, depth: Int, references: Set<String>): JsonObject {
            if (depth >= MAX_DEPTH || remaining-- <= 0) {
                return if (fillMissingTypes) objectOf("type" to value("STRING")) else JsonObject(emptyMap())
            }
            val ref = node["\$ref"].text?.trim()
            val cyclicRef = ref != null && ref in references
            val refTarget = ref?.takeIf { it.startsWith("#/") && it !in references }?.let(::resolve)
            val branchRefs = if (refTarget != null) references + ref else references

            val result = node.filterKeys { it in schemaFields }.toMutableMap()
            if (result["propertyOrdering"] == null && node["property_ordering"] is JsonArray) {
                result["propertyOrdering"] = node["property_ordering"]!!
            }

            // Preserve object-typed additionalProperties (recursively cleaned); drop boolean additionalProperties.
            val rawAdditional = node["additionalProperties"]
            val hasObjectAdditionalHint = rawAdditional is JsonObject || rawAdditional?.boolean == true
            if (rawAdditional is JsonObject) {
                result["additionalProperties"] = clean(rawAdditional, depth + 1, references)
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

            when (val rawItems = node["items"]) {
                is JsonObject -> result["items"] = clean(rawItems, depth + 1, references)
                is JsonArray -> {
                    val itemSchemas = rawItems.mapNotNull { entry ->
                        if (remaining <= 0) null
                        else (entry as? JsonObject)?.let { clean(it, depth + 1, references) }
                    }
                    val chosen = selectPreferredBranch(itemSchemas)
                    if (chosen != null) result["items"] = chosen else result.remove("items")
                }
                else -> result.remove("items")
            }

            // Normalize `type` (array form or single string including `"json"`).
            val rawTypeElement = result["type"]
            val arrayTypes = (rawTypeElement as? JsonArray)?.mapNotNull { it.text?.let(::normalizeSingleType) }.orEmpty()
            if (rawTypeElement is JsonArray) {
                val concrete = arrayTypes.filter { it != "NULL" }.distinct()
                if ("NULL" in arrayTypes && concrete.isNotEmpty()) {
                    result["nullable"] = requireNotNull(value(true))
                }
                when (concrete.size) {
                    0 -> if ("NULL" in arrayTypes) result["type"] = requireNotNull(value("NULL")) else result.remove("type")
                    1 -> result["type"] = requireNotNull(value(concrete.first()))
                    else -> {
                        if (collapseUnions) {
                            val preferred = when {
                                "OBJECT" in concrete && ("properties" in result || hasObjectAdditionalHint) -> "OBJECT"
                                "ARRAY" in concrete && "items" in result -> "ARRAY"
                                else -> concrete.first()
                            }
                            result["type"] = requireNotNull(value(preferred))
                        } else {
                            result.remove("type")
                            result["anyOf"] = JsonArray(concrete.map { objectOf("type" to value(it)) })
                        }
                    }
                }
            } else {
                val normalizedType = rawTypeElement.text?.let(::normalizeSingleType)
                if (normalizedType != null) {
                    result["type"] = requireNotNull(value(normalizedType))
                } else {
                    result.remove("type")
                }
            }

            // Handle `const` (preserve semantics in description, infer type if missing).
            if ("const" in node) {
                val constValue = node["const"] ?: JsonNull
                if (constValue == JsonNull) {
                    if (result["type"].text != null && result["type"].text != "NULL") {
                        result["nullable"] = requireNotNull(value(true))
                    } else {
                        result["type"] = requireNotNull(value("NULL"))
                    }
                } else {
                    if (result["type"].text == null) {
                        result["type"] = requireNotNull(value(inferTypeFromValue(constValue)))
                    }
                    appendAllowedValues(result, listOf(constValue))
                }
            }

            // Handle `enum` (keep string-only enum on STRING type; otherwise record in description and remove `enum`).
            if ("enum" in result) {
                val rawEnums = result.remove("enum").items
                val hasNull = rawEnums.any { it == JsonNull }
                val nonNull = rawEnums.filter { it != JsonNull }.distinct()
                if (hasNull && nonNull.isNotEmpty()) {
                    result["nullable"] = requireNotNull(value(true))
                }
                if (nonNull.isEmpty()) {
                    if (hasNull && result["type"].text == null) {
                        result["type"] = requireNotNull(value("NULL"))
                    }
                } else {
                    val allStrings = nonNull.all { it is JsonPrimitive && it.isString }
                    if (result["type"].text == null) {
                        result["type"] = requireNotNull(value(inferTypeFromValues(nonNull)))
                    }
                    if (result["type"].text == "STRING" && allStrings) {
                        result["enum"] = JsonArray(nonNull)
                    } else {
                        appendAllowedValues(result, nonNull)
                    }
                }
            }

            // Handle `oneOf` / `anyOf`.
            val rawOneOf = result.remove("oneOf").present
            val rawAnyOf = result.remove("anyOf").present
            val unionItems = buildList {
                if (rawOneOf is JsonArray) addAll(rawOneOf)
                if (rawAnyOf is JsonArray && (collapseUnions || rawOneOf !is JsonArray)) addAll(rawAnyOf)
            }
            if (unionItems.isNotEmpty()) {
                handleUnion(result, unionItems, depth, references)
            }

            result.values.removeAll { it == JsonNull }

            // Expand local `$ref` (local fields take precedence over target fields).
            if (refTarget != null && remaining > 0) {
                merge(result, clean(refTarget, depth + 1, branchRefs))
            } else if (cyclicRef && result["type"].text == null && fillMissingTypes) {
                val targetHint = resolve(ref)?.let { target ->
                    when {
                        target["properties"] is JsonObject || target["type"].text.equals("object", true) -> "OBJECT"
                        target["items"] != null || target["type"].text.equals("array", true) -> "ARRAY"
                        else -> null
                    }
                }
                result["type"] = requireNotNull(value(targetHint ?: "OBJECT"))
            }

            // Merge `allOf`.
            for (option in result.remove("allOf").items) {
                if (remaining <= 0) break
                if (option is JsonObject) merge(result, clean(option, depth + 1, references))
            }

            // Preserve object hint from `additionalProperties: true` when no other type was resolved.
            if (hasObjectAdditionalHint && result["type"].text == null && "anyOf" !in result) {
                result["type"] = requireNotNull(value("OBJECT"))
            }

            return JsonObject(result)
        }

        private fun handleUnion(
            result: MutableMap<String, JsonElement>,
            unionItems: List<JsonElement>,
            depth: Int,
            references: Set<String>,
        ) {
            if (collapseUnions && tryCollapseLiteralUnion(result, unionItems)) {
                return
            }
            val branches = buildList {
                for (option in unionItems) {
                    if (remaining <= 0) break
                    if (option is JsonObject) add(clean(option, depth + 1, references))
                }
            }
            if (branches.isEmpty()) return
            val concrete = branches.filterNot { it["type"].text == "NULL" }
            if (concrete.size < branches.size && concrete.isNotEmpty()) {
                result["nullable"] = requireNotNull(value(true))
            }
            when (concrete.size) {
                0 -> result.putIfAbsent("type", requireNotNull(value("NULL")))
                1 -> merge(result, concrete.first())
                else -> if (collapseUnions) {
                    selectPreferredBranch(concrete)?.let { merge(result, it) }
                } else {
                    result["anyOf"] = JsonArray(concrete)
                }
            }
        }

        /**
         * Collapses pure literal unions such as `anyOf: [{"const":"a"}, {"const":"b"}]`
         * (optionally with a null branch) into a single schema without losing allowed values.
         */
        private fun tryCollapseLiteralUnion(
            result: MutableMap<String, JsonElement>,
            unionItems: List<JsonElement>,
        ): Boolean {
            if (unionItems.size < 2 || unionItems.any { it !is JsonObject }) return false
            var sawNull = false
            val literals = mutableListOf<JsonElement>()
            for (item in unionItems) {
                val obj = item as JsonObject
                if (obj.containsKey("\$ref") || obj.containsKey("properties") || obj.containsKey("items") ||
                    obj.containsKey("anyOf") || obj.containsKey("oneOf") || obj.containsKey("allOf")
                ) {
                    return false
                }
                when {
                    "const" in obj -> {
                        val v = obj["const"] ?: JsonNull
                        if (v == JsonNull) sawNull = true else literals.add(v)
                    }
                    obj["type"].text.equals("null", ignoreCase = true) -> sawNull = true
                    else -> return false
                }
            }
            val distinct = literals.distinct()
            if (distinct.size < 2) return false
            if (sawNull) result["nullable"] = requireNotNull(value(true))
            val allStrings = distinct.all { it is JsonPrimitive && it.isString }
            if (result["type"].text == null) {
                result["type"] = requireNotNull(value(inferTypeFromValues(distinct)))
            }
            if (result["type"].text == "STRING" && allStrings) {
                result["enum"] = JsonArray(distinct)
            } else {
                appendAllowedValues(result, distinct)
            }
            return true
        }

        private fun selectPreferredBranch(branches: List<JsonObject>): JsonObject? {
            if (branches.isEmpty()) return null
            return branches.firstOrNull { branch ->
                val props = branch["properties"] as? JsonObject
                props != null && props.isNotEmpty()
            } ?: branches.firstOrNull { branch ->
                branch["type"].text == "OBJECT" || branch["properties"] is JsonObject
            } ?: branches.firstOrNull { branch ->
                branch["type"].text == "ARRAY" || branch["items"] is JsonObject
            } ?: branches.first()
        }

        private fun resolve(pointer: String): JsonObject? {
            val direct = pointer.removePrefix("#/").split('/').fold(root as JsonElement?) { parent, component ->
                val key = component.replace("~1", "/").replace("~0", "~")
                if (parent is JsonArray) key.toIntOrNull()?.let { parent.getOrNull(it) } else parent[key]
            } as? JsonObject
            if (direct != null) return direct
            val segments = pointer.removePrefix("#/").split('/')
            if (segments.size == 2 && (segments[0] == "\$defs" || segments[0] == "definitions")) {
                val key = segments[1].replace("~1", "/").replace("~0", "~")
                return nestedDefs[key]
            }
            return null
        }

        private fun merge(target: MutableMap<String, JsonElement>, branch: JsonObject) {
            for ((key, field) in branch) {
                when (key) {
                    "properties" -> {
                        val properties = target[key].fields.toMutableMap()
                        for ((name, property) in field.fields) {
                            if (property !is JsonObject) continue
                            val current = properties[name] as? JsonObject
                            properties[name] = if (current == null) property else JsonObject(current.toMutableMap().apply {
                                merge(this, property)
                            })
                        }
                        target[key] = JsonObject(properties)
                    }
                    "items" -> {
                        if (field !is JsonObject) continue
                        val current = target[key] as? JsonObject
                        target[key] = if (current == null) field else JsonObject(current.toMutableMap().apply {
                            merge(this, field)
                        })
                    }
                    "additionalProperties" -> {
                        if (field !is JsonObject) continue
                        val current = target[key] as? JsonObject
                        target[key] = if (current == null) field else JsonObject(current.toMutableMap().apply {
                            merge(this, field)
                        })
                    }
                    "required", "propertyOrdering" -> {
                        val merged = (target[key].items + field.items).distinctBy { it.text ?: it.toString() }
                        if (merged.isNotEmpty()) target[key] = JsonArray(merged)
                    }
                    "nullable" -> {
                        if (field.boolean == true || target[key] == null) target[key] = field
                    }
                    "description" -> {
                        val incoming = field.text?.trim().orEmpty()
                        val existing = target[key].text?.trim().orEmpty()
                        if (existing.isEmpty() && incoming.isNotEmpty()) {
                            target[key] = field
                        } else if (existing.isNotEmpty() && incoming.startsWith("Allowed value") && incoming !in existing) {
                            target[key] = requireNotNull(value("$existing ($incoming)"))
                        }
                    }
                    else -> target.putIfAbsent(key, field)
                }
            }
        }
    }
}
