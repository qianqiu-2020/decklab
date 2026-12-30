# DeckLab 技术文档

初次配置时，从控制机的操作系统选择安装说明。排查设备或开发集成时，按负责该操作的模块查找。

## 安装与维护

- [第一次用 DeckLab 看串口日志](operations/first-run.md)从打开网页到看到第一行输出，附常见问题和处理方法。[English quick start](operations/first-run.en.md)
- [Linux 安装和升级](operations/install-linux.md)介绍 Ubuntu 和 Arch Linux 软件包、systemd 服务、日志位置和数据保留。
- [Windows 安装和升级](operations/install-windows.md)介绍安装器、USB 驱动、启动方式和局域网访问。
- [macOS 安装和升级（Apple 芯片）](operations/install-macos.md)介绍完整包下载和安装、登录时自动启动、便携试用和串口排查。
- [日志和归档](operations/log-operations.md)说明如何定位串口日志、检查采集和设置保留时间。
- [数据库升级和备份](operations/storage-upgrades.md)说明迁移触发时机、备份位置和恢复步骤。

## 功能模块

| 模块 | 负责的工作 |
| --- | --- |
| [整体架构](modules/architecture.md) | 浏览器、Web 服务、硬件后端和后台任务之间的边界 |
| [设备身份](modules/device-identity.md) · [硬件控制](modules/hardware-control.md) | 串口、USB、板卡序列号、复位槽位和换板 |
| [自制串口驱动](operations/serial-drivers.md) | 用 JSON 配置板控、继电器或仪表，模拟收发再接线 |
| [串口与 SSH](modules/serial-and-ssh.md) · [终端协调](modules/console-transactions.md) | 日志、终端尺寸、输入权、探测和命令执行 |
| [ADB](modules/adb.md) · [远程桌面](modules/remote-desktop.md) | USB 调试和图形会话，包括身份匹配与连接诊断 |
| [镜像商店](modules/image-store.md) · [刷机](modules/flashing.md) · [内存启动](modules/ram-boot.md) | 镜像缓存、仅接 USB 刷机、制作启动卡和量产卡、写入范围、进度和临时启动 |
| [文件传输](modules/file-transfer.md) · [任务](modules/tasks.md) | 上传、下载、板间传输及后台执行的结果与恢复 |
| [Agent 接入](modules/agent-access.md) · [MCP](modules/mcp.md) · [平台集成](modules/platform-integration.md) | 授权、工具调用和共享执行记录 |
| [用例与测试计划](modules/case-plans.md) | 编排刷机、系统检查、脚本和桌面 AI，按板查看回执，复用计划 JSON |
| [TitanX 接入](modules/titanx-integration.md) | 接管板卡、创建和发布团队用例、查看执行结果、调试图形测试 |
| [中心调度与工位共享](modules/fleet.md) | 注册工位、选择共享设备、从 CI 或 Agent 申请和释放资源 |

## 接口、开发与发布

- [MCP Tasks 架构和工具策略](development/mcp-tasks.md)、[JSON-RPC 报文](development/mcp-task-rpc.md)和[客户端配置与实测](development/mcp-task-clients.md)说明长任务的接入与复测。
- [环境变量参考](reference/environment.md)和 [HTTP API](reference/http-api.md)列出当前接口。
- [刷机性能](reference/flash-performance.md)、[文件传输性能](reference/transfer-performance.md)及[板卡身份观测](reference/device-identity-observations.md)保留测试条件和结果。
- [完整包构建](development/complete-build.md)、[Windows 依赖审查](development/windows-native-notices.md)和[Windows 重建与旧版库替换](development/windows-rebuild.md)说明依赖与交付材料。
- [发布流程](operations/release.md)和[发布验收](operations/release-acceptance.md)列出出包、核对和发布步骤。
- [开发与回归环境](operations/demo.md)说明如何在不连接实板时验证网页、API 和 MCP。
- [开发贡献](../CONTRIBUTING.md)、[项目安全](../SECURITY.md)、[品牌资源](development/brand-assets.md)、[当前变更](../CHANGELOG.md)、[历史构建记录](history/changelog-archive.md)及[历史维护记录](history/maintenance-notes.md)。
