import Foundation

private extension JSONValue {
    var emptyText: Bool {
        stringValue == "" || self["text"]?.stringValue == ""
    }

    // SDKs can leave an unused spelling set to JSON null.
    func firstPresent(_ keys: String...) -> JSONValue? {
        for key in keys {
            if let value = self[key], !value.isNull { return value }
        }
        return nil
    }
}

/// Responses items and Interactions steps both carry the entire conversation.
/// Build native turns directly so tool IDs, signatures and media survive replay.
struct StatelessRequest {
    private typealias Invalid = APIConverters.ConversionError
    let kind: APIProtocolKind
    let body: JSONValue
    let model: String
    let stream: Bool
    private let settings: JSONValue
    let streamFunctionCallArguments: Bool

    init(_ body: JSONValue, kind: APIProtocolKind, apiRevision: String? = nil) throws {
        if kind == .interactions && apiRevision?.trimmingCharacters(in: .whitespacesAndNewlines) == "2026-05-07" {
            throw Invalid.invalidPayload("Api-Revision 2026-05-07 已停用，请升级 SDK 并使用 steps 格式。")
        }
        guard body.objectValue != nil else { throw Invalid.invalidPayload("Request body must be a JSON object") }
        for key in ["store", "background"] where body[key]?.isNull == false && body[key] != .bool(false) {
            throw Invalid.invalidPayload("Stateless requests require \(key)=false. Send the full history in input.")
        }
        for key in ["previous_response_id", "previous_interaction_id", "conversation", "continuation_token",
                    "previousResponseId", "previousInteractionId", "continuationToken", "agent", "agent_config", "agentConfig",
                    "environment", "prompt"] where body[key]?.isNull == false {
            throw Invalid.invalidPayload("\(key) is unsupported. Send a model and the full history in input.")
        }
        if body["stream"]?.isNull == false && body["stream"]?.boolValue == nil {
            throw Invalid.invalidPayload("stream must be a boolean")
        }
        if let input = body["input"] {
            for entry in input.arrayValue ?? [input] where entry["type"] == .string("item_reference")
                || (entry["id"] != nil && entry.objectValue?.count == 1) {
                throw Invalid.invalidPayload("item_reference requires stored history. Send the full item in input.")
            }
        }
        var name = body["model"]?.stringValue?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        if name.hasPrefix("models/") { name.removeFirst("models/".count) }
        guard !name.isEmpty else { throw Invalid.invalidPayload("model is required") }
        self.model = name
        self.kind = kind
        self.body = body
        self.stream = body["stream"]?.boolValue == true
        let settings = kind == .interactions ? body.firstPresent("generation_config", "generationConfig") ?? .object([:]) : body
        self.settings = settings
        self.streamFunctionCallArguments = self.stream && kind == .interactions
            && settings.firstPresent("stream_function_call_arguments", "streamFunctionCallArguments")?.boolValue == true
    }

    func geminiRequest(spec: PlaygroundModelSpec, cache: ThoughtSignatureCache = .shared,
                       onRecovered: ((Int, Int) -> Void)? = nil) throws -> JSONValue {
        var history = History()
        if let instruction = body.firstPresent("instructions", "system_instruction", "systemInstruction") {
            try history.system(instruction)
        }
        guard let input = body["input"], !input.isNull else { throw Invalid.invalidPayload("input is required") }
        for entry in input.arrayValue ?? [input] { try history.read(entry) }
        history.flushSignature()
        if history.recovery.repaired + history.recovery.discarded > 0 {
            onRecovered?(history.recovery.repaired, history.recovery.discarded)
        }
        guard !history.turns.isEmpty else { throw Invalid.invalidPayload("input must contain a message or step") }
        var root: [String: JSONValue] = ["contents": .array(history.turns.map(\.json))]
        if !history.instructions.isEmpty {
            let text = history.instructions.joined(separator: "\n\n")
            root["systemInstruction"] = .object(["parts": .array([.object(["text": .string(text)])])])
        }
        if settings.objectValue == nil {
            throw Invalid.invalidPayload("generation_config must be an object")
        }
        let choice = settings.firstPresent("tool_choice", "toolChoice") ?? body.firstPresent("tool_choice", "toolChoice")
        root["generationConfig"] = try generationConfig(settings, spec: spec)
        try configureTools(choice, search: spec.googleSearch, root: &root)
        return try APIConverters.prepareNativeGeminiRequest(.object(root), spec: spec, cache: cache, applySearchSuffix: false)
    }

    private func generationConfig(_ settings: JSONValue, spec: PlaygroundModelSpec) throws -> JSONValue {
        func option(_ incoming: String, _ native: String) -> JSONValue? {
            settings.firstPresent(incoming, native) ?? body.firstPresent(incoming, native)
        }
        var config: [String: JSONValue] = ["candidateCount": .int(1)]
        for (incoming, native) in [("temperature", "temperature"), ("top_p", "topP"), ("top_k", "topK"),
                                   ("max_output_tokens", "maxOutputTokens"),
                                   ("response_modalities", "responseModalities"), ("response_mime_type", "responseMimeType"),
                                   ("media_resolution", "mediaResolution"), ("response_schema", "responseSchema")] {
            config[native] = option(incoming, native)
        }
        let stops = settings.firstPresent("stop_sequences", "stopSequences", "stop")
            ?? body.firstPresent("stop_sequences", "stopSequences", "stop")
        if let stops { config["stopSequences"] = stops.stringValue == nil ? stops : .array([stops]) }

        let nested = option("thinking_config", "thinkingConfig")
        let extra = settings.firstPresent("extra_body") ?? body["extra_body"]
        let google = extra?["google"]?.firstPresent("thinking_config", "thinkingConfig")
        let reasoning = settings.firstPresent("reasoning") ?? body["reasoning"]
        var thinking: [String: JSONValue] = [:]
        if settings["thinking"]?.objectValue != nil || extra?["thinking"]?.objectValue != nil {
            // Preserve explicit Chat-style controls accepted by older clients.
            let controls = (settings.objectValue ?? [:]).merging(nested?.objectValue ?? [:]) { outer, _ in outer }
            thinking = try APIConverters.openAIThinkingConfig(obj: controls, spec: spec) ?? [:]
        } else {
            // Let the common native converter resolve level, budget and suffix together.
            for (incoming, native) in [("thinking_level", "thinkingLevel"), ("thinking_budget", "thinkingBudget"),
                                       ("include_thoughts", "includeThoughts")] {
                thinking[native] = option(incoming, native) ?? nested?.firstPresent(incoming, native)
                    ?? google?.firstPresent(incoming, native) ?? extra?.firstPresent(incoming, native)
            }
            if thinking["thinkingLevel"] == nil {
                let effort = settings.firstPresent("reasoning_effort") ?? body.firstPresent("reasoning_effort")
                thinking["thinkingLevel"] = reasoning?.firstPresent("effort") ?? effort
                    ?? extra?["reasoning_effort"] ?? extra?["reasoning"]?["effort"]
            }
        }
        let summaries = option("thinking_summaries", "thinkingSummaries") ?? reasoning?["summary"]
        if let summary = summaries?.stringValue?.trimmingCharacters(in: .whitespacesAndNewlines), !summary.isEmpty {
            thinking["includeThoughts"] = .bool(summary.lowercased() != "none")
        }
        if !thinking.isEmpty { config["thinkingConfig"] = .object(thinking) }
        let nestedFormat = kind == .interactions ? settings.firstPresent("response_format", "responseFormat") : nil
        let format = nestedFormat ?? body["text"]?["format"] ?? body.firstPresent("response_format", "responseFormat")
        var wantsJSON = config["responseSchema"] != nil
        if let format, !format.isNull {
            var modalities: [JSONValue] = []
            for item in format.arrayValue ?? [format] {
                let schema = item["schema"] ?? item["json_schema"]?["schema"]
                var type = item["type"]?.stringValue ?? item.stringValue ?? ""
                if kind == .interactions {
                    type = type.lowercased()
                    if type.isEmpty && item.objectValue != nil {
                        type = schema?.objectValue == nil ? "object" : "text"
                    }
                }
                switch type {
                case "text", "json_schema", "json_object", "json":
                    modalities.append(.string("TEXT"))
                    if kind == .responses, type == "json_schema", schema?.objectValue == nil {
                        throw Invalid.invalidPayload("text.format.json_schema requires schema")
                    }
                    if let schema, !schema.isNull { config["responseSchema"] = schema }
                    let json = type != "text" || schema?.isNull == false
                    if kind == .responses && json {
                        config["responseMimeType"] = .string("application/json")
                    } else if let mime = item["mime_type"] ?? item["mimeType"], !mime.isNull {
                        config["responseMimeType"] = mime
                    }
                    wantsJSON = wantsJSON || json
                case "image", "audio", "video":
                    modalities.append(.string(type.uppercased()))
                case "object", "array", "string", "number", "integer", "boolean":
                    wantsJSON = true
                    config["responseSchema"] = item
                default: throw Invalid.invalidPayload("Unsupported response format: \(type)")
                }
            }
            if kind == .interactions && !modalities.isEmpty { config["responseModalities"] = .array(modalities) }
        }
        if wantsJSON && config["responseMimeType"]?.stringValue?.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty != false {
            config["responseMimeType"] = .string("application/json")
        }
        return .object(config)
    }

    private static func toolKey(_ tool: JSONValue, selector: Bool) throws -> String {
        let type = tool["type"]?.stringValue ?? ""
        switch selector ? type.trimmingCharacters(in: .whitespacesAndNewlines).lowercased() : type {
        case "web_search", "web_search_preview", "google_search": return "googleSearch"
        case "code_execution": return "codeExecution"
        case "google_maps": return "googleMaps"
        case "url_context": return "urlContext"
        case "image_generation": return "image_generation"
        case "function", "":
            if tool["type"] != .string("function") && !selector { throw Invalid.invalidPayload("Unsupported tool type") }
            let name = tool["function"]?["name"] ?? tool["name"] ?? tool
            return "fn:" + (try requiredString(name, field: "function.name"))
        default: throw Invalid.invalidPayload("Unsupported tool type")
        }
    }

    private func configureTools(_ choice: JSONValue?, search: Bool, root: inout [String: JSONValue]) throws {
        var order: [String] = []
        var active: [String: (position: Int, tool: JSONValue)] = [:]
        func update(_ list: JSONValue?, remove: Bool = false) throws {
            guard let list, !list.isNull else { return }
            guard let tools = list.arrayValue else { throw Invalid.invalidPayload("tools must be an array") }
            for tool in tools {
                let key = try Self.toolKey(tool, selector: remove)
                if remove {
                    active[key] = nil
                } else {
                    let position = active[key]?.position ?? order.count
                    if position == order.count { order.append(key) }
                    active[key] = (position, tool)
                }
            }
        }
        if search || body["web_search_options"]?.objectValue != nil {
            order.append("googleSearch")
            active["googleSearch"] = (0, .object([:]))
        }
        try update(body["tools"])
        if kind == .interactions, let input = body["input"] {
            for step in input.arrayValue ?? [input] where step["type"] == .string("system_input") {
                try update(step["removed_tools"], remove: true)
                try update(step["added_tools"])
            }
        }

        let selection = try ToolChoice(choice)
        var functions: [JSONValue] = []
        var tools: [JSONValue] = []
        for (index, key) in order.enumerated() where selection.permits(key) {
            guard let entry = active[key], entry.position == index else { continue }
            let tool = entry.tool
            if key.hasPrefix("fn:") {
                let fields = tool.firstPresent("function") ?? tool
                var declaration: [String: JSONValue] = ["name": .string(String(key.dropFirst(3)))]
                declaration["description"] = fields["description"]
                declaration["parameters"] = GeminiToolSchemaCleaner.parameters(fields.objectValue ?? [:])
                functions.append(.object(declaration))
            } else if key == "image_generation" {
                root["generationConfig"]?["responseModalities"] = .array([.string("TEXT"), .string("IMAGE")])
            } else {
                tools.append(.object([key: .object([:])]))
            }
        }
        if !functions.isEmpty { tools.append(.object(["functionDeclarations": .array(functions)])) }
        if !tools.isEmpty { root["tools"] = .array(tools) }
        root["toolConfig"] = selection.config(functions)
    }

    // Built-ins and user functions have distinct names even when a client
    // calls its function "google_search". An empty list permits no tools.
    struct ToolChoice {
        private var mode = ""
        private var allowed: Set<String>?

        init(_ choice: JSONValue?) throws {
            guard let choice, !choice.isNull else { return }
            let options = choice["allowed_tools"] ?? choice
            let type = choice["type"]?.stringValue?.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
            switch type {
            case "auto": mode = "AUTO"
            case "none": mode = "NONE"
            case "required": mode = "ANY"
            case nil where choice["function"] == nil, "allowed_tools":
                if type == "allowed_tools" || choice["allowed_tools"] != nil || options["tools"] != nil {
                    guard let list = options["tools"]?.arrayValue else {
                        throw Invalid.invalidPayload("allowed_tools.tools must be an array")
                    }
                    allowed = Set(try list.map { try StatelessRequest.toolKey($0, selector: true) })
                }
                let requested = options["mode"]?.stringValue ?? options.stringValue ?? (allowed == nil ? "" : "auto")
                mode = requested.trimmingCharacters(in: .whitespacesAndNewlines).uppercased()
                if mode == "REQUIRED" { mode = "ANY" }
                guard ["AUTO", "ANY", "NONE", "VALIDATED"].contains(mode) else {
                    throw Invalid.invalidPayload("Unsupported tool_choice")
                }
            default:
                mode = "ANY"
                allowed = [try StatelessRequest.toolKey(choice, selector: true)]
            }
        }

        func permits(_ key: String) -> Bool {
            mode != "NONE" && allowed?.contains(key) != false
        }

        func config(_ functions: [JSONValue]) -> JSONValue? {
            guard !mode.isEmpty else { return nil }
            var calling: [String: JSONValue] = ["mode": .string(mode)]
            if allowed != nil && !functions.isEmpty { calling["allowedFunctionNames"] = .array(functions.compactMap { $0["name"] }) }
            return .object(["functionCallingConfig": .object(calling)])
        }
    }

    private static func requiredString(_ value: JSONValue?, field: String) throws -> String {
        guard let text = value?.stringValue?.trimmingCharacters(in: .whitespacesAndNewlines), !text.isEmpty else {
            throw Invalid.invalidPayload("\(field) is required")
        }
        return text
    }

    private struct Turn {
        let role: String
        var parts: [JSONValue]
        var json: JSONValue { .object(["role": .string(role), "parts": .array(parts)]) }
    }

    private struct History {
        var instructions: [String] = []
        var turns: [Turn] = []
        private var calls: [String: String] = [:]
        private var pendingSignature: JSONValue?
        private(set) var recovery = ToolArgumentRecovery()

        mutating func system(_ content: JSONValue) throws {
            for part in content.arrayValue ?? [content] {
                guard let text = part.stringValue ?? part["text"]?.stringValue else {
                    throw Invalid.invalidPayload("System instructions must contain text")
                }
                if !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty { instructions.append(text) }
            }
        }

        mutating func read(_ entry: JSONValue) throws {
            let type = entry["type"]?.stringValue ?? ""
            switch type {
            case "item_reference":
                throw Invalid.invalidPayload("item_reference requires stored history. Send the full item in input.")
            case "function_call":
                try call(entry)
            case "function_result", "function_call_output":
                try result(entry)
            case "thought", "reasoning":
                flushSignature()
                var marker = JSONValue.object([:])
                Self.attachSignature(entry, to: &marker)
                var summary: [JSONValue] = []
                for key in ["summary", "content", "text"] {
                    guard let value = entry[key], !value.isNull else { continue }
                    summary = (value.arrayValue ?? [value]).filter { !$0.emptyText }
                    if !summary.isEmpty { break }
                }
                if !summary.isEmpty {
                    var parts = try summary.map { try Self.content($0) }
                    for index in parts.indices { parts[index]["thought"] = .bool(true) }
                    append(parts, role: "model")
                } else if entry["encrypted_content"]?.isNull == false {
                    throw Invalid.invalidPayload("Include a readable reasoning summary instead of encrypted_content")
                } else if entry["id"]?.isNull == false && entry["summary"]?.arrayValue == nil && marker["thoughtSignature"] == nil {
                    throw Invalid.invalidPayload("Include the full thought or reasoning item in input")
                }
                pendingSignature = marker["thoughtSignature"]
            case "google_search_call", "google_search_result", "web_search_call",
                 "google_maps_call", "google_maps_result", "url_context_call", "url_context_result":
                try search(entry, type: type)
            case "code_execution_call", "code_execution_result":
                var part: JSONValue
                if type == "code_execution_call" {
                    guard let args = entry["arguments"], args.objectValue != nil else { throw Invalid.invalidPayload("Missing code execution arguments") }
                    part = .object(["executableCode": args])
                } else {
                    guard let result = entry.firstPresent("result") else { throw Invalid.invalidPayload("Missing code execution result") }
                    let outcome = entry["is_error"]?.boolValue == true ? "OUTCOME_FAILED" : "OUTCOME_OK"
                    part = .object(["codeExecutionResult": .object([
                        "outcome": .string(outcome), "output": .string(result.stringValue ?? result.encodedString())
                    ])])
                }
                Self.attachSignature(entry, to: &part)
                append([part], role: "model")
            case "user_input", "model_output", "system_input", "message", "":
                if entry.stringValue != nil || entry["text"] != nil && entry["role"] == nil {
                    if entry.emptyText { return }
                    append([try Self.content(entry)], role: "user")
                    return
                }
                let role: String
                switch type {
                case "user_input": role = "user"
                case "model_output": role = "model"
                case "system_input":
                    if (entry["added_tools"]?.isNull == false || entry["removed_tools"]?.isNull == false)
                        && (entry["content"]?.isNull != false || entry["content"]?.arrayValue?.isEmpty == true) { return }
                    role = "system"
                default: role = entry["role"]?.stringValue ?? ""
                }
                guard let value = entry["content"], !value.isNull, role == "tool" || value.arrayValue?.isEmpty != true else {
                    throw Invalid.invalidPayload("Missing input content for \(role)")
                }
                switch role {
                case "system", "developer": try system(value)
                case "tool": try result(entry)
                case "user", "assistant", "model":
                    let parts = value.arrayValue ?? [value]
                    if entry["id"]?.isNull == false && parts.allSatisfy(\.emptyText) {
                        throw Invalid.invalidPayload("Include the full message in input")
                    }
                    for part in parts {
                        switch part["type"]?.stringValue {
                        case "function_call", "function_result", "function_call_output", "thought", "reasoning": try read(part)
                        default:
                            if part.emptyText { continue }
                            var content = try Self.content(part)
                            if role != "user" { Self.attachSignature(part, to: &content) }
                            append([content], role: role == "user" ? "user" : "model")
                        }
                    }
                default: throw Invalid.invalidPayload("Unsupported input role: \(role)")
                }
            default:
                var part = try Self.content(entry)
                Self.attachSignature(entry, to: &part)
                append([part], role: ["output_text", "image_generation_call", "refusal"].contains(type) ? "model" : "user")
            }
        }

        mutating func flushSignature() {
            guard let signature = pendingSignature else { return }
            pendingSignature = nil
            if let turn = turns.indices.last, turns[turn].role == "model",
               let last = turns[turn].parts.indices.last, turns[turn].parts[last]["text"] != nil,
               turns[turn].parts[last]["thought"] != .bool(true), turns[turn].parts[last]["thoughtSignature"] == nil {
                turns[turn].parts[last]["thoughtSignature"] = signature
                return
            }
            append([.object(["thoughtSignature": signature])], role: "model")
        }

        private mutating func append(_ incoming: [JSONValue], role: String) {
            var parts = incoming
            guard !parts.isEmpty else { return }
            // A standalone thought signature belongs to the next model part,
            // including calls and images. Never move it across a user turn.
            if let signature = pendingSignature, role == "model",
               parts[0]["thoughtSignature"] == nil || parts[0]["thoughtSignature"] == signature {
                parts[0]["thoughtSignature"] = signature
                pendingSignature = nil
            }
            flushSignature()
            // A new user prompt after tool results must start a fresh turn.
            if turns.last?.role == role,
               (turns.last?.parts.first?["functionResponse"] != nil) == (parts.first?["functionResponse"] != nil) {
                turns[turns.count - 1].parts.append(contentsOf: parts)
            } else {
                turns.append(Turn(role: role, parts: parts))
            }
        }

        private static func attachSignature(_ entry: JSONValue, to part: inout JSONValue) {
            let google = entry.firstPresent("extra_content", "extraContent")?["google"]
            let raw = entry.firstPresent("signature", "thought_signature", "thoughtSignature")
                ?? google?.firstPresent("thought_signature", "thoughtSignature")
            if let sig = raw?.stringValue?.trimmingCharacters(in: .whitespacesAndNewlines),
               !sig.isEmpty, !APIConverters.isVertexSignature(sig) {
                part["thoughtSignature"] = .string(sig)
            }
        }

        private mutating func call(_ item: JSONValue) throws {
            let id = try StatelessRequest.requiredString(item.firstPresent("call_id", "id"), field: "function call ID")
            let name = try StatelessRequest.requiredString(item["name"], field: "function_call.name")
            guard calls[id] == nil else { throw Invalid.invalidPayload("Duplicate function call ID") }
            let args = recovery.parse(item.firstPresent("arguments", "args"))
            calls[id] = name
            var part = JSONValue.object(["functionCall": .object(["name": .string(name), "id": .string(id), "args": args])])
            Self.attachSignature(item, to: &part)
            append([part], role: "model")
        }

        private mutating func result(_ item: JSONValue) throws {
            let id = try StatelessRequest.requiredString(item.firstPresent("call_id", "tool_call_id"), field: "call_id")
            let given = item["name"]?.stringValue?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
            guard let name = calls.removeValue(forKey: id), given.isEmpty || given == name else {
                throw Invalid.invalidPayload("A tool result requires its matching function_call in input")
            }
            guard let value = item.firstPresent("output", "result", "content") else {
                throw Invalid.invalidPayload("A tool result requires output or result")
            }
            var fields: [String: JSONValue] = ["name": .string(name), "id": .string(id)]
            let payload: JSONValue
            if let list = value.arrayValue {
                let parts = try list.map { try Self.content($0) }
                let media = parts.filter { $0["inlineData"] != nil || $0["fileData"] != nil }
                if !media.isEmpty { fields["parts"] = .array(media) }
                payload = .string(parts.compactMap { $0["text"]?.stringValue }.joined(separator: "\n"))
            } else { payload = value }
            fields["response"] = APIConverters.normalizeToolResponseOutput(payload, isError: item["is_error"]?.boolValue == true)
            append([.object(["functionResponse": .object(fields)])], role: "user")
        }

        private mutating func search(_ item: JSONValue, type: String) throws {
            let isResult = type.hasSuffix("_result")
            let tool = type == "web_search_call" ? "GOOGLE_SEARCH" : String(type.dropLast(isResult ? 7 : 5)).uppercased()
            let id = try StatelessRequest.requiredString(isResult ? item["call_id"] : item["id"], field: "search call ID")
            var fields: [String: JSONValue] = ["toolType": .string(tool), "id": .string(id)]
            if isResult {
                guard let result = item.firstPresent("result") else { throw Invalid.invalidPayload("search result is required") }
                var payload: [String: JSONValue] = ["result": result]
                payload["is_error"] = item["is_error"]
                payload["search_suggestions"] = item["search_suggestions"]
                fields["response"] = .object(payload)
            } else {
                guard let args = item.firstPresent("arguments", "action"), args.objectValue != nil else { throw Invalid.invalidPayload("search arguments are required") }
                fields["args"] = args
            }
            var part: JSONValue = .object([isResult ? "toolResponse" : "toolCall": .object(fields)])
            Self.attachSignature(item, to: &part)
            append([part], role: "model")
        }

        private static func content(_ part: JSONValue) throws -> JSONValue {
            if let value = part.stringValue, !value.isEmpty { return .object(["text": part]) }
            let type = part["type"]?.stringValue ?? ""
            switch type {
            case "", "input_text", "output_text", "text", "summary_text", "reasoning_text", "refusal":
                guard let text = part["text"]?.stringValue ?? part["refusal"]?.stringValue, !text.isEmpty else {
                    throw Invalid.invalidPayload("Missing text in \(type)")
                }
                return .object(["text": .string(text)])
            case "image", "image_generation_call", "input_image", "image_url", "audio", "input_audio", "video", "document", "input_file":
                let blob = part.firstPresent("input_audio") ?? part
                let url = part["image_url"]?["url"] ?? part.firstPresent("image_url", "file_url", "uri")
                let raw = blob["data"]?.stringValue ?? part["file_data"]?.stringValue ?? part["result"]?.stringValue
                let inline = (raw ?? url?.stringValue).flatMap(APIConverters.parseDataURI)
                var out: JSONValue
                if let data = inline?.base64 ?? raw {
                    guard inline != nil || APIConverters.isInlinePayload(data) else {
                        throw Invalid.invalidPayload("Malformed Base64 media data")
                    }
                    let mime = (inline?.mimeType ?? blob.firstPresent("mime_type", "mimeType")?.stringValue ?? "")
                        .trimmingCharacters(in: .whitespacesAndNewlines)
                    let fallback: String
                    switch type {
                    case "audio", "input_audio": fallback = APIConverters.audioMime(blob.objectValue ?? [:])
                    case "video": fallback = "video/mp4"
                    case "document": fallback = "application/pdf"
                    case "input_file": fallback = part["filename"]?.stringValue?.lowercased().hasSuffix(".pdf") == true
                        ? "application/pdf" : "application/octet-stream"
                    default: fallback = "image/" + (part["output_format"]?.stringValue ?? "png")
                    }
                    var mediaType = mime.isEmpty ? fallback : mime
                    if type == "audio" && !mediaType.contains(";") {
                        if let rate = part["sample_rate"]?.intValue, rate > 0 { mediaType += ";rate=\(rate)" }
                        if let channels = part["channels"]?.intValue, channels > 0 { mediaType += ";channels=\(channels)" }
                    }
                    out = .object(["inlineData": .object(["mimeType": .string(mediaType), "data": .string(data)])])
                } else if type == "video", let uri = url?.stringValue {
                    out = .object(["fileData": .object(["fileUri": .string(uri), "mimeType": .string("video/*")])])
                } else { throw Invalid.invalidPayload("Send inline Base64 data for \(type). File references and external URLs are unsupported.") }
                if let resolution = part["resolution"] ?? part["image_url"]?["detail"] ?? part["detail"], resolution != .string("auto") {
                    out["mediaResolution"] = resolution
                }
                if let processing = part["processing"] {
                    if type == "audio" || type == "video" { out[type + "Metadata"] = processing }
                    if type == "document" {
                        out["documentMetadata"] = processing["page_options"]
                        out["spreadsheetMetadata"] = processing["spreadsheet_options"]
                    }
                }
                return out
            default: throw Invalid.invalidPayload("Unsupported input item: \(type)")
            }
        }
    }
}
