# 历史构建记录

这里保留整理前的版本说明。[公开发布记录](../../CHANGELOG.md)按可核对的 GitHub Releases 发布日期整理。

## 1.19.147（工位候选）

### Added

- 远程 MCP 可以读取当前串口归档的可分享行，以及终端快捷建议里的常用命令。
- 设备助手和远程 MCP 可以在同一个 ADB 或 SSH 终端执行命令，返回退出码和当次输出的位置。网页从执行步骤直接打开原会话旁观。
- 远程 MCP 可以沿用网页所用的板载身份核对和启动介质切换流程。

### Changed

- 工作台按功能直接导入任务提交、通路显示和回执恢复模块。首页少加载一个脚本，刷机和用例库按需加载。
- 设备切换后，助手保留消息草稿并重新核对当前板卡的工具授权。

## 1.19.146（工位候选）

### Fixed

- Windows 整包升级先由正在运行的工位确认空闲并关闭后台进程，释放 MCP 网关等程序文件，再安装并恢复原启动方式。

## 1.19.145（工位候选）

### Added

- 资源中心网页和 MCP 可以按原任务读取串口归档。CI 验收同时核对实时串口和归档中的用例结果。

### Fixed

- Windows 安装器在普通账户无权访问 WMI 时，仍可识别正在运行的工位并沿用原启动模式和端口。

## 1.19.144（工位候选）

### Changed

- 实时终端、归档预览和启动搜索共用语法高亮。首页直接加载终端输入和高亮模块，减少两个独立脚本请求。
- 远程 MCP 的工位访问查询同时返回安装包版本和当前 Web 版本。
- 系统配置与用例库共用 TitanX 设置模块。网页和远程 MCP 读取同一份组件安装回执。
- 串口进度显示直接导入 TypeScript 模块，首页少加载一个脚本。只更新这份脚本时，Ubuntu 的 Go 采集器无需重启。
- 日志归档统一处理按日期分组、跨日启动和原文定位。资源中心网页与远程 MCP 共用项目授权和操作回执。
- 支持新版组件的工位可同时更新和回滚 Web 服务与远程 MCP 工具。

### Fixed

- 工位镜像准备的恢复支持远程 MCP。网页和 MCP 在确认回执丢失后回查原任务，保留原执行结果。
- 工位主访问用户可以直接通过远程 MCP 浏览团队用例目录。板卡分享令牌继续按授权板卡浏览。

## 1.19.143（工位候选）

### Changed

- 工作台统一接入系统配置、工位接线、文件传输、远程桌面、镜像、分享和设备助手。用例库与设备助手共用原始图形回放。
- 远程 MCP 在读取串口输出时返回当前输入占用者，任务历史可按原串口连接筛选。

### Fixed

- 网页分享、Agent 授权和日志链接使用同一次工位访问检查。授权失效后，网页会清除显示中的分享配置。远程 MCP 会报告开放工位可直接分享网页。

## 1.19.142（工位候选）

### Fixed

- 更新窗口按工位回执显示兼容的网页组件和可回滚版本。整包更新保留为首选入口。

### Changed

- 工作台直接组装电源与启动面板和更新窗口。切换板卡后，控制槽位入口按当前板卡打开接线。

## 1.19.141（工位候选）

### Added

- 远程 MCP 可查询当前授权范围和网页操作权限，并按原连接一次关闭多条已选的 ADB 或 SSH 会话。
- 远程 MCP 旁观终端时可以等待下一批输出。读取沿用原连接，采集器在等待后核对连接，网页转发前复查授权。

### Changed

- 工作台直接组合归档、终端导航和启动对比，首页少加载三个独立脚本。
- 工位诊断由工作台直接挂载，任务详情、文件传输和刷机共享任务通路显示及回执核对。
- 工位页面共用一份任务请求、通路显示和恢复校验代码，减少首页脚本下载量。
- 设备目录、板卡详情、USB 拓扑和终端由工作台直接加载，设备身份和接线使用相同的数据定义。
- MCP 工具目录按当前授权返回。串口连接、单板、整站设备和主访问凭据各自看到可用的工具，实际调用仍核对目标和占用。

## 1.19.140（工位候选）

### Added

- 远程 MCP 支持网页同款的自动桌面连接、只读旁观和首次设置进度查询。共享串口、ADB 和 SSH 会话可按原会话旁观、接管和交还。
- 远程 MCP 可查阅图形用例的历史与原始回放，并与网页共用控制机镜像目录、下载任务和缓存。
- 主访问 MCP 支持在核对原任务后确认释放恢复占用。刷机、内存启动和板卡用例沿用原执行编号核对。

- 原生 MCP 直接向采集器查询设备目录和工位能力，沿用网页的授权过滤，减少工具选板时的同机 HTTP 往返。
- 工位、内置 Hermes 和资源中心共用 MCP 参数检查。未声明的参数和类型错误在执行前被拒绝，设备助手的执行记录会标出未下发的动作。
- 主访问 MCP 可在操作者确认后断开指定的原桌面会话。网页与 MCP 共用关闭接口，原会话编号保留在操作记录中。
- 主访问 MCP 可在操作者核对后确认设备与原串口日志归档的关联。与网页共用当前连接核验和识别任务。
- 主访问 MCP 可对原刷机任务请求跳过剩余回读，网页和 MCP 在应答丢失时按同一任务查询。
- 刷机事件可在 USB 断开后由 MCP 按原任务编号查询。网页持续读取已在途的事件页，保留进度和终态记录。
- 远程 MCP 可用网页同一任务进入下载模式并核对新的 USB 连接，网页在提交超时后保留原任务供查询。
- 文件传输网页可用原请求找回已提交的任务，并与远程 MCP 共用通路约定。
- 主访问 MCP 可在发布渠道离线时查看工位升级和回滚的进度、失败退出码及当前 Web 版本。
- 主访问 MCP 的工位诊断补充网页监听和后端连接状态。
- 远程 MCP 可发起设备助手对话，按原消息编号查看实时回复和已归档回执，并与网页共用图形登录账号授权。
- 图形登录账号表单独立管理加载、保存和移除，切换板卡时清空输入的口令。
- 远程 MCP 可查询 TitanX 工位和桌面组件，按原槽位添加、暂停或恢复 TitanX 板卡。工位状态和配置版本与网页共用。
- 主访问 MCP 可读取镜像工作区的文本、替换文件和创建副本。网页和 MCP 共用镜像任务，编辑响应丢失时按原参数核对回执。
- 主访问 MCP 可用内置样图检查设备助手的已保存模型，与网页的图形模型检查共用结果。

### Changed

- 设备列表共用卡片与性能历史的采样模型。首次打开时加载用例库或刷机界面，加载期间切板会取消原打开操作。
- 网页和远程 MCP 共用图形用例的权限。新建时默认仅观察，可按输入类型限制鼠标和键盘操作次数。

- 运行中的任务详情自动更新。任务列表和详情显示实际经过的通路，详情按步骤标出端点，便于核对串口到 SSH、板控到 Fastboot 等操作。
- 设备信息按板控动作显示优先和备用通路，MCP 设备列表提供同一份已授权的路线配置。
- 网页拆分设备导航、团队用例、镜像下载、终端和远程桌面组件。图形回放保留原图、点击位置和执行回执。

### Fixed

- MCP 性能历史分页沿用首页的截止时间，采集新样本时保持原查询范围。
- Ubuntu Web 和采集器按正式格式的安装包版本显示当前运行版本。

- Ubuntu 网页系统更新期间保留安装器的有效标准输入，修复已有安装升级时可能中断的问题。
- 恢复确认或启动请求在响应丢失后按原任务回查。桌面切板时取消正在等待的首次设置查询。

## 1.19.49 - 2026-11-28

### Changed

- 团队用例按选定通道上传脚本；运行记录展示各阶段的通道、命令和退出码，串口可独立传输脚本。

## 1.19.48 - 2026-11-28

### Fixed

- 工位恢复已识别的板卡后，在 SSH 设置中更换账号或密码会先核对本次连接的板号，再验证并保存凭据。

## 1.19.47 - 2026-11-28

### Changed

- TitanX 作业优先使用本板在 DeckLab 验证并保存的 SSH 账号。SSH 设置提供通过 ADB 配置 root 密码登录的入口，并说明如何通过串口配置。

## 1.19.46 - 2026-11-28

### Added

- TitanX 的板端命令可以通过工位已配置的 SSH 执行，逐轮结果和命令回执展示 SSH 的标准输出、错误输出和退出码。

## 1.19.45 - 2026-11-28

### Changed

- 板卡授权的 MCP 可查找和执行团队用例。用例结果按轮展示实际命令、输出、脚本来源和串口归档。
- 串口终端忽略折叠面板产生的过小尺寸。

## 1.19.44 - 2026-11-28

### Changed

- 已完成自动化的 TitanX 团队用例可在待评审和评审中执行或复测。用例详情显示当前评审状态。

## 1.19.43 - 2026-11-28

### Changed

- TitanX 工位将板卡接入和连接设置分开。从单板用例库接入时默认只选当前板，系统设置支持批量选择。未接入的板卡可从用例详情直接进入登记。

## 1.19.42 - 2026-11-28

### Changed

- TitanX 工位页按实验室、节点和板卡展示接入状态。团队用例列表和步骤详情并排显示，运行前可查看目标板卡与轮数。

## 1.19.41 - 2026-11-28

### Fixed

- 工位从镜像能力清单读取配套固件字段，使 TitanX 能识别支持分包刷机的工位。

## 1.19.40 - 2026-11-28

### Changed

- TitanX 工位可以接收分开的系统镜像与固件。组合刷机预览同时显示系统包使用的目标盘和已核实的物理盘。

## 1.19.39 - 2026-11-28

### Changed

- TitanX 工位使用显式 DeckLab 后端和逐板授权，板端命令须持有当前作业的板卡占用。

## 1.19.38 - 2026-11-28

### Changed

- TitanX 工位在每轮发现中只枚举一次 ADB，同轮多块板共用设备列表。执行命令时重新核对目标板号和当前连接。

## 1.19.37 - 2026-11-28

### Changed

- TitanX 工位使用独立的 DeckLab 后端发现板卡，分别上报串口在线状态和已核实的 ADB 路径。已有工位沿用原槽位和 COM。

## 1.19.36 - 2026-11-28

### Changed

- 初始化和维护 TitanX 工位时，MQTT 账号与密码默认折叠，并说明何时需要填写。

## 1.19.35 - 2026-11-28

### Added

- 在网页追加工位板卡、暂停和恢复原槽位接入，并维护工位连接凭证。

## 1.19.34 - 2026-11-28

### Changed

- 系统配置中的传输限额和实时输出缓存支持使用 MiB、GiB 等单位查看和编辑。

## 1.19.33 - 2026-11-27

### Fixed

- 从用例库查看 TitanX 工位时显示所选板卡的槽位和 COM，未接入的板卡显示未分配状态。

## 1.19.32 - 2026-11-27

### Fixed

- 按 TitanX 板端用例的等待时限执行受管命令，支持长时作业并在执行完成后立即返回。

## 1.19.31 - 2026-11-27

### Fixed

- TitanX 通过串口运行板端用例时，工位可经同一板的 ADB 接线上传脚本。

## 1.19.30 - 2026-11-27

### Changed

- TitanX 工位支持复用已有节点和串口档案，可从团队用例库显式派发到同一块板。

## 1.19.29 - 2026-11-27

### Added

- 从用例库选择 TitanX 实验室，批量登记同一 DeckLab 工位的板卡并逐板查看登记状态。

## 1.19.28 - 2026-11-27

### Added

- Linux 工位包可随包安装 TitanX 执行器和配套 case-cli。填写工位配置后，DeckLab 自动为选定板卡签发设备授权并启动执行器。

## 1.19.27 - 2026-11-27

### Fixed

- TitanX 工位禁止调度时，DeckLab 在创建计划前终止派发，并提示检查设备档案。

## 1.19.26 - 2026-11-27

### Fixed

- 串口 Shell 在执行命令前接收完整的结束回执指令，避免已执行完的命令因回执被吞而进入占用恢复。

## 1.19.25 - 2026-11-27

### Fixed

- 板卡从 ADB 切换到下载模式而改变 USB 路径时，使用原板串口的唯一回显核对新目标，再继续刷机。

## 1.19.24 - 2026-11-27

### Added

- 在 DeckLab 受管工位上记录 TitanX 的 ADB 和串口命令，从失败轮次查看回执并复测原用例。
- TitanX 可在同一板卡占用内委托 DeckLab 校验镜像、识别下载设备并生成刷机计划。

## 1.19.23 - 2026-11-27

### Fixed

- 串口显示 GRUB 菜单和编辑页时保留固件终端行数，避免旧启动日志混入菜单。进入 Linux 后恢复文本终端尺寸。

## 1.19.22 - 2026-11-27

### Fixed

- 刷机 USB 连接中断时显示发生阶段、已读完的 NOR 和已确认的写入状态。尚未写盘时可直接重新检测设备。

## 1.19.21 - 2026-11-27

### Fixed

- URL 极速刷机解释包内大文件早于分区表的失败原因，并可沿用原镜像链接切换到普通刷机。

## 1.19.20 - 2026-11-27

### Fixed

- NOR 只读任务区分读取长度异常与读取中断，并显示本次未写入。

## 1.19.19 - 2026-11-27

### Changed

- 普通刷机在目标开发板旁提供「进入下载模式」快捷按钮，识别到刷机 USB 后自动读取受支持的存储。

## 1.19.18 - 2026-11-26

### Changed

- 普通刷机工作区自动读取已进入下载模式的 K3 存储，读取期间可以选择镜像。支持 NOR 单分区操作的 K1 在选择「指定分区」后自动读取 NOR。

## 1.19.17 - 2026-11-26

### Changed

- 板卡控制改用带悬停提示和无障碍名称的图标按钮。
- 刷机工作区直接显示当前 USB 速率和故障原因，移除连接详情和手动刷写测速面板。
- 普通刷机和 URL 极速刷机按写入阶段的实际链路选择传输方式。USB 3.0 及以上直接传输，USB 2.0 仍按加载器能力选择。

## 1.19.16 - 2026-11-26

### Added

- ADB USB 断连可从原诊断重启板端服务并重连。执行前核对板卡、串口和启动编号。
- 设备诊断列出串口采集、归档写入和网页补读的中断。任务详情支持复制脱敏摘要及查看和下载对应时段的串口片段。

### Changed

- 电源与启动面板直接显示复位、进入下载模式及控制器支持的电源动作。
- 刷机准备阶段超时后可重新进入下载模式并读取存储，保留镜像选择和仍可用的目标系统盘。

## 1.17.91 - 2026-11-25

### Changed

- Bianbu 登录界面关闭后，网页可重新连接用户桌面。手动重连会释放当前页面的旧连接。

## 1.17.90 - 2026-11-25

### Fixed

- Bianbu 的 USB 桌面共享可打开板上的 Wayland 画面，连接错误会直接返回到网页。

## 1.17.89 - 2026-11-25

### Added

- MCP 桌面操作支持按截图坐标拖动窗口和滑块，可指定起点、终点和鼠标键。
- Bianbu LXQt 首次设置使用独立提示，并按当前图形会话识别登录界面。

### Fixed

- 已连接桌面时可打开连接设置，查看后可返回原画面，保存新设置后可重连。

## 1.17.88 - 2026-11-25

### Added

- 设备页可通过已识别的 USB 调试连接打开 Bianbu LXQt 的 Wayland 登录屏或桌面。关闭连接后释放本次屏幕共享。

## 1.17.87 - 2026-11-25

### Fixed

- 从控制机的 VPN 或第二张网卡访问网页时，远程桌面可通过同一地址显示画面。读取桌面设置超时或画面连接断开后，可在原页面重连。

## 1.17.86 - 2026-11-25

### Added

- 已通过 USB 核实身份的 Debian GNOME 板卡可一键连接远程桌面。首次设置期间打开创建用户向导，并通过板卡核对入口证书和凭据。

### Fixed

- ADB 连接提示区分未枚举、离线、未授权和多个连接。历史日志中的终端会话可分别筛选 USB ADB 和 SSH。

## 1.17.85 - 2026-11-24

### Added

- 设备页增加 USB ADB 终端标签，可创建多个独立 shell，切换标签后继续使用同一会话。CLI 和 MCP 可打开、读写和关闭会话。

## 1.17.84 - 2026-11-24

### Changed

- 用不同图标区分普通刷机、URL 极速刷机、内存启动和电源控制。镜像商店、任务、ADB、用例库和终端工具也各有对应图标。

## 1.17.83 - 2026-11-24

### Added

- 设备页、CLI 和 MCP 支持受管 USB ADB 命令。任务保留原命令、输出、退出回执和对应的串口位置。
- 板卡用例的任务详情显示最近一次 ADB 启动回执，可打开对应串口。
- 浏览器可记住终端字号和右键粘贴偏好。刷机工作区显示 USB 协商速率，K3 使用 USB 3 级链路时显示「极速」标记。

### Fixed

- 粘贴反馈采用浮层，并避开终端组件的右键输入框定位，减少串口和 SSH 粘贴引发的尺寸变化。

## 1.17.82 - 2026-11-24

### Fixed

- K3 NOR 工作区支持用独立的 `FSBL.bin` 预览指定分区写入范围，生成可执行计划前仍会核对板上 NOR 布局。

## 1.17.81 - 2026-11-24

### Added

- 用例库从 USB 调试连接回读板卡真实序列号，自动确认在线板卡及板端串口，并支持重新检测。

### Fixed

- 深度挂起用例支持 K1 PMIC RTC 和 K3 RPMI RTC。K3 使用 RTC 自身的唤醒计数，避免受共用中断的电源键干扰。

## 1.17.80 - 2026-11-24

### Fixed

- 手机触屏拖动实时串口和归档日志时，短距离滑动即可滚动，连续输出期间小幅位移也会累计。

## 1.17.79 - 2026-11-24

### Added

- 自定义板卡用例可逐条配置 Shell 命令及预期串口输出，上一条通过后才执行下一条。
- 内置用例可查看脚本触发命令之外的运行与通过判定。

### Changed

- 设备页将刷机和电源入口相邻排列，并补齐近期新增入口的图标。

## 1.17.78 - 2026-11-24

### Changed

- 开发板未进入下载模式时，刷机、读取设备存储和内存启动会先询问是否进入下载模式。确认后核对 USB 身份并继续原操作。
- 未绑定控制槽位时，设备的刷机和内存启动页面提供绑定入口和 USB 检测。

## 1.17.77 - 2026-11-24

### Added

- 用例库支持创建、编辑和运行 Shell 用例，可设每轮超时，并在串口归档查看实际命令、输出和退出码。
- 内置用例可查看执行命令、前置检查和通过条件。

## 1.17.76 - 2026-11-24

### Added

- 用例库在线查看通过轮与失败轮的命令、输出和串口日志，支持按轮号查找和下载完整归档。

### Changed

- URL 极速刷机并排保留压缩包读取和当前分区写入两项进度。

## 1.17.75 - 2026-11-24

### Added

- 串口探测优先使用已识别系统的出厂账号，支持从确实写入的系统镜像读取类型。已保存的 SSH 凭据优先使用，Debian 可直接填写自己创建的用户，Bianbu 可使用出厂 SSH 账号。
- 远程桌面按系统显示连接指引。Debian 的 3389 远程登录预填入口账号，桌面共享使用独立凭据。

### Fixed

- 回车不再触发串口尺寸同步。完成初次同步后，普通输出只更新显示；需要改变板端尺寸时，可使用手动同步。

## 1.17.68

- 同芯片、同 Debian 版本的系统镜像与唯一匹配的 Firmware 可以跨构建日期配对。

## 1.17.67

- 普通刷机、URL 极速刷机和内存启动显示真实的 Fastboot 命令及应答状态，重新打开任务仍可查看。
- URL 极速刷机商店显示配套 Firmware 和 NOR 的处理范围；流式读取镜像时记录发现的 NOR 分区表。

## 1.17.66

- 新绑定控制槽位时默认勾选「允许 AI」，保存前可取消，已有槽位沿用原设置。
- 包含新板自动进入下载模式、换板清空旧关联、离线槽位接线、USB 3 重枚举恢复，以及组织 Nexus 根地址和自签证书支持。

## 1.17.65

- 修复首次识别及刷机时，临时加载器从 USB 2 切到 USB 3 后因目标口有历史任务而无法接续的问题。
- 本次发布包含换板清空旧关联、离线槽位接线、组织 Nexus 根地址与自签证书支持，以及 K3 介质读取和 URL 极速刷机选盘改进。

## 1.17.64

- 「换板」同时解除串口、刷机 USB 和控制槽位关联。待识别串口可接手空槽或旧板已离线的槽位，在线板卡仍受保护。
- 本次发布包含组织 Nexus 根地址配置与自签证书支持、首次接入通过 Home Assistant 识别板卡、K3 介质读取容错、URL 极速刷机选盘及板卡用例库。

## 1.17.63

- 「换板待确认」的 Home Assistant 槽位可直接进入下载模式并识别新板，核对后再保存接线。
- 本次发布也包含组织 Nexus 根地址配置、自签证书支持、空槽首次绑定、K3 介质读取容错、URL 极速刷机选盘、网页终端粘贴修复及板卡用例库。

## 1.17.62

- 组织镜像填写 Nexus 根地址即可使用 `image` 仓库，支持自签证书。公开镜像及其他 HTTPS 地址仍校验证书。
- 新接入的板卡页显示「绑定控制槽位」，可先识别板卡，再继续绑定；URL 极速刷机也可打开此入口。
- 本次公开更新同时包含 1.17.55–1.17.61 的修复，包括 K3 介质读取容错、URL 极速刷机选盘、网页终端粘贴及板卡用例库。

## 1.17.61

- URL 极速刷机可在原窗口绑定控制槽位、检测手动进入下载模式的 USB 设备，以及读取并选择目标系统盘。多盘时需明确选盘。

## 1.17.60

- 板卡页增加用例库，内置软件重启老化和深度挂起／RTC 唤醒，支持后台执行、逐轮结果和异常串口下载。

## 1.17.59

- 网页串口和 SSH 粘贴沿用终端的换行及括号粘贴模式，修复 Vim 中多余的空行和缩进。

## 1.17.58

- 读取设备存储失败且尚未写入时，可在刷机工作区重新检测设备，保留已选镜像。

## 1.17.57

- 刷机工作区在临时加载器失败且尚未开始写入时，可确认让当前板卡重新进入下载模式。
- 换板时预选已知的原控制槽位，可直接确认接线，并区分绑定、改绑和移除操作。

## 1.17.56

- K3 读取板上存储时，MMC 初始化无响应会单独标记，已识别的 NVMe 和 UFS 仍可显示。

## 1.17.55

- 工位接线沿用 Home Assistant 的 Board 编号，支持槽位 0，并按实际检测到的槽位显示。

## 1.17.50

- 普通刷机、URL 极速刷机与内存启动使用独立入口。设备页直接使用当前板卡，确认后可通过已配置的硬件控制进入下载模式。
- 新的 RDP 连接默认接受同一地址和端口的当前证书。已有固定指纹的连接可在证书变更后沿用已保存的账号密码重连。
- 远程桌面支持 Ctrl+C／Ctrl+V 双向复制粘贴文本。浏览器限制写入本机剪贴板时，可从「剪贴板」面板复制远端文本。

## 1.17.49

- 增加独立的内存启动入口和 MCP `boot_ram` 工具。普通刷机中的 URL 下载与 URL 极速刷机分开展示。
- 刷写配置默认只测 USB 和解压。启用写盘测速时可直接填写目标盘。

## 1.17.48

- K3 Pico-ITX 可使用原版 FSBL、U-Boot 和 OpenSBI 启动 RAM 系统。安装包的 RAM 启动材料使用已验证的同一份固件包组装，保留 USB、EEPROM 和内存核对。

## 1.17.47

- K3 USB 临时加载器沿用原厂 USB 协商，移除控制机按端口自动切换速度的逻辑。保留 USB 重新枚举后的设备身份核对。

## 1.17.46~decklab1

- K1 与 K3 可从已下载的原始镜像启动 RAM 系统，复位后沿板载启动链恢复。
- 刷写按加载器能力使用原生 gzip 或原样传输，逐段同步写盘，兼容已有刷写配置。

## 1.17.45

- K1 从 BootROM 进入 URL 刷写时复用普通刷机的 Fastboot 加载器识别。

## 1.17.44

- K3 切换 USB 速度时排除切换前已经占用的其他端口；重新检测已加载的原版 U-Boot 后可以继续 URL 刷写。

## 1.17.43

- K1 整包刷写在核对新 GPT 后恢复写入超时，避免写 eMMC 分区时过早中断。
- MCP 增加 `stream_flash`，支持从 URL 流式写入系统盘。K1 使用原有 Fastboot 分区写入，K3 使用所选系统盘。

## 1.17.42

- K3 URL 极速刷写默认加载固件原版 U-Boot，控制机在内存中下载、解包并写入选定系统盘。已有 DeckLab 加载器的板端异步写仍可用。
- USB 切换为 SuperSpeed 时重新核对板上 EEPROM，兼容 Linux 枚举序列号的大小写差异。

## 1.17.41

- 修复 K3 刷写可能写入错误数据的问题。1.17.39 起，内置 FSBL 在 USB 下载模式下复用板子保存在启动介质上的 DDR 训练结果；这份结果由板上固件训练，与 DeckLab 的 FSBL 版本不同。一块 K3 开发板（32 GB LPDDR5）由此出现内存单比特翻转：256 MiB 随机数据写入内存后，一半的 4 MiB 块读回出错，普通刷写读 NOR 备份时报「NOR 内容在备份后发生变化」，或在 SPL 解压 U-Boot 时报 `LZO uncompressing error`。极速刷写只在控制机核对包内摘要，这类错误可能直接写进系统盘；用 1.17.39、1.17.40 刷过的板子如有异常，建议重刷并开启回读校验。
- 改为每块板训练一次、之后复用：
  - 内置 FSBL 改用厂商源码原样构建，USB 下载模式下不读板上保存的训练结果，每次完整训练（约 5.6 秒）。
  - 临时环境起来后，执行器从 SRAM 读出这次的训练结果，后端按板子序列号保存在刷机工作目录的 `ddr-training.json`。
  - 同一 USB 口之后的加载把结果写入 FSBL 镜像里另一代 DDR 训练固件的位置（厂商 “update FSBL” 的做法，镜像校验同步更新），FSBL 跳过训练。临时环境须报出同一块板的序列号，否则任务在写入前停止并作废该结果；换板后自动重新训练。不写板子。
  - 同一块板实测：完整训练后与复用自己的训练结果后，约 3.5 GB 内存核对均无错误。
- 装入临时环境后先做板上内存自检：16 MiB 随机数据在下载区和两个写盘区各用 `crc32` 核对两次，约 1 秒。不一致时任务在写入前停止（`device-ram-unstable`），并作废该口保存的训练结果；临时环境未启动时同样作废。重新训练后仍不一致，提示板子内存不可靠。
- 支持 USB 3 直连：临时 U-Boot 以 SuperSpeed 出现在主机 USB 3 总线的另一个地址时，执行器只在它报出与 FSBL 阶段相同的板子序列号、且全机唯一时跟随过去，后端把刷机目标和 USB 占用一起迁移。K3 开发板 USB-C 直连实测下载 326–338 MB/s（USB 2.0 约 42 MB/s）。
- 已知问题：经 USB 3 hub 或扩展坞并使用 USB 3 线时，临时 U-Boot 起来后主机两侧都枚举不到它，加载超时，需断电后重新进入下载模式。此时请改用 USB-C 直连，或使用只有 USB 2.0 的线。
- 刷机面板的镜像来源一行新增「极速刷写」按钮。从串口设备打开、或正在查看上一次任务时，点它会先重新检测下载设备再展开极速刷写；此前面板只在检测到 USB 目标后才出现，且默认折叠。

## 1.17.37

- 普通刷写改为大块写盘、全零段不经 USB 传输：每条写盘命令最多 256 MiB（原为 4 MiB 或 16 MiB），全零的 1 MiB 段由设备直接写零，旧数据照样覆盖，写入摘要与回读结论不变。K3 开发板（NVMe）实测同一 Bianbu Minimal 镜像，从临时 U-Boot 起算的总耗时由 786 秒降到 118 秒，写盘命令由 640 条降到 15 条。

## 1.17.36

- 修复服务启动后的第一次请求若是极速刷写，采集器会报错断开的问题。

## 1.17.35

- K3 新增极速刷写系统盘：填系统包 URL 即可边下载、边解压、边写盘，数据只经过内存，控制机不落盘。按包内分区表重建并核对 GPT 后才写载荷，结束时按包内 SHA256SUMS 核对。全零块由设备内存中的零区直接写盘，不经 USB 传输。
- Windows 关闭命令行窗口时，先取消挂起的串口读取，再关闭串口句柄，避免窗口关闭后串口节点仍被占用、MobaXterm 等工具要重新插拔才能打开。

## 1.17.34

- 板子进入下载模式后检测 USB 设备，即可同时认出串口线和 USB 刷机线，无需登录系统。检测时经 USB 发一次性只读暗号，K1、K3 的 BootROM 和 U-Boot 会在串口回显，据此配对，不改固件。
- 串口已识别时，USB 口在 BootROM 阶段即显示为该板。串口未识别时，USB 读到 EEPROM 或 Fastboot 编号后，串口一并绑定；BootROM 阶段先配对，临时 U-Boot 读到编号后再绑定。
- 串口记录与 USB 编号不同时只提示可能换板，不自动改绑。暗号出现在多根串口上时不配对，并提示检查接线。
- 从串口设备打开刷机面板时，优先选择已配对的 USB 口；多块板同时处于下载模式时无需再按插口号区分。
- 从串口设备打开 USB 刷写任务时，按任务自身的 USB 目标解析镜像，不再报“flashing is not configured for this board”。包解析失败后不再每秒重试，刷机界面不再闪烁。

## 1.17.31

- K1、K3 整包刷系统盘时复用已确认的 USB 目标。K3 直接访问选定的盘，写入各分区共用刚读回的新 GPT。

## 1.17.30

- 整包刷写的预览会准备 BootROM 设备并核对现场布局。确认该计划后直接开始刷写。

## 1.17.29

- 整包刷写支持直接选择 OS 包内的 SPI NOR 分区表作为配套 Firmware，分别预览 NOR 与系统盘写入范围。

## 1.17.28

- 准备 Buildroot 镜像时区分 USB 刷写分区表与 SD 卡制卡清单。镜像准备失败可直接复制错误详情，状态刷新保留已选文字。

## 1.17.27

- 为已选 OS 单独上传或从镜像库选择配套 Firmware，支持自定义包名。读取设备存储后，可以在同一任务里预览、确认 Firmware 和 OS。

## 1.17.26

- 刷机页右下角可直接调整回读校验和刷后复位，并按浏览器记住选择。
- 执行时显示整次写入进度、当前分区的已写入量和平均写入速率。

## 1.17.25

- 窄屏横向设备栏拖到边缘时，落点可到达第一张或最后一张设备卡。

## 1.17.24

- 拖动设备到列表边缘可连续滚动，在一次拖动中移到屏外位置。

## 1.17.23

- 核对 K1 系统盘写入范围时，同图显示检测到的原分区和写入后的分区。

## 1.17.22

- K1 从 NOR 启动时可读取系统盘现有 GPT，整包写入新 GPT 后按实际分区范围核对载荷。
- 刷写确认页突出回读校验和刷后复位，技术明细默认折叠。

## 1.17.21

- 设备列表默认按待识别、在线、历史／离线排列，支持只看待识别和在线设备；手动排序保存在当前浏览器。

## 1.17.20

- 重新打开工作区后可从已下载镜像恢复原分区表。按剩余容量扩展的分区在布局图上标出磁盘末尾。

## 1.17.19

- 切换分区表后记住实际采用的表名，支持切回原包配置。

## 1.17.18

- 换板后，若已选 Debian OS 或 Firmware 包标注的 K1／K3 型号与设备冲突，页面指出具体文件，服务端在核对现场布局前拒绝预览。

- 镜像布局按 NOR 和系统盘显示分区范围与载荷，可切换同介质分区表并重新预览；USB 刷写隐藏 SD 制卡用表。

## 1.17.17

- Linux 控制机识别到 CH340 或 FT232 但未绑定串口驱动时，设备列表显示受影响的 USB 端口。匹配盲文设备规则时提供日志核对和临时恢复指引。

## 1.17.16

- 刷机预览完成后直接显示写入范围。按介质分行对照分区、擦除上限和计划写入量，地址明细可展开。

## 1.17.15

- 刷机工作区按镜像布局、板上现状和预计写入后布局展示分区。读取板上存储时保留在准备页，核对范围时可选择保留写前 NOR 备份。

## 1.17.14

- 刷机准备页分别展示待刷镜像、目标开发板和写入目标，分区图标明板上已有布局或预计写入范围。

## 1.17.13

- SSH 与远程桌面设置可和串口同时使用，指引中的命令可填入串口后手动执行。远程桌面增加 Win / Super 键，全屏控制时可请求捕获系统键。

## 1.17.12

- 刷机工作区分阶段显示准备、范围核对和执行结果。网页默认关闭写后回读，支持复位的设备默认在成功刷写后自动复位。

## 1.17.11

- 刷机工作区支持在连接板卡前选择和准备镜像。分区图在实际边界绘制竖线，图例可定位小分区。

## 1.17.10

- 新增浏览器个人设备快捷键。支持上一台、下一台和按列表位置直达第 1–9 台，顶栏可改键或关闭。

## 1.17.9

- 首页按设备、连接和最近输出对齐显示；终端设备栏支持收起并记住选择。统一工具窗口的标题与关闭入口。

## 1.17.8

- 历史记录按串口日志、SSH 会话和操作记录浏览。串口按日期查看全天或单次启动，跨天 SSH 会话可选择日期查看，操作记录优先显示动作。

## 1.17.7

- 内置 K3 加载器在选定的系统盘上按包重建 GPT，核对新布局后再写入载荷。读取存储工作区的整包入口也采用同一流程。指定分区保留原有分区表。

## 1.17.6

- K1 原版加载器的整包刷写按包内配置覆盖活动系统盘 GPT，确认新分区容量后再写载荷。空盘或旧 GPT 不可用时仍可预览，指定分区继续核对现场 GPT。

## 1.17.5

- 临时加载器切换 USB 连接后，在原物理端口等待系统授予访问权限，避免设备先枚举、权限稍后生效时中止准备。权限持续拒绝时显示原因。

## 1.17.4

- K1 原版临时加载器可核对活动系统盘已有的 GPT 和包内目标分区，支持 OS 整包及 Firmware＋OS 联合预览。写入范围确认后更新相应分区，保留现有 GPT。

## 1.17.3

- 兼容 SpacemiT BootROM 的固定 65 字节 Fastboot 回复，按 NUL 结束符读取有效内容，修复 K1 已进入下载模式却无法读取芯片型号的问题。

## 1.17.2

- 镜像商店按下载来源识别控制机上已完成和正在进行的下载。已缓存的系统镜像或配套固件直接复用，进行中的下载沿用原任务。

## 1.17.1

- Debian 版本目录按同日的构建时间关联一小时内最近且不晚于系统镜像的固件。无法唯一匹配时保留手动选择。
- 镜像商店记住来源、芯片、系统、频道、版本、子目录、筛选和滚动位置。
- 镜像准备改用单条进度，按阶段显示状态。USB 检测区分接口打开失败和首次数据传输失败。

## 1.17.0

- BootROM 下载模式下可选择内置或镜像自带的临时 FSBL 和 U-Boot。预览列出将加载的文件和 SHA-256。
- 完整包可从 K1 Firmware 加入原版临时加载器，并核对 K1 五分区 NOR 整包恢复范围。
- 现场布局和写入预览以比例图显示分区位置、实际写入范围和已知擦除范围，保留字节与摘要明细。

## 1.16.0

- 新增控制机已解压目录来源，以及工作目录的文件查看、路径复制、文本编辑、分区文件上传替换和可编辑副本。每次修改生成独立准备版本和新预览，原缓存与已封存计划保持不变。
- 整包刷写可同时选择 Firmware＋OS，分别预览 NOR 和系统盘范围，在同一个板卡任务内依次执行；任一部分失败后停止，自动复位仅在两部分完成后执行。
- 镜像商店在 Debian 系列、芯片、版本和日期能唯一匹配时提供默认勾选的配套 Firmware，可取消或手动选择；不猜测不唯一的配套关系。

## 1.15.0

- 上传或下载镜像后自动执行独立准备任务：解压、验证包内载荷、读取文件系统与版本信息；页面显示分阶段字节进度、整体预计剩余时间，并支持取消、重试与中断恢复。
- 按镜像 SHA-256 隔离准备目录，同镜像跨板卡、USB 重连和重复上传复用解压与校验结果；网页保留已选镜像及刷写选项，重新读取板卡现场信息并生成新的写入预览。
- 单分区替换文件复用各自的准备目录；缓存遵循容量及闲置清理策略，活动计划、刷写任务和待恢复进程继续保护其数据。实际写入前仍独立核对载荷和现场范围。

## 1.14.7

- 回读校验过程中默认提供“跳过剩余校验”，在当前读取块完成后停止余下回读，保持所选分区继续写完及原刷后复位选项；记录用户请求与“校验未完成”，不冒充校验通过。写前身份、载荷、布局和 NOR 基线检查不可跳过，已发现的校验失败仍保留。

## 1.14.6

- 修复刷完后重新进入下载模式，点击重新检测仍被旧任务身份卡住：明确重新检测或选择 USB 设备时，只恢复进行中及待人工恢复的任务；已结束任务留在历史中，新刷写读取当前连接身份和能力，不复用旧计划或自动开始写入。

## 1.14.5

- 修复 RAM 系统盘整包预览在现场使用 4096 字节扇区时误报 image-invalid：先从封存候选选择实际扇区对应的载荷，再检查范围、对齐和容量；继续拒绝缺失或重复候选，不重解包、不修改 GPT。

## 1.14.4

- 关闭刷机工作区后重开保留当前任务和预览；刷新页面按原请求 ID 或服务端历史恢复，任务列表也可重新打开预览，失败回执继续可见，不自动重提或刷写。
- 预览同时展示各阶段状态、已完成耗时、整体进度与预计剩余时间；按镜像大小提供初步估算，再用本机同执行器的成功预览和实时速率校准，阶段记录保存在既有任务中。

## 1.14.3

- 镜像商店进入 cloud 等子目录时保留 OS、版本／Daily、日期和变体导航，沿原内容目录选择返回上级，不再切回旧目录布局。

## 1.14.2

- 普通 tar／tar.gz／ZIP 和单文件 gzip 解压时恢复全零块为稀疏缓存，保留逻辑长度、摘要和展开配额；Windows 使用原生稀疏文件，不支持时正常写入。不改变板端写入范围和零块内容。
- 镜像商店按操作系统、版本／Daily 与变体组织，默认展示最新 Daily，并过滤不支持的整盘格式。
- 镜像预览显示校验、解压与布局核对进度，支持取消和原请求查询；细分空间不足、缓存缺失及压缩包错误，并保留控制机诊断。

## 1.14.1

- RDP 常用端口重新检测同时检查 3389／3390，连接设置默认勾选信任并固定证书指纹，保存后继续严格核对；分享菜单明确区分全站与当前设备，网页设备链接标明全站权限。
- 远程桌面连接设置直接说明 Debian GNOME 的 GDM 入口账号、串口查看密码命令，以及当前用户桌面共享的独立凭据和端口区别。

## 1.13.11

- NOR 工作区在刷前按替换文件的实际长度对照板上备份，显示一致／不同、比较字节数及两侧 SHA-256；保留整分区摘要，更换文件后清除旧结论。复用封存备份与原预览计划，不增加板上读取、不改变分区选择或写后校验策略。

## 1.13.10

- 待识别串口在归档面板按连接时间展示当前和历史连接；重新插拔后，旧日志可继续按日期、启动查看、搜索和下载。同名日志分别缓存，不合并为同一板卡，当前连接 Agent 授权不扩大到历史连接。

## 1.13.9

- 远程桌面会话已在板端结束、服务端返回会话不存在时，断开连接按已断开处理并清除本地连接编号，可重新连接或修改连接设置；其他关闭失败仍保留原连接状态。

## 1.13.8

- 远程桌面连接失败保留建连阶段、目标、异常链与堆栈；FreeRDP 返回原生错误名称、数值和说明，区分网络、证书、认证及组件问题。
- 网页显示可复制的错误详情，公共 HTTP 与 MCP 复用同一诊断。原生错误日志只在建连期间有界保留并隐藏凭据；成功后丢弃，不采集后续输入或剪贴板日志。输入未知不重放、证书校验及登录策略保持不变。

## 1.13.7

- Web 顶部显示当前 Web 服务的 DeckLab 版本，复用原访问状态接口。
- 板上摘要明确标注整分区范围及字节数，载荷摘要单独展示。写后 NOR 回读按已确认计划的实际文件长度额外比较摘要，展示一致或不同，保留原整分区、整片摘要和执行器校验结果，不裁剪尾部或改变校验策略。

## 1.13.6

- 整包默认流程为选择镜像、预览、确认刷写；查看存储和备份收进可选入口，复用原整包执行路径，不强制建立 NOR 备份工作区。
- 等待确认显示剩余时间；超时后明确提示尚未写入、镜像与备份保留，并提供重新检测入口。恢复只检测设备，不自动读取或刷写；未知结果的恢复占用保持原限制。

## 1.13.5

- 修复 NOR Firmware 包切换回读校验时错误携带系统盘编号导致解析失败；NOR 不显示或传递系统盘目标，系统盘选择严格接受原生 `scsi:0` 等编号。
- 修复镜像包目录缺失时预览按钮永久禁用；点击后可在原任务显式重新解析并生成只读范围预览，仍需另行确认才刷写。解析期间禁止重复提交，切换设备后丢弃旧响应。

## 1.13.4

- 修复重新打开等待选区任务时“刷完自动复位”无法勾选：只读恢复服务端能力，保留原任务连接代次、镜像、刷写方式及分区选择，不重新探测 USB 或提交刷写。

## 1.13.3

- 修复修改 EEPROM 优先启动介质后丢失系统盘关联的问题；UFS 对应原生 SCSI 设备，唯一匹配时恢复默认查看，多盘或缺失时保留明确选择，不改变刷写范围。
- 兼容旧任务中已回读确认启动介质、却未保存默认盘关联的显示。

## 1.13.2

- 修复读取设备存储后，NOR Firmware 包第二次预览因未复用其完整执行配置而报 `image-invalid`；保持原有严格摘要和范围校验。
- Web、HTTP 及 MCP 预览支持显式选择刷后自动复位；默认关闭，仅在写入及所选校验成功后发送一次原生 Fastboot 重启命令。失败或应答未知不重发，不把复位应答当作 OS 启动成功。
- 回读校验可明确关闭，界面和任务轮询不再强制改回“必须校验”；保留写前文件、范围和设备身份检查。

## 1.13.1

- 已下载列表保留设备内下载及正在使用的镜像，使用中禁止再次选择或删除，同名镜像按独立 ID 保存。
- 复用 OS 预览计划时保留 ESP／rootfs 文件系统与版本信息；刷新不再清空包内信息。
- 解析大包显示不定进度与已用时间，写入显示基于已确认逻辑字节的剩余时间估算，明确区别于 USB 传输量。
- 本地私有刷机执行器的计划写入复用稀疏 FILL 块压缩连续零块和重复字数据，保持清零、扇区补齐与写后校验语义。

## 1.13.0

- 桌面入口固定可见，未配置时直接展示连接表单，自动识别设备已知 IP 上的 VNC／RDP 服务，也支持明确地址和自定义端口检测。
- 新连接复用原生 VNC／FreeRDP；首次观察的 RDP 指纹需明确确认，检测不发送凭据或键鼠输入。
- 连接配置沿用原私有配置文档按设备保存并即时生效，无需重启串口采集器；保留原占用、其他板卡、密码隐藏及权限范围。
- MCP 可在列出桌面会话时选择只读检测；Agent 不能修改配置或选择任意检测地址。

## 1.12.5

- deb 安装后等待 Web 就绪再生成访问链接，避免首次启动稍慢时误报凭证不可读取；区分连接失败、配置读取失败和认证失败。
- 保留既有服务自动启动与升级角色策略，服务启动命令失败时显示对应日志入口；服务账号不需要设置登录密码。

## 1.12.4

- 刷机镜像按实际配置引用的分区表显示目标，板上内容与未选入的附带固件分别展示；不再把 OS 包套入 NOR 选区。
- 读取工作区支持明确选盘的 RAM 系统盘分区更新，分块写入并回读；保留现场 GPT 和 NOR，拒绝未独立核验容量或含糊的多盘目标。
- 整包更新无需逐项勾选，预览复用已导入的载荷；任务轮询不再覆盖刷写方式和源镜像对照。
- MCP 通过现有分区预览接口暴露包目录与指定系统盘，继续沿用原任务、授权、占用和确认机制。

## 1.12.3

- FreeRDP 引擎禁用不经过 TLS 证书校验的 Standard RDP 回退，确保配置的证书指纹或系统信任链校验始终生效；保留 TLS、NLA 与 RDSTLS。

## 1.12.2

- RDP 可使用内置 FreeRDP 引擎，复用成熟图形管线、系统远程登录重定向与 RDSTLS；沿用既有桌面会话、帧更新、MCP、输入占用和撤销。
- 新引擎支持固定服务端证书 DER SHA256，或使用系统证书与主机名校验；凭据和原生依赖仍只在控制机使用。

## 1.12.1

- 桌面离散输入只接受当前调用者最近一次截图；排队期间被新截图替代的旧输入拒绝发送。原请求仍返回原任务，不因截图更新而重发。
- 输入结果未知时清除旧观察，其他页面截图不会重新放行未知操作前的输入。

## 1.12.0

- 网页增加同页连续远程桌面：复用原生 VNC／RDP 更新与 noVNC 显示、键盘组件，支持按住、拖动、组合键、滚轮、文本输入、显式文本剪贴板、缩放和全屏，凭据始终留在控制机。
- 桌面连续输入与 MCP 共用受管连接、设备授权、占用和撤销；失焦、模式变化及断线释放按键，旧观察和不确定输入不自动重放。

- 公共执行合同增加能力协商、稳定请求 ID、原任务回查和独立物理结果；识别、SSH、文件及硬件任务复用持久去重，超时不自动重发。
- 输入占用支持持久板级范围、私密证明、代次与续期；串口重枚举保留，过期／撤销／重启进入恢复，网页可核对后人工恢复。
- 授权撤销增加持久待确认通知和后端栅栏，断网恢复后继续对账；只有原同步请求、worker、会话及恢复资源确实清理后才确认停止。
- MCP 补齐能力及执行占用工具；平台可直接复用标准库客户端和 Python／Go 对接示例，无需使用 MCP。
- Linux 串口读句柄增加合作式排他锁，阻止不同数据目录的 DeckLab 重复采集；保留独立只写入口。
- 按系统、设备、会话与输入范围重排网页入口；全局设置持续可见，维护、显示与输入选项归入具名菜单。补齐图形配置文件字段，修复系统配置窗口无法打开。

## 1.11.1

- 完整包补齐 RDP 客户端动态加载的加密后端，避免源码连接正常但包内连接失败；客户端仍无需安装依赖。
- 修正原生 RDP 滚轮方向，并为不接收 Unicode 按键的服务提供显式文本剪贴板模式；拒绝或超时后不自动重发。

## 1.11.0

- 网页和 MCP 增加按板卡授权的桌面连接、截图、点击、按键、文本输入和滚动；截图直接返回 MCP 图片。沿用输入所有权、后台任务、请求去重和撤销；显示模式变化或输入结果未知后须重新观察。
- MCP 补齐 USB 下载设备发现与 EEPROM 身份、NOR 备份与系统盘信息、镜像商店及上传下载、整包／分区刷写、EEPROM 启动介质修改；复用既有预览、后台任务、请求去重和回读。
- USB 操作按全部设备／单设备授权限制范围；任务、预览及镜像备份归属原调用者，连接授权不扩展为刷机权限，清理不确定时保留恢复锁。
- 支持在设备存储页修改 EEPROM 第二启动介质并回读校验；RAM 刷机器直接读取 EEPROM 序列号，关联已有板卡记录并保留当前任务，冲突时停止。

- K3 NOR 启动场景统一“读取设备存储”：同一任务保留 NOR 整片备份，并限量读取系统盘分区、系统版本及启动信息；不默认导出系统盘镜像。默认介质参考 EEPROM 第二启动配置，无法确认时显示实际存储供选择。
- 刷机工作区直接展示“整包刷写 / 指定分区”，支持时默认整包；整包按包内映射预览全部范围，指定分区增加全选，切回整包不会夹带隐藏选区。
- 镜像来源统一为本地文件、商店、已下载和 URL；选文件即上传、粘贴 URL 即下载，完成后直接选用，失败才显示重试入口。
- 分区预览错误独立保留，任务倒计时不再覆盖报错；调整选区或重试时更新提示。

## 1.10.1

- 设备排序在拖动中实时预览落地位置，相邻卡片自动让位；取消恢复原顺序，落下后才保存当前浏览器排序，轮询不会打断拖动。
- 修正分区文件选择：整包作为镜像来源，分区行按包内映射取载荷；分区文件选择器隐藏整包。商店下载可直接带回当前分区，无需再次选择；单文件不会自动填入多个分区。

## 1.10.0

- 默认完整单机安装：随包提供刷机执行器、匹配的 RAM 加载材料；Windows 同时提供 USB 驱动及安装入口。缺少材料时停止完整包构建，精简包必须显式选择。
- 推荐在 Linux 控制机安装一次，其他电脑使用浏览器。安装和局域网入口提供访问链接，原有分离部署继续兼容。
- 增加公开归档站和可配置组织镜像商店，按 K1/K3 目录浏览、搜索、下载和管理控制机缓存。镜像可以跨设备复用，下载可取消并恢复查看原任务，刷写仍须预览并确认。

## 1.6.4

- Restore the controller's approved text width when firmware menus hand off to
  Linux, including Debian kernel banners split across serial reads. Preserve
  this preference across clean collector handoffs without sending board input.
- Retry browser presentation sizing after a shared-screen reset, while keeping
  firmware menu coordinates and avoiding repeated requests for a matching grid.

## 1.6.3

- Treat serial-size synchronization's idle-prompt races as waiting, then clear
  its notice when the shared stream confirms the requested grid is configured.
- Ignore delayed setup failures after success, and preserve newer action notices
  and actual input errors. Notice ownership survives UI language changes.
- Read UTF-8 serial archives explicitly in Windows package validation instead
  of relying on the runner's system encoding.

## 1.6.2

- Verify idle Linux serial consoles hourly with a nonce-framed, side-effect-free
  round trip over the existing collector. Defer while input is owned or busy,
  including firmware menus, full-screen applications and file transfers; show
  persistent device-card warnings when the board does not respond.
- Hide automatic terminal setup and file-transfer protocol echoes from shared
  screens and serial archives. Preserve raw protocol bytes and terminal replies,
  file-transfer summaries, unexpected errors and asynchronous kernel messages.
- Restore shared screen state when internal operations finish, preserving updated
  dimensions, input modes, partial prompts and unfinished terminal controls.

## 1.6.0

- Maintain one canonical terminal per serial connection or SSH session in an
  isolated backend xterm parser. Answer live terminal queries once without a
  browser; history and screen snapshots never send protocol replies.
- Restore the screen, alternate buffer, scrolling margins, saved cursor, input
  modes and fragmented UTF-8/control bytes when viewers join or redraw.
  Share ordered presentation corrections without changing raw captures or logs.
- Coordinate shared SSH input and PTY dimensions by actor and browser client.
  Push quiet takeover changes to observers; notify running applications of
  controller resizing. Observers scale the same logical grid.
- Give the Linux sshpass wrapper a controlling PTY so window changes reach SSH
  applications; use an exec helper instead of a threaded preexec callback.
- Finish idle serial shell size/environment setup before queued input. Keep
  active serial applications on their established grid; preserve the screen on
  confirmed re-enumeration and clean same-connection collector handoff.
- Declare Ubuntu's Node runtime dependency and bundle a verified Windows Node
  runtime with its complete upstream license. Add real Vim/local-PTY two-browser
  regression checks and installed-parser checks on supported Ubuntu baselines.

## 1.5.8

- Suppress the far-bottom cursor move used by systemd size probes whenever
  terminal replies are suppressed, keeping boot messages adjacent without
  removing real blank lines or changing firmware menu cursor controls.
- Apply UART geometry outside captured bytes so fragmented OSC/DCS controls,
  shell context metadata and UTF-8 characters remain intact. Wait for queued
  writes and terminal reset before applying replay geometry.
- Send environment setup only after the resize marker and a fresh idle shell
  prompt, preventing the longer setup line from being echoed at the old width.

## 1.5.7

- Clear firmware background, cursor and scroll modes on the earliest kernel
  timestamp, including split headers without a Linux version banner.
- Replay the shared UART geometry from the first captured byte, with subsequent
  resize and APT controls applied in stream order. Smaller viewers scale pixels
  instead of changing logical rows or remapping progress coordinates.
- Fit the complete shared grid to the real viewport with bottom/scrollbar
  clearance. Establish board dimensions before echoing environment setup; run
  the longer environment command only initially or on explicit retry.

## 1.5.6

- Fit early boot and kernel text to the viewport; retain firmware menu coordinates
  and restore normal geometry on Linux boot.
- Automatically synchronize serial shell dimensions at a verified idle prompt.
  Coordinate one sizing authority per connection, preserve shared geometry beyond
  live-buffer eviction, and block stale, typing, owned and busy-console requests.
- Configure visible control-character echo, disable software flow control only
  when the serial profile permits it, enable UTF-8 editing for UTF-8 locales, and
  select xterm-256color only when matching board terminfo is installed.

## 1.5.5

- Add explicit idle-shell size synchronization for wide serial terminals.
  Enable visible control-character echo with `stty echoctl` so echoed arrows
  cannot move the output cursor during installation; retain keyboard passthrough.
  Apply shared resize markers only after successful board-side `stty`; preserve
  dimensions across browser viewers and buffered replay.

## 1.5.4

- Preserve the large live serial viewport while mapping APT's reserved progress
  row and scroll region to its bottom. Restore full-screen scrolling when APT
  finishes, including streamed escape sequences and redraws. Captured logs remain
  unchanged.

## 1.5.2

- Add live Chinese/English UI switching without reconnecting terminals or changing
  browser input ownership. Honor the Windows installer language as a preserved
  host default; explicit browser preferences take priority.
- Push serial input reservation/release changes through SSE even without new
  output, including metadata packets at unchanged byte offsets.
- Expand boot comparison to nearly the whole viewport and highlight changed
  Unicode characters within lines while ignoring kernel clock differences.
- Echo simulated serial/SSH input before Enter and support deletion and Ctrl-C.
- Rename agent sharing and clarify that web board links grant platform-wide
  access; retain actual single-board scope for agent grants.

- Add an English architecture diagram, demo screenshot and explicit K3 hardware
  validation scope. Consolidate documentation navigation and remove completed
  plans, duplicate fix histories and obsolete generated artifacts.

## 1.5.1

- Add reviewed Windows Rust source-graph notices and CFFI/libffi source headers.
  Pin the catalog to three observed frozen provider hashes; reject stale source
  notices and changed binaries instead of silently reusing old attribution.
- Include observed Rust standard-library copyright summaries and Paramiko's
  corresponding source archive. Allow replacing Paramiko from an explicit source
  archive in the isolated builder and retain that same archive in the output.

## 1.5.0

- Run native Windows package, installer upgrade and simulated-host checks in
  GitHub Actions; fix Unicode pipe output, SQLite backup flushing and Windows
  test-file cleanup discovered by native execution.
- Ship hash-pinned OpenSSL licenses selected from actual frozen provider versions,
  plus reviewed CPython source dependency notices. Preserve upstream notice bytes
  across Windows checkouts and verify both provider and notice hashes.
- Wait for the browser debugging endpoint and retain bounded startup diagnostics
  in isolated UI checks. Publish this changelog section with tagged draft packages.

- Add a disposable cloud-image VM check for actual systemd startup, collector
  fingerprint upgrade decisions and purge/data preservation. Verify the image
  against the supplied provider SHA-256; use no physical hardware or host mounts.
- Add disposable Ubuntu 22.04/24.04 package installation checks covering actual
  dpkg upgrade/purge, conffile/runtime preservation, service-account API/CLI and
  independent control restart. No host serial devices or service changes.
- Record an initial Windows native-wheel attribution audit with exact source,
  binary-member and notice hashes. Ship the observations and remaining review
  steps with documentation; do not treat them as frozen-output verification.
- Complete the local API/configuration content review. Document task capacity,
  cancellation outcomes, artifact retries and expiry separately from retained
  task history; distinguish local contract checks from native release evidence.
- Keep collector health readable when disk status is unavailable, and snapshot
  SSH sessions under their registry lock before collecting logging errors.
- Snapshot board-profile environment defaults and configuration at collector
  startup. Later identity/port selection cannot silently change credentials,
  probing policy or framing; recreate the collector to apply changes.
- SSH root provisioning uses the configured board-profile password instead of a
  hardcoded password. Non-root/empty-password profiles and different per-request
  credentials cannot trigger root provisioning.
- Remove import-time collector Manager initialization. Linux, Windows and demo
  entry points inject one manager into each HTTP server, isolating device state
  and mutations; unconfigured servers return unavailable without lazy startup.
- Extract serial archive writing into a transport-independent component owning
  UTF-8 decoding, partial lines, rotation, file handles and write-error recovery.
  Keep live byte fan-out and identity/retention lock ordering in the connection.
- Inventory and verify all Windows distribution files before ZIP/installer
  packaging, including native libraries, resources, scripts and notices. Reject
  changed, missing or extra files and refuse runtime data or redirected paths.
- Share request JSON validation between control and collector. Reject duplicate
  fields, non-finite numbers, invalid Unicode and excessive nesting before board
  operations; direct task/artifact services also reject non-object submissions.
- Bound POSIX hardware-helper cleanup and verify process-group/thread exit before
  restoring exclusive UART capture, including successful root-before-child exit.
  Failed verification keeps the attachment paused for operator recovery.
- Document host/authentication settings and web-issued agent restrictions,
  including SSH provisioning behavior. Check public route/environment name
  coverage offline during CI and Windows builds without importing collectors.

- Recreate a dedicated Windows packaging environment on every build, keeping
  development environments untouched and excluding leftover development packages
  from dependency and license collection. Installer verification uses the same
  packaging interpreter.

- Run identify, SSH and copy/upload/download as collector-owned durable tasks
  through API, CLI and browser. Preserve progress/results across page reloads;
  check actor, board, client and connection generations before writes. CLI
  foreground commands wait on the same tasks as background commands, and later
  clients can retrieve verified download artifacts.

- Registry schema 5 includes task history, scoped transfer artifacts and proven
  connection-to-board associations. Interrupted work is recorded without replay;
  identity promotion preserves earlier task visibility without guessing ownership.

- Add configured power/reset/flash helpers with fixed argument lists, task
  cancellation and process cleanup. Exclusive helpers pause only their UART;
  capture resumes after cleanup, with unproven cleanup keeping that UART paused.

- Extract console login, command framing and SSH provisioning into a protocol
  service that uses the connection's existing reader and guarded writes.

- Ship API/configuration guides with validated links in both package layouts.
  Windows builds collect and verify dependency license files; native binary
  attribution and actual Windows/GitHub release execution remain release gates.

- Extract device directory, selection and identity transitions into a controller.
  Out-of-order device responses and failures cannot replace newer directory or
  connection status; ownership revision protection remains intact.

- Give terminal views an independent lifecycle controller for generation guards,
  disposal, streaming/poll fallback, ordered input and firmware/PTY rendering.

- Extract archive selection, list refresh and all-boot search into a controller;
  detached archive controls and superseded search buttons cannot change the
  current device or open stale results.

- Extract terminal-buffer search, echoed-command navigation and highlighting
  into an injected module, retaining view-generation checks for stale callbacks.

- Add opt-in daily archive retention with active-writer/running-boot protection,
  disk-space warnings and allowlisted diagnostic exports. Retention is disabled
  by default; metadata and database backups are never pruned by this policy.

- Distinguish human input reservations by page client ID while keeping the web
  audit actor. Separate clients must explicitly take over; transfer commands keep
  their originating client identity across background work.

- Add optional actor-scoped serial input reservations, CLI claim/release and
  browser human takeover. Spectators retain output access and independent SSH;
  agent revocation and connection replacement release reservations.

- Extract session/archive queries from HTTP handling and share result/error codes
  with control authentication. Keep boot partition caches intact when listing;
  reject archive links, nonregular files and replacement races across readers.

- Separate device write actions from HTTP handling into injected application
  services. Add protocol capabilities and CLI operation status/cancellation;
  action errors expose stable codes while preserving existing response fields.

- Version registry and agent-grant schemas; preserve legacy data with automatic
  pre-upgrade WAL-aware backups, atomic migrations and future-version rejection.

- Release transfer expiry timers immediately after completion, abort or expiry,
  so repeated transfers do not accumulate ten-minute timer threads.

- Coordinate console input, commands, provisioning, transfer and recovery with
  total deadlines and connection-generation guards. Expose owner-checked,
  ID-scoped cancellation without closing the shared serial reader.

- Share SSH lifecycle, streaming, log rotation and audit across Linux/Windows IO
  adapters. Relocate live SSH log writers during identity promotion, preserving
  partial UTF-8 and resuming the correct directory after migration failures.

- Separate persistent board identities and SSH ownership from replaceable UART
  connections. Preserve session registries across re-enumeration and release
  in-flight SSH reservations against their original board after a swap.

- Add an isolated hardware-free demo with simulated boards, cross-day boot logs,
  SSH, agent commands and virtual file transfers through the normal API.

- Add validated serial framing and per-board/port profiles, separate console and
  SSH credentials, and a manual console mode without Linux probes or SSH
  provisioning. Include configuration instructions and examples in packages.

- Add public-project licensing, contributor guidance and bilingual overview.
- Configure Linux/Windows PR checks and tagged draft release artifacts.
- Include application license notices in Ubuntu and Windows distributions.
- Use the source checkout as the default Linux development data root.
- Fit tall firmware menus on mobile and retain terminal space beside records.

## 1.4.50

DeckLab branding and independent desktop/Start-menu ICO resources.
Earlier development changes and investigations remain available in Git history.
