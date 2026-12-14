# 离线对照控制机的 gzip 解压

这里的程序用于决定是否值得把 [rapidgzip 0.16.2](https://github.com/mxmlnkn/rapidgzip/releases/tag/rapidgzip-v0.16.2) 接入工位。正式工位默认用 pgzip，本地导入可选[原生加速组件](importer/README.md)。实验不改变镜像格式，不构建刷机命令，也不会接入工位、枚举 USB 或操作板卡。

## 准备

- 在 Linux amd64 上使用普通用户。需要 Go 1.25、Python 3、用户级 systemd、可委派的 cgroup v2 内存控制器、用户与网络命名空间、`ip` 和 `unshare`。
- 准备可信的执行器 Go 源码目录和离线 Go 依赖缓存。该目录包含 `go.mod` 和 `internal/flashplan`。构建信息见[完整构建](../../docs/development/complete-build.md)。
- 准备已核对 SHA-256 的原生 rapidgzip 可执行文件和本地单成员 gzip 镜像包。支持执行器能直接读取系统分区表的 K3 `.tar.gz`。文件名相同不代表输入相同。不要使用分卷或拼接 gzip。
- 在能运行本地程序的文件系统上指定临时目录。完整导入将逐轮展开镜像，预留至少一份展开镜像的空间和构建余量。每轮使用新目录，不命中已有工位缓存。

## 运行

先把环境变量设为本机的路径和已复核的摘要。每次只运行一组。

```bash
args=(
  --source "$EXECUTOR_SOURCE"
  --image "$ARCHIVE" --image-sha256 "$ARCHIVE_SHA256"
  --decoder "$RAPIDGZIP" --decoder-sha256 "$RAPIDGZIP_SHA256"
  --scratch "$SCRATCH"
)
python3 tools/rapidgzip/replay.py "${args[@]}"
python3 tools/rapidgzip/replay.py "${args[@]}" --sink-mib-s 0
python3 tools/rapidgzip/replay.py "${args[@]}" --sink-mib-s 0 --input-mib-s 32
python3 tools/rapidgzip/replay.py "${args[@]}" --sink-mib-s 96 --reverse
```

程序用 Go 的 `-overlay` 在临时构建中替换两处解码器选择，原执行器源码不变。只编入本目录的测试入口。正式套件仍应在执行器项目中单独运行。依赖缺失、源码接口不匹配或无法建立隔离环境时，程序会停止。预检包括缺失或不匹配的解码器、内存预算、并发占用、取消和截断输入。预检和各计时组使用不同进程。

| 调用 | 路径 | 计时范围 |
| --- | --- | --- |
| 不传限速参数 | 全新导入 | `PrepareImage` 核对原包、解压、稀疏落盘、检查成员并写出准备回执 |
| `--sink-mib-s 0` | 回环 HTTP | 一次 GET，读取布局、解包、稀疏分块、重建下游数据并校验 |
| `--sink-mib-s 0 --input-mib-s 32` | 回环 HTTP，慢输入 | 压缩包按每秒 32 MiB 供给，下游不限速 |
| `--sink-mib-s 96` | 回环 HTTP，慢下游 | 对有数据的分块模拟每秒 96 MiB。零块仍按逻辑长度补零并计算摘要 |

每轮输出一行 JSON。以整条命令退出成功并且所有成员摘要一致为准。可加 `--reverse` 反转次序，记录并发负载和缓存条件。对比同一路径的 `elapsed_ms`、`first_block_ms`、`phase_start_ms` 和各进程的 CPU 时间。两个进程的峰值 RSS 可能出现在不同时间，不能直接相加当作同时峰值。`package_checks` 是有包内摘要且核对通过的目标数，每个目标另有重建摘要。模拟下游没有 USB、介质写入或板端解压的耗时。

## 试验边界

- `pgzip` 使用原解码参数。本地 `pipe` 经原输入计数器送到子进程，`file` 将同一个已核对的文件描述符直接交给子进程。直读能利用随机访问，但跳过了压缩字节回调，只用于估计收益。两种模式都保留原导入的展开上限和成员检查。
- 原生子进程固定执行 `-dcf --verify -P 4 --chunk-size 1024`，无预建索引。三份合成 gzip 各截去末尾 15 字节后，0.16.2 都以成功状态退出，输出均不完整。所以 tar 结束后还要读完 gzip，检查输入、进程状态、解码数据的 CRC32 与长度低 32 位。按整个输出核对最后一个尾部只适合单成员流。
- 实验组总上限为 2 GiB，原生子进程在独立的 768 MiB 硬限制中运行，均禁用交换。两种 URL 路径都把实际队列设为 256 MiB，其余空间供下载、在途数据和 Go 使用。小队列还会影响布局之前允许暂存的数据和块大小。生产的 `memory_budget` 不能直接当作进程内存上限。
- 预算不足、工具不可用或同一解码器被占用时，在交付输入前沿用 pgzip。计时器拒绝把回退结果当作原生解码成绩。输入开始消费后任何错误都终止该次操作。将来若接入写入路径，不能自动重新下载或重刷，必须保留可能部分写入的回执。
