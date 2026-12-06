# DeckLab 开发板工作台

DeckLab 是运行在 Windows 和 Ubuntu 上的开发板工作台。它统一管理板卡的串口、USB、网络和电源控制通路，为团队成员、CI 和 Agent 提供同一套授权、占用、任务和执行记录。网页关闭后，串口采集和后台任务继续在工位运行。

要让 AI 使用板卡，在设备页点「AI 接入」，选择授权范围，将页面给出的 Streamable HTTP `/mcp` 地址和 Bearer 令牌填入客户端。异机客户端需要能访问这个地址。[MCP 配置与旧版迁移](docs/modules/mcp.md)

[English](README.md) · [完整文档](docs/index.md) · [下载最新版](https://github.com/qianqiu-2020/decklab/releases/latest)

## 从一块板开始

1. 在接有开发板的电脑上安装一个包。[发布页](https://github.com/qianqiu-2020/decklab/releases/latest)提供 `decklab-station` 时，新工位优先选轻装包。也可直接下载 [Windows x64 完整安装器](https://github.com/qianqiu-2020/decklab/releases/latest/download/decklab-windows-x64-setup.exe)或 [Ubuntu amd64 完整包](https://github.com/qianqiu-2020/decklab/releases/latest/download/decklab_latest_amd64.deb)。Ubuntu 完整包用 `sudo apt install ./decklab_latest_amd64.deb` 安装，轻装包用 `sudo apt install ./decklab-station_latest_amd64.deb` 安装。
2. 接上串口线，在控制机打开 `http://127.0.0.1:8898/`。设备进入列表后，点开它即可看启动输出。需要从其他电脑访问时，使用控制机提供的带访问权限的局域网链接。
3. 需要刷机时，再接 USB 刷机线。在板卡页打开「刷机与启动」，按操作选择普通刷机、URL 极速刷机或内存启动。普通刷机先预览目标盘和实际写入范围，再确认。

安装升级、端口和历史数据的处理见 [Linux 安装](docs/operations/install-linux.md) 或 [Windows 安装](docs/operations/install-windows.md)。串口、刷机 USB 和 ADB 如何识别同一板卡，见 [设备身份](docs/modules/device-identity.md)。

## 单工位的接口调用

### 浏览器、外部 MCP 和内置 Hermes

```mermaid
flowchart TB
    Browser["浏览器或脚本"] -->|"HTTP /api/..."| Web["工位 Web · 校验凭据"]
    Remote["外部 Hermes 或其他 MCP 客户端"] -->|"Streamable HTTP /mcp"| Web
    Web -->|"转发 /mcp · 宿主回环"| Gateway["Go MCP 网关"]
    Gateway -->|"工具目录、工具调用 · 进程管道"| Adapter["Web 进程内的工具适配器"]
    Adapter -->|"其余操作使用原凭据"| Web
    Adapter -->|"设备目录、能力查询"| Station
    Web -->|"设备相关 API"| Station["工位硬件后端"]
    Web -->|"启动助手或图形用例"| Runner["宿主 Agent 执行服务"]
    subgraph Container["本轮 Hermes 容器"]
        Hermes["内置 Hermes"] -->|"Streamable HTTP /mcp · 容器回环"| Tools["MCP 入口 · 本轮工具"]
    end
    Runner -.->|"启动容器"| Hermes
    Tools -->|"工具请求 · 容器进程管道"| Runner
    Runner -->|"本轮授权内的设备 API"| Station
```

对外只有一个工位 `/mcp` 地址。内置 Hermes 的容器关闭网络，只能使用自己回环上的 `/mcp`。宿主 Agent 执行服务按轮次提供工具目录，转发板卡操作并保存回执。两条调用路径都用 Streamable HTTP，分别处理工具调用，最终进入同一个工位硬件后端。图中 Go 网关使用当前源码的进程管道，旧网关的兼容方式见[内部接口说明](docs/modules/architecture.md#这些内部接口分别做什么)。

### 工位硬件后端怎样采集和执行

```mermaid
flowchart TB
    API["Web API 或宿主 Agent 执行服务"] -->|"如 POST /api/task-start"| Station["工位硬件后端 · 管理连接与调派任务"]
    Station -->|"进程管道 · 占用与任务状态"| Core["Go 工位核心 · station-registry-service"]
    Core -->|"读写设备、占用、任务"| DB[("registry.sqlite3")]
    Station -->|"逐端口管理"| Capture["串口采集 · 每口一个读者"]
    Station -->|"按任务选择通路"| Exec["通路执行 · 终端会话、刷机进程、板控驱动"]
    Exec -->|"串口写入、ADB、Fastboot、SSH、RDP 或 VNC"| Board["开发板"]
    Exec -->|"串口板控、Home Assistant 或 Redfish"| Controller["板卡控制器"]
    Controller -->|"电源、复位或下载模式"| Board
    Board -->|"连续串口输出"| Capture
    Capture -->|"按连接追加"| Logs[("日志归档")]
    Capture -->|"按会话送入"| Parser["共享 Go 终端解析 · 每会话独立队列"]
```

例如运行一条 ADB 命令，硬件后端通过 `accept-board` 让 Go 工位核心检查板卡、占用和重复请求，并登记任务。硬件后端再经 ADB 下发命令，用输出和退出码更新原任务。其他板卡的串口继续采集。刷机有独立执行进程，同一串口的写入仍按占用和顺序协调。共享终端解析、日志磁盘和数据库是需要实测的共同资源。[完整任务时序与进程边界](docs/modules/architecture.md) · [板卡通路](docs/development/board-links.md)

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

## 发布附件依赖树

```text
安装 Windows 或 Ubuntu 工位
├── 轻装工位包            网页、串口、ADB、SSH、刷机和 HTTP MCP
│   └── 可选桌面组件      RDP 和 VNC，使用同版本同渠道组件
└── 完整安装包            工位和桌面随包安装

按需安装或独立部署
├── 板控驱动              按工位系统选择 ESPHome 或 Modbus
├── AI 功能               按需安装 Docker 和 Hermes
├── 资源调度              独立中心包
└── 单独更新网页          Web ZIP 和兼容清单 JSON

Ubuntu 22.04 离线介质
└── 安装脚本和清单
    ├── 同渠道的工位包、桌面包
    ├── APT 归档，包含系统依赖和 Docker Engine
    └── Hermes 镜像归档，供本地导入
```

固定下载名对应同版安装包，摘要和安装回执用于发布核验。[Windows 完整离线介质](docs/operations/install-windows.md#windows-x64-完整离线安装)另需原厂提供的 WSL 和 Docker Desktop 安装文件。GitHub 发布社区版，组织可从同一公共源码构建内部版，私有配置在打包时注入，使用独立更新渠道。[构建与发布流程](docs/operations/release.md)

### 按文件名选包

`版本` 代表发布号，例如 `1.19.135`。两列里的 `x64` 和 `amd64` 都表示 64 位 x86。新工位从前两行选一个安装包。

| 用途 | Windows x64 | Ubuntu amd64 |
| --- | --- | --- |
| 轻装工位 | `decklab-版本-station-windows-x64-setup.exe` | `decklab-station_版本_amd64.deb` |
| 完整工位，含远程桌面 | `decklab-版本-windows-x64-setup.exe` | `decklab_版本_amd64.deb` |
| 给轻装工位补装远程桌面 | `decklab-版本-desktop-windows-amd64.zip` | `decklab-desktop_版本_amd64.deb` |
| 单独更新工位网页 | `decklab-版本-web-windows-amd64.zip` | `decklab-web-assets_版本_amd64.zip` |

`desktop` 是连接开发板远程桌面的工位端组件。它处理 RDP、VNC 的连接、画面、键盘和鼠标。轻装工位已经能打开 DeckLab 网页、终端、刷机和 MCP。`web` 更新附件提供 DeckLab 自己的界面和相应的 Web 服务，可包含 HTML、脚本、样式和 Web 服务代码。使用网页更新附件时还需要同名的兼容清单 `.json`。[远程桌面与协议](docs/modules/remote-desktop.md)

Modbus 是常见的工业设备通信协议。DeckLab 的 `modbus-driver` 通过串口向支持 Modbus RTU 的继电器发指令，用于复位板卡。`esphome-board-driver` 用于相应的 ESPHome 串口控制板。需要哪个取决于实物控制器，控制机系统决定选 `linux-amd64.tar.gz` 还是 `windows-amd64.zip`。[板控驱动安装](docs/modules/hardware-control.md)

## 按任务查文档

| 要做的事情 | 文档 |
| --- | --- |
| 看启动日志、使用 SSH、查当天串口记录 | [串口与 SSH](docs/modules/serial-and-ssh.md)、[日志与归档](docs/operations/log-operations.md) |
| 选镜像、刷系统盘、更新固件或从内存启动 | [刷机工作区](docs/modules/flashing.md)、[镜像商店](docs/modules/image-store.md)、[内存启动](docs/modules/ram-boot.md) |
| 给板卡绑控制槽位，远程复位或进入下载模式 | [硬件控制](docs/modules/hardware-control.md) |
| 打开远程桌面或使用 ADB | [远程桌面](docs/modules/remote-desktop.md)、[ADB](docs/modules/adb.md) |
| 管理任务、用例和 AI 访问范围 | [后台任务](docs/modules/tasks.md)、[Agent 接入](docs/modules/agent-access.md)、[MCP](docs/modules/mcp.md) |
| 构建安装包或维护接口 | [模块架构](docs/modules/architecture.md)、[完整包构建](docs/development/complete-build.md)、[发布流程](docs/operations/release.md) |

没有开发板时可以运行 `python3 decklab_demo.py`，再打开 `http://127.0.0.1:8899/` 体验设备列表、日志和终端。[演示环境](docs/operations/demo.md)
