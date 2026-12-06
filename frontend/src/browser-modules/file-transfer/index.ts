import {TransferDialog, type DownloadLink, type TransferDraft, type TransferMode} from './form';
import {createClient} from '../tasks/client';
import {fileTransferRoute} from '../tasks/presentation';
import type {TaskContext, TaskResult, TransferRoute} from '../tasks/model';
import {duration, errorMessage, number, type Board, type DeviceScope, type TaskPayload, type TransferTask} from './model';
import {createReview} from './review';


interface Artifact {id: string; size?: number; sha256?: string; received?: number}
interface ProgressMeter {start: number; samples: {time: number; offset: number}[]; shown: number}
interface DragState {id: number; x: number; y: number; left: number; top: number}
interface ActiveTask {id: string; key: string; cancelPending?: boolean}
type PointerInput = import('preact').TargetedPointerEvent<HTMLElement>;

interface Options {
  fetch: typeof fetch;
  formatBytes(bytes: number): string;
  dialog: HTMLDialogElement;
  reviewDialog: HTMLDialogElement;
}

export function createFileTransfer(browser: Window, options: Options) {
  const {h, render: renderComponent} = browser.preact;
  const {dialog, formatBytes, reviewDialog} = options;
  let board: Board | null = null, devices: Board[] = [], busy = false, cancelled = false;
  let meter: ProgressMeter | null = null, drag: DragState | null = null;
  let activeTask: ActiveTask | null = null, taskStarting = false;
  const taskClient = createClient(options.fetch);

  function newDraft(destinationKey = ''): TransferDraft {
    return {mode:'upload', channel:'serial', destinationKey, destinationChannel:'serial', source:'', target:'', overwrite:false};
  }
  let formVersion = 0, draft = newDraft();
  let percent: number | undefined = 0, feedback = '', downloadLink: DownloadLink | undefined;
  function status(text: string, link?: DownloadLink) {
    feedback = text; downloadLink = link;
    paintTransfer();
  }
  function routeSuffix(record: TransferRoute) {
    var route = fileTransferRoute(record);
    return route ? ' · ' + route : '';
  }
  async function checkChannels(mode: TransferMode, channels: string[]) {
    const {file_transfer: contract} = await taskClient.request<{file_transfer?: {
      channels?: string[]; automatic_fallback?: boolean; channel_parameter?: string; copy_channel_parameters?: string[];
    }}>('/api/capabilities');
    const exactParameters = mode === 'copy'
      ? Array.isArray(contract?.copy_channel_parameters) && contract.copy_channel_parameters.length === 2
        && contract.copy_channel_parameters[0] === 'source_channel' && contract.copy_channel_parameters[1] === 'destination_channel'
      : contract?.channel_parameter === 'channel';
    const supported = contract?.channels;
    if (contract?.automatic_fallback !== false || !exactParameters || !Array.isArray(supported)
        || !channels.every(channel => supported.includes(channel)))
      throw new Error('当前采集器不支持所选传输通路。');
    checkCancelled();
  }
  function rateText(value: number) { return formatBytes(Math.round(value)) + '/s'; }
  function basename(path: string) { return path.split('/').filter(Boolean).pop() || 'board-file'; }
  function bytes(raw: Uint8Array) {
    var binary = '';
    for (var i = 0; i < raw.length; i++) binary += String.fromCharCode(raw[i]);
    return btoa(binary);
  }
  function beginProgress() {
    var now = performance.now();
    meter = {start: now, samples: [{time: now, offset: 0}], shown: 0};
    return meter;
  }
  function averageRate(size: number) {
    return meter ? size / Math.max(0.001, (performance.now() - meter.start) / 1000) : 0;
  }
  function completedRate(result: TaskResult) {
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
    status(formatBytes(offset) + ' / ' + formatBytes(size)
      + ' · ' + (rate > 0 ? rateText(rate) : '速率计算中')
      + ' · 预计剩余 ' + duration(remaining) + (detail ? ' · ' + detail : ''));
    progressMeter.shown = now;
  }
  function checkCancelled() { if (cancelled) throw new Error('已取消传输'); }
  function scope(selected: Board): DeviceScope { return {key: selected.key, serial: selected.serial || '', actor: 'web'}; }

  function statusCode(error: unknown) {
    return error instanceof Error ? (error as Error & {status?: number}).status : undefined;
  }
  const openReview = createReview(taskClient, reviewDialog, formatBytes);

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
    status('下载已校验 · ' + formatBytes(done.size ?? 0) + ' · 平均 '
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
  async function runTask(payload: TaskPayload, ctx: TaskContext) {
    const requestId = Array.from(browser.crypto.getRandomValues(new Uint8Array(16)),
      value => value.toString(16).padStart(2, '0')).join('');
    const targets = [{connectionId:payload.connection_id, serial:payload.serial}];
    if (payload.kind === 'file-copy') targets.push({connectionId:payload.to_connection_id, serial:payload.to_serial});
    const query = new URLSearchParams();
    // The connection filter selects single-board tasks. Check both captured endpoints for a copy.
    if (targets.length === 1 && payload.connection_id) query.set('connection_id', payload.connection_id);
    const matches = ({targets: actual}: TransferTask) => Array.isArray(actual) && actual.length === targets.length
      && targets.every(target => target.connectionId && actual.some(endpoint =>
        endpoint.connection_id === target.connectionId && (endpoint.serial || '') === target.serial));
    taskStarting = true; activeTask = null; beginProgress();
    status('正在提交后台传输；提交后关闭面板或刷新页面不会取消。');
    try {
      return await taskClient.start<TransferTask>({...payload, request_id:requestId}, function (task) {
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
      }, ctx, {query, matches}) || {};
    } catch (error) {
      const code = statusCode(error);
      if (!activeTask && (!code || code >= 500))
        throw new Error(errorMessage(error) + '。提交结果未确认，请在任务列表中核实后再重试。请求编号 ' + requestId);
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

  function updateDraft(change: Partial<TransferDraft>) {
    draft = {...draft, ...change};
    paintTransfer();
  }
  function paintTransfer() {
    renderComponent(h(TransferDialog, {
      draft, busy, devices, updateDraft, formVersion, board, percent, feedback, downloadLink,
      beginDrag, moveDrag, endDrag, openHistory:() => openReview(board),
      close:() => dialog.close(), cancel, startTransfer,
    }), dialog);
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
    var left = Math.max(0, Math.min(browser.innerWidth - rect.width, drag.left + event.clientX - drag.x));
    var top = Math.max(0, Math.min(browser.innerHeight - rect.height, drag.top + event.clientY - drag.y));
    dialog.style.left = left + 'px'; dialog.style.top = top + 'px';
  }
  function endDrag(event: PointerEvent) {
    if (drag && drag.id === event.pointerId) drag = null;
  }
  browser.addEventListener('resize', function () {
    if (!dialog.open || !dialog.style.left) return;
    var rect = dialog.getBoundingClientRect();
    dialog.style.left = Math.max(0, Math.min(rect.left, browser.innerWidth - rect.width)) + 'px';
    dialog.style.top = Math.max(0, Math.min(rect.top, browser.innerHeight - rect.height)) + 'px';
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
        await checkChannels(selectedMode, selectedMode === 'copy' ? [channel, destinationChannel] : [channel]);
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

  return {open, review: openReview};
}
