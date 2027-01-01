import Foundation

/// Owns the export until the sharing sheet releases it. A cancelled operation
/// never needs a sheet dismissal callback to remove its temporary file.
final class CaptureExportFile: Identifiable, Sendable {
    let id = UUID()
    let url: URL
    private let directory: URL

    private init(filename: String, root: URL) throws {
        directory = root.appendingPathComponent("gggateway-export-\(id)", isDirectory: true)
        url = directory.appendingPathComponent(filename)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: false)
    }

    static func prepare(_ text: String, filename: String, root: URL = FileManager.default.temporaryDirectory) async throws -> CaptureExportFile {
        try Task.checkCancellation()
        let file = try CaptureExportFile(filename: filename, root: root)
        let data = Data(text.utf8)
        try Task.checkCancellation()
        try data.write(to: file.url, options: [.atomic, .completeFileProtectionUntilFirstUserAuthentication])
        try Task.checkCancellation()
        return file
    }

    deinit { try? FileManager.default.removeItem(at: directory) }
}

/// A large capture is still a single JSON document. The first line holds the
/// complete metadata, responses and UTF-8 previews. Request suffixes follow in
/// a separate object so opening a detail view never needs to read the images.
enum CaptureFile {
    static let previewBytes = 128 * 1024
    static let client = "client"
    static let upstream = "upstream"
    static func round(_ number: Int) -> String { "round-\(number)" }

    private static let marker = Data(#"{"requestFormat":1,"#.utf8)
    private static let chunkSize = 64 * 1024
    private enum FileError: Error { case overBudget, invalidHeader }
    private enum Keys: String, CodingKey { case requestFormat, requestTails }

    struct RequestTails {
        private let values: [String: String]?

        init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: Keys.self)
            // Legacy captures and the standalone preview omit the format marker.
            if try c.decodeIfPresent(Int.self, forKey: .requestFormat) == 1 {
                values = try c.decode([String: String].self, forKey: .requestTails)
            } else {
                values = nil
            }
        }

        func restore(_ prefix: String, key: String) throws -> String {
            guard let values, prefix.utf8.count > previewBytes else { return prefix }
            guard let tail = values[key] else { throw FileError.invalidHeader }
            return prefix + tail
        }
    }

    private static let selectedKey = CodingUserInfoKey(rawValue: "gg.capture.request")!
    private struct SelectedTail: Decodable {
        let text: String
        init(from decoder: Decoder) throws {
            guard let key = decoder.userInfo[selectedKey] as? String else { throw FileError.invalidHeader }
            let container = try decoder.container(keyedBy: Keys.self)
            let tails = try container.nestedContainer(keyedBy: Name.self, forKey: .requestTails)
            text = try tails.decode(String.self, forKey: Name(stringValue: key))
        }

        private struct Name: CodingKey {
            let stringValue: String
            var intValue: Int? { nil }
            init(stringValue: String) { self.stringValue = stringValue }
            init?(intValue: Int) { nil }
        }
    }

    static func fullText(in data: Data, key: String, prefix: String) throws -> String {
        guard data.starts(with: marker) else { throw FileError.invalidHeader }
        let decoder = JSONDecoder()
        decoder.userInfo[selectedKey] = key
        return try prefix + decoder.decode(SelectedTail.self, from: data).text
    }

    static func preview(at url: URL, decoder: JSONDecoder) throws -> RawCaptureEntry? {
        let file = try FileHandle(forReadingFrom: url)
        defer { try? file.close() }
        guard try file.read(upToCount: marker.count) == marker else { return nil }
        // Check the final string terminator and both closing braces without
        // reading the intervening image data. A failed check needs a full decode.
        let length = try file.seekToEnd()
        guard length >= marker.count + 3 else { throw FileError.invalidHeader }
        try file.seek(toOffset: length - 3)
        guard try file.read(upToCount: 3) == Data([0x22, 0x7d, 0x7d]) else { throw FileError.invalidHeader }
        try file.seek(toOffset: UInt64(marker.count))
        var header = Data([0x7b])
        while let block = try file.read(upToCount: chunkSize), !block.isEmpty {
            if let newline = block.firstIndex(of: 10) {
                header.append(block.prefix(upTo: newline))
                header.append(0x7d)
                return try decoder.decode(RawCaptureEntry.self, from: header)
            }
            header.append(block)
        }
        throw FileError.invalidHeader
    }

    static func write(_ entry: RawCaptureEntry, to url: URL, limit: Int64, encoder: JSONEncoder) throws -> Int? {
        var tails: [(key: String, body: String, offset: Int)] = []
        func preview(_ body: String, key: String) -> String {
            // Keep at least one full scalar past the UI limit to distinguish
            // complete fields from previews without relying on a text sentinel.
            guard body.utf8.count > previewBytes else { return body }
            let prefix = CaptureText.decodePrefix(body.utf8.prefix(previewBytes + 4))
            tails.append((key, body, prefix.utf8.count))
            return prefix
        }
        var small = entry
        small.clientRequestBody = preview(entry.clientRequestBody, key: client)
        small.upstreamWireBody = preview(entry.upstreamWireBody, key: upstream)
        small.upstreamRounds = entry.upstreamRounds?.map {
            RawCaptureUpstreamRound(number: $0.number, wireBody: preview($0.wireBody, key: round($0.number)), rawResponse: $0.rawResponse)
        }
        let header = try encoder.encode(small)
        guard header.count <= limit else { return nil }
        if tails.isEmpty {
            try header.write(to: url, options: [.atomic, .completeFileProtectionUntilFirstUserAuthentication])
            return header.count
        }

        guard header.first == 0x7b, header.last == 0x7d else { throw FileError.invalidHeader }
        let temp = url.appendingPathExtension("pending")
        defer { try? FileManager.default.removeItem(at: temp) }
        try marker.write(to: temp, options: [.atomic, .completeFileProtectionUntilFirstUserAuthentication])
        let file = try FileHandle(forWritingTo: temp)
        var size = marker.count
        func write(_ data: Data) throws {
            guard data.count <= limit - Int64(size) else { throw FileError.overBudget }
            try file.write(contentsOf: data)
            size += data.count
        }
        do {
            try file.seekToEnd()
            try write(header.dropFirst().dropLast())
            try write(Data("\n,\"requestTails\":{".utf8))
            for (index, tail) in tails.enumerated() {
                let separator = index == 0 ? "" : ","
                try write(Data("\(separator)\"\(tail.key)\":\"".utf8))
                var body = tail.body
                try body.withUTF8 { bytes in
                    var start = tail.offset
                    while start < bytes.count {
                        var end = min(start + chunkSize, bytes.count)
                        while end < bytes.count && bytes[end] & 0xC0 == 0x80 { end -= 1 }
                        let piece = String(decoding: bytes[start..<end], as: UTF8.self)
                        let escaped = try encoder.encode(piece)
                        try write(escaped.dropFirst().dropLast())
                        start = end
                    }
                }
                try write(Data([0x22]))
            }
            try write(Data("}}".utf8))
            try file.close()
            try FileManager.default.moveItem(at: temp, to: url)
            return size
        } catch {
            try? file.close()
            if case FileError.overBudget = error { return nil }
            throw error
        }
    }
}
