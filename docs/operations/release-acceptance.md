# 发布验收

先确定候选标签、提交号及目标平台。所有附件均来自该提交，发布后可以用同一份校验文件复核下载内容。

| 对象 | 检查与证据 |
| --- | --- |
| 源码 | 同一提交在主分支的 Go 工位、Python 兼容与工具、浏览器、Windows 和跨节点回归通过 |
| Linux | 在 Ubuntu 22.04 和 24.04 验证全新安装、数据保留和断网后的 API 与 MCP |
| Windows | 实际运行安装器，验证快捷方式、USB 驱动识别、文件清单和卸载后数据保留 |
| 离线安装 | Windows 使用正式完整安装器，Ubuntu 使用同渠道完整 deb 和已配对的 APT 依赖介质。记录安装器摘要和断网方式，核对本机网页、MCP 初始化及图形用例执行器启动 |
| 升级 | 从 1.19.148 起，每个渠道用自身上一受支持的正式版验证升级、数据保留与错渠道拦截。基线版验收全新安装 |
| 交付内容 | 检查版本化文件、SHA-256、已安装文件回执及第三方声明 |
| 图形用例执行器 | Windows 安装验收从安装目录运行测试用例。Ubuntu 解包后运行同一组测试。双渠道校验核对随包执行器记录的 Rust 源码和依赖锁文件摘要，摘要须与审核过的公开提交一致 |
| 本地计时 | 同一次记录列出平台、两种构建模式的开始及结束时间、缓存范围和实际输出 |
| 实板刷机 | 按本次变更选择三条主要路径或完整九项，标明实际覆盖的镜像和介质。相关功能保持一致时沿用已验收回执，可按需抽测 |

涉及工位核心重写或安装器提速时，比较同平台、同渠道两个版本各自默认提供的正式安装包。当前 Ubuntu 和 Windows 的默认入口均提供完整安装包。记录首装总下载量，以及从开始下载到网页和 MCP 各自首次读到实板同一条输出的时间。报告同时记录依赖是否预装、安装后占用及并发测试时的 CPU 和内存。轻量调试包的实测结果单独列出。[工位性能验收](../development/workstation-performance.md)

安装包和接口的独立验收使用模拟设备。需要刷机回归时使用专用实板工位。模拟回归见[开发流程](../../CONTRIBUTING.md)。

Ubuntu 虚拟机验收可为 `tools/test_deb_vm.py` 加上 `--image-workspace`。用候选包和经过摘要核对的云镜像运行。断网后，已安装的网页及 HTTPS MCP 应能共用主访问授权和镜像导入任务，普通分享令牌看不到控制机目录工具。验收记录保留候选包与云镜像摘要。

## Windows 从上一受支持版本整包升级

在两个渠道分别核对上一正式安装包的摘要。用标准账户在同一个 Windows 桌面登录会话中打开前版工位和启动安装器。启动前记录安装目录、服务端口和进程编号，保存可校验的配置和历史记录。SSH 登录可以采集回执，启动安装器的进程仍需位于原工位的桌面会话。Windows Restart Manager 按登录会话关闭进程。[Microsoft Windows Restart Manager](https://learn.microsoft.com/en-us/windows/win32/rstmgr/about-restart-manager)

从前版网页发起同渠道升级，核对原端口恢复、配置和历史记录保留，并验证错渠道安装器拒绝替换原安装。验收回执记录实际渠道和执行方式。

## Windows 跨版本 Web 预检

在候选提交手动运行 GitHub Actions 的 `Windows packages`。填写上一同渠道正式版的 `web_base_version`、安装包 SHA-256 和安装档位。1.19.185 及更早的基线只预检兼容的浏览器资源，保持 `web_include_runtime` 关闭。预检包含 Go Web 服务的组件时，基线须高于 1.19.185，且安装清单声明 `web_runtime` 为 `go-v1`。该任务会校验并临时安装原版安装包，用其中的资产校验器预检候选 Web 压缩包，并在 `decklab-windows-web-earlier-station` 中保存压缩包、兼容信息和 `predecessor-staging.json`。上一版须已支持独立 Web 更新。

正式验收仍须用实际工位原账户在网页启动升级和回滚。核对新旧 Web 版本、采集与 Agent 进程、在途任务及日志连续性。内部版按对应渠道上一正式版及其实际安装包重复验收。

在已分离运行的 Windows 实体工位，可用源码仓库内的 `tools/windows_web_continuity.py` 采集升级前、启用后、回滚后及任务完成四份回执。先准备一项通过已核实 COM 口运行的串口任务，让它连续输出含启动编号和序号的见证行。检查仅从本机读取状态、原任务及日志，按同一连接核对 Web 进程、原采集器、Agent、租约和日志游标。使用发布的组件元数据复核四份回执。

## Ubuntu 独立 Web 更新验收

用 `tools/verify_release.py` 核对已审核的 Web 组件后，在实际运行工位的 Ubuntu 主机上读取基线。此检查核对安装包指纹、渠道、独立进程和实际提供的网页首页。

```sh
python3 -B tools/ubuntu_web_continuity.py baseline --web-metadata "$META"
```

在沿用已核实序列号和 tty 的板卡上，先取得执行租约，再通过[串口命令任务](../reference/http-api.md#durable-serial-command-receipt)运行以下见证。示例任务超时可设为 240 秒，租约和见证时长应覆盖更新及回滚窗口。每次验收设置独有的标记。

```sh
boot=$(cat /proc/sys/kernel/random/boot_id) || exit 1
sequence=1
while [ "$sequence" -le 60 ]; do
    printf 'decklab-web-verify-3cd81b %s %s\n' "$sequence" "$boot"
    sequence=$((sequence + 1))
    sleep 3
done
```

将 `META` 指向审核过的组件兼容 JSON，`TASK` 填原任务编号，`SERIAL` 和 `TTY` 使用设备接口当前报告的值。等待至少一条见证同时写入实时输出和归档后采样。需要主访问凭证时为采样命令加 `--prompt-token`。

```sh
capture() {
    phase=$1
    shift
    python3 -B tools/ubuntu_web_continuity.py capture "$phase" \
        --web-metadata "$META" --task "$TASK" --serial "$SERIAL" --tty "$TTY" \
        --marker decklab-web-verify-3cd81b "$@" > "$phase.json"
}

capture before
# 在同一任务仍运行时，通过本机网页启用该组件。等待至少一条新见证写入。
capture active --previous before.json
# 通过本机网页回滚。等待至少一条新见证写入。
capture rollback --previous active.json
# 等待原任务成功结束、原租约释放、最后一条见证归档。
capture completed --previous rollback.json
python3 -B tools/ubuntu_web_continuity.py verify --web-metadata "$META" --witness-count 60 \
    before.json active.json rollback.json completed.json
```

采样保留实际 Web 组件摘要、首页摘要、systemd 进程编号与调用标识，并从原任务的偏移量检查全部见证。归档暂时落后时，可以重新读取该阶段。只有使用相应正式渠道的实际网页完成启用与回滚，才能计入正式渠道验收。[本机更新和离线校验](install-linux.md#独立更新网页资源与服务)

## 刷机实板回归

比较候选与最近一次通过实板验收的版本。检查普通刷机、URL 极速刷机、内存启动、USB 下载会话、分区布局、刷机任务交互，以及随包交付的刷机执行器和加载器。相关功能和组件一致时，在本次发布记录引用既有回执，注明对照版本和抽测结果（如有）。变化只影响终端、日志等外围功能时，要保留原验收包的摘要，核对两次构建的源码和组件差异，再用最终包复测受影响的操作。

涉及刷机或内存启动时，先确定测试范围。同一份报告里的用例使用同一套安装包。

- **三条主要路径**（`--profile paths`）用 Debian 普通刷机、Bianbu URL 极速刷机和 Buildroot 内存启动各跑一次完整流程。普通刷机和极速刷机优先选 NVMe。在内存启动后确认用户态、根挂载和回到原系统，记录实际达到的阶段。
- **完整九项**（默认）覆盖下表全部组合。如果改动涉及特定镜像格式、分区表或介质，另外验证受影响的组合，必要时跑完整九项。例如，主要路径没有写 NOR，改动 NOR 擦写时仍要在获准的测试板上验证。
- **补充抽测**可以只做镜像预览，或核对首次实际写入的协议记录。两者单独注明，不能计为完整通过。不要靠断电或强制结束进程来缩短测试。结果不明时先查原任务和介质状态。

用安装了本次候选包的 Linux 工位、K3 Pico-ITX、已准许覆盖的测试 NVMe 和 8 MiB NOR。板上如果另有系统盘，保留它作为对照。记录板卡序列号、磁盘型号和容量、连接代次以及实际 USB 速率。固定原始镜像文件名和 SHA-256，同一个系统的三个流程使用同一份原包。

- **Debian** 使用包含 GPT 和 NOR 表、分区表靠后的 K3 Debian 历史 tar.gz，例如 Debian 13 RC3。发布候选需要带该原包匹配的内置分区表。
- **Bianbu** 使用具备该板型内存启动条件的 K3 原版镜像。固定一份可直接读出分区表的包，走常规极速路径。
- **Buildroot** 使用 K3 v1.0.10 原版 ZIP，含 `partition_4M.json` 和 `partition_64M.json`，以及支持 HTTP Range 的固定镜像地址。可替换为具备同一向下匹配场景的新包。

| 用例 | 操作与通过条件 |
| --- | --- |
| Debian 普通刷机 | 从镜像库预览完整写入范围，选测试 NVMe 并启用回读校验。校验通过，冷启动进入该盘的新 Debian。 |
| Debian URL 极速刷机 | 同时选择 NVMe 和 NOR。首次发现后置分区表时确认尚未写入，刷新网页，从原任务继续确认内置分区表。回执包含两种介质，校验对应原包摘要，冷启动进入该盘的新 Debian。 |
| Debian 内存启动 | 以另一系统的盘内基线启动 Debian 原包，串口确认进入 Debian 用户态、根文件系统位于 RAM。复位回盘内基线。 |
| Bianbu 普通刷机 | 从镜像库预览 GPT 和启动区，选测试 NVMe 并启用回读校验。校验通过，冷启动进入该盘的新 Bianbu。 |
| Bianbu URL 极速刷机 | 只选系统盘，验证从包内直接读取分区表并边读边写。冷启动进入该盘的新 Bianbu，NOR 和旁路盘的受保护范围读回与写前一致。 |
| Bianbu 内存启动 | 以另一系统的盘内基线启动 Bianbu 原包，串口确认进入 Bianbu 用户态、根文件系统位于 RAM。复位回盘内基线。 |
| Buildroot 普通刷机 | 选测试 NVMe，保留 NOR，回读 GPT、启动区和系统分区。冷启动从该盘进入 Buildroot shell，用串口核对 `/etc/os-release`。 |
| Buildroot URL 极速刷机 | 同时选择 NVMe 和 NOR，以 HTTP 206 读取 ZIP 目录，按默认 ZIP CRC 流式刷写。实测 8 MiB NOR 应选择 4 MiB SPI NOR 表，回执记录两个介质。冷启动从测试 NVMe 进入 Buildroot shell。 |
| Buildroot 内存启动 | 从同一份原版 ZIP 读取 FAT 启动分区中的内核、initramfs 和 Pico 设备树。串口确认进入 shell、根文件系统位于 RAM，复位回盘内基线。 |

每次写盘前用不同发行版或可识别的盘内版本建立基线。每次复位记录新 boot ID、`os-release`、根文件系统及根分区所在物理盘。Buildroot 可用 `/proc/mounts` 和 `/sys/class/block` 从串口采证。网页任务完成证明执行器完成，冷启动和实际根盘需要独立核验。

若测试盘初始为 Buildroot，先跑 Debian 内存启动和普通刷机，再依次跑 Bianbu、Buildroot 的内存启动和普通刷机，最后依次跑 Debian、Bianbu、Buildroot 的 URL 极速刷机。每次换一个发行版，能直接辨别板子是否仍从旧系统启动。

Buildroot 的启动验收以串口为准。联网后可另核对 OpenSSH 登录。参考 ZIP 的 Weston 使用本地 DRM 后端，远程桌面连通性不用于判定刷机成功。涉及 K1 的设备探测、加载器或刷机行为变更时，加跑 [K1 实板路径](../modules/mcp.md#k1--k3-刷机回归)。

URL 极速刷机要记录压缩包读取和板端确认写入的进度。至少保存一次系统盘的写入速度和预计剩余时间。测试 NOR 写入时，另存一次擦除中显示的预计时间。用独立读回核对所选介质的关键载荷和字节范围。归档摘要和 ZIP CRC 用于核对镜像输入。

每次内存启动都保留 `handoff=acknowledged` 和 `write_result=not-started` 回执。从串口核对根挂载、只读 ext4 环回设备所用的文件及其 tmpfs。对照启动前后的 GPT、启动分区和 NOR 摘要。从内存系统直接进入 USB 下载模式，读回整片 NOR 后再恢复普通系统。Pico 的 UEFI 固件在普通启动时会递增 NOR 变量区里的 `MTC` 计数器。按这个顺序取样可以完整比较 NOR 的每个字节。恢复普通系统后，再核对盘内版本、根盘与磁盘摘要。具体取证命令见[内存启动](../modules/ram-boot.md)。

## 归档和发布门槛

用 `tools/verify_release.py` 核对最终 amd64 Debian 包。原生完整包应包含 Go 工位主程序、网页资源、MCP 工具目录、终端和桌面程序，不应残留旧 `mcp-runtime/`。用 `python3 tools/check_native_install.py <候选.deb>` 检查 Debian 包，对 Windows 使用同一命令检查安装目录。保留命令退出状态、清单和摘要。

在 Ubuntu 22.04 上按[完整包构建指南](../development/complete-build.md#linux-amd64)演练同渠道 1.19.185 → 原生版 → 1.19.185，检查断网后的服务、授权、配置与原数据。原生阶段隐藏系统 Python 入口，验收脚本使用的解释器只负责驱动测试。Windows 使用干净账户核对安装后的 `decklab.exe`、Web、MCP 和独立助手。两平台均须另做实际硬件验收。

复核 1.19.185 旧包时，用对应标签的工具核对 `onie_target.py`、`board_case_target.py`、`desktop_gnome_target.py` 和 `desktop_lxqt_target.py` 在应用目录和冻结运行库中的两份副本，与候选源码逐字节比对。原生包改为核对构建输入和实际板端行为。

在 Linux 工位安装这一份候选 deb，从 DeckLab 网页选中已授权的 Debian 图形测试板，点「远程桌面」。确认由 `/usr/lib/decklab/desktop-worker/decklab-mcp-worker` 建立会话，浏览器收到能辨认的桌面画面。记录安装包摘要、板卡序列号、实际协议和首帧；结束后关闭测试会话。

```sh
python3 tools/check_flash_release.py --version 1.19.0 \
  --linux /path/to/candidate.deb --windows /path/to/candidate.exe > flash-regression.json
python3 tools/check_flash_release.py flash-regression.json --version 1.19.0 \
  --linux /path/to/candidate.deb --windows /path/to/candidate.exe
```

第一条命令生成待填写的记录。只核对三条主要路径时，两条命令都要加 `--profile paths`。每项保存 `GET /api/task?id=...` 的原始 JSON（`task`）、完整协议事件（`protocol`）、串口启动及根盘证据（`console`）和介质读回（`readback`）。记录中使用相对于 JSON 的文件路径，图片放在同一份归档。回执和日志随发布候选留在工位归档，发布说明记录结论和可分享的证据索引。

审阅人核对板卡、镜像、启动和读回证据后填写 `reviewed_by`，并将通过的用例标为 `passed`。校验工具检查所选范围内的记录、任务回执、原包摘要关联和两个安装包的 SHA-256。发现失败或缺证据时，保留原记录并在复测后归档新回执。

草稿发布前后使用 `tools/verify_release.py` 核对实际下载包。需要调查旧版本的实际出包记录时，可参考[历史验收记录](https://github.com/qianqiu-2020/decklab/blob/f0ffcbc/docs/RELEASE_ACCEPTANCE.md)。
