import {active, createClient, errorMessage, lookup, opensTerminal, stateLabel, taskError} from './client';
import {createCommandReceipt} from './command-receipt';
import type {ConnectionOptions, ControlRoute, Task, TaskContext, TaskStart, TransferRoute, TransportTask} from './model';
import {confirm, confirmAttempt} from './recovery';

interface TaskUIOptions {
  byId: (id: string) => HTMLElement;
  fetch: typeof window.fetch;
  getView: () => TaskContext | null;
  age: (seconds?: number) => string;
  visible: () => boolean;
  openBoardTest?: (task: Task) => void;
  openCommandReceipt?: (task: Task) => void;
  openFlash?: (task: Task) => void;
  retryADB?: (task: Task) => void;
  retrySSH?: (task: Task) => void;
  openSession: (task: Task) => void;
  openTransfer?: (context: TaskContext, task: Task) => void;
  openDetails?: (context: TaskContext, id: string) => void;
}

var stages = {'checking-probe-settings':'检查探测设置', 'acquiring-console':'获取串口输入权限',
  'sending-slot-reset':'通过串口控制器发送复位', 'waiting-slot-boot':'复位已确认，等待原串口启动',
  'checking-shell':'确认 shell 提示符或自动登录', 'sending-probe':'发送探测命令',
  'waiting-probe-response':'等待探测命令完整响应', 'reading-probe-result':'解析探测结果',
  'applying-probe-result':'核对身份并保存结果', 'probe-finished':'探测结束',
  'checking-session-target':'核对当前板卡和会话目标', 'selecting-ssh-address':'选择板卡的 SSH 地址',
  'reading-ssh-address-from-console':'通过串口读取 IP 地址', 'found-ssh-address':'选定 SSH 地址',
  'reusing-ssh-session':'复用已有 SSH 会话', 'reading-ssh-settings':'读取 SSH 连接设置',
  'ssh-credentials-needed':'等待用户提供 SSH 凭据', 'authenticating-ssh-explicit':'使用本次填写的账号验证 SSH',
  'authenticating-ssh-saved':'使用已保存的账号验证 SSH', 'authenticating-ssh-default':'使用默认连接设置验证 SSH',
  'opening-ssh-terminal':'打开 SSH 终端', 'listing-adb-usb':'枚举 ADB 连接（显示登记端口）',
  'matching-adb-board':'从 ADB 回读板卡序列号和启动编号', 'verified-adb-port':'确认 ADB 端口',
  'verified-moved-adb-port':'核实板卡已换到新 USB 端口', 'opening-adb-terminal':'打开 ADB 终端',
  'checking-adbd-over-serial':'通过串口检查板端 ADB 服务',
  'adb-serial-evidence-unavailable':'未取得板端 ADB 诊断证据',
  'adbd-running':'板端 adbd 正在运行', 'adbd-not-running':'板端 adbd 服务未运行',
  'adb-gadget-configured':'板端 USB 设备控制器已完成配置',
  'adb-gadget-detached':'板端 USB 设备控制器未连接',
  'adb-usb-transport-closed':'本次启动最近的 ADB USB 日志显示连接关闭',
  'restarting-adbd-over-serial':'通过串口请求重启板端 adbd',
  'adbd-restart-acknowledged':'板端已接受重启 adbd 请求',
  'adbd-restart-unconfirmed':'串口未确认重启结果，正在回查 USB',
  'waiting-adb-recovery':'等待原板卡的 ADB 连接',
  'session-ready':'终端会话已建立',
  'resolving-image-host':'解析镜像服务器', 'connecting-image-server':'连接镜像服务器',
  'checking-image-tls':'验证服务器证书', 'connecting-organization-tls':'连接组织镜像服务器',
  'waiting-image-response':'等待镜像服务器响应', 'following-image-redirect':'跟随镜像重定向',
  'reserving-image-cache':'预留镜像缓存', 'image-download':'接收镜像文件',
  'sealing-image-cache':'计算 SHA-256 并保存镜像', 'image-ready':'镜像已缓存',
  'checking-image-sha256':'校验镜像', 'expanding-image':'解压镜像', 'checking-payloads':'校验包内文件',
  'reading-payload-metadata':'读取基本信息', 'sealing-preview':'DeckLab 保存预览', 'reclaiming-image-cache':'回收镜像准备缓存',
  'image-preparation-ready':'镜像准备完成',
  'checking-board-control-target':'核对板卡和控制权限', 'preparing-board-controller':'准备控制器',
  'sending-board-control':'交付控制请求', 'board-controller-acknowledged':'收到控制器回执',
  'board-control-finished':'控制请求结束', 'recording-existing-usb-targets':'记录操作前的 USB 设备',
  'checking-usb-identity':'等待新 USB 连接并核对串口关联', 'reading-board-serial':'读取板载序列号',
  'slot-usb-observation-stopped':'已结束 USB 匹配',
  'board-usb-identity-verified':'已核对板卡的 USB 和串口',
  'board-test-round':'正在执行用例轮次', 'board-test-completed':'用例轮次已结束'};
function phaseLabel(phase?: string) { return lookup(stages, phase); }
var transferNames = {'file-upload':'上传文件', 'file-download':'下载文件', 'file-copy':'板间复制'};
function fileTransferName(task: Task) {
  return lookup(transferNames, task.kind);
}
function fileTransferRoute(record: TransferRoute) {
  var labels = { serial: '串口', adb: 'USB ADB', ssh: 'SSH' };
  return [record.channel || record.source_channel, record.destination_channel]
    .map(channel => lookup(labels, channel)).filter(Boolean)
    .map(label => window.DeckLabI18n?.translate(label) || label).join(' → ');
}
function controlTransportLabel(control?: ControlRoute) {
  if (control?.transport === 'serial') return 'USB 串口';
  if (control?.transport === 'home-assistant' || control?.provider === 'home-assistant') return 'Home Assistant（网络）';
  return lookup({'serial-relay':'串口（Modbus）', bmc:'BMC（网络）', redfish:'Redfish（网络）',
    external:'外置板控驱动', command:'控制机程序'}, control?.provider);
}
function configuredControlRoute(providers?: string[]) {
  if (!Array.isArray(providers)) return '';
  return providers.map((provider, index) => {
    if (typeof provider !== 'string') return '';
    const label = provider === 'esphome-board' ? 'USB 串口' : controlTransportLabel({provider});
    return label ? (index ? '备用 ' : '') + label : '';
  }).filter(Boolean).join(' · ');
}
function taskControlTransport(task: TransportTask) {
  const result = task.result || {}, control = result.control;
  const dispatched = ['issued', 'acknowledged', 'observed', 'verified'].includes(task.outcome || '') ||
    (task.outcome === 'unknown' && task.progress?.stages?.some(step => step.phase === 'sending-board-control'));
  const confirmed = control?.serial_written || control?.acknowledged || result.control_result === 'acknowledged';
  return dispatched || confirmed ? controlTransportLabel(control || {provider:result.provider}) : '';
}
const stageTransports = {
  'sending-probe':'串口', 'waiting-probe-response':'串口',
  'adbd-running':'串口', 'adbd-not-running':'串口', 'adb-gadget-detached':'串口', 'adb-gadget-configured':'串口',
  'adb-usb-transport-closed':'串口', 'adbd-restart-acknowledged':'串口', 'adbd-restart-unconfirmed':'串口',
  'authenticating-ssh-explicit':'SSH', 'authenticating-ssh-saved':'SSH',
  'authenticating-ssh-default':'SSH', 'opening-ssh-terminal':'SSH', 'reusing-ssh-session':'SSH',
  'verified-adb-port':'USB ADB', 'verified-moved-adb-port':'USB ADB', 'opening-adb-terminal':'USB ADB',
  'reading-board-serial':'USB Fastboot', 'board-usb-identity-verified':'USB Fastboot',
  'waiting-slot-boot':'USB 串口',
};
function taskStageTransport(task: TransportTask, phase: string) {
  if (['sending-board-control', 'board-controller-acknowledged'].includes(phase)) return taskControlTransport(task);
  return lookup(stageTransports, phase);
}
function taskTransportRoute(task: TransportTask) {
  const result = task.result || {};
  if (lookup(transferNames, task.kind)) {
    const transfer = task.progress?.transfer;
    if (transfer) return fileTransferRoute({source_channel:transfer.source?.started_at ? transfer.source.channel : '',
      destination_channel:transfer.destination?.started_at ? transfer.destination.channel : ''});
    return task.outcome === 'not-issued' ? '' : fileTransferRoute(result) || fileTransferRoute(task.progress || {});
  }
  const desktop = lookup({'rdp-usb':'RDP（USB）', 'rdp-network':'RDP（网络）',
    'vnc-usb':'WayVNC（USB）', 'vnc-network':'VNC（网络）', helper:'桌面辅助程序'}, result.desktop_route);
  if (desktop && task.outcome !== 'not-issued') return desktop;
  const coveredCommand = (receipt?: {state?: string}) => receipt &&
    (['issued','unknown','observed','verified'].includes(task.outcome || '') || receipt.state === 'exited')
    && !['checking', 'unavailable', 'auth-failed'].includes(receipt.state || '');
  const route = (task.progress?.stages || []).map(step => taskStageTransport(task, step.phase)).filter(Boolean);
  const recorded = [
    taskControlTransport(task),
    coveredCommand(result.adb_receipt) || (result.sid && task.kind === 'adb-connect') ? 'USB ADB' : '',
    coveredCommand(result.ssh_receipt) || (result.sid && task.kind === 'ssh-connect') ? 'SSH' : '',
    coveredCommand(result.serial_receipt) || coveredCommand(result.ssh_enable_receipt) ? '串口' : '',
    task.flash_targets?.length && ['issued', 'acknowledged', 'observed', 'verified'].includes(task.outcome || '')
      && ['flash', 'ram-boot', 'flash-inspect', 'flash-preview'].includes(task.kind) ? 'USB Fastboot' : '',
  ];
  for (const label of recorded) if (label && !route.includes(label)) route.push(label);
  return route.filter((label, index) => index === 0 || label !== route[index - 1])
    .map(label => window.DeckLabI18n?.translate(label) || label).join(' → ');
}
function adbRecoverable(task: Task | null | undefined, ctx: TaskContext | null | undefined) {
  return !!(task?.kind === 'adb-connect' && task.state === 'failed' && !!ctx?.serial
    && task.targets?.some(function (target) { return target.serial === ctx.serial && target.connection_id === ctx.connectionId; })
    && task.progress?.stages?.some(function (step) {
      return step.phase === 'adb-usb-transport-closed' && /^[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12}$/.test(step.endpoint || '');
    }));
}
function create(options: TaskUIOptions) {
  const {h, render: paint, Fragment} = window.preact;
  var $ = options.byId, client = createClient(options.fetch), request = client.request;
  const host = $('record-panel-tasks');
  // Adopt the original task panel in previously installed pages.
  host.textContent = '';
  const pageSize = 10;
  var names = { 'desktop-input': '桌面输入', identify: '识别设备', 'serial-rescue': '重新连接串口',
                'ssh-enable': '启用 SSH', 'ssh-connect': '建立 SSH',
                'board-test': '板卡用例', 'team-plan': 'TitanX 用例', 'adb-command': 'ADB 命令', 'adb-connect': '建立 ADB 终端',
                'image-download': '下载刷机镜像', 'image-prepare': '准备刷机镜像',
                'hardware-power-on': '硬件上电', 'hardware-power-off': '硬件断电',
                'hardware-wake': '硬件唤醒',
                'hardware-reset': '硬件复位', 'hardware-enter-download': '进入下载模式', 'hardware-flash': '外部刷机', flash: '刷机', 'flash-inspect': '刷机预检', 'flash-preview': '预览刷写范围', 'ram-boot': '内存启动' };
  function scope(ctx: TaskContext | null) { return ctx ? ctx.serial ? 'serial:' + ctx.serial
    : 'connection:' + (ctx.connectionId || ctx.key) : ''; }
  function sameSelection(selected: string) { return !!selected && scope(options.getView()) === selected; }
  function run(kind: string, ctx: TaskContext, extra?: ConnectionOptions) {
    var refreshed = false;
    var payload: TaskStart = { key: ctx.key, serial: ctx.serial, connection_id: ctx.connectionId,
      kind: kind, actor: 'web' };
    if (extra && Object.prototype.hasOwnProperty.call(extra, 'association')) payload.association = extra.association;
    if (kind === 'adb-connect' && extra?.recover_from) {
      payload.recover_from = extra.recover_from;
      payload.request_id = 'adb-recovery-' + extra.recover_from;
    } else if (opensTerminal(kind)) {
      payload.request_id = Array.from(window.crypto.getRandomValues(new Uint8Array(16)),
        value => value.toString(16).padStart(2, '0')).join('');
    }
    if (kind === 'ssh-connect' && extra) {
      (['ssh_user', 'ssh_password'] as const).forEach(function (name) {
        if (Object.prototype.hasOwnProperty.call(extra, name)) payload[name] = extra[name];
      });
    }
    return client.start(payload, function () {
        if (!refreshed) { refreshed = true; refresh(); }
      });
  }
  interface TaskPage {tasks: Task[]; ctx: TaskContext; offset: number; more: boolean}
  interface TaskCardProps {task: Task; ctx: TaskContext; selected: string}
  interface Drawer {
    selected: string;
    wanted: number;
    page?: TaskPage;
    loading?: {controller: AbortController; feedback: boolean};
    error?: string;
    cancelError?: string;
  }
  let drawer: Drawer | null = null;
  const pendingCancels = new Set<string>();

  function paintDrawer() {
    const current = drawer, page = current?.page;
    const loading = !!current?.loading, selected = current?.selected || '', wanted = current?.wanted ?? 0;
    const moving = loading && !!page && page.offset !== wanted;
    const pageNumber = (offset: number) => offset / pageSize + 1;
    const message = current?.error ? '读取任务失败：' + current.error
      : current?.cancelError || (moving || current?.loading?.feedback ? '正在读取任务…'
        : page ? '任务保存在采集器中；刷新页面不会取消。' : '');
    paint(h(Fragment, null,
      h('p', {id:'task-status', className:'log-note', role:'status'}, message,
        current?.error && !loading && h('button', {id:'task-retry', type:'button', onClick:() => refresh()}, '刷新')),
      h('div', {id:'d-tasks', className:'activity', 'aria-busy':loading},
        page && (page.tasks.length ? page.tasks.map(task =>
          h(TaskCard, {key:selected + '/' + task.id, task, ctx:page.ctx, selected})) :
          '尚无后台任务；任务结果在刷新或重新打开页面后仍可查看。')),
      h('div', {id:'task-pager', className:'pager', hidden:!page || (page.offset === 0 && !page.more)},
        h('button', {id:'task-prev', type:'button', disabled:moving || !page?.offset,
          onClick:() => { if (page?.offset) refresh(page.offset - pageSize); }}, '较新'),
        h('span', {id:'task-page'}, page ? '第 ' + pageNumber(page.offset) + ' 页' : ''),
        h('button', {id:'task-next', type:'button', disabled:moving || !page?.more,
          onClick:() => { if (page?.more) refresh(page.offset + pageSize); }}, '更早'))), host);
  }

  async function cancelTask(task: Task, ctx: TaskContext, selected: string) {
    const current = drawer;
    if (!current || current.selected !== selected || !sameSelection(selected)
        || pendingCancels.has(task.id) || task.cancel_requested) return;
    pendingCancels.add(task.id);
    current.cancelError = '';
    paintDrawer();
    try {
      await request('/api/task-cancel', {id:task.id, key:ctx.key, actor:'web'});
      if (sameSelection(selected)) await refresh(undefined, true);
    } catch (error) {
      if (drawer === current && sameSelection(selected)) current.cancelError = taskError(error).message;
    } finally {
      pendingCancels.delete(task.id);
      if (sameSelection(selected)) paintDrawer();
    }
  }

  function TaskCard({task, ctx, selected}: TaskCardProps) {
    const transferName = fileTransferName(task);
    const title = (transferName || desktopActionLabel(task) || lookup(names, task.kind) || task.kind)
      + ' · ' + (stateLabel(task.state) || task.state);
    const reported = task.progress || {};
    const result = task.result || {};
    const route = taskTransportRoute(task);
    const detail = task.actor + ' · ' + options.age(task.created)
      + (route ? ' · ' + route : '') + (task.cancel_requested ? ' · 已请求取消' : '');
    const output = task.error || (result.artifact ? result.artifact.name + ' · ' + result.artifact.size + ' B'
      : result.sid ? '会话 ' + result.sid : result.serial ? 'SN ' + result.serial
      : result.path ? result.path + ' · ' + result.size + ' B' : '') || phaseLabel(reported.phase) || reported.phase || '';
    const running = active(task);
    const total = reported.total;
    const measurable = typeof total === 'number' && total > 0;
    const review = transferName ? options.openTransfer : undefined;
    const commandReceipt = options.openCommandReceipt &&
      (['adb-command','ssh-command','serial-command'].includes(task.kind) || result.adb_receipt);

    function action(label: string, onClick: () => void, disabled = false) {
      return h('button', {type:'button', disabled, onClick:() => { if (sameSelection(selected)) onClick(); }}, label);
    }

    function matchesConnection() {
      const current = options.getView();
      return sameSelection(selected) && !!current?.connectionId
        && !!task.targets?.some(target => target.connection_id === current.connectionId
          && (!current.serial || (target.resolved_serial || target.serial) === current.serial));
    }

    function primaryAction() {
      if (running) return action(task.cancel_requested ? '已请求取消' : '取消',
        () => { void cancelTask(task, ctx, selected); }, !!task.cancel_requested || pendingCancels.has(task.id));
      if (options.retryADB && adbRecoverable(task, ctx)) {
        return action('重启 ADB 服务并重连', () => options.retryADB?.(task));
      }
      if (task.kind === 'ssh-connect' && task.state === 'failed'
          && result.code === 'ssh-authentication-failed' && options.retrySSH) {
        return action('使用该账号重试', () => { if (matchesConnection()) options.retrySSH?.(task); }, !matchesConnection());
      }
      if (task.state !== 'completed') return null;
      if (result.artifact_id) {
        const download = '/api/artifact-download?id=' + encodeURIComponent(result.artifact_id)
          + '&key=' + encodeURIComponent(ctx.key) + (ctx.serial ? '&serial=' + encodeURIComponent(ctx.serial) : '');
        return h('a', {className:'log-download', download:result.name || '', href:download,
          onClick:(event: MouseEvent) => { if (!sameSelection(selected)) event.preventDefault(); }}, '下载文件');
      }
      return result.sid ? action('打开会话', () => options.openSession(task)) : null;
    }

    return h('div', {className:'activity-row task-card'},
      h('div', {className:'activity-main'}, h('strong', null, title), h('div', {className:'log-note'}, detail),
        running && h('progress', {className:'task-progress', 'aria-label':'任务进度',
          max:measurable ? total : undefined, value:measurable ? (reported.done || 0) : undefined}),
        h('code', null, output)),
      h('div', {className:'task-card-actions'},
        (task.kind === 'board-test' || task.kind === 'team-plan') && options.openBoardTest &&
          action('查看轮次', () => options.openBoardTest?.(task)),
        commandReceipt && action(task.kind === 'serial-command' ? '串口回执' : task.kind === 'ssh-command' ? 'SSH 回执' : 'ADB 回执',
          () => options.openCommandReceipt?.(task)),
        ['flash','flash-inspect','flash-preview','ram-boot'].includes(task.kind) && options.openFlash &&
          action('查看刷机', () => options.openFlash?.(task)),
        primaryAction(),
        (review || options.openDetails) && h('button', {type:'button', 'aria-haspopup':'dialog', onClick:() => {
          if (!sameSelection(selected)) return;
          if (review) review(ctx, task);
          else options.openDetails?.(ctx, task.id);
        }}, review ? '查看传输记录' : '任务详情')));
  }
  async function refresh(target?: number, immediately = false) {
    const ctx = options.getView(), selected = scope(ctx);
    if (!ctx) return;
    if (drawer?.selected !== selected) {
      drawer?.loading?.controller.abort();
      drawer = {selected, wanted:0};
      target = 0;
    }
    const current = drawer, offset = target ?? current.wanted;
    if (current.loading && !immediately && offset === current.wanted) return;
    current.loading?.controller.abort();
    const loading = {controller:new AbortController(), feedback:!current.page || immediately};
    current.wanted = offset;
    current.loading = loading;
    current.error = current.cancelError = '';
    paintDrawer();

    const isCurrent = () => drawer === current && current.loading === loading && sameSelection(selected);
    try {
      const data = await request<{tasks?: Task[]}>('/api/tasks?key=' + encodeURIComponent(ctx.key)
        + '&limit=' + (pageSize + 1) + '&offset=' + offset + (ctx.serial
          ? '&target_serial=' + encodeURIComponent(ctx.serial)
          : ctx.connectionId ? '&connection_id=' + encodeURIComponent(ctx.connectionId) : ''),
        undefined, {signal:loading.controller.signal});
      if (!isCurrent()) return;
      const tasks = data.tasks || [];
      current.page = {tasks:tasks.slice(0, pageSize), ctx, offset, more:tasks.length > pageSize};
    } catch (error) {
      if (isCurrent()) current.error = taskError(error).message;
    } finally {
      if (drawer === current && current.loading === loading) {
        current.loading = undefined;
        if (sameSelection(selected)) paintDrawer();
      }
    }
  }
  paintDrawer();
  $('task-refresh').addEventListener('click', () => refresh(undefined, true));
  setInterval(function () { if (options.visible()) refresh(); }, 5000);
  return { run: run, refresh: refresh };
}
function desktopActionLabel(task: {kind: string; result?: {action?: string}}) {
  return task.kind === 'desktop-input' && task.result?.action === 'clipboard' ? '写入桌面剪贴板' : '';
}
export const taskModule = { create: create, createClient: createClient, createCommandReceipt, errorMessage: errorMessage,
  phaseLabel: phaseLabel, adbRecoverable: adbRecoverable, fileTransferRoute: fileTransferRoute,
  controlTransportLabel, configuredControlRoute, taskControlTransport, taskStageTransport, taskTransportRoute, desktopActionLabel,
  fileTransferName: fileTransferName, stateLabel, isActive: active };
Object.assign(window, {DeckLabTasks: taskModule, DeckLabTaskRecovery: {confirm, confirmAttempt}});
