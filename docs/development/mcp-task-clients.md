# MCP Tasks 客户端互操作验收

[工位 MCP 接入](../modules/mcp.md)说明如何取得授权。本文验证 [MCP Tasks 扩展](https://tasks.extensions.modelcontextprotocol.io/) 在客户端的实际行为。设备用 Go 工位的 DEMO 板，模型由本机 HTTP 测试服务按固定顺序返回工具调用。CLI 和 SDK 使用正式发行包。没有使用在线模型、已有账号、真实板卡或刷机操作。

## 客户端配置示例

先按[工位接入步骤](../modules/mcp.md#先添加客户端再在对话里发任务)把授权令牌放入客户端进程的 `DECKLAB_AGENT_TOKEN` 环境变量。将下列地址换成工位网页生成的地址。已有同名服务或配置段时只合并缺少的项，保留其他设置。

### Codex CLI

将下面的内容合并到 `~/.codex/config.toml`。如果设置了 `CODEX_HOME`，使用该目录下的 `config.toml`。本例在 0.180.0 上启用新版协议，HTTP 鉴权使用 [Codex 的环境变量配置](https://developers.openai.com/codex/mcp)。

```toml
[features]
mcp_2026_07_28 = true

[mcp_servers.decklab]
url = "https://decklab.example.test/mcp"
bearer_token_env_var = "DECKLAB_AGENT_TOKEN"
```

### Claude Code

项目根目录的 `.mcp.json` 支持[环境变量展开](https://code.claude.com/docs/en/mcp#environment-variable-expansion-in-mcpjson)。

```json
{
  "mcpServers": {
    "decklab": {
      "type": "http",
      "url": "https://decklab.example.test/mcp",
      "headers": {
        "Authorization": "Bearer ${DECKLAB_AGENT_TOKEN}"
      }
    }
  }
}
```

重启对应客户端，按提示确认服务，先用 `list_devices` 核对授权范围和连接。Claude Code 的 `-p` 与 SDK 还需要[流式会话设置](#客户端设置和诊断)。

## 从源码复测

在 Linux 仓库根目录执行。需要正常的 [Go 网关构建环境](complete-build.md)、Python 3.10 及以上、Node.js、`ip`、`unshare`，并允许创建用户、进程和网络命名空间。脚本只在回环接口可用的隔离网络里启动客户端。系统禁止创建命名空间时会报错退出。

已有客户端时，按需提供一个或多个路径。Claude Agent SDK 提供 TypeScript 包的 `sdk.mjs`。

```bash
PYTHONDONTWRITEBYTECODE=1 python3 tools/test_mcp_tasks_clients.py \
  --codex "$(command -v codex)" \
  --claude "$(command -v claude)"
```

以下示例适用于 Linux x86-64、glibc、Node.js 24。它将本次验收所用版本装入临时目录，额外检查一个走 2026-07-28 但不声明 Tasks 的客户端。下载发行包和构建发生在客户端隔离运行之前。

```bash
(
  set -eu
  work=$(mktemp -d)
  trap 'rm -rf -- "$work"' EXIT
  export NPM_CONFIG_CACHE="$work/npm-cache"
  npm install --prefix "$work/clients" --ignore-scripts --no-fund --no-audit \
    @openai/codex@0.180.0 @anthropic-ai/claude-agent-sdk@0.3.358
  for version in 2.1.355 2.1.304
  do
    npm install --prefix "$work/$version" --ignore-scripts --no-fund --no-audit \
      "@anthropic-ai/claude-code-linux-x64@$version"
  done
  PYTHONDONTWRITEBYTECODE=1 python3 tools/test_mcp_tasks_clients.py \
    --codex "$work/clients/node_modules/.bin/codex" \
    --claude "$work/2.1.355/node_modules/@anthropic-ai/claude-code-linux-x64/claude" \
    --claude-compat "$work/2.1.304/node_modules/@anthropic-ai/claude-code-linux-x64/claude" \
    --sdk "$work/clients/node_modules/@anthropic-ai/claude-agent-sdk/sdk.mjs"
)
```

脚本输出临时网关的 SHA-256、客户端版本、轮询次数、进度和结果校验结论。每个客户端都有独立的临时 HOME、配置、单板授权和本地模型地址。测试结束后撤销授权、停止 DEMO、删除临时目录。模型请求和令牌不会写入测试报告。

## 同一台 Go 工位上的实测

测试使用一份工具目录和同一个 `/mcp`。本机转发器保留客户端发出的 JSON-RPC 请求体和协议头，记录协商、轮询及取消。模型让客户端同时调用 `read_terminal(wait_seconds=5)` 和 `list_devices`。异步成功用例中，转发器等第一次 `tasks/get` 确认 `working` 后才放行设备列表请求，校验列表在终态前返回。脚本还检查下一次模型请求是否收到了终端读取的实际偏移。

| 实测客户端和条件 | 工位返回和自动轮询 | 进度、结果与取消 |
| --- | --- | --- |
| Codex CLI 0.180.0 的 `codex exec --json`，开启新版协议 | `resultType: task`，5 次 `tasks/get` | `item.updated` 的 `item.progress` 与工位一致，结果送达，SIGINT 触发 `tasks/cancel` |
| Claude Code 2.1.355，`-p` 流式输入 | `resultType: task`，6 次 `tasks/get` | 收到 `task_progress` 和最终结果，`TaskStop` 触发 `tasks/cancel` |
| Claude Agent SDK TypeScript 0.3.358，流式 `query()` | `resultType: task`，6 次 `tasks/get` | 收到 `task_progress`、`task_notification` 和最终结果，`TaskStop` 触发 `tasks/cancel` |
| Codex CLI 0.180.0，关闭新版协议 | `initialize` 协商 2025-06-18 | 同步返回普通终端结果，无 Tasks 轮询 |
| Claude Code 2.1.355，`claude -p "…"` 单次输入 | 2026-07-28 的请求未声明 Tasks，`resultType: complete` | 同步返回普通终端结果，无 Tasks 轮询 |
| Claude Code 2.1.304，同样的离线流式输入 | 2026-07-28 的请求未声明 Tasks，`resultType: complete` | 同步返回普通终端结果，无 Tasks 轮询 |

共 6 个完成用例、3 个取消用例和 1 个进程中断用例。三种取消均通过同授权的新连接查询到 `cancelled`。进程中断用例在首次轮询后直接结束隔离的 `codex exec` 进程组，未发出 `tasks/cancel`，随后用同一授权和 `taskId` 查到 `completed` 和正确的终端结果。轮询次数是一次实测值，可能随调度变化。这里取消的是终端等待。设备关键写入的取消边界需要单独验证。

另外用伪终端运行了 Codex 0.180.0 交互 CLI。同一 DEMO 中，调用行下显示“等待串口或终端输出”，随后显示读取结果。按 Esc 触发了 `tasks/cancel`，独立查询确认 `cancelled`。Claude Code 交互终端首次启动需要访问外部服务，本次只验证其流式事件。Windows 客户端、在线账号、云会话和真板行为均未在这组验收中验证。

### 超过十分钟的工位任务

在真实 Go 工位上，用临时的 Go 构建覆盖文件把 DEMO 板对 `uname -a` 的 SSH 回执延迟 601 秒。MCP、鉴权、任务、存储和会话执行代码保持原样。客户端使用默认工具超时，工具参数 `timeout=690` 单独控制设备操作。Codex 和 Claude Code 同时访问同一工位上的两块模拟板，SDK 在同一二进制启动的另一实例运行。

三种客户端都通过了两轮长测。下表列出第二轮结果，从工位返回任务号开始计时。客户端把正确的命令输出送到下一轮本地模型请求，才算收到最终结果。

| 客户端 | 自动轮询次数 | 读取到 `completed` | 模型收到输出 |
| --- | ---: | ---: | ---: |
| Codex CLI 0.180.0，`codex exec` | 599 | 601.487 秒 | 601.526 秒 |
| Claude Code 2.1.355，流式输入 | 601 | 602.116 秒 | 602.180 秒 |
| Claude Agent SDK 0.3.358，流式输入 | 600 | 601.352 秒 | 601.434 秒 |

三者均只发出一次 `execute_command`，获得工位进度，最终退出码为 0，`may_still_be_running=false`。测试随后调用 `close_ssh` 并核对会话关闭。Claude Code 和 SDK 在 `working` 时完成了 `list_devices`。Codex 在这次带写操作注解的命令结束后才收到列表回执。服务端允许并发，实际调度仍由客户端决定。以上时间针对模拟回执，不代表真实设备速度。

### 普通 Python MCP 客户端

在 Linux 临时目录启动独立的工位 Web 和采集器进程，接入伪串口。官方 Python SDK 1.30.0 协商 2025-11-25，2.4.1 使用 2026-07-28，均未启用 Tasks。两者使用相同的主授权，`tools/list` 均返回该身份可见的 188 个工具。`list_devices` 和 `read_terminal(wait_seconds=1)` 都返回原工具结果。新版带 `resultType="complete"`，旧版没有该字段，两者均没有发送任务请求。

## 客户端设置和诊断

- [Codex 0.180.0 发行说明](https://github.com/openai/codex/releases/tag/rust-v0.180.0)列出了 [Tasks 支持](https://github.com/openai/codex/pull/68372)和[进度显示](https://github.com/openai/codex/pull/68972)。本次干净配置下 `codex features list` 显示 `mcp_2026_07_28` 默认关闭。按[对应版本的配置结构](https://github.com/openai/codex/blob/rust-v0.180.0/codex-rs/core/config.schema.json)在 `[features]` 下开启 `mcp_2026_07_28 = true`。实测 `server/discover` 和 `tools/list` 可不携带扩展，工位先声明支持，客户端随后在 `tools/call` 中声明。
- [Claude Code 的启用条件](https://code.claude.com/docs/en/mcp#what-a-call-needs-to-become-an-mcp-task)包括版本、会话类型和功能开关。实测设置 `CLAUDE_AUTO_BACKGROUND_TASKS=1`，使用 `--input-format stream-json`，未设置 `CLAUDE_CODE_DISABLE_MCP_TASK_BACKGROUND` 和 `CLAUDE_CODE_MCP_AUTO_BACKGROUND_MS`。SDK 使用[流式输入](https://code.claude.com/docs/en/agent-sdk/streaming-vs-single-mode)，保持输入开放到任务通知送达。隔离测试禁用了遥测，无法在线获取功能开关，2.1.304 的观察结果只代表此环境。
- 验证协议时，检查每次调用的 `params._meta["io.modelcontextprotocol/clientCapabilities"].extensions["io.modelcontextprotocol/tasks"]`。三种异步客户端均自动使用 `Mcp-Name: <taskId>` 请求任务接口。最终结果由 `tasks/get` 提供。客户端自己的后台任务编号只在本地使用，例如由 Claude 的 `TaskStop` 接收。
- [Codex 的超时实现](https://github.com/openai/codex/blob/rust-v0.180.0/codex-rs/rmcp-client/src/rmcp_client.rs#L315-L325)区分单次服务请求和调用方的总截止时间。脚本故意把新版 Codex 的 `tool_timeout_sec` 设为 2，5 秒终端任务仍成功。客户端显式设置的总截止时间仍可能中断任务。[Claude Code 也按会话及前后台模式应用超时](https://code.claude.com/docs/en/mcp#mcp-tasks-for-server-authors)。

## 用模拟 MCP 服务补测的边界

以下检查额外使用了临时 MCP 替身，模型仍为本机固定响应，CLI 和 SDK 仍为真实客户端。它们用于观察客户端行为，未计入上表的工位联验。

- 保留客户端默认工具超时，设置 `pollIntervalMs: 10000`，第 62 次 `tasks/get` 返回 `completed`。Codex 0.180.0 的 `codex exec` 等待约 620 秒，Claude Code 2.1.355 的流式模式和 SDK 0.3.358 各等待约 610 秒。三者均显示进度事件、把结果送入下一轮模型请求，并正常退出。Claude 两个客户端立即发起首次轮询，Codex 先等一个轮询间隔。
- 将单次 `tasks/get` 回复延迟 4 秒，Codex 的 2 秒单次服务请求超时生效，随后发出 `tasks/cancel`。
- 返回 `input_required` 和 `elicitation/create` 表单。非交互 `codex exec` 通过 `tasks/update` 发送 `action: decline`。Claude Code 2.1.355 的流式输入与 SDK 都请求 `tasks/cancel`，符合 [Claude Code 对无人值守表单的说明](https://code.claude.com/docs/en/mcp#mcp-tasks)。需要人工确认时，应保留受支持的交互入口。
