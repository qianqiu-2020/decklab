(function (browser: Window) {
  'use strict';

  interface Board {key: string; serial?: string; connection_id?: string; alive?: boolean}
  interface BoardContext {key: string; serial?: string; connectionId?: string}
  interface TransferContext extends BoardContext {connection_id?: string}
  interface Route {channel?: string; source_channel?: string; destination_channel?: string}
  interface RateDiagnostics {effective_kib_s?: number; source_kib_s?: number; destination_kib_s?: number; total_s?: number}
  interface Endpoint {
    channel?: string;
    device?: string;
    serial?: string;
    path?: string;
    name?: string;
    state?: string;
    bytes?: number;
    attempted_bytes?: number;
    verified_bytes?: number;
    started_at?: number;
    finished_at?: number;
  }
  interface TransferReceipt {
    source?: Endpoint;
    destination?: Endpoint;
    total_bytes?: number;
    sha256?: string;
    failed_side?: 'source' | 'destination';
    failed_operation?: string;
    rate_diagnostics?: RateDiagnostics;
    stages?: {phase: string; at?: number}[];
  }
  interface TransferResult extends Route {
    size?: number;
    sha256?: string;
    path?: string;
    name?: string;
    artifact_id?: string;
    source_device?: string;
    destination_device?: string;
    rate_diagnostics?: RateDiagnostics;
    transfer?: TransferReceipt;
  }
  interface TransferProgress extends Route {phase?: string; total?: number; done?: number; transfer?: TransferReceipt}
  interface TransferTask {
    id: string;
    kind: string;
    state: string;
    actor?: string;
    created?: number;
    updated?: number;
    error?: string;
    cancel_requested?: boolean;
    progress?: TransferProgress;
    result?: TransferResult;
    targets?: {serial: string; connection_id?: string; resolved_serial?: string}[];
  }
  interface DeviceScope {key: string; serial: string; actor: 'web'}
  interface TransferSource extends DeviceScope {connection_id?: string; path: string}
  type TaskPayload = TransferSource & (
    {kind: 'file-download'; channel: string}
    | {kind: 'file-upload'; channel: string; overwrite: boolean; artifact_id: string}
    | {kind: 'file-copy'; source_channel: string; destination_channel: string; to_key: string;
       to_serial: string; to_connection_id?: string; to_path: string; overwrite: boolean}
  );
  interface TaskClient {
    request<T>(url: string, payload?: object): Promise<T>;
    watch(task: TransferTask, ctx: BoardContext, onUpdate: (task: TransferTask) => void, current: () => boolean): Promise<TransferResult | null>;
    start(payload: TaskPayload, onUpdate: (task: TransferTask) => void, ctx: BoardContext): Promise<TransferResult>;
  }
  interface TransferGlobals {
    DeckLabTasks: {
      createClient(fetch: typeof window.fetch): TaskClient;
      fileTransferRoute(record: Route): string;
      fileTransferName(task: TransferTask): string;
      stateLabel(state: string): string;
      isActive(task: TransferTask): boolean;
    };
  }
  interface Artifact {id: string; size?: number; sha256?: string; received?: number}
  interface ProgressMeter {start: number; samples: {time: number; offset: number}[]; shown: number}
  interface DragState {id: number; x: number; y: number; left: number; top: number}
  interface ActiveTask {id: string; key: string; cancelPending?: boolean}
  type SelectId = 'ft-mode' | 'ft-channel' | 'ft-target-device' | 'ft-destination-channel';
  type InputId = 'ft-file' | 'ft-source' | 'ft-target' | 'ft-overwrite';
  type ButtonId = 'ft-start' | 'ft-cancel' | 'ft-review-refresh' | 'ft-review-prev' | 'ft-review-next';
  interface TransferElement {
    (id: SelectId): HTMLSelectElement;
    (id: InputId): HTMLInputElement;
    (id: ButtonId): HTMLButtonElement;
    (id: 'file-transfer-dialog' | 'ft-review-dialog'): HTMLDialogElement;
    (id: 'ft-review-download'): HTMLAnchorElement;
    (id: 'ft-progress' | 'ft-review-meter'): HTMLProgressElement;
    (id: string): HTMLElement;
  }

  const global = browser as Window & TransferGlobals;
  const {h, render: renderComponent, Fragment} = global.preact;
  var fetch = global.DeckLabUI.fetch;
  var byId = ((id: string) => document.getElementById(id)) as TransferElement;
  var dialog = byId('file-transfer-dialog');
  var board: Board | null = null, devices: Board[] = [], busy = false, cancelled = false;
  var meter: ProgressMeter | null = null, drag: DragState | null = null;
  var activeTask: ActiveTask | null = null, taskStarting = false;
  var taskClient = global.DeckLabTasks.createClient(fetch);
  var taskUI = global.DeckLabTasks;

  function status(text: string) { byId('ft-status').textContent = text; }
  function routeSuffix(record: Route) {
    var route = global.DeckLabTasks.fileTransferRoute(record);
    return route ? ' · ' + route : '';
  }
  async function checkChannels(channels: string[]) {
    var capabilities = await taskClient.request<{file_transfer?: {channels?: string[]}}>('/api/capabilities');
    const supported = capabilities.file_transfer?.channels;
    if (!Array.isArray(supported) || channels.some(function (channel) { return !supported.includes(channel); }))
      throw new Error('当前采集器不支持所选传输通路。');
    checkCancelled();
  }
  function rateText(value: number) { return global.DeckLabUI.formatBytes(Math.round(value)) + '/s'; }
  function basename(path: string) { return path.split('/').filter(Boolean).pop() || 'board-file'; }
  function bytes(raw: Uint8Array) {
    var binary = '';
    for (var i = 0; i < raw.length; i++) binary += String.fromCharCode(raw[i]);
    return btoa(binary);
  }
  function duration(seconds: number) {
    if (!Number.isFinite(seconds)) return '计算中';
    seconds = Math.max(0, Math.ceil(seconds));
    if (seconds < 60) return seconds + ' 秒';
    var minutes = Math.floor(seconds / 60);
    return (minutes >= 60 ? Math.floor(minutes / 60) + ' 小时 ' : '')
      + (minutes % 60) + ' 分 ' + (seconds % 60) + ' 秒';
  }
  function beginProgress() {
    var now = performance.now();
    meter = {start: now, samples: [{time: now, offset: 0}], shown: 0};
    return meter;
  }
  function averageRate(size: number) {
    return meter ? size / Math.max(0.001, (performance.now() - meter.start) / 1000) : 0;
  }
  function completedRate(result: TransferResult) {
    var measured = result.rate_diagnostics?.effective_kib_s;
    return number(measured) ? measured * 1024 : averageRate(result.size ?? 0);
  }
  function progress(offset: number, size: number, detail?: string) {
    byId('ft-progress').value = size ? Math.round(offset / size * 100) : 100;
    var progressMeter = meter || beginProgress();
    var now = performance.now();
    progressMeter.samples.push({time: now, offset});
    while (progressMeter.samples.length > 2 && progressMeter.samples[1].time < now - 5000) progressMeter.samples.shift();
    if (now - progressMeter.shown < 500 && offset < size) return;
    var first = progressMeter.samples[0], elapsed = (now - first.time) / 1000;
    var rate = elapsed > 0.05 ? (offset - first.offset) / elapsed : 0;
    var remaining = rate > 0 ? (size - offset) / rate : Infinity;
    status(global.DeckLabUI.formatBytes(offset) + ' / ' + global.DeckLabUI.formatBytes(size)
      + ' · ' + (rate > 0 ? rateText(rate) : '速率计算中')
      + ' · 预计剩余 ' + duration(remaining) + (detail ? ' · ' + detail : ''));
    progressMeter.shown = now;
  }
  function checkCancelled() { if (cancelled) throw new Error('已取消传输'); }
  function scope(selected: Board): DeviceScope { return {key: selected.key, serial: selected.serial || '', actor: 'web'}; }

  function number(value: unknown): value is number {
    return typeof value === 'number' && Number.isFinite(value) && value >= 0;
  }

  function errorMessage(error: unknown) { return error instanceof Error ? error.message : String(error); }
  function statusCode(error: unknown) {
    return error instanceof Error ? (error as Error & {status?: number}).status : undefined;
  }
  function hasTask(error: unknown) {
    return error instanceof Error && !!(error as Error & {task?: TransferTask}).task;
  }

  function labelFor(labels: Record<string, string>, key?: string) {
    return key && Object.prototype.hasOwnProperty.call(labels, key) ? labels[key] : undefined;
  }

  function createReview() {
    var reviewDialog = byId('ft-review-dialog'), context: BoardContext = {key: ''}, page = 0, pageSize = 8;
    var historyVersion = 0, recordVersion = 0;
    var history = byId('ft-review-history'), statusBox = byId('ft-review-status');
    var record = byId('ft-review-record'), list = byId('ft-review-list');
    var visibleTasks = new Map<HTMLButtonElement, TransferTask>();
    var sizeText = global.DeckLabUI.formatBytes;
    var phases = {checking:'核对设备和传输通路', staging:'暂存文件', uploading:'写入开发板',
      downloading:'从开发板读取', copying:'在板卡之间传输', verifying:'校验文件',
      publishing:'保存文件', completed:'传输完成'};
    var endpointStates = {waiting:'等待执行', running:'执行中', complete:'已完成',
      interrupted:'已中断', stopped:'已停止', failed:'失败', cancelled:'已取消'};
    var failedOperations = {preparing:'传输准备', reading:'读取阶段', writing:'写入阶段', verifying:'文件校验'};

    function node<K extends keyof HTMLElementTagNameMap>(tag: K, container: HTMLElement, content?: string, literal?: boolean) {
      var element = document.createElement(tag);
      if (literal) element.setAttribute('data-i18n-ignore', '');
      if (content !== undefined) element.textContent = content;
      container.appendChild(element);
      return element;
    }
    function message(text: string, literal?: boolean) {
      if (literal) statusBox.setAttribute('data-i18n-ignore', '');
      else statusBox.removeAttribute('data-i18n-ignore');
      statusBox.textContent = text || '';
      statusBox.hidden = !text;
    }
    function timestamp(seconds?: number) { return seconds ? new Date(seconds * 1000).toLocaleString() : ''; }
    function query() { return 'key=' + encodeURIComponent(context.key); }
    function title(task: TransferTask) { return taskUI.fileTransferName(task) + ' · ' + taskUI.stateLabel(task.state); }
    function route(task: TransferTask, receipt: TransferReceipt) {
      var source = receipt.source?.channel, destination = receipt.destination?.channel;
      return taskUI.fileTransferRoute({source_channel: source || destination,
        destination_channel: source && destination}) || taskUI.fileTransferRoute(task.result || {})
        || taskUI.fileTransferRoute(task.progress || {});
    }
    function EndpointCard({label, value, station, counterLabel, active}: {
      label: string; value: Endpoint | null | undefined; station: boolean; counterLabel: string; active: boolean;
    }) {
      const link = taskUI.fileTransferRoute({channel: value?.channel});
      const name = value?.device || (value?.serial ? 'SN ' + value.serial : '');
      const outcome = !active && value?.state === 'running' ? 'interrupted' : value?.state;
      const state = labelFor(endpointStates, outcome);
      const bytesRead = value?.bytes;
      const attempted = value?.attempted_bytes;
      const verified = value?.verified_bytes;
      const showCounts = number(bytesRead) && (bytesRead > 0 || (number(attempted) && attempted > 0) || value?.state === 'complete');
      return h('div', {className:'ft-review-endpoint'},
        h('div', {className:'ft-review-endpoint-head'}, h('span', null, label), link && h('small', null, link)),
        station ? h('strong', null, '控制机') : name ? h('strong', {'data-i18n-ignore':''}, name)
          : h('strong', null, active ? '等待端点信息' : '旧记录未保存端点'),
        value?.device && value.serial && h('small', {'data-i18n-ignore':''}, 'SN ' + value.serial),
        (value?.path || value?.name) && h('code', {'data-i18n-ignore':''}, value.path || value.name),
        state && h('small', null, state),
        showCounts && h('dl', {className:'ft-review-endpoint-counts'},
          number(attempted) && attempted > bytesRead && h(Fragment, null,
            h('dt', null, '尝试传输'), h('dd', {'data-i18n-ignore':''}, sizeText(attempted))),
          h('dt', null, counterLabel), h('dd', {'data-i18n-ignore':''}, sizeText(bytesRead)),
          number(verified) && h(Fragment, null,
            h('dt', null, '已校验'), h('dd', {'data-i18n-ignore':''}, sizeText(verified)))));
    }

    function showEndpoints(task: TransferTask, receipt: TransferReceipt, result: TransferResult) {
      var copy = task.kind === 'file-copy', upload = task.kind === 'file-upload';
      var matches = (task.targets || []).filter(function (target) {
        return context.serial && [target.serial, target.resolved_serial].includes(context.serial)
          || context.connectionId && target.connection_id === context.connectionId;
      });
      var original = matches[0] || (task.targets || [])[0];
      var board = original && {device: context.key, serial: original.resolved_serial || original.serial, path: result.path};
      var source = receipt.source || (copy ? {device: result.source_device} : upload ? null : board);
      var destination = receipt.destination || (copy ? {device: result.destination_device, path: result.path} : upload ? board : {name: result.name});
      var active = taskUI.isActive(task);
      renderComponent(h(Fragment, null,
        h(EndpointCard, {label:'来源端', value:source, station:upload, counterLabel:'已读取', active}),
        h(EndpointCard, {label:'目标端', value:destination, station:task.kind === 'file-download', counterLabel:'已接收', active})),
      byId('ft-review-endpoints'));
    }
    function render(task: TransferTask) {
      var progress = task.progress || {}, result = task.result || {};
      var receipt = progress.transfer || result.transfer || {};
      var active = taskUI.isActive(task), phase = labelFor(phases, progress.phase) || '等待执行';
      byId('ft-review-operation').textContent = taskUI.fileTransferName(task);
      var chip = byId('ft-review-state');
      chip.textContent = taskUI.stateLabel(task.state); chip.dataset.state = task.state;
      showEndpoints(task, receipt, result);
      var details = byId('ft-review-details'); details.textContent = '';
      function field(label: string, value?: string, literal?: boolean) {
        if (!value) return;
        var item = node('div', details);
        node('dt', item, label); node('dd', item, value, literal);
      }
      field('传输通路', route(task, receipt));
      if (task.kind === 'file-copy') field('数据路径', '经控制机中转');
      if (task.kind === 'file-copy' && !receipt.source) field('关联板卡', (task.targets || []).map(function (target) {
        return target.resolved_serial || target.serial;
      }).filter(Boolean).join(' · '), true);
      field('任务 ID', task.id, true);
      field('发起者', task.actor, true);
      field('提交时间', timestamp(task.created), true);
      if (!active) field('结束时间', timestamp(task.updated), true);
      var failure = labelFor(failedOperations, receipt.failed_operation);
      if (receipt.failed_side && failure) {
        field(task.state === 'cancelled' ? '取消位置' : '出错位置', (receipt.failed_side === 'source' ? '来源端' : '目标端')
          + ' · ' + failure);
      }
      var size = result.size ?? receipt.total_bytes ?? progress.total;
      if (number(size) && (size > 0 || task.state === 'completed')) field('文件大小', sizeText(size));
      var hash = result.sha256 || receipt.sha256;
      if (hash && /^[a-f\d]{64}$/i.test(hash)) field('SHA-256', hash, true);
      var rates = result.rate_diagnostics || receipt.rate_diagnostics || {};
      const samples = [['平均速率', rates.effective_kib_s], ['源读取速率', rates.source_kib_s],
        ['目标写入速率', rates.destination_kib_s]] as const;
      for (const [label, value] of samples) if (number(value) && value > 0) field(label, rateText(value * 1024));
      if (number(rates.total_s)) field('传输耗时', duration(rates.total_s));
      const meter = byId('ft-review-meter'), total = progress.total, done = progress.done;
      byId('ft-review-progress').hidden = !active;
      byId('ft-review-phase').textContent = phase;
      const measured = number(total) && total > 0 && number(done);
      byId('ft-review-progress-amount').textContent = measured ? sizeText(done) + ' / ' + sizeText(total) : '';
      if (measured) { meter.max = total; meter.value = Math.min(done, total); }
      else meter.removeAttribute('value');
      var milestones: {label: string; at?: number}[] = [];
      for (const step of receipt.stages || []) {
        const label = labelFor(phases, step.phase);
        if (label) milestones.push({label, at:step.at});
      }
      function appendMilestone(label: string, at?: number) { if (at) milestones.push({label, at}); }
      appendMilestone('开始读取来源文件', receipt.source?.started_at);
      appendMilestone('开始传输到目标', receipt.destination?.started_at);
      if (receipt.source?.state === 'complete') appendMilestone('来源文件读取并校验完成', receipt.source.finished_at);
      if (receipt.destination?.state === 'complete') appendMilestone('目标文件传输并校验完成', receipt.destination.finished_at);
      milestones.sort((a, b) => (a.at || 0) - (b.at || 0));
      renderComponent(h(Fragment, null, milestones.map((step, index) =>
        h('li', {key:index}, h('strong', null, step.label),
          step.at ? h('time', {'data-i18n-ignore':''}, timestamp(step.at)) : null))), byId('ft-review-timeline'));
      byId('ft-review-stages').hidden = !milestones.length;
      var download = byId('ft-review-download');
      download.hidden = task.kind !== 'file-download' || task.state !== 'completed' || !result.artifact_id;
      if (!download.hidden && result.artifact_id) {
        download.download = result.name || '';
        download.href = '/api/artifact-download?id=' + encodeURIComponent(result.artifact_id) + '&' + query()
          + (context.serial ? '&serial=' + encodeURIComponent(context.serial) : '');
      } else download.removeAttribute('href');
      statusBox.dataset.state = task.state;
      message(task.error || (active && task.cancel_requested ? '已请求取消' : ''), !!task.error);
      record.hidden = false;
    }
    function show(task: TransferTask, button?: HTMLButtonElement) {
      var seq = ++recordVersion;
      var ctx = {key: context.key, serial: task.kind === 'file-copy' ? '' : context.serial};
      function current() { return seq === recordVersion && reviewDialog.open; }
      function update(latest: TransferTask) {
        render(latest);
        if (button) {
          visibleTasks.set(button, latest);
          button.textContent = title(latest);
        }
      }
      for (var item of Array.from(list.children)) item.children[0].setAttribute('aria-pressed', String(item.children[0] === button));
      if (taskUI.isActive(task)) taskClient.watch(task, ctx, update, current).catch(function (error) {
        if (current() && !hasTask(error)) message(errorMessage(error));
      });
      else update(task);
    }
    function load() {
      var seq = ++historyVersion;
      var ctx = context, start = page * pageSize;
      var filter = ctx.serial ? '&target_serial=' + encodeURIComponent(ctx.serial)
        : ctx.connectionId ? '&connection_id=' + encodeURIComponent(ctx.connectionId) : '';
      byId('ft-review-refresh').disabled = true;
      byId('ft-review-prev').disabled = byId('ft-review-next').disabled = true;
      visibleTasks.clear(); list.textContent = ''; record.hidden = true; ++recordVersion;
      delete statusBox.dataset.state;
      message('正在读取传输记录…');
      function current() { return seq === historyVersion && reviewDialog.open; }
      taskClient.request<{tasks?: TransferTask[]}>('/api/tasks?category=file-transfer&' + query()
        + '&limit=' + (pageSize + 1) + '&offset=' + start + filter).then(function (data) {
        if (!current()) return;
        var transfers = (data.tasks || []).filter(taskUI.fileTransferName);
        byId('ft-review-pager').hidden = page === 0 && transfers.length <= pageSize;
        byId('ft-review-prev').disabled = page === 0;
        byId('ft-review-next').disabled = transfers.length <= pageSize;
        byId('ft-review-page').textContent = '第 ' + (page + 1) + ' 页';
        var first: HTMLButtonElement | undefined;
        transfers.slice(0, pageSize).forEach(function (task) {
          var row = node('div', list), button = node('button', row, title(task));
          button.type = 'button';
          visibleTasks.set(button, task);
          node('small', row, timestamp(task.created), true);
          button.addEventListener('click', function () {
            const latest = visibleTasks.get(button);
            if (current() && latest) show(latest, button);
          });
          if (!first) first = button;
        });
        if (first) show(transfers[0], first);
        else message('没有传输记录。');
      }).catch(function (error) {
        if (!current()) return;
        byId('ft-review-pager').hidden = page === 0;
        byId('ft-review-prev').disabled = page === 0;
        message('读取任务失败：' + errorMessage(error));
      }).finally(function () { if (current()) byId('ft-review-refresh').disabled = false; });
    }
    byId('ft-review-close').addEventListener('click', function () { reviewDialog.close(); });
    reviewDialog.addEventListener('close', function () { if (!reviewDialog.open) { ++historyVersion; ++recordVersion; } });
    byId('ft-review-refresh').addEventListener('click', load);
    byId('ft-review-prev').addEventListener('click', function () { if (page > 0) { --page; load(); } });
    byId('ft-review-next').addEventListener('click', function () { ++page; load(); });
    return function (ctx: TransferContext | null, task?: TransferTask) {
      if (!ctx?.key || (task && !taskUI.fileTransferName(task))) return;
      ++historyVersion; ++recordVersion;
      page = 0;
      context = {key: ctx.key, serial: ctx.serial, connectionId: ctx.connectionId || ctx.connection_id};
      visibleTasks.clear(); list.textContent = ''; record.hidden = true; byId('ft-review-pager').hidden = true;
      history.hidden = !!task;
      reviewDialog.dataset.view = task ? 'task' : 'history';
      byId('ft-review-board').textContent = [context.key, context.serial && 'SN ' + context.serial].filter(Boolean).join(' · ');
      if (!reviewDialog.open) reviewDialog.showModal();
      if (task) show(task);
      else load();
    };
  }

  var openReview = createReview();

  async function upload(selected: Board, file: File, target: string, overwrite: boolean, channel: string) {
    var artifact: Artifact | null = null, submitted = false;
    try {
      status('正在暂存文件，请保持页面打开直到任务提交。');
      artifact = (await taskClient.request<{artifact: Artifact}>('/api/artifact-create', Object.assign(scope(selected),
        { name: file.name, size: file.size }))).artifact;
      beginProgress();
      for (var offset = 0; offset < file.size;) {
        checkCancelled();
        var chunk = new Uint8Array(await file.slice(offset, offset + 1024 * 1024).arrayBuffer());
        checkCancelled();
        if (!chunk.length) throw new Error('本地文件读取失败');
        var staged = (await taskClient.request<{artifact: Artifact}>('/api/artifact-append', Object.assign(scope(selected),
          { id: artifact.id, offset: offset, data_b64: bytes(chunk) }))).artifact;
        offset += chunk.length;
        if (staged.received !== offset) throw new Error('暂存偏移不匹配');
        progress(offset, file.size, '上传到上位机，尚未写入开发板');
      }
      checkCancelled();
      var sealed = (await taskClient.request<{artifact: Artifact}>('/api/artifact-seal', Object.assign(scope(selected),
        { id: artifact.id }))).artifact;
      if (sealed.size !== file.size || !sealed.sha256 || !/^[a-f0-9]{64}$/.test(sealed.sha256))
        throw new Error('暂存文件校验失败');
      checkCancelled();
      submitted = true;
      var done = await runTask({...scope(selected), kind: 'file-upload', channel,
        connection_id: selected.connection_id, path: target, overwrite, artifact_id: artifact.id},
        { key: selected.key, serial: selected.serial || '' });
      byId('ft-progress').value = 100;
      status('上传完成 · 平均 ' + rateText(completedRate(done))
        + routeSuffix(done) + ' · ' + done.path + ' · SHA-256 ' + done.sha256);
    } finally {
      if (artifact && !submitted) await taskClient.request('/api/artifact-delete',
        Object.assign(scope(selected), { id: artifact.id })).catch(function () {});
    }
  }

  async function download(selected: Board, source: string, channel: string) {
    var done = await runTask({...scope(selected), kind: 'file-download', channel,
      connection_id: selected.connection_id, path: source},
      { key: selected.key, serial: selected.serial || '' });
    if (!done.artifact_id) throw new Error('任务回执未提供下载文件，请查看传输记录。');
    byId('ft-progress').value = 100;
    status('下载已校验 · ' + global.DeckLabUI.formatBytes(done.size ?? 0) + ' · 平均 '
      + rateText(completedRate(done)) + routeSuffix(done) + ' · SHA-256 ' + done.sha256 + ' · ');
    var link = document.createElement('a'); link.className = 'log-download';
    link.textContent = '保存到本地'; link.download = done.name || basename(source);
    link.href = '/api/artifact-download?id=' + encodeURIComponent(done.artifact_id)
      + '&key=' + encodeURIComponent(selected.key)
      + (selected.serial ? '&serial=' + encodeURIComponent(selected.serial) : '');
    byId('ft-status').appendChild(link);
  }

  function cancelTask() {
    const entry = activeTask;
    if (!entry || entry.cancelPending) return;
    entry.cancelPending = true;
    taskClient.request('/api/task-cancel', { id: entry.id, key: entry.key, actor: 'web' })
      .then(function () {
        if (activeTask === entry) status('已请求取消；请在后台任务中确认最终结果。');
      })
      .catch(function (error) {
        if (activeTask === entry) status('取消请求失败：' + errorMessage(error) + '；可在后台任务中重试。');
      })
      .finally(function () { entry.cancelPending = false; });
  }
  async function runTask(payload: TaskPayload, ctx: BoardContext) {
    taskStarting = true; activeTask = null; beginProgress();
    status('正在提交后台传输；提交后关闭面板或刷新页面不会取消。');
    try {
      return await taskClient.start(payload, function (task) {
        var first = !activeTask;
        if (first) activeTask = { id: task.id, key: payload.key };
        taskStarting = false;
        if (first && cancelled) cancelTask();
        var p = task.progress || {};
        var route = routeSuffix(p) || routeSuffix(payload);
        if (p.phase === 'checking' || task.state === 'queued') {
          byId('ft-progress').removeAttribute('value');
          status('正在准备板端传输 · 任务 ' + task.id + route);
        } else if (p.phase === 'verifying') {
          byId('ft-progress').value = 100;
          status('正在校验文件 · 任务 ' + task.id + route);
        } else if (p.total !== undefined) {
          progress(p.done || 0, p.total, '任务 ' + task.id + route);
        } else status('后台传输 ' + task.id + route + ' · 可关闭面板，在任务列表中查看。');
      }, ctx);
    } catch (error) {
      const code = statusCode(error);
      if (!activeTask && (!code || code >= 500))
        throw new Error(errorMessage(error) + '；提交结果未确认，请在任务列表中核实后再重试。');
      throw error;
    } finally {
      taskStarting = false; activeTask = null;
    }
  }
  async function copy(selected: Board, source: string, destination: Board, target: string, overwrite: boolean,
      sourceChannel: string, destinationChannel: string) {
    var done = await runTask({...scope(selected), kind: 'file-copy',
      source_channel: sourceChannel, destination_channel: destinationChannel,
      connection_id: selected.connection_id, path: source, to_key: destination.key,
      to_serial: destination.serial || '', to_connection_id: destination.connection_id,
      to_path: target, overwrite}, { key: selected.key });
    byId('ft-progress').value = 100;
    var rates = done.rate_diagnostics || {};
    status('板间复制完成 · 平均 ' + rateText((rates.effective_kib_s || 0) * 1024)
      + ' · 源读取 ' + rateText((rates.source_kib_s || 0) * 1024)
      + ' · 目标写入 ' + rateText((rates.destination_kib_s || 0) * 1024)
      + routeSuffix(done) + ' · ' + destination.key + ':' + target + ' · SHA-256 ' + done.sha256);
  }

  function updateMode() {
    var mode = byId('ft-mode').value;
    byId('ft-mode').disabled = busy;
    byId('ft-channel-label').textContent = mode === 'copy' ? '源通路' : '传输通路';
    byId('ft-channel').disabled = busy;
    byId('ft-local-field').hidden = mode !== 'upload';
    byId('ft-source-field').hidden = mode === 'upload';
    byId('ft-target-field').hidden = mode === 'download';
    byId('ft-target-device-field').hidden = mode !== 'copy';
    byId('ft-target-device').disabled = busy || mode !== 'copy';
    byId('ft-destination-channel-field').hidden = mode !== 'copy';
    byId('ft-destination-channel').disabled = busy || mode !== 'copy';
    byId('ft-overwrite-field').hidden = mode === 'download';
    byId('ft-start').disabled = busy || (mode === 'copy' && !byId('ft-target-device').value);
  }

  function open(selected: Board, available: Board[]) {
    if (busy) { dialog.show(); return; }
    dialog.removeAttribute('style');
    board = selected; devices = available;
    byId('ft-board').textContent = selected.serial ? selected.key + ' · SN ' + selected.serial : selected.key;
    byId('ft-mode').value = 'upload';
    byId('ft-channel').value = 'serial';
    byId('ft-destination-channel').value = 'serial';
    byId('ft-file').value = '';
    byId('ft-source').value = '';
    byId('ft-target').value = '';
    byId('ft-overwrite').checked = false;
    byId('ft-progress').value = 0;
    status('选择文件或填写绝对路径后开始。');
    var select = byId('ft-target-device'); select.textContent = '';
    available.filter(function (device) {
      return device.alive && device.key !== selected.key && device.connection_id;
    }).forEach(function (device) {
      var option = document.createElement('option');
      option.value = device.key; option.textContent = device.serial ? device.key + ' · SN ' + device.serial : device.key;
      select.appendChild(option);
    });
    updateMode();
    // The transfer runs in the background while the workbench stays usable.
    dialog.show();
  }

  var handle = dialog.querySelector<HTMLElement>('.ft-head')!;
  handle.addEventListener('pointerdown', function (event) {
    if (event.button !== 0 || (event.target as Element | null)?.closest('button')) return;
    var rect = dialog.getBoundingClientRect();
    drag = { id: event.pointerId, x: event.clientX, y: event.clientY,
      left: rect.left, top: rect.top };
    dialog.style.position = 'fixed';
    dialog.style.inset = 'auto';
    dialog.style.margin = '0';
    dialog.style.left = rect.left + 'px';
    dialog.style.top = rect.top + 'px';
    handle.setPointerCapture(event.pointerId);
    event.preventDefault();
  });
  handle.addEventListener('pointermove', function (event) {
    if (!drag || drag.id !== event.pointerId) return;
    var rect = dialog.getBoundingClientRect();
    var left = Math.max(0, Math.min(window.innerWidth - rect.width, drag.left + event.clientX - drag.x));
    var top = Math.max(0, Math.min(window.innerHeight - rect.height, drag.top + event.clientY - drag.y));
    dialog.style.left = left + 'px'; dialog.style.top = top + 'px';
  });
  function endDrag(event: PointerEvent) {
    if (drag && drag.id === event.pointerId) drag = null;
  }
  handle.addEventListener('pointerup', endDrag);
  handle.addEventListener('pointercancel', endDrag);
  window.addEventListener('resize', function () {
    if (!dialog.open || !dialog.style.left) return;
    var rect = dialog.getBoundingClientRect();
    dialog.style.left = Math.max(0, Math.min(rect.left, window.innerWidth - rect.width)) + 'px';
    dialog.style.top = Math.max(0, Math.min(rect.top, window.innerHeight - rect.height)) + 'px';
  });

  byId('ft-mode').addEventListener('change', updateMode);
  byId('ft-target-device').addEventListener('change', updateMode);
  byId('ft-file').addEventListener('change', function () {
    var file = byId('ft-file').files?.[0];
    if (file && !byId('ft-target').value) byId('ft-target').value = '/tmp/' + file.name;
  });
  byId('ft-close').addEventListener('click', function () {
    dialog.close();
  });
  byId('ft-history').addEventListener('click', function () { openReview(board); });
  byId('ft-cancel').addEventListener('click', function () {
    cancelled = true;
    if (activeTask || taskStarting) { status('正在请求取消后台传输…'); cancelTask(); }
    else status('正在取消，等待当前分块结束…');
  });
  byId('ft-start').addEventListener('click', async function () {
    if (busy || !board) return;
    const selected = board;
    var mode = byId('ft-mode').value;
    var source = byId('ft-source').value.trim(), target = byId('ft-target').value.trim();
    var file = byId('ft-file').files?.[0];
    var overwrite = byId('ft-overwrite').checked;
    var channel = byId('ft-channel').value;
    var destinationChannel = byId('ft-destination-channel').value;
    var destination = devices.filter(function (device) { return device.key === byId('ft-target-device').value; })[0];
    if ((mode === 'upload' && !file) || (mode !== 'upload' && !source.startsWith('/'))
        || (mode !== 'download' && !target.startsWith('/')) || (mode === 'copy' && !destination)) {
      status('请选择本地文件、在线目标板，并填写板端绝对路径。'); return;
    }
    busy = true; cancelled = false;
    byId('ft-cancel').disabled = false; updateMode();
    byId('ft-progress').value = 0;
    status('正在准备传输…');
    try {
      if (channel !== 'serial' || (mode === 'copy' && destinationChannel !== 'serial'))
        await checkChannels(mode === 'copy' ? [channel, destinationChannel] : [channel]);
      if (mode === 'upload' && file) await upload(selected, file, target, overwrite, channel);
      else if (mode === 'download') await download(selected, source, channel);
      else if (mode === 'copy' && destination) await copy(selected, source, destination, target, overwrite, channel, destinationChannel);
    } catch (error) {
      status('传输未完成：' + errorMessage(error));
    } finally {
      busy = false; cancelled = false;
      byId('ft-cancel').disabled = true; updateMode();
    }
  });

  Object.assign(global, {DeckLabFileTransfer: {open, review: openReview}});
})(window);
