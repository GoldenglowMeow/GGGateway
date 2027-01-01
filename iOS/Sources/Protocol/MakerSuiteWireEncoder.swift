import CryptoKit
import Foundation

enum MakerSuiteWireEncoder {
    enum RequestSlot {
        static let model = 0
        static let contents = 1
        static let safety = 2
        static let config = 3
        static let proof = 4
        static let system = 5
        static let tools = 6
        static let requestFlag = 10
        static let previousResponseID = 11
        static let toolConfig = 13
        static let checkpoint = 16
    }

    enum ConfigSlot {
        static let stop = 1
        static let maxTokens = 3
        static let temperature = 4
        static let topP = 5
        static let topK = 6
        static let responseMimeType = 7
        static let responseSchema = 8
        static let presencePenalty = 9
        static let frequencyPenalty = 10
        static let imageOutput = 14
        static let thinking = 16
        static let mediaResolution = 17
        static let continueOutput = 45
    }

    enum PartSlot {
        static let legacyThought = 0
        static let text = 1
        static let inlineData = 2
        static let legacyFunctionCall = 3
        static let legacyFunctionResponse = 4
        static let driveFile = 5
        static let fileData = 6
        static let executableCode = 7
        static let codeResult = 8
        static let functionCall = 10
        static let functionResponse = 11
        static let thought = 12
        static let thoughtSignature = 14
    }

    enum SchemaSlot {
        static let type = 0
        static let format = 1
        static let description = 2
        static let nullable = 3
        static let enumValues = 4
        static let items = 5
        static let properties = 6
        static let required = 7
        static let minProperties = 8
        static let maxProperties = 9
        static let minimum = 10
        static let maximum = 11
        static let minLength = 12
        static let maxLength = 13
        static let pattern = 14
        static let example = 15
        static let oneOf = 16
        static let anyOf = 17
        static let allOf = 18
        static let not = 19
        static let maxItems = 20
        static let minItems = 21
        static let propertyOrdering = 22
    }

    enum EncodeError: LocalizedError {
        case invalidRequest(String)

        var errorDescription: String? {
            switch self {
            case .invalidRequest(let message): return message
            }
        }
    }

    private static let thinkingLevelCodes: [String: Int64] = [
        "LOW": 1, "MEDIUM": 2, "HIGH": 3, "MINIMAL": 4, "XHIGH": 6
    ]
    private static let harmCategories = ["HARASSMENT", "HATE_SPEECH", "SEXUALLY_EXPLICIT", "DANGEROUS_CONTENT"]
    private static let harmThresholds = ["BLOCK_LOW_AND_ABOVE", "BLOCK_MEDIUM_AND_ABOVE", "BLOCK_ONLY_HIGH", "BLOCK_NONE", "OFF"]
    private static let schemaTypes = ["", "STRING", "NUMBER", "INTEGER", "BOOLEAN", "ARRAY", "OBJECT"]

    /// Encodes a Gemini-shaped request into the positional MakerSuite GenerateContent array,
    /// leaving slot 4 (`RequestSlot.proof`) as `.null` for the signer to fill.
    static func encodeRequest(_ geminiBody: JSONValue, upstreamModel: String, capabilities: Set<Int>? = nil) throws -> [JSONValue] {
        guard case .object(let root) = geminiBody else {
            throw EncodeError.invalidRequest("Gemini request body must be a JSON object")
        }
        let trimmed = upstreamModel.trimmingCharacters(in: .whitespacesAndNewlines)
        let qualified = (!trimmed.isEmpty && !trimmed.hasPrefix("models/")) ? "models/\(trimmed)" : trimmed
        let caps = capabilities ?? PlaygroundModelCatalog.fallbackCapabilities(for: trimmed)
        let contents = try (root["contents"]?.arrayValue ?? []).compactMap { try encodeTurn($0, caps: caps) }
        guard !contents.isEmpty else { throw EncodeError.invalidRequest("没有有效的对话内容") }
        let safety = (root["safetySettings"]?.arrayValue ?? []).compactMap(encodeSafety)
        let config = try root["generationConfig"].flatMap { try encodeConfig($0, caps: caps) }
        let system = try root["systemInstruction"].flatMap { try encodeTurn($0, caps: caps, system: true) }
        let tools = try encodeTools(root["tools"]?.arrayValue ?? [], toolConfig: root["toolConfig"])

        // Only a caller can identify which conversation the preceding response belongs to.
        let previous = (root["previousResponseId"] ?? root["previous_response_id"])?.stringValue?.trimmingCharacters(in: .whitespacesAndNewlines)
        var request = positionalArray([
            (RequestSlot.model, .string(qualified)),
            (RequestSlot.contents, .array(contents)),
            (RequestSlot.safety, safety.isEmpty ? nil : .array(safety)),
            (RequestSlot.config, config),
            (RequestSlot.system, system),
            (RequestSlot.tools, tools.isEmpty ? nil : .array(tools)),
            (RequestSlot.previousResponseID, previous.flatMap { $0.isEmpty ? nil : .string($0) }),
            (RequestSlot.toolConfig, encodeToolConfig(tools, root["toolConfig"]))
        ])
        while request.count <= RequestSlot.proof { request.append(.null) }
        return request
    }

    private static func encodeToolConfig(_ tools: [JSONValue], _ config: JSONValue?) -> JSONValue? {
        func has(_ slot: Int) -> Bool { tools.contains { $0[slot]?.isNull == false } }
        let search = has(3)
        let mixed = (has(1) || has(10)) && (search || has(0) || has(7))
        let include = config?["includeServerSideToolInvocations"]?.boolValue
            ?? config?["include_server_side_tool_invocations"]?.boolValue ?? false
        let zone = config?["retrievalConfig"]?["timeZone"]?.stringValue
            ?? config?["retrieval_config"]?["time_zone"]?.stringValue ?? TimeZone.current.identifier
        guard search || mixed || include else { return nil }
        return positional([(0, search ? positional([(2, .string(zone))]) : nil), (2, mixed || include ? .int(1) : nil)])
    }

    /// Computes the SHA-256 content digest bound into WAA request signatures.
    static func contentDigest(for wire: [JSONValue]) -> String {
        guard wire.count > RequestSlot.contents, let turns = wire[RequestSlot.contents].arrayValue else {
            return sha256Hex("")
        }
        var digest = SHA256()
        var first = true
        for turn in turns {
            guard let parts = turn[0]?.arrayValue else { continue }
            for part in parts {
                // Empty parts still contribute a separator. Hash the existing UTF-8
                // storage directly, without joining the entire multi-modal prompt.
                if !first { digest.update(data: [UInt8(32)]) }
                first = false
                var fragment = digestFragment(for: part)
                fragment.withUTF8 { digest.update(bufferPointer: UnsafeRawBufferPointer($0)) }
            }
        }
        return digest.finalize().map { String(format: "%02x", $0) }.joined()
    }

    private static func digestFragment(for part: JSONValue) -> String {
        if let text = part[PartSlot.text]?.stringValue {
            return text
        }
        if case .array(let inline)? = part[PartSlot.inlineData] {
            return inline.count > 1 ? (inline[1].stringValue ?? "") : ""
        }
        if case .array(let file)? = part[PartSlot.driveFile] {
            return file.first?.stringValue ?? ""
        }
        return ""
    }

    static func sha256Hex(_ text: String) -> String {
        SHA256.hash(data: Data(text.utf8)).map { String(format: "%02x", $0) }.joined()
    }

    // MARK: - Positional Builder

    private static func positional(_ entries: [(Int, JSONValue?)]) -> JSONValue {
        .array(positionalArray(entries))
    }

    private static func positionalArray(_ entries: [(Int, JSONValue?)]) -> [JSONValue] {
        let last = entries.compactMap { index, value -> Int? in
            guard let value, !value.isNull else { return nil }
            return index
        }.max() ?? -1
        guard last >= 0 else { return [] }
        var slots = Array(repeating: JSONValue.null, count: last + 1)
        for (index, value) in entries {
            if let value, !value.isNull, index <= last {
                slots[index] = value
            }
        }
        return slots
    }

    // MARK: - Turns & Parts

    private static func speaker(_ role: String) -> String {
        let normalized = role.lowercased()
        return normalized == "assistant" || normalized == "model" ? "model" : "user"
    }

    // Ignore turns emptied by signature filtering, using the same role defaults
    // and part rules as the actual encoder. Encoding still reports any errors.
    static func startsUserTurn(_ content: JSONValue) -> Bool {
        let role = (content["role"]?.stringValue ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        guard speaker(role) == "user", let parts = content["parts"]?.arrayValue,
              !parts.contains(where: { $0["functionResponse"]?.objectValue != nil }) else { return false }
        return parts.contains { (try? encodePart($0)) != nil }
    }

    private static func encodeTurn(_ raw: JSONValue, caps: Set<Int>, system: Bool = false) throws -> JSONValue? {
        guard case .object(let obj) = raw, let rawParts = obj["parts"]?.arrayValue, !rawParts.isEmpty else {
            return nil
        }
        let parts = try rawParts.compactMap { part -> JSONValue? in
            guard let encoded = try encodePart(part) else { return nil }
            let media = part["inlineData"]?.objectValue ?? part["fileData"]?.objectValue
            let thought = part["thought"]?.boolValue == true
            guard media != nil || thought, var slots = encoded.arrayValue else { return encoded }
            func set(_ index: Int, _ value: JSONValue) {
                while slots.count <= index { slots.append(.null) }
                slots[index] = value
            }
            if thought { set(PartSlot.thought, .int(1)) }
            if let media {
                let resolution = part["mediaResolution"]
                if caps.contains(108), let code = encodeMediaResolution(resolution, perPart: true),
                   (code.intValue ?? 0) > 0 { set(19, .array([code])) }
                let video = part["videoMetadata"] ?? media["videoMetadata"] ?? media["video_metadata"]
                if let range = mediaOffsets(video, video: true) {
                    set(15, range)
                } else if caps.contains(110) {
                    if let doc = part["documentMetadata"]?.objectValue {
                        let pages = positionalArray([
                            (0, positive(doc["startPage"] ?? doc["start_page"])),
                            (1, positive(doc["endPage"] ?? doc["end_page"])),
                            (2, layers(doc, ["PAGE_IMAGE", "PAGE_TEXT"]))
                        ])
                        if !pages.isEmpty { set(44, .array(pages)) }
                    } else if let sheet = part["spreadsheetMetadata"]?.objectValue {
                        let cells = (sheet["visibleCells"] ?? sheet["visible_cells"])?.stringValue?.trimmingCharacters(in: .whitespacesAndNewlines)
                        let selection = positionalArray([
                            (0, cells.flatMap { $0.isEmpty ? nil : .string($0) }),
                            (1, positive(sheet["sheetIndex"] ?? sheet["sheet_index"])),
                            (2, layers(sheet, ["DATA", "FORMULAS", "VISUAL"]))
                        ])
                        if !selection.isEmpty { set(45, .array(selection)) }
                    } else if let range = mediaOffsets(part["audioMetadata"], video: false) {
                        set(46, range)
                    }
                }
            }
            return .array(slots)
        }
        guard !parts.isEmpty else { return nil }
        let role = (obj["role"]?.stringValue ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        return .array([.array(parts), .string(system && !role.isEmpty ? role : speaker(role))])
    }

    private static func positive(_ input: JSONValue?) -> JSONValue? {
        guard let n = input?.int64Value, n > 0 else { return nil }
        return .int(n)
    }

    private static func layers(_ metadata: [String: JSONValue], _ names: [String]) -> JSONValue? {
        let codes = (metadata["contentLayers"] ?? metadata["content_layers"])?.arrayValue?.compactMap { raw -> JSONValue? in
            guard let name = raw.stringValue, let index = names.firstIndex(of: name.uppercased()) else { return nil }
            return .int(Int64(index + 1))
        } ?? []
        return codes.isEmpty ? nil : .array(codes)
    }

    private static func mediaOffsets(_ raw: JSONValue?, video: Bool) -> JSONValue? {
        guard let fields = raw?.objectValue else { return nil }
        func time(_ input: JSONValue?, start: Bool) -> JSONValue? {
            let text = input?.stringValue ?? ""
            let seconds = input?.doubleValue ?? Double(text.hasSuffix("s") ? String(text.dropLast()) : text)
            guard let seconds, seconds.isFinite, seconds >= 0, seconds < 1e12, start || seconds > 0 else { return nil }
            if video { return .array([.int(Int64(seconds.rounded()))]) }
            let nanos = Int64(((seconds - floor(seconds)) * 1e9).rounded())
            let fraction = nanos % 1_000_000_000
            return positional([(0, .int(Int64(seconds) + nanos / 1_000_000_000)), (1, fraction > 0 ? .int(fraction) : nil)])
        }
        let fps = fields["fps"]?.doubleValue ?? 0
        let result = positionalArray([
            (0, time(fields["startOffset"] ?? fields["start_offset"], start: true)),
            (1, time(fields["endOffset"] ?? fields["end_offset"], start: false)),
            (2, video && fps > 0 && fps.isFinite ? .double(fps) : nil)
        ])
        return result.isEmpty ? nil : .array(result)
    }

    private static func encodePart(_ raw: JSONValue) throws -> JSONValue? {
        guard case .object(let fields) = raw else { return nil }
        let signature = fields["thoughtSignature"]?.stringValue.flatMap { $0.isEmpty ? nil : JSONValue.string($0) }

        if let inline = fields["inlineData"]?.objectValue {
            return positional([(PartSlot.inlineData, encodeBlob(inline)), (PartSlot.thoughtSignature, signature)])
        }
        if let file = fields["fileData"]?.objectValue {
            let mime = "video/*"
            let uri = (file["fileUri"]?.stringValue ?? file["file_uri"]?.stringValue ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
            return positional([(PartSlot.fileData, .array([.string(mime), .string(uri)])), (PartSlot.thoughtSignature, signature)])
        }
        let serverCall = fields["toolCall"]?.objectValue ?? fields["tool_call"]?.objectValue
        if let event = serverCall ?? fields["toolResponse"]?.objectValue ?? fields["tool_response"]?.objectValue {
            let custom = (event["toolName"] ?? event["tool_name"])?.stringValue
            let type = (event["toolType"] ?? event["tool_type"])?.stringValue
            guard let name = custom ?? type?.lowercased(), !name.isEmpty else { return nil }
            let payload = try encodeStruct(event[serverCall == nil ? "response" : "args"])
            let inner = positional([(1, .string(name)), (2, payload), (3, event["id"])])
            return positional([(serverCall == nil ? 26 : 25, inner), (PartSlot.thoughtSignature, signature)])
        }
        if let call = fields["functionCall"]?.objectValue {
            let name = call["name"]?.stringValue ?? ""
            let id = call["id"]?.stringValue.flatMap { $0.isEmpty ? nil : JSONValue.string($0) }
            let encoded = positional([(0, .string(name)), (1, try encodeStruct(call["args"])), (2, id)])
            return positional([(PartSlot.functionCall, encoded), (PartSlot.thoughtSignature, signature)])
        }
        if let response = fields["functionResponse"]?.objectValue {
            let name = response["name"]?.stringValue ?? ""
            let id = response["id"]?.stringValue.flatMap { $0.isEmpty ? nil : JSONValue.string($0) }
            let mediaParts = (response["parts"]?.arrayValue ?? []).compactMap { entry -> JSONValue? in
                entry["inlineData"]?.objectValue.map { .array([encodeBlob($0)]) }
            }
            let willContinue = (response["willContinue"] ?? response["will_continue"])?.boolValue
            let encoded = positional([
                (0, .string(name)),
                (1, try encodeStruct(response["response"])),
                (2, id),
                (3, willContinue.map { .int($0 ? 1 : 0) }),
                (7, mediaParts.isEmpty ? nil : .array(mediaParts))
            ])
            return positional([(PartSlot.functionResponse, encoded), (PartSlot.thoughtSignature, signature)])
        }
        if let code = fields["executableCode"]?.objectValue {
            let lang: Int64 = (code["language"]?.stringValue ?? "").trimmingCharacters(in: .whitespacesAndNewlines).uppercased() == "PYTHON" ? 1 : 0
            let src = code["code"]?.stringValue ?? ""
            return positional([(PartSlot.executableCode, .array([.int(lang), .string(src)])), (PartSlot.thoughtSignature, signature)])
        }
        if let result = fields["codeExecutionResult"]?.objectValue {
            let outcome: Int64
            switch (result["outcome"]?.stringValue ?? "").trimmingCharacters(in: .whitespacesAndNewlines).uppercased() {
            case "OUTCOME_FAILED": outcome = 2
            case "OUTCOME_DEADLINE_EXCEEDED": outcome = 3
            default: outcome = 1
            }
            let output = result["output"]?.stringValue ?? ""
            return positional([(PartSlot.codeResult, .array([.int(outcome), .string(output)])), (PartSlot.thoughtSignature, signature)])
        }

        let thought = fields["thought"]?.boolValue == true
        let text = fields["text"]?.stringValue
        if text == nil && signature == nil && !thought { return nil }
        return positional([
            (PartSlot.text, .string(text ?? "")),
            (PartSlot.thought, thought ? .int(1) : nil),
            (PartSlot.thoughtSignature, signature)
        ])
    }

    private static func encodeBlob(_ inline: [String: JSONValue]) -> JSONValue {
        let mime = inline["mimeType"]?.stringValue ?? inline["mime_type"]?.stringValue ?? ""
        let data = inline["data"]?.stringValue ?? ""
        return .array([.string(mime), .string(data)])
    }

    private static func encodeStruct(_ value: JSONValue?, depth: Int = 0) throws -> JSONValue {
        guard case .object(let map)? = value else { return .array([.array([])]) }
        let entries = try map.keys.sorted().map { key -> JSONValue in
            .array([.string(key), try encodeScalar(map[key] ?? .null, depth: depth + 1)])
        }
        return .array([.array(entries)])
    }

    private static func encodeScalar(_ value: JSONValue, depth: Int = 0) throws -> JSONValue {
        guard depth < 64 else {
            throw EncodeError.invalidRequest("Tool data is nested too deeply")
        }
        switch value {
        case .null: return .array([.int(0)])
        case .int, .uint, .double: return positional([(1, value)])
        case .string: return positional([(2, value)])
        case .bool: return positional([(3, value)])
        case .object: return positional([(4, try encodeStruct(value, depth: depth))])
        case .array(let items):
            let encoded = try items.map { try encodeScalar($0, depth: depth + 1) }
            return positional([(5, .array([.array(encoded)]))])
        }
    }

    // MARK: - Safety & Generation Config

    private static func encodeSafety(_ raw: JSONValue) -> JSONValue? {
        guard case .object(let obj) = raw,
              let rawCat = obj["category"]?.stringValue?.trimmingCharacters(in: .whitespacesAndNewlines).uppercased(),
              let rawThr = obj["threshold"]?.stringValue?.trimmingCharacters(in: .whitespacesAndNewlines).uppercased() else {
            return nil
        }
        let catKey = rawCat.hasPrefix("HARM_CATEGORY_") ? String(rawCat.dropFirst("HARM_CATEGORY_".count)) : rawCat
        guard let catIndex = harmCategories.firstIndex(of: catKey),
              let thrIndex = harmThresholds.firstIndex(of: rawThr) else {
            return nil
        }
        return positional([(2, .int(Int64(catIndex + 7))), (3, .int(Int64(thrIndex + 1)))])
    }

    private static func encodeConfig(_ raw: JSONValue, caps: Set<Int>) throws -> JSONValue? {
        guard case .object(let config) = raw, !config.isEmpty else { return nil }
        let stops = (config["stopSequences"]?.arrayValue ?? []).compactMap { $0.stringValue.flatMap { $0.isEmpty ? nil : JSONValue.string($0) } }
        let schemaObj = config["responseMimeType"]?.stringValue == "application/json"
            ? (config["responseSchema"]?.objectValue ?? config["responseJsonSchema"]?.objectValue) : nil
        let modalities = Set((config["responseModalities"]?.arrayValue ?? []).compactMap {
            $0.stringValue?.trimmingCharacters(in: .whitespacesAndNewlines).uppercased()
        })
        let imageOutput: JSONValue? = modalities.contains("IMAGE")
            ? positional([(0, .int(2)), (1, modalities.contains("TEXT") ? .int(1) : nil)])
            : nil
        let encoded = positionalArray([
            (ConfigSlot.stop, stops.isEmpty ? nil : .array(stops)),
            (ConfigSlot.maxTokens, config["maxOutputTokens"].flatMap(numeric)),
            (ConfigSlot.temperature, config["temperature"].flatMap(numeric)),
            (ConfigSlot.topP, config["topP"].flatMap(numeric)),
            (ConfigSlot.topK, config["topK"]?.intValue == 0 ? nil : config["topK"].flatMap(numeric)),
            (ConfigSlot.responseMimeType, config["responseMimeType"]?.stringValue.flatMap { $0.isEmpty ? nil : .string($0) }),
            (ConfigSlot.responseSchema, try schemaObj.flatMap { $0.isEmpty ? nil : try encodeSchema($0) }),
            (ConfigSlot.presencePenalty, config["presencePenalty"].flatMap(numeric)),
            (ConfigSlot.frequencyPenalty, config["frequencyPenalty"].flatMap(numeric)),
            // The web client sets config field 14 for capability 18 on non-audio requests.
            (13, caps.contains(18) && !modalities.contains("AUDIO") ? .int(1) : nil),
            (ConfigSlot.imageOutput, imageOutput),
            (ConfigSlot.thinking, encodeThinking(config)),
            (ConfigSlot.mediaResolution, encodeMediaResolution(config["mediaResolution"]))
        ])
        return encoded.isEmpty ? nil : .array(encoded)
    }

    private static func encodeMediaResolution(_ value: JSONValue?, perPart: Bool = false) -> JSONValue? {
        guard let value = value?["level"] ?? value else { return nil }
        if let code = value.protoIntValue {
            return (0...3).contains(code) || (perPart && code == 4) ? .int(Int64(code)) : nil
        }
        switch value.stringValue?.trimmingCharacters(in: .whitespacesAndNewlines).uppercased() {
        case "UNSPECIFIED", "MEDIA_RESOLUTION_UNSPECIFIED": return .int(0)
        case "LOW", "MEDIA_RESOLUTION_LOW": return .int(1)
        case "MEDIUM", "MEDIA_RESOLUTION_MEDIUM": return .int(2)
        case "HIGH", "MEDIA_RESOLUTION_HIGH": return .int(3)
        case "ULTRA_HIGH", "MEDIA_RESOLUTION_ULTRA_HIGH": return perPart ? .int(4) : nil
        default: return nil
        }
    }

    private static func encodeThinking(_ config: [String: JSONValue]) -> JSONValue? {
        guard let thinking = config["thinkingConfig"]?.objectValue ?? config["thinking_config"]?.objectValue else {
            return nil
        }
        let include = thinking["includeThoughts"]?.boolValue ?? thinking["include_thoughts"]?.boolValue
        let levelText = (thinking["thinkingLevel"]?.stringValue ?? thinking["thinking_level"]?.stringValue ?? "")
            .trimmingCharacters(in: .whitespacesAndNewlines)
            .uppercased()
        let level = thinkingLevelCodes[levelText]
        let budget = (thinking["thinkingBudget"]?.protoIntValue ?? thinking["thinking_budget"]?.protoIntValue).map(Int64.init)
        let mode: JSONValue? = include.map { flag in
            .int((flag && (level != nil || budget != 0)) ? 1 : 0)
        }
        let slots = positionalArray([
            (0, mode),
            (1, (level == nil && (budget ?? -2) >= -1) ? budget.map(JSONValue.int) : nil),
            (3, level.map(JSONValue.int))
        ])
        return slots.isEmpty ? nil : .array(slots)
    }

    // MARK: - Tools & Schema

    private static func encodeTools(_ rawTools: [JSONValue], toolConfig: JSONValue?) throws -> [JSONValue] {
        var encoded: [JSONValue] = []
        var functions: [JSONValue] = []
        let empty = JSONValue.array([])
        let callConfig = toolConfig?["functionCallingConfig"]?.objectValue ?? toolConfig?["function_calling_config"]?.objectValue
        let mode = (callConfig?["mode"]?.stringValue ?? "").trimmingCharacters(in: .whitespacesAndNewlines).uppercased()
        let allowedList = callConfig?["allowedFunctionNames"]?.arrayValue ?? callConfig?["allowed_function_names"]?.arrayValue ?? []
        let allowed = Set(allowedList.compactMap { $0.stringValue?.trimmingCharacters(in: .whitespacesAndNewlines) })

        var hasSearch = false
        for item in rawTools {
            guard case .object(let entry) = item else { continue }
            if entry["codeExecution"]?.isNull == false { encoded.append(positional([(0, empty)])) }
            if !hasSearch, entry["googleSearch"]?.isNull == false {
                encoded.append(positional([(3, positional([(1, .array([empty]))]))]))
                hasSearch = true
            }
            if entry["googleMaps"]?.isNull == false { encoded.append(positional([(10, empty)])) }
            if entry["urlContext"]?.isNull == false { encoded.append(positional([(7, empty)])) }
            guard mode != "NONE" else { continue }
            let declarations = entry["functionDeclarations"]?.arrayValue ?? entry["function_declarations"]?.arrayValue ?? []
            for decl in declarations {
                guard case .object(let fields) = decl,
                      let name = fields["name"]?.stringValue?.trimmingCharacters(in: .whitespacesAndNewlines),
                      !name.isEmpty, allowed.isEmpty || allowed.contains(name) else { continue }
                let params = GeminiToolSchemaCleaner.parameters(fields)?.objectValue
                functions.append(positional([
                    (0, .string(name)),
                    (1, fields["description"]?.stringValue.flatMap { $0.isEmpty ? nil : .string($0) }),
                    (2, try params.map { try encodeSchema($0, tool: true, root: true) })
                ]))
            }
        }

        if !functions.isEmpty { encoded.append(positional([(1, .array(functions))])) }
        return encoded
    }

    private static func encodeSchema(_ schema: [String: JSONValue], tool: Bool = false, root: Bool = false) throws -> JSONValue {
        var typeCode = try resolveSchemaType(schema)
        let enums = (schema["enum"]?.arrayValue ?? []).map { value -> JSONValue in
            if tool, case .double = value, let whole = value.int64Value { return .string(String(whole)) }
            return .string(value.stringifiedScalar)
        }
        let items: JSONValue?
        if let itemSchema = schema["items"]?.objectValue {
            items = try encodeSchema(itemSchema, tool: tool)
        } else if typeCode == 5 {
            items = .array([.int(tool ? 1 : 0)])
        } else {
            items = nil
        }

        let requestedOrder = schema["propertyOrdering"]?.arrayValue ?? schema["property_ordering"]?.arrayValue ?? []
        var order: [JSONValue] = []
        let properties: [JSONValue]
        if let props = schema["properties"]?.objectValue, !props.isEmpty {
            var seen = Set<String>()
            var names: [String] = []
            for key in requestedOrder.compactMap(\.stringValue) where props[key]?.objectValue != nil && seen.insert(key).inserted {
                names.append(key)
                order.append(.string(key))
            }
            names.append(contentsOf: props.keys.filter { !seen.contains($0) }.sorted())
            properties = try names.compactMap { name -> JSONValue? in
                guard let propSchema = props[name]?.objectValue else { return nil }
                return .array([.string(name), try encodeSchema(propSchema, tool: tool)])
            }
        } else {
            properties = []
        }

        let required = (schema["required"]?.arrayValue ?? []).map { JSONValue.string($0.stringifiedScalar) }
        func branches(_ key: String) throws -> JSONValue? {
            let encoded = try (schema[key]?.arrayValue ?? []).compactMap { option -> JSONValue? in
                guard let obj = option.objectValue else { return nil }
                return try encodeSchema(obj, tool: tool)
            }
            if typeCode == 0, let inferred = encoded.first?[0]?.intValue { typeCode = inferred }
            return encoded.isEmpty ? nil : .array(encoded)
        }
        let one = try branches("oneOf")
        let any = try branches("anyOf")
        let all = try branches("allOf")
        if tool && typeCode == 0 { typeCode = root ? 6 : 1 }
        let negated = try schema["not"]?.objectValue.map { try encodeSchema($0, tool: tool) }
        let example = try schema["example"].flatMap { $0.isNull ? nil : try encodeScalar($0) }

        return positional([
            (SchemaSlot.type, .int(Int64(typeCode))),
            (SchemaSlot.format, schema["format"]?.stringValue.flatMap { $0.isEmpty ? nil : .string($0) }),
            (SchemaSlot.description, schema["description"]?.stringValue.flatMap { $0.isEmpty ? nil : .string($0) }),
            (SchemaSlot.nullable, schema["nullable"]?.boolValue.map(JSONValue.bool)),
            (SchemaSlot.enumValues, enums.isEmpty ? nil : .array(enums)),
            (SchemaSlot.items, items),
            (SchemaSlot.properties, properties.isEmpty ? nil : .array(properties)),
            (SchemaSlot.required, required.isEmpty ? nil : .array(required)),
            (SchemaSlot.minProperties, schema["minProperties"].flatMap(numeric)),
            (SchemaSlot.maxProperties, schema["maxProperties"].flatMap(numeric)),
            (SchemaSlot.minimum, schema["minimum"].flatMap(numeric)),
            (SchemaSlot.maximum, schema["maximum"].flatMap(numeric)),
            (SchemaSlot.minLength, schema["minLength"].flatMap(numeric)),
            (SchemaSlot.maxLength, schema["maxLength"].flatMap(numeric)),
            (SchemaSlot.pattern, schema["pattern"]?.stringValue.flatMap { $0.isEmpty ? nil : .string($0) }),
            (SchemaSlot.example, example),
            (SchemaSlot.oneOf, one),
            (SchemaSlot.anyOf, any),
            (SchemaSlot.allOf, all),
            (SchemaSlot.not, negated),
            (SchemaSlot.maxItems, schema["maxItems"].flatMap(numeric)),
            (SchemaSlot.minItems, schema["minItems"].flatMap(numeric)),
            (SchemaSlot.propertyOrdering, order.isEmpty ? nil : .array(order))
        ])
    }

    private static func resolveSchemaType(_ schema: [String: JSONValue]) throws -> Int {
        if let type = schema["type"] {
            let names = (type.arrayValue ?? [type]).compactMap { $0.stringValue?.trimmingCharacters(in: .whitespacesAndNewlines).uppercased() }
            if let code = names.compactMap({ schemaTypes.firstIndex(of: $0) }).first(where: { $0 > 0 }) { return code }
            if names.contains("NULL") {
                throw EncodeError.invalidRequest("Schema 不支持单独的 NULL 类型，请指定具体类型并设置 nullable。")
            }
        }
        if schema["properties"]?.objectValue != nil { return 6 }
        if schema["items"]?.objectValue != nil { return 5 }
        if let enums = schema["enum"]?.arrayValue, !enums.isEmpty {
            if enums.allSatisfy({ $0.boolValue != nil }) { return 4 }
            if enums.allSatisfy({ $0.int64Value != nil }) { return 3 }
            if enums.allSatisfy({ $0.doubleValue != nil }) { return 2 }
            return 1
        }
        return 0
    }

    private static func numeric(_ value: JSONValue) -> JSONValue? {
        switch value {
        case .int, .uint, .double: return value
        default: return nil
        }
    }
}
