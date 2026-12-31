# 工位 MCP Tasks 实现与验收

[工位 MCP 使用方法](../modules/mcp.md) · [Codex 与 Claude 配置和客户端实测](mcp-task-clients.md) · [21 组完整 JSON-RPC 报文](mcp-task-rpc.md) · [工位架构](../modules/architecture.md)

工位在原来的 `/mcp` 入口接受长时间操作。首次调用可以立即拿到协议任务号。使用原授权调用 `tasks/get` 查看当前阶段和最终工具结果。把协议任务号与原工具参数中的 `request_id` 分开保存，后者用于核对可能已经提交的操作。设备正在写盘时，保持供电，禁止因客户端超时而重发操作。

## 运行位置和改造范围

1.19.212 的工位由同一份 Go 程序分派 Web、采集器、Agent 和 CLI。Ubuntu 使用 `decklab-mcp-gateway` 和包装命令，Windows 使用 `decklab.exe`。常驻 Web 进程用 `native/mcp-gateway/web_station.go` 的 `nativeWeb` 装载目录，`web_gateway.go` 的 `serveCatalog` 依授权分组注册工具。传输是无状态 Streamable HTTP，使用 JSON 响应。现有部署无需启动第二个采集器。该版本没有独立的 stdio MCP 服务。`decklabctl` 走工位 API。

原先，同步调用必须等到工具返回。刷机、文件传输、用例等已经有采集器的持久任务和网页任务抽屉，原工具通常先返回受理回执。此次沿用原入口、Schema、受理、资源检查和执行逻辑，在 Web 进程保存 MCP 句柄与回执的对应关系。独立等待和 `execute_command` 没有可直接引用的采集器命令任务，使用有界的 Web 后台执行。普通 MCP 和 Web UI 仍能读取原始记录。

```mermaid
flowchart TD
    C[Codex / Claude / 其他 MCP 客户端] -->|POST /mcp| W[stationweb 逐请求鉴权和限流]
    W --> S[Go MCP SDK 和授权范围内的工具目录]
    S -->|已协商| P[internal/mcptasks 和 stationTasks]
    S -->|普通工具调用| A[stationapi 授权 API]
    P -->|原工具受理和任务管理| A
    P -->|终端等待和 SSH| B[Web 后台执行]
    B --> A
    P <-->|句柄及状态| J[(agent-grants.sqlite3)]
    UI[Web UI 和 CLI] --> A
    A -->|测试计划| T[原有计划协调器]
    T --> R
    A --> R[stationcore 采集器和 jobPool]
    R <--> D[(stationtask / registry.sqlite3)]
    R -->|设备锁和租约| H[串口 / SSH / ADB / USB / 进程]
    R --> L[命令记录 / 日志 / 产物]
```

采集器保留原 `jobPool` 容量，每个工位一般作业和 TitanX 远程计划监视各 4 个槽。`case_plan.go` 按原机制启动 `Session.ExecutePlan`，每个步骤仍核对持久计划、当前设备和子任务。MCP 等待最多并行 16 个，满时返回工具错误，短查询与管理 RPC 不占用这些后台槽。没有新增任务队列、消息系统、部署服务或虚拟化依赖。

## 协议和 SDK

采用 [2026-07-28 的正式 Tasks 规范](https://tasks.extensions.modelcontextprotocol.io/specification/2026-07-28/tasks)及其 [JSON Schema](https://github.com/modelcontextprotocol/ext-tasks/tree/main/schema/2026-07-28)。[SEP-2663](https://github.com/modelcontextprotocol/modelcontextprotocol/blob/main/docs/seps/2663-tasks-extension.mdx) 记录扩展设计。不要使用 2025-11-25 实验方案 SEP-1686 的 `params.task`、`capabilities.tasks`、`tasks/result` 或 `tasks/list`。DeckLab 原有 `get_task`、`list_tasks` 和 `cancel_task` 是业务工具，仍按原约定工作。

两个 Go 模块文件沿用 [Go SDK v1.9.0](https://github.com/modelcontextprotocol/go-sdk/releases/tag/v1.9.0)。它支持 2026-07-28、2025-11-25、2025-06-18、2025-03-26、2024-11-05 的核心协议。核对 v1.9.0 和 v1.9.1 时，类型化 `ToolHandler` 仍返回 `CallToolResult`，未提供 SEP-2663 的全套处理器。未找到可直接复用的稳定 Go 扩展实现。`internal/mcptasks` 通过 SDK 的 `AddReceivingCustomMethod` 和接收中间件处理三个扩展方法及工具返回类型，继续由 SDK 负责核心协议。现有 SQLite 驱动保持不变。

1. `server/discover` 的 `capabilities.extensions` 包含 `"io.modelcontextprotocol/tasks": {}`。旧版 `initialize` 保持原能力。每次独立读取 `params._meta["io.modelcontextprotocol/protocolVersion"]` 和 `params._meta["io.modelcontextprotocol/clientCapabilities"].extensions`。客户端名称、User-Agent 和上一次请求都不参与判定。
2. `Mcp-Protocol-Version` 和 `Mcp-Method` 对应当次正文。`Mcp-Name` 在 `tools/call` 为工具名，在三个任务方法为 `taskId`。2026-07-28 未声明扩展时返回普通工具结果，即使同一连接之前成功创建过任务。旧客户端沿用其协议的返回结构。
3. 满足策略并且持久化成功时，创建结果为扁平的 `resultType="task"`、`taskId`、`status`、`statusMessage`、`createdAt`、`lastUpdatedAt`、`ttlMs`。时间戳是 UTC RFC 3339。运行中建议按 `pollIntervalMs=1000` 轮询。工具即时结果仍是 `resultType="complete"`。
4. `tasks/get` 的 `resultType="complete"` 仅代表查询请求成功。读取同层 `status` 判断后台进度。工位不提供任务通知订阅，客户端直接轮询。`tasks/cancel` 和 `tasks/update` 成功只确认收到处理请求，返回 `{"resultType":"complete"}`。

| `tasks/get` 状态 | 含义和附加字段 |
| --- | --- |
| `working` | 正在排队、执行、等待或处理取消。只返回当前阶段和可核实的计数。 |
| `input_required` | `inputRequests` 是按输入请求 ID 索引的对象。需要完整的表单能力。 |
| `completed` | `result` 是带 `resultType="complete"` 的原工具结果。设备失败、非零退出、清理或交接未确认等以 `isError=true` 和回执说明。 |
| `failed` | 协议执行发生错误，例如 Web Worker 异常退出。`error` 是 JSON-RPC 错误对象，包含 `code` 和 `message`。 |
| `cancelled` | 确认操作已取消。没有工具结果。批量仅在所有行确认取消后进入此状态。 |

`working` 和 `input_required` 可相互转换。终态只读。未知、越权或过期句柄统一为 `-32602`，不泄露其他人的任务。缺少必要客户端能力为 `-32021`，消息头不一致为 `-32020`，非支持方法为 `-32601`。Web 未通过认证返回 HTTP 401。已经派发关键写入时，拒绝取消并返回 `-32603`，`error.data.code` 为 `unsafe-task-cancel`。实际任务仍可查询。

## 工具清单与执行策略

以下是 `mcp-catalog.json` 中 198 个工位工具的完整分类。实际可见集合按原授权缩小。`taskMode` 只在具备扩展能力的 `tools/call` 中执行。它选择 34 个可关联采集器回执的入口、4 个有条件的 Web 后台入口和 160 个普通入口。

### 关联采集器任务

同时需要有权调用原工具、`get_task` 和 `cancel_task`。只有有效、可追踪的受理结果才能生成句柄。参数错误、缓存直接命中且带当次预处理结果、批量部分拒绝或回执未确认时保留即时结果与恢复信息。受理后若对应关系保存失败，客户端会收到原始受理回执。

| 功能 | 工具 | 启用条件或用途 |
| --- | --- | --- |
| 系统识别和连接 | `start_task` | 仅 `kind` 为 `identify`、`ssh-connect`、`adb-connect`、`ssh-enable`、`hardware-enter-download`。其他快速电源操作仍返回原回执。 |
| 用例与脚本 | `run_team_test_case`、`run_local_test_case` | 执行团队或本地用例 |
| 测试计划 | `run_test_plan` | 仅 `action=start`，预览、模板等立即返回 |
| 命令 | `execute_adb_command`、`execute_session_command` | ADB 或持有执行租约的会话命令 |
| 传输 | `upload_file`、`download_file`、`copy_file` | 上传、下载或跨设备复制 |
| 连接和归档 | `confirm_device_archive_association`、`reconnect_serial` | 取得原始任务回执时 |
| 刷机准备与写入 | `read_device_storage`、`preview_flash`、`start_flash`、`boot_ram`、`stream_flash`、`prepare_stream_flash`、`confirm_prepared_stream_flash`、`confirm_stream_flash_layout`、`confirm_flash_selection` | 读取存储需要表单支持，确认已有工作区时关联原任务 |
| 启动与维护 | `set_boot_priority`、`reboot_to_bootrom`、`inspect_flash_disks`、`run_fastboot_sequence`、`read_board_eeprom`、`save_board_eeprom` | 预检、执行和终态分别核对 |
| 镜像下载 | `download_image`、`download_controller_image` | 查询模式保持即时结果 |
| 镜像处理 | `import_controller_image`、`edit_image_workspace`、`prepare_cached_image`、`select_image_partition_table` | 导入、解包、编辑和选择分区表 |
| 槽位识别 | `identify_board_at_control_slot`、`identify_boards_at_control_slots` | 按原槽位和设备证据核对 |

### Web 后台执行

| 功能 | 工具 | 启用条件或用途 |
| --- | --- | --- |
| 等待 | `read_terminal`、`get_task`、`get_flash_events` | 仅 `wait_seconds > 0` |
| SSH | `execute_command` | 省略 `timeout` 或设置大于 10 秒。显式短命令保持原调用。 |

`read_terminal` 等操作只等待本次指定的窗口。等待到期仍应检查原结果中的 `off`、`timed_out` 或任务状态。它们不会改变所观察的设备任务。`execute_command` 单板先绑定选定连接，多板逐项核对 `connection_id`。遵守原 SSH 会话策略，授权可能复用持久会话。

### 普通调用

| 功能 | 工具 |
| --- | --- |
| [扩展通路](../modules/mcp.md#使用扩展通路) | `list_channels`、`open_channel`、`call_channel`、`renew_channel`、`close_channel`、`get_channel_request` |
| 工位查询与设备助手 | `get_capabilities`、`list_device_agent_chats`、`read_device_agent_chat`、`read_device_agent_turn`、`get_device_agent_runtime`、`retry_device_agent_runtime`、`check_device_agent_model`、`configure_device_agent_model_endpoint`、`send_device_agent_message`、`get_device_agent_frame`、`diagnose_board` |
| 视觉测试和回放 | `check_board_visual_agent`、`run_board_visual_test`、`get_board_visual_test`、`list_visual_cases`、`start_visual_case_run`、`get_visual_case_run`、`list_visual_case_runs`、`get_visual_case_replay`、`draft_visual_case`、`save_visual_case`、`get_visual_login_account`、`save_visual_login_account`、`set_visual_login_access`、`remove_visual_login_account` |
| 执行租约与设备目录 | `get_input_owner`、`claim_board`、`renew_board`、`recover_board_lease`、`release_board`、`list_devices` |
| 桌面 | `list_desktop_sessions`、`discover_desktop_endpoint`、`configure_desktop`、`open_desktop`、`quick_open_desktop`、`get_desktop_login_stage`、`capture_desktop`、`watch_desktop`、`read_desktop_clipboard`、`write_desktop_clipboard`、`desktop_input`、`close_desktop`、`disconnect_previous_desktop` |
| 终端与活动 | `list_terminal_sessions`、`manage_terminal_input`、`read_command_serial`、`read_terminal_screen`、`resize_terminal`、`send_input`、`execute_terminal_command`、`get_activity`、`close_ssh`、`close_adb`、`close_terminal_sessions` |
| 测试定义、评审和轮次 | `list_team_test_cases`、`get_team_test_case`、`get_team_test_case_authoring`、`create_team_test_case`、`update_team_test_case`、`submit_team_test_case_review`、`self_review_team_test_case`、`submit_team_test_case_script`、`get_team_test_round`、`list_local_test_cases`、`get_local_test_round`、`save_local_test_case`、`delete_local_test_case` |
| 板控、诊断和任务管理 | `hardware_actions`、`verify_adb_wiring`、`get_serial_capture_events`、`get_board_usage_history`、`get_usb_diagnostics`、`list_tasks`、`confirm_task_recovery`、`create_file_artifact`、`cancel_task` |
| 归档与日志 | `list_logs`、`read_boot`、`search_boots`、`compare_boots`、`read_archive_log`、`read_log_preview`、`read_live_log_preview`、`read_task_serial_log`、`get_log_download`、`create_log_line_link`、`list_archived_commands`、`list_recorded_commands`、`set_log_alias` |
| USB、刷机辅助和预设 | `list_flash_targets`、`probe_flash_target`、`flash_capabilities`、`preview_flash_selection`、`get_board_stage`、`skip_flash_verification`、`confirm_flash_recovery`、`create_flash_artifact`、`list_fastboot_sequences`、`save_fastboot_sequence`、`delete_fastboot_sequence` |
| 产物、目录和镜像工作区 | `prepare_direct_upload`、`prepare_direct_download`、`append_artifact`、`seal_artifact`、`get_artifact`、`read_download_artifact`、`delete_artifact`、`list_images`、`list_downloaded_images`、`list_controller_image_sources`、`list_image_workspace`、`read_image_workspace_text`、`stage_image_workspace_file`、`confirm_image_preparation_recovery` |
| 设备、配置和组件 | `rename_device`、`prepare_device_replacement`、`get_workbench_access`、`get_station_settings`、`export_station_settings`、`preview_station_settings`、`save_station_settings`、`activate_station_settings`、`get_device_preferences`、`change_device_preferences`、`check_station_update`、`get_station_update_status`、`get_desktop_component`、`list_board_control_plugins`、`install_board_control_plugin`、`get_station_diagnostics` |
| 外部服务、授权和共享 | `get_titanx_station`、`add_titanx_board`、`set_titanx_board_participation`、`get_probe_settings`、`set_probe_settings`、`get_fleet_station`、`enroll_fleet_station`、`configure_fleet_sharing`、`unenroll_fleet_station`、`list_agent_grants`、`create_agent_grant`、`revoke_agent_grant`、`create_web_share_link` |
| 板控槽位 | `list_control_slots`、`scan_home_assistant_slots`、`save_home_assistant_slots`、`bind_serial_control_slot`、`replace_serial_controller`、`unbind_serial_control_slot`、`number_serial_controller`、`verify_control_slot`、`enter_bound_board_download`、`control_serial_slot` |

`execute_terminal_command` 针对已有交互终端，不能保证独占或安全地打断该终端。图形测试、会话和助手保留原 `run_id`、`chat_id` 与回放路径。`verify_control_slot` 和 `enter_bound_board_download` 需要实时 USB 扫描和绑定复核，保留原调用。目录没有独立的 OTA、编译、等待任意串口正则或等待启动工具，脚本和计划按实际入口分类。文件分块和上传票据仍逐次返回。

独立的 `native/fleet-center` MCP 服务只负责调度、分配和转交。其 19 个方法保持原来的即时响应，`start_task` 返回中心操作记录，中心缺少等价的工位取消语义。此实现的 Tasks 能力作用于连接板卡的工位 `/mcp`。

`list_nodes`、`list_resources`、`list_allocations`、`request_allocation`、`get_allocation`、`list_operations`、`get_operation`、`renew_allocation`、`release_allocation`、`get_flash_capabilities`、`select_flash`、`start_task`、`get_task`、`read_task_serial_log`、`open_terminal`、`read_terminal`、`write_terminal`、`close_terminal`、`request_maintenance_access`。

## 执行、授权与恢复

- `stationweb` 在每次请求验证当前 Bearer、来源、范围以及撤销状态，重建内部身份头。主访问身份是 `web`，每个独立 Agent 授权有自己的 actor。建议给不同 Agent 分别签发最小范围的令牌。两端共用同一份授权时，服务端视为同一调用者。不能靠客户端名称隔离。撤销后不能再用该授权续查。
- `agent-grants.sqlite3` 以增量表 `mcp_tasks` 和过期索引保存句柄、actor、工具、时间、状态、摘要及回执对应关系。采集器句柄由 128 位随机数生成。`tasks/get` 通过原 `/api/task` 再次核对任务 ID、请求号、类型和 actor。下载缓存允许多个请求号指向同一任务，因此用受理的请求号查原记录。设备、日志、结果和恢复锁仍由 `registry.sqlite3` 与原日志、产物系统维护。
- 工具带 `request_id` 或分板 `targets` 时，精确重试按授权和规范化参数计算 HMAC 摘要，相同受理串行核对。原采集器继续按 actor、请求号和实际操作摘要去重。响应丢失时，应先用原 `request_id` 对账。更换请求号可能发起新操作。没有请求号的 SSH 命令在提交结果不明时必须先查原会话和历史，不承诺任意网络重试只执行一次。
- 批量提交最多 20 个目标，每板独立核对设备、连接、租约与受理回执。单行批次仍返回 `results` 数组。轮询只读采集器，状态或摘要变化才对 MCP 行做条件更新。重复取消跳过已请求停止或已经结束的记录。进度来自实际阶段、分区、步骤、轮次和字节计数，缺少总量时不推算百分比。
- Web 等待持有 256 位随机句柄。库内只存句柄散列和绑定 actor 的 AES-GCM 密封结果，解封仍要求原句柄与有效身份。请求头、完整命令、授权和输入表单不直接写入任务表。不要把 `taskId`、令牌、设备口令或租约证明写入公开日志。
- 断开 HTTP 或终止 Agent 不等于取消。重新连接后用同一授权和原 `taskId` 继续查询。重启 Web 后，采集器任务依原记录对账，已落库的等待结果仍可恢复。没有存活 Worker 的 Web 执行在首次续查时转为 `failed`。完整采集器重启沿用原恢复流程，保留中断、未知结果或待核对资源锁。MCP 层绝不自动重放刷机、擦除、重启或命令。
- 采集器终态投影保留摘要、退出码、是否实际发送、清理及写入结果等可用证据。通常限制结构化信息在 20 KiB 内，提供 `receipt`、`events`、`artifacts` 等可用引用。按原权限用 `get_task`、`get_flash_events`、`read_task_serial_log`、`get_artifact` 和命令历史深入核对。大报告使用最后一步及原编号，串口等待在计算偏移前限制为 16 KiB，SSH 输出在各目标间共享 16 KiB。超过 32 KiB 的回执和事件等待给出缩小页面的原游标，Web 保存的完整工具结果上限 256 KiB。普通工具的输出约定不变。

任务句柄只允许按原授权跟踪这次执行。重启 Web 后，即使能取回 `execute_session_command` 回执，也不会凭 `taskId` 恢复内存中的终端输入租约证明。遇到 `lease-proof-unavailable` 时先用 `get_input_owner` 核对原通道和持有者，等待租约到期，或在确认原进程停止后由有权限的操作员按原租约恢复流程处理。不要重新发送未核实的命令。

### 需要补充输入时

`read_device_storage` 还需要客户端声明 `elicitation.form` 且有权调用 `confirm_flash_selection`。否则使用原工具回执，用户仍可手动预览或关闭工作区。只有采集器确认原 USB 目标、代次、布局及有效选择窗口后，`tasks/get` 才返回 `input_required` 和 `elicitation/create` 表单。

用 `preview_flash_selection` 核对实际板卡、镜像、范围、校验和重启选项。在用户明确授权该次写入后，`tasks/update.params.inputResponses` 使用相同的请求键，答案包含 `action="accept"` 和 `content`，其中 `approved=true` 及已复核的 24 位小写十六进制 `plan_id` 必填，`retain_backup` 可选。服务端从原记录重建选择，不能用表单替换设备或写入参数。

`decline`、`cancel` 或明确不批准触发协作取消。过时或已回答的键不重复派发。每次更新后继续查询。表单等待受原采集器的选择截止时间限制。客户端无人值守模式可能拒绝或取消输入，详见[客户端行为](mcp-task-clients.md)。

### 互斥与安全取消

采集器在受理处原子预留板卡、连接、通道和 USB 资源。不同设备可并发，原来允许的安全只读查询不被占用。写盘期间，网页和 Agent 的重启、断电、已打开 SSH 或 ADB 的输入也受同一资源限制。对尚未绑定的 USB 目标，沿用原保守的资源保护。终端输入和取得刷机占用之间由同一连接的读写锁保护。

| 执行阶段 | 取消行为 |
| --- | --- |
| 终端输出、回执和事件等待 | 取消等待上下文，不取消原设备操作。 |
| 普通任务、下载、传输、快照和预检 | 走原 `cancel_task`，等待 Worker 停止并核对清理、锁和退出回执。 |
| 本地写盘、流式写盘、EEPROM 写入、设置启动顺序、含写入或未知指令的 Fastboot 段、硬件刷机助手 | 调用执行器之前就进入受保护阶段。显式取消在同一作业锁下核对，收到拒绝后保持供电并继续轮询。普通组件进入明确只读的回读阶段才可重新取消。流式读写和 K1 NOR 的不可分割步骤保持保护。 |
| 含刷机的测试计划 | 取消父计划阻止后续步骤。已进入写盘的子任务继续到安全边界，保留子任务证据，不能将已完成的写入描述为已撤销。 |
| SSH 命令 | 在未开始执行或确认未发送且会话已关闭时才报告 `cancelled`。已发送的远程进程可能继续运行。检查 `sent`、`completed`、`exit_code`、`session_persistent`、`session_closed` 和 `may_still_be_running`。需要时由会话所有者显式关闭，禁止重发结果不明的命令。 |

Linux 本地执行器沿用独立进程组，Windows 沿用先挂起、加入 Job Object、再恢复线程的进程树管理。原有 Linux 系统 Shell、Windows 随包 MSYS Shell 选择不变。远程命令、共享终端和外部测试平台的实际停止仍取决于原有执行能力。服务异常终止、授权撤销、设备失联和执行器硬超时可能留下待恢复状态，不享有显式取消的安全停止保证。

### 超时分层

| 限制 | 当前行为 |
| --- | --- |
| HTTP 上的 MCP 请求 | 沿用 Web 层 `tools/call` 的 3660 秒上限，其他方法 60 秒。连接结束后已受理的工作继续。 |
| MCP 客户端 | 单次 RPC、会话总时限、取消快捷键由客户端控制。不能据此认定板上操作已经停止。 |
| 任务受理 | 调用原提交路径最多 45 秒，受理后持久化映射最多 5 秒。正常返回只需完成校验和受理，无需等待刷机或测试结束。 |
| Web 后台调用 | 等待 Worker 上限 90 秒，SSH 路径上限 62 分钟。实际 `read_terminal` 最多等待 5 秒，`get_task` 和 `get_flash_events` 单次等待最多 45 秒。SSH 的 `timeout` 默认 60 秒，范围为大于 0 到 3600 秒。 |
| 任务及设备步骤 | 沿用各执行器的超时与清理窗口。比如计划协调器上限为 7 天加 5 分钟，普通组件写入调用上限 1 小时，流式写入调用上限 4 小时。 |
| MCP Task TTL | 从 `createdAt` 算起，创建时通常为 7 天（`ttlMs=604800000`）。`run_test_plan` 为 9 天（`ttlMs=777600000`），让最长计划也有时间断线续查并取回结果。轮询不会续期，过期本身不触发设备取消。 |
| 终态保留 | 首次记录终态后最多 24 小时，且不晚于原到期时间。采集器任务在轮询观察到终态时记账，Web 任务在执行结束时记账。返回更新后的 `ttlMs`。每次访问检查有效期，原授权维护循环约每分钟清理已过期映射。原业务回执、日志、产物和恢复锁按各自的策略保留。 |

## 从源码验证

下列测试使用临时数据库、模拟设备、伪终端或离线测试服务。不要把示例令牌和模拟存储请求发给真实工位。先在仓库根目录安装锁定的前端依赖，再按需要执行各组测试。

```bash
npm --prefix frontend ci
python3 tools/contract_snapshot.py
python3 tools/check_public_docs.py
python3 -m unittest discover -s tests
npm --prefix frontend run check
node tests/frontend.test.js
node tests/flashing.test.js
node tests/share.test.js
node tools/browser_smoke.js --fast-source-only
node tools/demo_smoke.js --share-only
node tools/demo_smoke.js --require-mcp
```

完整浏览器回归应按 CI 配置 `DECKLAB_TEST_TERMINAL_WORKER`，指向[构建流程](complete-build.md)生成的终端组件。

Linux 还可单独验证跨进程恢复。配置 `DECKLAB_TEST_NATIVE_GATEWAY` 为本次构建的工位网关绝对路径，在仓库根目录运行下列测试。采集器仅连接临时目录里的伪串口，模拟板在 Web 进程退出后送回命令结果。测试重启 Web，用原授权查回执、检查重复请求没有第二次串口写入、验证旧租约凭证不可用，并取消单独的终端等待。随后在另一项等待中强制结束测试 Web 进程，验证重启后丢失 Worker 的任务转为 `failed`，已完成和已取消的任务保持原终态。

第二项测试使用临时的 USB 执行器、伪串口和本地模拟控制器。它核对存储预览、表单授权、重复确认、写入进度、写入时拒绝取消和重启、旧答案失效及拒绝新表单时的安全取消。第三项在命令发出后强制结束临时采集器。两个服务重启后，任务返回 `completed` 和 `result.isError=true`，原回执保留 `state=interrupted` 与 `outcome=unknown`。重试不会重新发送命令。

```bash
PYTHONPATH=tests python3 -m unittest -v \
  test_native_station_web.NativeWebTests.test_mcp_tasks_restore_after_web_restart \
  test_native_station_web.NativeWebTests.test_mcp_tasks_storage_selection \
  test_native_station_web.NativeWebTests.test_mcp_tasks_interrupted_collector_does_not_replay
```

Go 测试从工位模块运行。

```bash
cd native/mcp-gateway
go test -p=1 ./...
go test -race ./internal/mcptasks
go test -p=1 -timeout=15m -tags decklab_registry_slice -modfile=registry-slice.mod ./...
go test -p=1 -race -count=1 -tags decklab_registry_slice -modfile=registry-slice.mod \
  -run '^TestNativeTasks|^TestMCP|^TestFlashCancel|^TestStorageWrite|^TestExecutorCancel' \
  . ./internal/stationaccess ./internal/stationapi ./internal/stationcore ./internal/stationflash
DECKLAB_TEST_MCP_LONG=1 go test -p=1 -count=1 -timeout=13m \
  -tags decklab_registry_slice -modfile=registry-slice.mod -run '^TestNativeTasksWallClock$' -v .
```

长测并行运行 10、61、601 秒的模拟工作，使用真实时钟，经鉴权的 MCP 请求及 SQLite 保存句柄，中途重开 Web 和数据库，检查普通工具响应与提交次数。测试不会启动真实采集器。`TestNativeTasksDemo` 在 DEMO 采集器上核对原回执、重复提交、重启和会话。`TestCasePlanFlash`、`TestFlashCancelAtStorageDispatch` 等使用模拟 USB 执行器。`TestExecutorCancelProcessTree` 在支持的平台检查本地父子进程清理。

[协议示例与 Schema 验证](mcp-task-rpc.md#从源码复验)和[客户端复测](mcp-task-clients.md#从源码复测)提供单独的复现步骤。CLI 测试使用本地模拟模型，Windows 交叉构建只说明能够编译。真实 USB、板卡断电恢复、Windows 进程树运行效果、在线模型和客户端全部交互界面需要在具备相应条件时单独验收。
