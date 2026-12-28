import AppKit
import SwiftUI

func check(_ condition: @autoclosure () throws -> Bool, _ name: String) throws {
    if try !condition() { throw Notice(name) }
    print("ok", name)
}

func refuse<T>(_ name: String, _ f: () throws -> T) throws {
    do { _ = try f() } catch {
        print("ok refused", name)
        return
    }
    throw Notice("unexpectedly accepted " + name)
}

@main
@MainActor
struct CheckGUI {
    static let fm = FileManager.default
    static let language = local("zh", "en")

    static func draw(_ phase: InstallerModel.Phase, _ dist: Distribution, _ name: String, _ dest: URL,
                     dark: Bool = false, rootStatus: String? = nil) throws {
        let model = InstallerModel()
        model.phase = phase
        model.version = dist.version
        model.isInternal = dist.edition == "internal"
        model.hasRoot = model.isInternal && rootStatus != nil
        model.rootStatus = rootStatus
        let host = NSHostingController(rootView: InstallerView(model: model, primary: {}, cancel: {}, retryRoot: {}))
        let window = NSWindow(contentViewController: host)
        window.styleMask = [.titled, .closable, .miniaturizable, .fullSizeContentView]
        window.titlebarAppearsTransparent = true
        window.appearance = NSAppearance(named: dark ? .darkAqua : .aqua)
        window.isReleasedWhenClosed = false
        defer { window.close() }
        let view = host.view
        window.layoutIfNeeded()
        // Render only this test view. No screen capture or accessibility permission.
        window.orderBack(nil)
        RunLoop.current.run(until: Date(timeIntervalSinceNow: 0.3))
        view.layoutSubtreeIfNeeded()
        view.displayIfNeeded()
        let bounds = view.bounds
        guard let rep = view.bitmapImageRepForCachingDisplay(in: bounds) else { throw Notice("bitmap") }
        view.cacheDisplay(in: bounds, to: rep)
        try check(bounds.width > 400 && bounds.height > 300, "layout " + name)
        guard let bytes = rep.representation(using: .png, properties: [:]) else { throw Notice("render") }
        try bytes.write(to: dest.appendingPathComponent(language + "-" + name + ".png"))
    }

    static func package(_ arg: String) throws -> Distribution {
        let path = URL(fileURLWithPath: arg).appendingPathComponent("Install DeckLab.app")
        guard let bundle = Bundle(url: path) else { throw Notice.package }
        return try Distribution(bundle: bundle)
    }

    static func main() {
        do { try verify() } catch {
            print("FAILED", error)
            exit(1)
        }
    }

    static func verify() throws {
        NSApplication.shared.setActivationPolicy(.accessory)
        let args = CommandLine.arguments
        let community = try package(args[1]), internalPackage = try package(args[2])
        NSApp.applicationIconImage = NSImage(contentsOf: community.resources.appendingPathComponent("DeckLab.icns"))
        let output = URL(fileURLWithPath: args[3])
        let home = URL(fileURLWithPath: args[4]).standardizedFileURL.resolvingSymlinksInPath()
        let station = Station(home: home)
        try fm.createDirectory(at: home, withIntermediateDirectories: false)
        let first = try PreparedInstall(package: community, station: station)
        let wrong = try PreparedInstall(package: internalPackage, station: station)
        let fresh = try first.preview()
        try check(!fresh.status.installed && !exists(station.root) && !exists(station.menu), "first install check only")
        let internalFresh = try wrong.preview()
        try check(!internalFresh.status.installed, "internal check only")
        try check(!first.hasRoot && wrong.hasRoot, "only the internal installer offers HTTPS root setup")
        try draw(.ready(internalFresh), internalPackage, "ca-install", output, rootStatus: "pending")
        for state in ["checking", "installed", "present", "unconfirmed", "untrusted"] {
            try draw(.done, internalPackage, "ca-" + state, output, dark: state == "checking", rootStatus: state)
        }
        try draw(.ready(fresh), community, "install", output)

        // Model the existing ZIP's journal, job definition and lock without
        // registering anything on this Mac or starting a real collector.
        try fm.createDirectory(at: station.apps, withIntermediateDirectories: true)
        try station.run(URL(fileURLWithPath: "/usr/bin/ditto"), ["-x", "-k",
            community.resources.appendingPathComponent("DeckLab.zip").path, station.apps.path])
        try fm.moveItem(at: station.apps.appendingPathComponent("DeckLab"), to: station.root)
        let agent = home.appendingPathComponent("Library/LaunchAgents/io.decklab.station.plist")
        let state = station.data.appendingPathComponent(".macos")
        try fm.createDirectory(at: agent.deletingLastPathComponent(), withIntermediateDirectories: true)
        try fm.createDirectory(at: state, withIntermediateDirectories: true)
        let label = """
        <?xml version="1.0" encoding="UTF-8"?>
        <!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
        <plist version="1.0">
        <dict>
          <key>Label</key><string>io.decklab.station</string>
          <key>ProgramArguments</key>
          <array><string>\(station.root.path)/decklab</string><string>service</string><string>run</string></array>
          <key>RunAtLoad</key><true/>
          <key>KeepAlive</key><true/>
          <key>ThrottleInterval</key><integer>10</integer>
          <key>ExitTimeOut</key><integer>30</integer>
        </dict>
        </plist>

        """
        try Data(label.utf8).write(to: agent)
        let journal = state.appendingPathComponent("installation.json")
        let ref = ["slot": "DeckLab Station", "version": community.version, "sha256": community.manifestHash]
        let pending = ["slot": ".decklab-1234", "version": community.version, "sha256": internalPackage.manifestHash]
        try JSONSerialization.data(withJSONObject: ["current": ref, "pending": pending]).write(to: journal)
        do {
            _ = try first.preview()
            throw Notice("unexpectedly allowed repeat install during update")
        } catch {
            try check(error.localizedDescription.contains("Start-DeckLab.command"), "interrupted update needs service start")
        }
        let prior = ["slot": "DeckLab Station", "version": community.version, "sha256": internalPackage.manifestHash]
        let swapped = ["slot": ".decklab-1234", "version": community.version, "sha256": community.manifestHash]
        try JSONSerialization.data(withJSONObject: ["current": prior, "pending": swapped]).write(to: journal)
        do {
            _ = try station.installedTool()
            throw Notice("unexpectedly trusted uncommitted tool")
        } catch {
            try check(error.localizedDescription.contains("Start-DeckLab.command"), "offer recovery after swap without launching")
        }
        try draw(.failed(Notice.pending.localizedDescription), community, "restore", output)
        try check(!Notice.recovery(for:"install").localizedDescription.contains("Start-DeckLab.command") &&
                  !Notice.recovery(for:"uninstall").localizedDescription.contains("ZIP"),
                  "distinct recovery for install and removal")
        try JSONSerialization.data(withJSONObject: ["current": ref, "pending": swapped, "pending_operation": "uninstall"]).write(to: journal)
        let removing = try first.preview()
        try check(removing.removing && !removing.menuOnly && !removing.complete, "explicit removal recovery")
        try refuse("install during removal") { try first.install(removing) }
        try refuse("other edition during removal") { try wrong.preview() }
        try draw(.ready(removing), community, "remove", output)
        try draw(.removed, community, "removed", output)
        try JSONSerialization.data(withJSONObject: ["current": ref, "pending": swapped, "pending_operation": "install"]).write(to: journal)
        let resuming = try first.preview()
        try check(resuming.status.pending && !resuming.removing && !resuming.sameStation, "interrupted install on same image")
        try refuse("stale resume after removal") { try first.resumeRemoval(removing) }
        try JSONSerialization.data(withJSONObject: ["current": ref]).write(to: journal)
        let stopped = try first.preview()
        try check(stopped.sameStation && stopped.status.running == false, "installed and stopped")
        let lock = open(state.appendingPathComponent("running.lock").path, O_CREAT | O_RDWR, 0o600)
        guard lock >= 0, flock(lock, LOCK_EX | LOCK_NB) == 0 else { throw Notice("lock") }
        defer { close(lock) }
        let address = "http://127.0.0.1:12345/"
        let receipt: [String: Any] = ["pid":getpid(), "agent_pid":getpid(), "sha256":community.manifestHash, "url":address]
        try JSONSerialization.data(withJSONObject: receipt).write(to: state.appendingPathComponent("instance.json"))
        let same = try first.preview()
        try check(same.menuOnly && same.status.address?.absoluteString == address, "add menu without restarting")
        try check(same.status.launchAddress?.absoluteString == address + "#decklab-open", "mark only the desktop open URL")
        try refuse("old selection") { try first.install(stopped) }
        try refuse("other channel") { try wrong.preview() }
        try draw(.ready(same), community, "add", output, dark: true)
        try check(try first.install(same) == same.status, "station untouched after publishing menu")
        try refuse("stale selection after publishing") { try first.install(same) }
        let complete = try first.preview()
        try check(complete.complete && exists(station.menu), "reopening installer")
        // Only render the same-version action. Never invoke a keychain repair on the host.
        try draw(.ready(complete), internalPackage, "ca-repair", output, rootStatus: "unconfirmed")
        try check(try first.install(complete) == same.status, "repeat install is a no-op")
        // The running menu must ignore prepared, partially committed and
        // unrelated applications, even if the installed file has changed.
        let installed = try station.menuBuild(at: station.menu)
        let old = MenuBuild(version: "0.0.1", sha256: String(repeating: "0", count: 64))
        // Status requires both digests. The installer tests cover the full
        // file-set digest. This fixture only exercises the live executable.
        let committed: [String: Any] = ["current": ref, "pending": [String: String](),
                                        "menu_sha256": String(repeating: "1", count: 64),
                                        "menu_executable_sha256": installed.sha256]
        func replaceRecord(_ patch: [String: Any]) throws {
            let record = committed.merging(patch) { _, new in new }
            try JSONSerialization.data(withJSONObject: record).write(to: journal, options: .atomic)
        }
        try check(try station.committedMenu(replacing: old) == nil, "legacy journal does not offer replacement")
        for patch: [String: Any] in [["starting": true], ["pending": pending], ["pending_operation": "install"],
                                      ["menu_executable_sha256": old.sha256],
                                      ["current": ["version": old.version, "sha256": community.manifestHash]]] {
            try replaceRecord(patch)
            try check(try station.committedMenu(replacing: old) == nil, "rejected premature or mismatched menu")
        }
        // A matching menu cannot authorize a station whose on-disk manifest
        // conflicts with the journal. installedTool rejects it before launch.
        try replaceRecord(["current": prior])
        do {
            _ = try station.committedMenu(replacing: old)
            throw Notice("accepted conflicting station manifest")
        } catch let error as Notice where error.errorDescription == Notice.conflict.errorDescription {
            print("ok refused conflicting station manifest")
        }
        try replaceRecord([:])
        try check(try station.committedMenu(replacing: old) == installed, "committed matching menu")
        try check(try station.committedMenu(replacing: installed) == nil, "never relaunch the same menu")
        try JSONSerialization.data(withJSONObject: ["current": ref]).write(to: journal)
        try draw(.done, community, "ready", output)
        try draw(.failed(Notice.conflict.localizedDescription), internalPackage, "failure", output)
        let tray = MenuController(station:station)
        tray.configure()
        tray.refresh()
        let deadline = Date(timeIntervalSinceNow: 4)
        while Date() < deadline && !tray.menu.items[2].isEnabled {
            RunLoop.current.run(until: Date(timeIntervalSinceNow: 0.1))
        }
        let items = tray.menu.items
        try check(items[5].isHidden, "community menu has no certificate action")
        try check(items.first?.title.contains(community.version) == true && items[2].isEnabled &&
            items[3].toolTip == address && items[4].isEnabled && items[4].title == local("停止工位…", "Stop Station…"),
            "native menu presents status, URL and stop")
        try check(tray.applicationShouldTerminate(NSApp) == .terminateNow && (try station.current()) == same.status,
                  "menu quit leaves station running")
        try fm.removeItem(at: station.menu.appendingPathComponent("Contents/MacOS/DeckLabMenu"))
        try refuse("damaged existing app") { try first.preview() }
        for value in ["https://example.test:123/", "http://127.0.0.1:12345/open",
                      "http://example.test:12345/", "http://127.0.0.1:0/", "file:///Applications", "http://x@127.0.0.1:80/"] {
            let invalid: [String:Any] = ["url":value, "running":true, "installed":true, "login_item":true, "manifest_sha256":community.manifestHash]
            let status = try JSONDecoder().decode(StationStatus.self, from: JSONSerialization.data(withJSONObject:invalid))
            try check(status.address == nil && status.launchAddress == nil, "ignore invalid station address")
        }
        let root = try station.run(URL(fileURLWithPath: "/usr/bin/unzip"), ["-p",
            internalPackage.resources.appendingPathComponent("DeckLab.zip").path, "DeckLab/station-root-ca.cer"])
        try serviceActions(home.appendingPathComponent("commands"), root: root)
        print("GUI checks complete", language)
    }
}
