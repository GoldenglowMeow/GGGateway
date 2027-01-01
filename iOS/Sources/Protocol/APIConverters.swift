import Foundation

// MARK: - Thought Signature Cache

final class ThoughtSignatureCache: @unchecked Sendable {
    static let shared = ThoughtSignatureCache()
    static let functionCallFallbackSignature = "context_engineering_is_the_way_to_go"

    private struct Key: Hashable {
        let model: String
        let callID: String
    }

    private struct Entry {
        let signature: String
        let expiresAt: Date
        var lastAccess: UInt64
    }

    private let lock = NSLock()
    private var entries: [Key: Entry] = [:]
    private var nextExpiry = Date.distantFuture
    private var access: UInt64 = 0
    private var retainedBytes = 0
    private let byteLimit: Int
    private static let capacity = 512
    private static let ttl: TimeInterval = 2 * 3600

    init(byteLimit: Int = 32 * 1024 * 1024) {
        self.byteLimit = byteLimit
    }

    // Called with the lock held. Most lookups never have to scan the table.
    private func expireIfNeeded(at now: Date) {
        guard now >= nextExpiry else { return }
        entries = entries.filter { $0.value.expiresAt > now }
        retainedBytes = entries.values.reduce(0) { $0 + $1.signature.utf8.count }
        nextExpiry = entries.values.map(\.expiresAt).min() ?? .distantFuture
    }

    func set(upstreamModel: String, toolCallID: String, signature: String, now: Date = Date()) {
        let m = upstreamModel.trimmingCharacters(in: .whitespacesAndNewlines)
        let id = toolCallID.trimmingCharacters(in: .whitespacesAndNewlines)
        let sig = signature.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !m.isEmpty, !id.isEmpty, !sig.isEmpty else { return }

        let key = Key(model: m, callID: id)
        lock.withLock {
            expireIfNeeded(at: now)
            retainedBytes -= entries.removeValue(forKey: key)?.signature.utf8.count ?? 0
            retainedBytes += sig.utf8.count
            // Evict only previous entries. Even a signature larger than the
            // entire soft budget must be available for the next tool turn.
            while entries.count >= Self.capacity || retainedBytes > byteLimit {
                guard let oldest = entries.min(by: { $0.value.lastAccess < $1.value.lastAccess }) else { break }
                retainedBytes -= oldest.value.signature.utf8.count
                entries.removeValue(forKey: oldest.key)
            }
            access &+= 1
            let expires = now.addingTimeInterval(Self.ttl)
            entries[key] = Entry(signature: sig, expiresAt: expires, lastAccess: access)
            nextExpiry = min(nextExpiry, expires)
        }
    }

    // Publish only successfully delivered calls. Never hold both cache locks.
    func commit(to destination: ThoughtSignatureCache) {
        let staged = lock.withLock {
            let staged = entries.sorted { $0.value.lastAccess < $1.value.lastAccess }
            entries.removeAll()
            retainedBytes = 0
            nextExpiry = .distantFuture
            return staged
        }
        for (key, entry) in staged {
            destination.set(upstreamModel: key.model, toolCallID: key.callID, signature: entry.signature)
        }
    }

    func get(upstreamModel: String, toolCallID: String, now: Date = Date()) -> String? {
        let m = upstreamModel.trimmingCharacters(in: .whitespacesAndNewlines)
        let id = toolCallID.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !m.isEmpty, !id.isEmpty else { return nil }
        let key = Key(model: m, callID: id)
        return lock.withLock {
            expireIfNeeded(at: now)
            guard let entry = entries[key] else { return nil }
            access &+= 1
            entries[key]?.lastAccess = access
            return entry.signature
        }
    }

    static func requiresFunctionCallSignature(upstreamModel: String, supportedThinkingLevels: [String]? = nil) -> Bool {
        let lower = upstreamModel.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        guard lower.hasPrefix("gemini-") else { return false }
        if lower.hasPrefix("gemini-3") || lower.hasPrefix("gemini-4") || lower == "gemini-helium" || lower.hasPrefix("gemini-helium-") {
            return true
        }
        if lower.hasPrefix("gemini-1") || lower.hasPrefix("gemini-2") || lower.hasPrefix("gemini-omni") {
            return false
        }
        if let levels = supportedThinkingLevels {
            return !levels.isEmpty
        }
        return true
    }
}

// MARK: - Tool Schema Cleaner

enum GeminiToolSchemaCleaner {
    private static let maxDepth = 24
    private static let maxExpandedNodes = 4_096
    private static let unsupportedKeys: Set<String> = [
        "$schema", "$defs", "definitions", "$id", "$comment", "strict",
        "additionalItems", "additionalProperties", "contains", "patternProperties",
        "dependencies", "propertyNames", "if", "then", "else",
        "contentEncoding", "contentMediaType", "examples",
        "readOnly", "writeOnly", "title", "const"
    ]

    static func parameters(_ fields: [String: JSONValue]) -> JSONValue? {
        for key in ["parameters", "parametersJsonSchema", "parameters_json_schema"] {
            if let value = fields[key], value.objectValue?.isEmpty == false { return value }
        }
        return nil
    }

    static func clean(_ value: JSONValue, tool: Bool = false) -> JSONValue {
        var remaining = maxExpandedNodes
        return cleanNode(value, depth: 0, root: value, visited: [], remaining: &remaining, tool: tool)
    }

    private static func resolve(_ pointer: String, in root: JSONValue) -> JSONValue? {
        guard pointer.hasPrefix("#/") else { return nil }
        var node = root
        for token in pointer.dropFirst(2).split(separator: "/", omittingEmptySubsequences: false) {
            let key = token.replacingOccurrences(of: "~1", with: "/").replacingOccurrences(of: "~0", with: "~")
            switch node {
            case .object(let fields):
                guard let next = fields[key] else { return nil }
                node = next
            case .array(let items):
                guard let index = Int(key), String(index) == key, items.indices.contains(index) else { return nil }
                node = items[index]
            default:
                return nil
            }
        }
        return node.objectValue == nil ? nil : node
    }

    static func literalType(_ value: JSONValue) -> String {
        switch value {
        case .bool: return "BOOLEAN"
        case .string: return "STRING"
        case .int, .uint, .double: return value.int64Value == nil ? "NUMBER" : "INTEGER"
        case .object: return "OBJECT"
        case .array: return "ARRAY"
        case .null: return "NULL"
        }
    }

    // Nested examples may not reach the model. Keep the caller's own example.
    private static func describeLiteral(_ literal: JSONValue, in node: inout [String: JSONValue]) {
        let prefix = node["description"]?.stringValue ?? ""
        node["description"] = .string((prefix.isEmpty ? "" : prefix + " ") + "The value must be exactly \(literal.encodedString()).")
        if let values = literal.arrayValue, let first = values.first, !first.isNull,
           node["items"]?.objectValue?.isEmpty != false {
            let type = literalType(first)
            if values.allSatisfy({ literalType($0) == type }) { node["items"] = .object(["type": .string(type)]) }
        }
    }

    // Only on declaration schemas. Preserve mixed scalar types even though
    // the wire encodes each individual enum value as text.
    private static func normalizeToolLiterals(_ obj: inout [String: JSONValue]) {
        func alias(_ type: JSONValue) -> JSONValue {
            type.stringValue?.trimmingCharacters(in: .whitespacesAndNewlines).uppercased() == "JSON"
                ? .string("OBJECT") : type
        }
        if let type = obj["type"] {
            obj["type"] = type.arrayValue.map { .array($0.map(alias)) } ?? alias(type)
        } else if obj["additionalProperties"]?.isNull == false && obj["properties"] == nil && obj["items"] == nil {
            obj["type"] = .string("OBJECT")
        }
        guard var values = obj["const"].map({ [$0] }) ?? obj["enum"]?.arrayValue, !values.isEmpty else { return }
        obj.removeValue(forKey: "enum")
        if values.contains(.null) {
            obj["nullable"] = .bool(true)
            values.removeAll(where: \.isNull)
        }
        guard let value = values.first else {
            obj["type"] = .string("NULL")
            return
        }
        let numbers = values.contains { literalType($0) == "NUMBER" }
        func kind(_ v: JSONValue) -> String {
            let name = literalType(v)
            return numbers && name == "INTEGER" ? "NUMBER" : name
        }
        let first = kind(value)
        if (values.count == 1 || first != "ARRAY" && first != "OBJECT") && values.allSatisfy({ kind($0) == first }) {
            if obj["type"] == nil { obj["type"] = .string(first) }
            if first == "ARRAY" || first == "OBJECT" {
                describeLiteral(value, in: &obj)
            } else { obj["enum"] = .array(values) }
            return
        }
        var keys: [String] = []
        var groups: [String: [JSONValue]] = [:]
        for v in values {
            let key = kind(v)
            if groups[key] == nil { keys.append(key) }
            groups[key, default: []].append(v)
        }
        let choices = JSONValue.array(keys.flatMap { key -> [JSONValue] in
            let group = groups[key] ?? []
            if key == "ARRAY" || key == "OBJECT" {
                return group.map {
                    var branch = ["type": JSONValue.string(key)]
                    describeLiteral($0, in: &branch)
                    return .object(branch)
                }
            }
            return [.object(["type": .string(key), "enum": .array(group)])]
        })
        if obj["anyOf"] == nil { obj["anyOf"] = choices }
        else {
            let restriction = JSONValue.object(["type": .string(first), "anyOf": choices])
            obj["allOf"] = .array((obj["allOf"]?.arrayValue ?? []) + [restriction])
        }
    }

    private static func cleanNode(
        _ value: JSONValue, depth: Int, root: JSONValue, visited: Set<String>, remaining: inout Int, tool: Bool,
        filterRequired: Bool = true
    ) -> JSONValue {
        guard depth <= maxDepth, remaining > 0 else { return .object([:]) }
        remaining -= 1
        switch value {
        case .array(let arr):
            var cleaned: [JSONValue] = []
            for item in arr {
                guard remaining > 0 else { break }
                cleaned.append(cleanNode(item, depth: depth + 1, root: root, visited: visited, remaining: &remaining, tool: tool))
            }
            return .array(cleaned)
        case .object(var obj):
            if tool, let branches = obj["allOf"]?.arrayValue {
                var merger = ToolAllOf(work: remaining, maxDepth: maxDepth)
                if let merged = merger.fold(obj, branches: branches, depth: depth + 1) {
                    remaining -= branches.count
                    obj = merged
                }
            }
            if tool { normalizeToolLiterals(&obj) }
            for key in ["minimum", "maximum", "minLength", "maxLength", "minItems", "maxItems", "minProperties", "maxProperties"] {
                guard let field = obj[key], let text = field.stringValue, field.protoDoubleValue != nil else { continue }
                obj[key] = try? JSONValue.parse(text)
            }

            if let order = obj["property_ordering"] {
                if obj["propertyOrdering"]?.arrayValue == nil {
                    obj["propertyOrdering"] = order
                }
                obj.removeValue(forKey: "property_ordering")
            }

            if let rawType = obj["type"] {
                if rawType.arrayValue?.contains(where: isNullType) == true {
                    obj["nullable"] = .bool(true)
                }
                var concrete: [String] = []
                for item in rawType.arrayValue ?? [] {
                    if let type = item.stringValue.flatMap(uppercaseType), type != "NULL", !concrete.contains(type) {
                        concrete.append(type)
                    }
                }
                if concrete.count > 1 {
                    obj.removeValue(forKey: "type")
                    if obj["anyOf"] == nil {
                        obj["anyOf"] = .array(concrete.map { .object(["type": .string($0)]) })
                    }
                } else if let normalized = normalizeType(rawType) {
                    obj["type"] = .string(normalized)
                } else {
                    obj.removeValue(forKey: "type")
                }
            }

            if case .object(let props)? = obj["properties"] {
                var cleanedProps: [String: JSONValue] = [:]
                for k in props.keys.sorted() {
                    guard remaining > 0, let v = props[k] else { break }
                    cleanedProps[k] = cleanNode(
                        v, depth: depth + 1, root: root, visited: visited, remaining: &remaining, tool: tool
                    )
                }
                obj["properties"] = .object(cleanedProps)
            } else {
                obj.removeValue(forKey: "properties")
            }

            if let rawItems = obj["items"] {
                obj["items"] = cleanNode(
                    rawItems, depth: depth + 1, root: root, visited: visited, remaining: &remaining, tool: tool
                )
            }

            if let rawNot = obj.removeValue(forKey: "not"), rawNot.objectValue != nil, remaining > 0 {
                obj["not"] = cleanNode(rawNot, depth: depth + 1, root: root, visited: visited, remaining: &remaining, tool: tool)
            }
            if let values = obj["enum"]?.arrayValue, values.contains(.null) {
                obj["nullable"] = .bool(true)
                obj["enum"] = .array(values.filter { !$0.isNull })
            }

            // Composition branches are already cleaned. Merging after local children avoids expanding them twice.
            mergeUnionOrAllOf(&obj, key: "allOf", mergeAll: true, depth: depth, root: root, visited: visited, remaining: &remaining, tool: tool)
            mergeUnionOrAllOf(&obj, key: "anyOf", mergeAll: false, depth: depth, root: root, visited: visited, remaining: &remaining, tool: tool)
            mergeUnionOrAllOf(&obj, key: "oneOf", mergeAll: false, depth: depth, root: root, visited: visited, remaining: &remaining, tool: tool)

            // Clean both sides once, then merge sibling constraints before
            // filtering required names against the combined properties.
            if let ref = obj.removeValue(forKey: "$ref")?.stringValue, !visited.contains(ref),
               remaining > 0, let target = resolve(ref, in: root) {
                let inherited = cleanNode(
                    target, depth: depth + 1, root: root, visited: visited.union([ref]),
                    remaining: &remaining, tool: tool, filterRequired: false
                )
                if let fields = inherited.objectValue { mergeAllOfFields(&obj, fields) }
            }

            if obj["type"] == nil {
                if obj["properties"] != nil {
                    obj["type"] = .string("OBJECT")
                } else if obj["items"] != nil {
                    obj["type"] = .string("ARRAY")
                }
            }

            if obj["type"]?.stringValue == "OBJECT", obj["properties"] == nil {
                obj["properties"] = .object([:])
            }
            if obj["type"]?.stringValue == "ARRAY", obj["items"] == nil {
                obj["items"] = .object([:])
            }

            if filterRequired, let required = obj.removeValue(forKey: "required")?.arrayValue,
               let properties = obj["properties"]?.objectValue {
                var seen = Set<String>()
                let filtered = required.filter { item in
                    guard let name = item.stringValue else { return false }
                    return properties[name] != nil && seen.insert(name).inserted
                }
                if !filtered.isEmpty {
                    obj["required"] = .array(filtered)
                }
            }

            for k in unsupportedKeys {
                obj.removeValue(forKey: k)
            }
            return .object(obj)
        default:
            return value
        }
    }

    private static func mergeUnionOrAllOf(
        _ obj: inout [String: JSONValue],
        key: String,
        mergeAll: Bool,
        depth: Int,
        root: JSONValue,
        visited: Set<String>,
        remaining: inout Int,
        tool: Bool
    ) {
        guard let options = obj.removeValue(forKey: key)?.arrayValue else { return }
        if mergeAll {
            var constraints: [JSONValue] = []
            for option in options {
                guard remaining > 0 else { break }
                let cleaned = cleanNode(
                    option, depth: depth + 1, root: root, visited: visited, remaining: &remaining, tool: tool, filterRequired: false
                )
                if tool || option["type"]?.stringValue != nil {
                    constraints.append(cleaned)
                } else if let fields = cleaned.objectValue { mergeAllOfFields(&obj, fields) }
            }
            if !constraints.isEmpty { obj[key] = .array(constraints) }
            return
        }

        var alternatives: [JSONValue] = []
        var sawNull = false
        for option in options {
            guard remaining > 0 else { break }
            if let type = option["type"], isNullType(type) {
                obj["nullable"] = .bool(true)
                sawNull = true
                continue
            }
            let cleaned = cleanNode(
                option, depth: depth + 1, root: root, visited: visited, remaining: &remaining, tool: tool
            )
            if let type = cleaned["type"], isNullType(type) {
                obj["nullable"] = .bool(true)
                sawNull = true
            } else if cleaned.objectValue != nil {
                alternatives.append(cleaned)
            }
        }

        if alternatives.count > 1 {
            obj[key] = .array(alternatives)
        } else if let fields = alternatives.first?.objectValue {
            mergeAllOfFields(&obj, fields)
        } else if sawNull {
            obj["type"] = .string("NULL")
        }
    }

    private static func mergeAllOfFields(_ schema: inout [String: JSONValue], _ fields: [String: JSONValue]) {
        for (key, value) in fields {
            switch key {
            case "properties":
                guard let properties = value.objectValue else { continue }
                var combined = schema[key]?.objectValue ?? [:]
                combined.merge(properties) { current, added in
                    guard var existing = current.objectValue, let other = added.objectValue else { return current }
                    mergeAllOfFields(&existing, other)
                    return .object(existing)
                }
                schema[key] = .object(combined)
            case "items":
                if var current = schema[key]?.objectValue, let other = value.objectValue {
                    mergeAllOfFields(&current, other)
                    schema[key] = .object(current)
                } else if schema[key] == nil {
                    schema[key] = value
                }
            case "minimum", "maximum", "minLength", "maxLength", "minItems", "maxItems", "minProperties", "maxProperties":
                guard let next = value.doubleValue else { continue }
                if let current = schema[key], let old = current.doubleValue {
                    let minimum = key.hasPrefix("min")
                    if old == next, let a = Decimal(string: current.stringifiedScalar), let b = Decimal(string: value.stringifiedScalar) {
                        if minimum ? b <= a : b >= a { continue }
                    } else if minimum ? next <= old : next >= old { continue }
                }
                schema[key] = value
            case "required", "propertyOrdering":
                guard let names = value.arrayValue else { continue }
                var combined = schema[key]?.arrayValue ?? []
                var known = Set(combined.compactMap(\.stringValue))
                for name in names {
                    if let nameString = name.stringValue, known.insert(nameString).inserted { combined.append(name) }
                }
                schema[key] = .array(combined)
            default:
                if schema[key] == nil { schema[key] = value }
            }
        }
    }

    private static func isNullType(_ value: JSONValue) -> Bool {
        value.stringValue?.trimmingCharacters(in: .whitespacesAndNewlines).lowercased() == "null"
    }

    private static func normalizeType(_ raw: JSONValue) -> String? {
        if let str = raw.stringValue {
            return uppercaseType(str)
        }
        if let arr = raw.arrayValue {
            for item in arr {
                if let s = item.stringValue, s.lowercased() != "null", let mapped = uppercaseType(s) {
                    return mapped
                }
            }
            if arr.contains(where: isNullType) { return "NULL" }
        }
        return nil
    }

    private static func uppercaseType(_ raw: String) -> String? {
        let lower = raw.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        switch lower {
        case "object", "array", "string", "number", "integer", "boolean", "null":
            return lower.uppercased()
        default:
            return nil
        }
    }
}

// MARK: - API Protocol Converters (OpenAI / Gemini)

enum APIConverters {
    enum ConversionError: LocalizedError {
        case invalidPayload(String)

        var errorDescription: String? {
            switch self {
            case .invalidPayload(let msg): return msg
            }
        }
    }

    // MARK: Gemini Native Request Normalization

    static func prepareNativeGeminiRequest(
        _ rawBody: JSONValue,
        spec: PlaygroundModelSpec,
        cache: ThoughtSignatureCache = .shared,
        applySearchSuffix: Bool = true
    ) throws -> JSONValue {
        guard case .object(let rawObj) = rawBody else {
            throw ConversionError.invalidPayload("Request body must be a JSON object")
        }
        var root = normalizeGeminiObjectAliases(rawObj, context: .request)
        guard let contents = root["contents"]?.arrayValue, !contents.isEmpty else {
            throw ConversionError.invalidPayload("contents must be a non-empty array")
        }
        try validateGeminiMedia(contents: contents, systemInstruction: root["systemInstruction"])

        var genConfig = root["generationConfig"]?.objectValue ?? [:]
        genConfig.removeValue(forKey: "presencePenalty")
        genConfig.removeValue(forKey: "frequencyPenalty")
        genConfig.removeValue(forKey: "presence_penalty")
        genConfig.removeValue(forKey: "frequency_penalty")
        for key in ["responseSchema", "responseJsonSchema"] {
            if let schema = genConfig[key], !schema.isNull {
                genConfig[key] = GeminiToolSchemaCleaner.clean(schema)
            }
        }
        try applyBrowserGenerationDefaults(&genConfig, spec: spec)
        root["generationConfig"] = .object(genConfig)

        if (applySearchSuffix && spec.googleSearch) || root["tools"]?.arrayValue != nil {
            var tools = cleanToolsArray(root["tools"]?.arrayValue ?? [])
            if applySearchSuffix && spec.googleSearch { ensureGoogleSearch(in: &tools) }
            root["tools"] = .array(tools)
        }

        root["contents"] = .array(injectThoughtSignatures(
            into: contents,
            upstreamModel: spec.upstreamModel,
            supportedThinkingLevels: spec.supportedThinkingLevels,
            cache: cache
        ))
        return .object(root)
    }

    // MARK: OpenAI -> Gemini

    static func openAIToGeminiRequest(
        _ req: JSONValue,
        spec: PlaygroundModelSpec,
        cache: ThoughtSignatureCache = .shared,
        onRecovered: ((Int, Int) -> Void)? = nil
    ) throws -> JSONValue {
        var recovery = ToolArgumentRecovery()
        guard case .object(let obj) = req else {
            throw ConversionError.invalidPayload("Request body must be a JSON object")
        }
        guard let messages = obj["messages"]?.arrayValue, !messages.isEmpty else {
            throw ConversionError.invalidPayload("messages must be a non-empty array")
        }

        let onlySystem = messages.allSatisfy { msg in
            let role = (msg["role"]?.stringValue ?? "").trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
            return role == "system" || role == "developer"
        }

        var systemParts: [JSONValue] = []
        var systemText: [String] = []
        func flushSystemText() {
            guard !systemText.isEmpty else { return }
            systemParts.append(.object(["text": .string(systemText.joined(separator: "\n\n"))]))
            systemText = []
        }
        var contents: [JSONValue] = []
        var toolParts: [JSONValue] = []
        func flushToolParts() {
            guard !toolParts.isEmpty else { return }
            contents.append(.object(["role": .string("user"), "parts": .array(toolParts)]))
            toolParts = []
        }
        var toolCallNameByID: [String: String] = [:]
        var collectingSystem = true

        for msg in messages {
            let role = (msg["role"]?.stringValue ?? "").trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
            if (role == "system" || role == "developer") && collectingSystem && !onlySystem {
                for part in try openAIContentToGeminiParts(msg["content"]) {
                    if let text = part["text"]?.stringValue, !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                        systemText.append(text)
                    } else if part["inlineData"] != nil {
                        flushSystemText()
                        systemParts.append(part)
                    }
                }
                continue
            }
            collectingSystem = false

            if role == "tool" {
                let callID = (msg["tool_call_id"]?.stringValue ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
                var fnName = (msg["name"]?.stringValue ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
                if fnName.isEmpty && !callID.isEmpty {
                    fnName = toolCallNameByID[callID] ?? ""
                }
                if fnName.isEmpty { fnName = "tool" }

                let (responseVal, mediaParts) = try normalizeOpenAIToolResult(msg["content"])
                var fr: [String: JSONValue] = [
                    "name": .string(fnName),
                    "response": responseVal
                ]
                if !callID.isEmpty {
                    fr["id"] = .string(callID)
                }
                toolParts.append(.object(["functionResponse": .object(fr)]))
                toolParts.append(contentsOf: mediaParts)
                continue
            }

            var parts = try openAIContentToGeminiParts(msg["content"])
            if let toolCalls = msg["tool_calls"]?.arrayValue {
                for tc in toolCalls {
                    let fnName = (tc["function"]?["name"]?.stringValue ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
                    guard !fnName.isEmpty else { continue }
                    let tcID = (tc["id"]?.stringValue ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
                    if !tcID.isEmpty {
                        toolCallNameByID[tcID] = fnName
                    }
                    let parsedArgs = recovery.parse(tc["function"]?["arguments"])
                    var fcObj: [String: JSONValue] = [
                        "name": .string(fnName),
                        "args": parsedArgs
                    ]
                    if !tcID.isEmpty {
                        fcObj["id"] = .string(tcID)
                    }
                    var partObj: [String: JSONValue] = ["functionCall": .object(fcObj)]
                    let extraGoogle = tc["extra_content"]?["google"] ?? tc["extraContent"]?["google"]
                    let rawSignature = extraGoogle?["thought_signature"]?.stringValue
                        ?? extraGoogle?["thoughtSignature"]?.stringValue
                        ?? tc["thought_signature"]?.stringValue
                        ?? tc["thoughtSignature"]?.stringValue
                    if let sig = rawSignature?.trimmingCharacters(in: .whitespacesAndNewlines),
                       !sig.isEmpty, !isVertexSignature(sig) {
                        partObj["thoughtSignature"] = .string(sig)
                    }
                    parts.append(.object(partObj))
                }
            }

            if parts.isEmpty { continue }
            flushToolParts()
            let geminiRole = (role == "assistant" || role == "model") ? "model" : "user"
            contents.append(.object([
                "role": .string(geminiRole),
                "parts": .array(parts)
            ]))
        }

        flushToolParts()
        guard !contents.isEmpty else {
            throw ConversionError.invalidPayload("No valid conversation messages found")
        }

        var genConfig: [String: JSONValue] = ["candidateCount": .int(1)]
        if let thinkingCfg = try openAIThinkingConfig(obj: obj, spec: spec) {
            genConfig["thinkingConfig"] = .object(thinkingCfg)
        }
        if let temp = obj["temperature"], !temp.isNull { genConfig["temperature"] = temp }
        if let topP = obj["top_p"], !topP.isNull { genConfig["topP"] = topP }
        if let topK = obj["top_k"], !topK.isNull { genConfig["topK"] = topK }
        if let maxTokens = obj["max_completion_tokens"], !maxTokens.isNull {
            genConfig["maxOutputTokens"] = maxTokens
        } else if let maxTokens = obj["max_tokens"], !maxTokens.isNull {
            genConfig["maxOutputTokens"] = maxTokens
        }
        if let stop = normalizeStopSequences(obj["stop"]), !stop.isEmpty {
            genConfig["stopSequences"] = .array(stop.map { .string($0) })
        }
        if case .object(let fmt)? = obj["response_format"] {
            let fmtType = (fmt["type"]?.stringValue ?? "").trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
            if fmtType == "json_object" {
                genConfig["responseMimeType"] = .string("application/json")
            } else if fmtType == "json_schema" {
                genConfig["responseMimeType"] = .string("application/json")
                if let schema = fmt["json_schema"]?["schema"], !schema.isNull {
                    genConfig["responseSchema"] = GeminiToolSchemaCleaner.clean(schema)
                }
            }
        }
        try applyBrowserGenerationDefaults(&genConfig, spec: spec)

        var root: [String: JSONValue] = [
            "contents": .array(injectThoughtSignatures(
                into: contents,
                upstreamModel: spec.upstreamModel,
                supportedThinkingLevels: spec.supportedThinkingLevels,
                cache: cache
            )),
            "generationConfig": .object(genConfig)
        ]

        flushSystemText()
        if !systemParts.isEmpty {
            root["systemInstruction"] = .object(["parts": .array(systemParts)])
        }

        if recovery.repaired + recovery.discarded > 0 {
            onRecovered?(recovery.repaired, recovery.discarded)
        }
        let choice = try StatelessRequest.ToolChoice(obj["tool_choice"])
        var (geminiTools, toolConfig) = openAIToolsToGemini(obj["tools"]?.arrayValue ?? [], choice: choice)
        if spec.googleSearch || (obj["web_search_options"]?.objectValue != nil && choice.permits("googleSearch")) {
            ensureGoogleSearch(in: &geminiTools)
        }
        if !geminiTools.isEmpty {
            root["tools"] = .array(geminiTools)
            root["toolConfig"] = toolConfig
        }

        return .object(root)
    }

    // MARK: - OpenAI Response Conversion

    static func openAINonStreamResponse(
        from mergedGemini: JSONValue,
        requestedModel: String,
        upstreamModel: String,
        cache: ThoughtSignatureCache = .shared,
        onAudioSkipped: () -> Void = {},
        onAnnotationsTruncated: () -> Void = {}
    ) -> JSONValue {
        buildOpenAIResponse(
            from: mergedGemini, requestedModel: requestedModel, id: completionID(),
            created: Int64(Date().timeIntervalSince1970), missingID: generateToolCallID,
            onAudioSkipped: onAudioSkipped,
            onAnnotationsTruncated: onAnnotationsTruncated
        ) { id, signature in
            cache.set(upstreamModel: upstreamModel, toolCallID: id, signature: signature)
        }
    }

    private static func completionID() -> String {
        "chatcmpl-\(UUID().uuidString.replacingOccurrences(of: "-", with: "").prefix(16))"
    }

    private static func buildOpenAIResponse(
        from mergedGemini: JSONValue, requestedModel: String, id: String, created: Int64,
        missingID: () -> String?, onAudioSkipped: () -> Void = {},
        onAnnotationsTruncated: () -> Void = {}, onSignature: (String, String) -> Void
    ) -> JSONValue {
        let candidates = responseCandidates(from: mergedGemini)
        var choices: [JSONValue] = []
        var annotationBudget = AnnotationBudget()
        var skippedAudio = false
        for (idx, cand) in candidates.enumerated() {
            let parts = cand["content"]?["parts"]?.arrayValue ?? []
            let extracted = extractPartsToOpenAI(parts, missingID: missingID, onSignature: onSignature)
            let finishReasonRaw = cand["finishReason"]?.stringValue ?? ""
            let finishMessage = cand["finishMessage"]?.stringValue ?? ""
            skippedAudio = skippedAudio || extracted.skippedAudio
            var finalContent = extracted.toolCalls.isEmpty
                ? finishMessageFallback(extracted.content, finishReason: finishReasonRaw, finishMessage: finishMessage,
                                        feedback: mergedGemini["promptFeedback"])
                : extracted.content
            if extracted.skippedAudio && extracted.toolCalls.isEmpty &&
                finalContent.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                finalContent = audioOnlyMessage
            }
            var finishReason = mapOpenAIFinishReason(finishReasonRaw).mapped
            if finishReason.isEmpty { finishReason = "stop" }
            if isBlockedPrompt(mergedGemini) {
                finishReason = "content_filter"
            } else if !extracted.toolCalls.isEmpty && finishReasonRaw.uppercased() == "STOP" {
                finishReason = "tool_calls"
            }

            var message: [String: JSONValue] = [
                "role": .string("assistant"),
                "content": .string(finalContent)
            ]
            if !extracted.reasoning.isEmpty {
                message["reasoning_content"] = .string(extracted.reasoning)
            }
            if !extracted.toolCalls.isEmpty {
                message["tool_calls"] = .array(extracted.toolCalls)
            }
            let annotations = openAIAnnotations(from: cand["groundingMetadata"], parts: parts, budget: &annotationBudget)
            if !annotations.isEmpty {
                message["annotations"] = .array(annotations)
            }

            choices.append(.object([
                "index": .int(Int64(idx)),
                "message": .object(message),
                "finish_reason": .string(finishReason)
            ]))
        }

        if skippedAudio { onAudioSkipped() }
        if annotationBudget.truncated { onAnnotationsTruncated() }
        if choices.isEmpty {
            choices.append(.object([
                "index": .int(0),
                "message": .object(["role": .string("assistant"), "content": .string("")]),
                "finish_reason": .string("stop")
            ]))
        }

        let usage = extractOpenAIUsage(from: mergedGemini["usageMetadata"]) ?? .object([
            "prompt_tokens": .int(0),
            "completion_tokens": .int(0),
            "total_tokens": .int(0)
        ])

        return .object([
            "id": .string(id),
            "object": .string("chat.completion"),
            "created": .int(created),
            "model": .string(requestedModel),
            "choices": .array(choices),
            "usage": usage
        ])
    }

    static func hasGroundingTools(in nativeRequest: JSONValue) -> Bool {
        nativeRequest["tools"]?.arrayValue?.contains {
            $0["googleSearch"]?.isNull == false || $0["googleMaps"]?.isNull == false || $0["urlContext"]?.isNull == false
        } == true
    }

    fileprivate struct AnnotationKey: Hashable {
        let url: String
        let title: String
        let start: Int
        let end: Int
    }

    /// Charge the expanded JSON, not the compact source table. Include array
    /// delimiters and commas, and share one budget across all response choices.
    struct AnnotationBudget {
        var remaining = 4 * 1024 * 1024
        var count = 0
        var truncated = false

        fileprivate mutating func reserve(_ annotation: JSONValue, key: AnnotationKey, first: Bool) -> Bool {
            let framing = first ? 2 : 1
            guard count < 4_096, key.url.utf8.count + key.title.utf8.count <= remaining - framing,
                  let bytes = try? annotation.encodedData().count, bytes <= remaining - framing else {
                truncated = true
                return false
            }
            count += 1
            remaining -= bytes + framing
            return true
        }
    }

    /// Responses and Interactions use flat citations relative to the current text item.
    static func textAnnotations(in merger: MakerSuiteChunkMerger, at partIndex: Int, kind: APIProtocolKind,
                                budget: inout AnnotationBudget) -> [JSONValue] {
        guard !budget.truncated, let metadata = merger.citationMetadata(forPart: partIndex) else { return [] }
        return openAIAnnotations(from: metadata, parts: [merger.parts[partIndex].toJSONValue()],
                                 budget: &budget, kind: kind, firstPart: partIndex)
    }

    private static func openAIAnnotations(
        from grounding: JSONValue?, parts: [JSONValue], budget: inout AnnotationBudget,
        mediaWidths: [Int: Int] = [:], kind: APIProtocolKind = .openAI, firstPart: Int = 0
    ) -> [JSONValue] {
        guard !budget.truncated, let sources = grounding?["groundingChunks"]?.arrayValue,
              let supports = grounding?["groundingSupports"]?.arrayValue else { return [] }

        var visibleParts: [Int: (text: String, offset: Int)] = [:]
        var offset = 0
        for (index, part) in parts.enumerated() {
            guard part["thought"]?.boolValue != true else { continue }
            guard let text = part["text"]?.stringValue else {
                offset += mediaWidths[index] ?? renderedMedia(part)?.width ?? 0
                continue
            }
            visibleParts[firstPart + index] = (text, offset)
            offset += text.unicodeScalars.count
        }

        var annotations: [JSONValue] = []
        var seen = Set<AnnotationKey>()
        // Most references advance through a single answer. Reuse the last
        // scalar offset rather than rescanning the entire prefix each time.
        var cursors: [Int: (index: String.Index, offset: Int)] = [:]
        for support in supports {
            let partIndex = support["segment"]?["partIndex"]?.intValue ?? 0
            guard let segment = support["segment"],
                  let part = visibleParts[partIndex],
                  let end = segment["endIndex"]?.intValue else { continue }
            let start = segment["startIndex"]?.intValue ?? 0
            let bytes = part.text.utf8
            guard start >= 0, start < end, end <= bytes.count else { continue }

            let scalars = part.text.unicodeScalars
            let startByte = bytes.index(bytes.startIndex, offsetBy: start)
            let endByte = bytes.index(bytes.startIndex, offsetBy: end)
            guard let lower = startByte.samePosition(in: scalars),
                  let upper = endByte.samePosition(in: scalars) else { continue }
            if let text = segment["text"]?.stringValue, !text.isEmpty,
               text != String(scalars[lower..<upper]) { continue }

            let startIndex: Int
            if let cursor = cursors[partIndex], cursor.index <= lower {
                startIndex = cursor.offset + scalars.distance(from: cursor.index, to: lower)
            } else {
                startIndex = part.offset + scalars.distance(from: scalars.startIndex, to: lower)
            }
            let endIndex = startIndex + scalars.distance(from: lower, to: upper)
            cursors[partIndex] = (upper, endIndex)
            for index in support["groundingChunkIndices"]?.arrayValue ?? [] {
                guard let slot = index.intValue, sources.indices.contains(slot),
                      let web = sources[slot]["web"] ?? sources[slot]["image"],
                      let url = web["uri"]?.stringValue ?? web["sourceUri"]?.stringValue else { continue }
                let title = web["title"]?.stringValue ?? ""
                let key = AnnotationKey(url: url, title: title, start: startIndex, end: endIndex)
                guard seen.insert(key).inserted else { continue }
                // Interactions addresses UTF-8 bytes. OpenAI addresses Unicode scalars.
                var fields: [String: JSONValue] = [
                    "url": .string(url), "title": .string(title),
                    "start_index": .int(Int64(kind == .interactions ? start : startIndex)),
                    "end_index": .int(Int64(kind == .interactions ? end : endIndex))
                ]
                if kind == .openAI { fields = ["url_citation": .object(fields)] }
                fields["type"] = .string("url_citation")
                let annotation = JSONValue.object(fields)
                guard budget.reserve(annotation, key: key, first: annotations.isEmpty) else { return annotations }
                annotations.append(annotation)
            }
        }
        return annotations
    }

    final class OpenAIStreamConverter {
        private let id: String
        private let created: Int64
        private let requestedModel: String
        private let upstreamModel: String
        private let includeUsage: Bool
        private let cache: ThoughtSignatureCache
        private var sentRole = false
        private var emittedContent = false
        private(set) var skippedAudio = false
        private var didFinish = false
        private var emittedUsage = false
        private var emittedToolCall = false
        private var nextToolCallIndex = 0
        private var toolIndexByID: [String: Int] = [:]
        private var generatedIDsForCapture: [String]?
        private var cumulativeUsage = GeminiUsageMetadata()
        private var hasCumulativeUsage = false
        private var citationContext: MakerSuiteChunkMerger?
        private var sawGrounding = false
        private var citationContextExceeded = false
        private var pendingFinishReason: String?
        private var pendingFallback: String?

        init(
            requestedModel: String,
            upstreamModel: String,
            includeUsage: Bool = true,
            includeGrounding: Bool = false,
            captureEnabled: Bool = false,
            cache: ThoughtSignatureCache = .shared
        ) {
            self.generatedIDsForCapture = captureEnabled ? [] : nil
            self.id = APIConverters.completionID()
            self.created = Int64(Date().timeIntervalSince1970)
            self.requestedModel = requestedModel
            self.upstreamModel = upstreamModel
            self.includeUsage = includeUsage
            if includeGrounding {
                citationContext = MakerSuiteChunkMerger(coalesceSignedTail: true, maxBytes: 4 * 1024 * 1024, maxParts: 4_096)
            }
            self.cache = cache
        }

        // Replay only IDs actually sent to the client. A truncated capture may
        // contain a prefix of the calls. Rendering it must not write signatures.
        func mergedCapture(from gemini: JSONValue) -> JSONValue {
            var ids = (generatedIDsForCapture ?? []).makeIterator()
            return APIConverters.buildOpenAIResponse(
                from: gemini, requestedModel: requestedModel, id: id, created: created,
                missingID: { ids.next() }, onSignature: { _, _ in }
            )
        }

        func convert(_ chunk: GeminiDecodedChunk) -> JSONValue? {
            guard !didFinish else { return nil }
            citationContext?.appendCitationContext(chunk) { part in
                guard !part.thought else { return 0 }
                return APIConverters.renderedMedia(part.toJSONValue())?.width ?? 0
            }
            if chunk.groundingMetadata != nil { sawGrounding = true }
            if citationContext?.wasTruncated == true {
                citationContextExceeded = true
                citationContext = nil
            }
            if let u = chunk.usageMetadata {
                hasCumulativeUsage = true
                cumulativeUsage.mergeCumulative(u)
            }

            let geminiJSON = chunk.toGeminiJSONValue()
            let candidates = APIConverters.responseCandidates(from: geminiJSON)
            guard let cand = candidates.first else { return nil }

            var delta: [String: JSONValue] = [:]

            let parts = cand["content"]?["parts"]?.arrayValue ?? []
            let extracted = APIConverters.extractPartsToOpenAI(parts, missingID: {
                let callID = APIConverters.generateToolCallID()
                if let count = generatedIDsForCapture?.count, count < ResponseCaptureBuffer.maxMergedParts {
                    generatedIDsForCapture?.append(callID)
                }
                return callID
            }, onSignature: { id, signature in
                cache.set(upstreamModel: upstreamModel, toolCallID: id, signature: signature)
            })
            skippedAudio = skippedAudio || extracted.skippedAudio
            if !extracted.content.isEmpty {
                delta["content"] = .string(extracted.content)
                if !extracted.content.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                    emittedContent = true
                }
            }
            if !extracted.reasoning.isEmpty {
                delta["reasoning_content"] = .string(extracted.reasoning)
            }
            if !extracted.toolCalls.isEmpty {
                emittedToolCall = true
                var chunkCalls: [JSONValue] = []
                for tc in extracted.toolCalls {
                    let callID = tc["id"]?.stringValue ?? ""
                    let idx: Int
                    if !callID.isEmpty, let existing = toolIndexByID[callID] {
                        idx = existing
                    } else {
                        idx = nextToolCallIndex
                        nextToolCallIndex += 1
                        if !callID.isEmpty { toolIndexByID[callID] = idx }
                    }
                    var item = tc.objectValue ?? [:]
                    item["index"] = .int(Int64(idx))
                    chunkCalls.append(.object(item))
                }
                delta["tool_calls"] = .array(chunkCalls)
            }

            let rawReason = cand["finishReason"]?.stringValue ?? ""
            let mapped = APIConverters.mapOpenAIFinishReason(rawReason)
            if chunk.promptFeedback?.isBlocked == true {
                pendingFinishReason = "content_filter"
            } else if mapped.terminal, pendingFinishReason != "content_filter" {
                pendingFinishReason = emittedToolCall && mapped.mapped == "stop" && rawReason.uppercased() == "STOP"
                    ? "tool_calls" : mapped.mapped
            }

            if !emittedContent && !emittedToolCall && (mapped.terminal || chunk.promptFeedback?.isBlocked == true) {
                let fallback = APIConverters.finishMessageFallback(
                    "", finishReason: rawReason, finishMessage: cand["finishMessage"]?.stringValue ?? "",
                    feedback: geminiJSON["promptFeedback"]
                )
                // A policy decision disallows replay, but it does not commit HTTP 200.
                // Wait for the envelope trailer before synthesizing visible text.
                if !fallback.isEmpty && (pendingFinishReason != "content_filter" ||
                    mapped.mapped == "content_filter" || chunk.promptFeedback?.isBlocked == true) {
                    pendingFallback = fallback
                }
            }

            guard !delta.isEmpty else { return nil }
            addRoleIfNeeded(to: &delta)
            return choiceChunk(delta: delta, finishReason: .null)
        }

        private func takeFallback() -> JSONValue? {
            guard !emittedContent, !emittedToolCall else { return nil }
            let audio = skippedAudio && pendingFinishReason != "content_filter"
            guard let text = pendingFallback ?? (audio ? APIConverters.audioOnlyMessage : nil) else { return nil }
            emittedContent = true
            return .string(text)
        }

        // Send text separately for clients that ignore deltas on the finish frame.
        func finalContentIfNeeded() -> JSONValue? {
            guard !didFinish, let text = takeFallback() else { return nil }
            var delta = ["content": text]
            addRoleIfNeeded(to: &delta)
            return choiceChunk(delta: delta, finishReason: .null)
        }

        func finish(onAnnotationsTruncated: () -> Void = {}) -> JSONValue? {
            guard !didFinish else { return nil }
            didFinish = true
            var delta: [String: JSONValue] = [:]
            addRoleIfNeeded(to: &delta)
            var budget = AnnotationBudget()
            if let text = takeFallback() { delta["content"] = text }
            if let annotations = citationContext?.citationAnnotations({
                APIConverters.openAIAnnotations(from: $0, parts: $1, budget: &budget, mediaWidths: $2)
            }) {
                if !annotations.isEmpty { delta["annotations"] = .array(annotations) }
            }
            if budget.truncated || (citationContextExceeded && sawGrounding) { onAnnotationsTruncated() }
            let finishReason = pendingFinishReason ?? (emittedToolCall ? "tool_calls" : "stop")
            return choiceChunk(delta: delta, finishReason: .string(finishReason))
        }

        private func addRoleIfNeeded(to delta: inout [String: JSONValue]) {
            guard !sentRole else { return }
            sentRole = true
            delta["role"] = .string("assistant")
        }

        private func choiceChunk(delta: [String: JSONValue], finishReason: JSONValue) -> JSONValue {
            var payload: [String: JSONValue] = [
                "id": .string(id),
                "object": .string("chat.completion.chunk"),
                "created": .int(created),
                "model": .string(requestedModel),
                "choices": .array([
                    .object([
                        "index": .int(0),
                        "delta": .object(delta),
                        "finish_reason": finishReason
                    ])
                ])
            ]
            if includeUsage { payload["usage"] = .null }
            return .object(payload)
        }

        func trailingUsageChunkIfNeeded() -> JSONValue? {
            guard didFinish, includeUsage, hasCumulativeUsage, !emittedUsage else { return nil }
            emittedUsage = true
            return makeUsageOnlyChunk()
        }

        private func makeUsageOnlyChunk() -> JSONValue {
            var payload: [String: JSONValue] = [
                "id": .string(id),
                "object": .string("chat.completion.chunk"),
                "created": .int(created),
                "model": .string(requestedModel),
                "choices": .array([])
            ]
            payload["usage"] = APIConverters.openAIUsage(cumulativeUsage)
            return .object(payload)
        }

    }

    // MARK: - Shared Private Helpers

    private static func checkedBudget(_ raw: JSONValue?) throws -> Int? {
        guard let raw, !raw.isNull else { return nil }
        guard let value = raw.protoIntValue, value >= -1, value <= Int32.max else {
            throw ConversionError.invalidPayload("thinkingBudget 必须是大于或等于 -1 的整数")
        }
        return value
    }

    private static func applyBrowserGenerationDefaults(_ genConfig: inout [String: JSONValue], spec: PlaygroundModelSpec) throws {
        func sample(_ key: String, fallback: Double) {
            if genConfig[key]?.doubleValue != nil { return }
            genConfig[key] = .double(genConfig[key]?.protoDoubleValue ?? fallback)
        }
        sample("temperature", fallback: spec.defaultTemperature ?? 1)
        sample("topP", fallback: spec.defaultTopP ?? 0.95)
        let k = genConfig["topK"]?.protoIntValue.flatMap { Int32(exactly: $0) }
        genConfig["topK"] = .int(k.map(Int64.init) ?? Int64(spec.defaultTopK ?? 64))
        if let n = genConfig["maxOutputTokens"]?.protoIntValue, Int32(exactly: n) != nil {
            genConfig["maxOutputTokens"] = .int(Int64(n))
        } else if let limit = spec.defaultOutputTokenLimit ?? PlaygroundModelCatalog.fallbackOutputTokenLimit(for: spec.upstreamModel) {
            genConfig["maxOutputTokens"] = .int(limit)
        } else {
            genConfig.removeValue(forKey: "maxOutputTokens")
        }

        var thinking = genConfig["thinkingConfig"]?.objectValue ?? genConfig["thinking_config"]?.objectValue ?? [:]
        genConfig.removeValue(forKey: "thinking_config")

        if thinking["includeThoughts"]?.boolValue == nil {
            thinking["includeThoughts"] = .bool(thinking["includeThoughts"]?.stringValue != "false")
        }
        let rawLevel = thinking["thinkingLevel"]?.stringValue ?? thinking["thinking_level"]?.stringValue
        thinking.removeValue(forKey: "thinking_level")
        let upperLevel = rawLevel?.trimmingCharacters(in: .whitespacesAndNewlines).uppercased()
        let rawBudget = thinking["thinkingBudget"]?.isNull == false ? thinking["thinkingBudget"] : thinking["thinking_budget"]
        let explicitBudget = spec.thinkingLevel == nil ? try checkedBudget(rawBudget) : nil
        thinking.removeValue(forKey: "thinking_budget")
        if let explicitBudget {
            thinking["thinkingBudget"] = .int(Int64(explicitBudget))
        }
        let explicitlyDisabled = upperLevel == "NONE" || explicitBudget == 0

        if let suffixLevel = spec.thinkingLevel {
            thinking["thinkingLevel"] = .string(spec.clampThinkingLevel(suffixLevel) ?? suffixLevel)
            thinking.removeValue(forKey: "thinkingBudget")
        } else if explicitlyDisabled {
            if let lowestLevel = spec.effectiveThinkingLevels.first {
                thinking["thinkingLevel"] = .string(lowestLevel)
                thinking.removeValue(forKey: "thinkingBudget")
            } else {
                thinking.removeValue(forKey: "thinkingLevel")
                thinking["includeThoughts"] = .bool(false)
                thinking["thinkingBudget"] = .int(0)
            }
        } else if let upperLevel {
            if !spec.supportsThinkingLevelControl && explicitBudget == nil {
                thinking.removeValue(forKey: "thinkingLevel")
                thinking["thinkingBudget"] = mapEffortToControl(upperLevel, spec: spec).val
            } else if let clamped = spec.clampThinkingLevel(upperLevel) {
                thinking["thinkingLevel"] = .string(clamped)
                thinking.removeValue(forKey: "thinkingBudget")
            } else {
                thinking.removeValue(forKey: "thinkingLevel")
            }
        }
        if thinking["thinkingLevel"]?.stringValue == nil, spec.supportsThinkingLevelControl {
            let caps = spec.wireCapabilities ?? PlaygroundModelCatalog.fallbackCapabilities(for: spec.upstreamModel)
            if let budget = explicitBudget, budget >= -1, caps.contains(52), !caps.contains(35) {
                thinking.removeValue(forKey: "thinkingBudget")
                if let level = spec.thinkingLevel(forBudget: budget) { thinking["thinkingLevel"] = .string(level) }
            } else if explicitBudget == nil, let level = spec.resolvedDefaultThinkingLevel {
                thinking["thinkingLevel"] = .string(level)
            }
        }
        genConfig["thinkingConfig"] = .object(thinking)
    }

    static func openAIThinkingConfig(obj: [String: JSONValue], spec: PlaygroundModelSpec) throws -> [String: JSONValue]? {
        let extra = obj["extra_body"]?.objectValue ?? [:]
        let extraGoogleObj = extra["google"]?.objectValue
        let extraGoogleThinking = extraGoogleObj?["thinking_config"]?.objectValue ?? extraGoogleObj?["thinkingConfig"]?.objectValue ?? [:]

        func flag(_ value: JSONValue?) -> Bool? {
            if let text = value?.stringValue { return Bool(text) }
            return value?.boolValue
        }
        var includeThoughts = [obj, extra, extraGoogleThinking].lazy.compactMap { fields in
            flag(fields["include_thoughts"]) ?? flag(fields["includeThoughts"])
        }.first

        if spec.thinkingLevel != nil {
            return includeThoughts.map { ["includeThoughts": .bool($0)] }
        }

        let rawLevel: String? = [
            obj["thinking_level"]?.stringValue,
            obj["thinkingLevel"]?.stringValue,
            extra["thinking_level"]?.stringValue,
            extra["thinkingLevel"]?.stringValue,
            extraGoogleThinking["thinking_level"]?.stringValue,
            extraGoogleThinking["thinkingLevel"]?.stringValue
        ].compactMap { $0 }.first

        let explicit = obj["thinking"]?.objectValue ?? extra["thinking"]?.objectValue
        let rawBudget = [obj, extra, extraGoogleThinking].lazy.compactMap { fields in
            [fields["thinking_budget"], fields["thinkingBudget"]].compactMap { $0 }.first { !$0.isNull }
        }.first
        let budgetVal = explicit == nil ? try checkedBudget(rawBudget) : nil

        let effortVal: String? = [
            obj["reasoning_effort"]?.stringValue,
            obj["reasoning"]?["effort"]?.stringValue,
            extra["reasoning_effort"]?.stringValue,
            extra["reasoning"]?["effort"]?.stringValue
        ].compactMap { $0 }.first

        var controlKey: String?
        var controlVal: JSONValue?
        let lowestLevel = spec.effectiveThinkingLevels.first

        if let thinking = explicit {
            let t = (thinking["type"]?.stringValue ?? "").trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
            if t == "disabled" {
                if let lowestLevel {
                    controlKey = "thinkingLevel"
                    controlVal = .string(lowestLevel)
                    if includeThoughts == nil { includeThoughts = true }
                } else {
                    controlKey = "thinkingBudget"
                    controlVal = .int(0)
                    includeThoughts = false
                }
            } else if t == "enabled" {
                let raw = thinking["budget_tokens"]?.isNull == false ? thinking["budget_tokens"] : thinking["budgetTokens"]
                if let b = try checkedBudget(raw) {
                    if b == 0, let lowestLevel {
                        controlKey = "thinkingLevel"
                        controlVal = .string(lowestLevel)
                        if includeThoughts == nil { includeThoughts = true }
                    } else {
                        controlKey = "thinkingBudget"
                        controlVal = .int(Int64(b))
                        if includeThoughts == nil { includeThoughts = b != 0 }
                    }
                } else if spec.supportsThinkingLevelControl {
                    controlKey = "thinkingLevel"
                    let defaultLevel = spec.supportsThinkingLevel("HIGH") ? "HIGH" : (spec.effectiveThinkingLevels.last ?? "HIGH")
                    controlVal = .string(defaultLevel)
                    if includeThoughts == nil { includeThoughts = true }
                } else {
                    controlKey = "thinkingBudget"
                    controlVal = .int(1024)
                    if includeThoughts == nil { includeThoughts = true }
                }
            } else if t == "adaptive" {
                let eff = effortVal ?? "high"
                let mapped = mapEffortToControl(eff, spec: spec)
                controlKey = mapped.key
                controlVal = mapped.val
                if includeThoughts == nil && mapped.key != nil {
                    includeThoughts = mapped.key == "thinkingLevel" || mapped.val != .int(0)
                }
            }
        } else if let rawLevel {
            let mapped = mapEffortToControl(rawLevel, spec: spec)
            controlKey = mapped.key
            controlVal = mapped.val
            if includeThoughts == nil && mapped.key != nil {
                includeThoughts = mapped.key == "thinkingLevel" || mapped.val != .int(0)
            }
        } else if let budget = budgetVal {
            if budget == 0, let lowestLevel {
                controlKey = "thinkingLevel"
                controlVal = .string(lowestLevel)
                if includeThoughts == nil { includeThoughts = true }
            } else {
                controlKey = "thinkingBudget"
                controlVal = .int(Int64(budget))
                if includeThoughts == nil { includeThoughts = budget != 0 }
            }
        } else if let effort = effortVal {
            let mapped = mapEffortToControl(effort, spec: spec)
            controlKey = mapped.key
            controlVal = mapped.val
            if includeThoughts == nil && mapped.key != nil {
                includeThoughts = mapped.key == "thinkingLevel" || mapped.val != .int(0)
            }
        }

        if controlKey == nil && includeThoughts == nil {
            return nil
        }
        var out: [String: JSONValue] = [:]
        if let controlKey, let controlVal {
            out[controlKey] = controlVal
        }
        if let includeThoughts {
            out["includeThoughts"] = .bool(includeThoughts)
        }
        return out
    }

    private static func mapEffortToControl(_ effort: String, spec: PlaygroundModelSpec) -> (key: String?, val: JSONValue?) {
        let lower = effort.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        if lower == "none" {
            if let lowestLevel = spec.effectiveThinkingLevels.first {
                return ("thinkingLevel", .string(lowestLevel))
            }
            return ("thinkingBudget", .int(0))
        }
        if spec.supportsThinkingLevelControl {
            if let clamped = spec.clampThinkingLevel(lower) {
                return ("thinkingLevel", .string(clamped))
            }
            return (nil, nil)
        }
        switch lower {
        case "minimal": return ("thinkingBudget", .int(1))
        case "low": return ("thinkingBudget", .int(1024))
        case "medium": return ("thinkingBudget", .int(16000))
        case "high", "xhigh", "max": return ("thinkingBudget", .int(32000))
        default: return (nil, nil)
        }
    }

    private static let unsupportedFileURIMessage = "不支持通过 file_data 传入外部链接或文件 URI，请改用 inline_data（Base64）传入"

    private static func isSupportedFileURI(_ raw: String?) -> Bool {
        let trimmed = (raw ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty, let components = URLComponents(string: trimmed),
              let scheme = components.scheme?.lowercased(), (scheme == "https" || scheme == "http"),
              components.user == nil, components.password == nil,
              let host = components.host?.lowercased() else {
            return false
        }
        switch host {
        case "youtube.com", "www.youtube.com", "m.youtube.com", "youtu.be":
            return !components.path.isEmpty && components.path != "/"
        default:
            return false
        }
    }

    private static func validateGeminiParts(_ parts: [JSONValue], inResult: Bool = false) throws {
        for part in parts {
            if let fileField = part["fileData"], !fileField.isNull {
                guard !inResult, let fileObj = fileField.objectValue,
                      isSupportedFileURI(fileObj["fileUri"]?.stringValue) else {
                    throw ConversionError.invalidPayload(unsupportedFileURIMessage)
                }
            }
            if let nested = part["functionResponse"]?["parts"]?.arrayValue, !nested.isEmpty {
                try validateGeminiParts(nested, inResult: true)
            }
        }
    }

    private static func validateGeminiMedia(contents: [JSONValue], systemInstruction: JSONValue?) throws {
        for content in contents {
            if let parts = content["parts"]?.arrayValue {
                try validateGeminiParts(parts)
            }
        }
        if let sysParts = systemInstruction?["parts"]?.arrayValue {
            try validateGeminiParts(sysParts)
        }
    }

    private static func openAIContentToGeminiParts(_ content: JSONValue?) throws -> [JSONValue] {
        guard let content else { return [] }
        if let s = content.stringValue {
            return s.isEmpty ? [] : [.object(["text": .string(s)])]
        }
        if let arr = content.arrayValue {
            var parts: [JSONValue] = []
            for item in arr {
                let type = item["type"]?.stringValue ?? ""
                if (type == "text" || type == "input_text"), let t = item["text"]?.stringValue, !t.isEmpty {
                    parts.append(.object(["text": .string(t)]))
                } else if type == "image_url" || type == "input_image" {
                    guard let url = item["image_url"]?["url"]?.stringValue ?? item["image_url"]?.stringValue,
                          let parsed = parseDataURI(url) else {
                        throw ConversionError.invalidPayload("请使用 Base64 data URL 传入图片")
                    }
                    var part = JSONValue.object([
                        "inlineData": .object([
                            "mimeType": .string(parsed.mimeType),
                            "data": .string(parsed.base64)
                        ])
                    ])
                    let detail = item["image_url"]?["detail"]?.stringValue ?? item["detail"]?.stringValue
                    if let level = detail?.trimmingCharacters(in: .whitespacesAndNewlines).lowercased(),
                       level == "high" || level == "low" {
                        part["mediaResolution"] = .string(level)
                    }
                    parts.append(part)
                } else if type == "file" || type == "input_file" {
                    parts.append(try inlineFile(item["file"] ?? item))
                } else if type == "input_audio", case .object(let audio)? = item["input_audio"] {
                    let rawData = (audio["data"]?.stringValue ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
                    if !rawData.isEmpty {
                        if let parsed = parseDataURI(rawData) {
                            parts.append(.object([
                                "inlineData": .object(["mimeType": .string(parsed.mimeType), "data": .string(parsed.base64)])
                            ]))
                        } else {
                            guard isInlinePayload(rawData) else {
                                throw ConversionError.invalidPayload("请使用 Base64 数据或 data URL 传入音频")
                            }
                            let mime = audioMime(audio)
                            parts.append(.object([
                                "inlineData": .object(["mimeType": .string(mime), "data": .string(rawData)])
                            ]))
                        }
                    }
                }
            }
            return parts
        }
        if let s = content["text"]?.stringValue, !s.isEmpty {
            return [.object(["text": .string(s)])]
        }
        return []
    }

    private static func inlineFile(_ file: JSONValue) throws -> JSONValue {
        let url = file["file_url"]?.stringValue ?? file["uri"]?.stringValue
        let raw = file["file_data"]?.stringValue ?? file["data"]?.stringValue
        let mime: String
        let data: String
        if let uri = raw ?? url, let parsed = parseDataURI(uri) {
            (mime, data) = parsed
        } else if let raw, isInlinePayload(raw) {
            let pdf = file["filename"]?.stringValue?.lowercased().hasSuffix(".pdf") == true
            let requested = (file["mime_type"]?.stringValue ?? file["mimeType"]?.stringValue ?? "")
                .trimmingCharacters(in: .whitespacesAndNewlines)
            mime = requested.isEmpty ? (pdf ? "application/pdf" : "application/octet-stream") : requested
            data = raw
        } else {
            throw ConversionError.invalidPayload("请使用 file_data 传入 Base64 文件，不支持文件 ID 或外部链接")
        }
        return .object(["inlineData": .object(["mimeType": .string(mime), "data": .string(data)])])
    }

    static func audioMime(_ audio: [String: JSONValue]) -> String {
        let mime = (audio["mime_type"]?.stringValue ?? audio["mimeType"]?.stringValue ?? "")
            .trimmingCharacters(in: .whitespacesAndNewlines)
        if !mime.isEmpty { return mime }
        let format = (audio["format"]?.stringValue ?? "").trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        return "audio/" + (format.isEmpty ? "wav" : format)
    }

    // Exclude links and malformed data URLs without decoding the entire attachment.
    static func isInlinePayload(_ data: String) -> Bool {
        !data.allSatisfy(\.isWhitespace) && !data.utf8.contains(0x3A)
    }

    static func parseDataURI(_ uri: String) -> (mimeType: String, base64: String)? {
        guard uri.hasPrefix("data:"), let comma = uri.firstIndex(of: ",") else { return nil }
        let meta = String(uri[uri.index(uri.startIndex, offsetBy: 5)..<comma])
        guard meta.hasSuffix(";base64") else { return nil }
        let mime = String(meta.dropLast(";base64".count))
        let body = String(uri[uri.index(after: comma)...])
        guard isInlinePayload(body) else { return nil }
        return (mime.isEmpty ? "application/octet-stream" : mime, body)
    }

    private static func ensureGoogleSearch(in tools: inout [JSONValue]) {
        guard !tools.contains(where: { $0["googleSearch"]?.isNull == false }) else { return }
        tools.append(.object(["googleSearch": .object([:])]))
    }

    private static func openAIToolsToGemini(
        _ tools: [JSONValue], choice: StatelessRequest.ToolChoice
    ) -> ([JSONValue], JSONValue?) {
        var declarations: [JSONValue] = []
        var extraTools: [JSONValue] = []
        for tool in tools {
            let type = (tool["type"]?.stringValue ?? "").trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
            if type == "google_search" || type == "web_search" || type == "web_search_preview"
                || tool["googleSearch"]?.isNull == false || tool["google_search"]?.isNull == false {
                if choice.permits("googleSearch") { ensureGoogleSearch(in: &extraTools) }
                continue
            }
            guard type == "function", let fn = tool["function"]?.objectValue else { continue }
            guard let name = fn["name"]?.stringValue?.trimmingCharacters(in: .whitespacesAndNewlines),
                  !name.isEmpty, choice.permits("fn:" + name) else { continue }
            var decl: [String: JSONValue] = ["name": .string(name)]
            if let desc = fn["description"]?.stringValue?.trimmingCharacters(in: .whitespacesAndNewlines), !desc.isEmpty {
                decl["description"] = .string(desc)
            }
            if let params = GeminiToolSchemaCleaner.parameters(fn) {
                decl["parameters"] = GeminiToolSchemaCleaner.clean(params, tool: true)
            }
            declarations.append(.object(decl))
        }
        var out = extraTools
        if !declarations.isEmpty {
            out.append(.object(["functionDeclarations": .array(declarations)]))
        }
        return (out, choice.config(declarations))
    }

    private static func cleanToolsArray(_ tools: [JSONValue]) -> [JSONValue] {
        tools.map { tool in
            guard case .object(var obj) = tool else { return tool }
            if let decls = obj["functionDeclarations"]?.arrayValue {
                let cleaned = decls.map { decl -> JSONValue in
                    guard case .object(var d) = decl else { return decl }
                    for key in ["parameters", "parametersJsonSchema", "parameters_json_schema"] {
                        if let p = d[key], p.objectValue?.isEmpty == false {
                            d[key] = GeminiToolSchemaCleaner.clean(p, tool: true)
                        }
                    }
                    return .object(d)
                }
                obj["functionDeclarations"] = .array(cleaned)
            }
            return .object(obj)
        }
    }

    // AI Studio can't reuse Vertex signatures. Treat them as missing before tool-call fallback.
    static func isVertexSignature(_ signature: String?) -> Bool {
        signature?.drop(while: \.isWhitespace).hasPrefix("AY89") == true
    }

    private static func injectThoughtSignatures(
        into contents: [JSONValue],
        upstreamModel: String,
        supportedThinkingLevels: [String]?,
        cache: ThoughtSignatureCache
    ) -> [JSONValue] {
        let requiresSig = ThoughtSignatureCache.requiresFunctionCallSignature(
            upstreamModel: upstreamModel,
            supportedThinkingLevels: supportedThinkingLevels
        )
        let currentTurnStart = contents.lastIndex(where: MakerSuiteWireEncoder.startsUserTurn) ?? -1
        var updated: [JSONValue] = []
        for (ci, content) in contents.enumerated() {
            guard case .object(var cObj) = content, let parts = cObj["parts"]?.arrayValue else {
                updated.append(content)
                continue
            }
            var firstFC = true
            var newParts: [JSONValue] = []
            for p in parts {
                guard case .object(var pObj) = p, let fc = pObj["functionCall"]?.objectValue else {
                    newParts.append(p)
                    continue
                }
                let needFallback = requiresSig && ci > currentTurnStart && firstFC
                firstFC = false
                if let existing = pObj["thoughtSignature"]?.stringValue?.trimmingCharacters(in: .whitespacesAndNewlines), !existing.isEmpty {
                    newParts.append(p)
                    continue
                }
                let callID = (fc["id"]?.stringValue ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
                if !callID.isEmpty, let cached = cache.get(upstreamModel: upstreamModel, toolCallID: callID),
                   !isVertexSignature(cached) {
                    pObj["thoughtSignature"] = .string(cached)
                } else if needFallback {
                    pObj["thoughtSignature"] = .string(ThoughtSignatureCache.functionCallFallbackSignature)
                }
                newParts.append(.object(pObj))
            }
            cObj["parts"] = .array(newParts)
            updated.append(.object(cObj))
        }
        return updated
    }

    static let audioOnlyMessage = "模型返回了音频内容，当前 OpenAI 接口暂不支持音频输出。"

    private struct MediaText {
        let prefix: String
        let body: String
        let suffix: String
        var width: Int { prefix.unicodeScalars.count + body.unicodeScalars.count + suffix.unicodeScalars.count }
    }

    private static func renderedMedia(_ part: JSONValue) -> MediaText? {
        if let blob = part["inlineData"], let data = blob["data"]?.stringValue,
           let mime = blob["mimeType"]?.stringValue?.trimmingCharacters(in: .whitespacesAndNewlines),
           mime.lowercased().hasPrefix("image/") {
            return MediaText(prefix: "![image](data:\(mime);base64,", body: data, suffix: ")")
        }
        if let uri = part["fileData"]?["fileUri"]?.stringValue {
            return MediaText(prefix: "", body: uri, suffix: "")
        }
        if let code = part["executableCode"]?["code"]?.stringValue {
            return MediaText(prefix: "\n```python\n", body: code, suffix: "\n```\n")
        }
        if let output = part["codeExecutionResult"]?["output"]?.stringValue {
            return MediaText(prefix: "\n```\n", body: output, suffix: "\n```\n")
        }
        return nil
    }

    private static func extractPartsToOpenAI(
        _ parts: [JSONValue],
        missingID: () -> String?,
        onSignature: (String, String) -> Void
    ) -> (content: String, reasoning: String, toolCalls: [JSONValue], skippedAudio: Bool) {
        var content = ""
        var reasoning = ""
        var skippedAudio = false
        var toolCalls: [JSONValue] = []
        for part in parts {
            if let fc = part["functionCall"]?.objectValue,
               let name = fc["name"]?.stringValue?.trimmingCharacters(in: .whitespacesAndNewlines),
               !name.isEmpty {
                let provided = fc["id"]?.stringValue
                guard let id = (provided?.isEmpty == false ? provided : missingID()) else { continue }
                let args = JSONValue.object(fc["args"]?.objectValue ?? [:]).encodedString()
                var toolCallObj: [String: JSONValue] = [
                    "id": .string(id),
                    "type": .string("function"),
                    "function": .object([
                        "name": .string(name),
                        "arguments": .string(args)
                    ])
                ]
                if let sig = part["thoughtSignature"]?.stringValue?.trimmingCharacters(in: .whitespacesAndNewlines), !sig.isEmpty {
                    onSignature(id, sig)
                    toolCallObj["extra_content"] = .object([
                        "google": .object([
                            "thought_signature": .string(sig)
                        ])
                    ])
                }
                toolCalls.append(.object(toolCallObj))
                continue
            }
            if part["inlineData"]?["mimeType"]?.stringValue?.trimmingCharacters(in: .whitespacesAndNewlines).lowercased().hasPrefix("audio/") == true {
                skippedAudio = true
            } else if let text = part["text"]?.stringValue, !text.isEmpty {
                if part["thought"]?.boolValue == true {
                    reasoning += text
                } else {
                    content += text
                }
            } else if part["thought"]?.boolValue != true, let media = renderedMedia(part) {
                content += media.prefix
                content += media.body
                content += media.suffix
            }
        }
        return (content, reasoning, toolCalls, skippedAudio)
    }

    private static func isBlockedPrompt(_ gemini: JSONValue) -> Bool {
        guard let reason = gemini["promptFeedback"]?["blockReason"]?.stringValue else { return false }
        return !reason.isEmpty && reason.uppercased() != "BLOCK_REASON_UNSPECIFIED"
    }

    private static func responseCandidates(from gemini: JSONValue) -> [JSONValue] {
        if let cands = gemini["candidates"]?.arrayValue, !cands.isEmpty {
            return cands
        }
        if isBlockedPrompt(gemini) {
            return [.object(["finishReason": .string("SAFETY")])]
        }
        return []
    }

    private static func extractOpenAIUsage(from raw: JSONValue?) -> JSONValue? {
        guard case .object(let u)? = raw else { return nil }
        return openAIUsage(GeminiUsageMetadata(
            promptTokenCount: u["promptTokenCount"]?.intValue ?? 0,
            candidatesTokenCount: u["candidatesTokenCount"]?.intValue ?? 0,
            thoughtsTokenCount: u["thoughtsTokenCount"]?.intValue ?? 0,
            toolUsePromptTokenCount: u["toolUsePromptTokenCount"]?.intValue ?? 0,
            cachedContentTokenCount: u["cachedContentTokenCount"]?.intValue ?? 0,
            totalTokenCount: u["totalTokenCount"]?.intValue ?? 0
        ))
    }

    private static func openAIUsage(_ counts: GeminiUsageMetadata) -> JSONValue {
        var usage: [String: JSONValue] = [
            "prompt_tokens": .int(Int64(counts.totalInputTokens)),
            "completion_tokens": .int(Int64(counts.generatedTokens)),
            "total_tokens": .int(Int64(counts.effectiveTotal)),
            "completion_tokens_details": .object([
                "reasoning_tokens": .int(Int64(counts.thoughtsTokenCount))
            ])
        ]
        if counts.cachedContentTokenCount > 0 {
            usage["prompt_tokens_details"] = .object([
                "cached_tokens": .int(Int64(counts.cachedContentTokenCount))
            ])
        }
        return .object(usage)
    }

    private static func normalizeOpenAIToolResult(_ content: JSONValue?) throws -> (JSONValue, [JSONValue]) {
        guard let content, !content.isNull else {
            return (.object(["result": .string("")]), [])
        }
        if content.arrayValue != nil {
            let parts = try openAIContentToGeminiParts(content)
            let joined = parts.compactMap { $0["text"]?.stringValue }.joined(separator: "\n")
            return (normalizeToolResponseOutput(.string(joined)), parts.filter { $0["inlineData"] != nil })
        }
        return (normalizeToolResponseOutput(content), [])
    }

    private enum GeminiObjectContext {
        case request, generation, thinking, content, part, media, tool, declaration, toolConfig, functionCalling, functionResponse

        var aliases: [String: String] {
            switch self {
            case .request:
                return [
                    "system_instruction": "systemInstruction", "safety_settings": "safetySettings",
                    "generation_config": "generationConfig", "tool_config": "toolConfig"
                ]
            case .generation:
                return [
                    "stop_sequences": "stopSequences", "max_output_tokens": "maxOutputTokens",
                    "top_p": "topP", "top_k": "topK", "candidate_count": "candidateCount",
                    "response_mime_type": "responseMimeType", "response_schema": "responseSchema",
                    "response_json_schema": "responseJsonSchema", "response_modalities": "responseModalities",
                    "media_resolution": "mediaResolution", "thinking_config": "thinkingConfig"
                ]
            case .thinking:
                return ["include_thoughts": "includeThoughts", "thinking_level": "thinkingLevel", "thinking_budget": "thinkingBudget"]
            case .part:
                return [
                    "inline_data": "inlineData", "file_data": "fileData", "function_call": "functionCall",
                    "function_response": "functionResponse", "executable_code": "executableCode",
                    "code_execution_result": "codeExecutionResult", "thought_signature": "thoughtSignature",
                    "video_metadata": "videoMetadata", "media_resolution": "mediaResolution",
                    "audio_metadata": "audioMetadata", "document_metadata": "documentMetadata",
                    "spreadsheet_metadata": "spreadsheetMetadata"
                ]
            case .media:
                return ["mime_type": "mimeType", "file_uri": "fileUri"]
            case .tool:
                return [
                    "function_declarations": "functionDeclarations", "google_search": "googleSearch",
                    "code_execution": "codeExecution", "google_maps": "googleMaps", "url_context": "urlContext"
                ]
            case .declaration:
                return ["parameters_json_schema": "parametersJsonSchema"]
            case .toolConfig:
                return ["function_calling_config": "functionCallingConfig"]
            case .functionCalling:
                return ["allowed_function_names": "allowedFunctionNames"]
            case .content, .functionResponse:
                return [:]
            }
        }

        func childContext(for key: String) -> Self? {
            switch (self, key) {
            case (.request, "generationConfig"): return .generation
            case (.request, "contents"), (.request, "systemInstruction"): return .content
            case (.request, "tools"): return .tool
            case (.request, "toolConfig"): return .toolConfig
            case (.generation, "thinkingConfig"): return .thinking
            case (.content, "parts"), (.functionResponse, "parts"): return .part
            case (.part, "inlineData"), (.part, "fileData"): return .media
            case (.part, "functionResponse"): return .functionResponse
            case (.tool, "functionDeclarations"): return .declaration
            case (.toolConfig, "functionCallingConfig"): return .functionCalling
            default: return nil
            }
        }
    }

    private static func normalizeGeminiObjectAliases(
        _ obj: [String: JSONValue], context: GeminiObjectContext
    ) -> [String: JSONValue] {
        let aliases = context.aliases
        var normalized: [String: JSONValue] = [:]
        for (key, value) in obj {
            let canonical = aliases[key] ?? key
            if canonical != key, let preferred = obj[canonical], !preferred.isNull { continue }
            if context == .part, canonical == "thoughtSignature",
               isVertexSignature(value.stringValue) || value.stringValue?.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty != false {
                continue
            }
            if canonical == key, value.isNull, aliases.contains(where: { $0.value == key && obj[$0.key]?.isNull == false }) {
                continue
            }
            guard let child = context.childContext(for: canonical) else {
                normalized[canonical] = value
                continue
            }
            if let fields = value.objectValue {
                normalized[canonical] = .object(normalizeGeminiObjectAliases(fields, context: child))
            } else if let items = value.arrayValue {
                normalized[canonical] = .array(items.map { item in
                    guard let fields = item.objectValue else { return item }
                    return .object(normalizeGeminiObjectAliases(fields, context: child))
                })
            } else {
                normalized[canonical] = value
            }
        }
        return normalized
    }

    private static func mapOpenAIFinishReason(_ reason: String) -> (mapped: String, terminal: Bool) {
        switch reason.trimmingCharacters(in: .whitespacesAndNewlines).uppercased() {
        case "", "FINISH_REASON_UNSPECIFIED":
            return ("", false)
        case "STOP":
            return ("stop", true)
        case "MAX_TOKENS":
            return ("length", true)
        case let reason where MakerSuiteWireDecoder.isSafetyFinishReason(reason):
            return ("content_filter", true)
        default:
            return ("stop", true)
        }
    }

    private static func finishMessageFallback(
        _ content: String, finishReason: String, finishMessage: String, feedback: JSONValue?
    ) -> String {
        guard content.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else { return content }
        let block = feedback?["blockReason"]?.stringValue ?? ""
        let promptBlocked = !block.isEmpty && block.uppercased() != "BLOCK_REASON_UNSPECIFIED"
        let hint = feedback?["blockReasonMessage"]?.stringValue?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        if promptBlocked && !hint.isEmpty { return hint }
        let message = finishMessage.trimmingCharacters(in: .whitespacesAndNewlines)
        if !message.isEmpty { return message }
        guard promptBlocked || MakerSuiteWireDecoder.isSafetyFinishReason(finishReason) else { return "" }
        return "内容被拦截（\(promptBlocked ? block : finishReason)）。"
    }

    private static func normalizeStopSequences(_ val: JSONValue?) -> [String]? {
        guard let val else { return nil }
        if let s = val.stringValue {
            return s.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty ? nil : [s]
        }
        if let arr = val.arrayValue {
            let list = arr.compactMap { $0.stringValue }.filter { !$0.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty }
            return list.isEmpty ? nil : list
        }
        return nil
    }

    static func normalizeToolResponseOutput(_ content: JSONValue?, isError: Bool = false) -> JSONValue {
        var payload = content ?? .null
        if payload.isNull { payload = .string("") }
        if let text = payload.stringValue {
            let trimmed = text.trimmingCharacters(in: .whitespacesAndNewlines)
            if trimmed.isEmpty {
                if !isError { payload = .string("") }
            } else if let parsed = try? JSONValue.parse(trimmed) {
                payload = parsed
            }
        }
        if isError { return .object(["error": payload]) }
        if case .object = payload { return payload }
        return .object(["result": payload])
    }

    static func generateToolCallID() -> String {
        "call_" + UUID().uuidString.replacingOccurrences(of: "-", with: "").prefix(24).lowercased()
    }
}
