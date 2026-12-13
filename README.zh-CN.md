# DeckLab 开发板工作台

DeckLab 是运行在 Windows 和 Ubuntu 上的开发板工作台。它统一管理板卡的串口、USB、网络和电源控制通路，为团队成员、CI 和 Agent 提供同一套授权、占用、任务和执行记录。网页关闭后，串口采集和后台任务继续在工位运行。

要让 AI 使用板卡，在设备页点「AI 接入」，选择授权范围，将页面给出的 Streamable HTTP `/mcp` 地址和 Bearer 令牌填入客户端。异机客户端需要能访问这个地址。[MCP 配置与旧版迁移](docs/modules/mcp.md)

[English](README.md) · [完整文档](docs/index.md) · [下载最新版](https://github.com/qianqiu-2020/decklab/releases/latest)

## 从一块板开始

1. 在接有开发板的电脑上安装对应平台的完整包。从[最新版发布页](https://github.com/qianqiu-2020/decklab/releases/latest)顶部选择 Windows x64 或 Ubuntu amd64。Ubuntu 用 `sudo apt install ./decklab_<版本>_amd64.deb` 安装，命令中使用实际下载的文件名。
2. 接上串口线，Windows 用户先从开始菜单启动 DeckLab。在控制机打开 `http://127.0.0.1:8898/`，首次使用先设置管理员密码。设备进入列表后，点开它即可看启动输出。需要从其他电脑访问时，使用控制机提供的带访问权限的局域网链接。
3. 需要刷机时，再接 USB 刷机线。在板卡页打开「刷机与启动」，按操作选择普通刷机、URL 极速刷机或内存启动。普通刷机先预览目标盘和实际写入范围，再确认。

原生构建的 Ubuntu 命令调用 `decklab-mcp-gateway`，Windows 使用 `decklab.exe`。工位运行时无需安装 Python、Node.js 或 MCP SDK。Ubuntu 用 `decklabctl`，Windows 用安装目录中的 `decklabctl.cmd`。已有 Python 的远端电脑仍可下载并使用 `decklabctl.py`。

从 1.19.185 迁移时，保留原数据目录并升级工位安装包。只更新 Web 不会更换采集服务。端口和历史数据的处理见 [Linux 安装](docs/operations/install-linux.md) 或 [Windows 安装](docs/operations/install-windows.md)。串口、刷机 USB 和 ADB 如何识别同一板卡，见 [设备身份](docs/modules/device-identity.md)。

## 单工位的接口调用

### 网页助手、后台用例和外部 MCP

```mermaid
flowchart LR
    Browser["网页设备助手"] -->|"逐步请求模型和工具"| Web["工位 Web · 校验凭据"]
    Page["用例库"] -->|"提交图形任务"| Web
    Client["Codex 等外部客户端"] -->|"Streamable HTTP /mcp"| Web
    Web -->|"网页操作和 MCP 工具"| API["共用 API 和授权检查"]
    API -->|"已授权的板卡操作"| Station["工位硬件后端"]
    Web -->|"助手步骤与图形任务"| Runner["AI 执行服务"]
    Runner -->|"模型 HTTPS · 密钥保存在工位"| Provider["模型服务"]
    Runner -->|"本轮授权内的工具"| Station
    Runner -->|"聊天、步骤和原图"| Archive["工位归档"]
```

浏览器逐步推进交互式对话。图形任务由工位推进，关掉网页后仍执行，并保留原图和操作回执。MCP 运行在 Web 服务内。每次工具调用都受调用者的授权范围限制，与网页共用板卡、连接和占用检查。[接口详情](docs/modules/architecture.md)

### 工位硬件后端怎样采集和执行

```mermaid
flowchart TB
    API["Web API 或宿主 Agent 执行服务"] -->|"如 POST /api/task-start"| Station["工位硬件后端 · 管理连接与调派任务"]
    Station -->|"板卡身份、占用和任务记录"| DB[("registry.sqlite3")]
    Station -->|"逐端口管理"| Capture["串口采集 · 每口一个读者"]
    Station -->|"按任务选择通路"| Exec["通路执行 · 终端会话、刷机进程、板控驱动"]
    Exec -->|"串口写入、ADB、Fastboot、SSH、RDP 或 VNC"| Board["开发板"]
    Exec -->|"串口板控、Home Assistant 或 Redfish"| Controller["板卡控制器"]
    Controller -->|"电源、复位或下载模式"| Board
    Board -->|"连续串口输出"| Capture
    Capture -->|"按连接追加"| Logs[("日志归档")]
    Capture -->|"按会话送入"| Parser["共享 Go 终端解析 · 每会话独立队列"]
```

例如运行一条 ADB 命令，硬件后端核对板卡、连接、占用和请求编号，先登记任务，再通过 ADB 下发命令，用输出和退出码更新原任务。其他板卡的串口继续采集。刷机有独立执行进程，同一串口的写入仍按占用和顺序协调。共享终端解析、日志磁盘和数据库是需要实测的共同资源。[完整任务时序与进程边界](docs/modules/architecture.md) · [板卡通路](docs/development/board-links.md)

## 多工位如何调度

```mermaid
flowchart LR
    CI[CI 或 Agent] -->|申请、执行、旁观、释放| Center[可选资源中心<br/>Kubernetes 或独立部署]
    Win[Windows 工位] -->|主动登记、领取任务、上传回执| Center
    Linux[Ubuntu 工位] -->|主动登记、领取任务、上传回执| Center
    Win --> WBoards[本地开发板]
    Linux --> LBoards[本地开发板]
```

单工位可独立运行。共享实验室可通过中心按项目分配板卡。工位核对本地占用后执行任务，并保存板卡凭据和原始日志。[中心调度](docs/modules/fleet.md) · [网页与采集分离部署](docs/modules/distributed-nodes.md)

## 发行文件

Windows 和 Ubuntu 各选一个完整工位包，包含远程桌面和 AI 功能。升级时沿用原渠道。板控扩展可在「系统配置 → 插件市场」按需安装。部署中心调度服务时使用独立的资源中心包。版本化安装包、固定下载入口、摘要与验收回执供自动化发布和更新使用。


## 按任务查文档

| 要做的事情 | 文档 |
| --- | --- |
| 看启动日志、使用 SSH、查当天串口记录 | [串口与 SSH](docs/modules/serial-and-ssh.md)、[日志与归档](docs/operations/log-operations.md) |
| 选镜像、刷系统盘、更新固件或从内存启动 | [刷机工作区](docs/modules/flashing.md)、[镜像商店](docs/modules/image-store.md)、[内存启动](docs/modules/ram-boot.md) |
| 给板卡绑控制槽位，远程复位或进入下载模式 | [硬件控制](docs/modules/hardware-control.md) |
| 打开远程桌面或使用 ADB | [远程桌面](docs/modules/remote-desktop.md)、[ADB](docs/modules/adb.md) |
| 管理任务、用例和 AI 访问范围 | [后台任务](docs/modules/tasks.md)、[Agent 接入](docs/modules/agent-access.md)、[MCP](docs/modules/mcp.md) |
| 构建安装包或维护接口 | [模块架构](docs/modules/architecture.md)、[完整包构建](docs/development/complete-build.md)、[发布流程](docs/operations/release.md) |

## 模拟体验

原生安装后，在 Ubuntu 运行 `decklab-demo`，或在 Windows 安装目录运行 `.\decklab.exe demo`。打开 `http://127.0.0.1:8899/` 体验模拟板卡、日志和终端。演示使用临时数据，不占用真实串口。源码开发可运行 `python3 decklab_demo.py` 启动 Python 演示。[演示环境](docs/operations/demo.md)
