# DeckLab 开发板工作台

**昨晚板子启动失败，今天串口又换了号。按板名找到它，出错那次的日志还在。**

DeckLab 是给 OS 和 BSP 开发者用的工作台。板子接到 Windows、Ubuntu 电脑或搭载 Apple 芯片的 Mac 上，就能在浏览器里看串口、连 SSH、对比启动日志、远程刷机，也能授权同事和 AI 一起排障。

[下载 Windows、Ubuntu 或 macOS 安装包](https://github.com/qianqiu-2020/decklab/releases/latest) · [macOS 安装说明（Apple 芯片）](docs/operations/install-macos.md) · [使用文档](docs/index.md) · [English](README.md)

## 为什么用 DeckLab

- **串口换号，不用重新认板。** `COM5` 变成了 `COM8`，或 `/dev/ttyUSB0` 变成了 `/dev/ttyUSB2`，按原来的板名找就行。名称和历史跟着[已核实的板卡序列号](docs/modules/device-identity.md)走。
- **昨晚的启动失败，今天还能查。** 只要工位在采集，关掉浏览器也会留下串口日志。SSH 连不上时，按启动次数回看从 U-Boot 到内核的输出，和升级前或另一块正常的板逐行对比。
- **两个人调同一块板，不用抢串口。** 发一个授权链接，对方就能在浏览器里看实时输出。串口输入权可以交接，需要各自跑命令时可以分开用 SSH。
- **板子没配好网络，照样能传文件。** 有可用的串口 Shell，就能上传补丁、取回日志，或在两块板之间中转文件并校验内容。
- **调试时少跑几趟机房。** 接上支持的板控器，从网页就能复位、进下载模式。接好刷机 USB 线后，支持的板型还能先从内存试启动新镜像，再决定是否写盘。
- **让 AI 直接查板，省掉反复复制日志。** 通过 MCP 授权后，Agent 可以查询设备、检索启动记录、跟踪任务。你能在网页里核对它操作了哪块板、做了什么、结果如何。

## 先接一根串口线

1. 在接板子的电脑上安装并打开 DeckLab。
   - [Windows x64](docs/operations/install-windows.md) · 运行完整安装器，从开始菜单打开 **DeckLab**。关闭浏览器后，点托盘图标就能重新打开工作台。
   - [Ubuntu amd64](docs/operations/install-linux.md) · 用 `sudo apt install ./decklab_<版本>_amd64.deb` 安装，换成实际文件名。点桌面顶栏的 **D** 图标打开工位，也可以运行 `decklab-open`。
   - [Arch Linux x86_64](docs/operations/install-linux.md#arch-linux-x86_64) · 用 `sudo pacman -U ./<文件名>.pkg.tar.zst` 安装原生完整包，运行 `decklab-open` 打开工位。
   - [Mac（Apple 芯片）](docs/operations/install-macos.md) · 需要 macOS 14 或更高版本。打开 DMG，双击「安装 DeckLab」。
2. 在这台电脑的[本机工作台](http://127.0.0.1:8898/)设置管理员密码。接好 UART 日志串口并给板卡供电，在「先看串口日志」点 **打开串口**。待识别的板也能看日志。详见[第一次使用和排查](docs/operations/first-run.md)。
3. 核对板卡身份，起个好认的名字。下次重启后，点[历史日志](docs/operations/log-operations.md#boot-records)回看输出，或点 **启动对比** 比较两次启动。

**只接了刷机线？** 让板卡进入下载模式，在向导或设备列表点 **仅接 USB 刷机**。按 USB 位置选设备，核对板号后就能[刷写板卡、制作启动卡或量产卡](docs/modules/flashing.md)。

**有自己的板控、继电器或仪表？** 在「系统配置 → 插件 → [自制串口驱动](docs/operations/serial-drivers.md)」里选一个示例，按设备手册修改命令。不接线也能模拟收发，调好后可导出给同事复用。

一台电脑就能用，安装包自带网页和命令行。浏览器和 AI 客户端可以在其他电脑上。实验室有多台工位时，[资源中心](docs/modules/fleet.md)可以按项目分配板卡，到期自动回收。

## 让 Agent 帮你查一次启动故障

在设备页打开 **AI 接入**。只想让 AI 看这块板的日志，可以把授权范围改为 **当前设备**，设备操作权限选 **旁观者**。点 **生成并复制给 AI**，将页面预览的内容粘贴到可信的 MCP 客户端，再发一句话。

> 只查看这块板最近两次启动。找出第一处可能影响启动的差异，贴出前后几行原始日志，并说明下一步该查什么。不要重启，也不要写入板子。

默认授权范围是 **全部设备**。提示词里的板名帮 AI 选目标，真正的访问限制由[授权范围和角色](docs/modules/agent-access.md)决定。复制的配置含访问凭据，请勿公开。

### 跟踪耗时操作

支持 [MCP Tasks](docs/development/mcp-tasks.md) 的客户端可以在同一个 `/mcp` 入口跟踪刷机、测试计划和终端等待。客户端断开后工位继续执行。重新连接时用原授权和 `taskId` 核对结果，避免重复写入。普通客户端继续收到原工具回执。参见 [Codex 和 Claude Code 配置](docs/development/mcp-task-clients.md#客户端配置示例)。

## 继续使用

[串口与 SSH](docs/modules/serial-and-ssh.md) · [板控接线](docs/modules/hardware-control.md) · [刷机](docs/modules/flashing.md) · [内存启动](docs/modules/ram-boot.md) · [ADB](docs/modules/adb.md) · [远程桌面](docs/modules/remote-desktop.md)

[命令行](docs/modules/agent-access.md#使用命令行) · [HTTP API](docs/reference/http-api.md) · [MCP 工具](docs/modules/mcp.md) · [架构](docs/modules/architecture.md) · [贡献指南](CONTRIBUTING.md) · [许可证](LICENSE) · [第三方声明](THIRD_PARTY.md)
