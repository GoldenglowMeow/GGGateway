import Foundation

/// A single request owns its event sequence, output IDs and bounded native
/// merger. Only the current text item remains open between upstream chunks.
final class StatelessResponse {
    struct InteractionError: LocalizedError {
        let status: Int
        let code: String
        let message: String
        var errorDescription: String? { message }

        init?(merger: MakerSuiteChunkMerger) {
            let feedback = merger.feedback?.isBlocked == true ? merger.feedback : nil
            let reason = (feedback?.blockReason ?? merger.finishReason ?? "").uppercased()
            switch reason {
            case "SAFETY", "RECITATION", "LANGUAGE", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII",
                 "IMAGE_SAFETY", "IMAGE_PROHIBITED_CONTENT", "IMAGE_RECITATION", "IMAGE_OTHER":
                status = 400
                code = reason.lowercased()
            case "MALFORMED_FUNCTION_CALL", "MALFORMED_TOOL_CALL", "UNEXPECTED_TOOL_CALL", "NO_IMAGE",
                 "TOO_MANY_TOOL_CALLS", "MISSING_THOUGHT_SIGNATURE":
                status = 502
                code = reason.lowercased()
            default:
                if feedback != nil || MakerSuiteWireDecoder.isSafetyFinishReason(reason) {
                    status = 400
                    code = "content_blocked"
                } else {
                    guard !["", "STOP", "MAX_TOKENS", "FINISH_REASON_UNSPECIFIED"].contains(reason) else { return nil }
                    status = 502
                    code = "api_error"
                }
            }
            let detail = feedback?.blockReasonMessage ?? merger.finishMessage ?? ""
            message = detail.isEmpty ? reason : detail
        }
    }

    struct Event {
        let name: String
        let payload: JSONValue
        var frame: String { "event: \(name)\ndata: \(payload.encodedString())\n\n" }
    }

    private typealias Fields = [String: JSONValue]
    private let request: StatelessRequest
    private let spec: PlaygroundModelSpec
    private let cache: ThoughtSignatureCache
    private let created = Date()
    private let id: String
    private var sequence: Int64 = 0
    private var events: [Event] = []
    private var items: [JSONValue] = []
    private var activeText: (slot: Int, id: String, thought: Bool)?
    private var pendingCalls = 0
    private var citationContext: MakerSuiteChunkMerger?
    private var citationContextExceeded = false
    private var lastBoundary: GeminiPartDecoded?
    private var lastSlot = -1
    private var pendingSignature: String?
    private var textSignature: String?
    private var pendingBuiltinIDs: [String: [String]] = [:]
    private var pendingBuiltinBytes = 0
    private var annotationBudget = APIConverters.AnnotationBudget()
    private var closedMessages: [(slot: Int, item: Int)] = []
    private var hasLateGrounding = false
    private var started = false
    private var skippedAudio = false
    private var hasVisibleOutput = false
    private let retainItems: Bool
    private var previewRemaining: Int?
    private(set) var previewWasTruncated = false
    private var itemIndex: Int64 = 0
    private var responses: Bool { request.kind == .responses }
    private var index: JSONValue { .int(itemIndex) }
    private(set) var merger: MakerSuiteChunkMerger
    private(set) var response: JSONValue?
    private(set) var status = "in_progress"

    init(request: StatelessRequest, spec: PlaygroundModelSpec, cache: ThoughtSignatureCache,
         limit: Int = MakerSuiteChunkMerger.responseByteLimit) {
        self.request = request
        self.spec = spec
        self.cache = cache
        self.retainItems = request.kind == .responses || !request.stream
        self.id = Self.identifier(request.kind == .responses ? "resp_" : "int_")
        self.merger = .response(coalesceSignedTail: true, limit: limit)
        if !retainItems {
            let declared = request.body["tools"]?.arrayValue?.contains {
                ["google_search", "web_search", "web_search_preview", "google_maps", "url_context"].contains($0["type"]?.stringValue ?? "")
            } == true
            if spec.googleSearch || declared || request.body["web_search_options"]?.objectValue != nil { enableCitations() }
        }
    }

    // Use the effective tool list after suffixes, tool_choice and system_input changes.
    func configureCitations(for nativeRequest: JSONValue) {
        guard !retainItems else { return }
        if APIConverters.hasGroundingTools(in: nativeRequest) { enableCitations() }
        else { citationContext = nil }
    }

    private func enableCitations() {
        guard citationContext == nil, !citationContextExceeded else { return }
        citationContext = MakerSuiteChunkMerger(coalesceSignedTail: true, maxBytes: 4 * 1024 * 1024, maxParts: 4_096)
    }

    private static func identifier(_ prefix: String) -> String {
        prefix + UUID().uuidString.replacingOccurrences(of: "-", with: "").lowercased()
    }

    private func emit(_ name: String, _ fields: Fields) {
        guard request.stream else { return }
        var body = fields
        if responses {
            body["type"] = .string(name)
            body["sequence_number"] = .int(sequence)
            sequence += 1
        } else {
            body["event_type"] = .string(name)
        }
        events.append(Event(name: name, payload: .object(body)))
    }

    private func drain() -> [Event] {
        defer { events = [] }
        return events
    }

    private func begin() {
        guard !started else { return }
        started = true
        guard request.stream else { return }
        let initial = envelope(status: "in_progress")
        if responses {
            emit("response.created", ["response": initial])
            emit("response.in_progress", ["response": initial])
        } else {
            emit("interaction.created", ["interaction": initial])
            emit("interaction.status_update", ["interaction_id": .string(id), "status": .string("in_progress")])
        }
    }

    func append(_ chunk: GeminiDecodedChunk, capturedBy capture: ResponseCaptureBuffer? = nil) throws -> [Event] {
        guard response == nil else { return [] }
        var slot = retainItems ? merger.parts.count : lastSlot + 1
        if let first = chunk.parts.first,
           MakerSuiteWireDecoder.canCoalesce(first, onto: retainItems ? merger.parts.last : lastBoundary, coalesceSignedTail: true) {
            slot -= 1
        }
        if retainItems {
            merger.append(chunk)
            if chunk.groundingMetadata != nil && !closedMessages.isEmpty { hasLateGrounding = true }
        } else {
            if let capture, !previewWasTruncated {
                if capture.mergeWasTruncated { discardPreview() }
                else if previewRemaining == nil { previewRemaining = capture.fieldLimit }
            }
            // The client assembles streamed steps itself. Keep only the
            // metadata required at completion and a bounded search context.
            if lastSlot < 0, chunk.groundingMetadata != nil { enableCitations() }
            citationContext?.appendCitationContext(chunk)
            if citationContext?.wasTruncated == true {
                citationContextExceeded = true
                citationContext = nil
            }
            merger.append(GeminiDecodedChunk(
                finishReason: chunk.finishReason, finishMessage: chunk.finishMessage,
                promptFeedback: chunk.promptFeedback, usageMetadata: chunk.usageMetadata,
                hasCandidate: chunk.hasCandidate
            ))
        }
        guard !merger.wasTruncated else {
            throw HTTPRequestError(status: 502, message: "合并响应超过 64 MiB 或部件数量上限")
        }
        guard request.stream, chunk.hasCandidate, !chunk.parts.isEmpty else { return [] }
        begin()
        // Follow the merger's text boundaries without retaining the previous
        // string, which would force a full copy for each incoming token.
        for (i, part) in chunk.parts.enumerated() {
            if i > 0 && !MakerSuiteWireDecoder.canCoalesce(part, onto: chunk.parts[i - 1], coalesceSignedTail: true) {
                slot += 1
            }
            try consume(part, slot: slot, capturedBy: capture)
        }
        if !retainItems, let tail = chunk.parts.last {
            lastSlot = slot
            lastBoundary = GeminiPartDecoded(text: tail.isTextOnly ? "" : nil, thought: tail.thought,
                                            thoughtSignature: tail.thoughtSignature?.isEmpty == false ? "1" : nil)
        }
        return drain()
    }

    func finish(capturedBy capture: ResponseCaptureBuffer? = nil) throws -> [Event] {
        guard response == nil else { return [] }
        if !responses, let failure = InteractionError(merger: merger) { throw failure }
        guard !merger.parts.isEmpty || lastSlot >= 0 || merger.feedback?.isBlocked == true || merger.finishReason != nil else {
            throw HTTPRequestError(status: 502, message: "上游响应为空。")
        }
        begin()
        if !request.stream {
            for (slot, part) in merger.parts.enumerated() { try consume(part, slot: slot) }
        }
        let reason = merger.finishReason ?? ""
        let blocked = merger.feedback?.isBlocked == true || MakerSuiteWireDecoder.isSafetyFinishReason(reason)
        var incomplete: String?
        var error: JSONValue?
        if blocked || reason == "MAX_TOKENS" {
            status = "incomplete"
            incomplete = blocked ? "content_filter" : "max_output_tokens"
        } else if !["", "STOP", "FINISH_REASON_UNSPECIFIED"].contains(reason) {
            status = "failed"
            error = .object(["code": .string("server_error"), "message": .string(merger.finishMessage ?? reason)])
        } else {
            status = !responses && pendingCalls > 0 ? "requires_action" : "completed"
        }
        closeText(final: true, capturedBy: capture)
        if responses && skippedAudio && !hasVisibleOutput && pendingCalls == 0 && status == "completed" {
            standaloneText(APIConverters.audioOnlyMessage)
        }
        let result = envelope(status: status, incomplete: incomplete, error: error)
        response = result
        if responses {
            emit("response." + status, ["response": result])
        } else {
            // The SDK assembles streamed steps from their deltas. Replaying
            // them here would duplicate the text and all inline media.
            var terminal = result
            terminal["steps"] = nil
            emit("interaction.completed", ["interaction": terminal])
        }
        return drain()
    }

    func failureFrames(_ encoded: String) -> AnySequence<String> {
        let detail = (try? JSONValue.parse(encoded))?["error"]
        let message = detail?["message"] ?? .string("Generation failed")
        if responses {
            begin()
            status = "failed"
            closeText(final: true)
            let code = detail?["code"]?.stringValue ?? (detail?["type"] == .string("rate_limit_error") ? "rate_limit_exceeded" : "server_error")
            let error: JSONValue = .object(["message": message, "code": .string(code)])
            emit("response.failed", ["response": envelope(status: "failed", error: error)])
        } else {
            let code = detail?["code"]?.stringValue ?? "api_error"
            emit("error", ["error": .object(["code": .string(code), "message": message])])
        }
        // Several closing events can reference the same long text. Keep the
        // shared payloads and encode only the next frame the socket needs.
        let pending = drain()
        let count = pending.count + (responses ? 0 : 1)
        return AnySequence((0..<count).lazy.map { i in
            i < pending.count ? pending[i].frame : Self.interactionDone
        })
    }

    static let interactionDone = "event: done\ndata: [DONE]\n\n"

    private func consume(_ part: GeminiPartDecoded, slot: Int, capturedBy capture: ResponseCaptureBuffer? = nil) throws {
        if activeText?.slot != slot { closeText(capturedBy: capture) }
        let signature = part.thoughtSignature.flatMap { $0.isEmpty || APIConverters.isVertexSignature($0) ? nil : $0 }
        if let call = part.functionCall {
            functionCall(call, signature: signature ?? pendingSignature)
            pendingSignature = nil
            return
        }
        let signatureOnly = (part.text ?? "").isEmpty && part.inlineData == nil && part.fileData == nil
            && part.serverTool == nil && part.executableCode == nil && part.codeExecutionResult == nil
            && part.functionResponse == nil && signature != nil
        if !responses, !part.thought, let signature, part.isTextOnly,
           part.text?.isEmpty == false || activeText?.thought == false {
            // Keep the active text open until final grounding has arrived.
            textSignature = signature
        }
        if part.thought || signatureOnly {
            if let signature { pendingSignature = signature }
        } else {
            pendingSignature = nil
        }
        if let inline = part.inlineData {
            media(mime: inline.mimeType, data: inline.data, thought: part.thought, signature: signature)
        } else if let file = part.fileData {
            if responses { standaloneText(file.fileUri) }
            else { media(mime: file.mimeType, data: file.fileUri, thought: part.thought, signature: signature, uri: true) }
        } else if let server = part.serverTool {
            try search(server, signature: signature)
        } else if part.executableCode != nil || part.codeExecutionResult != nil {
            try codeExecution(part, signature: signature)
        } else if let result = part.functionResponse, !responses, let id = result.id {
            pendingCalls = max(0, pendingCalls - 1)
            var value = result.response
            if !part.functionResponseParts.isEmpty {
                var content: [JSONValue] = [textPart(value.encodedString(), thought: false)]
                for media in part.functionResponseParts {
                    if let inline = media["inlineData"], let mime = inline["mimeType"]?.stringValue, let data = inline["data"]?.stringValue {
                        content.append(mediaContent(mime: mime, data: data, uri: false))
                    }
                }
                value = .array(content)
            }
            toolStep(type: "function_result", id: .string(id), result: true,
                     fields: ["name": .string(result.name), "result": value])
        } else if signatureOnly && activeText == nil {
            if !responses, let signature { thoughtSignature(signature) }
        } else if part.isTextOnly, let text = part.text, !text.isEmpty {
            if activeText == nil { openText(slot: slot, thought: part.thought) }
            if !part.thought { hasVisibleOutput = true }
            textDelta(text)
        }
    }

    private func openText(slot: Int, thought: Bool) {
        let id = Self.identifier(thought ? "rs_" : "msg_")
        activeText = (slot, id, thought)
        if responses {
            var item: Fields = ["id": .string(id), "status": .string("in_progress")]
            item["type"] = .string(thought ? "reasoning" : "message")
            if !thought { item["role"] = .string("assistant") }
            item[thought ? "summary" : "content"] = .array([])
            emit("response.output_item.added", ["output_index": index, "item": .object(item)])
            let empty = textPart("", thought: thought)
            textEvent(thought ? "reasoning_summary_part.added" : "content_part.added", ["part": empty])
        } else {
            emit("step.start", ["index": index, "step": .object(["type": .string(thought ? "thought" : "model_output")])])
        }
    }

    private func textEvent(_ name: String, _ fields: Fields) {
        guard let activeText else { return }
        var body = fields
        body["output_index"] = index
        body["item_id"] = .string(activeText.id)
        body[activeText.thought ? "summary_index" : "content_index"] = .int(0)
        emit("response." + name, body)
    }

    private func textPart(_ text: String, thought: Bool, annotations: [JSONValue] = []) -> JSONValue {
        var part: Fields = ["text": .string(text)]
        if responses {
            part["type"] = .string(thought ? "summary_text" : "output_text")
            if !thought {
                part["annotations"] = .array(annotations)
                part["logprobs"] = .array([])
            }
        } else {
            part["type"] = .string("text")
            if !annotations.isEmpty { part["annotations"] = .array(annotations) }
        }
        return .object(part)
    }

    private func textDelta(_ text: String) {
        guard request.stream, let activeText else { return }
        if responses {
            if activeText.thought { textEvent("reasoning_summary_text.delta", ["delta": .string(text)]) }
            else { textEvent("output_text.delta", ["delta": .string(text), "logprobs": .array([])]) }
        } else {
            let content = textPart(text, thought: activeText.thought)
            let delta = activeText.thought ? JSONValue.object(["type": .string("thought_summary"), "content": content]) : content
            emit("step.delta", ["index": index, "delta": delta])
        }
    }

    private func standaloneText(_ text: String) {
        guard !text.isEmpty else { return }
        hasVisibleOutput = true
        openText(slot: -1, thought: false)
        textDelta(text)
        closeText(override: text)
    }

    // Sources may arrive after an image or tool has closed a Responses message.
    // Rebuild only the terminal snapshot, in text order and under one shared budget.
    private func refreshClosedAnnotations() {
        annotationBudget = APIConverters.AnnotationBudget()
        for (slot, item) in closedMessages {
            let notes = APIConverters.textAnnotations(in: merger, at: slot, kind: .responses, budget: &annotationBudget)
            guard var part = items[item]["content"]?[0], part["annotations"] != .array(notes) else { continue }
            part["annotations"] = .array(notes)
            items[item]["content"] = .array([part])
        }
        hasLateGrounding = false
    }

    private func closeText(final: Bool = false, override: String? = nil, capturedBy capture: ResponseCaptureBuffer? = nil) {
        if final, hasLateGrounding, !merger.wasTruncated { refreshClosedAnnotations() }
        guard let active = activeText else { return }
        let native = retainItems && active.slot >= 0 ? merger.parts[active.slot] : GeminiPartDecoded(thoughtSignature: pendingSignature)
        let preview = previewRemaining != nil ? capture?.mergedPart(at: active.slot) : nil
        let text = override ?? native.text ?? preview?.text ?? ""
        let thought = active.thought
        let annotations: [JSONValue]
        if !thought, active.slot >= 0, let context = retainItems ? merger : citationContext {
            annotations = APIConverters.textAnnotations(in: context, at: active.slot, kind: request.kind, budget: &annotationBudget)
        } else {
            annotations = []
        }
        let part = textPart(text, thought: thought, annotations: annotations)
        var item: Fields = [thought ? "summary" : "content": .array(text.isEmpty && thought ? [] : [part])]
        if responses {
            if request.stream, !final, !thought, active.slot >= 0 {
                closedMessages.append((active.slot, items.count))
            }
            item["type"] = .string(thought ? "reasoning" : "message")
            item["id"] = .string(active.id)
            item["status"] = .string(final && status != "completed" ? "incomplete" : "completed")
            if !thought { item["role"] = .string("assistant") }
            for (offset, annotation) in annotations.enumerated() {
                textEvent("output_text.annotation.added", ["annotation_index": .int(Int64(offset)), "annotation": annotation])
            }
            if thought { textEvent("reasoning_summary_text.done", ["text": .string(text)]) }
            else { textEvent("output_text.done", ["text": .string(text), "logprobs": .array([])]) }
            textEvent(thought ? "reasoning_summary_part.done" : "content_part.done", ["part": part])
        } else {
            item["type"] = .string(thought ? "thought" : "model_output")
            if !annotations.isEmpty {
                emit("step.delta", ["index": index, "delta": .object([
                    "type": .string("text_annotation_delta"), "annotations": .array(annotations)
                ])])
            }
            if thought, let signature = native.thoughtSignature, !signature.isEmpty, !APIConverters.isVertexSignature(signature) {
                item["signature"] = .string(signature)
                signatureDelta(signature)
            }
        }
        completeItem(.object(item))
        activeText = nil
        if let signature = textSignature {
            textSignature = nil
            thoughtSignature(signature)
        }
    }

    private func thoughtSignature(_ signature: String) {
        emit("step.start", ["index": index, "step": .object(["type": .string("thought")])])
        signatureDelta(signature)
        completeItem(.object(["type": .string("thought"), "signature": .string(signature)]))
    }

    private func signatureDelta(_ signature: String) {
        emit("step.delta", ["index": index, "delta": .object([
            "type": .string("thought_signature"), "signature": .string(signature)
        ])])
    }

    private func discardPreview() {
        previewWasTruncated = true
        previewRemaining = nil
        items.removeAll(keepingCapacity: false)
    }

    private func completeItem(_ item: JSONValue) {
        if responses { emit("response.output_item.done", ["output_index": index, "item": item]) }
        else { emit("step.stop", ["index": index]) }
        if retainItems {
            items.append(item)
        } else if let remaining = previewRemaining {
            let cost = MakerSuiteChunkMerger.estimatedJSONBytes(item, limit: remaining + 1)
            if cost > remaining || items.count >= ResponseCaptureBuffer.maxMergedParts {
                discardPreview()
            } else {
                previewRemaining = remaining - cost
                items.append(item)
            }
        }
        itemIndex += 1
    }

    private func functionCall(_ call: (id: String?, name: String, args: JSONValue), signature: String?) {
        let callID = call.id.flatMap { $0.isEmpty ? nil : $0 } ?? APIConverters.generateToolCallID()
        pendingCalls += 1
        var item: Fields = ["type": .string("function_call"), "name": .string(call.name)]
        if let signature, !signature.isEmpty, !APIConverters.isVertexSignature(signature) {
            cache.set(upstreamModel: spec.upstreamModel, toolCallID: callID, signature: signature)
            if responses {
                item["extra_content"] = .object(["google": .object(["thought_signature": .string(signature)])])
            } else if signature != pendingSignature {
                thoughtSignature(signature)
            }
        }
        let args = JSONValue.object(call.args.objectValue ?? [:])
        if responses {
            let id = Self.identifier("fc_")
            item["id"] = .string(id)
            item["call_id"] = .string(callID)
            item["arguments"] = .string("")
            item["status"] = .string("in_progress")
            emit("response.output_item.added", ["output_index": index, "item": .object(item)])
            let arguments = JSONValue.string(args.encodedString())
            emit("response.function_call_arguments.delta", ["output_index": index, "item_id": .string(id), "delta": arguments])
            emit("response.function_call_arguments.done", [
                "output_index": index, "item_id": .string(id), "arguments": arguments, "name": .string(call.name)
            ])
            item["arguments"] = arguments
            item["status"] = .string("completed")
        } else {
            item["id"] = .string(callID)
            let streamArgs = request.streamFunctionCallArguments
            item["arguments"] = streamArgs ? .object([:]) : args
            emit("step.start", ["index": index, "step": .object(item)])
            if streamArgs {
                emit("step.delta", ["index": index, "delta": .object([
                    "type": .string("arguments_delta"), "arguments": .string(args.encodedString())
                ])])
                item["arguments"] = args
            }
        }
        completeItem(.object(item))
    }

    private func mediaContent(mime: String, data: String, uri: Bool) -> JSONValue {
        let components = mime.lowercased().split(separator: ";")
        let base = String(components.first ?? "")
        let type = String(base.prefix(while: { $0 != "/" }))
        var fields: Fields = ["type": .string(["audio", "video", "image"].contains(type) ? type : "document"),
                              "mime_type": .string(base), uri ? "uri" : "data": .string(data)]
        if type == "audio" {
            for parameter in components.dropFirst() {
                let pair = parameter.trimmingCharacters(in: .whitespaces).split(separator: "=")
                guard pair.count == 2, let value = Int64(pair[1]), value > 0 else { continue }
                if pair[0] == "rate" { fields["sample_rate"] = .int(value) }
                if pair[0] == "channels" { fields["channels"] = .int(value) }
            }
        }
        return .object(fields)
    }

    private func media(mime: String, data: String, thought: Bool, signature: String?, uri: Bool = false) {
        if responses {
            guard !thought else { return }
            let mediaType = mime.lowercased().prefix { $0 != ";" }.trimmingCharacters(in: .whitespacesAndNewlines)
            if mediaType.hasPrefix("audio/") { skippedAudio = true; return }
            guard mediaType.hasPrefix("image/") else { return }
            let format = String(mediaType.dropFirst("image/".count))
            hasVisibleOutput = true
            let id = Self.identifier("ig_")
            var item: Fields = ["type": .string("image_generation_call"), "id": .string(id),
                                "status": .string("in_progress"), "result": .null,
                                "output_format": .string(format == "jpg" ? "jpeg" : format)]
            if let signature {
                item["extra_content"] = .object(["google": .object(["thought_signature": .string(signature)])])
            }
            emit("response.output_item.added", ["output_index": index, "item": .object(item)])
            for state in ["in_progress", "generating", "completed"] {
                emit("response.image_generation_call." + state, ["item_id": .string(id), "output_index": index])
            }
            item["result"] = .string(data)
            item["status"] = .string("completed")
            completeItem(.object(item))
        } else {
            if let signature, !thought { thoughtSignature(signature) }
            let content = mediaContent(mime: mime, data: data, uri: uri)
            let stepType = JSONValue.string(thought ? "thought" : "model_output")
            emit("step.start", ["index": index, "step": .object(["type": stepType])])
            let delta = thought ? JSONValue.object(["type": .string("thought_summary"), "content": content]) : content
            emit("step.delta", ["index": index, "delta": delta])
            var step: Fields = ["type": stepType, thought ? "summary" : "content": .array([content])]
            if let signature, thought {
                signatureDelta(signature)
                step["signature"] = .string(signature)
            }
            completeItem(.object(step))
        }
    }

    private func toolStep(type: String, id: JSONValue, result: Bool, fields: Fields) {
        let initial: Fields = ["type": .string(type), result ? "call_id" : "id": id]
        emit("step.start", ["index": index, "step": .object(initial)])
        var delta = fields
        delta["type"] = .string(type)
        emit("step.delta", ["index": index, "delta": .object(delta)])
        completeItem(.object(initial.merging(fields) { _, value in value }))
    }

    private func codeExecution(_ part: GeminiPartDecoded, signature: String?) throws {
        var fields: Fields = [:]
        fields["signature"] = signature.map(JSONValue.string)
        if let code = part.executableCode {
            if responses { standaloneText("\n```python\n" + code.code + "\n```\n"); return }
            let id = try builtinID(tool: "code_execution", result: false)
            fields["arguments"] = .object(["code": .string(code.code), "language": .string(code.language.lowercased())])
            toolStep(type: "code_execution_call", id: id, result: false, fields: fields)
        } else if let result = part.codeExecutionResult {
            if responses { standaloneText("\n```\n" + result.output + "\n```\n"); return }
            let id = try builtinID(tool: "code_execution", result: true)
            fields["result"] = .string(result.output)
            if result.outcome != "OUTCOME_OK" { fields["is_error"] = .bool(true) }
            toolStep(type: "code_execution_result", id: id, result: true, fields: fields)
        }
    }

    // Interleaved built-ins have independent queues. Explicit results can arrive out of order.
    private func builtinID(tool: String, result: Bool, supplied: String? = nil) throws -> JSONValue {
        let prefix = tool == "code_execution" ? "code_" : "search_"
        if !result {
            let id = supplied ?? Self.identifier(prefix)
            // Streamed interactions do not otherwise retain the full response or its part limit.
            if !retainItems {
                guard pendingBuiltinIDs.values.reduce(0, { $0 + $1.count }) < 4_096,
                      id.utf8.count <= 4 * 1024 * 1024 - pendingBuiltinBytes else {
                    throw HTTPRequestError(status: 502, message: "等待结果的内置工具调用过多或标识过长")
                }
                pendingBuiltinBytes += id.utf8.count
            }
            pendingBuiltinIDs[tool, default: []].append(id)
            return .string(id)
        }
        let index: Int?
        if let supplied { index = pendingBuiltinIDs[tool]?.firstIndex(of: supplied) }
        else { index = pendingBuiltinIDs[tool]?.indices.first }
        if let index, let id = pendingBuiltinIDs[tool]?.remove(at: index) {
            if !retainItems { pendingBuiltinBytes -= id.utf8.count }
            if pendingBuiltinIDs[tool]?.isEmpty == true { pendingBuiltinIDs[tool] = nil }
            return .string(id)
        }
        return .string(supplied ?? Self.identifier(prefix))
    }

    private func search(_ server: JSONValue, signature: String?) throws {
        let isResult = server["toolResponse"] != nil
        guard let entry = server["toolCall"] ?? server["toolResponse"],
              let type = entry["toolType"]?.stringValue?.lowercased(),
              ["google_search", "google_search_web", "search", "google_maps", "url_context"].contains(type) else { return }
        let tool = type == "search" || type == "google_search_web" ? "google_search" : type
        let suppliedID = entry["id"]?.stringValue.flatMap { $0.isEmpty ? nil : $0 }
        let args = entry["args"] ?? .object([:])
        if responses {
            guard !isResult, tool == "google_search" else { return }
            let id = JSONValue.string(suppliedID ?? Self.identifier("search_"))
            let queries = args["queries"] ?? .array([])
            let query = args["query"] ?? queries[0] ?? .string("")
            var item: Fields = ["type": .string("web_search_call"), "id": id, "status": .string("in_progress"),
                                "action": .object(["type": .string("search"), "query": query, "queries": queries])]
            emit("response.output_item.added", ["output_index": index, "item": .object(item)])
            for state in ["in_progress", "searching", "completed"] {
                emit("response.web_search_call." + state, ["item_id": id, "output_index": index])
            }
            item["status"] = .string("completed")
            completeItem(.object(item))
        } else {
            let id = try builtinID(tool: tool, result: isResult, supplied: suppliedID)
            var fields: Fields = [:]
            if isResult {
                let value = entry["response"]
                fields["result"] = value?["result"] ?? value?["results"] ?? .array([])
                fields["search_suggestions"] = value?["search_suggestions"] ?? value?["searchSuggestions"]
                fields["is_error"] = value?["is_error"] ?? value?["isError"]
            } else if tool == "google_search", args["queries"] == nil, let query = args["query"]?.stringValue {
                var normalized = args
                normalized["query"] = nil
                normalized["queries"] = .array([.string(query)])
                fields["arguments"] = normalized
            } else {
                fields["arguments"] = args
            }
            fields["signature"] = signature.map(JSONValue.string)
            toolStep(type: tool + (isResult ? "_result" : "_call"), id: id, result: isResult, fields: fields)
        }
    }

    private func envelope(status: String, incomplete: String? = nil, error: JSONValue? = nil) -> JSONValue {
        let pending = status == "in_progress"
        let counts = merger.usage
        var result: Fields = ["id": .string(id), "status": .string(status), "model": .string(spec.displayModel)]
        if responses {
            let body = request.body
            result["object"] = .string("response")
            result["created_at"] = .int(Int64(created.timeIntervalSince1970))
            result["completed_at"] = status == "completed" ? .int(Int64(Date().timeIntervalSince1970)) : .null
            result["store"] = .bool(false)
            result["background"] = .bool(false)
            result["previous_response_id"] = .null
            result["output"] = .array(items)
            result["error"] = error ?? .null
            result["incomplete_details"] = incomplete.map { .object(["reason": .string($0)]) } ?? .null
            result["instructions"] = body["instructions"] ?? .null
            result["max_output_tokens"] = body["max_output_tokens"] ?? .null
            result["metadata"] = body["metadata"] ?? .object([:])
            result["parallel_tool_calls"] = body["parallel_tool_calls"] ?? .bool(true)
            result["tools"] = body["tools"] ?? .array([])
            result["tool_choice"] = body["tool_choice"] ?? .string("auto")
            result["text"] = body["text"] ?? .object(["format": .object(["type": .string("text")])])
            result["reasoning"] = body["reasoning"] ?? .object(["effort": .null, "summary": .null])
            result["temperature"] = body["temperature"] ?? .int(1)
            result["top_p"] = body["top_p"] ?? .int(1)
            result["user"] = body["user"] ?? .null
            result["truncation"] = .string("disabled")
            result["usage"] = pending ? .null : .object([
                "input_tokens": .int(Int64(counts.totalInputTokens)),
                "input_tokens_details": .object(["cached_tokens": .int(Int64(counts.cachedContentTokenCount))]),
                "output_tokens": .int(Int64(counts.generatedTokens)),
                "output_tokens_details": .object(["reasoning_tokens": .int(Int64(counts.thoughtsTokenCount))]),
                "total_tokens": .int(Int64(counts.effectiveTotal))
            ])
        } else {
            result["object"] = .string("interaction")
            result["created"] = .string(created.ISO8601Format())
            result["updated"] = .string((pending ? created : Date()).ISO8601Format())
            if !pending && (retainItems || previewRemaining != nil) { result["steps"] = .array(items) }
            result["error"] = error
            if !pending {
                var usage: Fields = [
                    "total_input_tokens": .int(Int64(counts.promptTokenCount)),
                    "total_output_tokens": .int(Int64(counts.candidatesTokenCount)),
                    "total_tool_use_tokens": .int(Int64(counts.toolUsePromptTokenCount)),
                    "total_thought_tokens": .int(Int64(counts.thoughtsTokenCount)),
                    "total_cached_tokens": .int(Int64(counts.cachedContentTokenCount)),
                    "total_tokens": .int(Int64(counts.effectiveTotal))
                ]
                for (slot, key) in [(4, "input_tokens_by_modality"), (5, "cached_tokens_by_modality"),
                                    (6, "output_tokens_by_modality"), (8, "tool_use_tokens_by_modality")] {
                    guard let details = counts.details[slot] else { continue }
                    let entries = details.keys.sorted().compactMap { code -> JSONValue? in
                        guard code > 0, GeminiUsageMetadata.modalities.indices.contains(code),
                              let tokens = details[code], tokens > 0 else { return nil }
                        return .object(["modality": .string(GeminiUsageMetadata.modalities[code].lowercased()), "tokens": .int(tokens)])
                    }
                    if !entries.isEmpty { usage[key] = .array(entries) }
                }
                result["usage"] = .object(usage)
            }
        }
        return .object(result)
    }
}
