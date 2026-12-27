# 离线准备 Mac 内部更新清单

在独立的私有 Nexus 目录分发 Apple 芯片 Mac 完整包。用相同版本的 DeckLab 源码构建和核对安装包。构建时选择 `--complete --internal`，并用 `--nexus-update-base` 写入该目录。按组织部署要求为下载路径配置访问限制。Mac 客户端使用包内受信任的 HTTPS 源。

与其他平台一起发布时，可用[双渠道发布工具](release.md)的 `--include-macos` 选项，自动在主更新地址下的 `macos/` 目录发布和回读。只需离线准备清单时，从源码仓库根目录运行以下命令。请把示例版本、地址和文件路径替换成实际值。`latest-before.json` 是事先取得并核对的同一 Mac 渠道最新清单。

```sh
version=1.2.3
source=https://updates.example.test/repository/fixtures/macos
archive="/path/to/private/decklab-${version}-macos-arm64-complete.zip"
python3 tools/macos_update_manifest.py generate \
  --archive "$archive" --source "$source" --output /path/to/private/plan \
  --previous /path/to/private/latest-before.json
python3 tools/macos_update_manifest.py verify \
  --archive "$archive" --source "$source" --output /path/to/private/plan \
  --previous /path/to/private/latest-before.json
```

首次为已确认没有发布记录的独立目录准备清单时，用 `--initialize` 替代 `--previous`。可用 `--notes` 指定 UTF-8 发布说明，两次运行应使用同一份说明。生成路径应是不存在的新目录。工具在本地写入同内容的 `latest.json` 与 `v<版本>/release.json`，后者目录还需由发布流程放入核验过的原 ZIP。工具只读本地安装包和历史清单，不连接 Nexus，也不发布。

需要在更新页展示跨版本说明时，运行 `generate` 和 `verify` 时都加 `--changelog /path/to/private/history.md`。该文件应为 UTF-8 Markdown，包含当前版本和希望展示的较早版本标题，例如 `## [1.2.3] - 2026-01-02`。工具沿用既有发布历史格式，从当前版本标题起生成 `v<版本>/changelog.json`，并将文件摘要记入清单。只提交这次发布需要的历史。不提供此参数时仍可生成和复核更新清单。

已包含 Windows 或 Linux 安装包的清单不能用于此流程。候选包必须是当前版本的 Apple 芯片内部完整包，并匹配本次渠道、内置刷机程序和包内文件清单。同版只允许内容一致的复核。清单中的渠道指纹用于核对上次记录，安装包下载地址仍由客户端按其内置配置构造。

正式操作前按组织流程确认访问限制和候选版本。上传后回读版本目录和安装包摘要，再用已读取的渠道版本条件更新 `latest.json`。已经安装的工位会校验原更新源，变更地址或信任配置需要单独验收。
