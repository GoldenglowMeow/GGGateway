import Foundation
import XCTest
@testable import GGGateway

final class ProxyConfigRecoveryTests: XCTestCase {
    private let key = "com.gggateway.app.proxyConfig.v1"

    private func isolated(_ test: (UserDefaults, ProxyConfigStore) throws -> Void) throws {
        let suite = "GGGatewayTests." + UUID().uuidString
        let defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }
        try test(defaults, ProxyConfigStore(defaults: defaults))
    }

    func testLockedDeviceAndFirstLaunch() throws {
        try isolated { defaults, store in
            XCTAssertEqual(store.load(protectedDataAvailable: false), .waitingForUnlock)
            XCTAssertFalse(store.save(.default))
            XCTAssertNil(defaults.object(forKey: key))
            guard case .ready(let first) = store.load(protectedDataAvailable: true) else { return XCTFail() }
            XCTAssertFalse(first.localAPIKey.isEmpty)
            let nextLaunch = ProxyConfigStore(defaults: defaults)
            XCTAssertEqual(nextLaunch.load(protectedDataAvailable: true), .ready(first))
        }
    }

    func testPublishedSingleKeyKeepsItsValueAndGainsOnePersistentIdentity() throws {
        try isolated { defaults, store in
            // v0.2.4 writes only localAPIKey, including when a user edits it after a downgrade.
            func legacy(_ value: String) -> Data {
                Data(#"{"localAPIKey":"\#(value)","port":24080,"rawCaptureEnabled":true,"rawCaptureRetentionHours":72}"#.utf8)
            }
            let original = legacy("fixture-first")
            defaults.set(original, forKey: key)
            guard case .ready(let first) = store.load(protectedDataAvailable: true) else { return XCTFail() }
            let identity = try XCTUnwrap(first.accessKeys.first)
            XCTAssertEqual(identity.value, "fixture-first")
            XCTAssertEqual(first.port, 24080)
            XCTAssertTrue(first.rawCaptureEnabled)
            XCTAssertEqual(first.rawCaptureRetentionHours, 72)
            XCTAssertFalse(first.keepReceiving)
            XCTAssertFalse(first.mdnsEnabled)
            XCTAssertEqual(defaults.data(forKey: key + ".previous"), original)
            let saved = try XCTUnwrap(defaults.data(forKey: key))
            let fields = try XCTUnwrap(JSONSerialization.jsonObject(with: saved) as? [String: Any])
            XCTAssertEqual(fields["localAPIKey"] as? String, identity.value)
            XCTAssertEqual(ProxyConfigStore(defaults: defaults).load(protectedDataAvailable: true), .ready(first))
            XCTAssertEqual(defaults.data(forKey: key), saved)

            defaults.set(legacy("fixture-second"), forKey: key)
            guard case .ready(let edited) = store.load(protectedDataAvailable: true) else { return XCTFail() }
            let replacement = try XCTUnwrap(edited.accessKeys.first)
            XCTAssertNotEqual(replacement.id, identity.id)
            XCTAssertEqual(replacement.value, "fixture-second")
            defaults.set(Data("broken".utf8), forKey: key)
            guard case .ready(let restored) = store.load(protectedDataAvailable: true, action: .restore) else { return XCTFail() }
            XCTAssertEqual(restored.localAPIKey, replacement.value)
            XCTAssertEqual(restored.apiKeys.count, 1)
            XCTAssertEqual(ProxyConfigStore(defaults: defaults).load(protectedDataAvailable: true), .ready(restored))
        }
    }

    func testFailedUpgradeWriteNeverActivatesATemporaryKeyIdentity() throws {
        final class TestDefaults: UserDefaults {
            var rejectedKey: String?

            override func set(_ value: Any?, forKey name: String) {
                if name != rejectedKey { super.set(value, forKey: name) }
            }
        }
        let suite = "GGGatewayTests." + UUID().uuidString
        let defaults = try XCTUnwrap(TestDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }
        let original = Data(#"{"localAPIKey":"fixture-old"}"#.utf8)
        defaults.set(original, forKey: key)
        defaults.rejectedKey = key
        let store = ProxyConfigStore(defaults: defaults)
        XCTAssertEqual(store.load(protectedDataAvailable: true), .needsRecovery(hasBackup: true))
        XCTAssertNil(store.current)
        XCTAssertEqual(defaults.data(forKey: key), original)
        defaults.rejectedKey = nil
        guard case .ready(let recovered) = store.load(protectedDataAvailable: true) else { return XCTFail() }
        XCTAssertEqual(recovered.apiKeys.first?.value, "fixture-old")
        XCTAssertEqual(ProxyConfigStore(defaults: defaults).load(protectedDataAvailable: true), .ready(recovered))

        defaults.set(Data("broken".utf8), forKey: key)
        defaults.rejectedKey = key
        XCTAssertEqual(store.load(protectedDataAvailable: true, action: .reset), .needsRecovery(hasBackup: true))
        XCTAssertEqual(defaults.data(forKey: key + ".previous"), original)
        XCTAssertNil(store.current)
    }

    func testUnreadableSettingsBlockSavesUntilExplicitRecovery() throws {
        try isolated { defaults, store in
            _ = store.load(protectedDataAvailable: true)
            var previous = try XCTUnwrap(store.current)
            previous.port = 19080
            previous.allowLANAccess = true
            XCTAssertTrue(store.save(previous))
            var current = previous
            current.port = 19081
            XCTAssertTrue(store.save(current))
            XCTAssertTrue(store.save(current))

            let damaged = Data(#"{"localAPIKey":"preserve-me","port":"bad"}"#.utf8)
            defaults.set(damaged, forKey: key)
            XCTAssertFalse(store.save(.default))
            let reopened = ProxyConfigStore(defaults: defaults)
            XCTAssertEqual(reopened.load(protectedDataAvailable: true), .needsRecovery(hasBackup: true))
            XCTAssertNil(reopened.current)
            XCTAssertFalse(reopened.save(.default))
            XCTAssertEqual(reopened.load(protectedDataAvailable: false, action: .reset), .waitingForUnlock)
            XCTAssertEqual(defaults.data(forKey: key), damaged)
            XCTAssertEqual(reopened.load(protectedDataAvailable: true, action: .restore), .ready(previous))
            XCTAssertEqual(defaults.data(forKey: key + ".damaged"), damaged)
            XCTAssertEqual(store.load(protectedDataAvailable: true), .ready(previous))
        }
    }

    func testRejectedEditDoesNotChangeActiveSettingsOrBackupAndCanBeRetried() throws {
        try isolated { defaults, store in
            guard case .ready(let first) = store.load(protectedDataAvailable: true) else { return XCTFail() }
            var active = first
            active.port = 19080
            XCTAssertTrue(store.save(active))
            let good = try XCTUnwrap(defaults.data(forKey: key))
            let backup = try XCTUnwrap(defaults.data(forKey: key + ".previous"))
            var edit = active
            var keys = active.accessKeys
            keys[0].value = "replacement-key"
            edit.setAccessKeys(keys)
            XCTAssertNotEqual(edit.accessKeys.first?.version, active.accessKeys.first?.version)
            edit.allowLANAccess = true
            let broken = Data("invalid".utf8)
            defaults.set(broken, forKey: key)
            XCTAssertFalse(store.save(edit))
            XCTAssertEqual(store.current, active)
            XCTAssertEqual(defaults.data(forKey: key), broken)
            XCTAssertEqual(defaults.data(forKey: key + ".previous"), backup)
            defaults.set(good, forKey: key)
            XCTAssertTrue(store.save(edit))
            XCTAssertEqual(store.current, edit)
            XCTAssertEqual(defaults.data(forKey: key + ".previous"), good)
            XCTAssertEqual(ProxyConfigStore(defaults: defaults).load(protectedDataAvailable: true), .ready(edit))
        }
    }

    func testInvalidBackupAndResetKeepOriginalAndOtherKeys() throws {
        try isolated { defaults, store in
            defaults.set("wrong type", forKey: key)
            defaults.set(Data("broken".utf8), forKey: key + ".previous")
            defaults.set(21, forKey: "unrelated")
            XCTAssertEqual(store.load(protectedDataAvailable: true), .needsRecovery(hasBackup: false))
            XCTAssertEqual(store.load(protectedDataAvailable: true, action: .restore), .needsRecovery(hasBackup: false))
            XCTAssertEqual(defaults.string(forKey: key), "wrong type")
            guard case .ready(let reset) = store.load(protectedDataAvailable: true, action: .reset) else { return XCTFail() }
            XCTAssertFalse(reset.localAPIKey.isEmpty)
            XCTAssertFalse(reset.allowLANAccess)
            XCTAssertFalse(reset.cloudflareTunnelEnabled)
            XCTAssertEqual(defaults.string(forKey: key + ".damaged"), "wrong type")
            XCTAssertEqual(defaults.integer(forKey: "unrelated"), 21)
        }
    }

    func testRetryAfterTransientFailureAndFieldLevelDefaults() throws {
        try isolated { defaults, store in
            for json in ["{}", #"{"localAPIKey":null}"#, #"{"localAPIKey":42}"#,
                         #"{"localAPIKey":"k","allowLANAccess":"true"}"#,
                         #"{"localAPIKey":"k","cloudflareTunnelEnabled":1}"#] {
                let data = Data(json.utf8)
                defaults.set(data, forKey: key)
                XCTAssertEqual(store.load(protectedDataAvailable: true), .needsRecovery(hasBackup: false))
                XCTAssertEqual(defaults.data(forKey: key), data)
            }
            let valid = Data(#"{"port":28080,"localAPIKey":"","modelListing":{"thinking":true,"search":"bad"},"autoRetryCount":"bad","appearanceMode":42}"#.utf8)
            defaults.set(valid, forKey: key)
            guard case .ready(let loaded) = store.load(protectedDataAvailable: true) else { return XCTFail() }
            XCTAssertEqual(loaded.localAPIKey, "")
            XCTAssertEqual(loaded.port, 28080)
            XCTAssertEqual(loaded.modelListing, ModelListing(thinking: true))
            XCTAssertEqual(loaded.appearanceMode, .system)
            XCTAssertEqual(loaded.autoRetryCount, ProxyConfig.default.autoRetryCount)
            XCTAssertEqual(defaults.data(forKey: key), valid)
        }
    }
}
