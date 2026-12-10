# 工位重构的性能验收

第一阶段以同平台、同渠道上一正式版为基线。对 Windows 和 Ubuntu 分别测试用户从默认安装入口取得的工位。目标是总下载量、从开始下载到用户在网页看见真实板卡输出的时间、从相同起点到 MCP 首次读出该输出的时间，各下降至少 30%。升级后的用户仍能按原方式打开终端、刷机、远程桌面和运行用例。

## 比较安装包

1. 记录两份安装器的文件名、渠道、安装类型、SHA-256、操作系统及初始快照。用当前默认提供的完整安装包与同平台、同渠道上一正式版默认提供的安装包配对。记录桌面是否随包安装、首次打开桌面还需下载多少。轻量调试包可以另测。
2. 在同一台机器恢复相同初始环境，轮换两个版本。保留每轮原始耗时。记录系统和下载缓存、带宽、并行任务、外部依赖是否已经安装。空系统首次安装须计入操作系统依赖的实际下载量。已有相同依赖的工位单独汇报。
3. 客户端在计时前就绪。每轮记录开始下载、完成校验、安装器退出、Web API 读到指定行、浏览器显示该行和 MCP 读出该行的时间。各项均使用本轮下载的起点。核对三端的板卡、归档、字节偏移、非空行文本长度与摘要。可借用已有采集器做只读测量，记录这种部署方式。另测真正冷启动采集器时，须包含首次发现板卡的时间。
4. 统计安装器和所有额外下载的字节，记录安装目录的逻辑大小、实际占用及去重方法。Windows 与 Linux 的内存计数分别报告。保留原有桌面、文件传输、终端与用例能力的功能验证。

Ubuntu 的 `dpkg-deb -f 文件.deb Installed-Size` 返回安装载荷的估计 KiB 数，硬链接共享的数据只计一次。Windows 安装验收回执用 `installer_bytes` 记压缩包大小，用 `manifest_file_bytes` 记清单所列文件的逻辑字节。文件系统实际分配的磁盘块和安装时临时占用应在目标主机另测。

配对的下载与实板归档回执可以交给 `tools/compare_first_install.py`。每项取中位数。`--chromium --require-target` 要求两版的每一轮都有同版本浏览器的可见回执，并要求总下载量、Web API、浏览器和 MCP 四项均达到 30% 的降幅。长期保留的旧版 API 回执可省略 `--chromium`，查看当时实测的三项。抽样环境、额外依赖下载量及默认安装入口应随报告保存。

验证首装时的实板输出，使用 `--physical-uart --require-target --artifacts OLD NEW`。同组使用同一实板、物理串口、平台、渠道、系统初始状态和 Chromium 版本。每次安装由工位采集器独占串口。由板卡的控制台发出本轮唯一的测试标记。回执记录发出前后的设备、进程、连接编号、读句柄数和原始字节偏移，同时核对浏览器的串口实时流与 Streamable HTTP MCP 返回的标记摘要。下载、发出标记和两端读到它的时间使用工位同一单调时钟。此模式比较总下载量、浏览器可见耗时和 MCP 耗时三项，只有实际采集物理串口的回执才能进入该比较。

每侧恢复相同的冷装环境，并从下载开始计时。记录下载校验完成和安装器退出的时刻，分别确认浏览器已开始等待、MCP 已读到当前游标，再由板卡的独立控制通道向串口输出本轮的 `DL-LIVE-` 加 32 位随机十六进制字符。保存发出回执、板号和标记摘要。串口测量端只读。这个指标包含双端就绪后等待同一个标记的时间。

浏览器保留 `expecting` 和 `visible` 原始回执，后者包含渲染器、浏览器版本、设备、连接和实时增量的字节范围。MCP 保留远程 `read_terminal` 的起始游标、后续请求游标、结果偏移、缺口和截断数。两端的标记必须在各自起始游标之后，且在同一原始字节范围内。每轮验证前后串口读者均属于本次安装的采集器。Linux 从宿主进程的实际文件描述符核对字符设备号、排他文件锁和 sysfs 硬件路径。Windows 从原生串口句柄核对 COM 名、硬件设备实例和独占打开模式。保留原始取证记录，比较脚本会检查它们之间的关系。

Windows 工位可用 64 位 Python 调用 `tools/benchmark_windows_uart.py`，在发出标记之前和两端收到它之后各采样一次。给出本轮安装的采集器 PID、工位报告的连接编号，以及已核对的 COM 名和 PnP 实例。工具查找采集器及其子进程的现有读句柄，核对设备映射，并拒绝第二个可读的重复句柄。回执还包含主机启动时间和采集器进程创建时间。运行账号需能查询进程、系统句柄及对应设备。包摘要由下载与安装记录提供，PnP 实例来自现场的独立接线核对。

```powershell
python tools/benchmark_windows_uart.py `
  --com-port $ComPort --pnp-instance $PnpInstance `
  --collector-pid $CollectorPid --connection $ConnectionId --package-sha256 $InstallerSha256
```

Windows 通讯资源按系统约定独占打开。此工具只观察已有句柄并及时释放观察所用的副本，串口采集沿用本轮安装的进程。模拟 COM 的取证回执用于检验工具，实体冷装仍须记录从设备发出的新输出和同一下载起点。[Windows 通讯资源句柄](https://learn.microsoft.com/en-us/windows/win32/devio/communications-resource-handles)

每轮包含阶段时间时，比较工具还会给出下载安装器并校验、执行安装器、从安装完成到各端读出目标行的中位耗时。Ubuntu 的安装阶段包含 APT 下载系统依赖。Windows 的同一阶段记录安装程序耗时。各阶段先逐轮计时，再单独取中位数。

将两个安装器传给 `--artifacts`，即可核对报告与实际准备交付的文件。若完整安装还下载单独的载荷，回执在 `payload_downloads` 中按文件名记录实际传输字节数 `bytes` 和 `sha256`，核对时将载荷放在对应安装器旁。总下载量包含安装器、载荷和系统依赖。即使文件名和版本号相同，重新打包后字节有变化也会提示摘要不符。

```sh
python3 tools/compare_first_install.py samples.json old.deb new.deb \
  --artifacts previous/old.deb candidate/new.deb --chromium --require-target
```

### 在 Ubuntu 重跑归档冷装对照

选择一个能通过 DeckLab 打开的既有串口归档，记下板卡 key、序列号、文件名和非空行的起始字节偏移。准备同一渠道的两个默认安装包。单独测轻量调试包时，在报告中记录该档位。准备一份未安装 DeckLab 的 Ubuntu Docker 镜像，保留 APT 索引、两个版本所需依赖的包缓存，以及拒绝服务自行启动的 `policy-rc.d`。准备镜像时，可把两份 deb 挂载到容器内的 `/inputs`，执行下列命令，再把容器保存为 `decklab-bench-seed`。

```sh
rm -f /etc/apt/apt.conf.d/docker-clean
apt-get update
for pkg in /inputs/*.deb; do
  apt-get --download-only -y install "$pkg"
done
```

冷装测量使用 APT 计划中的 HTTP 软件源地址。每一轮在独立容器中启动只读回环镜像，向空客户端缓存实际传送所需依赖。镜像名称在开始时解析为固定的 Docker 镜像 ID。

要测用户首屏，在运行 Docker 的 Linux 主机上准备 Node.js 22 或更高版本和 Chromium。可以用 `CHROME_BIN` 指定浏览器的可执行文件。先独立核对实板归档中所选行的内容，将该行 UTF-8 文本的 SHA-256 放进 `ARCHIVE_LINE_SHA256`。保留文本里的时间戳和空格，散列时省去行末分隔符。

以下命令轮换安装两个版本各三次，结果写入新的 `samples.json`。每轮在下载安装包之前启动使用全新配置的 Chromium。安装完成后，浏览器打开当轮工位网页的日志分享链接。定位行在两个连续动画帧均处于视口内、未被遮挡，且文本长度与摘要一致时，记录 `start_to_browser_archive_s`。同一轮的 Web API 和 MCP 分别读取这条归档行并核对内容。

```sh
python3 tools/benchmark_linux_install.py previous/old.deb candidate/new.deb \
  --image decklab-bench-seed --edition community --rounds 3 --mbps 100 \
  --backend-url https://station.example.test --token-file /path/to/backend-token \
  --key board-example --serial EXAMPLE-001 --archive serial-20260101.log --offset 256 \
  --chromium --line-sha256 "$ARCHIVE_LINE_SHA256" \
  --output samples.json
```

本地工位可将 `--backend-url` 和 `--token-file` 换为 `--socket /path/to/collector.sock`。HTTPS 私有 CA 可用 `--ca` 指定。基准桥只转发已选板卡身份和固定偏移的一行日志。使用 Chromium 时，网页通过原有的预览入口显示该行。相邻行、翻页和跟随未包含在回执和计时范围内。省略 `--chromium` 后，工具仅向 Web API 与 MCP 提供指定的一行并记录这两个终点的耗时。要比较已有依赖的工位，改用预装了两版所需依赖的同一镜像，添加 `--dependency-state prepared`，并使用另一个输出文件。

用 `compare_first_install.py` 复核完整包和轻量包混合的归档回执时，带上 `--allow-profile-change`。报告分别记录两版的安装档位，同一个版本的每轮实测须采用同一档位。

### 在干净 Windows 虚拟机复测

在已有板卡和归档的 Linux 工位运行只读 HTTPS 桥。准备工位域名的证书和私钥，另用权限受限的文件保存随机测试令牌（至少 32 个字符）。把证书的 CA 和令牌通过已有的受控渠道提供给测试虚机。使用专供验收的网络或隧道，保持正式采集器运行。桥每次核对选定板的连接编号，只返回这块板的身份和已核对的一行输出。默认供 Web API 和 MCP 读取；测试浏览器时，加上 `--allow-preview` 允许网页按预览格式读取同一行。以下示例中的证书需覆盖 `bench-bridge.example.test`。

```sh
python3 tools/benchmark_archive_bridge.py \
  --socket /path/to/collector.sock --bind "$BENCH_BRIDGE_IP" --port 18443 \
  --cert /path/to/bridge.pem --key-file /path/to/bridge-key.pem --token-file /path/to/bridge-token \
  --key board-example --serial EXAMPLE-001 --archive serial-20260101.log --offset 256 \
  --line-sha256 "$ARCHIVE_LINE_SHA256" --allow-preview
```

准备一份空白 Windows x64 测试 VM 快照，保留验收脚本、Python、受信任 CA、令牌文件、安装包和外设驱动状态。浏览器测量再准备 Node.js 22 或更高版本、Edge 或 Chrome。用具备查询所有用户任务和服务权限的 64 位 PowerShell 或终端运行。每次从**同一快照**恢复，显式填写虚机名和快照标识。工具会核对虚机的计算机名和硬件型号，并检查已有安装、服务、进程和计划任务。快照恢复在虚拟化平台执行，其标识由调用者记录。每轮生成新的临时安装目录、Web 端口和访问令牌，使用已安装的 Web 角色访问只读桥。[Windows 预检范围](windows-benchmark-preflight.md)

```powershell
$common = @(
  '--vm-name', 'BENCH-WIN', '--snapshot-id', 'clean-win-x64-01',
  '--edition', 'community', '--round', '1', '--mbps', '100', '--chromium',
  '--bridge-url', 'https://bench-bridge.example.test:18443', '--ca', 'C:\bench\ca.pem',
  '--token-file', 'C:\bench\bridge-token', '--key', 'board-example', '--serial', 'EXAMPLE-001',
  '--archive', 'serial-20260101.log', '--offset', '256', '--line-sha256', $env:ARCHIVE_LINE_SHA256
)
python tools/benchmark_windows_install.py @common `
  --installer C:\bench\release\candidate-setup.exe --sha256 $env:INSTALLER_SHA256 `
  --version $env:INSTALLER_VERSION --output C:\bench-results\candidate-1.json
```

带配套载荷的发行版在同一命令中添加 `--payload C:\bench\release\<发行载荷文件名> --payload-sha256 $env:PAYLOAD_SHA256`。工具按声明的带宽实际传送两个文件，保留发行文件名、逐文件字节数和摘要，并核对安装日志确认安装器采用了相邻载荷。单文件包省略这两个参数。此入口测量完整离线安装包与本地配套载荷，在线引导器自行下载载荷的耗时应单列。

测量时虚机仅需访问只读桥和本机回环。网页、MCP 和可选 Chromium 在同一轮读取已核对的真实日志。安装包及配套载荷均在计时内下载和校验。结果分别记录各终点时间、安装目录中所有常规文件实际分配的磁盘字节以及安装器与载荷传输量。将结果移出虚机，恢复快照，轮换基线与候选顺序、各执行三次。每个结果是一个单元素 JSON 数组。可在控制机上按目录合并，用两版实际的安装器文件名比较。

排查 Windows 冷装耗时时可加 `--phase-receipt`。结果中的 `phase_receipt.elapsed_ns` 使用同一个计时起点，记录下载验证、安装器退出、创建 Web 进程、验证设备及归档、MCP 授权与初始化，以及读取设备和日志的时间点。加 `--chromium` 后还记录既有探测首次连上监听端口、发出导航指令和收到可见行回执的时间。首次连上的时间受探测间隔影响。Chromium 和 MCP 并行，分别用各自的起止点计算时长。比较工具仍使用既有的总耗时字段。

```sh
python3 -c 'import glob,json; print(json.dumps([r for f in sorted(glob.glob("runs/*.json")) for r in json.load(open(f))]))' > samples.json
python3 tools/compare_first_install.py samples.json previous-setup.exe candidate-setup.exe --chromium
```

## 比较运行中的工位

| 工作负载 | 记录的指标 | 同时核对的行为 |
| --- | --- | --- |
| 启动网关并首次读取板卡 | 启动到有效回读的毫秒数，空闲和调用后内存 | 授权范围、板卡身份、连接编号、撤销授权 |
| 4 和 32 个终端同时输出 | 相同数据量的吞吐、每块写入耗时 p50/p95、CPU 秒、解析进程内存 | 两个旁观者看到相同屏幕和游标，各会话的输入和回显相互独立 |
| 首页刷新 4、64 和 256 块板 | 初次显示、静止刷新和单板输出变化的布局耗时、浏览器线程 CPU 与 DOM 改动 | 正文选区、按钮焦点、板卡身份、筛选和排序 |
| 历史日志搜索 | 首次索引、首屏、统计总数各自的耗时；冷、热及常见、稀有关键词分别报告 | 倒序分页、时间区间、Unicode 匹配、字节偏移和分享定位 |
| 远程桌面 | 首个有效画面、输入到结果画面的延迟、CPU 与内存 | RDP、VNC 及 USB 通道，原始截图、坐标、剪贴板和回放 |

判断是否替换解释型模块时，用同一输入和同一正常入口比较原实现和编译实现。保留样本量与原始结果。若轻量引擎减少下载却增加 32 个终端的等待，两个结果都要列出。指标未达标的行保留在报告中，注明其使用的构建和待解决的耗时阶段。

### 重跑终端输出解析基准

在 Linux 上用下列命令测当前安装的解析程序。源代码版本可将 `--source` 改为源码目录。工具并发向解析程序送入每块 4096 字节的模拟串口输出，核对不同会话的最终屏幕标记，并记录工作程序摘要、延迟、CPU 用量和内存。

```sh
python3 tools/benchmark_terminal.py --source /usr/lib/decklab --sessions 4 --rounds 96
python3 tools/benchmark_terminal.py --source /usr/lib/decklab --sessions 32 --rounds 96
```

`p95_feed_ms` 从提交一块输出到解析结果返回。终端输入到真实开发板回显的时间需要另外通过正常 Web 入口测量。脚本在读取两次屏幕快照后再采样一次内存，便于区分输出解析和旁观造成的开销。

Linux 工位可先用本地伪串口复现 Web 输入和回显延迟。工具使用实际安装包的 Web、采集器和 Go 注册库，通过原串口读取通路取得回显，检查每条输入都有持久审计。`--scratch-parent` 指向要测量的磁盘，工具结束后会清理临时数据。该方法用于复现性能，实体板的回显还需另测。

```sh
python3 tools/benchmark_serial_input.py --source /usr/lib/decklab --sessions 4 --rounds 20
python3 tools/benchmark_serial_input.py --source /usr/lib/decklab --sessions 32 --rounds 20
```

### 重跑设备目录基准

在装有 Chromium 和 Node.js 22 或更新版本的开发机运行。两次使用相同浏览器、窗口和模拟数据，以两版源码分别提供页面和样式。

```sh
node tools/benchmark_device_grid.js --source /path/to/baseline --samples 15 --output grid-before.json
node tools/benchmark_device_grid.js --source . --samples 15 --output grid-after.json
node tools/browser_smoke.js --device-grid-only
```

每块模拟板包含最近三行日志和一小时的 CPU、内存、磁盘采样。每轮使用新的响应对象，固定相对时间。计时从响应交给目录开始，到 Chromium 完成强制布局读取为止。结果含每轮耗时、p50/p95、设备卡片增删数及卡片内的 DOM 变更数。交互检查使用正常时钟，验证人在网页里选中的日志、聚焦的按钮和语言切换。

#### 首页框架迁移的浏览器实测

基线为 1.19.113。使用 Chrome 152.0.7977.75、同一台开发机和未限速的本机 HTTP。正常首页对照使用三个演示设备，依次启动全新的浏览器配置并禁用缓存。计时从导航开始，等连续两帧能看到设备后实际点击“历史设备”，核对选中状态与唯一的历史卡片。每版五次，两版交替先后顺序。在含 `decklab_demo.py` 的完整基线和候选源码目录分别执行下列命令即可取得单轮数据。脚本输出浏览器版本、传输字节和操作后主动回收的 JS 堆。

```sh
node tools/demo_smoke.js --measure-homepage /path/to/baseline
node tools/demo_smoke.js --measure-homepage .
```

| 正常首页，五次中位数 | 1.19.113 | Preact 首页 |
| --- | ---: | ---: |
| 从导航到实际筛选成功 | 510.2 ms | 602.8 ms |
| HTML、脚本、样式与图片的响应体合计 | 602,133 B | 611,480 B |
| 操作后页面的已用 JS 堆 | 2,275,612 B | 2,389,792 B |

两版首次可用时间分别分布在 476.3–528.9 ms 和 436.0–755.8 ms。最终组件本组的首次可用中位数慢了 92.6 ms，区间重叠，此前迁移初稿的另一组样本方向相反。传输量统计编码后的响应体，排除业务 API 和协议报头。JS 堆读数排除浏览器原生内存与 GPU 内存。

设备目录在 1440 × 1000 视口比较原生实现、迁移初稿、最终组件三个版本。每版各运行三次 `benchmark_device_grid.js --samples 5`，三轮交错更换运行顺序。在同一场景的十五次原始计时中取中位数。内存是各轮主动回收后的三次中位数。

| 模拟板数 | 首次填充，原生 → 最终组件 | 单板输出变化，原生 → 最终组件 | 已用 JS 堆，原生 → 最终组件 |
| --- | ---: | ---: | ---: |
| 4 | 10.6 → 11.8 ms | 1.5 → 2.0 ms | 1.43 → 1.60 MiB |
| 64 | 110.7 → 86.9 ms | 3.6 → 3.3 ms | 2.55 → 2.89 MiB |
| 256 | 332.0 → 351.7 ms | 10.0 → 9.4 ms | 5.58 → 6.36 MiB |

初稿的设备卡片持有完整设备对象，包括 60 个历史采样。一次轮询带回新观测后，界面未变化的卡片仍保留旧对象。最终组件只接收显示所需字段，在 256 块板时将已用 JS 堆从初稿的 7.49 MiB 降至 6.36 MiB。三轮弱引用核对均确认旧观测已释放。与原生实现相比，大规模首次填充仍多用 19.7 ms，JS 堆多用 0.78 MiB。

### 重跑中央资源调度基准

用 `python3 tools/benchmark_fleet_center.py --output center-heartbeat.json` 测量 Go 中心在多个模拟工位并发发送心跳时的延迟。

下面的小规模示例启动 3 个模拟工位，每个工位共享 2 块板，3 个并发客户端申请并释放 4 份租约。省略规模参数时使用 64 个工位、每个工位 4 块板、8 个并发客户端及 32 份租约。

```sh
python3 tools/build_go_fleet_center.py candidate/decklab-center-linux-amd64.tar.gz
python3 tools/benchmark_fleet.py candidate/decklab-center-linux-amd64.tar.gz \
  --stations 3 --boards-per-station 2 --allocations 4 --clients 3 \
  --output candidate-fleet.json
```

重跑历史基准时也可把归档的独立中心 `.pyz` 作为输入。

每次测量都会在临时目录运行输入包的副本，创建独立 SQLite 数据库，由模拟工位向随机回环端口登记和发送心跳。客户端通过 MCP 申请、查询和释放资源。工具核对每块板只被分配一次、重复请求返回原租约、工位回执与连接匹配、租约从生效到释放、最后所有板卡重新可用。额外的四个并发请求会用两个幂等编号争抢同一块板，核对其中一个排队。按 Ctrl+C 可中止并回收本次中心。

JSON 记录输入包的 SHA-256、各阶段请求数、吞吐量和 p50/p95 延迟。工位领取和释放阶段的一次计数是一台工位完成本轮全部回执。Linux 上另记录可读的中心 CPU 秒数及按共享页分摊的内存 KiB，可用 `--no-process-metrics` 关闭采样。省略 `--output` 时 JSON 写到标准输出。比较多个版本时轮换顺序，每轮另存文件。

### 测量工位常驻开销

`tools/benchmark_station_resident.py` 按 systemd 单元的 cgroup 采样，所以网关、终端解析器、桌面 worker 等子进程都算在内。默认采样 `decklab-collector.service`、`decklab.service` 和 `decklab-agent-runner.service`。只支持 Linux，需要 cgroup v2。

```sh
python3 tools/benchmark_station_resident.py --duration 1800 --interval 10 \
  --label "4 块板空闲" --output resident-baseline.json
```

回执记录已安装的版本、运行时长内的平均 CPU 占用、内存的最小值、中位数和最大值，以及内存趋势（MB/小时）。内存趋势用来发现长时间运行中的缓慢泄漏。采样期间服务重启时，工具不会中断，而是把重启次数记在 `restarts`，把 cgroup 不存在时漏掉的采样次数记在 `missed_samples`。重启本身就是稳定性结果，对比时要一起看。对比两个版本时，接同样的板、跑同样的时长，并记下当时板子的负载情况。

## 不退化门槛

替换实现或调整架构之后，功能、稳定性、体积和性能都不能比上一个正式版差。

- **功能**：`tests/contracts/station-contract.json` 记录了 API 路由、每个 MCP 工具的参数 schema 和注解、主访问工具表，以及每种授权范围和角色看不到的工具。`tests/test_contract_snapshot.py` 把当前代码和快照逐项比较：
  - 新增路由或工具时，用 `python3 tools/contract_snapshot.py --write` 记录。
  - 删除或改名、修改已有工具的参数，或者让某个授权范围看到原来看不到的工具，会被拒绝。确有必要时，先记录决定，再加 `--allow-breaking`。
- **稳定性**：全部测试和实板循环的通过情况不能比上一个正式版差。已知失败的用例单独列出，不能新增。
- **体积**：社区版 deb 和 Windows 安装器都不能比上一个正式版大，每次改动都要说明体积变化来自哪个文件。
- **性能**：用本页的基准工具，在同一台工位、同样的板子上，新旧版本交替各测 5 次，取中位数。任何一项都不能差出噪声范围。超出范围时，先修；修不了的，要逐项列出，并得到维护者的明确同意。
- **切换运行主体**：采集器、Web、桌面 worker 这类改动，先做成新旧两种实现可以切换，并发布一个版本。新实现在实板上达到上面的门槛之后，才改成默认。旧实现保留一个正式版，用作回滚。
