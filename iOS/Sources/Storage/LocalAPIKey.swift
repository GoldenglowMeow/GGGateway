import Foundation

struct LocalAccessKey: Codable, Hashable, Identifiable, Sendable {
    let id: String
    var name: String
    var value: String
    var enabled: Bool
    var version: String?

    static let defaultName = "默认 API Key"
    static let unknownID = "@unknown"
    static let deletedID = "@deleted"
    static let local = LocalAccessKey(id: "@local", name: "本机免密", value: "", enabled: false)

    init(id: String = UUID().uuidString, name: String, value: String = LocalAPIKey.generate(), enabled: Bool = true) {
        self.id = id
        self.name = name
        self.value = value
        self.enabled = enabled
    }

    static func problem(_ keys: [Self], required: Bool) -> String? {
        if (required || !keys.isEmpty) && !keys.contains(where: \.enabled) { return "请至少保留一个已启用的 API Key" }
        var ids = Set<String>(), names = Set<String>(), values = Set<String>()
        for key in keys {
            guard !key.id.isEmpty, !key.id.hasPrefix("@"), ids.insert(key.id).inserted else { return "API Key 配置无效" }
            guard !key.name.isEmpty, LocalAPIKey.normalized(key.name) == key.name, key.name.utf8.count <= 120,
                  !["本机免密", "未记录", "已删除的 API Key"].contains(key.name) else { return "请检查 API Key 名称" }
            guard !key.value.isEmpty, LocalAPIKey.isValid(key.value) else { return "API Key 只能使用英文字母、数字和英文符号" }
            guard names.insert(key.name).inserted, values.insert(key.value).inserted else { return "API Key 或名称已存在" }
        }
        return names.isDisjoint(with: values) ? nil : "请勿将 API Key 用作名称"
    }
}

extension Array where Element == LocalAccessKey {
    func enabledKeyOrFirst(_ preferredID: String) -> LocalAccessKey? {
        first { $0.enabled && $0.id == preferredID } ?? first(where: \.enabled)
    }

    func matchingKey(_ candidate: String?) -> LocalAccessKey? {
        guard let candidate, !candidate.isEmpty else { return nil }
        let bytes = [UInt8](LocalAPIKey.normalized(candidate).utf8)
        return first { $0.enabled && LocalAPIKey.matchesBytes($0.value, bytes) }
    }
}

enum LocalAPIKey {
    static func normalized(_ key: String) -> String {
        key.components(separatedBy: .controlCharacters).joined()
            .trimmingCharacters(in: .whitespacesAndNewlines)
    }

    static func isValid(_ key: String) -> Bool {
        key.utf8.allSatisfy { (0x21...0x7E).contains($0) }
    }

    static func matches(_ expected: String, candidate: String?) -> Bool {
        guard let candidate else { return false }
        return matchesBytes(normalized(expected), Array(normalized(candidate).utf8))
    }

    fileprivate static func matchesBytes(_ expected: String, _ rhs: [UInt8]) -> Bool {
        guard !expected.isEmpty, isValid(expected) else { return false }
        let lhs = Array(expected.utf8)
        guard lhs.count == rhs.count else { return false }
        var diff: UInt8 = 0
        for i in 0..<lhs.count {
            diff |= lhs[i] ^ rhs[i]
        }
        return diff == 0
    }

    static func generate() -> String {
        let alphabet = Array("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789".utf8)
        var random = SystemRandomNumberGenerator()
        var suffix: [UInt8]
        repeat {
            suffix = (0..<32).map { _ in alphabet[Int.random(in: alphabet.indices, using: &random)] }
        } while !suffix.contains(where: { (65...90).contains($0) })
            || !suffix.contains(where: { (97...122).contains($0) })
            || !suffix.contains(where: { (48...57).contains($0) })
        return "gemini-" + String(decoding: suffix, as: UTF8.self)
    }
}
