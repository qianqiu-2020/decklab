# 平台通过 HTTP 接入 DeckLab

测试平台、开发工作台或机柜服务通过工位的 HTTP API 提交任务、查询回执。
工位的 Web 服务负责认证和转发，同机采集器持有串口并执行任务。平台只需连接 Web 入口。
原平台继续管理设备业务 ID、任务、用例、重试策略和最终验收；DeckLab 保存执行与原始证据。
这份接口支持单 collector 的执行占用，`cross_platform_exclusive=false`；
BMC、其他工作台等旁路写入口仍须遵守原平台的分配和维护约定。

## 协商和设备映射

先 `GET /api/capabilities`，检查 `api_version=1`、
`contract.name="decklab-execution"` 和 `contract.revision=1`。按 `tasks.submission` 选择提交入口。
核对 `tasks.request_dedup` 声明持久去重，`kinds` 包含当前动作，再确认
`tasks.request_lookup` 支持按原请求查询，`tasks.outcome` 提供独立的物理结果。
能力缺失时停止提交。可参考[原生客户端的校验和回查逻辑](https://github.com/qianqiu-2020/decklab/blob/main/native/mcp-gateway/internal/stationapi/endpoint.go)。增加的响应字段可忽略；
不认识的物理结果按 `unknown` 处理。全局能力不证明某块板支持该动作，仍需查询
`/api/hardware` 或 `/api/flash-capabilities`。

平台保存原业务设备 ID 到已核实 `serial`、`connection_id` 的映射，示例见
[`platform-device.json`](../../examples/platform-device.json)。不要把 IP、COM/tty、标签或首个在线口
当作永久板号。调用 `GET /api/devices`，核对 `info.identity_status`、实物和接线。
仅在序列号与连接代次都精确匹配且目标唯一时使用该行的 `key`。
连接变化时停止操作，重新核实映射。候选软件编号不能未经核实就升级为平台永久身份。

地址和令牌来自平台配置，令牌放 `Authorization: Bearer …`，不放 URL 或日志。
平台执行者应使用独立的 Agent 授权；服务端固定其 actor。`actor` 自报名称不能代替认证。
原请求查询必须使用原凭据和原 actor 范围，不能用新账号猜测其他执行者的请求。
主访问身份通过 `lookup_actor` 查询其先前 POST 保存的 actor，原生 CLI 自动填写；
Agent 授权始终由服务端固定 actor，不接受此参数扩大范围。

## 先占用，再执行

平台调度、刷机和需要稳定系统状态的测试使用整板占用。直连调试可按[命令通路预约协议](../reference/http-api.md#command-channel-leases)分别申请串口、ADB 或 SSH。串口只允许一个写入者，ADB 和 SSH 每个通路都允许多个独立会话。只读观察不需要申请。查询整板是否空闲要同时检查 `input_owner` 和 `channel_owners`，提交时由采集器再次核对。通路预约绑定原连接，不能在换线或采集器重启后沿用。

板级占用复用 `POST /api/input-claim`，字段为 `scope:"board"`、`ttl:30..3600`，
以及正常的 `key/serial/connection_id`。响应包括公开 `input_owner` 和一次返回的私密
`execution_lease={id,generation,token}`。`generation` 是正整数。
例如，平台对当前已核实的连接提交以下 JSON。把三个设备字段替换为同一次查询的结果。

```json
{
  "scope": "board",
  "ttl": 300,
  "key": "example-board-key",
  "serial": "BOARD-EXAMPLE",
  "connection_id": "replace-with-current-verified-connection-id"
}
```

平台只在当前执行进程内保管证明。后续写请求把完整的 `execution_lease` 放在 JSON 顶层，
不要记录 token、带证明的原始请求或占用回执。使用资源中心分配时，由中心管理占用、续期和释放。

公开查询为 `GET /api/input-owner?key=…`，保留 `input_owner`、
`execution_scope:"collector"`、`cross_platform_exclusive:false`。
续期走 `POST /api/input-renew`，携带 `execution_lease` 与 `ttl`；
释放走 `POST /api/input-release`，携带 `scope:"board"` 与同一证明。
这些后续租约请求按板号和证明校验，不携带已过时的 UART 连接代次。
活动任务结束后才能释放。采集器正常重启，首次扫描能[核实原串口与板卡](device-identity.md)，且没有任务中断或恢复占用时，原租约保持原代次和到期时间。请用原证明续期或释放，发送新操作前重新查询连接编号。
直连工位预约到期后，旧证明立即失效。原采集器在同一连接上核实无冲突的任务、传输或恢复占用时，自动归还该预约。等待核实时可能短暂显示 `recovery`。
中心分配由中心处理。授权撤销、采集器异常退出或交接核对失败时，保留恢复保护。
只有独立确认原执行已停止后，才可携带 `process_stopped_confirmed: true` 和非空 `reason`
执行恢复释放。证明已丢失时，由工位管理员或有权维护该板的用户按公开占用代次
`expected_generation` 人工恢复。只读查询无法找回 token。

**申请占用不支持 `request_id` 去重。** 如未收到占用回执，先查 `input_owner`，
保留现场并联系有权恢复的人员，不能自动再次申请。续期或释放回执丢失时也要保留原证明，
先核查当前状态。长任务在到期前续期。

## 一个业务尝试对应一个稳定请求 ID

原平台在发送前保存 8–100 字符的 `request_id`（字母、数字、下划线、连字符），
例如由 `jobId/attemptId/stepId` 的稳定摘要产生。新业务尝试才用新 ID。
同 actor、同 ID、同规范输入返回原任务；同 ID 改输入返回 HTTP 409。
请求 ID 不是设备租约，也不能扩大令牌权限。

对 `/api/task-start` 支持的动作，平台先保存请求 ID，再只发送一次 POST。
例如识别任务使用 `kind: "identify"`，同时提交 `request_id`、已核实的
`key`、`serial`、`connection_id` 及当前板级占用的 `execution_lease`。
如果连接中断、请求超时或收到 HTTP 5xx，只执行 `GET /api/task?request_id=…` 回查原操作。
设备级授权应同时传入目标 `key`。查询失败或尚未找到时保留原 ID 和占用。
404 只说明当前权限范围内未查到，不能据此判定板端没有执行。
任务 ID 已知时也可 `GET /api/task?id=…`。查询、取消和重新提交是不同动作。

下面的原生 CLI 示例适用于有权执行识别且没有其他占用的板卡。示例中的首次提交会实际操作板卡。
如果平台已经申请了占用，应继续用持有证明的进程执行。Windows 请在安装目录把
`decklabctl` 替换为 `.\decklabctl.cmd`。

```sh
decklabctl --device BOARD_SERIAL task-start identify --request-id platform-attempt-001
decklabctl --device BOARD_SERIAL task-request platform-attempt-001
```

文件暂存、刷机预览和执行继续使用已有 API。提交整包／分区刷写前先生成固定预览，
传 `plan_id`、`binding_revision`、稳定 `request_id`；布局变化时重新预览，
不能复用旧 ID 改写输入。不要把任意 shell 命令塞进硬件任务，也不把退出 0 当内容验证。

## 结果、取消和撤销分别读取

任务顶层 `state` 描述 queued/running/completed/failed/cancelled/interrupted；
`outcome` 描述物理证据，二者独立：

| outcome | 调用方可以采用的结论 |
|---|---|
| `not-issued` | 尚无操作已发出的证据 |
| `issued` | 已发出，尚无确定确认；不能直接重放 |
| `acknowledged` | 请求／命令获得确认，不等于板卡启动或内容验证 |
| `observed` | 已观察到目标状态；继续检查业务所需证据 |
| `verified` | 执行器给出了其能力范围内的验证证据；仍不是整个测试计划通过 |
| `unknown` | 最终物理结果未知；观察原操作，保留恢复占用 |

调用方遇到未识别的 `outcome` 应按 `unknown` 处理。
读取原始 `task.result`、刷写 write/verify/boot 分项和事件／日志，不只读取 `state`。
任务 `completed` 不自动变成 `verified`；取消请求成功也不证明原进程已经停止。
调用 `POST /api/task-cancel` 后继续查询原任务；不在 HTTP 超时的异常清理里自动复位或释放。

去重范围是能力清单列出的后台任务。原始终端输入、尺寸调整及现有 `execute_command` 交互辅助
不提供持久请求去重；它们仍遵守执行占用。命令辅助返回 `sent/completed/exit_code/may_still_be_running`，
不确定时保留原会话与输出游标，不能把任意 shell 命令当作可重试 RPC。edge 接入这类操作时
须沿用自身命令 ID 与输出关联，不能在传输层自动重发。

主访问身份可通过 `POST /api/agent-revoke` 撤销指定授权。
返回的 `ok:true` 表示本地已持久撤销并阻止新请求；
`sessions_closed:false,revocation_pending:true` 表示后端停止未确认，继续保留占用。
只有匹配 `revocation_generation` 的后端确认才得到 `sessions_closed:true`。
重复撤销同一授权 ID 复用同一代次；控制服务持久重试对账。
`GET /api/agent-grants` 的 `revocation_generation/backend_confirmed_generation` 可用于观察。
撤销不回滚已经发生的板卡改动。

## 示例和隔离合同测试

[`edge_task_lookup.go`](../../examples/edge_task_lookup.go) 使用 Go 标准 `net/http`，只做能力协商和
原请求 GET 回查，便于 edge 在丢回执后恢复观测，不引入新 SDK、MQTT 或调度器。
edge 的 `execute_node`、PC 用例和主机准备仍留在原 edge 宿主；首批委托板端命令、
串口、刷机和电源，不能把整个 CommandRunner 无差别转到另一台主机。

在开发者 Linux 电脑或隔离 CI 中，从源码根目录执行以下命令，先编译只读示例，再运行原生合同测试。

```sh
go test examples/edge_task_lookup.go
cd native/mcp-gateway
go test ./internal/stationapi ./internal/stationcli
go test -modfile=registry-slice.mod -tags=decklab_registry_slice ./internal/stationcore ./internal/stationweb \
    -run 'Test(CoreExecutionLease|TaskGrantLookup|MemberBoundsAndDurableGrantRevocation)'
```

这些测试使用模拟接口、临时数据库和隔离的终端夹具，覆盖单次提交、按原 ID 回查、
执行占用、设备授权和撤销。平台正式接入时仍需核对实际接线、授权和原始执行证据。

## 团队用例与测试工位

TitanX 使用[个人设备接入](titanx-workbench.md)。执行器通过本机工位接口操作板卡，平台管理用例和调度。板号、槽位、上位机脚本和逐轮回执的对应关系见 [TitanX 接入指南](titanx-integration.md)。
