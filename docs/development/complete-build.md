# 完整包构建

从干净的 `main` 提交构建。版本取自 `tools/release_inputs/version.py`。重建旧包请使用对应标签的源码、依赖锁和构建说明。

构建机用 Python 运行打包和验收工具，用 Node.js 22 和 npm 按 `frontend/package-lock.json` 生成浏览器资源。安装后的工位无需 Python、Node.js 或外装 MCP SDK。网页、采集、MCP 和 Agent 在同一台主机随整包更新，命令行使用随包提供的原生客户端。资源中心按[发布指南](../operations/release.md)单独构建。

macOS 工位仅支持 Apple 芯片，先构建[工位程序](#macos-完整包)，再制作[图形安装器 DMG](#构建-mac-图形安装器)。也可本地构建[便携预览包](../operations/install-macos.md#源码构建和验收)。

Ubuntu 和 Windows 优先使用完整包，包含刷机执行器、K1/K3 临时加载器、桌面组件和第三方声明。Windows 另含 USB 驱动。Ubuntu 需要 22.04 或更高版本的系统依赖。轻装工位和独立桌面包可用于调试，外置板控驱动按需安装。

内部工位包可通过 Linux 构建参数 `--fleet-center-url https://fleet.example.test:8900`，或 Windows 参数 `-FleetCenterURL https://fleet.example.test:8900` 预填资源中心。使用组织 CA 时，同时指定 `--fleet-center-ca <PEM 文件>` 或 `-FleetCenterCA <PEM 文件>`。只有内部发行渠道可以携带这份配置。没有已确定的中心地址时省略这些参数。社区包和内部包的管理员都可在部署时设置自己的中心。详见[工位注册](../modules/fleet.md#预填工位的中心地址)。

**内网工位安装包必须携带一张经组织核准的 HTTPS 根证书。** 当资源中心和更新源的构建输入分别只含同一张根证书时，三个平台自动复用它。其他情况，包括离线包、使用不同 CA 或证书链时，Ubuntu 和 macOS 传入 `--station-root-ca <单张根证书.pem>`，Windows 传入 `-StationRootCA <单张根证书.pem>`。使用当前有效、可签发 HTTPS 证书的自签根。构建器只打包其 DER 公共证书，拒绝私钥、叶证书及多张证书。社区包不接受该参数。

安装时按打包的内容摘要检查 `station-root-ca.cer`，不从登记响应、用户改写的端点或网络下载根证书。请在隔离环境核对缺证、已有证书、取消、升级和重复安装，具体行为见[内网包的根证书](../operations/station-https.md#内网包的根证书)。完整包和独立工位包都执行检查，桌面和 TitanX 附加组件不另行导入。

## 准备两平台的依赖

使用工作流固定的公开组件归档及 SHA-256。脚本校对归档内容和目标 CPU 架构，再套用当前提交中审查过的刷机材料。
构建器从 `native/mcp-gateway` 生成工位主程序，并收集实际链接的模块与 Go 许可文件。
Go 模块要求 Go 1.26.12。Windows 上，Go 1.25.0 至 1.26.8 编出的程序（包括这些版本的 `go.exe` 本身）会改动从父进程继承来的标准输出管道。之后父进程往同一根管道写一大块数据时，可能永远阻塞。经 SSH 运行的 PowerShell 构建就会因此停住，详见 [golang/go#80979](https://github.com/golang/go/issues/80979)。所以 Windows 构建机不要使用更早的工具链。
Linux 桌面组件在 Ubuntu 22.04 amd64（glibc 2.35）上构建。Windows 使用 x64 Windows、Python 3.12 和 Inno Setup 6。两平台从 FreeRDP SDK 构建 Go 桌面进程时，需为 cgo 准备目标平台的 C 编译器。

完整版打包入口使用 Rust 1.94.1 编译 PraisonAI 图形用例执行器。编译主机需运行 `rustup toolchain install 1.94.1 --profile minimal`。Ubuntu 构建机使用 `libssl-dev`，Windows 构建机使用 Visual Studio 的 C++ 构建工具。Cargo 按 `native/visual-runner/Cargo.lock` 取依赖，构建产物和依赖许可证随安装包交付。Ubuntu 的 `--visual-runner` 和 Windows 的 `-VisualRunner` 可复用已审核的同平台目录。打包器会重新核对二进制、当前源码、依赖锁文件和许可证的摘要。

在 Linux 上单独验证图形用例时，第一项测试用模拟模型检查 Rust 执行器如何调用工具，第二项在 Go 工位中核对操作、截图和回放。

```sh
python3 tools/build_visual_runner.py --platform linux-amd64 --output build/visual-runner-local
export DECKLAB_TEST_VISUAL_RUNNER="$PWD/build/visual-runner-local/decklab-visual-runner"
PYTHONPATH=tests python3 -m unittest test_device_agent.LightweightAgentTests
go -C native/mcp-gateway test -tags decklab_registry_slice -modfile=registry-slice.mod \
  -run '^TestVisualNativeRust$' ./internal/stationweb
```

把组件放在 `build/install-components/<平台>/`，本地 Debian 包和 Windows 安装器都输出到 `dist/`。运行目录与构建目录独立。

完整包和轻装工位包都内置 Go 工位注册库。构建清单记录 `registry-slice.mod` 和 `registry-slice.sum` 的摘要。需要离线构建时，先在 `native/mcp-gateway` 下运行 `go mod download -modfile=registry-slice.mod` 准备模块缓存。Windows 可通过 `-NativeGateway` 复用 `python tools/build_native_gateway.py --station-registry --platform windows-amd64 --output build/registry-test/decklab.exe` 构建的程序，保留相邻的 `third-party/mcp-gateway` 清单和许可证。

## 从打包运行到升级验收

两个平台在对应的构建机上执行 `tools/build_local_release.py`。使用干净的同一源码提交和同渠道旧包。先准备本平台的构建输入，再把构建参数放在 `--` 之后。正式压缩使用 `--release-compression`。1.19.187 升级验收使用同渠道的 1.19.185 完整包，事先对照正式发布摘要。内部版改用 `--edition internal`，在 `--` 后指定 Linux 的 `--nexus-update-base` 或 Windows 的 `-NexusUpdateBase`，按需附加组织配置。

Ubuntu 验收使用 Ubuntu amd64 云镜像和已经核实的 SHA-256。用 `--linux-upgrade-from` 指定旧包，检查升级后的配置和 Web 重启后的两个 HTTPS 入口。`DESKTOP_WORKER` 指向[已构建的桌面程序目录](#独立验证-go-桌面组件)。

```sh
python3 tools/build_local_release.py --edition community --profile complete \
  --terminal-worker "$LINUX_TERMINAL_WORKER" --accept-install --release-compression \
  --linux-vm-image "$UBUNTU_IMAGE" --linux-vm-sha256 "$UBUNTU_IMAGE_SHA256" \
  --linux-upgrade-from "$PREVIOUS_DEB" -- \
  --runtime "$DESKTOP_WORKER" --components-manifest "$FLASH_COMPONENTS"
```

Windows 在干净的验收账户下用 `--windows-upgrade-from` 指定保留了版本号文件名的旧安装器。开始构建前，脚本会核对验收账户和旧安装器路径。验证脚本会启动旧版，检查升级前后的同端口双 HTTPS 入口，再验证仅由启动参数指定 HTTP 绑定时重启后的两个入口。
构建脚本校验 `build/platform-tools/` 里的 ADB 和 Fastboot 归档，缺少时尝试下载。离线构建可预先放入与 `tools/stage_platform_tools.py` 中版本和 SHA-256 一致的原始归档。

```powershell
python tools/build_local_release.py --edition community --profile complete `
  --terminal-worker $WindowsTerminalWorker --accept-install --release-compression `
  --windows-upgrade-from $PreviousSetup -- -FlashComponents $FlashComponents -DesktopRuntime $DesktopRuntime
```

### Linux 工位包与独立桌面组件

常规 `tools/build_deb.py` 输出一份 `decklab` 完整包，适合现有安装通过原渠道升级。加
`--separate-desktop` 可从同一批输入生成两个不同名的包，供新工位选择安装。

- `decklab-station` 包含网页、原生 HTTP MCP 网关、终端、ADB、刷机执行器和 K1/K3 加载器。
- `decklab-desktop` 提供 RDP/VNC worker 及其运行库，依赖同版本、同发行渠道的工位包。可先安装工位包，稍后再执行 `sudo apt install ./decklab-desktop_<版本>_<架构>.deb`。
- 验收分包时，执行 `python3 tools/verify_release.py <工位.deb> --linux-package --desktop-component <桌面.deb> --version <版本> --edition <community或internal>`。再执行 `python3 tools/test_deb_container.py --package <工位.deb> --desktop-component <桌面.deb>`，它会在容器里断网验证 MCP、刷机资源、桌面组件安装和 VNC 截图。

两种安装方式都在一台主机运行。安装前核对软件包名、版本及架构。

Ubuntu amd64 成品在 Ubuntu 22.04 构建机安装 `gcc-11`、`libgcc-11-dev`、`musl-tools` 和 `libdeflate-dev`。前两项使用 `packaging/visual-static-linux-amd64.json` 中 `gcc-runtime.version` 指定的同一修订版。若软件源已替换该版本，先按 Ubuntu 签名索引核对新版本的源码、发行版补丁、目标文件和版权文件，再更新清单。

构建器按清单核对静态库、头文件、版权文件和来源版本，把密集 PNG 的解压器静态链接到工位已有的 Go 可执行文件。ARM64、RISC-V、Windows 以及单独构建的网关使用 Go 标准 PNG 解码器。

Linux 正式包的构建机需安装 `dpkg`、GNU `binutils`（提供 `ar`）和支持 `--long=26` 的 `zstd`。构建器先用 `dpkg-deb` 生成保留所有者、权限、硬链接及维护脚本的归档，再将数据成员压成 `data.tar.zst`。两个压缩线程使用 19 级压缩和最大 64 MiB 的匹配窗口，使大包中相距较远的重复数据也能复用。构建磁盘须容纳未压缩的临时包及其展开的数据归档。安装端由支持 zstd 的 `dpkg` 直接解包。开发时用 `--local-fast` 可改用 `dpkg-deb` 自带的 3 级压缩。

要复现归档字节，请固定构建工具与组件输入。在 CI 中可用 `export SOURCE_DATE_EPOCH=$(git log -1 --format=%ct)` 将归档内文件时间限制到源码提交时间。更早的文件保留原时间。省略此变量时构建器默认取 Unix 时间 0。正式包的外层 `ar` 成员时间统一为 0。各包先在输出目录下的临时目录构建，压缩成功才替换同名产物。

#### Arch Linux x86_64

从同版本、同渠道且已核对 SHA-256 的 Linux amd64 完整包生成 pacman 包。复用网页、Go 程序、刷机执行器和运行库。仅对包含 `usr/share/decklab/arch/` 的新版完整包有效。分包、其他架构或缺少安装脚本的旧包会被拒绝。

在 Arch 安装 `libarchive jq zstd openssl`，在 Ubuntu 安装 `libarchive-tools jq zstd openssl`。以普通用户在仓库根目录运行以下命令，`DEB` 为已验证的完整包路径。脚本会执行包内的打包脚本，务必先确认来源。

```sh
bash packaging/arch/build.sh "$DEB" dist
```

社区版输出 `decklab-<版本>-1-x86_64.pkg.tar.zst`，内网版输出 `decklab-internal-<版本>-1-x86_64.pkg.tar.zst`。内网包沿用私有配置及证书，只能通过内网分发。记录成品的 SHA-256，在隔离的 Arch 主机上按[安装说明](../operations/install-linux.md#arch-linux-x86_64)验证。检查 `pacman -Qkk`、服务自启、串口双向通信、ESP32 回执及下载模式板号，确认忙时升级被阻止、重装后数据保留。

#### 独立验证 Go 桌面组件

Linux 和 Windows 仍可使用 1.19.214 已核对的 FreeRDP SDK。它们沿用 ABI 1，连接启动超时时按原库提供的错误信息报告。新编译的库还可单独报告等待启动超时。兼容检查同时绑定当前包装层源码和原平台整份清单的 SHA-256，并逐文件核验。包装层再次变更后需要重新构建和审核 SDK。

在 Ubuntu 22.04 amd64 上准备经过审查的 FreeRDP SDK。`FREERDP_SDK` 指向包含包装库和 SDK 清单的目录。输出路径必须尚不存在。

```sh
go -C native/desktop-worker test -race ./...
python3 tools/build_desktop_worker.py --platform linux-amd64 \
  --sdk "$FREERDP_SDK" --output build/desktop-go
```

Linux 的 `--runtime` 需要上述输出目录，其中 `runtime-manifest.json` 采用版本 3，记录目标平台、程序、源码、许可和 SDK 摘要。交叉构建 Windows 组件时使用对应的 Windows SDK 与 `--platform windows-amd64 --cc x86_64-w64-mingw32-gcc`。

Go 桌面进程通过 FreeRDP 处理 RDP，包括旧配置里的 `rdp+ntlm-password`。交付前需在目标平台验证登录方式、证书、输入和断线恢复。

### Windows x64 离线安装介质

对当前完整安装器，离线介质使用同渠道正式安装文件和 SHA-256。验收在断网的 Windows x64 上用干净账户运行安装器，确认网页可打开、MCP 可初始化，且安装目录中的图形用例执行器能启动。[Windows 离线安装](../operations/install-windows.md#windows-x64-完整离线安装)

### Ubuntu 22.04 离线安装介质

把同渠道的完整 `decklab_${VERSION}_amd64.deb` 放在 `dist/`。用下文描述的目录准备 Ubuntu 的 Jammy、Jammy Updates 和 Jammy Security 签名索引，以及从干净基线安装这个 deb 时 APT 解析出的依赖。

```sh
python3 tools/ubuntu_offline.py dist --version "$VERSION" --edition "$EDITION" \
  --complete --apt-staging "$APT_STAGING"
python3 tools/verify_release.py dist --version "$VERSION" --edition "$EDITION" --ubuntu-offline
```

离线清单绑定同版完整 deb、安装脚本和 Ubuntu 依赖归档。构建器逐个复核上游软件包摘要，并使用封存的基线核对依赖集合。两个渠道使用各自的完整 deb，相同的 Ubuntu 依赖归档可以复用。

#### 封存 APT 输入

使用干净的 Ubuntu Server 22.04（Jammy）amd64 软件包状态解析安装依赖。联网准备机保存经签名验证的 APT 索引、解析出的版本和软件包校验记录，以及实际下载的 `.deb` 文件。封存材料取自本次审核的依赖组合。

`APT_STAGING` 使用以下目录和文件。构建器用上游签名复核索引，用索引中的 SHA-256 复核软件包，再用 APT 对当前应用包重新求解依赖。

- `stock-dpkg-status` 是干净基线的 `/var/lib/dpkg/status`。镜像和状态摘要由 `tools/ubuntu_offline_apt.py` 固定。
- `indices/` 保存 `ubuntu-archive-keyring.gpg`，以及各套件的签名 `InRelease` 和解压后的 `Packages`。使用唯一的本地文件名，保留原始签名和索引字节。
- `signed-index-receipt.json` 是索引数组。每项包含 `suite`、`inrelease_input`，以及以相对索引路径为键的 `packages`。每个索引值的 `filename` 指向 `indices/` 中的文件。
- `apt-package-receipt.json` 是软件包数组。每项包含 `package`、`version`、`architecture`、`filename`、`signed_index`、`url`、`sha256` 和 `bytes`。`filename` 指向 `packages/` 的本地文件，`signed_index` 指向采用的本地 `Packages` 文件。构建归档仅保留签名中的软件包相对路径。
- `upstream-package-versions.txt` 每行记录一项 `包名=版本`，与前述软件包数组一致。

## 组件清单

`manifest.json` 示例：

```json
{
  "version": 1,
  "platform": "linux-amd64",
  "executor": {"path": "decklab-flash", "sha256": "64位十六进制摘要"},
  "loaders": {"path": "flash-loaders", "files": {"manifest.json": {"size": 123, "sha256": "摘要"}}},
  "notices": {"path": "notices", "files": {"LICENSE": {"size": 123, "sha256": "摘要"}}}
}
```

`files` 必须包含相应目录全部文件的实际长度和摘要，可由 `tools.install_components.tree_inventory` 生成。Windows 增加 `driver` 同样结构，要求包含 `spacemit_usb.inf`、`WinUSB/spacemit_amd64.cat`、`driverinstall.exe` 和该驱动依赖的其他文件。构建离线核对精确清单、CPU 架构和 RAM 清单；缺少或改变材料立即失败。

新刷机执行器通过 `--capabilities` 上报 `stream_flash_v2`、`eeprom_identity`、`k3_usb_speed`、`k1_disk_inventory`、`k1_disk_write` 等能力。支持 K1 选盘加载器从 URL 写入 NOR 的扩展执行器还需上报 `k1_stream_nor`。登录用例在目录中以 `login_action` 指定动作，可选 `reject-password`、`sign-in`、`lock-unlock`、`logout-login`。两种发行版使用同一套运行代码。

内部构建可为旧组件提供 `--legacy-components <JSON>`（Linux）或 `-LegacyComponents <JSON>`（Windows）。其中 `stream_v2_executors` 列出已经核实支持该协议、但还未声明该能力的旧执行器 SHA-256，`login_actions` 按旧用例 ID 对应登录动作。私有构建目录根下的 `legacy-components.json` 可以作为默认输入。升级后仍显示原有用例 ID 和执行历史。新执行器明确上报的能力、用例自身明确填写的动作始终优先。社区构建只采用组件声明和用例自身描述。

## Linux amd64

先校对组件并[编译 Go 终端解析器](#原生-go-终端解析器)。以下命令从 SDK 构建桌面进程并打包。已按上文生成 `build/desktop-go` 时，直接执行第二条命令。

```sh
python3 tools/build_desktop_worker.py --platform linux-amd64 \
  --sdk build/install-components/linux-amd64/desktop-runtime --output build/desktop-go
python3 tools/build_deb.py --runtime build/desktop-go \
  --terminal-worker build/terminal-worker-linux --output dist
```

安装后，`/usr/bin/decklab-*` 和 `decklabctl` 调用 `/usr/lib/decklab/decklab-mcp-gateway` 的不同子命令。终端与桌面程序分别位于同一安装目录下的 `terminal-worker/` 和 `desktop-worker/`。

在一次性 Ubuntu 22.04 容器中演练升级、降级和重装，可执行以下命令。旧包与新包须同名、同渠道，且新包版本更高。

```sh
python3 tools/test_deb_container.py --package "$CANDIDATE_DEB" \
  --upgrade-from "$DEB_1_19_185" --expect-registry-owner go
```

脚本先安装依赖，断网后执行 1.19.185 → 原生版 → 1.19.185。原生阶段隐藏系统 Python 入口，检查实际服务、数据保留和命令行。模拟设备验收不覆盖 systemd 激活或真实硬件。

私有工位包可通过 `--visual-cases <目录文件>` 和 `--visual-fixtures <素材目录>` 附带图形用例和媒体样例。素材目录使用发版自测脚本 `gui --prepare-fixtures` 生成的四个 `release-*` 文件。用例目录的 `media_test_user` 指明板上的专用账号。

为组织包启用 Debian 自测模板时，将已审核的发版清单和与之匹配的图形目录合并到一个新文件。以下路径由构建者指定，输出放在仓库外。

```bash
python3 -m tools.release_inputs.selftest --source "$RELEASE_CHECKS" \
  --visual-cases "$VISUAL_CATALOGUE" --component-root "$VISUAL_COMPONENTS" \
  --output "$PRIVATE_INPUTS/visual-cases.json"
```

若组织包还要支持八项合批，Linux 用 `--release-batch`，Windows 用 `-ReleaseBatch` 指向已审核的发版源清单。源清单须包含原三项冒烟和有序的五项 `batch_checks`。构建只把用例编号、原编码、执行位置和脚本摘要写到独立的 `release-batch.json`，不更改原图形目录的修订号。

也可直接传入已验证包的 `release-batch.json`。Linux 分支测试包会沿用基线包中的这份文件。两种输入都要与图形目录里的三项冒烟逐一匹配，缺少批次文件时只提供原模板。

Linux 和 Windows 构建分别用 `--visual-cases` 和 `-VisualCases` 指向同一份输出。仅包含原图形目录的旧包仍可运行原用例，但不会声明发版模板可用。清单核对定义、执行位置、芯片映射、编号和摘要。打包后重新核对目录修订号，不要把旧的图形修订号写进新模板。不要提交私有清单或媒体。

内部构建可用 `--titanx-tools <已核对的工具目录>` 提供 Edge、case-cli 和摘要清单。完整包将它们和工位服务一同安装。加 `--separate-desktop` 时，轻量工位、桌面和 TitanX 各出一个 Debian 包。`decklab-titanx` 只依赖同版内部工位，控制机缺少打包的 ADB 时由该组件引入系统依赖。

内部 Ubuntu 包可用 `--station-defaults <JSON>` 注入与 Windows `-StationDefaults` 相同的默认值。JSON 允许图形助手地址 `DECKLAB_DEVICE_AGENT_URL`、镜像浏览地址 `DECKLAB_IMAGE_INTERNAL_BROWSE`、TitanX 站点 `DECKLAB_TITANX_API_URL` 和消息服务器 `DECKLAB_TITANX_BROKER`。前三项使用 HTTPS，最后一项使用带端口的 `ssl://` 或 `tcp://` 地址。所有地址均不含凭据。已有用户设置及显式环境设置优先。

Ubuntu 和 Windows 的内部正式工位包（含轻量工位）都需要两项 TitanX 地址。先从仓库外的私有 JSON 读取，缺项从构建机同名环境变量补齐，缺失或格式错误时停止构建。社区包不读取这些构建环境变量。本地快速构建（`--local-fast` 或 `-LocalFast`）和仅核心构建可省略两项，测试预填时请显式传入 JSON。个人密钥和节点令牌只在[工位接入](../modules/titanx-workbench.md#接入个人设备)时填写。

[个人设备接入](../modules/titanx-workbench.md#接入个人设备)需要支持 `decklab-personal` 的 Edge。旧组件若不支持该模式，网页将提示更新。组装时只提供组件、摘要与站点默认值。MCP 密钥和节点令牌由用户在工位接入时填写。

## Windows x64

Windows 安装根目录的 `decklab.exe` 是 Go 主程序。用 `Start-decklab.cmd` 启动工位。命令行和离线管理分别使用 `decklabctl.cmd` 与 `decklab-admin.cmd`。浏览器资源、终端和完整包的桌面进程放在 `_internal` 下。

将 Python、Node.js、npm、Go 和 Inno Setup 6 加入构建机的 `PATH`。Inno Setup 不在标准位置时用 `-Compiler` 指定 `ISCC.exe`。以下示例用 `-DesktopRuntime` 指定 Windows FreeRDP SDK，也可改用 `-DesktopWorker` 指定已核对的 Windows Go 桌面组件目录。两项只能选一项。

```powershell
.\tools\build_windows.ps1 -FlashComponents $FlashComponents `
  -TerminalWorker build\terminal-worker-windows -DesktopRuntime $DesktopRuntime
```

在干净的 Windows 验收账户中，可一次构建并验证完整包和轻量工位包。

```powershell
python tools/build_local_release.py --edition community --profile both `
  --terminal-worker build\terminal-worker-windows --release-compression `
  --accept-install --windows-upgrade-from $PreviousSetup -- -FlashComponents $FlashComponents -DesktopRuntime $DesktopRuntime
```

脚本在临时目录组装程序与安装清单，安装器直接保存到 `dist/`。完成安装、逐文件核对和卸载后，回执保存在 `build/windows-install-verification/<版本>/<渠道>/`，随安装器交给发布校验器。只做调试构建时可省略 `--accept-install` 和 `--windows-upgrade-from`。

私有工位安装包可以通过 `-VisualCases <文件路径>` 和 `-VisualFixtures <素材目录>` 附带上述用例目录及媒体样例。新安装可以直接在设备页的「用例库 → 图形用例」读取该目录。

私有 Windows 安装包用 `-StationDefaults <JSON>` 提供图形助手、镜像浏览和 TitanX 地址，与 Ubuntu 工位共用上述字段和检查。

两种 Windows 安装包都按当前用户安装。新装优先选择 C 盘以外可用空间最大的本地 NTFS 固定盘。为兼容升级时的文件校验，跳过 SUBST 映射和已占用的目标目录，并确认当前账户能在新的 `decklab-installed` 目录里创建和删除文件。自动选择非 C 盘时，安装程序创建专用目录，只给所有者、系统和管理员授权。升级保留原目录的权限，手动另选路径时由用户管理目录权限。没有合适的盘时使用 `%LOCALAPPDATA%\Programs\DeckLab`。注册过的安装升级时沿用原目录，旧便携安装也可以在原位置升级。

`-StationDockerInstaller <UNC 批处理路径>` 在安装向导的完成页提供「运行公司容器组件安装程序」。接入能访问该共享的网络后勾选此项并点击完成。使用组织脚本迁移到 Rancher Desktop 时，更新构建所用的私有脚本。未指定组织脚本时，若检测到可用的 WinGet 且 Rancher Desktop 尚未安装，完成页会提供 Rancher Desktop 安装选项。两种选项默认均不勾选。[Windows 容器引擎配置](../operations/install-windows.md#联网安装容器引擎)

Windows 完整安装默认不安装 USB 驱动，自动升级也跳过该项。组织可独立部署驱动。若用户选择安装，先检测兼容驱动，缺少时仅由驱动安装程序申请管理员确认。取消后主程序仍可使用。安装过程验证驱动目录签名或厂商安装程序的签名，DeckLab 脚本不会向系统根证书库导入证书。

组织工位包可用 `-TitanXTools <目录>` 加入 Edge。该目录的 `manifest.json` 按文件名列出已审查文件的 SHA-256。板端用例需要 `edge.exe`。PC Shell 用例还需成对提供同版本兼容的 `case-cli.exe` 与 `shell.tar.bz2`。后者使用经审查的 Git for Windows x64 二进制归档，包含 `usr/bin/sh.exe` 和同目录的 Unix 工具及运行库。打包时运行库随 Edge 安装，Edge 为工位命令单独设置工具路径。

仅做软件 CI 或明确不需要刷机时，Linux 使用 `--core-only`、Windows 使用 `-CoreOnly`，安装元数据明确标为 `core`。这种包不应作为完整单机安装交付。

正式版及软件 CI 都下载经过审核、固定 SHA-256 的 [1.14.0 组件输入](https://github.com/qianqiu-2020/decklab/releases/tag/components-1.14.0)。构建器校验基础归档后，使用当前标签中 `packaging/flash-components` 提供的执行器、K1/K3 加载器、许可文件及远程桌面桥接库。基础归档继续提供驱动和远程桌面依赖库。自定义摘要的完整归档使用其自带材料。ZIP 根目录包含 `manifest.json`、刷机材料和 `desktop-runtime/`；图形 SDK 另有逐文件清单。默认公开 URL 和摘要固定在工作流，不需要设置 secrets。组织可用同名 Actions variables 或 secrets 覆盖 `COMPONENTS_LINUX_AMD64_URL` / `COMPONENTS_LINUX_AMD64_SHA256`、`COMPONENTS_WINDOWS_AMD64_URL` / `COMPONENTS_WINDOWS_AMD64_SHA256`。下载必须 HTTPS，缺失或摘要不符立即停止，不回退精简包，也不从可变的 latest 地址构建。

下载公开输入时，将工作流里的固定 URL 与 SHA-256 分别设为 `DECKLAB_COMPONENTS_URL` 和 `DECKLAB_COMPONENTS_SHA256`，运行 `python3 tools/fetch_install_components.py --platform linux-amd64`。Windows 使用 `--platform windows-amd64`。归档内的 `desktop-runtime/` 是构建桌面程序所需的 SDK。

Windows 可单独更新经过审核的桌面 SDK。公开构建用 `WINDOWS_DESKTOP_SDK_URL`、`WINDOWS_DESKTOP_SDK_SHA256` 和 `WINDOWS_DESKTOP_SDK_MANIFEST_SHA256` 引用同一份带版本的公开 HTTPS 附件。三项一并配置。ZIP 根目录须包含 `runtime-manifest.json`，工作流核对归档、运行时清单和每个文件的摘要，再把同一目录用于完整安装器与工位的桌面组件。随后从安装目录读取两种安装方式实际使用的 SDK 清单摘要，与审核输入核对。USB 驱动和刷机材料继续使用基础组件设置。

## 干净构建与依赖许可

公开构建使用本标签提供的执行器和平台清单。若更换执行器，需查明新二进制的再分发许可，更新同平台清单，并对新包重新执行实板回归。查看当前工件的扩展能力可执行 `decklab-flash --capabilities`。适用范围见[刷机工作区](../modules/flashing.md)。

公开执行器基于可逐字节复现原组件的源码构建。按顺序用 `git apply --unidiff-zero <补丁路径>` 应用 [Fastboot 序列补丁](../../packaging/flash-components/fastboot-sequence.patch)、[K3 选速补丁](../../packaging/flash-components/k3-usb-speed.patch) 和 [K1 查盘和选盘补丁](../../packaging/flash-components/k1-disk-inventory.patch)。接着以相同方式应用[制卡及只读身份集成补丁](../../packaging/flash-components/removable-media/integration.patch)，把该补丁同目录下 `common/` 和 `public/` 的 `.go` 文件复制到执行器的 `internal/flashplan/`。

然后应用 [K3 独立 NOR 补丁](../../packaging/flash-components/k3-nor/integration.patch)，将同目录的两个 Go 文件复制到执行器的 `internal/flashplan/`。在执行器源码根目录运行 `gofmt -w internal/flashplan/{types,ram_storage,nor_read,native_nor,errors,engine,native_test}.go`，再按平台应用其余补丁。回归时覆盖 UFS 启动且有独立 NOR、未检测到 NOR 和分区布局变化的情况。

将本仓库 `native/mcp-gateway/internal/stationimage/` 的 `reader.go`、`ext.go`、`fat.go` 和 `boot_volume.go` 一并复制到执行器的 `internal/stationimage/`（安装包文档中为 `examples/removable-media/stationimage/`），用于只读核对启动目录。两平台都要重建，并检查 `eeprom_identity_read` 和 `removable_media`。用 Go 1.26.12、`CGO_ENABLED=0` 和 `go build -mod=readonly -trimpath -buildvcs=false -tags remote -ldflags="-s -w" ./cmd/decklab-flash` 依次构建 `linux/amd64` 和 `windows/amd64`。配套执行器的 `--capabilities` 应包含 `"k3_usb_speed": true`、`"k1_disk_inventory": true` 和 `"k1_disk_write": true`。不发送选速命令的旧执行器使用统一加载器时，K3 下载速率上限为 480 Mbit/s。

K1 和 K3 临时加载器共用 `flash-loaders/patches/0004-fastboot-limit-gpt-probe.patch`。K3 的 `tools/build_ram_loaders.py` 自动应用该补丁。K1 普通下载版和 NOR 维护版分别按各自目录的 `BUILD-INFO.txt` 构建。

- K1 普通下载版在共用补丁之后应用 `patches/0005-k1-fastboot-eeprom-serial.patch`，将 `uboot_scmversion` 原样写入源码根目录的 `.scmversion`。执行器通过 `k1FlashVersion` 匹配此版本，从板载 EEPROM 复核板号。
- K1 维护版先应用 `k1-nor/0001-fastboot-read-nor-as-fixed-medium.patch`，再依次应用共用补丁和 `k1-nor/0002-fastboot-disk-readback.patch`。两个系列的制卡临时加载器都应编入 `patches/deckmedia.c`，与配套执行器一同使用。更新维护版 FIT 后，同步修改执行器的 `k1NORFIT` 摘要。工位和执行器按 `K1DiskVersion` 和 `k1DiskVersion` 核对选盘加载器版本。

修改版本或摘要后重建两个平台的执行器，用 `python3 -m unittest discover -s tests -p test_install_components.py` 核对配套关系。

干净构建时，使用新的输出目录重建工位程序与桌面组件。Ubuntu 同时准备完整包和轻装包时，给 `tools/build_deb.py` 传 `--both-profiles`。本次调用内共用前端和原生程序，各包单独准备文件、核对程序清单并压缩。只需要完整包时沿用默认命令。

Windows 流水线在 Linux 编译网页，将生成文件和 `frontend/.build-state.json` 交给同一提交的打包任务。打包时用上游任务提供的 `DECKLAB_BUILD_FRONTEND_SHA256` 核对这份记录，再核对源码、依赖锁和网页文件的摘要。任何一项不符都会中止。本地构建时请保留 Node.js 环境，不设置该变量，由构建工具自行准备网页。

Windows 默认检查 MCP、远程桌面与命令行入口。`-LocalFast` 跳过部分回归，搭配 `-ValidateRuntime` 可保留上述入口检查。内部版沿用同一提交的源码回归，仍核对实际打包输入。构建后立即执行 `tools/test_windows_installer.ps1` 时，可在构建命令上加 `-DeferProtocolChecks`，由安装测试对装好的 MCP 和远程桌面组件各检查一次。单独构建请保留默认检查。

goflash 独立于 DeckLab 的 Apache-2.0 许可证。完整包按组件授权公开 goflash 可执行文件、FSBL、RAM U-Boot 和 USB 驱动。K1 RAM U-Boot 对应源码的索取方式见安装包中的 `flash-loaders/k1/SOURCE-OFFER.txt`。

已确认使用 LPDDR5 的 K3 板可用 `tools/build_k3_fsbl.py --lpddr5-only --spl-loglevel 7` 构建详细日志版的 USB 下载 FSBL。沿用 `flash-loaders/k3/SOURCE-OFFER.txt` 中的源码、配置与工具链。将产物放入独立的加载器目录，更新清单中 `families.k3.fsbl` 的 SHA-256 并移除该条目的 `training_slots`，再通过 `DECKLAB_FLASH_LOADERS` 指向该清单。此版本需要现场重新训练内存，仅适用于 LPDDR5 板。一般工位使用同时支持两种内存的随包版本。

需要从主 U-Boot 启动时就抓取 USB 调试日志，可在原构建参数上为 `tools/build_ram_loaders.py` 增加 `--log-default-level 7`，并将输出保存在独立的诊断目录。随包主 U-Boot 已编入 7 级日志，串口默认显示到 6 级。已启动的临时主 U-Boot 也可执行 `log level 7` 打开调试输出。要在启动时输出 8 级日志，使用 `--log-max-level 8 --log-default-level 8`。这些设置只影响主 U-Boot。

## macOS USB 预览包

常规 [macOS 源码构建](../operations/install-macos.md#源码构建和验收)只需公开源码和终端解析器。构建 USB 预览版或完整包时，额外提供独立授权的执行器及其依赖。将审核过的输入放在仓库以外。构建脚本不会连接设备、执行目标程序或下载刷机组件。

```text
components/
  darwin-arm64/
    decklab-flash
    decklab-import  (可选)
    libusb-1.0.dylib
  notices/
  libusb-1.0.30.tar.bz2
```

以 `packaging/flash-components/macos/manifest.json` 中的 SHA-256 为准。在 Apple 芯片 Mac 上用 Xcode 命令行工具构建 libusb，保留上游归档。

```sh
/bin/bash packaging/flash-components/macos/build-libusb.sh /path/to/libusb-1.0.30.tar.bz2 /path/to/new-output
```

脚本核对源码摘要，应用热插拔修补。为兼容 macOS 14 及以上系统，构建固定使用 libusb 的 `pipe` 和 `fcntl` 实现。如果产物仍导入 `pipe2`，脚本会停止。测试会实际创建、通知、清空和关闭事件通道，并在独立事件循环中模拟最后一个连接退出时设备断开。测试不访问 USB 设备。

将新目录下的 `libusb-1.0.dylib` 放入对应架构的输入目录。打包工具核对库和构建文件的摘要，并将源码包、补丁、脚本和测试放入 `flash-third-party/`。`notices/` 沿用 `packaging/flash-components/linux-amd64/manifest.json` 中的通用许可文件，`BUILD-INFO.txt` 和 `libusb-SOURCE.txt` 由打包工具按 macOS 输入重新生成。K1/K3 加载器、源码书面要约和许可证取自仓库的 `common/flash-loaders/`。

拥有对应执行器源码的维护者可从上节已应用四个通用补丁、复制完公共模块的临时源码副本继续构建。仅在此副本中按下列步骤操作。

1. 用 `git apply --unidiff-zero` 应用本仓库的 `packaging/flash-components/macos/attachment.patch`，把连接标识传递到发现、打开及加载器重连流程。
2. 将 `internal/transport/` 下的 `usb_darwin_dlopen.go`、`usb_darwin_dlopen_backend.go`、`usb_darwin_embed.go` 移出临时源码树。把 `packaging/flash-components/macos/usb_decklab_darwin.go` 放入 `internal/transport/`，把 `native/macusb/` 中的 `backend.go` 和 `libusb.go` 放入 `internal/macusb/`。将 `native/mcp-gateway/internal/usbstat/wire.go` 单独复制到执行器的 `internal/usbstat/`，用于向工位上报 USB 传输字节数。
3. 使用 `git apply --unidiff-zero` 应用 `packaging/flash-components/macos/cache.patch`，将同目录的 `gzip_cache.go` 复制到 `internal/flashplan/`。运行 `gofmt -w internal/flashplan/image_preparation.go`。这个版本在复用旧缓存时重新核对 gzip 结尾。
4. 使用 Go 1.26.12，设 `CGO_ENABLED=0`、`GOOS=darwin` 和 `GOARCH=arm64`。从执行器临时源码根目录运行 `python3 /path/to/decklab/tools/prepare_pgzip.py`，在该目录生成独立的模块文件和带严格尾部校验的 pgzip 副本。该步骤不修改 Go 全局缓存。执行 `go build -mod=readonly -trimpath -buildvcs=false -modfile=.decklab-gzip/build.mod -tags remote -ldflags="-s -w" -o decklab-flash ./cmd/decklab-flash`。核对摘要，并放到对应架构的组件目录。

如需在 Apple 芯片上加速本地镜像导入，按照[导入组件构建说明](../../tools/rapidgzip/importer/README.md)另行生成 `darwin-arm64/decklab-import`。两个渠道共用同一个仅支持导入的程序。旧组件目录可以不含此文件，工位仍能导入镜像。提供该文件时，打包程序会核对架构、文件类型和工位内置摘要。

回到 DeckLab 仓库构建并验收。

```sh
go -C native/macusb test -count=1 ./...
python3 -m unittest discover -s tests -p test_macos.py
python3 tools/build_macos.py --platform darwin-arm64 --xterm-go /path/to/xterm-go --flash-components /path/to/components
```

在目标 Mac 上按[预览版检查步骤](../operations/install-macos.md#源码构建和验收)验证解压后的副本。对外分发前需另行确认新执行器的再分发授权、签名与公证要求，以及 K1/K3 实板回归结果。

## macOS 完整包

仅面向 Apple 芯片。完整包使用同一份工位、前端和 MCP 目录，额外安装当前账号的登录项，并携带 ADB、Fastboot、板控驱动、远程桌面、图形用例执行器和 USB 组件。以下命令面向本地构建。没有单独授权的执行器时可以构建串口预览包，使用模拟 USB 验证工位逻辑。

### 准备远程桌面和图形用例

在 Apple 芯片的 Mac 上安装 Xcode 命令行工具，准备 Python 3、Go 1.26.12、CMake、pkg-config、OpenSSL 命令和 Rust 1.94.1。参考 `packaging/third-party/freerdp-sources.json` 准备 `freerdp.tar.gz`、`openssl.tar.gz` 和 `openh264.tar.gz`，将 `SOURCES` 设为这三个原始归档所在的绝对目录。桌面构建先核验归档，再从源构建 FreeRDP 及依赖，并检查生成的库只依赖系统组件。

```sh
OUT="$PWD/build/apple-components"
mkdir -p "$OUT"
python3 tools/build_macos_desktop.py --sources "$SOURCES" --output "$OUT/desktop-worker"
CARGO_BUILD_JOBS=2 python3 tools/build_visual_runner.py --platform darwin-arm64 --output "$OUT/cases"
export DECKLAB_TEST_VISUAL_RUNNER="$OUT/cases/decklab-visual-runner"
codesign --verify --strict "$DECKLAB_TEST_VISUAL_RUNNER"
go -C native/mcp-gateway test -p=1 -tags decklab_registry_slice -modfile=registry-slice.mod \
  -run '^TestVisualNativeRust$' ./internal/stationweb
```

Cargo 使用 `native/visual-runner/Cargo.lock`。已有依赖缓存时可设 `CARGO_NET_OFFLINE=true`。社区版只接收执行器和对应的第三方材料。团队版需另备完整目录，内含审核过的用例清单、素材和 Apple 芯片适用的配套工具。准备完成后可在 Linux 上交叉构建其余部分，复制组件时需保留目录结构和执行权限。

### 生成和验收

准备上一节的 USB 组件及下节的 xterm-go 输入。完整构建会按 `tools/stage_platform_tools.py` 的固定版本和摘要检查 Android SDK Platform Tools。

```sh
python3 tools/build_macos.py --platform darwin-arm64 --complete \
  --xterm-go /path/to/xterm-go --flash-components /path/to/components \
  --desktop-worker "$OUT/desktop-worker" --case-components "$OUT/cases"
python3 -m unittest discover -s tests -p 'test_macos*.py'
```

只有显式传入 `--internal` 时才会接受团队组件。为不同版本指定不同的 `--output` 目录，避免同名文件相互覆盖。中间文件 `decklab-<版本>-macos-arm64-complete.zip` 供 DMG 构建使用，从 `installation.json` 核对组件，解压后用 `./decklab service verify` 核对文件。Mac 上的运行步骤和模拟验收见[安装指南](../operations/install-macos.md)。通过本地构建检查不表示完成了 Apple 公证、线上发布或实板刷写。

完整包默认离线更新。`release-edition.txt` 标明版本类型，`installation.json` 的 `offline_updates` 单独表示更新方式。使用 `--complete --internal` 构建时，可按需添加三组互相独立的参数。

- 资源中心使用 `--fleet-center-url "$CENTER_URL"`。如果需要指定签发机构，同时传入 `--fleet-center-ca "$CENTER_CA"`。新工位使用预设值，已有工位保留原设置。
- 工位地址使用 `--station-defaults /path/to/station-defaults.json`，沿用 Ubuntu 和 Windows 的 JSON 格式。可选填 HTTPS 地址 `DECKLAB_DEVICE_AGENT_URL`、`DECKLAB_IMAGE_INTERNAL_BROWSE` 和 `DECKLAB_TITANX_API_URL`，以及带端口的 `ssl://` 或 `tcp://` 消息服务地址 `DECKLAB_TITANX_BROKER`。请勿携带凭据。Mac 构建只从该文件取值，未提供时不从构建机环境补齐。
- 在线更新使用 `--nexus-update-base "$UPDATE_BASE"` 指向 Ubuntu 和 Windows 使用的同一更新源，可配合 `--nexus-update-ca "$UPDATE_CA"`。参见[内部更新与旧版过渡](../operations/macos-private-update.md)。启用后用隔离工位核对包名、版本、摘要和回退。

地址和证书由打包环境提供。证书文件只放 PEM 证书。社区版和预览包不接受上述预置参数。

### 构建 Mac 图形安装器

DMG 将已验收的同渠道完整包 ZIP 原样封装进 `Install DeckLab.app`，另附独立的菜单栏程序 `DeckLab.app`。只发布 DMG，安装和在线更新共用这份文件。需要前台运行时可从 DMG 取出内嵌程序。

在 Apple 芯片的 Mac 上原生构建，需 macOS 14 及以上、Xcode 命令行工具和 Python 3.9 及以上。构建脚本只使用 Python 标准库。先在与两份 ZIP 相同的源码提交中核对 `tools/build_macos_dmg.py`、`packaging/macos/gui/`、`static/decklab.png` 和 `packaging/flash-components/macos/manifest.json`。用 `xcrun --find swiftc` 和 `xcrun --find SetFile` 检查工具。

GitHub 使用同一提交的 `decklab-macos-arm64` 产物生成社区版发布草稿。工作流按固定摘要从已发布的社区版取得 USB 组件、许可证和桌面运行库。终端、桌面和图形执行器的源码或工具链有变动时单独重建。更新 USB 组件时同步核对 `tools/macos_community.py` 的来源版本与摘要。

内部版只需在 Mac 上准备本次内部版完整包 ZIP 和摘要，用相同提交中的 Swift 源码构建菜单栏程序与安装器。无需下载 GitHub 的 DMG。

```sh
python3 tools/build_macos_dmg.py --edition internal --output "$INTERNAL" \
  --archive "$INTERNAL/decklab-$VERSION-macos-arm64-complete.zip" --sha256 "$INTERNAL_SHA256"
```

若本地已有同一提交且已核验的社区版 DMG，可另加 `--community-dmg "$COMMUNITY/decklab-$VERSION-macos-arm64.dmg" --community-sha256 "$COMMUNITY_DMG_SHA256"` 复用界面。需要在本地同时试制两份包时按下述方式构建。

将两份 ZIP 分别放入 `$PACKAGES/community` 和 `$PACKAGES/internal`，使用原文件名。设置 `VERSION` 为不带 `v` 的版本号，并从此前的 ZIP 验收记录取得两个小写 SHA-256。要单独试制社区版，在 `--output "$COMMUNITY"` 处结束命令，去掉行尾反斜杠。此处的两份试制包共用同一份已签名的菜单栏程序。

```sh
ZIP="decklab-${VERSION:?请指定版本}-macos-arm64-complete.zip"
COMMUNITY="${PACKAGES:?请指定完整包目录}/community"
INTERNAL="$PACKAGES/internal"
python3 tools/build_macos_dmg.py \
  --archive "$COMMUNITY/$ZIP" --sha256 "${COMMUNITY_SHA256:?请提供社区版 ZIP 摘要}" \
  --edition community --output "$COMMUNITY" \
  --archive "$INTERNAL/$ZIP" --sha256 "${INTERNAL_SHA256:?请提供内网版 ZIP 摘要}" \
  --edition internal --output "$INTERNAL"
```

两套目录中各新增 `decklab-<版本>-macos-arm64.dmg`，若已存在则停止。内网版需要含团队组件、在线更新配置和对应的刷机执行器。脚本先查渠道、文件清单、版本与摘要，再把本地化的安装器制成只读压缩 HFS+ 映像。它使用 `codesign --sign -` 临时签名，生成后以只读方式重新挂载，核对嵌入的两个 ZIP 和两个应用的签名。保留每个渠道输出的一行 JSON，记录 DMG 的大小、SHA-256 和输入摘要。临时签名检查不提供 Developer ID 身份验证或 Apple 公证。

### 复核磁盘映像和菜单栏

在同一提交的 Linux 构建机上，准备支持 DMG 和 HFS+ 的 `7zz` 或 `7z`。用上一步相同的目录变量、文件名和 ZIP 摘要执行以下只读检查，无需挂载或运行安装包。

```sh
DMG="decklab-${VERSION}-macos-arm64.dmg"
python3 tools/check_macos_dmg.py --edition community --image "$COMMUNITY/$DMG" \
  --archive "$COMMUNITY/$ZIP" --sha256 "$COMMUNITY_SHA256"
python3 tools/check_macos_dmg.py --edition internal --image "$INTERNAL/$DMG" \
  --archive "$INTERNAL/$ZIP" --sha256 "$INTERNAL_SHA256"
python3 -m unittest discover -s tests -p 'test_macos_dmg.py'
```

分别核对各自的 DMG 摘要，两者的 `menu_sha256` 应相同。Linux 侧检查目录内容、架构、渠道、嵌入的完整包、资源清单和源码摘要。原生签名核验在 Mac 上完成。正式发布还需按[发布流程](../operations/release.md)检查双渠道配对。

在 Apple 芯片的 Mac 桌面分别挂载两个已核对的映像，无需启动安装器。两个卷都叫 DeckLab，请把 `COMMUNITY_MOUNT` 和 `INTERNAL_MOUNT` 分别设成**实际挂载目录**，按渠道核对。然后在源码根目录运行以下命令。

```sh
bash tests/macos/check-gui.sh "$COMMUNITY_MOUNT" "$INTERNAL_MOUNT" "$PWD/build/mac-gui-check"
```

脚本编译实际 Swift 界面，在临时用户目录中读取安装包、模拟安装记录和服务状态，检查同版补装菜单栏、跨渠道拒绝、重复提交、损坏文件、无效地址、启动回执丢失和忙碌时停止。检查中英文输出与渲染图，完成后推出两个卷。该脚本不向当前账号注册登录项，不启停真实工位。

要验证系统登录项，另用空闲的测试账号按[图形安装说明](../operations/install-macos.md#用-dmg-图形化安装)操作。确认关闭安装器并推出 DMG 后菜单仍可启动工位，退出菜单栏后网页仍可访问，停止工位后可再启动。分别核对关闭图标自启和重新登录桌面的结果。用同渠道两版确认升级、回退、卸载和数据保留，记录实际执行范围。

### 在 Mac 上复测完整包

准备同一提交的源码、完整包和独立解压目录。先按[模拟验收](../operations/install-macos.md)核对完整包。然后在仓库根目录开一个干净的终端，按实际路径设置下列变量。使用本机短临时路径，避免 Unix 套接字路径过长。

```sh
export TMPDIR=/tmp
app=/path/to/DeckLab
export DECKLAB_TEST_NATIVE_GATEWAY="$app/decklab"
export DECKLAB_TEST_FLASH_EXECUTOR="$app/flash/decklab-flash"
export DECKLAB_TEST_RAM_MANIFEST="$app/flash-loaders/manifest.json"
export DECKLAB_TEST_RAM_ASSETS="$app"
export DECKLAB_TEST_K3_RAM_ARCHIVE=/path/to/k3.zip
PYTHONPATH=tests python3 -m unittest -v test_native_cli test_native_station_web test_native_archive_search
```

`k3.zip` 是小型合成测试包，不能使用发行镜像。可先在具备 GNU cpio、dtc 和 mke2fs 的 Linux 机器上从仓库根目录生成，复制到 Mac，两边用同一份。如果没有样本，省略 `DECKLAB_TEST_K3_RAM_ARCHIVE` 这一行。本机也无法生成样本时，检查报告会标明跳过的 RAM 启动测试。

```sh
PYTHONPATH=tests python3 -c 'from pathlib import Path; from test_native_station_web import k3_ram_archive; Path("k3.zip").write_bytes(k3_ram_archive())'
```

Go 测试还可以覆盖包内桌面、终端、图形执行器和升级回退。将构建记录中的 **DMG** 摘要赋给 `EXPECTED_SHA256`。内网版的完整包验收需要启用 `decklab_registry_slice`，普通构建使用社区版 DMG。使用内网版检查团队用例时，加上 `export DECKLAB_TEST_MAC_CASES="$app"`。

```sh
export DECKLAB_TEST_MAC_ARCHIVE="/path/to/decklab-${VERSION:?请指定版本}-macos-arm64.dmg"
export DECKLAB_TEST_MAC_SHA256="${EXPECTED_SHA256:?请提供构建记录中的摘要}"
export DECKLAB_TEST_MAC_GATEWAY="$app/decklab"
export DECKLAB_TEST_TERMINAL_WORKER="$app/terminal-worker/decklab-terminal-worker"
export DECKLAB_TEST_DESKTOP_WORKER="$app/desktop-worker/decklab-mcp-worker"
export DECKLAB_TEST_FREERDP="$app/desktop-worker/_internal/desktop-runtime/freerdp/libdecklab-freerdp.dylib"
export DECKLAB_TEST_VISUAL_RUNNER="$app/decklab-visual-runner"
CGO_ENABLED=1 go -C native/desktop-worker test -p=1 -count=1 ./...
CGO_ENABLED=1 go -C native/macusb test -p=1 -count=1 ./...
env -u DECKLAB_TEST_MAC_ARCHIVE -u DECKLAB_TEST_MAC_SHA256 \
  CGO_ENABLED=0 go -C native/mcp-gateway test -p=1 -count=1 ./...
CGO_ENABLED=0 go -C native/mcp-gateway test -p=1 -count=1 -timeout=20m \
  -tags decklab_registry_slice -modfile=registry-slice.mod ./...
```
## 原生 Go 终端解析器

串口、SSH、ADB 和网页会话沿用原来的入口。完整包和工位包都需要对应平台的 Go 终端解析器。两个渠道可复用同一份已核对的目录。

在构建机准备带有固定提交的 xterm-go Git 仓库。正式构建使用 `native/mcp-gateway/go.mod` 指定的 Go 工具链。构建器从固定 Git 对象读取源码并应用仓库内的补丁。[xterm-go 源仓库](https://github.com/gitpod-io/xterm-go)

```sh
git clone https://github.com/gitpod-io/xterm-go.git /tmp/xterm-go
git -C /tmp/xterm-go fetch origin dae5128cb6b377a559b07d4a2d9eb1321f05e390
python3 tools/build_terminal_worker.py --platform linux-amd64 \
  --xterm-go /tmp/xterm-go --output build/terminal-worker-linux
```

Linux 和 macOS 的文件名均为 `decklab-terminal-worker`。Mac 完整包使用 `--xterm-go` 自动构建 `darwin-arm64` 版本。Windows 构建时改用 `--platform windows-amd64 --output build/terminal-worker-windows`，程序名带 `.exe`。`source.json` 记录工具链、源码版本、可执行文件和许可证摘要。将整个输出目录传给 Linux 的 `--terminal-worker` 或 Windows 的 `-TerminalWorker`。升级时由安装包更新解析器。

交付前检查屏幕与原始字节游标、Vim 控制回复、鼠标模式恢复、浏览器重连和终端接管。按[工位性能文档](workstation-performance.md)测量长期并发与端到端延迟。
