# 完整包构建

完整安装包含 DeckLab、刷机执行器、K1/K3 临时加载器、远程桌面运行库、MCP 服务及第三方声明。Windows 安装器另含 USB 驱动和 Python 运行时。正式的 Ubuntu 和 Windows 包自带 Go 终端解析器。Ubuntu 需要 22.04 或更高版本的系统依赖。

内部工位包可通过 Linux 构建参数 `--fleet-center-url https://fleet.example.test:8900`，或 Windows 参数 `-FleetCenterURL https://fleet.example.test:8900` 预填资源中心。使用组织 CA 时，同时指定 `--fleet-center-ca <PEM 文件>` 或 `-FleetCenterCA <PEM 文件>`。两个平台均只允许内部发行渠道携带这份配置。没有已确定的中心地址时省略这些参数。社区包和内部包的管理员都可在部署时设置自己的中心。详见[工位注册](../modules/fleet.md#预填工位的中心地址)。

## 准备两平台的依赖

使用工作流固定的公开组件归档及 SHA-256。脚本校对归档内容和目标 CPU 架构，再套用当前提交中审查过的刷机材料。
构建机需要与 `native/mcp-gateway/go.mod` 兼容的 Go 工具链。构建器从当前源码生成对应平台的 HTTP MCP 网关，并收集实际链接模块与 Go 的许可文件。
Linux 使用 Ubuntu 22.04 容器冻结 RDP/VNC 桌面运行库。构建时校验程序内嵌模块、四份板端脚本、VNC 帧和 RDP 协商。Windows 在 x64 Windows 上使用 Python 3.12 和 Inno Setup 6。

把组件放在 `build/install-components/<平台>/`，本地 Debian 包和 Windows 安装器都输出到 `dist/`。运行目录与构建目录独立。

完整包和轻装工位包都内置带 Go 工位注册库的网关。构建清单记录 `registry-slice.mod` 和 `registry-slice.sum` 的摘要，验收核对可执行文件内的注册库标签、链接的模块和随包许可证。为 Windows 安装器交叉编译此网关时，使用 `python3 tools/build_native_gateway.py --station-registry --platform windows-amd64 --output build/registry-test/decklab-mcp-gateway.exe`，再用 `-NativeGateway` 指向同一程序。需要离线构建时，先在 `native/mcp-gateway` 下运行 `go mod download -modfile=registry-slice.mod` 准备 Go 模块缓存，再使用同一份清单打包。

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

### 独立 Hermes 离线镜像

先在构建机准备当前版本的 Hermes 镜像。下列命令从选定 Docker 引擎导出与随包 worker 匹配的 Linux amd64 镜像。第一条命令输出镜像标签、编号、大小和 SHA-256。第二条命令无需 Docker，用同版本工作树核对成品和发布摘要。

```sh
python3 tools/build_hermes_component.py dist/decklab-1.19.117-hermes-linux-amd64.tar.gz
python3 tools/verify_release.py dist/decklab-1.19.117-hermes-linux-amd64.tar.gz \
  --version 1.19.117 --hermes-image --sha256 <发布摘要>
```

Windows 和 Ubuntu 工位可以共用这份可选归档。发布包含此组件时，记录归档及其摘要，并在断网工位验证本地导入和 worker 启动。[工位导入步骤](../modules/agent-access.md#从离线镜像启用设备助手)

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

在构建机校对组件并[编译 Go 终端解析器](#原生-go-终端解析器)后，使用以下命令生成桌面运行库与 Debian 包。

```sh
python3 tools/build_linux_mcp.py --arch amd64 \
  --desktop-runtime build/install-components/linux-amd64/desktop-runtime
python3 tools/build_deb.py --runtime build/linux-mcp/amd64/runtime \
  --terminal-worker build/terminal-worker-linux --output dist
```

私有工位包可通过 `--visual-cases <目录文件>` 和 `--visual-fixtures <素材目录>` 附带图形用例和媒体样例。素材目录使用发版自测脚本 `gui --prepare-fixtures` 生成的四个 `release-*` 文件。用例目录的 `media_test_user` 指明板上的专用账号。

内部构建可用 `--titanx-tools <已核对的工具目录>` 提供 Edge、case-cli 和摘要清单。完整包将它们和工位服务一同安装。加 `--separate-desktop` 时，轻量工位、桌面和 TitanX 各出一个 Debian 包。`decklab-titanx` 只依赖同版内部工位，控制机缺少打包的 ADB 时由该组件引入系统依赖。

独立交付 HTML、样式和浏览器脚本时，用已核对摘要的目标工位包作为兼容基线。将它解包到构建临时目录，将其中的 `usr/lib/decklab` 传给构建器。

```sh
python3 tools/build_web_assets.py --installation /path/to/unpacked/usr/lib/decklab --version 1.19.117
```

构建器在 `dist/` 生成带版本的 ZIP 并输出 SHA-256。需要同时更新 HTTP 服务代码时，指定 `--include-runtime`，并选择已经安装 `decklab-web` 启动入口的工位包作为兼容基线。组件须保持与目标工位的资源路径、采集器 API 和 Agent 通信协议兼容。交付前验证安装和回滚期间的采集连接、在途任务及日志，并记录 ZIP 摘要。[Linux 独立更新网页资源与服务](../operations/install-linux.md#独立更新网页资源与服务)

若工位管理员已批准使用系统 Docker 服务，构建合并部署的私有工位包时可加 `--device-agent-docker-group`，为 Web 服务装入 `SupplementaryGroups=docker`。准备和升级这类包都使用该选项。使用 rootless Docker 的工位沿用管理员设置的 `DOCKER_HOST`。

## Windows x64

本地快速出包复用依赖环境和冻结运行时。每次重新加入 DeckLab 的 Python 模块、网页和文档，并检查清单及打包后主程序的启动。给构建脚本加 `-ValidateRuntime` 可同时检查 MCP、远程桌面与命令行入口。

Windows 工位使用 Pillow 生成 PNG 桌面截图。构建冻结运行时时排除 AVIF 插件，打包前检查冻结目录。

```powershell
.\Build-decklab.cmd
# 正式出包使用已准备清单和原生终端解析器
.\tools\build_windows.ps1 -FlashComponents C:\inputs\manifest.json -TerminalWorker build\terminal-worker-windows
```

私有工位安装包可以通过 `-VisualCases <文件路径>` 和 `-VisualFixtures <素材目录>` 附带上述用例目录及媒体样例。新安装可以直接在设备页的「用例库 → 图形用例」读取该目录。

私有 Windows 安装包可用 `-StationDefaults <JSON>` 填入 `DECKLAB_DEVICE_AGENT_URL` 和 `DECKLAB_IMAGE_INTERNAL_BROWSE` 的 HTTPS 默认地址。已有用户设置优先。带此配置的安装器会优先推荐空闲空间最多的非系统、非 C 盘固定磁盘，升级沿用原安装目录。

`-StationDockerInstaller <UNC 批处理路径>` 在安装向导的完成页提供「运行公司 Docker Desktop 安装程序」。接入能访问该共享的网络后勾选此项并点击完成。已有可用的 Docker Desktop 时直接点击完成即可。未指定组织脚本时，若检测到可用的 WinGet 且 Docker Desktop 尚未安装，完成页会提供 WinGet 安装选项。两种选项默认均不勾选。设备助手使用 Linux 容器，Docker Desktop 的 WSL 2 环境和组织许可按其官方要求处理。

Windows 完整安装提供勾选安装 USB 驱动和稍后安装入口。优先复用已安装的相同驱动；否则请求管理员确认，由已受信任的目录签名或官方签名的安装器安装。DeckLab 脚本不自行向系统根证书库导入证书。

组织工位包可用 `-TitanXTools <目录>` 加入 Edge。该目录的 `manifest.json` 按文件名列出已审查文件的 SHA-256。板端用例需要 `edge.exe`。PC Shell 用例还需成对提供同版本兼容的 `case-cli.exe` 与 `shell.tar.bz2`。后者使用经审查的 Git for Windows x64 二进制归档，包含 `usr/bin/sh.exe` 和同目录的 Unix 工具及运行库。打包时运行库随 Edge 安装，Edge 为工位命令单独设置工具路径。

仅做软件 CI 或明确不需要刷机时，Linux 使用 `--core-only`、Windows 使用 `-CoreOnly`，安装元数据明确标为 `core`。这种包不应作为完整单机安装交付。

正式版及软件 CI 都下载经过审核、固定 SHA-256 的 [1.14.0 组件输入](https://github.com/qianqiu-2020/decklab/releases/tag/components-1.14.0)。构建器校验基础归档后，使用当前标签中 `packaging/flash-components` 提供的执行器、K1/K3 加载器、许可文件及远程桌面桥接库。基础归档继续提供驱动和远程桌面依赖库。自定义摘要的完整归档使用其自带材料。ZIP 根目录包含 `manifest.json`、刷机材料和 `desktop-runtime/`；图形 SDK 另有逐文件清单。默认公开 URL 和摘要固定在工作流，不需要设置 secrets。组织可用同名 Actions variables 或 secrets 覆盖 `COMPONENTS_LINUX_AMD64_URL` / `COMPONENTS_LINUX_AMD64_SHA256`、`COMPONENTS_WINDOWS_AMD64_URL` / `COMPONENTS_WINDOWS_AMD64_SHA256`。下载必须 HTTPS，缺失或摘要不符立即停止，不回退精简包，也不从可变的 latest 地址构建。

在 Linux 构建机下载公开输入时，将工作流里的固定 URL 与 SHA-256 分别设为 `DECKLAB_COMPONENTS_URL` 和 `DECKLAB_COMPONENTS_SHA256`，运行 `python3 tools/fetch_install_components.py --platform linux-amd64`。然后执行 `python3 tools/build_linux_mcp.py --arch amd64 --desktop-runtime build/install-components/linux-amd64/desktop-runtime --output build/linux-mcp/amd64/runtime`，再按上文组装。Windows 同理使用 `--platform windows-amd64`，构建时传 `-DesktopRuntime .\build\install-components\windows-amd64\desktop-runtime`。

Windows 可单独更新经过审核的桌面 SDK。公开构建用 `WINDOWS_DESKTOP_SDK_URL`、`WINDOWS_DESKTOP_SDK_SHA256` 和 `WINDOWS_DESKTOP_SDK_MANIFEST_SHA256` 引用同一份带版本的公开 HTTPS 附件。三项一并配置。ZIP 根目录须包含 `runtime-manifest.json`，工作流核对归档、运行时清单和每个文件的摘要，再把同一目录用于完整安装器与工位的桌面组件。随后从安装目录读取两种安装方式实际使用的 SDK 清单摘要，与审核输入核对。USB 驱动和刷机材料继续使用基础组件设置。

## 干净构建与依赖许可

公开构建使用本标签提供的执行器和平台清单。若更换执行器，需查明新二进制的再分发许可，更新同平台清单，并对新包重新执行实板回归。查看当前工件的扩展能力可执行 `decklab-flash --capabilities`。适用范围见[刷机工作区](../modules/flashing.md)。

使用空的构建输出目录重新生成冻结运行时，再打包。Windows 可通过不带 `-LocalFast` 的脚本调用重新准备 Python 环境并运行完整验证。Linux 复用 Docker 的工具链层，桌面运行库每次重新生成。首次联网取依赖的耗时取决于各依赖源。

goflash 独立于 DeckLab 的 Apache-2.0 许可证。完整包按组件授权公开 goflash 可执行文件、FSBL、RAM U-Boot 和 USB 驱动。K1 RAM U-Boot 对应源码的索取方式见安装包中的 `flash-loaders/k1/SOURCE-OFFER.txt`。

## 原生 Go 终端解析器

Go 和 Node.js 解析器通过相同的本机终端协议与采集器通信。串口、SSH、ADB 和网页会话沿用原来的入口。正式构建在两平台为各自的完整包和工位包使用同一份 Go 解析器和源文件清单。内外两渠道应复用同一份已核对的对应平台目录。

在构建机准备带有固定提交的 xterm-go Git 仓库。正式构建使用 `native/mcp-gateway/go.mod` 指定的 Go 工具链。构建器从固定 Git 对象读取源码并应用仓库内的补丁。[xterm-go 源仓库](https://github.com/gitpod-io/xterm-go)

```sh
git clone https://github.com/gitpod-io/xterm-go.git /tmp/xterm-go
git -C /tmp/xterm-go fetch origin dae5128cb6b377a559b07d4a2d9eb1321f05e390
python3 tools/build_terminal_worker.py --platform linux-amd64 \
  --xterm-go /tmp/xterm-go --output build/terminal-worker-linux
```

将输出目录复制到目标控制机。Linux 的文件名是 `decklab-terminal-worker`，Windows 使用 `--platform windows-amd64`，文件名带 `.exe`。目录里的 `source.json` 记录工具链、源码版本、可执行文件和许可证摘要。

构建 Ubuntu 包时，将整个构建目录传给 `tools/build_deb.py --terminal-worker build/terminal-worker-linux`。安装后自动使用该解析器，包的依赖清单省去 Node.js。切换解析器会更新采集器构建指纹，按正常工位升级加载。

构建 Windows 安装包时使用 `--platform windows-amd64 --output build/terminal-worker-windows`，再将对应目录传给 `tools/build_windows.ps1 -TerminalWorker <目录>`。安装器包含 Go 可执行文件和许可证，并在升级时根据原安装清单更新终端运行时。开发和旧版兼容验证需要 Node.js 包时，可以省略相应的构建参数。

也可在启动采集进程前，通过 `DECKLAB_TERMINAL_GO_WORKER` 指定已核对的绝对路径。Linux 安装版在 `/etc/decklab/decklab.env` 配置，Windows 由启动器继承该变量。清空变量并重启采集进程后，恢复该安装包携带的解析器。

开发自测覆盖屏幕和原始字节游标、串口固件网格、Vim 控制回复、带像素坐标的鼠标模式接续及内部探测。带颜色的曲线下划线和 OSC 8 超链接在两种解析器的整屏快照中都会丢失扩展属性。采用新默认前还需验证真实浏览器输入事件、安装后的重连与终端接管，并按[工位性能文档](workstation-performance.md)测量长期并发与端到端延迟。
