// Durable task history and operation watchers survive terminal/device switches.
const deckLabTasks = (function (browser: Window) {
  'use strict';

  interface TaskContext {key: string; serial?: string; connectionId?: string; targetId?: string}
  interface BoardContext extends TaskContext {serial: string}
  interface TransferRoute {channel?: string; source_channel?: string; destination_channel?: string}
  interface TransferLeg {channel?: string; started_at?: number}
  interface TransferProgress extends TransferRoute {transfer?: {source?: TransferLeg; destination?: TransferLeg}}
  interface ControlRoute {provider?: string; transport?: string; acknowledged?: boolean; serial_written?: boolean}
  interface TransportStage {phase: string; endpoint?: string}
  interface TransportTask {
    kind: string;
    outcome?: string;
    progress?: TransferProgress & {stages?: TransportStage[]};
    flash_targets?: unknown[];
    result?: TransferRoute & {
      control?: ControlRoute;
      control_result?: string;
      provider?: string;
      serial_receipt?: {state?: string};
      adb_receipt?: {state?: string};
      ssh_receipt?: {state?: string};
      ssh_enable_receipt?: {state?: string};
      sid?: string;
      desktop_route?: string;
    };
  }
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
    action?: string;
    artifact?: {name: string; size: number};
    artifact_id?: string;
    name?: string;
    sid?: string;
    serial?: string;
    ip?: string;
    ssh_user?: string;
    ssh_credentials_saved?: boolean;
    ssh_credentials_note?: string;
    device_key?: string;
    ips?: string[];
    identified?: boolean;
    sshd?: string;
    path?: string;
    size?: number;
    written_bytes?: number;
    payload_bytes?: number;
    code?: string;
    ok?: boolean;
    adb_receipt?: CommandReceipt;
    ssh_receipt?: CommandReceipt;
    serial_receipt?: CommandReceipt;
    ssh_enable_receipt?: CommandReceipt;
    control?: ControlRoute;
    provider?: string;
    desktop_route?: string;
    serial_artifact_id?: string;
    cleanup_confirmed?: boolean;
    recovery_confirmation?: DeckLabTaskRecovery.Confirmation;
  }
  interface TaskProgress extends TransferProgress {
    phase?: string;
    total?: number;
    done?: number;
    stages?: TransportStage[];
  }
  interface Task {
    id: string;
    kind: string;
    state: string;
    outcome?: string;
    actor?: string;
    request_id?: string;
    created?: number;
    updated?: number;
    error?: string;
    cancel_requested?: boolean;
    progress?: TaskProgress;
    result?: TaskResult;
    targets?: {serial?: string; resolved_serial?: string; connection_id?: string}[];
    flash_targets?: {target_id: string; generation?: string; target_generation?: string}[];
  }
  interface TaskFailure extends Error {
    status?: number;
    result?: object;
    taskId?: string;
    task?: WatchedTask;
    permanent?: boolean;
    submissionUnknown?: boolean;
  }
  interface ConnectionOptions {association?: object; recover_from?: string; ssh_user?: string; ssh_password?: string}
  interface TaskStart extends ConnectionOptions {
    key?: string;
    kind: string;
    actor: string;
    serial?: string;
    connection_id?: string;
    request_id?: string;
  }
  interface RequestResponse {error?: string; ok?: boolean}
  interface WatchedTask {id?: string; state?: string; error?: string; kind?: string; request_id?: string}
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
  function opensTerminal(kind: string) {
    return kind === 'adb-connect' || kind === 'ssh-connect';
  }

  var states = { queued: '等待执行', running: '执行中', completed: '已完成', failed: '失败',
                 cancelled: '已取消', interrupted: '已中断' };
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
  function active(task: {state?: string}) { return task.state === 'queued' || task.state === 'running'; }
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
      .map(label => global.DeckLabI18n?.translate(label) || label).join(' → ');
  }
  function adbRecoverable(task: Task | null | undefined, ctx: TaskContext | null | undefined) {
    return !!(task?.kind === 'adb-connect' && task.state === 'failed' && !!ctx?.serial
      && task.targets?.some(function (target) { return target.serial === ctx.serial && target.connection_id === ctx.connectionId; })
      && task.progress?.stages?.some(function (step) {
        return step.phase === 'adb-usb-transport-closed' && /^[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12}$/.test(step.endpoint || '');
      }));
  }
  function errorMessage(message?: string) {
    if (message === 'artifact quota exceeded') {
      return '控制机的文件缓存已达到额度上限。可从「已下载」复用镜像，或删除不用的镜像缓存后重试。';
    }
    return message;
  }
  function createClient(fetch: typeof window.fetch) {
    async function request<T>(url: string, payload?: object, options?: RequestInit): Promise<T> {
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
    function watchResult<T extends WatchedTask, Result extends object>(task: T & {result?: Result}, ctx: TaskContext,
        onUpdate?: ((task: T) => void) | null, stillWatching?: () => boolean, missingResult?: Result) {
      return new Promise<Result | null>(function (resolve, reject) {
        const id = task?.id || '';
        function dismissed() {
          if (!stillWatching || stillWatching()) return false;
          resolve(null);
          return true;
        }
        function inspect(current: T & {result?: Result}) {
          if (!id || !current || current.id !== id || !current.state || !lookup(states, current.state)) {
            const error: TaskFailure = new Error('任务响应与请求不匹配');
            error.permanent = true;
            throw error;
          }
          if (onUpdate) {
            try { onUpdate(current); }
            catch (error) { const failure = taskError(error); failure.permanent = true; throw failure; }
          }
          if (active(current)) return false;
          if (current.state === 'completed') resolve(current.result || missingResult || null);
          else {
            var failure: TaskFailure = new Error(errorMessage(current.error) || lookup(states, current.state) || '任务失败');
            failure.result = current.result; failure.taskId = id; failure.task = current; failure.permanent = true; reject(failure);
          }
          return true;
        }
        function monitor() {
          if (dismissed()) return;
          request<{task: T & {result?: Result}}>('/api/task?id=' + encodeURIComponent(id) + '&key=' + encodeURIComponent(ctx.key)
            + (ctx.serial ? '&serial=' + encodeURIComponent(ctx.serial) : '')
            + (ctx.targetId ? '&target_id=' + encodeURIComponent(ctx.targetId) : '')).then(function (data) {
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
    function watch(task: Task, ctx: TaskContext, onUpdate?: (task: Task) => void, stillWatching?: () => boolean) {
      return watchResult<Task, TaskResult>(task, ctx, onUpdate, stillWatching, {ok:true});
    }
    function start<T extends WatchedTask = Task>(payload: TaskStart, onUpdate?: (task: T) => void, ctx?: TaskContext,
        recovery?: {query: URLSearchParams; matches(task: T): boolean}) {
      // Never retry a start whose response was lost: execution may already exist.
      // Keep credentials out of the watcher that can survive for a long task.
      const {kind, request_id: requestId, connection_id: connectionId} = payload;
      var watchContext = ctx || { key: String(payload.key), serial: payload.serial };
      return request<{task: T & {result?: TaskResult}}>('/api/task-start', payload).catch(async function (error: unknown) {
        // A missing start response cannot tell us whether execution began.
        const failure = taskError(error);
        if (requestId && (opensTerminal(kind) || recovery)
            && (!failure.result || failure.status === 408 || (failure.status || 0) >= 500)) {
          const query = new URLSearchParams(recovery?.query);
          query.set('request_id', requestId);
          if (!recovery && connectionId) query.set('connection_id', connectionId);
          try {
            const original = await request<{task: T & {result?: TaskResult}}>('/api/task?' + query);
            if (original.task?.request_id === requestId && original.task.kind === kind
                && (!recovery || recovery.matches(original.task))) return original;
          } catch {
            // Leave an unconfirmed submission in the task history.
          }
          failure.submissionUnknown = true;
        }
        if (!failure.result) failure.submissionUnknown = true;
        throw failure;
      }).then(function (data) {
        return watchResult<T, TaskResult>(data.task, watchContext, onUpdate, undefined, {ok:true});
      });
    }
    return {request, watch, watchResult, start};
  }
  function create(options: TaskUIOptions) {
    const {h, render: paint, Fragment} = global.preact;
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
        payload.request_id = Array.from(global.crypto.getRandomValues(new Uint8Array(16)),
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
        + ' · ' + (lookup(states, task.state) || task.state);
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
    return global.DeckLabI18n ? global.DeckLabI18n.translate(text) : text;
  }
  function formatCommandOutput(value: CommandReceipt, channel: 'stdout' | 'stderr') {
    let text = value[channel] || '';
    const omitted = value[`${channel}_truncated_bytes`];
    if (omitted) text += '\n… ' + commandTranslation('省略 {bytes} 字节').replace('{bytes}', String(omitted));
    return text || commandTranslation('（无输出）');
  }
  function commandStatus(task: Task, latest: CommandReceipt, transport: string) {
    const state = task.state === 'interrupted' && latest.state === 'running' ? 'unconfirmed' : latest.state;
    const receiptStatus = task.kind === 'serial-command' && state === 'checking' ? '正在核对串口和板卡身份'
      : state === 'running' ? '等待 ' + transport + ' 回执'
      : state === 'disconnected' ? transport + ' 已断开，板端结果未知' : lookup(commandStates, state);
    return [latest.started_at && new Date(latest.started_at * 1000).toLocaleString(),
      latest.round && '第 ' + latest.round + ' 轮启动回执', receiptStatus || lookup(states, task.state),
      Number.isInteger(latest.exit_code) && '板端退出码 ' + latest.exit_code,
      !Number.isInteger(latest.exit_code) && Number.isInteger(latest.ssh_exit_code ?? latest.adb_exit_code)
        && transport + ' 客户端退出码 ' + (latest.ssh_exit_code ?? latest.adb_exit_code),
      task.error, '任务 ' + task.id].filter(Boolean).join(' · ');
  }

  function createAdb(options: CommandUIOptions) {
    const {h, render, Fragment} = global.preact;
    const dialog = options.byId('adb-command-dialog') as HTMLDialogElement;
    const client = createClient(options.fetch);
    let generation = 0;
    let receipt: CommandView | null = null;
    // The previous installed HTML includes the former static body.
    dialog.textContent = '';

    function current(view: CommandView) {
      const target = options.getView();
      return view === receipt && dialog.open && target?.serial === view.context.serial
        && target.key === view.context.key && target.connectionId === view.context.connectionId;
    }
    function boardQuery(view: BoardContext) {
      return '&key=' + encodeURIComponent(view.key) + '&serial=' + encodeURIComponent(view.serial);
    }
    function paint(view: CommandView) {
      const task = view.task;
      const latest = latestCommand(task);
      const serial = view.serial;
      const fromSerial = task.kind === 'serial-command';
      const transport = fromSerial ? '串口' : task.kind === 'ssh-command' ? 'SSH' : 'ADB';
      render(h(Fragment, {key:view.generation},
        h('div', {className:'agent-share-head'},
          h('strong', {id:'adb-command-title'}, fromSerial ? '串口命令回执' : transport + ' 命令回执'),
          h('form', {method:'dialog'}, h('button', {type:'submit'}, '关闭'))),
        h('p', {id:'adb-command-board', className:'log-note'}, view.board),
        h('p', {id:'adb-command-status', className:'log-note', role:'status'}, view.watchError || commandStatus(task, latest, transport)),
        h('section', {id:'adb-command-receipt', hidden:!latest.command},
          h('details', {id:'adb-command-original', open:view.originalOpen,
            onToggle:(event: import('preact').TargetedEvent<HTMLDetailsElement>) => { view.originalOpen = event.currentTarget.open; }},
            h('summary', null, '原命令'), h('pre', {id:'adb-command-text', 'data-i18n-ignore':''}, latest.command || '')),
          h('div', null, h('strong', {id:'adb-command-output-title'}, fromSerial ? '串口输出' : '标准输出'),
            h('pre', {id:'adb-command-stdout', 'data-i18n-ignore':''}, formatCommandOutput(latest, 'stdout'))),
          h('div', {id:'adb-command-error-output', hidden:fromSerial}, h('strong', null, '标准错误'),
            h('pre', {id:'adb-command-stderr', 'data-i18n-ignore':''}, formatCommandOutput(latest, 'stderr'))),
          h('div', {className:'adb-command-actions'},
            h('button', {id:'adb-command-read-serial', type:'button', disabled:!latest.serial_window || !!serial?.busy,
              onClick:() => readSerial(view)}, serial?.label || '查看本次串口'),
            h('button', {id:'adb-command-open-logs', type:'button', onClick:() => {
              if (current(view)) { dialog.close(); options.openLogs(); }
            }}, '打开串口归档'),
            h('button', {id:'adb-command-recover', type:'button', hidden:!canRecoverCommand(task, options.canRecover()),
            disabled:!!view.recovery, onClick:() => recover(view)}, '确认停止并释放板卡')),
          h('section', {id:'adb-command-serial', hidden:!serial, 'aria-busy':!!serial?.busy},
            h('p', {id:'adb-command-serial-status', className:'log-note', role:'status'}, serial?.message),
            h('pre', {id:'adb-command-serial-output', 'data-i18n-ignore':''}, serial?.text)))), dialog);
    }
    function update(view: CommandView, task: Task) {
      view.task = task;
      view.watchError = '';
      if (view.serial && !sameSerialWindow(view.serial.cursor, latestCommand(task).serial_window)) view.serial = null;
      paint(view);
    }
    function open(record: Task | null | undefined) {
      const target = options.getView();
      if (!target?.serial || !record) {
        options.notice('请先连接并识别板卡的串口');
        return;
      }
      const view: CommandView = {
        generation:++generation,
        context:{key:target.key,serial:target.serial,connectionId:target.connectionId},
        board:options.boardLabel(target) + ' · SN ' + target.serial,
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
      if (!current(view) || !cursor || view.serial?.busy) return;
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
        const data = await client.request<{data_b64: string; off: number; alive: boolean; more: boolean}>(
          '/api/serial?off=' + next + '&wait=0&max_bytes=65536&connection_id=' + encodeURIComponent(cursor.connection_id) + boardQuery(view.context));
        if (!valid()) return;
        const raw = Uint8Array.from(atob(data.data_b64), char => char.charCodeAt(0));
        const gap = data.off - raw.length > next;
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
      const reason = global.prompt(commandTranslation('确认原板端操作已停止后，填写判断依据。'))?.trim();
      if (!reason) return;
      const task = view.task;
      view.recovery = 'submitting';
      paint(view);
      try {
        const result = await DeckLabTaskRecovery.confirm<Task>(client.request, task, reason);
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
  function desktopActionLabel(task: {kind: string; result?: {action?: string}}) {
    return task.kind === 'desktop-input' && task.result?.action === 'clipboard' ? '写入桌面剪贴板' : '';
  }
  const taskModule = { create: create, createClient: createClient, createAdb: createAdb, errorMessage: errorMessage,
    phaseLabel: phaseLabel, adbRecoverable: adbRecoverable, fileTransferRoute: fileTransferRoute,
    controlTransportLabel, configuredControlRoute, taskControlTransport, taskStageTransport, taskTransportRoute, desktopActionLabel,
    fileTransferName: fileTransferName, stateLabel: (state?: string) => lookup(states, state), isActive: active };
  global.DeckLabTasks = taskModule;
  return taskModule;
})(window);
