# 发布 DeckLab

DeckLab 的交付物是 Ubuntu amd64 Debian 包和 Windows x64 安装器。版本号来自 `decklab_core/version.py`，发布标签使用 `v<版本号>`。

## 选定本次发布提交

1. 更新版本号和 [CHANGELOG](../../CHANGELOG.md)。把用户可见变化写入本次版本，使用实际发布日期。
2. 按[贡献指南](../../CONTRIBUTING.md)运行检查，提交到 `main`。安装仓库的 pre-push 闸门，审核代码、作者信息及附件中允许公开的内容。
3. 推送 `main`，等待该提交的应用回归、Linux 安装和 Windows 安装验收结束。查验流水线提交号等于准备打标签的提交号。双渠道发布使用[一键发布](#一键发布-github-和-nexus)创建标签及正式发布。只准备 GitHub 草稿时，才手动推送标签。

```sh
sh tools/install_hooks.sh
git push github main
python3 tools/check_release_tag.py v1.19.0
git tag -a v1.19.0 -m "DeckLab 1.19.0"
git push github v1.19.0
```

## 主分支与发布渠道

公共核心只维护一条长期分支 `main`。日常开发用短期工作分支；通过公开内容审查和应用验收后合入 `main`，GitHub 的 `main` 通过快进更新。每版在经审核的 `main` 提交上创建一个带注释的 `v<版本号>` 标签，后续修订使用新版本号。

开源渠道从该标签构建并发布到 GitHub Releases。内部渠道的打包项目同样检出该标签对应的公共提交，构建时从私有输入注入组织配置和可选资源，再发布同版成品到 Nexus。内部打包项目保存自己的配置和流水线，并在封存记录中关联公共提交和私有输入摘要。公共核心的改动统一回到 `main`；两个渠道沿用相同的公共版本号和 Git 提交。

中心使用同一公共提交构建 `decklab-center-<版本>-linux-amd64.tar.gz`。运行 `python3 tools/build_go_fleet_center.py <输出路径>` 生成，两个渠道使用相同归档和摘要。配对验收从公共提交重建 Go 中心并对照两边的 SHA-256。

内部打包项目维护更新目录、资源中心、信任的 CA 证书和可选组件清单。发布凭据和签名私钥由受保护的流水线变量或组织密钥服务提供。工位安装包只接收运行时需要的默认地址、公开证书和选定组件。本地构建也通过参数显式传入这些输入。`build/` 可暂存文件和回执，长期配置由私有打包项目按版本管理。

## 一键发布 GitHub 和 Nexus

在发布机登录 GitHub CLI，并通过私有流水线变量或密钥服务设置 `NEXUS_BASIC_AUTH`。该变量是 Nexus 发布账号的 HTTP Basic 凭据，勿写入命令历史或提交。准备两个渠道的同版成品及安装回执，目录结构见[成品核对](#两个渠道同时更新时核对实际成品)。`--internal-config` 使用内部包的安装文件目录，脚本从中读取 Nexus 地址和信任证书。

```sh
python3 tools/publish_release.py "$VERSION" --commit "$CORE_COMMIT" \
  --community "$COMMUNITY_DIST" --internal "$INTERNAL_DIST" \
  --internal-config /usr/lib/decklab --receipt build/published-release.json --publish
```

脚本先核对成品与公共提交，再推送带注释的版本标签。它上传 Nexus 版本附件并核对服务器记录的 SHA-256，随后发布 GitHub 草稿，最后将 Nexus 的网页更新入口指向新版本。回执保存两条渠道读回的版本、提交和附件摘要。省略 `--publish` 可先在本地核对候选包。需要从 GitHub 读回包内容时加 `--verify-github-downloads`。

从 1.19.186 起，两个渠道都要检查全新安装和从 1.19.185 升级的结果。首次迁移需记录原 Windows 安装器的版本和 SHA-256。分别核对安装前后的 HTTPS 访问、已有配置和原生进程。Linux 检查 DEB 的依赖、安装脚本和解包文件，Windows 在安装验证时扫描安装目录，并将结果与安装包摘要一起写入回执。可用 `python3 tools/check_native_install.py <DEB 文件或安装目录>` 单独复查。找到 Python 运行依赖或缺少有效回执时，发布命令会停止。静态扫描有覆盖边界，仍需在没有 Python 环境的系统中验证安装、启动、使用、升级和卸载。

遇到网络中断，可以用相同目录及提交重跑。已经核对的附件会复用。若同名版本记录或附件的内容不同，脚本会停止并报告差异。两条渠道各自确认发布，GitHub 已公开而 Nexus 尚未生效时，可以用同一命令继续完成发布。

## 发布 Kubernetes 中心

在有 Docker、kubectl 和 crane 的 Linux 发布机上配置一次 `~/.config/decklab/center-release.json`。流水线也可通过 `--config` 传入同样的私有配置。用现有 Docker 登录和 Kubernetes 身份访问镜像仓库与集群。备份镜像需要 Python 3 和 SQLite，并使用组织审核过的镜像摘要。

```json
{
  "context": "example-work-cluster",
  "namespace": "decklab-fleet",
  "image_repository": "registry.example.test/platform/decklab-center",
  "origin": "https://fleet.example.test",
  "backup_image": "registry.example.test/platform/python-sqlite@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
}
```

使用中心的实际外部地址和镜像仓库。部署名称和容器名默认是 `decklab-center` 和 `center`，可在配置文件中通过 `deployment` 和 `container` 修改。发布机需要信任中心证书。也可用 `ca_file` 指定相对于配置文件的信任链路径。

```sh
python3 tools/release_center.py deploy --ref HEAD
python3 tools/release_center.py status
python3 tools/release_center.py rollback
```

`deploy` 从所选 Git 提交构建镜像，复用 Go 依赖和编译缓存，按提交号推送并核对镜像摘要。它通过临时只读容器备份 SQLite，更新 Deployment 中的镜像，等待 Kubernetes 就绪并从实际 HTTPS 入口核对版本。已上线的同一提交直接返回当前状态。中断后用同一提交重跑会继续之前的切换。HTTPS 验收失败时恢复前一个镜像。手动回滚同样沿用当前数据库，数据库结构变更前应在备份副本上验证旧服务能够读取。

配置旁边的 `center-release.state/` 保存最近一次发布的回执和备份。普通发布自动检查 Kubernetes 和中心 HTTPS。需要验证板卡行为时，另按变更选择相应的实板场景。

## 构建与草稿

推送主分支后，Linux 和 Windows 并行构建，并上传通过验收的包。Linux 在 Ubuntu 22.04 和 24.04 分别验证全新安装。Windows 使用安装器执行安装和卸载，逐文件核对安装结果、USB 驱动材料和第三方声明。两条渠道以 1.19.148 为升级验收起点，后续按同渠道上一受支持版本验证更新。

公开版标签流水线从主分支成功的运行中取同一提交的 Linux 和 Windows 完整安装包，再加入独立资源中心及插件市场使用的板控驱动。核对 Go 终端解析器、安装回执和统一的 `SHA256SUMS.txt` 后创建 Release 草稿。轻量工位和独立桌面包用于开发验证。需要发布独立网页更新时，另选同一提交的前版兼容附件。若该提交的工件已过期，在 GitHub Actions 重新运行对应主分支工作流。草稿生成后，下载附件并使用本标签的校验工具核对版本和内容。

Linux 构建工作流也生成 amd64 的 Linux 和 Windows 独立板控驱动包。从审查通过的同一公共提交运行 `python3 tools/build_modbus_driver.py --output dist` 可重建 Modbus 附件。使用 `--driver esphome-board-driver` 可构建 ESPHome 板控附件。两个渠道共用已验收的压缩包，把它们与各自的发布摘要一并交付。公开草稿校验检查驱动附件的摘要、可执行文件架构、示例清单和许可证文件。

```sh
python3 tools/verify_release.py /path/to/draft-assets --version 1.19.0 --require-go-terminal --require-center --require-modbus-driver --require-esphome-board-driver
```

从已审核的工位安装目录生成独立 Web ZIP 和兼容元数据。构建工具默认打入 Go Web 服务，需要 1.19.186 或更新的工位，且安装记录要声明 `web_runtime=go-v1`。1.19.185 及更早的工位应先升级完整安装包。仅更新兼容的浏览器文件时使用 `--static-only`，并在目标版本上验证。校验器核对源码、发行渠道、工位版本、采集器与执行服务指纹。同版附件用于离线启用和恢复。网页「仅更新网页」要求组件版本高于当前网页版本，并绑定目标工位的采集器与 Agent。交付跨版组件时，从 1.19.148 开始选取同渠道受支持的工位版本，按[独立网页更新流程](install-linux.md#独立更新网页资源与服务)验收安装和回滚。

验证跨版附件时，从原发行渠道取得旧工位包，核对该包已发布的 SHA-256，再以解包得到的安装目录运行以下命令。校验结果列出绑定的工位、ZIP 和 JSON 的摘要。Windows 使用 `--web-component windows` 和原安装目录，内部渠道额外传入 `--edition internal`。Linux 手动构建还用旧工位更新器将 ZIP 暂存到临时目录，核对旧版允许的网页资源。跨版候选需要用实际候选索引和旧工位更新器单独验收，每个平台的发布索引只能指向一对 Web 附件。

```sh
python3 tools/verify_release.py "/path/to/decklab-web-assets_${VERSION}_amd64.zip" \
  --version "$VERSION" --web-component linux --base-installation /path/to/unpacked/usr/lib/decklab \
  --public-source-commit "$CORE_COMMIT"
```

验证前版工位的 Web 组件时，手动运行 Linux 或 Windows 包工作流，填写旧版安装器的版本、档位和 SHA-256。工作流用原安装目录及原验证器检查组件，保存 ZIP、兼容 JSON 和前版回执。社区版要交付这两组附件时，在打标签前同时设置仓库变量 `DECKLAB_UBUNTU_WEB_RUN_ID` 和 `DECKLAB_WINDOWS_WEB_RUN_ID`，值取本次标签提交上成功的两次手动运行编号。标签流水线核对前版安装器仍是渠道当前正式版，并将 ZIP 和兼容 JSON 纳入草稿及摘要清单。两变量均为空时按常规生成完整安装包的草稿。

内部候选使用前一正式版的安装目录和安装器，继续使用上述核验命令，并追加 `--base-installer`、`--base-profile` 和 `--base-installer-sha256` 以输出同样的回执。做双渠道配对检查时，若选用了跨版附件，分别追加 `--community-web-predecessor` 或 `--internal-web-predecessor` 指向相应回执，每个平台传一次。配对报告记录实际交付的两份附件摘要和各自的前版工位身份。

把跨版附件生效前的渠道核对回执归档。双渠道都交付跨版组件时，使用配对核验所用的四份回执，在候选设为正式更新前运行以下只读检查。它对照 GitHub 和 Nexus 各自的当前版本及版本记录。两渠道可以从不同版本起步。只核对社区版时，传社区版回执即可。核对成功后，仍要在原工位用网页更新、回滚并确认任务和日志连续。

```sh
python3 tools/check_web_predecessors.py --version "$VERSION" --public-source-commit "$CORE_COMMIT" \
  --web-predecessor "$COMMUNITY_UBUNTU_RECEIPT" --web-predecessor "$COMMUNITY_WINDOWS_RECEIPT" \
  --internal-config /usr/lib/decklab --internal-web-predecessor "$INTERNAL_UBUNTU_RECEIPT" \
  --internal-web-predecessor "$INTERNAL_WINDOWS_RECEIPT" > web-preflight.json
```

验证含 Web 服务代码的组件时，在切换和回滚后各查询一次 `tools/list`，并核对一项网页与 MCP 共用操作的授权和回执。

维护历史版 Ubuntu 22.04 amd64 离线安装介质时，在对应渠道的版本目录一并交付离线清单、APT 依赖归档和安装脚本。GitHub 发布将摘要写入 `SHA256SUMS.txt`，Nexus 发布将摘要写入渠道的组件记录。清单引用该渠道已经验收的同版工位包、桌面包、Hermes 镜像和可选的内部 TitanX 包。每个渠道分别校验实际附件，在断网环境验收安装、Docker Engine 和 Hermes 导入。从正式渠道回读离线附件及清单引用的文件，逐项核对名称、大小和 SHA-256。当前工位使用对应渠道的完整包和更新入口。[离线构建与校验](../development/complete-build.md#ubuntu-2204-离线安装介质)

Windows Web 组件使用 `python3 tools/build_web_assets.py --platform windows --installation <旧版安装目录> --version <组件版本>`。安装目录来自已审核的原渠道分离工位包。默认包含 Go Web 服务。仅交付兼容的浏览器资源时加 `--static-only`。ZIP 和同名 JSON 对应 `windows-web-assets` 和 `windows-web-assets-metadata`。发布后回读两份文件的摘要，按 [Windows 独立更新流程](install-windows.md#独立更新网页)验收切换及回滚。

历史版 Windows 完整离线介质依赖已审核的同渠道完整包、Hermes 镜像和本地厂商安装文件。按[离线构建流程](../development/complete-build.md#windows-x64-离线安装介质)记录清单和 SHA-256，在断网 Windows 核对操作系统、WSL 及清单指定的 Linux 容器引擎，验证当前工位账户导入 Hermes 和两种 Agent worker。组织分发的第三方文件按其授权来源交付，发布标签流水线只处理正常 DeckLab 附件。

先按[刷机实板回归](release-acceptance.md#刷机实板回归)核对候选与上一已验收版本的差异。刷机、内存启动及其依赖有改动时，用候选包验证三条主要路径或完整九项，并补测受影响的介质和镜像格式。归档记录并按所选范围运行 `tools/check_flash_release.py`。相关功能与交付组件保持一致时，沿用上一轮实板回执，可以抽测。安装和下载验收通过后，发布负责人在 GitHub 将草稿发布并设为 Latest。检查两平台的版本化完整安装包。发布说明顶部提供安装链接。检查旧版包时使用该标签内的校验工具。

## 本地打包与计时

在同一提交上同时启动两平台构建，记录从首个构建启动到最后一个必需产物准备好的时间。增量计时允许复用已验证的构建依赖和相同输入对应的冻结运行时，实际执行新版本打包。干净构建使用空输出目录并重新冻结运行时。若同时测试需要从空构建环境安装工具链，也记录这段准备时间。

Linux 传 `--local-fast` 使用快速 Debian 压缩。Windows 的 `Build-decklab.cmd` 默认选择快速打包。Python 应用代码、网页资源和文档从本次工作树加入。依赖、导入集合和桌面运行库未变化时，可直接复用 `build/` 中验证过的 Windows 运行时。正式发布另外执行安装和运行检查。两个平台的出包命令、环境要求和输入验证见 [完整包构建](../development/complete-build.md)。单平台构建时间包含同平台的全部交付产物。

在 Ubuntu 和 Windows 构建机上检出同一个提交，使用 `tools/build_local_release.py`
调度对应平台的现有打包器。默认快速打包并生成完整安装包。
需要同时生成轻量工位和独立桌面组件时指定 `--profile both`。每条命令可单独运行，两个平台可以并行。
沿用已准备的桌面运行库、板卡组件和 Go 终端解析器，脚本将构建日志写到标准错误，
将提交、版本、耗时和实际文件摘要写到标准输出。成品直接写入各构建机的 `dist/`。

```sh
python3 tools/build_local_release.py --edition community --profile both \
  --terminal-worker build/terminal-worker-linux -- \
  --runtime build/linux-mcp/amd64/runtime > build/community-linux-receipt.json
```

```powershell
py -3.12 tools/build_local_release.py --edition community --profile complete --terminal-worker build/terminal-worker-windows -- -DesktopRuntime build/desktop-runtime/windows-amd64 > build/community-windows-receipt.json
```

内部渠道用 `--edition internal`，并在 `--` 后传入所需的私有配置参数。
两个渠道使用各自的构建检出目录，避免同名安装器相互覆盖。
内部包需要使用经审核的刷机执行器。Ubuntu 在解包后检查，Windows 在构建和实装后检查。
检查在构建主机运行 `--capabilities`，覆盖自定义 Fastboot、板载身份读取、K3 下载速率、K1 与 K3 内存启动和 URL 极速刷机。
已评审的旧执行器若未声明极速刷机协议，按包内记录的执行器摘要识别。双渠道核对会检查 Windows 实装回执。
本地打包回执用于核对输入和成品。正式发布还需要安装升级验收、渠道配对和下载回读。

### 在构建命令中完成安装验收

两个平台都可以在上述命令中增加 `--accept-install`。Windows 在干净的测试账户中执行安装、运行中升级和卸载检查。Ubuntu 的完整包使用独立的 systemd 虚拟机。为它传入 `--linux-vm-image <Ubuntu 云镜像>` 和 `--linux-vm-sha256 <镜像摘要>`。需要用获准的上一版实际升级时，加 `--linux-upgrade-from <同渠道完整 Debian 包>`。Ubuntu 的工位与桌面分包使用容器验收。

Windows 和 Ubuntu 的完整包验收都会先启动独立的 HTTPS 代理，再验证两个入口在同一端口上均能通过证书校验。验收前后核对两个入口返回的版本与 Web 进程。Windows 还核对已保存的 HTTPS 配置与签发证书是否保留。要从获准的同渠道 Windows 完整包升级，传入 `--windows-upgrade-from <上一版安装器>`。测试使用隔离环境中的证书。现场的公司域名和 Tailscale 域名另按[工位 HTTPS 验收](station-https.md#与-tailscale-serve-共用端口)核对。

脚本仅在验收成功且安装器摘要吻合时写入 `build/` 的验收回执。虚拟机磁盘、测试容器和 Windows 测试安装由验收工具在退出时清理。Windows 本次创建的临时解包目录也会清理。平台工具链及经校验的运行时依赖仍可供下次构建复用。

### 保留本地产物和复现材料

- 正式包以两条渠道的版本、文件名和 SHA-256 为准。各留当前正式版本的两个平台完整安装包。渠道注入配置导致同名包摘要不同时，两个包分别保留，并记录所属渠道。
- 回退包按工位分别记录，保留该工位最后一次验证可运行的前一版、对应安装回执和摘要。仍在测试的候选包附原提交和构建回执。
- 待复现材料保留原始日志、命令、镜像和固件摘要以及仍需再次运行的唯一文件。记录它们关联的任务或缺陷和存放位置。有完整且可回读的确定来源时，可用摘要和来源代替重复的二进制副本。
- `dist/` 顶层存放版本化成品。验收日志和构建输入放 `build/` 或单独的证据目录。已有历史目录逐个核对活动进程、挂载、硬链接和恢复来源后再处理。

## 依赖和许可

应用遵循项目许可证。刷机执行器、板卡加载材料、MCP SDK、远程桌面库和 Windows 驱动分别有独立的来源和许可。默认发布流水线下载固定 SHA-256 的公开输入，用当前提交的材料覆盖允许更新的组件。缺失材料时构建会失败。[第三方声明](../../THIRD_PARTY.md) · [完整包构建](../development/complete-build.md)


### 两个渠道同时更新时核对实际成品

在两渠道各自的目录放入同版本的 Linux 完整包、Windows 完整安装器、资源中心，以及 Windows 完整安装的 `windows-install-verification.json`。用与该版本匹配的发布工具执行下列命令。`--public-source` 指向已完成公开审查的 Git 检出，`--public-commit` 固定本次共同开发所用的提交。通过 `--internal-build-record` 可多次传入私有构建系统已有的输入清单，例如可选组件的版本、摘要和组织配置的封存记录。报告仅记录清单的文件名、大小和 SHA-256。将报告保存在内部的构建记录中。

另将同次构建生成的 Linux 和 Windows 独立驱动复制到两个目录。`--require-modbus-driver` 和 `--require-esphome-board-driver` 分别核对两种驱动的包结构，并检查两渠道的文件逐字节一致。内部发布清单的 `components` 使用 `linux-modbus-driver`、`windows-modbus-driver`、`linux-esphome-board-driver` 和 `windows-esphome-board-driver`，值取核验报告中对应的名称、大小和 SHA-256。GitHub 正式附件使用相同文件名。

```sh
python3 tools/check_release_editions.py --version "$VERSION" \
  --public-source "$PUBLIC_SOURCE" --public-commit "$CORE_COMMIT" \
  --community "$COMMUNITY_DIST" --internal "$INTERNAL_DIST" \
  --internal-build-record "$INTERNAL_INPUTS" \
  --require-modbus-driver --require-esphome-board-driver --require-go-terminal \
  > paired-release.json
```

该命令从公共提交直接读取源码，逐文件对照两渠道完整包、工位包内的 Linux 应用和浏览器文件。Windows 安装回执保存安装器摘要和逐文件摘要。Python 摘要来自安装后的源档案及其逐模块 PYZ 核验，浏览器摘要来自安装目录的实测文件。核对报告列出公共提交期望的逐文件摘要和两个平台各完整包、工位包的实际摘要。Linux 的逐文件证据来自解包校验后的 Debian 载荷。桌面组件和中心包沿用各自的发行验收。原生组件、驱动、组织配置及更新地址沿用所属渠道的构建输入与发行验收。代码有差异或关键回执缺失时，命令以非零状态退出并报告差异。本地记录说明候选包与公共提交的对应关系；各渠道发布后的版本和附件仍须从 GitHub Release 和 Nexus 版本清单分别回读。

核对两渠道的 Windows 本地完整离线介质时，在同一命令追加 `--require-windows-offline` 以及 `--windows-offline-rancher-sha256`、`--windows-offline-wsl-sha256`、`--windows-offline-hermes-sha256`。Docker Desktop 介质用 `--windows-offline-docker-sha256` 填写容器引擎摘要。三个摘要取自已审核的共用厂商和镜像输入。介质默认与各渠道成品同目录，也可用 `--community-windows-offline` 和 `--internal-windows-offline` 指定独立目录。工具核对两份介质的清单和安装脚本，并将每份完整安装器及其安装回执与对应渠道的候选成品逐字节配对。报告的 `windows_offline` 记录本地介质，正式发布附件继续由 `assets` 记录。断网 Windows 的实装和厂商签名验收仍沿用[离线安装流程](install-windows.md#windows-x64-完整离线安装)。

默认逐字节核对。如果待核验的社区 Windows 安装器及回执来自已确认会将检出文本转为 CRLF 的 GitHub Actions 构建，可显式传入 `--community-windows-checkout-crlf`。工具从固定公共提交的 Git blob 计算确切的 CRLF 字节摘要，仅用于社区 Windows 回执中的应用 Python、项目网页文本及三项明确列出的旧 xterm 网页资产。报告保留原始摘要、换行转换后的摘要、完整的安装回执摘要及实际安装器摘要。其他上游资源和二进制仍逐字节核对。若同次构建还转换了原生终端的 xterm-go 许可证，可在原参数中再加 `--xterm-go-source <固定版本的上游 Git 仓库>`。工具读取已审核的固定上游 Git 对象，核对原始摘要，再计算该许可证的 CRLF 摘要。终端程序、Go 版本和其余许可证保持原样核对。

在内部工位执行以下只读命令，核对两边的默认更新版本、指定版本的发布记录以及附件名称、大小和 SHA-256。内部更新目录和 CA 取自已安装发行版。提供 `--candidates` 时，工具要求两渠道的安装器和可识别组件都与配对报告一致。候选记录缺少已发布组件时，回执会列出这些组件。工具还确认 GitHub 的正式版本标签是指向报告中公共提交的带注释标签。回执保留配对报告的 SHA-256、声明的提交和 GitHub 标签实际指向的提交。`--verify-downloads` 从 GitHub 流式读回安装包和已声明的组件，计算实际大小与 SHA-256。Nexus 附件使用版本清单记录的名称、大小和 SHA-256。只查询元数据时可以省略该参数。

```sh
python3 tools/check_published_editions.py --version "$VERSION" \
  --internal-config /usr/lib/decklab --candidates paired-release.json --verify-downloads
```

`both_current` 表示两个渠道都将指定版本作为当前正式更新，并通过本次启用的核对。历史版本若含固定下载别名，校验器也会核对别名与对应版本化安装包的一致性。`partially_published` 表示只有一边发出该版本。`published_not_current` 表示两边均有版本记录，但默认更新仍有差异。`artifact_mismatch` 给出标签提交或附件与候选记录不一致的明细。`download_verification_failed` 表示已有附件的下载失败或内容不匹配。`check_failed` 保留各端点的请求错误及 HTTP 状态。仅 `both_current` 返回退出码 0。

启用 `--verify-downloads` 时，工具还会下载 GitHub 的 `SHA256SUMS.txt`，核对文件自身的大小和摘要，并把安装包和组件的条目与发布元数据逐项对照。传入 `--candidates` 的正式验收必须包含该摘要文件。缺项、重复条目或摘要不同均记入 `published_checksum`，并使下载验收失败。内部渠道以 Nexus 版本记录中的 SHA-256 为准。

发布 Ubuntu 离线介质时，手动运行「Ubuntu offline release kit」，填写同一提交的 Linux 回归运行编号，以及已审核的 Ubuntu APT 归档地址和 SHA-256。工作流使用该回归的完整 deb，把离线清单、安装脚本和依赖归档存入 `decklab-ubuntu-offline-jammy-amd64`。在断网的 Jammy amd64 环境验收后，用仓库变量 `DECKLAB_UBUNTU_OFFLINE_RUN_ID` 选择该次运行。标签工作流会核对提交号，以及离线清单与同版完整 deb 的绑定，把三份附件纳入草稿和发布摘要。变量留空时沿用常规发布流程。

内部版用同一公共提交的构建工具和同渠道完整 deb 生成介质。两个渠道的 APT 依赖一致时复用已核对的归档。双渠道核验仍需分别匹配各自完整 deb 的版本与摘要。[离线介质构建](../development/complete-build.md#ubuntu-2204-离线安装介质)

### Desktop components on an installed station

A station keeps its release channel and installed profile when it checks for an
update. Linux updates an installed desktop add-on and its station package in
one dpkg operation. Versioned release metadata records each component's name,
size and SHA-256. Internal installations use the installed Nexus directory.
Community installations use the corresponding GitHub release tag.

Opening Remote Desktop on a station without the component provides the matching
package. A local owner can start installation from the workstation browser.
Windows uses the ZIP on writable installations and the complete installer when
elevation or a full package is required. Offline Linux installations can use
`sudo apt install ./decklab-desktop_<version>_amd64.deb`. On a Windows station,
run the installed `decklab.exe update --desktop-archive <archive> --sha256 <published-digest>`.
The installer verifies both the archive and its per-file manifest before adding
the runtime. A complete installation already contains the desktop runtime.
