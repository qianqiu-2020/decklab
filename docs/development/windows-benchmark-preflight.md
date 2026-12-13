# Windows 冷装前检查

在一次性 Windows x64 基准虚拟机内，以将要安装 DeckLab 的用户运行 64 位 PowerShell。给 `tools/benchmark_windows_preflight.ps1` 的 `-ExpectedVM` 传入预先选定的计算机名。若快照固定了硬件型号，也可以传入 `-ExpectedModel` 指定完整型号。脚本核对 `Win32_ComputerSystem` 报告的计算机名、制造商及虚拟机型号。通过后输出一行 JSON，包含 `name`、`manufacturer`、`model`，可随安装基准保存。

检查会读取下列信息。

- 当前用户、整机和已加载的本地、域及 Entra 用户配置单元下的 32/64 位卸载登记。按 Inno Setup 的固定应用 ID 或产品显示名识别已有安装。
- 正在运行的 DeckLab 可执行文件、已注册的服务及计划任务。服务启动路径和任务动作指向 DeckLab 程序时，也能识别自行命名的服务或任务。
- 已挂载的本地固定盘和可移动盘根目录、常用应用与用户安装位置，包括 `decklab-installed` 和旧版的 `seriald-installed`。名为 DeckLab 或 seriald 的目录同时含有原生入口 `native/mcp-gateway/windows_station_windows.go` 和安装脚本 `packaging/decklab-windows.iss` 时，脚本会将它视为源码目录。目录中若有 `decklab.exe`、`seriald.exe` 或 `data`，检查仍会失败。用户数据目录在卸载后可能仍然存在。

遇到已有安装、运行数据或无法读取的检查项，脚本报错退出，供驱动保留失败原因。用选定的干净虚拟机快照开始下一次测量。此检查范围是可见的注册信息、活动和常见路径，其他用户未加载的配置、任意位置未登记的便携安装以及文件缓存的初始状态，仍需由快照来源确认。
