# 发布 DeckLab

Ubuntu amd64 使用完整 deb，Arch Linux x86_64 使用 pacman 包，Windows x64 使用 EXE，Apple 芯片 Mac 使用 DMG。网页、MCP、采集和 Agent 在同一台工位上随包更新。资源中心单独构建和部署。

## 选定本次发布提交

1. 更新 `tools/release_inputs/version.py` 和 [CHANGELOG](../../CHANGELOG.md)。推送前运行 `python3 tools/check_release_tag.py "v$VERSION"`，核对版本、发布日期、发布说明和比较链接。按[贡献指南](../../CONTRIBUTING.md)完成检查，审核全部公开内容，安装推送检查钩子 `sh tools/install_hooks.sh`。
2. 将经审核的提交合入 `main`，用 `git push github main` 快进更新。核对 Linux、Windows、macOS 和应用回归成功运行的提交号，记为 `CORE_COMMIT`。
3. 用同一提交构建内部版，完成[发布验收](release-acceptance.md)。核对各工作树后推送[注解标签](#构建与草稿)。GitHub 核对草稿并自动发布社区版。内部版流水线随后进行[双渠道预检](#一键发布-github-和-nexus)。已发布的标签不移动，修订使用新版本号。

日常改动可先在仓库根目录运行 `python3 tools/check_changes.py --list` 查看选中的检查，去掉 `--list` 后串行执行。默认比较当前工作区和 `HEAD`，包括已暂存和未跟踪的文件。用 `--base <提交>` 可一起检查已经提交的改动。它只覆盖直接改动的包和匹配的测试，跨包依赖和安装行为仍由完整回归验证。

标签工作流先核对标签、三个平台的提交号和验收结果。配置了 Ubuntu 离线包时，同时核对对应任务。任何一项未通过就停止，不下载构建产物。

- Linux 原生工位的 `connections` 任务只编译一次 `stationcore` 测试程序。先依次验证虚拟串口释放和板控槽位的完整流程，避免并发复用端口号或影响槽位任务的限时回读。随后串口、连接、计划、存储等测试分九个进程并行，每组保留 15 分钟超时。新增测试自动落入首个匹配组或最后一组。`remaining` 运行其他工位包，跨平台和竞态检查另行并行。
- Linux 任务从同一份完整 deb [生成 Arch 包](../development/complete-build.md#arch-linux-x86_64)，单独归档。发布时核对两种包内的工位程序、刷机组件、渠道和版本。内部版也将同版 `decklab-internal-<版本>-1-x86_64.pkg.tar.zst` 放在内部成品目录。安装清单中的 `arch` 和 `linux` 分别供 Arch 和 Ubuntu 首次安装，Arch 的工位内更新仍从原渠道核验完整 deb。
- Ubuntu 完整包、轻装版加桌面组件、两种驱动分开归档。Ubuntu 22.04 和 24.04 的完整安装只下载完整 deb，22.04 的轻装版只下载工位与桌面组件。各任务核对相应的 SHA-256。
- 浏览器回归按页面、模拟工位和配套服务分开。模拟工位组共用一次编译的 Go 程序，每场测试单独启动实例并隔离数据。
- Windows 桌面组件有独立 SDK 时只取该 SDK。完整版和轻装版在各自的构建机核对安装器与校验文件。汇总任务只接收安装回执和构建摘要，核对源码、程序和桌面组件。完整版用上一正式版安装器测试升级，缓存命中时仍核对正式记录中的摘要。标签工作流取 `decklab-windows` 中的完整包和回执。轻装版另存为 `decklab-windows-station`。
- macOS 在版本文件或自身工作流变化时并行构建。若最终提交未触发它，在 `main` 手动运行 `macos-installer.yml`，核对提交一致。Apple 芯片运行器只取公开输入，只归档社区版 DMG。
- Linux 和 Windows 按目标平台和锁定输入复用 Rust 依赖。每次重新构建图形用例执行器，核对程序、源码和许可证摘要。

拉取请求有新提交时只取消该请求的旧检查，主分支和手动运行的任务继续执行。

## 主分支与发布渠道

社区版发布到 GitHub Releases，内部版发布到 Nexus。公共代码只维护 `main`。内部构建从私有输入加入更新地址、资源中心、公开 CA 证书及选定组件，单独封存输入摘要。发布凭据和签名私钥留在受保护的流水线变量或密钥服务中。

两边共用 `decklab-center-<版本>-linux-amd64.tar.gz`。主线 CI 在两个运行器上分别构建中心，分别归档成品和独立构建的摘要。标签工作流只接收同一提交、同一次成功 CI 的两份结果，核对提交、文件名、大小和 SHA-256。内部版用同一提交执行 `python3 tools/build_go_fleet_center.py <输出路径>`，发布机核对两边的大小和 SHA-256。

## 一键发布 GitHub 和 Nexus

两个渠道使用同一份注解标签。社区版用 GitHub Actions 自带的令牌发布。内部版使用 `--nexus-only`，只读取公开的 GitHub 记录，不需要 GitHub 令牌。通过私有流水线变量或密钥服务设置 `NEXUS_BASIC_AUTH`，勿把凭据写入命令历史或提交。`--internal-config` 指定提供 Nexus 地址和信任证书的内部版安装目录。

发布机只准备[内部版成品和回执](#两个渠道同时更新时核对实际成品)。社区版由 GitHub 检查，发布机只查询注解标签、同一提交的标签工作流、正式版本与附件元数据。脚本核对附件上传者、时间、编号、大小和 SHA-256，并根据附件摘要重建 `SHA256SUMS.txt`，与 GitHub 给出的清单摘要比对。发布机无需下载 Actions 产物、草稿安装包或校验清单。

```bash
args=("$VERSION" --nexus-only --commit "$CORE_COMMIT" --internal "$INTERNAL_DIST" --internal-config /usr/lib/decklab)
python3 tools/publish_release.py "${args[@]}" --receipt build/checked-release.json

# 预检通过后发布，正式下载只验一次。
python3 tools/publish_release.py "${args[@]}" --receipt build/published-release.json \
  --publish --verify-both-downloads
```

省略 `--publish` 只校验候选。回执的 `candidates_verified` 表示预检通过，`candidate.github_workflow` 记录工作流、Release 和附件编号。两边各自核对程序与公共提交、Windows 安装和升级回执、Linux 实装文件及依赖。内部版在解包检查时记录 Linux 扫描结果，不重复解包。两渠道进度不同时，升级测试分别使用各自的上一正式版。

内部完整包随附 TitanX 时，配对报告会记录该组件的文件摘要、原始大小、LZMA 压缩估算值及安装包摘要。Ubuntu 从 deb 解包后核对，Windows 从实装文件核对。压缩大小比较先扣除对应平台的组件估算值，再对其余内容执行相同的 15% 上限。缺少计量时按整包比较，安装包摘要不匹配时停止。

正式执行时，工具核对 GitHub 主线、标签、正式版和附件摘要，上传 Nexus 版本文件并核对 SHA-256，回读 `changelog.json`，再确认社区版仍是同一个最新版本，最后更新 Nexus 的 `latest.json`。检查回执中的版本、提交、附件和 `both_current` 结果。带 `--verify-both-downloads` 已执行正式下载核对，无需再单独运行一遍。资源中心是否部署另行确认。

### 同步已发布的源码

`--nexus-only` 不推送任何 Git 引用。使用独立发布流水线时，由维护者分别推送主线和同一个标签。旧版联合发布工具如需同步第二个远端，在发布机的源码仓库配置一次。将 `secondary` 替换成已配置的远端名。该远端须支持原子推送，且只配置一组相同的读取和推送地址。先运行 `sh tools/install_hooks.sh` 安装公开内容检查。

```bash
git config --local decklab.releaseMirror secondary
```

双渠道回查得到 `both_current` 后，发布工具核对 GitHub 主线、注解标签和发布回执。只将主线快进到本次发布提交，并同步这一个标签。分叉或标签冲突会中止同步。仓库里尚未发布的改动、其他标签和打包配置均不会随这次操作推送。

若同步中断，先查 `build/published-release.json`。双渠道已发布时可单独重试同步，工具会先检查远端现状，省去再次打包、上传和下载。

```bash
python3 tools/sync_release_mirror.py build/published-release.json
```

### Apple 芯片 Mac

两个渠道各提供一份 **`decklab-<版本>-macos-arm64.dmg`**。社区版随 GitHub 标签工作流验收。内部版从同一提交[在 Mac 构建机独立构建](../development/complete-build.md#构建-mac-图形安装器)，无需取得社区版 DMG。工位 ZIP 只作构建输入。

默认包含 Mac。发布主机需要支持 HFS+ 的 `7zz` 或 `7z`，用来检查内部版 DMG 的菜单栏应用、资源、更新源和内嵌文件。签名和安装在 Mac 上另行验收。

内部版与 Ubuntu、Windows 使用同一版本目录和更新清单。`packages.darwin` 和 `default_installers.darwin` 指向同一个 DMG。请在升级说明中提醒 1.19.215 和 1.19.216 用户[手动覆盖升级一次](macos-private-update.md)。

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

三个平台的构建与验收通过后推送一次标签。若已有同一提交的标签，直接核对原工作流和发布状态。推送正式标签会对外发布。

```sh
git tag -a "v$VERSION" "$CORE_COMMIT" -m "DeckLab $VERSION"
git push github "v$VERSION"
```

主分支流水线在两个独立任务中分别构建资源中心，一个保留压缩包，另一个记录提交号、文件名、大小和摘要。标签工作流并行取回同一提交通过验收的完整安装包、Windows 安装回执、两种板控驱动、资源中心压缩包和复核记录。生成 `SHA256SUMS.txt` 后核对两次构建结果，一致才创建草稿。若工件过期，重新运行该提交的主分支工作流。轻量工位和可选桌面组件单独验证。

`windows-install-verification.json` 是 Windows 安装和升级验收回执，留在构建产物中。用 `--windows-receipt` 指定与 EXE 摘要匹配的回执。下载附件和 `SHA256SUMS.txt` 都不列这份文件。

标签工作流在创建草稿前按 `--release-commit` 核验三平台成品，草稿包含社区版 DMG、校验清单和下载链接。工作流核对注解标签、提交、附件摘要、发布说明和上传者，随后按草稿编号公开。草稿不全、附件被替换或工作流未成功时停止，检查原工作流，勿在本地补传或覆盖附件。仅在排查已有本地副本时使用下列命令，Windows 回执放在附件目录外。

```sh
python3 tools/verify_release.py /path/to/draft-assets --version "$VERSION" \
  --windows-receipt "$COMMUNITY_DIST/windows-install-verification.json" \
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

内部版候选目录包含 Linux 完整包、Windows 完整安装器及其实装回执 `windows-install-verification.json`、Apple 芯片 DMG、资源中心和两平台的 Modbus、ESPHome 驱动。中心和驱动的大小及摘要须与 GitHub 正式版一致。将调试包放在别处。

### 可选的本地双包对照

手边已有两套成品且需要逐文件排查时，才给 `publish_release.py` 加 `--community "$COMMUNITY_DIST" --include-macos`，或独立运行下列命令。两套目录按相同结构准备。此方式还能直接比较两份 Mac 包中共用的二进制文件，常规发布只在各自环境核对提交与交付内容。

`PUBLIC_SOURCE` 指向经审查的公共仓库根目录，`CORE_COMMIT` 固定公共提交。可重复传入 `--internal-build-record` 记录私有输入清单的文件名、大小和 SHA-256。配对报告仅保存在内部。

```sh
python3 tools/check_release_editions.py --version "$VERSION" \
  --public-source "$PUBLIC_SOURCE" --public-commit "$CORE_COMMIT" \
  --community "$COMMUNITY_DIST" --internal "$INTERNAL_DIST" \
  --internal-build-record "$INTERNAL_INPUTS" --macos-config /usr/lib/decklab \
  --require-modbus-driver --require-esphome-board-driver --require-go-terminal \
  > build/paired-release.json
```

工具对照公共提交、Linux 实际载荷和 Windows 实装回执，核对 Go 工位源码指纹、浏览器资源、MCP 工具目录、内存启动脚本、终端和图形执行器。若放入轻量工位包或桌面组件，须成套提供两平台的对应文件与 Windows 轻量工位安装回执。内部版另核对刷机执行器能力。

默认逐字节核对。确认社区 Windows 构建将检出文本转为 CRLF 后，可用 `--community-windows-checkout-crlf` 对指定网页文件按 Git 原文计算转换摘要。若 xterm-go 许可证也被转换，再传 `--xterm-go-source <固定版本的上游 Git 仓库>`。生成的脚本、工位资源和程序仍按原摘要核对。

### 发布后回读

如需单独复核，可用默认流程留下的预检或发布回执执行只读检查。本地双包对照可改用 `build/paired-release.json`。工具核对两渠道的当前版本、附件名称、大小和 SHA-256，并验证 GitHub 注解标签指向原提交。

```sh
python3 tools/check_published_editions.py --version "$VERSION" \
  --internal-config /usr/lib/decklab --candidates build/published-release.json
```

只有 `both_current` 返回退出码 0。若显示 `partially_published` 或 `published_not_current`，先查各渠道的正式记录和默认版本。其余错误见回执中的请求、标签或附件差异。

普通回读只查元数据。双渠道正式发布用 `--verify-both-downloads` 核对用户实际下载地址。先核对两渠道的版本、标签和配对报告，再读取 `SHA256SUMS.txt`。清单一致才并行下载正式附件，最多同时下载 4 份。发布时已经执行过的下载核对无需重复。原 `--verify-downloads` 仍按 GitHub 正式下载与 Nexus 元数据核对。

### Ubuntu 离线介质

发布 Ubuntu 离线介质时，手动运行「Ubuntu offline release kit」，填写同一提交的 Linux 回归运行编号，以及已审核的 Ubuntu APT 归档地址和 SHA-256。工作流使用该回归的完整 deb，把离线清单、安装脚本和依赖归档存入 `decklab-ubuntu-offline-jammy-amd64`。在断网的 Jammy amd64 环境验收后，用仓库变量 `DECKLAB_UBUNTU_OFFLINE_RUN_ID` 选择该次运行。标签工作流会核对提交号，以及离线清单与同版完整 deb 的绑定，把三份附件纳入草稿和发布摘要。变量留空时沿用常规发布流程。

内部版用同一公共提交的构建工具和同渠道完整 deb 生成介质。两个渠道的 APT 依赖一致时复用已核对的归档。双渠道核验仍需分别匹配各自完整 deb 的版本与摘要。[离线介质构建](../development/complete-build.md#ubuntu-2204-离线安装介质)

### 桌面组件

完整包自带桌面。轻量工位按原渠道和相同版本安装可选组件。Linux 更新工位包时同步升级已装的桌面包。离线安装用 `sudo apt install ./decklab-desktop_<版本>_amd64.deb`。Windows 在可写安装目录用 `decklab.exe update --desktop-archive <归档> --sha256 <发布摘要>` 校验归档及逐文件清单，必要时用完整安装器。
