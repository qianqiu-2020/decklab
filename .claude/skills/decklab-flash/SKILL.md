---
name: decklab-flash
description: 通过 DeckLab MCP 为指定开发板探盘、预览及刷写镜像，或为 Bianbu、Debian 的 OTA 测试准备旧系统。适用于仅接 USB 刷机、制作启动卡和量产卡、普通整包、URL 极速刷机、确认 USB 代次、排查任务占用和取消。仅在用户授权的板卡、磁盘和固件范围内操作。
---

# DeckLab 刷机

加载指引只用于规划。先核对用户给出的任务、目标板和允许的操作。用户只打开指引时，询问目标和镜像，等待答复。不要据此认领设备、复位或写入。

每项新操作用唯一的 `request_id`，由 8 至 100 个 ASCII 字母、数字、下划线或短横线组成。**响应丢失只按原请求号查 `get_task`，不要重发。** 下文的 `result` 和 `flash` 均为完整回执中 `task` 下的字段。

若客户端收到 MCP Tasks 的 `resultType="task"`，由客户端用原授权和 `taskId` 跟踪 `tasks/get`，核对最终工具的 `isError` 和设备回执。协议 `taskId` 不能传给 `get_task`。收到 `input_required` 时，先用原工作区任务号预览，获准后只确认核对过的 `plan_id`。只读操作结束时拒绝或取消。若收到 `unsafe-task-cancel`，关键写入还在进行，保持供电并等待原回执。

若 `list_devices` 或 `read_terminal` 返回 `serial_conflict`，串口可能无法打开或丢失输出。先协调关闭其他串口程序，检查权限并核对新连接。不能仅凭缺少回显重发命令、复位或重刷。

换板前先点「换板」，只换板端的线也一样。同一位置的串口在 2 秒内重连可能直接恢复原板号，但连接编号会变。重连或采集器重启后重新读 `list_devices`。仅有原板名称或 `port_candidate.reconnect_ms` 时不能认定板号。刷机仍须独立核对下载 USB 的板号、目标和代次。

USB 与串口板号不一致、多个串口收到同一配对回显或配对未确认时，停止预览并核对目标和接线。只有确认实际换过板后才解除旧关联。若换板被占用拦截，请工位主用户核实原任务是否已停止，按任务详情处理待恢复的占用。换板后重新读取当前连接、下载设备和板号。不要改写 EEPROM 来修复配对。

## 只需复位或进入下载模式

遇到扩展通路占用时，若工位提供 `list_channels`，按当前设备查询是否有与刷机或板控互斥的通路。独占探头可能有多个协议入口。先核对原会话，不要切换协议、借用其他设备的授权或擅自解除恢复占用。自己已获准关闭的会话用 `close_channel` 归还，响应丢失时用 `get_channel_request` 查原请求号。旧工位或授权范围看不到通路时，以采集器的准入结果为准。

使用 ESPHome 串口控制前先看 `hardware_actions` 的 `wiring.controller_state`。若为 `replaced`、`duplicate` 或 `unverified`，先请工位所有者核对 ESP32 和槽位。更换控制器需要单独核对实际接线，不要根据原 USB 位置自动迁移，也不要切换备用通路重复控制。

已识别的板可用 `hardware_actions` 核对当前连接的控制通路。若 `providers[action]` 为 `serial-driver`，从 `serial_drivers` 找出含该动作的唯一条目，将它的 `revision` 作为 `wiring_revision`。用 `start_task` 提交 `hardware-reset` 或 `hardware-enter-download`、原板号、`connection_id` 和新 `request_id`。这两种标准动作不传 `driver_action`。需要核对刷机 USB 时，只在支持 `controlled_download_supported` 的进入下载模式任务中加 `resolve_flash_target=true`，另核对 `result.flash_target` 中的板号、目标和代次。缺少驱动、接线有变化或核对失败就停止，不能改用原始串口命令。

日志串口未识别时，主用户可在明确获准后按实际接线操作。先核实原板和槽位没有在途操作或占用，读取 `list_control_slots`，要求 `serial_slot_control=true`。用 `control_serial_slot` 传入当前 `revision`、串口控制器的 `controller_key` 和 `controller_connection_id`、整数 `slot`、`expected_serial` 和新 `request_id`。已绑定时核对 `serial_bindings` 唯一且 `controller_current=true`，沿用该条原板号。仅未绑定时板号填空字符串。固定接口另传该接口的 `port_connections`。接线有歧义就停止。

`command="reset"` 只复位，`command="enter-download"` 只进入下载模式。控制器应答后另看启动串口或下载 USB，禁止凭槽位推断写入目标。若要核对待识别串口和原板号，可直接使用 `identify_board_at_control_slot`，已绑定的离线槽位另传原 `expected_serial`。它已包含进入下载模式的动作，无需先复位。以上操作都不写盘。

## 已进入下载模式，只有刷机 USB

没有串口也可以操作。不要求先建立设备档案或再次复位。用 `list_devices` 核对已有设备和占用。仅有独立下载连接时，改用下列步骤取得物理目标，不从相邻串口推断。

1. 用 `list_flash_targets` 查找用户指定的物理 USB 连接。从同一条记录取 `id`、`generation` 组成 `target={"target_id":"…","target_generation":"…"}`，调用 `probe_flash_target`。多个候选或接线不明时先让操作者指明。只显示一条也不能代替核对板号。
2. 板号仍未知且 `eeprom_identity_supported=true` 时，工位所有人或持全设备维护授权的 Agent 可直接用上述 USB 目标调用 `read_board_eeprom(target, request_id)`，无需网页确认。不要猜填板号或借用其他板的预约。单板授权需要已核实的目标。读取可能运行临时加载器，不授予修改权限。准备身份读取用的临时加载器限时两分钟。取消、超时或丢失响应时，先查询原任务。确认已停止且 USB 占用已释放后，再重新探测。
   K3 的 `result.priority_source` 可与 SN、MAC 一起读取，表示 NOR 第二级启动偏好。旧组件可能省略该项，不能据此推断实际写入盘。
   只在明确要求更改启动偏好时，使用同一凭证的 `inspect_flash_disks` 原任务号和更新后的目标代次。核对 `boot_priority_editable=true` 与原值后，调用 `set_boot_priority` 并核对回读。提交应答不明时按原请求号查询。选刷写目标和更改启动偏好是两项独立操作。
3. 读完重新探测本次回执的 `target_id` 和 `target_generation`，比较板号并核对 USB 路径交接。后续 target 加上 `serial`。调用 `flash_capabilities(target)` 读取当前 `binding_revision`。板号空白、不符或有占用疑问就停。板内刷机从下节查盘步骤继续。入口和故障提示见网页「仅接 USB 刷机」。

读取身份失败时，先按原任务号用 `get_flash_events(task_id, compact=false, after=0)` 核对 `executor-error` 的 `code`、`boundary` 和 `diagnostic_id`。同一个 `loader-fsbl-timeout` 可能发生在 SPL 或临时 U-Boot 重连时。`loader` 标签或串口最后一行都不能证明 EEPROM 已可读。未确认原任务结束并释放 USB 前，不重复提交或重启板卡。

## 临时内存启动

用户明确要求从内存运行系统时，先确认 `ram_boot_supported=true`。用原始镜像的 `artifact_id`、当前 USB 目标、`binding_revision` 和新请求号调用 `boot_ram`。临时加载器重连时，按原请求查进度，核对任务中的板号和 USB 代次，不能仅凭端口判断。

`write_result=not-started` 仅表示未写入存储介质。`handoff=acknowledged` 表示加载器已确认启动命令，仍需从板端核对系统和根文件系统。命令未获确认时，先查原任务和启动状态，不要重复下发。

## 制作启动卡或量产卡

只有用户明确要制作并覆盖指定介质时，才可按下列步骤操作。先确认已经把介质接到开发板，制卡将覆盖其数据。K1 支持 SD，K3 还支持独立主机口上可核实唯一序列号的 U 盘。不能用工位电脑上的盘，也不要把主机口与刷机下载口混淆。

1. 要求核实后的 `target.serial` 和 `removable_media_supported=true`。用 `inspect_flash_disks(target, binding_revision, request_id, removable=true)` 单独查介质，禁止混查系统版本。等原任务完成，核对 `result.storage_inventory` 的板号和 USB 代次。移交加载器后刷新目标及能力。让操作者从 `media[]` 按类型、容量和介质标识明确选择一项。U 盘可用可选的 `usb_hint`（厂商和产品编号，可能附序列号末四位）协助人工辨认。不能用普通系统盘清单、历史缓存、盘号或尾号推断。介质变化要重新查找，换 U 盘须重新进入下载模式。
2. 用普通上传或 `download_image` 准备单份包，等待封存和任何关联的 `preparation_task`。启动卡使用完整系统包，或与芯片匹配的 GPT 启动盘镜像（.img、.img.gz、仅含顶层单个 .img 的 ZIP 或 tar.gz）。量产卡需要带 `partition_flash.json` 和量产文件的完整包。
3. 对核实的 USB 目标调用 `preview_flash`，传 `artifact_id`、`binding_revision`、`request_id`、`mode="boot-card"` 或 `mode="production-card"`，回读默认关闭（`verify="none"`），用户要求完整回读时选 `verify="required"`，并把同一项的 `id` 和 `media_id` 依次传入 `target_storage` 和 `media_id`。不可混用固件、普通分区选择、备份、重启或极速模式。旧组件不支持时就停。
4. 核对 `result.plan` 的用途、板号、USB 代次、镜像摘要、介质和全部写入范围。已明确准许该次覆盖才调用 `start_flash`。核对 `verify` 与选择一致。只用原计划，制卡中途不可更改校验。取消或结果未明的介质不可用于启动。
5. 写入任务完成后，核对 `result.media_result` 的用途、介质、板号、代次、镜像摘要，要求 `write_result=completed`，`result` 和 `media_result` 的 `written_bytes` 均等于预览总量。关闭回读时，`verify_result=not-requested` 且两处 `verified_bytes` 均为零，不可声称已校验。选 `required` 或 `if-supported` 时，要求 `verify_result=verified` 且两处验证字节数均等于总量。制卡不重启，也不证明可启动。提示操作者先取下量产介质，用它启动可能自动覆盖板内盘和固件。

## 先选板，再选盘

1. 用 `list_devices` 核对序列号、完整 key 和当前连接。板号不符、只知道 IP、同名或接线存疑时停下核对。不要从主机直开串口、调用本机 ADB 或使用项目配置里的密钥绕过 MCP。
2. 先看设备行的 `input_owner`、`scope` 和 `channel_owners`。旧版缺少字段、服务重启或占用有疑问时，用 `get_input_owner(device)` 核对整板及各通路。串口只允许一个写入者，ADB 和 SSH 可能各有多个会话。检查每个通路的完整列表，等所有预约归还后再刷机。资源中心分配的板由中心管理。直连工位需要独占时，在同一 MCP 服务和凭据下 `claim_board`，省略 `channel`，长任务在过期前 `renew_board`。别人的活动占用不能接管。
3. 已有核实的 USB 目标就复用。需要复位且已获授权时，调用 `reboot_to_bootrom(device, request_id)`，取得 `flash_target` 或原任务的 `result.flash_target`。检查板号。设备工具的 `device` 是字符串，刷写工具的 `target` 是对象，直接传回 `flash_target`，例如 `{"target_id":"…","target_generation":"…","serial":"…"}`。保留回执中的板号，不要猜测或传整份任务。
4. 对 USB 目标调用 `flash_capabilities(target)`，取 `binding_revision`。查盘号、容量和分区时，仅当 `storage_inventory_supported=true` 才调用 `inspect_flash_disks(target, binding_revision, request_id)`。BootROM 下可能加载临时 U-Boot 到 RAM，无需选择镜像。等任务完成，读取 `result.storage_inventory.default_storage` 和 `storages[].id`，核对容量和授权。保留板号，换用 `result.target_generation` 并刷新能力。绑定版本变化时停止确认，核对板号和连接后重新预览。只批准刷某一盘时，必须能确认该盘就是写入目标，否则停止。刷机线不代表板上有 `usb:0`。
5. 仅在需要 NOR 备份或交互选择分区且 `nor_workspace_supported=true` 时使用 `read_device_storage`。K1 BootROM 必须传 `read_system=false`，只能读 NOR，无法用它查 eMMC。它可能在 `awaiting-selection` 保持占用。沿用该工作区任务做选择，或请求取消并等待终态，别另开写入任务。

K3 从 BootROM 启动临时加载器时默认优先尝试 USB 3.0。若单独使用 `read_board_eeprom` 后 USB 路径变化，核对回执的 `previous_usb_endpoint`、`previous_target_generation` 与原连接一致，再核对目标 ID 和板号，使用最新代次重新查询能力。只看端口或速率不能确认身份。

## 在有序自测中整包刷写

先确认发起入口。TitanX 个人设备或平台计划的多镜像使用有序的 `images[].imageUrl`。平台每次只发一份完整镜像，沿同一槽位预约逐项等待结果。先核对固件、系统包是否分别只写预期介质，防止后一个整包重复覆盖 NOR。逐项记录任务号、板号、USB 代次、介质、校验策略和复位结果。前一项结果不明时只查原号，后项失败不会撤回已写的内容。DeckLab 创建的个人用例计划应无镜像和版本绑定，发现附加镜像就停止。不要把平台的镜像列表传给本机刷机工具。

仅在用户已授权整包写盘并指定目标时，将已准备的 `artifact_id`、明确的物理 `target_storage` 和 `verify` 放入 `run_test_plan` 的 `kind="flash"` 步骤。配套 NOR 固件单独填 `firmware_artifact_id`。URL 来源先下载并准备，计划不会接受临时凭证或自动选盘。预检不探测 USB，也不写盘。核对工位、每块板的连接、镜像摘要、盘与全部覆盖范围后，用原计划、各板 `review` 和新请求号启动，写盘还需 `confirm_flash=true`。工位在执行时才进入下载模式、核对板号与 USB 代次、预览并按原预览写盘。保留父任务和每个刷机子任务，按原号查明逐介质结果后才能处理未确认的写入。单独刷机继续用下述工具。

Debian 选测默认使用当前系统。`daily` 和 `version` 只指定测试范围。用户明确要求先刷且工位声明 `debian_release_after_flash=true` 时，先生成不带 `auto_image` 的草稿，在开头加入已核对的整包刷写，将原首个 Debian ADB 检查标为 `after_flash=true`，各 `team_batches` 步骤号加一。核对预检回显、原刷机子任务、摘要、目标盘、启动盘类型和可读版本。OTA 后另查目标版本和数据保留情况，不复用旧镜像检查。仅在明确核对上次刷机且 `debian_release_image=true` 时用 `auto_image=true`。

独立配套固件使用不同内容的 NOR 包。不要把同一系统镜像重复上传作为配套固件。普通整包预览只刷系统时省略 `firmware_artifact_id` 和 `firmware_table`。获准同时写包内 NOR 时，用 `firmware_table` 指定对应分区表，`target_storage` 只用于系统盘。

如需保留嵌入式控制器（EC）固件，刷机步骤必须明确给布尔值 `skip_ec=true`。省略或传 `false` 时由镜像和板型决定。两包刷机使用 `artifact_id` 和 `firmware_artifact_id`，不要另传 `firmware_table`。核对预检 `steps`、实际预览、任务 `result.report` 的目标盘、EC 策略和校验范围。双包分别检查 `component_results.nor` 和 `component_results.system`。范围或回执不一致时停止并查询原操作。

## 普通整包

需要查看镜像内的说明或校验清单时，使用 `list_image_workspace` 返回的版本和相对路径调用 `read_image_workspace_text`。没有扩展名的文件也可读取，限 1 MiB 以内的 UTF-8 文本。

查盘默认只取磁盘列表。仅在支持 `storage_inventory_versions_supported` 且需要核对版本时，才传 `include_versions=true`。磁盘版本读取按需进行，32 MiB 为总上限，实际读取量见 `metadata_bytes_read`。已格式化的空 ESP 可有 `filesystem.empty=true`。`boot.kernel_files` 仅说明磁盘上存在这些文件，不能当作已确认的内核版本。核对内核版本时，记录同一条 `content.kernels[]` 的 `release` 和可用的 `build`（含 `#`）。`build_info` 可包含内核标志和构建时间。分清待刷镜像、板上分区和启动后实际运行的内核。

仅获准查盘时到此停止。需要写入时，K3 用当前清单中的目标盘 ID。若用户要求按启动偏好选择，可对支持查盘的 K3 整包预览显式传 `target_storage="auto"`。核对 `result.plan.storage_selection` 中的来源和盘号，以及 `target_storage` 和 `physical_storage`。网页可先从本次连接的磁盘列表中匹配，再传入实际盘号。启动偏好匹配不唯一、容量未核实或默认盘不符时停止自动选盘。K1 查看 `result.storage_inventory.inventory_scope`。

- `physical` 列出各盘的容量和可读 GPT 分区，无默认盘。`k1_disk_write=true` 时，只选 `capacity_verified=true` 且 `capacity_source="block-count"` 的盘，例如 `mmc:2`。普通整包用内置加载器并传 `target_storage`，核对计划的 `physical_storage`。网页在使用支持选盘的内置加载器预览 K1 整包时会先查盘，单盘且已核实容量才会自动带入盘号。通过工具调用时仍需显式传入所选盘号。URL 写系统盘用 `system_storage`。
- `active` 只展示 Fastboot 当前盘可见的 GPT。旧加载器须另行核实当前盘才可使用 `active`，不可把指定的物理盘改为 `active`。

- **下载和预览**。用 `download_image(target, url, request_id)` 下载，若有可信摘要则带 `sha256`。从完成任务的 `result.artifact.id` 取镜像编号。用 `preview_flash(target, binding_revision, artifact_id, mode="full", target_storage, request_id)` 预览。核对 `result.plan` 的 `writes`、`erase_ranges`、`write_layout`、`warnings` 和校验方式。系统盘单刷保留原有 NOR，需核对固件与目标系统的兼容性。可从发行说明和板卡启动日志核对版本，无法确认时向操作者核实。确需更新时，先确认额外范围，使用独立包的 `firmware_artifact_id` 或同包的 `firmware_table` 重新预览。
- K3 上的 `mtd-size=NULL` 可能由 UFS 启动方式引起。包内 NOR 表名、系统盘选择和 EEPROM 启动偏好均不能证明板上有 NOR。普通刷机预览按实测芯片与分区核对固件。返回 `nor-storage-unavailable` 时未开始写入，先核对板卡和固件。只有目标明确为仅更新系统时，才可去掉配套固件并重新预览。不要改拨码、写 EEPROM 或改刷其他盘来跳过检查。
- 预览返回 `verify-unavailable` 时未开始刷写。保留回读要求，在加载器和存储支持后重新预览。
- **提交整包**。只在预览完成、计划可执行且用户同意具体写入范围后，使用预览的 `flash.prepared_target_generation`（缺省沿用预览目标）和 `result.plan.id`，调用 `start_flash(target, plan_id, binding_revision, request_id)`。如果任务等待选择，在原任务上先 `preview_flash_selection`，审核后再 `confirm_flash_selection`。

## URL 极速

- K1 和 K3 默认只写系统盘（`media=["system"]`）。`stream_active_only=true` 时只能用核实过的当前系统盘。仅当 `stream_nor_supported=true` 且另获 NOR 写入授权时，才可用固件包单刷 `media=["nor"]`（省略 `system_storage`），或用同一混合包写 `media=["system","nor"]`。若要同时写两个独立包，走普通整包预览。
- 当能力报告 `stream_prepare_only=true`，先用 `prepare_stream_flash(target, binding_revision, url, system_storage, media, request_id)`。核对完成回执 `result.stream_preparation` 的 URL、介质、系统盘号（如选中）和新 USB 代次，用 `confirm_prepared_stream_flash(target, task_id, request_id)` 提交。这里的 `target` 取准备回执中的 USB 二元组，`task_id` 是准备任务 ID，`request_id` 必须新建。确认响应丢失时查确认请求号，准备任务无法证明写入结果。
- 缺少 `stream_flash_extended=true` 时，URL 极速仅支持用 TAR 包写系统盘。分区表 `partition_universal.json` 应在包顶层且位于大文件之前。`stream-layout-missing` 和 `stream-layout-order` 只说明分区表读取失败，不能证明未写盘。对于 ZIP 或 NOR，先下载再用普通整包预览。
- 支持直接流式刷写时，获准后使用 `stream_flash(target, url, system_storage, media, request_id)`。有可信的整包 SHA-256 时，在准备或直接提交时带 `sha256`。注意流式的整包校验在写入后结束。
- 用户要求核对镜像源整包摘要时，选择支持 `stream_flash_extended=true` 的执行器，并设置 `verify_archive=true`。遇到 `archive-checksum-unavailable` 请核对链接和校验文件，遇到 `archive-checksum-mismatch` 请先核对镜像版本与原任务写入结果。不要自行关闭校验、复位或重刷。
- 写入范围含 NOR 时，核对 `result.media_written` 是否逐项列出所选介质、实际目标、分区表和写入的分区。若结果为 `partial-or-unknown`，只查原任务，不自动重写。
- **内置分区表**。只有原任务失败并报告 `stream-layout-builtin-available`、`flash.write_result="not-started"` 且列出 `flash.builtin_layout.choices` 时才考虑。核对原盘和分区表，得到明确批准后使用失败任务的 `flash.target_id` 和 `flash.target_generation`，将所选 `archive_sha256` 作为 `layout_sha256`，带原 `task_id` 和新请求号调用 `confirm_stream_flash_layout`。

## 追踪任务与收尾

镜像准备空间不足时，查原任务的本次额度、原包大小和展开限制。由工位管理员在「镜像商店 → 磁盘占用」核对可清理量。控制机服务无法读取家目录时，可由用户在能看到文件的电脑上用浏览器上传。不要放宽家目录权限或重发刷写请求。

镜像准备与刷机分开核对。本地镜像导入时，原 `image-prepare` 任务中 `result.preparation.decoder` 记录本次报告的解码器。Apple 芯片上的 `parallel_readback=true` 表示并行校验本地文件。命中缓存或旧组件可能没有这些字段。目标盘是否回读以对应的刷机回执为准。

若 `list_downloaded_images` 显示原包已下载但准备中断，先用 `get_task` 核对原准备任务。采集器重启后可能自动释放缓存并重新准备一次。`image_recovery_pending=true` 时继续查询原任务，勿手动释放或重提。若有 `flash.recovery_confirmation.retry_task_id`，查询该任务并核对 `flash.retry_of`、原包编号和摘要，避免重复提交。只有在 `flash.recovery_required=true` 且操作者已确认原进程停止并授权恢复后，才用 `confirm_image_preparation_recovery` 提交原任务号、`flash.attempt_id` 和核查依据。丢失响应时先回查原任务。此占用只涉及镜像缓存，无需恢复整板预约。原包可用后按需调用 `prepare_cached_image`，无需重新下载。

- 若开机后才连接串口且已获准主动识别，核对原刷机结果和当前连接后再调用 `start_task(kind="identify", device, connection_id, request_id)`。只有通用主机名且已核实所装系统时，主用户或全设备维护者可在支持的工位上选用 `login_os`。只选择一次，实际系统以板上读回为准。原请求未确认时查询原任务。

- USB 代次变化且没有对应回执时重新核对板号、连接和原任务，不能用新代次强行确认旧计划。
- 长时间等待用 `get_task(task_id, status_only=true, until="terminal", wait_seconds=45)`。超时继续查原任务，最后省略 `status_only` 读取完整回执。校验可能耗时数分钟。核对终态、`flash.write_result`、`flash.verify_result` 和恢复标记。包摘要校验与写后回读含义不同。
- 只看刷机新增事件用 `get_flash_events(task_id, compact=true, after=0, limit=20, wait_seconds=45)`，后续从 `next_after` 续读。先读完 `has_more` 的分页，若有 `truncated_before` 或 `text_truncated`，按原任务与游标核对完整回执。空页不能作为成功依据。老工位没有这些选项时，省略精简参数，沿用原任务号和游标查询。
- 查看启动进展用 `read_terminal(device, connection_id, limit=2048)`，续读带上原连接、`mode=page` 和 `offset=上次返回的 off`，读完 `more=true` 的后续页再加 `wait_seconds=5` 等待。分页有 `gap` 或 `start_off` 大于请求偏移时，用原连接的归档补查。看到目标或超时即停止。已知启动编号且只需结尾时用 `read_boot(device, boot_id, tail=true, limit=2048)`。逐行核对时省略 `tail`，读到末尾也保存 `off`，每轮只读新增字节。需要同时核对当前连接和公开占用时加 `connection_id` 和 `include_status=true`。换连接或换启动后重新核对。
- 取回备份时优先用 `get_artifact` 的 HTTPS 下载路径。代理保管令牌时用 `prepare_direct_download` 申请单文件凭证，在本地核对大小和 SHA-256。不要把密钥或文件正文传入对话。
- 启动后核对实际启动盘和系统版本。已获准使用板端 SSH 时，调用 `execute_command` 分别读取 `findmnt -no SOURCE /`、`lsblk -o NAME,PKNAME,SIZE,MODEL` 和 `cat /etc/os-release`，检查退出码并把根分区对应到实际磁盘。缺少工具或证据时记录待核实项。测试 OTA 先记录旧版本，只在授权升级后执行并复查启动、版本和服务。
- `cancel_task` 成功仅表示请求已处理。若 `cancel_requested=true` 且任务仍在运行，核对 `cancel_requested_at` 和进度，继续等原任务。长时间停滞请维护者检查进程。取消不能回滚已写数据。
- 只读日志无需占用。刷机无需另占串口键盘。工作结束后用 `release_board` 归还自己的预约。遇到 `lease-proof-unavailable` 或 `lease-unconfirmed` 先查 `get_input_owner`。直连预约到期后，工位自动归还原连接上的空闲预约。已归还时无需人工恢复，刷机结果不明时仍须先核对原任务。登录板卡时使用用户授权的凭据，不猜密码。
- `serial-input-held` 表示串口输入仍有人持有。确认工作已停，用 `list_terminal_sessions` 核对原连接与持有者。只关闭自己的控制桌面，或用 `manage_terminal_input(sid="serial", action="release", connection_id=当前连接, observed=serial_input_owner.id)` 归还自己的串口。复查输入为空、原板及预约代次未变。只有操作者确认原进程已停止后，管理员或该板维护者才可用 `input_owner.generation` 作为 `expected_generation`，带 `process_stopped_confirmed=true` 和实际 `reason` 调用 `recover_board_lease`。勿更换令牌或重启来解锁。
- 桌面键鼠和串口输入可分别使用。遇到其他人正在控制桌面时，刷写或复位前先协调对方结束控制。归还串口不会关闭桌面。
