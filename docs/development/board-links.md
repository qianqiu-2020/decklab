# 开发板通路与逻辑设备

本文记录板卡通路的设计、历史测量和迁移次序。原生工位的 Web 和 MCP 已在同一进程内提供服务，任务与占用由硬件后端直接管理。进程和授权边界见[当前架构](../modules/architecture.md)。

### 1.19.111 的测量

在同一块已连接的开发板上，对比 1.19.109 的冻结 MCP worker 和从 1.19.111
Linux 工位包解出的 Go 网关。两个进程轮流使用原采集器。每次重新启动网关，
从公共 HTTP 入口完成协议握手，直至读取到正确的板号、连接编号和在线状态。
各预热一次后交错测量五次，中位耗时为 2.683 秒和 0.199 秒。网关进程的
PSS 内存占用分别为 74.6 MiB 和 13.9 MiB。该读数仅覆盖网关首次提供设备状态这一段。
这些数字只描述当时的独立网关。评估原生包时，应测量完整工位从启动到首次正确读回设备的时间和各进程的总内存。

## 一块板，多条链路

建议让上层按板卡请求能力，例如打开终端、传文件、复位和刷写。采集器把能力绑定到已经核实的端口、控制器槽位或网络连接。Web、远程 MCP、设备助手和 TitanX 读取同一份能力清单，在各自的授权范围内调用同一个操作。

| 工位上实际接了什么 | 适配器提供什么 | 绑定时要区分什么 |
| --- | --- | --- |
| 接板卡控制台的串口或 USB 转串口线 | 串口终端、启动观测 | 采集器独占读取，多个旁观者订阅同一会话 |
| 接开发板的数据 USB 口 | 系统运行时由 ADB 提供终端和传输，下载模式由 Fastboot 提供探盘、刷写或内存启动 | 保存物理接线关系，每次重新枚举均核对新连接 |
| 有线网络或 Wi-Fi | SSH 终端、传输 | 地址可变，使用已绑定的板卡身份和主机密钥核对目标 |
| 控制板或继电器 | 按槽位提供上电、断电、复位、进入下载模式中的可用动作 | 同一块控制器可管理多块板。HTTP 控制接口和串口继电器可实现同一动作。继电器串口归驱动持有，不作为板卡终端公开 |

一个适配器只需实现自己能提供的操作。Linux 与 Windows 各自负责枚举和打开本机设备。适配器报告所在节点、连接位置、当前连接编号、能力和可用状态。板卡档案、设备分配、授权、输入交接和执行记录由平台负责。每轮发现结果可以供多个页面和调用者共用，提交写操作时再核对目标。Web 将已授权的板卡请求交给同机采集器。

设备通路通过随包的适配器注册。独立安装的板控驱动通过版本化 JSON-RPC 接入同一板控任务入口。平台负责绑定板卡、控制器和槽位。刷机等已有独立执行器沿用当前进程边界。可用能力的清单供界面生成操作项，命令参数和结果按终端、文件传输、板控和刷机分别定义。[独立驱动安装与协议](../modules/hardware-control.md#安装独立板控驱动)

例如，人或 Agent 请求 Pico 进入下载模式并刷写时，DeckLab 沿用一个任务编号和一份板级维护占用。控制器驱动发出信号，USB 驱动记录 ADB 消失和 Fastboot 出现，刷机执行器在持有 USB 的节点核对目标、按已确认的计划写入。串口始终由原采集器记录。网页可按原任务查看谁发起、每一步走哪条链路、控制器何时确认、板子何时有响应。连接中断且写入结果未知时，先查原任务和设备状态。

分配表示谁可在一段时间使用哪块板，终端输入权表示此刻谁可发下一条命令，刷机维护占用则需要跨 USB 模式切换持续有效。独立部署可由平台登记板卡的使用者和期限，对接已有调度系统时可由其决定分配，DeckLab 执行板上的互斥。共享链接和会话旁观按已有授权查看实时输出和归档。人接管输入时 Agent 可继续旁观。Web 或分发服务更新后，长任务应可按原编号重新接入。实际持有设备句柄的进程升级，要单独验证交接或等待该任务释放资源。

## 接入需要保持会话的通路

同一块板的日志串口、数据 USB 和独立调试探头可能分别接在三个位置。采集器把各协议入口关联到同一个逻辑设备，每条通路仍保留原来的连接和使用规则。

```text
串口转换器 ── UART ──────────┐
数据 USB ── ADB 或 Fastboot ─┤
调试探头 ── 协议适配器 ───────┼── 逻辑设备 ── 工作台、HTTP、CLI、MCP
网络连接 ── SSH、远程桌面 ───┤
控制器 ──── 指定槽位 ────────┘
```

**先决定跟谁走。** 普通模式跟已登记板号走，接口模式跟固定接线位置走。驱动能读到可信的目标板号时可选自动识别。手动绑定时由主用户核对接线。独立设备可只在工位提供服务。USB 拓扑标出主机连接位置和本次枚举，不通过相邻端口推断板号。一个设备可以同时有 USB 和网络通路。

**再决定怎样共享。** 比如同一只 JTAG 探头有两个协议入口，给它们不同的通路编号、相同的 `resource`，并设为 `exclusive`。任一入口打开后，另一个入口也不能再占用这只探头。若两只探头确实独立，分配两个资源。只有驱动和对端允许同时打开多个句柄时，才选 `shared`。

| 使用要求 | 配置与行为 |
| --- | --- |
| 调试与串口输入可并行，调试期间禁止复位和刷机 | 设 `board_policy=independent` 和 `conflicts=["control","flash"]`。两边申请时都会检查。查看已有日志无需申请调试会话。 |
| 调试必须与整板预约互斥 | 设 `board_policy=respect`。系统同时检查板控和刷机任务。整板预约的约束与其他通路间的互斥可分别声明。 |
| 两条扩展通路不能同时使用 | 在一端的 `conflicts` 中填另一端的通路编号。平台把约束应用到双方和共用相同资源的协议入口。 |
| 允许 Agent 操作 | 在清单启用 `allow_agent`，由工位核对调用者授权。仅把希望该范围的用户执行的动作写入清单。隐藏设备上的入口不会解除占用或改变授权。 |

换板、切换管理模式、重新绑定、中心分配都有额外的身份和占用检查。独立策略不跳过这些检查。打开时核对板号或固定接口、当前连接、配置版本、探头代次和 USB 枚举。会话关闭、到期、撤销授权或连接变化后，采集器先关闭实际驱动句柄，再归还对应资源。未确认进程退出时，主用户核实后才能解除恢复占用。

**接入与验证。** 按[驱动协议和模拟探头](channel-drivers.md)运行两种协议。用[网页绑定](../modules/device-identity.md#把多条通路放在同一台设备下)核对设备，再用 [MCP 或 CLI](../modules/mcp.md#使用扩展通路)打开、调用和关闭。操作丢失响应时按原请求号查回执，结果未知时先核对设备。示例仅模拟状态查询，真实调试命令由具体适配器提供。

## 从现有代码迁移

1. **设备目录。** 网页“设备 → 设备信息”和 MCP `list_devices(compact=false)` 共用 `GET /api/devices` 的 `links`。MCP 默认只列各链路的状态。原生工位由 `stationcore/inventory.go` 汇总已有观测，`stationuart.Links` 生成状态与能力。板卡沿用 `serial`，串口挂接沿用 `connection_id`。登记的 ADB 位置可显示为已配置，核实在线连接后才提供操作。
2. **发现与绑定。** Linux 核对物理路径和设备号。Windows 通过 SetupAPI 读取 COM 口与 USB 接线，无法用拓扑区分时按 COM 号区分。采集器在打开读句柄前核对实际端口，每个串口只有一个读取者。USB 重新枚举时复核连接代次。
3. **任务与通路。** 采集器通过 `stationtask` 核对占用、去重并保存任务。串口、ADB 和 SSH 可承载命令和文件传输。板间复制分别选择两端的通路。刷机、内存启动和 NOR 备份核对目标 USB 与绑定版本，再调用独立执行器。[文件传输](../modules/file-transfer.md)
4. **板卡控制。** 串口继电器、Redfish 和 HTTP 控制器共用板卡绑定、占用和回执。继电器按槽位发送 Modbus RTU 帧，同一物理串口串行收发。Redfish 读取管理目标的身份、电源状态和可用动作。[控制器配置](../modules/hardware-control.md)

在实物工位从候选源码运行 `python3 tools/check_station_uart.py --gateway <候选包内的 Go 程序>`。该工具在同一原生进程内连续读取两次设备清单，核对端口名、接线标识和设备实例。Linux 还会逐个端口复核身份。报告包含候选程序摘要、已匹配的实际端口数、进程复用和快照耗时。可用 `--minimum-ports` 声明确认接线后应能发现的端口数。工具只做枚举与身份核查，现有采集可继续运行。

`links` 给出每条链路的状态和能力。例如，USB 从 ADB 切换到 Fastboot 后，同一物理口的 ADB 记录可以是 `last_seen`，Fastboot 在核实新枚举后显示 `connected`。SSH 的 `observed` 表示在线板卡最近一次识别发现 sshd 已运行且有可用地址，`connected` 表示工位有活动的 SSH 会话。固定刷机绑定和板控动作遵循原有的 Agent 授权设置。仅获串口连接授权的令牌只能看到该连接的串口能力。实际执行继续核对目标、代次与占用。

`links.control.routes` 和 `/api/hardware` 的 `routes` 按动作给出已配置且对当前来访者授权的通路。列表第一项优先使用，其余项在该动作尚未下发且优先通路不可用时兜底。例如，`reset` 可按 `esphome-board` 和 `home-assistant` 的顺序执行。设备信息可查看各动作的配置，实际通路以任务回执为准。

在原生包增加链路时，从 `native/mcp-gateway/internal/` 下的 `stationcore` 和 `stationuart` 接入观测，在 `stationcore` 分派操作。涉及持久任务时复用 `stationtask` 的占用、请求编号与恢复逻辑。只读观测不能赋予执行权。新增操作同时核对 Web 与 MCP 的授权范围和回执。

## 前后端技术栈

工位前端使用 Preact 10.29.8 渲染组件，工作台应用脚本由严格模式 TypeScript 生成。网页从本机 `/vendor/preact/preact.umd.js` 加载框架，内网 HTTP、HTTPS 和离线工位使用同一份资产。原始运行时为 11,443 字节，按工位的 gzip 设置传输 5,257 字节。Linux 和 Windows 共用固定版本、MIT 许可和来源摘要。编写组件使用 `h`、`render` 及组件状态，工位无需 Node、npm 或 CDN 即可运行这些网页组件。[第三方组件及许可证](../../THIRD_PARTY.md)

工位首页由 `frontend/src/browser-modules/device-directory/overview.ts` 提供数量、状态筛选、排序和搜索。设备切换快捷键由 `frontend/src/browser-modules/device-directory/shortcuts.ts` 管理，按当前列表顺序跳转，同一浏览器的标签页共用设置。`frontend/src/browser-modules/device-directory/card.ts` 显示设备身份和连接，保留原有文本选择、拖动排序及性能图表。系统配置中的“资源共享”由 `frontend/src/browser-modules/settings/fleet-sharing/` 完成工位注册、选板、共享、暂停和恢复。关闭设置会卸载组件并取消未返回的读取，请求结果只更新发起它的页面实例。独立资源中心在自己的发行包内携带同版 Preact，通过中心的 `/ui/preact.umd.js` 加载。中心面板中的工位、可用资源、申请和操作列表使用组件渲染，其请求沿用中心 HTTP API。[中心的使用和部署](../modules/fleet.md)

工作台入口 `frontend/src/browser-modules/workbench/index.ts` 在现有 `/static/app.js` 加载位置初始化页面。它连接设备目录、终端、日志、权限和任务控制器，沿用这些模块的类型和 API。记录栏第一次渲染可先于终端工具栏，后续刷新通过已绑定的工具栏回调。首轮发现设备和权限读取在控制器就绪后发起，分享链接可按原入口打开设备和归档日志。

按用户操作组织前端代码。入口连接当前设备、权限和网络请求，功能目录内的组件管理表单与渲染。例如 `board-tests/index.ts` 管理用例库的设备选择、任务轮询和结果，`board-tests/local-definition.ts` 管理本地用例的定义、表单及草稿。编辑器通过回调保存，核对提交时的设备和连接。用户在等待回执时继续输入，草稿会沿用回执中的新版本。浏览器从现有 `/static/board-tests.js` 加载两部分。构建检查会在子模块遗漏或被重复打包时失败。

设备信息中的链路清单位于 `frontend/src/browser-modules/board-links/`。提交 TypeScript 源码，测试和打包会根据依赖锁文件自动构建 `static/` 中的 JavaScript。也可以从仓库根目录运行 `python3 tools/frontend_assets.py` 单独生成。Linux 和 Windows 安装包含编译好的浏览器资源，工位运行无需 TypeScript 或 npm。设备的探测设置在 `frontend/src/browser-modules/diagnostics/probe-settings.ts` 中实现，由工作台直接导入。`frontend/src/browser-modules/diagnostics/identity-association.ts` 处理串口身份冲突时的人工关联。识别和确认都通过已有任务 API 提交。换板或串口重连会使旧确认失效。

实时终端的搜索和输入导航由 `frontend/src/browser-modules/terminal-navigation/navigation.ts` 管理，终端与历史日志共用 `frontend/src/browser-modules/terminal-text/shell-highlight.ts`。`frontend/src/browser-modules/terminal-navigation/workspace.ts` 用 Preact 管理搜索栏、设备列表折叠、放大和返回首页，并统一维护工作台布局。返回时焦点回到设备搜索。调整布局时沿用当前终端，尺寸协商仍由 `terminal-view.ts` 负责。`frontend/src/browser-modules/terminal-view/clipboard.ts` 处理终端粘贴。浏览器允许读取剪贴板时可用工具栏或右键直接粘贴，普通 HTTP 或拒绝授权时可在临时输入框按 Ctrl+V。内容经现有终端输入队列提交。剪贴板读取期间若切换会话或串口重新连接，会丢弃过期结果。结果返回时若焦点在网页输入框，也只保留用户正在编辑的文本。历史日志的日期目录、历史连接和跨启动搜索由 `frontend/src/browser-modules/archives/` 渲染。打开分享链接时先读目标归档行，随后加载日志目录和终端会话列表。`frontend/src/browser-modules/boot-compare/` 渲染启动日志对比。`frontend/src/browser-modules/terminal-sessions/controls.ts` 渲染会话标签，并通过原有 API 处理共享 ADB 和 SSH 的接管、释放、交还及关闭。`frontend/src/browser-modules/terminal-sessions/ssh-connection.ts` 负责 SSH 连接、账号对话框和失败重试。提交、取消或切换设备时清空密码输入。

`frontend/src/browser-modules/device-agent/` 渲染设备助手的对话、历史消息和执行步骤，按消息 ID 更新流式回复。打开设备助手时加载安装包内的 Markdown 渲染器。对话与图形用例回放共用执行步骤列表。`frontend/src/browser-modules/titanx-setup/` 展示 TitanX 个人设备接入、板卡和工位槽位，沿用原有授权和可选组件安装接口。`frontend/src/browser-modules/file-transfer/` 处理文件传输与回执，来源端、目标端和时间线由 Preact 渲染。后台任务抽屉在 `frontend/src/browser-modules/tasks/` 渲染 Preact 任务卡片，复用同一任务客户端、设备过滤、分页、取消和回执。终端记录侧栏由 `frontend/src/browser-modules/terminal-navigation/records.ts` 管理标签页、快捷入口、键盘焦点和可拖动宽度。打开记录或调整宽度时，各面板的内容和当前终端持续保留。终端会话和操作记录由 `frontend/src/browser-modules/terminal-sessions/activity.ts` 管理筛选、独立翻页和记录打开方式。切换设备、连接或筛选条件后，迟到的响应会被丢弃。

日志目录筛选和捕获连接的文件列表由 `frontend/src/browser-modules/archives/` 管理。筛选词和输入焦点在同一连接刷新时保留。切换历史连接后，等待该连接的目录回执，再显示它的文件和目录位置。打开旧归档行仍使用原日志文件及字节偏移。

设备改名、准备换板和串口重连由 `frontend/src/browser-modules/diagnostics/board-actions.ts` 处理。已识别的离线设备仍可按序列号改名。换板和重连使用请求发起时的连接编号，避免把旧串口的回执显示在新接入的板上。

设备菜单、工作台返回按钮及终端搜索区域从空挂载点生成。设备菜单使用浏览器原生弹出层，分享按钮在菜单挂载后初始化。终端搜索结果只更新搜索区域的状态，保留当前终端画面和输入焦点。

终端的电源与启动操作由 `frontend/src/browser-modules/board-control/` 按控制器上报的能力渲染。每次确认生成一个请求编号，浏览器在连接中断后重发同一请求时，工位返回原任务。串口、ADB 和 SSH 会话共用同一连接上的板控任务。切换到其他板卡后，前一块板的迟到回执仍保存在原任务中。

工位和设备的网页分享、Agent 授权与撤销由 `frontend/src/share.ts` 渲染。组件沿用工位配置的分享地址和原授权范围。网页分享的有效期使用服务端返回值。浏览器无法写入剪贴板时，可在原菜单中手动复制链接。

远程桌面的源码集中在 `frontend/src/browser-modules/desktop/`，由工作台入口导入。连接由 `connection.ts` 管理，表单由 `controls.ts` 渲染，`settings-model.ts` 生成提交字段。`presentation.ts` 管理窗口和画面区域，`input-tools.ts` 渲染键盘和剪贴板操作。输入与回执按当前会话和帧编号关联，切换设备或重新枚举后会丢弃旧连接的剪贴板响应。浏览器剪贴板权限不可用时，仍可在面板中手动复制和粘贴。

`frontend/src/browser-modules/flashing/evidence/workspace.ts` 挂载完整的刷机工作区。普通刷机、URL 极速刷机和内存启动复用工作区节点。镜像、设备、写入范围和结果各自更新，切换阶段时保留页面控件。测试可以从只含空对话框的 HTML 开始。

刷机工作区的下载设备、目标盘、分区选择及设备存储信息由 `frontend/src/browser-modules/flashing/evidence/` 渲染。普通刷机按控制器回执显示 NOR、EC 和系统盘进度，URL 刷机分别显示压缩包读取量和目标分区写入量。工作区通过 TypeScript 导入进度和回执模块，首次打开时加载 `/static/flashing.js`。兼容入口 `/static/flash-evidence.js` 供升级前已经打开的页面使用。普通刷机、URL 极速刷机和内存启动共用原任务查询与确认流程。迁移其他页面时通过实际浏览器检查焦点、选择、输入和轮询，并核对下载字节、可操作时间和内存。 [性能验收](workstation-performance.md)

普通刷机的镜像布局由 `frontend/src/browser-modules/flashing/evidence/catalogue.ts` 渲染。它接收系统镜像和配套固件各自的准备结果，按载荷摘要匹配版本，并调用镜像工作区接口选择或恢复分区表。切换镜像或设备后，先前请求返回的布局不会替换当前选择。

普通刷机的板载身份和优先启动介质由 `frontend/src/browser-modules/flashing/evidence/eeprom.ts` 管理。按物理 USB 口读取板载身份后，修改序列号或 MAC 会显示原值和新值，每次提交携带读取凭据和连接代次。修改启动介质沿用已准备任务的编号，回读核对通过才显示成功。

极速刷机的 URL、写入介质和整包摘要选项由 `frontend/src/browser-modules/flashing/evidence/stream-source.ts` 管理。读取磁盘时可以修改镜像。用户确认后，工作区再次核对镜像、介质和磁盘，再提交任务。

### 1.19.112 的进程边界

下表保留旧版的进程分工，便于对照迁移前的测量。1.19.112 的 MCP 网关、日志扫描和画面检查共用一个 Go 可执行文件，各子命令独立运行。

| 操作 | 执行路径 |
| --- | --- |
| Agent 读取一块板的状态 | Web 按工位或单板凭证授权，Go 网关处理 Streamable HTTP MCP 请求，通过工位已有接口读取状态 |
| 查询大归档的启动边界或匹配行 | 采集器打开已有日志，将文件描述符和扫描范围传给 Go 程序。Python 使用返回的位置与计数处理分页和分享定位。小于 2 MiB 的范围由当前进程直接读取 |
| 图形用例判断截图是否为黑屏、两帧是否变化 | 执行服务通过标准输入传入截图。Go 进程解码、对比并返回计算结果，截图和点击证据保存在原运行记录中 |
| 枚举工位网卡地址 | Linux 调用 Go 程序读内核网络接口。Windows 通过系统 IP Helper 接口读取活动网卡地址 |
| 刷写确认后的镜像 | 原刷机任务持有占用并调度独立的 Go 刷写执行器，继续记录原任务编号和协议回执 |

共享终端原先让不同会话等待同一应答队列。1.19.112 按会话排队，各独立终端可同时处理输入和输出。替换终端解析器时，使用相同录制输入和真实浏览器核对旁观、游标、Vim 的主屏和备用屏、重连及交还输入权。同步比较含运行库的完整安装包、32 路并发尾延迟和进程内存。[工位性能验收](workstation-performance.md)

## 安装包与目录

抽查 Linux amd64 1.19.110 的最终 deb，下载大小为 88.34 MiB，包内常规文件合计 192.32 MiB。以下按安装路径统计展开后的大小。

| 内容 | MiB |
| --- | ---: |
| 冻结的 MCP worker 及依赖，含桌面运行库 | 124.23 |
| TitanX Edge、case-cli 及其他 `libexec` 文件（含刷机执行器） | 36.24 |
| ADB 与 Fastboot 所在的 platform-tools | 14.99 |
| 刷机加载器 | 9.85 |
| 网页 static、vendor 和入口 HTML 合计 | 2.62 |

在上述旧包中，对 64 KiB 及以上常规文件逐个计算 SHA-256，内容相同的额外副本合计 11.81 MiB，包括两份相同的 libavif。1.19.112 的 Ubuntu 包用硬链接保留原有库路径，桌面 worker 只冻结实际使用的应用模块。

原生工位通常安装完整包。调试分包时，给轻装工位补装同版、同渠道的桌面组件。验收两种方式的新装、升级和离线使用时，记录下载量、安装占用和首次使用时间。Windows 分别核对安装清单和文件系统的实际占用。见[构建指南](complete-build.md)。

原生桌面进程单独交付。部分桌面设置脚本由 Go 主程序内嵌，通过已核实的 ADB 通路发送到板端。检查安装依赖时要区分工位程序、板端命令与构建工具。
