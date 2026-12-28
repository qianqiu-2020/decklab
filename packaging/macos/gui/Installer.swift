import AppKit
import SwiftUI

struct Installation {
    let status: StationStatus
    let sameStation: Bool
    let existingMenu: MenuBuild?
    let menuMatches: Bool

    var updatePair: Bool { status.installed && !status.pending && !sameStation && existingMenu != nil }
    var menuOnly: Bool { sameStation && status.running == true && !menuMatches }
    var complete: Bool { sameStation && menuMatches && status.running == true }
    var removing: Bool { status.pending_operation == "uninstall" }
}

struct Distribution {
    let version: String
    let edition: String
    let resources: URL
    let archiveHash: String
    let manifestHash: String
    let menuHash: String

    init(bundle: Bundle) throws {
        guard let version = bundle.infoDictionary?["CFBundleShortVersionString"] as? String,
              let edition = bundle.infoDictionary?["DeckLabEdition"] as? String,
              ["internal", "community"].contains(edition), let url = bundle.resourceURL,
              let archive = bundle.infoDictionary?["DeckLabArchiveSHA256"] as? String,
              let manifest = bundle.infoDictionary?["DeckLabManifestSHA256"] as? String,
              let menu = bundle.infoDictionary?["DeckLabMenuSHA256"] as? String else { throw Notice.package }
        self.version = version
        self.edition = edition
        resources = url
        archiveHash = archive
        manifestHash = manifest
        menuHash = menu
    }
}

// Only the installer knows about the disk image. The installed menu and
// launchd service have no paths or running processes on its volume.
final class PreparedInstall {
    private let scratch: URL
    private let station: Station
    private let package: Distribution
    private let gateway: URL
    private let menu: URL
    private let build: MenuBuild

    var hasRoot: Bool {
        package.edition == "internal" &&
            exists(gateway.deletingLastPathComponent().appendingPathComponent("station-root-ca.cer"))
    }

    init(package: Distribution, station: Station) throws {
        self.package = package
        self.station = station
        let work = FileManager.default.temporaryDirectory.appendingPathComponent("DeckLab-" + UUID().uuidString)
        scratch = work
        self.gateway = work.appendingPathComponent("DeckLab/decklab")
        self.menu = work.appendingPathComponent("DeckLab.app")
        try FileManager.default.createDirectory(at: work, withIntermediateDirectories: false,
                                                attributes: [.posixPermissions: 0o700])
        do {
            for (name, expected) in [("DeckLab.zip", package.archiveHash), ("Menu.zip", package.menuHash)] {
                let archive = package.resources.appendingPathComponent(name)
                guard try digest(archive) == expected else { throw Notice.package }
                try station.run(URL(fileURLWithPath: "/usr/bin/ditto"), ["-x", "-k", archive.path, work.path])
            }
            let inventory = try station.run(gateway, Command.verify.arguments)
            guard inventory == Data((package.manifestHash + "\n").utf8),
                  try Self.edition(at: gateway.deletingLastPathComponent()) == package.edition
            else { throw Notice.package }
            build = try station.menuBuild(at: menu)
            guard build.version == package.version else { throw Notice.package }
        } catch {
            try? FileManager.default.removeItem(at: work)
            throw error
        }
    }

    deinit { try? FileManager.default.removeItem(at: scratch) }

    private static func edition(at path: URL) throws -> String {
        let marker = path.appendingPathComponent("release-edition.txt")
        return try String(contentsOf: marker, encoding: .utf8).trimmingCharacters(in: .whitespacesAndNewlines)
    }

    private func existingMenu() throws -> MenuBuild? {
        guard exists(station.menu) else { return nil }
        do { return try station.menuBuild(at: station.menu) } catch {
            throw Notice(local("个人应用程序文件夹中已有其他或损坏的 DeckLab.app。请先在访达中核对，安装器不会覆盖它。",
                               "Another or damaged DeckLab.app already exists in your Applications folder. Check it in Finder before installing."))
        }
    }

    func preview() throws -> Installation {
        if exists(station.apps) && !trusted(station.apps, .typeDirectory) { throw Notice.conflict }
        let installedMenu = try existingMenu()
        let status = try station.status(using: gateway)
        let same = status.manifest_sha256 == package.manifestHash
        if status.pending {
            guard same, status.pending_manifest_sha256 == package.manifestHash,
                  status.version == package.version, status.running == false,
                  status.pending_operation == "install" || status.pending_operation == "uninstall"
            else { throw Notice.recovery(for: status.pending_operation) }
            return Installation(status: status, sameStation: false, existingMenu: installedMenu, menuMatches: false)
        }
        if status.installed {
            guard status.ready, let version = status.version else { throw Notice.conflict }
            guard version.compare(package.version, options: .numeric) != .orderedDescending else {
                throw Notice(local("已安装的版本更新。请使用相同或更高版本的磁盘映像。",
                                   "A newer version is installed. Choose the same version or a newer disk image."))
            }
            guard try Self.edition(at: station.root) == package.edition else {
                throw Notice(local("当前工位来自另一发行渠道。请使用与原工位相同的社区版或内网版。",
                                   "This station is from a different channel. Use its original community or internal edition."))
            }
            if same {
                let installed = try station.installedTool()
                guard try station.run(installed, Command.verify.arguments) == Data((package.manifestHash + "\n").utf8)
                else { throw Notice.conflict }
            }
        }
        return Installation(status: status, sameStation: status.installed && same, existingMenu: installedMenu,
                            menuMatches: installedMenu == build)
    }

    func install(_ choice: Installation) throws -> StationStatus {
        // A second window may have installed another edition while this one
        // was waiting for the user. Never silently change the reviewed action.
        guard !choice.removing, try station.status(using: gateway) == choice.status,
              try existingMenu() == choice.existingMenu else { throw Notice.changed }
        // Old menus have no journal observer. During an interactive upgrade
        // the installer owns their normal quit and relaunch. If the station
        // refuses the upgrade, reopen only the unchanged, previously open app.
        let reopen = choice.updatePair ? try quitMenu() : false
        var completed = false
        defer {
            if reopen && !completed, let prior = choice.existingMenu,
               (try? existingMenu()) == prior, let restored = try? station.current(),
               restored.ready && restored.manifest_sha256 == choice.status.manifest_sha256 {
                let config = NSWorkspace.OpenConfiguration()
                config.activates = false
                NSWorkspace.shared.openApplication(at: station.menu, configuration: config)
            }
        }
        if choice.sameStation && !hasRoot && choice.status.running == false {
            _ = try station.change(.start, from: choice.status)
        } else if !choice.sameStation || hasRoot {
            let command: Command = choice.updatePair ? .upgradeWithMenu : .install
            let attempt = Result { try station.run(gateway, command.arguments) }
            let after = try station.status(using: gateway)
            guard after.ready, after.running == true, after.manifest_sha256 == package.manifestHash else {
                _ = try attempt.get()
                throw Notice.changed
            }
        }
        let live = try station.current()
        guard live.ready, live.address != nil, live.manifest_sha256 == package.manifestHash,
              try existingMenu() == (choice.updatePair ? build : choice.existingMenu) else { throw Notice.changed }
        if !choice.updatePair && !choice.menuMatches { try publishMenu(replacing: choice.existingMenu) }
        completed = true
        return live
    }

    func resumeRemoval(_ choice: Installation) throws {
        guard choice.removing, choice.status.manifest_sha256 == package.manifestHash,
              try station.status(using: gateway) == choice.status else { throw Notice.changed }
        // The command rechecks the pending removal under the station lock.
        // Never turn a stale selection into a new uninstall or center request.
        let attempt = Result { try station.run(gateway, Command.resumeRemoval.arguments) }
        let after = try station.status(using: gateway)
        guard !after.installed, !after.pending else {
            _ = try attempt.get()
            throw Notice.changed
        }
    }

    private func quitMenu() throws -> Bool {
        let running = NSRunningApplication.runningApplications(withBundleIdentifier: MenuBuild.identifier)
            .filter { $0.bundleURL?.standardizedFileURL.path == station.menu.standardizedFileURL.path }
        // Ask the old menu to exit normally. It refuses while a service
        // action is in progress. Never kill the menu or the station.
        for other in running { other.terminate() }
        for _ in 0..<40 where running.contains(where: { !$0.isTerminated }) { Thread.sleep(forTimeInterval: 0.1) }
        if running.contains(where: { !$0.isTerminated }) {
            throw Notice(local("请等待当前操作结束，退出原菜单栏应用后再重新检查。",
                               "Wait for the current action to finish, quit the old menu bar app, then check again."))
        }
        return !running.isEmpty
    }

    private func publishMenu(replacing prior: MenuBuild?) throws {
        guard trusted(station.apps, .typeDirectory) else { throw Notice.conflict }
        let fm = FileManager.default
        let stage = station.apps.appendingPathComponent(".decklab-menu-" + UUID().uuidString)
        try fm.createDirectory(at: stage, withIntermediateDirectories: false, attributes: [.posixPermissions: 0o700])
        defer { try? fm.removeItem(at: stage) }
        let app = stage.appendingPathComponent("DeckLab.app")
        try fm.copyItem(at: menu, to: app)
        guard try station.menuBuild(at: app) == build, try existingMenu() == prior else { throw Notice.conflict }
        if prior != nil { _ = try quitMenu() }
        guard try existingMenu() == prior,
              renamex_np(app.path, station.menu.path, UInt32(prior == nil ? RENAME_EXCL : RENAME_SWAP)) == 0
        else { throw Notice.changed }
    }
}

#if !DECKLAB_UI_TESTS
@main
#endif
@MainActor
final class Installer: NSObject, NSApplicationDelegate, NSWindowDelegate {
    private let station = Station()
    private let model = InstallerModel()
    private var window: NSWindow!
    private var prepared: PreparedInstall?
    private var requestLogin = false
    private var closing = false
    private var installedManifest: String?

    static func main() {
        let app = NSApplication.shared
        let delegate = Installer()
        app.setActivationPolicy(.regular)
        app.delegate = delegate
        withExtendedLifetime(delegate) { app.run() }
    }

    func applicationDidFinishLaunching(_ notification: Notification) {
        let main = NSMenu()
        let appMenu = NSMenu()
        appMenu.addItem(withTitle: local("退出安装器", "Quit Installer"), action: #selector(NSApplication.terminate(_:)), keyEquivalent: "q")
        main.addItem(withTitle: "DeckLab", action: nil, keyEquivalent: "").submenu = appMenu
        NSApp.mainMenu = main
        let host = NSHostingController(rootView: InstallerView(model: model,
            primary: { [weak self] in self?.primary() },
            cancel: { NSApp.terminate(nil) },
            retryRoot: { [weak self] in self?.retryRoot() }))
        window = NSWindow(contentViewController: host)
        window.styleMask = [.titled, .closable, .miniaturizable, .fullSizeContentView]
        window.title = local("安装 DeckLab", "Install DeckLab")
        window.titleVisibility = .hidden
        window.titlebarAppearsTransparent = true
        window.isMovableByWindowBackground = true
        window.delegate = self
        window.center()
        window.makeKeyAndOrderFront(nil)
        NSApp.activate()
        check()
    }

    func applicationShouldTerminate(_ sender: NSApplication) -> NSApplication.TerminateReply {
        if model.retryingRoot { return .terminateCancel }
        switch model.phase {
        case .checking:
            closing = true
            window?.orderOut(nil)
            return .terminateLater
        case .working: return .terminateCancel
        default:
            prepared = nil
            return .terminateNow
        }
    }

    func windowShouldClose(_ sender: NSWindow) -> Bool { NSApp.terminate(nil); return false }

    private func check() {
        model.phase = .checking
        Task {
            do {
                let package = try Distribution(bundle: .main)
                model.version = package.version
                model.isInternal = package.edition == "internal"
                let (input, option) = try await Task.detached(priority: .userInitiated) { [station] in
                    let input = try PreparedInstall(package: package, station: station)
                    return (input, try input.preview())
                }.value
                prepared = input
                model.hasRoot = input.hasRoot && !option.removing
                model.rootStatus = nil
                model.phase = .ready(option)
            } catch { model.phase = .failed(error.localizedDescription) }
            if closing {
                prepared = nil
                NSApp.reply(toApplicationShouldTerminate: true)
            }
        }
    }

    // The new login item owns an upgrade's system dialog. Read its status
    // without blocking the window or retrying an unconfirmed import.
    private func followRoot(manifest: String) async {
        for _ in 0..<155 {
            try? await Task.sleep(nanoseconds: 2_000_000_000)
            guard case .done = model.phase, model.rootStatus == "checking" else { return }
            guard let after = try? await Task.detached(operation: { [station] in try station.current() }).value
                else { continue }
            guard case .done = model.phase, installedManifest == manifest else { return }
            guard after.manifest_sha256 == manifest else {
                model.rootStatus = "unconfirmed"
                return
            }
            model.rootStatus = after.https_root_ca
            if model.rootStatus != "checking" { return }
        }
        model.rootStatus = "unconfirmed"
    }

    private func retryRoot() {
        guard case .done = model.phase, model.hasRoot, let manifest = installedManifest,
              !model.retryingRoot, model.rootStatus != "checking" else { return }
        model.retryingRoot = true
        model.rootStatus = "checking"
        Task {
            defer { model.retryingRoot = false }
            do {
                let result = try await Task.detached(priority: .userInitiated) { [station] in
                    try station.retryRoot(manifest: manifest)
                }.value
                model.rootStatus = result
                if result == "checking" {
                    Task { await followRoot(manifest: manifest) }
                }
            } catch {
                model.rootStatus = "unconfirmed"
                let alert = NSAlert()
                alert.messageText = local("未确认 HTTPS 信任", "HTTPS trust not confirmed")
                alert.informativeText = error.localizedDescription
                alert.runModal()
            }
        }
    }

    private func primary() {
        switch model.phase {
        case .ready(let choice):
            guard let input = prepared else { return }
            model.phase = .working
            window.standardWindowButton(.closeButton)?.isEnabled = false
            Task {
                defer {
                    prepared = nil
                    window.standardWindowButton(.closeButton)?.isEnabled = true
                }
                do {
                    if choice.removing {
                        try await Task.detached(priority: .userInitiated) { try input.resumeRemoval(choice) }.value
                        model.phase = .removed
                        return
                    }
                    let status = try await Task.detached(priority: .userInitiated) { try input.install(choice) }.value
                    installedManifest = status.manifest_sha256
                    model.rootStatus = status.https_root_ca
                    let config = NSWorkspace.OpenConfiguration()
                    config.activates = false
                    // Keep this installer's selection if the menu was copied
                    // but Launch Services failed on the first attempt.
                    if choice.existingMenu == nil { requestLogin = model.login }
                    if requestLogin { config.arguments = ["--show-at-login"] }
                    let app = try await NSWorkspace.shared.openApplication(at: station.menu, configuration: config)
                    guard app.bundleURL?.standardizedFileURL.path == station.menu.standardizedFileURL.path,
                          app.bundleIdentifier == MenuBuild.identifier else { throw Notice.changed }
                    requestLogin = false
                    model.existingStation = choice.status.installed
                    model.phase = .done
                    if model.hasRoot, status.https_root_ca == "checking", let manifest = installedManifest {
                        Task { await followRoot(manifest: manifest) }
                    }
                } catch { model.phase = .failed(error.localizedDescription) }
            }
        case .failed: check()
        case .done:
            model.phase = .working
            Task {
                let status = try? await Task.detached(priority: .userInitiated) { [station] in try station.current() }.value
                guard let url = status?.launchAddress, NSWorkspace.shared.open(url) else {
                    model.phase = .failed(local("请检查工位运行状态，再从菜单栏打开工位。",
                                                "Check the station, then open it from the menu bar."))
                    return
                }
                model.phase = .done
                NSApp.terminate(nil)
            }
        default: break
        }
    }
}
