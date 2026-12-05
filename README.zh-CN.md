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

```mermaid
flowchart TB
    User[浏览器或脚本] -->|HTTP /api/...| API
    Client[外部 MCP 客户端] -->|Streamable HTTP /mcp| Entry
    subgraph Station[Windows 或 Ubuntu 工位]
        subgraph Web[Web 进程]
            Entry[工位 /mcp]
            Bridge[私有工具桥接]
            API[工位 HTTP API]
        end
        Entry -->|本机 HTTP /mcp| Gateway[Go MCP 网关进程]
        Gateway -->|本机 HTTP POST /catalog 和 /call| Bridge
        Bridge -->|转为 HTTP /api/...| API
        API -->|私有 HTTP /api/...| Collector[采集服务<br/>保持通路并执行硬件操作]
        API -->|私有 HTTP /api/device-agent| Runner[Agent 执行服务]
        subgraph Container[本轮 Hermes 容器]
            Hermes[Hermes] -->|容器回环 HTTP /mcp| Tools[本轮工具接口]
        end
        Runner -.->|启动容器| Hermes
        Tools -->|进程管道中的 JSON 消息| Runner
        Runner -->|私有 HTTP /api/...| Collector
        Collector -->|进程管道 JSON 请求：board-lease、accept-board 等| Core[Go 工位核心子进程<br/>设备、占用、任务]
        Core -->|读写 SQLite| DB[(registry.sqlite3)]
        Collector --> Logs[(串口归档)]
    end
    Collector -->|串口、USB ADB／Fastboot、SSH| Board[开发板]
    Collector -.->|可选 RDP 或 VNC| Board
    Collector -->|USB 串口、Home Assistant 或 Redfish| Control[板卡控制器]
    Control -->|上电、复位或进入下载模式| Board
```

用工位地址配置的远程 Hermes，和其他外部 MCP 客户端走同一条入口。DeckLab 内置 Hermes 只连自己容器的 `/mcp`，宿主执行服务再调采集服务的 API。两条路径都受板卡授权和占用约束。

采集服务启动并管理 Go 工位核心子进程。例如收到 `POST /api/task-start` 后，采集服务经私有管道发送 `accept-board` 请求。Go 核对板卡、占用与重复请求并写入任务记录，采集服务再调用实际通路执行。图中的私有 HTTP 表示分离运行时的接口。在单进程模式下，Web 和采集职责也可以由同一进程提供。[进程与代码模块](docs/modules/architecture.md) · [板卡通路](docs/development/board-links.md)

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
