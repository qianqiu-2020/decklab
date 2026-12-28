import AppKit
import ServiceManagement

// A monochrome version of the DeckLab D and plug. The system draws template
// images in the menu bar's current appearance, including its selected state.
func menuMark() -> NSImage {
    let image = NSImage(size: NSSize(width: 18, height: 18), flipped: true) { _ in
        let p = NSBezierPath()
        p.windingRule = .evenOdd
        p.move(to: NSPoint(x: 2, y: 2))
        p.line(to: NSPoint(x: 8, y: 2))
        p.curve(to: NSPoint(x: 8, y: 16), controlPoint1: NSPoint(x: 19, y: 2),
                controlPoint2: NSPoint(x: 19, y: 16))
        p.line(to: NSPoint(x: 2, y: 16))
        p.close()
        p.appendRoundedRect(NSRect(x: 6, y: 5.3, width: 6.2, height: 7.4), xRadius: 2.4, yRadius: 2.4)
        p.appendRect(NSRect(x: 2, y: 8.1, width: 4, height: 1.8))
        NSColor.black.setFill()
        p.fill()
        return true
    }
    image.isTemplate = true
    return image
}

#if !DECKLAB_UI_TESTS
@main
#endif
@MainActor
final class MenuController: NSObject, NSApplicationDelegate, NSMenuDelegate {
    private let station: Station
    private let status = NSStatusBar.system.statusItem(withLength: NSStatusItem.squareLength)
    let menu = NSMenu()
    private let summary = NSMenuItem()
    private let openItem = NSMenuItem()
    private let copyItem = NSMenuItem()
    private let control = NSMenuItem()
    private let certificate = NSMenuItem()
    private let login = NSMenuItem()
    private var state: StationStatus?
    private var checkError: Error?
    private var busy = false {
        didSet { if !busy { checkReplacement() } }
    }
    private var revision = 0
    private var installedBuild: MenuBuild?
    private var journalWatcher: DispatchSourceFileSystemObject?
    private var replacementCheck: Task<Void, Never>?

    init(station: Station) { self.station = station }

    static func main() {
        let app = NSApplication.shared
        let delegate = MenuController(station: Station())
        app.setActivationPolicy(.accessory)
        app.delegate = delegate
        withExtendedLifetime(delegate) { app.run() }
    }

    func applicationDidFinishLaunching(_ notification: Notification) {
        configure()
        refresh()
        watchInstallation()
        NSWorkspace.shared.notificationCenter.addObserver(self, selector: #selector(wake(_:)),
            name: NSWorkspace.didWakeNotification, object: nil)
        if CommandLine.arguments.dropFirst().elementsEqual(["--show-at-login"]),
           SMAppService.mainApp.status == .notRegistered {
            changeLogin()
        }
    }

    // An online switch doesn't launch an app on behalf of an absent menu.
    // Only the running copy at the installed path watches the journal. Watch
    // the directory because both the journal and the app are replaced by rename.
    private func watchInstallation() {
        guard Bundle.main.bundleURL.standardizedFileURL.path == station.menu.standardizedFileURL.path,
              let build = try? station.menuBuild(at: station.menu),
              Bundle.main.infoDictionary?["CFBundleShortVersionString"] as? String == build.version else { return }
        installedBuild = build
        let fd = open(station.journal.deletingLastPathComponent().path, O_EVTONLY | O_NOFOLLOW | O_DIRECTORY | O_CLOEXEC)
        guard fd >= 0 else { return }
        let watcher = DispatchSource.makeFileSystemObjectSource(fileDescriptor: fd, eventMask: .write, queue: .main)
        watcher.setEventHandler { [weak self] in self?.checkReplacement() }
        watcher.setCancelHandler { close(fd) }
        journalWatcher = watcher
        watcher.resume()
        checkReplacement()
    }

    private func checkReplacement() {
        guard !busy, let original = installedBuild else { return }
        replacementCheck?.cancel()
        replacementCheck = Task {
            // Coalesce the writes during preparation, restart and commit.
            try? await Task.sleep(nanoseconds: 350_000_000)
            guard !Task.isCancelled, !busy, NSApp.modalWindow == nil else { return }
            let next = await Task.detached { [station] in
                try? station.committedMenu(replacing: original)
            }.value
            guard next != nil, !Task.isCancelled, !busy, NSApp.modalWindow == nil else { return }
            busy = true
            revision += 1
            update(local("正在更新菜单栏", "Updating Menu Bar"))
            let config = NSWorkspace.OpenConfiguration()
            config.activates = false
            config.createsNewApplicationInstance = true
            // No --show-at-login flag. The user's login choice stays intact.
            if let app = try? await NSWorkspace.shared.openApplication(at: station.menu, configuration: config),
               app.processIdentifier != getpid(), !app.isTerminated,
               app.bundleIdentifier == MenuBuild.identifier,
               app.bundleURL?.standardizedFileURL.path == station.menu.standardizedFileURL.path {
                installedBuild = nil
                busy = false
                NSApp.terminate(nil)
            } else {
                // Keep the old menu usable. Retry only on a refresh / new change.
                installedBuild = nil
                busy = false
                installedBuild = original
                update(local("请重新打开菜单栏应用", "Reopen the Menu Bar App"))
            }
        }
    }

    func applicationWillTerminate(_ notification: Notification) {
        journalWatcher?.cancel()
        replacementCheck?.cancel()
    }

    func configure() {
        status.button?.image = menuMark()
        status.button?.setAccessibilityLabel("DeckLab")
        status.menu = menu
        menu.delegate = self
        menu.autoenablesItems = false

        func add(_ item: NSMenuItem, _ title: String, _ icon: String, _ action: Selector?) {
            item.title = title
            item.image = NSImage(systemSymbolName: icon, accessibilityDescription: nil)
            item.target = self
            item.action = action
            item.isEnabled = action != nil
            menu.addItem(item)
        }
        add(summary, "DeckLab", "circle", nil)
        menu.addItem(.separator())
        add(openItem, local("打开工位", "Open Station"), "safari", #selector(openStation))
        add(copyItem, local("复制工位地址", "Copy Station Address"), "doc.on.doc", #selector(copyAddress))
        add(control, "", "power", #selector(changeService))
        add(certificate, "", "checkmark.seal", #selector(checkRoot))
        menu.addItem(.separator())
        add(NSMenuItem(), local("显示工位文件", "Show Station in Finder"), "folder", #selector(showStation))
        add(login, "", "menubar.rectangle", #selector(changeLogin))
        add(NSMenuItem(), local("刷新状态", "Refresh Status"), "arrow.clockwise", #selector(refresh))
        menu.addItem(.separator())
        add(NSMenuItem(), local("退出菜单栏，保留工位", "Quit Menu Bar Only"), "xmark.circle", #selector(quit))
        update()
    }

    func applicationShouldHandleReopen(_ sender: NSApplication, hasVisibleWindows: Bool) -> Bool {
        status.button?.performClick(nil)
        return true
    }

    func applicationShouldTerminate(_ sender: NSApplication) -> NSApplication.TerminateReply {
        busy ? .terminateCancel : .terminateNow
    }

    func menuWillOpen(_ menu: NSMenu) { refresh() }

    private func update(_ info: String? = nil) {
        let ready = state?.ready == true
        let running = state?.running == true
        let valid = ready && !busy
        let address = state?.address
        let caption: String
        if let info { caption = info }
        else if state?.pending == true { caption = local("切换中", "Switching") }
        else if !ready { caption = local("状态待核对", "Check station") }
        else { caption = running ? local("运行中", "Running") : local("已停止", "Stopped") }
        let version = state?.version.map { " " + $0 } ?? ""
        summary.title = "DeckLab\(version)  ·  \(caption)"
        let symbol = busy ? "clock" : !ready ? "exclamationmark.circle" : running ? "checkmark.circle.fill" : "pause.circle"
        summary.image = NSImage(systemSymbolName: symbol, accessibilityDescription: nil)
        status.button?.toolTip = [summary.title, address?.absoluteString].compactMap { $0 }.joined(separator: "\n")
        status.button?.appearsDisabled = ready && !running && !busy
        openItem.title = ready && !running ? local("启动并打开工位", "Start and Open Station") : local("打开工位", "Open Station")
        openItem.isEnabled = valid && (!running || address != nil)
        copyItem.isEnabled = valid && address != nil
        copyItem.toolTip = address?.absoluteString
        control.title = running ? local("停止工位…", "Stop Station…") : local("启动工位", "Start Station")
        control.image = NSImage(systemSymbolName: running ? "stop.circle" : "play.circle", accessibilityDescription: nil)
        control.isEnabled = valid
        certificate.isHidden = state?.https_root_ca == nil
        certificate.isEnabled = valid && state?.https_root_ca != "checking"
        switch state?.https_root_ca {
        case "checking": certificate.title = local("正在检查 HTTPS 证书…", "Checking HTTPS Certificate…")
        case "unconfirmed", "untrusted": certificate.title = local("重试 HTTPS 证书…", "Retry HTTPS Certificate…")
        default: certificate.title = local("检查 HTTPS 证书…", "Check HTTPS Certificate…")
        }
        if !busy && (state?.pending == true || checkError != nil) {
            control.title = local("查看恢复步骤…", "Show Recovery Steps…")
            control.image = NSImage(systemSymbolName: "info.circle", accessibilityDescription: nil)
            control.isEnabled = true
        }
        let registration = SMAppService.mainApp.status
        login.state = registration == .enabled ? .on : .off
        login.title = registration == .requiresApproval
            ? local("在系统设置中允许菜单栏自启…", "Allow Login Item in Settings…")
            : local("登录时显示菜单栏图标", "Show Menu Bar Icon at Login")
        login.isEnabled = !busy
    }

    @objc private func wake(_ notification: Notification) { refresh() }

    @objc func refresh() {
        guard !busy else { return }
        checkReplacement()
        revision += 1
        let request = revision
        Task {
            let result = await Task.detached(priority: .userInitiated) { [station] in
                Result { try station.current() }
            }.value
            guard request == revision else { return }
            state = try? result.get()
            checkError = nil
            if case .failure(let error) = result { checkError = error }
            update()
            summary.toolTip = checkError?.localizedDescription
        }
    }

    @objc private func openStation() { perform(.open) }
    @objc private func copyAddress() { perform(.copy) }
    @objc private func checkRoot() {
        guard !busy, let before = state, before.ready, let hash = before.manifest_sha256,
              before.https_root_ca != nil, before.https_root_ca != "checking" else { return }
        revision += 1
        busy = true
        update(local("正在检查 HTTPS 证书", "Checking HTTPS Certificate"))
        Task {
            defer { busy = false; refresh() }
            do {
                let result = try await Task.detached(priority: .userInitiated) { [station] in
                    try station.retryRoot(manifest: hash)
                }.value
                switch result {
                case "present", "installed":
                    alert(Notice(local("macOS 已信任工位的 HTTPS 根证书。", "macOS trusts the station's HTTPS root certificate.")))
                case "checking":
                    alert(Notice(local("正在检查证书，请留意 macOS 的确认窗口。", "A check is in progress. Watch for a macOS prompt.")))
                default:
                    alert(Notice(local("尚未确认 HTTPS 信任。可先在本机使用，稍后从此菜单重试。",
                                       "HTTPS trust is not confirmed. Work locally and retry from this menu later.")))
                }
            } catch { alert(error) }
        }
    }
    @objc private func changeService() {
        if let checkError { alert(checkError); return }
        if let state, state.pending { alert(Notice.recovery(for: state.pending_operation)); return }
        guard let snapshot = state, snapshot.ready, !busy else { return }
        if snapshot.running == true {
            let warn = NSAlert()
            warn.messageText = local("停止 DeckLab 工位？", "Stop the DeckLab station?")
            warn.informativeText = local("网页访问和串口采集会暂停。可从菜单栏重新启动，下次登录也会自动启动。",
                                         "Web access and serial capture will pause. Start again from the menu bar or at your next login.")
            warn.addButton(withTitle: local("取消", "Cancel"))
            warn.addButton(withTitle: local("停止工位", "Stop Station"))
            NSApp.activate()
            guard warn.runModal() == .alertSecondButtonReturn, snapshot == state else { return }
        }
        perform(.toggle)
    }

    private enum Action { case open, copy, toggle }

    private func perform(_ action: Action) {
        guard !busy, let before = state, before.ready else { return }
        let starting = before.running == false && action != .copy
        let stopping = before.running == true && action == .toggle
        revision += 1
        busy = true
        update(starting ? local("正在启动", "Starting") : stopping ? local("正在停止", "Stopping") : local("正在核对", "Checking"))
        Task {
            do {
                let after = try await Task.detached(priority: .userInitiated) { [station] in
                    if starting || stopping { return try station.change(starting ? .start : .stop, from: before) }
                    return try station.current()
                }.value
                state = after
                busy = false
                update()
                if action == .toggle { return }
                let target = action == .copy ? after.address : after.launchAddress
                guard (starting || after.manifest_sha256 == before.manifest_sha256), let url = target else {
                    throw Notice.changed
                }
                if action == .copy {
                    NSPasteboard.general.clearContents()
                    NSPasteboard.general.setString(url.absoluteString, forType: .string)
                } else if !NSWorkspace.shared.open(url) {
                    throw Notice(local("无法打开浏览器，请从菜单栏复制工位地址。", "Copy the station address and open it in your browser."))
                }
            } catch {
                busy = false
                state = nil
                update()
                refresh()
                alert(error)
            }
        }
    }

    @objc private func showStation() {
        NSWorkspace.shared.activateFileViewerSelecting([exists(station.root) ? station.root : station.menu])
    }

    @objc private func changeLogin() {
        guard !busy else { return }
        let service = SMAppService.mainApp
        do {
            switch service.status {
            case .enabled: try service.unregister()
            case .notRegistered: try service.register()
            default: SMAppService.openSystemSettingsLoginItems()
            }
            update()
        } catch { alert(error) }
    }

    private func alert(_ error: Error) {
        let panel = NSAlert()
        panel.messageText = "DeckLab"
        panel.informativeText = error.localizedDescription
        NSApp.activate()
        panel.runModal()
    }

    @objc private func quit() { NSApp.terminate(nil) }
}
