# 开发板身份

各版型与内核组合的实测结果维护在[开发板唯一编号矩阵](../reference/device-identity-observations.md)。新增内核或版型时先追加矩阵，
再按本页规则决定是否可作为正式身份。

在设备工作台或终端左侧的列表中，长按设备可拖动排序。用键盘时，聚焦设备后按 `Alt+↑` 或
`Alt+↓`。顺序保存在当前浏览器，可在列表工具栏切换回「状态优先」。

列表工具栏的「按接口」按串口线所在的物理 USB 口排序，方便在机房对照扩展坞维护。板卡离线后仍按最后一次接入的口排在原位。
集线器内部的端口编号不一定和外壳上的标记一致，所以可以给每个口起别名：在设备详情的「USB 接线」中，串口一行有「接口别名」输入框，
填入外壳标记（例如 `A3`）后保存。排序先按别名，数字按大小比较，所以 `A2` 排在 `A10` 之前。没有别名的口按 USB 路径排在后面。
设置了别名但当前没有接入任何板卡的口显示为「空接口」占一行，不需要时点「移除别名」。
别名对整个工位生效，只有工位管理员能查看和修改。在「按接口」顺序下，管理员可以点「按当前接口顺序编号」，
把当前可见接口按显示顺序写成 `0`…`N‑1`。编号是一次原子写入：列表为空、有重复或非法接口时整体拒绝，
与未选接口的已有别名冲突时返回 409，不会只改一部分。这个排序序号只用于显示和生成别名，本身不是寻址依据。
MCP 授权和分享链接只能看到授权板卡所在接口的别名，空接口和范围外接口不返回；「按接口」按这些别名排序。
MCP 和 decklabctl 用 `port:<别名>` 选择接口：前缀和别名都不区分大小写，解析发生在调用当时，取那一刻接在该接口上的板卡，
因此替换接口上的板子后会解析到新板。空接口、范围外接口和接有范围外板卡的接口统一返回“接口上当前没有板卡”，
不区分具体原因。Windows 只有 COM 名的接口，别名只用于显示，不进入编号候选，也不能作为 `port:` 目标。
「最近输出」优先显示本次连接的串口输出。页面还未收到本次连接的输出时，可看到已归档的最近三行及原时间。
点击「性能历史」可查看近 1 小时、24 小时或 7 天的 CPU、内存和根文件系统用量。
在图中指向采样点，或用下方滑块和方向键选择采样，可读取具体时间和占用率。
采样保存在采集器的设备数据库中，重启后保留，板卡离线时仍可查看。当前由 Linux 采集器约每分钟采一次。

## 自动选择规则

识别同时读取固件的 `/proc/device-tree/serial-number`、ONIE EEPROM、Linux 的
`/sys/devices/soc0/{serial_number,family,soc_id}`，并只读检查 `/boot/decklab-id`。有效的已有板子编号保持不变；固件编号缺失、
为占位值（例如 `0123456789ABCDEF`）、全零/全 F，或已确认重复时，优先使用有效的 SoC 编号。
已经建立的 SoC 身份会优先匹配，避免固件随后修改上报编号而新建另一份档案。

API 的 `serial` 是当前身份编号；`reported_serial` 保留固件原值，`serial_source` 表示
`eeprom-onie`、`uboot-injected`、`usb-link`、`device-tree`、`soc-sysfs` 或 `boot-marker`，`identity_status` 区分 `confirmed` 与
`provisional`。网页详情展示来源和状态。重复保护作用于所有身份来源。

随包 Go 工位组件根据已核实的探测字段和采集器查到的档案、冲突状态选择规范身份。采集器继续在原设备数据库中提交
绑定，复用已有序列号、档案和日志。组件通信失败时，本轮识别停止并保留原记录。源码开发环境缺少 Go 程序时使用同一套选择规则。

串口重新枚举时，Go 根据当轮发现结果判定哪些原连接要退出，以及哪些读线程可续用。采集器等待旧读线程退出、核对端口，
再建立新连接。相同接线自动重连时可沿用已登记的板卡与会话。明确点击「换板」后，新连接进入待识别。
启用 Go 注册库的工位会保留旧串口和刷机任务的历史记录，同时撤销旧连接的执行权限及当前 USB、ADB 和控制槽位配对。
采集服务重启后，仍未识别的接线继续显示为待识别。
Go 决策不可用时，采集器保留原有记录，等待下轮核对再建立连接。

普通识别只读取内核属性和已有标记，不创建文件、不访问物理内存，也不调整时钟、复位、内核或 eFuse 内容。
在已登记的在线板卡上重新识别时，工位同时核对当前板号、原串口连接和执行占用。只有读回的身份与当前板卡一致，
才会更新档案里的主机名和网络信息。读回的板号不符时，请先核对接线，需要更换设备时使用「换板」。
ONIE `0x23` 是跨内核的规范板卡身份。upstream 内核优先从
`/sys/bus/nvmem/devices/*/cells/serial-number@*` 读取；旧 vendor 内核没有 cell 时，服务从
`at24` NVMEM 原始内容解析 TLV，并校验 header、长度与 CRC。已核实生产写入规则的版型可把 U-Boot
注入 DT 的 EEPROM 编号作为兼容入口；decklab 以 `/chosen/u-boot,version` 作为注入证据，不根据序列号
格式猜测。未知固件来源仍为候选身份。
没有永久编号时按 USB by-path 摘要显示 `unprovisioned-…`，日志分连接暂存到
`logs/_unprovisioned/<path-hash>/<connection-id>/`，避免同一插口先后接板时静默合并。

## USB 刷机线配对串口

选中板卡后，在「设备信息 → USB 接线」查看采集器所在上位机的接口位置。以 `3-4.2` 为例，表示 USB 总线 3 的
4 号口，接着经过下一级集线器的 2 号口。Linux 的位置与 `lsusb -t` 一致，可以在设备列表直接搜索。
串口显示当前设备节点和 USB 路径。点「核实 ADB」会只读核对板号和连接，记录最近核实的上位机位置。
ADB 核实板号并找到 USB 路径时，设备信息将其标为「ADB / 刷机口」。当前下载模式的接口可独立核实。
模式切换或设备重新枚举后，仍可在设备信息中查看可用的接线记录。
仅在配置中登记的路径显示「仅登记」。同一个实体接口在 USB 2.0 和 USB 3.0 下可能有不同的总线号。
Windows 的 USB 树会沿 PnP 设备关系将已识别的 COM 口关联到 Hub 端口。部分驱动只提供 COM 名或 ADB 身份，
缺少唯一关联证据时保留「位置不可用」。

从设备列表打开「USB 拓扑」，默认按主机插口查看「物理接线」。根据内核的 Type-C 连接器关联，同一个
USB-C 插口只出现一次。集线器、扩展坞和直连串口下方列出实际设备，点击板名可打开板卡。主机没有提供
插口关联的设备列在「其他 USB 连接」中。
集线器和扩展坞的标题显示到主机的上联速率。各个设备行显示该接口当前协商的速率，
由 Linux USB 设备的 `speed` 属性提供。空闲口没有已协商的速率。
「端口能力」显示系统识别到的协议档位，已配对的 USB 2.0 和 USB 3.x 分支采用较高档。
系统只报告 USB 3.x 协议时，显示基础的 5 Gb/s 档位。`≥5 Gb/s` 保留了更高档位的可能。
设备协商到 480 Mb/s 时，端口旁的提示区分系统识别到的 USB 2.0 端口和当前走 USB 2.0 的
USB 3.x 端口。展开提示可看换口与换线的排查步骤。协商速率只能反映本次连接。
点击「实时测速」按约一秒窗口显示 USB 设备的实际发送和接收速度，方向以上位机为准。
采样使用 Linux `usbmon`，只取完成事件的字节数。关闭弹窗后停止采样，重新枚举的接口需要刷新拓扑以核对当前设备。
Windows 采集器通过系统的 USB Hub 接口读取控制器、端口和协商速率，并使用系统报告的伴随端口对应
物理插口。Windows 实时测速通过 USB UCX 事件跟踪读取完成传输的字节数，需要管理员或性能日志权限。
无法把某个设备的跟踪事件唯一对应到 USB 端口时，该设备显示「实时速率不可用」。
当高速和兼容分支的 Hub 层级一致、端口可按内核路径配对时，物理视图将两条分支合并为一棵接线树，
按层显示内置集线器以及其下已用和空闲的端口。无法配对时，同一主机插口卡片内会保留各自的分支。
端口编号取自 Hub 层级，机壳印字需对照实物。打开或刷新拓扑时，采集器读取一次 ADB 清单，
通过现有在线会话只读核对板号，标记已核实的板卡，以及离线或未授权的接口。

点击「Linux 总线（lsusb -t）」查看内核的总线、集线器、驱动和链路速率，便于与命令输出对照。
Windows 对应的页签为「Windows USB 树」，按原生 USB 控制器和 Hub 层级展示。
物理接线和 Linux 总线使用一致的接口与速率样式。同一个物理连接在两个视图中沿用同一颜色，
已关联的节点显示板卡 ID 和序列号。
速率标签用文字和颜色区分超高速、高速、全速和低速。设备地址是主机为本次 USB 枚举分配的编号。
以 `3-4.4.1` 为例，`3` 是总线号，三个端口数字依次指主机端口和两级集线器端口。集线器本身
也是 USB 设备，因此在树中有自己的地址及下游分支。常见驱动 `btusb` 对应蓝牙，`uas` 对应 USB
存储的 USB Attached SCSI 协议。扩展坞中的 USB Billboard Device 用来报告 USB-C 备用模式信息。
同一板卡的串口、ADB 和刷机口标签也使用同一颜色。鼠标指向或键盘聚焦任一标签，可高亮该板的全部接口。
「只看 DeckLab 相关分支」会保留已核实的接口、带历史记录的端口及其上级接线。已核实板号的 ADB
位置统一标为「ADB / 刷机口」。没有当前连接核实结果的记录在对应端口上用灰色显示。
历史路径也可在板卡的「设备信息 → USB 接线」里查看。

设备工作台显示最近三行实时串口输出和上位机采集时间。Linux 采集器约每分钟读取板卡的 CPU、内存
和根文件系统用量，网页显示采样时间和通道。采样优先通过已核实的 ADB，也可用 SSH 或空闲串口。
SSH 复用设备登录配置，并用从板卡 USB 或串口读到的公钥核对主机身份。串口需要已登录的空闲 Linux
Shell。串口被占用时保留上一轮的数据，超时后标记为已过期。
CPU 分母取 Linux 实际在线的核数，分子是采样期间平均占用的等效核数。内存和根分区显示已用容量和总容量。
已识别核心型号时，资源栏显示各组用量和趋势，例如 K3 的 X100、A100 或 K1 的 X60。无法识别型号时显示整机 CPU。
每项趋势图覆盖过去一小时，采集器重启后从第一条新样本开始绘图，间断采样留空。

板子进入下载模式后，检测 USB 设备时执行器先发一条只读查询
`getvar:decklab-link-<16 位随机十六进制>`。SpacemiT K1/K3 的 BootROM 会在串口打印
`fastboot_handle_command: <变量名>`，U-Boot 的 Fastboot 打印 `WARNING: unknown variable: <变量名>`，
所以回显这个暗号的串口，就是接在同一块板上的那根线。全程不改固件和 U-Boot，不往串口写字节，也不靠时间先后推测。
暗号只用一次，回显在单根串口上才算证据：

| 串口身份 | USB 读到的编号 | 结果 |
|---|---|---|
| 已识别 A | 无（BootROM） | USB 口标为 A 的刷机线（`linked`），刷机身份仍按 USB 一侧规则 |
| 未识别 | B（EEPROM / Fastboot） | 串口绑定到 B，来源记为 `usb-link`；已有档案沿用原标签和原来源 |
| 未识别 | 无 | 只记配对（`paired`）；同一任务的临时 U-Boot 读到 EEPROM 编号后再绑定串口 |
| 已识别 A | B（与 A 不同） | 只报告 `mismatch`，不改绑；换板仍需先点“准备换板” |
| 多根串口回显 | 任意 | `ambiguous`，不绑定，提示检查接线 |

USB 重新枚举后配对作废，再次检测时重发新暗号。任务自己完成并核实过的 BootROM → 临时 U-Boot
切换会保留配对。配对状态由 `/api/flash-target` 与 `/api/flash-discover` 的 `console_link` 字段返回。

## /boot 软件标记兜底

确认目标连接后，显式初始化一次：

```sh
decklabctl --actor operator --device unprovisioned-实际摘要 identify --init-boot-marker
decklabctl --device 返回的device_key rename --label milkv
```

源码环境用 `python3 decklabctl.py`。命令通过现有串口服务访问板子；在可写的 `/boot/decklab-id`
生成 `boot-<UUIDv4>`，同步到磁盘后重新识别。不会自动挂载、重新挂载或创建 `/boot`。
已有有效文件直接复用，损坏文件、符号链接、只读分区或写入失败均报错，不覆盖、不自动换号。
普通网页“识别设备”及不带该参数的 CLI 命令只读标记。API 对应 `init_boot_marker: true`，
成功操作写入历史。已有硬件身份的在线设备不需要初始化标记。使用 Go 注册库时，显式初始化需要
主访问身份和原串口连接编号。若原标记已登记但文件缺失，操作会提示核对当前板卡。

这是系统文件身份，不是出厂硬件序列号。API 使用 `serial` 字段，日志目录是
`logs/_provisional/boot-marker/boot-<UUID>/`，网页注明“/boot 软件标记”。改标签、换 tty/USB 插口、重启服务不改变编号。
已登记的标记保持档案连续。后来在同一 USB 路径读到新写入的有效 EEPROM 编号时，服务会把该标记的
候选档案、标签和操作历史自动迁入正式编号目录；换过插口、来源不匹配或目标编号冲突时，仍需通过
明确的档案更正进行迁移。

保留文件才能延续身份；重装丢失后不能凭相同 USB 插口找回。制作通用镜像或克隆到其他板子前
移除标记，在目标板重新初始化。检测到重复标记会保留冲突并拒绝合并；两块克隆设备从未同时出现时，
仅靠该文件无法证明它们是不同硬件。使用 Go 注册库时，初始化应答丢失后用 `GET /api/task?request_id=原请求编号` 查原任务。
如果结果未知，核对原操作已停止并解除任务占用后，先用普通「识别设备」读取标记。

## SpacemiT K1 / Milk-V Jupiter

已核对厂商驱动：K1 的 `soc_chip_id` 来自 eFuse bank 7 的 55 位芯片编号；socinfo 驱动将其
以 16 位大写十六进制输出到 `/sys/devices/soc0/serial_number`。识别拒绝空值、全零、全一及超出该范围的值。
实现依据固定版本的 [SoC 驱动](https://github.com/spacemit-com/linux-6.6/blob/31c449aeaad8c7759bc983ca0e26946e5b6746dc/drivers/soc/spacemit/spacemit-socinfo.c)、
[eFuse 布局](https://github.com/spacemit-com/linux-6.6/blob/31c449aeaad8c7759bc983ca0e26946e5b6746dc/arch/riscv/boot/dts/spacemit/k1-x-efuse.dtsi) 和
[只读 NVMEM 驱动](https://github.com/spacemit-com/linux-6.6/blob/31c449aeaad8c7759bc983ca0e26946e5b6746dc/drivers/nvmem/spacemit-efuse.c)。

当前现场的 Bianbu 6.6.63 提供此接口；另一块运行 7.2.2+ 的板子没有对应设备树节点和 sysfs 属性，
手工限定范围的只读访问返回 `EFAULT`。这只能说明当前系统未能读取，不能说明芯片没有唯一 ID。
获取真实硬件编号可以补齐只读 NVMEM/socinfo 驱动与设备树，或由固件将真实编号传入设备树；
当前也可使用上面的 `/boot` 软件标记。安装 decklab 包不会修改开发板内核。
现场两块板的有线 MAC 也相同，不能作为它们的唯一身份；“永久 MAC”并不保证没有出厂或克隆重复。

## Vendor 6.18 实测

SpacemiT K3 Deb1 的 Bianbu 4.0.7 / `6.18.3-generic` 已提供 `at24` 和 NVMEM，EEPROM 为
`atmel,24c02`、256 字节。设备树含 `onie,tlv-layout`，但内核配置为
`# CONFIG_NVMEM_LAYOUT_ONIE_TLV is not set`，因此没有 `cells/serial-number@*`。
EEPROM 原始 ONIE 表中的 `0x23` 为 `a1b2c3d4e5f60101`，CRC 有效，DT serial 也是同一值。
服务可从原始 NVMEM 得到稳定身份；vendor 内核启用该配置后即可与 upstream 使用相同 cell 路径。

## 修复重复后解除冲突

两个在线串口报告相同编号时，服务持久记录冲突。普通离线档案可重新绑定；
冲突记录在断开、重启、另一块板改号后仍保留，避免重复编号混入同一档案。

重复编号已修复后，可直接在网页确认当前连接属于原档案：

1. 对待识别串口点击“识别设备”。若读到的编号曾有冲突、已有对应档案，且其他在线串口未报告该编号，
   网页展示原档案的编号、标签、主机名、最后连接时间和串口位置。
2. 核实当前板子与原档案属于同一块硬件，并确认其他板子已使用不同编号。填写核实原因，再确认关联原档案。
3. 服务重新读取当前板子的身份，核对连接、编号、档案及冲突记录均未变化后，解除该编号的旧冲突并绑定原档案。
   原标签和历史日志保留，本次连接的暂存日志归入同一档案；原因及原冲突时间写入操作记录。

确认由发起识别的页面提交，只对原串口连接有效，十分钟后失效。重连、换号或原档案变化后须重新识别并核对。
仍有其他在线串口报告相同编号时，不提供确认关联入口；Agent 也不能代替网页操作者确认。
没有旧冲突的普通离线重连继续按相同编号直接接续原档案，无须每次确认。
此操作保留板载编号；如果原档案混入过多块板的日志，应先整理归属，不能直接确认合并。

网页无法使用时，可由管理员离线解除。先停止服务并备份整个数据目录，再执行以下命令；
默认只读预览，带 `--apply` 才修改注册表：

```sh
sudo systemctl stop decklab
sudo decklab-admin --base /data/decklab-data resolve-conflict --serial VERIFIED_SERIAL --reason '已核实其他板已改为独立编号，原档案属于保留编号的板子'
sudo decklab-admin --base /data/decklab-data resolve-conflict --serial VERIFIED_SERIAL --reason '已核实其他板已改为独立编号，原档案属于保留编号的板子' --apply
sudo systemctl start decklab
```

`VERIFIED_SERIAL` 换成已核实的原编号。启动后在对应待识别串口重新识别。
源码环境使用 `python3 -m decklab_core.admin`；源码服务停止/启动使用当前部署的服务名。
Windows 安装版使用 `decklab-admin.cmd` 或 `decklab.exe admin`，步骤见 [Windows 指南](../operations/install-windows.md#核实后解除旧序列号冲突)。

命令要求已有档案及非空核实原因；只删除指定编号的冲突标记，不更改板载编号、身份来源、
标签或档案内容。原冲突时间及原因写入 `identity-conflict-resolved` 操作记录，并与解除操作一起提交。
重复执行无冲突时不会重复写审计。若之后再次发现两个在线串口报告该编号，仍会重新阻止并记录冲突。
仅凭另一块板离线不能证明编号唯一；历史混入多块板的档案应先核实整理归属，不直接解除后合并。

## 更正已经核实的旧档案编号

确认旧档案的所有日志都属于同一块板后，停服务并备份，再使用管理命令（默认预览）：

```sh
sudo systemctl stop decklab
sudo decklab-admin --base /data/decklab-data correct-serial --old OLD_SERIAL --new VERIFIED_SOC_SERIAL
sudo decklab-admin --base /data/decklab-data correct-serial --old OLD_SERIAL --new VERIFIED_SOC_SERIAL --apply
sudo chown -R decklab:decklab /data/decklab-data
sudo systemctl start decklab
```

更正保留标签、会话和事件，将日志迁入新编号目录；数据库更新成功后删除旧日志和旧目录。
已有目标身份或不同内容的同名日志会阻止更正。旧编号的冲突记录继续保留。
不要将已经混入多块板记录的旧档案整体更正为某一块板。
源码环境使用 `python3 -m decklab_core.admin`；当前源码服务由 `systemctl --user … decklab-source` 管理。

候选编号经生产记录或多板对比确认后，如果编号本身不变，使用：

```sh
sudo systemctl stop decklab
sudo decklab-admin --base /data/decklab-data confirm-serial --serial VERIFIED_SERIAL
sudo decklab-admin --base /data/decklab-data confirm-serial --serial VERIFIED_SERIAL --apply
sudo chown -R decklab:decklab /data/decklab-data
sudo systemctl start decklab
```

该操作把 `soc-sysfs` 或 `boot-marker` 候选目录迁入 `logs/<serial>/`，并记录
`identity-confirmed` 事件。预览不修改文件或数据库。
