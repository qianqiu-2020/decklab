import AppKit
import CryptoKit

func local(_ chinese: String, _ english: String) -> String {
    Bundle.main.preferredLocalizations.first?.hasPrefix("zh") == true ? chinese : english
}

struct Notice: LocalizedError {
    let errorDescription: String?
    init(_ message: String) { errorDescription = message }

    static let package = Notice(local("安装文件不完整，请重新下载对应版本的磁盘映像。",
                                      "The installer is incomplete. Download the disk image again."))
    static let changed = Notice(local("工位状态已变化，请重新检查。",
                                      "The station changed. Check its status again."))
    static let conflict = Notice(local("工位文件或登录项与安装记录不符。请核对原安装，未覆盖已有文件。",
                                       "The station files or login item do not match the installation record. Check the original installation."))
    static let missing = Notice(local("没有找到已安装的工位。请从磁盘映像安装 DeckLab。",
                                      "No installed station found. Install DeckLab from the disk image."))
    static let pending = Notice(local("请等待更新结束。若更新已中断，请在访达打开 ~/Applications/DeckLab Station，双击 Start-DeckLab.command，然后重新检查版本。",
                                      "Wait for the update to finish. If interrupted, open ~/Applications/DeckLab Station in Finder, double-click Start-DeckLab.command, then check the version again."))

    static func recovery(for operation: String?) -> Notice {
        switch operation {
        case "install":
            return Notice(local("上次安装尚未完成。若已中断，请打开同一版本和渠道的原磁盘映像继续安装。",
                                "If installation was interrupted, reopen the original disk image for the same version and edition to resume."))
        case "uninstall":
            return Notice(local("上次卸载尚未完成。若已中断，请打开同一版本和渠道的原磁盘映像继续卸载。旧版也可打开原安装包中的 Uninstall-DeckLab.command。",
                                "To resume removal, reopen the original disk image for the same version and edition. For older releases, run Uninstall-DeckLab.command from the original package."))
        case "leave-center":
            return Notice(local("请先到资源中心核对工位是否已退出，再按安装指南完成卸载或恢复运行。",
                                "Check whether the station left the resource center, then follow the installation guide to finish removal or restart."))
        case nil: return .pending
        default: return .changed
        }
    }
}

// Every operation is a fixed command. The station owns the operation lock,
// task admission, installation journal and launchd service.
enum Command {
    case status, verify, install, upgradeWithMenu, resumeRemoval, start, stop, checkRoot, retryRoot

    var arguments: [String] {
        switch self {
        case .status: return ["service", "status"]
        case .verify: return ["service", "verify"]
        case .checkRoot: return ["service", "check-https"]
        case .retryRoot: return ["service", "check-https", "--install-missing"]
        case .install: return ["install"]
        case .upgradeWithMenu: return ["install", "--with-menu"]
        case .resumeRemoval: return ["uninstall", "--resume"]
        case .start: return ["service", "start"]
        case .stop: return ["service", "stop"]
        }
    }
}

struct StationStatus: Decodable, Equatable {
    let installed: Bool
    let running: Bool?
    let login_item: Bool?
    let version: String?
    let manifest_sha256: String?
    let https_root_ca: String?
    let pending_operation: String?
    let pending_manifest_sha256: String?
    private let url: String?

    var pending: Bool { pending_operation != nil || pending_manifest_sha256 != nil }
    var ready: Bool { installed && !pending && login_item == true && running != nil && manifest_sha256 != nil }

    // macWebOrigins returns an IP literal, including the specific local
    // interface when the operator has selected a non-loopback bind.
    var address: URL? {
        guard ready, running == true, let url, let u = URLComponents(string: url),
              u.scheme == "http", let port = u.port, (1...65535).contains(port),
              let host = u.host, url == "http://\(host):\(port)/" else { return nil }
        var ipv4 = in_addr(), ipv6 = in6_addr()
        if host.hasPrefix("["), host.hasSuffix("]") {
            guard inet_pton(AF_INET6, String(host.dropFirst().dropLast()), &ipv6) == 1 else { return nil }
        } else if inet_pton(AF_INET, host, &ipv4) != 1 { return nil }
        return u.url
    }

    // Only an explicit desktop open should look for an existing tab. Keep
    // copied links and the status response clean.
    var launchAddress: URL? {
        guard let address, var components = URLComponents(url: address, resolvingAgainstBaseURL: false) else { return nil }
        components.fragment = "decklab-open"
        return components.url
    }
}

func digest(_ file: URL) throws -> String {
    let input = try FileHandle(forReadingFrom: file)
    defer { try? input.close() }
    var hash = SHA256()
    while let part = try input.read(upToCount: 1 << 20), !part.isEmpty { hash.update(data: part) }
    return hash.finalize().map { String(format: "%02x", $0) }.joined()
}

func trusted(_ path: URL, _ type: FileAttributeType) -> Bool {
    guard let a = try? FileManager.default.attributesOfItem(atPath: path.path),
          a[.type] as? FileAttributeType == type, a[.ownerAccountID] as? UInt32 == getuid(),
          let mode = a[.posixPermissions] as? Int else { return false }
    return mode & 0o022 == 0
}

func exists(_ url: URL) -> Bool {
    var info = stat()
    return lstat(url.path, &info) == 0 || errno != ENOENT
}

struct MenuBuild: Equatable {
    static let identifier = "io.decklab.menu"
    let version: String
    let sha256: String
}

// Use an allowlisted environment so CLI overrides from a development shell
// cannot redirect a GUI operation to a portable station or a different user.
struct Station {
    let home: URL
    init(home: URL = FileManager.default.homeDirectoryForCurrentUser) { self.home = home }

    var apps: URL { home.appendingPathComponent("Applications") }
    var menu: URL { apps.appendingPathComponent("DeckLab.app") }
    var root: URL { apps.appendingPathComponent("DeckLab Station") }
    var data: URL { home.appendingPathComponent("Library/Application Support/DeckLab") }
    var journal: URL { data.appendingPathComponent(".macos/installation.json") }

    func menuBuild(at path: URL) throws -> MenuBuild {
        let contents = path.appendingPathComponent("Contents")
        let exe = contents.appendingPathComponent("MacOS/DeckLabMenu")
        let info = contents.appendingPathComponent("Info.plist")
        guard trusted(path, .typeDirectory), trusted(contents, .typeDirectory),
              trusted(exe.deletingLastPathComponent(), .typeDirectory), trusted(exe, .typeRegular),
              trusted(info, .typeRegular),
              let plist = try PropertyListSerialization.propertyList(from: Data(contentsOf: info), format: nil) as? [String: Any],
              plist["CFBundleIdentifier"] as? String == MenuBuild.identifier, plist["CFBundleExecutable"] as? String == "DeckLabMenu",
              let version = plist["CFBundleShortVersionString"] as? String, !version.isEmpty,
              plist["CFBundleVersion"] as? String == version else { throw Notice.conflict }
        try run(URL(fileURLWithPath: "/usr/bin/codesign"), ["--verify", "--strict", "--arch", "arm64", path.path])
        return MenuBuild(version: version, sha256: try digest(exe))
    }

    // The installer can stage both apps long before the switch is committed.
    // A file change alone must never launch a different program.
    func committedMenu(replacing original: MenuBuild) throws -> MenuBuild? {
        guard trusted(apps, .typeDirectory), trusted(journal, .typeRegular) else { return nil }
        let bytes = try Data(contentsOf: journal)
        guard let record = try JSONSerialization.jsonObject(with: bytes) as? [String: Any],
              record["pending_operation"] == nil, record["starting"] == nil,
              (record["pending"] as? [String: String])?.isEmpty == true,
              let current = record["current"] as? [String: String], let version = current["version"],
              let hash = record["menu_executable_sha256"] as? String else { return nil }
        let expected = MenuBuild(version: version, sha256: hash)
        guard original != expected, try menuBuild(at: menu) == expected else { return nil }
        let status = try self.current()
        guard status.ready, status.version == version, status.manifest_sha256 == current["sha256"],
              try Data(contentsOf: journal) == bytes else { return nil }
        return expected
    }

    @discardableResult
    func run(_ tool: URL, _ arguments: [String]) throws -> Data {
        let process = Process(), pipe = Pipe()
        process.executableURL = tool
        process.currentDirectoryURL = home
        process.environment = ["HOME": home.path, "USER": NSUserName(), "LOGNAME": NSUserName(),
                               "PATH": "/usr/bin:/bin:/usr/sbin:/sbin", "TMPDIR": NSTemporaryDirectory()]
        process.arguments = arguments
        process.standardInput = FileHandle.nullDevice
        process.standardOutput = pipe
        process.standardError = pipe
        do { try process.run() } catch {
            throw Notice(local("无法启动本机组件。请检查安装文件和系统提示。",
                               "Unable to launch a local component. Check the installation and any macOS alerts."))
        }
        let output = pipe.fileHandleForReading.readDataToEndOfFile()
        process.waitUntilExit()
        guard process.terminationStatus == 0 else {
            // Never forward arbitrary command output or a raw status receipt to a dialog.
            let message = String(decoding: output.prefix(4096), as: UTF8.self)
            if message.contains("切换尚未确认") { throw Notice.pending }
            if message.contains("已变化") { throw Notice.conflict }
            if message.contains("已恢复原程序") {
                throw Notice(local("新版本启动失败，已恢复原程序。请从菜单栏核对状态。",
                                   "The update failed to start. The previous installation was restored. Check the menu bar."))
            }
            if message.contains("当前账号已有工位运行") {
                throw Notice(local("当前用户已有工位在运行。请等待启动完成，或从原启动窗口停止前台工位。",
                                   "DeckLab is already running. Wait for startup to finish or stop the foreground station in its original window."))
            }
            if message.contains("登录 Mac") {
                throw Notice(local("请在系统设置中检查 DeckLab 登录项和后台运行权限。",
                                   "Check DeckLab's login item and background settings in System Settings."))
            }
            throw Notice(local("操作未确认。请等任务和桌面会话结束，核对工位状态后再继续。",
                               "Operation unconfirmed. Wait for tasks and desktop sessions to finish, then check the station."))
        }
        return output
    }

    func status(using tool: URL) throws -> StationStatus {
        let result = try run(tool, Command.status.arguments)
        guard let state = try? JSONDecoder().decode(StationStatus.self, from: result) else { throw Notice.changed }
        return state
    }

    // Do not run a program just because its filename looks like the station.
    // The menu lives outside the replaceable station directory. Re-read the
    // current journal after every update instead of pinning yesterday's CLI.
    func installedTool() throws -> URL {
        let state = journal
        let exe = root.appendingPathComponent("decklab")
        let manifest = root.appendingPathComponent("bundle-manifest.json")
        guard exists(root) else { throw Notice.missing }
        guard trusted(apps, .typeDirectory), trusted(root, .typeDirectory),
              trusted(exe, .typeRegular), trusted(manifest, .typeRegular), trusted(state, .typeRegular),
              let journal = try JSONSerialization.jsonObject(with: Data(contentsOf: state)) as? [String: Any],
              let current = journal["current"] as? [String: String],
              current["slot"] == root.lastPathComponent else { throw Notice.conflict }
        let hashOnDisk = try digest(manifest)
        if hashOnDisk != current["sha256"] {
            // Never execute an uncommitted replacement. The native launcher
            // can reconcile an interrupted swap against the installation journal.
            if let next = journal["pending"] as? [String:String], next["sha256"] == hashOnDisk {
                throw Notice.recovery(for: journal["pending_operation"] as? String)
            }
            throw Notice.conflict
        }
        guard let doc = try JSONSerialization.jsonObject(with: Data(contentsOf: manifest)) as? [String: Any],
              let files = doc["files"] as? [String: [String: Any]],
              let hash = files["decklab"]?["sha256"] as? String, try digest(exe) == hash else { throw Notice.conflict }
        return exe
    }

    func current() throws -> StationStatus { try status(using: installedTool()) }

    func change(_ command: Command, from snapshot: StationStatus) throws -> StationStatus {
        let exe = try installedTool()
        let before = try status(using: exe)
        guard before.ready, before == snapshot,
              (command == .start && before.running == false) || (command == .stop && before.running == true)
        else { throw Notice.changed }
        let attempt = Result { try run(exe, command.arguments) }
        // A lost reply does not authorize another stop/start. Read back once.
        let after = try current()
        // A missing process alone does not prove the KeepAlive job was
        // unloaded. Only the native stop command verifies both conditions.
        if command == .stop { _ = try attempt.get() }
        guard after.ready, after.manifest_sha256 == before.manifest_sha256,
              after.running == (command == .start) else {
            _ = try attempt.get()
            throw Notice.changed
        }
        return after
    }
}
