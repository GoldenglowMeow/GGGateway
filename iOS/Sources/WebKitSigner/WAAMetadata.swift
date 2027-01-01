import Foundation

/// A checked visit survives VM eviction. Older sessions have no stamp, so they
/// are checked once even when both headers happen to be present.
struct WAAMetadataStatus: Codable, Equatable, Sendable {
    static let retryDelay: TimeInterval = 60
    let retryAt: Date?
}

extension StoredSession {
    private static let visitKey = "x-aistudio-visit-id"
    private static let contextKey = "x-goog-ext-519733851-bin"

    var hasWAAContext: Bool {
        templateHeaders[Self.visitKey]?.isEmpty == false && templateHeaders[Self.contextKey]?.isEmpty == false
    }

    func needsWAAMetadata(now: Date = Date()) -> Bool {
        guard let waaMetadata else { return true }
        if let retryAt = waaMetadata.retryAt {
            let remaining = retryAt.timeIntervalSince(now)
            // A backwards wall clock adjustment must not extend the backoff.
            return remaining <= 0 || remaining > WAAMetadataStatus.retryDelay
        }
        return apiKey.isEmpty || !hasWAAContext
    }

    mutating func clearWAAContext() {
        templateHeaders.removeValue(forKey: Self.visitKey)
        templateHeaders.removeValue(forKey: Self.contextKey)
        waaMetadata = nil
    }

    @discardableResult
    mutating func updatePageIdentity(index supplied: String?, email suppliedEmail: String?) -> Bool {
        let index = supplied.flatMap { $0.isEmpty ? nil : $0 } ?? authUserIndex
        let mail = suppliedEmail?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        let changed = index != authUserIndex ||
            (!email.isEmpty && !mail.isEmpty && email.caseInsensitiveCompare(mail) != .orderedSame)
        if hasEstablishedIdentityChange(index: index, mail: mail) {
            accountTier = .unknown
            email = ""
            templateHeaders.removeValue(forKey: "x-aistudio-g1-tier")
        }
        if changed { clearWAAContext() }
        authUserIndex = index
        if !mail.isEmpty { email = mail }
        return changed
    }

    /// Return true if a VM created for the old account can no longer be reused.
    mutating func applyWAAPage(_ page: WAAPageMetadata) -> Bool {
        let changed = updatePageIdentity(index: page.authUserIndex, email: page.email)
        if !page.apiKey.isEmpty { apiKey = page.apiKey }
        return changed
    }

    mutating func applyPageTemplate(_ headers: [String: Any]) {
        var clean = templateHeaders
        clean.removeValue(forKey: Self.visitKey)
        clean.removeValue(forKey: Self.contextKey)
        for (rawName, value) in headers {
            guard let text = value as? String, !text.isEmpty else { continue }
            let name = rawName.lowercased()
            if name == "x-aistudio-g1-tier" {
                let tier = AccountTier(headerValue: text)
                if tier != .unknown { accountTier = accountTier.mergingHeaderTier(tier) }
                if tier == .free {
                    clean.removeValue(forKey: name)
                    continue
                }
            }
            clean[name] = text
        }
        if clean[Self.visitKey] == nil { clean.removeValue(forKey: Self.contextKey) }
        templateHeaders = clean
        waaMetadata = nil
    }

    mutating func applyWAAContext(visitID: String, context: String?, pageMissing: Bool, now: Date = Date()) {
        let valid = context?.isEmpty == false
        if valid {
            templateHeaders[Self.visitKey] = visitID
            templateHeaders[Self.contextKey] = context
        } else if waaMetadata == nil || !hasWAAContext {
            // A cold start can proceed with a visit ID alone. Never borrow an
            // extension from an incomplete or unverified visit.
            clearWAAContext()
            templateHeaders[Self.visitKey] = visitID
        }
        waaMetadata = WAAMetadataStatus(retryAt: valid && !pageMissing ? nil : now.addingTimeInterval(WAAMetadataStatus.retryDelay))
    }
}
