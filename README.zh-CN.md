# DeckLab 开发板工作台

**开发板接到一台电脑，团队和 AI 就能按授权一起调试。**

DeckLab 是开发板通路管理平台。串口、刷机 USB 和调试探头可以分别接在不同的 USB 口，在工作台里[归到同一台设备](docs/modules/device-identity.md#把多条通路放在同一台设备下)。默认的板卡模式跟着板号走，接口模式跟着固定工位接线走。通过「USB 拓扑 → 按设备」可以核对每条线的用途。

只接一根串口线就能看日志。按需接入 ESP32 板控、ADB、SSH、远程桌面或[扩展通路](docs/development/channel-drivers.md)后，你可以和同事在浏览器里协作，也可以让 AI 通过 MCP 选镜像、刷系统、查启动日志。

[下载 Windows、Ubuntu、Arch Linux 或 macOS 安装包](https://github.com/qianqiu-2020/decklab/releases/latest) · [macOS 安装说明（Apple 芯片）](docs/operations/install-macos.md) · [使用文档](docs/index.md) · [English](README.md)

![浏览器和 AI 都连接工位电脑。串口收发命令，USB 用于刷机或 ADB，ESP32 控制按键，网络提供 SSH 和远程桌面。](docs/assets/decklab-system.png)

## 为什么用 DeckLab

- **两个人调同一块板，不用抢串口。** 发一个授权链接，对方就能在浏览器里看实时输出。串口输入权可以交接，需要各自跑命令时可以分开用 SSH。
- **让 AI 直接查板，省掉反复复制日志。** 通过 MCP 授权后，Agent 可以查询设备、检索串口日志，或在你核对写入范围后刷机。你能在网页里核对它操作了哪块板、做了什么、结果如何。
- **调试时少跑几趟机房。** 接上支持的板控器，从网页就能复位、进下载模式。接好刷机 USB 线后，支持的板型还能先从内存试启动新镜像，再决定是否写盘。
- **串口换号，不用重新认板。** `COM5` 变成了 `COM8`，或 `/dev/ttyUSB0` 变成了 `/dev/ttyUSB2`，按原来的板名找就行。名称和历史跟着[已核实的板卡序列号](docs/modules/device-identity.md)走。
- **板子没配好网络，照样能传文件。** 有可用的串口 Shell，就能上传补丁、取回日志，或在两块板之间中转文件并校验内容。
- **关掉网页也能留日志。** 工位持续采集串口输出。出了问题，按时间和关键词找回原文，标记后交给同事接着查。

## 先接一根串口线

1. 在接板子的电脑上安装并打开 DeckLab。
   - [Windows x64](docs/operations/install-windows.md) · 运行完整安装器，从开始菜单打开 **DeckLab**。关闭浏览器后，点托盘图标就能重新打开工作台。
   - [Ubuntu amd64](docs/operations/install-linux.md) · 用 `sudo apt install ./decklab_<版本>_amd64.deb` 安装，换成实际文件名。点桌面顶栏的 **D** 图标打开工位，也可以运行 `decklab-open`。
   - [Arch Linux x86_64](docs/operations/install-linux.md#arch-linux-x86_64) · 用 `sudo pacman -U ./<文件名>.pkg.tar.zst` 安装原生完整包，运行 `decklab-open` 打开工位。
   - [Mac（Apple 芯片）](docs/operations/install-macos.md) · 需要 macOS 14 或更高版本。打开 DMG，双击「安装 DeckLab」。
2. 在这台电脑的[本机工作台](http://127.0.0.1:8898/)设置管理员密码。先给板卡断电，按[串口针脚图](docs/modules/hardware-control.md#日志串口接哪三根)接好日志线。在「先看串口日志」选新接入的端口，点 **打开串口**，再给板卡供电。待识别的板也能看日志。详见[第一次使用和排查](docs/operations/first-run.md)。
3. 核对板卡身份，起个好认的名字。点[历史日志](docs/operations/log-operations.md#boot-records)找到出错的那一行，分享给有权限的同事。

**要用 ESP32 控制板卡？** 先[选控制口](docs/modules/hardware-control.md#先认清-esp32-专用控制线)。K3 Pico-ITX 和 K1 MUSE Pi Pro 装架前，请硬件同事从两个按键各引出两根带公头的线，标明焊脚。CoM260 直接接 J14。

打开 **系统配置 → 刷机与接线 → 初始化向导**，按板型看图接线，在「识别与绑定」核对板号。没有机架可以跳过打印装架。

**只接了刷机线？** 让板卡进入下载模式，在向导或设备列表点 **仅接 USB 刷机**。按 USB 位置选设备，核对板号后就能[刷写板卡、制作启动卡或量产卡](docs/modules/flashing.md)。

**有自己的板控、继电器或仪表？** 在「系统配置 → 插件 → [自制串口驱动](docs/operations/serial-drivers.md)」里选一个示例，按设备手册修改命令。不接线也能模拟收发，调好后可导出给同事复用。

一台电脑就能用，安装包自带网页和命令行。浏览器和 AI 客户端可以在其他电脑上。实验室有多台工位时，[资源中心](docs/modules/fleet.md)可以按项目分配板卡，到期自动回收。

## 一句话让 AI 刷最新镜像

以已配对刷机 USB、接好串口的 K3 为例。先备份 SSD，确认这块板可以重启。

1. 选中板卡，打开 **AI 接入**，把范围改为 **当前设备**。刷机选 **维护者**，只查日志选 **旁观者**。选择 AI 客户端能访问的工位地址。
2. 点 **生成并复制给 AI**，把整段提示词粘贴到可信、支持远程 MCP 的客户端私人会话。让 AI 配置连接，保留其他服务，先列出板号。已经连过这台工位，可点 **复制设备任务提示**。
3. 核对板号后，发这一句。

> 把这块 K3 的 SSD 刷成镜像商店里最新的 Bianbu Minimal 正式版，只刷系统盘，写入前让我确认，刷完从串口检查启动。

确认前看清镜像文件、目标盘编号、容量和覆盖范围。找不到匹配的正式版或目标盘不明确时先停下。写入结束后，核对刷机记录和本次启动日志。

默认授权范围是 **全部设备**。提示词里的板名帮助选板，实际权限由[授权范围和角色](docs/modules/agent-access.md)决定。复制的配置含访问凭据，请勿公开。

### 跟踪耗时操作

支持 [MCP Tasks](docs/development/mcp-tasks.md) 的客户端可以在同一个 `/mcp` 入口跟踪刷机、测试计划和终端等待。客户端断开后工位继续执行。重新连接时用原授权和 `taskId` 核对结果，避免重复写入。普通客户端继续收到原工具回执。参见 [Codex 和 Claude Code 配置](docs/development/mcp-task-clients.md#客户端配置示例)。

## 继续使用

[串口与 SSH](docs/modules/serial-and-ssh.md) · [板控接线](docs/modules/hardware-control.md) · [刷机](docs/modules/flashing.md) · [内存启动](docs/modules/ram-boot.md) · [ADB](docs/modules/adb.md) · [远程桌面](docs/modules/remote-desktop.md)

[命令行](docs/modules/agent-access.md#使用命令行) · [HTTP API](docs/reference/http-api.md) · [MCP 工具](docs/modules/mcp.md) · [架构](docs/modules/architecture.md) · [贡献指南](CONTRIBUTING.md) · [许可证](LICENSE) · [第三方声明](THIRD_PARTY.md)
