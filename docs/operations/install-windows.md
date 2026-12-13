# Windows 安装和升级

从[最新版发布页](https://github.com/qianqiu-2020/decklab/releases/latest)顶部下载并运行 Windows x64 完整安装器。网页、终端、MCP、ADB、Fastboot、刷机、远程桌面、设备助手与图形用例随包安装。

用日常 Windows 账户直接运行安装器。安装、启动、升级和卸载 DeckLab 默认无需管理员权限。首次安装优先选 C 盘以外剩余空间最大的可写 NTFS 本地固定盘，安装到该盘根目录下的 `decklab-installed`。选盘时会跳过映射的文件夹和已占用的目标目录。没有合适的盘时使用 `%LOCALAPPDATA%\Programs\DeckLab`。升级沿用原安装目录。若安装器旁边有旧版便携安装或保留的数据，请核对向导显示的原位置。手动选址时，请选择本机 NTFS 卷上当前账户可写的目录，确保后续能升级。

如需确认当前账户的安装位置，可在 PowerShell 中只读查询安装记录。

```powershell
Get-ItemProperty -LiteralPath 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Uninstall\{51AB737C-BCEF-4C09-98EE-47ACD6A2CBBA}_is1' |
    Select-Object InstallLocation, DisplayVersion
```

安装后从开始菜单打开 DeckLab，默认入口是 `http://127.0.0.1:8898/`。接入串口后按 COM 端口或板卡名称查找。外置板控驱动可在「系统配置 → 插件市场」安装。[设备身份](../modules/device-identity.md) · [硬件控制](../modules/hardware-control.md)

TitanX 若选中依赖容器的上位机用例，请按用例需要安装相应运行环境。[选择用例运行环境](../modules/titanx-workbench.md#按用例选择-docker-环境)

## 联网安装容器引擎

可在 DeckLab 安装向导的完成页勾选 Rancher Desktop，也可运行官方安装器。启动 Rancher Desktop 后，选择 **dockerd (moby)** 容器引擎。只使用 DeckLab 时可以关闭 Rancher Desktop 的 Kubernetes。用运行 DeckLab 的 Windows 账号执行 `docker info --format '{{.OSType}}'`，返回 `linux` 后可执行需要 Linux 容器的用例。[Rancher Desktop 安装](https://docs.rancherdesktop.io/getting-started/installation/) · [容器引擎选项](https://docs.rancherdesktop.io/ui/preferences/container-engine/general/)

## Windows x64 完整离线安装

在联网电脑上下载同渠道的完整安装器和 SHA-256 摘要，核对后复制到断网工位。用日常运行 DeckLab 的 Windows 账户运行安装器，再从开始菜单打开 DeckLab。完整安装器自带网页、MCP 和图形用例执行器，基础安装无需另准备 WSL 或容器镜像。调用外部模型仍需要访问配置的模型服务。

#### 历史 Hermes 离线介质

在联网准备机上取同版本、同渠道的完整安装器、安装校验回执、Hermes 镜像和离线清单，再加入清单指定的 WSL 与容器引擎安装器。Rancher Desktop 介质使用 `rancher-desktop-x64.msi`。1.19.149 发布的介质使用 `docker-desktop-x64.exe`。将[生成的介质](../development/complete-build.md#windows-x64-离线安装介质)复制到断网工位。核对来自发布渠道的脚本和清单摘要。第三方安装器由原厂或获准的组织渠道提供。

用日常运行 DeckLab 的 Windows 账户登录桌面，在 PowerShell 中打开介质目录，将下面的版本号换成介质版本。校验会核对各文件的 SHA-256，并调用 Windows 验证 WSL 和所选容器引擎安装器的厂商签名。Windows 缺少可信证书链时，请使用组织认可的证书配置。

```powershell
$Version = '<介质版本>'
$Installer = ".\decklab-$Version-windows-amd64-offline.ps1"
& $Installer
& $Installer -Action InstallDeckLab
```

需要设备助手或图形用例时，先按微软文档启用 Windows 的「虚拟机平台」和「适用于 Linux 的 Windows 子系统」，并按提示重启。回到同一账户的桌面后安装 WSL 和清单指定的容器引擎。Windows 可能请求管理员权限。下例使用 Rancher Desktop，Docker Desktop 介质用 `-Action InstallDocker`。

```powershell
& $Installer -Action InstallWsl
& $Installer -Action InstallRancherDesktop
```

启动 Rancher Desktop，选择 **dockerd (moby)** 并关闭 Kubernetes，或在同一账户运行 `rdctl start --container-engine.name=moby --kubernetes.enabled=false`。Docker Desktop 介质启动 Docker Desktop 的 Linux 容器模式。等本机引擎就绪后，以同一账户导入 Hermes，路径换成安装向导所选目录。若脚本报告 `decklab.exe` 摘要不符，请先运行这套介质的 `InstallDeckLab`。

```powershell
& $Installer -Action LoadHermes -DeckLabPath 'D:\DeckLab\decklab.exe'
```

Windows 策略禁止运行该脚本时，核对介质的 SHA-256 和厂商签名，直接运行完整安装器、WSL MSI 和容器引擎安装器。引擎就绪后，从已安装的 DeckLab 导入 Hermes。外部模型服务仍需工位可访问。[微软的 WSL 离线安装文档](https://learn.microsoft.com/en-us/windows/wsl/install#offline-install) · [Rancher Desktop 断网运行](https://docs.rancherdesktop.io/how-to-guides/running-air-gapped/) · [历史离线镜像构建](../development/complete-build.md#独立-hermes-离线镜像)

## 局域网访问

从开始菜单或桌面打开 DeckLab。默认监听本机、局域网和已连接的 Tailscale 等接口。首次启动时，在控制机打开 `http://127.0.0.1:8898/`，按照提示设置管理员密码。后续从任一工位地址使用同一个密码登录。给同事或其 Agent 开通权限时，使用「协作与授权」。

升级保留网页中已设置的访问密码。若旧工位一直使用启动器自动生成的密码，升级后首次打开页面时请设置管理员密码。

若本机能打开网页而同事电脑打不开，先查两台电脑的连通性，再查 Windows 入站防火墙是否允许当前程序和端口。管理员可从安装目录用 PowerShell 读取规则：

```powershell
.\Get-decklab-LANFirewall.ps1 -Program "$PWD\decklab.exe" -Port 8898,8443
```

USB 刷机驱动默认不勾选。单位统一部署驱动时可直接跳过。检测到兼容驱动后，安装器会自动跳过该项。需要自行安装时，在向导里勾选或从开始菜单选择「安装 USB 刷机驱动」。Windows 可能会单独要求管理员确认，取消后可以继续使用 DeckLab，刷机前请确认驱动已就绪。如果设备管理器枚举到下载设备而刷机工作区仍找不到，检查驱动绑定和其他刷机软件是否占用该接口。

## 升级现有安装

在 Windows 控制机本机打开 DeckLab，点网页顶部的版本号检查更新，再点「立即更新」。DeckLab 从随包配置的发布渠道下载并校验安装包。Windows 显示安装进度，完成后按原启动方式恢复 DeckLab。远程访问网页或使用较旧版本时，可以在控制机上选择「下载安装包」，从浏览器的下载列表打开。

运行新版安装器并使用原安装目录。升级保留该目录下的 `data\`，其中包含设备状态、设置、日志和任务。已登记的安装会沿用原位置。早期未登记的安装若在自定义目录，手动选中该目录。

已安装 TitanX 的工位使用内部版安装器在原目录升级。安装器核对组件清单和文件摘要，升级后的工位继续使用原组件。

安装器会检查正在运行的 DeckLab，在升级之后恢复可识别的本机或局域网启动方式。升级前结束活动任务。升级完成后打开网页确认版本、设备列表和一条历史记录。若网页没有恢复，使用开始菜单的对应入口，再查看启动窗口的错误。[文档目录](../index.md)

升级提示有设备占用或恢复保留时，可从提示旁的「任务详情」核对原任务。确认原执行已经停止后，可在原任务详情中解除它的恢复保留。原操作结果仍以原回执为准。

从远程登录会话运行安装器时，如果 DeckLab 正在另一个 Windows 登录会话中运行，安装器会在复制文件前指出占用。先在原会话关闭 DeckLab，再重新运行安装器。

## 独立更新网页

完整版默认将网页、采集器和 Agent 分进程运行。已有工位整包升级后，下次启动也使用分进程模式，并沿用原数据和端口。明确选择过单进程模式的工位会保留该设置。开始菜单和桌面快捷方式沿用原来的启动方式。

使用 Windows 标准账户运行分离工位时，可以从该工位的原发布渠道安装匹配的 Web 组件。下载、校验与暂存期间网页继续运行。启用时只更换 Web 进程，采集进程、终端连接、板卡后台任务和日志继续。设备助手和图形用例在独立 Agent 进程继续执行，刷新网页后可以查看原运行记录。

支持独立更新 MCP 工具的工位可随 Web 服务一起切换和回滚工具目录。旧版安装包须先完成一次整站升级才能接收包含 MCP 工具的 Web 组件。

从安装包显式启动分离工位时，即使当前账户或缓存权限使独立 Web 更新不可用，采集器、Agent 和网页仍各自运行。网页使用安装包自带的资源。

工位和更新程序须在同一个标准账户下运行。系统禁用用户账户控制（UAC）时，管理员账号按常规方式启动程序，或选择计划任务的较低运行级别，进程仍可能拥有管理员权限。使用标准账户即可保持现有 UAC 策略。

现有工位若由管理员账号运行，安排一次空闲维护窗口换账户。关闭原工位后备份安装目录和完整数据，在新标准账户下运行同渠道安装器。将工位数据复制到只有工位账号和授权管理员可访问的目录。网页登录使用工位保存的管理员密码。轮换访问密码会使原管理员登录会话和旧匿名分享链接失效。交接时核对专用 HTTPS 的绑定和证书、仍有效的板卡授权、历史记录和新串口输出。之后执行独立网页更新时，工位和板卡连接可持续运行。[设置导出范围](../reference/environment.md#web-settings-export-and-import)

已经用标准账户运行的完整版工位，可以沿用同一安装目录和数据切换到分离运行。先结束在途任务，用原 Windows 用户关闭旧工位，然后在安装目录运行 `.\decklab.exe station --bind 127.0.0.1`。采集器、Agent 和网页都通过启动检查后，DeckLab 记住分离模式，下次可照常使用开始菜单入口。若需要恢复单进程模式，可在关闭后执行 `.\decklab.exe --legacy-single-process --bind 127.0.0.1`。

在控制机本机打开网页，点顶部版本号。在发现匹配组件时选择「仅更新网页」，等待显示更新完成后刷新页面。窗口中有「回滚网页」时，可恢复上一兼容组件或安装包自带的网页。也可以在控制机执行以下命令。

```powershell
.\decklab.exe update-web --version <组件版本>
.\decklab.exe update-web --archive <组件ZIP> --sha256 <发布摘要>
.\decklab.exe update-web --status
.\decklab.exe update-web --rollback
```

在线更新要求发布渠道同时提供 ZIP 和版本兼容信息。离线安装从发布记录读取 ZIP 的 SHA-256。安装程序核对渠道、工位版本和 Windows 可执行文件摘要。组件放在当前用户的本地应用数据目录，保留上一组件。网页就绪检查失败时恢复上一组件。
