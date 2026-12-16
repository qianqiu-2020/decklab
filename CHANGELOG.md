# Changelog

记录 DeckLab 公开发布和工位候选版本的重要变化。[历史构建记录](docs/history/changelog-archive.md)保留其余版本的原说明。

本文件遵循 [Keep a Changelog 1.1.0](https://keepachangelog.com/zh-CN/1.1.0/)，公开版本使用[语义化版本](https://semver.org/lang/zh-CN/)。

## [Unreleased]

## [1.19.195] - 2026-12-16

### Added

- 用例库移到工位入口。可向多块已识别的板卡并行下发同一版本的本地用例，分别查看每轮进度、日志和报告。只接串口时，可在已登录的终端批量运行本地 Shell 用例。
- 配备 TitanX 组件的工位可统一查看个人设备接入状态、下发团队用例，并通过网页或 MCP 编写、送审和复测用例。图形用例支持按步骤填写操作和预期结果。
- 工位可按系统分别设置串口与 SSH 默认登录账号。探测设置会标明当前生效的方式，禁用识别后仍可使用终端。
- 接线向导增加四层机架预览、线长估算和按层查看线路。三维视图按需加载。
- K1 可在普通刷机、URL 极速刷机和 MCP 中直接列出磁盘、容量与可读的 GPT 分区。BootROM 复用随包临时加载器，无需选择镜像。查盘不改变刷写目标。
- 每个串口可单独选择板卡模式或接口模式。按接口管理时，无需板号，换板保留接口名和固定控制槽位，按连接分别记录日志。
- 设备列表和终端支持向多台设备发送一行命令，可选串口、SSH 或 ADB，逐台核对发送结果。
- 设备列表支持批量识别只接串口的 Linux 板卡，可逐口查看结果，无需控制器或复位板卡。
- 管理员可在「串口与登录」中排除传感器等外设使用的端口，采集器会跳过这些端口。

### Fixed

- MCP 查盘和刷机请求保留 USB 回执中的板号，临时加载器启动后重新核对身份。整包预览会分别核对系统盘、启动固件和控制器固件的写入范围。
- 串口重新连接后保留原连接上的系统信息。单台和批量识别均按系统选择登录配置，登录被拒时停止自动尝试。
- 精简系统缺少 `head`、`base64` 或 `sha256sum` 时，串口文件传输可按板端能力改用 `printf` 和控制机回读校验。缺少必要工具时显示具体原因。

## [1.19.194] - 2026-12-16

### Fixed

- 手动登记和自动登记的工位启用局域网 HTTPS 后，从本机或证书覆盖的 IP 打开首页、登录页时，都会优先跳转到证书中的域名，方便浏览器复用已保存的登录信息。证书只有 IP 时使用 HTTPS IP 地址。首次设置管理员密码仍在本机完成。

## [1.19.193] - 2026-12-15

### Fixed

- Windows 启动器会等到工位就绪再打开实际监听地址。启动失败时窗口保留错误和退出码，便于排查升级或重装后的启动问题。
- 首次设置管理员密码时，即使保留了旧的工位登记和证书，也能在本机打开设置页。仅在本机监听时，页面不会提前跳到尚未开放的 HTTPS 域名。
- Ubuntu 安装包会为网页脚本和样式表设置统一的读取权限，避免工位服务无法加载页面资源。
- 网页和 MCP 日志预览会还原用退格符原地刷新的进度，归档搜索可以找到最终结果。原始日志和已有分享链接的定位保持不变。

## [1.19.192] - 2026-12-15

### Added

- 支持 MCP 资源的客户端可按需读取 `decklab://guides/flash`。刷机和探盘工具会提示 AI 主动读取，与 Claude Code 的 `decklab-flash` 命令共用同一份指引。只支持工具的客户端仍可按原流程操作。

### Changed

- K3 刷机时由 SPL 直接启动临时 U-Boot。USB 3.0 优先和仅 USB 2.0 共用同一个加载文件，社区版也可在「系统配置 → 刷机与接线」中选择下载速度。设备明确拒绝提速时沿用原速率，响应丢失时停止准备。

## [1.19.191] - 2026-12-15

### Added

- 在 Claude Code 连接有刷机权限的 DeckLab MCP 后，输入 `/` 搜索 `decklab-flash` 即可查看刷机和 OTA 测试准备流程。也可在「AI 接入」单独复制指引命令，命令不含令牌。加载指引不会复位或刷写设备。
- 任务回执显示运行时长、取消请求时间、等待时间和取消是否生效。取消后仍在清理的任务会提示如何跟进。

### Changed

- MCP 刷机工具直接展示目标对象的字段，说明下一步应使用哪次 USB 连接的代次。参数错误、占用冲突和需要先准备加载器时，会给出后续操作提示。
- 支持探盘的 K3 在 URL 极速刷机时可省略系统盘，采用实测清单中的默认盘。指定的盘不存在时会列出可用盘号，写入前停止。普通整包预览只更新系统盘时会提醒核对原有 NOR 固件。

### Fixed

- 修正 K3 临时加载器的 USB 3.0 突发传输长度，并仅在相关端口关闭 U1、U2 省电状态，减少大块传输中断。

## [1.19.190] - 2026-12-15

### Changed

- 从控制机导入本地镜像时直接读取原包，省去复制时间和一份压缩包占用的磁盘空间。清理导入记录会保留原文件。原包移动或修改后，请重新选择。
- 从控制机镜像准备内存启动时，跳过普通刷机文件的解包。Linux 工位优先用四线程 pigz 压缩启动镜像，无法使用时自动回退到 gzip。URL 极速刷机流程保持不变。

### Fixed

- 修复磁盘繁忙时本地镜像解包可能中断并误报 USB 故障的问题。

## [1.19.189] - 2026-12-14

### Added

- 在「系统配置 → 刷机与接线 → 本地镜像导入」可开启 rapidgzip，加速首次解开本地 `.tar.gz` 镜像。默认继续使用 pgzip，URL 极速刷机保持原样。
- 代理保管 MCP 令牌时，可用 `prepare_direct_upload` 为一个待上传文件申请临时凭证。上传程序可通过 HTTPS 直接向工位追加和封存文件，原授权留在代理中。

### Fixed

- 采集器正常重启后，核实原串口连接仍然有效时保留板级占用。换板、拔线和身份未确认时仍需核实。
- Windows 连续升级时，旧版清单遗漏的 Python 模块不再阻止安装。安装器保留这些文件，清理已核实的旧组件，并在升级成功后移除空目录。
- 从工位生成 AI 授权时，默认复制接入说明和 MCP 配置。可展开原始配置单独复制 JSON。
- 串口识别会先分段发送命令并逐字节核对，传输不完整时停止执行。识别超时后若仍保留串口，主访问用户可从输入失败提示打开原任务详情。设备列表也会说明已读到板号但占用待恢复的情况。

## [1.19.188] - 2026-12-14

### Changed

- 管理员分享日志行时，链接默认附带 7 天工位权限。社区版为旁观者，内部版为操作者。复制前可改为「仅复制位置」，也可在「协作与授权」撤销邀请。
- 工位在接板子的电脑上统一安装和升级。浏览器、命令行与 MCP 仍支持远程访问，资源中心仍可独立部署。
- 工位设置只管理当前机器。五个 MCP 设置工具移除 `target` 参数，调用方式见[工位设置工具](docs/modules/mcp.md#工位设置工具)。

### Fixed

- 修复打开日志定位链接后，管理员登录会丢失设备和日志行的问题。
- 修复全新安装时多个服务同时初始化授权数据库，偶尔导致 Agent 服务无法启动的问题。
- 修复首次设置时工位证书已经签发、浏览器却一直停在 HTTP 的问题。向导会给工位域名留出约一分钟生效时间，再尝试证书包含的 IP 地址。浏览器无法建立可信连接时会保留当前页面并提示原因。
- Ubuntu 工位现在会读取安装包预置的组织镜像地址。即使公开镜像目录暂时不可用，也能切换到「组织镜像」。已保存的自定义设置继续生效。
- K3 默认临时加载器保留 USB 3.0 传输，关闭 U1/U2 链路省电，减少大块数据传输中断。刷写时未收到完成应答的数据块会在任务记录中标明。
- URL 极速刷机切换 USB 速率后会重新核对已选系统盘。盘位和容量一致时保留选择，无法确认时停止准备，避免退回自动选盘。
- 从「电源和启动」进入刷机模式后，工位会自动核对新连接。再次打开刷机工作区时，同一次 USB 连接可沿用核对结果。
- 修复设备页准备自定义 Fastboot 序列时，已绑定控制槽位的板卡仍被提示重新绑定的问题。准备裸机序列时保留 BootROM，确认运行前可核对启动阶段。
- 修复部分 USB 集线器切换速率后要等近半分钟才核对下载设备的问题。读取磁盘后会核实临时加载器，避免磁盘列表已返回却无法继续刷机。
- 修复 Windows 从旧版升级时因遗留的 `device_agent_worker.py` 停在“正在准备安装”的问题。安装器只清理与旧版安装包内容一致的脚本。
- 修复旧版工位保存过默认配置后，升级可能无法启动的问题。
- 修复 Windows 工位拒绝未授权的 MCP 请求时，部分客户端收到连接重置、看不到 HTTP 401 的问题。
- 资源中心不再把仅限工位主访问的身份识别列为可分配任务。旧分配仍能按原编号查询结果和释放占用。

### Removed

- 取消单独更新和回退 Web 的入口，移除 `/api/update-web-rollback` 和 `/api/backend-settings`。升级和回退使用原渠道的整包。
- 退役 Python 工位实现及 `/decklabctl.py`、`/serialctl.py` 下载。使用随包的 Go 命令行、[HTTP API](docs/reference/http-api.md) 或 [MCP](docs/modules/mcp.md)。

## [1.19.187] - 2026-12-13

### Changed

- Ubuntu 和 Windows 工位改用 Go 运行采集器、网页服务、MCP、Agent 和管理命令。安装包不携带 Python 运行时，工位启动和日常使用无需系统 Python。开发和构建仍可使用 Python 工具。
- 网页和 MCP 共用工位的任务、设备授权及执行回执。独立更新 Go 网页服务前，旧版工位需先升级完整安装包。仅更新浏览器资源时仍需核对目标版本。
- 串口读错后，工位核对原设备实例和连接记录再恢复采集。重开的串口使用新连接编号，旧终端需要重新取得输入权。
- RDP 连接统一使用 FreeRDP。升级后可继续读取旧版域账号和 xrdp 地址。使用自签名证书时，请核实服务器指纹并在连接设置中固定。
- 保存过的设备 Agent 模型配置损坏或无法读取时，设备助手会显示为未配置，避免意外将画面发送到其他模型。

### Fixed

- 修复 K3 复用内存训练结果时可能误报缺少加载器的问题。读取 NOR、准备刷机和启动临时系统时，按加载器镜像头声明的有效长度校验数据。
- 修复原生安装包完成校验后，汇总结果仍尝试读取旧版 Python 清单字段的问题。
- 修复网页启动 ADB 或 SSH 终端后可能无法直接输入的问题。后台任务沿用提交时核对的网页标签页标识。
- 保留完整中文接口别名。超出历史注释长度的别名不再阻止板卡识别。
- 自定义刷机加载器目录时，仍能找到随包提供的 Fastboot 示例和内存启动工具。
- 升级和回装时先核对 Agent 是否空闲。因安装渠道不符而拒绝回装后，恢复本次安装停下的服务。

## [1.19.186] - 2026-12-13

### Changed

- 此候选版在实板验收时发现 K3 加载器问题，未发布安装包。上方 1.19.187 条目包含本轮迁移内容。

## [1.19.185] - 2026-12-13

### Added

- 在「管理接线」中可以按槽位识别一块或多块板卡。使用支持读取板号的控制器时，工位先核对板号、下载 USB 和串口回显，再逐槽保存。任务详情列出每一步的结果和未完成的原因。
- 可以对已保存的槽位执行复位核对。核对会重启板卡，不修改接线。刷机工作区可以从已绑定板卡直接进入下载模式，进入下载模式不会写入镜像。
- 主访问可以给物理串口按顺序编号、按接口查询连接历史，并通过 MCP 使用 `identify_boards_at_control_slots`、`verify_control_slot` 和 `enter_bound_board_download`。使用这些工具前须确认允许复位的板卡和槽位。

### Changed

- 设备列表区分当前连接、历史记录和待核对的接线。换板后不再沿用上一块板的下载状态。只有串口配对证据时，页面会提示等待识别板号。
- 刷机任务保留步骤、失败原因、清理结果和写入风险。提交后断线时按原请求编号查询结果，避免重复发起操作。

### Fixed

- 修复 MCP 客户端反复建立订阅后占满网关连接的问题。工位不再声明工具清单会动态变更。
- 注册库暂时无法响应时，串口继续接收输出，网页暂停需要核对身份的写操作。恢复后重新核对连接和接线。
- 修复批量任务被拒后仍显示等待、旧回执覆盖新任务和补存接线时意外改变 Agent 权限的问题。受限访问无法读取或取消主访问的批量识别任务。

## [1.19.184] - 2026-12-10

### Added

- 中心网页改为多页。首页显示工位的域名、指向的 IP、证书和在线状态，资源调度移到 `/resources`，新增接入说明 `/connect`。首页默认需要连接项目，内部部署可用 `public-stations` 免登录显示。
- 设备列表新增「接线指引」入口，有空闲控制槽位或还没有接入板卡时突出显示。
- 逐板接线新增「只接日志串口」，不需要控制器、控制槽位和刷机 USB。
- 中心可以直接应答工位 DNS 区。自动登记的工位得到「工位名.工位区」域名，此前只有 IP 证书的工位在下次续签时补上域名。
- 自动登记的工位 IP 变化后，中心核对新 IP 仍在自动登记网段内，再同时更新登记 IP、证书名称和 DNS 记录。旧 IP 不保留，换走的工位留下的 IP 可以立即分给其他工位。此前工位换 IP 后证书申请会被拒绝，需要管理员处理。
- 自动登记的工位可以在初始化向导中修改工位名称，中心同步修改域名并换发证书。
- 设备列表新增「按接口」排序，按串口线所在的物理 USB 口排列，离线板卡留在原位。工位管理员可在「USB 接线」中给每个口起别名，列表按别名排序，并显示已命名但当前没有板卡的空接口。
- MCP 新增 `reboot_to_bootrom`，一次调用让板卡回到 BootROM 下载模式，并返回核实过的 USB 下载目标。从 BootROM、SPL、U-Boot 或系统中调用都适用。
- 板卡维护者可以恢复授权板卡上的任何占用，包括执行占用、刷机任务、板卡用例、属于该板卡的工位镜像准备、清理失败的后台任务和团队任务。此前只有工位管理员可以恢复其他人留下的占用。网页具名邀请的维护者作用于整个工位，Agent 授权和中心授权只作用于各自的板卡范围。恢复仍须填写原因，采集服务在服务端核对板卡范围，并在板卡事件中记录恢复者。中心分配留下的占用仍只能在中心处理。MCP 新增 `recover_board_lease`，`confirm_task_recovery` 和 `confirm_image_preparation_recovery` 对维护者开放。
- 维护者可以使用网页设备助手，权限与管理员相同，包括执行板端命令、旁观共享终端和操作桌面，但只能作用于授权的板卡。每个人只能看到自己的会话。模型配置和运行环境设置仍只有工作站管理员能改。维护者发起的操作记在该成员名下，不再记成管理员。
- MCP 新增 `get_board_stage`，根据本板在线 USB 下载目标和串口启动横幅判断板卡停在哪个阶段，并在 `basis` 中说明判断依据。
- `get_task` 和 `get_flash_events` 可以用 `wait_seconds` 等待变化，`get_task` 还可以用 `until="terminal"` 等到任务结束。`run_fastboot_sequence` 可以等待序列结束，并返回逐步结果。
- `list_devices` 可以按 `device` 只返回一块板，并用 `compact` 精简返回字段。`read_live_log_preview` 可以用 `tail_lines` 和 `grep` 只取需要的行。
- 自定义 Fastboot 序列的 `wait-usb` 改为写启动阶段：`bootrom`、`spl` 或 `uboot`。芯片名不再接受，保存时直接报错，因为芯片名分不出 SPL 和 U-Boot，还会丢掉对 BootROM 的检查。

### Changed

- 工位初始化向导在证书签发后自动转到工位 HTTPS，登录后直接显示逐板接线。当前浏览器打不开该地址时，向导留在原页并说明原因。

### Fixed

- 板卡停在 SPL 时进入下载模式，第一次就能成功。此前控制器复位后，旧固件的 USB 枚举可能先被选中，因读不到板号而让任务失败。现在无法证明身份的枚举会被放弃，任务继续等待板卡的下一次枚举，最多 30 秒。读到其他板号或匹配到多个设备时仍然直接失败。
- 板级授权的 Agent 可以读到接线版本，用 `start_task` 执行硬件任务时不再因为缺少 `wiring_revision` 返回 409。
- 通过 HTTPS 监听访问终端流时不再报 `slot` 属性错误。
- 进入下载模式的任务失败时，回执保留采集端给出的原因，便于区分目标被占用、匹配到多个设备和设备消失。
- 自定义 Fastboot 序列的 `wait-usb` 改由 DeckLab 执行：按同一 USB 端口链或相同的板卡序列号（USB 描述符或探测读到的 EEPROM）认定重新枚举的板子。此前调试版 U-Boot 在 USB 3 超高速一侧枚举时路径变了，序列会报找不到新枚举。现在新枚举仍要通过板卡身份核对，阶段不符（例如掉回 BootROM）时直接失败，任务转到新的目标代次后再继续，结束时在 `result.flash_target` 返回最后核实的目标。Windows 工位用同样的规则。
- 中心管理员可以为自动登记的工位分配域名。分配时须保留登记 IP，工位随后签发同时覆盖域名和 IP 的证书。此前自动登记的工位只能签发 IP 证书，加上域名后证书申请会被拒绝。
- `reboot_to_bootrom` 返回的 `flash_target` 可以原样传给 `run_fastboot_sequence` 和其他刷机工具。此前其中的 `serial` 字段不符合参数格式，调用会被拒绝。现在 `serial` 可选，传入时须与该连接代次核实的板号一致。
- 带等待的 MCP 工具在 45 秒内返回。此前 `run_fastboot_sequence(wait_seconds=60)` 遇到 67 秒的任务时，客户端会在 60 秒报超时，拿不到结果。现在任务仍在进行时，回执带 `timed_out` 和继续等待用的 `get_task` 调用。
- `get_board_stage` 在 SPL 卡住时不再同时给出 `usb_stage: bootrom`。BootROM 留下的旧枚举改为标记 `stale`。
- `wait-usb` 在真板上能从 BootROM 走到 SPL 再到 U-Boot，K3 和 K1 都已验证。同一端口链上的新枚举按任务独占的端口认定，不再要求 SPL 报出板号；SPL 本来就不报，此前每次都等满 60 秒失败。SPL 和 U-Boot 答的 `version-bootloader` 相同，现在按是否报出真实板号区分，U-Boot 的默认值 `0123456789ABCDEF` 和 `dfu-device` 这类占位值不算板号。USB 描述符序列号不区分大小写。加载器先枚举、Fastboot 还没应答时（K1 SPL 约 150 毫秒后枚举），工位会重新探测，不再直接失败。
- `run_fastboot_sequence` 等待期间不再返回 409「USB flash connection changed」。此前传入带 `serial` 的目标时，`wait-usb` 把任务移到新代次后，读取事件会按原代次重新核对板号而失败，任务其实还在执行。
- 序列停在 `wait-usb` 时，超时回执带 `waiting`，说明在等哪一步、哪个阶段和超时。板卡被任务占用时，423 回复带 `blocking_task_id`，指出占用它的任务。
- 维护者恢复占用在正式工位上可用。此前采集端查不到注册库，`recover_board_lease` 返回 503。中心分配的核对改由注册库完成；中心维护票据授权的成员留下的任务，只能由该成员或中心处理。

## [1.19.183] - 2026-12-10

### Changed

- 工位初始化向导分开显示中心登记和 HTTPS 证书状态。逐板接线将槽位 1–3 合并为一组复位接法，保留槽位 0 的电源键接法。
- 设备页可以复制当前板卡的任务提示，也可以把提示和 MCP 配置一起复制给 AI。页面显示实际复制的内容。普通工位默认签发全板授权，中心分配继续使用单板授权。
- 每份 MCP 授权生成独立配置名，同一工位地址下的多份配置可同时导入支持按名称保存的客户端。

### Fixed

- 已绑定的槽位也能查看接线图。切换示意图时，实际用于识别和保存的控制器槽位保持独立。

## [1.19.182] - 2026-12-09

### Added

- 内部工位首次安装后可通过向导自动登记中心。中心核对当前工位 IP 和唯一名称，只为核实的 IP 签发证书。证书生效后从工位网页入口转到 HTTPS，工位提前续签。
- 逐板接线向导提供 Pico-ITX、CoM260 Kit 和 MUSE Pi Pro 的控制线、串口线序、刷机 USB 位置，以及随槽位选择高亮的控制器实拍图。

### Fixed

- 识别已登记板卡时，任务详情会说明原设备仍被占用或占用待恢复，并给出处理入口。

## [1.19.181] - 2026-12-09

### Fixed

- 识别设备遇到原任务占用时，网页可直接打开占用任务，正常的占用拒绝不会中断工位采集。
- Windows 采集 ESPHome 串口控制器时保持调制解调器控制线关闭，避免收放串口时通过控制线触发复位。

## [1.19.180] - 2026-12-09

### Added

- 内部工位可使用一次性部署文件自动登记中心并申请工位证书。首次登录后的初始化向导显示 HTTPS 状态，并引导逐块核对和保存接线。

### Changed

- 中心调度提交分配和操作后立即唤醒工位。中心网页等待分配和回执更新，断开后沿用原更新位置及操作编号。
- 从中心申请详情直接打开工位 DeckLab 中的授权板卡，或获取工位 MCP 权限。两者沿用本次分配的租约，直连写入记录实际操作者。

### Fixed

- 工位默认优先登记证书的域名。维护入口分别提示工位离线、HTTPS 地址问题和板卡未开放维护权限。

## [1.19.179] - 2026-12-09

### Added

- 单板维护者可通过网页和 MCP 读写自己打开的桌面会话的文本剪贴板。
- 单板维护者确认后，可停止自己发起的刷机任务的剩余回读校验。
- 单板维护者可在网页和 MCP 上修改授权板卡的显示名称及其日志别名，操作记录保留发起者。
- 单板维护者可在网页和 MCP 上为授权板卡准备和编辑自己的镜像。改动生成可重新预览的新镜像，保留原镜像。

### Changed

- 工位在同一张列表选择板卡和共享权限。新共享的板卡默认使用维护者权限，已共享的板卡沿用原权限。
- 中心在申请详情提供打开工位维护网页和获取工位 MCP 权限的入口。

### Fixed

- Windows 单进程工位上报维护权限时使用当前生效的 HTTPS 地址。
- 恢复识别没有版本标记的授权数据库，保留已撤销的凭证和已使用的单板维护票据。

## [1.19.178] - 2026-12-09

### Added

- 单板维护者可通过网页和 MCP 自动连接已允许 AI 的桌面，运行本地用例并读取原轮次和串口归档。已核实的 USB 目标也可读取板载序列号和基础 MAC。
- 刷机工作区自动排除已认出的其他板卡，优先核对已知刷机口或唯一待核对的下载连接。自定义 Fastboot 可点「准备下一轮」，执行确认会显示当前下载阶段。

## [1.19.177] - 2026-12-09

### Fixed

- Windows 分进程工位在启动 Web 和采集服务时沿用同一个 HTTP 监听配置，重启后恢复各 HTTPS 入口。

## [1.19.176] - 2026-12-09

### Fixed

- 刷机工作区的后台识别和「准备设备」共享同一 USB 核对。端口临时被占用时可再次点「准备设备」，先核对原连接。
- 工位重启时先读取启动命令中的监听地址，再校验已保存的 HTTPS 监听配置。

## [1.19.175] - 2026-12-09

### Added

- 中心签发的单板维护者可在网页和 MCP 上运行该板的 TitanX 团队用例，查看该次运行的单轮记录。MCP 可核对该板的 ADB 接线。

### Fixed

- 刷机工作区复用同一 USB 连接上已核实的 BootROM 身份。设备重新枚举后优先检查本次核实过的 USB 路径。当前板卡未核实时，自定义 Fastboot 提供「准备设备」。

## [1.19.174] - 2026-12-09

### Added

- 中心签发的单板维护者权限可通过网页和 MCP 旁观该板已打开的远程桌面。旁观核对当前板卡连接，输入仍由原操作者控制。

## [1.19.173] - 2026-12-09

### Changed

- 自定义 Fastboot 准备下一轮时优先沿用本次工作区刚核实的 USB 插口，并核对重新出现的设备。
- Windows 统一打包脚本在每次构建的临时目录组装程序并核对安装。交付包和验收回执各自保留。

## [1.19.172] - 2026-12-09

### Added

- 单板维护者可从网页或 MCP 使用 URL 极速刷机、读取 K3 磁盘和修改第二级启动介质。准备与确认沿用原维护凭证和 USB 连接核对结果。
- 单板维护者可以准备授权板卡、预览和确认分区写入，并在确认原进程已停止后解除自己发起的刷机任务占用。
- 从中心进入工位后，可用受限权限接管共享终端、运行图形用例并查看原截图和操作回放。
- 下一轮刷机优先在已知刷机口核对板载身份。其他已核实的板卡在下载模式时，仍可自动核对唯一待识别的候选设备。

## [1.19.171] - 2026-12-09

### Changed

- 刷机工作区复用当前 USB 连接的身份核对结果。连接变化时优先检查该开发板上次核实的刷机口。
- 设备页在已知接线找到唯一的下载加载器时，自动核对板载序列号。BootROM 下可从「准备设备」发起核对。
- 工位可接受中心签发的单板维护票据，提供该板的网页和 MCP 维护权限。Kubernetes 中心默认使用 Go 镜像。

## [1.19.170] - 2026-12-09

### Fixed

- 自定义 Fastboot 结束后，可在下一轮重新准备原开发板。旧 USB 连接未通过身份核对时，页面保留已保存的序列，并等待新的设备验证。

## [1.19.169] - 2026-12-09

### Added

- 支持指定内置 HTTPS 监听的工位 IP，可将同一端口上的 Tailscale 地址留给 Tailscale Serve。

## [1.19.168] - 2026-12-09

### Changed

- 工位接线汇总已保存的 USB 串口与 Home Assistant 槽位绑定，并可直接打开对应编辑表单。
- 设备名称、串口探测及高级配置提供表单编辑。插件市场分别显示内置 ESPHome 板控和独立驱动状态。
- 补全接线、设备偏好、刷机和任务详情的英文文案。
- 自定义 Fastboot 可在连接刷机 USB 前浏览和复制内置诊断模板。
- 修复网页打开自定义 Fastboot 时因标签页编号导致序列列表加载失败的问题。
- 刷机工作区分别提示设备准备和写入确认。支持读取磁盘清单时自动选中已核实的唯一系统盘，多盘由操作者选择。
- 网页标签页编号通过请求头传递，终端接管和任务继续使用同一页面标识。

## [1.19.167] - 2026-12-08

### Added

- 工位可向资源中心申请和续期 HTTPS 证书，也可自带证书或使用工位自签证书。设备分享和 MCP 使用已配置的 HTTPS 入口。
- 维护者可以为授权板卡创建 MCP 接入，并在已核实的 USB 下载设备上运行自己的 Fastboot 序列。
- 内部安装包可附带 Fastboot 裸机诊断示例，从网页或 MCP 复制命令和载荷到用户工作区。

### Changed

- 自定义 Fastboot 将命令和载荷按工作目录保存在「已下载」，可替换文件并复用序列。
- URL 极速刷机合并读盘入口，可按需读取分区和系统版本。任务详情显示执行结果、通路和发起人。

### Fixed

- 工位可用 Ubuntu 22.04 自带的证书库申请和续期中心签发的 HTTPS 证书。

## [1.19.166] - 2026-12-08

### Fixed

- 中心签发和工位安装 HTTPS 证书时，支持中间 CA 中只允许子域名的名称约束，并继续校验完整证书链和地址范围。

## [1.19.165] - 2026-12-08

### Added

- 工位可向已注册的中心申请及续期 HTTPS 证书，支持批准的 IP 和域名。设备、日志和 MCP 分享默认使用中心分配的地址。
- 网页允许切换中心签发、自带证书和工位自签，并可在诊断中查看签发状态及到期时间。
- 自定义 Fastboot 工作区可由用户添加文件和目录，按文件名执行 `fastboot stage`，并可在保留引用名的情况下替换文件。
- 「已下载」按目录显示已保存的 Fastboot 序列，内含相对路径和可下载的 `fastboot.txt`。从其他板卡的普通刷机工作区可选用同一序列。
- 维护者可在网页或 MCP 管理自己的自定义 Fastboot 序列，并在已核实且授权的板卡上执行。

### Changed

- Windows 和 Ubuntu 完整包在构建前检查工具链。Windows 构建可直接指定 Inno Setup 编译器路径。
- 刷机工作区把 USB 检测、目标盘和板载维护操作分组，便于看到当前目标和可用操作。
- URL 极速刷机根据 USB 连接和读取选项显示检测 USB、进入下载模式、读取磁盘列表或读取分区与系统版本。
- 任务详情优先显示执行结果、当前或最后阶段、通路和发起人。执行步骤按时间展示，请求编号及原始回执可展开查看。
- 刷机任务分别显示写入和校验结果。常见的板控失败给出下一步检查提示。

### Fixed

- K3 使用 USB 2.0 临时加载器时，URL 极速刷机可按已核实的刷机口重新进入下载模式，接着尝试 USB 3.0，也可保留当前连接继续刷机。

## [1.19.160] - 2026-12-08

### Changed

- Ubuntu 和 Windows 安装版默认允许从局域网访问。首次在工位上设置管理员密码，之后本机和远程管理员使用同一个登录入口。
- 网页邀请和 Agent 令牌共用查看、操作、维护三种角色。拥有委派权的协作者可以授予 Agent 自己的角色或更低的角色。
- 刷机工作区遇到板级占用时，管理员可以核实原操作结束，确认接管后再进入下载模式。顶栏版本号提示已检测到的新版本。

### Fixed

- 网页分享访客可以在刷机前读取板载身份。序列号和 MAC 修改仍需要主访问身份。
- 网页分享访客可新建 ADB 会话，终端和历史记录显示访客编号。
- 新增「协作与授权」。为网页协作者配置姓名和操作权限，在同一入口管理 Agent 令牌。ADB、SSH 会话记录发起者。
- MCP 提供本地镜像直传入口，并在单板授权无法核实 USB 目标时说明网页上的核对步骤。
- 板级执行占用待恢复时，任务提示说明由管理员核实原操作结束并恢复占用。

## [1.19.157] - 2026-12-08

### Changed

- 设备信息按链路、板卡身份、网络和登录分组，原始探测输出默认折叠。
- 板控插件市场按插件显示下载校验、解压和安装状态。安装完成后可展开查看接入说明。
- GitHub 发布附件使用统一的 SHA-256 清单。

### Fixed

- 网页安装板控插件时按工位接口提交，避免终端会话编号导致请求被拒绝。
- 远程用户可以从管理入口登录。插件市场和图形用例会提示需要的访问权限。本机管理员可从设置复制工位访问密码。
- 资源共享支持由本机反向代理提供的已配置 HTTPS 入口，保留管理员认证和页面来源校验。

## [1.19.156] - 2026-12-08

### Changed

- 刷机工作区按需加载。加载失败可重试，切换板卡后会丢弃旧的打开请求。
- 安装包只交付工作台实际使用的前端脚本。Ubuntu 22.04 可从完整 Debian 包生成含系统依赖的离线安装介质。
- 减少串口输入检查板卡占用所需的数据库查询。

### Fixed

- 工位诊断显示管理控制器的证书、板卡身份和处理器识别问题。管理控制器返回的占位序列号不能用于确认板卡身份。

## [1.19.155] - 2026-12-08

### Added

- 调度中心的网页和 MCP 可查看工位上报的版本。

### Fixed

- Windows 安装后可直接运行图形用例，无需另外安装 Microsoft Visual C++ 运行库。
- 文件传输记录会显示板卡拒绝 SSH 登录等具体原因，方便检查对应板卡的连接设置。
- 分离部署的 Web 和 MCP 可在采集节点安装板控插件，使用采集节点当前版本和发行渠道。

## [1.19.153] - 2026-12-08

### Added

- 工位继续在后台运行图形用例。完整安装包内置 PraisonAI Rust 执行器，图形用例无需容器引擎，可查看实时步骤和归档回放。
- 网页系统配置可以查看和安装支持的板控驱动。MCP 提供对应的工位管理工具。

### Changed

- 网页设备助手由当前浏览器推进模型和工具请求，工位保留会话及步骤记录。图形用例可以在关闭网页后继续执行。
- Ubuntu 和 Windows 以各自的完整安装包为主。Windows 新装和整包升级时默认独立运行网页、采集器和图形用例执行服务，保留用户明确选择的单进程设置。
- 测试和打包从 TypeScript 生成网页资源。源码开发模式会在首次成功构建后启动，后续修改页面可直接刷新查看。

### Fixed

- Windows 内部版在原目录整包升级时，核对并沿用已安装的 TitanX 组件。
- Ubuntu 内部版整包升级会保留已安装的 TitanX 执行器，继续使用原工位配置。

## [1.19.152] - 2026-12-07

### Fixed

- URL 极速刷机同时选择系统盘和 NOR 时，扩大读取 TAR 分区表的缓冲范围。若预读超出上限，任务回执标记为尚未写入。
- 从刷机记录继续确认内置分区表时，等待当前 USB 连接的探测结束，避免确认被设备占用拒绝。
- 仅授权当前串口连接时，尝试建立 SSH 或 ADB 会话会提示使用板卡授权。
- 识别当前 Windows 用户安装的 Rancher Desktop，供安装程序和离线安装脚本使用。

### Changed

- 不同板卡的串口输入可以并行准备审计记录，减少同时操作时的等待。

## [1.19.150] - 2026-12-07

### Added

- Windows 安装器可选安装 Rancher Desktop。离线介质可以校验 Rancher Desktop 和 WSL 安装器，并把 Hermes 导入本机 Moby 引擎。

### Fixed

- 工位整包升级遇到未释放的板卡任务时，可以从更新提示打开原任务详情。
- Windows 和 Linux 构建使用相同的 Hermes 源文件字节，便于两个平台共用离线镜像。

## [1.19.149] - 2026-12-07

### Changed

- 用例库按需加载，直接使用工作台的图形回放接口。加载失败后可重试，切换板卡后会丢弃旧的打开请求。
- 移除已由 Preact 接管的终端、设备列表和管理页面渲染逻辑，以及旧版远程 MCP 回环适配层。

### Fixed

- 分配期间工位短时断网时，中心有更长时间等待工位恢复，再回查原申请和任务。

## [1.19.148] - 2026-12-07

### Added

- 远程 MCP 可以跟踪设备助手的实时文字与执行步骤，并按原运行编号查询图形用例的回放及截图。
- 工位更新状态列出本机网页可提供的整包安装、独立网页更新、回滚及可选组件安装。
- 可旁观、接管和交还共享串口、ADB 与 SSH。任务回执记录实际通路，主访问 MCP 可按权限核对板载身份、启动介质及恢复占用。
- 资源中心网页和 MCP 共用项目授权、设备分配和串口归档。工位可独立选择安装桌面和板控组件。

### Changed

- 镜像商店、设备助手和工作台任务按功能组织 Preact 与 TypeScript 源码，清理九个已并入工作台的空脚本。
- 从新版本起建立 Windows 和 Ubuntu 的升级验收基线。
- 网页、远程 MCP 与内置 Agent 共用工具参数检查。远程 MCP 按当前凭据提供工具目录。

### Fixed

- 从任务回执打开共享终端时，先核对原会话仍在线。已关闭的会话会留在历史中。

## [1.19.135] - 2026-12-05

### Changed

- 板控优先走 USB 串口，串口不可用且动作尚未发送时，自动使用该板已保存的 Home Assistant 接线。
- 控制窗口、后台任务和任务详情显示执行回执记录的通路。板间复制显示两端通路，远程桌面输入记录连接协议和传输方式。

## [1.19.134] - 2026-12-05

### Fixed

- ESPHome 串口控制器明确拒绝重叠的电源按键请求时，显示电源键繁忙并释放本次任务的板卡占用。

## [1.19.133] - 2026-12-05

### Fixed

- 工位接线支持从网页保存控制板本地编号，以及保存和移除串口控制接线。

## [1.19.132] - 2026-12-05

### Fixed

- 串口槽位识别可正常记录控制器端口和发送状态，避免命令尚未发出时出现板控结果未知。

## [1.19.131] - 2026-12-05

### Changed

- 控制槽位识别让板卡进入下载模式，核对刷机 USB 与原串口后读取板号，无需等待系统登录。
- 可以在确认框中将板卡从原 Home Assistant 槽位移交到新槽位，一次保存两边的变更。
- 内置 K1 和 K3 刷机 U-Boot 默认输出信息级日志，可以用 `log level 7` 查看调试日志。K1 和 K3 的首级加载器也提高了日志级别。

## [1.19.130] - 2026-12-05

### Added

- 工位可以保存并重复运行自定义 Fastboot 命令序列。刷机任务记录实际使用的执行器、主机 USB 连接变化和命令应答。
- 在待识别设备的槽位接线中，可用串口控制器复位板卡。DeckLab 从原串口识别设备后，即可保存接线。

### Fixed

- 手机连续滑动时，实时串口和归档终端会跟随手指滚动。
- 串口识别在等待登录提示时结束，会释放占用。任务详情可复查需人工确认的旧占用。

## [1.19.129] - 2026-12-05

### Fixed

- 普通刷机可预览带确认提示的固件包和系统包。设备检查完成后显示实际写入范围，确认后才开始刷写。

## [1.19.128] - 2026-12-05

### Changed

- 本地、TitanX 和图形用例的页面由 Preact 组件创建。切换用例来源时，保留已打开的执行结果和回放内容。
- 普通刷机、URL 极速刷机和内存启动共用 Preact 工作区操作栏。切换确认阶段时，保留原有目标盘和校验控件。
- 刷机工作区的镜像来源、目标设备、存储操作和板载信息由组件直接创建。预览更新耗时时，保留已展开的阶段详情和键盘焦点。
- 设备列表会分开显示 SpacemiT BMC 的可达性、板卡身份和管理代理状态。仅观察的档案不占用板卡，也不增加在线设备计数。
- 终端记录侧栏由 Preact 创建。切换历史日志、会话、任务或性能记录时，各面板保留原来的状态，终端会话和尺寸保持稳定。
- Go 工位进程统一判断刷机、内存启动和 TitanX 用例的任务容量。队列满时，按原请求编号仍可查到已接受的任务。
- 网页更新入口使用完整安装包升级。

### Fixed

- 刷机工作区能按物理 USB 位置探测刚进入下载模式的板卡。芯片下载模式未上报序列号时，可先读取板载身份，再继续刷机。

## [1.19.127] - 2026-12-05

### Changed

- 远程桌面工作区统一由前端组件管理。切换连接设置或悬浮状态时，沿用当前桌面画布与连接。

### Fixed

- 回滚到 DeckLab 1.19.50 时可以导出兼容的设备数据库副本，保留升级后新增的命令记录、日志别名和资源历史。

## [1.19.126] - 2026-12-05

### Fixed

- 内部安装包在验收时核对实际刷机执行器，避免板载身份读取、K3 下载速率、内存启动和 URL 极速刷机能力随构建输入回退。
- 进入下载模式超时时，操作记录分别显示控制器回执和 USB 枚举结果。

## [1.19.125] - 2026-12-05

### Fixed

- 刷机准备期间，镜像缓存检查集中查询仍被任务引用的文件，避免反复扫描历史任务。
- 读取镜像缓存引用或 USB 刷机设备超时时，仅本次查询报错。工位继续处理终端连接和其他任务。

## [1.19.124] - 2026-12-05

### Fixed

- 刷机预览在提交前核对请求大小。请求超过工位上限时给出错误，原设备连接和任务登记服务继续运行。
- 工位登记服务退出时记录故障类别，便于区分请求、数据库连接和回执故障。
- Windows 工位使用 Go 管理设备时，离线维护程序可将工位锁冲突显示为采集器占用。

## [1.19.123] - 2026-12-05

### Added

- 识别串口控制板后，可保存本地编号并为开发板绑定控制槽位。槽位 0 支持唤醒、开机和长按关机，可在串口无法下发时使用同一控制器的 Home Assistant 电源按键。
- Ubuntu 和 Windows 共用本地打包入口，复用准备好的依赖，输出版本、源码提交、耗时和安装包摘要。

### Fixed

- 多路终端旁观使用独立连接数限制，给任务与终端输入保留普通请求资源。
- 统一实时终端与归档的搜索状态，并修正窄屏悬浮桌面边界。

## [1.19.122] - 2026-12-05

### Added

- Windows 和 Linux 工位可以识别四槽位 ESPHome 串口控制器。在工位接线中绑定被控板，可为复位和下载模式设定 Home Assistant 兜底。
- Ubuntu 和 Windows 分离工位可在本机网页回滚 Web 组件，采集器、终端连接和正在运行的板卡任务继续运行。

### Fixed

- USB 拓扑将可核实的集线器速率分支放回同一物理入口，保留空槽位和直连板卡。终端工具菜单从当前按钮展开，放大终端后随按钮移动。
- 采集器暂时不可达时，工作台保留最近一次设备列表，CI 可继续读取原任务和串口偏移。
- 网页短暂断开时，实时终端从原字节偏移恢复同一连接的输出。Go 工位在文件传输下发前重新核对执行租约，板间复制同时核对两端。

## [1.19.121] - 2026-12-05

### Fixed

- 工位分别计量 Go 注册请求的排队时间和执行时间。设备目录读取超时后，采集器继续运行，并记录注册进程失联的具体阶段。
- 中心的 ADB 和 SSH 建连回执丢失后，可接回原会话。续租应答断线时，工位回读原租约的到期时间。
- 文件传输、极速刷机和终端整行输入使用原已确认的表单内容。远程桌面重连保留缩放，修改连接目标会清空旧密码草稿。
- Windows 离线介质在导入 Hermes 前核对已安装的 DeckLab 主程序是否来自同一套完整安装包。

## [1.19.120] - 2026-12-04

### Added

- 远程 MCP 和命令行可为文件传输选择串口、ADB 或 SSH。板间复制可以分别选择来源和目标通路，任务保留实际通路与校验结果。
- 板卡控制页面和远程 MCP 显示已配置 SpacemiT BMC 的单板可达性、身份核对结果和设备在线状态。

### Changed

- Windows 和 Ubuntu 默认用 Go 管理板卡、占用和已迁移的任务。新版沿用原设备档案、后台任务和日志。
- 工作台应用脚本由严格模式 TypeScript 构建。普通刷机、URL 极速刷机和内存启动可按原请求找回任务。覆盖确认继续核对原设备、USB 连接和写入范围。
- 图形回放保留相邻画面，回退一帧可以从缓存显示原图和点击位置。

### Fixed

- Go 工位允许图形用例在同一保留会话中打开桌面、截图、发送输入和关闭会话，并保留原输入回执。
- Go 工位可保存远程桌面连接并探测设备的已知地址。手工指定探测目标和保存连接配置需要主访问权限。
- 远程 MCP 返回原始回放截图时保留 PNG 类型，客户端可以按图片显示。
- Go 工位恢复同步设备识别与 USB 刷写测速。测速作为后台任务记录，写入测速结果不确定时保留设备占用，供人工核对。
- 离线完整包可核对 Docker 使用 containerd 镜像存储时导入的 Hermes 镜像。

## [1.19.119] - 2026-12-04

### Changed

- 新版 Windows 和 Ubuntu 工位默认使用 Go 管理设备、占用和已迁移的任务入口，沿用现有设备档案、任务和日志。
- 使用普通账户运行的 Windows 分离工位支持从网页单独更新 Web 组件。采集器和在途 Agent 任务继续运行，更新失败时恢复上一组件。
- Linux 的工位 Go 进程持有串口读取句柄。任务领取和取消沿用原有数据库，并与资源占用一起提交。
- 远程桌面入口和连接设置迁入类型检查的 Preact 组件，沿用已有桌面协议和设备配置。
- 刷机工作区用 Preact 统一显示镜像选择、机型提醒、读盘状态和写入结果。
- 轻量工位可按需安装 TitanX 组件。Windows 安装包去除桌面截图未使用的 AVIF 编解码器。

### Fixed

- Windows 正常关闭时保留仍有效的串口连接交接，并让 Go 注册库处理完待提交的记录。

## [1.19.117] - 2026-12-03

### Changed

- Ubuntu 工位可以单独更新网页资源和 Web 服务，继续执行原有板卡任务。更新失败会恢复上一组件。
- 工位使用 Go 核实设备身份、串口接入和任务能否开始，沿用已有板卡档案与后台任务记录。
- 后台任务、文件传输和共享终端使用类型检查的界面模块。恢复终端旁观后会显示当前操作者和实际权限。

### Added

- 工位可以退出资源中心，保存原分配和操作回执。重新接入需要新的注册码。

### Fixed

- GNOME 图形用例按板卡连接查找输入任务的回执，保留桌面会话编号供回放使用。

## [1.19.113] - 2026-12-03

### Changed

- 资源中心在有等待分配的请求时才扫描可用板卡。多个工位同时上报时，中心按顺序提交数据库写入。
- 网页按浏览器支持的编码提供压缩资源。再次打开页面时，浏览器可按内容校验缓存，只下载已变化的文件。
- 网页、远程 MCP 和资源中心从同一张板卡链路清单读取能力。新增能提供既有能力的链路可直接注册，单串口连接授权仍只公开该串口。
- 首页轮询只更新发生变化的设备卡片内容。查看最新输出时可以连续选中文字，已聚焦的按钮和拖动排序位置也会保留。

## [1.19.112] - 2026-12-03

### Changed

- 工位使用 Go 扫描串口归档，建立启动索引、查找命中行并统计结果。历史分享链接和字节位置继续有效。
- 多个串口、ADB 或 SSH 会话同时输出时，各自按顺序更新屏幕。旁观同一画面的客户端可以复用快照，最后一个会话关闭后释放空闲的解析进程。
- Ubuntu 完整包复用内容相同的桌面运行库，调整压缩格式并减少图形用例引入的系统依赖。安装后的桌面、刷机和终端入口继续可用。

## [1.19.111] - 2026-12-03

### Changed

- A workstation can expose authorized board links through Streamable HTTP MCP,
  register selected boards with a resource center, and serve graphical tests.
- Linux and Windows have a compact station package with an optional desktop
  runtime. The release manifest identifies its edition and matching components.
- The station provides USB topology, resource measurements, searchable logs and
  shared terminal sessions across the web UI and MCP.


## [1.19.50] - 2026-11-28

### Added

- Linux amd64 和 Windows x64 完整包内置 ADB、Fastboot 及其运行材料，DeckLab 自动选用内置 ADB。
- 在 DeckLab 用例库维护 TitanX 工位和板卡接入，支持批量登记、暂停和恢复。网页及板卡授权的 MCP 可运行或复测团队用例，包括已完成自动化、仍待评审的用例。
- 逐轮记录脚本正文预览与 SHA-256、实际执行命令、各阶段通道、板号核对通道、输出及退出码，并附同期串口归档。平台日志和命令回执可分别查看。

### Changed

- 团队用例按选定的 SSH、UART 或 ADB 通道上传脚本。SSH 优先使用在 DeckLab 验证并保存的账号。ADB 无法核对 SSH 主机身份时，可在已占用的 UART 上核对。
- 传输限额和实时输出缓存支持以 MiB、GiB 等单位查看和配置。

### Fixed

- 刷机工作区在读取板卡存储的同时下载或上传镜像时，各自在对应区域显示进度，避免进度卡片反复闪现。
- 改进刷机目标盘核对、USB 切换和写入状态提示，修复串口终端显示 GRUB 菜单时的尺寸处理。

### 实板验证

- 在 K1 工位用候选版本通过 DeckLab MCP 发起 TitanX「apt 查看软件包信息」用例，验证 SSH 上传、执行和逐轮回执。另在同一块板上验证串口传送、合并输出和退出码。TitanX 工位需要另行安装配套的 Edge 和 case-cli。

## [1.19.15] - 2026-11-26

### Added

- 从设备页打开 ADB 时，如果找不到当前板卡的在线连接，通过空闲串口检查板端 ADB 服务和 USB 事件。连接提示和任务详情记录诊断证据。
- K1 MUSE-Pi-Pro 支持读取并备份 NOR，以及单独预览和写入 OpenSBI。单分区写入要求整片回读校验。
- 点击版本号可检查 GitHub 正式版，获取版本化安装包和带 SHA-256 校验的 Linux 安装命令。
- 网页可查看 Web 和采集服务、HTTP 和 HTTPS 监听、配置修订及最近一次应用结果。设备页提供串口采集、输入占用、板卡身份和工位接线的诊断入口。
- 任务详情记录设备识别、SSH 和 ADB 建连、镜像下载与准备、电源控制及工位配对的执行阶段。远程桌面的关键操作记录自动发现、登录阶段和连接结果。

### Changed

- 普通刷机切换到指定分区时，在分区区域直接引导读取存储。需要重启进下载模式时先确认。
- 探测设置显示当前系统和自动登录策略，内置探测命令可按需展开。
- 板卡控制请求成功后自动关闭确认窗口，设备页保留回执。失败或结果待确认时保留窗口。

### Fixed

- 新建 ADB 会话、执行命令和启动板卡用例时，可按已核对的板号跟随新的 USB 端口。已提交操作继续使用原连接。
- 局域网模式的 HTTP 和 HTTPS 支持 IPv4 和 IPv6，分享地址覆盖 Wi-Fi、以太网和 Tailscale。内置 HTTPS 端口可单独配置，使用外部代理时可关闭内置监听。
- 保存 Debian 的 RDP 入口后，仍可通过 USB 检查首次设置状态。USB 调试不可用时显示检测失败的原因。
- 窄窗口接管 SSH 或 ADB 终端时，按后端支持的最小行数调整终端尺寸。

## [1.19.2] - 2026-11-26

### Changed

- 分别估算 EC、NOR 和系统盘的写入耗时。NOR 与 EC 显示当前步骤、已用时间及等待确认的状态。

### Fixed

- 刷机准备页在 NOR 分区的版本栏显示已核对的 CAB 版本，EC 版本显示在自己的区块。长文件名和版本信息可在栏内换行。
- 本次刷机记录按顺序显示执行命令及应答，探测和分段进度可在完整协议日志中查看。
- EC 更新后恢复刷机连接的默认等待时间，NOR 分区擦写使用独立超时。写入应答缺失时提示先回读核对。
- 文件缓存达到额度上限时，下载错误说明如何复用或清理控制机上的镜像缓存。

## [1.19.0] - 2026-11-26

### Added

- 本地 Debian 和 Windows 构建增加快速打包选项。Windows 可复用同一工作目录的打包依赖。
- 刷机工作区可按时间查看控制机的刷机记录和执行命令，设备离线时也能查看。

### Removed

- Windows 发布改为提供安装器。

### Changed

- 统一 DeckLab 的程序、命令、配置和服务命名。Linux 覆盖安装迁移原有配置和数据，Windows 继续使用已有安装目录。
- 按模块重写安装、运维、开发和接口文档。
- 本地 Windows 打包可复用已核对的冻结运行时。GitHub 并行运行 Debian 安装验收，标签直接使用同一主分支提交已构建并验收的安装包。
- 刷机准备页自动跟随 USB 下载设备的插拔和重新连接。从设备页打开时匹配当前开发板，多板连接时保留已选目标。手动刷新收在连接详情中。
- 普通刷机在宽屏并排显示开发板和镜像。默认收起镜像布局、文件管理和较少使用的镜像来源，刷写方式在性能配置之前显示。
- 普通刷机选中支持磁盘枚举的 K3 后，自动读取磁盘列表。多盘时先选目标盘，完整读取设备存储也可在设备区域直接发起。
- 设备页点击「换板」时显示板卡名称和序列号，确认后才解除串口和刷机关联。
- Windows 安装完成页和桌面快捷方式默认启动局域网有密码共享。内部安装包支持在共享就绪后自动调用 IT 已部署的防火墙工具。

### Fixed

- Linux 更名升级会迁移网页保存的旧版采集路径，并保留用户选用的其他设置。
- Windows 安装器在复制文件前检查目标目录是否被另一个登录会话中的 DeckLab 占用。

- 刷机确认超时后，工作区底部直接显示“重新检测设备”，可保留已选镜像并重新预览。
- Windows 密码共享启动时检查现有入站防火墙规则，已放行时跳过 IT 工具。可在安装目录只读查询指定端口。
- 刷机预览并列显示 NOR、EC、已选磁盘及保留的磁盘。NOR 分区映射和目标磁盘的 GPT 覆盖说明各自显示在对应介质下。
- 从镜像库选包后，若已识别多块系统盘，提示选择目标盘。
- 普通刷机在底部显示目标系统盘。预览沿用已选磁盘及配套固件，取消写入前的读取任务后可直接换镜像。
- 开发板接受 U-Boot 启动命令后，若控制机等不到新的 USB 刷机接口，刷机工作区会说明尚未写盘，并提示如何重新进入下载模式。
- K3 可为指定的刷机 USB 端口启用 USB 2.0 兼容加载器，解决加载 U-Boot 后设备消失，导致绑定槽位或读取存储超时的问题。其他端口继续使用默认加载器。
- 串口进入 Linux 后，首次观看启动日志可按浏览器窗口宽度显示，即使之前有过串口输入或正在等待登录。
- 临时加载器超时会标明是等待 SPL 还是等待 U-Boot 的 USB 下载接口。
- Windows 使用“局域网有密码”启动时，保存配置并重启后能正确读取旧进程退出码，正常退出时不再显示空错误。
- 修复 Windows 镜像商店下载和镜像上传在数据块末尾遇到特定字节时中断的问题。
- Windows 安装器升级运行中的标准本机或局域网主机后，按原端口和访问方式重新启动。首次交互安装可在完成页直接启动。
- Windows 局域网启动器先检查主机就绪状态，再创建访问链接。刷机页面区分 Windows USB 枚举、Fastboot 接口和串口配对状态。
- Debian 包升级时恢复服务启动顺序，清除失败服务的启动限流，并报告具体启动故障。

## [1.18.7] - 2026-11-25

### Added

- Web 服务同时提供 HTTP 和 HTTPS。支持控制机本地证书或管理员提供的证书。
- 设备「历史日志 → 操作记录」显示远程桌面通过 ADB 查询登录状态、读取连接设置和打开 USB 桌面的结果。
- 普通刷机列出板上各存储介质和可读取的 EC 运行版本。固件包带有适用的 EC 时默认选中更新，预览前可取消。
- 镜像详情显示固件组件版本，并按载荷摘要关联已核验的 CAB。
- 远程桌面可开启 GNOME 终端拖选复制，也可用 F8 向板上发送 Win 键及其组合键。
- 系统配置可保存团队用例平台地址和令牌，保存后即可浏览目录。

### Fixed

- 串口识别保留本次启动的系统类型，登录时显示系统和账号。后续启动日志滚出系统横幅后仍可使用对应镜像的默认密码。
- 终端允许在共享会话和固件界面使用指定字号，超出窗口时可滚动查看，也可切回自动适应窗口。
- 桌面画面编码队列已满时合并后续更新，避免因此中断鼠标拖选。全屏页面会提示 HTTP 对系统键的限制。
- 串口自动设置期间收到内核或启动消息时，日归档会保留在它之前收到的业务输出。
- 远程桌面支持从剪贴板面板双向复制粘贴文本，长按粘贴快捷键不会误触发复制。
- 全屏获得键盘锁后可向远端发送实体 Win 键。窗口模式提供直接发送 Win / Super 的按钮，避免两端同时响应。
- Debian 首次设置完成后，远程桌面自动切换到登录入口。服务启动过程中会短暂等待并重连。

## [1.18.0] - 2026-11-25

### Added

- 板卡用例库可浏览 TitanX 用例组、搜索用例并查阅步骤和预期结果。已关联工位可下发已评审的自动化用例，按原任务和执行设备核对逐轮回执。
- 控制机可向同机测试执行器返回本次连接已核实的 ADB 物理端口和板卡启动编号。

- 设备页提供独立的 ADB 终端、受管命令与串口记录。可按板卡同时打开多个会话，通过网页、CLI 或 MCP 读写。
- 本地用例支持逐条 Shell 命令、预期串口输出、超时和按轮浏览日志。板卡自动匹配 USB 调试接线，内置深度挂起用例支持 K1 与 K3。
- 远程桌面可通过已确认的 USB 调试连接打开 Debian GNOME 首次设置和 Bianbu LXQt 登录屏，MCP 支持按画面坐标拖动。

### Changed

- 开发板尚未进入下载模式时，刷机和内存启动可在当前工作区绑定控制槽位并继续原操作；URL 刷机同时显示下载和写入进度。
- 识别到 Buildroot 且确认 SSH 服务运行后，可直接使用镜像默认账号连接。重连后重新核对服务状态。

### Fixed

- K3 NOR 工作区可单独选择 FSBL 文件核对写入范围。
- 手机上打开历史日志后，板卡操作按钮可横向滑动，为串口输出保留可读空间。
- 串口回车、粘贴和手机短距离滚动更加稳定；远程桌面通过控制机的其他网卡访问后可直接重连。

## [1.17.74] - 2026-11-24

### Added

- 极速刷机商店可选用独立 Firmware 包，下载后进入普通刷机的 NOR 确认流程。已配对的固件也可以单独选用。
- 普通刷机、URL 极速刷机和内存启动记录实际发出的 Fastboot 命令、设备应答和加载文件。可以复制记录，也可以重开任务查看。
- URL 极速刷机的镜像商店显示配套 Firmware。同一芯片与 Debian 发行版只有一份匹配固件时，可跨构建日期配对。极速刷机覆盖系统盘，发现包内 NOR 分区表时会提示已跳过。需要更新 NOR 时，可从同一镜像位置进入普通刷机。
- URL 极速刷机可直接检测手动进入下载模式的设备、绑定控制槽位，以及读取并选择目标系统盘。
- 板卡页新增用例库，内置软件重启老化与深度挂起和 RTC 唤醒，支持后台运行、逐轮结果和异常串口日志下载。
- 新接入的板卡可从 Home Assistant 控制槽位进入下载模式，识别后再保存接线。

### Changed

- 从设备页打开刷机工作区时，顶部显示当前开发板和准备操作，普通刷机可直接进入下载模式并读取存储。首页入口仍优先显示镜像选择。
- 镜像工作目录改为文件列表与预览并排，JSON、YAML 等文本使用随包提供的 Ace 编辑器。
- 刷机详情先显示当前任务身份、阶段和最近的关键操作，完整命令与应答可展开或复制。
- 组织镜像仓库可填写 Nexus 根地址，由 DeckLab 探测浏览与下载入口。配置的组织仓库支持自签名证书。
- 工位接线沿用控制器槽位编号，从 0 开始。换板同时解除原串口、刷机 USB 和控制槽位关联，离线旧板的槽位可在核对后重新绑定。
- 新绑定默认允许 AI，在保存前可以取消。
- 加载器失败且未开始写入时，可在刷机工作区重新检测设备或确认重新进入下载模式，已选镜像可继续使用。
- 按 Keep a Changelog 1.1.0 整理公开版本说明。

### Fixed

- 串口终端尺寸同步提示浮于终端上方，显示和清除时不再改变终端高度。
- Debian 13 的板卡用例可正常创建临时服务。收到服务拒绝时显示原错误并释放板卡；触发结果未知时继续观察。
- RTC 唤醒用例只按板卡醒着的时间计算取证窗口，给唤醒后的内核日志留出写入时间。
- 读取设备存储时接收执行器的命令与应答记录，避免将这类记录误判为无效事件并中止读取。
- 单刷 NOR 固件时隐藏系统盘选择，固件预览不再继承上次的目标系统盘。清除待刷选择和删除镜像缓存有独立按钮，删除确认紧跟在镜像旁。
- 修复临时加载器从 USB 2 切到 USB 3 后，目标口存在历史任务导致刷机无法继续的问题。
- K3 读取存储时单独标记 MMC 初始化失败，保留已识别的 UFS 和 NVMe。
- 修复网页串口和 SSH 在 Vim 粘贴多行文本时出现的额外空行和缩进。

## [1.17.54] - 2026-11-23

### Changed

- 系统配置按日常任务分类，分别显示未保存、待重启和已生效，导入、导出与私密备份有独立入口。

### Fixed

- 保存单项设置会保留其他项目对启动默认值和外部配置文件的继承，修复分离部署中板卡后端图形配置无法保存的问题。

## [1.17.53] - 2026-11-23

### Changed

- Windows 安装器检测到兼容的 USB 刷机驱动后，跳过驱动安装选项及管理员确认。

## [1.17.52] - 2026-11-22

### Added

- URL 极速刷机可从镜像商店选择系统包并填入链接，确认后开始流式刷写。

### Fixed

- 镜像准备达到缓存限额时回收空闲解包缓存并重试，保留镜像包和编辑工作目录。

## [1.17.51] - 2026-11-22

### Added

- 普通刷机、URL 极速刷机和内存启动提供独立入口。普通刷机可从控制机导入已有压缩包或解压目录，内存启动也可导入已有系统镜像包。
- 支持 K1 MUSE Pi Pro 和 K3 Pico-ITX 从原始系统镜像启动 RAM 系统。刷写按加载器能力选择 gzip 或原样传输，K3 沿用原厂 USB 协商。
- 可通过工位控制器批量绑定板卡，也可为单块板重新绑定接线。
- 远程桌面支持 Ctrl+C／Ctrl+V 双向复制粘贴文本，RDP 可对同一地址和端口使用当前证书。

### Fixed

- 修复快速切换串口终端时偶发的滚动区报错。

## [1.17.40] - 2026-11-20

### Added

- 新增「刷写配置」：在 K3 板上实测 USB 下载、板上解压、写盘、命令开销和控制机压缩速度，约 10 秒。按耗时模型选出编码、压缩级别、段大小和是否后台写盘，保存为该 USB 口的配置。之后经此 USB 口的普通刷写和极速刷写都使用这套配置；没有自己配置的 USB 口沿用同型号最近一次实测。写盘测速读出 128 MiB 后原样写回，盘上内容不变。配置只影响速度，不改变写入内容。
- 刷写结果记录本次使用的配置。[刷写耗时模型](docs/reference/flash-performance.md#实测生成刷写配置) 说明测量方法、选择规则和 K3 实测结果。

### Fixed

- 修复极速刷写完成后不释放板子和 USB 口占用的问题：此前要先确认恢复才能再次刷写或读取。

## [1.17.39] - 2026-11-20

### Added

- 内置 K3 临时 U-Boot 由供应商 OpenSBI 启动、以 S 模式运行，新增 `unzstd` 与 `bgblk` 两条命令（补丁随包附带）。旧加载器或自定义加载器自动退回 gzip 与同步写盘。
- [刷写耗时模型](docs/reference/flash-performance.md) 加入并行解压、写盘重叠和 K1 实测参数（解压与 eMMC 速率），可按 USB、介质和 CPU 条件选择编码和段大小。

### Changed

- K3 刷写系统盘再提速：数据段在控制机切成独立 zstd 帧，板上用全部空闲核并行解压（约 1.2 GB/s，原单核 gzip 约 0.25 GB/s）。写盘在另一个核上进行，同时接收下一段，下一次写盘前确认上一次的结果。从 BootROM 起算，K3 开发板（NVMe，USB 2.0）同一 Bianbu Minimal 镜像：
  - 极速刷写 20.5 秒（含网络下载），1.17.38 为 32.8 秒，goflash 只刷系统盘为 49.6 秒；
  - 普通刷写装入环境加写盘约 21 秒，另需下载和准备镜像。
- 内置 K3 FSBL 在 USB 下载模式下复用板子保存在启动介质上的 DDR 训练结果，按正常启动的规则校验，不写板子。装入临时环境由约 10 秒降到约 5 秒。板上没有有效训练数据时照常训练。若板子停在这一步，DeckLab 提示重新进入下载模式；该 USB 口下一次改用每次都完整训练的原 FSBL。
- 普通刷写在后台提前读取载荷，稀疏镜像的空洞不再读盘；写入数据段由 256 MiB 降为 128 MiB，控制机内存峰值约 1.5 GB。

## [1.17.38] - 2026-11-20

### Added

- 新增[刷写耗时模型](docs/reference/flash-performance.md)：列出 USB 速率、压缩比、板上解压、介质写入和命令开销等变量，可按新条件估算耗时并选择参数。

### Changed

- K3 普通刷写与极速刷写使用同一套写盘流程：数据段在控制机 gzip 压缩，板上解压、核对长度后写盘；每段按实测 USB 和解压速率自动选择压缩或原样发送。主机压缩与板上下载、写盘流水并行，首段较小以尽早开始写入。
- 内置 K3 临时 U-Boot 启用原生 `CONFIG_PCI_INIT_R`，PCIe 只在启动时枚举一次，每条 NVMe 写命令的固定开销由约 1.1 秒降到约 6 毫秒；源码仍未修改。
- 普通刷写在写系统盘前不再把全部载荷重新读一遍计算摘要，改为写入时逐字节计算并核对，摘要不符时任务失败。
- 控制机压缩跟不上时自动降低压缩级别；极速刷写结果附带 USB、解压、写盘的实测速率。
- K3 开发板（NVMe，USB 2.0）同一 Bianbu Minimal 镜像从 BootROM 起算：极速刷写 32.8 秒（含网络下载），goflash 仅系统盘 49.6 秒；普通刷写写盘阶段 22.5 秒（1.17.37 为 118 秒）。

## [1.17.33] - 2026-11-19

### Added

- Linux amd64 和 Windows x64 安装包均内置 goflash 及 K1、K3 临时加载器。K1 对应源码可通过 [DeckLab Issues](https://github.com/qianqiu-2020/decklab/issues) 免费索取，详见包内 `flash-loaders/k1/SOURCE-OFFER.txt`。
- 镜像商店按系统、版本和变体浏览，可复用已下载的镜像。支持提前准备镜像、从控制机目录导入，以及组合选择 Firmware 和 OS。
- 关闭已完成的刷写后，再打开工作区进入准备页；进行中与待恢复任务继续保留。历史结果显示该次实际写入量。

### Changed

- K1、K3 系统盘整包刷写按镜像重建 GPT。预览可对照包内布局、板上布局和预计写入范围，刷写时显示当前分区和速率。
- 同一 USB 连接上确认整包范围后，执行阶段直接访问已选目标。K3 的后续分区复用刚读回的新 GPT。
- 设备列表支持个人排序、筛选和自定义切换快捷键；SSH 和远程桌面设置可配合串口使用。

## [1.14.0] - 2026-11-17

### Added

- 发布 Linux x86_64 与 Windows x64 完整单机包，内置 MCP 运行时、获授权的 goflash 二进制及 K3 RAM 材料；goflash 源码不公开，K1 不具备本版同等预装 RAM 工作区支持。
- Web 与 MCP 共用设备、任务、权限与输入占用；提供同页 VNC／RDP 桌面、截图、连续输入、明确的连接错误和会话恢复。

### Changed

- 优化完整包／单分区刷机、镜像来源与缓存、备份、可选回读与刷后复位，并在刷前按替换文件长度比较 NOR 摘要。
- 串口历史按连接分段，改名与个人排序更直接；Linux 安装升级保留配置和数据，所有本地产物统一为 `dist/`。
- 组织镜像源改为管理员配置，移除内部平台地址和具体设备记录；公开文档保留通用设计与准确能力边界。

## [1.9.0] - 2026-11-14

### Added

- 统一板卡控制适配，内置 BMC HTTP 控制，兼容现有固定命令；以后可增加其他复位接口，客户端沿用同一任务协议。
- 网页、CLI 和 MCP 可查询并提交复位、上下电及进入下载模式。网页操作有独立确认；Agent 需管理员明确启用。BMC 凭据只保留在控制机私有文件。

### Changed

- 明确 Linux/Windows 单机和 Linux/Windows 上位机加 Linux 控制机两种部署模式；Windows 硬件验收覆盖串口与刷机，复位在 Linux 控制机侧验收。
- 补充 Windows 11 虚拟机与 test-board-b 的实际串口、USB 刷机和整片回读记录，保留真实覆盖范围。主程序公开发布，刷机执行器和 RAM 材料仍单独安装。

### Fixed

- 修复 Linux Web 进程收到停止信号时缺少线程模块导致的退出异常，并验证从已内置 MCP 的正式版升级时继续保留配置和数据。

### Security

- 控制请求核对固定板卡／模组／USB 映射，丢失回执不重发；任务、取消、串口输入占用和历史沿用原机制。刷机不隐式串联复位。

## [1.8.0] - 2026-11-14

### Added

- 未识别的串口也能设置标签；设备列表支持拖动和键盘排序，顺序仅保存在当前浏览器。
- 网页统一配置上位机、板卡与刷机能力，支持预览、保存、导入导出和显式应用；分享配置会隐藏凭据。
- 支持 Linux/Windows 单机；多机模式采用 Linux/Windows 上位机连接专用 Linux 控制机，通过认证 HTTPS 通信，板卡操作、任务和镜像缓存由控制机持有。新安装默认单机，升级保留既有部署角色。
- 自动发现 USB 下载设备，按物理连接绑定任务；未识别串口不再阻止进入刷机工作区。
- 支持上传单文件或从 URL 下载镜像；镜像准备、取消和删除均通过原有后台任务及文件配额管理。
- NOR 工作区先备份整片内容，显示分区版本、构建时间和摘要，再选择替换文件、预览并二次确认写入范围。未选分区保持原样，单分区模式不改写分区表、不自动擦除 env。
- 安全 RAM 刷机环境支持预装加载材料；写入前重新核对整片基线，写后自动回读，分别记录写入和校验结果，并保留可下载的备份与回读文件。
- 支持从完整 NOR 包选择分区；完整恢复单独显示 env 擦除等风险，不以完整恢复绕过单分区限制。
- 从实际固件、压缩 FIT 和文件系统内容读取版本信息；系统镜像预览可展示发行版、内核和引导组件。缺少有效标记时显示未知，不以文件名推断版本。
- 刷机界面采用分区对照和阶段字节进度，支持手机、明暗主题与中英文；保留原任务恢复和二次确认，移除重复说明与空白占位。

### Changed

- 正式安装包包含 DeckLab 主程序、终端运行时及服务端 MCP 依赖；goflash 刷机执行器、USB 驱动及 FSBL／临时 U-Boot 材料由管理员单独安装，不随本次 GitHub 附件分发。
- 以下设备刷写能力需在硬件后端安装匹配的独立刷机组件后使用。
- Ubuntu BMC 上的 BOARD-SAMPLE-01 已实测整片 8 MiB 备份、原 opensbi 单分区回写及自动整片回读，刷前刷后内容一致。该结果不代表所有板型、不同版本替换或完整恢复均已实测。
- Windows 的双角色、协议和安装包验收由原生 CI 执行；本轮没有可用的 Windows 硬件测试机，不将模拟设备验收表述为 Windows 真机刷写通过。

## [1.7.4] - 2026-11-11

### Fixed

- Recognize BusyBox ash directory prompts such as `~ #` and `/ #` when
  synchronizing serial terminal dimensions, with the same idle-input and
  ownership checks used for hostname prompts.
- Share backend prompt recognition with internal-output filtering so a
  successful size synchronization does not duplicate the ash prompt.
- Report a distinct disabled-mode error when custom/manual probing prevents
  Linux terminal setup, and verify ash resizing with real BusyBox PTYs in CI.

## [1.7.3] - 2026-11-11

### Added

- Remember successful web SSH credentials on the server by board serial, so
  service restarts, USB reconnections and port changes reuse the same account.
- Show saved-account status in SSH settings without returning the password to
  the browser. Unidentified connections remain temporary until a unique board
  identity is established.

### Changed

- Upgrade the registry to schema 7 with private credential storage and retain
  credentials through explicit board identity corrections and package upgrades.

### Security

- Prefer saved credentials and update them only after a successful web login;
  failed attempts and stale connections preserve the existing configuration.
  Agent connections can reuse saved credentials without replacing them.

## [1.7.2] - 2026-11-11

### Added

- Offer SSH username and password entry after authentication fails, with
  connection-scoped retries and credential-free task history.

### Changed

- Try the configured SSH password, then `bianbu` and `debian`, without duplicate
  attempts. Stop on network errors and keep explicitly supplied credentials to
  one authentication attempt.
- Document Codex, Claude Code and Orca Web MCP configuration and connection checks.
- This collector update restarts the collector during package upgrade while
  preserving device configuration and recorded runtime data.

### Security

- Replace automatic root password and sshd changes during SSH connection with
  manual, individually copyable serial-console instructions.

## [1.7.1] - 2026-11-11

### Added

- Include the MCP SDK, Python runtime and dependencies in architecture-specific
  Debian packages. Install and upgrade without pip or a separately configured
  Python environment; keep the collector on its existing system Python.

### Changed

- Verify installed remote MCP in clean Ubuntu 22.04 and 24.04 containers with
  networking disabled after package installation.

### Fixed

- Preserve actionable MCP startup errors and bounded worker logs instead of
  reporting every startup failure as a missing SDK.

## [1.7.0] - 2026-11-11

### Added

- Configure custom POSIX probe scripts or manual consoles in the browser.
  Identification remains optional for terminal access; no synthetic serial is
  created when an operating system cannot report a hardware identity.
- Share an unidentified live connection with an AI using a revocable grant that
  expires on connection replacement or board switching.
- Add remote MCP access through the DeckLab service with revocable per-client
  grants. AI clients configure a URL and Bearer token; no client-side adapter
  installation is required. Keep stdio available for local integration.
- Generate remote MCP configuration in the browser and expose bounded terminal
  reads, input, SSH execution, task operations and boot history through the
  protected control API.

### Changed

- Publish stable installer and Debian-package asset names alongside versioned
  files, so download links can follow the latest release automatically.

### Fixed

- Keep BusyBox/Buildroot probes below interactive shell input-line limits and
  detect existing SSH services without requiring systemd.

## [1.6.5] - 2026-11-03

### Added

- Recover a previously duplicated board serial from the Identify action: review
  the existing archive, confirm ownership and provide verification details, then
  read the board identity again before retaining its label and continuing logs.
- Add an offline `resolve-conflict` preview/apply command and a packaged Windows
  administration entry point for verified recovery without changing board serials.

### Fixed

- Close read-only registry connections after archive correction and confirmation,
  including validation failures, so Windows can release the database file.

### Security

- Reject stale confirmations and active duplicates. Commit conflict resolution,
  its audit reason and the connection binding together; agent grants cannot
  confirm archive associations.

## [1.6.1] - 2026-10-14

### Changed

- Exercise quiet serial/SSH/archive switching and interrupted control strings
  with the bundled xterm renderer and disposable local PTYs.

### Fixed

- Restore shared terminal snapshots through the ordered parser queue, cancel
  incomplete control strings and repaint even when the source remains quiet.
  Switching back from SSH or archived logs no longer needs an extra Enter.
- Keep unchanged terminal fits stable and use current character measurements
  when scaling a shared grid, avoiding repeated font resets and excessive shrink.

## [1.5.3] - 2026-10-12

### Added

- Provide English and Chinese self-hosted agent skills. Generate handoff text and
  download URLs in the selected UI language; reuse the same grant when switching.

### Fixed

- Allow vertical wheel scrolling over boot comparison text and inline highlights
  while preserving horizontal scrolling for long lines.

[Unreleased]: https://github.com/qianqiu-2020/decklab/compare/v1.19.195...HEAD
[1.19.195]: https://github.com/qianqiu-2020/decklab/compare/v1.19.194...v1.19.195
[1.19.194]: https://github.com/qianqiu-2020/decklab/compare/v1.19.193...v1.19.194
[1.19.193]: https://github.com/qianqiu-2020/decklab/compare/v1.19.192...v1.19.193
[1.19.192]: https://github.com/qianqiu-2020/decklab/compare/v1.19.191...v1.19.192
[1.19.191]: https://github.com/qianqiu-2020/decklab/compare/v1.19.190...v1.19.191
[1.19.190]: https://github.com/qianqiu-2020/decklab/compare/v1.19.189...v1.19.190
[1.19.189]: https://github.com/qianqiu-2020/decklab/compare/v1.19.188...v1.19.189
[1.19.188]: https://github.com/qianqiu-2020/decklab/compare/v1.19.187...v1.19.188
[1.19.187]: https://github.com/qianqiu-2020/decklab/compare/v1.19.185...v1.19.187
[1.19.186]: https://github.com/qianqiu-2020/decklab/compare/v1.19.185...v1.19.186
[1.19.185]: https://github.com/qianqiu-2020/decklab/compare/v1.19.184...v1.19.185
[1.19.184]: https://github.com/qianqiu-2020/decklab/compare/v1.19.183...v1.19.184
[1.19.183]: https://github.com/qianqiu-2020/decklab/compare/v1.19.182...v1.19.183
[1.19.182]: #119182---2026-12-09
[1.19.181]: #119181---2026-12-09
[1.19.180]: #119180---2026-12-09
[1.19.179]: #119179---2026-12-09
[1.19.178]: #119178---2026-12-09
[1.19.177]: #119177---2026-12-09
[1.19.176]: #119176---2026-12-09
[1.19.175]: #119175---2026-12-09
[1.19.174]: #119174---2026-12-09
[1.19.173]: #119173---2026-12-09
[1.19.172]: #119172---2026-12-09
[1.19.171]: #119171---2026-12-09
[1.19.170]: #119170---2026-12-09
[1.19.169]: #119169---2026-12-09
[1.19.168]: #119168---2026-12-09
[1.19.167]: https://github.com/qianqiu-2020/decklab/compare/v1.19.160...v1.19.167
[1.19.166]: https://github.com/qianqiu-2020/decklab/releases/tag/v1.19.167
[1.19.165]: https://github.com/qianqiu-2020/decklab/releases/tag/v1.19.167
[1.19.163]: https://github.com/qianqiu-2020/decklab/compare/v1.19.160...v1.19.163
[1.19.160]: https://github.com/qianqiu-2020/decklab/compare/v1.19.157...v1.19.160
[1.19.157]: https://github.com/qianqiu-2020/decklab/compare/v1.19.156...v1.19.157
[1.19.156]: https://github.com/qianqiu-2020/decklab/compare/v1.19.155...v1.19.156
[1.19.155]: https://github.com/qianqiu-2020/decklab/compare/v1.19.153...v1.19.155
[1.19.153]: https://github.com/qianqiu-2020/decklab/compare/v1.19.152...v1.19.153
[1.19.152]: https://github.com/qianqiu-2020/decklab/compare/v1.19.150...v1.19.152
[1.19.150]: https://github.com/qianqiu-2020/decklab/compare/v1.19.149...v1.19.150
[1.19.149]: https://github.com/qianqiu-2020/decklab/releases/tag/v1.19.149
[1.19.148]: https://github.com/qianqiu-2020/decklab/releases/tag/v1.19.148
[1.19.135]: https://github.com/qianqiu-2020/decklab/compare/v1.19.134...v1.19.135
[1.19.134]: https://github.com/qianqiu-2020/decklab/compare/v1.19.133...v1.19.134
[1.19.133]: https://github.com/qianqiu-2020/decklab/compare/v1.19.132...v1.19.133
[1.19.132]: https://github.com/qianqiu-2020/decklab/compare/v1.19.131...v1.19.132
[1.19.131]: https://github.com/qianqiu-2020/decklab/compare/v1.19.130...v1.19.131
[1.19.130]: https://github.com/qianqiu-2020/decklab/compare/v1.19.129...v1.19.130
[1.19.129]: https://github.com/qianqiu-2020/decklab/compare/v1.19.128...v1.19.129
[1.19.128]: https://github.com/qianqiu-2020/decklab/compare/v1.19.127...v1.19.128
[1.19.127]: https://github.com/qianqiu-2020/decklab/compare/v1.19.126...v1.19.127
[1.19.126]: https://github.com/qianqiu-2020/decklab/compare/v1.19.125...v1.19.126
[1.19.125]: https://github.com/qianqiu-2020/decklab/compare/v1.19.124...v1.19.125
[1.19.124]: https://github.com/qianqiu-2020/decklab/compare/v1.19.50...v1.19.124
[1.19.123]: https://github.com/qianqiu-2020/decklab/compare/v1.19.50...v1.19.123
[1.19.122]: https://github.com/qianqiu-2020/decklab/compare/v1.19.121...v1.19.122
[1.19.121]: https://github.com/qianqiu-2020/decklab/compare/v1.19.120...v1.19.121
[1.19.120]: https://github.com/qianqiu-2020/decklab/compare/v1.19.50...v1.19.120
[1.19.119]: https://github.com/qianqiu-2020/decklab/compare/v1.19.50...v1.19.119
[1.19.117]: https://github.com/qianqiu-2020/decklab/compare/v1.19.113...v1.19.117
[1.19.113]: https://github.com/qianqiu-2020/decklab/compare/v1.19.112...v1.19.113
[1.19.112]: https://github.com/qianqiu-2020/decklab/compare/v1.19.111...v1.19.112
[1.19.111]: https://github.com/qianqiu-2020/decklab/compare/v1.19.50...v1.19.111
[1.19.50]: https://github.com/qianqiu-2020/decklab/compare/v1.19.15...v1.19.50
[1.19.15]: https://github.com/qianqiu-2020/decklab/compare/v1.19.2...v1.19.15
[1.19.2]: https://github.com/qianqiu-2020/decklab/compare/v1.19.0...v1.19.2
[1.19.0]: https://github.com/qianqiu-2020/decklab/compare/v1.18.7...v1.19.0
[1.18.7]: https://github.com/qianqiu-2020/decklab/compare/v1.18.0...v1.18.7
[1.18.0]: https://github.com/qianqiu-2020/decklab/compare/v1.17.74...v1.18.0
[1.17.74]: https://github.com/qianqiu-2020/decklab/compare/v1.17.54...v1.17.74
[1.17.54]: https://github.com/qianqiu-2020/decklab/compare/v1.17.53...v1.17.54
[1.17.53]: https://github.com/qianqiu-2020/decklab/compare/v1.17.52...v1.17.53
[1.17.52]: https://github.com/qianqiu-2020/decklab/compare/v1.17.51...v1.17.52
[1.17.51]: https://github.com/qianqiu-2020/decklab/compare/v1.17.40...v1.17.51
[1.17.40]: https://github.com/qianqiu-2020/decklab/compare/v1.17.39...v1.17.40
[1.17.39]: https://github.com/qianqiu-2020/decklab/compare/v1.17.38...v1.17.39
[1.17.38]: https://github.com/qianqiu-2020/decklab/compare/v1.17.33...v1.17.38
[1.17.33]: https://github.com/qianqiu-2020/decklab/compare/v1.14.0...v1.17.33
[1.14.0]: https://github.com/qianqiu-2020/decklab/compare/v1.9.0...v1.14.0
[1.9.0]: https://github.com/qianqiu-2020/decklab/compare/v1.8.0...v1.9.0
[1.8.0]: https://github.com/qianqiu-2020/decklab/compare/v1.7.4...v1.8.0
[1.7.4]: https://github.com/qianqiu-2020/decklab/compare/v1.7.3...v1.7.4
[1.7.3]: https://github.com/qianqiu-2020/decklab/compare/v1.7.2...v1.7.3
[1.7.2]: https://github.com/qianqiu-2020/decklab/compare/v1.7.1...v1.7.2
[1.7.1]: https://github.com/qianqiu-2020/decklab/compare/v1.7.0...v1.7.1
[1.7.0]: https://github.com/qianqiu-2020/decklab/compare/v1.6.5...v1.7.0
[1.6.5]: https://github.com/qianqiu-2020/decklab/compare/v1.6.1...v1.6.5
[1.6.1]: https://github.com/qianqiu-2020/decklab/compare/v1.5.3...v1.6.1
[1.5.3]: https://github.com/qianqiu-2020/decklab/releases/tag/v1.5.3
