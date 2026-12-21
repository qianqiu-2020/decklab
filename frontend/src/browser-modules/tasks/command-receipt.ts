import {active, createClient, lookup, stateLabel, taskError} from './client';
import type {BoardContext, CommandReceipt, SerialWindow, Task, TaskContext} from './model';
import {confirm} from './recovery';
import {SerialSteps} from './serial-steps';
import {commandLeaseLabel, serialWaitLabel, sshLoginLabel} from './presentation';

interface CommandUIOptions {
  byId: (id: string) => HTMLElement;
  fetch: typeof window.fetch;
  getView: () => TaskContext | null;
  managedPort?(key:string, connectionId:string):boolean;
  boardLabel: (view: TaskContext) => string;
  canRecover: () => boolean;
  notice: (text: string) => void;
  openLogs: () => void;
  refresh: () => void;
}

interface SerialReceiptPage {
  cursor: SerialWindow;
  decoder?: TextDecoder;
  next: number;
  text: string;
  message: string;
  label: string;
  busy: boolean;
}
interface CommandView {
  generation: number;
  context: BoardContext;
  board: string;
  task: Task;
  originalOpen: boolean;
  watchError: string;
  serial: SerialReceiptPage | null;
  recovery: '' | 'submitting' | 'needs-review';
}
const commandKinds = ['adb-command', 'ssh-command', 'serial-command'];
const commandStates = {checking:'正在核对 USB 和板卡身份', exited:'已收到退出回执',
  'auth-failed':'SSH 登录被拒绝，命令未执行', 'timed-out':'等待超时，板端结果未知',
  cancelled:'已停止等待，板端结果未知', unconfirmed:'未收到完整回执，请查看串口',
  'input-discarded':'已清理临时输入文件，本步未执行', 'input-unconfirmed':'临时输入文件清理未确认，请核对原任务',
  rejected:'命令未执行', unavailable:'执行通道暂不可用'};

function latestCommand(task: Task) {
  return task.result?.serial_receipt || task.result?.ssh_receipt || task.result?.adb_receipt || {};
}
function canRecoverCommand(task: Task, allowed: boolean) {
  return allowed && commandKinds.includes(task.kind) && !active(task)
    && Number.isFinite(task.updated)
    && task.result?.cleanup_confirmed === false && !task.result.recovery_confirmation;
}
function sameSerialWindow(first?: SerialWindow, second?: SerialWindow) {
  return first?.connection_id === second?.connection_id && first?.start_off === second?.start_off;
}
function commandTranslation(text: string) {
  return window.DeckLabI18n ? window.DeckLabI18n.translate(text) : text;
}
function formatCommandOutput(value: CommandReceipt, channel: 'stdout' | 'stderr') {
  if (value.output_redacted) return commandTranslation('已隐藏可能含无线凭据的输出');
  let text = value[channel] || '';
  const omitted = value[`${channel}_truncated_bytes`];
  if (omitted) text += '\n… ' + commandTranslation('省略 {bytes} 字节').replace('{bytes}', String(omitted));
  return text || commandTranslation('（无输出）');
}
function commandStatus(task: Task, latest: CommandReceipt, transport: string) {
  const state = task.state === 'interrupted' && latest.state === 'running' ? 'unconfirmed' : latest.state;
  const waitStatus = task.kind === 'serial-command' && serialWaitLabel(latest.wait_rx_bytes);
  const verifying = task.kind === 'serial-command' && task.progress?.phase === 'verifying-command';
  const receiptStatus = waitStatus || (verifying && active(task) ? '正在核对板端拼好的命令，本步尚未执行'
    : verifying && task.outcome === 'not-issued' && state === 'checking' ? '命令未执行'
    : task.kind === 'serial-command' && state === 'checking' ?
    (task.targets?.[0]?.serial === '' ? '正在核对串口连接' : '正在核对串口和板卡身份')
    : state === 'running' ? '等待 ' + transport + ' 回执'
    : state === 'disconnected' ? transport + ' 已断开，板端结果未知' : lookup(commandStates, state));
  return [latest.started_at && new Date(latest.started_at * 1000).toLocaleString(),
    task.command_index && '命令 #' + task.command_index,
    commandLeaseLabel(task),
    latest.identity_channel === 'uart' && '身份核对通路 · 串口',
    latest.identity_channel === 'adb' && '身份核对通路 · ADB',
    latest.transport_reused === true && '已复用 SSH 连接',
    latest.round && '第 ' + latest.round + ' 轮启动回执', receiptStatus || stateLabel(task.state),
    Number.isInteger(latest.exit_code) && '板端退出码 ' + latest.exit_code,
    !Number.isInteger(latest.exit_code) && Number.isInteger(latest.ssh_exit_code ?? latest.adb_exit_code)
      && transport + ' 客户端退出码 ' + (latest.ssh_exit_code ?? latest.adb_exit_code),
    task.error, '任务 ' + task.id, task.command_session_id && '命令会话 ' + task.command_session_id,
    task.command_session_id && task.request_id && '请求 ' + task.request_id].filter(Boolean).join(' · ');
}

export function createCommandReceipt(options: CommandUIOptions) {
  const {h, render, Fragment} = window.preact;
  const dialog = options.byId('adb-command-dialog') as HTMLDialogElement;
  const client = createClient(options.fetch);
  let generation = 0;
  let receipt: CommandView | null = null;

  function current(view: CommandView) {
    const target = options.getView();
    return view === receipt && dialog.open && !!target && (target.serial || '') === view.context.serial
      && target.key === view.context.key && target.connectionId === view.context.connectionId &&
      (!!target.serial || !!target.connectionId && !!options.managedPort?.(target.key,target.connectionId));
  }
  function paint(view: CommandView) {
    const task = view.task;
    const latest = latestCommand(task);
    const serial = view.serial;
    const fromSerial = task.kind === 'serial-command';
    const transport = fromSerial ? '串口' : task.kind === 'ssh-command' ? 'SSH' : 'ADB';
    const archive = (stream: 'stdout' | 'stderr') => {
      if (latest.output_redacted) return null;
      const id = latest[`${stream}_artifact_id`];
      if (latest[`${stream}_incomplete`]) return h('p', {role:'status'}, '输出超限或归档失败，仅保留回执预览。');
      if (!id) return null;
      const params = new URLSearchParams({id, key:view.context.key, serial:view.context.serial});
      return h('a', {href:'/api/artifact-download?' + params, download:''}, '下载完整' + (stream === 'stdout' ? '输出' : '标准错误'));
    };
    render(h(Fragment, {key:view.generation},
      h('div', {className:'agent-share-head'},
        h('strong', {id:'adb-command-title'}, fromSerial ? '串口命令回执' : transport + ' 命令回执'),
        h('form', {method:'dialog'}, h('button', {type:'submit'}, '关闭'))),
      h('p', {id:'adb-command-board', className:'log-note'}, view.board),
      h('p', {id:'adb-command-status', className:'log-note', role:'status'}, view.watchError || commandStatus(task, latest, transport)),
      task.kind === 'ssh-command' && latest.login_source && h('p', {className:'log-note'}, sshLoginLabel(latest.login_source)),
      h('section', {id:'adb-command-receipt', hidden:!latest.command},
        h('details', {id:'adb-command-original', open:view.originalOpen,
          onToggle:(event: import('preact').TargetedEvent<HTMLDetailsElement>) => { view.originalOpen = event.currentTarget.open; }},
          h('summary', null, '原命令'), h('pre', {id:'adb-command-text', 'data-i18n-ignore':''},
            latest.command_redacted ? commandTranslation('已隐藏含无线凭据的命令') : latest.command || '')),
        latest.local_case ? h(SerialSteps,{steps:latest.local_case.steps,unconfirmed:!active(task) || latest.state === 'unconfirmed'}) :
        h('div', null, h('strong', {id:'adb-command-output-title'}, fromSerial ? '串口输出' : '标准输出'),
          h('pre', {id:'adb-command-stdout', 'data-i18n-ignore':''}, formatCommandOutput(latest, 'stdout')), archive('stdout')),
        h('div', {id:'adb-command-error-output', hidden:fromSerial}, h('strong', null, '标准错误'),
          h('pre', {id:'adb-command-stderr', 'data-i18n-ignore':''}, formatCommandOutput(latest, 'stderr')), archive('stderr')),
        h('div', {className:'adb-command-actions'},
          h('button', {id:'adb-command-read-serial', type:'button', disabled:latest.output_redacted || !latest.serial_window || !!serial?.busy,
            onClick:() => readSerial(view)}, serial?.label || '查看本次串口'),
          h('button', {id:'adb-command-open-logs', type:'button', onClick:() => {
            if (current(view)) { dialog.close(); options.openLogs(); }
          }}, '打开串口归档'),
          h('button', {id:'adb-command-recover', type:'button', hidden:!canRecoverCommand(task, options.canRecover()),
          disabled:!!view.recovery, onClick:() => recover(view)},view.context.serial ? '确认命令已停止' : '确认停止并释放接口')),
        h('section', {id:'adb-command-serial', hidden:!serial, 'aria-busy':!!serial?.busy},
          h('p', {id:'adb-command-serial-status', className:'log-note', role:'status'}, serial?.message),
          h('pre', {id:'adb-command-serial-output', 'data-i18n-ignore':''}, serial?.text)))), dialog);
  }
  function update(view: CommandView, task: Task) {
    view.task = task;
    view.watchError = '';
    if (view.serial && (latestCommand(task).output_redacted || !sameSerialWindow(view.serial.cursor, latestCommand(task).serial_window))) view.serial = null;
    paint(view);
  }
  function open(record: Task | null | undefined) {
    const target = options.getView();
    const port = target && !target.serial && target.connectionId && options.managedPort?.(target.key,target.connectionId);
    if (!target || !record || !target.serial && !(port && record.kind === 'serial-command' &&
        record.targets?.length === 1 && record.targets[0].serial === '' && record.targets[0].connection_id === target.connectionId)) {
      options.notice('请先连接并识别板卡的串口');
      return;
    }
    const view: CommandView = {
      generation:++generation,
      context:{key:target.key,serial:target.serial || '',connectionId:target.connectionId},
      board:options.boardLabel(target) + (port ? ' · ' + target.connectionId : ' · SN ' + target.serial),
      task:record, originalOpen:commandKinds.includes(record.kind), serial:null, watchError:'', recovery:'',
    };
    receipt = view;
    paint(view);
    if (!dialog.open) dialog.showModal();
    if (active(record)) client.watch(record, view.context, task => update(view, task), () => current(view)).catch(error => {
      if (current(view) && active(view.task)) {
        view.watchError = taskError(error).message;
        paint(view);
      }
    });
  }
  dialog.addEventListener('close', () => { if (!dialog.open) receipt = null; });

  async function readSerial(view: CommandView) {
    const cursor = latestCommand(view.task).serial_window;
    if (!current(view) || !cursor || latestCommand(view.task).output_redacted || view.serial?.busy) return;
    const serial = view.serial || {
      cursor,next:cursor.start_off,text:'',message:'',label:'查看本次串口',busy:false,
    };
    view.serial = serial;
    const next = serial.next;
    const valid = () => current(view) && serial === view.serial;
    serial.busy = true;
    serial.message = '正在读取原串口…';
    paint(view);
    try {
      const data = await client.readSerialPage(view.context, cursor.connection_id, next);
      if (!valid()) return;
      const raw = Uint8Array.from(atob(data.data_b64), char => char.charCodeAt(0));
      const gap = data.gap ?? (data.off - raw.length > next);
      if (!serial.decoder || data.off - raw.length !== next) serial.decoder = new TextDecoder();
      serial.text = (serial.text + serial.decoder.decode(raw, {stream:true})).slice(-65536);
      serial.next = data.off;
      serial.message = (gap ? '原串口窗口的开头已归档。' : '')
        + '串口位置 ' + cursor.start_off + '–' + data.off + (data.alive ? '' : ' · 串口已断开');
      serial.label = data.more ? '继续读取串口' : '刷新本次串口';
    } catch (error) {
      const failure = taskError(error);
      if (valid()) serial.message = failure.status === 404 ? '原串口连接已更换，请查看串口归档。' : failure.message;
    } finally {
      if (valid()) { serial.busy = false; paint(view); }
    }
  }

  async function recover(view: CommandView) {
    if (!current(view) || view.recovery || !canRecoverCommand(view.task, options.canRecover())) return;
    const reason = window.prompt(commandTranslation(view.context.serial ?
      '请确认命令及相关进程均已停止并填写依据。此操作仅解除该命令的保护，整板预约由持有方释放。' :
      '确认原板端操作已停止后，填写判断依据。'))?.trim();
    if (!reason) return;
    const task = view.task;
    view.recovery = 'submitting';
    paint(view);
    try {
      const result = await confirm<Task>(client.request, task, reason);
      view.recovery = '';
      options.refresh();
      if (current(view)) update(view, result);
    } catch (error) {
      view.recovery = 'needs-review';
      options.refresh();
      if (current(view)) view.watchError = [commandTranslation('恢复尚未确认'), taskError(error).message,
        commandTranslation('请先查询原操作，不重复恢复')].join(' · ');
    } finally {
      if (current(view)) paint(view);
    }
  }
  return {open};
}
