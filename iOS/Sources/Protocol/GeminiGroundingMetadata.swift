struct GeminiGroundingMetadata: Sendable {
    private enum SourceIndex: Hashable, Sendable {
        case source(Int)
        case wire(Int)
    }

    private struct Reference: Hashable, Sendable {
        var index: SourceIndex
        let confidence: Double?
    }

    private struct Support: Hashable, Sendable {
        let segment: JSONValue?
        var references: [Reference]
    }

    private struct PendingSupport: Sendable {
        let support: Support
        var remaining: Int
    }

    private struct PendingReference: Sendable {
        let support: Int
        let position: Int
    }

    private var entryPoint: JSONValue?
    private var sources: [JSONValue] = []
    private var sourceLookup: [JSONValue: Int] = [:]
    // Keep the wire slots even when a source cannot be displayed or has already been emitted.
    private var wireSourceIndices: [Int?] = []
    private var supports: [Support] = []
    private var supportSet: Set<Support> = []
    private var partSupports: [Int: [Int]] = [:]
    private var detached: Set<Support> = []
    private var pendingBySlot: [Int: [PendingReference]] = [:]
    private var pendingSupports: [Int: PendingSupport] = [:]
    private var waiting: Set<Support> = []
    private var emitted: Set<JSONValue> = []
    private var nextSupport = 0
    private var queries: [JSONValue] = []
    private var querySet: Set<JSONValue> = []

    var sourceReferences: [String] {
        sources.compactMap { $0["web"]?["uri"]?.stringValue ?? $0["image"]?["sourceUri"]?.stringValue }
    }

    var estimatedByteCount: Int {
        var total = wireSourceIndices.count * 16
        if let entryPoint { total += MakerSuiteChunkMerger.estimatedJSONBytes(entryPoint, limit: MakerSuiteChunkMerger.responseByteLimit + 1) }
        for source in sources { total += MakerSuiteChunkMerger.estimatedJSONBytes(source, limit: MakerSuiteChunkMerger.responseByteLimit + 1) }
        for query in queries { total += MakerSuiteChunkMerger.estimatedJSONBytes(query, limit: MakerSuiteChunkMerger.responseByteLimit + 1) }
        for support in supports {
            if let segment = support.segment {
                total += MakerSuiteChunkMerger.estimatedJSONBytes(segment, limit: MakerSuiteChunkMerger.responseByteLimit + 1)
            }
            total += support.references.count * 16 + 16
        }
        return max(16, total)
    }

    init() {}

    init?(wire: JSONValue) {
        guard case .array = wire else { return nil }

        if let entry = wire[0] {
            var fields: [String: JSONValue] = [:]
            for (index, key) in ["renderedContent", "sdkBlob"].enumerated() {
                if let value = entry[index]?.stringValue { fields[key] = .string(value) }
            }
            if !fields.isEmpty { entryPoint = .object(fields) }
        }

        for source in wire[1]?.arrayValue ?? [] {
            let link = (0...2).lazy.compactMap { source[$0] }.first { $0[0]?.stringValue?.isEmpty == false }
            guard let web = link, let uri = web[0]?.stringValue else {
                wireSourceIndices.append(nil)
                continue
            }
            let image = source[1]?[0]?.stringValue == uri
            var value: [String: JSONValue] = [image ? "sourceUri" : "uri": .string(uri)]
            if let title = web[1]?.stringValue { value["title"] = .string(title) }
            wireSourceIndices.append(sources.count)
            sources.append(.object([image ? "image" : "web": .object(value)]))
        }

        // Interpret all references in the same frame against the same table.
        let items = wire[2]?.arrayValue ?? []
        let localIndices = !sources.isEmpty && !items.contains { support in
            (support[1]?.arrayValue ?? []).contains { ($0.intValue ?? -1) >= wireSourceIndices.count }
        }
        for support in items {
            let indices = support[1]?.arrayValue ?? []
            let scores = support[2]?.arrayValue ?? []
            var references: [Reference] = []
            for (slot, index) in indices.enumerated() {
                guard let index = index.intValue, index >= 0 else { continue }
                let confidence = scores.indices.contains(slot) ? scores[slot].doubleValue : nil
                if localIndices {
                    guard let source = wireSourceIndices[index] else { continue }
                    references.append(Reference(index: .source(source), confidence: confidence))
                } else {
                    references.append(Reference(index: .wire(index), confidence: confidence))
                }
            }
            guard !references.isEmpty else { continue }

            var segment: JSONValue?
            if let rawSegment = support[0], case .array = rawSegment {
                var fields: [String: JSONValue] = [:]
                for (index, key) in ["partIndex", "startIndex", "endIndex"].enumerated() {
                    if let coordinate = rawSegment[index]?.int64Value { fields[key] = .int(coordinate) }
                }
                if let text = rawSegment[3]?.stringValue { fields["text"] = .string(text) }
                segment = .object(fields)
            }
            supports.append(Support(segment: segment, references: references))
        }

        for index in 4...5 {
            for entry in wire[index]?.arrayValue ?? [] where entry.stringValue?.isEmpty == false && querySet.insert(entry).inserted {
                queries.append(entry)
            }
        }
        if isEmpty && wireSourceIndices.isEmpty { return nil }
    }

    private var isEmpty: Bool {
        entryPoint == nil && sources.isEmpty && supports.isEmpty && queries.isEmpty
    }

    private mutating func appendSupport(_ support: Support) {
        guard supportSet.insert(support).inserted else { return }
        let part = support.segment?["partIndex"]?.intValue ?? 0
        partSupports[part, default: []].append(supports.count)
        supports.append(support)
    }

    private mutating func rebase(_ next: GeminiGroundingMetadata) -> [Support] {
        // Most decoded frames are only read. Build lookup tables in the accumulator,
        // including the initial frame when a caller starts from decoded metadata.
        if sourceLookup.isEmpty && !sources.isEmpty {
            for (index, source) in sources.enumerated() where sourceLookup[source] == nil {
                sourceLookup[source] = index
            }
        }
        if let entryPoint = next.entryPoint { self.entryPoint = entryPoint }
        for query in next.queries where querySet.insert(query).inserted { queries.append(query) }

        var sourceIndices: [Int] = []
        for source in next.sources {
            if let index = sourceLookup[source] {
                sourceIndices.append(index)
            } else {
                sourceIndices.append(sources.count)
                sourceLookup[source] = sources.count
                sources.append(source)
            }
        }
        wireSourceIndices.append(contentsOf: next.wireSourceIndices.map { $0.map { sourceIndices[$0] } })

        var localSlots: [Int: Int] = [:]
        if !detached.isEmpty && !next.supports.isEmpty {
            for (slot, index) in next.wireSourceIndices.enumerated() {
                if let index, localSlots[index] == nil { localSlots[index] = slot }
            }
        }
        var incoming: [Support] = []
        for var support in next.supports {
            if next.wireSourceIndices.isEmpty {
                if detached.count < 4096 { detached.insert(support) }
            } else if !detached.isEmpty {
                // A repeated detached reference already refers to the cumulative table.
                var original = support
                for index in original.references.indices {
                    if case .source(let local) = original.references[index].index,
                       let slot = localSlots[local] {
                        original.references[index].index = .wire(slot)
                    }
                }
                if detached.contains(original) { continue }
            }
            for index in support.references.indices {
                if case .source(let slot) = support.references[index].index {
                    support.references[index].index = .source(sourceIndices[slot])
                }
            }
            incoming.append(support)
        }
        return incoming
    }

    mutating func merge(_ next: GeminiGroundingMetadata) {
        if supportSet.isEmpty && !supports.isEmpty {
            let first = supports
            supports = []
            for support in first { appendSupport(support) }
        }
        for support in rebase(next) { appendSupport(support) }
    }

    mutating func streamDelta(merging next: GeminiGroundingMetadata) -> JSONValue? {
        let firstNewSource = sources.count
        let firstNewQuery = queries.count
        let firstNewSlot = wireSourceIndices.count
        let incoming = rebase(next)
        // Index unresolved references by wire slot. A source arriving later should
        // affect only the segments waiting on that slot, in original wire order.
        var ready: [Support] = []
        if !pendingBySlot.isEmpty {
            var resolved: [PendingReference] = []
            for slot in firstNewSlot..<wireSourceIndices.count {
                guard let pending = pendingBySlot.removeValue(forKey: slot) else { continue }
                resolved.append(contentsOf: pending)
            }
            resolved.sort { ($0.support, $0.position) < ($1.support, $1.position) }
            var previous: Int?
            for entry in resolved {
                guard let group = pendingSupports[entry.support] else { continue }
                if previous != entry.support {
                    ready.append(Support(segment: group.support.segment, references: []))
                    previous = entry.support
                }
                ready[ready.count - 1].references.append(group.support.references[entry.position])
                if group.remaining == 1 {
                    waiting.remove(group.support)
                    pendingSupports[entry.support] = nil
                } else {
                    pendingSupports[entry.support]?.remaining -= 1
                }
            }
        }
        for support in incoming {
            ready.append(support)
            let missing = support.references.filter {
                if case .wire(let slot) = $0.index { return slot >= wireSourceIndices.count }
                return false
            }
            guard !missing.isEmpty else { continue }
            let pending = Support(segment: support.segment, references: missing)
            guard waiting.insert(pending).inserted else { continue }
            pendingSupports[nextSupport] = PendingSupport(support: pending, remaining: missing.count)
            for (position, reference) in missing.enumerated() {
                if case .wire(let slot) = reference.index {
                    pendingBySlot[slot, default: []].append(PendingReference(support: nextSupport, position: position))
                }
            }
            nextSupport += 1
        }
        // Deduplicate complete rendered records, including ordered indices and confidence scores.
        var delta: [JSONValue] = []
        for support in ready {
            if let value = renderSupport(support), emitted.insert(value).inserted { delta.append(value) }
        }
        return Self.payload(
            entryPoint: next.entryPoint, sources: Array(sources.dropFirst(firstNewSource)),
            supports: delta,
            queries: Array(queries.dropFirst(firstNewQuery))
        )
    }

    func metadata(forPart index: Int) -> JSONValue? {
        guard let indices = partSupports[index] else { return nil }
        let matches = indices.compactMap { renderSupport(supports[$0]) }
        guard !matches.isEmpty else { return nil }
        return Self.payload(entryPoint: nil, sources: sources, supports: matches, queries: [])
    }

    func toJSONValue(keepingWireIndices: Bool = false) -> JSONValue? {
        var resolved: [JSONValue] = []
        var seen = Set<JSONValue>()
        for support in supports {
            if let value = renderSupport(support, keepingWireIndices: keepingWireIndices), seen.insert(value).inserted {
                resolved.append(value)
            }
        }
        return Self.payload(entryPoint: entryPoint, sources: sources, supports: resolved, queries: queries)
    }

    private func sourceIndex(for index: SourceIndex, keepingWireIndices: Bool = false) -> Int? {
        switch index {
        case .source(let slot): return slot
        case .wire(let slot):
            if keepingWireIndices { return slot }
            return wireSourceIndices.indices.contains(slot) ? wireSourceIndices[slot] : nil
        }
    }

    private func renderSupport(_ support: Support, keepingWireIndices: Bool = false) -> JSONValue? {
        var indices: [JSONValue] = []
        var scores: [JSONValue] = []
        for reference in support.references {
            guard let index = sourceIndex(for: reference.index, keepingWireIndices: keepingWireIndices) else { continue }
            indices.append(.int(Int64(index)))
            if let confidence = reference.confidence { scores.append(.double(confidence)) }
        }
        guard !indices.isEmpty else { return nil }
        var fields = ["groundingChunkIndices": JSONValue.array(indices)]
        fields["segment"] = support.segment
        if scores.count == indices.count { fields["confidenceScores"] = .array(scores) }
        return .object(fields)
    }

    private static func payload(
        entryPoint: JSONValue?, sources: [JSONValue], supports: [JSONValue], queries: [JSONValue]
    ) -> JSONValue? {
        var value: [String: JSONValue] = [:]
        if let entryPoint { value["searchEntryPoint"] = entryPoint }
        if !sources.isEmpty { value["groundingChunks"] = .array(sources) }
        if !supports.isEmpty { value["groundingSupports"] = .array(supports) }
        if !queries.isEmpty { value["webSearchQueries"] = .array(queries) }
        return value.isEmpty ? nil : .object(value)
    }
}
