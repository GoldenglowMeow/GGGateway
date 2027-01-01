import Darwin
import Foundation
import dnssd

enum LANName {
    static let initial: String = {
        let key = "lan.initialHostLabel"
        if let value = UserDefaults.standard.string(forKey: key), normalize(value) == value { return value }
        let alphabet = Array("abcdefghijklmnopqrstuvwxyz0123456789")
        let name = "gg-" + String((0..<4).map { _ in alphabet.randomElement()! })
        UserDefaults.standard.set(name, forKey: key)
        return name
    }()

    static func normalize(_ value: String) -> String? {
        let label = value.trimmingCharacters(in: .whitespacesAndNewlines)
        guard (1...63).contains(label.utf8.count), !label.hasPrefix("-"), !label.hasSuffix("-"),
              label.utf8.allSatisfy({ (65...90).contains($0) || (97...122).contains($0) || (48...57).contains($0) || $0 == 45 })
        else { return nil }
        return label.lowercased()
    }
}

enum LANNameState: Equatable {
    case stopped, waiting, publishing, ready(String), conflict, denied, failed

    var hostname: String? {
        if case .ready(let hostname) = self { return hostname }
        return nil
    }

    var message: String? {
        switch self {
        case .stopped: "服务启动后生效"
        case .waiting: "等待局域网连接"
        case .publishing: "正在发布…"
        case .ready: nil
        case .conflict: "域名已被其他设备使用"
        case .denied: "请在系统设置中允许访问本地网络"
        case .failed: "域名发布失败，可使用 IP 地址访问"
        }
    }

    var needsAttention: Bool { self == .conflict || self == .failed || self == .denied }
}

/// Register an A record with mDNSResponder. A Bonjour service instance name
/// alone would only label a service, not create the hostname used in the URL.
@MainActor
final class LANNamePublisher {
    private struct Target: Equatable {
        let hostname: String
        let ip: String
        let index: UInt32
    }

    private var connection: DNSServiceRef?
    private var target: Target?
    private var retry: Task<Void, Never>?
    private let report: (LANNameState) -> Void

    init(report: @escaping (LANNameState) -> Void) { self.report = report }

    isolated deinit { closeConnection() }

    func sync(label: String?, link: (name: String, ip: String)?) {
        guard let label else { stop(); return }
        guard let link, link.name.hasPrefix("en") || link.name.hasPrefix("bridge") else {
            stop(.waiting)
            return
        }
        let index = if_nametoindex(link.name)
        guard index != 0 else { stop(.waiting); return }
        let next = Target(hostname: label + ".local", ip: link.ip, index: index)
        guard next != target || (connection == nil && retry == nil) else { return }
        register(next)
    }

    private func register(_ next: Target) {
        closeConnection()
        target = next
        report(.publishing)
        var handle: DNSServiceRef?
        var error = DNSServiceCreateConnection(&handle)
        guard error == 0, let handle else { failed(error); return }
        connection = handle
        error = DNSServiceSetDispatchQueue(handle, .main)
        guard error == 0 else { failed(error); return }
        var record: DNSRecordRef?
        var ip = in_addr()
        guard inet_pton(AF_INET, next.ip, &ip) == 1 else { stop(.waiting); return }
        error = DNSServiceRegisterRecord(
            handle, &record, DNSServiceFlags(kDNSServiceFlagsUnique), next.index,
            next.hostname + ".", UInt16(kDNSServiceType_A), UInt16(kDNSServiceClass_IN),
            UInt16(MemoryLayout<in_addr>.size), &ip, 120,
            { _, _, _, error, context in
                guard let context else { return }
                // Ref deallocation and callback delivery are serialized on the main queue.
                let publisher = Unmanaged<LANNamePublisher>.fromOpaque(context).takeUnretainedValue()
                MainActor.assumeIsolated { publisher.completed(error) }
            }, Unmanaged.passUnretained(self).toOpaque()
        )
        if error != 0 { failed(error) }
    }

    private func completed(_ error: DNSServiceErrorType) {
        guard let target else { return }
        guard error == 0 else { failed(error); return }
        DiagnosticLogger.shared.info("mDNS", "\(target.hostname) 已发布 · \(target.ip)")
        report(.ready(target.hostname))
    }

    private func failed(_ error: DNSServiceErrorType) {
        closeConnection()
        let state: LANNameState
        switch Int(error) {
        case kDNSServiceErr_NameConflict: state = .conflict
        case kDNSServiceErr_PolicyDenied, kDNSServiceErr_NoAuth: state = .denied
        default: state = .failed
        }
        DiagnosticLogger.shared.warn("mDNS", "\(state.message ?? "")（\(error)）")
        report(state)
        guard state != .denied else { return }
        retry = Task { [weak self] in
            try? await Task.sleep(for: .seconds(60))
            guard !Task.isCancelled, let self, let target = self.target else { return }
            self.register(target)
        }
    }

    private func closeConnection() {
        retry?.cancel()
        retry = nil
        if let connection { DNSServiceRefDeallocate(connection) }
        connection = nil
    }

    func stop(_ state: LANNameState = .stopped) {
        closeConnection()
        target = nil
        report(state)
    }
}
