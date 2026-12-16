# 板卡文件传输与产物

网页可以上传文件到板卡、从板卡下载，也可在两块板之间复制。上传先将文件放到控制机，提交任务后，控制机向板子发送文件。下载由控制机保存结果，打开任务记录即可取回文件。两种任务都能在离开页面后继续执行。

文件传输默认使用串口，可显式选择 ADB 或 SSH。板间复制可分别选择来源和目标的通路。ADB 和 SSH 需要工位识别板卡并核对连接，选定的通路不可用时任务报错。任务记录实际使用的通路、字节数和 SHA-256。[HTTP MCP 调用](mcp.md#文件传输)

## 选择传输通路

打开设备页的「文件传输」。上传和下载各选一条通路。板间复制分别选「源通路」和「目标通路」，例如从一块板经 SSH 读取，再经 USB ADB 写入另一块板。默认使用串口。控制机把读出的数据按有限大小缓存在内存中，随后写入目标，板间复制无需在控制机磁盘上暂存完整文件。选择的通路失败时，任务会报告错误。

| 通路 | 准备条件 |
| --- | --- |
| 串口 | 进入板端 Linux shell。工位自动检测可用工具，支持[精简系统](#精简系统的串口传输) |
| USB ADB | 工位通过 USB 核实了板卡身份，ADB shell 可用 |
| SSH | 工位能访问板卡网络，并可使用已保存的 SSH 或系统登录配置。工位通过已核实的 ADB 或串口读取 SSH 主机公钥并核对目标身份 |

Fastboot 提供 USB 刷机、探盘和内存启动等操作。通用文件传输使用板上运行的系统。ADB 和 SSH 用二进制流传文件，串口继续用分块协议。三种通路都记录后台任务并核对 SHA-256。控制机校验下载产物后才提供下载链接。

命令行和网页共用任务。命令行默认等待结果，指定 `--background` 时返回任务编号。发生断线时，通过任务编号查结果或取回已完成的文件。传输期间的板卡占用、进度和取消见[后台任务](tasks.md)。

命令行的 `file-put` 和 `file-get` 用 `--channel serial|adb|ssh` 选择通路，`file-copy` 用 `--source-channel` 和 `--destination-channel` 分别选择。控制机会在提交前检查是否支持选定的 ADB 或 SSH 文件通路。后台下载可用 `file-fetch` 取回，并按任务校验字节数和 SHA-256。

## 精简系统的串口传输

按平时的方式选择串口传输即可。工位在创建上传暂存目录之前检查工具。缺少必要功能时，「传输记录」会显示具体原因。

- 上传优先用 `base64 -d`。缺少它时用 shell 的 `printf %b` 按八进制还原字节，文件可以包含零字节。可用的 `gzip` 会压缩适合的分块。
- 板端有 `sha256sum` 时直接计算摘要。缺少它时工位分块回读文件，在控制机计算 SHA-256。上传要在长度和摘要都匹配后才发布目标文件。下载会在传输前后分别核对源文件。
- 下载和回读优先用 `dd`、`base64` 和 `tr`，也可用 `od` 配合 `tr`、`hexdump` 或支持 `read -r -n 1 -d ''` 的 shell。逐字节读取较慢，尤其在缺少 `dd` 时，适合小文件。

板端需要 `wc -c`。上传还需要 `mkdir`、`rm` 和 `rmdir` 管理暂存目录，默认使用 `ln` 防止覆盖，显式允许覆盖时使用 `mv`。这些命令可由 BusyBox 提供，无需 `head`。

## 查看传输记录

在设备页打开「文件传输 → 传输记录」，或从后台任务卡进入。「传输记录」显示来源、目标、两端通路、进度、各阶段时间及校验结果。板间复制从任一端的设备页都能打开同一条记录。目标端进度表示该通路已接收的字节数，其中可能含暂存数据。最终校验通过后才确认传输完成。失败或取消后仍可查看任务停在哪个阶段。下载文件过期后，任务记录按后台任务规则保留。旧版任务显示当时已经保存的字段。

提交响应丢失时，网页按同一个请求编号查询采集器。返回的传输任务与原板卡连接一致时，网页继续显示它的进度和结果。板间复制会核对两端。结果仍未确认时，页面显示请求编号，工位主访问 MCP 也可用这个编号查询原任务。

Go 工位在保存传输完成及校验结果时，核对下载产物仍属于原任务，且板卡身份、字节数和摘要与回执一致。下载任务提交完成前，已校验的文件受任务保护，完成后可按正常流程下载、删除或过期清理。

Go 工位在接收任务和开始传输时都会核对所涉板卡的执行占用。原占用失效时，尚未开始传输的任务会记录为未下发。

ADB 和 SSH 文件任务分别在独立的非交互通道中执行，可与现有的交互终端同时运行。它们共享板卡及 USB 或网络链路的资源。SSH 缺少已核实的 ADB 通道时，可能先通过串口读取板卡的 SSH 主机公钥。串口文件传输与串口终端使用同一条字节流，传输期间暂停该串口的交互输入。传输回执保存在后台任务中，网页终端日志仍用于查看板卡的终端输出。

工位和板卡都支持原生 ADB 文件通道时，每个步骤用 Go 工位进程打开一个独立的 shell v2 通道。取消时先关闭本步骤的 ADB 连接，再执行临时文件清理。默认设置下，如果板卡不支持 shell v2，工位会使用随包的 ADB 客户端。已下发的操作按原回执和文件摘要核对。

## Files and ownership

`<registry-directory>/transfers/` stores opaque random IDs with `.part` while
receiving and `.bin` after sealing. User filenames are metadata only and cannot
select host paths. Registry schema 4 stores actor, board serial, direction,
declared/received size, SHA-256, state, timestamps and optional owning task ID.
Directory/file creation modes permit the service group; actual access also follows
Unix umask or Windows ACLs. The directory is created only when a file is staged.

The service accepts chunks up to 1 MiB with an exact offset. Already committed
bytes can be retried only with identical content. Symlinks, nonregular files,
linked write targets and opening/replacement races are rejected. A write is
flushed and synced before metadata advances. Sealing checks completeness, hashes
bounded chunks, and publishes the finished file without replacing an existing
sealed path. Publication currently requires filesystem hard-link support.

Agent access checks both actor and requested board scope; the full human actor
can inspect artifacts. Task claims serialize consumers and prohibit deletion or
expiry while active. A failed/cancelled upload can return its unchanged host
source to `ready`; successful consumption removes its file. Downloads remain
unavailable until sealed as `available`. The task adapter verifies the artifact digest before committing a remote upload
or exposing a download. Host hash verification checks cancellation between chunks.

## Capacity and expiry

Declared sizes reserve quota and available disk space before creating files.
Each append rechecks free space. Collector maintenance checks expiry every minute;
active claims, download writers and open readers are excluded. Opening a sealed
artifact stream refreshes its expiry timestamp; metadata queries and identical
append retries do not. Lifetimes are measured from `updated`, with cleanup on the
next expiry pass rather than precisely at the deadline. Metadata remains after
file deletion for task diagnosis, and completed task history can outlive its file.

| Variable | Default | Meaning |
| --- | --- | --- |
| `DECKLAB_TRANSFER_MAX_FILES` | 128 | Maximum live files, including empty files |
| `DECKLAB_TRANSFER_MAX_FILE_BYTES` | 8589934592 | Maximum declared file size (8 GiB) |
| `DECKLAB_TRANSFER_MAX_TOTAL_BYTES` | 34359738368 | Total live declared sizes (32 GiB) |
| `DECKLAB_TRANSFER_MIN_FREE_BYTES` | 268435456 | Disk space to preserve (256 MiB) |
| `DECKLAB_TRANSFER_IDLE_SECONDS` | 3600 | Idle partial-upload expiry |
| `DECKLAB_TRANSFER_RETENTION_SECONDS` | 604800 | Ready upload/download expiry (7 days) |

Values must be nonnegative integers at most `2^63-1`. The free-space reserve may
be zero. File/count/expiry limits are positive and
total quota must accommodate one maximum-size file. Invalid settings stop startup.
These lifetimes govern temporary transfer files, not agent grants or board logs.

## Restart

One collector owns the spool. After task recovery marks unfinished execution
interrupted, artifact recovery returns unconsumed claimed uploads to ready without
sending board commands. A completed consuming task removes its leftover upload.
Partial downloads or interrupted publication become failed and are cleaned up.
Receiving uploads resume only when file size matches committed metadata; a crash
between file sync and database commit is reported as failure rather than replayed.
Missing files, invalid file types and size mismatches are failed and their quota
released. Same-size content changes must be caught by the task digest check. Completed downloads
and sealed uploads survive restarts until deletion or expiry.

Recovery snapshots cover database metadata, not artifact bytes. Do not start a
second collector on the same spool or restore only metadata while another process
is writing files. Native Windows artifact/installer validation remains outstanding.

## Identity confirmation

Schema 5 resolves task history by proven connection generation. When a pending
connection is identified, task-owned single-board artifacts follow its serial
in the same identity transaction. Unsubmitted staging is left unchanged because
it has no connection proof. Explicit identity correction and validated EEPROM
promotion migrate artifact scopes with the board record; file IDs and hashes
remain unchanged. Actor ownership and per-target grant checks still apply.
