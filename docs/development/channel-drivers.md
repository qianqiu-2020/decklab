# 接入新的设备通路

一次接入分两部分。驱动负责和对端说同一种协议，采集器负责核对接线、授权、占用和调用记录。驱动只实现声明过的动作。网页和 MCP 读取同一份动作清单，无须为每种探头新增一套工具。

假设同一只 JTAG 探头可通过两种适配程序使用。给每种协议一个不同的 `id`，两者填写相同的 `resource`。选择独占后，通过其中一个入口打开的会话会占住这只探头，另一个入口也会显示忙碌。

## 离线试运行

源码里的模拟驱动 `native/mcp-gateway/examples/channel-probe` 只读写标准输入和输出。`rsp` 与 `cmsis-dap` 是模拟协议名。示例不会打开 USB、启动调试服务器或访问实板。

在仓库根目录运行以下命令。Linux 和 macOS 可直接执行。Windows 构建时将文件名改成 `channel-probe.exe`。

```sh
cd native/mcp-gateway
go build -o ./channel-probe ./examples/channel-probe
chmod 0755 ./channel-probe
echo '{"jsonrpc":"2.0","id":1,"method":"link.describe","params":{"version":1}}' | ./channel-probe -protocol rsp
```

预期返回 `type=debug`、`protocol=rsp`、`actions=["status"]` 和探头身份。若要在隔离工位中联调，将程序放进可信目录，把下面两处路径换成本机绝对路径。

```json
{
  "version": 1,
  "channels": [
    {
      "id": "probe_rsp", "label": "模拟探头 · RSP",
      "type": "debug", "protocol": "rsp", "resource": "probe-1",
      "mode": "exclusive", "board_policy": "respect",
      "binding": "manual", "display": "device",
      "allow_agent": true,
      "argv": ["/opt/decklab-tools/channel-probe", "-protocol", "rsp"],
      "actions": [{"id": "status", "label": "读取模拟状态"}]
    },
    {
      "id": "probe_dap", "label": "模拟探头 · CMSIS-DAP",
      "type": "debug", "protocol": "cmsis-dap", "resource": "probe-1",
      "mode": "exclusive", "board_policy": "respect",
      "binding": "manual", "display": "device",
      "allow_agent": true,
      "argv": ["/opt/decklab-tools/channel-probe", "-protocol", "cmsis-dap"],
      "actions": [{"id": "status", "label": "读取模拟状态"}]
    }
  ]
}
```

1. 将配置保存在独立的本机管理目录，给采集器进程设置 `DECKLAB_CHANNEL_PLUGINS` 为配置文件的绝对路径。未设置时不加载驱动。采集器启动时读取配置，更换程序或配置后，在工位空闲时重启采集器。
2. 主用户把任一入口绑定到工位已登记的开发板或当前处于接口模式的连接。两个协议共用绑定。需要独立演示时，将两项都改成 `binding=standalone`、`display=station`、`board_policy=independent`，可跳过绑定。
3. 打开 RSP 会话，连续两次执行 `status`。返回的 `simulated` 为 `true`，`calls` 从 1 变为 2。此时 CMSIS-DAP 应被同一资源的独占阻止。关闭 RSP，再打开 CMSIS-DAP，计数从 1 重新开始。

示例还支持 `-resource probe-1`、`-generation g1`、`-serial BOARD-ONE`、`-usb-path 2-3.1`。模拟自动识别时，将两个入口一起改为 `auto`，驱动参数传相同的测试板号。默认省略板号和 USB 路径。在工位上声明 USB 路径会触发宿主枚举核对，纯离线演示请省略它。

## 配置约束

驱动以采集器账户运行，能访问该账户可用的设备和文件。只安装经过审查的本机程序。配置、程序和它们的父目录不可由普通客户端或上传接口修改。Linux 和 macOS 要求配置文件由采集器账户持有，组和其他用户无权访问，建议权限 `0600`。程序应可执行，禁止组写、其他用户写和 setuid、setgid 位，建议权限 `0755`。Windows 使用受限 ACL 和本地 `.exe`。配置文件和可执行文件均拒绝符号链接。

| 字段 | 规则 |
| --- | --- |
| `id`、`type`、`protocol` | 小写字母开头，后续允许小写字母、数字、下划线和连字符，最多 48 个字符。通路 ID 全站唯一，内置名称保留。 |
| `resource` | 工位内稳定的物理设备及接口标识，最多 96 个字符，允许小写字母、数字、`_.:-`，首字符为字母或数字。换协议、进程、串口号或网络地址时保持不变。 |
| `mode`、`board_policy` | `exclusive` 独占，`shared` 仅用于驱动能安全并发的设备。`respect` 服从整板占用，`independent` 用于能独立操作的设备。 |
| `conflicts` | 可选。填写其他通路 ID 或 `serial`、`adb`、`ssh`、`flash`、`control`、`desktop`。扩展通路之间的冲突在两个方向和所有协议别名上生效。 |
| `binding`、`serial` | `manual` 可预填板号，也可留空后在网页绑定。`auto` 要求驱动报告真实可核对的板号。`standalone` 要求独立运行、在工位展示且不带板号。 |
| `display`、`allow_agent` | `device` 在设备展示，`station` 在工位展示。Agent 默认关闭。开启后仍核对调用者权限，独立设备只允许主用户及其本人授权的 Agent。 |
| `argv`、`timeout_ms` | 最多 64 项，第一个参数是绝对程序路径。采集器直接启动并只保留必要环境变量。握手或单次收发默认 3000 毫秒，可设 100–60000 毫秒。 |
| `actions` | 1–64 个动作，每项有 `id`、`label` 和可选 `params`。每个动作最多 16 个参数。参数名和动作 ID 遵循通路 ID 字符规则。 |

同一资源的 `mode`、`board_policy`、`binding` 和初始板号必须一致。配置上限 512 KiB、128 个通路，拒绝重复键和未知字段。`revision` 由工位生成，接线更改后重新查询。

### 让探头独占，串口仍可用

例如，希望两个人能同时看串口日志，但同一时间只有一个人能调试，调试期间还要防止复位和刷机。把上面两个协议入口都改为以下配置，保留相同的 `resource`。

```json
{
  "mode": "exclusive",
  "board_policy": "independent",
  "conflicts": ["flash", "control"],
  "binding": "manual",
  "display": "device"
}
```

这里的独占只针对同一只探头。普通工位的整板预约可以和它并存，刷机、板控与调试互相阻止。如果预约者必须独享调试权，改用 `respect`，它同时阻止冲突的整板预约、刷机和板控。两种策略都要遵守中心分配、换板和权限检查。

在板卡模式下手动选板号，或让支持识别的驱动用 `auto` 核对板号。在接口模式下手动选当前接线，换目标后必须重新核对连接。仅凭 USB 口位置不能自动认板。

### 操作参数

每个参数可声明 `required: true`。布尔值用 `{"type":"boolean"}`，整数必须限定上下界，如 `{"type":"integer","min":0,"max":7}`。整数和返回的数字绝对值不得超过 `2^53 - 1`。字符串限 1–32 个固定选项，如 `{"type":"string","enum":["core0","core1"]}`，每项 1–128 个字符，以字母或数字开头，可包含 `_.:-`。禁止把自由命令、凭据或目标路径作为动作参数。

## 驱动协议 v1

每帧是一行以换行符结束的 UTF-8 JSON-RPC 2.0，含换行最多 16 KiB。每个进程的整数 `id` 从 1 开始递增，响应原样回传，按顺序一问一答。标准输出只能发送协议帧。错误信息和标准错误不会直接展示给调用者。

| 方法 | 请求 `params` | 响应 `result` |
| --- | --- | --- |
| `link.describe` | `{"version":1}` | `{"version":1,"type":"debug","protocol":"rsp","actions":["status"],"identity":{"resource":"probe-1","generation":"g1"}}` |
| `link.open` | `session_id`、`identity` | `{"identity":{"resource":"probe-1","generation":"g1"}}` |
| `link.call` | `session_id`、`identity`、`request_id`、`action`、`params` | `{"identity":{"resource":"probe-1","generation":"g1"},"output":{"simulated":true,"protocol":"rsp","calls":1}}` |
| `link.close` | `session_id` | `{"closed":true}`，释放句柄并退出。 |

- **发现**。单独的进程只收到 `link.describe`。它应只读观察当前连接，避免抢占控制接口。动作集合、类型和协议必须与配置完全一致。
- **打开**。新进程先描述再打开，持有同一实际句柄。每次调用和续期前，采集器在这个进程上重复 `link.describe`。驱动须重新核对当前连接，不能只回显缓存或请求中的身份。
- **身份**。`resource` 用于互斥，`generation` 是本次物理连接代次。同一次连接在发现、打开、重复核对之间须保持稳定，拔插、换目标或重连后必须变化。代次使用 1–128 个字母、数字、`_.:-`，以字母或数字开头。可附 `serial` 和 `usb_path`。接口模式按当前连接核对，忽略板号。USB 路径应为 `2-3.1` 这样的拓扑位置，工位另行核对本次枚举实例。
- **执行**。驱动在动作生效前再次核对目标，变化时拒绝执行。操作 `request_id` 是 8–100 位字母、数字、下划线或连字符，与帧 `id` 分开。返回的 `output` 只允许最多 32 个具名标量，每项为布尔值、有限数字或最多 128 个可打印字符。不要回传原始输出、密钥、日志或命令行。
- **退出**。超时、断线、异常响应或身份变化会结束会话。驱动必须在输入结束时退出，不得脱离进程组或启动常驻服务。采集器会清理整个进程组，Windows 使用 Job Object。若无法确认停止，工位保留恢复占用，核实进程已结束后再解除。

## 从 MCP 使用

先调用 `list_channels`，照抄当前通路的 `revision`、`generation` 和绑定信息给 `open_channel`。保存返回的 `session_id`，通过 `call_channel` 选择 `operation=status`，需要继续时用 `renew_channel`，结束后用 `close_channel`。若未收到回执，使用原 `request_id` 查询 `get_channel_request`，核实结果后再决定下一步。详见 [MCP 工具参考](../modules/mcp.md)。
