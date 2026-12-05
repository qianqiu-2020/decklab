/* Diagnostics share one report model across the Web, device and task entry points. */
const deckLabDiagnostics = (function (global: Window) {
  'use strict';

  const {h, render, Fragment} = global.preact;
  type Value = string | number | boolean | null | undefined;
  type Field = readonly [label: string | undefined, value: Value];
  type Section = {title: string; fields: Field[]};
  type AddSection = (title: string, fields: Field[]) => void;

  interface CaptureGap {at: number; from: number; to: number}
  interface DeviceContext {
    key: string;
    serial?: string;
    connectionId?: string;
    lastCaptureGap?: CaptureGap;
  }

  interface Controller {actor?: string; client_id?: string; scope?: string}
  interface CaptureEvent {
    event: string;
    at: number;
    connection_id?: string;
    received?: number;
    from?: number;
    to?: number;
  }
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
    log?: string;
    log_error?: string;
    fail_count?: number;
    rescue_note?: string;
    serial_health?: {running?: boolean; status?: string; reason?: string;
      last_attempt?: number; last_success?: number; next_check?: number};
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
  interface WebHealth {
    version?: string;
    backend_transport?: string;
    listeners?: {http_port?: number; https?: {state?: string; port?: number; certificate?: string; phase?: string}};
  }
  interface CollectorHealth {
    version?: string;
    started?: number;
    online?: number;
    pending?: number;
    offline?: number;
    logging_ok?: boolean;
    storage?: {free?: number; total?: number};
    log_errors?: unknown[];
  }
  interface Activation {
    revision?: string;
    active_revision?: string;
    activation?: {state?: string; revision?: string; mode?: string; phase?: string; blocker?: string;
      http_status?: number; steps?: {phase: string; at_ms: number}[]};
  }
  interface Task {
    id: string;
    kind: string;
    request_id?: string;
    actor?: string;
    state?: string;
    outcome?: string;
    cancel_requested?: boolean;
    error?: string;
    created?: number;
    updated?: number;
    progress?: {phase?: string; done?: number; total?: number; stages?: {phase: string; at_ms: number; endpoint?: string}[];
      channel?: string; source_channel?: string; destination_channel?: string;
      transfer?: {source?: {channel?: string; started_at?: number}; destination?: {channel?: string; started_at?: number}}};
    targets?: {resolved_serial?: string; serial?: string; connection_id?: string}[];
    flash_targets?: {target_id?: string; generation?: string}[];
    flash?: {slot_control?: object; identify_attachment?: object};
    result?: {
      code?: string;
      sid?: string;
      channel?: string;
      source_channel?: string;
      destination_channel?: string;
      desktop_route?: string;
      serial_receipt?: {state?: string};
      adb_receipt?: {state?: string};
      ssh_receipt?: {state?: string};
      ssh_enable_receipt?: {state?: string};
      artifact?: {name?: string; size?: number; sha256?: string};
      download?: {name?: string; transport?: string; http_status?: number; redirects?: number;
        declared_bytes?: number; cache_reservation_bytes?: number; checksum?: string};
      image?: {name?: string};
      duration_ms?: number;
      control?: {provider?: string; controller?: string; driver?: string; slot?: number;
        acknowledged?: boolean; observation?: string; driver_receipt_id?: string; transport?: string};
      provider?: string;
      control_result?: string;
      driver_receipt_id?: string;
      identity_task_id?: string;
      note?: string;
      cleanup_confirmed?: boolean;
      recovery_confirmation?: {confirmed_stopped?: boolean; actor?: string; confirmed_at?: number; reason?: string};
    };
  }
  interface WindowLog {from?: number; to?: number; data?: string; limited?: boolean}
  interface TaskActions {
    id: string;
    running: boolean;
    summary: string;
    serialUrl?: string;
    recovery?: {updated: number; kind: string; submitted?: boolean};
  }
  interface Report {
    sections: Section[];
    task?: TaskActions;
    readingWindow?: boolean;
    windowLog?: WindowLog;
  }
  interface DiagnosticsOptions {
    byId: (id: string) => HTMLElement;
    fetch: typeof fetch;
    formatBytes: (bytes: number) => string;
    copyText: (text: string) => void;
    getBoard: (key: string) => Board | undefined;
    isCurrent: (context: DeviceContext) => boolean;
    controllerName: (controller?: Controller | null) => string;
    canRecover: () => boolean;
  }
  interface OpenReport {
    label: string;
    context: DeviceContext | null;
    load: () => Promise<Report>;
    revision: number;
    status: string;
    busy: boolean;
    report: Report | null;
  }
  interface ReportProps {
    report: Report;
    copyText: DiagnosticsOptions['copyText'];
    loadSerial: (report: Report) => void;
    recoverTask: (report: Report) => void;
  }

  const taskStates = {queued:'等待执行', running:'执行中', completed:'已完成', failed:'失败', cancelled:'已取消', interrupted:'已中断'};
  const outcomes = {'not-issued':'尚未发出', issued:'请求已发出', acknowledged:'执行方已确认', observed:'已观察到结果', verified:'已校验', unknown:'结果未知'};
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

  function translate(value: string): string {
    return global.DeckLabI18n ? global.DeckLabI18n.translate(value) : value;
  }

  function time(value?: number): string {
    return value != null && value > 0 ? new Date(value * 1000).toLocaleString() : '';
  }

  function known(table: Record<string, string>, value?: string): string | undefined {
    return value !== undefined && Object.prototype.hasOwnProperty.call(table, value) ? translate(table[value]) : value;
  }

  function errorText(error: unknown): string {
    return error instanceof Error ? error.message : String(error);
  }

  function accessDenied(error: unknown): boolean {
    return error instanceof Error && 'status' in error && (error.status === 401 || error.status === 403);
  }

  function sideError(result: PromiseSettledResult<unknown>): string {
    return result.status === 'rejected' ? errorText(result.reason) : '';
  }

  function addTo(sections: Section[]): AddSection {
    return (title, rows) => {
      const fields = rows.filter(([, value]) => value !== '' && value != null);
      if (fields.length) sections.push({title, fields});
    };
  }

  function ReportSection({title, fields}: Section) {
    return h(Fragment, null, h('h3', null, title), h('dl', null,
      fields.map(([label, value], index) => h(Fragment, {key: index},
        h('dt', null, label), h('dd', {'data-i18n-ignore':''}, String(value))))));
  }

  function downloadSerial(id: string, data: string) {
    const url = URL.createObjectURL(new Blob([data], {type:'text/plain;charset=utf-8'}));
    const anchor = document.createElement('a');
    anchor.href = url;
    anchor.download = 'serial-' + id + '.log';
    anchor.click();
    setTimeout(() => URL.revokeObjectURL(url), 1000);
  }

  function TaskReportActions({task, report, copyText, loadSerial, recoverTask}: ReportProps & {task: TaskActions}) {
    const log = report.windowLog;
    const raw = log?.data;
    return h(Fragment, null,
      h('div', {className:'ft-actions'},
        h('button', {type:'button', onClick: () => copyText(task.summary)}, '复制脱敏摘要'),
        task.serialUrl ? h('button', {type:'button', disabled:report.readingWindow || !!log,
          onClick: () => loadSerial(report)}, '查看任务时段串口') : null,
        raw ? h('button', {type:'button', onClick: () => downloadSerial(task.id, raw)}, '下载串口片段') : null,
        task.recovery ? h('button', {type:'button', disabled:task.recovery.submitted,
          onClick: () => recoverTask(report)}, task.recovery.kind === 'serial-rescue'
          ? '确认停止并释放板卡' : task.recovery.kind === 'identify'
            ? '确认停止并释放串口' : '确认停止并释放控制槽位') : null),
      log ? h(Fragment, null,
        h('p', null, [time(log.from), time(log.to), log.limited ? translate('只显示可读取的末段日志') : '']
          .filter(Boolean).join(' · ')),
        h('pre', {className:'diagnostics-serial', 'data-i18n-ignore':''},
          raw || translate('这个时段没有可用串口归档'))) : null);
  }

  function ReportContent(props: ReportProps) {
    const {sections, task} = props.report;
    return h(Fragment, null, sections.map(section => h(ReportSection, {...section, key:section.title})),
      task ? h(TaskReportActions, {...props, task}) : null);
  }

  function DiagnosticsDialog({view, close, refresh, copy, copyText, loadSerial, recoverTask}: {
    view: OpenReport | null;
    close: () => void;
    refresh: (view: OpenReport) => void;
    copy: (view: OpenReport) => void;
  } & Omit<ReportProps, 'report'>) {
    const report = view?.report;
    return h(Fragment, null,
      h('div', {className:'agent-share-head'},
        h('strong', {id:'diagnostics-title'}, view?.label || '诊断详情'),
        h('button', {id:'diagnostics-close', type:'button', onClick:close}, '关闭')),
      h('p', {id:'diagnostics-status', role:'status'}, view?.status || ''),
      h('div', {id:'diagnostics-body'}, report ? h(ReportContent, {report, copyText, loadSerial, recoverTask}) : null),
      h('div', {className:'agent-share-actions'},
        h('button', {id:'diagnostics-refresh', type:'button', disabled:!view || view.busy,
          onClick:() => { if (view) refresh(view); }}, '刷新详情'),
        h('button', {id:'diagnostics-copy', type:'button', disabled:!!view?.busy || !report?.sections.length,
          onClick:() => { if (view) copy(view); }}, '复制详情')));
  }

  function create(options: DiagnosticsOptions) {
    const dialog = options.byId('diagnostics-dialog') as HTMLDialogElement;
    const tasks = (global as Window & {DeckLabTasks: {
      phaseLabel(phase?: string): string | undefined;
      taskTransportRoute(task: Task): string;
      taskStageTransport(task: Task, phase: string): string;
      createClient(fetch: typeof window.fetch): {request<T extends object>(url: string, payload: object): Promise<T>};
    }}).DeckLabTasks;
    const taskClient = tasks.createClient(options.fetch);
    let active: OpenReport | null = null;
    let pollTimer: number | undefined;

    async function request<T>(url: string): Promise<T> {
      const response = await options.fetch(url, {cache:'no-store'});
      if (!response.ok) throw Object.assign(new Error('HTTP ' + response.status), {status:response.status});
      return response.json();
    }

    function size(value?: number): string {
      return value != null && Number.isFinite(value) ? options.formatBytes(value) : '';
    }

    async function system(): Promise<Report> {
      const results = await Promise.allSettled([
        request<WebHealth>('/healthz'), request<CollectorHealth>('/api/health'),
      ]);
      const web = results[0].status === 'fulfilled' ? results[0].value || {} : {};
      const collector = results[1].status === 'fulfilled' ? results[1].value || {} : {};
      const storage = collector.storage || {};
      const listeners = web.listeners || {}, https = listeners.https || {};
      const sections: Section[] = [], section = addTo(sections);
      section('网页服务', [['当前版本', web.version], ['访问地址', global.location.origin],
        ['硬件连接', known({local:'本机采集器', https:'远程硬件后端'}, web.backend_transport)],
        ['HTTP 监听端口', listeners.http_port],
        ['内置 HTTPS', known({disabled:'未启用', active:'监听中', failed:'启动失败'}, https.state)],
        ['HTTPS 端口', https.port || null],
        ['证书来源', known({'decklab-local':'DeckLab 本地证书', provided:'指定的证书'}, https.certificate)],
        ['失败阶段', known({configuration:'读取 HTTPS 配置', bind:'绑定端口', certificate:'加载或签发证书'}, https.phase)],
        ['读取失败', sideError(results[0])]]);
      section('采集与归档', [['当前版本', collector.version], ['启动时间', time(collector.started)],
        ['在线设备', collector.online], ['待识别串口', collector.pending], ['历史设备', collector.offline],
        ['日志写入', collector.logging_ok == null ? '' : translate(collector.logging_ok ? '正常' : '有写入错误')],
        ['日志磁盘剩余', size(storage.free)], ['日志磁盘容量', size(storage.total)],
        ['日志错误数', Array.isArray(collector.log_errors) ? collector.log_errors.length : ''],
        ['读取失败', sideError(results[1])]]);
      return {sections};
    }

    async function activation(target: string): Promise<Report> {
      const snapshot = await request<Activation>('/api/settings' + (target === 'backend' ? '?target=backend' : ''));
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
        ['最后收到数据', time(board.last_rx) || (board.alive ? translate('本次连接尚未收到数据') : '')],
        ['日志文件', board.log], ['日志错误', board.log_error], ['连续打开失败', board.fail_count || ''],
        ['最近一次恢复', board.rescue_note]]);
      section('串口健康', [['检查状态', health.running ? translate('正在检查') : known(healthStates, health.status)],
        ['检查原因', health.reason], ['上次检查', time(health.last_attempt)], ['上次通过', time(health.last_success)],
        ['下次检查', time(health.next_check)], ['串口输入占用', owner.scope === 'board' ? '' : owner.actor || translate('无')],
        ['运行中的操作', operation.kind], ['操作编号', operation.id]]);
      const timeline = (capture || board.capture_events || []).slice();
      if (ctx.lastCaptureGap) timeline.push({event:'browser-replay-gap', ...ctx.lastCaptureGap});
      timeline.sort(function (a, b) { return b.at - a.at; });
      section('串口连续性', timeline.map(function (event) {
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
      return describeTask(ctx, response.task);
    }

    function describeTask(ctx: DeviceContext | null, t: Task): Report {
      const {id} = t, p = t.progress || {};
      const kindLabel = t.kind === 'serial-rescue' ? translate('重新连接串口') : t.kind;
      const sections: Section[] = [], section = addTo(sections);
      const {phaseLabel} = tasks;
      const route = tasks.taskTransportRoute(t);
      section('任务详情', [['任务编号', id], ['请求编号', t.request_id], ['操作', kindLabel],
        ['发起者', t.actor], ['任务通路', route],
        ['状态', known(taskStates, t.state)], ['执行结果', known(outcomes, t.outcome)],
        ['阶段', translate(phaseLabel(p.phase) || p.phase || '')], ['进度', p.total && p.total > 0 ? p.done + ' / ' + p.total : ''],
        ['提交时间', time(t.created)], ['最后更新', time(t.updated)],
        ['取消请求', t.cancel_requested ? translate('已请求取消') : ''],
        ['错误代码', t.result?.code], ['错误详情', t.error]]);
      const targets: Field[] = (t.targets || []).map(function (target) {
        return ['目标连接', [target.resolved_serial || target.serial, target.connection_id].filter(Boolean).join(' · ')];
      });
      (t.flash_targets || []).forEach(function (target) {
        targets.push(['刷机目标', [target.target_id, target.generation].filter(Boolean).join(' · ')]);
      });
      section('任务目标', targets);
      const result = t.result || {}, dl = result.download || {}, artifact = result.artifact || {};
      const confirmation = result.recovery_confirmation;
      const updated = t.updated;
      const slotIdentification = t.kind === 'hardware-enter-download' && !!t.flash?.slot_control;
      const uartIdentification = t.kind === 'identify' && !!t.flash?.identify_attachment;
      const serialRescue = t.kind === 'serial-rescue' && t.outcome === 'unknown';
      const canRecover = (slotIdentification || uartIdentification || serialRescue) && result.cleanup_confirmed === false
        && !confirmation && ['failed', 'cancelled', 'interrupted', 'completed'].includes(t.state || '')
        && updated != null && Number.isFinite(updated) && options.canRecover();
      if (t.kind === 'serial-rescue') {
        section('重新连接串口', [['最近一次恢复', result.note],
          ['恢复执行占用', confirmation?.confirmed_stopped === true
            ? [translate('已确认'), time(confirmation.confirmed_at), confirmation.actor].filter(Boolean).join(' · ') : ''],
          ['检查原因', confirmation?.reason]]);
      }
      if (t.kind === 'image-download' || t.kind === 'image-prepare') {
        section('镜像详情', [['文件名', artifact.name || dl.name || result.image?.name],
          ['下载连接', known({http:'HTTP', 'verified-https':'HTTPS（验证证书）',
            'organization-https':'组织镜像 HTTPS（允许自签名证书）'}, dl.transport)],
          ['最近的 HTTP 响应', dl.http_status], ['已跟随重定向', dl.redirects],
          ['服务器声明大小', size(dl.declared_bytes)], ['请求预留的缓存', size(dl.cache_reservation_bytes)],
          ['已处理', p.done && p.done > 0 ? size(p.done) : ''],
          ['文件大小', size(artifact.size)], ['SHA-256', artifact.sha256],
          ['散列核对', known({matched:'与提供的 SHA-256 一致', calculated:'已计算文件 SHA-256'}, dl.checksum)]]);
      }
      if (t.kind.startsWith('hardware-')) {
        const control = result.control || {};
        const controller = control.controller || control.driver;
        const acknowledged = control.acknowledged || result.control_result === 'acknowledged';
        const provider = control.provider || result.provider;
        section('控制与板卡证据', [['控制方式', known({command:'外部程序', external:'外部程序', bmc:'BMC',
          'home-assistant':'Home Assistant', 'esphome-board':'ESPHome'}, provider)],
          ['控制器槽位', controller && control.slot != null ? controller + ' / ' + control.slot : ''],
          ['控制器回执', acknowledged
            ? [translate('已确认'), control.driver_receipt_id || result.driver_receipt_id].filter(Boolean).join(' · ') : ''],
          ['板卡响应', known({'not-checked':'板卡响应未核对', waiting:'尚未核实刷机 USB 与串口的关联',
            'usb-identity-verified':'已确认刷机 USB 属于当前板卡'}, control.observation)],
          ['核对序列号的任务', result.identity_task_id],
          ['控制耗时', Number.isFinite(result.duration_ms) ? result.duration_ms + ' ms' : '']]);
      }
      if (Array.isArray(p.stages)) section('执行经过', p.stages.map(function (stage) {
        return [translate(phaseLabel(stage.phase) || stage.phase),
          [time(stage.at_ms / 1000), translate(tasks.taskStageTransport(t, stage.phase)), stage.endpoint].filter(Boolean).join(' · ')];
      }));
      const summary = [
        kindLabel + ' · ' + id,
        [known(taskStates, t.state), known(outcomes, t.outcome)].filter(Boolean).join(' · '),
        route && translate('任务通路') + ' · ' + route,
        [time(t.created), time(t.updated)].filter(Boolean).join(' → '),
        ...(p.stages || []).map(stage =>
          [time(stage.at_ms / 1000), translate(phaseLabel(stage.phase) || ''),
            translate(tasks.taskStageTransport(t, stage.phase))].filter(Boolean).join(' · ')),
      ].filter(Boolean).join('\n');
      const serialUrl = ctx?.serial ? '/api/logs?task_window=' + encodeURIComponent(id)
        + '&key=' + encodeURIComponent(ctx.key) + '&serial=' + encodeURIComponent(ctx.serial) : undefined;
      return {sections, task:{id, running:t.state === 'running' || t.state === 'queued', summary, serialUrl,
        recovery:canRecover ? {updated, kind:t.kind} : undefined}};
    }

    function current(state: OpenReport): boolean {
      return active === state && dialog.open && (!state.context || options.isCurrent(state.context));
    }

    function draw() {
      const view = active, report = view?.report;
      render(h(DiagnosticsDialog, {view, close, refresh, copy:copyReport, loadSerial, recoverTask,
        copyText:text => {
          if (view && current(view) && view.report === report) options.copyText(text);
        }}), dialog);
    }

    async function recoverTask(view: Report) {
      const state = active, task = view.task, recovery = task?.recovery;
      if (!state || !task || !recovery || recovery.submitted || state.busy || !options.canRecover()
          || !current(state) || state.report !== view) return;
      if (!global.confirm(translate('仅在已独立确认原任务和外部执行进程停止后恢复。恢复不代表操作成功，也不会回滚板卡改动。是否确认已停止？'))) return;
      const reason = global.prompt(translate('填写已确认原执行停止的核查说明（必填）'))?.trim();
      if (!reason) return;
      const revision = state.revision;
      const latest = () => current(state) && state.report === view && state.revision === revision;
      recovery.submitted = true;
      state.busy = true;
      draw();
      try {
        const {task: receipt} = await taskClient.request<{task: Task}>('/api/task-recovery', {
          id:task.id, expected_updated:recovery.updated, process_stopped_confirmed:true, reason,
        });
        if (!latest()) return;
        if (receipt?.id !== task.id || receipt.kind !== recovery.kind
            || receipt.result?.recovery_confirmation?.confirmed_stopped !== true) {
          throw new Error(translate('任务响应与请求不匹配'));
        }
        state.report = {...describeTask(state.context, receipt), windowLog:view.windowLog};
        state.status = translate('已人工恢复执行占用；原任务结果保持不变');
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
    // Previous Web shells contain the same dialog with static controls.
    dialog.textContent = '';
    draw();
    return {
      system: () => open('运行状态', null, system),
      activation: (target: string) => open('配置应用详情', null, () => activation(target)),
      device: (ctx: DeviceContext | null) => { if (ctx) open('设备诊断', ctx, () => device(ctx)); },
      task: (ctx: DeviceContext | null, id: string) => open('任务详情', ctx, () => task(ctx, id)),
      selectionChanged: () => { if (active?.context && dialog.open) close(); },
    };
  }
  const registered = {create};
  Object.assign(global, {DeckLabDiagnostics:registered});
  return registered;
})(window);
