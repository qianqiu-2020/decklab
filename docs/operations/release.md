# 发布 DeckLab

工位交付 Ubuntu amd64 完整 deb 和 Windows x64 安装器。发布 Apple 芯片 Mac 完整包时可同时提供图形安装用的 DMG 和更新用的 ZIP。网页、MCP、采集和 Agent 在同一台工位上随包更新。资源中心单独构建和部署。

## 选定本次发布提交

1. 更新 `tools/release_inputs/version.py` 和 [CHANGELOG](../../CHANGELOG.md)。推送前运行 `python3 tools/check_release_tag.py "v$VERSION"`，核对版本、发布日期、发布说明和比较链接。按[贡献指南](../../CONTRIBUTING.md)完成检查，审核全部公开内容，安装推送检查钩子 `sh tools/install_hooks.sh`。
2. 将经审核的提交合入 `main`，用 `git push github main` 快进更新。核对 Linux、Windows 和应用回归成功运行的提交号，记为 `CORE_COMMIT`。
3. 两个渠道从该提交构建，在各自目录准备[候选成品与回执](#两个渠道同时更新时核对实际成品)，完成[发布验收](release-acceptance.md)。正式发布时由下述脚本创建或核对带注释的标签。已发布的标签不移动，修订使用新版本号。

日常改动可先在仓库根目录运行 `python3 tools/check_changes.py --list` 查看选中的检查，去掉 `--list` 后串行执行。默认比较当前工作区和 `HEAD`，包括已暂存和未跟踪的文件。用 `--base <提交>` 可一起检查已经提交的改动。它只覆盖直接改动的包和匹配的测试，跨包依赖和安装行为仍由完整回归验证。

发布工作流要求同一提交在两个平台的全部任务通过。

- Linux 原生工位测试用同一条表达式分组，一组用 `-run`，另一组用 `-skip`，各组内串行执行。
- Ubuntu 完整包和轻装包分别在独立目录构建，沿用发布压缩参数。三个容器任务下载同一次构建的包，先核对 SHA-256，再分别验证 Ubuntu 22.04、24.04 的完整安装和 22.04 的轻装版加桌面组件。
- 浏览器回归按页面、模拟工位和配套服务分开。模拟工位组共用一次编译的 Go 程序，每场测试单独启动实例并隔离数据。
- Windows 主程序和终端程序由 Linux 交叉编译。桌面组件和图形执行器在 Windows 上并行编译。完整版和轻装版核对同一组程序及清单后，分别打包、试装和卸载。完整版还要通过旧版升级。旧文件清理的模拟测试在 Windows 回归中单独执行一次。汇总任务核对两份安装回执、相同提交的源码、程序摘要和独立桌面包，验证通过后才生成 `decklab-windows`。
- 两个平台按目标平台和锁定输入复用 Rust 依赖。每次重新构建图形用例执行器，核对程序、源码和许可证摘要。

拉取请求有新提交时只取消该请求的旧检查，主分支和手动运行的任务继续执行。

## 主分支与发布渠道

社区版发布到 GitHub Releases，内部版发布到 Nexus。公共代码只维护 `main`。内部构建从私有输入加入更新地址、资源中心、公开 CA 证书及选定组件，单独封存输入摘要。发布凭据和签名私钥留在受保护的流水线变量或密钥服务中。

两边共用 `decklab-center-<版本>-linux-amd64.tar.gz`。用 `python3 tools/build_go_fleet_center.py <输出路径>` 生成。配对验收从公共提交重建 Go 中心，核对两边的 SHA-256。

## 一键发布 GitHub 和 Nexus

在发布机登录 GitHub CLI，并通过私有流水线变量或密钥服务设置 `NEXUS_BASIC_AUTH`。该变量是 Nexus 发布账号的 HTTP Basic 凭据，勿写入命令历史或提交。准备两个渠道的同版成品及安装回执，目录结构见[成品核对](#两个渠道同时更新时核对实际成品)。`--internal-config` 使用内部包的安装文件目录，脚本从中读取 Nexus 地址和信任证书。

```sh
python3 tools/publish_release.py "$VERSION" --commit "$CORE_COMMIT" \
  --community "$COMMUNITY_DIST" --internal "$INTERNAL_DIST" \
  --internal-config /usr/lib/decklab --receipt build/published-release.json --publish
```

省略 `--publish` 只校验候选，回执中的 `candidates_verified` 表示可继续发布。校验包括两渠道成品、压缩大小差异、Windows 安装及升级回执、Linux 包内的依赖和文件。Windows 回执须记录同渠道上一受支持正式版安装器的版本与 SHA-256。两渠道进度不同时，分别以各自的正式发布记录为准。发现 Python 运行依赖或关键回执缺失时停止。

内部完整包随附 TitanX 时，配对报告会记录该组件的文件摘要、原始大小、LZMA 压缩估算值及安装包摘要。Ubuntu 从 deb 解包后核对，Windows 从实装文件核对。压缩大小比较先扣除对应平台的组件估算值，再对其余内容执行相同的 15% 上限。缺少计量时按整包比较，安装包摘要不匹配时停止。

正式执行时，工具核对提交已进入 GitHub 的 `main`，推送并回读注解标签，上传 Nexus 版本附件并核对 SHA-256，从同一提交的 `CHANGELOG.md` 生成并回读版本目录下的 `changelog.json`，再核对或创建 GitHub 草稿，公开并设为 Latest，最后更新 Nexus 的 `latest.json`。加 `--verify-github-downloads` 可从 GitHub 下载复核。检查回执中的版本、提交、附件和 `both_current` 结果。资源中心是否已部署另行确认。

### Apple 芯片 Mac

先确认两种渠道、两种格式各自的组件分发授权和签名状态。社区版仅随 GitHub 附件发布。内部版使用[独立的 Mac 更新目录](macos-private-update.md)，位于原更新目录下的 `macos/`，沿用同一 CA。两种渠道使用相同文件名，分目录保存。

| 本次交付 | 每个渠道的候选文件 | `publish_release.py` 预检和正式发布参数 |
| --- | --- | --- |
| 图形安装和更新 | `decklab-<版本>-macos-arm64-complete.dmg` 和同名 `.zip` | `--include-macos-dmg` |
| 仅 ZIP | `decklab-<版本>-macos-arm64-complete.zip` | `--include-macos` |

提供 DMG 时，在 Apple 芯片 Mac 上用 `tools/build_macos_dmg.py` 一次构建两份镜像，两个渠道各传一组 `--archive`、`--sha256`、`--edition` 和 `--output`。先在 Mac 核验签名和实际安装，再在发布主机上用支持 HFS+ 的 `7zz` 或 `7z` 离线检查。配对工具从选定提交重新计算图形程序的源码摘要，检查两份菜单栏应用一致、各自的 DMG 内嵌对应渠道已验收的 ZIP。缺少任一文件或跨渠道混放时停止。

单独运行 `check_release_editions.py` 时传 `--macos-config` 指向内部工位配置目录。有 DMG 时同时加 `--include-macos-dmg`。发布后将该报告传给 `check_published_editions.py --candidates`，加 `--verify-downloads` 复核两个渠道的实际下载内容。

内部版将 DMG 和 ZIP 放在 `macos/v<版本>/`。提供 DMG 时，`default_installers.darwin` 指向 DMG，`packages.darwin` 始终指向 ZIP。单独离线准备内网清单时，给 `macos_update_manifest.py generate` 和 `verify` 同时传 `--archive <ZIP>` 和 `--dmg <DMG>`。已发布的 ZIP 版保持原样，新增图形安装包用新版本。

若中断，先查两端当前记录。用同一提交和成品重跑可复用已核对的附件。同名附件内容不同或渠道已指向更新版本时，先查明原因。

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

只准备 GitHub 草稿时，在已核对的提交上执行以下命令。双渠道发布直接使用[发布脚本](#一键发布-github-和-nexus)。

```sh
git tag -a "v$VERSION" "$CORE_COMMIT" -m "DeckLab $VERSION"
git push github "v$VERSION"
```

标签工作流取同一提交通过验收的完整安装包、Windows 安装回执和两种板控驱动，再构建资源中心，生成 `SHA256SUMS.txt` 并校验草稿。若工件过期，重新运行该提交的主分支工作流。轻量工位和可选桌面组件单独验证。

如果同时发布 Mac 完整包，等标签工作流结束，核对草稿提交和已有附件，再将验收通过的社区版 ZIP 和本次选用的社区版 DMG 加入草稿。下载说明中优先链接同版 DMG 的 GitHub 下载地址。仅 ZIP 版本链接 ZIP。保留原清单中的所有条目，加入每个新增附件的 SHA-256 后更新草稿中的 `SHA256SUMS.txt`。不要覆盖已发布附件。下载草稿全部附件后执行以下检查。

```sh
python3 tools/verify_release.py /path/to/draft-assets --version "$VERSION" \
  --require-go-terminal --require-visual-runner --require-center \
  --require-modbus-driver --require-esphome-board-driver
```

需要重建 Linux 和 Windows 两平台的 Modbus 附件时，在同一提交运行 `python3 tools/build_modbus_driver.py --output dist`。加 `--driver esphome-board-driver` 生成 ESPHome 附件。两个渠道使用同一批驱动包，核对摘要、架构、示例清单和许可证。

## 本地打包与计时

按[完整包构建](../development/complete-build.md)在两个平台执行 `tools/build_local_release.py`。默认快速打包，发布候选使用 `--release-compression`，安装验收加 `--accept-install`。输出目录为 `dist/`，构建日志写入标准错误，标准输出记录提交、版本、耗时和文件摘要。验收回执另存于 `build/`。

分别记录复用已校验依赖的增量构建和空输出目录的干净构建。两平台并行时，从首个构建开始计时，直到全部必需成品就绪。另记工具链准备时间。现场域名和 Tailscale 域名按[工位 HTTPS 验收](station-https.md#与-tailscale-serve-共用端口)核对。

### 保留本地产物和复现材料

- 正式包以两条渠道的版本、文件名和 SHA-256 为准。各留当前正式版本的两个平台完整安装包。渠道注入配置导致同名包摘要不同时，两个包分别保留，并记录所属渠道。
- 回退包按工位分别记录，保留该工位最后一次验证可运行的前一版、对应安装回执和摘要。仍在测试的候选包附原提交和构建回执。
- 待复现材料保留原始日志、命令、镜像和固件摘要以及仍需再次运行的唯一文件。记录它们关联的任务或缺陷和存放位置。有完整且可回读的确定来源时，可用摘要和来源代替重复的二进制副本。
- `dist/` 顶层存放版本化成品。验收日志和构建输入放 `build/` 或单独的证据目录。已有历史目录逐个核对活动进程、挂载、硬链接和恢复来源后再处理。

## 依赖和许可

应用遵循项目许可证。刷机执行器、板卡加载材料、MCP SDK、远程桌面库和 Windows 驱动分别有独立的来源和许可。默认发布流水线下载固定 SHA-256 的公开输入，用当前提交的材料覆盖允许更新的组件。缺失材料时构建会失败。[第三方声明](../../THIRD_PARTY.md) · [完整包构建](../development/complete-build.md)

## 两个渠道同时更新时核对实际成品

在社区版和内部版的候选目录中分别放入同版 Linux 完整包、Windows 完整安装器及其实装回执 `windows-install-verification.json`、资源中心，以及两平台的 Modbus 和 ESPHome 驱动。中心和驱动在两个目录逐字节一致。将调试包放在别处。

`PUBLIC_SOURCE` 指向经审查的公共仓库根目录，`CORE_COMMIT` 固定公共提交。可重复传入 `--internal-build-record` 记录私有输入清单的文件名、大小和 SHA-256。配对报告仅保存在内部。

```sh
python3 tools/check_release_editions.py --version "$VERSION" \
  --public-source "$PUBLIC_SOURCE" --public-commit "$CORE_COMMIT" \
  --community "$COMMUNITY_DIST" --internal "$INTERNAL_DIST" \
  --internal-build-record "$INTERNAL_INPUTS" \
  --require-modbus-driver --require-esphome-board-driver --require-go-terminal \
  > build/paired-release.json
```

工具对照公共提交、Linux 实际载荷和 Windows 实装回执，核对 Go 工位源码指纹、浏览器资源、MCP 工具目录、内存启动脚本、终端和图形执行器。若放入轻量工位包或桌面组件，须成套提供两平台的对应文件与 Windows 轻量工位安装回执。内部版另核对刷机执行器能力。

默认逐字节核对。确认社区 Windows 构建将检出文本转为 CRLF 后，可用 `--community-windows-checkout-crlf` 对指定网页文件按 Git 原文计算转换摘要。若 xterm-go 许可证也被转换，再传 `--xterm-go-source <固定版本的上游 Git 仓库>`。生成的脚本、工位资源和程序仍按原摘要核对。

### 发布后回读

在有构建工具的主机执行下列只读检查。`--internal-config` 指向内部版的安装文件目录，提供更新地址和 CA。用配对报告核对两渠道的当前版本、附件名称、大小和 SHA-256，并验证 GitHub 注解标签指向原提交。

```sh
python3 tools/check_published_editions.py --version "$VERSION" \
  --internal-config /usr/lib/decklab --candidates build/paired-release.json --verify-downloads
```

只有 `both_current` 返回退出码 0。若显示 `partially_published` 或 `published_not_current`，先查各渠道的正式记录和默认版本。其余错误见回执中的请求、标签或附件差异。

`--verify-downloads` 从 GitHub 下载并复算附件摘要，同时核对 `SHA256SUMS.txt` 本身和各项记录。传入 `--candidates` 的正式验收须包含该文件。Nexus 按版本清单核对。省略下载参数只检查元数据。

### Ubuntu 离线介质

发布 Ubuntu 离线介质时，手动运行「Ubuntu offline release kit」，填写同一提交的 Linux 回归运行编号，以及已审核的 Ubuntu APT 归档地址和 SHA-256。工作流使用该回归的完整 deb，把离线清单、安装脚本和依赖归档存入 `decklab-ubuntu-offline-jammy-amd64`。在断网的 Jammy amd64 环境验收后，用仓库变量 `DECKLAB_UBUNTU_OFFLINE_RUN_ID` 选择该次运行。标签工作流会核对提交号，以及离线清单与同版完整 deb 的绑定，把三份附件纳入草稿和发布摘要。变量留空时沿用常规发布流程。

内部版用同一公共提交的构建工具和同渠道完整 deb 生成介质。两个渠道的 APT 依赖一致时复用已核对的归档。双渠道核验仍需分别匹配各自完整 deb 的版本与摘要。[离线介质构建](../development/complete-build.md#ubuntu-2204-离线安装介质)

### 桌面组件

完整包自带桌面。轻量工位按原渠道和相同版本安装可选组件。Linux 更新工位包时同步升级已装的桌面包。离线安装用 `sudo apt install ./decklab-desktop_<版本>_amd64.deb`。Windows 在可写安装目录用 `decklab.exe update --desktop-archive <归档> --sha256 <发布摘要>` 校验归档及逐文件清单，必要时用完整安装器。
