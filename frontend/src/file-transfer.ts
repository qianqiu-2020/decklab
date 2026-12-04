const deckLabFileTransfer = (function (browser: Window) {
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
    targets?: {serial?: string; connection_id?: string; resolved_serial?: string}[];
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
  interface DownloadLink {name: string; href: string}
  type TransferMode = 'upload' | 'download' | 'copy';
  interface TransferDraft {
    mode: TransferMode;
    channel: string;
    destinationKey: string;
    destinationChannel: string;
    source: string;
    target: string;
    overwrite: boolean;
    file?: File;
  }
  type PointerInput = import('preact').TargetedPointerEvent<HTMLElement>;
  type Selection = import('preact').TargetedEvent<HTMLSelectElement>;

  const global = browser as Window & TransferGlobals;
  const {h, render: renderComponent, Fragment} = global.preact;
  var fetch = global.DeckLabUI.fetch;
  var dialog = document.getElementById('file-transfer-dialog') as HTMLDialogElement;
  var board: Board | null = null, devices: Board[] = [], busy = false, cancelled = false;
  var meter: ProgressMeter | null = null, drag: DragState | null = null;
  var activeTask: ActiveTask | null = null, taskStarting = false;
  var taskClient = global.DeckLabTasks.createClient(fetch);
  var taskUI = global.DeckLabTasks;

  function newDraft(destinationKey = ''): TransferDraft {
    return {mode:'upload', channel:'serial', destinationKey, destinationChannel:'serial', source:'', target:'', overwrite:false};
  }
  let formVersion = 0, draft = newDraft();
  let percent: number | undefined = 0, feedback = '', downloadLink: DownloadLink | undefined;
  function status(text: string, link?: DownloadLink) {
    feedback = text; downloadLink = link;
    paintTransfer();
  }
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
    percent = size ? Math.round(offset / size * 100) : 100;
    var progressMeter = meter || beginProgress();
    var now = performance.now();
    progressMeter.samples.push({time: now, offset});
    while (progressMeter.samples.length > 2 && progressMeter.samples[1].time < now - 5000) progressMeter.samples.shift();
    if (now - progressMeter.shown < 500 && offset < size) { paintTransfer(); return; }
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
    const reviewDialog = document.getElementById('ft-review-dialog') as HTMLDialogElement;
    const pageSize = 8, sizeText = global.DeckLabUI.formatBytes;
    let context: BoardContext = {key:''};
    let page = 0, historyVersion = 0, recordVersion = 0;
    let history = false, loading = false, hasNext = false;
    let rows: TransferTask[] = [], selected: TransferTask | null = null;
    let notice = '', literalNotice = false;
    // Older signed Web slots still contain the static dialog children.
    reviewDialog.textContent = '';
    const phases = {checking:'核对设备和传输通路', staging:'暂存文件', uploading:'写入开发板',
      downloading:'从开发板读取', copying:'在板卡之间传输', verifying:'校验文件',
      publishing:'保存文件', completed:'传输完成'};
    const endpointStates = {waiting:'等待执行', running:'执行中', complete:'已完成',
      interrupted:'已中断', stopped:'已停止', failed:'失败', cancelled:'已取消'};
    const failedOperations = {preparing:'传输准备', reading:'读取阶段', writing:'写入阶段', verifying:'文件校验'};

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

    function endpoints(task: TransferTask, receipt: TransferReceipt, result: TransferResult) {
      const copy = task.kind === 'file-copy', upload = task.kind === 'file-upload';
      const matches = (task.targets || []).filter(function (target) {
        return context.serial && [target.serial, target.resolved_serial].includes(context.serial)
          || context.connectionId && target.connection_id === context.connectionId;
      });
      const original = matches[0] || (task.targets || [])[0];
      const board = original && {device: context.key, serial: original.resolved_serial || original.serial, path: result.path};
      const source = receipt.source || (copy ? {device: result.source_device} : upload ? null : board);
      const destination = receipt.destination || (copy ? {device: result.destination_device, path: result.path} : upload ? board : {name: result.name});
      const active = taskUI.isActive(task);
      return h('div', {id:'ft-review-endpoints', className:'ft-review-endpoints'},
        h(EndpointCard, {label:'来源端', value:source, station:upload, counterLabel:'已读取', active}),
        h(EndpointCard, {label:'目标端', value:destination, station:task.kind === 'file-download', counterLabel:'已接收', active}));
    }

    function receiptFields(task: TransferTask, receipt: TransferReceipt) {
      const progress = task.progress || {}, result = task.result || {};
      const size = result.size ?? receipt.total_bytes ?? progress.total;
      const hash = result.sha256 || receipt.sha256;
      const failure = labelFor(failedOperations, receipt.failed_operation);
      const rates = result.rate_diagnostics || receipt.rate_diagnostics || {};
      const samples = [['平均速率', rates.effective_kib_s], ['源读取速率', rates.source_kib_s],
        ['目标写入速率', rates.destination_kib_s]] as const;
      function field(label: string, value?: string, literal = false) {
        return value ? h('div', {key:label}, h('dt', null, label),
          h('dd', {'data-i18n-ignore':literal ? '' : undefined}, value)) : null;
      }
      return h('dl', {className:'ft-review-details', id:'ft-review-details'},
        field('传输通路', route(task, receipt)),
        task.kind === 'file-copy' && field('数据路径', '经控制机中转'),
        task.kind === 'file-copy' && !receipt.source && field('关联板卡', (task.targets || [])
          .map(target => target.resolved_serial || target.serial).filter(Boolean).join(' · '), true),
        field('任务 ID', task.id, true), field('发起者', task.actor, true), field('提交时间', timestamp(task.created), true),
        !taskUI.isActive(task) && field('结束时间', timestamp(task.updated), true),
        receipt.failed_side && failure && field(task.state === 'cancelled' ? '取消位置' : '出错位置',
          (receipt.failed_side === 'source' ? '来源端' : '目标端') + ' · ' + failure),
        number(size) && (size > 0 || task.state === 'completed') && field('文件大小', sizeText(size)),
        hash && /^[a-f\d]{64}$/i.test(hash) && field('SHA-256', hash, true),
        samples.map(([label, value]) => number(value) && value > 0 && field(label, rateText(value * 1024))),
        number(rates.total_s) && field('传输耗时', duration(rates.total_s)));
    }
    function timeline(receipt: TransferReceipt) {
      const milestones: {label: string; at?: number}[] = [];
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
      return h('section', {id:'ft-review-stages', 'aria-labelledby':'ft-review-stages-title', hidden:!milestones.length},
        h('h3', {id:'ft-review-stages-title'}, '传输过程'),
        h('ol', {id:'ft-review-timeline', className:'ft-review-timeline'}, milestones.map((step, index) =>
          h('li', {key:index}, h('strong', null, step.label),
            step.at ? h('time', {'data-i18n-ignore':''}, timestamp(step.at)) : null))));
    }
    function Receipt({task}: {task: TransferTask}) {
      const progress = task.progress || {}, result = task.result || {};
      const receipt = progress.transfer || result.transfer || {};
      const total = progress.total, done = progress.done;
      const measured = number(total) && total > 0 && number(done);
      const artifact = task.kind === 'file-download' && task.state === 'completed' && result.artifact_id;
      const downloadUrl = artifact ? '/api/artifact-download?id=' + encodeURIComponent(artifact) + '&' + query()
        + (context.serial ? '&serial=' + encodeURIComponent(context.serial) : '') : undefined;
      return h(Fragment, null,
        h('div', {className:'ft-review-record-head'},
          h('strong', {id:'ft-review-operation'}, taskUI.fileTransferName(task)),
          h('span', {className:'ft-review-chip', id:'ft-review-state', 'data-state':task.state}, taskUI.stateLabel(task.state))),
        endpoints(task, receipt, result),
        h('div', {className:'ft-review-progress', id:'ft-review-progress', hidden:!taskUI.isActive(task)},
          h('span', {id:'ft-review-phase'}, labelFor(phases, progress.phase) || '等待执行'),
          h('span', {id:'ft-review-progress-amount', 'data-i18n-ignore':''}, measured ? sizeText(done) + ' / ' + sizeText(total) : ''),
          h('progress', {id:'ft-review-meter', 'aria-label':'传输进度', max:measured ? total : undefined,
            value:measured ? Math.min(done, total) : undefined})),
        receiptFields(task, receipt), timeline(receipt),
        h('a', {id:'ft-review-download', className:'log-download', hidden:!downloadUrl, href:downloadUrl,
          download:downloadUrl ? result.name || '' : undefined}, '保存到本地'));
    }
    function History() {
      const version = historyVersion;
      return h('section', {id:'ft-review-history', 'aria-labelledby':'ft-review-board', hidden:!history},
        h('div', {className:'ft-review-history-head'},
          h('strong', {id:'ft-review-board', 'data-i18n-ignore':''},
            [context.key, context.serial && 'SN ' + context.serial].filter(Boolean).join(' · ')),
          h('button', {id:'ft-review-refresh', type:'button', disabled:loading, onClick:() => load(page)}, '刷新')),
        h('div', {id:'ft-review-list'}, rows.map(task => h('div', {key:task.id},
          h('button', {type:'button', 'aria-pressed':selected?.id === task.id, onClick:() => {
            if (historyVersion === version && reviewDialog.open) show(task);
          }}, title(task)), h('small', {'data-i18n-ignore':''}, timestamp(task.created))))),
        h('div', {className:'ft-review-pager', id:'ft-review-pager', hidden:!page && !hasNext},
          h('button', {id:'ft-review-prev', type:'button', disabled:loading || page === 0, onClick:() => load(page - 1)}, '上一页'),
          h('span', {id:'ft-review-page'}, '第 ' + (page + 1) + ' 页'),
          h('button', {id:'ft-review-next', type:'button', disabled:loading || !hasNext, onClick:() => load(page + 1)}, '下一页')));
    }
    function paint() {
      renderComponent(h(Fragment, null,
        h('header', {className:'agent-share-head'}, h('strong', {id:'ft-review-title'}, '传输记录'),
          h('button', {type:'button', id:'ft-review-close', onClick:() => reviewDialog.close()}, '关闭')),
        h('div', {className:'ft-review-body'}, h(History, null),
          h('section', {id:'ft-review-record', 'aria-labelledby':'ft-review-operation', hidden:!selected},
            selected && h(Receipt, {task:selected})),
          h('p', {className:'log-note', id:'ft-review-status', role:'status', hidden:!notice,
            'data-state':selected?.state, 'data-i18n-ignore':literalNotice ? '' : undefined}, notice))), reviewDialog);
    }
    function show(task: TransferTask) {
      const version = ++recordVersion;
      const ctx = {key:context.key, serial:task.kind === 'file-copy' ? '' : context.serial};
      const current = () => version === recordVersion && reviewDialog.open;
      function update(latest: TransferTask) {
        if (!current()) return;
        selected = latest;
        rows = rows.map(row => row.id === latest.id ? latest : row);
        literalNotice = !!latest.error;
        notice = latest.error || (taskUI.isActive(latest) && latest.cancel_requested ? '已请求取消' : '');
        paint();
      }
      if (taskUI.isActive(task)) taskClient.watch(task, ctx, update, current).catch(error => {
        if (current() && !hasTask(error)) { notice = errorMessage(error); literalNotice = false; paint(); }
      });
      else update(task);
    }
    async function load(requestedPage: number) {
      const version = ++historyVersion;
      ++recordVersion;
      const current = () => version === historyVersion && reviewDialog.open;
      const filter = context.serial ? '&target_serial=' + encodeURIComponent(context.serial)
        : context.connectionId ? '&connection_id=' + encodeURIComponent(context.connectionId) : '';
      page = requestedPage; rows = []; selected = null; loading = true;
      notice = '正在读取传输记录…'; literalNotice = false;
      paint();
      try {
        const data = await taskClient.request<{tasks?: TransferTask[]}>('/api/tasks?category=file-transfer&' + query()
          + '&limit=' + (pageSize + 1) + '&offset=' + (page * pageSize) + filter);
        if (!current()) return;
        const transfers = (data.tasks || []).filter(taskUI.fileTransferName);
        hasNext = transfers.length > pageSize;
        rows = transfers.slice(0, pageSize);
        if (rows.length) show(rows[0]);
        else notice = '没有传输记录。';
      } catch (error) {
        if (!current()) return;
        hasNext = false;
        notice = '读取任务失败：' + errorMessage(error);
      } finally {
        if (current()) { loading = false; paint(); }
      }
    }
    reviewDialog.addEventListener('close', () => { if (!reviewDialog.open) { ++historyVersion; ++recordVersion; } });
    return function (ctx: TransferContext | null, task?: TransferTask) {
      if (!ctx?.key || (task && !taskUI.fileTransferName(task))) return;
      ++historyVersion; ++recordVersion;
      context = {key:ctx.key, serial:ctx.serial, connectionId:ctx.connectionId || ctx.connection_id};
      history = !task; page = 0; hasNext = false; loading = false;
      rows = []; selected = null; notice = ''; literalNotice = false;
      reviewDialog.dataset.view = history ? 'history' : 'task';
      if (!reviewDialog.open) { paint(); reviewDialog.showModal(); }
      if (task) show(task);
      else load(0);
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
      percent = 100;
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
    percent = 100;
    status('下载已校验 · ' + global.DeckLabUI.formatBytes(done.size ?? 0) + ' · 平均 '
      + rateText(completedRate(done)) + routeSuffix(done) + ' · SHA-256 ' + done.sha256 + ' · ', {
        name:done.name || basename(source),
        href:'/api/artifact-download?id=' + encodeURIComponent(done.artifact_id) + '&key=' + encodeURIComponent(selected.key)
          + (selected.serial ? '&serial=' + encodeURIComponent(selected.serial) : '')
      });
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
          percent = undefined;
          status('正在准备板端传输 · 任务 ' + task.id + route);
        } else if (p.phase === 'verifying') {
          percent = 100;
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
    percent = 100;
    var rates = done.rate_diagnostics || {};
    status('板间复制完成 · 平均 ' + rateText((rates.effective_kib_s || 0) * 1024)
      + ' · 源读取 ' + rateText((rates.source_kib_s || 0) * 1024)
      + ' · 目标写入 ' + rateText((rates.destination_kib_s || 0) * 1024)
      + routeSuffix(done) + ' · ' + destination.key + ':' + target + ' · SHA-256 ' + done.sha256);
  }

  function channelOptions() {
    return [h('option', {value:'serial'}, '串口'), h('option', {value:'adb'}, 'USB ADB'), h('option', {value:'ssh'}, 'SSH')];
  }
  function updateDraft(change: Partial<TransferDraft>) {
    draft = {...draft, ...change};
    paintTransfer();
  }
  function TransferFields() {
    const {mode, channel, destinationKey, destinationChannel, source, target, overwrite} = draft;
    return h(Fragment, null,
      h('label', {class:'ft-field'}, '操作',
        h('select', {id:'ft-mode', value:mode, disabled:busy, onChange:(event: Selection) => {
          const value = event.currentTarget.value;
          if (value === 'upload' || value === 'download' || value === 'copy') updateDraft({mode:value});
        }}, h('option', {value:'upload'}, '本地上传到板子'), h('option', {value:'download'}, '从板子下载到本地'),
        h('option', {value:'copy'}, '复制到另一块板子'))),
      h('label', {class:'ft-field'}, h('span', {id:'ft-channel-label'}, mode === 'copy' ? '源通路' : '传输通路'),
        h('select', {id:'ft-channel', disabled:busy, value:channel,
          onChange:(event: Selection) => updateDraft({channel:event.currentTarget.value})}, channelOptions())),
      h('label', {id:'ft-local-field', class:'ft-field', hidden:mode !== 'upload'}, '本地文件',
        h('input', {id:'ft-file', type:'file', onChange:event => {
          const file = event.currentTarget.files?.[0];
          updateDraft({file, target:!draft.target && file ? '/tmp/' + file.name : draft.target});
        }})),
      h('label', {id:'ft-source-field', class:'ft-field', hidden:mode === 'upload'}, '板端源路径',
        h('input', {id:'ft-source', type:'text', placeholder:'/home/ubuntu/file.bin', spellcheck:false, value:source,
          onInput:event => updateDraft({source:event.currentTarget.value})})),
      h('label', {id:'ft-target-device-field', class:'ft-field', hidden:mode !== 'copy'}, '目标开发板',
        h('select', {id:'ft-target-device', value:destinationKey, disabled:busy || mode !== 'copy',
          onChange:(event: Selection) => updateDraft({destinationKey:event.currentTarget.value})},
        devices.map(item => h('option', {value:item.key, key:item.key}, item.serial ? item.key + ' · SN ' + item.serial : item.key)))),
      h('label', {id:'ft-destination-channel-field', class:'ft-field', hidden:mode !== 'copy'}, '目标通路',
        h('select', {id:'ft-destination-channel', value:destinationChannel, disabled:busy || mode !== 'copy',
          onChange:(event: Selection) => updateDraft({destinationChannel:event.currentTarget.value})}, channelOptions())),
      h('label', {id:'ft-target-field', class:'ft-field', hidden:mode === 'download'}, '板端目标路径',
        h('input', {id:'ft-target', type:'text', placeholder:'/tmp/file.bin', spellcheck:false, value:target,
          onInput:event => updateDraft({target:event.currentTarget.value})})),
      h('label', {id:'ft-overwrite-field', class:'ft-check', hidden:mode === 'download'},
        h('input', {id:'ft-overwrite', type:'checkbox', checked:overwrite,
          onChange:event => updateDraft({overwrite:event.currentTarget.checked})}), '允许覆盖已存在的目标文件'));
  }
  function paintTransfer() {
    renderComponent(h(Fragment, null,
      h('div', {class:'ft-head', title:'拖动标题可移动窗口', onPointerDown:beginDrag, onPointerMove:moveDrag,
        onPointerUp:endDrag, onPointerCancel:endDrag},
        h('div', null, h('strong', {id:'ft-title'}, '文件传输'), h('small', {id:'ft-board'},
          board && (board.serial ? board.key + ' · SN ' + board.serial : board.key))),
        h('div', {class:'ft-head-actions'}, h('button', {id:'ft-history', type:'button', 'aria-haspopup':'dialog',
          onClick:() => openReview(board)}, '传输记录'), h('button', {id:'ft-close', type:'button', onClick:() => dialog.close()}, '关闭'))),
      h('p', {class:'ft-intro'}, '串口和 USB ADB 无需板卡联网。SSH 使用已配置的连接。任务提交后可在「传输记录」中查看进度和结果。'),
      h(TransferFields, {key:formVersion}),
      h('progress', {id:'ft-progress', max:100, value:percent}),
      h('div', {id:'ft-status', role:'status'}, feedback,
        downloadLink && h('a', {class:'log-download', href:downloadLink.href, download:downloadLink.name}, '保存到本地')),
      h('div', {class:'ft-actions'},
        h('button', {id:'ft-cancel', type:'button', disabled:!busy, onClick:cancel}, '取消传输'),
        h('button', {id:'ft-start', type:'button', class:'pri', disabled:busy || (draft.mode === 'copy' && !draft.destinationKey),
          onClick:startTransfer}, '开始传输'))), dialog);
  }
  function open(selected: Board, available: Board[]) {
    if (busy) { dialog.show(); return; }
    dialog.removeAttribute('style');
    if (!formVersion) dialog.textContent = ''; // Also accept existing HTML with the original static controls.
    formVersion++;
    board = {...selected};
    devices = available.filter(item => item.alive && item.key !== selected.key && item.connection_id).map(item => ({...item}));
    draft = newDraft(devices[0]?.key); percent = 0;
    status('选择文件或填写绝对路径后开始。');
    dialog.show();
  }

  function beginDrag(event: PointerInput) {
    if (event.button !== 0 || (event.target as Element | null)?.closest('button')) return;
    var rect = dialog.getBoundingClientRect();
    drag = { id: event.pointerId, x: event.clientX, y: event.clientY,
      left: rect.left, top: rect.top };
    dialog.style.position = 'fixed';
    dialog.style.inset = 'auto';
    dialog.style.margin = '0';
    dialog.style.left = rect.left + 'px';
    dialog.style.top = rect.top + 'px';
    event.currentTarget.setPointerCapture(event.pointerId);
    event.preventDefault();
  }
  function moveDrag(event: PointerInput) {
    if (!drag || drag.id !== event.pointerId) return;
    var rect = dialog.getBoundingClientRect();
    var left = Math.max(0, Math.min(window.innerWidth - rect.width, drag.left + event.clientX - drag.x));
    var top = Math.max(0, Math.min(window.innerHeight - rect.height, drag.top + event.clientY - drag.y));
    dialog.style.left = left + 'px'; dialog.style.top = top + 'px';
  }
  function endDrag(event: PointerEvent) {
    if (drag && drag.id === event.pointerId) drag = null;
  }
  window.addEventListener('resize', function () {
    if (!dialog.open || !dialog.style.left) return;
    var rect = dialog.getBoundingClientRect();
    dialog.style.left = Math.max(0, Math.min(rect.left, window.innerWidth - rect.width)) + 'px';
    dialog.style.top = Math.max(0, Math.min(rect.top, window.innerHeight - rect.height)) + 'px';
  });

  function cancel() {
    if (!busy) return;
    cancelled = true;
    if (activeTask || taskStarting) { status('正在请求取消后台传输…'); cancelTask(); }
    else status('正在取消，等待当前分块结束…');
  }
  async function startTransfer() {
    if (busy || !board) return;
    const selected = board;
    const {mode: selectedMode, source: sourcePath, target: targetPath, file, overwrite, channel, destinationChannel,
      destinationKey} = draft;
    const source = sourcePath.trim(), target = targetPath.trim();
    const destination = devices.find(device => device.key === destinationKey);
    if ((selectedMode === 'upload' && !file) || (selectedMode !== 'upload' && !source.startsWith('/'))
        || (selectedMode !== 'download' && !target.startsWith('/')) || (selectedMode === 'copy' && !destination)) {
      status('请选择本地文件、在线目标板，并填写板端绝对路径。'); return;
    }
    busy = true; cancelled = false;
    percent = 0;
    status('正在准备传输…');
    try {
      if (channel !== 'serial' || (selectedMode === 'copy' && destinationChannel !== 'serial'))
        await checkChannels(selectedMode === 'copy' ? [channel, destinationChannel] : [channel]);
      if (selectedMode === 'upload' && file) await upload(selected, file, target, overwrite, channel);
      else if (selectedMode === 'download') await download(selected, source, channel);
      else if (selectedMode === 'copy' && destination) await copy(selected, source, destination, target, overwrite, channel, destinationChannel);
    } catch (error) {
      status('传输未完成：' + errorMessage(error));
    } finally {
      busy = false; cancelled = false;
      paintTransfer();
    }
  }

  const registered = {open, review: openReview};
  Object.assign(global, {DeckLabFileTransfer:registered});
  return registered;
})(window);
