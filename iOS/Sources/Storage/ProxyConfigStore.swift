import Foundation

/// All startup reads and recovery decisions happen before the stores that apply
/// retention policies are constructed. Only an explicit recovery can replace
/// an unreadable value, including a value with the wrong UserDefaults type.
final class ProxyConfigStore: @unchecked Sendable {
    static let shared = ProxyConfigStore(defaults: .standard)

    enum State: Equatable {
        case waitingForUnlock
        case ready(ProxyConfig)
        case needsRecovery(hasBackup: Bool)
    }

    enum Action { case read, restore, reset }

    private let defaults: UserDefaults
    private let lock = NSLock()
    private let key = "com.gggateway.app.proxyConfig.v1"
    private var backupKey: String { key + ".previous" }
    private var damagedKey: String { key + ".damaged" }
    private var loaded: ProxyConfig?

    init(defaults: UserDefaults) {
        self.defaults = defaults
    }

    var current: ProxyConfig? { lock.withLock { loaded } }

    func load(protectedDataAvailable: Bool, action: Action = .read) -> State {
        lock.withLock {
            guard protectedDataAvailable else { return .waitingForUnlock }
            let original = defaults.object(forKey: key)
            let backup = defaults.object(forKey: backupKey)
            if let data = original as? Data, let saved = decode(data) {
                let config = preparedForUse(saved)
                if config != saved {
                    guard write(config, backup: data) else {
                        loaded = nil
                        return .needsRecovery(hasBackup: defaults.data(forKey: backupKey).flatMap(decode) != nil)
                    }
                } else if backup == nil {
                    defaults.set(data, forKey: backupKey)
                }
                loaded = config
                return .ready(config)
            }

            loaded = nil
            let previous = (backup as? Data).flatMap(decode)
            let needsRecovery = original != nil || backup != nil
            let config: ProxyConfig
            if needsRecovery && action == .read {
                return .needsRecovery(hasBackup: previous != nil)
            } else if action == .restore {
                guard let previous else { return .needsRecovery(hasBackup: false) }
                config = preparedForUse(previous)
            } else {
                var fresh = ProxyConfig.default
                // A reset may retain existing captures. Never reuse their default key identity.
                fresh.setAccessKeys([LocalAccessKey(name: LocalAccessKey.defaultName)])
                config = fresh
            }

            guard write(config, damaged: original) else {
                return .needsRecovery(hasBackup: previous != nil)
            }
            loaded = config
            return .ready(config)
        }
    }

    @discardableResult
    func save(_ config: ProxyConfig) -> Bool {
        lock.withLock {
            guard let loaded, let old = defaults.data(forKey: key), decode(old) == loaded else { return false }
            guard config != loaded else { return true }
            guard config.apiKeys.isEmpty || (LocalAccessKey.problem(config.apiKeys, required: true) == nil &&
                config.localAPIKey == config.apiKeys.first(where: \.enabled)?.value) else { return false }
            guard write(config, backup: old) else { return false }
            self.loaded = config
            return true
        }
    }

    // v0.2.4 saves just the value. It may have changed since the last upgrade.
    // Give that value its own identity before recording any new calls.
    private func preparedForUse(_ saved: ProxyConfig) -> ProxyConfig {
        guard saved.apiKeys.isEmpty, !saved.localAPIKey.isEmpty, LocalAPIKey.isValid(saved.localAPIKey) else { return saved }
        var config = saved
        config.setAccessKeys([LocalAccessKey(name: LocalAccessKey.defaultName, value: saved.localAPIKey)])
        return config
    }

    private func write(_ config: ProxyConfig, backup: Data? = nil, damaged: Any? = nil) -> Bool {
        guard let data = try? JSONEncoder().encode(config) else { return false }
        if let damaged { defaults.set(damaged, forKey: damagedKey) }
        if let backup { defaults.set(backup, forKey: backupKey) }
        defaults.set(data, forKey: key)
        guard defaults.data(forKey: key) == data else { return false }
        // A failed reset must leave the last readable backup available.
        if backup == nil { defaults.set(data, forKey: backupKey) }
        return true
    }

    private struct Stored: Decodable {
        let config: ProxyConfig

        init(from decoder: Decoder) throws {
            // An explicitly empty key is legal on loopback. Missing or null
            // key material must not silently enable that mode.
            let fields = try decoder.container(keyedBy: ProxyConfig.CodingKeys.self)
            _ = try fields.decode(String.self, forKey: .localAPIKey)
            config = try ProxyConfig(from: decoder)
        }
    }

    private func decode(_ data: Data) -> ProxyConfig? {
        try? JSONDecoder().decode(Stored.self, from: data).config
    }
}
