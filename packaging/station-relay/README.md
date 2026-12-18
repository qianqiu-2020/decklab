# 仅允许出站连接的工位

此组件为一台工位提供只读 HTTPS 入口。工位主动连接组织网关，用户以原有 DeckLab 凭证从浏览器看设备、终端、历史日志和桌面，外部 Agent 可通过 Streamable HTTP MCP 读取设备、终端和日志。服务器沿用工位的授权、分享有效期及单板范围。连接器在注册及接受新流之前检查工位的匿名认证挑战，已建立连接每 15 秒复查一次，单次检查另有超时。桌面流要求工位原生支持 `decklab-desktop-view-v1`。同时旁观其他控制者的会话仍使用工位既有预览功能；本入口当前开放只读桌面实时流。

工位执行端只连接配置的本地 HTTPS 监听。MCP 列出并接受 `list_devices`、`read_terminal`、`list_logs`、`read_boot` 和 `read_archive_log`，具体内容按工位原有凭证范围返回。已有的签名分享链接可直接打开，创建分享链接使用工位原生入口。网关独立校验方法与路径，工位转发前再次校验。桌面只传画面、观察确认及保活。网页上依赖写入的按钮会收到拒绝。此组件单独部署，无需添加到 DeckLab 安装包。

新版工位的 `list_devices` 默认返回精简清单。需要详情可指定 `device` 并传 `compact=false`。`list_logs` 默认每类列 10 条，`limit` 可取 1 至 50。需要更早的记录时传入 `offset=next_offset`，用 `compact=false` 取该页完整字段。中继仍只查看当前采集。看归档结尾用 `read_boot` 的 `tail=true, limit=2048`。等实时输出用 `read_terminal`，沿用原 `connection_id` 和上次的 `off`，传入 `offset` 和 `wait_seconds=5`。这些可选参数需中继和工位都支持。旧中继只接受原参数。

## 入口及证书

给这一台工位分配两个专用域名，并确认其路由归属。用户和远程 MCP 使用 `public_host`。工位连接器使用 `connector_host`，此域名要求工位客户端证书。ingress-nginx 按域名执行客户端证书验证。两个域名可以共用覆盖各自 SAN 的组织入口证书。资源调度中心继续使用自己的域名。

在一个单独的私有 overlay 中复制并填写 `overlay.example.json`。两个镜像均填写已推入组织镜像库并审核的 OCI digest。若镜像只支持指定架构，在 overlay 加上 `"node_arch": "amd64"`，并按实际镜像架构替换该值。两个镜像都要支持所选架构。渲染器据此用 `kubernetes.io/arch` 选择节点。镜像覆盖集群使用的架构时可以省略该字段。提前在所选命名空间按下表配置六个现有 Secret。渲染工具仅引用这些名称。私钥交给相应身份的持有者保存。

| 配置项 | 使用者和内容 |
| --- | --- |
| `entry_tls_secret` | Ingress 的 `tls.crt` 与 `tls.key`，浏览器和工位均须信任其签发链。 |
| `reader_ingress_identity` | 浏览器入口访问后端使用的 `tls.crt`、`tls.key`，以及验证后端的 `ca.crt`。 |
| `connector_ingress_identity` | 注册入口访问后端使用的独立客户端证书、密钥和后端 CA，键名同上。 |
| `station_client_ca` | 注册入口验证工位证书的 `ca.crt`，按组织要求配置吊销信息。 |
| `backend_tls_secret` | 工作负载前置 nginx 的 `tls.crt`、`tls.key`，SAN 包含 `backend_tls_name`。 |
| `ingress_client_ca` | `reader.crt` 与 `connector.crt` 分别是两个 Ingress 客户端角色的信任根。未指定叶证书时，每个角色使用只签发其专用客户端身份的信任根。 |

`station_leaf_sha256` 填工位客户端叶证书的 DER SHA-256。注册和数据通道都校验该值。换证时必须同时更新该指纹，重新建立出站连接。Ingress 验证工位证书后把叶证书传到连接器监听，该监听要求对应 Ingress 的客户端证书，并从受信头重建身份。浏览器监听只转发应用需要的头。后端两个 TLS 端口应只向入口控制器开放。Pod 自身按角色校验证书。

组织 PKI 为两个角色使用同一个 CA 时，可以在 overlay 同时设置 `reader_ingress_leaf` 和 `connector_ingress_leaf`。每项填入对应 `tls.crt` 中的单张公开客户端叶证书 PEM 文本。两个角色使用各自的证书，前置 Nginx 在通过 CA 校验后还核对该端口的确切客户端叶证书。任一角色换证时，同步更新对应的公开叶证书并重新渲染，按维护流程应用 ConfigMap 和 Deployment。配置摘要变化会触发 `Recreate`。中继连接会短暂中断，待新 Pod 就绪后核对新证书和连接器重连。

## 准备和验收

1. 给现有 DeckLab 工位设置网页主凭证，将对外地址设为 `https://<public_host>`，在本机建立专用 HTTPS 监听。将 HTTPS 监听绑定到 `127.0.0.1`，端口与生成的 `station.env` 一致，证书 SAN 包含 `IP:127.0.0.1`。本机匿名访问 `/api/access` 应返回 DeckLab 的认证挑战。核对现有 Web 入口、采集器和在途任务后安排这项配置。
2. 从本目录用 Dockerfile 和组织批准的 Debian 基础镜像构建运行时，例如 `docker build --build-arg BASE_IMAGE="$APPROVED_DEBIAN_DIGEST" -t "$RELAY_IMAGE" .`。检查发行版的 Python 和 aiohttp 包，按组织的正常流程发布镜像，再将实际仓库 digest 写入私有 overlay。另选支持非 root、TLS 和 HTTP WebSocket 代理的 nginx 镜像，填入其 digest。
3. 在项目根目录运行 `python3 tools/render_station_relay.py /private/station.json --output review`。核对六个 Kubernetes 对象的名称、目标域名、容器身份和证书引用。用既有的 `tools/check_station_ingress_host.py` 分别核对两个域名归属。通过 `kubectl --context "$CONTEXT" create --dry-run=server --validate=strict -f review/kubernetes.json` 校验准入。准入不能验证 DNS、镜像、证书或网络。
4. 经授权后由组织网关管理员创建本工位专属资源，记录每个新对象的 UID。在工位单独安装 `relay.py`、`display_flow.py` 和发行版 Python 3/aiohttp，创建无设备权限的专用服务用户。使用 `station.env` 指定四个本机证书文件。Linux 可使用随附的 systemd 单元样例。连接器启动后只需向 `connector_host:443` 发起 WSS，网关通过已注册的站端通道取数。
5. 从真实用户网络运行[工位 HTTPS 验收工具](../../docs/operations/station-https.md#从另一台电脑验收)并加 `--read-only-relay`，核对入口证书、单板 MCP、只读工具目录和终端 SSE。用匿名、过期凭证、不同工位证书和错误 Host 检查拒绝。确认注册域名只接受已登记的客户端证书，用户域名无法注册连接。在历史日志中打开已有分享链接，定位到对应行，再通过 MCP 读取该板的终端和归档。打开只读桌面，确认画面更新且鼠标键盘都不能下发。工位断开时应显示连接不可用，另一台工位与调度中心仍可访问。手机端需实测实际系统的证书信任。
6. 转发进程与后端 nginx 不记录请求 URL、认证头和正文。两个 Ingress 都关闭此站点的访问日志。组织的现有错误日志、WAF、审计及其他中间层受独立配置控制。在启用带签名路径的分享链接前，用一次性测试凭证并包含上游离线的失败路径核对实际日志无完整签名或令牌。

在构建机的本目录运行 `python3 -m unittest -v test_relay` 可复查连接权限、断线和原生凭据保护。渲染器回归从项目根目录运行 `python3 -m unittest discover -s tests -p test_render_station_relay.py`。

回退时停对应工位的连接器，移除该工位的两个 Ingress，再按已记录 UID 删除其两个 Service、Deployment 和 ConfigMap。回收该工位连接器的客户端身份和专属证书。原站点、共享证书和调度中心由各自的发布流程管理。

[ingress-nginx 上游 TLS 和客户端认证说明](https://kubernetes.github.io/ingress-nginx/user-guide/nginx-configuration/annotations/)
