package com.gggateway.gateway

import kotlinx.serialization.Serializable
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement

@Serializable
data class CatalogModel(
    val name: String = "",
    val displayName: String = name,
    val version: String? = null,
    val description: String? = null,
    val inputLimit: Long? = null,
    val outputLimit: Long? = null,
    val continuationLimit: Long? = null,
    val minimumTier: AccountTier? = null,
    val thinkingLevels: List<String>? = null,
    val requiresPaidPlan: Boolean? = null,
    val defaultThinkingLevel: String? = null,
    val wireCapabilities: Set<Int>? = null,
    val defaultTemperature: Double? = null,
    val defaultTopP: Double? = null,
    val defaultTopK: Int? = null,
) {
    val id: String get() = "pg-$name"
    val resolvedOutputLimit: Long? get() = outputLimit?.takeIf { it > 0 } ?: Catalog.fallbackOutputLimit(name)
    val totalOutput: Long? get() = continuationLimit ?: resolvedOutputLimit
    val effectiveRequiresPaidPlan: Boolean
        get() = requiresPaidPlan ?: Catalog.builtInRequiresPaidPlan(name)

    val effectiveThinkingLevels: List<String>
        get() {
            val raw = thinkingLevels ?: Catalog.fallbackThinkingLevels(name)
            val allowed = raw.map { it.trim().uppercase() }.toSet()
            return canonicalThinkingLevels.filter { it in allowed }
        }

    val resolvedDefaultThinkingLevel: String?
        get() {
            val allowed = effectiveThinkingLevels
            return defaultThinkingLevel?.takeIf { it in allowed }
                ?: Catalog.fallbackThinkingDefault(name)?.takeIf { it in allowed }
        }

    val supportsThinkingLevelControl: Boolean
        get() = effectiveThinkingLevels.isNotEmpty()

    fun supportedThinkingVariants(): List<Pair<String, String>> =
        effectiveThinkingLevels.map { level -> "-${level.lowercase()}" to level }

    fun supportsThinkingVariant(level: String): Boolean =
        level.trim().uppercase() in effectiveThinkingLevels

    internal fun thinkingLevelForBudget(budget: Int): String? {
        if (budget < 0) return resolvedDefaultThinkingLevel
        val supported = effectiveThinkingLevels
        // Round budgets down across gaps without changing explicit level handling.
        // MAX is an intent, not a wire code.
        val target = thinkingBudgetTarget(name, budget)
        if (target == "MAX") return supported.lastOrNull()
        val rank = canonicalThinkingLevels.indexOf(target)
        return supported.lastOrNull { canonicalThinkingLevels.indexOf(it) <= rank } ?: supported.firstOrNull()
    }

    fun clampThinkingLevel(level: String): String? {
        val supported = effectiveThinkingLevels
        if (supported.isEmpty()) return null
        val normalized = level.trim().uppercase()
        if (normalized in supported) return normalized
        val rank = thinkingLevelRank(normalized) ?: return null
        val ranked = supported.mapNotNull { candidate -> thinkingLevelRank(candidate)?.let { candidate to it } }
        if (ranked.isEmpty()) return null
        val lowest = ranked.first()
        val highest = ranked.last()
        return when {
            rank < lowest.second -> lowest.first
            rank > highest.second -> highest.first
            else -> ranked.minBy { (_, candidateRank) -> kotlin.math.abs(candidateRank - rank) }.first
        }
    }

    fun availableTo(tier: AccountTier): Boolean {
        if (minimumTier == AccountTier.UNKNOWN) return false
        if (tier == AccountTier.UNKNOWN) return true
        val required = minimumTier ?: return !(effectiveRequiresPaidPlan && tier.isTrial)
        if (effectiveRequiresPaidPlan && tier.isTrial) return false
        return when (required.quotaTier) {
            AccountTier.ULTRA -> tier == AccountTier.ULTRA || tier == AccountTier.ULTRA_TRIAL
            AccountTier.PRO -> tier == AccountTier.PRO || tier == AccountTier.PRO_TRIAL ||
                tier == AccountTier.ULTRA || tier == AccountTier.ULTRA_TRIAL
            else -> true
        }
    }

    companion object {
        val canonicalThinkingLevels = listOf("MINIMAL", "LOW", "MEDIUM", "HIGH", "XHIGH")

        // Only used for level-only models. Flash is the fallback profile.
        internal fun thinkingBudgetTarget(model: String, budget: Int): String {
            if (model == "gemma-4-26b-a4b-it" || model == "gemma-4-31b-it") {
                return if (budget <= 1024) "MINIMAL" else "HIGH"
            }
            val (minimalMax, lowMax, mediumMax) = when {
                model == "gemini-3.1-pro-preview" -> Triple(0, 1000, 10_000)
                model.endsWith("-flash-lite") || "-flash-lite-" in model -> Triple(128, 1000, 6000)
                else -> Triple(100, 3500, 10_000)
            }
            return when {
                budget <= minimalMax -> "MINIMAL"
                budget <= lowMax -> "LOW"
                budget <= mediumMax -> "MEDIUM"
                budget <= 20_000 -> "HIGH"
                budget <= 40_000 -> "XHIGH"
                else -> "MAX"
            }
        }

        internal fun thinkingLevelRank(level: String): Int? = when (level.trim().uppercase()) {
            "MINIMAL" -> 0
            "LOW" -> 1
            "MEDIUM" -> 2
            "HIGH" -> 3
            "XHIGH" -> 4
            "MAX" -> 5
            else -> null
        }
    }
}

data class CatalogEntry(val model: CatalogModel, val accountIds: Set<String>) {
    val requiresTier: AccountTier? get() = model.minimumTier.takeIf { accountIds.isEmpty() }
}

data class ModelSpec(
    val requestId: String,
    val model: CatalogModel,
    val thinking: String? = null,
    val googleSearch: Boolean = false,
)

enum class ModelFamily(val label: String) {
    ALL("全部"), GEMINI_3("Gemini 3"), GEMINI_4("Gemini 4"), GEMMA("Gemma");

    fun includes(model: CatalogModel): Boolean = when (this) {
        ALL -> true
        GEMINI_3 -> Regex("^gemini-3(?:[.-].*|$)").matches(model.name)
        GEMINI_4 -> Regex("^gemini-4(?:[.-].*|$)").matches(model.name)
        GEMMA -> model.name == "gemma" || model.name.startsWith("gemma-")
    }
}

data class Catalog(val entries: List<CatalogEntry>, val usesDefaults: Boolean) {
    val models: List<CatalogModel> get() = entries.filter { it.requiresTier == null }.map { it.model }

    // Only direct requests use this fallback. The public listing stays tied to discovery.
    internal fun requestEntry(name: String): CatalogEntry? =
        entries.firstOrNull { it.model.name == name }
            ?: builtIn.firstOrNull { it.name == name }?.let { CatalogEntry(it, emptySet()) }

    fun accepts(account: Account, upstreamModel: String): Boolean {
        val canonical = canonicalUpstreamModel(upstreamModel)
        if (canonical.isEmpty() || resolve(canonical) == null) return false
        return requestEntry(canonical).acceptsRequest(account, usesDefaults)
    }

    fun resolve(raw: String): ModelSpec? {
        val parsed = parseModelName(raw) ?: return null
        if (isExcludedAlias(parsed.upstream)) return null
        val known = requestEntry(parsed.upstream)?.model ?: return null
        val thinking = parsed.levelSuffix?.drop(1)?.uppercase()
        if (thinking != null && !known.supportsThinkingVariant(thinking)) return null
        return ModelSpec(parsed.display, known, thinking, parsed.search)
    }

    private data class ListedModel(val model: CatalogModel, val id: String, val display: String)

    // Keep virtual IDs out of routing and quota accounting. Page the expanded list.
    private fun listedModels(options: ModelListing): List<ListedModel> = buildList {
        val seen = mutableSetOf<String>()
        for (model in models) {
            fun addVariant(suffix: String, label: String) {
                val id = model.id + suffix
                if (seen.add(id)) add(ListedModel(model, id, model.displayName + label))
            }
            addVariant("", "")
            val choices = if (options.thinking) model.supportedThinkingVariants() else emptyList()
            for ((suffix, level) in choices) addVariant(suffix, " · $level")
            if (options.search) {
                addVariant("-search", " · Google 搜索")
                if (options.combined) {
                    for ((suffix, level) in choices) addVariant("-search$suffix", " · Google 搜索 · $level")
                }
            }
        }
    }

    fun list(protocol: ApiProtocol, query: Map<String, String>, options: ModelListing = ModelListing()): JsonElement {
        val listed = listedModels(options)
        fun describe(item: ListedModel) = details(item.model, protocol, item.id, item.display)
        if (protocol != ApiProtocol.GEMINI) {
            return objectOf("object" to value("list"), "data" to JsonArray(listed.map(::describe)))
        }
        val start = query["pageToken"]?.let { token ->
            val index = listed.indexOfFirst { it.id == token }
            require(index >= 0) { "Invalid model list pagination parameters" }
            index + 1
        } ?: 0
        val end = minOf(listed.size, start + size(query["pageSize"], 50))
        val page = listed.subList(start, end)
        return objectOf("models" to JsonArray(page.map(::describe)),
            "nextPageToken" to value(page.lastOrNull()?.id?.takeIf { end < listed.size }))
    }

    private fun size(raw: String?, default: Int): Int = raw?.let {
        requireNotNull(it.toIntOrNull()?.takeIf { it > 0 }) { "Invalid model list pagination parameters" }.coerceAtMost(1000)
    } ?: default

    companion object {
        // Capability codes from MakerSuite ListModels:
        // 1 = text output, 19 = image generation, 20 = video generation, 21 = image output,
        // 22 = audio/music output, 26 = live bidi, 37 = speech TTS, 53 = music generation.
        private const val CAPABILITY_TEXT_OUTPUT = 1
        private val NON_CHAT_CAPABILITIES = setOf(19, 20, 21, 22, 26, 37, 53)
        private val validId = Regex("[a-z0-9_.-]+")
        val thinkingSuffixes = listOf("-minimal", "-low", "-medium", "-high", "-xhigh")

        // ListModels field 72[6] thinking level enum codes (5 is EXTRA_HIGH, represented internally as XHIGH).
        private val listModelsThinkingLevelCodes = mapOf(
            1 to "LOW",
            2 to "MEDIUM",
            3 to "HIGH",
            4 to "MINIMAL",
            5 to "XHIGH",
        )

        // AI Studio ListModels, 1224. The live catalog takes precedence.
        fun fallbackThinkingDefault(model: String): String? = when (model) {
            "gemini-4-neon", "gemini-helium", "gemini-4-hydrogen", "gemini-3.1-pro-preview", "gemini-3-flash-preview", "gemini-robotics-er-2-preview", "gemma-4-26b-a4b-it", "gemma-4-31b-it" -> "HIGH"
            "gemini-4-carbon", "gemini-3.8-flash", "gemini-3.6-flash" -> "MEDIUM"
            "gemini-3.5-flash-lite", "gemini-3.1-flash-lite" -> "MINIMAL"
            else -> null
        }

        private val continuationModels = setOf("gemini-4-neon", "gemini-4-carbon", "gemini-helium", "gemini-4-hydrogen")

        fun fallbackOutputLimit(name: String): Long? = when (name) {
            "gemini-4-carbon", "gemma-4-26b-a4b-it", "gemma-4-31b-it" -> 32_768L
            "gemini-robotics-er-2-preview" -> 65_536L
            else -> 65_536L.takeIf { name in builtInNames }
        }

        fun fallbackCapabilities(name: String): Set<Int> = buildSet {
            if (fallbackThinkingDefault(name) == null) return@buildSet
            add(52)
            if (!name.startsWith("gemma-")) {
                add(108)
                if (!name.endsWith("-flash-lite")) add(18)
            }
            if (name in continuationModels) add(110)
        }

        fun fallbackThinkingLevels(model: String): List<String> {
            val lower = model.trim().lowercase()
            return when {
                lower == "gemini-helium" ->
                    listOf("MINIMAL", "LOW", "MEDIUM", "HIGH", "XHIGH")
                lower == "gemini-4-hydrogen" || lower == "gemini-4-neon" ->
                    listOf("LOW", "MEDIUM", "HIGH", "XHIGH")
                lower in setOf("gemma-4-26b-a4b-it", "gemma-4-31b-it") -> listOf("MINIMAL", "HIGH")
                lower in setOf("gemini-3-flash-preview", "gemini-3.1-flash-lite", "gemini-3.5-flash-lite", "gemini-3.6-flash", "gemini-robotics-er-2-preview") ->
                    listOf("MINIMAL", "LOW", "MEDIUM", "HIGH")
                lower.startsWith("gemini-3") || lower.startsWith("gemini-4") ->
                    listOf("LOW", "MEDIUM", "HIGH")
                else -> emptyList()
            }
        }

        fun supportsThinkingVariant(model: String, level: String): Boolean =
            level.trim().uppercase() in fallbackThinkingLevels(model)

        val defaultUpstreamModels: List<String>
            get() = builtIn.map { it.name }

        private data class ParsedModelName(val base: String, val levelSuffix: String?, val search: Boolean) {
            val upstream get() = base.removePrefix("pg-")
            val display get() = base + (if (search) "-search" else "") + levelSuffix.orEmpty()
        }

        // Accept either order, but only one search suffix and one thinking level.
        private fun parseModelName(raw: String, ignoreCase: Boolean = false): ParsedModelName? {
            var name = raw.trim().removePrefix("models/")
            var search = false
            var level: String? = null
            while (true) {
                if (name.endsWith("-search", ignoreCase)) {
                    if (search) return null
                    search = true
                    name = name.dropLast("-search".length)
                } else {
                    val suffix = thinkingSuffixes.firstOrNull { name.endsWith(it, ignoreCase) } ?: break
                    if (level != null) return null
                    level = suffix
                    name = name.dropLast(suffix.length)
                }
            }
            if (name.isEmpty() || name == "pg-") return null
            return ParsedModelName(name, level, search)
        }

        fun canonicalUpstreamModel(raw: String): String =
            parseModelName(raw, ignoreCase = true)?.upstream ?: raw.trim().removePrefix("models/").removePrefix("pg-")

        fun canonicalDisplayModel(raw: String): String {
            val upstream = canonicalUpstreamModel(raw)
            if (upstream.isEmpty()) return ""
            return if (upstream.startsWith("pg-")) upstream else "pg-$upstream"
        }

        fun isExcludedAlias(upstreamModel: String): Boolean =
            upstreamModel.trim().lowercase().endsWith("-latest")

        fun isKnownBuiltInModel(upstreamModel: String): Boolean {
            val canonical = canonicalUpstreamModel(upstreamModel)
            return canonical in defaultUpstreamModels
        }

        fun builtInRequiresPaidPlan(upstreamModel: String): Boolean = when (canonicalUpstreamModel(upstreamModel)) {
            "gemini-4-neon", "gemini-4-carbon" -> true
            else -> false
        }

        fun builtInTierAllows(upstreamModel: String, tier: AccountTier): Boolean {
            if (tier == AccountTier.UNKNOWN) return true
            return when (canonicalUpstreamModel(upstreamModel)) {
                "gemini-4-neon" -> tier == AccountTier.PRO || tier == AccountTier.ULTRA
                "gemini-3.1-pro-preview" -> tier == AccountTier.PRO || tier == AccountTier.PRO_TRIAL ||
                    tier == AccountTier.ULTRA || tier == AccountTier.ULTRA_TRIAL
                "gemini-4-carbon" -> tier == AccountTier.ULTRA
                else -> true
            }
        }

        private fun parseThinkingLevels(node: JsonElement?): List<String> {
            val codes = node.items.mapNotNull { it.integer }
            if (codes.isEmpty()) return emptyList()
            val mapped = codes.mapNotNull { listModelsThinkingLevelCodes[it] }.toSet()
            return CatalogModel.canonicalThinkingLevels.filter { it in mapped }
        }

        fun parse(body: String): List<CatalogModel> {
            val rows = parseJson(body)[0] as? JsonArray ?: error("ListModels 返回了无法识别的模型目录")
            require(rows.isEmpty() || rows.any { it[0].text?.startsWith("models/") == true && it[7] is JsonArray }) {
                "ListModels 返回了无法识别的模型目录"
            }
            return rows.mapNotNull { row ->
                val name = row[0].text?.takeIf { it.startsWith("models/") }?.removePrefix("models/") ?: return@mapNotNull null
                val capabilities = row[64].items.mapNotNull { it.integer }
                // row[78] (proto 79) is Interactions API config: type 1 (row[78][3] == 1) is Interactions/Agent-only,
                // while type 2 is dual-mode (supports both GenerateContent chat and Interactions).
                val isInteractionsOnly = row[78][3].integer == 1
                val hasNonChatPayload = row[66].items.isNotEmpty() || row[68].items.isNotEmpty() ||
                    row[70].items.isNotEmpty() || row[75].items.isNotEmpty() ||
                    row[76].items.isNotEmpty() || isInteractionsOnly || row[89].items.isNotEmpty()
                if (!name.matches(validId) || isExcludedAlias(name) || row[7].items.none { it.text == "generateContent" } ||
                    CAPABILITY_TEXT_OUTPUT !in capabilities || capabilities.any { it in NON_CHAT_CAPABILITIES } ||
                    hasNonChatPayload) return@mapNotNull null
                val limit = row[6].long?.takeIf { it > 0 }
                val modes = row[82].items.mapNotNull { it.integer }
                // Capabilities: 25 = thinking, 52 = thinking_level.
                val thinkingLevels = if (52 in capabilities) {
                    parseThinkingLevels(row[71][6]).ifEmpty {
                        fallbackThinkingLevels(name).ifEmpty { listOf("LOW", "MEDIUM", "HIGH") }
                    }
                } else {
                    emptyList()
                }
                val requiresPaidPlan = row[95].boolean == true || row[95].integer == 1
                CatalogModel(name, row[3].text ?: name, row[2].text, row[4].text, row[5].long, limit,
                    if (91 in capabilities) row[85].long?.takeIf { it > 0 } ?: limit ?: fallbackOutputLimit(name) else null,
                    if (3 in modes) AccountTier.PRO else AccountTier.ULTRA.takeIf { 4 in modes },
                    thinkingLevels,
                    requiresPaidPlan, listModelsThinkingLevelCodes[row[71][5].integer],
                    capabilities.intersect(setOf(1, 18, 35, 52, 108, 110)),
                    defaultTemperature = row[8].number?.takeIf { it >= 0 },
                    defaultTopP = row[9].number?.takeIf { it in 0.0..1.0 },
                    defaultTopK = row[10].wholeInt?.takeIf { it >= 0 })
            }.distinctBy { it.name }
        }

        fun merge(accounts: List<Account>): Catalog {
            val loggedIn = accounts.filter { it.available }
            val defaults = loggedIn.none { account ->
                account.models.orEmpty().any { it.name.matches(validId) && !isExcludedAlias(it.name) }
            }
            val entries = linkedMapOf<String, CatalogEntry>()
            for (account in loggedIn) {
                for (candidate in if (defaults) builtIn else account.models.orEmpty()) {
                    if (!candidate.name.matches(validId) || isExcludedAlias(candidate.name)) continue
                    val previous = entries[candidate.name]
                    val ids = previous?.accountIds.orEmpty()
                    val eligible = candidate.availableTo(account.tier)
                    val model = when {
                        previous == null || ids.isEmpty() && eligible -> candidate
                        ids.isEmpty() && candidate.minimumTier == AccountTier.PRO -> previous.model.copy(
                            minimumTier = AccountTier.PRO,
                            requiresPaidPlan = candidate.effectiveRequiresPaidPlan,
                            thinkingLevels = previous.model.thinkingLevels ?: candidate.thinkingLevels,
                        )
                        eligible && ids.isNotEmpty() -> previous.model.copy(
                            thinkingLevels = (previous.model.effectiveThinkingLevels + candidate.effectiveThinkingLevels).distinct(),
                        )
                        ids.isEmpty() && previous.model.thinkingLevels == null && candidate.thinkingLevels != null ->
                            previous.model.copy(thinkingLevels = candidate.thinkingLevels)
                        else -> previous.model
                    }
                    val merged = if (eligible && model !== candidate) {
                        model.copy(defaultThinkingLevel = model.defaultThinkingLevel ?: candidate.defaultThinkingLevel,
                            wireCapabilities = model.wireCapabilities ?: candidate.wireCapabilities,
                            outputLimit = model.outputLimit ?: candidate.outputLimit,
                            defaultTemperature = model.defaultTemperature ?: candidate.defaultTemperature,
                            defaultTopP = model.defaultTopP ?: candidate.defaultTopP,
                            defaultTopK = model.defaultTopK ?: candidate.defaultTopK)
                    } else model
                    entries[candidate.name] = CatalogEntry(merged, if (eligible) ids + account.id else ids)
                }
            }
            if (defaults && loggedIn.isEmpty()) return Catalog(builtIn.map { CatalogEntry(it.copy(minimumTier = null, requiresPaidPlan = false), emptySet()) }, true)
            val reference = if (defaults) builtIn else loggedIn.maxByOrNull { it.models.orEmpty().size }?.models.orEmpty()
            val order = reference.mapTo(linkedSetOf()) { it.name }
            order.addAll(entries.keys)
            return Catalog(order.mapNotNull(entries::get), defaults)
        }

        private val builtInTitles = linkedMapOf(
            "gemini-4-neon" to "Gemini 4 Neon",
            "gemini-helium" to "Gemini Helium",
            "gemini-4-hydrogen" to "Gemini 4 Hydrogen",
            "gemini-4-carbon" to "Gemini 4 Carbon",
            "gemini-3.8-flash" to "Gemini 3.8 Flash",
            "gemini-3.5-flash-lite" to "Gemini 3.5 Flash Lite",
            "gemini-3.1-pro-preview" to "Gemini 3.1 Pro Preview",
            "gemini-3.6-flash" to "Gemini 3.6 Flash",
            "gemini-3.1-flash-lite" to "Gemini 3.1 Flash Lite",
            "gemini-3-flash-preview" to "Gemini 3 Flash Preview",
            "gemini-robotics-er-2-preview" to "Gemini Robotics-ER 2 Preview",
            "gemma-4-26b-a4b-it" to "Gemma 4 26B A4B IT",
            "gemma-4-31b-it" to "Gemma 4 31B IT",
        )
        private val builtInNames = builtInTitles.keys
        private val builtIn = builtInTitles.map { (name, title) ->
            val tier = when (name) {
                "gemini-4-neon", "gemini-3.1-pro-preview" -> AccountTier.PRO
                "gemini-4-carbon" -> AccountTier.ULTRA
                else -> null
            }
            val requiresPaidPlan = builtInRequiresPaidPlan(name)
            CatalogModel(
                name = name, displayName = title,
                inputLimit = when (name) {
                    "gemini-robotics-er-2-preview" -> 131_072L
                    "gemma-4-26b-a4b-it", "gemma-4-31b-it" -> 262_144L
                    else -> 1_048_576L
                },
                outputLimit = fallbackOutputLimit(name),
                continuationLimit = 1_048_576L.takeIf { name in continuationModels },
                minimumTier = tier,
                thinkingLevels = fallbackThinkingLevels(name),
                requiresPaidPlan = requiresPaidPlan,
                defaultThinkingLevel = fallbackThinkingDefault(name),
            )
        }

        fun details(
            model: CatalogModel, protocol: ApiProtocol, id: String = model.id, display: String = model.displayName,
        ): JsonElement = when (protocol) {
            ApiProtocol.GEMINI -> objectOf("name" to value("models/$id"), "baseModelId" to value(model.name),
                "displayName" to value(display), "version" to value(model.version), "description" to value(model.description),
                "inputTokenLimit" to value(model.inputLimit), "outputTokenLimit" to value(model.totalOutput),
                "supportedGenerationMethods" to wireList(value("generateContent"), value("streamGenerateContent")))
            else -> objectOf("id" to value(id), "object" to value("model"), "created" to value(1_700_000_000),
                "owned_by" to value("google-aistudio-playground"))
        }
    }
}
