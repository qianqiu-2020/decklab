/* Diagnostics share one report model across the Web, device and task entry points. */
import type {CaptureEvent} from '../device-directory/model';
import {serialWarning, shortGap, type SerialConflict} from '../device-directory/serial-conflict';
import {time, translate, known, errorText, sideError, addTo, type Field, type Section,
  type SupportState, type Report, type WindowLog, type View as ReportView} from './report-model';
import {draw as drawReport} from './report-view';
import {load as stationReport} from './station-report';
import {SupportPicker} from './support-logs';
import {createRequest} from '../tasks/client';
import {confirm, confirmAttempt, terminate} from '../tasks/recovery';
import {describeTask, type Task} from './task-report';


interface CaptureGap {at: number; from: number; to: number}
interface DeviceContext {
  key: string;
  serial?: string;
  connectionId?: string;
  lastCaptureGap?: CaptureGap;
}

interface Controller {actor?: string; client_id?: string; scope?: string}
interface Board {
  serial?: string;
  reported_serial?: string;
  info?: {reported_serial?: string; serial_source?: string; identity_status?: string; ts?: number};
  connection_id?: string;
  state?: string;
  dev?: string;
  last_dev?: string;
  by_path?: string;
  last_path?: string;
  alive?: boolean;
  capture_paused?: boolean;
  profile?: string;
  settings_pending?: boolean;
  serial_settings?: {baud?: number; data_bits?: number; parity?: string; stop_bits?: number};
  capture_started?: number;
  bytes?: number;
  last_rx?: number;
  last_health_check?: number;
  log?: string;
  log_error?: string;
  fail_count?: number;
  rescue_note?: string;
  serial_conflict?: SerialConflict;
  serial_health?: {running?: boolean; status?: string; reason?: string;
    last_attempt?: number; last_success?: number; next_check?: number; no_rx_since?: number};
  input_owner?: Controller | null;
  operation?: {kind?: string; id?: string};
  capture_events?: CaptureEvent[];
  probe_mode?: string;
  ssh_settings?: {os_family?: string};
  identity_error?: string;
}
interface Hardware {
  wiring?: {name?: string; number?: number};
  actions?: string[];
  supported?: boolean;
}
interface TerminalSession {
  alive?: boolean;
  kind: string;
  sid: string;
  terminal_state?: {controller?: Controller | null};
}
interface Activation {
  revision?: string;
  active_revision?: string;
  activation?: {state?: string; revision?: string; mode?: string; phase?: string; blocker?: string;
    http_status?: number; steps?: {phase: string; at_ms: number}[]};
}
interface DiagnosticsOptions {
  byId: (id: string) => HTMLElement;
  fetch: typeof fetch;
  formatBytes: (bytes: number) => string;
  copyText: Window['DeckLabUI']['copyText'];
  getBoard: (key: string) => Board | undefined;
  isCurrent: (context: DeviceContext) => boolean;
  controllerName: (controller?: Controller | null) => string;
  canRecover: (kind?: string) => boolean;
  imageRecovered?: () => void;
}
interface OpenReport extends ReportView {
  context: DeviceContext | null;
  load: () => Promise<Report>;
  revision: number;
}

const boardStates = {online:'在线', pending:'待识别', offline:'离线'};
const probeModes = {linux:'内置 Linux 探测', custom:'自定义 shell 命令', manual:'仅使用终端'};
const healthStates = {pending:'等待首次检查', waiting:'等待空闲控制台', ok:'往返检查通过', error:'往返检查异常'};
const osNames = {debian:'Debian', bianbu:'Bianbu', buildroot:'Buildroot'};
const captureLabels = {'serial-capture-started':'开始采集', 'serial-capture-paused':'采集暂停',
  'serial-collector-stopped':'采集器停止', 'serial-reader-disconnected':'串口读取中断',
  'serial-archive-write-failed':'归档写入失败', 'serial-archive-write-resumed':'归档恢复写入',
  'browser-replay-gap':'网页无法连续补读，已用快照恢复画面'};
const activationPhases = {'validating-settings':'核对保存的配置', 'checking-web-listener':'检查网页监听地址',
  'checking-service-paths':'检查服务目录', 'checking-backend-config':'检查硬件后端配置',
  'checking-collector-idle':'检查采集器是否空闲', 'waiting-collector-ready':'等待采集器就绪',
  'requesting-collector-restart':'请求采集器重启', 'waiting-collector-revision':'等待采集器加载配置',
  'collector-revision-active':'采集器已加载配置', 'restarting-web':'重启网页服务',
  'restarting-backend':'重启硬件后端', 'restarting-windows':'重启 Windows 服务',
  'revision-active':'已确认加载目标配置'};

function accessDenied(error: unknown): boolean {
  return error instanceof Error && 'status' in error && (error.status === 401 || error.status === 403);
}

export function create(options: DiagnosticsOptions) {
  const dialog = options.byId('diagnostics-dialog') as HTMLDialogElement;
  const requestTask = createRequest(options.fetch);
  let active: OpenReport | null = null;
  let support: SupportState | undefined, supportRevision = 0;
  function updateSupport(next?: SupportState) {
    // A share response also carries the private link. Never put it in a report.
    support = next && {available:next.available, id:next.id, expires:next.expires, logs:next.logs};
    if (active?.label === '运行状态' && !active.supportBusy) {
      if (active.support?.id !== support?.id) active.manualCopy = undefined;
      if (support?.id || !support?.available) active.picker = undefined;
      active.support = support;
      draw();
    }
  }
  let pollTimer: number | undefined;

  async function request<T>(url: string): Promise<T> {
    const response = await options.fetch(url, {cache:'no-store'});
    if (!response.ok) throw Object.assign(new Error('HTTP ' + response.status), {status:response.status});
    return response.json();
  }

  function size(value?: number): string {
    return value != null && Number.isFinite(value) ? options.formatBytes(value) : '';
  }

  async function activation(): Promise<Report> {
    const snapshot = await request<Activation>('/api/settings');
    const attempt = snapshot.activation || {};
    const sections: Section[] = [], section = addTo(sections);
    section('配置修订', [['已保存的配置修订', snapshot.revision], ['当前生效的配置修订', snapshot.active_revision],
      ['加载状态', translate(snapshot.active_revision === snapshot.revision ? '配置已生效' : '已保存的配置待应用')]]);
    section('最近一次应用', [['状态', known({idle:'暂无应用记录', applying:'正在应用', applied:'已确认加载目标配置',
      failed:'应用失败', unknown:'结果未知', interrupted:'已中断'}, attempt.state || 'idle')],
      ['目标修订', attempt.revision],
      ['重启范围', known({web:'网页服务', 'web-and-collector':'网页服务和采集器',
        backend:'硬件后端', windows:'Windows 主程序'}, attempt.mode)],
      ['阶段', known(activationPhases, attempt.phase)],
      ['阻塞原因', known({'active-api':'还有 API 操作未完成', 'active-tasks':'后台任务仍在运行',
        'board-holds':'存在刷机占用或恢复保留', 'serial-occupied':'串口有进行中的操作或输入占用',
        'file-transfer':'文件传输仍在运行', 'session-starting':'SSH 仍在建立连接'}, attempt.blocker)],
      ['HTTP 状态', attempt.http_status]]);
    if (Array.isArray(attempt.steps)) section('执行经过', attempt.steps.map(step =>
      [known(activationPhases, step.phase), time(step.at_ms / 1000)]));
    return {sections};
  }

  function query(ctx: DeviceContext): string {
    return 'key=' + encodeURIComponent(ctx.key) + '&serial=' + encodeURIComponent(ctx.serial || '')
      + (ctx.connectionId ? '&connection_id=' + encodeURIComponent(ctx.connectionId) : '');
  }

  async function device(ctx: DeviceContext): Promise<Report> {
    const board = options.getBoard(ctx.key);
    if (!board || (ctx.connectionId && board.connection_id !== ctx.connectionId)) {
      throw new Error(translate('设备连接已变化，请重新打开诊断。'));
    }
    const scope = query(ctx);
    const results = await Promise.allSettled([
      ctx.serial ? request<Hardware>('/api/hardware?' + scope) : Promise.resolve<Hardware>({}),
      request<{sessions?: TerminalSession[]}>('/api/sessions?' + scope),
      request<{capture_events?: CaptureEvent[]}>('/api/activity?capture=1&' + scope),
    ]);
    // Session reads have the same board scope as this dialog. A denial
    // must not leave the last successful board snapshot available to copy.
    const sessionResponse = results[1];
    if (sessionResponse.status === 'rejected' && accessDenied(sessionResponse.reason)) throw sessionResponse.reason;
    const health = board.serial_health || {}, info = board.info || {}, uart = board.serial_settings || {};
    const hardware = results[0].status === 'fulfilled' ? results[0].value || {} : {};
    const wiring = hardware.wiring || {};
    const sessions = sessionResponse.status === 'fulfilled' ? sessionResponse.value?.sessions : undefined;
    const capture = results[2].status === 'fulfilled' ? results[2].value?.capture_events : undefined;
    const owner = board.input_owner || {}, operation = board.operation || {};
    const sections: Section[] = [], section = addTo(sections);
    section('串口采集', [['设备状态', known(boardStates, board.state)], ['串口', board.dev || board.last_dev],
      ['串口位置', board.by_path || board.last_path], ['连接编号', board.connection_id],
      ['采集状态', typeof board.alive !== 'boolean' ? '' : translate(board.capture_paused ? '已暂停' : board.alive ? '采集中' : '未连接')],
      ['串口配置', board.profile], ['待应用设置', board.settings_pending ? translate('重新连接串口时生效') : ''],
      ['波特率', uart.baud], ['数据位 / 校验 / 停止位', uart.data_bits ? [uart.data_bits, uart.parity, uart.stop_bits].join(' / ') : ''],
      ['采集开始', time(board.capture_started)], ['收到数据', size(board.bytes)],
      ['主机采集检查', time(board.last_health_check)],
      ['最后收到数据', time(board.last_rx) || (board.alive ? translate('本次连接尚未收到数据') : '')],
      ['日志文件', board.log], ['日志错误', board.log_error], ['连续打开失败', board.fail_count || ''],
      ['最近一次恢复', board.rescue_note]]);
    const conflict = serialWarning(board, translate);
    section('串口健康', [['外部串口占用', conflict ? conflict.label + ' · ' + conflict.detail : '', 'warning'],
      ['串口接收', board.alive && health.no_rx_since
      ? time(health.no_rx_since) + ' · ' + translate('采集器在线，串口命令发出后一直未收到数据。') : '', 'warning'],
      ['主动收发检查', health.running ? translate('正在检查') : known(healthStates, health.status)],
      ['检查原因', health.reason], ['上次检查', time(health.last_attempt)], ['上次通过', time(health.last_success)],
      ['下次检查', time(health.next_check)], ['串口输入占用', owner.scope === 'board' ? '' : owner.actor || translate('无')],
      ['运行中的操作', operation.kind], ['操作编号', operation.id]]);
    const timeline = (capture || board.capture_events || []).slice();
    if (ctx.lastCaptureGap) timeline.push({event:'browser-replay-gap', ...ctx.lastCaptureGap});
    timeline.sort(function (a, b) { return b.at - a.at; });
    // Collapse the two boundaries only when the collector paired them.
    // Independent failures and legacy events stay visible, even if close in time.
    const paired = new Set(timeline.filter(e => e.event === 'serial-capture-started' && shortGap(e.reconnect_ms)
      && e.disconnected_at && e.disconnected_at <= e.at).map(e => e.disconnected_at));
    section('串口连续性', timeline.filter(e => e.event !== 'serial-reader-disconnected' || !paired.has(e.at)).map(function (event) {
      if (event.event === 'serial-capture-started' && shortGap(event.reconnect_ms)) {
        return [translate('串口已重连'), time(event.at) + ' · ' + event.reconnect_ms + ' ms'];
      }
      const position = event.event === 'browser-replay-gap' ? event.from + ' → ' + event.to
        : [event.connection_id, size(event.received)].filter(Boolean).join(' · ');
      return [known(captureLabels, event.event), time(event.at) + ' · ' + position];
    }));
    section('板卡身份', [['板卡序列号', board.serial], ['固件原始编号', board.reported_serial || info.reported_serial],
      ['身份来源', info.serial_source], ['身份状态', known({confirmed:'已确认', provisional:'待确认'}, info.identity_status)],
      ['探测方式', known(probeModes, board.probe_mode)], ['当前识别的系统', known(osNames, board.ssh_settings?.os_family)],
      ['识别时间', time(info.ts)], ['识别异常', board.identity_error]]);
    const liveSessions = sessions?.filter(function (s) { return s.alive !== false && ['adb', 'ssh'].includes(s.kind); });
    const controllers: Field[] = (liveSessions || [])
      .filter(session => session.terminal_state && Object.prototype.hasOwnProperty.call(session.terminal_state, 'controller'))
      .map(session => [session.kind.toUpperCase() + ' 控制者 · ' + session.sid.slice(-6),
        options.controllerName(session.terminal_state?.controller)]);
    section('会话与硬件控制', [['打开的 SSH 会话', liveSessions?.filter(function (s) { return s.kind === 'ssh'; }).length],
      ['打开的 ADB 会话', liveSessions?.filter(function (s) { return s.kind === 'adb'; }).length],
      ...controllers, ['板级执行占用', owner.scope === 'board' ? options.controllerName(owner) : ''],
      ['会话读取失败', sideError(results[1])],
      ['电源与启动', !ctx.serial ? translate('识别设备后可查看控制槽位') : typeof hardware.supported !== 'boolean'
        ? '' : translate(hardware.supported && hardware.actions?.length ? '可用' : '未配置或不支持')],
      ['控制器槽位', wiring.name != null ? wiring.name + ' / ' + wiring.number : ''],
      ['可用控制动作', hardware.actions?.join(', ')], ['硬件信息读取失败', sideError(results[0])]]);
    return {sections};
  }

  async function task(ctx: DeviceContext | null, id: string): Promise<Report> {
    // The history query already established board involvement. A current
    // connection or all-target serial filter would hide old and two-board tasks.
    const url = '/api/task?id=' + encodeURIComponent(id) + (ctx ? '&key=' + encodeURIComponent(ctx.key) : '');
    const response = await request<{task?: Task}>(url);
    if (response.task?.id !== id) throw new Error(translate('任务响应与请求不匹配'));
    return describeTask(ctx, response.task, size, options.canRecover);
  }

  function current(state: OpenReport): boolean {
    return active === state && dialog.open && (!state.context || options.isCurrent(state.context));
  }

  function draw() {
    const view = active, report = view?.report;
    drawReport(dialog, view, {close, loadSerial, recoverTask, terminateTask,
      showImageTask:id => {
        if (view && current(view) && view.report === report)
          open('任务详情', view.context, () => task(view.context, id));
      },
      refresh:() => { if (view) void refresh(view); },
      copy:() => { if (view) copyReport(view); },
      toggleLogs:() => { if (view) toggleLogs(view); },
      redraw:() => { if (view && current(view)) draw(); },
      support:action => { if (view) void shareSupport(view, action); },
      copyText:text => {
        if (view && current(view) && view.report === report) options.copyText(text);
      }});
  }

  function toggleLogs(view:OpenReport) {
    if (!current(view) || !view.support?.available || view.support.id || view.supportBusy) return;
    view.manualCopy = undefined;
    if (view.picker) {
      view.picker = undefined;
      draw();
      return;
    }
    const picker = new SupportPicker(request, () => {
      if (view.picker === picker && current(view)) draw();
    }, options.formatBytes);
    view.picker = picker;
    void picker.loadTasks();
    void picker.loadDevices();
  }

  async function shareSupport(view: OpenReport, action: 'share' | 'report' | 'stop') {
    if (!current(view) || !view.support || view.supportBusy) return;
    const logs = view.picker?.selection;
    if (action === 'share' && view.picker && !logs) return;
    const id = view.support.id, revision = ++supportRevision;
    const latest = () => revision === supportRevision && current(view);
    view.supportBusy = true;
    view.manualCopy = undefined;
    view.status = '';
    draw();
    let problem = '';
    try {
      const response = await options.fetch('/api/support', action === 'report' ? {cache:'no-store'} : {
        method:'POST', redirect:'error', headers:{'Content-Type':'application/json'},
        body:JSON.stringify(id ? {action, id} : {action, logs}),
      });
      if (!response.ok) {
        if (logs && response.status === 404) problem = '未找到所选任务或串口归档。可单独选择刷机日志。';
        if (response.status === 409) problem = '共享状态已变化，请核对当前链接。';
        throw new Error();
      }
      const data = await response.json();
      if (revision !== supportRevision) return;
      updateSupport(action === 'report' ? data.support : data);
      if (!latest()) return;
      if (action === 'stop') {
        view.status = translate('已停止诊断共享');
      } else {
        const value = action === 'report' ? JSON.stringify(data.report, null, 2) : data.link;
        if (typeof value !== 'string' || !value) throw new Error();
        if (options.copyText(value, true, dialog)) {
          view.status = translate(action === 'report' ? '已复制脱敏报告' : '已复制临时诊断链接');
        } else {
          view.manualCopy = value;
          view.status = translate('浏览器未允许复制，请手动复制。');
        }
      }
    } catch (_) {
      // A lost response may already have created or revoked the link.
      // Read the original state, never repeat the write automatically.
      try {
        const access = await request<{support?:SupportState}>('/api/access');
        if (revision === supportRevision) updateSupport(access.support);
      } catch (_) { /* A later access poll will reconcile the state. */ }
      if (latest()) view.status = translate(problem || '未收到诊断结果，请核对共享状态。');
    } finally {
      view.supportBusy = false;
      if (latest()) {
        view.support = support;
        if (support?.id || !support?.available) view.picker = undefined;
        draw();
      }
    }
  }

  async function recoverTask(view: Report) {
    const state = active, task = view.task, recovery = task?.recovery;
    if (!state || !task || !recovery || recovery.submitted || state.busy || !options.canRecover(recovery.kind)
        || !current(state) || state.report !== view) return;
    const image = recovery.kind === 'image-prepare';
    const question = image
      ? '请先确认原镜像准备进程已停止。释放缓存占用会保留原包，不会重试或刷板。确认释放？'
      : recovery.driverHold
      ? '请核对板卡和控制器，确认上一次操作已停止。释放后允许新的操作，不会重发指令或更改原结果。确认释放？'
      : '仅在已独立确认原任务和外部执行进程停止后恢复。恢复不代表操作成功，也不会回滚板卡改动。是否确认已停止？';
    if (!window.confirm(translate(question))) return;
    const reason = window.prompt(translate('填写已确认原执行停止的核查说明（必填）'))?.trim();
    if (!reason) return;
    const revision = state.revision;
    const latest = () => current(state) && state.report === view && state.revision === revision;
    recovery.submitted = true;
    state.busy = true;
    draw();
    try {
      const receipt = image
        ? await confirmAttempt<Task>(requestTask, recovery, {}, '/api/task?id=' + encodeURIComponent(recovery.id), reason)
        : await confirm<Task>(requestTask, recovery, reason);
      if (image) options.imageRecovered?.();
      if (!latest()) return;
      state.report = {...describeTask(state.context, receipt, size, options.canRecover), windowLog:view.windowLog};
      state.status = translate(image ? '已释放镜像占用。请到镜像商店的「已下载」重新准备镜像。' : '已人工恢复执行占用；原任务结果保持不变');
    } catch (error) {
      if (latest()) {
        state.status = [translate('恢复尚未确认'), errorText(error), translate('请先查询原操作，不重复恢复')].join(' · ');
      }
    } finally {
      if (current(state) && state.revision === revision) {
        state.busy = false;
        draw();
      }
    }
  }

  async function terminateTask(view: Report) {
    const state = active, task = view.task, termination = task?.termination;
    if (!state || !task || !termination || termination.submitted || state.busy || !options.canRecover()
        || !current(state) || state.report !== view) return;
    if (!window.confirm(translate('强制终止只结束这条任务记录，不代表原操作成功，也不会回滚板卡改动。若执行线程仍在运行，采集器会拒绝。是否继续？'))) return;
    const reason = window.prompt(translate('填写判断执行线程已停止的依据（必填）'))?.trim();
    if (!reason) return;
    const revision = state.revision;
    const latest = () => current(state) && state.report === view && state.revision === revision;
    termination.submitted = true;
    state.busy = true;
    draw();
    try {
      const receipt = await terminate<Task>(requestTask, termination, reason);
      if (!latest()) return;
      state.report = {...describeTask(state.context, receipt, size, options.canRecover), windowLog:view.windowLog};
      state.status = translate('已终止该任务；原占用转入待恢复，板卡改动保持不变');
    } catch (error) {
      if (latest()) {
        state.status = [translate('终止未生效'), errorText(error), translate('请刷新任务详情后核对')].join(' · ');
      }
    } finally {
      if (current(state) && state.revision === revision) {
        state.busy = false;
        draw();
      }
    }
  }

  async function loadSerial(view: Report) {
    const state = active, url = view.task?.serialUrl;
    if (!state || !current(state) || state.report !== view || !url || view.readingWindow || view.windowLog) return;
    const revision = state.revision;
    const latest = () => current(state) && state.report === view && state.revision === revision;
    view.readingWindow = true;
    draw();
    try {
      const log = await request<WindowLog>(url);
      if (latest()) view.windowLog = log;
    } catch (error) {
      if (latest()) state.status = errorText(error);
    } finally {
      view.readingWindow = false;
      if (current(state) && state.report === view) draw();
    }
  }

  function stopPolling() {
    clearTimeout(pollTimer);
    pollTimer = undefined;
  }

  function schedulePoll(state: OpenReport) {
    if (!current(state) || !state.report?.task?.running) return;
    pollTimer = setTimeout(() => {
      pollTimer = undefined;
      if (!current(state)) return;
      if (state.report?.readingWindow) schedulePoll(state);
      else void refresh(state, true);
    }, 1500);
  }

  async function refresh(state: OpenReport, background = false) {
    if (!current(state) || state.busy) return;
    stopPolling();
    const revision = ++state.revision;
    const latest = () => current(state) && revision === state.revision;
    state.busy = true;
    if (!background) {
      state.status = '正在读取诊断…';
      draw();
    }
    try {
      const next = await state.load();
      if (!latest()) return;
      if (background && state.report?.readingWindow) return;
      state.report = background ? {...next, windowLog:state.report?.windowLog} : next;
      state.status = translate('读取时间') + ' ' + new Date().toLocaleString();
    } catch (error) {
      if (latest()) {
        if (accessDenied(error) || (error instanceof Error && 'status' in error && error.status === 404)) state.report = null;
        state.status = translate('读取诊断失败') + ' · ' + errorText(error);
      }
    } finally {
      if (latest()) {
        state.busy = false;
        draw();
        schedulePoll(state);
      }
    }
  }

  function open(label: string, context: DeviceContext | null, load: OpenReport['load']) {
    stopPolling();
    const view: OpenReport = {label, context, load, revision:0, status:'', busy:false, report:null};
    if (label === '运行状态') view.support = support;
    active = view;
    draw();
    if (!dialog.open) dialog.showModal();
    void refresh(view);
  }

  function copyReport(state: OpenReport) {
    if (!current(state) || state.busy || !state.report?.sections.length) return;
    const lines = state.report.sections.flatMap(section => [
      translate(section.title),
      ...section.fields.map(([label, value]) => translate(label || '') + ' ' + String(value)),
    ]);
    options.copyText([translate(state.label), translate(state.status), ...lines].join('\n'));
  }

  function clear() {
    stopPolling();
    active = null;
    draw();
  }

  function close() {
    dialog.close();
    clear();
  }

  dialog.addEventListener('close', () => {
    if (!dialog.open && active) clear();
  });
  draw();
  return {
    updateSupport,
    system: () => open('运行状态', null, () => stationReport(request, window.location.origin, options.formatBytes)),
    activation: () => open('配置应用详情', null, activation),
    device: (ctx: DeviceContext | null) => { if (ctx) open('设备诊断', ctx, () => device(ctx)); },
    task: (ctx: DeviceContext | null, id: string) => open('任务详情', ctx, () => task(ctx, id)),
    selectionChanged: () => { if (active?.context && dialog.open) close(); },
  };
}
