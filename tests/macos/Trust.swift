import AppKit
import Security

extension CheckGUI {
    // Use the public DER from the verified fixture, never a real keychain.
    static func trustActions(_ station: Station, root: Data, manifest: String) throws {
        let file = station.root.appendingPathComponent("station-root-ca.cer")
        try root.write(to: file)
        let pin = station.home.appendingPathComponent("pin")
        try Data(digest(file).utf8).write(to: pin)
        let directory = station.journal.deletingLastPathComponent()
        for name in ["operation.lock", "https-root.lock"] {
            try Data().write(to: directory.appendingPathComponent(name))
        }
        let tray = MenuController(station: station)
        tray.configure()
        tray.refresh()
        let action = tray.menu.items[5]
        let deadline = Date(timeIntervalSinceNow: 4)
        while action.isHidden && Date() < deadline {
            RunLoop.current.run(until: Date(timeIntervalSinceNow: 0.1))
        }
        try check(!action.isHidden && action.isEnabled &&
            action.title == local("重试 HTTPS 证书…", "Retry HTTPS Certificate…"), "menu offers retry")

        var prompts = 0
        func retry(_ hash: String, approve: Bool = false) throws -> String {
            try station.retryRoot(manifest: hash) { cert in
                try check(SecCertificateCopyData(cert) as Data == root, "confirmation uses the packaged root")
                prompts += 1
                if approve { try Data().write(to: station.home.appendingPathComponent("approved")) }
            }
        }
        try refuse("changed installation") { try retry("changed") }
        try Data().write(to: file)
        try refuse("changed certificate") { try retry(manifest) }
        try root.write(to: file)
        for name in ["operation.lock", "https-root.lock"] {
            let fd = open(directory.appendingPathComponent(name).path, O_RDWR)
            guard fd >= 0, flock(fd, LOCK_EX | LOCK_NB) == 0 else { throw Notice("lock") }
            defer { close(fd) }
            try refuse("other operation " + name) { try retry(manifest) }
        }
        try check(prompts == 0, "no confirmation on mismatch or conflict")
        let checks = station.home.appendingPathComponent("checks")
        try Data().write(to: checks)
        try check(try retry(manifest) == "untrusted" && prompts == 1, "cancel followed by read only")
        try check(try retry(manifest, approve: true) == "present" && prompts == 2, "explicit retry and readback")
        try check(try retry(manifest) == "present" && prompts == 2, "trusted entry never prompts")
        let attempt = "service check-https --install-missing\n"
        let confirm = "service check-https\n"
        try check(try String(contentsOf: checks, encoding: .utf8) == attempt + confirm + attempt + confirm + attempt,
                  "one request and at most one read per click")
        guard let cert = SecCertificateCreateWithData(nil, root as CFData) else { throw Notice.package }
        try trustSettings(cert)
    }

    static func trustSettings(_ cert: SecCertificate) throws {
        func policy(_ entries: [[String: Any]]?, domain: SecTrustSettingsDomain = .user) throws -> CFArray {
            try StationTrust.sslSettings(cert) { _, scope, settings in
                guard scope == domain, let entries else { return errSecItemNotFound }
                settings.pointee = entries as CFArray
                return errSecSuccess
            }
        }
        let key = kSecTrustSettingsPolicy as String
        let ssl = SecPolicyCreateSSL(true, nil)
        let original: [String: Any] = [key: ssl, "kSecTrustSettingsPolicyName": "sslServer"]
        let missing = try policy(nil) as? [[String: Any]]
        try check(missing?.count == 1 && missing?.first?.count == 1 &&
                  CFEqual(missing?.first?[key] as CFTypeRef?, ssl), "only the SSL server policy is proposed")
        try check(try CFEqual(policy([original]), [original] as CFArray), "preserve existing SSL entry exactly")
        try refuse("administrator policy") { try policy([original], domain: .admin) }
        try refuse("system policy") { try policy([original], domain: .system) }
        try refuse("unreadable keychain") { try StationTrust.sslSettings(cert) { _, _, _ in errSecAuthFailed } }
        try refuse("all purposes") { try policy([]) }
        try refuse("multiple policies") { try policy([original, original]) }
        try refuse("other purpose") { try policy([[key: SecPolicyCreateBasicX509(), "kSecTrustSettingsPolicyName": "sslServer"]]) }
        for field in [kSecTrustSettingsResult, kSecTrustSettingsApplication, kSecTrustSettingsPolicyString] {
            var entry = original
            entry[field as String] = SecTrustSettingsResult.deny.rawValue
            try refuse("custom trust rule") { try policy([entry]) }
        }
    }
}
