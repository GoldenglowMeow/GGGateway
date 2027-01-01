import Foundation

struct GeminiPromptFeedback: Equatable, Sendable {
    let blockReason: String
    let blockReasonMessage: String
    var ratings: [JSONValue] = []

    static func effectiveReason(_ reason: String?) -> String? {
        guard let value = reason?.trimmingCharacters(in: .whitespacesAndNewlines),
              !value.isEmpty, value.uppercased() != "BLOCK_REASON_UNSPECIFIED" else { return nil }
        return value
    }

    var isBlocked: Bool { Self.effectiveReason(blockReason) != nil }

    func toJSONValue() -> JSONValue {
        var obj: [String: JSONValue] = ["blockReason": .string(blockReason)]
        if !ratings.isEmpty { obj["safetyRatings"] = .array(ratings) }
        if !blockReasonMessage.isEmpty {
            obj["blockReasonMessage"] = .string(blockReasonMessage)
        }
        return .object(obj)
    }
}

struct GeminiUsageMetadata: Equatable, Sendable {
    var promptTokenCount: Int = 0
    var candidatesTokenCount: Int = 0
    var thoughtsTokenCount: Int = 0
    var toolUsePromptTokenCount: Int = 0
    var cachedContentTokenCount: Int = 0
    var totalTokenCount: Int = 0
    static let detailFields = [4: "promptTokensDetails", 5: "cacheTokensDetails", 6: "candidatesTokensDetails", 8: "toolUsePromptTokensDetails"]
    static let modalities = ["", "TEXT", "IMAGE", "VIDEO", "AUDIO", "DOCUMENT"]
    var details: [Int: [Int: Int64]] = [:]

    var totalInputTokens: Int { RequestRecord.add(promptTokenCount, toolUsePromptTokenCount) }
    var generatedTokens: Int { RequestRecord.add(candidatesTokenCount, thoughtsTokenCount) }
    var effectiveTotal: Int { max(totalTokenCount, RequestRecord.add(totalInputTokens, generatedTokens)) }

    // Frames within one round report running totals. A continuation adds its
    // output and tool input only, keeping the original prompt and cache counts.
    mutating func mergeCumulative(_ u: Self) {
        mergeDetails(u)
        promptTokenCount = max(promptTokenCount, u.promptTokenCount)
        candidatesTokenCount = max(candidatesTokenCount, u.candidatesTokenCount)
        thoughtsTokenCount = max(thoughtsTokenCount, u.thoughtsTokenCount)
        toolUsePromptTokenCount = max(toolUsePromptTokenCount, u.toolUsePromptTokenCount)
        cachedContentTokenCount = max(cachedContentTokenCount, u.cachedContentTokenCount)
        totalTokenCount = max(effectiveTotal, u.totalTokenCount)
    }

    mutating func addContinuation(_ next: Self) {
        mergeDetails(next, continuing: true)
        totalTokenCount = RequestRecord.add(effectiveTotal, RequestRecord.add(next.generatedTokens, next.toolUsePromptTokenCount))
        candidatesTokenCount = RequestRecord.add(candidatesTokenCount, next.candidatesTokenCount)
        thoughtsTokenCount = RequestRecord.add(thoughtsTokenCount, next.thoughtsTokenCount)
        toolUsePromptTokenCount = RequestRecord.add(toolUsePromptTokenCount, next.toolUsePromptTokenCount)
    }

    private mutating func mergeDetails(_ next: Self, continuing: Bool = false) {
        for (slot, counts) in next.details {
            if continuing && slot != 6 && slot != 8 { continue }
            for (code, count) in counts {
                let previous = details[slot]?[code] ?? 0
                let result = continuing ? previous + min(count, Int64.max - previous) : max(previous, count)
                details[slot, default: [:]][code] = result
            }
        }
    }

    func toJSONValue() -> JSONValue {
        var obj: [String: JSONValue] = [
            "promptTokenCount": .int(Int64(promptTokenCount)),
            "candidatesTokenCount": .int(Int64(candidatesTokenCount)),
            "totalTokenCount": .int(Int64(effectiveTotal))
        ]
        for (slot, counts) in details {
            guard let key = Self.detailFields[slot] else { continue }
            obj[key] = .array(counts.keys.sorted().compactMap { code -> JSONValue? in
                guard Self.modalities.indices.contains(code), let count = counts[code] else { return nil }
                return .object(["modality": .string(Self.modalities[code]), "tokenCount": .int(count)])
            })
        }
        if thoughtsTokenCount > 0 {
            obj["thoughtsTokenCount"] = .int(Int64(thoughtsTokenCount))
        }
        if cachedContentTokenCount > 0 {
            obj["cachedContentTokenCount"] = .int(Int64(cachedContentTokenCount))
        }
        if toolUsePromptTokenCount > 0 {
            obj["toolUsePromptTokenCount"] = .int(Int64(toolUsePromptTokenCount))
        }
        return .object(obj)
    }
}

struct GeminiPartDecoded: Equatable, Sendable {
    var text: String?
    var thought: Bool = false
    var thoughtSignature: String?
    var inlineData: (mimeType: String, data: String)?
    var fileData: (mimeType: String, fileUri: String)?
    var functionCall: (id: String?, name: String, args: JSONValue)?
    var functionResponse: (id: String?, name: String, response: JSONValue)?
    var serverTool: JSONValue?
    var functionResponseParts: [JSONValue] = []
    var willContinue: Bool?
    var executableCode: (language: String, code: String)?
    var codeExecutionResult: (outcome: String, output: String)?

    var isTextOnly: Bool {
        text != nil
            && inlineData == nil
            && fileData == nil
            && functionCall == nil
            && functionResponse == nil
            && serverTool == nil
            && executableCode == nil
            && codeExecutionResult == nil
    }

    static func == (lhs: GeminiPartDecoded, rhs: GeminiPartDecoded) -> Bool {
        lhs.text == rhs.text &&
        lhs.thought == rhs.thought &&
        lhs.thoughtSignature == rhs.thoughtSignature &&
        lhs.inlineData?.mimeType == rhs.inlineData?.mimeType &&
        lhs.inlineData?.data == rhs.inlineData?.data &&
        lhs.fileData?.mimeType == rhs.fileData?.mimeType &&
        lhs.fileData?.fileUri == rhs.fileData?.fileUri &&
        lhs.functionCall?.id == rhs.functionCall?.id &&
        lhs.functionCall?.name == rhs.functionCall?.name &&
        lhs.functionCall?.args == rhs.functionCall?.args &&
        lhs.functionResponse?.id == rhs.functionResponse?.id &&
        lhs.functionResponse?.name == rhs.functionResponse?.name &&
        lhs.functionResponse?.response == rhs.functionResponse?.response &&
        lhs.serverTool == rhs.serverTool &&
        lhs.functionResponseParts == rhs.functionResponseParts &&
        lhs.willContinue == rhs.willContinue &&
        lhs.executableCode?.language == rhs.executableCode?.language &&
        lhs.executableCode?.code == rhs.executableCode?.code &&
        lhs.codeExecutionResult?.outcome == rhs.codeExecutionResult?.outcome &&
        lhs.codeExecutionResult?.output == rhs.codeExecutionResult?.output
    }

    func toJSONValue() -> JSONValue {
        var obj: [String: JSONValue] = [:]
        if let inlineData {
            obj["inlineData"] = .object([
                "mimeType": .string(inlineData.mimeType),
                "data": .string(inlineData.data)
            ])
        } else if let fileData {
            obj["fileData"] = .object([
                "mimeType": .string(fileData.mimeType),
                "fileUri": .string(fileData.fileUri)
            ])
        } else if let functionCall {
            var fc: [String: JSONValue] = [
                "name": .string(functionCall.name),
                "args": functionCall.args
            ]
            if let id = functionCall.id, !id.isEmpty {
                fc["id"] = .string(id)
            }
            obj["functionCall"] = .object(fc)
        } else if let serverTool, let fields = serverTool.objectValue {
            obj.merge(fields) { _, value in value }
        } else if let functionResponse {
            var fr: [String: JSONValue] = [
                "name": .string(functionResponse.name),
                "response": functionResponse.response
            ]
            if let id = functionResponse.id, !id.isEmpty {
                fr["id"] = .string(id)
            }
            if !functionResponseParts.isEmpty { fr["parts"] = .array(functionResponseParts) }
            if let willContinue { fr["willContinue"] = .bool(willContinue) }
            obj["functionResponse"] = .object(fr)
        } else if let executableCode {
            obj["executableCode"] = .object([
                "language": .string(executableCode.language),
                "code": .string(executableCode.code)
            ])
        } else if let codeExecutionResult {
            obj["codeExecutionResult"] = .object([
                "outcome": .string(codeExecutionResult.outcome),
                "output": .string(codeExecutionResult.output)
            ])
        } else if let text {
            obj["text"] = .string(text)
        }

        if thought {
            obj["thought"] = .bool(true)
        }
        if let thoughtSignature, !thoughtSignature.isEmpty {
            obj["thoughtSignature"] = .string(thoughtSignature)
        }
        return .object(obj)
    }
}

struct GeminiDecodedChunk: Sendable {
    var parts: [GeminiPartDecoded] = []
    var finishReason: String?
    var finishMessage: String?
    var promptFeedback: GeminiPromptFeedback?
    var usageMetadata: GeminiUsageMetadata?
    var responseID: String?
    var groundingMetadata: GeminiGroundingMetadata?
    var hasCandidate: Bool = false
    var continuationToken: String?
    var wireByteCount = 0
    var ratings: [JSONValue] = []
    var citations: [JSONValue] = []

    func toGeminiJSONValue() -> JSONValue {
        toGeminiJSONValue(grounding: groundingMetadata?.toJSONValue(keepingWireIndices: true))
    }

    func toGeminiJSONValue(grounding: JSONValue?) -> JSONValue {
        var payload: [String: JSONValue] = [:]
        if hasCandidate {
            var candidate: [String: JSONValue] = [:]
            if !parts.isEmpty {
                candidate["content"] = .object([
                    "role": .string("model"),
                    "parts": .array(parts.map { $0.toJSONValue() })
                ])
            }
            if let finishReason, !finishReason.isEmpty {
                candidate["finishReason"] = .string(finishReason)
            }
            if let finishMessage, !finishMessage.isEmpty {
                candidate["finishMessage"] = .string(finishMessage)
            }
            if !ratings.isEmpty { candidate["safetyRatings"] = .array(ratings) }
            if !citations.isEmpty { candidate["citationMetadata"] = .object(["citationSources": .array(citations)]) }
            candidate["groundingMetadata"] = grounding
            if !candidate.isEmpty {
                candidate["index"] = .int(0)
                payload["candidates"] = .array([.object(candidate)])
            }
        }
        if let promptFeedback {
            payload["promptFeedback"] = promptFeedback.toJSONValue()
        }
        if let usageMetadata {
            payload["usageMetadata"] = usageMetadata.toJSONValue()
        }
        if let responseID, !responseID.isEmpty {
            payload["responseId"] = .string(responseID)
        }
        return .object(payload)
    }
}

final class WireStreamDecoder {
    private struct Frame {
        var needComma = false
        var afterComma = false
    }

    enum DecodeError: LocalizedError {
        case bufferOverflow
        case incompleteStream
        case emptyResponse
        case malformedStream(String)
        case upstreamStatus(MakerSuiteHTTPError)

        func retryCause(for model: String) -> RetryCause? {
            switch self {
            case .bufferOverflow: nil
            case .incompleteStream: .disconnect
            case .emptyResponse, .malformedStream: .other
            case .upstreamStatus(let response): response.retryCause(for: model)
            }
        }

        var errorDescription: String? {
            switch self {
            case .bufferOverflow: return "Upstream wire buffer exceeded maximum allowed size"
            case .incompleteStream: return "上游在完整返回生成结果前关闭了连接。"
            case .emptyResponse: return "上游未返回有效的生成结果。"
            case .malformedStream(let msg): return "Malformed MakerSuite wire stream: \(msg)"
            case .upstreamStatus(let failure): return failure.message
            }
        }
    }

    private static let nullTail: [UInt8] = Array("ull".utf8)

    private let maxBufferedBytes = 16 * 1024 * 1024
    private var buffer = Data()
    private var scanned = 0
    private var depth = 0
    private var inString = false
    private var escape = false
    private var start = -1
    private var prefixDone = false
    private var opened = false
    private var closed = false
    private var chunkCount = 0
    private var topLevelElements = 0
    private var batchHasFrames = false
    private var nullTailIndex = 0
    private var capturingStatus = false
    private var statusTargetDepth = 0
    private var statusBytes = Data()
    private var pendingFailure: DecodeError?
    private var frames = [Frame(), Frame()]
    private var activeGenerationID: Int?
    private var sawFinishReason = false
    private var sawPromptBlock = false

    func takePendingFailure() -> DecodeError? {
        defer { pendingFailure = nil }
        return pendingFailure
    }

    func feed(_ fragment: Data) throws -> [GeminiDecodedChunk] {
        if let pending = takePendingFailure() { throw pending }
        var chunks: [GeminiDecodedChunk] = []
        do {
            try consume(fragment, into: &chunks)
        } catch let failure as DecodeError {
            // A malformed frame must not hide a preceding valid frame just
            // because both arrived in the same transport callback.
            if case .bufferOverflow = failure { throw failure }
            guard !chunks.isEmpty else { throw failure }
            pendingFailure = failure
        }
        return chunks
    }

    private func consume(_ fragment: Data, into chunks: inout [GeminiDecodedChunk]) throws {
        guard fragment.count <= maxBufferedBytes - buffer.count else {
            throw DecodeError.bufferOverflow
        }
        buffer.append(fragment)
        if !prefixDone {
            trimLeadingWhitespace()
            if buffer.isEmpty {
                return
            }
            let xssiPrefix = Data(")]}'".utf8)
            if buffer.count < xssiPrefix.count && xssiPrefix.starts(with: buffer) {
                return
            }
            if buffer.starts(with: xssiPrefix) {
                buffer = Data(buffer.dropFirst(xssiPrefix.count))
            }
            prefixDone = true
        }

        var consumed = 0
        while scanned < buffer.count {
            let i = scanned
            let ch = buffer[buffer.startIndex + i]
            scanned += 1

            if capturingStatus {
                guard statusBytes.count < maxBufferedBytes else {
                    throw DecodeError.bufferOverflow
                }
                statusBytes.append(ch)
                consumed = i + 1
                if escape {
                    escape = false
                    continue
                }
                if ch == UInt8(ascii: "\\") && inString {
                    escape = true
                    continue
                }
                if ch == UInt8(ascii: "\"") {
                    inString.toggle()
                    continue
                }
                if inString {
                    continue
                }
                if ch == UInt8(ascii: "[") || ch == UInt8(ascii: "{") {
                    depth += 1
                } else if ch == UInt8(ascii: "]") || ch == UInt8(ascii: "}") {
                    depth -= 1
                    if depth == statusTargetDepth {
                        capturingStatus = false
                        let parsed: JSONValue
                        do {
                            parsed = try JSONValue.parse(statusBytes)
                        } catch {
                            throw DecodeError.malformedStream("invalid rpc status trailer")
                        }
                        guard case .array(let items) = parsed, let code = items.first?.intValue else {
                            throw DecodeError.malformedStream("invalid rpc status trailer")
                        }
                        let rawStatus = String(data: statusBytes, encoding: .utf8) ?? ""
                        statusBytes.removeAll(keepingCapacity: false)
                        if code != 0 {
                            let failure = MakerSuiteHTTPError.fromRPCStatus(code: code, rawBody: rawStatus)
                            throw DecodeError.upstreamStatus(failure)
                        }
                        if statusTargetDepth == 0 {
                            closed = true
                        } else {
                            frames[0].needComma = true
                        }
                    }
                }
                continue
            }

            if nullTailIndex > 0 {
                guard ch == Self.nullTail[nullTailIndex - 1] else {
                    throw DecodeError.malformedStream("wire batch or chunk is not an array")
                }
                consumed = i + 1
                if nullTailIndex == Self.nullTail.count {
                    nullTailIndex = 0
                    frames[0].needComma = true
                    frames[0].afterComma = false
                    topLevelElements += 1
                } else {
                    nullTailIndex += 1
                }
                continue
            }

            if start < 0 {
                if ch == 0x20 || ch == 0x09 || ch == 0x0d || ch == 0x0a {
                    consumed = i + 1
                    continue
                }
                if closed {
                    throw DecodeError.malformedStream("unexpected data after wire response")
                }
                if depth == 0 {
                    if opened || ch != UInt8(ascii: "[") {
                        throw DecodeError.malformedStream("wire response is not an array")
                    }
                    opened = true
                    depth = 1
                    consumed = i + 1
                    continue
                }

                let frameIdx = depth - 1
                if ch == UInt8(ascii: "]") && !frames[frameIdx].afterComma {
                    depth -= 1
                    if depth == 0 {
                        closed = true
                    } else {
                        frames[0].needComma = true
                    }
                    consumed = i + 1
                    continue
                }

                if frames[frameIdx].needComma {
                    if ch != UInt8(ascii: ",") {
                        throw DecodeError.malformedStream("missing wire array separator")
                    }
                    frames[frameIdx].needComma = false
                    frames[frameIdx].afterComma = true
                    consumed = i + 1
                    continue
                }

                let isStatusLeadByte = (ch >= UInt8(ascii: "0") && ch <= UInt8(ascii: "9")) || ch == UInt8(ascii: "-")
                if depth == 1 && topLevelElements == 0 && !frames[0].afterComma && ch == UInt8(ascii: ",") {
                    // Sparse JSPB error envelope: [,[code,"message",...]]
                    topLevelElements = 1
                    frames[0].afterComma = true
                    consumed = i + 1
                    continue
                }
                if depth == 1 && ch == UInt8(ascii: "n") {
                    nullTailIndex = 1
                    consumed = i + 1
                    continue
                }
                if depth == 1 && topLevelElements == 0 && !frames[0].afterComma && isStatusLeadByte {
                    capturingStatus = true
                    statusTargetDepth = 0
                    statusBytes = Data([UInt8(ascii: "["), ch])
                    inString = false
                    escape = false
                    consumed = i + 1
                    continue
                }
                if depth == 2 && !batchHasFrames && !frames[1].afterComma && isStatusLeadByte {
                    capturingStatus = true
                    statusTargetDepth = 1
                    statusBytes = Data([UInt8(ascii: "["), ch])
                    inString = false
                    escape = false
                    consumed = i + 1
                    continue
                }

                if ch != UInt8(ascii: "[") {
                    throw DecodeError.malformedStream("wire batch or chunk is not an array")
                }
                depth += 1
                frames[frameIdx].afterComma = false
                if depth == 3 {
                    batchHasFrames = true
                    start = i
                } else {
                    topLevelElements += 1
                    batchHasFrames = false
                    frames[1] = Frame()
                    consumed = i + 1
                }
                continue
            }

            if escape {
                escape = false
                continue
            }
            if ch == UInt8(ascii: "\\") && inString {
                escape = true
                continue
            }
            if ch == UInt8(ascii: "\"") {
                inString.toggle()
                continue
            }
            if inString {
                continue
            }

            if ch == UInt8(ascii: "[") || ch == UInt8(ascii: "{") {
                depth += 1
            } else if ch == UInt8(ascii: "]") || ch == UInt8(ascii: "}") {
                depth -= 1
                if depth == 2 && start >= 0 {
                    let sIdx = buffer.startIndex + start
                    let eIdx = buffer.startIndex + i + 1
                    let slice = Data(buffer[sIdx..<eIdx])
                    if let parsed = try MakerSuiteWireDecoder.parseChunk(slice, activeGenerationID: &activeGenerationID) {
                        if parsed.finishReason != nil { sawFinishReason = true }
                        if parsed.promptFeedback?.isBlocked == true { sawPromptBlock = true }
                        chunks.append(parsed)
                    }
                    chunkCount += 1
                    start = -1
                    frames[1].needComma = true
                }
            }

            if start < 0 {
                consumed = scanned
            }
        }

        if consumed > 0 {
            buffer = Data(buffer.dropFirst(consumed))
            scanned -= consumed
            if start >= 0 {
                start -= consumed
            }
        }

    }

    func finish() throws {
        if let pending = takePendingFailure() { throw pending }
        let remainder = buffer.filter { $0 != 0x20 && $0 != 0x09 && $0 != 0x0d && $0 != 0x0a }
        if opened && (!closed || depth != 0 || inString || capturingStatus || nullTailIndex != 0) {
            throw DecodeError.incompleteStream
        }
        if !remainder.isEmpty {
            throw DecodeError.malformedStream("unexpected wire data")
        }
        guard opened, chunkCount > 0, sawFinishReason || sawPromptBlock else {
            throw DecodeError.emptyResponse
        }
    }

    private func trimLeadingWhitespace() {
        var idx = 0
        while idx < buffer.count {
            let b = buffer[buffer.startIndex + idx]
            if b == 0x20 || b == 0x09 || b == 0x0d || b == 0x0a {
                idx += 1
            } else {
                break
            }
        }
        if idx > 0 {
            buffer = Data(buffer.dropFirst(idx))
        }
    }
}

enum MakerSuiteWireDecoder {
    private enum FrameSlot {
        static let candidates = 0
        static let promptFeedback = 1
        static let usage = 2
        static let generation = 4
        static let responseID = 7
    }

    private enum CandidateSlot {
        static let content = 0
        static let finishReason = 1
        static let finishMessage = 3
        static let grounding = 7
        static let continuation = 8
    }

    fileprivate static func parseChunk(_ data: Data, activeGenerationID: inout Int?) throws -> GeminiDecodedChunk? {
        let json: JSONValue
        do {
            json = try JSONValue.parseGeneration(data)
        } catch {
            throw WireStreamDecoder.DecodeError.malformedStream("invalid generation frame")
        }
        guard case .array = json else {
            throw WireStreamDecoder.DecodeError.malformedStream("chunk is not array")
        }

        // The Playground routes by the second field of frame[4]. Its protobuf getter defaults to 0.
        let generationID: Int?
        if let metadata = json[FrameSlot.generation], case .array = metadata {
            let id = metadata[1]
            generationID = id?.intValue ?? id?.stringValue.flatMap { Int($0) } ?? 0
        } else {
            generationID = nil
        }
        if let generationID, let activeGenerationID, generationID != activeGenerationID {
            return nil
        }

        let candidate = json[FrameSlot.candidates].flatMap(decodeCandidate)
        let feedback = json[FrameSlot.promptFeedback].flatMap(decodePromptFeedback)
        if let generationID, activeGenerationID == nil {
            let hasCandidateOutput = candidate.map { !$0.parts.isEmpty || $0.finishReason != nil } ?? false
            guard hasCandidateOutput || feedback?.isBlocked == true else { return nil }
            activeGenerationID = generationID
        }

        let usage = json[FrameSlot.usage].flatMap(decodeUsage)
        let responseID = json[FrameSlot.responseID]?.stringValue.flatMap { $0.isEmpty ? nil : $0 }
        let rawCandidate = json[FrameSlot.candidates]?[0]
        let ratings = decodeRatings(rawCandidate?[4])
        let citations = decodeCitations(rawCandidate?[6])
        let hasCandidate = candidate != nil || !ratings.isEmpty || !citations.isEmpty
        guard hasCandidate || feedback != nil || usage != nil || responseID != nil else {
            return nil
        }

        return GeminiDecodedChunk(
            parts: candidate?.parts ?? [],
            finishReason: candidate?.finishReason,
            finishMessage: candidate?.finishMessage,
            promptFeedback: feedback,
            usageMetadata: usage,
            responseID: responseID,
            groundingMetadata: candidate?.grounding,
            hasCandidate: hasCandidate,
            continuationToken: candidate?.continuationToken,
            wireByteCount: data.count, ratings: ratings, citations: citations
        )
    }

    static func mergeChunks(_ chunks: [GeminiDecodedChunk], coalesceSignedTail: Bool = false) -> JSONValue {
        var merger = MakerSuiteChunkMerger(coalesceSignedTail: coalesceSignedTail)
        for chunk in chunks {
            merger.append(chunk)
        }
        return merger.buildJSONValue()
    }

    // Coalesce adjacent text-only parts sharing the same `thought` flag while preserving
    // non-text parts and thought-signature boundaries (OpenAI may join a signed tail for citation coordinates).
    static func appendMergedParts(
        _ parts: [GeminiPartDecoded], to output: inout [GeminiPartDecoded], coalesceSignedTail: Bool = false
    ) {
        for part in parts {
            guard canCoalesce(part, onto: output.last, coalesceSignedTail: coalesceSignedTail),
                  let text = part.text else {
                output.append(part)
                continue
            }
            let index = output.count - 1
            output[index].text?.append(contentsOf: text)
            if let signature = part.thoughtSignature, !signature.isEmpty {
                output[index].thoughtSignature = signature
            }
        }
    }

    static func canCoalesce(
        _ part: GeminiPartDecoded, onto last: GeminiPartDecoded?, coalesceSignedTail: Bool
    ) -> Bool {
        guard let last,
              part.isTextOnly,
              last.isTextOnly,
              part.thought == last.thought,
              last.thoughtSignature?.isEmpty != false,
              coalesceSignedTail || part.thoughtSignature?.isEmpty != false else {
            return false
        }
        return true
    }

    // MARK: - Helpers

    private static func decodeRatings(_ raw: JSONValue?) -> [JSONValue] {
        let categories = ["HARASSMENT", "HATE_SPEECH", "SEXUALLY_EXPLICIT", "DANGEROUS_CONTENT"]
        let probabilities = ["HARM_PROBABILITY_UNSPECIFIED", "NEGLIGIBLE", "LOW", "MEDIUM", "HIGH"]
        return (raw?.arrayValue ?? []).prefix(4).compactMap { entry in
            guard let category = entry[2]?.intValue, (7...10).contains(category),
                  let probability = entry[3]?.intValue, probabilities.indices.contains(probability) else { return nil }
            return .object(["category": .string("HARM_CATEGORY_" + categories[category - 7]),
                            "probability": .string(probabilities[probability])])
        }
    }

    private static func decodeCitations(_ raw: JSONValue?) -> [JSONValue] {
        (raw?[0]?.arrayValue ?? []).prefix(256).compactMap { entry in
            guard let uri = entry[2]?.stringValue, !uri.isEmpty, uri.utf8.count <= 8192 else { return nil }
            var fields: [String: JSONValue] = ["uri": .string(uri)]
            fields["startIndex"] = entry[0]?.int64Value.map(JSONValue.int)
            fields["endIndex"] = entry[1]?.int64Value.map(JSONValue.int)
            if let license = entry[3]?.stringValue, license.utf8.count <= 512 { fields["license"] = .string(license) }
            return .object(fields)
        }
    }

    private static func decodePromptFeedback(_ raw: JSONValue) -> GeminiPromptFeedback? {
        guard case .array(let fields) = raw, !fields.isEmpty,
              let code = fields[0].intValue, code >= 0 else {
            return nil
        }
        let reason = blockReasonName(code)
        let msg = fields.count > 2 ? (fields[2].stringValue ?? "") : ""
        return GeminiPromptFeedback(blockReason: reason, blockReasonMessage: msg, ratings: decodeRatings(raw[1]))
    }

    private static func decodeCandidate(_ raw: JSONValue) -> (
        parts: [GeminiPartDecoded], finishReason: String?, finishMessage: String?, grounding: GeminiGroundingMetadata?,
        continuationToken: String?
    )? {
        guard let candidate = raw[0], case .array(let fields) = candidate else { return nil }

        var parts: [GeminiPartDecoded] = []
        if fields.count > CandidateSlot.content,
           case .array(let content) = fields[CandidateSlot.content],
           !content.isEmpty,
           case .array(let rawParts) = content[0] {
            for item in rawParts {
                if let decoded = decodePart(item) {
                    parts.append(decoded)
                }
            }
        }

        var finishReason: String?
        if let code = candidate[CandidateSlot.finishReason]?.intValue, code > 0 {
            finishReason = finishReasonName(code)
        }
        let grounding = candidate[CandidateSlot.grounding].flatMap { GeminiGroundingMetadata(wire: $0) }
        let token = candidate[CandidateSlot.continuation]?.stringValue.flatMap { $0.isEmpty ? nil : $0 }
        guard !parts.isEmpty || finishReason != nil || grounding != nil || token != nil else { return nil }

        let finishMessage = candidate[CandidateSlot.finishMessage]?.stringValue.flatMap { $0.isEmpty ? nil : $0 }
        return (parts, finishReason, finishMessage, grounding, token)
    }

    private static func looksLikeContentBlock(_ raw: JSONValue) -> Bool {
        guard case .array(let fields) = raw, fields.count == 2 else { return false }
        guard case .array = fields[0], let role = fields[1].stringValue, !role.isEmpty else { return false }
        return true
    }

    private static func decodePart(_ raw: JSONValue) -> GeminiPartDecoded? {
        guard case .array(let part) = raw, !part.isEmpty else { return nil }
        if looksLikeContentBlock(raw) { return nil }

        let partSlots = MakerSuiteWireEncoder.PartSlot.self
        let current = raw[partSlots.thought]
        let thought = current?.intValue == 1 || current?.boolValue == true ||
            (current?.isNull != false && raw[partSlots.legacyThought]?.boolValue == true)

        let signature: String? = (part.count > partSlots.thoughtSignature)
            ? part[partSlots.thoughtSignature].stringValue
            : nil

        for slot in 25...26 where part.count > slot {
            let event = part[slot]
            guard let name = event[1]?.stringValue, !name.isEmpty else { continue }
            let payload = slot == 25 ? "args" : "response"
            var fields: [String: JSONValue] = ["toolType": .string(name.uppercased()), payload: decodeArgsValue(event[2] ?? .null)]
            fields["id"] = event[3]?.stringValue.map(JSONValue.string)
            return GeminiPartDecoded(thought: thought, thoughtSignature: signature,
                serverTool: .object([slot == 25 ? "toolCall" : "toolResponse": .object(fields)]))
        }
        if part.count > partSlots.inlineData,
           case .array(let inline) = part[partSlots.inlineData],
           inline.count >= 2 {
            let mime = inline[0].stringValue ?? ""
            let data = inline[1].stringValue ?? ""
            return GeminiPartDecoded(thought: thought, thoughtSignature: signature, inlineData: (mime, data))
        }

        if part.count > partSlots.functionCall,
           !part[partSlots.functionCall].isNull,
           let fc = decodeFunctionCall(part[partSlots.functionCall], thought: thought, signature: signature) {
            return fc
        }
        if part.count > partSlots.legacyFunctionCall,
           !part[partSlots.legacyFunctionCall].isNull,
           let fc = decodeFunctionCall(part[partSlots.legacyFunctionCall], thought: thought, signature: signature) {
            return fc
        }

        for slot in [partSlots.functionResponse, partSlots.legacyFunctionResponse] where part.count > slot {
            let fr = part[slot]
            guard let name = fr[0]?.stringValue, !name.isEmpty else { continue }
            let parts = (fr[7]?.arrayValue ?? []).compactMap { entry -> JSONValue? in
                guard let mime = entry[0]?[0]?.stringValue, let data = entry[0]?[1]?.stringValue else { return nil }
                return .object(["inlineData": .object(["mimeType": .string(mime), "data": .string(data)])])
            }
            let continuing = fr[3]?.boolValue ?? fr[3]?.intValue.map { $0 == 1 }
            return GeminiPartDecoded(thought: thought, thoughtSignature: signature,
                functionResponse: (fr[2]?.stringValue, name, decodeArgsValue(fr[1] ?? .null)),
                functionResponseParts: parts, willContinue: continuing)
        }

        if part.count > partSlots.fileData,
           case .array(let file) = part[partSlots.fileData],
           file.count >= 2 {
            let mime = file[0].stringValue ?? ""
            let uri = file[1].stringValue ?? ""
            return GeminiPartDecoded(thought: thought, thoughtSignature: signature, fileData: (mime, uri))
        }

        if part.count > partSlots.executableCode,
           case .array(let code) = part[partSlots.executableCode],
           code.count >= 2 {
            let lang = (code[0].intValue == 1) ? "PYTHON" : "LANGUAGE_UNSPECIFIED"
            let src = code[1].stringValue ?? ""
            return GeminiPartDecoded(thought: thought, thoughtSignature: signature, executableCode: (lang, src))
        }

        if part.count > partSlots.codeResult,
           case .array(let res) = part[partSlots.codeResult],
           res.count >= 2 {
            let code = res[0].intValue ?? 1
            let outcome: String
            switch code {
            case 2: outcome = "OUTCOME_FAILED"
            case 3: outcome = "OUTCOME_DEADLINE_EXCEEDED"
            default: outcome = "OUTCOME_OK"
            }
            let output = res[1].stringValue ?? ""
            return GeminiPartDecoded(thought: thought, thoughtSignature: signature, codeExecutionResult: (outcome, output))
        }

        let text = (part.count > partSlots.text) ? (part[partSlots.text].stringValue ?? "") : ""
        if text.isEmpty && (signature == nil || signature?.isEmpty == true) && !thought {
            return nil
        }
        return GeminiPartDecoded(text: text, thought: thought, thoughtSignature: signature)
    }

    private static func decodeFunctionCall(_ raw: JSONValue, thought: Bool, signature: String?) -> GeminiPartDecoded? {
        guard case .array(let call) = raw, let name = call.first?.stringValue, !name.isEmpty else { return nil }
        let args = call.count > 1 ? decodeArgsValue(call[1]) : .object([:])
        let id = (call.count > 2) ? call[2].stringValue : nil
        return GeminiPartDecoded(thought: thought, thoughtSignature: signature, functionCall: (id, name, args))
    }

    private static func decodeArgsValue(_ raw: JSONValue) -> JSONValue {
        guard case .array(let value) = raw else {
            return raw.isNull ? .object([:]) : raw
        }
        guard !value.isEmpty, case .array(let entries) = value[0] else {
            return .object([:])
        }
        var out: [String: JSONValue] = [:]
        for entry in entries {
            guard case .array(let pair) = entry, pair.count >= 2,
                  let key = pair[0].stringValue else { continue }
            out[key] = decodeScalar(pair[1])
        }
        return .object(out)
    }

    private static func decodeScalar(_ raw: JSONValue) -> JSONValue {
        guard case .array(let value) = raw else { return raw }
        if value.count == 1, value[0].intValue == 0 { return .null }
        if value.isEmpty { return .null }
        if value.count > 3 {
            if let flag = value[3].boolValue { return .bool(flag) }
            if let flag = value[3].intValue, flag == 0 || flag == 1 { return .bool(flag == 1) }
        }
        if value.count > 1 {
            switch value[1] {
            case .int, .uint, .double: return value[1]
            default: break
            }
        }
        if value.count > 2, let text = value[2].stringValue { return .string(text) }
        if value.count > 4, !value[4].isNull { return decodeArgsValue(value[4]) }
        if value.count > 5, let list = value[5].arrayValue {
            if list.isEmpty { return .array([]) }
            if let items = list.first?.arrayValue { return .array(items.map(decodeScalar)) }
        }
        return .null
    }

    private static func decodeUsage(_ raw: JSONValue) -> GeminiUsageMetadata? {
        guard case .array(let usage) = raw else { return nil }
        var meta = GeminiUsageMetadata()
        var hasAny = false
        func count(_ index: Int) -> Int {
            guard usage.indices.contains(index), let n = usage[index].protoIntValue else { return 0 }
            hasAny = true
            return max(0, n)
        }
        meta.promptTokenCount = count(0)
        meta.candidatesTokenCount = count(1)
        meta.totalTokenCount = count(2)
        meta.cachedContentTokenCount = count(3)
        meta.toolUsePromptTokenCount = count(7)
        meta.thoughtsTokenCount = count(9)
        for slot in GeminiUsageMetadata.detailFields.keys where slot < usage.count {
            for pair in usage[slot].arrayValue ?? [] {
                guard let code = pair[0]?.protoIntValue, code > 0, GeminiUsageMetadata.modalities.indices.contains(code),
                      let count = pair[1]?.protoIntValue, count >= 0 else { continue }
                meta.details[slot, default: [:]][code] = max(meta.details[slot]?[code] ?? 0, Int64(count))
                hasAny = true
            }
        }
        meta.totalTokenCount = meta.effectiveTotal
        return hasAny ? meta : nil
    }

    private static func blockReasonName(_ code: Int) -> String {
        switch code {
        case 0: return "BLOCK_REASON_UNSPECIFIED"
        case 1: return "SAFETY"
        case 2: return "OTHER"
        case 3: return "BLOCKLIST"
        case 4: return "PROHIBITED_CONTENT"
        case 5: return "IMAGE_SAFETY"
        default: return "UNKNOWN_BLOCK_REASON_\(code)"
        }
    }

    private static func finishReasonName(_ code: Int) -> String {
        switch code {
        case 1: return "STOP"
        case 2: return "MAX_TOKENS"
        case 3: return "SAFETY"
        case 4: return "RECITATION"
        case 5: return "OTHER"
        case 6: return "LANGUAGE"
        case 7: return "BLOCKLIST"
        case 8: return "PROHIBITED_CONTENT"
        case 9: return "SPII"
        case 10: return "MALFORMED_FUNCTION_CALL"
        case 11: return "IMAGE_SAFETY"
        case 12: return "UNEXPECTED_TOOL_CALL"
        case 13: return "TOO_MANY_TOOL_CALLS"
        case 14: return "IMAGE_PROHIBITED_CONTENT"
        case 15: return "IMAGE_OTHER"
        case 16: return "NO_IMAGE"
        case 17: return "IMAGE_RECITATION"
        case 18: return "MISSING_THOUGHT_SIGNATURE"
        case 22: return "CONTINUATION"
        default: return "UNKNOWN_FINISH_REASON_\(code)"
        }
    }

    static func isSafetyFinishReason(_ reason: String?) -> Bool {
        switch reason?.trimmingCharacters(in: .whitespacesAndNewlines).uppercased() {
        case "SAFETY", "RECITATION", "LANGUAGE", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII",
             "IMAGE_SAFETY", "IMAGE_PROHIBITED_CONTENT", "IMAGE_RECITATION", "ESCALATION", "MODEL_ARMOR":
            return true
        default:
            return false
        }
    }
}

struct MakerSuiteChunkMerger: Sendable {
    static let responseByteLimit = 64 * 1024 * 1024

    static func response(coalesceSignedTail: Bool, limit: Int = responseByteLimit) -> Self {
        Self(coalesceSignedTail: coalesceSignedTail, maxBytes: limit, maxParts: 65_536, fullResponse: true)
    }

    let coalesceSignedTail: Bool
    private let fullResponse: Bool
    private let maxBytes: Int?
    private let maxParts: Int?
    private var contentBytesUsed = 0
    private var scalarBytesUsed = 0
    private(set) var wasTruncated = false
    private(set) var hasAnyChunk = false

    private var bytesUsed: Int { contentBytesUsed + scalarBytesUsed }

    private(set) var parts: [GeminiPartDecoded] = []
    private var citationMediaWidths: [Int: Int] = [:]
    private(set) var finishReason: String?
    private(set) var finishMessage: String?
    private var responseID: String?
    private(set) var usage = GeminiUsageMetadata()
    private var hasUsage = false
    private(set) var feedback: GeminiPromptFeedback?
    private var ratings: [JSONValue] = []
    private var citations: [JSONValue] = []
    private var grounding = GeminiGroundingMetadata()

    init(coalesceSignedTail: Bool = false, maxBytes: Int? = nil, maxParts: Int? = nil, fullResponse: Bool = false) {
        self.fullResponse = fullResponse
        self.coalesceSignedTail = coalesceSignedTail
        self.maxBytes = maxBytes
        self.maxParts = maxParts
    }

    mutating func append(_ chunk: GeminiDecodedChunk) {
        hasAnyChunk = true
        let alreadyBlocked = feedback?.isBlocked == true || MakerSuiteWireDecoder.isSafetyFinishReason(finishReason)
        let prompt = alreadyBlocked && chunk.promptFeedback?.isBlocked != true ? nil : chunk.promptFeedback
        if fullResponse, let maxBytes {
            // Account for replaced metadata only once. The capture preview has its own field caps.
            func cost(_ fields: [JSONValue]) -> Int {
                fields.isEmpty ? 0 : Self.estimatedJSONBytes(.array(fields), limit: maxBytes + 1)
            }
            if !chunk.ratings.isEmpty { scalarBytesUsed += cost(chunk.ratings) - cost(ratings) }
            if let prompt {
                scalarBytesUsed += cost(prompt.ratings) - cost(feedback?.ratings ?? [])
            }
            if bytesUsed > maxBytes { wasTruncated = true; return }
        }
        if !chunk.ratings.isEmpty { ratings = chunk.ratings }
        for item in chunk.citations.prefix(256 - citations.count) {
            if let maxBytes {
                let cost = Self.estimatedJSONBytes(item, limit: maxBytes + 1)
                guard cost <= maxBytes - bytesUsed else { wasTruncated = true; break }
                contentBytesUsed += cost
            }
            citations.append(item)
        }
        if let prompt {
            setPromptFeedback(prompt)
        }
        if chunk.hasCandidate {
            if !wasTruncated {
                appendParts(chunk.parts)
            }
            if !alreadyBlocked || MakerSuiteWireDecoder.isSafetyFinishReason(chunk.finishReason) {
                if let r = chunk.finishReason, !r.isEmpty {
                    finishReason = boundedScalar(replacing: finishReason, with: r, fieldLimit: 128)
                }
                if let m = chunk.finishMessage, !m.isEmpty {
                    finishMessage = boundedScalar(replacing: finishMessage, with: m, fieldLimit: 1_024)
                }
            }
        }
        if let metadata = chunk.groundingMetadata {
            if let maxBytes {
                if !wasTruncated {
                    let cost = metadata.estimatedByteCount
                    if bytesUsed + cost <= maxBytes {
                        grounding.merge(metadata)
                        contentBytesUsed += cost
                    } else {
                        wasTruncated = true
                    }
                }
            } else {
                grounding.merge(metadata)
            }
        }
        if let u = chunk.usageMetadata {
            hasUsage = true
            usage.mergeCumulative(u)
        }
        if responseID == nil, let rid = chunk.responseID, !rid.isEmpty {
            responseID = boundedScalar(replacing: responseID, with: rid, fieldLimit: 256)
        }
    }

    private mutating func boundedScalar(replacing current: String?, with incoming: String, fieldLimit: Int) -> String? {
        guard let maxBytes else {
            return incoming
        }
        let previousCost = current?.utf8.count ?? 0
        if fullResponse {
            scalarBytesUsed += incoming.utf8.count - previousCost
            if bytesUsed > maxBytes { wasTruncated = true }
            return incoming
        }
        let cap = min(fieldLimit, max(0, maxBytes))
        let bounded: String
        if incoming.utf8.count > cap {
            bounded = CaptureText.decodePrefix(incoming.utf8.prefix(cap))
            wasTruncated = true
        } else {
            bounded = incoming
        }
        let newCost = bounded.utf8.count
        let remainingForThisField = max(0, maxBytes - (bytesUsed - previousCost))
        if newCost <= remainingForThisField {
            scalarBytesUsed = scalarBytesUsed - previousCost + newCost
            return bounded
        } else if cap > 0 && previousCost == 0 {
            // Keep a short bounded prefix when content already saturated the budget so finishReason/responseID survive.
            let emergencyCap = min(cap, 128)
            let trimmed = incoming.utf8.count > emergencyCap
                ? CaptureText.decodePrefix(incoming.utf8.prefix(emergencyCap))
                : bounded
            if trimmed.utf8.count < incoming.utf8.count { wasTruncated = true }
            scalarBytesUsed += trimmed.utf8.count
            return trimmed
        } else if newCost < previousCost {
            scalarBytesUsed = scalarBytesUsed - previousCost + newCost
            return bounded
        } else {
            wasTruncated = true
            return current
        }
    }

    private mutating func setPromptFeedback(_ incoming: GeminiPromptFeedback) {
        guard let maxBytes else {
            feedback = incoming
            return
        }
        let previousCost = feedback.map { $0.blockReason.utf8.count + $0.blockReasonMessage.utf8.count } ?? 0
        if fullResponse {
            scalarBytesUsed += incoming.blockReason.utf8.count + incoming.blockReasonMessage.utf8.count - previousCost
            if bytesUsed > maxBytes { wasTruncated = true }
            feedback = incoming
            return
        }
        let reasonCap = min(128, max(0, maxBytes))
        let messageCap = min(1_024, max(0, maxBytes))
        var reason = incoming.blockReason
        var message = incoming.blockReasonMessage
        if reason.utf8.count > reasonCap {
            reason = CaptureText.decodePrefix(reason.utf8.prefix(reasonCap))
            wasTruncated = true
        }
        if message.utf8.count > messageCap {
            message = CaptureText.decodePrefix(message.utf8.prefix(messageCap))
            wasTruncated = true
        }
        let remaining = max(0, maxBytes - (bytesUsed - previousCost))
        if reason.utf8.count + message.utf8.count > remaining {
            let allowedMessage = max(0, remaining - reason.utf8.count)
            if message.utf8.count > allowedMessage {
                message = CaptureText.decodePrefix(message.utf8.prefix(allowedMessage))
                wasTruncated = true
            }
        }
        let newCost = reason.utf8.count + message.utf8.count
        scalarBytesUsed = scalarBytesUsed - previousCost + newCost
        feedback = GeminiPromptFeedback(blockReason: reason, blockReasonMessage: message, ratings: incoming.ratings)
    }

    func buildJSONValue() -> JSONValue {
        GeminiDecodedChunk(
            parts: parts,
            finishReason: finishReason,
            finishMessage: finishMessage,
            promptFeedback: feedback,
            usageMetadata: hasUsage ? usage : nil,
            responseID: responseID,
            hasCandidate: true, ratings: ratings, citations: citations
        ).toGeminiJSONValue(grounding: grounding.toJSONValue())
    }

    // Only the visible text and the part boundaries affect OpenAI citation coordinates.
    mutating func appendCitationContext(_ chunk: GeminiDecodedChunk, mediaWidth: (GeminiPartDecoded) -> Int = { _ in 0 }) {
        for part in chunk.parts {
            let marker = part.thoughtSignature?.isEmpty == false ? "1" : nil
            let visible = part.isTextOnly ? (part.thought ? "" : part.text) : nil
            if !part.isTextOnly {
                let width = mediaWidth(part)
                if width > 0 { citationMediaWidths[parts.count] = width }
            }
            appendParts([GeminiPartDecoded(text: visible, thought: part.thought, thoughtSignature: marker)])
            if wasTruncated { return }
        }
        if let source = chunk.groundingMetadata {
            contentBytesUsed += source.estimatedByteCount
            if let maxBytes, bytesUsed > maxBytes { wasTruncated = true; return }
            grounding.merge(source)
        }
    }

    func citationMetadata(forPart index: Int) -> JSONValue? {
        guard !wasTruncated, parts.indices.contains(index) else { return nil }
        return grounding.metadata(forPart: index)
    }

    func citationAnnotations(_ render: (JSONValue, [JSONValue], [Int: Int]) -> [JSONValue]) -> [JSONValue] {
        guard !wasTruncated, let metadata = grounding.toJSONValue() else { return [] }
        return render(metadata, parts.map { $0.toJSONValue() }, citationMediaWidths)
    }

    private mutating func appendParts(_ incoming: [GeminiPartDecoded]) {
        for part in incoming {
            if MakerSuiteWireDecoder.canCoalesce(part, onto: parts.last, coalesceSignedTail: coalesceSignedTail),
               let text = part.text {
                let deltaCost = text.utf8.count + (part.thoughtSignature?.utf8.count ?? 0)
                if let maxBytes, bytesUsed + deltaCost > maxBytes {
                    wasTruncated = true
                    return
                }
                let index = parts.count - 1
                parts[index].text?.append(contentsOf: text)
                if let signature = part.thoughtSignature, !signature.isEmpty {
                    parts[index].thoughtSignature = signature
                }
                contentBytesUsed += deltaCost
            } else {
                let partCost = Self.estimatedByteCost(of: part, limit: (maxBytes ?? Self.responseByteLimit) + 1)
                if (maxParts != nil && parts.count >= maxParts!) || (maxBytes != nil && bytesUsed + partCost > maxBytes!) {
                    wasTruncated = true
                    return
                }
                parts.append(part)
                contentBytesUsed += partCost
            }
        }
    }

    private static func estimatedByteCost(of part: GeminiPartDecoded, limit: Int) -> Int {
        var cost = 32
        if let text = part.text { cost += text.utf8.count }
        if let sig = part.thoughtSignature { cost += sig.utf8.count }
        if let inline = part.inlineData { cost += inline.mimeType.utf8.count + inline.data.utf8.count }
        if let file = part.fileData { cost += file.mimeType.utf8.count + file.fileUri.utf8.count }
        if let fc = part.functionCall {
            cost += (fc.id?.utf8.count ?? 0) + fc.name.utf8.count + estimatedJSONBytes(fc.args, limit: limit)
        }
        if let server = part.serverTool { cost += estimatedJSONBytes(server, limit: limit) }
        for item in part.functionResponseParts { cost += estimatedJSONBytes(item, limit: limit) }
        if let fr = part.functionResponse {
            cost += (fr.id?.utf8.count ?? 0) + fr.name.utf8.count + estimatedJSONBytes(fr.response, limit: limit)
        }
        if let code = part.executableCode { cost += code.language.utf8.count + code.code.utf8.count }
        if let res = part.codeExecutionResult { cost += res.outcome.utf8.count + res.output.utf8.count }
        return cost
    }

    static func estimatedJSONBytes(_ value: JSONValue, limit: Int, depth: Int = 0) -> Int {
        guard depth < 64 else { return limit }
        switch value {
        case .null: return 4
        case .bool: return 5
        case .int: return 12
        case .uint: return 20
        case .double: return 16
        case .string(let s): return s.utf8.count + 2
        case .array(let items):
            var total = 2
            for item in items {
                total += estimatedJSONBytes(item, limit: limit, depth: depth + 1) + 1
                if total >= limit { return limit }
            }
            return total
        case .object(let dict):
            var total = 2
            for (k, v) in dict {
                total += k.utf8.count + 4 + estimatedJSONBytes(v, limit: limit, depth: depth + 1)
                if total >= limit { return limit }
            }
            return total
        }
    }
}
