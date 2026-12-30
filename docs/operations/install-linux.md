# Linux 安装和升级

**只用浏览器访问已有工位？** 在 Arch Linux 等系统上，直接打开同事分享的工位网址即可。若浏览器不信任[组织根证书](station-https.md#内网包的根证书)，请先核对证书来源，再按访问端系统和浏览器的方式安装。Arch Linux 的系统信任库见 [update-ca-trust](https://man.archlinux.org/man/update-ca-trust.8.en)。终端提示 `input audit unavailable` 时，请在接板的工位上[检查审计目录权限](storage-upgrades.md#automatic-upgrade)。

**要在本机接板？** 请选择 [Arch Linux x86_64](#arch-linux-x86_64) 或 [Ubuntu amd64](#安装并打开网页)。两个完整包提供同一套工位程序、网页、MCP、串口、ESP32 板控、ADB 和 K1/K3 刷机组件。安装时可先不接板。

## Arch Linux x86_64

在使用 systemd 的 Arch 电脑上，从原渠道取得完整的 `.pkg.tar.zst` 文件并核对摘要。社区版包名为 `decklab`，内网版为 `decklab-internal`。若只有 Linux 完整 `.deb`，可请打包人员按[构建说明](../development/complete-build.md#arch-linux-x86_64)生成原生包。旧版缺少转换脚本，单独解压会跳过工位服务和设备权限设置。

1. 先用 `sudo pacman -Syu` 更新系统。进入下载目录，输入 `sudo pacman -U ./decklab-` 后按 Tab 补全文件名，确认版本和渠道再安装。需要桌面入口时，可安装 `gjs gtk3 libdbusmenu-glib xdg-utils`。托盘需要桌面面板支持 StatusNotifierItem。
2. 打开 [本机设置页](http://127.0.0.1:8898/setup) 设置管理员密码。以后可从应用菜单打开 **DeckLab**，也可以运行 `decklab-open`。内网版由系统导入[随包根证书](station-https.md#内网包的根证书)。
3. 接入日志串口和 ESP32，在设备列表核对串口输出与控制器，再按实际接线绑定 Board0–3。接上刷机线并让板卡进入下载模式，在「仅接 USB 刷机」核对板号。采集器通过 `uucp` 组访问串口，刷机授权规则限定厂商和 Fastboot 接口。无需用 root 启动工位或给 USB 设备开放全员写权限。

**升级**时用本机网页或 `sudo decklab-update <版本>`。工位从原渠道下载 Linux 完整包，校验后在本机生成原生包，最后用 pacman 安装。也可直接用 `pacman -U` 安装同渠道新版。升级、重装和卸载前会检查工位占用，空闲后才停止服务。升级会短暂中断串口采集。如需更新系统依赖，先单独完成系统更新。

**卸载**前先[备份](storage-upgrades.md)。社区版运行 `sudo pacman -R decklab`，内网版运行 `sudo pacman -R decklab-internal`。默认数据目录 `/data/decklab-data` 会保留。改过配置时请检查 `.pacsave` 并在重装后合并。若内网工位准备重装并沿用原登记，使用 `sudo env DECKLAB_KEEP_REGISTRATION=1 pacman -R decklab-internal`。正常升级无需先卸载。

## 安装并打开网页

以下安装命令适用于 Ubuntu amd64，系统依赖由 apt 解析。

1. 在控制机上从[最新版发布页](https://github.com/qianqiu-2020/decklab/releases/latest)下载 Ubuntu amd64 完整安装包。内部工位从组织渠道获取同平台完整包。
2. 在下载目录打开终端，输入 `sudo apt install ./decklab_` 后按 Tab 补全文件名。若有多个版本，请选中刚下载的 `_amd64.deb`，按回车安装。也可以先把 `VERSION` 设为下载文件中的版本号，再运行下面的命令。

   ```sh
   sudo apt install "./decklab_${VERSION}_amd64.deb"
   ```

3. 首次通过本机桌面终端交互安装、尚未设置管理员密码时，安装器会尝试用当前用户的浏览器打开设置页。如果网页没有打开，或以后想重新进入，按 Super 键搜索 **DeckLab**，也可以在普通用户终端运行 `decklab-open`。升级和无人值守安装不会自动打开网页。
4. **请在控制机上设置管理员密码**。默认地址为 `http://127.0.0.1:8898/setup`。在其他电脑上，`127.0.0.1` 指向那台电脑自己。完成设置后，按[快速开始](first-run.md)接入开发板，打开串口查看输出。

**使用内网包时**，安装和升级会检查系统信任库。如果缺少组织根证书，安装器会将它放到 `/usr/local/share/ca-certificates/` 并刷新系统证书。浏览器仍有警告时见[内网包的根证书](station-https.md#内网包的根证书)。

| 遇到的情况 | 下一步 |
| --- | --- |
| 端口改过，或找不到入口 | 运行 `decklab-open`。它读取正在运行的工位的本机地址，无需 sudo，也不会创建分享链接。没有图形桌面时只打印地址。 |
| 网页打不开，或命令找不到本机地址 | 运行 `systemctl status decklab decklab-collector decklab-agent-runner --no-pager`。刚安装时等服务启动后再试。仅监听某个局域网 IP 时，请先让管理员启用本机回环监听。 |
| 已经设置过密码 | 从应用菜单进入工位首页。升级会沿用原密码，忘记密码时可按[重置步骤](#忘记管理员密码)恢复。 |
| 希望同事访问 | 在「协作与授权」里创建具名邀请，按需分配角色、期限及发放 Agent 授权的权限。请保管好管理员密码。 |

默认监听局域网和本机。完成设置后，管理员可从工位地址登录，在分享页面可用「协作与授权 → 管理员登录」切换身份。`sudo decklab-access` 可能生成临时授权链接，请勿把输出贴到公开日志。

远程桌面、设备助手和图形用例随完整包安装。外置板控驱动可在「系统配置 → 插件」安装。

完整包推荐安装 `pigz`，用于在控制机上加速[内存启动](../modules/ram-boot.md)的根分区压缩。离线安装或跳过推荐依赖时，缺少 `pigz` 也能用 `gzip` 完成准备。以后安装 `pigz`，下次准备时会自动启用。

### 从桌面顶栏进入工位

登录 Ubuntu 桌面后，点击顶栏的 **D**。首次设置还没完成时选「完成首次设置」，以后选「打开工作台」。修改端口后点「刷新状态」。**复制本机地址**会重新核对当前入口，只适合在这台电脑上打开。需要给同事访问时，请在网页中创建邀请。

- 「退出托盘，保留工位」只关闭图标，网页服务、串口采集和任务继续运行。在应用列表中右键点 **DeckLab → 显示托盘图标** 可重新打开。刚升级还没重新登录时也可以用这个入口。
- 不希望登录时显示图标，可在 Ubuntu「启动应用程序」中取消勾选 **DeckLab 托盘**。
- 看不到图标时，请确认桌面已启用 Ubuntu AppIndicators 或兼容的托盘扩展。精简桌面还需要 `gjs`、`gir1.2-gtk-3.0` 和 `gir1.2-dbusmenu-glib-0.4`。这些组件仅供桌面使用，服务器无需安装。
- 也可在本机终端运行 `decklab-open --print-url`，只打印当前地址。若显示「本机地址不可用」，请按上表检查网页服务和监听地址。

### Ubuntu 22.04 离线安装

系统依赖已经安装时，直接使用同渠道的完整 deb。需要在全新 Ubuntu 22.04 amd64 工位离线安装时，取齐同一版本的完整 deb、离线清单、APT 依赖归档和安装脚本。对照发布渠道的 SHA-256 核对每份文件，再将四份文件放入断网工位上的同一个目录。

```sh
sh "./decklab-${VERSION}-ubuntu-jammy-amd64-install.sh" --verify-only
sudo sh "./decklab-${VERSION}-ubuntu-jammy-amd64-install.sh"
systemctl status decklab decklab-collector
```

将 `VERSION` 设为介质上的版本号。安装脚本使用介质里的 Ubuntu 依赖。图形用例使用 deb 内置的执行器，调用模型仍需要能访问已配置的模型服务。[离线介质构建](../development/complete-build.md#ubuntu-2204-离线安装介质)

## 忘记管理员密码

HTTP 和 HTTPS 共用同一个工位管理员密码。若浏览器里仍有已登录的管理员页面，请在「系统配置 → 访问与共享 → 网页登录」填写新的「主访问密码」，点「保存配置」和「重启并应用」，再用新密码登录。

如果所有管理员页面都已退出，请让能在控制机上使用 `sudo` 的管理员操作。先等任务结束，通知其他使用者网页和 MCP 会短暂断开。默认安装只需暂停 Web 服务，采集器可继续记录串口日志。

在控制机终端逐条运行下列命令。确认服务已停止后再重置。第二条命令会要求输入两次新密码，输入时不显示字符。请使用与原密码不同的 12–256 个字符。

```sh
sudo systemctl stop decklab.service
sudo -u decklab decklab-admin reset-password --apply
sudo systemctl start decklab.service
```

安装包的命令会读取 `/etc/decklab/decklab.env` 中的启动目录，兼容只在该文件中设置密码的旧工位。新密码保存在启动目录下的 `web-settings.json`，优先于服务配置中的旧密码。请使用运行服务的账户，避免写入仅 root 能读的设置文件。

若自行指定启动目录，可在 `decklab-admin` 后、`reset-password` 前加 `--base /path/to/launch-directory`，直接使用该目录的设置。省略 `--apply` 可在停服前检查所选目录。

即使取消或重置失败，也请恢复原先运行的服务。若没有看到执行结果，先恢复服务并尝试用新密码登录。成功后，旧密码和原管理员浏览器会话失效，之前用主密码连接的客户端需更新凭据。独立签发的 Agent 授权、具名邀请、设备记录和任务数据保留。请勿删除设置文件或将密码写在命令中。

## 服务与文件

| 位置 | 用途 |
| --- | --- |
| `decklab.service` | 工位的网页、HTTP API 和 MCP 入口 |
| `/run/decklab-web/listener` | 网页服务运行时为本机应用菜单提供的回环地址与端口，不含凭据 |
| `decklab-collector.service` | 同机的串口采集、终端会话和板卡任务 |
| `decklab-agent-runner.service` | 在后台运行 Agent 对话和图形用例 |
| `/etc/decklab/decklab.env` | systemd 加载的主机启动配置 |
| `/etc/decklab/visual-cases.json` | 随包提供时保存图形用例目录，dpkg 管理本地修改 |
| `/usr/lib/decklab/` | 包管理器安装的程序、静态资源和支持文件 |
| `/data/decklab-data/` | 默认运行目录，含设备库、日志、任务和镜像缓存 |
| `/usr/share/doc/decklab/` | 按模块安装的操作指南及示例 |

网页、采集器和 Agent 在同一台工位上分进程运行。浏览器和 MCP 客户端通过工位访问板卡。有多台工位时，可另行部署[资源中心](../modules/fleet.md)进行登记和分配。

采集服务通过控制机的串口权限组访问设备。Linux 串口探测通常从 `/dev/serial/by-path` 枚举物理端口。读取失败时先核对设备节点、用户组和已有串口读者，再检查板端波特率。[串口与 SSH](../modules/serial-and-ssh.md)

## Upgrade an existing installation

下文说明 Ubuntu 软件包的升级和回退。[Arch Linux](#arch-linux-x86_64) 使用 pacman。

升级前核对原安装渠道、数据目录和服务状态。网页、采集器和 Agent 执行服务随同一安装包升级。

安排空闲窗口，等刷机、板测、Agent 对话和图形用例结束，保存任务号并[备份完整运行数据](storage-upgrades.md)。使用原渠道的安装包按上文安装。网页资源、Web 服务和 MCP 随整包切换，工位使用随包资源，忽略旧版缓存。

仅重启 `decklab.service` 时，已在运行的采集器可继续写串口日志。整包升级时，安装器比较采集器的构建指纹。指纹未变、没有待处理的重启且采集器仍在运行时可继续采集。指纹变化会重启采集器，串口采集会短暂中断，终端需要重连。Agent 执行程序变化也可能触发相应服务重启。

内部完整版和独立 TitanX 组件安装时都会比较正在运行的 Edge 和随包程序。个人配置已生效且程序内容相同时保留原进程。程序有变化或旧执行器仍使用实验室配置时，安装器会在后台启动 `decklab-titanx-boards.service`。它会等接入板卡的作业、输入占用、SSH、ADB 和桌面会话结束，再自动重启 Edge。升级后的组件只加载个人配置。[旧工位迁移](../modules/titanx-workbench.md#从旧版升级)不会自动将板卡绑定到其他账号。正常升级无需手动重启。

安装完成后，Edge 可能仍在等待空闲。用 `systemctl status decklab-titanx-boards.service decklab-titanx.service` 查看等待进度和 Edge 最近一次启动时间。无法确认板卡占用时会继续等待。如果本机服务策略禁止切换，或安装器无法核实运行中的程序，安装输出会提示原因，原进程继续运行。

内部完整版移除随包提供的 TitanX 时，升级程序先核对已安装执行器的文件摘要，再保留该版本的执行器和原工位配置。全新安装按需配置 TitanX。

管理员登录后，顶部版本号旁会提示可用的新版本。点击版本号查看从当前版本到目标版本的更新记录。最近三个版本直接显示，其余可展开。升级后在同一浏览器刷新页面，可离线查看自上次访问以来的更新。记录缺失时会提示。

在控制机本机直接打开 `http://127.0.0.1:8898/`，或从本机登录工位自己的 HTTPS 域名或 IP，使用工位管理账号即可一键升级。远程访问和代理转发只能查看更新、下载安装包或复制命令。

标准 Ubuntu 安装包让网页服务以 `decklab` 用户运行。提交升级时，systemd 通过 `decklab-update.socket` 按需启动以 root 运行的更新程序。网页升级无需给个人账号配置免密 sudo，也无需在网页输入系统密码。只有 root 和 `decklab` 组成员能直接连接默认更新套接字。请勿为了使用网页升级把其他用户加入该组。

支持此功能的 `+local.g…` 本地构建也可以从原渠道升级到更高版本的正式整包。安装前会核对完整的本地构建版本。本地构建不能单独安装同版本的可选组件。旧版本若只支持检查，请先手动安装原渠道的新版整包。

工位仍在使用时，可以点「仅准备更新」。系统下载、校验 Debian 包，单包更新还会让 APT 预取所需依赖。准备期间现有连接可继续使用，完成后不会自动安装。工位空闲时点「立即更新」，也可以跳过准备直接更新。系统重新核对发布渠道、校验缓存包并确认空闲，取得切换许可后使用本地包和已缓存的依赖安装。安装成功或准备新版本后会清理旧的已校验更新缓存。请另行保存用于回退的原版安装包。

有任务、终端、远程桌面、输入占用或恢复保留时，先等操作结束。若提示旁有「任务详情」，先核对原任务。关闭更新窗口不会取消已提交的请求。遇到断线，重新打开版本号查看进度，核对回执后再决定是否重试。切换服务时连接可能短暂中断，服务恢复后可刷新页面。

旧版网页更新若提示 `apt-get` 失败，且 APT 日志在对应时刻只有 `Log started`，可能是旧更新器同时禁止了 APT 读取本地安装包。用 `dpkg-query -W decklab` 确认当前版本，检查 `sudo dpkg --audit`。若版本未变、检查无异常且工位空闲，下载并核验原渠道 1.19.226 或更高版本的完整包，在下载目录运行 `sudo apt install ./实际文件名.deb` 覆盖升级一次。无需卸载或删除工位数据。后续可使用网页更新。

远程访问或使用自定义采集器套接字时，请在控制机本机执行升级。将 `VERSION` 设为目标版本，再运行 `sudo decklab-update "$VERSION"`。网页和命令都使用安装包配置的更新源，核对 SHA-256、包名、版本和架构。单包更新由 APT 从控制机现有的软件源补齐所需依赖。仅检查更新可运行 `decklab-update`，无需 sudo。网页更新失败时，先核对失败时间和已安装版本，再查看工位日志。以下命令不会触发安装。

```sh
dpkg-query -W decklab
sudo journalctl -u 'decklab-update@*.service' --since '24 hours ago' -n 100 --no-pager
sudo tail -n 120 /var/log/apt/term.log
sudo dpkg --audit
```

从 1.19.226 发起的更新会在包管理命令异常退出时显示失败阶段、退出码和可识别的原因。旧版升级到此版本时仍由旧程序执行，可能只看到命令失败。若在准备依赖期间失败，APT 的终端日志里可能还没有记录。已有同渠道的目标安装包时，可运行 `apt-get -s --no-remove --no-install-recommends install ./实际文件名.deb` 查看完整包的依赖计划。模拟安装无法检查真实锁竞争或安装脚本。向他人提供日志前请去掉账号、凭据和私有下载地址。

### 安装可选的 TitanX 组件

内部轻量工位可以在「用例库 → TitanX」选择安装同版组件，也可在控制机运行 `sudo decklab-update --install-titanx`。完整内部安装包可以随包提供 TitanX。安装或更新组件时，TitanX 工位配置、节点凭据和执行历史留在原数据目录。

从已内置 TitanX 的旧轻量工位升级时，从网页升级整包时会先核对同渠道的新版 `decklab-titanx` 和工位包。如果离线升级，在同一次 `dpkg -i` 中先列出同版 `decklab-titanx`，再列出 `decklab-station` 和已经安装的桌面组件。缺少同版组件时，安装器会保留原版本并提示缺项。

### 核对与回退

升级后检查服务状态，从应用菜单或运行 `decklab-open` 打开工位。登录后核对版本、已知板卡、新串口输出和一份历史归档。服务启动失败时，查看 `journalctl -u decklab -u decklab-collector -u decklab-agent-runner -b`，确认端口占用、数据目录权限和配置。

采集器因 `station registry unavailable` 退出时，查看日志中的首个失败原因。对于写入超时（`cause=write-timeout`），
可按 `op` 查看操作类型，`queue_ms` 和 `work_ms` 分别是排队和执行耗时。用 `journalctl -k -b` 对照同一时段的磁盘错误。
重启后若串口仍显示待识别，请按[板卡身份与接线](../modules/device-identity.md)核对当前连接，原任务按原编号查结果。
安装版使用 systemd 的 `RuntimeDirectoryPreserve=restart` 在服务重启时保留短期串口记录。
该记录只写入服务专用的内存文件系统。单独停止服务或重启主机后，不能用它恢复板号。

需要回退时，先确认原版支持当前数据库，保留升级后的现场副本。完整包用户可将 `VERSION` 设为已核验的原版本，在空闲窗口用原渠道安装包执行以下操作，确认 APT 给出的包变更后再继续。

```sh
sudo systemctl stop decklab decklab-agent-runner decklab-collector
sudo apt install "./decklab_${VERSION}_amd64.deb"
systemctl status decklab decklab-collector decklab-agent-runner
```

## 卸载和重装

本节适用于 Ubuntu。[Arch Linux](#arch-linux-x86_64) 的卸载命令见上文。

先等任务结束、归还占用并[备份运行目录](storage-upgrades.md)。`sudo apt remove decklab` 保留 `/etc/decklab/decklab.env` 等软件包配置。用 `sudo apt purge decklab` 会清除这些配置。若改过启动目录，先记下位置并备份配置。两种方式都保留运行目录，包括设备库、历史日志、本机密码设置和本地 HTTPS 文件。轻量工位将包名换成 `decklab-station`。

带预设中心的工位包在确认卸载、工位服务停止后，默认尝试退出自动登记。正常升级、在 APT 确认时取消、对已经移除的软件包再执行清除配置，都不会发起退出。通过注册码加入的工位保留登记。若要用原数据恢复原登记，执行 `sudo env DECKLAB_KEEP_REGISTRATION=1 apt remove decklab`。

中心确认退出后，原登记凭据失效，工位保留历史回执。全新安装可在向导中用原名重新登记并申请新证书。若保留了管理员密码，或卸载中途出错且工位已退出中心，登录后打开「系统配置 → 刷机与接线 → 初始化向导」重新登记。

**未确认退出时请勿删除数据**。断网、工位未停止或仍有分配时，软件可以卸载，登记可能仍在。恢复网络后，用原数据重装，恢复原启动目录设置，在「系统配置 → 资源共享」核对原登记后点「退出中心」。也可以在卸载前先运行 `sudo -u decklab decklab-admin leave-center` 预览，工位完全停止后加 `--apply` 退出。

回执中，`retired` 为真表示中心已确认退出本次登记，`domain_released` 为真表示域名也已释放。若只确认退出，无需重复操作。旧版中心或自行维护 HTTPS 证书的工位可能仍需等待域名保护期，期间可先用 HTTPS IP 地址访问。数据已丢失时请联系[中心管理员](../modules/fleet.md)。
