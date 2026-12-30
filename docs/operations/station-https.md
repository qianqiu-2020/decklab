# 工位固定域名和 HTTPS

工位可以保留本机 `http://localhost:8898`，由组织网关为同事、浏览器和外部 Agent 提供固定的 HTTPS 地址。为每台工位分配一个域名，例如 `station.example.test`。组织管理的 DNS 应将它解析到网关。网关的入口证书需受使用者的系统信任。有非受管手机时，使用手机系统默认信任的证书颁发机构，或在组织受管设备上统一分发企业信任根。

## 内网包的根证书

内网工位安装或升级时，会先查找随包提供的组织根证书。已有相同证书就沿用。请只从组织认可的渠道安装，根证书的信任范围可能包含其他由该机构签发的站点。

| 工位系统 | 缺少证书时 | 未确认时 |
| --- | --- | --- |
| Ubuntu | 安装器写入系统证书目录，再运行 `update-ca-certificates` | 查看安装日志，检查系统证书目录和 `ca-certificates` |
| Arch Linux | pacman 安装经过指纹核对的根证书，由系统钩子更新信任库。卸载时移除包提供的证书文件 | 检查安装日志和 `ca-certificates-utils`，参见 [update-ca-trust](https://man.archlinux.org/man/update-ca-trust.8.en) |
| macOS | 请求在当前用户的登录钥匙串中信任该根的 SSL 用途，并检查信任是否生效 | 在系统窗口确认。取消或超时后，点「重试证书」或从[菜单栏](install-macos.md#用菜单栏管理工位)重试。已有自定义信任规则时请联系管理员 |
| Windows | 先检查域策略、计算机和当前用户的证书。缺少时在交互会话请求安装到当前用户的受信任根证书库 | 若策略禁止或无人登录，请联系 IT 核对下发结果 |

安装器只处理本机。它不会修改浏览器的独立证书库、其他电脑或手机，也不会在卸载时删除可能正由其他应用使用的根证书。社区包不安装组织根证书。日后在网页修改中心地址或收到登记回复，也不会向系统加入新的根证书。

工位显示「已登记」后，若仍留在本机地址，请查看「HTTPS 访问」。显示「仅限本机」时，在「系统配置 → 访问与共享 → 网页登录」核对监听地址。若显示域名，先在这台设备的浏览器打开该地址，核对域名和证书链。更改信任后可能需要重启浏览器。在首次设置向导中可点「重新检查 HTTPS」。证书未受信任时可继续从本机接线，勿忽略浏览器的证书警告。

## 本机 HTTP 与对外 HTTPS 分开监听

工位上的网页和采集器在同一台机器上运行。对外网关仅转发请求。可让同一个 Web 进程把 HTTP 绑定在回环地址，把 HTTPS 绑定在工位的一个网卡地址。两个入口共用同一份板卡、日志、设置、分享令牌及撤销记录，MCP 继续访问同一个采集器。已有安装保持原监听方式，管理员可以选择切换。

先检查现有用户是否通过局域网 IP 直接访问 HTTP。切换后这些用户需要改用通过验收的 HTTPS 地址。先在网页配置主访问凭证，再设置以下启动环境。把示例地址换成本工位分配到的接口 IP。

```ini
DECKLAB_BIND=127.0.0.1
DECKLAB_PORT=8898
DECKLAB_HTTPS_BIND=192.0.2.21
DECKLAB_HTTPS_PORT=8444
```

如果网页曾保存过 HTTP 绑定地址或端口，请同步修改网页设置，已保存的值优先。在 Linux 上应用监听配置时，运行 `sudo systemctl restart decklab`。已运行的采集器可继续写入日志。本机和远程入口使用同一个管理员密码。两种入口持有的同一单板授权会同时撤销。

首次设置时，使用中心托管证书的工位会等待证书生效，再尝试证书中的域名或 IP。待签发、签发失败或证书过期时，向导不会切换到临时自签证书。独立管理证书的工位会尝试与 HTTPS 监听端口一致的对外地址，未指定时只尝试实际监听的 IPv4 或 IPv6 回环入口。

浏览器必须信任该证书，两个入口还须由同一个 Web 进程直接提供。核对成功时，向导会保留当前登录，任一入口退出都会结束这次会话。若通过反向代理访问，或使用其他浏览器、设备和普通登录页，请单独登录。

首次从本机设置密码时，默认允许在本次本机管理员会话内首次切换到已验证的工位域名时填入一次。即使先关闭向导，工作台也会在域名就绪后提示切换。点「切换到工位 HTTPS」，核对地址，点「登录并继续」，按浏览器提示保存到该域名。选「暂不保存，继续使用」会跳过此步。切到 IP 时只接续登录。

本机浏览器保存这次输入的密文。随机密钥只在网页服务内存中保留，最长到原管理员会话到期。检查域名、刷新本机页面、切换票据过期都不会消耗首次填写。点击切换后，浏览器须在 30 秒内到达目标工位并完成同源确认。成功接收跳转后，密钥只可领取一次。退出登录或网页服务重启后不能再领取。日常登录和改名不会取回已保存的工位密码。

用管理员密码登录工位网页后，会话从登录成功起有效 48 小时。刷新页面或持续操作不会延长有效期。升级前已有的会话仍按原时间到期，重新登录后使用新时长。主动退出、清除登录 Cookie 或更改管理员密码后，需要重新登录。通过分享链接访问时，有效期由该链接的授权决定。

可以先用工位 IP 检查 8444，再分配外部域名。设置工位对外 HTTPS 地址后，网页使用此地址生成分享和 MCP 链接。核对该接口确实监听、取得可信工位 CA 并检查证书 SAN 包含选用的 IP 或名称。用该 CA 校验上游证书，请求 `/api/access` 时匿名应返回 401，主访问凭证应返回 200。再从入口控制器所在网络复查 TCP、TLS 和 401。通过后绑定获批的工位域名、网关证书、上游 CA 和访问规则，设置工位对外地址，按下文在远端电脑和实体手机验收。已有 HTTPS 端口占用、HTTP 绑定在外网地址或未配置主凭证时，专用监听启动失败，原因记录在 Web 服务日志。

## 远程排查

工位管理员在本机或通过 HTTPS 登录工作台，点右上角的连接状态，打开「运行状态 → 远程排查」。

- **检查工位**。点「复制临时诊断链接」。默认分享版本、运行平台、监听和证书状态、采集器统计，以及最近 20 条任务中最多 5 条失败任务的编号、时间、类型和已知错误码或诊断号。若「终端输入审计」提示目录权限过宽，即使串口日志正常，工位也会阻止输入。诊断摘要只显示故障类别，不包含审计文件或命令内容。
- **排查换板被拦截**。默认报告还列出最多 5 条当前占用资源的任务，待恢复的优先，不限于最近 20 条记录。只显示任务编号、可识别的类型和占用状态。请工位主用户根据编号核对原任务。诊断链接不能释放占用。
- **排查刷机**。勾选「附带刷机或串口日志」，按时间、板号或任务 ID 选中那次刷机或预览。要对照串口时，在「串口日志」选择「整个刷机任务时段」。该选项要求任务已关联一块板，按工位时间精确到秒，跨天也可查看。只接了刷机 USB 时，串口保留「不附带」即可。
- **检查开机前后或其他时段**。在「串口日志」选择板卡或待识别连接，再选归档文件。可单独分享串口，也可和一条刷机任务一起分享。整份归档可能包含当天其他任务，请核对设备和文件。

选好后点「复制含日志的诊断链接」，只发给可信的同事。对方在能访问这台工位 HTTPS 的浏览器中打开原链接即可，不需要登录或安装工具。点「查看刷机日志」或「查看串口日志」可以翻页，点对应的「下载全部」可保存刷机事件（JSONL）或串口文本（LOG）。地址栏会清除链接密钥，重新打开请用完整原链接。链接只读，不能切换到其他任务、打开终端或操作设备。

对照两份日志时，按工位当地时间查找同一秒的记录。刷机事件还会显示毫秒和时区偏移，下载文件保留原始时间戳。若提示较早事件有缺失，下载只包含工位仍保存的记录。

刷机日志可重新读取同一任务的后续事件。串口只包含创建链接时已归档的内容，不包含 SSH 和 ADB 会话。采集器重启或原文件被替换后需要重新分享。系统会隐藏受保护时段和可识别的凭据信息，其他输出仍可能包含敏感内容。

处理完点「停止诊断共享」。同一工位只保留一条有效链接，改范围前先停止共享。重复复制不延长 30 分钟期限。创建链接的会话主动退出、工位地址变化或网页服务重启也会使链接失效。已复制或下载的内容不会被收回。

工位没有可用的对外 HTTPS 地址，或对方遇到 DNS、防火墙、证书问题时，点「复制脱敏报告」，把这份静态信息发给对方。此操作不会创建链接，报告始终不包含日志。

## 与 Tailscale Serve 共用端口

工位的 HTTP 监听所有网卡时，可以在「系统配置 → 访问与共享 → HTTPS 证书」指定 HTTPS 监听地址。填写 `127.0.0.1,192.0.2.21`，把示例中的第二个地址换成工位的局域网 IP。Tailscale Serve 可以在 Tailscale IP 上使用相同的 HTTPS 端口，并转发到本机 `127.0.0.1`。保存后应用 Web 配置，再从局域网和 Tailscale 分别核对域名和证书。局域网 IP 变化时，请同步更新这项配置。

## 配置工位和网关

1. 在 Web 的「系统配置 → 访问与共享 → 网页登录」配置主访问凭证，并把「工位对外地址」设为 `https://station.example.test`。对应的启动变量是 `DECKLAB_PUBLIC_ORIGIN`。应用 Web 配置，检查 `/api/access` 的 `public_origin` 和 `share_host_allowed`，并确认本机 HTTP 仍可访问。
2. 在工位启用原生 HTTPS。让网关用工位证书的 SAN 名称校验上游，例如 `station-node.example.test`。可使用组织颁发的工位证书，或从可信途径取得该工位的公开根证书供网关校验。证书私钥留在工位；部署到网关的是上游的公开 CA 文件。网关按实际工位地址连接，校验时使用证书上的名称。
3. 在已有 Nginx 网关部署 [工位代理配置](../../packaging/nginx/station-https.conf.example)。替换外部域名、上游地址和证书名称以及证书文件路径。配置在 Nginx 的 `http` 级加载。一个网关代理多台工位时，使用同一个 `map`，每台工位各配置一个 `server`。部署前运行 `nginx -t`。配置变更只需重新加载网关，不需要重启工位采集器。

网关保留客户端的 Host 和 Origin，终端流直接转发，并向工位传递桌面 WebSocket 升级。浏览器和网关分别验证自己连接的一段证书。代理请求带有固定的转发标头，工位继续只允许通过本机直连打开安装器。

如果 Nginx 和 DeckLab 在同一台工位上，且由 Nginx 终止 HTTPS，可将工位对外地址设为该 HTTPS 入口的完整地址（含非默认端口）。在 Nginx 的 HTTPS `location` 中将上游指到 DeckLab 的回环地址，例如 `proxy_pass http://127.0.0.1:8898;`，保留原始 Host 和 Origin，并用 `proxy_set_header X-Forwarded-Proto $scheme;` 覆盖客户端传入的值。HTTP 入口应重定向到 HTTPS。远程管理资源共享时，工位校验主访问密码、配置的对外地址和代理的本机回环连接。提交设置还会校验页面来源。网关与工位分开部署时使用上面的双段 HTTPS 配置。

直连 Nginx 示例和 Ingress 清单关闭该工位的访问日志，避免记录签名分享路径。网关错误日志、WAF 和其他审计层可能仍会记录完整请求。启用分享前，用一次性链接分别验证打开和上游不可达两种情况，确认这些日志未保留签名路径、令牌或认证头。

### 复用已经部署的 Kubernetes 入口

已有 ingress-nginx 的组织可以用[工位路由模板](../../packaging/kubernetes/station-https/ingress-nginx.yaml.example)连到集群之外的工位。每台工位使用自己的域名、Service、EndpointSlice 和上游 CA 引用。入口证书可沿用组织网关已有的同域证书。已有通配 DNS 时，按组织流程分配新的主机名即可，Ingress 仍须配置该主机名和证书。清单中的域名、地址、端口、命名空间、IngressClass 和 Secret 名称都要替换为实际值。[无 selector 的 Kubernetes Service](https://kubernetes.io/docs/concepts/services-networking/service/#services-without-selectors) · [Ingress 上游证书校验](https://kubernetes.github.io/ingress-nginx/user-guide/nginx-configuration/annotations/#backend-certificate-authentication)

以下 Python 工具供管理机从源码目录运行，工位服务无需安装它们。使用[工位路由生成工具](../../tools/render_station_ingress.py)可以从同一组参数生成审批材料。先确认
工位域名归属和入口证书的 Secret。在能连到工位的网关网络运行以下命令。

```sh
python3 tools/render_station_ingress.py \
  --namespace decklab --name decklab-station --public-host station.example.test \
  --upstream-ip 192.0.2.21 --upstream-port 8444 \
  --upstream-name station-node.example.test --upstream-ca station-upstream-ca.pem \
  --entry-secret organization-ingress-tls --output station-route --check-upstream
```

生成目录包含 `ingress.json`、`station.env` 和 `routes.json`。清单只引用现有入口证书，包含一份
只存工位公开 CA 的上游 Secret。将 `station.env` 的单行地址合入原工位配置，或把同一地址填入
网页的「工位对外地址」。`routes.json` 给出浏览器和 MCP 的同源地址。工位 `decklab-access`
按运行中 Web 的同一配置生成浏览器登录链接。工具仅在指定新目录生成材料，不连接 Kubernetes。

`--check-upstream` 要求工位以所选证书和名称建立 TLS，并为匿名访问返回 DeckLab 的认证验证响应。
只有通过才生成材料。若需提前准备，可省略该参数先审阅清单，连通性准备好后仍须通过下面的验收。
获准部署时只应用生成的 `ingress.json`，然后从远端验证外部地址。若更换 IPv4/IPv6 类型，先由网关
管理员规划原 Service 的调整，再重新检查路由和证书。

启用组织路由前，先从工位本机确认 `/api/access` 的 `open_access` 为 `false`。已有局域网代理占用 8443 时，工位可把原生 HTTPS 监听设为 8444。只向网关放行该端口。从 ingress 控制器所在的网络运行[上游验收工具](../../tools/check_station_https.py)。为 `--upstream-ip` 填工位地址，为 `--upstream-name` 填 Ingress 的 `proxy-ssl-name`，为 `--ca-file` 提供配置中 `ca.crt` 的公开 CA。位置参数使用工位对外的完整 HTTPS 地址。

```sh
python3 tools/check_station_https.py https://station.example.test \
  --upstream-ip 192.0.2.21 --upstream-port 8444 \
  --upstream-name station-node.example.test --ca-file station-upstream-ca.pem
```

工具使用指定地址建连，用指定名称验证工位 TLS 证书，然后以对外地址的 Host 请求 `/api/access`。无需访问令牌，成功时记录证书指纹和 `upstream_http_status: 401`。TCP 连接超时时，请网络管理员根据 ingress 控制器的出站地址、工位地址和 8444 端口核对路由和准入规则。收到 `200` 时，检查工位是否已经要求主访问凭证。

将工位公开 CA 证书的 PEM 放进上游 Secret 的 `ca.crt`，保持工位私钥留在工位。工位使用自动签发的本机证书时，应用 HTTPS 设置后可从控制机 `/DeckLab-Root-CA.cer` 导出公开证书，并在网关部署前核对指纹。组织入口的 TLS Secret 使用入口证书链和密钥，沿用网关证书管理流程。

如果工位网络只允许出站，可以部署[每工位只读出站连接器](../../packaging/station-relay/README.md)，或使用组织网关批准的反向通道。每台工位用独立身份发起连接，网关把该连接绑定到对应工位域名和原生 HTTPS 上游。通过该通道复查上游证书、浏览器会话和 MCP。注册中心的登记心跳和任务轮询只处理工位发现和任务分配。

## 在已有集群分阶段开通和回退

拿到工位域名后，可先查询已有 Kubernetes Ingress 的归属。只需指定集群上下文、IngressClass 和域名的主机部分。该查询可在安装工位、申请入口证书或开通上游端口之前运行。

```sh
python3 tools/check_station_ingress_host.py --kube-context "$CONTEXT" \
  --ingress-class nginx --public-host station.example.test
```

`declared-host` 表示所选控制器已有精确域名规则；结果列出命名空间、路径和后端服务。`review-overlap` 列出通配规则、控制器别名、兜底后端或控制器归属未明的规则。两种情况的退出码都是 2。如果归属为调度中心，需先安排首页、API 和 MCP 的路由归属。查询要求有权限列出所有命名空间的 Ingress，失败时退出码为 1。`no-matching-ingress-rule` 对应退出码 0，仅说明本次快照中未找到匹配，正式开通还需核对组织 DNS、控制器附加配置、证书和下游连通性。在实际启用前重新核对。

可以先审阅一个无 selector 的 ClusterIP Service。这个阶段只需工位网卡 IP、计划使用的 HTTPS 端口、命名空间和唯一 Service 名称。生成的对象只包含 IP 地址族和目标端口。已有工位用户可以继续使用原入口。

```sh
python3 tools/render_station_ingress.py --prepare-service \
  --namespace decklab --name station-one --upstream-ip 192.0.2.21 \
  --upstream-port 8444 --output prepare
kubectl --context "$CONTEXT" create --dry-run=client --validate=strict -f prepare/service.json
```

管理员在创建前核对所选名称尚无 Service、同名 Endpoints、带有该 Service 标签的 EndpointSlice，且没有 Ingress 引用了这个后端。使用已获准的集群上下文。获准预置后用 `kubectl --context "$CONTEXT" create -f prepare/service.json`，记录新对象的 UID。此时没有上游地址、入口路由或证书改动。

等工位的认证 HTTPS 可达并获得正式域名和入口证书引用，从网关网络运行上一节的完整命令，用 `--prepared-service prepare/service.json` 配合一个新输出目录替代 `--check-upstream`。生成器会匹配 Service 名称、命名空间、IP 地址族和端口，再实际校验上游证书、名称和匿名 401。生成的 `activate.json` 依次包含该工位专用的上游公开 CA Secret、EndpointSlice 和 Ingress。

若网关容器中只有 curl，可以在管理机运行生成器，在完整命令中增加 `--kube-context "$CONTEXT" --gateway-pod "$GATEWAY_NAMESPACE/$READY_CONTROLLER_POD"`。管理机只读取所选 ingress-nginx Pod 的身份与就绪状态，然后通过 `kubectl exec -i` 调用容器内的 curl。需要读取该 Pod 和执行命令的权限，以及支持导出对端证书的 Linux curl（OpenSSL 后端，7.88 或更新版本）。上游公开 CA 通过标准输入传入，探测只发匿名 GET。它将实际连接固定在所选工位 IP/端口，校验证书名称，并核对目标页面发出的 DeckLab 登录挑战。若 Pod 在探测时被替换或退出就绪，生成器会要求重试。回执保留 Pod UID、Pod/节点 IP 和工位证书指纹。部署有多个提供入口流量的控制器时，请为每个 Ready Pod 分别运行并保留回执。

启用前再核对现场 Service 的 UID、类型 ClusterIP、无 selector、IP 地址族和 HTTPS 端口。确认尚无 Endpoints 或 EndpointSlice 向此 Service 提供后端，然后核对其余新对象名称和所选 IngressClass 的域名、路径归属。以 `kubectl --context "$CONTEXT" create -f activate.json` 创建和记录各新对象的 UID。若操作中途报错，先查询现场对象及 UID，确认本次已创建的对象，再处理缺项。

回退时先撤下本次工位 Ingress，再撤下本次 EndpointSlice 和专用上游 CA Secret。预置的空 Service 可留作后续启用。需要全部撤回时再移除该 Service。并发变更环境中，在 Kubernetes DeleteOptions 的 `preconditions.uid` 指定本次记录的 UID，防止删除同名替代对象。例如，下面的输入使用创建工位 Ingress 时留存的 UID，API 会拒绝删除同名的新对象。组织入口的共享证书、中心 Ingress 和原工位服务继续按各自的变更单管理。

```sh
printf '{"apiVersion":"v1","kind":"DeleteOptions","preconditions":{"uid":"%s"}}' "$CREATED_INGRESS_UID" |
  kubectl --context "$CONTEXT" delete --raw \
    "/apis/networking.k8s.io/v1/namespaces/$NAMESPACE/ingresses/$STATION_NAME" -f -
```

## 从另一台电脑验收

分配入口后，可以先用 `python3 tools/check_station_https.py https://station.example.test --check-origin` 验证证书和工位登录响应。这一步无需凭据。若地址仍通往调度中心，工具会提示核对工位域名。

在已有授权的测试工位创建单板 Agent 授权。在远端电脑准备两个受保护的文本文件，分别存放 Web 主访问凭证和单板 Agent 令牌。运行：

```sh
python3 tools/check_station_https.py https://station.example.test \
  --owner-token-file /path/to/web-owner-token \
  --device-token-file /path/to/board-agent-token --serial EXAMPLE-001
```

工具验证证书链与名称、分享地址、MCP 单板范围、串口 SSE 事件以及远程主访问凭证无法开启本机更新。拒绝探测使用空 JSON，无法选择安装版本。工具先匿名访问 `/api/access` 并核对工位的认证响应，再发送工位凭据。如果进入资源调度中心，先检查网关的域名和路径路由。工具默认使用运行系统的证书库，也可用 `--ca-file` 指定企业 CA。验收记录保留命令输出的工位地址、版本、时间和证书指纹。完成后撤销临时测试授权。

使用出站只读连接器时，在上述命令末尾加 `--read-only-relay`。工具识别中继的 HTTP 403，核对所有 MCP 工具目录页只包含工位只读操作，并检查 MCP 拒绝不含板卡和终端数据的输入请求。单板范围、串口 SSE 和证书检查仍适用。

同一台远端电脑再运行浏览器验收。复制一个确定的历史日志行链接，确认剪贴板能读回该链接。在未登录的另一浏览器中打开，确认直接落在原行，角色符合复制时的选择且不能转授权。撤销邀请后确认原链接和已打开的会话不再提供访问权限。再选「仅复制位置」，在无访问权限的浏览器中登录后确认仍落在原行。打开正在输出的测试板终端，确认页面在同一会话内继续显示新增内容。打开经授权的测试板远程桌面，确认画面和输入正常，并在浏览器 Network 中核对 `/api/desktop/stream` 使用 `wss`、响应为 `101`。

## 用实体手机验收

手机接入访问工位域名所需的组织网络或 VPN。使用手机上的实际浏览器打开工位分享链接，记录手机系统、浏览器版本、是否出现证书提示，以及是否定位到同一页和日志行。再核对复制分享链接、终端新增输出和远程桌面画面。访问凭证和含凭证的分享链接使用原私密渠道，验收记录保留工位域名、时间、日志位置和通过情况。

证书验证失败时先检查远端 DNS、网关入口的证书链及域名 SAN。网关返回 `502` 时检查其上游 TLS 校验错误和工位可达性。如果本机也失败，先从 `http://localhost:8898` 核对工位状态。
