import type {RoundInspection, TeamCommand, TeamRound} from './round-evidence-model';
import {roundStates, type Round} from './run-model';
import {PlanDetails, type ReceiptKind} from './team-catalogue';
import {serialWaitLabel, sshLoginLabel} from '../tasks/presentation';

const {h, Fragment} = window.preact;

export function RoundEvidence({view, states, copy, retry, logs, prefix = 'board-tests-'}: {
  prefix?:string;
  logs(next: boolean): void;
  view: RoundInspection | null; states: Record<string, string>; copy?: () => void; retry(): void;
}) {
  const row = view?.row;
  const title = row ? '第 ' + row.round + ' 轮' + (view.team ? '执行详情' : '串口日志') : '本轮串口日志';
  return h(Fragment, null,
    h('div', {class:'board-tests-log-head'},
      h('strong', {id:prefix+'log-title'}, title),
      h('div', {class:'board-tests-log-actions'},
        h('button', {id:prefix+'copy', type:'button', hidden:!view?.serial || !copy, onClick:copy}, '复制日志'),
        h('a', {id:prefix+'log-download', class:'log-download', hidden:!view?.download,
          href:view?.download?.url}, view?.download?.label || '下载串口'))),
    h('p', {id:prefix+'log-note', role:'status'}, view?.note || ''),
    h('div', {id:prefix+'command-results', class:'log-note', 'data-i18n-ignore':''},
      view?.evidence ? h(TeamEvidence, {data:view.evidence, states, plan:view.platformTaskId, view, logs}) : view?.retry
        ? h('button', {type:'button', onClick:retry}, '重新读取本轮')
        : view?.commands?.join(' · ')),
    h('pre', {id:prefix+'log', 'aria-label':'本轮原始串口日志', tabIndex:0,
      'data-i18n-ignore':'', hidden:!view?.serial, key:view?.signature}, view?.serial?.preview || ''));
}


export function RoundList({taskId, rows, selected, selectedCase, choose, page}: {
  page?: {start:number; end:number; total:number; busy:boolean; error:string; jump(n:number):void};
  taskId: string; rows: Round[]; selected?: number; selectedCase?:number; choose(row: Round): void;
}) {
  return h(Fragment, null,
    page && h('li', {class:'team-round-pages', key:taskId + '/pages'},
      h('div', null,
        h('button', {type:'button', disabled:page.busy || page.start <= 1,
          onClick:() => page.jump(page.start-1)}, '上一页'),
        h('span', {role:'status'}, page.start + '–' + page.end + ' / ' + page.total),
        h('button', {type:'button', disabled:page.busy || page.end >= page.total,
          onClick:() => page.jump(page.end+1)}, '下一页')),
      h('form', {onSubmit:(event:import('preact').TargetedSubmitEvent<HTMLFormElement>) => {
        event.preventDefault();
        if (!page.busy) page.jump(Number(new FormData(event.currentTarget).get('round')));
      }}, h('input', {name:'round', type:'number', 'aria-label':'轮次', placeholder:'轮次',
        min:1, max:page.total, required:true}), h('button', {type:'submit', disabled:page.busy}, '查看')),
      page.error && h('span', {role:'alert'}, page.error)),
    rows.map(row => h('li', {key:taskId + '/' + (row.task_case_id || '') + '/' + row.round},
    h('button', {type:'button', 'data-round':String(row.round), title:row.reason || '',
      'aria-pressed':String(row.round === selected && row.task_case_id === selectedCase), onClick:() => choose(row)},
    h('span', {class:'board-tests-round-label'},row.batchCode && h('small',{style:{display:'block',overflowWrap:'anywhere'}},row.batchCode),'第 ' + row.round + ' 轮'),
    h('span', {'data-state':row.status}, roundStates[row.status] || row.status)))));
}


function TeamEvidence({data, states, plan, view, logs}: {
  data: TeamRound; states: Record<string, string>; plan?: number; view: RoundInspection; logs(next:boolean):void;
}) {
  const commands = data.commands || [];
  const logSection = (key: string, label: string, content: string, expanded = false, source?: string) =>
    h('details', {key, ...(expanded ? {open:true} : {})},
      h('summary', null, label), h('pre', null, content),
      source && h('a', {href:source, target:'_blank', rel:'noopener noreferrer'}, '打开用例库中的脚本来源'));
  const phases: Record<string, string> = {network:'网络准备与检查', probe:'探测执行通道', prepare:'创建目录', upload:'上传并校验脚本', syntax:'检查脚本语法',
    execute:'执行脚本', cleanup:'清理脚本', command:'板端命令'};
  const channelNames: Record<ReceiptKind, string> = {'serial-command':'UART 串口','ssh-command':'SSH','adb-command':'ADB'};
  if (data.execution_mode === 'ai_visual') {
    return h(Fragment, null,
      h('p', null, 'TitanX 图形用例 · 在计划详情中选择对应轮次，查看步骤、判定原因和可用的回放。'),
      h(PlanDetails, {url:data.plan_url, plan, taskCase:data.round.task_case_id}),
      logSection('platform', '图形用例执行日志', data.logs?.join('\n') || '当前轮次暂无平台日志。', true),
      data.visual_sha256 && logSection('definition', '用例定义 SHA-256', data.visual_sha256),
      data.serial?.data && logSection('serial', '同期板卡串口日志', data.serial.data),
      data.serial?.limited && h('p', null, '串口归档预览已截断。'),
      ...(data.warnings || []).map((warning, index) => h('p', {key:index}, warning)));
  }
  const identityChannels: Record<string, string> = {uart:'UART 串口',adb:'ADB'};
  const label = (step: TeamCommand) => (step.scope === 'reservation' ? '同次占用 · ' : step.round ? '' : '作业共用 · ') +
    (phases[step.phase || ''] || '板端命令') + ' · ' + (channelNames[step.kind] || '通道未知') + ' · ' +
    (Number.isInteger(step.exit_code) ? '退出码 ' + step.exit_code : states[step.state] || step.state);
  const script = data.script || {};
  const target = data.target === 'pc' ? '上位机 Shell' : data.target === 'board' ? '板端 Shell' : '未记录执行位置';
  let source: string | undefined;
  if (data.script_url) {
    try {
      const url = new URL(data.script_url);
      if (['https:', 'http:'].includes(url.protocol) && !url.username && !url.password) source = url.href;
    } catch (_) { /* An invalid script source does not affect the archived transcript. */ }
  }
  return h(Fragment, null,
    data.script_sha256 && h('p', null, target + ' · SHA-256 ', h('code', null, data.script_sha256)),
    h(PlanDetails, {url:data.plan_url, plan, taskCase:data.round.task_case_id}),
    (data.next_log_cursor || view.logPages?.length) && h('div', {class:'team-log-pages'},
      h('button', {type:'button', disabled:view.loadingLogs || !view.logPages?.length,
        onClick:() => logs(false)}, '上一页日志'),
      h('span', {role:'status'}, (view.logPages?.length || 0) + 1),
      h('button', {type:'button', disabled:view.loadingLogs || !data.next_log_cursor,
        onClick:() => logs(true)}, '下一页日志'),
      view.logError && h('span', {role:'alert'}, view.logError)),
    data.logs?.length ? logSection('platform', '用例执行输出（' + data.logs.length + ' 条平台日志）', data.logs.join('\n'), true) : null,
    commands.length ? logSection('process', '本轮执行过程', commands.map(label).join('\n') +
      ((data.target === 'board' || !data.script_sha256) && !commands.some(step => step.phase === 'upload') ? '\n上传脚本 · 无匹配回执' : ''), true) : null,
    ...commands.map(step => logSection(step.id, label(step), [
      step.identity_channel && '板号核对通道 · ' + (identityChannels[step.identity_channel] || step.identity_channel),
      step.kind === 'ssh-command' && sshLoginLabel(step.login_source),
      step.kind === 'serial-command' && serialWaitLabel(step.wait_rx_bytes),
      step.command_redacted ? '已隐藏含无线凭据的命令' : '命令\n' + step.command,
      step.output_redacted ? '已隐藏可能含无线凭据的输出' :
        (step.kind === 'serial-command' ? '串口合并输出' : '标准输出') + '\n' + (step.stdout || '（空）'),
      !step.output_redacted && step.kind !== 'serial-command' && '标准错误\n' + (step.stderr || '（空）'),
      !step.output_redacted && step.stdout_truncated_bytes && '输出省略 ' + step.stdout_truncated_bytes + ' 字节',
      !step.output_redacted && step.stderr_truncated_bytes && '标准错误省略 ' + step.stderr_truncated_bytes + ' 字节',
      step.error, 'DeckLab 任务 ' + step.id].filter(Boolean).join('\n\n'))),
    data.target !== 'pc' && logSection('script', '用例脚本' + (script.stdin_size ? '（' + script.stdin_size + ' 字节）' : ''),
      [script.script_preview || '此执行记录未保存脚本正文。', (script.stdin_size || 0) > 65536 && '仅显示前 64 KiB。',
        script.matched_digest && '正文来自本板另一份上传回执，已核对本轮上传的 SHA-256。',
        script.stdin_sha256 && '上传时的 SHA-256 · ' + script.stdin_sha256].filter(Boolean).join('\n'), false, source),
    logSection('serial', '同期板卡串口日志', data.serial?.data || '该时段未找到串口归档行。'),
    data.serial?.limited && h('p', null, '串口归档预览已截断。'),
    ...(data.warnings || []).map((warning, index) => h('p', {key:index}, warning)));
}
