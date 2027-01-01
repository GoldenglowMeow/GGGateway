import Combine
import Foundation

struct ReplayMetadata: Codable, Equatable, Sendable {
    let keyID: String
    let keyVersion: String
    let delivery: RequestRecord.Delivery
    let complete: Bool
    let hasTools: Bool

    // Only the presence of a non-null error matters. Skip the potentially
    // large output and tool arguments repeated in the terminal snapshot.
    private struct EndEvent: Decodable {
        struct Failure: Decodable {}
        struct Outcome: Decodable {
            let status: String
            let error: Failure?
        }
        let response: Outcome?
        let interaction: Outcome?
        let error: Failure?
    }

    private static func accepted(_ status: String?, for kind: APIProtocolKind) -> Bool {
        status == "completed" || status == "incomplete" || (kind == .interactions && status == "requires_action")
    }

    private static func hasStreamEnd(_ raw: String, kind: APIProtocolKind) -> Bool {
        if kind == .interactions && !raw.hasSuffix("data: [DONE]\n\n") { return false }
        // The gateway writes one data line per named event. Walk the UTF-8
        // view so the deltas are neither split into an array nor decoded.
        var bytes = raw.utf8[...]
        var found = false
        while let end = bytes.firstIndex(of: 10) {
            let line = bytes[..<end]
            bytes = bytes[bytes.index(after: end)...]
            guard line.starts(with: "event: ".utf8) else { continue }
            let name = String(decoding: line.dropFirst(7), as: UTF8.self)
            switch name {
            case "error", "response.failed": return false
            case "response.completed", "response.incomplete", "interaction.completed": break
            default: continue
            }
            guard !found, bytes.starts(with: "data: ".utf8), let next = bytes.firstIndex(of: 10),
                  let event = try? JSONDecoder().decode(EndEvent.self, from: Data(bytes[..<next].dropFirst(6))),
                  event.error == nil,
                  let result = kind == .responses ? event.response : event.interaction,
                  result.error == nil, accepted(result.status, for: kind),
                  name == (kind == .responses ? "response." + result.status : "interaction.completed")
            else { return false }
            found = true
            bytes = bytes[bytes.index(after: next)...]
        }
        return found
    }

    // The writer knows the final status. On read, validate the saved payload
    // itself so an HTTP 200 carrying a failed generation cannot be replayed.
    static func isComplete(_ raw: String, protocolKind kind: APIProtocolKind,
                           delivery: RequestRecord.Delivery, finish: String? = nil) -> Bool {
        guard !raw.isEmpty, kind != .debug, finish != "failed" else { return false }
        let finish = kind == .gemini ? GeminiPromptFeedback.effectiveReason(finish) : finish
        typealias Frame = [String: Any]
        func terminal(_ frame: Frame) -> Bool {
            if let error = frame["error"], !(error is NSNull) { return false }
            switch kind {
            case .gemini:
                let end = (frame["candidates"] as? [Frame])?.first?["finishReason"] as? String
                let block = (frame["promptFeedback"] as? Frame)?["blockReason"] as? String
                return end?.isEmpty == false || GeminiPromptFeedback.effectiveReason(block) != nil
            case .openAI:
                let end = (frame["choices"] as? [Frame])?.first?["finish_reason"] as? String
                return end?.isEmpty == false
            case .responses, .interactions: return accepted(frame["status"] as? String, for: kind)
            case .debug: return false
            }
        }
        switch delivery {
        case .sync:
            guard raw.first == "{", raw.last == "}" else { return false }
            if let finish, !finish.isEmpty {
                return kind == .openAI || kind == .gemini || accepted(finish, for: kind)
            }
            guard let obj = try? JSONSerialization.jsonObject(with: Data(raw.utf8)) as? Frame else { return false }
            return terminal(obj)
        case .sse:
            guard raw.hasSuffix("\n\n") else { return false }
            switch kind {
            case .responses, .interactions:
                return hasStreamEnd(raw, kind: kind)
            case .openAI, .gemini:
                guard kind == .gemini || raw.hasSuffix("data: [DONE]\n\n") else { return false }
                if finish?.isEmpty == false { return true }
                var found = false
                raw.enumerateLines { line, stop in
                    guard line.hasPrefix("data: "),
                          line.contains("\"finishReason\"") || line.contains("\"blockReason\"") || (line.contains("\"finish_reason\"") && !line.contains("\"finish_reason\":null")),
                          let frame = try? JSONSerialization.jsonObject(with: Data(line.dropFirst(6).utf8)) as? Frame else { return }
                    found = terminal(frame)
                    stop = found
                }
                return found
            case .debug: return false
            }
        case .jsonStream:
            guard kind == .gemini, raw.hasPrefix("[{"), raw.hasSuffix("}]") else { return false }
            if finish?.isEmpty == false { return true }
            guard let frames = try? JSONSerialization.jsonObject(with: Data(raw.utf8)) as? [Frame] else { return false }
            return frames.contains(where: terminal)
        }
    }
}

struct ReplaySelection: Identifiable, Sendable {
    let id = UUID()
    let source: RawCaptureSummary
    var keyName: String
    var expires: ContinuousClock.Instant = .now + .seconds(300)
    var replaces: UUID?
    var excerpt = ""
}

enum ReplayError: String, LocalizedError {
    case unavailable = "原记录已过期或不存在"
    case invalid = "响应已截断或格式不完整，无法回放"
    case key = "原 API Key 已停用、删除或更换"
    case changed = "待回放响应已变更，请重新确认"
    case stopped = "请先启动服务"
    var errorDescription: String? { rawValue }
}

extension RawCaptureEntry {
    func replayBody(for source: RawCaptureSummary) throws -> String {
        guard id == source.id, invocationID == source.invocationID, category == .chat, model == source.model,
              protocolKind == source.protocolKind, let replay, replay == source.replay,
              replay.complete, httpStatus == 200 || httpStatus == 499 else { throw ReplayError.invalid }
        let raw = clientRawResponse
        guard let kind = APIProtocolKind(rawValue: protocolKind),
              ReplayMetadata.isComplete(raw, protocolKind: kind, delivery: replay.delivery) else { throw ReplayError.invalid }
        switch replay.delivery {
        case .sync: return raw
        case .sse: return raw.replacingOccurrences(of: ": keepalive\n\n", with: "")
        case .jsonStream:
            var frames = GeminiStreamFrames(sse: false)
            let pulse = String(frames.heartbeat().dropFirst())
            guard raw.contains(pulse) else { return raw }
            return Self.removingPulses(pulse, from: raw)
        }
    }

    // Only strip whole array elements. A tool argument can itself contain
    // identical JSON. Keep the remaining wire bytes, including number precision.
    private static func removingPulses(_ pulse: String, from raw: String) -> String {
        let bytes = raw.utf8.dropFirst().dropLast()
        var start = bytes.startIndex, depth = 0
        var inString = false, escaped = false
        var result = Data([UInt8(ascii: "[")])
        func keepFrame(until end: String.Index) {
            let frame = bytes[start..<end]
            guard !frame.elementsEqual(pulse.utf8) else { return }
            if result.count > 1 { result.append(UInt8(ascii: ",")) }
            result.append(contentsOf: frame)
        }
        // isComplete already validated the JSON and its terminal frame.
        for index in bytes.indices {
            let byte = bytes[index]
            if escaped { escaped = false; continue }
            if inString && byte == UInt8(ascii: "\\") { escaped = true; continue }
            if byte == UInt8(ascii: "\"") { inString.toggle(); continue }
            if inString { continue }
            switch byte {
            case UInt8(ascii: "{"), UInt8(ascii: "["): depth += 1
            case UInt8(ascii: "}"), UInt8(ascii: "]"): depth -= 1
            case UInt8(ascii: ",") where depth == 0:
                keepFrame(until: index)
                start = bytes.index(after: index)
            default: break
            }
        }
        keepFrame(until: bytes.endIndex)
        result.append(UInt8(ascii: "]"))
        return String(decoding: result, as: UTF8.self)
    }

    func replayExcerpt() -> String {
        var result = ""
        func read(_ item: Any, _ depth: Int = 0) {
            guard result.count < 100, depth < 20 else { return }
            if let text = item as? String { result += text.prefix(100 - result.count) }
            else if let list = item as? [Any] {
                for value in list {
                    read(value, depth + 1)
                    if result.count >= 100 { break }
                }
            } else if let obj = item as? [String: Any], obj["thought"] as? Bool != true {
                switch obj["type"] as? String {
                case "reasoning", "thought", "function_call", "function_result", "function_response", "code_execution_result": return
                default: break
                }
                for key in ["text", "content", "message", "choices", "candidates", "parts", "output", "steps", "delta"] {
                    if let value = obj[key] { read(value, depth + 1) }
                }
            }
        }
        func parse(_ json: String) {
            if let obj = try? JSONSerialization.jsonObject(with: Data(json.utf8)) { read(obj) }
        }
        parse(clientMergedResponse)
        if result.isEmpty {
            if replay?.delivery == .sse {
                var event = ""
                clientRawResponse.enumerateLines { line, stop in
                    if line.hasPrefix("event: ") { event = String(line.dropFirst(7)); return }
                    guard line.hasPrefix("data: ") else { return }
                    if event.isEmpty {
                        parse(String(line.dropFirst(6)))
                    } else if event == "response.output_text.delta" || event == "step.delta",
                              let frame = try? JSONSerialization.jsonObject(with: Data(line.dropFirst(6).utf8)) as? [String: Any] {
                        if let text = frame["delta"] as? String { read(text) }
                        else if let delta = frame["delta"] as? [String: Any], delta["type"] as? String == "text" { read(delta) }
                    }
                    stop = result.count >= 100
                }
            } else { parse(clientRawResponse) }
        }
        return result.trimmingCharacters(in: .whitespacesAndNewlines)
    }
}

@MainActor
final class ResponseReplay: ObservableObject {
    @Published private(set) var pending: ReplaySelection?
    private var expiry: Task<Void, Never>?
    private var retention: AnyCancellable?
    private var policy: AnyCancellable?
    private var keys: [LocalAccessKey] = []
    private var running = false
    private let captures: RawTrafficStore
    private let now: () -> Date

    init(captures: RawTrafficStore = .shared, now: @escaping () -> Date = { Date() }) {
        self.captures = captures
        self.now = now
    }

    private func lifetime(_ source: RawCaptureSummary) -> TimeInterval {
        source.createdAt.addingTimeInterval(captures.captureLifetime).timeIntervalSince(now())
    }

    private func schedule(_ item: ReplaySelection) {
        expiry?.cancel()
        expiry = Task { [weak self] in
            do { try await Task.sleep(until: item.expires, clock: .continuous) } catch { return }
            self?.cancel(item.id)
        }
    }

    private func refreshExpiry() {
        guard var item = pending else { return }
        let remaining = lifetime(item.source)
        guard remaining > 0 else { cancel(item.id); return }
        let end = ContinuousClock.now + .seconds(remaining)
        if end < item.expires {
            item.expires = end
            pending = item
            schedule(item)
        }
    }

    func update(running: Bool, keys: [LocalAccessKey]) {
        self.running = running
        self.keys = keys
        guard let item = pending else { return }
        guard let name = try? owner(item.source) else { cancel(item.id); return }
        if name != item.keyName { pending?.keyName = name }
    }

    private func owner(_ source: RawCaptureSummary) throws -> String {
        guard running else { throw ReplayError.stopped }
        guard lifetime(source) > 0 else { throw ReplayError.unavailable }
        guard source.category == .chat, source.invocationID != nil, let meta = source.replay, meta.complete
            else { throw ReplayError.invalid }
        guard let key = keys.first(where: { $0.id == meta.keyID && $0.enabled && ($0.version ?? $0.id) == meta.keyVersion })
            else { throw ReplayError.key }
        return key.name
    }

    func isAvailable(_ source: RawCaptureSummary) -> Bool { (try? owner(source)) != nil }

    func preview(_ source: RawCaptureSummary) async throws -> ReplaySelection {
        _ = try owner(source)
        guard let entry = await captures.loadPreview(id: source.id) else { throw ReplayError.unavailable }
        let excerpt = try await Task.detached(priority: .userInitiated) {
            _ = try entry.replayBody(for: source)
            return entry.replayExcerpt()
        }.value
        let name = try owner(source)
        return ReplaySelection(source: source, keyName: name, expires: .now + .seconds(min(300, lifetime(source))),
                               replaces: pending?.id, excerpt: excerpt)
    }

    func arm(_ preview: ReplaySelection) throws {
        guard preview.replaces == pending?.id else { throw ReplayError.changed }
        guard captures.summaries.contains(where: { $0.id == preview.source.id }) else { throw ReplayError.unavailable }
        let name = try owner(preview.source)
        let next = ReplaySelection(source: preview.source, keyName: name,
                                   expires: .now + .seconds(min(300, lifetime(preview.source))))
        if let old = pending { cancel(old.id) }
        pending = next
        schedule(next)
        policy = captures.$captureLifetime.sink { [weak self] _ in
            Task { @MainActor in self?.refreshExpiry() }
        }
        retention = captures.$summaries.sink { [weak self] summaries in
            if !summaries.contains(where: { $0.id == next.source.id }) {
                Task { @MainActor in self?.cancel(next.id) }
            }
        }
    }

    func cancel(_ token: UUID) {
        guard pending?.id == token else { return }
        expiry?.cancel()
        expiry = nil
        retention = nil
        policy = nil
        pending = nil
    }

    func match(_ record: RequestRecord, version: String?) -> ReplaySelection? {
        guard let item = pending else { return nil }
        guard item.expires > .now, isAvailable(item.source) else { cancel(item.id); return nil }
        guard let meta = item.source.replay, meta.keyID == record.apiKeyID, version == meta.keyVersion,
              record.delivery == meta.delivery, record.model == item.source.model,
              record.protocolKind.rawValue == item.source.protocolKind else { return nil }
        return item
    }

    func claim(_ token: UUID, record: RequestRecord, version: String?) -> RawCaptureSummary? {
        guard let item = match(record, version: version), item.id == token else { return nil }
        cancel(token)
        return item.source
    }
}
