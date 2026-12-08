# Linux 安装和升级

在连接串口线、刷机线或硬件控制器的控制机上安装 DeckLab。当前完整发行包面向 Ubuntu amd64，内置网页、终端解析器、MCP 运行时、ADB、Fastboot、刷机执行器及 K1/K3 的临时加载材料。DeckLab 自动选用内置 ADB。系统依赖由 apt 解析。控制机无需接入开发板就可以完成安装。

## 安装并打开网页

下载 [Ubuntu amd64 完整安装包](https://github.com/qianqiu-2020/decklab/releases/latest/download/decklab_latest_amd64.deb)，在控制机运行以下命令。内部工位从组织渠道获取同平台完整包。远程桌面、设备助手和图形用例随包安装。外置板控驱动可在「系统配置 → 插件市场」安装。

```sh
sudo apt install ./decklab_latest_amd64.deb
systemctl status decklab decklab-collector
sudo decklab-access
```

`decklab-access` 显示网页入口。如果浏览器也在控制机上，默认地址为 `http://127.0.0.1:8898/`。需要从其他电脑访问时，先在[主机环境变量](../reference/environment.md)里核对监听地址和访问凭据，再使用 DeckLab 生成的分享链接。

要从远程网页安装板控插件或运行图形用例，在「系统配置 → 访问与共享」设置主访问密码，保存并应用。如果当前通过分享链接访问，点击「系统配置」会进入管理登录。也可以直接在工位地址后加 `/manage`，用用户名 `decklab` 和主访问密码登录。工位未设置密码时，可直接从本机地址安装插件或运行用例。

### Ubuntu 22.04 离线安装

系统依赖已经安装时，直接使用同渠道的完整 deb。需要在全新 Ubuntu 22.04 amd64 工位离线安装时，取齐同一版本的完整 deb、离线清单、APT 依赖归档和安装脚本。对照发布渠道的 SHA-256 核对每份文件，再将四份文件放入断网工位上的同一个目录。

```sh
sh "./decklab-${VERSION}-ubuntu-jammy-amd64-install.sh" --verify-only
sudo sh "./decklab-${VERSION}-ubuntu-jammy-amd64-install.sh"
systemctl status decklab decklab-collector
```

将 `VERSION` 设为介质上的版本号。安装脚本使用介质里的 Ubuntu 依赖。图形用例使用 deb 内置的执行器，调用模型仍需要能访问已配置的模型服务。[离线介质构建](../development/complete-build.md#ubuntu-2204-离线安装介质)

#### 历史分包介质

发布版本提供离线介质时，从同一渠道的版本记录取齐以下文件，连同该渠道发布的校验摘要复制到断网控制机的同一目录。

- `decklab-<版本>-ubuntu-jammy-amd64-install.sh` 是随版本交付的安装脚本。
- `decklab-<版本>-ubuntu-jammy-amd64-offline.json` 记录对应平台、渠道、组件和各文件摘要。
- `decklab-<版本>-ubuntu-jammy-amd64-apt.tar.gz` 提供适用于 Ubuntu Server 22.04 amd64 的 Ubuntu 和 Docker Engine 软件包。
- 同版本、同渠道的 `decklab-station`、`decklab-desktop` 安装包，以及独立的 Hermes Linux amd64 镜像归档。需要 TitanX 时选用带同版本内部 `decklab-titanx` 的离线介质。

先对照正式发布记录核对本目录内每个安装附件的 SHA-256，包括安装脚本。GitHub 版本可执行 `sha256sum --check --ignore-missing SHA256SUMS.txt`，确认上述每个文件都通过。Nexus 版本使用该渠道版本记录中的组件摘要。将下面的版本号换成介质对应版本，然后执行安装。

```sh
VERSION=1.19.117
sh "./decklab-${VERSION}-ubuntu-jammy-amd64-install.sh" --verify-only
sudo sh "./decklab-${VERSION}-ubuntu-jammy-amd64-install.sh"
systemctl status decklab decklab-collector
sudo decklab-access
```

`--verify-only` 可只核对介质和目标系统。安装脚本使用介质锁定的上游依赖版本，再安装工位、桌面，以及内部介质选入的 TitanX。目标系统应与介质的 Jammy amd64 依赖组合匹配。已有系统软件包与介质版本冲突时，先核对当前已安装版本和发布记录。

管理员需为运行 `decklab-agent-runner.service` 的 `decklab` 账号明确配置所选 Docker 引擎的访问权限。Docker 组、套接字权限和 systemd 设置由管理员管理。引擎和权限已经就绪时，可以给安装脚本加 `--import-hermes`。也可以在安装后按设备助手文档使用已校验的归档导入同一引擎。模型调用仍需访问已配置的模型服务。[历史离线镜像构建](../development/complete-build.md#独立-hermes-离线镜像)

## 服务与文件

| 位置 | 用途 |
| --- | --- |
| `decklab.service` | 单机的 Web、HTTP API 和 MCP 入口 |
| `decklab-collector.service` | 单机的硬件采集与执行进程 |
| `decklab-agent-runner.service` | 在后台运行 Agent 对话和图形用例 |
| `decklab-web.service`、`decklab-backend.service` | [分离部署](../modules/distributed-nodes.md)的互斥角色 |
| `/etc/decklab/decklab.env` | systemd 加载的主机启动配置 |
| `/etc/decklab/visual-cases.json` | 随图形用例包安装的目录，由 dpkg 管理本地修改 |
| `/usr/lib/decklab/` | 包管理器安装的程序、静态资源和支持文件 |
| `/data/decklab-data/` | 默认运行目录，含设备库、日志、任务和镜像缓存 |
| `/usr/share/doc/decklab/` | 按模块安装的操作指南及示例 |

采集服务通过控制机的串口权限组访问设备。Linux 串口探测通常从 `/dev/serial/by-path` 枚举物理端口。读取失败时先核对设备节点、用户组和已有串口读者，再检查板端波特率。[串口与 SSH](../modules/serial-and-ssh.md)

## Upgrade an existing installation

将新版 Debian 包安装到原控制机。安装器比较采集器的构建指纹。只更新网页或 Web 接口时，Web 重启，采集器与 Agent 执行服务继续运行。首次从 Web 内执行迁移到独立服务，先等正在执行的 Agent 对话和图形用例结束。更新宿主 Agent 执行服务的程序时，可在其任务结束后重启 `decklab-agent-runner.service` 加载新版。采集器或它依赖的共享代码发生变化时，先结束或暂停刷机、老化等硬件任务，保存原任务记录后再升级。

已运行的 TitanX Edge 在安装期间继续处理现有作业。更新 Edge 本身时，等工位作业结束后再重启 `decklab-titanx.service` 加载新程序。

内部完整版移除随包提供的 TitanX 时，升级程序先核对已安装执行器的文件摘要，再保留该版本的执行器和原工位配置。全新安装按需配置 TitanX。

Ubuntu 单机安装使用默认采集器套接字时，从控制机本机打开 DeckLab 网页，例如 `http://127.0.0.1:8898/`。点击顶部的版本号，查看发布说明，点「立即更新」。系统服务会下载并校验 Debian 包，确认控制机空闲后安装。页面会提示安装结果，服务恢复后可刷新页面。

远程访问、分离部署或自定义采集器套接字时，网页提供安装包下载和命令。控制机运行 `sudo decklab-update <版本号>` 即可升级。网页和命令都使用安装包配置的更新源，核对 SHA-256、包名、版本和架构。单包更新由 APT 从控制机现有的软件源补齐所需依赖。仅检查更新可运行 `decklab-update`，无需 sudo。网页安装失败时可用 `journalctl -u 'decklab-update@*.service' -b` 查看系统日志。

### 安装可选的 TitanX 组件

内部轻量工位可以在「用例库 → TitanX」选择安装同版组件，也可在控制机运行 `sudo decklab-update --install-titanx`。完整内部安装包可以随包提供 TitanX。安装或更新组件时，TitanX 工位配置、节点凭据和执行历史留在原数据目录。

从已内置 TitanX 的旧轻量工位升级时，网页更新会先核对同渠道的新版 `decklab-titanx` 和工位包。如果离线升级，在同一次 `dpkg -i` 中先列出同版 `decklab-titanx`，再列出 `decklab-station` 和已经安装的桌面组件。缺少同版组件时，安装器会保留原版本并提示缺项。

### 独立更新网页资源与服务

在控制机本机网页点击顶部版本号。发布渠道提供与当前工位匹配的组件时，选择「仅更新网页」。网页恢复后可刷新。也可以在控制机运行 `sudo decklab-web-update --version <组件版本>`。使用离线文件时运行 `sudo decklab-web-update --archive <ZIP 路径> --sha256 <发布摘要>`。工具核对工位版本、发布渠道、采集器和 Agent 的构建指纹及每份文件的摘要。

组件可包含 HTML、样式、浏览器脚本及 Web 服务代码。代码组件需要已安装支持独立更新的 `decklab-web`。工具重启网页服务，并通过 `/healthz` 和实际首页核对生效的代码及资源摘要。采集器和 Agent 服务继续执行任务。浏览器重新连接后可查看原任务进度与日志。启用失败时工具恢复上一组件。需要手动恢复时，可在控制机本机网页的更新窗口选择「回滚网页」，或运行 `sudo decklab-web-update --rollback`。`decklab-web-update --status` 显示已选和上一组件的摘要。整站升级后，网页只加载与该站版本匹配的组件。

新版工位安装包声明支持独立更新 MCP 工具后，带 Web 服务代码的更新组件会同时切换内置 Go 网关使用的工具实现。回滚时恢复同一版本的网页和工具目录。旧工位先升级整站包，再接收包含 MCP 工具的 Web 组件。

从旧包更名升级时，apt 用 `decklab` 替换旧包。安装脚本沿用原服务账户的数字标识，将已有环境变量转换成 `DECKLAB_*`。默认数据目录迁移后留有旧路径别名供历史任务引用，自定义数据位置按原配置使用。Web 和硬件后端分离的部署应在各自节点上升级，随后核对 HTTPS 后端状态。

升级后依次检查服务状态、`decklab-access` 的 URL、已知板卡和一份历史归档。若服务启动失败，查看 `journalctl -u decklab -u decklab-collector -b`，确认端口占用、数据目录权限和配置是否匹配。安装或卸载不会自动清理操作员的运行数据。[存储升级与恢复](storage-upgrades.md)
