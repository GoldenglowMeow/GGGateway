import Foundation

/// Only used for previously generated tool calls. Count repairs without logging the arguments.
struct ToolArgumentRecovery {
    private(set) var repaired = 0
    private(set) var discarded = 0

    mutating func parse(_ value: JSONValue?) -> JSONValue {
        guard let value, !value.isNull else { return .object([:]) }
        if case .object = value { return value }
        if let raw = value.stringValue?.trimmingCharacters(in: .whitespacesAndNewlines) {
            if raw.isEmpty { return .object([:]) }
            let parsed = try? JSONValue.parse(raw)
            if let parsed, case .object = parsed {
                // Foundation accepts trailing commas on some OS versions.
                // Count the same recovery even if the decoder did it for us.
                if Self.hasTrailingComma(raw) { repaired += 1 }
                return parsed
            }
            if raw.utf8.count <= 1_048_576,
               let fixed = Self.closeObject(parsed?.stringValue?.trimmingCharacters(in: .whitespacesAndNewlines) ?? raw),
               let result = try? JSONValue.parse(fixed), case .object = result {
                repaired += 1
                return result
            }
        }
        discarded += 1
        return .object([:])
    }

    // Called only for a successfully decoded object. Ignore punctuation in
    // quoted strings, including escaped quotes and backslashes.
    private static func hasTrailingComma(_ raw: String) -> Bool {
        guard raw.utf8.contains(44) else { return false }
        var quoted = false, escaped = false, comma = false
        for byte in raw.utf8 {
            if quoted {
                if escaped { escaped = false }
                else if byte == 92 { escaped = true }
                else if byte == 34 { quoted = false }
            } else {
                switch byte {
                case 9, 10, 13, 32: continue
                case 34: quoted = true
                case 93, 125: if comma { return true }
                default: break
                }
                comma = byte == 44
            }
        }
        return false
    }

    // Close containers only. Incomplete strings and mismatched closers cannot be inferred.
    private static func closeObject(_ raw: String) -> Data? {
        guard raw.utf8.first == 123 else { return nil }
        var out = Data(capacity: raw.utf8.count)
        var stack = [UInt8]()
        var quoted = false, escaped = false
        var last: Int?
        for byte in raw.utf8 {
            if quoted {
                if escaped { escaped = false }
                else if byte == 92 { escaped = true }
                else if byte == 34 { quoted = false }
            } else {
                switch byte {
                case 34: quoted = true
                case 44:
                    guard let last, ![91, 123, 58, 44].contains(out[last]) else { return nil }
                case 91, 123:
                    guard stack.count < 128 else { return nil }
                    stack.append(byte == 91 ? 93 : 125)
                case 93, 125:
                    guard stack.popLast() == byte else { return nil }
                    if let last, out[last] == 44 { out.count = last }
                case 9, 10, 13, 32:
                    out.append(byte)
                    continue
                default: break
                }
            }
            last = out.count
            out.append(byte)
        }
        guard !quoted else { return nil }
        if !stack.isEmpty, let last, out[last] == 44 { out.count = last }
        out.append(contentsOf: stack.reversed())
        return out
    }
}
