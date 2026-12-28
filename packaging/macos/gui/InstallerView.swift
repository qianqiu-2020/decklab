import SwiftUI

@MainActor
final class InstallerModel: ObservableObject {
    enum Phase {
        case checking
        case ready(Installation)
        case working
        case done
        case removed
        case failed(String)
    }

    @Published var phase: Phase = .checking
    @Published var login = true
    @Published var version = ""
    @Published var isInternal = false
    @Published var hasRoot = false
    @Published var rootStatus: String?
    @Published var retryingRoot = false
    @Published var existingStation = false
}

struct InstallerView: View {
    @ObservedObject var model: InstallerModel
    let primary: () -> Void
    let cancel: () -> Void
    let retryRoot: () -> Void

    private var title: String {
        switch model.phase {
        case .ready(let c) where c.removing: return local("继续卸载 DeckLab", "Resume DeckLab Removal")
        case .ready(let c) where c.complete: return local("DeckLab 已安装", "DeckLab is installed")
        case .ready(let c) where c.menuOnly: return local("添加菜单栏管理", "Add DeckLab to the menu bar")
        case .ready(let c) where c.status.installed && !c.sameStation:
            return local("更新 DeckLab", "Update DeckLab")
        case .ready(let c) where c.status.pending: return local("继续安装", "Resume installation")
        case .ready(let c) where c.sameStation: return local("启动 DeckLab", "Start DeckLab")
        case .done: return local("DeckLab 已就绪", "DeckLab is ready")
        case .removed: return local("工位已卸载", "Station removed")
        case .failed: return local("需要检查", "Check your installation")
        default: return local("安装 DeckLab", "Install DeckLab")
        }
    }

    private var action: String? {
        switch model.phase {
        case .ready(let c):
            if c.removing { return local("继续卸载", "Resume Removal") }
            if c.complete && model.hasRoot { return local("检查证书并打开", "Check Certificate and Open") }
            if c.complete { return local("打开菜单栏应用", "Open Menu Bar App") }
            if c.menuOnly { return local("添加到菜单栏", "Add to Menu Bar") }
            if c.sameStation { return local("启动工位", "Start Station") }
            if c.status.pending { return local("继续安装", "Resume Installation") }
            if c.status.installed { return local("更新并启动", "Update and Start") }
            return local("安装并启动", "Install and Start")
        case .done: return local("打开工位", "Open Station")
        case .failed: return local("重新检查", "Check Again")
        default: return nil
        }
    }

    private func detail(_ icon: String, _ description: String, _ value: String) -> some View {
        HStack(spacing: 10) {
            Image(systemName: icon)
                .foregroundStyle(Color.accentColor)
                .frame(width: 20)
                .accessibilityHidden(true)
            Text(description).fontWeight(.medium)
            Spacer(minLength: 12)
            Text(value).foregroundStyle(.secondary).multilineTextAlignment(.trailing).textSelection(.enabled)
        }
        .padding(.vertical, 12)
        .accessibilityElement(children: .combine)
    }

    @ViewBuilder private func panel<Content: View>(@ViewBuilder content: () -> Content) -> some View {
        VStack(alignment: .leading, spacing: 0, content: content)
            .padding(.horizontal, 15)
            .background(.background.opacity(0.62), in: RoundedRectangle(cornerRadius: 12))
            .overlay(RoundedRectangle(cornerRadius: 12).stroke(.quaternary, lineWidth: 1))
    }

    @ViewBuilder private var content: some View {
        switch model.phase {
        case .ready(let c) where c.removing:
            Text(local("上次卸载已中断。继续将移除工位程序、后台工位登录项和回退副本。保留工位数据和菜单栏应用，不再向资源中心发送请求。",
                       "Removal was interrupted. Continuing removes the station, its login item and rollback copy. Your data and menu bar app stay in place. No further center request will be sent."))
                .multilineTextAlignment(.center).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
        case .removed:
            Text(local("工位数据已保留。若不再使用菜单栏应用，可以退出它并从个人应用程序文件夹移除 DeckLab.app。",
                       "Your data is preserved. If you no longer need the menu bar app, quit it and remove DeckLab.app from your Applications folder."))
                .multilineTextAlignment(.center).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
        case .ready(let choice):
            panel {
                if choice.menuOnly || choice.complete {
                    detail("checkmark.circle", local("工位服务", "Station"), local("运行中，无需重启", "Running · No restart needed"))
                } else if choice.status.installed && !choice.sameStation {
                    detail("arrow.up.circle", local("工位版本", "Version"), "\(choice.status.version ?? "") → \(model.version)")
                } else {
                    detail("desktopcomputer", local("安装范围", "Install for"), local("仅当前用户", "This user only"))
                }
                Divider()
                detail("folder", local("安装位置", "Location"),
                       local("个人文件夹 › 应用程序", "Home › Applications"))
            }
            if choice.existingMenu == nil {
                Toggle(local("登录 Mac 时显示菜单栏图标", "Show the menu bar icon at login"), isOn: $model.login)
                    .toggleStyle(.checkbox).frame(maxWidth: .infinity, alignment: .leading).padding(.top, 5)
            }
            if model.hasRoot {
                Text(local("将检查组织的 HTTPS 根证书。缺少时，macOS 可能请你确认将它加入当前用户的登录钥匙串。", "DeckLab checks your organization’s HTTPS root certificate. If missing, macOS may ask to trust it in your login keychain."))
                    .font(.callout).frame(maxWidth: .infinity, alignment: .leading)
                    .fixedSize(horizontal: false, vertical: true)
            }
            Text(choice.sameStation
                 ? local("从菜单栏打开、启动或停止工位。退出菜单栏应用不会停止采集。",
                         "Open, start or stop the station from the menu bar. Quitting the menu app keeps capture running.")
                 : local("工位在登录时自动启动。沿用默认数据目录中的配置和记录。使用自定义目录时，请保留原启动方式。",
                         "The station starts at login and keeps data in the default folder. For a custom data folder, keep using your original launcher."))
                .foregroundStyle(.secondary).font(.callout).frame(maxWidth: .infinity, alignment: .leading)
                .fixedSize(horizontal: false, vertical: true)
        case .checking:
            ProgressView(local("正在检查安装包和本机工位…", "Checking the package and this Mac…"))
        case .working:
            ProgressView(local("正在处理，请勿推出磁盘映像…", "Working. Keep the disk image mounted…"))
            if model.hasRoot {
                Text(local("如有证书提示，请在 macOS 系统窗口中确认。", "If prompted, confirm the certificate in the macOS dialog."))
                    .foregroundStyle(.secondary)
            }
        case .failed(let error):
            Image(systemName: "exclamationmark.triangle").font(.system(size: 28)).foregroundStyle(.orange)
            Text(error).multilineTextAlignment(.center).textSelection(.enabled).fixedSize(horizontal: false, vertical: true)
        case .done:
            panel {
                detail("checkmark.circle.fill", local("后台工位", "Station"), local("运行中", "Running"))
                Divider()
                detail("menubar.rectangle", local("菜单栏", "Menu bar"), local("点击 D 图标管理工位", "Click the D icon to manage DeckLab"))
                if model.hasRoot {
                    Divider()
                    switch model.rootStatus {
                    case "installed", "present":
                        detail("checkmark.seal", local("HTTPS 根证书", "HTTPS root"),
                               local("已信任", "Trusted"))
                    case "checking":
                        detail("clock", local("HTTPS 根证书", "HTTPS root"), local("正在检查", "Checking"))
                    case "untrusted":
                        detail("exclamationmark.triangle", local("HTTPS 根证书", "HTTPS root"),
                               local("已存入，尚未信任", "Saved, not trusted"))
                    default:
                        detail("exclamationmark.triangle", local("HTTPS 根证书", "HTTPS root"), local("未确认", "Not confirmed"))
                    }
                }
            }
            Text(finishMessage)
                .multilineTextAlignment(.center).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
        }
    }

    private var finishMessage: String {
        if model.hasRoot {
            switch model.rootStatus {
            case "checking":
                return local("请留意 macOS 的证书确认提示。", "Watch for a certificate prompt from macOS.")
            case "installed", "present":
                break
            default:
                return local("可先在本机使用。点「重试证书」并在 macOS 窗口确认，也可稍后从 DeckLab 菜单栏重试。",
                             "You can work locally. Choose Retry Certificate and confirm in macOS, or retry later from the DeckLab menu bar.")
            }
        }
        if model.existingStation {
            return local("继续使用原来的工作台标签页即可。若已关闭，可点「打开工位」。",
                         "Keep using your existing workbench tab. If you closed it, choose Open Station.")
        }
        return local("点「打开工位」或「完成」关闭安装器，再推出磁盘映像。首次设置在浏览器中完成。",
                     "Choose Open Station or Done to close the installer, then eject the disk image. Finish setup in your browser.")
    }

    var body: some View {
        VStack(spacing: 0) {
            VStack(spacing: 6) {
                Image(nsImage: NSApp.applicationIconImage)
                    .resizable().aspectRatio(contentMode: .fit).frame(width: 76, height: 76).accessibilityHidden(true)
                Text(title).font(.system(size: 23, weight: .semibold))
                Text([model.isInternal ? local("内网版", "Internal") : local("社区版", "Community"),
                      model.version, "Apple silicon"].joined(separator: "  ·  "))
                    .font(.callout).foregroundStyle(.secondary).opacity(model.version.isEmpty ? 0 : 1)
            }.padding(.top, 32)
            VStack(spacing: 12) { content }
                .frame(maxWidth: .infinity, minHeight: 194)
                .padding(.horizontal, 36).padding(.vertical, 8)
            Divider()
            HStack(spacing: 8) {
                if case .done = model.phase, model.hasRoot,
                   !["installed", "present", "checking"].contains(model.rootStatus ?? "") {
                    Button(local("重试证书", "Retry Certificate"), action: retryRoot)
                }
                Spacer()
                if model.retryingRoot {
                    ProgressView().controlSize(.small)
                } else if case .working = model.phase {
                    ProgressView().controlSize(.small)
                } else if case .done = model.phase, model.existingStation {
                    Button(local("打开工位", "Open Station"), action: primary)
                    Button(dismissTitle, action: cancel).buttonStyle(.borderedProminent)
                        .keyboardShortcut(.defaultAction).onExitCommand(perform: cancel)
                } else {
                    Button(dismissTitle, action: cancel).keyboardShortcut(.cancelAction)
                    if let action {
                        Button(action, action: primary).buttonStyle(.borderedProminent).keyboardShortcut(.defaultAction)
                    }
                }
            }.controlSize(.large).padding(.horizontal, 24).frame(height: 66)
        }
        .frame(width: 502)
        .background(Color(nsColor: .windowBackgroundColor))
        .ignoresSafeArea()
    }

    private var dismissTitle: String {
        switch model.phase {
        case .done, .removed: return local("完成", "Done")
        case .failed: return local("关闭", "Close")
        default: return local("取消", "Cancel")
        }
    }
}
