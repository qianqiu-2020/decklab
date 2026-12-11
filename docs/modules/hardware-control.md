# 硬件控制与接线

DeckLab 可以通过控制器给指定板卡发送复位或进入下载模式的请求。串口用于观察板上的输出，刷机 USB 用于枚举和实际读写。三个连接应在同一板卡上核对后再登记。一个控制器可以有多个槽位，一个 DeckLab 控制机可以连接多个控制器和多条数据线。

在「系统配置 → 刷机与接线 → 初始化向导」打开接线示意。接好控制器、日志串口和刷机 USB 后，选择当前待识别串口和控制槽位。USB 串口控制器可直接选择槽位，使用 Home Assistant 时先检测控制器和读取槽位。点「进入下载模式并识别」后，页面显示读到的板号、原串口和可用的刷机 USB 位置。保存本块接线后，向导保留已保存的板卡并刷新串口列表，再选择下一块。已有序列号的板卡可从同一页编辑原有接线。 [内部工位初始化](fleet.md#内部工位首次安装)

## 绑定 Home Assistant 工位

1. 接好板卡的串口、刷机 USB 和控制线。进入「工位接线」，填写 Home Assistant 地址和一个可读取设备清单的访问令牌，再点「检测控制器」。
2. 选定控制器，使用拥有该控制器操作权限的账号令牌读取槽位，再保存接线。同一个 Home Assistant 地址可以为不同控制器保存不同令牌。已保存的令牌可以留空沿用。按控制器上的原编号确定槽位。更换仍在线的板卡时，使用该设备的「换板」入口。
3. 在空槽位或待确认槽位用「进入下载模式并识别」。控制机发送这一个槽位的请求，随后核对新出现的 USB 连接和板卡身份。身份不明确时，按接线人工选目标，保存关联前复核序列号。
4. 设置后，从板卡页打开「电源与启动」，用循环箭头复位板卡，用 USB 设备图标让板卡进入下载模式。图标可悬停查看动作名称。控制器支持上电和断电时也会显示对应图标。

访问凭据保存在控制机。Home Assistant 显示的实体清单可以包含其他人管理的控制器，实际控制权限由 Home Assistant 在执行时校验。是否已重启以板上串口和 USB 枚举为准。若控制器已接管下载模式条件，直接使用已绑定的「进入下载模式」动作。设备更换后的重新绑定见 [设备身份](device-identity.md)。

网页保存的独立控制器令牌会写到数据目录的 `web-settings.json.ha-scopes`，备份工位时与 `web-settings.json` 一并保留。回退到只支持单令牌的采集器时，使用分控制器令牌的 Home Assistant 地址暂时停用网络板控，其他地址的原有接线仍有效。重新安装支持独立令牌的版本后，原接线恢复。回退期间请在新版工位再次运行后再修改这些地址的接线。若通过 `DECKLAB_HARDWARE` 直接维护原始配置，回退前请保留新版文件并切换到旧版可读取的配置。

启用 Go 注册库的工位保存接线前会核对涉及的板卡身份、任务和执行占用。保存沿用原工位配置文件和版本校验，采集器应用新接线后才继续受理新的执行占用。首次接线时，工位核对控制器确认后新出现的 USB 连接，要求加载前和读取板载身份前的独立回显都来自选中的串口。核对失败会保留原任务。若控制器已确认且 USB 识别过程已结束，工位释放槽位占用，可以从正确的目标板串口重新识别。若执行状态或 USB 读端清理仍待确认，从占用提示打开原任务，检查板卡状态与执行进程。确认停止后，管理员可以在原任务详情释放控制槽位。

检测控制器和操作前的重新核对均由 Go 工位进程读取 Home Assistant 注册表。采集器根据清单核对槽位与实体的对应关系。Go 再读取该实体状态，等采集器记录已发出后，向同一实体发送一次控制请求。控制器可能先确认请求，工位再从串口和 USB 核对实际结果。旧工位进程使用原来的 Home Assistant 客户端。

使用主访问身份连接远程 MCP 时，可以读取同一份接线、修改槽位绑定并启动待识别板卡的核对任务。网页和 MCP 都交给工位校验接线版本和设备连接，并按原任务编号查看结果。[MCP 工位接线](mcp.md#工位接线)

## 使用外部控制器

管理员可在硬件配置的 `boards` 中，按板卡序列号和动作名指定一个外部程序。`argv` 的第一项填写可执行文件的绝对路径。其余参数可使用固定值或三个替换字段。`{serial}` 是板卡序列号，`{device}` 是当前串口设备名，`{port}` 是采集器记录的串口连接位置。后两项需要板卡当前有串口连接。如果程序需要动作名或控制器槽号，将它们作为固定参数写入对应动作的 `argv`。

工位在任务记录中保存请求编号、执行者和结果。外部程序以退出码 0 表示已完成这次控制请求。需要让获授权的 Agent 调用时，在该动作上设置 `allow_agent`。配置示例见[本机控制](../../examples/hardware.json)、[BMC 控制](../../examples/hardware-bmc.json)和 [Home Assistant 适配器](../../examples/home_assistant_control.py)。

控制机检查执行者权限、目标板身份和维护占用，再调用适配器。适配器可返回控制信号已接受、执行失败或结果未知。控制机用新的串口或 USB 状态独立判断实际效果。

操作后可从提示或后台任务打开「任务详情」，查看控制方式、当时的控制器槽位和回执。复位等单独控制动作的回执表示控制器确认。工位首次配对时，任务继续等待新 USB 并核对其串口关联；只有读到相符的板卡身份才记录为已观察到结果。

使用 Go 工位任务管理时，单独的控制动作在现有任务库中预留板卡，记录发出后才调用控制器。同一编号可查询原任务。控制器回执丢失或清理未确认时，任务保留板卡占用。工位重启后，主访问用户可从该任务核对现场并确认恢复。

## 安装独立板控驱动

1. 将可信的驱动程序安装到工位上由管理员维护的位置。程序以工位服务账户运行，仅在收到执行请求后操作硬件。可单独安装 [Go Modbus 驱动](#单独构建和安装-go-modbus-驱动)，它在 Linux 和 Windows 直接打开本地串口，并只为带硬件定时回弹的槽位提供复位。驱动的运行只需要一个可执行文件。也可用 [Python 示例](../../examples/modbus_control_driver.py)参考协议。
2. 保存驱动清单 `manifest.json`。`argv` 的首项是可执行文件绝对路径，后续参数由管理员固定。可用 Go、Rust 或 Python 编写驱动。清单示例适用于 Linux，在 Windows 使用实际的 `decklab-modbus-driver.exe` 绝对路径。

   ```json
   {
     "protocol": 1,
     "id": "modbus-relay",
     "platforms": ["linux", "windows"],
     "actions": ["reset"],
     "argv": ["/opt/decklab-driver/decklab-modbus-driver", "--controller", "relay-a"]
   }
   ```

3. 在 `DECKLAB_HARDWARE` 指定的硬件配置里，按板卡序列号填写 `boards.<serial>.control`。应用硬件配置后，从板卡的「电源与启动」验证动作。外部 Agent 使用原板卡授权和 MCP `start_task`，任务类型如 `hardware-reset`，另需为该绑定启用 `allow_agent`。

   ```json
   {
     "provider": "external",
     "manifest": "/opt/decklab-driver/manifest.json",
     "controller": "relay-a",
     "port": "/dev/serial/by-id/usb-example-relay",
     "slot": 2,
     "actions": ["reset"],
     "timeout": 30,
     "allow_agent": false
   }
   ```

`port` 可用于专用串口，例如 Windows 的 `COM12`。工位从板卡串口发现中排除该端口，同一物理口的动作依次执行。网络控制器可省略 `port`，同一驱动和控制器名称下的槽位依次执行。一个槽位归属一块板。动作在 `power-on`、`power-off`、`wake`、`reset`、`enter-download` 中选择，并且要在驱动清单中声明。

### 四槽位 ESPHome 控制器

Windows 通过 COM 口关联的 USB 描述符筛选控制器，Linux 则从串口设备追溯其 USB 设备。首次识别可通过只读的 `help` 核对固件。识别后，可从控制板页的「绑定控制槽位」保存本地编号，再选择被控板和槽位。也可从被控板的「电源与启动 → 工位接线」打开。编号随控制板的 USB 序列号保存，换 USB 口或 COM 号后仍可识别。被控板需有已核实的板卡序列号。

槽位 0–3 支持复位和进入下载模式，只有槽位 0 支持电源按键。唤醒按 1 秒，开机按 3 秒，长按关机按 8 秒。操作前 DeckLab 读取控制器的 `status` 来确认协议。控制器可以省略输入回显，动作完成后会返回对应回执，例如 `ok: power 0 8.0s`。任务记录分别显示命令已写入和控制器已确认。实际唤醒、复位或开关机可通过板卡日志核对。进入下载模式后，用 USB 枚举的刷机设备确认模式切换，此时板卡串口可以静默。

板卡同时保存了 USB 串口接线和 Home Assistant 网络接线时，DeckLab 优先用串口。串口动作尚未发送且控制器不可用时，DeckLab 使用同一板卡在 Home Assistant 上已绑定的槽位，沿用该接线的权限。「电源与启动」的按钮下方显示该动作配置的通路。执行回执确认所用通路后，弹窗状态和任务详情会显示它。动作结果未知时，弹窗保留已记录的通路和原任务入口。DeckLab 识别 `board_N_reset`、`board_N_fastboot_mode`，以及槽位 0 的 `board_0_power_on` 和 `board_0_power_off`。槽位 0 也支持同一控制器下成对注册的 `board_0_power_key` 按钮和 `board_0_power_key_duration` 时长设置。DeckLab 按请求设定并读回 1、3 或 8 秒，再按一次电源键。已开始写串口或结果未知时，先查看原任务和板卡状态再决定是否重试。

在「系统配置 → 插件市场」可安装同版 ESPHome 板控或 Modbus 驱动。Web 和采集器分别部署时，Web 将请求转交给采集节点，由采集节点按自己的版本和发行渠道下载并校验。安装完成后，把页面显示的采集节点清单路径填到该节点外置板控配置的 `manifest` 字段，再配置实际槽位和控制串口。Linux 填控制器的 `/dev/serial/by-id/` 链接，Windows 填对应 COM 口。应用之前按接线核对控制器、槽位和板卡序列号。USB 控制串口由外置驱动独占，板卡自己的日志串口继续由采集器读取。

```json
{
  "boards": {
    "EXAMPLE-BOARD-SERIAL": {
      "control": {
        "provider": "external",
        "manifest": "/opt/decklab-driver/esphome/manifest.json",
        "controller": "controller-a",
        "port": "/dev/serial/by-id/usb-example-controller",
        "slot": 0,
        "actions": ["reset"]
      }
    }
  }
}
```

`controller` 要与驱动清单 `argv` 里的 `--controller` 值一致。为同一次动作选择一种连接方式。由 Home Assistant 切换到 USB 串口前，先在「工位接线」解除该槽位与板卡的绑定，再应用 USB 配置。复位动作有独立的任务与回执。串口 `status` 用于确认控制器协议，复位后的板卡状态从板卡日志确认。若回执丢失，先查原任务和板卡状态，再发下一次动作。

安装步骤参见 [ESPHome 板控驱动说明](../../packaging/esphome-board-driver/README.md)。

#### Windows 串口接线与无动作核对

1. 在设备管理器分别核对控制器的 USB 串口和目标板的日志串口。以下示例使用控制器 `COM12` 和目标板 `COM13`。按实际接线确认控制器的槽号，并从目标板档案取得已核实的板卡序列号。
2. 将同版本独立驱动放到管理员维护的位置。把包里的 `manifest.example.json` 复制为 `manifest.json`，将 `argv` 改为 `["C:\\ProgramData\\DeckLab\\drivers\\esphome\\decklab-esphome-board-driver.exe", "--controller", "controller-a"]`。在工位的 PowerShell 中可以先核对驱动声明。下面只发送 `driver.describe`，收到回复后结束标准输入，驱动不会打开串口。

   ```powershell
   '{"jsonrpc":"2.0","id":"describe","method":"driver.describe","params":{"protocol":1}}' |
     & 'C:\ProgramData\DeckLab\drivers\esphome\decklab-esphome-board-driver.exe' --controller controller-a
   ```

   默认配置返回 `id: "esphome-board"`、协议 `1` 和动作 `reset`。明确配置四槽位固件的 `--profile four-slot` 时，也会声明进入下载模式和电源动作。驱动使用 `status` 核对协议。
3. 以主访问身份打开「系统配置 → 刷机与接线 → 高级刷机设置 → 硬件动作（JSON）」。沿用上面的配置结构，在原有 `boards` 下添加或更新目标板的 `control`，保留其余配置。`manifest` 填 `C:\\ProgramData\\DeckLab\\drivers\\esphome\\manifest.json`，`port` 填控制器的 `COM12`。目标板 `COM13` 仍是日志口。
4. 点「查看改动」和「保存配置」，等工位空闲后重启并应用。回到设备列表确认 `COM12` 已退出板卡发现，目标板仍以原序列号保留并继续采集 `COM13`。打开「电源与启动」确认有复位动作即可结束这次接线核对。实际按下复位是后续独立的硬件验收。

### 单独构建和安装 Go Modbus 驱动

从对应版本附件下载 Linux 的 `decklab-modbus-driver-<版本>-linux-amd64.tar.gz` 或 Windows 的 `decklab-modbus-driver-<版本>-windows-amd64.zip`，按该版本的 `SHA256SUMS.txt` 核对摘要。源码构建使用 `python3 tools/build_modbus_driver.py --output dist`，在本机安装项目指定的 Go 工具链即可生成两个平台的包。

把解压后的可执行文件复制到清单中的位置即可启用，工位无需安装 Go 或 Python，也无需重装 DeckLab。通过 `--controller` 指定与板卡绑定一致的控制器名，`--unit` 和 `--baud` 默认分别为 1 和 9600，串口使用 8N1。收到正常 Modbus 回显后，任务记录驱动回执 ID。控制器接受指令后，可查板端启动日志验证实际复位。

### JSON-RPC 第 1 版

每次控制动作启动一个进程。双方用标准输入和输出交换 UTF-8 JSON-RPC 2.0 对象，每行最多 8 KiB。工位依次发送两次请求。

| 方法 | 参数 | 返回 |
| --- | --- | --- |
| `driver.describe` | `protocol: 1` | `protocol`、`id` 和 `actions`，应与清单一致 |
| `control.execute` | `protocol`、目标板 `serial`、`controller`、`slot`、`port` 和 `action` | `outcome: "acknowledged"`，可附 `receipt_id`，长度不超过 64 个字符 |

执行期间可发 `control.progress` 通知。`params` 包含该次请求的 `id`、递增整数 `done` 和固定整数 `total`，最多 16 条。驱动应校验控制器和槽位，再发硬件指令。回执仅使用供查找的 ID，凭据和原始硬件响应留在驱动端。随包的 Go 工位组件启动驱动并校验协议消息。采集器核对声明的能力与清单一致，再持久化发出记录并提交原请求。控制请求超时、驱动退出或回执无效时，DeckLab 保存结果未知，复核原任务后再决定后续动作。Windows 使用原生作业对象，Linux 使用独立进程组处理超时和取消。较早的工位组件继续使用原通讯实现。

## 通过 SpacemiT BMC 控制开发板

工位沿用 `bmc` 配置中的控制器地址、设备名、模块编号和 USB 端口。Go 工位进程登录后核对设备映射。采集器记录已发出后，才允许发送一次控制请求，登录令牌留在工位进程内。回执丢失时从原任务查结果。旧工位进程使用原 BMC 客户端。[配置示例](../../examples/hardware-bmc.json)

板卡控制面板和远程 MCP 的 `hardware_actions` 显示工位定期取得的单板观察结果与检查时间。观察只读取配置中这一台设备，通过认证响应判断 BMC 可达，随后核对设备名、模块编号和 USB 端口。清单匹配后显示管理服务报告的代理在线状态。真实电源状态需由设备另行提供。

## 只读接入 SpacemiT BMC

在硬件配置的 `boards.<板卡序列号>.control` 填写 `provider: "bmc"`、控制器地址、板名、模组号、ADB USB 位置和私有凭据文件路径。基于 [BMC 配置示例](../../examples/hardware-bmc.json) 设置 `observe_only: true` 并省略 `actions`。同一板卡不能再配置控制动作。凭据文件由工位服务账户读取，Linux 上使用 0600 权限。

工位从 BMC 的单板清单核对板名、模组、USB 位置和序列号。全部匹配后，工位可在没有本机串口的情况下创建只可查看的临时板卡档案。已有档案沿用原来的资料和权限。授权后的 Web 和 MCP 显示 BMC 可达性和清单中的代理状态。BMC 可能保留上次上报的序列号，板卡身份和电源状态仍需现场核实。

## 通过 Redfish 管理机柜服务器

管理员在工位的硬件配置中为每台服务器填写 BMC HTTPS 地址、Redfish ComputerSystem 的 `Id`、`UUID` 和该工位的凭据文件路径。纯管理网设备可用系统 UUID 作为 `boards` 中的键。凭据文件使用 `{"username":"…","password":"…"}` 格式，Linux 文件权限为 0600。URL 的主机名或 IP 必须与证书中的名称匹配。使用组织 CA 或经过管理员独立核实的自签证书时，可用 `ca_file` 指向 PEM 文件。完整字段见[双向核对服务器身份的配置示例](../../examples/hardware-redfish.json)。

对于没有系统 UUID 的机型，将 `system_uuid` 换成 `chassis_id`、`chassis_uuid` 和 `serial_number`。工位逐项核对系统与机箱的关联、机箱 UUID 和机器序列号，槽位换机后需重新登记。

若机柜只在每块计算模块的 Processor 资源提供独有、固定的资产序列号，可单独配置 `processor_id` 和 `processor_serial_number`。请先用资产记录核对序列号确实属于该计算模块。工位核对指定 ComputerSystem 的路径与 `Id`，再核对该系统下 Processor 的路径、`Id`、`ProcessorType`、`Status.State` 和资产序列号。处理器必须返回 `CPU` 和 `Enabled`。若关机时 BMC 报告 `Absent` 或省略序列号，该模块无法通过这项校验。工位在身份核对通过后才允许发出电源指令。换模块后需重新登记。

采集器在后台逐个核实已配置的系统并刷新电源状态。首次核实后设备会出现在列表中，即使它没有 USB 或串口、当前处于关机状态。接口的 `management.reachable` 表示 BMC 能访问且目标身份匹配，`management.power_state` 表示服务器电源状态。复位、上电、断电取配置允许与 BMC 声明支持的交集。每次操作前重新核对系统身份和允许的动作，沿用原板级占用和任务记录。收到异步受理回执后，实际电源状态可在后续采样中查看。

只通过 Redfish 接入的设备可以凭已核实的管理身份取得板级占用。工位不会为它登记虚拟串口。若后续发现管理身份变化，工位拒绝新的占用，已提交的控制任务在下发前也会重新核对实际目标。

随安装包提供的 Go 工位进程负责 Redfish 的 HTTPS 查询和电源控制。采集器先记录已下发，再授权工位进程向核实的目标发送一次请求。掉线后按原任务查询结果。缺少这项能力的旧工位进程继续使用原来的 Redfish 客户端。

设备尚未出现在列表中时，从「运行状态 → 管理控制器」查看最近一次探测。控制器证书无法验证、处理器缺失和目标身份无法核实分别显示。工位级 MCP 工具 `get_station_diagnostics` 返回相同的状态和检查时间。诊断报告用同一个摘要编号关联设备和管理目标。

## 只读观察 SpacemiT BMC 槽位

资产台账只授予观察权限时，在硬件配置的 `boards` 下以已核对的板卡序列号为键，填写 `control.provider: "bmc"`、控制器 URL、台账板名 `board`、`module_index`、`usb_port` 和 `credentials_file`。设置 `observe_only: true` 和 `actions: []`。凭据放在服务账户可读的私有 JSON 文件，Linux 权限为 0600。保存配置后应用采集器设置。

控制器返回的板名、槽位、USB 位置和序列号均匹配后，工位会登记一条观察档案。设备列表分别显示管理控制器是否可达、身份是否匹配以及板卡代理的在线状态。已有串口仍显示实际串口状态。仅观察的档案没有控制动作，不能通过它申请板卡占用、开通串口或执行复位。

## 多槽位串口继电器

支持通过独立串口使用 Modbus RTU 功能码 05 写单个线圈的控制器。每块板配置专用控制口、设备地址 `unit`（1–247）、继电器槽位 `slot`（从 1 开始）和允许的动作。每个动作的布尔值指定线圈通电或断电，按实际接线填写。默认串口参数为 9600、8N1，可通过 `serial` 设置 `baud`、`parity` 和 `stop_bits`。示例将两块板接到同一控制器的不同槽位。[双板配置示例](../../examples/hardware-serial-relay.json) · [Modbus 单线圈协议](https://www.modbus.org/docs/Modbus_Application_Protocol_V1_1b3.pdf#page=17)

Linux 建议填写控制器的 `/dev/serial/by-id/` 或 `by-path` 链接；Windows 填已核对的 COM 口，换控制器或重新分配 COM 号后复核。采集器会从板卡终端发现中排除该口。配置生效前若端口仍被串口终端占用，控制请求会拒绝发送。同一物理口的各槽位按次序收发。一个槽位只能绑定一块板。`allow_agent` 默认关闭，允许后 Agent 仍受板卡授权和占用校验。

支持此能力的 Go 工位进程负责打开专用串口、发送线圈指令和核对完整回显。采集器持久化发出记录后才允许传送指令，并等串口关闭后再处理同一物理口的下一项任务。旧工位进程继续使用原串口驱动。

写入会让线圈保持指定状态。需要短按复位键时，使用带硬件定时自动回弹的继电器槽位。使用关闭本地回显的串口适配器。完整的设备回显仅证明继电器接受了动作。超时、掉线或回显不符时，任务保存结果未知，须查原任务和板卡现场再决定后续操作。

## 槽位识别的接线诊断

「进入下载模式并识别」由 Go 工位组件登记任务时，任务结果会多一个 `diagnosis` 字段，说明这次识别停在哪一步。没有 Go 工位组件，或组件无法给出诊断时，任务照常完成或失败，只是没有这个字段。诊断只解释结果，不改变识别是否成功。

控制器确认后，采集器在一次 30 秒的等待里每 0.25 秒做两件事。第一件是扫描刷机 USB，看有没有新的下载设备。第二件是读取每根正在采集的板卡串口新收到的字节，判断有没有启动输出。控制器自己的串口和模拟设备不参与判断。读取只经过已有的设备缓冲，不新开读者、不改串口参数，也不往串口写字节。采集器自己写进日志的状态行不算启动输出。识别启动输出用的标记与 `get_board_stage` 相同：BootROM、SPL、U-Boot 和 Linux 的启动横幅，命令回显不算。

控制器确认时已经枚举的下载设备，可能来自复位前还在运行的固件。这类设备要保持同一次枚举 1.5 秒才会被读取。它若在此之前消失，就记为 `vanished-before-reset` 并忽略，等待继续。同一轮出现两个以上新下载设备时，识别停止并报告 `ambiguous-new-usb`，不会替人选一个。30 秒内没有新设备时报告 `no-new-usb`。

找到唯一的新下载设备后，执行器发出链路暗号。只有回显出现在原串口，并且板载 EEPROM 读到有效、不冲突的序列号时，采集器才绑定串口。序列号为空、为占位值、与其他板卡冲突或与板卡身份不一致时，任务失败且不绑定。回显来自另一根已识别的串口时，任务同样失败且不绑定，诊断给出 `echo-from-other-uart` 和那根串口的板号。

`diagnosis` 的主要字段：

| 字段 | 含义 |
|---|---|
| `code` | 稳定代码，见下表 |
| `severity` | `ok`、`warning` 或 `error` |
| `step` | 第一个失败的步骤；全部通过时为空 |
| `checks` | 按固定顺序列出 8 个步骤：`controller`、`control`、`boot-output`、`usb`、`loader`、`echo`、`identity`、`binding`。每步状态为 `ok`、`warn`、`fail`、`skip` 或 `pending` |
| `identity_status` | `confirmed`、`pending`、`empty`、`placeholder`、`unreadable`、`conflict`、`mismatch` 或 `not-read` |
| `serial` | 只在 `identity_status` 为 `confirmed` 时填写 |
| `uart_port`、`usb_path`、`target_id`、`target_generation` | 本次核对的串口和唯一被接受的 USB 目标 |
| `actions` | 建议的处理动作编号，例如 `check-usb-cable`、`check-reset-wire` |
| `rotation` | 回显来自另一根已识别串口时为 `{"from_serial": ...}`，否则为 `null` |

| 代码 | 级别 | 说明 |
|---|---|---|
| `ok` | ok | 全部步骤通过，已请求绑定 |
| `boot-output-unmarked` | warning | 串口有新输出但没有可识别的启动横幅 |
| `echo-from-other-uart` | warning | 链路暗号回显在另一根已识别的串口，未绑定 |
| `controller-offline`、`controller-not-acknowledged` | error | 控制器不在线，或没有确认下载模式请求 |
| `no-boot-output` | error | 没有新的启动输出，也没有被接受的新 USB 设备 |
| `no-new-usb`、`ambiguous-new-usb` | error | 没有新下载设备，或同时出现多个 |
| `loader-unavailable`、`loader-prepare-failed` | error | 临时加载器不可用或未能启动 |
| `uart-not-wired`、`uart-not-collected`、`uart-ambiguous` | error | 原串口没有回显、未在采集，或多根串口同时回显 |
| `eeprom-empty`、`eeprom-placeholder`、`eeprom-conflict`、`eeprom-i2c-failure`、`serial-mismatch` | error | 板载序列号不能用于绑定 |
| `executor-unavailable`、`uart-already-identified`、`cancelled`、`unknown` | error | 执行器缺少板载身份能力、串口已识别、任务被取消或无法归类 |

有启动输出但没有可识别的横幅时，报 `boot-output-unmarked` 警告。没有任何启动输出、也没有已接受的 USB 设备时，报 `no-boot-output` 错误。没有启动输出、但已接受唯一的新 USB 设备（BootROM 通常不打印横幅）时，这一步只记警告，识别继续进行。

`eeprom-i2c-failure` 等 EEPROM 代码是根据执行器报错文本中的固定字符串推断出来的。这一映射尚未在真实板卡上逐一核实。诊断不含串口原文、链路暗号或凭据。

不使用 Go 工位组件的工位（Python 注册库模式）没有诊断字段。这类工位的等待时间同样延长到 30 秒。

## 不预选串口识别槽位

在 Home Assistant 槽位上识别板卡时，可以不选择待识别串口。这时由唯一回显链路暗号的串口决定识别目标。

这条路径只在 Go 工位组件登记任务时可用。Go 组件为槽位识别取得工位级的独占 USB 枚举锁，持锁期间工位上不会有其他复位或识别产生回显。没有 Go 组件的工位（Python 注册库模式）和旧采集器拿不到这把锁，仍然必须先选择待识别串口。不选串口时请求返回 409，原因是「当前工位无法独占 USB 枚举，请先选择待识别串口」。

Go 组件在就绪回复里声明 `slot_any_uart` 后，采集器才会走这条路径。新采集器配上不声明这一项的旧 Go 组件（例如 1.19.184）时，同样返回上面的 409，不会发送复位。

网页「工位接线」仍然从选中的待识别串口开始识别。不预选串口目前只能通过 `/api/control-slots` 使用：`identify-slot` 请求省略 `key` 和 `connection_id`。MCP 工具不提供槽位识别。

同一槽位已有识别任务在运行时，第二个识别请求返回 423，原因是 `board or USB endpoint is reserved by another task`，`blocking_task_id` 给出第一个任务。

控制器确认后，等待新下载设备的规则与预选串口时相同：同一次 30 秒等待，复位前已枚举的设备要保持 1.5 秒才会被读取。加载器启动后发出链路暗号，然后按回显决定结果：

- 恰好一根串口回显，并且它是正在采集、在场、未识别、不是控制器、不是模拟设备的串口：这根串口成为识别目标。Go 组件在同一个任务里把串口占用从准入键移到这根串口，之后的 EEPROM 读取和身份绑定都以它为准。
- 没有串口回显：任务失败，诊断为 `uart-not-wired`。
- 多根串口回显：任务失败，诊断为 `uart-ambiguous`。
- 回显来自已识别的串口或控制器串口：任务失败且不绑定，诊断为 `echo-from-other-uart`。
- 唯一回显的串口正在执行控制台操作或文件传输，或者 Go 组件拒绝把串口占用移过去：任务失败且不绑定，保留原来的状态码（例如 423）。这时没有读取板载序列号，诊断不会报 EEPROM 故障，错误文字说明原因。

识别成功后，任务结果的 `uart_connection_id` 记录回显的串口，`diagnosis` 保留这次识别的接线诊断，归档记录里也能看到。

工位不会猜测目标串口。身份检查与预选串口时相同：EEPROM 序列号为空、为占位值、无法读取、与其他板卡冲突或与已有身份不一致时，都不绑定。

### 识别后自动保存槽位

Go 组件绑定身份后，采集器在同一个任务里保存这块板的 Home Assistant 槽位接线。保存时重新读取配置快照，遇到配置版本冲突重试一次。任务结果的 `slot_binding` 说明保存结果：

| `state` | 说明 |
|---|---|
| `saved` | 槽位已保存，`revision` 为保存后的配置版本 |
| `identity-bound-slot-unsaved` | 身份已绑定、槽位未保存。`reason` 说明原因，页面保留手工保存入口 |
| `pending-save` | 身份已绑定，保存结果尚未记录。只会在采集器写回保存结果前短暂出现，或采集器在这一步中断后留下 |

`reason` 的取值有 `revision-conflict`（重试后版本仍冲突）、`wiring-changed`（接线或槽位清单已变化）、`board-busy`（原板仍在线或被任务占用）、`bound-elsewhere`（这块板已绑定在另一个槽位）、`token-not-saved`（该控制器的令牌还没有保存）、`legacy-slot`（槽位由旧版命令配置）、`rejected` 和 `unavailable`。保存失败不会撤销身份绑定。排除原因后，在「工位接线」重新检测槽位并保存即可。

同一块板重新识别时，保留原有的 AI 权限（`allow_agent`）。标签和接口历史保存在注册库里，自动保存不会改动它们。新板卡绑定到这个槽位时不继承上一块板的 AI 权限，默认关闭。批量识别后续使用同一个保存入口 `ControlSlots.save_identified_slot`，规则相同。

## 复位核对槽位

已绑定板卡的槽位可以「复位核对」：让控制器把这块板复位进入下载模式，再确认槽位里确实是这块板。核对只写一条 `slot-verified` 操作历史，不改变身份、串口连接或槽位接线。

工位管理员在「工位接线」里打开工位总览，选择控制器并检测槽位。已绑定板卡、并且有进入下载模式实体的槽位会显示「复位核对」按钮。确认后页面显示核对结果；被占用时显示原因，并可以打开阻塞任务的详情。API 调用方使用 `/api/control-slots` 的 `verify-slot` 请求。MCP 工具不提供复位核对。

核对同样需要 Go 工位组件和独占 USB 枚举锁，并且槽位要有进入下载模式的实体。只有复位实体的槽位不能核对，请求返回 409。槽位没有绑定板卡时也返回 409。核对允许原板在线，但工位会检查运行中的任务、执行占用、资源占用和中心分配。有占用时返回 423，并在 `blocking_task_id` 里给出阻塞的任务。

核对通过需要满足下面两条之一：

- 链路暗号唯一回显在这块板自己已绑定的串口上，并且 USB 读到这块板的序列号。任务结果的 `verified_by` 为 `uart-echo`。
- 没有任何串口回显，但 USB 读到这块板的序列号。`verified_by` 为 `usb-serial`。

其他情况都失败，并带上诊断代码。回显来自另一根串口时为 `echo-from-other-uart`，多根串口回显时为 `uart-ambiguous`，USB 读到别的序列号时为 `serial-mismatch`。核对任务的诊断 `mode` 为 `verify`。

### 待实板验收

以下项目已有模拟测试，仍需在真实板卡和控制器上验收：

| 项目 | 期望结果 | 状态 |
|---|---|---|
| 工位接着多根串口时不预选串口识别 | 只绑定唯一回显的串口，其他串口不变 | 待实板验收 |
| 目标板串口线未接到采集器 | 任务失败，诊断 `uart-not-wired`，不绑定 | 待实板验收 |
| 两根串口同时回显 | 任务失败，诊断 `uart-ambiguous`，不绑定 | 待实板验收 |
| 自动保存时配置版本冲突 | 重试一次；仍冲突时回执为「身份已绑定、槽位未保存」，身份保持绑定 | 待实板验收 |
| 核对时原板被其他任务占用 | 返回 423 并给出阻塞任务，控制器不动作 | 待实板验收 |
| 核对通过：本板串口回显 | `verified_by` 为 `uart-echo`，只新增 `slot-verified` | 待实板验收 |
| 核对通过：串口静默、USB 读到本板序列号 | `verified_by` 为 `usb-serial` | 待实板验收 |
| 核对失败：槽位里换成了另一块板 | 诊断 `serial-mismatch`，身份和槽位都不变 | 待实板验收 |

## 本机刷机流程

手动进入下载模式后连接 USB 数据线，打开刷机工作区即可自动检测。若当前板已绑定槽位，可确认由 DeckLab 进入下载模式并继续原操作。多块下载设备同时存在时，页面保留原目标，并要求为无法唯一确定的设备选择正确连接。

Linux 会核对 ADB 的 USB 路径，以及内核确认属于同一插座的 USB 2.0 或 USB 3.0 配对路径。Windows 的 ADB 记录有时只有板卡身份，此时只接受一个新枚举的下载目标，并通过发起操作时的同一串口连接核对板卡身份。

普通安装包内置刷机执行器和临时加载器。自定义硬件可显式配置 `DECKLAB_HARDWARE`、`DECKLAB_FLASH` 或相应的加载材料。设备不支持的操作会在当前页面说明。[刷机工作区](flashing.md) · [环境变量参考](../reference/environment.md)

## 平台接入与执行合同

集成方先确认上层任务已占用正确设备，再以板卡序列号、当前连接和稳定请求编号提交动作。回执没有到达时，先用原编号查询任务。执行过程可以通过[后台任务](tasks.md)以及[串口记录](serial-and-ssh.md)检查。用于平台的 API、幂等提交和恢复参见[平台集成](platform-integration.md)。

## USB 找不到下载设备

先确认使用的是数据线、板卡已进入下载模式，并打开控制机的刷机工作区检查「连接详情」。Windows 上核对设备管理器和驱动。若 BootROM 能连接、发出 U-Boot 启动命令后接口消失，记录板型、USB 连接位置、链路速率和任务诊断编号。需要使用 USB 2.0 兼容台阶时按当前板卡与端口配置，见 [刷机诊断](flashing.md)。
