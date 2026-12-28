import {active, createClient, errorMessage, opensTerminal, stateLabel, taskError, taskRequestId} from './client';
import {adbRecoverable} from './recovery';
import {createCommandHistory, sessionSummary} from './command-history';
import type {ConnectionOptions, Task, TaskContext, TaskStart} from './model';
import {phaseLabel, driverReceipt, fileTransferName, fileTransferRoute, taskTransportRoute, taskName} from './presentation';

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

export function createTaskDrawer(options: TaskUIOptions) {
  const {h, render: paint, Fragment} = window.preact;
  var $ = options.byId, client = createClient(options.fetch), request = client.request;
  const host = $('record-panel-tasks');
  const pageSize = 10;
  function scope(ctx: TaskContext | null) { return ctx ? ctx.serial ? 'serial:' + ctx.serial
    : 'connection:' + (ctx.connectionId || ctx.key) : ''; }
  function sameSelection(selected: string) { return !!selected && scope(options.getView()) === selected; }
  function run(kind: string, ctx: TaskContext, extra?: ConnectionOptions, progress?: (phase: string) => void) {
    var refreshed = false;
    var payload: TaskStart = { key: ctx.key, serial: ctx.serial, connection_id: ctx.connectionId,
      kind: kind, actor: 'web' };
    if (kind === 'ssh-enable') {
      const {serial, connectionId} = ctx;
      if (!serial || !connectionId || !extra?.ssh_key_action || !extra.ssh_user || typeof extra.ssh_key_fingerprint !== 'string'
          || extra.ssh_key_action === 'preference' && (!extra.ssh_key_fingerprint || typeof extra.ssh_key_auto_restore !== 'boolean'))
        throw new Error('请重新打开本板的 SSH 设置');
      // Never send password drafts or allow a missing action to become a service setup.
      payload.request_id = taskRequestId();
      payload.ssh_key_action = extra.ssh_key_action;
      payload.ssh_user = extra.ssh_user;
      payload.ssh_key_fingerprint = extra.ssh_key_fingerprint;
      if (extra.ssh_key_action !== 'remove' && typeof extra.ssh_key_auto_restore === 'boolean')
        payload.ssh_key_auto_restore = extra.ssh_key_auto_restore;
      const matches = (task: Task) => task.targets?.length === 1 && task.targets[0].connection_id === connectionId
        && (task.targets[0].resolved_serial || task.targets[0].serial) === serial;
      return client.start<Task>(payload, task => {
        if (task.kind !== kind || task.request_id !== payload.request_id || !matches(task))
          throw Object.assign(new Error('任务响应与请求不匹配'), {submissionUnknown:true});
        if (!refreshed || !active(task)) { refreshed = true; refresh(); }
      }, undefined, {query:new URLSearchParams({serial, connection_id:connectionId}), matches, requireMatchingSubmission:true})
        .catch((cause: unknown) => {
          const failure = taskError(cause);
          // After acceptance an interrupted lookup cannot prove that the write stopped.
          if (!failure.task && (refreshed || !failure.result)) failure.submissionUnknown = true;
          throw failure;
        });
    }
    if (extra && Object.prototype.hasOwnProperty.call(extra, 'association')) payload.association = extra.association;
    if (kind === 'identify' && !payload.association && ctx.connectionId) {
      const connection = ctx.connectionId;
      payload.request_id = taskRequestId();
      if (extra?.login_os) payload.login_os = extra.login_os;
      const matches = (task: Task) => task.targets?.length === 1 && task.targets[0].connection_id === connection;
      return client.start<Task>(payload, task => {
        // Older direct responses may omit context. Never display another
        // connection's result, even if a later poll used the original ID.
        if (task.kind && task.kind !== kind || task.request_id && task.request_id !== payload.request_id ||
            task.targets && !matches(task)) throw new Error('任务回执与原请求不匹配。');
        if (!refreshed) { refreshed = true; refresh(); }
        if (active(task) && task.progress?.phase) progress?.(phaseLabel(task.progress.phase, kind));
      }, undefined, {
        query:new URLSearchParams({connection_id:connection}),
        matches, requireMatchingSubmission:!!payload.login_os,
      }).catch((cause: unknown) => {
        const failure = taskError(cause);
        if (failure.submissionUnknown || !failure.task && (refreshed || failure.permanent)) {
          throw new Error('识别结果未知，请按原请求编号核对 ' + payload.request_id);
        }
        throw failure;
      });
    }
    if (kind === 'adb-connect' && extra?.recover_from) {
      payload.recover_from = extra.recover_from;
      payload.request_id = 'adb-recovery-' + extra.recover_from;
    } else if (opensTerminal(kind)) {
      payload.request_id = taskRequestId();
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
  const history = createCommandHistory({fetch:options.fetch, current:options.getView, paint:paintDrawer,
    open:task => options.openCommandReceipt?.(task)});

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

  async function cancelTask(task: Pick<Task, 'id' | 'cancel_requested'>, ctx: TaskContext, selected: string) {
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
    const session = task.kind === 'command-session';
    const state = session && task.progress?.phase === 'waiting' ? '等待下一条命令' : stateLabel(task.state) || task.state;
    const reported = task.progress || {};
    const result = task.result || {};
    const route = taskTransportRoute(task);
    const driver = driverReceipt(task);
    const title = driver.name
      ? h(Fragment, null, h('span', {'data-i18n-ignore':''}, driver.name), ' · ', state)
      : (result.serial_receipt?.local_case?.name || taskName(task)) + ' · ' + state;
    const detail = [result.collaborator?.name || task.actor, options.age(task.created), route,
      task.cancel_requested ? '已请求取消' : ''].filter(Boolean).join(' · ');
    const output = session ? sessionSummary(task) : errorMessage(task.error) || driver.reading || (result.artifact ? result.artifact.name + ' · ' + result.artifact.size + ' B'
      : result.sid ? '会话 ' + result.sid : result.serial ? 'SN ' + result.serial
      : result.path ? result.path + ' · ' + result.size + ' B' : '') || phaseLabel(reported.phase, task.kind) || reported.phase || '';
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
      if (session) {
        const id = result.active_command_id;
        const requested = result.active_cancel_requested;
        return id ? action(requested ? '已请求取消' : '取消当前命令',
          () => { void cancelTask({id, cancel_requested:requested}, ctx, selected); }, requested || pendingCancels.has(id)) : null;
      }
      if (running && result.personal && result.platform_task_id && ['issued', 'observed'].includes(task.outcome || '')) {
        return h('span', null, '请在 TitanX 停止计划 ' + result.platform_task_id);
      }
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
      if (result.artifact_id && task.kind !== 'file-upload') {
        const download = '/api/artifact-download?id=' + encodeURIComponent(result.artifact_id)
          + '&key=' + encodeURIComponent(ctx.key) + (ctx.serial ? '&serial=' + encodeURIComponent(ctx.serial) : '');
        return h('a', {className:'log-download', download:result.name || '', href:download,
          onClick:(event: MouseEvent) => { if (!sameSelection(selected)) event.preventDefault(); }}, '下载文件');
      }
      return result.sid ? action('打开会话', () => options.openSession(task)) : null;
    }

    return h('div', {className:'activity-row task-card'},
      h('div', {className:'activity-main'}, h('strong', null, title), h('div', {className:'log-note'}, detail),
        running && !session && h('progress', {className:'task-progress', 'aria-label':'任务进度',
          max:measurable ? total : undefined, value:measurable ? (reported.done || 0) : undefined}),
        session ? h('div', {className:'task-command-summary'}, output) : h('code', null, output)),
      h('div', {className:'task-card-actions'},
        session && action(history.expanded(task.id) ? '收起命令' : '查看命令', () => history.toggle(task, ctx)),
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
        }}, review ? '查看传输记录' : '任务详情')),
      session && history.render(task));
  }
  async function refresh(target?: number, immediately = false) {
    const ctx = options.getView(), selected = scope(ctx);
    if (!ctx) return;
    if (drawer?.selected !== selected) {
      history.reset();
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
      history.sync(current.page.tasks);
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
