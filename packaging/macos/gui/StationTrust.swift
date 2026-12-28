import Foundation
import CryptoKit
import Security

// A cancelled system prompt can leave either a stored certificate with no
// policy or the exact SSL entry created by 'security add-trusted-cert -p ssl'.
// Leave all other settings (including explicit denials) to the administrator.
enum StationTrust {
    static let protectedSettings = Notice(local(
        "钥匙串有其他信任设置或无法核对。已保留原设置，请联系管理员。",
        "Keychain settings are customized or unavailable. They were left unchanged. Contact your administrator."))

    static func sslSettings(_ cert: SecCertificate,
                            read: (SecCertificate, SecTrustSettingsDomain, UnsafeMutablePointer<CFArray?>) -> OSStatus
                            = SecTrustSettingsCopyTrustSettings) throws -> CFArray {
        var settings: CFArray?
        guard read(cert, .admin, &settings) == errSecItemNotFound,
              read(cert, .system, &settings) == errSecItemNotFound else { throw protectedSettings }
        let result = read(cert, .user, &settings)
        if result == errSecItemNotFound {
            return [[kSecTrustSettingsPolicy as String: SecPolicyCreateSSL(true, nil)]] as CFArray
        }
        let key = kSecTrustSettingsPolicy as String
        guard result == errSecSuccess, let settings,
              let entries = settings as? [[String: Any]], entries.count == 1, let rule = entries.first,
              Set(rule.keys) == [key, "kSecTrustSettingsPolicyName"],
              rule["kSecTrustSettingsPolicyName"] as? String == "sslServer",
              let policy = rule[key], CFGetTypeID(policy as CFTypeRef) == SecPolicyGetTypeID(),
              let properties = SecPolicyCopyProperties(policy as! SecPolicy) as NSDictionary?,
              properties.count == 1, properties[kSecPolicyOid] as? String == kSecPolicyAppleSSL as String
        else { throw protectedSettings }
        return settings
    }

    static func confirm(_ cert: SecCertificate) throws {
        let settings = try sslSettings(cert)
        // The readback, not the return code, determines whether HTTPS works.
        _ = SecTrustSettingsSetTrustSettings(cert, .user, settings)
    }
}

extension Station {
    private struct RootCheck: Decodable {
        let state: String
        let manifest_sha256: String
        let repair_sha256: String
    }

    // Invoked only by an explicit click in the installer or menu. The CLI
    // checks the installed edition, manifest, private DER copy and keychain.
    // It returns a repair pin only for a pre-existing, untrusted root.
    func retryRoot(manifest: String, confirm: (SecCertificate) throws -> Void = StationTrust.confirm) throws -> String {
        func check(_ command: Command) throws -> RootCheck {
            let tool = try installedTool()
            let status = try self.status(using: tool)
            guard status.ready, status.manifest_sha256 == manifest else { throw Notice.changed }
            let data = try run(tool, command.arguments)
            guard let result = try? JSONDecoder().decode(RootCheck.self, from: data),
                  result.manifest_sha256 == manifest, !result.state.isEmpty else { throw Notice.changed }
            return result
        }
        let before = try check(.retryRoot)
        guard before.state == "untrusted" else { return before.state }
        try repairStoredRoot(manifest: manifest, pin: before.repair_sha256, confirm: confirm)
        // A cancellation or lost reply is followed only by a read, never a second prompt.
        return try check(.checkRoot).state
    }

    private func repairStoredRoot(manifest: String, pin: String, confirm: (SecCertificate) throws -> Void) throws {
        // Match the station's operation and trust locks, in that order. No
        // service operation or second dialog may race the system confirmation.
        func acquire(_ name: String) throws -> Int32 {
            let path = journal.deletingLastPathComponent().appendingPathComponent(name)
            guard trusted(path, .typeRegular) else { throw Notice.conflict }
            let fd = open(path.path, O_RDWR | O_NOFOLLOW | O_CLOEXEC)
            guard fd >= 0 else { throw Notice.conflict }
            if flock(fd, LOCK_EX | LOCK_NB) != 0 {
                close(fd)
                throw Notice(local("另一个窗口正在检查工位，请稍后重试。", "Another check is in progress. Try again later."))
            }
            return fd
        }
        let operation = try acquire("operation.lock")
        defer { close(operation) }
        let trust = try acquire("https-root.lock")
        defer { close(trust) }
        let status = try current()
        let file = root.appendingPathComponent("station-root-ca.cer")
        guard status.ready, status.manifest_sha256 == manifest, status.https_root_ca == "untrusted",
              trusted(file, .typeRegular), let data = try? Data(contentsOf: file),
              SHA256.hash(data: data).map({ String(format: "%02x", $0) }).joined() == pin,
              let cert = SecCertificateCreateWithData(nil, data as CFData) else { throw Notice.changed }
        try confirm(cert)
    }
}
