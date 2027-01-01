import Foundation

// Intersect raw tool parameters before filtering unsupported keywords or
// converting enum values to wire strings. Keep the entire group on failure.
struct ToolAllOf {
    typealias Node = [String: JSONValue]
    var work: Int
    let maxDepth: Int

    mutating func fold(_ node: Node, branches: [JSONValue], depth: Int) -> Node? {
        guard !branches.isEmpty, branches.count <= work, depth < maxDepth else { return nil }
        var parent = node
        parent.removeValue(forKey: "allOf")
        // A single reference wrapped for a description needs no intersection.
        if branches.count == 1, parent.keys.allSatisfy(Self.annotations.contains) {
            return branches[0].objectValue?.merging(parent) { _, local in local }
        }
        var parts = [parent]
        for branch in branches {
            guard let child = branch.objectValue else { return nil }
            parts.append(child)
        }
        return intersect(parts, depth: depth)
    }

    private static let annotations: Set<String> = ["description", "title", "$schema", "$defs", "definitions"]
    private static let bounds = [
        ("minimum", "maximum"), ("minItems", "maxItems"),
        ("minLength", "maxLength"), ("minProperties", "maxProperties")
    ]

    private mutating func intersect(_ parts: [Node], depth: Int) -> Node? {
        if parts.count == 1 { return parts.first }
        guard depth < maxDepth, parts.count <= work else { return nil }
        work -= parts.count
        var out: Node = [:]
        var fields: [String: [Node]] = [:]
        var items: [Node] = []
        var names: [String: [JSONValue]] = [:]
        for part in parts {
            for (key, field) in part {
                switch key {
                case "type":
                    guard let kind = field.stringValue?.trimmingCharacters(in: .whitespacesAndNewlines).uppercased(),
                          !kind.isEmpty, kind != "NULL", out[key] == nil || out[key] == .string(kind) else { return nil }
                    out[key] = .string(kind)
                case "properties":
                    guard let props = field.objectValue, props.count <= work else { return nil }
                    work -= props.count
                    for (name, value) in props {
                        guard let child = value.objectValue else { return nil }
                        fields[name, default: []].append(child)
                    }
                    out[key] = .object([:])
                case "items":
                    guard let child = field.objectValue else { return nil }
                    items.append(child)
                case "required", "propertyOrdering":
                    names[key, default: []].append(contentsOf: field.arrayValue ?? [])
                case "minimum", "maximum", "minLength", "maxLength", "minItems", "maxItems", "minProperties", "maxProperties":
                    guard let n = field.doubleValue, abs(n) < 9_007_199_254_740_992 else { return nil }
                    if let old = out[key]?.doubleValue, key.hasPrefix("min") ? n <= old : n >= old { continue }
                    out[key] = field
                case "const", "enum":
                    let values = key == "const" ? [field] : (field.arrayValue ?? [])
                    guard !values.isEmpty, values.count <= work,
                          values.allSatisfy({ !$0.isNull && $0.objectValue == nil && $0.arrayValue == nil }) else { return nil }
                    work -= values.count
                    if let previous = out["enum"]?.arrayValue {
                        let keys = Set(values.map(Self.literalKey))
                        let common = previous.filter { keys.contains(Self.literalKey($0)) }
                        guard !common.isEmpty else { return nil }
                        out["enum"] = .array(common)
                    } else { out["enum"] = .array(values) }
                case "description", "format", "pattern", "title", "$schema":
                    guard field.stringValue != nil, out[key] == nil || out[key] == field else { return nil }
                    out[key] = field
                case "$defs", "definitions", "example":
                    guard out[key] == nil else { return nil }
                    out[key] = field
                default: return nil
                }
            }
        }
        for (min, max) in Self.bounds {
            if let lo = out[min]?.doubleValue, let hi = out[max]?.doubleValue, lo > hi { return nil }
        }
        if let type = out["type"]?.stringValue, let values = out["enum"]?.arrayValue {
            for literal in values {
                let kind = GeminiToolSchemaCleaner.literalType(literal)
                guard kind == type || (type == "NUMBER" && kind == "INTEGER") else { return nil }
            }
        }
        for (key, values) in names {
            var seen = Set<String>()
            out[key] = .array(values.filter { value in
                guard let name = value.stringValue else { return false }
                return seen.insert(name).inserted
            })
        }
        if !fields.isEmpty {
            var merged: Node = [:]
            for (name, children) in fields {
                guard let child = intersect(children, depth: depth + 1) else { return nil }
                merged[name] = .object(child)
            }
            out["properties"] = .object(merged)
        }
        if !items.isEmpty {
            guard let child = intersect(items, depth: depth + 1) else { return nil }
            out["items"] = .object(child)
        }
        if out["type"] == nil && out["enum"] == nil {
            if out["minimum"] != nil || out["maximum"] != nil { out["type"] = .string("NUMBER") }
            else if out["minItems"] != nil || out["maxItems"] != nil { out["type"] = .string("ARRAY") }
            else if out["minProperties"] != nil || out["maxProperties"] != nil { out["type"] = .string("OBJECT") }
        }
        return out
    }

    private static func literalKey(_ value: JSONValue) -> String {
        if let text = value.stringValue { return "s:" + text }
        if let whole = value.int64Value { return String(whole) }
        return value.stringifiedScalar
    }
}
