# 发布 DeckLab

DeckLab 的交付物是 Ubuntu amd64 Debian 包和 Windows x64 安装器。版本号来自 `decklab_core/version.py`，发布标签使用 `v<版本号>`。

## 选定本次发布提交

1. 更新版本号和 [CHANGELOG](../../CHANGELOG.md)。把用户可见变化写入本次版本，使用实际发布日期。
2. 按[贡献指南](../../CONTRIBUTING.md)运行检查，提交到 `main`。安装仓库的 pre-push 闸门，审核代码、作者信息及附件中允许公开的内容。
3. 推送 `main`，等待该提交的应用回归、Linux 安装和 Windows 安装验收结束。查验流水线提交号等于准备打标签的提交号。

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

内部打包项目维护更新目录、资源中心、信任的 CA 证书和可选组件清单。发布凭据和签名私钥由受保护的流水线变量或组织密钥服务提供。工位安装包只接收运行时需要的默认地址、公开证书和选定组件。本地构建也通过参数显式传入这些输入。`build/` 可暂存文件和回执，长期配置由私有打包项目按版本管理。

## 构建与草稿

推送主分支后，Linux 和 Windows 并行构建，并上传通过验收的包。Linux 在 Ubuntu 22.04 和 24.04 分别验证全新安装。Windows 使用安装器执行安装和卸载，逐文件核对安装结果、USB 驱动材料和第三方声明。两条渠道以 1.19.148 为升级验收起点，后续按同渠道上一受支持版本验证更新。

公开版标签流水线从主分支成功的运行中下载同一提交、同一版本的 Linux 和 Windows 完整包、轻量工位包、各自的桌面组件和独立资源中心，核对安装回执和校验清单后创建 Release 草稿。完整包和轻量工位包都须通过随包 Go 终端解析器及其源码清单核验。若该提交的工件已过期，在 GitHub Actions 重新运行对应主分支工作流。草稿生成后，下载附件并使用本标签的校验工具核对版本和内容。

Linux 构建工作流也生成 amd64 的 Linux 和 Windows 独立板控驱动包。从审查通过的同一公共提交运行 `python3 tools/build_modbus_driver.py --output dist` 可重建 Modbus 附件。使用 `--driver esphome-board-driver` 可构建 ESPHome 板控附件。两个渠道共用已验收的压缩包，把它们与各自的发布摘要一并交付。公开草稿校验检查驱动附件的摘要、可执行文件架构、示例清单和许可证文件。

```sh
python3 tools/verify_release.py /path/to/draft-assets --version 1.19.0 --require-go-terminal --require-web-components
```

Linux 和 Windows 流水线各从本次轻量工位安装包生成独立 Web ZIP 和兼容元数据。草稿要求两平台的两份附件齐全，校验器核对源码、发行渠道、工位版本、采集器与 Agent 指纹。同版附件用于离线启用和恢复。网页「仅更新网页」要求组件版本高于当前网页版本，并绑定目标工位的采集器与 Agent。若要给更早的 Ubuntu 工位单独交付网页，可手动运行 Linux 工作流，提供该工位版本和审核过的安装包 SHA-256，从 `decklab-ubuntu-web-earlier-station` 取得组件。正式交付前，按[独立网页更新流程](install-linux.md#独立更新网页资源与服务)验收安装和回滚。

验证跨版附件时，从原发行渠道取得旧工位包，核对该包已发布的 SHA-256，再以解包得到的安装目录运行以下命令。校验结果列出绑定的工位、ZIP 和 JSON 的摘要。Windows 使用 `--web-component windows` 和原安装目录，内部渠道额外传入 `--edition internal`。Linux 手动构建还用旧工位更新器将 ZIP 暂存到临时目录，核对旧版允许的网页资源。跨版候选需要用实际候选索引和旧工位更新器单独验收，每个平台的发布索引只能指向一对 Web 附件。

```sh
python3 tools/verify_release.py /path/to/decklab-web-assets_1.19.120_amd64.zip \
  --version 1.19.120 --web-component linux --base-installation /path/to/unpacked/usr/lib/decklab \
  --public-source-commit <reviewed-commit>
```

标签流水线默认校验随同版工位构建的附件。要发布指向前版工位的 Web 附件，在同一个已审阅的 `main` 提交上手动运行 Linux 或 Windows 包工作流，填写旧版安装器的版本、档位和 SHA-256。工作流用原安装目录及原验证器检查组件，并在独立工件保存 ZIP、兼容 JSON 和 `predecessor-release.json`。创建候选标签前设置 `DECKLAB_UBUNTU_WEB_RUN_ID` 或 `DECKLAB_WINDOWS_WEB_RUN_ID`。标签工作流核对所选手动运行的成功结果及提交，再逐字节核对被替换的 Web 组件，同时校验当前版本的工位和完整安装器。创建草稿前还会查询 GitHub 当前正式版及其版本记录，核对回执中的前版安装器名称、大小、SHA-256 和安装档位。如果当前正式版已推进，须按新的前版重建对应附件。

内部候选使用前一正式版的安装目录和安装器，继续使用上述核验命令，并追加 `--base-installer`、`--base-profile` 和 `--base-installer-sha256` 以输出同样的回执。做双渠道配对检查时，若选用了跨版附件，分别追加 `--community-web-predecessor` 或 `--internal-web-predecessor` 指向相应回执，每个平台传一次。配对报告记录实际交付的两份附件摘要和各自的前版工位身份。

把跨版附件生效前的渠道核对回执归档。双渠道都交付跨版组件时，使用配对核验所用的四份回执，在候选设为正式更新前运行以下只读检查。它对照 GitHub 和 Nexus 各自的当前版本及版本记录。两渠道可以从不同版本起步。只核对社区版时，传社区版回执即可。核对成功后，仍要在原工位用网页更新、回滚并确认任务和日志连续。

```sh
python3 tools/check_web_predecessors.py --version "$VERSION" --public-source-commit "$CORE_COMMIT" \
  --web-predecessor "$COMMUNITY_UBUNTU_RECEIPT" --web-predecessor "$COMMUNITY_WINDOWS_RECEIPT" \
  --internal-config /usr/lib/decklab --internal-web-predecessor "$INTERNAL_UBUNTU_RECEIPT" \
  --internal-web-predecessor "$INTERNAL_WINDOWS_RECEIPT" > web-preflight.json
```

如果某渠道的当前正式安装包尚无独立 Web 更新功能，先用原渠道提供完整安装器进行升级验收，再按正式发版流程交付具备该功能的版本。后续版本以这份正式安装包为基线验收独立 Web 更新。

带 Web 服务代码的更新组件根据前一版工位安装记录决定是否包含 MCP 工具。支持此能力的工位在切换和回滚后各查询一次 `tools/list`，并核对一项网页与 MCP 共用操作的授权和回执。仍由整站包更新工具的工位继续接收原格式的 Web 组件。

随版本交付 Ubuntu 22.04 amd64 离线安装介质时，在对应渠道的版本目录一并交付离线清单、APT 依赖归档和安装脚本。GitHub 发布将摘要写入 `SHA256SUMS.txt`，Nexus 发布将摘要写入渠道的组件记录。清单引用该渠道已经验收的同版工位包、桌面包、Hermes 镜像和可选的内部 TitanX 包。每个渠道分别校验实际附件，在断网环境验收安装、Docker Engine 和 Hermes 导入。从正式渠道回读离线附件及清单引用的文件，逐项核对名称、大小和 SHA-256。联网新工位仍可使用对应渠道的轻量工位包和更新入口。[离线构建与校验](../development/complete-build.md#ubuntu-2204-离线安装介质)

Windows Web 组件使用 `python3 tools/build_web_assets.py --platform windows --installation <旧版安装目录> --version <组件版本>`。安装目录来自已审核的原渠道分离工位包。附带 `--include-runtime` 时，ZIP 也包含 Web 服务代码。ZIP 和同名 JSON 对应 `windows-web-assets` 和 `windows-web-assets-metadata`。发布后回读两份文件的摘要，按 [Windows 独立更新流程](install-windows.md#独立更新网页)验收切换及回滚。

Windows 完整离线介质依赖已审核的同渠道完整包、Hermes 镜像和本地厂商安装文件。按[离线构建流程](../development/complete-build.md#windows-x64-离线安装介质)记录清单和 SHA-256，在断网 Windows 核对操作系统、WSL 及 Docker Desktop 的 Linux 引擎，验证当前工位账户导入 Hermes 和两种 Agent worker。组织分发的第三方文件按其授权来源交付，发布标签流水线只处理正常 DeckLab 附件。

用草稿里的候选包跑完[九项实板回归](release-acceptance.md#每版实板回归)，归档已审阅记录并运行 `tools/check_flash_release.py`。两类检查均通过后，发布负责人才能在 GitHub 将草稿发布并设为 Latest。检查版本化下载和固定下载别名，确认两平台的轻量包及完整包均指向本次发布。检查旧版包时使用该标签内的校验工具。

## 本地打包与计时

在同一提交上同时启动两平台构建，记录从首个构建启动到最后一个必需产物准备好的时间。增量计时允许复用已验证的构建依赖和相同输入对应的冻结运行时，实际执行新版本打包。干净构建使用空输出目录并重新冻结运行时。若同时测试需要从空构建环境安装工具链，也记录这段准备时间。

Linux 传 `--local-fast` 使用快速 Debian 压缩。Windows 的 `Build-decklab.cmd` 默认选择快速打包。Python 应用代码、网页资源和文档从本次工作树加入。依赖、导入集合和桌面运行库未变化时，可直接复用 `build/` 中验证过的 Windows 运行时。正式发布另外执行安装和运行检查。两个平台的出包命令、环境要求和输入验证见 [完整包构建](../development/complete-build.md)。单平台构建时间包含同平台的全部交付产物。

在 Ubuntu 和 Windows 构建机上检出同一个提交，使用 `tools/build_local_release.py`
调度对应平台的现有打包器。默认快速打包且只生成轻量工位及独立桌面组件。
需要同时生成完整包时指定 `--profile both`。每条命令可单独运行，两个平台可以并行。
沿用已准备的桌面运行库、板卡组件和 Go 终端解析器，脚本将构建日志写到标准错误，
将提交、版本、耗时和实际文件摘要写到标准输出。成品直接写入各构建机的 `dist/`。

```sh
python3 tools/build_local_release.py --edition community --profile both \
  --terminal-worker build/terminal-worker-linux -- \
  --runtime build/linux-mcp/amd64/runtime > build/community-linux-receipt.json
```

```powershell
py -3.12 tools/build_local_release.py --edition community --profile both --terminal-worker build/terminal-worker-windows -- -DesktopRuntime build/desktop-runtime/windows-amd64 > build/community-windows-receipt.json
```

内部渠道用 `--edition internal`，并在 `--` 后传入所需的私有配置参数。
两个渠道使用各自的构建检出目录，避免同名安装器相互覆盖。
内部包需要使用经审核的刷机执行器。Ubuntu 在解包后检查，Windows 在构建和实装后检查。
检查在构建主机运行 `--capabilities`，覆盖自定义 Fastboot、板载身份读取、K3 下载速率、K1 与 K3 内存启动和 URL 极速刷机。
已评审的旧执行器若未声明极速刷机协议，按包内记录的执行器摘要识别。双渠道核对会检查 Windows 实装回执。
本地打包回执用于核对输入和成品。正式发布还需要安装升级验收、渠道配对和下载回读。

## 依赖和许可

应用遵循项目许可证。刷机执行器、板卡加载材料、MCP SDK、远程桌面库和 Windows 驱动分别有独立的来源和许可。默认发布流水线下载固定 SHA-256 的公开输入，用当前提交的材料覆盖允许更新的组件。缺失材料时构建会失败。[第三方声明](../../THIRD_PARTY.md) · [完整包构建](../development/complete-build.md)


### 两个渠道同时更新时核对实际成品

在两个独立目录各放入同一版本的七件成品（Linux 和 Windows 的完整包、工位包、桌面组件，以及资源中心），另放入对应的 `windows-install-verification.json` 和 `windows-station-install-verification.json`。用与该版本匹配的发布工具执行下列命令。`--public-source` 指向已完成公开审查的 Git 检出，`--public-commit` 固定本次共同开发所用的提交。通过 `--internal-build-record` 可多次传入私有构建系统已有的输入清单，例如可选组件的版本、摘要和组织配置的封存记录。报告仅记录清单的文件名、大小和 SHA-256。将报告保存在内部的构建记录中。

另将同次构建生成的 Linux 和 Windows 独立驱动复制到两个目录。`--require-modbus-driver` 和 `--require-esphome-board-driver` 分别核对两种驱动的包结构，并检查两渠道的文件逐字节一致。内部发布清单的 `components` 使用 `linux-modbus-driver`、`windows-modbus-driver`、`linux-esphome-board-driver` 和 `windows-esphome-board-driver`，值取核验报告中对应的名称、大小和 SHA-256。GitHub 正式附件使用相同文件名。

```sh
python3 tools/check_release_editions.py --version "$VERSION" \
  --public-source "$PUBLIC_SOURCE" --public-commit "$CORE_COMMIT" \
  --community "$COMMUNITY_DIST" --internal "$INTERNAL_DIST" \
  --internal-build-record "$INTERNAL_INPUTS" \
  --require-modbus-driver --require-esphome-board-driver --require-go-terminal \
  --require-web-components > paired-release.json
```

该命令从公共提交直接读取源码，逐文件对照两渠道完整包、工位包内的 Linux 应用和浏览器文件。Windows 安装回执保存安装器摘要和逐文件摘要。Python 摘要来自安装后的源档案及其逐模块 PYZ 核验，浏览器摘要来自安装目录的实测文件。核对报告列出公共提交期望的逐文件摘要和两个平台各完整包、工位包的实际摘要。Linux 的逐文件证据来自解包校验后的 Debian 载荷。桌面组件和中心包沿用各自的发行验收。原生组件、驱动、组织配置及更新地址沿用所属渠道的构建输入与发行验收。代码有差异或关键回执缺失时，命令以非零状态退出并报告差异。本地记录说明候选包与公共提交的对应关系；各渠道发布后的版本和附件仍须从 GitHub Release 和 Nexus 版本清单分别回读。

核对两渠道的 Windows 本地完整离线介质时，在同一命令追加 `--require-windows-offline` 以及 `--windows-offline-docker-sha256`、`--windows-offline-wsl-sha256`、`--windows-offline-hermes-sha256`。三个摘要取自已审核的共用厂商和镜像输入。介质默认与各渠道成品同目录，也可用 `--community-windows-offline` 和 `--internal-windows-offline` 指定独立目录。工具核对两份介质的清单和安装脚本，并将每份完整安装器及其安装回执与对应渠道的候选成品逐字节配对。报告的 `windows_offline` 记录本地介质，正式发布附件继续由 `assets` 记录。断网 Windows 的实装和厂商签名验收仍沿用[离线安装流程](install-windows.md#windows-x64-完整离线安装)。

默认逐字节核对。如果待核验的社区 Windows 安装器及回执来自已确认会将检出文本转为 CRLF 的 GitHub Actions 构建，可显式传入 `--community-windows-checkout-crlf`。工具从固定公共提交的 Git blob 计算确切的 CRLF 字节摘要，仅用于社区 Windows 回执中的应用 Python、项目网页文本及三项明确列出的旧 xterm 网页资产。报告保留原始摘要、换行转换后的摘要、完整的安装回执摘要及实际安装器摘要。其他上游资源和二进制仍逐字节核对。若同次构建还转换了原生终端的 xterm-go 许可证，可在原参数中再加 `--xterm-go-source <固定版本的上游 Git 仓库>`。工具读取已审核的固定上游 Git 对象，核对原始摘要，再计算该许可证的 CRLF 摘要。终端程序、Go 版本和其余许可证保持原样核对。

在内部工位执行以下只读命令，核对两边的默认更新版本、指定版本的发布记录以及附件名称、大小和 SHA-256。内部更新目录和 CA 取自已安装发行版。提供 `--candidates` 时，工具要求两渠道的安装器和可识别组件都与配对报告一致。候选记录缺少已发布组件时，回执会列出这些组件。工具还确认 GitHub 的正式版本标签是指向报告中公共提交的带注释标签。回执保留配对报告的 SHA-256、声明的提交和 GitHub 标签实际指向的提交。`--verify-downloads` 从两个渠道流式读回安装包和已声明的组件，计算实际大小与 SHA-256，将每项结果写入回执。只查询元数据时可以省略该参数。

```sh
python3 tools/check_published_editions.py --version "$VERSION" \
  --internal-config /usr/lib/decklab --candidates paired-release.json --verify-downloads
```

`both_current` 表示两个渠道都将指定版本作为当前正式更新，并通过本次启用的核对。使用 `--candidates` 或 `--verify-downloads` 时也核对 GitHub 固定下载别名的大小和摘要。指定版本为当前正式版时，`--verify-downloads` 还从用户点击的 `releases/latest/download` 地址读回各别名，验证其内容与对应版本化安装包一致。`partially_published` 表示只有一边发出该版本。`published_not_current` 表示两边均有版本记录，但默认更新仍有差异。`artifact_mismatch` 给出标签提交或附件与候选记录不一致的明细。`download_verification_failed` 表示已有附件的下载失败或内容不匹配。`check_failed` 保留各端点的请求错误及 HTTP 状态。仅 `both_current` 返回退出码 0。

启用 `--verify-downloads` 时，工具还会下载 GitHub 的 `SHA256SUMS.txt`，核对文件自身的大小和摘要，并把安装包、固定下载别名及组件的条目与发布元数据逐项对照。传入 `--candidates` 的正式验收必须包含该摘要文件。缺项、重复条目或摘要不同均记入 `published_checksum`，并使下载验收失败。内部渠道以 Nexus 版本记录中的 SHA-256 为准。

为 GitHub 草稿构建 Ubuntu 离线附件时，在本次发布的 `main` 提交手动运行
「Ubuntu offline release kit」。填写该提交成功的 Linux 回归运行编号，以及已审核的
APT 归档和 Hermes 镜像的 HTTPS 地址与 SHA-256。工作流使用该次 Linux 回归的工位包和桌面包，
重新验证依赖并生成 `decklab-ubuntu-offline-jammy-amd64` 四件附件。创建标签前，将这次
离线构建的运行编号设置为 `DECKLAB_UBUNTU_OFFLINE_RUN_ID`。发布工作流核对该次构建成功且与
标签提交一致，再将附件和摘要加入草稿。断网实装仍应使用草稿里的实际附件。
草稿校验还会把清单逐一对照本次工位包、桌面包、Hermes 镜像及上游依赖归档。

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
