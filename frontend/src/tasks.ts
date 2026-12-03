// Durable task history and operation watchers survive terminal/device switches.
(function (browser: Window) {
  'use strict';

  interface TaskContext {key: string; serial?: string; connectionId?: string}
  interface BoardContext extends TaskContext {serial: string}
  interface TransferRoute {channel?: string; source_channel?: string; destination_channel?: string}
  interface SerialWindow {connection_id: string; start_off: number}
  interface CommandReceipt {
    command?: string;
    stdout?: string;
    stderr?: string;
    stdout_truncated_bytes?: number;
    stderr_truncated_bytes?: number;
    state?: string;
    started_at?: number;
    round?: number;
    exit_code?: number;
    ssh_exit_code?: number;
    adb_exit_code?: number;
    serial_window?: SerialWindow;
  }
  interface TaskResult extends TransferRoute {
    artifact?: {name: string; size: number};
    artifact_id?: string;
    name?: string;
    sid?: string;
    serial?: string;
    path?: string;
    size?: number;
    code?: string;
    ok?: boolean;
    adb_receipt?: CommandReceipt;
    ssh_receipt?: CommandReceipt;
    serial_receipt?: CommandReceipt;
    cleanup_confirmed?: boolean;
    recovery_confirmation?: object;
  }
  interface TaskProgress extends TransferRoute {
    phase?: string;
    total?: number;
    done?: number;
    stages?: {phase: string; endpoint?: string}[];
  }
  interface Task {
    id: string;
    kind: string;
    state: string;
    actor?: string;
    created?: number;
    updated?: number;
    error?: string;
    cancel_requested?: boolean;
    progress?: TaskProgress;
    result?: TaskResult;
    targets?: {serial?: string; resolved_serial?: string; connection_id?: string}[];
  }
  interface TaskFailure extends Error {
    status?: number;
    result?: object;
    taskId?: string;
    task?: Task;
    permanent?: boolean;
    submissionUnknown?: boolean;
  }
  interface ConnectionOptions {association?: object; recover_from?: string; ssh_user?: string; ssh_password?: string}
  interface TaskStart extends ConnectionOptions {
    key: string;
    kind: string;
    actor: string;
    serial?: string;
    connection_id?: string;
  }
  interface RequestResponse {error?: string; ok?: boolean}
  interface TaskUIOptions {
    byId: (id: string) => HTMLElement;
    fetch: typeof window.fetch;
    getView: () => TaskContext | null;
    age: (seconds?: number) => string;
    visible: () => boolean;
    openBoardTest?: (task: Task) => void;
    openAdbReceipt?: (task: Task) => void;
    openFlash?: (task: Task) => void;
    retryADB?: (task: Task) => void;
    retrySSH?: (task: Task) => void;
    openSession: (task: Task) => void;
    openTransfer?: (context: TaskContext, task: Task) => void;
    openDetails?: (context: TaskContext, id: string) => void;
  }
  interface CommandUIOptions {
    byId: (id: string) => HTMLElement;
    fetch: typeof window.fetch;
    getView: () => TaskContext | null;
    boardLabel: (view: TaskContext) => string;
    canRecover: () => boolean;
    notice: (text: string) => void;
    openLogs: () => void;
    refresh: () => void;
  }
  interface TaskGlobals {DeckLabTasks: typeof taskModule}
  const global = browser as Window & TaskGlobals;

  function taskError(error: unknown): TaskFailure {
    if (error && typeof error === 'object' && 'message' in error && typeof error.message === 'string') {
      return error as TaskFailure;
    }
    return new Error(String(error));
  }
  function lookup(labels: Record<string, string>, name?: string) {
    return name && Object.prototype.hasOwnProperty.call(labels, name) ? labels[name] : '';
  }

  var states = { queued: '等待执行', running: '执行中', completed: '已完成', failed: '失败',
                 cancelled: '已取消', interrupted: '已中断' };
  var stages = {'checking-probe-settings':'检查探测设置', 'acquiring-console':'获取串口输入权限',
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
    'reading-payload-metadata':'读取基本信息', 'reclaiming-image-cache':'回收镜像准备缓存',
    'image-preparation-ready':'镜像准备完成',
    'checking-board-control-target':'核对板卡和控制权限', 'preparing-board-controller':'准备控制器',
    'sending-board-control':'交付控制请求', 'board-controller-acknowledged':'收到控制器回执',
    'board-control-finished':'控制请求结束', 'recording-existing-usb-targets':'记录操作前的 USB 设备',
    'checking-usb-identity':'等待新 USB 连接并核对串口关联', 'reading-board-serial':'读取板载序列号',
    'board-usb-identity-verified':'已核对板卡的 USB 和串口',
    'board-test-round':'正在执行用例轮次', 'board-test-completed':'用例轮次已结束'};
  function phaseLabel(phase?: string) { return lookup(stages, phase); }
  function active(task: Task) { return task.state === 'queued' || task.state === 'running'; }
  var transferNames = {'file-upload':'上传文件', 'file-download':'下载文件', 'file-copy':'板间复制'};
  function fileTransferName(task: Task) {
    return lookup(transferNames, task.kind);
  }
  function fileTransferRoute(record: TransferRoute) {
    var labels = { serial: '串口', adb: 'USB ADB', ssh: 'SSH' };
    return [record.channel || record.source_channel, record.destination_channel]
      .map(channel => lookup(labels, channel)).filter(Boolean)
      .map(label => global.DeckLabI18n?.translate(label) || label).join(' → ');
  }
  function adbRecoverable(task: Task | null | undefined, ctx: TaskContext | null | undefined) {
    return task?.kind === 'adb-connect' && task.state === 'failed' && !!ctx?.serial
      && task.targets?.some(function (target) { return target.serial === ctx.serial && target.connection_id === ctx.connectionId; })
      && task.progress?.stages?.some(function (step) {
        return step.phase === 'adb-usb-transport-closed' && /^[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12}$/.test(step.endpoint || '');
      });
  }
  function errorMessage(message?: string) {
    if (message === 'artifact quota exceeded') {
      return '控制机的文件缓存已达到额度上限。可从「已下载」复用镜像，或删除不用的镜像缓存后重试。';
    }
    return message;
  }
  function createClient(fetch: typeof window.fetch) {
    async function request<T extends object>(url: string, payload?: object, options?: RequestInit): Promise<T> {
      const response = await fetch(url, {...options, ...(payload ? {
        method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(payload),
      } : {cache: 'no-store'})});
      const data: T & RequestResponse = await response.json();
      if (data.error || data.ok === false || response.ok === false) {
        const error: TaskFailure = new Error(errorMessage(data.error) || '任务请求失败');
        error.status = response.status;
        error.result = data;
        throw error;
      }
      return data;
    }
    function watch(task: Task, ctx: TaskContext, onUpdate?: (task: Task) => void, stillWatching?: () => boolean) {
      return new Promise<TaskResult | null>(function (resolve, reject) {
        var id = task && task.id;
        function dismissed() {
          if (!stillWatching || stillWatching()) return false;
          resolve(null);
          return true;
        }
        function inspect(current: Task) {
          if (!id || !current || current.id !== id || !lookup(states, current.state)) {
            const error: TaskFailure = new Error('任务响应与请求不匹配');
            error.permanent = true;
            throw error;
          }
          if (onUpdate) {
            try { onUpdate(current); }
            catch (error) { const failure = taskError(error); failure.permanent = true; throw failure; }
          }
          if (active(current)) return false;
          if (current.state === 'completed') resolve(current.result || { ok: true });
          else {
            var failure: TaskFailure = new Error(errorMessage(current.error) || lookup(states, current.state) || '任务失败');
            failure.result = current.result; failure.taskId = id; failure.task = current; failure.permanent = true; reject(failure);
          }
          return true;
        }
        function monitor() {
          if (dismissed()) return;
          request<{task: Task}>('/api/task?id=' + encodeURIComponent(id) + '&key=' + encodeURIComponent(ctx.key)
            + (ctx.serial ? '&serial=' + encodeURIComponent(ctx.serial) : '')).then(function (data) {
            if (!dismissed() && !inspect(data.task)) setTimeout(monitor, 1000);
          }).catch(function (error: unknown) {
            if (dismissed()) return;
            const failure = taskError(error);
            if (failure.permanent || [401, 403, 404].includes(failure.status || 0)) { reject(failure); return; }
            // Losing a network response does not stop the collector or justify replay.
            setTimeout(monitor, 2000);
          });
        }
        try { if (!dismissed() && !inspect(task)) monitor(); } catch (error) { reject(error); }
      });
    }
    function start(payload: TaskStart, onUpdate?: (task: Task) => void, ctx?: TaskContext) {
      // Never retry a start whose response was lost: execution may already exist.
      // Keep credentials out of the watcher that can survive for a long task.
      var watchContext = ctx || { key: payload.key, serial: payload.serial };
      return request<{task: Task}>('/api/task-start', payload).catch(function (error: unknown) {
        // A missing start response cannot tell us whether execution began.
        const failure = taskError(error);
        if (!failure.result) failure.submissionUnknown = true;
        throw failure;
      }).then(function (data) {
        return watch(data.task, watchContext, onUpdate);
      });
    }
    return { request: request, watch: watch, start: start };
  }
  function create(options: TaskUIOptions) {
    const {h, render: paint, Fragment} = global.preact;
    var $ = options.byId, client = createClient(options.fetch), request = client.request;
    const button = (id: string) => $(id) as HTMLButtonElement;
    const list = $('d-tasks');
    var selection = '', offset = 0, sequence = 0;
    var names = { 'desktop-input': '桌面输入', identify: '识别设备', 'ssh-enable': '启用 SSH', 'ssh-connect': '建立 SSH',
                  'board-test': '板卡用例', 'team-plan': 'TitanX 用例', 'adb-command': 'ADB 命令', 'adb-connect': '建立 ADB 终端',
                  'image-download': '下载刷机镜像', 'image-prepare': '准备刷机镜像',
                  'hardware-power-on': '硬件上电', 'hardware-power-off': '硬件断电',
                  'hardware-reset': '硬件复位', 'hardware-enter-download': '进入下载模式', 'hardware-flash': '外部刷机', flash: '刷机', 'flash-inspect': '刷机预检', 'flash-preview': '预览刷写范围', 'ram-boot': '内存启动' };
    function scope(ctx: TaskContext | null) { return ctx ? ctx.serial ? 'serial:' + ctx.serial
      : 'connection:' + (ctx.connectionId || ctx.key) : ''; }
    function sameSelection(selected: string) { return !!selected && scope(options.getView()) === selected; }
    function run(kind: string, ctx: TaskContext, extra?: ConnectionOptions) {
      var refreshed = false;
      var payload: TaskStart = { key: ctx.key, serial: ctx.serial, connection_id: ctx.connectionId,
        kind: kind, actor: 'web' };
      if (extra && Object.prototype.hasOwnProperty.call(extra, 'association')) payload.association = extra.association;
      if (kind === 'adb-connect' && extra?.recover_from) payload.recover_from = extra.recover_from;
      if (kind === 'ssh-connect' && extra) {
        (['ssh_user', 'ssh_password'] as const).forEach(function (name) {
          if (Object.prototype.hasOwnProperty.call(extra, name)) payload[name] = extra[name];
        });
      }
      return client.start(payload, function () {
          if (!refreshed) { refreshed = true; refresh(); }
        });
    }
    interface TaskPage {tasks: Task[]; ctx: TaskContext; selected: string}
    interface TaskCardProps {task: Task; ctx: TaskContext; selected: string}
    let page: TaskPage | null = null;
    const pendingCancels = new Set<string>();

    function renderCards() {
      const current = page;
      paint(current ? h(Fragment, null, current.tasks.length ? current.tasks.map(task =>
        h(TaskCard, {key: task.id, task, ctx: current.ctx, selected: current.selected})) :
        '尚无后台任务；任务结果在刷新或重新打开页面后仍可查看。') : null, list);
    }

    async function cancelTask(task: Task, ctx: TaskContext, selected: string) {
      if (!sameSelection(selected) || pendingCancels.has(task.id) || task.cancel_requested) return;
      pendingCancels.add(task.id);
      renderCards();
      try {
        await request('/api/task-cancel', {id: task.id, key: ctx.key, actor: 'web'});
        if (sameSelection(selected)) await refresh();
      } catch (error) {
        if (sameSelection(selected)) $('task-status').textContent = taskError(error).message;
      } finally {
        pendingCancels.delete(task.id);
        if (sameSelection(selected)) renderCards();
      }
    }

    function TaskCard({task, ctx, selected}: TaskCardProps) {
      const transferName = fileTransferName(task);
      const title = (transferName || lookup(names, task.kind) || task.kind) + ' · ' + (lookup(states, task.state) || task.state);
      const reported = task.progress || {};
      const result = task.result || {};
      const route = transferName && (fileTransferRoute(result) || fileTransferRoute(reported));
      const detail = task.actor + ' · ' + options.age(task.created)
        + (route ? ' · ' + route : '') + (task.cancel_requested ? ' · 已请求取消' : '');
      const output = task.error || (result.artifact ? result.artifact.name + ' · ' + result.artifact.size + ' B'
        : result.sid ? '会话 ' + result.sid : result.serial ? 'SN ' + result.serial
        : result.path ? result.path + ' · ' + result.size + ' B' : '') || phaseLabel(reported.phase) || reported.phase || '';
      const running = active(task);
      const total = reported.total;
      const measurable = typeof total === 'number' && total > 0;
      const review = transferName ? options.openTransfer : undefined;
      const commandReceipt = options.openAdbReceipt &&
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
            () => options.openAdbReceipt?.(task)),
          ['flash','flash-inspect','flash-preview','ram-boot'].includes(task.kind) && options.openFlash &&
            action('查看刷机', () => options.openFlash?.(task)),
          primaryAction(),
          (review || options.openDetails) && h('button', {type:'button', 'aria-haspopup':'dialog', onClick:() => {
            if (!sameSelection(selected)) return;
            if (review) review(ctx, task);
            else options.openDetails?.(ctx, task.id);
          }}, review ? '查看传输记录' : '任务详情')));
    }
    function render(tasks: Task[], ctx: TaskContext, selected: string, more: boolean) {
      page = {tasks, ctx, selected};
      renderCards();
      $('task-pager').hidden = offset === 0 && !more;
      button('task-prev').disabled = offset === 0;
      button('task-next').disabled = !more;
      $('task-page').textContent = '第 ' + (offset / 10 + 1) + ' 页';
      $('task-status').textContent = '任务保存在采集器中；刷新页面不会取消。';
    }
    function refresh() {
      const ctx = options.getView(), selected = scope(ctx);
      if (!ctx) return;
      if (selection !== selected) {
        $('task-pager').hidden = true;
        selection = selected; offset = 0; page = null; renderCards();
        $('task-status').textContent = '正在读取任务…';
        button('task-prev').disabled = true; button('task-next').disabled = true; $('task-page').textContent = '';
      }
      var seq = ++sequence;
      return request<{tasks?: Task[]}>('/api/tasks?key=' + encodeURIComponent(ctx.key) + '&limit=11&offset=' + offset
        + (ctx.serial ? '&target_serial=' + encodeURIComponent(ctx.serial)
          : ctx.connectionId ? '&connection_id=' + encodeURIComponent(ctx.connectionId) : '')).then(function (data) {
        if (seq !== sequence || !sameSelection(selected)) return;
        var tasks = data.tasks || [];
        render(tasks.slice(0, 10), ctx, selected, tasks.length > 10);
      }).catch(function (error: unknown) {
        if (seq === sequence && sameSelection(selected)) $('task-status').textContent = '读取任务失败：' + taskError(error).message;
      });
    }
    $('task-prev').addEventListener('click', function () { offset = Math.max(0, offset - 10); refresh(); });
    $('task-next').addEventListener('click', function () { offset += 10; refresh(); });
    $('task-refresh').addEventListener('click', refresh);
    setInterval(function () { if (options.visible()) refresh(); }, 5000);
    return { run: run, refresh: refresh };
  }
  function createAdb(options: CommandUIOptions) {
    var $ = options.byId, client = createClient(options.fetch);
    const button = (id: string) => $(id) as HTMLButtonElement;
    var dialog = $('adb-command-dialog') as HTMLDialogElement, status = $('adb-command-status');
    var panel = $('adb-command-receipt'), serialPanel = $('adb-command-serial');
    var recover = button('adb-command-recover'), generation = 0;
    let context: BoardContext | null = null, task: Task | null = null;
    var labels = {checking:'正在核对 USB 和板卡身份', exited:'已收到退出回执',
      'auth-failed':'SSH 登录被拒绝，命令未执行', 'timed-out':'等待超时，板端结果未知',
      cancelled:'已停止等待，板端结果未知', unconfirmed:'未收到完整回执，请查看串口',
      rejected:'命令未执行', unavailable:'执行通道暂不可用'};
    let decoder: TextDecoder | null = null, serialOffset: number | null = null, serialBusy = false;
    function translate(text: string) { return global.DeckLabI18n ? global.DeckLabI18n.translate(text) : text; }
    function current(seq: number) {
      var view = options.getView();
      return seq === generation && dialog.open && view && context && view.serial === context.serial && view.key === context.key;
    }
    function boardQuery(view: BoardContext) {
      return '&key=' + encodeURIComponent(view.key) + '&serial=' + encodeURIComponent(view.serial);
    }
    function output(value: CommandReceipt, channel: 'stdout' | 'stderr') {
      var text = value[channel] || '';
      const omitted = value[`${channel}_truncated_bytes`];
      if (omitted) text += '\n… ' + translate('省略 {bytes} 字节').replace('{bytes}', String(omitted));
      return text || translate('（无输出）');
    }
    function showText(id: string, value: string) {
      var element = $(id);
      if (element.textContent !== value) element.textContent = value;
    }
    function render(record: Task) {
      task = record;
      var result = task.result || {}, latest = result.serial_receipt || result.ssh_receipt || result.adb_receipt || {};
      panel.hidden = !latest.command;
      showText('adb-command-text', latest.command || '');
      var fromSerial = task.kind === 'serial-command';
      var transport = fromSerial ? '串口' : task.kind === 'ssh-command' ? 'SSH' : 'ADB';
      showText('adb-command-output-title', fromSerial ? '串口输出' : '标准输出');
      $('adb-command-error-output').hidden = fromSerial;
      showText('adb-command-stdout', output(latest, 'stdout'));
      showText('adb-command-stderr', output(latest, 'stderr'));
      button('adb-command-read-serial').disabled = !latest.serial_window || serialBusy;
      recover.hidden = !['adb-command','ssh-command','serial-command'].includes(task.kind) || active(task) || result.cleanup_confirmed !== false
        || !!result.recovery_confirmation || !options.canRecover();
      var receiptState = task.state === 'interrupted' && latest.state === 'running' ? 'unconfirmed' : latest.state;
      status.textContent = [latest.started_at && new Date(latest.started_at * 1000).toLocaleString(),
        latest.round && '第 ' + latest.round + ' 轮启动回执', (task.kind === 'serial-command' && receiptState === 'checking' ? '正在核对串口和板卡身份'
          : receiptState === 'running' ? '等待 ' + transport + ' 回执'
          : receiptState === 'disconnected' ? transport + ' 已断开，板端结果未知' : lookup(labels, receiptState)) || lookup(states, task.state),
        Number.isInteger(latest.exit_code) && '板端退出码 ' + latest.exit_code,
        !Number.isInteger(latest.exit_code) && Number.isInteger(latest.ssh_exit_code ?? latest.adb_exit_code)
          && transport + ' 客户端退出码 ' + (latest.ssh_exit_code ?? latest.adb_exit_code),
        task.error, '任务 ' + task.id].filter(Boolean).join(' · ');
    }
    function show(record: Task, view: BoardContext, seq: number) {
      ($('adb-command-original') as HTMLDetailsElement).open = ['adb-command', 'ssh-command', 'serial-command'].includes(record.kind);
      render(record);
      if (active(record)) client.watch(record, view, function (latest) {
        render(latest);
      }, function () { return !!current(seq); }).catch(function (error: unknown) {
        if (current(seq) && task && active(task)) status.textContent = taskError(error).message;
      });
    }
    function open(record: Task | null | undefined) {
      var view = options.getView();
      if (!view || !view.serial || !record) {
        options.notice('请先连接并识别板卡的串口');
        return;
      }
      context = {key: view.key, serial: view.serial, connectionId: view.connectionId};
      var seq = ++generation;
      task = null; decoder = null; serialOffset = null; serialBusy = false;
      panel.hidden = true; serialPanel.hidden = true;
      $('adb-command-title').textContent = record.kind === 'serial-command' ? '串口命令回执' : record.kind === 'ssh-command' ? 'SSH 命令回执' : 'ADB 命令回执';
      $('adb-command-board').textContent = options.boardLabel(view) + ' · SN ' + view.serial;
      $('adb-command-read-serial').textContent = '查看本次串口';
      $('adb-command-serial-output').textContent = ''; status.textContent = '';
      if (!dialog.open) dialog.showModal();
      show(record, context, seq);
    }
    dialog.addEventListener('close', function () { if (!dialog.open) ++generation; });
    button('adb-command-read-serial').addEventListener('click', function () {
      var seq = generation, readSerial = button('adb-command-read-serial');
      var latest = task && task.result && (task.result.serial_receipt || task.result.ssh_receipt || task.result.adb_receipt);
      const cursor = latest?.serial_window;
      var note = $('adb-command-serial-status');
      if (!current(seq) || !context || !cursor || readSerial.disabled || serialBusy) return;
      serialPanel.hidden = false;
      var next = serialOffset === null ? cursor.start_off : serialOffset;
      var log = $('adb-command-serial-output');
      serialBusy = true; readSerial.disabled = true; note.textContent = '正在读取原串口…';
      client.request<{data_b64: string; off: number; alive: boolean; more: boolean}>(
        '/api/serial?off=' + next + '&wait=0&max_bytes=65536&connection_id=' + encodeURIComponent(cursor.connection_id) + boardQuery(context))
        .then(function (data) {
          if (!current(seq)) return;
          var raw = Uint8Array.from(atob(data.data_b64), function (value) { return value.charCodeAt(0); });
          if (!decoder || data.off - raw.length !== next) decoder = new TextDecoder();
          log.textContent = ((log.textContent || '') + decoder.decode(raw, {stream:true})).slice(-65536);
          serialOffset = data.off;
          var gap = data.off - raw.length > next ? '原串口窗口的开头已归档。' : '';
          note.textContent = gap + '串口位置 ' + cursor.start_off + '–' + data.off + (data.alive ? '' : ' · 串口已断开');
          readSerial.textContent = data.more ? '继续读取串口' : '刷新本次串口';
        }).catch(function (error: unknown) {
          const failure = taskError(error);
          if (current(seq)) note.textContent = failure.status === 404 ? '原串口连接已更换，请查看串口归档。' : failure.message;
        }).finally(function () { if (current(seq)) { serialBusy = false; readSerial.disabled = false; } });
    });
    $('adb-command-open-logs').addEventListener('click', function () {
      if (!current(generation)) return;
      dialog.close(); options.openLogs();
    });
    recover.addEventListener('click', function () {
      if (!current(generation) || !task || recover.hidden || recover.disabled) return;
      var reason = global.prompt(translate('确认原板端操作已停止后，填写判断依据。'));
      if (!reason || !reason.trim()) return;
      var seq = generation;
      recover.disabled = true;
      client.request<{task: Task}>('/api/task-recovery', {id:task.id, expected_updated:task.updated,
        process_stopped_confirmed:true, reason:reason.trim()}).then(function (response) {
        options.refresh();
        if (current(seq)) render(response.task);
      }).catch(function (error: unknown) { if (current(seq)) status.textContent = taskError(error).message; })
        .finally(function () { recover.disabled = false; });
    });
    return {open: open};
  }
  const taskModule = { create: create, createClient: createClient, createAdb: createAdb, errorMessage: errorMessage,
    phaseLabel: phaseLabel, adbRecoverable: adbRecoverable, fileTransferRoute: fileTransferRoute,
    fileTransferName: fileTransferName, stateLabel: (state?: string) => lookup(states, state), isActive: active };
  global.DeckLabTasks = taskModule;
})(window);
