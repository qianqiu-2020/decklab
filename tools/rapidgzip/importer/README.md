# 本地镜像导入组件

## Ubuntu 和 Windows x64

系统配置中开启 rapidgzip 后，工位只在首次导入本地单成员 `.tar.gz` 时使用这两个原生组件。它们和 `decklab-flash` 安装在同一目录。工位沿用原来的任务、缓存和回执格式。URL 极速刷机、设备操作及复用缓存仍交给原来的执行器。

- `decklab-import` 只接受 `prepare-image --request`。从经授权的 goflash 源码编译，复用原来的镜像包校验、展开限额、稀疏文件写入、分区解析和回执检查。Go 的构建覆盖文件只用于此入口，不改动执行器源码。
- `decklab-rapidgzip` 只读标准输入并向标准输出写入握手和解压数据。使用 [rapidgzip 0.16.2](https://github.com/mxmlnkn/rapidgzip/releases/tag/rapidgzip-v0.16.2) 和 ISA-L，6 线程，块大小 1024 KiB。进程启动时先设置 1280 MiB 限额，Linux 限制虚拟地址空间，Windows 限制该进程提交的内存。工位安装无需 Python。

工位启动一次加速前，检查两个组件的 SHA-256、可用内存和并发占用。低于 3 GiB、已有加速任务或组件不可用时使用 pgzip。导入进程也会校验解码器，收到确认内存限额已生效的握手后才交付压缩数据。之后出现错误则结束本次任务，禁止自动重试。取消任务时沿用工位原有的进程组清理。

解压时开启原生 CRC 检查。Go 端读完 tar 结束标记后的剩余数据，独立核对整个解压流的 CRC32 和 gzip 尾部的长度字段。新建的文件达到 32 MiB 时，另一个文件描述符并行回读已写入的部分，按顺序计算 SHA-256。稀疏文件的尾部空洞等到确定最终长度后再读。写入、关闭、回读、长度和文件身份检查全部成功后，才可在最终校验中复用同一哈希状态并计算两种扇区补齐摘要。其他文件保留原先的回读流程。

## 重新构建

一般打包直接使用 `packaging/image-import/` 下的审核件。以下步骤供有对应 goflash 源码授权的组件维护者更新审核件。使用 Linux amd64、Python 3.12、Go 1.26.12、NASM、支持 C++17 的 GCC 和 zlib 开发包。Windows 交叉编译使用 MinGW-w64 的 POSIX 线程版本和目标平台的静态 zlib。各平台的 Go 模块依赖须已缓存。

从 [PyPI 的发布文件](https://pypi.org/project/rapidgzip/0.16.2/#files) 取得 `rapidgzip-0.16.2.tar.gz`。脚本验证 SHA-256 为 `6b16c1db72f97b548b36eb61c95aa2c0099a318609d41c1abc2110393d2dc505`，只读构建清单和源文件。将 `EXECUTOR_SOURCE` 指向匹配随包执行器的授权源码根目录，`ARCHIVE` 指向原始压缩包，`OUTPUT` 指向空的临时目录。

```bash
set -eu
export GOTOOLCHAIN=local
builder=tools/rapidgzip/importer
mkdir -p "$OUTPUT/linux-amd64" "$OUTPUT/windows-amd64"
python3 "$builder/build_decoder.py" "$ARCHIVE" "$OUTPUT/linux-amd64/decklab-rapidgzip"
python3 "$builder/build_importer.py" "$EXECUTOR_SOURCE" "$OUTPUT/linux-amd64"
python3 "$builder/build_decoder.py" "$ARCHIVE" "$OUTPUT/windows-amd64/decklab-rapidgzip.exe" --windows
python3 "$builder/build_importer.py" "$EXECUTOR_SOURCE" "$OUTPUT/windows-amd64" --windows
(cd "$OUTPUT" && sha256sum */decklab-*)
```

复核架构、依赖、许可和摘要后，将四个文件放入 `packaging/image-import/` 对应的平台目录。在仓库根目录更新清单并运行测试。

```bash
manifest=native/mcp-gateway/internal/stationflash/import.sha256
mac_pin=$(grep '  darwin-arm64/decklab-import$' "$manifest") || exit 1
( cd packaging/image-import && sha256sum */decklab-* && printf '%s\n' "$mac_pin" ) > "$manifest.next" && mv "$manifest.next" "$manifest"
PYTHONPATH=tests python3 -m unittest test_image_import
```

在两个平台对照原路径导入同一包，逐文件核对内容和回执。记录首次导入耗时、同时采样的内存峰值、缓存命中、损坏包失败和取消清理。参见[第三方许可](../../../docs/reference/image-import-notices.md)和[性能记录](../../../docs/reference/flash-performance.md)。

## Apple 芯片

Mac 的「加速本地镜像导入」开关默认关闭。组件只接受 `prepare-image`，使用自带的 pgzip，保留 gzip 尾部检查。工位在系统内存压力正常时允许一项导入并行校验。若读到了尚未写完的文件中已提交的部分，成功回执才会带有 `parallel_readback=true`。缓存命中不沿用上次结果。

使用[构建指南](../../../docs/development/complete-build.md)中的社区版执行器源码副本和 Go 1.26.12。两个发行渠道复用同一个导入程序。构建脚本在临时副本中选用不连接 USB 的后端，保留原执行器的 USB 支持。`SOURCE` 指向已应用 macOS 补丁的模块根目录，`COMPONENTS` 指向外部组件目录。在 DeckLab 仓库根目录运行以下命令。

```bash
mkdir -p "$COMPONENTS/darwin-arm64"
python3 tools/rapidgzip/importer/build_importer.py "$SOURCE" "$COMPONENTS/darwin-arm64" --macos
(cd "$COMPONENTS" && shasum -a 256 darwin-arm64/decklab-import)
grep '  darwin-arm64/decklab-import$' native/mcp-gateway/internal/stationflash/import.sha256
```

复核两行摘要相同后再打包。组件升级时独立核对新的 Mac 摘要，保留 x64 的四条记录。用 `tools/check_macos_usb.py` 在 Apple 芯片上验收安装包，脚本会用两平台共用的 `test_image_import.LocalImageImport` 检查缓存、稀疏文件、补齐摘要和损坏包。
