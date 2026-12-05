# 架构与模块

DeckLab 把浏览器上的操作交给连接开发板的控制机。浏览器发送操作请求并显示结果，硬件后端管理串口、USB、板卡身份和任务。网页关闭后，后台任务和串口采集继续在控制机运行。

## 进程和通信

[单工位接口图](../../README.zh-CN.md#单工位的接口调用)展示了请求从浏览器或 Agent 到达采集服务，以及采集服务如何调用 Go 工位核心和板卡通路。单进程模式下，同一进程也可以提供 Web 和采集服务。分进程运行时，Web 和 Agent 执行服务在 Linux 通过本机套接字访问采集服务，在 Windows 通过私有回环连接访问。Web 和采集服务部署在不同主机时，Web 用固定 HTTPS 地址、证书信任和节点令牌访问采集服务。[分离部署](distributed-nodes.md)

新构建的 Linux 和 Windows 完整包及轻装工位包默认由 Go 接管注册库，源码和兼容安装可以设置 `DECKLAB_REGISTRY_OWNER=go`。采集器先持有原工位锁，再检查和初始化原数据库。初始化连接关闭后，Go 子进程在同一工位锁下接管数据库并恢复任务。Windows 的 Go 注册库需要支持稳定文件标识的本地存储。Go 未就绪时采集器启动失败。独立升级 Web 时采集器保留原注册库连接。切回 Python 前先停止工位，再以 `DECKLAB_REGISTRY_OWNER=python` 启动并检查原任务。 [数据库升级和备份](../operations/storage-upgrades.md)

Linux 安装包用 `decklab-agent-runner.service` 保持 Agent 对话和图形用例运行。Web 核对访问凭证并转发，执行服务用原运行编号写入归档。每次板端输入、串口命令和文件准备仍由硬件后端的任务和占用接口处理。Web 重启后可以按原编号继续查询。

支持独立更新的 Windows 分离工位由主程序启动 Web、硬件后端和 Agent 三个进程。Web 通过受认证的回环 HTTPS 调用 Agent，板卡操作仍由硬件后端执行。替换 Web 组件时，原采集和 Agent 进程保留。

执行服务常驻，每轮 Hermes 对话用完即销毁容器。聊天消息、流式回复、步骤回执和聊天回放截图保存在 `DECKLAB_BASE/device-agent-chats.sqlite3`。图形用例的运行状态、结果和执行产物保存在 `DECKLAB_BASE/visual-runs/<run_id>/`。Web 按授权直接读取图形执行历史。

### 两个 MCP 入口

| 调用者 | 发给谁 | 工具在哪里执行 |
| --- | --- | --- |
| 外部 Hermes 或其他 MCP 客户端 | 工位 Web 的 Streamable HTTP `/mcp`。Web 校验凭据后，通过本机回环把请求交给 Go MCP 网关。 | Go 网关向 Web 进程内的工具桥接发送 `POST /catalog` 或 `POST /call`。桥接查询工具目录，或用调用者的凭据请求 Web API。需要操作板卡时，Web API 转发到采集服务。 |
| 内置 Hermes | 同一容器内的 Streamable HTTP `/mcp`。网页先调用 `POST /api/device-agent`，由宿主 Agent 执行服务启动本轮容器。 | 容器中的工具服务经进程管道把板卡请求交给宿主 Agent 执行服务。例如图形用例的截图请求通过私有 `POST /api/desktop/reserved-frame` 交给采集服务。宿主再将结果交回容器。设备助手和图形用例使用各自的工具范围。 |

工位对外的 MCP 服务可以独立于桌面组件运行。网页和 Go 网关并行启动。已授权的日志请求可先读取归档，首次查询 MCP 可用状态或调用 MCP 时会等待同一次网关启动。

内置 Hermes 的容器关闭了网络，容器只能访问自己回环上的服务。外部模型请求也经进程管道交给宿主 Agent 执行服务，模型密钥保存在宿主。容器内外都用 Streamable HTTP，但目前各自注册工具目录。内置目录按本轮用途提供工具，工位目录按调用者授权提供工具。

工位的工具桥接沿用了由 Python 实现的工具定义。Go 网关处理 MCP 协议后，`POST /catalog` 取工具名称和参数定义，`POST /call` 执行一次工具调用。例如一个板卡状态工具调用会由桥接带原凭据重新请求 Web API，再由 Web 转发给采集服务。这个回环桥接是 Go 网关与现有工具实现之间的适配层。Web 与采集服务、Web 与 Agent 执行服务也各有私有接口，分别支撑分开部署和后台执行；单机 Linux 以本机套接字承载，Windows 以私有回环连接承载。

### 一次板卡任务怎样执行

`station-registry-service` 是采集服务启动的 Go 子进程，与处理远程 `/mcp` 的 Go 网关是独立进程。采集服务使用子进程的标准输入和标准输出传逐行 JSON，每条请求用 `operation` 指定操作，用 `params` 传参数。Go 管理任务和占用记录，采集服务根据返回的结果安排通路执行。采集服务可以调用 Go 串口、SSH 等通路实现，也可以调用独立的刷机执行器和板控驱动。下面以带板级占用的 ADB 命令为例。

```mermaid
sequenceDiagram
    participant W as 工位 Web API
    participant C as 采集服务
    participant G as Go 工位核心
    participant B as 开发板
    W->>C: 私有 HTTP POST /api/input-claim (scope=board)
    C->>G: JSON board-lease (action=claim)
    G-->>C: 占用凭证
    C-->>W: HTTP 200 与占用凭证
    W->>C: 私有 HTTP POST /api/task-start (kind=adb-command)
    C->>G: JSON accept-board
    G-->>C: 已入库任务编号
    C-->>W: HTTP 202 与任务编号
    C->>B: 已核对身份的 USB ADB
    B-->>C: 命令输出和退出码
    C->>G: JSON board-state
    W->>C: 私有 HTTP GET /api/task
    C->>G: JSON query
    G-->>C: 原任务和回执
    C-->>W: HTTP 200 与任务结果
```

## 模块职责

| 模块 | 所属文件与职责 |
| --- | --- |
| 网页界面 | `frontend/src/` 中的 Preact 和 TypeScript 生成工位的 `static/` 资源及资源中心的 `decklab_fleet/ui/app.js`，各自通过现有 HTTP API 展示状态和提交操作 |
| Web 入口 | `decklab_core/control_server.py` 处理 HTTP、访问权限、静态资源和后端转发 |
| Agent 执行 | `device_agent.py`、`visual_suites.py` 和 `device_agent_chats.py` 运行助手和图形用例，保存运行回执、截图与回放 |
| 硬件发现 | `devices.py`、`identity.py` 和 `flash_discovery.py` 管理串口枚举、稳定板卡身份和刷机 USB |
| 板卡控制 | `board_control.py` 将可用动作绑定到目标槽位，`redfish.py` 和 `serial_relay.py` 分别处理机柜管理控制器与串口继电器的动作和回执 |
| 会话 | `terminal_backend.py`、`sessions*.py`、`adb_session.py` 和 `desktop*.py` 管理共享终端、SSH、ADB 与远程桌面 |
| 刷机 | `flash_tasks.py`、`flash_runner.py` 将镜像检查、设备探测、计划确认和写入串起来，调用固定执行器 |
| 工位核心与任务执行 | `native_registry_owner.py` 负责采集服务和 Go 子进程之间的调用。Go 管理设备、占用和任务记录，`tasks.py`、`transactions.py` 和 `board_maintenance.py` 协调任务执行、进度和恢复 |
| 工位 MCP 网关与工具桥接 | `mcp_host.py` 启动 Go 网关，`native_mcp.py` 和 `decklab_mcp.py` 提供工具目录并按调用方授权调用 Web API |
| 授权 | `agent_grants.py` 管理设备授权，`decklabctl.py` 给命令行提供受控操作 |
| 配置和存储 | `web_settings.py`、`storage.py` 和 `schema.py` 管理配置、设备记录和数据库升级 |
| 多工位调度 | `decklab_fleet/` 保存项目、资源分配和操作记录。`fleet_node.py` 从工位主动同步，`fleet_node_execution.py` 通过原采集器申请占用、执行操作和读取回执 |

工位沿用原有 SQLite 任务表。Go 根据当前记录决定是否启动或取消排队任务，采集服务在修改记录时再次核对原状态。取消尚未启动的任务会同时写下结果并释放它的活动占用。任务已启动时，取消请求交给执行器处理。恢复中的占用继续保留，重启后不会重新执行旧任务。

## 请求如何变成板卡操作

采集服务管理板卡连接并调度执行器。串口各端口有独立读取线程，写入受该设备的占用和写入锁约束。刷机、板控、终端会话等按各自通路执行，多个设备无需排在同一条串口队列。Go 终端解析程序由工位共享，同一会话顺序处理，不同会话各有队列，可以并行。共享的进程管道、日志磁盘和数据库仍会影响吞吐。解析程序退出或超时重启也会影响使用它的多个会话。可用[工位性能测试](../development/workstation-performance.md#重跑终端输出解析基准)单独测量解析开销。

以刷机为例。Web 提交镜像和目标板，后端核对 USB 连接，返回计划和实际目标介质。操作者确认后，原任务持有板卡占用并让执行器写入。串口归档、刷机命令回执和进度来自各自通道，可在同一任务中查看。链接中断时使用原任务编号回查，区分请求已接收、板端已执行和读回验证通过。[刷机工作区](flashing.md) · [后台任务](tasks.md)

以串口为例。Linux 安装包的 Go 工位进程核对已选设备的身份，再取得独占锁、设置串口参数并采集输出。Linux 写入使用独立的只写描述符，每次仍核对设备身份。Windows 的 Go 工位进程先通过 SetupAPI 发现 COM 口，再取得一个独占 COM 句柄，由采集服务复核 USB 连接后才配置。原有授权链路通过同一 COM 句柄写入。旧版运行组件或经确认不支持的 Windows 接口继续使用兼容采集器。采集服务沿用原有连接编号、屏幕和归档，收到 Go 关闭句柄的回执后才把端口交给独占工具。[终端协调](console-transactions.md)

交互式 SSH 连接由 Go 工位进程完成认证、建立板端伪终端并传输输入输出。认证通过后，采集服务复核板卡连接，再授权 Go 在这条 SSH 连接上启动 shell。采集服务管理共享会话、输入占用、终端归档和已保存的账号。SSH 后台命令和文件传输由 Go 使用已核实板卡的主机公钥认证端点。采集服务在下发前记录任务，并根据绑定板号和启动编号的板端回执确认结果。文件传输在同一条经验证的连接上执行各步骤。[串口和 SSH](serial-and-ssh.md)

单次 ADB 命令由工位按当前 USB 连接选择执行通道。Go 工位进程支持命令且板端支持 ADB shell v2 时，Go 经工位 ADB 服务执行，分别传回输出、错误和退出状态。旧组件和旧板端使用原 ADB 命令行。两条路径均在下发前保存任务状态并核对板号、连接和占用。遇到断连且缺少板端回执时，按原任务编号核对结果。[后台任务](tasks.md)

共享终端首次占用、接管和交还时，由采集服务持有会话锁，Go 按当前控制者和占用版本决定下一状态。采集服务应用结果后通知旁观端。当前控制者的普通输入和调整尺寸直接走现有写入检查。旧版网关继续由采集服务处理接管与交还。[终端协调](console-transactions.md)

## 接入现有平台

多个独立工位可以向一个可选的[资源中心](fleet.md)登记。独立中心按项目排队，
工位核对本地占用后才确认分配。任务、板卡凭据和原始日志仍由工位管理。

上层平台持有自己的台账和调度。DeckLab 用稳定板卡序列号和硬件连接核对执行对象，向集成方返回原任务状态和证据。多主机同时控制一块板时，原平台仍需协调外部占用。完整的请求标识、重连、撤销和恢复约定见[平台集成](platform-integration.md)。

## 怎样验收这次架构迁移

| 目标 | 从使用者的入口验证 |
| --- | --- |
| 工位注册与中心调度 | 从工位网页登记并选择共享板卡，从另一台机器以项目身份申请板卡、执行操作、按原编号取回结果并释放。分别记录中心部署地址、工位最后一次心跳，以及中心重启后的登记和分配情况。[中心部署与使用](fleet.md) |
| 通路组件化 | 增加一种提供已有能力的通路，核对设备信息、远程 MCP 和中心分配能发现它。再从正常入口真正调用它，验证目标连接、占用和回执。能力显示与操作执行分别验收。[板卡链路](../development/board-links.md) |
| 前端框架迁移 | 从正式网页打开迁移后的页面，验证组件负责渲染、交互和卸载。工位离线也能加载页面。逐页记录迁移范围，并对照轮询刷新前后的选区、输入焦点和活动会话。 |
| 内外双渠道发布 | 从同一个经审核的公共提交构建两套发行物，组织配置与专有资源单独提供。分别从两个渠道回读版本清单和安装包摘要，再用各渠道的上一版网页检查并升级。[构建与发布流程](../operations/release.md) |

体积、安装速度和运行性能贯穿这些目标。比较时使用功能相同的安装方式，记录安装包与依赖下载量、安装后磁盘占用、从下载到首次可操作的时间，以及典型负载下的 CPU、内存和响应时间。[工位性能验收](../development/workstation-performance.md)
