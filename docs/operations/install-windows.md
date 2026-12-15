# Windows 安装和升级

从[最新版发布页](https://github.com/qianqiu-2020/decklab/releases/latest)顶部下载并运行 Windows x64 完整安装器。网页、终端、MCP、ADB、Fastboot、刷机、远程桌面、设备助手与图形用例随包安装。`decklab.exe` 在同一台电脑上启动网页、采集器和 Agent 进程。可另行部署[资源中心](../modules/fleet.md)管理多台工位。

用日常 Windows 账户直接运行安装器。安装、启动、升级和卸载 DeckLab 默认无需管理员权限。首次安装优先选 C 盘以外剩余空间最大的可写 NTFS 本地固定盘，安装到该盘根目录下的 `decklab-installed`。选盘时会跳过映射的文件夹和已占用的目标目录。没有合适的盘时使用 `%LOCALAPPDATA%\Programs\DeckLab`。升级沿用原安装目录。若安装器旁边有旧版便携安装或保留的数据，请核对向导显示的原位置。手动选址时，请选择本机 NTFS 卷上当前账户可写的目录，确保后续能升级。

如需确认当前账户的安装位置，可在 PowerShell 中只读查询安装记录。

```powershell
Get-ItemProperty -LiteralPath 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Uninstall\{51AB737C-BCEF-4C09-98EE-47ACD6A2CBBA}_is1' |
    Select-Object InstallLocation, DisplayVersion
```

安装后从开始菜单打开 DeckLab，默认入口是 `http://127.0.0.1:8898/`。接入串口后按 COM 端口或板卡名称查找。外置板控驱动可在「系统配置 → 插件市场」安装。[设备身份](../modules/device-identity.md) · [硬件控制](../modules/hardware-control.md)

TitanX 若选中依赖容器的上位机用例，请按用例需要安装相应运行环境。[选择用例运行环境](../modules/titanx-workbench.md#按用例选择-docker-环境)

## 联网安装容器引擎

仅在用例需要容器时安装。若完成页提供 Rancher Desktop 选项，可按需勾选，也可另行运行官方安装器。系统组件可能单独要求管理员确认。启动 Rancher Desktop 后，选择 **dockerd (moby)** 容器引擎。只使用 DeckLab 时可以关闭 Rancher Desktop 的 Kubernetes。用运行 DeckLab 的 Windows 账号执行 `docker info --format '{{.OSType}}'`，返回 `linux` 后可执行需要 Linux 容器的用例。[Rancher Desktop 安装](https://docs.rancherdesktop.io/getting-started/installation/) · [容器引擎选项](https://docs.rancherdesktop.io/ui/preferences/container-engine/general/)

## Windows x64 完整离线安装

在联网电脑上下载同渠道的完整安装器和 SHA-256 摘要，核对后复制到断网工位。用日常运行 DeckLab 的 Windows 账户运行安装器，再从开始菜单打开 DeckLab。完整安装器自带网页、MCP 和图形用例执行器，基础安装无需另准备 WSL 或容器镜像。调用外部模型仍需要访问配置的模型服务。

## 局域网访问

从开始菜单或桌面打开 DeckLab。尚未设置管理员密码时，启动器会在本机打开设置页，默认是 `http://127.0.0.1:8898/setup`。如果浏览器没有打开，请在控制机上输入启动窗口显示的完整地址。即使工位保留了以前的登记和证书，这一步也会留在本机。

设置密码后，请重启 DeckLab 以启用保存的监听地址和端口。仅刷新浏览器无法启用局域网访问。没有单独配置地址时，局域网和已连接的 Tailscale 等接口也可访问。给同事或其 Agent 开通权限时，使用「协作与授权」。

升级保留网页中已设置的访问密码。若旧工位一直使用启动器自动生成的密码，升级后首次打开页面时请设置管理员密码。

若本机能打开网页而同事电脑打不开，先查两台电脑的连通性，再查 Windows 入站防火墙是否允许当前程序和端口。管理员可从安装目录用 PowerShell 读取规则：

```powershell
.\Get-decklab-LANFirewall.ps1 -Program "$PWD\decklab.exe" -Port 8898,8443
```

## 启动窗口报错退出

如果窗口已关闭，先确认没有正在运行的 DeckLab，再在安装目录打开命令提示符，运行 `Start-decklab-LAN.cmd`。等到窗口显示实际监听地址或具体错误。看到 `Waiting for DeckLab` 时，当前进程仍在启动，请勿重复打开。

| 窗口里的信息 | 处理方法 |
| --- | --- |
| `DeckLab Web listening on` | 按窗口显示的实际端口打开网页。旧配置可能设置过其他端口。 |
| `listen tcp` 和 `bind` | 检查提示的地址是否仍属于这台电脑、端口是否已被其他程序或另一个 DeckLab 使用。 |
| `unable to load station settings` | 检查数据目录中 `web-settings.json` 及其引用的文件是否可读，保留原件。 |
| `database is locked` | 等待正在操作该数据库的程序退出后再试。请勿删除数据库或日志文件。 |

卸载会保留运行数据。若仍无法启动，请提供退出码上方的具体错误，并遮住敏感信息。若本次启动更新了数据目录里的 `station-processes.json`，可一并提供 `state`、`startup_failed_role` 和 `startup_timed_out`。启动早期失败时可能没有新记录。请勿发送整个数据目录或密码配置文件。

## USB 刷机驱动

USB 刷机驱动默认不勾选。单位统一部署驱动时可直接跳过。检测到兼容驱动后，安装器会自动跳过该项。需要自行安装时，在向导里勾选或从开始菜单选择「安装 USB 刷机驱动」。Windows 可能会单独要求管理员确认，取消后可以继续使用 DeckLab，刷机前请确认驱动已就绪。如果设备管理器枚举到下载设备而刷机工作区仍找不到，检查驱动绑定和其他刷机软件是否占用该接口。

## 升级现有安装

升级前等刷机、板测和 Agent 等任务结束，备份[完整运行数据](storage-upgrades.md)，保留原渠道安装器。关闭浏览器不会停止采集。整包升级需要重启工位，采集会短暂中断。网页和 MCP 使用整包提供的程序和资源，不再加载旧版网页缓存。

从旧版连续升级时，安装器会清理已核实的旧组件和清空后的目录。旧清单未列出、新版也不用的 Python 模块会留在原处，工位不会加载它们。请保留整个 `_internal` 目录，新版仍在使用其中的文件。若安装器报告文件被修改或路径冲突，请先保留报错路径和原文件。

在支持在线升级的版本中，从 Windows 控制机本机打开 DeckLab，点网页顶部的版本号检查更新，再点「立即更新」。DeckLab 从随包配置的发布渠道下载并校验安装包。Windows 显示安装进度，完成后按原启动方式恢复 DeckLab。远程访问网页或使用较旧版本时，可以在控制机上选择「下载安装包」，从浏览器的下载列表打开。

用原 Windows 账户运行新版安装器，沿用原安装目录。升级保留该目录下的 `data\`，其中包含设备状态、设置、日志和任务。已登记的安装会沿用原位置。早期未登记的安装若在自定义目录，手动选中该目录。

已安装 TitanX 的工位使用内部版安装器在原目录升级。安装器核对组件清单和文件摘要，升级后的工位继续使用原组件。

安装器会检查正在运行的 DeckLab，在升级之后恢复可识别的本机或局域网启动方式。升级完成后打开网页确认版本、设备列表和一条历史记录。若网页没有恢复，使用开始菜单的对应入口，再查看启动窗口的错误。[文档目录](../index.md)

升级提示有设备占用或恢复保留时，可从提示旁的「任务详情」核对原任务。确认原执行已经停止后，可在原任务详情中解除它的恢复保留。原操作结果仍以原回执为准。

从远程登录会话运行安装器时，如果 DeckLab 正在另一个 Windows 登录会话中运行，安装器会在复制文件前指出占用。先在原会话关闭 DeckLab，再重新运行安装器。

## 停止、恢复和卸载

在安装目录使用原 Windows 账户运行 `.\decklab.exe station-stop`，等待工位进程全部退出后再复制数据或切换安装。若需回退，请先核对[数据库兼容性](storage-upgrades.md)，保留当前数据副本，使用同渠道的原版安装器和匹配的数据恢复。重新启动后检查网页版本、登录、板卡列表、串口新输出和历史日志。

卸载前备份 `data\` 及自定义数据目录。在 Windows「设置 → 应用 → 已安装的应用」中卸载 DeckLab。系统驱动和容器引擎可能由其他应用共用，按系统组件各自的维护流程处理。
