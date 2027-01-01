import Foundation

struct PlaygroundCatalogModel: Codable, Equatable, Sendable {
    static let canonicalThinkingLevels: [String] = ["MINIMAL", "LOW", "MEDIUM", "HIGH", "XHIGH"]

    let upstreamModel: String
    let displayName: String
    var version: String?
    var description: String?
    var inputTokenLimit: Int64?
    var outputTokenLimit: Int64?
    var continuedOutputTokenLimit: Int64?
    var accessModes: Set<Int> = []
    var thinkingLevels: [String]?
    var requiresPaidPlan: Bool = false
    var defaultThinkingLevel: String?
    var wireCapabilities: Set<Int>?
    var defaultTemperature: Double?
    var defaultTopP: Double?
    var defaultTopK: Int?

    var id: String { "pg-\(upstreamModel)" }
    var resolvedOutputTokenLimit: Int64? {
        outputTokenLimit.flatMap { $0 > 0 ? $0 : nil } ?? PlaygroundModelCatalog.fallbackOutputTokenLimit(for: upstreamModel)
    }
    var totalOutputTokenLimit: Int64? { continuedOutputTokenLimit ?? resolvedOutputTokenLimit }

    var effectiveThinkingLevels: [String] {
        let raw = thinkingLevels ?? PlaygroundModelCatalog.fallbackThinkingLevels(for: upstreamModel)
        let allowed = Set(raw.map { $0.trimmingCharacters(in: .whitespacesAndNewlines).uppercased() })
        return Self.canonicalThinkingLevels.filter { allowed.contains($0) }
    }

    var supportsThinkingLevelControl: Bool {
        !effectiveThinkingLevels.isEmpty
    }

    var supportedThinkingSuffixes: [(suffix: String, description: String)] {
        effectiveThinkingLevels.map { level in
            (suffix: "-\(level.lowercased())", description: level)
        }
    }

    func supportsThinkingVariant(_ level: String) -> Bool {
        let normalized = level.trimmingCharacters(in: .whitespacesAndNewlines).uppercased()
        return effectiveThinkingLevels.contains(normalized)
    }

    var minimumTier: AccountTier? {
        if accessModes.contains(3) { return .pro }
        if accessModes.contains(4) { return .ultra }
        return nil
    }

    func isAvailable(to tier: AccountTier) -> Bool {
        guard tier != .unknown else { return true }
        if requiresPaidPlan && tier.isTrial { return false }
        guard let minimumTier else { return true }
        switch minimumTier.quotaTier {
        case .ultra:
            return tier == .ultra || tier == .ultraTrial
        case .pro:
            return tier == .pro || tier == .proTrial || tier == .ultra || tier == .ultraTrial
        default:
            return true
        }
    }

    // ListModels field 72[6] thinking level enum codes (5 is EXTRA_HIGH, represented internally as XHIGH).
    private static let listModelsThinkingLevelCodes: [Int: String] = [
        1: "LOW",
        2: "MEDIUM",
        3: "HIGH",
        4: "MINIMAL",
        5: "XHIGH"
    ]

    private static func parseThinkingLevels(from value: JSONValue?) -> [String] {
        guard let codes = value?.arrayValue?.compactMap(\.intValue), !codes.isEmpty else { return [] }
        let mapped = Set(codes.compactMap { listModelsThinkingLevelCodes[$0] })
        return canonicalThinkingLevels.filter { mapped.contains($0) }
    }

    static func parseListModels(_ data: Data) throws -> [Self] {
        let text = String(decoding: data, as: UTF8.self).trimmingCharacters(in: .whitespacesAndNewlines)
        let body = text.hasPrefix(")]}'") ? String(text.dropFirst(4)).trimmingCharacters(in: .whitespacesAndNewlines) : text
        let root = try JSONValue.parse(body)
        guard let rows = root[0]?.arrayValue else { throw CatalogError.invalidResponse }
        if !rows.isEmpty && !rows.contains(where: { row in
            row[0]?.stringValue?.hasPrefix("models/") == true && row[7]?.arrayValue != nil
        }) {
            throw CatalogError.invalidResponse
        }

        // Capability codes from MakerSuite ListModels:
        // 1 = text output, 19 = image generation, 20 = video generation, 21 = image output,
        // 22 = audio/music output, 26 = live bidi, 37 = speech TTS, 53 = music generation.
        let textOutputCapability = 1
        let nonChatCapabilities: Set<Int> = [19, 20, 21, 22, 26, 37, 53]
        var seen = Set<String>()
        return rows.compactMap { row in
            guard let name = row[0]?.stringValue, name.hasPrefix("models/"),
                  row[7]?.arrayValue?.contains(.string("generateContent")) == true,
                  let capabilities = row[64]?.arrayValue?.compactMap(\.intValue),
                  capabilities.contains(textOutputCapability),
                  capabilities.allSatisfy({ !nonChatCapabilities.contains($0) }) else { return nil }

            // row[78] (proto 79) is Interactions API config: type 1 (row[78][3] == 1) is Interactions/Agent-only,
            // while type 2 is dual-mode (supports both GenerateContent chat and Interactions).
            let isInteractionsOnly = row[78]?[3]?.intValue == 1
            let hasNonChatPayload = (row[66]?.arrayValue?.isEmpty == false)
                || (row[68]?.arrayValue?.isEmpty == false)
                || (row[70]?.arrayValue?.isEmpty == false)
                || (row[75]?.arrayValue?.isEmpty == false)
                || (row[76]?.arrayValue?.isEmpty == false)
                || isInteractionsOnly
                || (row[89]?.arrayValue?.isEmpty == false)
            guard !hasNonChatPayload else { return nil }
            let id = String(name.dropFirst("models/".count))
            guard !id.isEmpty, !PlaygroundModelCatalog.isExcludedAlias(id), id.utf8.allSatisfy({
                (97...122).contains($0) || (48...57).contains($0) || $0 == 45 || $0 == 46 || $0 == 95
            }), seen.insert(id).inserted else { return nil }

            // Capabilities: 25 = thinking, 52 = thinking_level.
            let parsedThinkingLevels: [String]
            if capabilities.contains(52) {
                let decoded = parseThinkingLevels(from: row[71]?[6])
                if !decoded.isEmpty {
                    parsedThinkingLevels = decoded
                } else {
                    let fallback = PlaygroundModelCatalog.fallbackThinkingLevels(for: id)
                    parsedThinkingLevels = fallback.isEmpty ? ["LOW", "MEDIUM", "HIGH"] : fallback
                }
            } else {
                parsedThinkingLevels = []
            }

            // The Playground reads the continuation ceiling from Model field 86, not the context size.
            let outputLimit = row[6]?.int64Value.flatMap { $0 > 0 ? $0 : nil }
            let continuedLimit = row[85]?.int64Value.flatMap { $0 > 0 ? $0 : nil }
                ?? outputLimit ?? PlaygroundModelCatalog.fallbackOutputTokenLimit(for: id)
            let requiresPaidPlan = row[95]?.boolValue == true || row[95]?.intValue == 1
            return Self(
                upstreamModel: id,
                displayName: row[3]?.stringValue ?? id,
                version: row[2]?.stringValue,
                description: row[4]?.stringValue,
                inputTokenLimit: row[5]?.int64Value,
                outputTokenLimit: outputLimit,
                continuedOutputTokenLimit: capabilities.contains(91) ? continuedLimit : nil,
                accessModes: Set((row[82]?.arrayValue ?? []).compactMap(\.intValue)).intersection([3, 4]),
                thinkingLevels: parsedThinkingLevels,
                requiresPaidPlan: requiresPaidPlan,
                defaultThinkingLevel: row[71]?[5]?.intValue.flatMap { listModelsThinkingLevelCodes[$0] },
                wireCapabilities: Set(capabilities).intersection([1, 18, 35, 52, 108, 110]),
                defaultTemperature: row[8]?.protoDoubleValue.flatMap { $0 >= 0 ? $0 : nil },
                defaultTopP: row[9]?.protoDoubleValue.flatMap { (0...1).contains($0) ? $0 : nil },
                defaultTopK: row[10]?.protoIntValue.flatMap { $0 >= 0 && Int32(exactly: $0) != nil ? $0 : nil }
            )
        }
    }

    enum CatalogError: LocalizedError {
        case invalidResponse
        case invalidPage

        var errorDescription: String? {
            switch self {
            case .invalidResponse: return "ListModels 返回了无法识别的模型目录"
            case .invalidPage: return "Invalid model list pagination parameters"
            }
        }
    }

    private struct ListedModel {
        let model: PlaygroundCatalogModel
        let id: String
        let display: String
    }

    private static func listedModels(_ models: [Self], options: ModelListing) -> [ListedModel] {
        var listed: [ListedModel] = []
        var seen = Set<String>()
        for model in models {
            func append(_ suffix: String, _ label: String) {
                let id = model.id + suffix
                if seen.insert(id).inserted {
                    listed.append(ListedModel(model: model, id: id, display: model.displayName + label))
                }
            }
            append("", "")
            let choices = options.thinking ? model.supportedThinkingSuffixes : []
            for item in choices { append(item.suffix, " · " + item.description) }
            if options.search {
                append("-search", " · Google 搜索")
                if options.combined {
                    for item in choices { append("-search" + item.suffix, " · Google 搜索 · " + item.description) }
                }
            }
        }
        return listed
    }

    static func listResponse(
        _ models: [Self], kind: APIProtocolKind, query: [String: String], options: ModelListing = ModelListing()
    ) throws -> JSONValue {
        let listed = listedModels(models, options: options)
        switch kind {
        case .openAI, .responses, .debug:
            return .object([
                "object": .string("list"),
                "data": .array(listed.map {
                    .object(["id": .string($0.id), "object": .string("model"),
                             "created": .int(1700000000), "owned_by": .string("google-aistudio-playground")])
                })
            ])
        case .gemini, .interactions:
            var candidates = listed[...]
            if let cursor = query["pageToken"] {
                guard let index = listed.firstIndex(where: { $0.id == cursor }) else { throw CatalogError.invalidPage }
                candidates = listed[(index + 1)...]
            }
            let page = candidates.prefix(try pageSize(query["pageSize"], defaultValue: 50))
            var response: [String: JSONValue] = [
                "models": .array(page.map { item in
                    let model = item.model
                    var fields: [String: JSONValue] = [
                        "name": .string("models/\(item.id)"), "baseModelId": .string(model.upstreamModel),
                        "displayName": .string(item.display),
                        "supportedGenerationMethods": .array([.string("generateContent"), .string("streamGenerateContent")])
                    ]
                    fields["version"] = model.version.map(JSONValue.string)
                    fields["description"] = model.description.map(JSONValue.string)
                    fields["inputTokenLimit"] = model.inputTokenLimit.map(JSONValue.int)
                    fields["outputTokenLimit"] = model.totalOutputTokenLimit.map(JSONValue.int)
                    return .object(fields)
                })
            ]
            if candidates.count > page.count, let last = page.last {
                response["nextPageToken"] = .string(last.id)
            }
            return .object(response)
        }
    }

    private static func pageSize(_ raw: String?, defaultValue: Int) throws -> Int {
        guard let raw else { return defaultValue }
        guard let size = Int(raw), size > 0 else { throw CatalogError.invalidPage }
        return min(1000, size)
    }
}

extension PlaygroundCatalogModel {
    private enum CodingKeys: String, CodingKey {
        case upstreamModel, displayName, version, description
        case inputTokenLimit, outputTokenLimit, continuedOutputTokenLimit
        case accessModes, thinkingLevels, requiresPaidPlan, defaultThinkingLevel, wireCapabilities
        case defaultTemperature, defaultTopP, defaultTopK
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        upstreamModel = try c.decode(String.self, forKey: .upstreamModel)
        displayName = try c.decodeIfPresent(String.self, forKey: .displayName) ?? upstreamModel
        version = try c.decodeIfPresent(String.self, forKey: .version)
        description = try c.decodeIfPresent(String.self, forKey: .description)
        inputTokenLimit = try c.decodeIfPresent(Int64.self, forKey: .inputTokenLimit)
        outputTokenLimit = try c.decodeIfPresent(Int64.self, forKey: .outputTokenLimit)
        continuedOutputTokenLimit = try c.decodeIfPresent(Int64.self, forKey: .continuedOutputTokenLimit)
        accessModes = try c.decodeIfPresent(Set<Int>.self, forKey: .accessModes) ?? []
        thinkingLevels = try c.decodeIfPresent([String].self, forKey: .thinkingLevels)
        defaultThinkingLevel = try c.decodeIfPresent(String.self, forKey: .defaultThinkingLevel)
        wireCapabilities = try c.decodeIfPresent(Set<Int>.self, forKey: .wireCapabilities)
        defaultTemperature = try c.decodeIfPresent(Double.self, forKey: .defaultTemperature)
        defaultTopP = try c.decodeIfPresent(Double.self, forKey: .defaultTopP)
        defaultTopK = try c.decodeIfPresent(Int.self, forKey: .defaultTopK)
        requiresPaidPlan = try c.decodeIfPresent(Bool.self, forKey: .requiresPaidPlan)
            ?? PlaygroundModelCatalog.builtInRequiresPaidPlan(for: upstreamModel)
    }
}

enum PlaygroundCatalogFilter: String, CaseIterable, Identifiable {
    case all = "全部"
    case gemini3 = "Gemini 3"
    case gemini4 = "Gemini 4"
    case gemma = "Gemma"

    var id: Self { self }

    func includes(_ model: PlaygroundCatalogModel) -> Bool {
        let name = model.upstreamModel.lowercased()
        switch self {
        case .all: return true
        case .gemini3: return name == "gemini-3" || name.hasPrefix("gemini-3-") || name.hasPrefix("gemini-3.")
        case .gemini4: return name == "gemini-4" || name.hasPrefix("gemini-4-") || name.hasPrefix("gemini-4.")
        case .gemma: return name == "gemma" || name.hasPrefix("gemma-")
        }
    }
}

struct PlaygroundCatalogEntry: Identifiable {
    private(set) var model: PlaygroundCatalogModel
    private(set) var accountIDs: Set<UUID> = []
    private(set) var accountPolicies: [UUID: ModelTierPolicy] = [:]
    private var minimumTier: AccountTier?

    var id: String { model.id }
    var requiredTier: AccountTier? { accountIDs.isEmpty ? minimumTier : nil }
    var requiredTierLabel: String? {
        guard let tier = requiredTier else { return nil }
        return model.requiresPaidPlan ? "需付费 \(tier.displayName)" : "需 \(tier.displayName)"
    }

    init(model: PlaygroundCatalogModel) {
        self.model = model
        self.minimumTier = model.minimumTier
    }

    mutating func add(_ candidate: PlaygroundCatalogModel, accountID: UUID, tier: AccountTier) {
        accountPolicies[accountID] = ModelTierPolicy(
            minimumTier: candidate.minimumTier,
            requiresPaidPlan: candidate.requiresPaidPlan,
            thinkingLevels: candidate.effectiveThinkingLevels
        )
        if candidate.minimumTier == .pro {
            minimumTier = .pro
            if accountIDs.isEmpty {
                model.requiresPaidPlan = candidate.requiresPaidPlan
            }
        }
        if candidate.isAvailable(to: tier) {
            if accountIDs.isEmpty {
                model = candidate
            } else {
                // Advertise the union while retaining the account-specific
                // levels in accountPolicies for selection and retries.
                let supported = Set(model.effectiveThinkingLevels + candidate.effectiveThinkingLevels)
                model.thinkingLevels = PlaygroundCatalogModel.canonicalThinkingLevels.filter(supported.contains)
            }
            if model.defaultThinkingLevel == nil { model.defaultThinkingLevel = candidate.defaultThinkingLevel }
            if model.wireCapabilities == nil { model.wireCapabilities = candidate.wireCapabilities }
            if model.outputTokenLimit == nil { model.outputTokenLimit = candidate.outputTokenLimit }
            if model.defaultTemperature == nil { model.defaultTemperature = candidate.defaultTemperature }
            if model.defaultTopP == nil { model.defaultTopP = candidate.defaultTopP }
            if model.defaultTopK == nil { model.defaultTopK = candidate.defaultTopK }
            accountIDs.insert(accountID)
        } else if accountIDs.isEmpty, model.thinkingLevels == nil {
            model.thinkingLevels = candidate.thinkingLevels
        }
    }

    func schedulableAccounts(in accounts: [AccountProfile], paused: Bool) -> [AccountProfile] {
        guard !paused else { return [] }
        return accounts.filter {
            accountIDs.contains($0.id) && $0.isAccountAvailable() && $0.activeCooldown(for: model.upstreamModel) == nil
        }
    }

    func accepts(_ account: AccountProfile, usesDefaults: Bool, cachedModels: [PlaygroundCatalogModel]? = nil) -> Bool {
        if let cachedModels, !cachedModels.isEmpty {
            return cachedModels.contains {
                $0.upstreamModel == model.upstreamModel && $0.isAvailable(to: account.session.accountTier)
            }
        }
        if !usesDefaults {
            if accountIDs.contains(account.id) { return true }
            if let required = minimumTier ?? model.minimumTier {
                let tier = account.session.accountTier
                guard tier != .unknown else { return true }
                if model.requiresPaidPlan && tier.isTrial { return false }
                switch required.quotaTier {
                case .ultra: return tier == .ultra || tier == .ultraTrial
                case .pro: return tier == .pro || tier == .proTrial || tier == .ultra || tier == .ultraTrial
                default: return true
                }
            }
        }
        return model.isAvailable(to: account.session.accountTier) && account.supportsTierPriority(for: model.upstreamModel)
    }
}

extension PlaygroundCatalogEntry {
    // The most complete directory determines order. Keep account policy and
    // metadata precedence in pool order, including for additional models.
    static func merged(_ directories: [(AccountProfile, [PlaygroundCatalogModel])]) -> [Self] {
        guard let reference = directories.max(by: { $0.1.count < $1.1.count }) else { return [] }
        var seen = Set<String>()
        var order = reference.1.compactMap { seen.insert($0.id).inserted ? $0.id : nil }
        var merged: [String: Self] = [:]
        for (account, models) in directories {
            for model in models {
                if seen.insert(model.id).inserted { order.append(model.id) }
                merged[model.id, default: Self(model: model)]
                    .add(model, accountID: account.id, tier: account.session.accountTier)
            }
        }
        return order.compactMap { merged[$0] }
    }
}
