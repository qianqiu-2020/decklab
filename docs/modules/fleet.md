# 中心调度与工位共享

个人电脑上的 DeckLab 可以单独使用。团队需要共用板卡或机柜服务器时，可以在一台
服务器上部署中心。工位主动连接中心，项目通过中心的网页、HTTP API 或 MCP 申请资源。

## 启动中心

中心需要 Python 3.10 或更新版本。可在源码目录使用 `python3 -m decklab_fleet`，
或运行 `python3 tools/build_fleet_center.py decklab-center.pyz`，把生成的单个文件
复制到服务器，后续命令的 `python3 -m decklab_fleet` 均可换成 `python3 decklab-center.pyz`。
下面的命令启动本机回环服务，适合第一次试用。数据库目录仅应由运行中心的账号访问。

```sh
install -d -m 700 "$HOME/.local/share/decklab-fleet"
db="$HOME/.local/share/decklab-fleet/center.sqlite3"
python3 -m decklab_fleet --db "$db" serve
```

本机在 `http://127.0.0.1:8900/` 打开网页。供其他工位访问时，使用这些客户端
已经信任的 HTTPS 域名。可以在本机回环服务前部署 HTTPS 反向代理，并通过
`--public-origin https://fleet.example.test` 指定外部地址。直接提供 TLS
时使用 `serve --bind 0.0.0.0 --port 8900 --cert /path/to/chain.pem
--key /path/to/private-key.pem --public-origin https://fleet.example.test:8900`。
备份该私有 SQLite 数据库，中心升级时使用原路径。

### 在 Linux 登录账户下长期运行

使用带 systemd 用户服务的工位时，将已经验收的中心包和仓库中的服务文件安装一次。
下面的 `center_package` 指向本次下载的中心包。使用相同的数据库路径会保留已有节点、
租约和回执；每次升级只需替换中心包并重启 `decklab-center.service`。

```sh
center_package=./decklab-center.pyz
install -d -m 700 "$HOME/.local/share/decklab-fleet" "$HOME/.local/lib/decklab-center"
install -d "$HOME/.config/systemd/user"
install -m 644 "$center_package" "$HOME/.local/lib/decklab-center/center.pyz.next"
mv "$HOME/.local/lib/decklab-center/center.pyz.next" "$HOME/.local/lib/decklab-center/center.pyz"
install -m 644 packaging/decklab-center.service "$HOME/.config/systemd/user/"
systemctl --user daemon-reload
systemctl --user enable --now decklab-center.service
curl --fail http://127.0.0.1:8900/healthz
```

服务监听本机的 8900 端口。需要退出登录后持续运行时，用
`loginctl show-user "$USER" -p Linger` 检查账户，服务器管理员可以用
`loginctl enable-linger 用户名` 启用。通过可信 HTTPS 向团队提供同一中心时，
将反向代理指向该回环服务，并按实际域名在服务的 `ExecStart` 中添加
`--public-origin https://fleet.example.test`。工位升级与中心升级可以分别进行。

## 预填工位的中心地址

工位管理员可以预填「系统配置 → 资源共享」中的中心地址。Linux 在 `/etc/decklab/decklab.env` 写入以下设置。标准 Ubuntu 工位重启 `decklab.service`，独立部署 Web 的节点重启 `decklab-web.service`。Windows 为运行 DeckLab 的用户或服务设置同名环境变量，CA 路径换成本机绝对路径，重新启动 DeckLab。

```ini
DECKLAB_FLEET_CENTER_URL=https://fleet.example.test:8900
DECKLAB_FLEET_CENTER_CA=/etc/decklab/fleet-ca.pem
```

中心使用系统已经信任的证书时，只填 URL 即可。专用 PEM 文件可包含一个或多个签发机构证书；工位将它们加入访问该中心时的验证范围，匹配 HTTPS 主机名和端口。工位收到中心重定向会停止这次请求。本机调试仍可填回环 HTTP 地址。

已注册工位继续使用自己保存的中心地址。新工位优先使用管理员设置的 URL 和 CA，其次使用安装包的组织默认值。两项均为空时，主人可在网页手填。预填后仍需主人输入工位名称和一次性注册码，再选择共享板卡。

## 注册和使用

1. 中心管理员在同一数据库上运行 `python3 -m decklab_fleet --db "$db" invite team --pool personal`。
   每个工位使用各自的注册码。机房节点使用 `--pool rack`，符合条件时调度器优先选用机房资源。
2. 工位主人打开「系统配置 → 资源共享」，输入中心地址、工位名称和一次性注册码。
   在注册成功后的清单中勾选板卡，或者为专用机房选择「共享全部设备」。暂停接收新申请后，
   原分配继续执行。已核实的设备身份、当前连接和可执行的操作由本站上报。
3. 管理员用 `python3 -m decklab_fleet --db "$db" project-token team` 签发同一项目的凭据。
   将凭据保存在 CI 的密钥配置或 MCP 客户端凭据栏。远程 Agent 连接
   `https://fleet.example.test/mcp`，通过 `list_resources` 读取实际板型和能力。
4. 通过 `request_allocation` 提交稳定的请求编号、所需能力和租期，例如
   `{"request_id":"pipeline-42-attempt-1","capabilities":["identify","serial"],"ttl":300}`。
   当 `get_allocation` 返回 `active` 后，用该分配运行用例或打开终端。CI 可以用
   `get_operation` 取回原命令的回执，并按工位原任务编号继续查看结果。结束时调用
   `release_allocation`，核对分配进入 `released`。排队中的申请也可以取消。

中心串口会话的偏移 0 对应打开会话时的串口位置。读取回执中的 `off` 是下次读取的起点。
租期结束后可以查询原任务或关闭终端。重新申请并打开串口会从新的位置开始记录。

需要刷机时，先申请 `flash` 能力，用 `get_flash_capabilities` 查看分配到的板卡、
镜像和介质。通过 `start_task` 提交 `flash-preview`，从原任务结果核对镜像、分区、
介质与范围，再提交带该计划编号和绑定版本的 `flash`。工位若要求再次选择分区，
从 `get_task` 读取布局摘要，用 `select_flash` 在原任务上预览选择。核对新计划后，
传入它的编号并设置 `preview=false` 继续执行。网页「设备操作」提供对应的预览和确认操作。

分配阶段只授予申请中列出的能力。设备序列号冲突、节点断开、当地用户已占用或节点暂停时，
中心不会给该申请签发新的写入权限。收不到写操作回执时，按原编号核查；
已经下发的操作可能仍在板上执行。确认原操作结束后再释放处于恢复状态的板卡。
同一硬件若还受外部 BMC 工作台直接控制，该入口的写入需要与工位协调。

管理员可在中心主机上用 `nodes team` 查看已登记但尚未共享板卡的节点，用
`list-tokens team` 列出凭据编号。`revoke-token team TOKEN_ID` 撤销该凭据，
离开团队的工位用 `revoke-node NODE_ID` 注销。若注销时已有无法确认是否执行的写操作，
先在工位核对原任务和板端状态。确认停止后，用
`resolve-allocation ALLOCATION_ID --stopped --reason "核对原任务的记录"` 保存处理依据。

`python3 tools/test_fleet_station.py` 使用临时中心和模拟工位检查共享选择、并发占用、
终端读取以及中心重启后的原任务回查。它不会打开真实板卡的串口或 USB。
