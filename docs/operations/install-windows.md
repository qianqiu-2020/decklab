# Windows 安装和升级

DeckLab 的 Windows x64 工位安装器包含主程序、网页、MCP、ADB、Fastboot 和刷机所需的运行时。DeckLab 自动使用安装目录下的 ADB。下载并运行 [Windows 工位安装器](https://github.com/qianqiu-2020/decklab/releases/latest/download/decklab-station-windows-x64-setup.exe)，选择控制机上的安装目录。

在安装完成页启动 DeckLab，或从开始菜单选择本机访问。默认入口是 `http://127.0.0.1:8898/`。接入串口板卡后，在页内按 COM 端口或板卡名称查找。使用刷机 USB 时，需要板通过数据线进入下载模式，控制机还须能访问该 USB 接口。[设备身份](../modules/device-identity.md) · [硬件控制](../modules/hardware-control.md)

串口、ADB、SSH、刷机和 HTTP MCP 安装后即可使用。首次需要 RDP 或 VNC 时，在工位本机网页打开设备的「桌面」，按提示从同一渠道补装同版本桌面组件。离线安装和已有完整包的升级可使用 [Windows 完整安装器](https://github.com/qianqiu-2020/decklab/releases/latest/download/decklab-windows-x64-setup.exe)。

在内部轻量工位的本机网页打开「用例库 → TitanX 团队用例 → 工位接入」，按提示安装同版本的 TitanX 组件，再选择实验室和本机板卡。没有当前安装目录的写入权限时，可使用同渠道完整安装器。离线轻量工位可用 `decklab.exe update --titanx-archive <文件> --sha256 <发布摘要>` 补装。[工位设置](../modules/titanx-workbench.md)

已安装 TitanX 的内部工位用同渠道的完整安装器升级。完整安装器提供新版本的 Edge，沿用原有工位配置、板卡分配和任务记录。

Windows 原生 DeckLab 和 Edge 管理本机板卡。普通上位机用例使用 TitanX 组件提供的 `sh` 和 `case-cli.exe`。设备助手、图形用例和选用容器的上位机用例需要 Linux 容器引擎。[选择用例运行环境](../modules/titanx-workbench.md#按用例选择-docker-环境)

## 联网安装容器引擎

可在 DeckLab 安装向导的完成页勾选 Rancher Desktop，也可运行官方安装器。启动 Rancher Desktop 后，选择 **dockerd (moby)** 容器引擎。只使用 DeckLab 时可以关闭 Rancher Desktop 的 Kubernetes。用运行 DeckLab 的 Windows 账号执行 `docker info --format '{{.OSType}}'`，返回 `linux` 后即可启用设备助手。切换容器引擎后，在当前引擎重新准备或导入同版本 Hermes 镜像。[Rancher Desktop 安装](https://docs.rancherdesktop.io/getting-started/installation/) · [容器引擎选项](https://docs.rancherdesktop.io/ui/preferences/container-engine/general/)

## Windows x64 完整离线安装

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

Windows 策略禁止运行该脚本时，核对介质的 SHA-256 和厂商签名，直接运行完整安装器、WSL MSI 和容器引擎安装器。引擎就绪后，从已安装的 DeckLab 导入 Hermes。外部模型服务仍需工位可访问。[微软的 WSL 离线安装文档](https://learn.microsoft.com/en-us/windows/wsl/install#offline-install) · [Rancher Desktop 断网运行](https://docs.rancherdesktop.io/how-to-guides/running-air-gapped/) · [Hermes 导入](../modules/agent-access.md#从离线镜像启用设备助手)

## 局域网访问

开始菜单可选本机、局域网有密码、局域网无密码。桌面快捷方式默认启动有密码的局域网模式。局域网模式同时监听本机回环、Wi-Fi、以太网和已连接的 Tailscale 等接口。控制窗口保持打开，其他电脑使用能到达控制机的地址。

若本机能打开网页而同事电脑打不开，先查两台电脑的连通性，再查 Windows 入站防火墙是否允许当前程序和端口。管理员可从安装目录用 PowerShell 读取规则：

```powershell
.\Get-decklab-LANFirewall.ps1 -Program "$PWD\decklab.exe" -Port 8898,8443
```

有兼容 USB 驱动时，安装器跳过驱动安装。需要另行安装时，使用开始菜单的「安装 USB 刷机驱动」，或由管理员安装与板卡匹配的已签名驱动。如果设备管理器枚举到下载设备而刷机工作区仍找不到，检查驱动绑定和其他刷机软件是否占用该接口。

## 升级现有安装

在 Windows 控制机本机打开 DeckLab，点网页顶部的版本号检查更新，再点「立即更新」。DeckLab 从随包配置的发布渠道下载并校验安装包。Windows 显示安装进度，完成后按原启动方式恢复 DeckLab。远程访问网页或使用较旧版本时，可以在控制机上选择「下载安装包」，从浏览器的下载列表打开。

运行新版安装器并使用原安装目录。升级保留该目录下的 `data\`，其中包含设备状态、设置、日志和任务。已登记的安装会沿用原位置。早期未登记的安装若在自定义目录，手动选中该目录。

安装器会检查正在运行的 DeckLab，在升级之后恢复可识别的本机或局域网启动方式。升级前结束活动任务。升级完成后打开网页确认版本、设备列表和一条历史记录。若网页没有恢复，使用开始菜单的对应入口，再查看启动窗口的错误。[文档目录](../index.md)

升级提示有设备占用或恢复保留时，可从提示旁的「任务详情」核对原任务。确认原执行已经停止后，可在原任务详情中解除它的恢复保留。原操作结果仍以原回执为准。

从远程登录会话运行安装器时，如果 DeckLab 正在另一个 Windows 登录会话中运行，安装器会在复制文件前指出占用。先在原会话关闭 DeckLab，再重新运行安装器。

## 独立更新网页

使用 Windows 标准账户运行分离工位时，可以从该工位的原发布渠道安装匹配的 Web 组件。下载、校验与暂存期间网页继续运行。启用时只更换 Web 进程，采集进程、终端连接、板卡后台任务和日志继续。设备助手和图形用例在独立 Agent 进程继续执行，刷新网页后可以查看原运行记录。

支持独立更新 MCP 工具的工位可随 Web 服务一起切换和回滚工具目录。旧版安装包须先完成一次整站升级才能接收包含 MCP 工具的 Web 组件。

从安装包显式启动分离工位时，即使当前账户或缓存权限使独立 Web 更新不可用，采集器、Agent 和网页仍各自运行。网页使用安装包自带的资源。

工位和更新程序须在同一个标准账户下运行。系统禁用用户账户控制（UAC）时，管理员账号按常规方式启动程序，或选择计划任务的较低运行级别，进程仍可能拥有管理员权限。使用标准账户即可保持现有 UAC 策略。

现有工位若由管理员账号运行，安排一次空闲维护窗口换账户。关闭原工位后备份安装目录和完整数据，在新标准账户下运行同渠道安装器。将工位数据复制到只有工位账号和授权管理员可访问的目录。只在新工位的数据副本中排除原账户的 `lan-token.dpapi`，重新设置局域网访问凭据。轮换访问凭据会使旧网页分享链接失效。交接时核对专用 HTTPS 的绑定和证书、仍有效的板卡授权、历史记录和新串口输出。之后执行独立网页更新时，工位和板卡连接可持续运行。[设置导出范围](../reference/environment.md#web-settings-export-and-import)

已经用标准账户运行的完整版工位，可以沿用同一安装目录和数据切换到分离运行。先结束在途任务，用原 Windows 用户关闭旧工位，然后在安装目录运行 `.\decklab.exe station --bind 127.0.0.1`。采集器、Agent 和网页都通过启动检查后，DeckLab 记住分离模式，下次可照常使用开始菜单入口。若需要恢复单进程模式，可在关闭后执行 `.\decklab.exe --legacy-single-process --bind 127.0.0.1`。

在控制机本机打开网页，点顶部版本号。在发现匹配组件时选择「仅更新网页」，等待显示更新完成后刷新页面。窗口中有「回滚网页」时，可恢复上一兼容组件或安装包自带的网页。也可以在控制机执行以下命令。

```powershell
.\decklab.exe update-web --version <组件版本>
.\decklab.exe update-web --archive <组件ZIP> --sha256 <发布摘要>
.\decklab.exe update-web --status
.\decklab.exe update-web --rollback
```

在线更新要求发布渠道同时提供 ZIP 和版本兼容信息。离线安装从发布记录读取 ZIP 的 SHA-256。安装程序核对渠道、工位版本和 Windows 可执行文件摘要。组件放在当前用户的本地应用数据目录，保留上一组件。网页就绪检查失败时恢复上一组件。
