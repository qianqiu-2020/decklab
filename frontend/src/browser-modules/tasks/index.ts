import {active, createClient, createRequest, errorMessage, lookup, opensTerminal, stateLabel, taskError} from './client';
import {createCommandReceipt} from './command-receipt';
import {confirm as confirmRecovery, confirmAttempt} from './recovery';
import type {ConnectionOptions, Task, TaskContext, TaskStart} from './model';
import {phaseLabel, fileTransferName, fileTransferRoute, controlTransportLabel, configuredControlRoute,
  taskControlTransport, taskStageTransport, taskTransportRoute, desktopActionLabel} from './presentation';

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
export const taskModule = {
  create, createClient, createRequest, createCommandReceipt, adbRecoverable,
  errorMessage, taskError, stateLabel, isActive: active,
  phaseLabel, fileTransferName, fileTransferRoute, configuredControlRoute, controlTransportLabel,
  taskControlTransport, taskStageTransport, taskTransportRoute, desktopActionLabel,
  confirmRecovery, confirmAttempt,
};
Object.assign(window, {DeckLabTasks: taskModule});
