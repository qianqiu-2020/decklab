# 用例、测试计划与执行记录

在顶栏打开「用例库」可查看工位，板卡工具栏的入口只看当前板卡。两处共用三个标签。

- **用例**用「TitanX 已收录」和「本地调试」标明定义的保存位置。收录、评审和发布是不同的状态。脚本用例按确定的命令执行，图形用例由 AI 按步骤操作并检查画面。先在本地保存和调试，发布前搜索相同用例。需要新建时可将本地步骤带入 TitanX，核对后再保存，脚本仍按平台流程评审。
- **测试计划**把已经保存的步骤按顺序放到一块或多块已识别的板上。可在用例详情点「加入计划」，也可直接选择本地脚本、AI 用例、系统检查和已准备的镜像。每块板有一条独立任务，板内顺序执行。可以保存浏览器草稿，或从「计划 JSON」复制和导入。草稿不保存设备、令牌或执行确认。
- **执行记录**合并显示工位任务和 TitanX 分配给这些设备的计划，包括从平台直接派发的计划。查看具体计划时核对板卡、作业、用例、轮次及平台链接。单板入口按当前板卡筛选。平台不可用时仍可查看工位保留的回执。

只运行一个团队用例时可以直接交给 TitanX。需要在用例之间刷机、更换系统或混合执行时，DeckLab 记录步骤顺序，复用原有的刷机、命令、板卡测试和桌面任务。每个 TitanX 步骤仍由平台创建、派发和收集结果。DeckLab 计划号与 TitanX 计划号分开，按原任务号关联。原用例、项目权限、占用、取消和结果查询规则继续生效。

## 先在本机调试

打开「用例库 → 新建 TitanX 用例」。保存和本机运行无需登录 TitanX，也不创建平台计划。选择执行方式后，按需要填入示例、粘贴完整脚本或导入本机文件。用例保存在当前 DeckLab 工位。脚本不要写入口令、令牌或其他凭据。

| 选择 | 在哪里运行 | 如何核对 |
| --- | --- | --- |
| 脚本执行 → 板端 | 在板上运行 Shell。单板默认通过 ADB 启动，也可将用例加入计划选路，或在工位选择串口接口 | 完整脚本按退出码判断。逐条命令还可以核对预期串口文本 |
| 脚本执行 → 上位机 | 工位在本机解释脚本。每条 `case-cli exec` 都在所选板上执行 | 点「本机预检」，核对板号、连接、通路和脚本摘要后启动。到执行记录里看每条命令和上位机退出码 |
| AI 按步骤执行 → 远程桌面 | 工位的 AI 通过远程桌面操作板卡，需另行配置模型并授权桌面 | 填写操作和预期。保存后选择板卡调试，按步核对回放和判断依据 |

本机脚本上限 8192 字节，超时 1 到 180 秒。完整脚本的前置条件和步骤是用例说明。自动断言写在脚本里。板端共用变量时选「完整脚本」。如需迁移到团队库，点「带入 TitanX 新建用例」，检查步骤、分类和编号前缀。完整脚本会带进单独的脚本草稿。用例定义只在确认后创建，拿到编号后再选设备、送验。直接在 TitanX 创建时，脚本草稿只保留在当前页面，关闭前请保存副本。

例如，选「上位机」可在工位比较同一块板的两条通路。

```sh
#!/bin/sh
# @case.target pc
set -eu
serial=$(case-cli exec --channel uart --timeout 15s -- 'uname -r')
adb=$(case-cli exec --channel adb --timeout 15s -- 'uname -r')
[ -n "$serial" ] && [ "$serial" = "$adb" ] || exit 1
printf '##CASE_RESULT## {"run_id":"%s","result":"PASS"}\n' "$CASE_RUN_ID"
```

本机上位机脚本必须在前 20 行标注 `# @case.target pc`。支持简单的 POSIX Shell 赋值、条件、字符串或整数比较、`echo`、`printf`、`exit` 和最多 16 条 `case-cli exec`。命令和通路必须是固定文本，每条命令不超过 2048 字节，通路可写 `uart`、`serial`、`adb` 或 `ssh`。预检会拒绝调用其他工位程序、访问文件、重定向、管道和循环。运行时，板端失败、输出被遮盖或结果不明会停止后续命令。上位机脚本必须正常退出。输出结果标记时还要匹配本次编号，且只有一条通过标记。TitanX 上位机脚本的正式运行权限见[团队用例说明](titanx-integration.md)。

## 一次发版前检查

为每个产品维护一份可复用的计划 JSON。由调用方选择当次镜像、已有用例版本和目标板，自测通过条件写在步骤和断言中。例如先刷候选镜像，等待并核对系统，完成首次设置，用命令打开应用，再让桌面 AI 检查画面。随后刷旧版本，初始化用户和样本，运行已评审的升级用例，核对新版本和用户数据，再运行同一组回归。升级命令、项目名称和版本判断都由所选用例提供。

可把[新装与升级回归示例](../../examples/release-selftest.json)导入「测试计划 → 计划 JSON」。里面的编号、版本、摘要、项目和物理盘都是示例。请用目标工位预先准备好的镜像和已核对的用例替换，再逐板预检。此例会覆盖两次系统盘，第二次刷机前需要保留的证据应先归档到板外。

| 步骤 | 项目提供的用例与验收条件 |
| --- | --- |
| 1–3 | 刷候选版，等待有效的系统 ID，在首次设置界面建立测试账号并进入桌面 |
| 4–6 | 末位为 1 的 Shell 用例核对目标版本并打开应用，AI 检查窗口，TitanX 板端用例 101 跑 3 轮 |
| 7–10 | 刷旧版，再次初始化。末位为 2 的 Shell 用例核对旧版本，创建用户文件并记录校验值 |
| 11–13 | 已评审的上位机脚本 102 负责 OTA 及所需重启。重新检查系统 ID，末位为 3 的 Shell 用例核对目标版本、账号、文件校验值以及桌面状态 |
| 14–16 | 重用第 4–6 步的相同用例和版本，保留两组独立结果 |

这个示例假定首次设置前已有可用的 ADB 或已登录的串口，且升级脚本会确认新启动，并恢复测试所需的会话。若要从登录页进入桌面，可将相应的桌面步骤配置成 `login-desktop`。复位应答不能证明启动成功，系统 ID 也不能证明版本正确。前后两次回归的比较和是否放行由项目决定。

项目可把替换后的 JSON 随测试资料一同管理，保留版本、摘要和断言。给 AI 的日常指令可以是“按项目的新装与升级回归计划在指定测试板上做发版前自测，分别列出新装、升级、换路和未确认的结果，附原始任务号”。先确认目标盘和写盘范围已有明确授权。浏览器草稿仅保存在当前浏览器，MCP 可以传入同一份 JSON，也可以读取先前完整任务的 `result.case_plan` 再预检。

下面是最小的无刷机示例。仅执行第一步也可以验证通路。第二步的示例编号和版本要换成工位已保存的 Shell 用例。

```json
{
  "name": "系统与应用检查",
  "steps": [
    {"kind":"check", "systems":["debian","ubuntu"], "channels":["serial","adb","ssh"], "retries":3, "wait_seconds":90},
    {"kind":"shell", "case_id":"shell-0123456789abcdef01234567", "case_revision":2, "channels":["adb","serial"]}
  ]
}
```

每个计划含 1 至 32 步，JSON 最大 24 KiB。每步指定一种执行方式。引用的用例 ID 在计划中都写成字符串。

| kind | 在哪里执行 | 需要提供的内容 |
| --- | --- | --- |
| `check` | 在板端读取 `/etc/os-release` 的 `ID` | `systems` 填允许的一个或多个小写系统 ID。具体发行版本用脚本断言 |
| `shell` | 按命令选择 ADB、SSH 或串口，在板端执行 | `case_id`、`case_revision`。每条独立运行，检查退出码和预期文本。需共享工作目录或变量的操作应放在同一条命令中 |
| `pc` | 在工位调试已保存的上位机脚本，按脚本指定通路 | `case_id` 为保存返回的 `pc-` 编号，`case_revision` 为当前版本。每步执行一次。预检返回 `target`、`revision`、`script_channels` 和 `script_sha256` |
| `local` | 由工位的板卡任务通过 ADB 等原通路执行，串口收集日志 | 已保存的 Shell 编号和版本，或 `rtc-wake`、`reboot-aging`。可填 `rounds` |
| `titanx` | TitanX 调度板端、上位机脚本或平台 AI | `case_id`、适用的 `project` 和 `rounds`。上位机脚本需 `script_sha256`，会在工位执行。个人板端脚本可用 `board_script_sha256` 锁定版本，未填时用预检时的版本。平台 AI 需 `visual_sha256` |
| `visual` | 工位的 DeckLab AI 操作板卡桌面 | `case_id`、`catalogue_revision`、`stage`。平台定义使用 `TX-` 加编号、`visual_sha256` 和 `team-` 前缀的阶段 |
| `flash` | 控制器进入下载模式，由 USB 刷机执行器整包写入并复位 | `artifact_id`、明确的 `target_storage` 和 `verify`。配套固件另填 `firmware_artifact_id`。要保留嵌入式控制器（EC）固件时填 `skip_ec: true` |

跨工位、升级或长时间运行时，建议为 `titanx` 和使用平台定义的 `visual` 同时保存 `case_id` 和平台原始 `case_code`。预检和执行均用编号查定义、核对 ID 和版本。两者冲突会停止该步骤。只有 ID 的旧计划仍可使用。个人接入使用旧计划且目录缓存已清空时，先按名称查目录并核对原 ID，再补上编号。编号不能代替脚本或图形定义摘要。

例如，已核实的系统盘为 `scsi:0`，系统和配套 NOR 固件分别准备，且本次不更新 EC 时，可用以下刷机步骤。

```json
{"kind":"flash","artifact_id":"000000000000000000000001","firmware_artifact_id":"000000000000000000000002","target_storage":"scsi:0","verify":"required","skip_ec":true}
```

双包的 NOR 范围由独立固件包提供，无需也不能另传 `firmware_table`。不填 `skip_ec` 或填 `false` 时，由镜像和板型决定是否更新 EC。预检的 `steps` 显示所选策略。若要更改，须重新预检。实际预览若仍选中了被排除的 EC，工位在任何写入前停止。若已取得的 NOR 回执与预览冲突，工位保留该回执，停止后续系统盘写入。不要把跳过 EC 解释为已验证 EC 版本。

- 除刷机外均可加 `systems` 作为执行前检查。`setup` 指首次设置，`login` 指登录页，`desktop` 指已登录桌面，`login-desktop` 会先登录。需要账号时使用板卡已保存的受保护账号。系统 ID 和桌面会话是两项独立条件。
- `shell` 和系统检查可用 `channels` 指定顺序，省略时依次尝试 ADB、SSH、串口。只写一项就固定通路。`retries` 为 0 至 3，表示所有候选通路暂不可用后再试几轮。`wait_seconds` 为 0 至 600，将等待时间分摊到重试间隔。单独设置等待时间时至少再试一轮。只在明确未发出且通路不可用时切换。下一条命令优先沿用成功的通路。脚本执行失败、输出不符、授权被拒、占用冲突和回执不明均停止。平台脚本的通路由原脚本与执行器决定，桌面和刷机保持各自的执行通路。
- 一项计划最多下发 256 次，重试计入，刷机包括进入下载模式、预览和写入三次。单条 Shell 命令最多 2048 字节，每个可选路用例最多 16 条。个人工位 TitanX 脚本和本地板卡任务每步最多 1000 轮，其他 TitanX 用例每步最多 100 轮。计划协调等待上限为七天加五分钟，单条命令仍使用原超时。
- 刷机前先在镜像库下载或上传并准备镜像，核对摘要和物理盘。`verify` 可填 `required`、`if-supported` 或 `none`。计划不接受临时 URL、任意磁盘路径或自动选盘。执行到这一步才会切换 USB 模式并预览实际布局。板号、USB 代次、目标盘、镜像或配套固件不匹配时不发起写入。具体范围和逐介质结果保存在原刷机任务。写盘确认涵盖计划中所有刷机步骤。
- 只有串口且已识别板号时，可用 `shell` 选择串口，需要当前终端已有可用 Shell。接口模式请从「用例 → 本地调试 → 串口 · 接口模式」运行单个串口用例。接口不能继承整板计划的权限。

## 用 MCP 运行

使用工位主用户、工位维护者或该板的维护者授权。调用前用 `list_devices` 核对板号、key 和当前 `connection_id`。不要预先占板，也不要把其他任务的占用凭证写入计划。每个步骤按原通路检查发起人的当前授权。

1. 用 `list_local_test_cases`、`get_team_test_case`、`list_visual_cases` 或 `list_downloaded_images` 读取需要的版本。调用 `run_test_plan`，传 `action="preview"`、`device`、`connection_id` 和上面的 `plan` 对象。预检读取定义、版本、接线及适用范围，不执行命令或写盘。预检不保证板卡启动后的状态。
2. 核对返回的 `steps`、`writes_disk` 和板卡身份。再次调用 `run_test_plan`，使用相同的板卡、连接和计划，改为 `action="start"`，加上这块板的 `review` 和唯一的 `request_id`。只有已获准覆盖所选盘时才传 `confirm_flash=true`。多板用 `targets` 数组替代顶层设备字段，每项各有 `device`、`connection_id`，启动时各加自己的 `review` 和 `request_id`，最多 20 项。所有板预检都成功且步骤完全相同时，`steps` 只在顶层返回一次。存在差异或错误时，逐项查看 `results`。每块板的 `review` 只适用于它自己的原连接。
3. 保存每块板的 `task_id`。用 `get_task`，传 `compact=true`、`until="terminal"` 和 `wait_seconds=45`，单次最多等待 45 秒。仍在运行时按原编号继续等。需要明细时用 `compact=false` 读取 `task.result.report`，通过每次尝试的 `task_id`、`run_id` 或 `platform_task_id` 回到原记录。`progress.degraded` 表示发生过换路或重试，可单独作为通路稳定性的验收条件。
4. `list_tasks(category="cases")` 查看工位记录。`list_team_test_cases(view="plans")` 按页读取平台分配，可用 `status="running"` 筛选运行中计划，或用 `plan_id` 单查一项。传入板卡与连接时仅看该板。
5. 启动响应丢失时先按原 `request_id` 查询 `get_task`。刷新或关闭网页不影响已提交的计划。`cancel_task` 阻止后续步骤，当前任务继续收尾，不能用它强停正在写盘的步骤。工位重启、授权失效或意外断线后查看原任务，保留已通过轮次和未确认的操作。确认结果并处理恢复后，再从执行记录复制计划、删去已完成步骤并重新预检。

在每一步首次写入下发意图前，工位会用计划发起人的原授权查设备目录。只有目录明确报告降级、原板号、设备键和连接仍完全匹配且板卡在线时，才会等待 200 毫秒、400 毫秒再查，每步最多额外查两次，单次核对含等待的预算为 5 秒。复查不会延长命令时限、占用换路次数或重发命令。只要本步已经记录过下发意图，后面再遇到目录降级就会停止。

当前步骤看 `progress.dispatch_check`，结束后看 `result.case_results` 或完整的 `result.report`。按 `step` 对齐记录，`directory_retries` 只计额外读取次数，没复查时可省略。正常核对通过的步骤没有这些字段。

| `dispatch_check` | 含义 |
| --- | --- |
| `directory-retrying` | 正在复查，等原任务返回 |
| `directory-recovered` | 已重新核实板卡和授权，用例结果仍以该步回执为准 |
| `directory-unavailable` | 目录暂不可用或核对超时，已停止下发 |
| `identity-changed` | 无法唯一匹配原在线板卡和连接，已停止下发 |
| `authorization-changed` | 原授权失效或访问被拒绝，已停止下发 |
| `cancelled` | 复查期间收到取消，未继续下发 |

父任务结束后，`get_task(compact=true)` 在 `result.case_results` 汇总有轮次的用例、图形和刷机步骤，以及带有下发核对信息的步骤。用 `step` 找到原步骤，按 `task_id` 查原任务。用例显示已确认通过的 `completed_rounds`、计划轮数 `total_rounds` 和可用的 `platform_task_id`。刷机显示 `skip_ec`、目标盘、校验方式及已取得的实际结果。双包分别看 `component_results.nor` 和 `component_results.system`。没有 EC 更新时可以没有 `ec_result`。早先通过的轮次仍然计入，整个计划能否通过还要看终态和每一步的要求。

首次设置、专用登录或先登录再检查桌面时，主用户和相应板卡的维护者可在图形步骤选择「仅使用已核实的 USB」。将 \`kind="visual"\`、\`stage="team-setup"\`、\`"team-login"\` 或 \`"team-login-desktop"\` 之一与 \`desktop_transport="usb"\` 一起保存。此选项只影响这一步。未填写时沿用原连接策略。原桌面授权、专用账号要求和保存的配置不变。

预检核对通路支持、权限和用例，\`steps[i].desktop_transport\` 返回请求值。启动时重新核对板卡、USB 调试连接和启动编号，无法核实时停止，不尝试网络。父任务 \`result.report[i].desktop_transport\` 和图形运行的 \`desktop_transport\` 均表示请求，连接成功后另看 \`desktop_connection.transport\`、\`provider\` 和 \`boot_id\`。缺少连接回执时不能据请求推定已连上。

有固定媒体样例的用例会在目录返回 `fixture` 和 `fixture_available`。预检缺少样例时会指出步骤号和文件名。可用时从 `steps[i].fixture` 核对文件名。执行器优先使用工位数据目录下的 `visual-fixtures`，该目录不存在时使用随包样例。预检检查文件和大小，实际运行仍需核对测试账号、会话和板上文件摘要。旧工位没有可用状态时沿用执行时检查。

团队首次设置的辅助功能菜单和语言筛选只有在已评审版本与内置操作一致时才附加中间图。前者使用按 Escape 前的画面，后者只允许输入公开文本 `English`，使用清除前的画面。`get_visual_case_run` 的 `results[i].setup_comparison` 用 `before_input`、`frame_id` 和 `current_frame_id` 关联本步骤两张原图。旧图只能对照，只有最新画面允许输入。缺少对照图时不能据此判通过。不会重判过往运行。

### 连续执行登录和桌面用例

相邻的 `team-login` 和 `team-login-desktop` 步骤可连续执行。每组开始前须退出已有的图形用户会话，包括已锁定的桌面。单独执行一条用例时沿用原来的登录规则。预检不连接桌面。请在 `steps[i].session_handoff` 中核对通过后要做的动作，最后一步没有该字段。

| 值 | 当前步骤通过后 | 下一步的要求 |
| --- | --- | --- |
| `verify-empty` | 错误口令已被拒绝，再检查一次没有用户桌面，不发注销命令 | 没有图形用户会话 |
| `lock` | 锁定本计划创建的专用远程桌面，读回锁定状态 | 恢复同一会话后检查桌面 |
| `logout` | 请专用账号正常注销，等待确认没有用户桌面 | 从登录页重新开始 |

每步分别申请板卡、核对连接、启动、账号及原会话，结束时关闭远程连接并归还板卡。不会强制注销或接管其他会话。取消会停止后续步骤，已经发出的操作仍须核对原回执。交接失败或结果未知时不会派发下一步。

在 `get_task` 的 `result.report[i]` 查看交接动作、`session_handoff_confirmed`、`desktop_cleanup_confirmed` 和 `lease_released`。紧凑模式在 `result.case_results` 返回同样的确认字段。通过 `attempts` 中的 `run_id` 查看 `get_visual_case_run`。核对 `plan_task_id`、`plan_step` 和前一步的 `previous_run_id`。锁定后接续须有 `login.resumed=true`，且 `login.desktop_handoff.session` 和 `boot_id` 均与前一步一致。桌面连接已关闭不代表用户已注销。

在登录后执行已核准的音量滑块用例时，执行器按两条拖动回执核对本步骤中的原始画面。`results[i].volume_comparison` 中 `initial_frame_id`、`frame_id` 和 `current_frame_id` 对应初始、调低和恢复画面。用 `initial_before_input` 和 `before_input` 对照原有回放，`initial_x`、`lower_x`、`current_x` 是滑块填充条的右端像素位置。只有滑块确实调低且恢复原位，才允许判通过。缺图、会话不明或无法定位同一滑块时不能判通过。此项仅检查界面，不测量音频输出。截图数量和输入预算保持不变。

若首次拖动前的滑块处于满格，调低后的画面能确认原轨道右缘，且两次拖动的起点和终点都落在对应手柄内，工位可将第二次拖动改为从当前手柄中心拖到原手柄右侧内部。只有实际调整时才会附带 `volume_comparison.restore_drag`，其中 `requested` 和 `actual` 分别为请求和下发坐标，`request_id` 对应原输入回执。位置不明确或起始未满时沿用请求坐标。全程最多拖动两次，恢复后填充条差一个像素也不能通过。

每步最多保存 4 张输入前截图，Base64 合计不超过 6 MiB。音量步骤优先保留两次拖动前的图。若先操作 7 次才打开声音页，`input_observations` 可能保留第 1、2、8、9 次输入前的图。每张图的 `input_index` 对应实际输入序号。此时 `initial_before_input=3`、`before_input=4` 指向数组中的第 3 和第 4 张图。旧回放仍可按保存顺序读取。

核准的团队视频播放步骤使用同一桌面会话中最近两次连续截图。中间只能有模型调用，第二张截图时间必须更晚。可从 `results[i].video_comparison` 找到 `previous` 和 `current`，用各自的 `replay_frame` 读取原图。`index` 是回放列表中从 1 开始的位置，`step` 和 `at` 是原工具步骤号和工位记录时间。`previous_ms` 和 `current_ms` 是模型从视频画面读到的播放毫秒数。计时需前进且模型须单独报告通过，图片不同本身不能证明播放成功。最后一次模型调用只能提交判定。缺少有效证据、未收到判定或在最后一次请求中混入动作均为无结论。

图形步骤连接桌面失败时，按原 `run_id` 查询 `get_visual_case_run`。尚未执行断言时，用例结论为 `INCONCLUSIVE`。如果已确认关闭原桌面并归还原预约，父任务记录 `failed / observed`。如果 `desktop_cleanup_confirmed` 或 `lease_released` 尚未确认为真，父任务记录 `interrupted / unknown`。两种情况都会停止后续步骤。桌面会话列表为空不能证明整板预约已归还，请用 `get_input_owner` 核对原预约编号和代次，避免重复执行。

在隔离的原生演示工位，可先用 `{"name":"模拟系统检查","steps":[{"kind":"check","systems":["demo"],"channels":["serial"]}]}` 验证预检、执行和回执。演示结果只验证调用链。实板的系统版本、首次设置、镜像和平台调度需要另行验收。
