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

仓库以 `main` 为长期分支。GitHub 的 `main` 通过快进更新。已发布版本有自己的标签和附件，后续修订使用新版本号。

## 构建与草稿

推送主分支后，Linux 和 Windows 并行构建，并上传通过验收的包。Linux 在 Ubuntu 22.04 和 24.04 分别验证全新安装和旧版升级。Windows 使用安装器执行安装、升级和卸载，逐文件核对安装结果、USB 驱动材料和第三方声明。

公开版标签流水线从主分支成功的运行中下载同一提交、同一版本的 Linux 和 Windows 完整包、轻量工位包、各自的桌面组件和独立资源中心，核对安装回执和校验清单后创建 Release 草稿。若该提交的工件已过期，在 GitHub Actions 重新运行对应主分支工作流。草稿生成后，下载附件并使用本标签的校验工具核对版本和内容。

```sh
python3 tools/verify_release.py /path/to/draft-assets --version 1.19.0
```

用草稿里的候选包跑完[九项实板回归](release-acceptance.md#每版实板回归)，归档已审阅记录并运行 `tools/check_flash_release.py`。两类检查均通过后，发布负责人才能在 GitHub 将草稿发布并设为 Latest。检查版本化下载及两个固定下载别名，确认它们指向同一发布的包。检查旧版包时使用该标签内的校验工具。

## 本地打包与计时

在同一提交上同时启动两平台构建，记录从首个构建启动到最后一个必需产物准备好的时间。增量计时允许复用已验证的构建依赖和相同输入对应的冻结运行时，实际执行新版本打包。干净构建使用空输出目录并重新冻结运行时。若同时测试需要从空构建环境安装工具链，也记录这段准备时间。

Linux 传 `--local-fast` 使用快速 Debian 压缩。Windows 的 `Build-decklab.cmd` 默认选择快速打包。Python 应用代码、网页资源和文档从本次工作树加入。依赖、导入集合和桌面运行库未变化时，可直接复用 `build/` 中验证过的 Windows 运行时。正式发布另外执行安装和运行检查。两个平台的出包命令、环境要求和输入验证见 [完整包构建](../development/complete-build.md)。单平台构建时间包含同平台的全部交付产物。

## 依赖和许可

应用遵循项目许可证。刷机执行器、板卡加载材料、MCP SDK、远程桌面库和 Windows 驱动分别有独立的来源和许可。默认发布流水线下载固定 SHA-256 的公开输入，用当前提交的材料覆盖允许更新的组件。缺失材料时构建会失败。[第三方声明](../../THIRD_PARTY.md) · [完整包构建](../development/complete-build.md)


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
