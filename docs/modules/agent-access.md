# Agent 接入开发板

## 入口

AI 客户端通过 Streamable HTTP 连接工位的 `/mcp`。在设备页点「AI 接入」可复制当前设备的任务提示。
首次接入时，「生成并复制给 AI」会同时提供 MCP 配置和任务提示，默认签发全板授权。从工位的「协作与授权」生成全板授权时，提示会请 AI 列出在线设备，等你指定目标后再操作。已有工位连接时，在设备页只复制任务提示即可。

**准备刷机或 OTA 测试时**，选择有刷机权限的工位。在 Codex、Claude Code 等支持 MCP 资源的客户端里，可以说「请从当前工位读取 MCP 资源 `decklab://guides/flash`，先给我 OTA 测试计划，等我确认再操作」。相关工具也会提示 AI 主动读取。Claude Code 还可以输入 `/` 搜索 `decklab-flash`，或粘贴「AI 接入」复制的刷机指引命令。两种方式加载同一份指引，都不会操作设备。升级后重新连接即可，无需重新签发授权。[各客户端及离线用法](mcp.md#usb存储与刷机)

只需配置文件时，展开「原始 MCP 配置」并点「只复制 JSON」。完整接入说明和 JSON 均含令牌，请只发给可信的客户端。切换界面语言无需重新授权。[MCP 配置与旧版迁移](mcp.md)

「连接位置」可选本机或局域网，也可手动填写客户端能访问的地址。客户端与工位在同机时可以使用
`127.0.0.1`，跨机器推荐使用受信任的 HTTPS 地址。连接后先调用 `list_devices` 核对授权范围。
未识别的串口也可授权：权限只覆盖当前连接代次，拔插、准备换板后需要重新生成。
探测失败或操作系统不受支持，不影响原始终端读取、输入和当前连接分享。

MCP 也提供 USB 发现、EEPROM 身份、NOR 备份和系统盘信息、镜像商店与上传下载、
整包／分区刷写以及 EEPROM 启动介质配置，见 [MCP 存储与刷机](mcp.md#usb存储与刷机)。
发现未知 USB 设备需要全部设备授权。全设备维护者可按当前 USB 位置和连接代次直接读取板号，无需工位所有人点击。读取权限不包含修改板号或 MAC。单设备授权只能访问已核实归属的目标，当前串口连接授权
不扩展为刷机权限。写入沿用预览、确认、任务去重与回读流程。

管理员直接签发的令牌默认不限期。协作者签发的令牌最迟与其邀请同时到期，可在网页授权列表撤销。
已识别设备的令牌绑定序列号，改标签后仍有效。
未识别设备使用连接令牌，不凭 USB 插口把权限延续给下一块板。
撤销会拒绝后续 API 请求并关闭该令牌建立的 SSH 会话。通过 MCP 访问设备始终需要凭据。

## 使用命令行

Linux 使用 `decklabctl`，Apple 芯片的 Mac 在解压目录运行 `./decklabctl`，Windows 在安装目录运行 `.\decklabctl.cmd`。下文统一写作 `decklabctl`。
命令通过工位的 [HTTP API](../reference/http-api.md) 访问正在运行的服务。旧单文件客户端和
`/decklabctl.py`、`/serialctl.py` 两个下载地址均已退役。旧脚本请改用随包命令或直接调用 HTTP API。[工位设置工具](mcp.md#工位设置工具)

默认连接本机 `http://127.0.0.1:8898`。访问其他工位时，用 `DECKLAB_URL` 或 `--url` 指定客户端信任的
工位 HTTPS 根地址，不加 `/mcp`。通过客户端的密钥管理功能注入 `DECKLAB_TOKEN`，不要把令牌写进命令历史。
把全局选项放在子命令前。先读取能力和设备清单，核对授权范围、标签、序列号和当前连接。

```sh
export DECKLAB_URL=https://station.example.test
decklabctl health
decklabctl devices
decklabctl capabilities
decklabctl --actor claude-code/diagnosis --device riscv-118 read
decklabctl --actor claude-code/diagnosis --device riscv-118 exec --command 'uname -a'
```

`capabilities` 不探测开发板，返回 API 版本与支持的功能。串口文件传输仍需板端 Linux shell；
显式 `ssh-enable` 会通过串口安装或启动 SSH 服务，需要用户对该板端变更的授权；
不能根据全局能力查询假定某块板已具备 root shell、包管理器或服务管理器。
控制台操作卡住时，可在另一个会话查看并取消：

```sh
decklabctl --device riscv-118 operation
decklabctl --device riscv-118 operation-cancel 操作ID
```

取消按操作 ID 定位，只允许该操作的 agent 或人工介入；已发出的板端命令不能撤销。
取消上传后还须通过传输流程的 abort 释放预留。详见 [串口事务](console-transactions.md)。

需要连续操作而不让其他 agent 插入串口输入时，可用同一 `--actor` 执行 `input-claim`，
完成后用返回的占用 ID 执行 `input-release`。未占用时，每次串口写入仍互斥。占用后只有持有者可以写入，其他人仍可读取输出或使用独立 SSH。

`decklabctl --device fixture-a input-owner` 查询整板及命令通路的预约。加 `--channel adb` 可查看 `channel_owners.adb` 下的所有会话。加 `--channel ssh --session-name monitor` 可在 `input_owner` 中查看当前调用者的 `monitor` 会话，其他 SSH 会话仍列在 `channel_owners.ssh`。

串口只允许一个写入者，ADB 和 SSH 都允许同板多个会话并行。仅查看输出无需申请预约。直连 MCP 代理可[只预约一条命令通路](mcp.md#选择占用范围)。网页的串口页会显示串口预约，ADB 和 SSH 的预约在「输入选项」内。网页只能在核实原工作停止后按原代次恢复，不能把命令预约直接接管为键盘输入。
需要另开交互终端时，使用 `decklabctl --device fixture-a task-start ssh-connect --new-session --request-id ssh-monitor-01`，按原任务查 `result.sid`。新终端不会被默认 SSH 连接自动复用。ADB 用 `task-start adb-connect`，每个新请求独立开一个终端。

网页可以人工接管串口键盘，撤销 agent 令牌也会释放键盘占用。命令预约被撤销后需核实恢复。不同 agent 工作流应使用不同 actor，
网页仍使用人工 actor，但输入占用另外区分网页客户端；另一页需显式接管后才能写入。
占用、释放和接管状态通过串口实时流同步，板子没有输出也会更新；轮询作为回退。
“网页链接（全部设备）”与“此设备链接（全站权限）”均提供全站网页访问；后者只额外指定默认打开的设备，不缩小权限。

工位管理员在「协作与授权」给每位同事生成一条带备注名的网页邀请，可以修改权限或撤销。网页权限作用于整个工位。旁观者可看终端、桌面预览和设备日志。操作者还可以使用串口、建立 ADB、SSH 和桌面会话，执行板控及文件传输。维护者还可以读取存储、刷机和内存启动。ADB 和 SSH 会话标签、任务回执和终端历史记录发起者的备注名。已有匿名网页链接仍有效，ADB 会话使用访客编号。

在历史日志中，管理员点击一行或「复制此行链接」，会生成一条有效期 7 天的工位邀请。社区版默认选「工位旁观者」，内部版默认选「工位操作者」。**持链接者获得整个工位的所选权限**，链接中的设备和行号只决定打开的位置。日志邀请不允许发放 Agent 授权。管理员可在「协作与授权」撤销对应的「日志分享」邀请。

只想标记日志位置时，在复制前选择「仅复制位置」。协作者复制的链接也只包含位置。收件人已有权限时直接打开原行，需要登录时，登录成功后自动回到原行。

网页登录、具名邀请和 Agent 令牌通过同一个入口解析调用者身份。操作者和维护者默认可发放 Agent 授权，管理员可关闭该权限。发出的 Agent 令牌只能选授予人自己的角色或更低权限，并可按全部设备、指定板卡或当前串口连接缩小范围。令牌有效期最多延续到网页邀请失效。撤销邀请或收回发放权限时，关联令牌一并撤销。降低协作者角色时，只撤销超出新角色权限的令牌。已经开始的硬件任务可通过原任务记录核对。

**签发单板维护者授权也会授予用例库管理权限。** 工位维护者、具名维护者和单板维护者可编辑共享用例，按当前 TitanX 账号的权限评审、送验和运行脚本。上位机脚本直接在工位以 Edge 的身份执行，没有沙箱。仅授权给信任其操作工位的人或 Agent。单板维护者只可选择授权板卡，送验只可用该个人板。单串口维护者沿用接口能力，可在当前连接运行已保存的串口 Shell 用例。临时用例编写、调试和中心分配仍按原授权范围执行。

签发全设备维护者令牌前，请确认接收者可以管理整台工位。该令牌包含单板维护者的操作，还能切换接口管理模式、调整串口探测方式、管理本地 Shell 用例和已配置的 TitanX 板卡接入。已有全设备维护者令牌随工位升级获得这些能力。只需操作一块板时，使用单板授权。只需在固定串口运行已保存的 Shell 用例时，可授予该连接的维护权限。详见 [多设备调用](mcp.md#向多个设备发送命令或运行用例)。

维护者可以恢复授权板卡上任何人留下的占用，包括执行占用、刷机、板卡用例、团队任务和清理失败的任务。恢复须填写原因，并照常核对原任务和原连接。中心分配留下的占用只能在中心处理。每次恢复都在板卡事件中记录恢复者和原因。详见 [板卡维护者的恢复权限](mcp.md#板卡维护者的恢复权限)。
“AI 授权”才可限制为单设备或当前串口连接；已识别设备按序列号固定，未识别设备按当前连接固定。

## key 是标签，serial 是永久身份

`devices` 包含在线、历史及待识别设备。`key` 等于当前唯一标签，如 `riscv-118`、`musepi2`；
`serial` 是当前正式或候选身份，查看 `info.identity_status` 区分 `confirmed` 与 `provisional`。
`--device` 接受标签或身份编号，不按 ttyUSB 编号或重复 hostname 选板。
CLI 会固定选中时的 serial，后续请求若标签已换绑，会拒绝操作。

尚未识别或确实缺少可用编号时，key 为 `unprovisioned-…`，摘要来自当前 USB by-path。确认目标连接后运行：

```sh
decklabctl --device unprovisioned-实际摘要 identify
decklabctl --device 设备当前标签 rename --label riscv-118
```

识别可能自动登录并在串口执行识别命令。已知序列号恢复原标签；标签变更不移动日志。
已确认的板卡在同一 USB 位置中断后 2 秒内重连，符合[恢复条件](device-identity.md)时会直接沿用原板身份。
重连后请重新读取设备列表，核对板号和新连接编号。若有任务结果未知，先按原请求编号查询。换板前先点「换板」。
服务优先读取 EEPROM ONIE `0x23`：支持 upstream 的 `cells/serial-number@*`，也能校验解析
vendor 内核暴露的原始 at24 NVMEM。有效的设备树 `serial-number` 直接作为正式板卡编号；带
`/chosen/u-boot,version` provenance 的 U-Boot 注入编号会保留更具体的来源标识；
没有 EEPROM 编号时优先使用有效 DT 编号，再尝试 SoC/eFuse 或旧 `/boot` 标记；
已登记的软件标记兜底会保留其候选身份，直到 EEPROM 确认或管理员明确更正；
检查 `serial_source`、`identity_status` 和 `reported_serial`。候选身份日志位于
`logs/_provisional/<serial_source>/<serial>/`。同一候选编号经 EEPROM 证实后，系统自动迁入
`logs/<serial>/`；编号发生变化或需要人工确认时，使用管理员更正/确认工具迁移。
用户选择软件身份兜底后，可运行 `identify --init-boot-marker` 创建一次；后续普通识别只读它。
标记随系统文件保留，克隆到另一块板前移除标记；不按 USB 插口猜身份。详见 [身份说明](device-identity.md)。
未 provision 设备换插口后临时 key 会变化，同一插口的每次连接日志仍分开保存。写入 EEPROM 编号后，
换插口、重连及 vendor/upstream 内核切换均使用相同正式身份。

## 输出和历史

**让 AI 接着上次读。** 使用 MCP 时，保留选板时 `list_devices` 返回的 `connection_id` 和上一页已处理的 `off`。下一次调用 `read_terminal` 时指定原设备、原连接、`mode=page` 和 `offset=上次的 off`。每页处理完再更新游标，按 `more` 继续。网页滚屏不会影响它。读取响应丢失时，沿用最后已处理的偏移重读，不要重发串口命令。

换了连接要重新选板。如果 `start_off` 大于请求的偏移，按[串口分页与归档](mcp.md)查找缺失区间。网页内置的设备助手使用不同工具，`read_serial` 每次查看本轮允许共享的最近 4 KiB，长输出应查任务回执或归档。

**串口无输出时先查接线。** 设备目录里的 `serial_health.wiring_hint` 是被动提示。板卡空闲、选错串口、接线或波特率不匹配都可能影响输出。网页会显示串口接线图。核对板端 TX 接转串口 RX、板端 RX 接转串口 TX、GND 共地。仅凭无输出不能确定接反。不要为验证提示重发命令。

`decklabctl devices` 和串口 `read` 可能返回 `serial_conflict`。例如 `{"kind":"lock"}` 表示发现了其他进程的锁，仍需确认它是否正在读取串口。遇到[外部串口占用](serial-and-ssh.md#其他程序占用串口)时，先协调释放端口，重新核对连接和原任务状态。

```sh
decklabctl --device riscv-118 read
decklabctl --device riscv-118 read --off 12345 --tail 0
decklabctl --device riscv-118 activity
decklabctl --device riscv-118 logs
decklabctl --device riscv-118 log --file serial-20260919.log
```

`read` 不发送回车，默认返回缓存最后 16 KiB，可能含旧日志。`off` 是字节偏移，
下次传入可取增量；空轮询最多等待约 15 秒。`--tail 0` 返回所有可用缓存，
`gap` 表示服务已丢弃部分缓存，`truncated_bytes` 表示客户端主动省略的字节。
`data_b64` 保留原始字节，跨块中文应使用流式解码。

`logs` 列出序列号目录中的文件；CLI `log` 默认读取文件末尾 64 KiB，传 `--off 0` 可从头分页，
响应的 `off`、`more` 用于继续读取。网页在终端标签中请求完整归档内容并在线显示，不默认下载。

## 执行与操作归属

工位在 MCP 任务中用 `mcpc-` 开头的 `client_id` 区分调用凭据。这个标记由进程内密钥和凭据生成，重启后可能改变。同一凭据开多个对话时标记相同，不能用它区分对话、推断操作者姓名或代替授权。复核任务时还要比对请求编号、任务编号、目标板号和连接编号。

`list_devices` 返回 `registry_degraded=true` 时先停止写入，恢复后重读清单。主访问用户看到的 `port_candidate` 是历史候选，不能据此认领串口。接线、核对与下载的选择方法见 [MCP 工位接线](mcp.md#工位接线)。

`--actor` 或 `DECKLAB_ACTOR` 指定操作者，例如 `claude-code/session-42`。默认 `agent`。
这是自报名称，不是认证凭据。网页操作记录显示操作者、命令、会话状态、退出码及日志入口。
人在网页中旁观 agent SSH 时默认只读；点击“介入此会话”后可以向同一 shell 输入，系统会记录
`session-takeover` 事件。agent 应把这种输入视为人工接管，不要继续并发发送破坏性命令。

`exec` 按 `--actor` 和设备复用持久 SSH 终端，会话会在网页中持续显示并可被人旁观；
需要结束时显式运行 `ssh-close --sid <sid>`。每次 `--command` 在独立的 `sh -c` 子 shell
执行：继承父终端的目录和已导出变量，但命令中的 `cd`、`export` 不会改变下一次调用。
将有依赖的命令放在一次 `--command` 内。需要持续改变交互环境时使用
`ssh-open` 与 `send --sid`。网页 `web` 每次创建独立会话。
stdin 为 EOF，stdout/stderr 合并，返回文本去除 ANSI；命令限 2048 UTF-8 字节，输出限 1 MiB，
高吞吐输出也可能超出服务缓存。使用过滤和取尾限制日志量，不通过它运行交互程序或常驻后台任务。

响应 `completed: true` 表示收到了完整结束标记，`exit_code` 为远端退出码；
`session_persistent` 表示服务是否保留了这个 actor 的 SSH 会话；持久会话不会返回
`session_closed: true`，应使用 `ssh-close` 关闭。CLI 成功退出 0，访问/命令失败退出 1，参数错误退出 2。
非零退出码、输出缺失、超时不能报告为成功。
新建 SSH 会话优先复用主用户在「SSH 设置」[配置并验证的本板密钥](serial-and-ssh.md#配置-ssh-免密登录)。Agent 只能在获授权的板卡上使用它。密钥被拒时返回 `ssh-key-failed`，请主用户在网页重新核对。
没有已验证密钥时，优先复用用户在服务端为该设备保存的账号和密码，只尝试一次。没有保存值时，先尝试
设备 profile 的密码，再依次尝试 `bianbu`、`debian`，重复值只试一次；仅明确认证拒绝才继续，
网络失败或超时立即返回。显式提供 `ssh_user` 或 `ssh_password` 时，只尝试该组凭据。
Agent 建连不会覆盖持久凭据，显式 Agent 凭据只用于该次连接，不写入任务记录或设备 profile。
仍失败会返回 `ssh-authentication-failed`，用户可在网页“SSH 设置”填写普通用户或 root 的账号和
密码，连接成功后由服务端按设备序列号记住；服务重启、重新插拔和换 USB 口后可继续复用。
未识别连接没有可持久关联的设备身份，凭据不按 IP 或 COM/tty 保存。API 可显示保存状态、
用户名和公钥指纹，不提供读取密码或私钥的接口。详见[凭据保存说明](../reference/environment.md#remembered-ssh-credentials)。
`exec`、`ssh-open` 和普通网页建连均不会因认证失败而自动重设 root 密码或修改 sshd。
需要 root 密码登录时，由用户按[ADB 或串口配置指引](../reference/environment.md#manual-root-ssh-setup)分步执行。

`--timeout` 默认 60 秒，从会话创建完成后计时，包含登录和执行；创建请求单独受
`--http-timeout` 控制（默认 180 秒）。缺少 IP 时服务可能先在串口识别；不会自动安装 sshd。
`may_still_be_running: true` 时先检查现场，不盲目重复写操作，关闭 SSH 不能保证后台进程终止。
`recording_error` 表示结果未成功写入历史，`cleanup_error` 表示关闭失败；保留 sid 以便恢复后处理。

## 无网络串口文件传输

串口文件传输不依赖开发板 IP/SSH。板子应停在已登录的 Linux shell。工位会检测板端工具，
缺少 `base64` 或 `sha256sum` 时可用[精简系统的串口传输](file-transfer.md#精简系统的串口传输)。
用绝对路径，默认拒绝覆盖已有目标，确需替换时显式加 `--overwrite`。
传输期间该串口的手动输入、识别和换板操作会被拒绝；SSH 会话仍可读取。

```sh
decklabctl --device riscv-118 file-put --local ./firmware.bin --remote /tmp/firmware.bin
decklabctl --device riscv-118 file-get --remote /var/log/dmesg --local ./dmesg.txt
decklabctl --device riscv-118 file-copy --remote /tmp/firmware.bin \
  --to-device musepi2 --to-path /tmp/firmware.bin
```

上传先写同目录的 `.decklab-*.part` 暂存目录，核对文件 SHA-256 与长度后才放到目标路径。
下载先写本机临时文件，验证完整哈希后再交付；板间复制逐块经上位机中转，两个板端都会验证。
板端有 `gzip` 时自动压缩可明显缩小的分块，下载按前一块的压缩率切换；原文件的大小与 SHA-256
仍按解压后的内容校验。已经压缩的二进制文件通常会自动走原有的无压缩路径。
每次请求固定设备连接 ID，断线、换板或超时会中止传输。正常取消会清理上传临时文件；上位机
异常退出后可在板端目标目录检查遗留的 `.decklab-*.part`。串口回显可能把文件的编码文本
写入串口日志，传敏感文件前应考虑日志权限与保留策略。浏览器也提供“文件传输”面板；网页下载由上位机校验完成后提供流式链接，不再有浏览器 128 MiB 限制。
网页传输中显示原文件有效速率与预计剩余时间；标题栏可拖动。板间复制流水线地同时使用
源板和目标板各自的串口，相邻分块的读取与写入可以重叠，但两个板的完整哈希仍分别校验。

## 启动日志对比

`logs` 返回每块板的 `boots` 列表和稳定的启动 ID。网页“启动对比”默认比较当前板的最近两次，
也可将基准或目标换成另一块历史设备。CLI 可直接取得结构化差异：

```sh
decklabctl --device riscv-118 logs
decklabctl --device riscv-118 boot-compare --baseline-id boot-旧ID --target-id boot-新ID
decklabctl --device musepi2 boot-compare --baseline-device riscv-118 \
  --baseline-id boot-基准ID --target-id boot-目标ID
```

输出的 `counts` 是新增、缺少和变化行数；`clues` 仅列目标启动中新出现的错误或超时关键词，
`rows` 给出左右行号及上下文。比对忽略归档时间戳和内核相对计时，不会改写原始日志；
每侧上限 4 MiB / 12000 行，展示差异最多 1500 行。

## 连续执行与查看回执

对同一块板做一系列独立检查时，可用 [MCP 命令会话](mcp.md#在同一块板上连续执行命令)。每条命令都核对当前授权、连接和板卡占用。命令会话编号只能用于查询，无法授予板卡权限。网页的“任务”按会话显示，展开可分页查看并打开单条回执。

已安装的客户端也可用 `decklabctl task <会话号> --commands-after 0 --commands-limit 20` 查看第一页，再用 `decklabctl task <命令号>` 核对单条结果。Windows 使用 `decklabctl.cmd`。查询时须使用能看到原任务的授权。

## 交互式会话

<a id="在-linux-上供第三方串口软件使用"></a>

### 在 Linux 和 Mac 上使用虚拟串口

在运行串口助手的电脑上，用 `decklabctl devices` 核对板卡，再运行 `decklabctl --device riscv-118 pty`。
把返回的 `path` 填入串口助手，例如 Linux 的 `/dev/pts/7` 或 Mac 的 `/dev/ttys003`。不要另开工位的物理串口。
命令运行期间，当前系统用户可以关闭串口助手再重新打开此路径。旧客户端的 `--help` 未列出 `pty` 时，改用网页终端。
每个虚拟设备接一个读者，多份独立输出可以分别启动映射。

默认只看输出。确需输入时，先与其他操作者协调，再加 `--write`。
第三方软件应使用原始模式并关闭本地回显。工位仍负责真实串口的波特率和控制线。
映射独立于物理 USB 设备，不适用于要求 USB 枚举、硬件流控或切换复位线的软件。

```sh
decklabctl --device riscv-118 pty --write
decklabctl --device riscv-118 pty --sid 已有的会话ID --write
```

第二条命令连接已打开的 SSH 或 ADB 会话，提供该终端的字节流。选用该会话的原授权。
本机不监听新网络端口，不转交登录凭据，不自动接管输入。
会话结束、连接变化或字节缺失时映射停止。即使 2 秒内恢复了原板号，也要核对新连接后重新建立映射。
Ctrl+C 撤销映射并保留原会话。输入未确认时先检查原会话，避免重复发送。

### 打开和关闭会话

```sh
decklabctl --device riscv-118 ssh-open
decklabctl --device riscv-118 read --sid 返回的sid
decklabctl --device riscv-118 send --sid 返回的sid --text pwd --enter
decklabctl --device riscv-118 ssh-close --sid 返回的sid
```

只使用和关闭自己的 sid。网页旁观 agent SSH 默认只读，已关闭会话可查看持久化日志。
没有 `--sid` 时 `send` 使用共享串口，需协调唯一操作者；先确认是 shell、登录提示符还是 U-Boot。
`send` 成功只证明输入已写入；`--enter` 追加 CR；`--file 文件` 或 `--file -` 传入其他换行与控制字符。

不要用 `cat`、`stty`、`screen` 或 `minicom` 直连工位采集的物理串口，也不要启动第二个采集器。
多个 SSH 会话共享板子的文件和系统状态，修改同一资源仍需协调。


## 按启动读取与搜索

```sh
decklabctl --device deb1 boot-log --latest
decklabctl --device deb1 logs
decklabctl --device deb1 boot-log --id boot-<ID>
decklabctl --device deb1 boot-search --query 'panic'
```

`boot-log` 读取该启动已采集的完整内容，包括跨日的各段日志。`--latest` 从列表取最新启动 ID；固定一次故障现场时保存 ID，之后用 `--id`，防止重启后切换到另一轮。

`boot-search` 只搜索所选设备的全部启动归档，支持中文、不区分大小写，按最新启动优先返回匹配行。每页 20 条；`more=true` 时用 `--offset <next_offset>` 继续搜索。分页限制响应大小，不限制历史搜索范围。

对应 API：`GET /api/boot-search?key=<标签>&q=<关键词>&offset=0`、`GET /api/boot-log?key=<标签>&id=<启动ID>`。单设备分享令牌继续由服务端绑定序列号。开始采集之前的输出无法补回；无启动标记时不会猜测启动次数。

通过有效网页分享链接进入的同事也可以在“Agent 分享”中创建、查看和撤销 Agent 令牌；设备页默认选择当前设备。Agent 令牌自身不能创建或撤销其他令牌。网页设备链接按序列号定位，但网页分享的访问授权仍覆盖整个平台。

## 后台文件传输与结果取回

```sh
decklabctl --device riscv-118 file-put --local ./firmware.bin --remote /tmp/firmware.bin --background
decklabctl --device riscv-118 file-get --remote /var/log/dmesg --background
decklabctl --device riscv-118 task <返回的任务ID>
decklabctl --device riscv-118 file-fetch <下载任务ID> --local ./dmesg.txt
```

提交后可结束 agent 命令进程；采集器继续执行。上传暂存阶段仍需客户端在线。
下载完成后按任务 ID 取回，CLI 流式校验大小及 SHA-256，再提交本地文件；默认拒绝覆盖，
必要时显式加 `--overwrite`。不要重复提交响应丢失的任务，先查询任务历史。

不带 `--background` 时也由采集器执行同一任务，CLI 等待结果，下载随后自动取回本地。
Ctrl-C 请求取消并报告任务 ID；若查询断网，任务不会被自动重发或取消，可稍后按 ID 查询。

## 配置的硬件操作

`decklabctl --device <标签> hardware` 只查询已配置的板控和仪表动作。
授权范围内可用 `task-start hardware-reset` 等发起后台任务。
查状态、取消及重连恢复均使用同一任务 ID。操作默认未配置，agent 能否执行由每项
`allow_agent` 决定。需要独占串口的工具还须设置 `exclusive_serial`；期间只有该串口
停止采集，日志记录这个空档。工具清理失败时保持暂停，需确认工具已退出后再重启采集器。
见 [硬件扩展](hardware-control.md) 和 [HTTP 接口](../reference/http-api.md)。

例如，要用仪表测量一次电压，先从 `devices` 核对板号和当前连接，再从 `hardware` 的 `serial_drivers` 里找到 `read-voltage` 和同一条目的 `revision`。
以下示例中 `SERIAL` 是已识别的板号，`CONNECTION` 是对应的 `connection_id`，`REVISION` 是驱动的 `revision`。每次新测量都更换 `REQUEST`，并保留原值用于查回。

```sh
decklabctl devices
decklabctl --device "$SERIAL" hardware
decklabctl --device "$SERIAL" task-start hardware-driver --driver-action read-voltage \
  --connection-id "$CONNECTION" --wiring-revision "$REVISION" --request-id "$REQUEST"
decklabctl --device "$SERIAL" task-request "$REQUEST"
```

测量回执示例为 `task.result.reading = {"value":"3.300","unit":"V"}`。如果提交后断开，用最后一条命令查原请求，勿重新发送。
标准动作通过同一驱动执行时可带 `--connection-id` 和 `--wiring-revision`，仍用原动作名，如 `task-start hardware-reset`。

## 网页设备助手

工位管理员在网页顶部打开「设备助手」，在「模型设置」保存模型地址和 API Key。支持兼容 Chat Completions 的 HTTPS 地址。模型密钥保留在工位，浏览器通过同源请求推进模型与设备工具调用。

维护者先选一台可维护的在线设备，再打开「设备助手」提问。「本轮权限」按当前身份和已安装的组件显示。Mac 缺少桌面组件时，仍可在已识别的板卡上使用命令、共享串口片段和旁观终端。缺少图形用例执行器时，已配置的桌面仍可用于普通问答。

助手只操作本轮选择并授权的板卡。勾选串口共享后，可读取该连接最近 4 KiB 的输出。桌面截图交给配置的视觉模型，点击和拖动使用原图坐标。网页丢失步骤响应时使用原步骤编号取回回执。关闭页面会停止推进聊天，已保存的回复和步骤留在「会话」。如果还有已发出的设备操作，工位在该步骤返回后清理临时占用。

普通网页问答每轮最多调用 16 次工具，整轮最长 3 分钟。用完次数或剩余时间不足 30 秒时，助手停止发起新操作，尝试用已有结果整理回答。

如果回答中断，打开同一块板的原会话，核对最后一步后发送「继续」。助手会参考最近 6 轮的原问题和答复。对于失败或中断的轮次，工位提供步骤和回执摘要，只有开始记录的操作会标为结果未知。续问按本轮权限执行，打开会话不会重发原操作。

在[接口模式](device-identity.md)下，先确认当前接线和终端提示符，再在「本轮权限」勾选「允许本轮向当前接口发送串口命令」。这个选项每轮默认关闭。助手每次向当前串口发送一行并追加回车，适用于 U-Boot 和已登录的 Shell。需要助手核对结果时，同时勾选共享串口片段。写入字节数只能证明输入已发送，执行结果要看终端输出。

接口模式不核对板号，不自动登录，不接管其他人的输入，也不提供 SSH、ADB、桌面或用例工具。若写入回执丢失，本轮停止写入，先查看原终端。换板或重连后请重新核对接口并授权。普通待识别串口仍不能授权助手发送命令。

设备助手的使用者分三种，权限互不相同：

- **工位管理员**可以使用全部功能，查看所有历史会话，并修改模型地址和 API Key。
- **维护者**包括网页命名邀请里的「维护者」角色、设备范围的维护授权和中心维护分配。他们可以使用与管理员相同的板卡命令、共享终端和桌面操作，但只能选择授权范围内的板卡：网页邀请覆盖整个工位，设备和中心授权只覆盖授权的那块板卡。工位在选定板卡和每次下发操作前都会重新核对板号。网页邀请的工位维护者和全设备维护者也可以按当前连接使用接口模式。维护者只看到自己发起的会话，也不能在别人的会话里继续提问。
- **旁观者和操作者**不能使用设备助手。

维护者回执里不带模型地址，也不能提交模型配置或重新准备运行环境；这些设置只属于工位管理员。维护者发起的操作以成员身份记入任务、终端和桌面记录，不会记到管理员名下。

图形用例由工位后台执行。每项模型用例启动一个随包提供的 PraisonAI Rust 进程，通过仅在本机生效的临时授权调用截图、桌面输入和判定工具。DeckLab 持有板卡占用、给模型提供原尺寸截图，并保存输入、截图与回执。每项用例完成后退出该进程，下一项从自己的定义和画面开始。关闭网页后可以用原运行编号回来查看进度、判定和回放。运行时无需 Docker。

### 其他 Agent 调用 DeckLab

Codex、TitanX 和其他外部客户端通过 Streamable HTTP 调用工位的 `/mcp`，使用客户端自己的模型与会话。DeckLab 核对板卡身份、连接和操作权限。`diagnose_board` 使用网页配置的模型，读取缓存的板卡状态，可按本次请求共享近期串口输出。 [接口与参数](../reference/http-api.md#browser-device-assistant)

在目标板页面打开「AI 接入」，选择「远程 MCP」和当前设备，复制生成的 JSON。填写 Multica 运行时可访问的 DeckLab HTTPS 地址。生成的配置包含 `mcpServers`、`type: http` 和目标板的 Bearer 令牌。可在 Multica 新建或更新 Agent 时使用 `--mcp-config-file` 导入。文件仅供管理员读取。已有其他 MCP 服务时，将 DeckLab 项加入原配置后再导入。 [Multica 的 ACP 和 MCP 配置](https://github.com/multica-ai/multica/blob/main/CLI_AND_DAEMON.md)

派发前，在 Multica 确认目标 Agent 绑定的运行时在线。协调 Agent 代用户派发时，Multica 按最初发起任务的用户核对调用权限。私有设备 Agent 可用于由其所有者发起的委托。验证协作时，在目标诊断任务中核对创建者是协调 Agent、接单者是设备 Agent，并查看接单运行里的 `diagnose_board` 调用及工具回执。运行时显示离线时，在运行时所在的电脑检查 `multica daemon status`。

网页主用户还可以选中一块板，在设备助手勾选「本轮使用用例助手」。它只使用用例工具，不能同时共享终端、操作桌面或运行普通命令。逐次核对并确认保存、试跑、创建共享定义、送验脚本和提交评审。刷新后在原对话接续，结果未知时查原任务或原送验回执。操作可在[用例库和执行记录](case-plans.md#从侧栏按需求编写)核对。

- **编写和调试用例。** 主用户和板卡维护者可以用 `save_visual_case` 保存成对的操作与预期，用 `save_local_test_case` 保存 Shell 用例。参见[开发者 AI 的调用流程和权限](mcp.md#让开发者的-ai-编写调试和运行用例)。
- **运行用例库中的用例。** 调用 `list_visual_cases` 取得目录修订号，再使用 `start_visual_case_run` 提交单项或整组。DeckLab 自行申请板卡占用并归档，用原运行编号调用 `get_visual_case_run` 查询状态、判定，用 `get_visual_case_replay` 查操作与原图。提交时板卡需空闲。
- **验证临时指定的画面。** 调用方通过 `claim_board` 申请板卡占用，在原占用下调用 `run_board_visual_test`。提交前保存两个 32 位小写十六进制编号 `chat_id` 和 `request_id`。执行中或连接中断后，可用原设备授权调用 `get_board_visual_test(chat_id, turn_id=request_id)`，查看原测试的步骤、输入回执、截图和判定。完成后通过 `release_board` 归还占用，原记录仍可读取。

在设备的「用例库 → 图形用例」选择一项或一个阶段。工位管理员也可以在设备助手侧栏的「本轮权限」选择「允许启动用例库中的图形用例」，再要求按编号执行。网页、侧栏和外部 MCP 提交给同一个 DeckLab 后台。侧栏返回运行编号，图形用例执行器只接收本项用例的截图、桌面操作和判定工具。会话列表可以筛选设备助手对话、图形用例执行和外部诊断。打开图形用例执行记录后，侧栏随整组运行更新只读的步骤和回执。

在「图形用例」按阶段查找用例，选中一项即可查看执行步骤和预期结果。「运行全部」只执行本阶段的内置用例。自定义用例可单独运行，正在运行的任务保留提交时的定义。

选择「本地调试 → 新建用例 → AI 按步骤执行 → 远程桌面」或「复制为自定义用例」，先填写名称，再逐步填写操作和可观察的结果。例如，操作写「记下当前标签页数量，再新建一个标签页」，预期写「标签页数比开始时多一个，焦点位于新标签页」。单步用例还可以展开「用 AI 起草单步用例」，填写测试描述，生成草稿后核对并保存。

用「添加步骤」可写到 16 步。「上移」「下移」「删除」同时处理这一步的操作和预期。所有步骤共用桌面输入次数，执行器给出整条自定义用例的结论。要逐步独立判定已评审的团队用例，请从「TitanX 团队用例」选择「配置 DeckLab 本地运行」。

「运行记录」按板号列出网页、设备助手、外部 MCP 和 TitanX 提交的运行。选择原运行可查历史判定、关键截图及同一份执行回放。板卡离线时仍可查历史。

在执行步骤中选择「查看回放」逐步播放，或选择「看此步画面」直接定位。点击和拖动标在输入使用的那张原图上，步骤保留操作说明和任务回执。持有该板卡授权的评审 Agent 可用 `get_visual_case_replay` 按运行编号和用例 ID 读取已保存的步骤和回执，再用 `frame_id` 取回原图。执行中和中断后均可查看已保存的证据，最终判定在归档后可读。板卡离线时仍可回放。

「旁观桌面」目标每秒更新一帧。Agent 正在建立桌面连接或切换用例时，界面会显示等待状态，若已经有画面则保留上一帧。回放按画面切换，预读后续截图。每帧下可展开这段时间内的模型请求、输入操作和执行回执，也可选择要显示的点击或拖动位置。

**新刷的测试板**接好 USB ADB，打开「图形用例」，选一项桌面检查，保留「自动准备并登录测试用户」，点「登录后运行」。选择「登录与桌面整组」可连续执行登录和桌面检查。相机用例仍需确认镜头对准测试卡。

工位会按[首次设置流程](case-plans.md#创建首个用户后继续测试)创建或复用本次测试用户。请只用临时测试镜像。已手动安装的系统即使用户名相同，也不能自动沿用。仅观察当前已打开的桌面时，可以取消自动登录。

在可交互的普通桌面用例中遇到 GNOME 系统认证时，工位会核对本次登录会话、系统认证程序和空白密码框。每个业务步骤最多提交一次。网页和模型不用输入密码。核实失败或再次出现提示时，查看原回执。认证完成后仍须检查用例要求的实际画面，例如无线列表中的热点。

旧版专用账号如已配置，可在「管理旧版专用账号」中查看或移除。旧记录仍按原账号修订核对。测试用户的自动创建和登录不读取旧账号口令。
