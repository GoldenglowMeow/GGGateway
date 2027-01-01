import Foundation

enum CookieImport {
    enum ImportError: LocalizedError {
        case emptyInput
        case noCookiesParsed
        case missingSAPISID

        var errorDescription: String? {
            switch self {
            case .emptyInput:
                return "请输入 Cookie 字符串或 JSON。"
            case .noCookiesParsed:
                return "未能从输入内容中解析出有效的 Cookie。"
            case .missingSAPISID:
                return "未检测到有效的 Google 登录 Cookie，请重新导出。"
            }
        }
    }

    static func parse(_ input: String) throws -> [AuthCookieRecord] {
        let text = input.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !text.isEmpty else { throw ImportError.emptyInput }

        let cookies: [AuthCookieRecord]
        if let json = try? JSONSerialization.jsonObject(with: Data(text.utf8)) {
            if let rows = json as? [Any] {
                cookies = parseRows(rows)
            } else if let object = json as? [String: Any] {
                if let rows = object["cookies"] as? [Any] {
                    cookies = parseRows(rows)
                } else if object["name"] is String, object["value"] is String {
                    cookies = parseRows([object])
                } else if let header = object["cookie"] as? String ?? object["cookies"] as? String {
                    cookies = parseHeader(header)
                } else {
                    cookies = object.compactMap { key, value in
                        let name = key.trimmingCharacters(in: .whitespacesAndNewlines)
                        guard !name.isEmpty, let value = value as? String else { return nil }
                        return AuthCookieRecord(name: name, value: value)
                    }
                }
            } else {
                cookies = []
            }
        } else if text.contains("\t"), let exported = parseNetscape(text) {
            cookies = exported
        } else {
            cookies = parseHeader(text)
        }

        let now = Date()
        let usableCookies = cookies.filter { item in
            let domain = item.domain.lowercased()
            guard domain == "google.com" || domain.hasSuffix(".google.com"),
                  item.path.hasPrefix("/"), item.isUsable(at: now),
                  item.name.range(of: #"^[!#$%&'*+.^_`|~0-9A-Za-z-]+$"#, options: .regularExpression) != nil,
                  item.value.utf8.allSatisfy({ (33...126).contains($0) && $0 != 59 }) else { return false }
            return item.expiresAt.map { $0 <= 253_402_300_799 } ?? true
        }
        guard !usableCookies.isEmpty else { throw ImportError.noCookiesParsed }
        var session = StoredSession()
        session.cookies = usableCookies
        guard session.hasSAPISID else { throw ImportError.missingSAPISID }
        return usableCookies
    }

    private static func timestamp(_ item: Any?) -> Double? {
        if let n = item as? NSNumber { return n.doubleValue }
        if let s = item as? String { return Double(s.trimmingCharacters(in: .whitespacesAndNewlines)) }
        return nil
    }

    private static func seconds(_ time: Double?) -> Double? {
        guard let time, time != -1 else { return nil }
        return time > 253_402_300_799 ? time / 1_000 : time
    }

    private static func parseNetscape(_ text: String) -> [AuthCookieRecord]? {
        var records: [AuthCookieRecord] = []
        var exported = false
        for line in text.split(whereSeparator: \.isNewline) {
            let httpOnly = line.lowercased().hasPrefix("#httponly_")
            if line.hasPrefix("#") && !httpOnly { continue }
            let fields = line.dropFirst(httpOnly ? 10 : 0)
                .split(separator: "\t", maxSplits: 6, omittingEmptySubsequences: false)
            guard fields.count == 7, let includeSubdomains = Bool(fields[1].lowercased()) else { continue }
            exported = true
            guard let expires = Double(fields[4]), !fields[0].isEmpty else { continue }
            let host = fields[0].drop(while: { $0 == "." }).lowercased()
            records.append(AuthCookieRecord(
                name: String(fields[5]), value: String(fields[6]), domain: includeSubdomains ? "." + host : host,
                path: String(fields[2]), expiresAt: expires == 0 ? nil : seconds(expires),
                isSecure: fields[3].lowercased() == "true", isHTTPOnly: httpOnly, hostOnly: !includeSubdomains
            ))
        }
        return exported ? records : nil
    }

    private static func parseRows(_ rows: [Any]) -> [AuthCookieRecord] {
        rows.compactMap { row in
            guard let item = row as? [String: Any],
                  let name = (item["name"] as? String)?.trimmingCharacters(in: .whitespacesAndNewlines),
                  !name.isEmpty, let value = item["value"] as? String else { return nil }

            if let key = item["partitionKey"], !(key is NSNull) { return nil }
            if item["partitioned"] as? Bool == true { return nil }
            let raw = (item["domain"] as? String)?.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
            var domain = raw.flatMap { $0.isEmpty ? nil : $0 } ?? ".google.com"
            let hostOnly = item["hostOnly"] as? Bool
            if let hostOnly {
                domain = (hostOnly ? "" : ".") + String(domain.drop(while: { $0 == "." }))
            }
            let path = (item["path"] as? String)?.trimmingCharacters(in: .whitespacesAndNewlines)
            let expiration = timestamp(item["expirationDate"])
            let session = item["session"] as? Bool == true || expiration == 0
            let expiry = session ? nil : seconds(expiration ?? timestamp(item["expires"]) ?? timestamp(item["expiresAt"]))
            return AuthCookieRecord(
                name: name,
                value: value,
                domain: domain,
                path: path.flatMap { $0.isEmpty ? nil : $0 } ?? "/",
                expiresAt: expiry,
                isSecure: item["secure"] as? Bool ?? true,
                isHTTPOnly: item["httpOnly"] as? Bool ?? false,
                hostOnly: hostOnly
            )
        }
    }

    private static func parseHeader(_ raw: String) -> [AuthCookieRecord] {
        var text = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        if text.lowercased().hasPrefix("cookie:") {
            text = String(text.dropFirst("cookie:".count)).trimmingCharacters(in: .whitespacesAndNewlines)
        }
        var out: [AuthCookieRecord] = []
        for segment in text.split(separator: ";") {
            let trimmed = segment.trimmingCharacters(in: .whitespacesAndNewlines)
            guard let eq = trimmed.firstIndex(of: "=") else { continue }
            let name = String(trimmed[..<eq]).trimmingCharacters(in: .whitespacesAndNewlines)
            let value = String(trimmed[trimmed.index(after: eq)...]).trimmingCharacters(in: .whitespacesAndNewlines)
            guard !name.isEmpty else { continue }
            out.append(AuthCookieRecord(name: name, value: value, domain: ".google.com", path: "/"))
        }
        return out
    }
}
