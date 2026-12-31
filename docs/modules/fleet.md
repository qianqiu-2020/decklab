# 中心调度与工位共享

个人电脑上的 DeckLab 可以单独使用。团队需要共用板卡或机柜服务器时，可以在
Kubernetes 集群中部署中心。工位主动连接中心，项目通过中心的网页、HTTP API 或 MCP 申请资源。

### 中心服务实现

Go 中心在 `native/fleet-center/`。它使用 Go HTTP 服务、MCP Go SDK 和现有 SQLite
数据库，保留注册、工位同步、调度与操作回执的协议。Go 以 SQLite 的 WAL 模式存储数据，
备份运行中的中心时使用 SQLite 的备份接口，备份会包含尚未合并的事务。
原生工位通过 `native/mcp-gateway/internal/stationfleet/` 同步资源和分配，板卡操作仍经过工位的占用和任务接口。中心和工位分别交付。工位的网页、采集和 Agent 在同一台主机随包更新。

工位主动向中心发出 `GET /api/fleet/work`，请求最多等待 20 秒。中心保存新分配或命令后立即唤醒工位，
工位通过原 `/api/fleet/sync` 获取操作并提交回执。连接断开后仍以数据库里的命令编号和状态为准。
空闲工位约每 20 秒上报一次清单，旧中心的轮询间隔为 5 秒。中心超过 90 秒未收到同步时将工位标为离线。

工位只共享当前确认在线的板卡。板卡断开后，下次上报从清单中移除它，已建立的租约和回执仍保留。
在线但已占用的板卡继续上报，中心暂不接受它的新分配。资源页面也会隐藏旧工位上报的历史连接。

同一板号换到另一工位时，中心采用最近一次确认板卡在线的工位。如果两个工位在 60 秒内交替确认同一板号，
中心显示「疑似板号重复」并暂停该板号的新分配及直连维护。请在两个工位核对实板序列号，确认两块板确实重号后再修改。
旧版工位的「可分配」状态或已连接串口均可证明板卡在线。

中心网页用 `GET /api/fleet/events?after=<revision>` 等待项目状态变化，读取分配列表和回执后保存更新位置。
短暂断线或重启中心后，网页用上次的位置继续等待，按原分配和操作编号查询当前记录。

通过 HTTPS 登录中心网页后，浏览器在八小时内可刷新页面并继续使用同一项目。中心保存可撤销的会话，
浏览器用受保护的 Cookie 恢复登录。退出项目或撤销原项目令牌后，该会话失效。CI 和 MCP 继续使用项目令牌。

```sh
docker build -f packaging/kubernetes/fleet-center/Dockerfile -t decklab-center:local .
docker run --rm decklab-center:local --version
python3 tools/benchmark_fleet_center.py
```

### 从中心维护单块板卡

Go 中心通过 `--maintenance-signing-key` 或 `DECKLAB_MAINTENANCE_SIGNING_KEY` 指定
专用的 Ed25519 PEM 私钥。可以用 `openssl genpkey -algorithm ED25519` 生成，部署时
把密钥作为 Kubernetes Secret 只读挂载给中心。中心需要通过 HTTPS 提供此功能。

中心管理员先为工位登记其 HTTPS 域名。工位管理员在「系统配置 → 资源共享」勾选板卡，
在同一行选择「维护者」或「仅调度」。新勾选的板卡默认使用维护者权限，已有共享沿用原权限。
如果开启自动共享，以后新增的板卡会加入调度，可在列表中为它开放维护权限。
项目用户在申请分配后点击「打开工位 DeckLab」，直接进入授权板卡，在工位查看实时终端和执行维护。
Agent 用本次分配取得工位 MCP 地址和单板令牌，直接调用工位。两条通路使用同一租约，
工位每次写入前向中心确认分配仍有效，然后用原租约和实际操作者身份提交。
中心网页显示申请状态和操作回执，续租和释放也在中心办理。
CI 使用中心 HTTP API 申请资源、提交操作、读取回执并释放资源，中心可把操作转发给无法从 CI 直连的工位。
旧工位及未提供直连的分配仍可从中心网页转发操作。
工位在兑换时检查当前板卡身份和工位设置。票据两分钟内只能兑换一次。取得的工位权限
有效十五分钟，范围为该板卡，工位暂停共享或撤销该板的维护许可后即失效。

通过中心 MCP 调用 `request_maintenance_access` 也可获取票据。选择 `mcp` 用途后，
填入已分配的 `allocation_id` 以使用本次租约，
向响应中的工位 HTTPS 地址提交 `POST /fleet-maintenance`，JSON 包含 `ticket` 和
`purpose: "mcp"`，再用返回的 URL 和令牌访问工位 MCP。网页票据通过浏览器页内片段传递，
兑换完成后建立工位网页会话，并跳转到该板卡。

板卡维护者可在网页和 MCP 上修改授权板卡的显示名称，也可给已有的日志文件或启动记录设置别名。改名时须核对该板的当前连接。操作记录保留发起者，可按原板卡身份查阅。

板卡维护者可在刷机工作区打开自己为授权板卡上传或下载的镜像。网页和 MCP 都能读取相对文件路径、编辑文本、上传替换文件及选择分区表。修改会生成新的镜像编号，沿用原授权并保留原镜像。工位管理员可浏览控制机本地目录。

板卡维护者可在工位的「用例库 → 图形用例」运行已保存的用例，查看同一块板的运行进度、步骤回执和原始截图。MCP 提供同一目录、运行状态、历史和回放。登录用例仍要求工位管理员在该板的专用账号中允许远程执行。用例定义和专用账号由工位管理员管理。工位独立运行图形执行器时，执行器也会回查授权期限和该板的共享配置。

网页和 MCP 均可旁观已打开的板卡桌面。MCP 调用 `watch_desktop` 时传入这块板的当前连接编号。旁观复用已有桌面，输入权留给原操作者。板卡的桌面接入已勾选「允许 AI」时，维护者也可自动连接，或用 `quick_open_desktop` 打开同一入口，再用 `get_desktop_login_stage` 查询自己打开的首次设置会话。桌面凭据保存在工位。

维护者可通过 MCP 核对该板的 ADB 接线。板卡已接入 TitanX 时，维护者可用工位网页「用例库 → TitanX 团队用例」或 MCP 搜索、运行用例和查看这次运行的单轮记录。网页在提交后打开「运行记录」。工位管理员负责板卡接入和失败用例的关联重试。

Go 工位上的单板维护者可从「用例库 → 本地用例」或 MCP 运行已保存的 Shell 用例，查看这次运行的轮次和串口归档。维护者可查看用例名称、版本和当前测试连接，工位管理员维护命令定义。执行沿用该板的占用和测试连接检查。

## 启动中心

完整镜像带有中心程序和网页。Linux 上可用宿主网络在本机回环地址试用。
数据库目录仅应由运行中心的账号访问。

```sh
center_data="$HOME/.local/share/decklab-fleet"
install -d -m 700 "$center_data"
docker run --rm --network host --user "$(id -u):$(id -g)" \
  --mount "type=bind,source=$center_data,target=/data" \
  decklab-center:local --db /data/center.sqlite3 serve
```

本机在 `http://127.0.0.1:8900/resources` 打开资源页。供其他工位访问时，使用这些客户端
已经信任的 HTTPS 域名。可以在本机回环服务前部署 HTTPS 反向代理，并通过
`--public-origin https://fleet.example.test` 指定外部地址。直接提供 TLS
时使用 `serve --bind 0.0.0.0 --port 8900 --cert /path/to/chain.pem
--key /path/to/private-key.pem --public-origin https://fleet.example.test:8900`。
备份该私有 SQLite 数据库，中心升级时使用原路径。

### 给工位签发 HTTPS 证书

中心可以使用独立的站点签发 CA。中心自己的 HTTPS 证书用于确认中心身份。
工位证书由另一个用途受限的签发者签发，工位在本地生成并保管自己的私钥。
使用已有组织根 CA 签出的中间 CA 时，将中间证书和上级证书链及中间 CA 私钥交给中心。
组织根私钥留在组织的证书系统里。Go 中心直接读取证书链和私钥并完成签发。

中心启动时配置 `--station-ca-chain` 和 `--station-ca-key`，链文件从签发 CA 排到根 CA。
用 `--station-ca-ip-range` 和 `--station-ca-dns-suffix` 限定允许签发的地址范围。
这两个参数均可重复。配合 Kubernetes 使用时，将签发链和签发私钥挂载到只读 Secret。
可使用 `DECKLAB_STATION_CA_CHAIN`、`DECKLAB_STATION_CA_KEY`、
`DECKLAB_STATION_CA_IP_RANGES` 和 `DECKLAB_STATION_CA_DNS_SUFFIXES` 传递同一配置，
多个地址范围或域名后缀用空格分隔。
证书链中的名称约束也会生效。例如 `.stations.example.test` 允许其子域，
像 `pico.stations.example.test`，父域 `stations.example.test` 本身仍在该约束范围之外。

工位注册后，中心管理员先用 `nodes` 查到编号，再为该工位指派实际使用的 IP 或域名。
下面用两个文档示例 IP 代表局域网和另一条可访问通路。工位优先登记管理员配置的对外 HTTPS 地址，
其次用证书中排在最前的域名。证书只有 IP 时使用第一个 IP。

```sh
decklab-center --db "$db" station-certificate-addresses "$node_id" 192.0.2.10 198.51.100.10
```

工位在网页设置选择「由已注册的中心签发」。内部版使用随包配置的中心且证书来源为「自动」时，
注册后即可申请。工位每分钟检查一次，证书在剩余一天时自动续期，活跃连接可以继续使用。
同事从浏览器或 MCP 访问时，要信任签发链的根 CA。填入 IP 时，证书覆盖该 IP，
同一证书可以覆盖工位获分配的局域网和 Tailscale 地址。
取消分配或退休工位后，中心停止为其签发。IP 按实际连接地址重新核验。域名能否提前转交取决于工位能否撤下证书、中心能否核实吊销，以及域名是否属于原自动登记。

#### 签发与吊销

签发 CA 须有证书签发权限。若它还有 `cRLSign` 用途和主体密钥标识，中心默认在公开 HTTPS 地址的 `/api/fleet/station.crl` 提供完整的 DER 吊销列表。可用 `--station-crl-url` 或 `DECKLAB_STATION_CRL_URL` 指定分发地址。自定义地址须指向同一份列表，允许未登录的客户端读取。设为 `off` 则停用。旧 CA 缺少能力时，默认保留原保护期。显式要求不支持的签发配置会导致中心启动失败。

新证书写入分发地址。中心保留每次换发的序列号，吊销时刷新列表。列表最长有效一小时，中心在读取时按半小时周期更新。更新中心时只导入旧数据库中仍可验证的有效签发回执，无法恢复已被旧版覆盖的记录。给新域名签证前，请先验证签发证书、系统时间、分发地址和网络可达性。

`curl --fail --silent --show-error "$origin/api/fleet/station.crl" -o station.crl` 可读取列表。用 `openssl crl -inform DER -in station.crl -CAfile issuer.pem -verify -noout -lastupdate -nextupdate` 校验签名和时间。`issuer.pem` 是签发 CA 公共证书。不要导出私钥。

浏览器和操作系统对吊销的检查与缓存策略不同。工位在申请提前交还前会撤下托管证书、阻止原域名继续访问。若曾把证书复制给代理或其他服务，须先在这些地方撤下。旧浏览器资料中的登录状态和已保存密码也应由原使用者清除。

#### 内部工位首次安装

内部版首次安装时，Windows 选择启动 DeckLab 后会打开浏览器。Ubuntu 从已登录图形桌面的账号通过 sudo 安装时，也会打开浏览器。无图形会话时用安装输出的本机地址。首次设置管理员密码后，页面会打开工位初始化向导。填入唯一工位名称，建议使用姓名拼音。重名可加工位编号。中心从连接确认工位当前 IP，为该地址登记工位并签发证书。中心管理工位域名时，同时分配「工位名.工位区」，例如 `zhangsan.stations.example.test`。工位自动领证，并在证书到期前 24 小时尝试续签。

自动登记和手动登记的工位使用相同的访问规则。首次设置密码或仅在本机监听时，仍使用本机入口。设置管理员密码、启用局域网 HTTPS 且中心证书生效后，从本机 HTTP 入口或证书覆盖的工位 IP 打开首页或登录页，浏览器会自动跳到证书中第一个域名的 HTTPS 地址。证书只有 IP 时，本机入口使用第一个 IP，局域网入口沿用当前访问的 IP。

首次设密后，向导和已打开的本机工作台会等待域名可用并提示切换。后台检查不会跳走。日常重新打开首页或登录页时仍按上述规则跳转。已打开的 HTTPS 页面保持原地址。

中心启用自动登记时，在私有部署配置中填写 `station-self-enroll-project` 和 `station-self-enroll-networks`，并加载现有工位签发 CA。通过 Nginx 等代理接入时，用 `station-self-enroll-proxies` 指定可信代理的实际源 IP。代理必须保留真实客户端地址，并覆盖 `X-Real-IP`。部署可用 Kubernetes 网络策略把中心服务入口限制到对应代理。中心同时核对工位主动连接时使用的本机 IP 和代理确认的地址，二者一致才登记。

如果 VPN 或代理的 TUN 网卡把连接地址改成了 `198.18.0.0/15` 范围内的虚拟地址，工位会使用本机唯一的私有 IPv4 地址申请登记。中心仍核对实际来源和允许的网段。有多个候选地址时，工位不会逐个尝试。若登记失败，请检查到中心的路由、代理和允许的网段，在本机重试即可，无需重新安装。

##### 工位域名和 IP 变化

中心可以直接应答一个工位 DNS 区，例如 `stations.example.test`。记录来自中心数据库：区内每个已分配给在用工位的域名，解析到这台工位已分配的 IP。退休的工位不再解析。启用时在私有部署配置中填写：

- `station-dns-zone`：工位 DNS 区。它必须在 `--station-ca-dns-suffix` 允许的范围内，否则中心拒绝启动。
- `station-dns-nameservers`：在 SOA 和 NS 记录中公布的权威服务器名，多个用空格分隔。
- `public-stations`：设为 `1` 时，中心首页不需要登录就能查看工位列表。默认需要先连接项目。

中心在 `DECKLAB_STATION_DNS_LISTEN` 指定的地址同时监听 UDP 和 TCP，随附的部署清单使用 `0.0.0.0:1053`，Service 以 53 端口转发到这里。命令行可用 `--station-dns-zone`、`--station-dns-listen` 和可重复的 `--station-dns-nameserver` 传递同样的配置。工位地址和未命中应答的 TTL 为 1 秒，域名服务器记录为 60 秒。

组织 DNS 把上级区委派给已有的权威服务器后，在该服务器上把工位区转发到中心的 Service。以 CoreDNS 为例：

```text
stations.example.test:53 {
    errors
    forward . 198.51.100.53
}
```

`forward` 只接受 IP，把示例地址换成中心 Service 的 ClusterIP。需要快速复用工位名时，请为这个区关闭旧记录回放，避免 `serve_stale` 把用户继续引向原工位。中心允许立即重新登记，外层 DNS 和浏览器缓存仍可能延后解析更新。

自动登记的工位从新 IP 连接中心时，只要新 IP 仍在 `station-self-enroll-networks` 内、签发 CA 允许该 IP，并且没有登记在另一台工位名下，中心就在申请证书的同一个事务里更新登记 IP、证书名称和 DNS 记录。工位每分钟检查一次证书，发现名称变化后重新申领。所以 IP 变化后约一分钟内，域名指向新 IP，证书也覆盖新 IP。中心日志记录 `workstation address changed`，包含工位编号和新旧 IP。

旧 IP 不保留，DHCP 可以随时把它分给另一台工位。另一台自动登记的工位从某个 IP 连接中心时，如果这个 IP 还登记在一台已换走、尚未重新连接的自动登记工位名下，中心把它分给当前连接的工位。原工位的域名暂时不解析，原工位下次连接中心时取得新 IP。新 IP 不在允许的网段内，或是管理员为另一台工位指定的地址时，中心拒绝申请，工位网页提示联系中心管理员。

自动登记的工位可以在「工位初始化向导 → 工位访问」中点「修改名称」。使用新版工位和支持吊销的中心时，工位撤下旧证书，中心在同一次提交中修改登记、吊销原域名的有效证书并释放原名及托管域名。另一台工位可立即申请原名。原工位会为新名称领证。若原页面使用旧域名，请从本机或已确认的 HTTPS IP 重新打开，避免将登录信息传给新工位。

##### 重装后用回原工位名

重新安装前请先备份数据并结清分配。也可在「系统配置 → 资源共享」点「退出中心」。正常退出后，工位不再保留活动登记，原任务和历史回执仍可查。重装时在初始化向导填原名，工位会独立生成新身份并换发证书。若已用临时名登记，可直接点「修改名称」改回原名。

带预设中心的新版[Windows 安装器](../operations/install-windows.md#停止恢复和卸载)会在卸载时询问是否退出自动登记。干净重装请选择退出。[Ubuntu 软件包](../operations/install-linux.md)在正常移除且后台已停止时尝试自动退出，需保留登记时可用 `sudo env DECKLAB_KEEP_REGISTRATION=1 apt remove decklab`。正常升级保留登记。使用注册码接入的工位应按原授权处理。

确认 `domain_released=true` 表示中心已释放原托管域名。旧客户端、外部 HTTPS 终止、中心未启用吊销、签发记录不全或签发机构变化时仍可能保留域名至旧证书到期。退出确认后如果只能取回名称，普通自动登记可先用证书覆盖的 HTTPS IP，待中心释放后在下次领证检查中补上域名。管理员另加的别名不会随托管名自动转让。

卸载未确认退出时请保留原数据。离线、手工删除文件或复用同一个 IP 都不能证明原工位已停用。数据已丢失时，请联系管理员[回收登记名](#管理员回收登记名)。

##### 地址与证书维护

启用 DNS 区之前已经自动登记、证书中只有 IP 的工位，会在下一次申请证书时补上「工位名.工位区」。

管理员也可以为自动登记的工位追加其他域名。先用 `nodes` 查到工位编号，保留登记时的 IP：

```sh
decklab-center --db "$db" station-certificate-addresses "$node_id" bench.stations.example.test 192.0.2.10
```

分配列表不含登记 IP 时，中心拒绝这次分配。工位换 IP 时，列表中的登记 IP 替换为新 IP，其余名称保持不变。

用部署文件或手动登记的工位，区内域名同样由中心解析到管理员分配的 IP。这类工位没有经过自动登记的 IP 核对，换 IP 时仍由管理员重新分配地址。

工位使用中心证书时，开机后即使网卡暂时没有拿到 IP，仍会检查和续签证书。已能监听的地址继续提供 HTTPS，其余地址每 15 秒重试一次。初始化向导显示「等待监听」时，可在诊断报告中分别查看等待重试的地址数和中心证书状态。

如果工位永久换了 IP，请同时核对「系统配置 → HTTPS 证书 → HTTPS 监听地址」。明确填写的 IP 不会随网卡变化自动改写。更新固定列表后按提示重启 Web 服务。手动登记的工位还需更新中心分配的 IP 和组织 DNS 中的静态记录。不要为了避开端口冲突把监听范围扩大到所有网卡。

##### 查看工位域名现状

中心网页分为三页：首页 `/` 是工位列表，`/resources` 是资源调度，`/connect` 是接入说明。

工位列表显示每台在用工位的域名、指向的 IP、证书剩余时间和在线状态。工位改名或新增域名后，证书在重新签发前显示「待签发」。在线工位的证书未签发、已过期或没有 IP 时排在最前。域名和 IP 读自中心数据库，与中心的 DNS 应答是同一份数据。这里不检查组织 DNS 的委派是否生效。点击域名会打开工位的 8443 端口，改过 HTTPS 端口的工位请直接输入地址。

默认情况下，列表只显示已连接项目的工位。部署配置 `public-stations`（环境变量 `DECKLAB_PUBLIC_STATIONS=1`，或命令行 `--public-stations`）让首页免登录显示工位 DNS 区内的所有工位，包括其他项目的工位。能访问中心的人都能看到这些工位的名称、域名、IP、在线状态和证书到期时间，所以只在受控的内部网络启用。

##### 用部署文件登记

使用内部部署文件或手动登记的工位仍可按以下方式接入。

先在组织 DNS 中准备工位的地址记录，确认客户端可访问工位的 HTTPS 端口。中心管理员在部署时为每台工位生成独立的一次性文件。域名和 IP 由管理员指定，随登记一起保存，工位随后自动申请证书。

```sh
umask 077
decklab-center --db "$db" invite team --station-name "Firmware bench" \
  --certificate-addresses "firmware-bench.example.test" > fleet-bootstrap.json
```

部署流程把 `fleet-bootstrap.json` 交给对应工位，放在 DeckLab 运行数据目录。Ubuntu 默认在 `/data/decklab-data/`，文件归 `decklab` 所有，权限为 `0600`。Mac 默认在 `~/Library/Application Support/DeckLab/`，文件归运行工位的用户所有，权限为 `0600`。Windows 默认为安装目录下的 `data`，文件只授权给运行 DeckLab 的账号及管理员。设置了 `DECKLAB_BASE` 或使用 `--base` 时，以实际运行数据目录为准。文件包含短期注册码，应在生成后的十五分钟内送达，使用成功后工位会删除它。统一安装包只携带中心地址和信任证书。已登记的工位保留原登记。

首次在本机 `http://127.0.0.1:8898/setup` 设置管理员密码后，页面会打开「工位初始化向导」。Windows 在保存密码前仅监听本机，保存后自动启用已配置的 HTTPS。若配置限定本机访问，直接继续接线即可。

在「工位访问」步骤等待签发。向导会检查浏览器能否通过受信任的 HTTPS 连接到同一个工位，核对成功后会保留本次管理员登录。切换不会延长原会话有效期。

首次设置时默认允许在已验证的域名填写一次密码，等待期随本次管理员会话，退出或网页服务重启后失效。点「切换到工位 HTTPS」，核对域名，点「登录并继续」，在浏览器提示时选择「保存」。也可点「暂不保存，继续使用」。取消勾选或切到 IP 时只保留会话。

中心按最新登记应答域名查询，地址和未命中记录的建议缓存时间均为 1 秒。浏览器和上游 DNS 仍可能保留旧缓存。证书同时包含域名和 IP 时，向导会持续等待域名生效，不会因等待过久切到 IP。证书只有 IP 时可以直接使用。

如果仍停在 HTTP 并显示「已签发」，请检查域名、网络、防火墙和浏览器对组织根证书的信任设置。向导会自动重试，也可以点「重新检查 HTTPS」或先在本机接线。已开始接线、正在改名或从系统配置重新打开向导时，页面会保留当前操作。此时点「打开工位 HTTPS」会另开页面，可能需要登录。

设备列表上方的「接线指引」先展示[四层工位全景](hardware-control.md#四层工位模拟与选线)。可以按装配图打印机架，也可以直接放板接线，选择逐块识别或一次勾选多个串口。USB 串口控制器还有空闲槽位，或工位还没有接入板卡时，这里会突出显示。也可以从「系统配置 → 刷机与接线 → 初始化向导」打开完整向导。

「放板接线」按工位全景从下往上逐层显示接线图，跳过空层。只看日志或登录终端时，展开「手动修改」，在「接线方式」里选「只接日志串口」。这时只显示日志串口的接法和检测到的串口，不需要控制器、控制槽位和刷机 USB。未配置机架且没有控制器时，向导默认显示这种方式，可直接修改板型和接法。

「放板接线」可切换 Pico-ITX、CoM260 Kit 或 K1 MUSE Pi Pro 以及控制槽位。ESP32 控制线的绿线母头在槽位 0 接电源键，在槽位 1 至 3 接复位键。分别点击「控制线」「日志串口」「刷机 USB」查看对应照片和落点。日志串口另用 USB 转串口线。[金属针上的色标](../assets/uart-sockets.png)对应配套串口线的母头。开发板 TX 接转接器 RX（白），RX 接 TX（绿），GND 接 GND（黑）。其他转接线先核对信号标记。开发板单独供电，多出的电源线不接，线头单独绝缘。刷机时对照[整板图](hardware-control.md#刷机-usb-接哪个口)找 USB-C。

面向四槽位控制器的接口时，左上是 Board2，左下是 Board3，右上是 Board0，右下是 Board1。向导的「控制器槽位」会框出当前选择的接口。一根 [ESP32 专用 USB 控制线](hardware-control.md#先认清-esp32-专用控制线)插一个 Board 口，末端的红、白、绿、黑四个母头分别接板端的四个公头。CoM260 Kit 直接插 J14 公针，从 PWR_BTN 端数。

**母头看 ESP32 控制线的颜色，公头看板端焊点。** K3 Pico-ITX 和 K1 MUSE Pi Pro 接板控前，请硬件同事从两个按键各引出两根带公头的线并标好焊点。Board0 用 PWR 和 FDL，Board1–3 用 RST 和 FDL。飞线颜色和摆放顺序都不固定，断电后从公头沿线找到焊点，标好按键名和左右脚再接。

Pico-ITX V1.1 的左右脚以 USB 接口朝下的俯视方向为准。FDL 用右脚接信号、左脚接地，PWR 和 RST 用左脚接信号、右脚接地。断电后复核地脚。ESP32 的绿黑母头接反时，修正后需重新插拔电源。K1 MUSE Pi Pro V1.1 的 FDL 需要隔离常开触点跨接两个焊脚。接线前确认控制线的红白两路对地隔离，白线母头不能接地。K1 的日志串口只接 J24 靠板边的外排。从 USB-C 端跳过两根，第 3、4、5 根依次接转接器 GND、RX、TX。USB-C 刷机口与供电共用。可对照 [Pico-ITX V1.1 硬件设计资料](https://forum.spacemit.com/t/topic/1407)、[CoM260 Kit 硬件指南](https://forum.spacemit.com/t/topic/983) 和 [K1 MUSE Pi Pro 硬件设计资料](https://github.com/spacemit-com/docs-product/blob/main/zh/k1_series/k1_muse_pi_pro/pi_pro_hw.md)。

### 在 Kubernetes 上部署团队中心

仓库的 `packaging/kubernetes/fleet-center/` 提供 Deployment、HTTPS Service、
ConfigMap 和 SQLite 持久卷声明。中心使用单副本及 `Recreate` 更新策略，升级时先退出
原进程，再挂载同一个卷启动新进程。进程以 UID/GID 10001 运行。SQLite 需要可靠的本地
文件锁和同步写入，使用支持这些语义的持久块盘或节点本地卷。节点本地卷应设节点亲和性，
节点失效后从备份恢复。SQLite 数据目录应避开 NFS，副本数保持为 1。

在对应发行版的源码根目录构建中心镜像。团队仓库可在 Kustomize 覆盖里使用镜像摘要。
构建工具链可用 `--build-arg GO_IMAGE=...` 固定为审核过的镜像摘要。

```sh
VERSION=$(python3 -c 'from tools.release_inputs.version import __version__; print(__version__)')
center_image=registry.example.test/decklab/center:$VERSION
docker build -f packaging/kubernetes/fleet-center/Dockerfile -t "$center_image" .
docker run --rm "$center_image" --version
docker push "$center_image"
```

升级前用数据库备份副本验证新旧中心都能读取，记录原镜像摘要和部署配置。升级时保留数据卷、TLS 及工位签发配置。回退前核对当前数据与旧镜像的兼容性。

请用部署版本对应的镜像名替换示例。下面的 Kustomize 覆盖可以放在仓库根下的
`fleet-site/`，按实际地址和存储类调整。没有动态供给时，由集群管理员准备访问模式和
存储类匹配的 PV。单独保留持久卷和数据库备份，便于更换容器或节点后恢复。

```yaml
apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
namespace: decklab-fleet
resources:
  - ../packaging/kubernetes/fleet-center
images:
  - name: decklab-center
    newName: registry.example.test/decklab/center
    newTag: "<已核对的版本号>"
patches:
  - target:
      kind: ConfigMap
      name: decklab-center
    patch: |-
      - op: replace
        path: /data/public-origin
        value: https://fleet.example.test
```

中心以 HTTPS 监听容器端口 8900，ClusterIP Service 提供 443 端口。使用集群现有的
HTTPS 入口向工位开放该 Service，保留外部 `Host`，并为 HTTPS 后端配置 TLS 透传，或让
入口校验后端证书后重新加密。证书由客户端信任的 CA 签发，并覆盖实际使用的域名。
直接在集群中访问中心的客户端也要使用 `public-origin` 配置的 HTTPS 地址。探针使用
`localhost:8900`，并独立于外部 DNS。

```sh
kubectl create namespace decklab-fleet
kubectl -n decklab-fleet create secret tls decklab-center-tls --cert /path/to/chain.pem --key /path/to/private-key.pem
kubectl apply -k fleet-site
kubectl -n decklab-fleet rollout status deployment/decklab-center
curl --fail https://fleet.example.test/healthz
```

部署后通过现有中心 CLI 发放项目凭据和一次性注册码。凭据应保存到目标 CI 的密钥配置，
注册码应通过受控渠道交给工位主人。

```sh
kubectl -n decklab-fleet exec deployment/decklab-center -- \
  decklab-center --db /var/lib/decklab-center/center.sqlite3 project-token team
kubectl -n decklab-fleet exec deployment/decklab-center -- \
  decklab-center --db /var/lib/decklab-center/center.sqlite3 invite team --pool personal
```

更新证书、外部地址或代码后检查 Deployment 重启及探针，工位、租约和操作回执沿用原 SQLite
数据。迁移现有中心时，先停止旧中心，再用 SQLite 备份将数据库放至新卷的
`/var/lib/decklab-center/center.sqlite3`，文件归 UID 10001 读写。原先的工位继续使用相同的
HTTPS 地址时可沿用已登记身份。卸载 Deployment 时保留数据库所在的 PVC。

升级前保留旧镜像或旧代码 ConfigMap，并用备份副本验证新旧版本依次打开同一个 SQLite 数据库。
验证工位恢复同步后，原分配编号、操作回执及已退出的工位状态仍可查。回滚时切回旧代码并沿用原
SQLite 数据库，以保留升级期间写入的记录。若旧版无法读取新版数据库，先确认原操作状态与可恢复
的数据范围，再决定如何恢复备份。

### Linux 单机安装

发布页的 `decklab-center-<版本>-linux-amd64.tar.gz` 包含 Go 中心、网页和 systemd 用户服务。
运行时只需 Linux amd64。升级前停止原中心并备份 SQLite 数据库。现有用户服务沿用原数据库路径，保留节点、租约和回执。

```sh
center_package="./decklab-center-${VERSION:?请先指定已核对的发行版本}-linux-amd64.tar.gz"
install -d -m 700 "$HOME/.local/share/decklab-fleet" "$HOME/.local/lib/decklab-center"
install -d "$HOME/.config/systemd/user"
tar -xzf "$center_package" -C "$HOME/.local/lib/decklab-center"
install -m 644 "$HOME/.local/lib/decklab-center/decklab-center.service" "$HOME/.config/systemd/user/"
systemctl --user daemon-reload
systemctl --user enable --now decklab-center.service
curl --fail http://127.0.0.1:8900/healthz
```

服务监听本机的 8900 端口。需要退出登录后持续运行时，用
`loginctl show-user "$USER" -p Linger` 检查账户，服务器管理员可以用
`loginctl enable-linger 用户名` 启用。通过可信 HTTPS 向团队提供同一中心时，
将反向代理指向该回环服务，并按实际域名在服务的 `ExecStart` 中添加
`--public-origin https://fleet.example.test`。需要签发单板维护权限时，中心须使用 `--cert` 和 `--key` 提供原生 HTTPS，并加载维护票据签名密钥。工位升级与中心升级可以分别进行。

## 预填工位的中心地址

工位管理员可以预填「系统配置 → 资源共享」中的中心地址。Linux 在 `/etc/decklab/decklab.env` 写入以下设置。Ubuntu 工位重启 `decklab.service`。Windows 为运行 DeckLab 的用户或服务设置同名环境变量，CA 路径换成本机绝对路径，重新启动 DeckLab。

```ini
DECKLAB_FLEET_CENTER_URL=https://fleet.example.test:8900
DECKLAB_FLEET_CENTER_CA=/etc/decklab/fleet-ca.pem
```

中心使用系统已经信任的证书时，只填 URL 即可。专用 PEM 文件可包含一个或多个签发机构证书；工位将它们加入访问该中心时的验证范围，匹配 HTTPS 主机名和端口。工位收到中心重定向会停止这次请求。本机调试仍可填回环 HTTP 地址。

已注册工位继续使用自己保存的中心地址。新工位优先使用管理员设置的 URL 和 CA，其次使用安装包的组织默认值。两项均为空时，主人可在网页手填。预填后仍需主人输入工位名称和一次性注册码，再选择共享板卡。

## 注册和使用

1. 中心管理员在同一数据库上运行 `decklab-center --db "$db" invite team --pool personal`。
   每个工位使用各自的注册码。机房节点使用 `--pool rack`，符合条件时调度器优先选用机房资源。
2. 工位主人打开「系统配置 → 资源共享」，输入中心地址、工位名称和一次性注册码。
   先由工位主人在现场核对并确认板卡身份，再在注册成功后的清单中勾选板卡，或者为专用机房选择「共享全部设备」。中心分配不能发起板卡识别。暂停接收新申请后，
   原分配继续执行。已核实的设备身份、当前连接和可执行的操作由本站上报。
   工位主人也可以连接工位的 HTTPS MCP，调用 `enroll_fleet_station` 注册，并用
   `configure_fleet_sharing` 保存共享板卡和暂停状态。先用 `get_fleet_station` 读取当前
   `revision`。保存后等到 `synced_revision` 与新版本一致，再通过中心查看实际可分配的设备。
   资源共享页可见时会自动更新版本与中心同步状态。如果其他客户端更新时页面正在编辑，网页会保留草稿，确认刷新后可基于最新版本重新编辑。
3. 管理员用 `decklab-center --db "$db" project-token team` 签发同一项目的凭据。
   将凭据保存在 CI 的密钥配置或 MCP 客户端凭据栏。远程 Agent 连接
   `https://fleet.example.test/mcp`，通过 `list_resources` 读取实际板型和能力。
4. 通过 `request_allocation` 提交稳定的请求编号、所需能力和租期，例如
   `{"request_id":"pipeline-42-attempt-1","capabilities":["serial","serial-command"],"ttl":300}`。
   当 `get_allocation` 返回 `active` 后，用该分配打开串口终端，或通过 `start_task` 提交 `serial-command` 任务。CI 可以用
   `get_operation` 取回原命令的回执，并按工位原任务编号继续查看结果。结束时调用
   `release_allocation`，核对分配进入 `released`。排队中的申请也可以取消。

中心网页用项目凭据调用 `/api/fleet`。远程客户端连接 `/mcp`。Go 的两种入口调用同一个调度存储。任一入口提交的资源申请和命令，可以用原分配编号或操作编号从另一入口查询。项目访问范围、请求去重和工位回执都由中心统一处理。

中心网页的工位列表、`GET /api/fleet/nodes` 和 MCP 的 `list_nodes` 显示工位随最近一次心跳上报的版本。旧工位仍按原协议同步，页面会显示「版本未上报」。中心按设备能力和占用状态分配资源。

中心串口会话的偏移 0 对应打开会话时的串口位置。读取回执中的 `off` 是下次读取的起点。
工位将打开 ADB 或 SSH 会话记录为与中心操作同号的建连任务。建连期间可以继续同步工位心跳。
回执断线后以原操作编号查询同一个任务，核对板卡和连接后返回原会话编号。
直连维护时在工位 DeckLab 旁观终端。使用中心转发的分配仍可在中心网页选择「打开终端」或「读取终端」成功回执，点「持续旁观」，
即可跟读同一串口、SSH 或 ADB 会话。网页每次只等待一个读取结果，显示最近约 6.5 万个字符。
点「停止旁观」或切到后台会暂停读取，回到同一回执可以接着看。切换分配或退出项目会清空预览。
租期结束后可以查询原任务或关闭终端。重新申请并打开串口会从新的位置开始记录。

有 `serial` 权限的分配仍生效时，可以读取本次分配中已结束任务的串口归档。中心网页在「设备操作」选择「读取任务串口归档」并输入原任务编号。MCP 客户端调用 `read_task_serial_log`，再用 `get_operation` 取回同一份回执。工位从「任务详情」使用的归档读取任务结束前最多五分钟的串口文本。返回 `limited` 时，表示工位对这个时段的归档读取做过截取。有 `next` 时，在下一次调用中原样传入 `cursor`，并使用新的请求编号。中心暂存读回的文本供项目领取，约十五分钟后清理文本并保留操作编号。中心和工位均需支持该操作。

需要刷机时，先申请 `flash` 能力，用 `get_flash_capabilities` 查看分配到的板卡、
镜像和介质。通过 `start_task` 提交 `flash-preview`，从原任务结果核对镜像、分区、
介质与范围，再提交带该计划编号和绑定版本的 `flash`。工位若要求再次选择分区，
从 `get_task` 读取布局摘要，用 `select_flash` 在原任务上预览选择。核对新计划后，
传入它的编号并设置 `preview=false` 继续执行。网页「设备操作」提供对应的预览和确认操作。

分配阶段只授予申请中列出的能力。设备序列号冲突、节点断开、当地用户已占用或节点暂停时，
中心不会给该申请签发新的写入权限。收不到写操作回执时，按原编号核查；
已经下发的操作可能仍在板上执行。确认原操作结束后再释放处于恢复状态的板卡。
分配留下的占用只能由中心处理。工位上的板卡维护者（网页邀请或 Agent 授权）可以恢复其他占用，
但板卡正被分配占用、或原任务属于分配时，工位会拒绝维护者的恢复。
续租回执断线时，工位查询同一占用已经保存的到期时间。读到续租结果后，中心沿用该结果。
到原租期结束时仍未核实，分配进入恢复状态。工位只发送一次续租请求。
CI 读取任务状态或终端输出时，采集器短暂不可用只会结束这次读取。CI 会限次重新读取同一任务
或沿用原终端偏移。租约或设备连接失效仍按原权限规则拒绝读取。
同一硬件若还受外部 BMC 工作台直接控制，该入口的写入需要与工位协调。

管理员可在中心主机上用 `nodes team` 查看已登记但尚未共享板卡的节点，用
`list-tokens team` 列出凭据编号。`revoke-token team TOKEN_ID` 撤销该凭据，
离开团队的工位用 `revoke-node NODE_ID` 注销。若注销时已有无法确认是否执行的写操作，
先在工位核对原任务和板端状态。确认停止后，用
`resolve-allocation ALLOCATION_ID --stopped --reason "核对原任务的记录"` 保存处理依据。

工位主人可以在「系统配置 → 资源共享」点「退出中心」。中心确认该工位的分配已全部结清后，
停止调度它，并删除该工位的共享清单。工位保留已存的任务、日志和操作回执，重新接入需要
重新自动登记或使用新的注册码。系统沿用该工位已有的节点凭据请求中心的 `POST /api/fleet/unenroll`，并核对
回执中的原节点编号后才清除本地登记。中心未部署此接口或暂时无法确认时，本地登记继续保留。
工位 MCP 的 `unenroll_fleet_station` 使用相同的结清和确认流程，参数为观察到的 `revision`。

在开发机运行 `python3 tools/test_fleet_station.py`，用临时 Go 中心和模拟工位检查注册、领用、终端读取、中心重启后查回原任务和释放。可用 `--center-binary` 指定已核对的中心程序。运行 `node tools/demo_smoke.js --fleet-only` 检查浏览器操作。两项测试都使用专用回环夹具，普通演示不能注册。

### 管理员回收登记名

原工位数据已丢失时，先向工位主人确认原安装已经停用。仅在中心主机上运行以下命令。用 `nodes` 核对项目、原节点的 `id`、名称和 `last_seen` 秒数。名称相同的历史节点可能有多个，不能只看名称或 IP。域名区沿用服务的 `DECKLAB_STATION_DNS_ZONE`，若服务使用命令行配置，请传相同的 `--station-dns-zone`。

```sh
decklab-center --db "$db" nodes team
decklab-center --db "$db" reclaim-station-name "$node_id" --project team --name bench-7 --last-seen "$last_seen"
```

默认只预览。核对后使用完全相同的参数加 `--apply`，撤销该离线节点的访问权，移除其共享清单并释放自动登记名。中心拒绝在线、尚未确认离线、心跳已变化、非自动登记或分配未结清的节点。旧身份和历史回执仍可按编号区分，新登记不会继承原权限。

结果中的 `released_at` 是释放时间，`name_available` 表示当前能否自动登记，`domain_reserved_until` 是域名保护截止时间。时间以 Unix 秒计，零表示没有相应时间。回执丢失时用原参数查询，去掉 `--apply`。若已有新工位取得该名称，原释放记录仍在，`name_available` 为假。

单独使用 `revoke-node` 后仍须结清分配，核对原登记后再决定是否释放。中心不会因超时或 DHCP 地址变化自动认定已卸载。

**数据已删除、原登记已回收且域名仍有保护期时**，管理员先确认旧安装和所有代理均已撤下原域名及私钥，再通过可信 HTTPS 下载本中心的最新吊销列表。用原节点、原项目、原名称及原心跳预览域名释放。以下命令仅使用公开签发证书，`DECKLAB_STATION_DNS_ZONE` 和 `DECKLAB_STATION_CA_CHAIN` 应与正在服务的中心一致。

```sh
curl --fail --silent --show-error "$origin/api/fleet/station.crl" -o station.crl
crl_sha=$(sha256sum station.crl | cut -d ' ' -f1)
decklab-center --db "$db" reclaim-station-name "$node_id" --project team --name bench-7 \
  --last-seen "$last_seen" --withdrawn-domain-crl "$crl_sha"
```

`domain_release_ready=true` 表示原登记已退休，域名仍属于该旧登记，签发方、列表摘要、有效期、签名和已知有效序列号均匹配。复核后在同一命令上加 `--apply`。响应丢失时用原预览命令复查 `domain_released`，不要对新节点执行。若列表已更新，请重新下载和核对。旧证书没有分发地址时，发布列表不能改变其内容，必须先确认原私钥已移除。

## 从 CI 验证实板用例

在独立验收项目中登记板卡所在工位和另一在线工位。只共享本次批准的实板，在工位保存一个
会输出串口内容且持续几秒的只读 Shell 用例。记录该用例的 ID 和修订号。CI 只访问中心的
HTTPS 入口。安排在无法直连工位的运行器上，凭据由 CI 以文件方式注入。

```sh
python3 tools/fleet_ci_acceptance.py \
  --origin "$DECKLAB_CENTER_ORIGIN" --token-file "$DECKLAB_PROJECT_TOKEN_FILE" \
  --node "$DECKLAB_BOARD_NODE_ID" --peer "$DECKLAB_PEER_NODE_ID" \
  --serial "$DECKLAB_BOARD_SERIAL" --connection "$DECKLAB_CONNECTION_ID" \
  --model "$DECKLAB_BOARD_MODEL" --case "$DECKLAB_CASE_ID" --revision "$DECKLAB_CASE_REVISION" \
  --run-id "$DECKLAB_CI_REQUEST_ID" --report decklab-ci-receipt.json --run
```

省略 `--run` 可只核对两台在线工位、唯一匹配资源及当前物理连接。执行时脚本申请板卡、
打开共享串口、提交固定修订的用例、在运行中旁观。任务结束后分别核对实时串口和原任务归档中的结果标记，再释放分配。
报告保存任务编号、两种读取得到的字节数和摘要、关闭旁观及分配释放结果。报告省略凭据和串口正文。
中心暂不可达或连接中断时，脚本最多重试六次，退避等待合计约 12 秒，另计连接超时。申请和操作沿用原请求编号。
中心若已登记请求，会返回原分配或操作回执。报告用 `transport_retries` 记录重试次数。授权拒绝、原操作返回失败或
执行结果未知时会保留已知回执供核对。如果报告显示 `recovery_required`，请按原分配、操作和
任务编号核对工位状态，再关闭终端并释放。申请回执丢失且报告还没有分配编号时，可用报告中的
`allocation_request`、原板型、能力和租期获取同一分配。
