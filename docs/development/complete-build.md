# 完整包构建

完整安装包含 DeckLab、刷机执行器、K1/K3 临时加载器、远程桌面运行库、MCP 服务及第三方声明。Windows 安装器另含 USB 驱动。Linux 需要 Ubuntu 22.04 或更高版本的系统依赖，Windows 自带 Python 与 Node.js 运行时。

## 准备两平台的依赖

使用工作流固定的公开组件归档及 SHA-256。脚本校对归档内容和目标 CPU 架构，再套用当前提交中审查过的刷机材料。
构建机需要与 `native/mcp-gateway/go.mod` 兼容的 Go 工具链。构建器从当前源码生成对应平台的 HTTP MCP 网关，并收集实际链接模块与 Go 的许可文件。
Linux 在 Ubuntu 22.04 的容器构建桌面 worker 的冻结运行库。Windows 在 x64 Windows 上使用 Python 3.12 和 Inno Setup 6。

把组件放在 `build/install-components/<平台>/`，本地 Debian 包和 Windows 安装器都输出到 `dist/`。运行目录与构建目录独立。

### Linux 工位包与独立桌面组件

常规 `tools/build_deb.py` 输出一份 `decklab` 完整包，适合现有安装通过原渠道升级。加
`--separate-desktop` 可从同一批输入生成两个不同名的包，供新工位选择安装。

- `decklab-station` 包含网页、原生 HTTP MCP 网关、终端、ADB、刷机执行器和 K1/K3 加载器。
- `decklab-desktop` 提供 RDP/VNC worker 及其运行库，依赖同版本、同发行渠道的工位包。可先安装工位包，稍后再执行 `sudo apt install ./decklab-desktop_<版本>_<架构>.deb`。
- 验收分包时，执行 `python3 tools/verify_release.py <工位.deb> --linux-package --desktop-component <桌面.deb> --version <版本> --edition <community或internal>`。再执行 `python3 tools/test_deb_container.py --package <工位.deb> --desktop-component <桌面.deb>`，它会在容器里断网验证 MCP、刷机资源、桌面组件安装和 VNC 截图。

完整包和分组件安装适用于不同的部署方式，分别选择其中一种。安装前核对软件包名、版本及架构。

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

## Linux amd64

在构建机准备并校对组件后，使用以下命令生成 MCP 运行时与 Debian 包。

```sh
python3 tools/build_linux_mcp.py --arch amd64 \
  --desktop-runtime build/install-components/linux-amd64/desktop-runtime
python3 tools/build_deb.py --local-fast --runtime build/linux-mcp/amd64/runtime --output dist
```

私有工位包可通过 `--visual-cases <目录文件>` 和 `--visual-fixtures <素材目录>` 附带图形用例和媒体样例。素材目录使用发版自测脚本 `gui --prepare-fixtures` 生成的四个 `release-*` 文件。用例目录的 `media_test_user` 指明板上的专用账号。

若工位管理员已批准使用系统 Docker 服务，构建合并部署的私有工位包时可加 `--device-agent-docker-group`，为 Web 服务装入 `SupplementaryGroups=docker`。准备和升级这类包都使用该选项。使用 rootless Docker 的工位沿用管理员设置的 `DOCKER_HOST`。

## Windows x64

本地快速出包复用依赖环境和冻结运行时。每次重新加入 DeckLab 的 Python 模块、网页和文档，并检查清单及打包后主程序的启动。给构建脚本加 `-ValidateRuntime` 可同时检查 MCP、远程桌面与命令行入口。

```powershell
.\Build-decklab.cmd
# 或显式指定已准备清单：
.\tools\build_windows.ps1 -FlashComponents C:\inputs\manifest.json
```

私有工位安装包可以通过 `-VisualCases <文件路径>` 和 `-VisualFixtures <素材目录>` 附带上述用例目录及媒体样例。新安装可以直接在设备页的「用例库 → 图形用例」读取该目录。

私有 Windows 安装包可用 `-StationDefaults <JSON>` 填入 `DECKLAB_DEVICE_AGENT_URL` 和 `DECKLAB_IMAGE_INTERNAL_BROWSE` 的 HTTPS 默认地址。已有用户设置优先。带此配置的安装器会优先推荐空闲空间最多的非系统、非 C 盘固定磁盘，升级沿用原安装目录。

`-StationDockerInstaller <UNC 批处理路径>` 在安装向导的完成页提供「运行公司 Docker Desktop 安装程序」。接入能访问该共享的网络后勾选此项并点击完成。已有可用的 Docker Desktop 时直接点击完成即可。未指定组织脚本时，若检测到可用的 WinGet 且 Docker Desktop 尚未安装，完成页会提供 WinGet 安装选项。两种选项默认均不勾选。设备助手使用 Linux 容器，Docker Desktop 的 WSL 2 环境和组织许可按其官方要求处理。

Windows 完整安装提供勾选安装 USB 驱动和稍后安装入口。优先复用已安装的相同驱动；否则请求管理员确认，由已受信任的目录签名或官方签名的安装器安装。DeckLab 脚本不自行向系统根证书库导入证书。

组织工位包可用 `-TitanXTools <目录>` 加入 Edge。该目录的 `manifest.json` 按文件名列出已审查文件的 SHA-256。板端用例需要 `edge.exe`。PC Shell 用例还需成对提供同版本兼容的 `case-cli.exe` 与 `shell.tar.bz2`。后者使用经审查的 Git for Windows x64 二进制归档，包含 `usr/bin/sh.exe` 和同目录的 Unix 工具及运行库。打包时运行库随 Edge 安装，Edge 为工位命令单独设置工具路径。

仅做软件 CI 或明确不需要刷机时，Linux 使用 `--core-only`、Windows 使用 `-CoreOnly`，安装元数据明确标为 `core`。这种包不应作为完整单机安装交付。

正式版及软件 CI 都下载经过审核、固定 SHA-256 的 [1.14.0 组件输入](https://github.com/qianqiu-2020/decklab/releases/tag/components-1.14.0)。构建器校验基础归档后，使用当前标签中 `packaging/flash-components` 提供的执行器、K1/K3 加载器、许可文件及远程桌面桥接库。基础归档继续提供驱动和远程桌面依赖库。自定义摘要的完整归档使用其自带材料。ZIP 根目录包含 `manifest.json`、刷机材料和 `desktop-runtime/`；图形 SDK 另有逐文件清单。默认公开 URL 和摘要固定在工作流，不需要设置 secrets。组织可用同名 Actions variables 或 secrets 覆盖 `COMPONENTS_LINUX_AMD64_URL` / `COMPONENTS_LINUX_AMD64_SHA256`、`COMPONENTS_WINDOWS_AMD64_URL` / `COMPONENTS_WINDOWS_AMD64_SHA256`。下载必须 HTTPS，缺失或摘要不符立即停止，不回退精简包，也不从可变的 latest 地址构建。

在 Linux 构建机下载公开输入时，将工作流里的固定 URL 与 SHA-256 分别设为 `DECKLAB_COMPONENTS_URL` 和 `DECKLAB_COMPONENTS_SHA256`，运行 `python3 tools/fetch_install_components.py --platform linux-amd64`。然后执行 `python3 tools/build_linux_mcp.py --arch amd64 --desktop-runtime build/install-components/linux-amd64/desktop-runtime --output build/linux-mcp/amd64/runtime`，再按上文组装。Windows 同理使用 `--platform windows-amd64`，构建时传 `-DesktopRuntime .\build\install-components\windows-amd64\desktop-runtime`。

## 干净构建与依赖许可

在当前常规刷机执行器源码上依次应用 `packaging/flash-components/executor/stream-builtin-layout.patch` 与 `packaging/flash-components/executor/k3-usb-speed.patch`，得到支持 ZIP Range 和 K3 下载模式速度设置的执行器。历史 tar.gz 包的内置分区表可从已审核的本地 K3 镜像生成，每个镜像需提供发布记录中的 SHA-256。ZIP 分区表在运行时从镜像内读取。

```sh
python3 tools/build_flash_stream_layout.py /path/to/Debian-K3.tar.gz \
  --family debian --sha256 "$approved_image_sha256" --output /path/to/debian-layouts.json
```

目录也支持 `--family bianbu` 和 `--family buildroot`。将该目录中的 JSON 数组放入执行器源码的 `internal/flashplan/stream_builtin_layouts.json`，多个镜像时合并数组。重建执行器并更新对应平台组件清单中的 SHA-256。内置目录和组件只在批准的构建中组装。

使用空的构建输出目录重新生成冻结运行时，再打包。Windows 可通过不带 `-LocalFast` 的脚本调用重新准备 Python 环境并运行完整验证。Linux 复用 Docker 的工具链层，MCP 运行时每次重新生成。首次联网取依赖的耗时取决于各依赖源。

goflash 独立于 DeckLab 的 Apache-2.0 许可证。完整包按组件授权公开 goflash 可执行文件、FSBL、RAM U-Boot 和 USB 驱动。K1 RAM U-Boot 对应源码的索取方式见安装包中的 `flash-loaders/k1/SOURCE-OFFER.txt`。

在上述两个执行器补丁之后应用 `packaging/flash-components/executor/eeprom-identity.patch`，构建包含 `eeprom_identity` 能力的 Linux、Windows 刷机组件。执行器的 EEPROM 用例覆盖修改后的物理回读、其他字段保留、陈旧摘要、异常回执及非法输入。
