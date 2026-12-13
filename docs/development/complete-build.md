# 完整包构建

本页适用于从 1.19.185 迁移到原生工位的构建。重建旧包请使用对应标签的源码、依赖锁和构建说明。

构建机使用 Python 运行打包和验收工具，使用 Node.js 22 与 npm 按 `frontend/package-lock.json` 生成浏览器资源。安装后的采集、Web、MCP、终端和远程桌面使用 Go 程序，无需 Python、Node.js 或另装 MCP SDK。Web 仍提供 `decklabctl.py`，供另有 Python 的远端客户端选用。

每个平台优先使用完整包，包含刷机执行器、K1/K3 临时加载器、桌面组件和第三方声明。Windows 另含 USB 驱动。Ubuntu 需要 22.04 或更高版本的系统依赖。轻装工位和独立桌面包可用于调试，外置板控驱动按需安装。

内部工位包可通过 Linux 构建参数 `--fleet-center-url https://fleet.example.test:8900`，或 Windows 参数 `-FleetCenterURL https://fleet.example.test:8900` 预填资源中心。使用组织 CA 时，同时指定 `--fleet-center-ca <PEM 文件>` 或 `-FleetCenterCA <PEM 文件>`。两个平台均只允许内部发行渠道携带这份配置。没有已确定的中心地址时省略这些参数。社区包和内部包的管理员都可在部署时设置自己的中心。详见[工位注册](../modules/fleet.md#预填工位的中心地址)。

## 准备两平台的依赖

使用工作流固定的公开组件归档及 SHA-256。脚本校对归档内容和目标 CPU 架构，再套用当前提交中审查过的刷机材料。
构建器从 `native/mcp-gateway` 生成工位主程序，并收集实际链接的模块与 Go 许可文件。
Go 模块要求 Go 1.26.12。Windows 上，Go 1.25.0 至 1.26.8 编出的程序（包括这些版本的 `go.exe` 本身）会改动从父进程继承来的标准输出管道。之后父进程往同一根管道写一大块数据时，可能永远阻塞。经 SSH 运行的 PowerShell 构建就会因此停住，详见 [golang/go#80979](https://github.com/golang/go/issues/80979)。所以 Windows 构建机不要使用更早的工具链。
Linux 桌面组件在 Ubuntu 22.04 amd64（glibc 2.35）上构建。Windows 使用 x64 Windows、Python 3.12 和 Inno Setup 6。两平台从 FreeRDP SDK 构建 Go 桌面进程时，需为 cgo 准备目标平台的 C 编译器。

完整版打包入口使用 Rust 1.94.1 编译 PraisonAI 图形用例执行器。编译主机需运行 `rustup toolchain install 1.94.1 --profile minimal`。Ubuntu 构建机使用 `libssl-dev`，Windows 构建机使用 Visual Studio 的 C++ 构建工具。Cargo 按 `native/visual-runner/Cargo.lock` 取依赖，构建产物和依赖许可证随安装包交付。Ubuntu 的 `--visual-runner` 和 Windows 的 `-VisualRunner` 可复用已审核的同平台目录。打包器会重新核对二进制、当前源码、依赖锁文件和许可证的摘要。

单独开发图形用例时，可运行 `python3 tools/build_visual_runner.py --platform linux-amd64 --output build/visual-runner-local`。将 `DECKLAB_TEST_VISUAL_RUNNER` 指向输出中的可执行文件，再运行 `PYTHONPATH=tests python3 -m unittest test_device_agent.LightweightAgentTests test_visual_suites`，即可用模拟桌面和模型验证执行及回放。

把组件放在 `build/install-components/<平台>/`，本地 Debian 包和 Windows 安装器都输出到 `dist/`。运行目录与构建目录独立。

完整包和轻装工位包都内置 Go 工位注册库。构建清单记录 `registry-slice.mod` 和 `registry-slice.sum` 的摘要。需要离线构建时，先在 `native/mcp-gateway` 下运行 `go mod download -modfile=registry-slice.mod` 准备模块缓存。Windows 可通过 `-NativeGateway` 复用 `python tools/build_native_gateway.py --station-registry --platform windows-amd64 --output build/registry-test/decklab.exe` 构建的程序，保留相邻的 `third-party/mcp-gateway` 清单和许可证。

## 从打包运行到升级验收

两个平台在对应的构建机上执行 `tools/build_local_release.py`。使用干净的同一源码提交和同渠道旧包。先准备本平台的构建输入，再把构建参数放在 `--` 之后。正式压缩使用 `--release-compression`。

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

完整包和分组件安装适用于不同的部署方式，分别选择其中一种。安装前核对软件包名、版本及架构。

Ubuntu amd64 成品在 Ubuntu 22.04 构建机安装 `gcc-11`、`musl-tools` 和 `libdeflate-dev`。构建器按 `packaging/visual-static-linux-amd64.json` 核对静态库、头文件、版权文件和来源版本，把密集 PNG 的解压器静态链接到工位已有的 Go 可执行文件。ARM64、RISC-V、Windows 以及单独构建的网关使用 Go 标准 PNG 解码器。

Linux 正式包的构建机需安装 `dpkg`、GNU `binutils`（提供 `ar`）和支持 `--long=26` 的 `zstd`。构建器先用 `dpkg-deb` 生成保留所有者、权限、硬链接及维护脚本的归档，再将数据成员压成 `data.tar.zst`。两个压缩线程使用 19 级压缩和最大 64 MiB 的匹配窗口，使大包中相距较远的重复数据也能复用。构建磁盘须容纳未压缩的临时包及其展开的数据归档。安装端由支持 zstd 的 `dpkg` 直接解包。开发时用 `--local-fast` 可改用 `dpkg-deb` 自带的 3 级压缩。

要复现归档字节，请固定构建工具与组件输入。在 CI 中可用 `export SOURCE_DATE_EPOCH=$(git log -1 --format=%ct)` 将归档内文件时间限制到源码提交时间。更早的文件保留原时间。省略此变量时构建器默认取 Unix 时间 0。正式包的外层 `ar` 成员时间统一为 0。各包先在输出目录下的临时目录构建，压缩成功才替换同名产物。

#### 独立验证 Go 桌面组件

在 Ubuntu 22.04 amd64 上准备经过审查的 FreeRDP SDK。`FREERDP_SDK` 指向包含包装库和 SDK 清单的目录。输出路径必须尚不存在。

```sh
go -C native/desktop-worker test -race ./...
python3 tools/build_desktop_worker.py --platform linux-amd64 \
  --sdk "$FREERDP_SDK" --output build/desktop-go
```

Linux 的 `--runtime` 需要上述输出目录，其中 `runtime-manifest.json` 采用版本 3，记录目标平台、程序、源码、许可和 SDK 摘要。1.19.185 的冻结运行库不适用。交叉构建 Windows 组件时使用对应的 Windows SDK 与 `--platform windows-amd64 --cc x86_64-w64-mingw32-gcc`。

Go 桌面进程通过 FreeRDP 处理 RDP，包括旧配置里的 `rdp+ntlm-password`。交付前需在目标平台验证登录方式、证书、输入和断线恢复。

### 独立 Hermes 离线镜像

维护历史离线包时，先在对应历史版本的工作树准备 Hermes 镜像。下列命令从选定 Docker 引擎导出与随包 worker 匹配的 Linux amd64 镜像。第一条命令输出镜像标签、编号、大小和 SHA-256。第二条命令无需 Docker，用同版本工作树核对成品和发布摘要。

```sh
python3 tools/build_hermes_component.py dist/decklab-1.19.117-hermes-linux-amd64.tar.gz
python3 tools/verify_release.py dist/decklab-1.19.117-hermes-linux-amd64.tar.gz \
  --version 1.19.117 --hermes-image --sha256 <发布摘要>
```

Windows 和 Ubuntu 工位可以共用这份可选归档。发布包含此组件时，记录归档及其摘要，并在断网工位验证本地导入和 worker 启动。[工位导入步骤](../modules/agent-access.md#从离线镜像启用设备助手)

### Windows x64 离线安装介质

对当前完整安装器，离线介质使用同渠道正式安装文件和 SHA-256。验收在断网的 Windows x64 上用干净账户运行安装器，确认网页可打开、MCP 可初始化，且安装目录中的图形用例执行器能启动。[Windows 离线安装](../operations/install-windows.md#windows-x64-完整离线安装)

#### 重建历史 Hermes 介质

为仍使用 Hermes 的历史版本重建离线介质时，使用对应版本的工作树。在一个本地目录中准备同版、同渠道的完整 Windows 安装器和 `windows-install-verification.json`，以及已审核的独立 Hermes 镜像。联网准备机从原厂或获准的组织渠道取得 Rancher Desktop x64 MSI 和 WSL x64 MSI，分别保存为 `rancher-desktop-x64.msi`、`wsl-x64.msi`。对照原厂发布摘要，并在可信的 Windows 上验证签名和时间戳。需要准备 Docker Desktop 介质时，使用 `docker-desktop-x64.exe` 并将下例的 `--rancher-sha256` 换成 `--docker-sha256`。

```sh
python3 tools/windows_offline.py "$OFFLINE_DIRECTORY" --version "$VERSION" --edition "$EDITION" \
  --rancher-sha256 "$RANCHER_SHA256" --wsl-sha256 "$WSL_SHA256" --hermes-sha256 "$HERMES_SHA256"
python3 tools/verify_release.py "$OFFLINE_DIRECTORY" --version "$VERSION" --edition "$EDITION" \
  --windows-offline --rancher-sha256 "$RANCHER_SHA256" --wsl-sha256 "$WSL_SHA256" --sha256 "$HERMES_SHA256"
```

生成的 `decklab-<版本>-windows-amd64-offline.json` 和同名 `.ps1` 绑定完整包、已安装文件回执、Hermes 镜像和两个厂商安装文件。构建时从完整包回执核对冻结的 Hermes 导入器、构建脚本和 worker，并将 `decklab.exe` 摘要写入清单及启动器。导入 Hermes 前，启动器再次核对实际运行的 `decklab.exe`。执行厂商安装文件前，脚本复核已审核的摘要、Windows 信任的 Authenticode 签名及发布者身份。完整介质的第三方附件可在本地准备，与公开附件分开交付。[断网工位安装步骤](../operations/install-windows.md#windows-x64-完整离线安装)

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

#### 重建历史分包介质

历史分包还需要在 `indices/` 保存 Docker 软件源的签名索引和 `docker-keyring.gpg`，在依赖材料中包含 Docker Engine。将同渠道、同版本的工位包、桌面包和独立 Hermes 镜像放在 `dist/` 根目录。内部渠道可加 `--with-titanx`，使用目录内同版本的 TitanX 包，并在封存依赖时包含该包的依赖。用与发行版本对应的源码运行构建和校验命令。其中 `APT_STAGING` 指向上述封存的 APT 材料，`EDITION` 取 `community` 或 `internal`，`HERMES_SHA256` 取已审核的 Hermes 归档摘要。

```sh
python3 tools/ubuntu_offline.py dist --version "$VERSION" \
  --edition "$EDITION" --apt-staging "$APT_STAGING" --hermes-sha256 "$HERMES_SHA256"
python3 tools/verify_release.py dist --version "$VERSION" \
  --edition "$EDITION" --ubuntu-offline
```

构建产生同版本的 `decklab-<版本>-ubuntu-jammy-amd64-offline.json`、`decklab-<版本>-ubuntu-jammy-amd64-apt.tar.gz` 和 `decklab-<版本>-ubuntu-jammy-amd64-install.sh`。清单引用同目录的应用包与 Hermes 镜像。两个渠道需要完全相同的上游依赖时，将已核对的同版 APT 归档放入另一个渠道的工作目录，再省略 `--apt-staging`。Hermes 归档可与 Windows 离线介质共用。发布前在断网的 Jammy amd64 环境从这组实际附件安装，并核对工位、桌面和 Docker Engine 版本。随验收留存逐包版本、摘要和安装日志。[离线安装流程](../operations/install-linux.md#ubuntu-2204-离线安装)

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

新刷机执行器通过 `--capabilities` 上报 `stream_flash_v2`、`eeprom_identity` 和 `k3_usb_speed`。登录用例在目录中以 `login_action` 指定动作，可选 `reject-password`、`sign-in`、`lock-unlock`、`logout-login`。两种发行版使用同一套运行代码。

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

内部构建可用 `--titanx-tools <已核对的工具目录>` 提供 Edge、case-cli 和摘要清单。完整包将它们和工位服务一同安装。加 `--separate-desktop` 时，轻量工位、桌面和 TitanX 各出一个 Debian 包。`decklab-titanx` 只依赖同版内部工位，控制机缺少打包的 ADB 时由该组件引入系统依赖。

内部 Ubuntu 包可用 `--station-defaults <JSON>` 注入与 Windows `-StationDefaults` 相同的默认值。JSON 只接受 `DECKLAB_DEVICE_AGENT_URL` 和 `DECKLAB_IMAGE_INTERNAL_BROWSE` 两个无凭据 HTTPS 地址。图形助手和镜像商店均可使用随包默认值，已有用户设置及显式环境设置优先。

### 独立构建 Web 组件

用目标工位包作为兼容基线。Linux 的 `INSTALLATION` 指向解包后的 `usr/lib/decklab`。Windows 改用 `--platform windows`，指向含 `installation.json` 的安装根目录。组件版本不得低于工位版本。

```sh
python3 tools/build_web_assets.py --platform linux \
  --installation "$INSTALLATION" --version "$WEB_VERSION"
```

默认产物包括浏览器资源、Go Web 服务及许可文件。构建器在 `dist/` 写入 ZIP 和配套 JSON，并输出 SHA-256。仅更新兼容的 HTML、样式和脚本时加 `--static-only`。包含服务的组件要求基线版本高于 1.19.185，且安装清单声明 `web_runtime` 为 `go-v1`。旧工位需先升级主包，才能切换到 Go Web 服务。

交付前验证组件安装与回滚期间的采集连接、在途任务、日志和图形用例回放。[Linux 独立更新网页资源与服务](../operations/install-linux.md#独立更新网页资源与服务)

## Windows x64

Windows 安装根目录的 `decklab.exe` 是 Go 主程序。单机用 `Start-decklab.cmd` 启动，分离部署用 `Start-decklab-Web.cmd` 或 `Start-decklab-Backend.cmd`。命令行和离线管理分别使用 `decklabctl.cmd` 与 `decklab-admin.cmd`。浏览器资源、终端和完整包的桌面进程放在 `_internal` 下。

将 Python、Node.js、npm、Go 和 Inno Setup 6 加入构建机的 `PATH`。Inno Setup 不在标准位置时用 `-Compiler` 指定 `ISCC.exe`。以下示例用 `-DesktopRuntime` 指定 Windows FreeRDP SDK，也可改用 `-DesktopWorker` 指定已核对的 Windows Go 桌面组件目录。两项只能选一项。

```powershell
.\tools\build_windows.ps1 -FlashComponents $FlashComponents `
  -TerminalWorker build\terminal-worker-windows -DesktopRuntime $DesktopRuntime
```

在干净的 Windows 验收账户中，可一次构建并验证完整包和轻量工位包。

```powershell
python tools/build_local_release.py --edition community --profile both `
  --terminal-worker build\terminal-worker-windows --release-compression `
  --verify-windows-installer -- -FlashComponents $FlashComponents -DesktopRuntime $DesktopRuntime
```

脚本在临时目录组装程序与安装清单，安装器直接保存到 `dist/`。完成安装、逐文件核对和卸载后，回执保存在 `build/windows-install-verification/<版本>/<渠道>/`，随安装器交给发布校验器。调试包可省略 `--verify-windows-installer`。

私有工位安装包可以通过 `-VisualCases <文件路径>` 和 `-VisualFixtures <素材目录>` 附带上述用例目录及媒体样例。新安装可以直接在设备页的「用例库 → 图形用例」读取该目录。

私有 Windows 安装包可用 `-StationDefaults <JSON>` 填入 `DECKLAB_DEVICE_AGENT_URL` 和 `DECKLAB_IMAGE_INTERNAL_BROWSE` 的 HTTPS 默认地址。已有用户设置优先。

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

公开执行器的自定义 Fastboot 代码见 [Fastboot 补丁](../../packaging/flash-components/fastboot-sequence.patch)。在与原组件二进制可重复构建的同版执行器源码上运行 `git apply --unidiff-zero <补丁路径>`。用 Go 1.25.0、`CGO_ENABLED=0` 和 `go build -mod=readonly -trimpath -buildvcs=false -tags remote -ldflags="-s -w" ./cmd/decklab-flash` 依次构建 `linux/amd64` 和 `windows/amd64`。

干净构建时，使用新的输出目录重建工位程序与桌面组件。Windows 默认检查 MCP、远程桌面与命令行入口。`-LocalFast` 跳过部分回归，搭配 `-ValidateRuntime` 可保留上述入口检查。

goflash 独立于 DeckLab 的 Apache-2.0 许可证。完整包按组件授权公开 goflash 可执行文件、FSBL、RAM U-Boot 和 USB 驱动。K1 RAM U-Boot 对应源码的索取方式见安装包中的 `flash-loaders/k1/SOURCE-OFFER.txt`。

已确认使用 LPDDR5 的 K3 板可用 `tools/build_k3_fsbl.py --lpddr5-only --spl-loglevel 7` 构建详细日志版的 USB 下载 FSBL。沿用 `flash-loaders/k3/SOURCE-OFFER.txt` 中的源码、配置与工具链。将产物放入独立的加载器目录，更新清单中 `families.k3.fsbl` 的 SHA-256 并移除该条目的 `training_slots`，再通过 `DECKLAB_FLASH_LOADERS` 指向该清单。此版本需要现场重新训练内存，仅适用于 LPDDR5 板。一般工位使用同时支持两种内存的随包版本。

需要从主 U-Boot 启动时就抓取 USB 调试日志，可在原构建参数上为 `tools/build_ram_loaders.py` 增加 `--log-default-level 7`，并将输出保存在独立的诊断目录。随包主 U-Boot 已编入 7 级日志，串口默认显示到 6 级。已启动的临时主 U-Boot 也可执行 `log level 7` 打开调试输出。要在启动时输出 8 级日志，使用 `--log-max-level 8 --log-default-level 8`。这些设置只影响主 U-Boot。

## 原生 Go 终端解析器

串口、SSH、ADB 和网页会话沿用原来的入口。两平台的完整包和工位包都需要对应平台的 Go 终端解析器。两个渠道可复用同一份已核对的目录。

在构建机准备带有固定提交的 xterm-go Git 仓库。正式构建使用 `native/mcp-gateway/go.mod` 指定的 Go 工具链。构建器从固定 Git 对象读取源码并应用仓库内的补丁。[xterm-go 源仓库](https://github.com/gitpod-io/xterm-go)

```sh
git clone https://github.com/gitpod-io/xterm-go.git /tmp/xterm-go
git -C /tmp/xterm-go fetch origin dae5128cb6b377a559b07d4a2d9eb1321f05e390
python3 tools/build_terminal_worker.py --platform linux-amd64 \
  --xterm-go /tmp/xterm-go --output build/terminal-worker-linux
```

Linux 的文件名为 `decklab-terminal-worker`。Windows 构建时改用 `--platform windows-amd64 --output build/terminal-worker-windows`，程序名带 `.exe`。`source.json` 记录工具链、源码版本、可执行文件和许可证摘要。将整个输出目录传给 Linux 的 `--terminal-worker` 或 Windows 的 `-TerminalWorker`。升级时由安装包更新解析器。

交付前检查屏幕与原始字节游标、Vim 控制回复、鼠标模式恢复、浏览器重连和终端接管。按[工位性能文档](workstation-performance.md)测量长期并发与端到端延迟。
