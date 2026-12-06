import {active, createClient, stateLabel} from '../tasks/client';
import {fileTransferName, fileTransferRoute} from '../tasks/presentation';
import type {TaskContext} from '../tasks/model';
import {duration, errorMessage, hasTask, labelFor, number, type Endpoint,
  type TransferContext, type TransferReceipt, type TransferResult, type TransferTask} from './model';

export function createReview(taskClient: ReturnType<typeof createClient>) {
  const {h, render: renderComponent, Fragment} = window.preact;
  const reviewDialog = document.getElementById('ft-review-dialog') as HTMLDialogElement;
  const pageSize = 8, sizeText = window.DeckLabUI.formatBytes;
  let context: TaskContext = {key:''};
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
  function title(task: TransferTask) { return fileTransferName(task) + ' · ' + stateLabel(task.state); }
  function route(task: TransferTask, receipt: TransferReceipt) {
    var source = receipt.source?.channel, destination = receipt.destination?.channel;
    return fileTransferRoute({source_channel: source || destination,
      destination_channel: source && destination}) || fileTransferRoute(task.result || {})
      || fileTransferRoute(task.progress || {});
  }
  function EndpointCard({label, value, station, counterLabel, active}: {
    label: string; value: Endpoint | null | undefined; station: boolean; counterLabel: string; active: boolean;
  }) {
    const link = fileTransferRoute({channel: value?.channel});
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
    const running = active(task);
    return h('div', {id:'ft-review-endpoints', className:'ft-review-endpoints'},
      h(EndpointCard, {label:'来源端', value:source, station:upload, counterLabel:'已读取', active:running}),
      h(EndpointCard, {label:'目标端', value:destination, station:task.kind === 'file-download', counterLabel:'已接收', active:running}));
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
      !active(task) && field('结束时间', timestamp(task.updated), true),
      receipt.failed_side && failure && field(task.state === 'cancelled' ? '取消位置' : '出错位置',
        (receipt.failed_side === 'source' ? '来源端' : '目标端') + ' · ' + failure),
      number(size) && (size > 0 || task.state === 'completed') && field('文件大小', sizeText(size)),
      hash && /^[a-f\d]{64}$/i.test(hash) && field('SHA-256', hash, true),
      samples.map(([label, value]) => number(value) && value > 0 && field(label, sizeText(Math.round(value * 1024)) + '/s')),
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
        h('strong', {id:'ft-review-operation'}, fileTransferName(task)),
        h('span', {className:'ft-review-chip', id:'ft-review-state', 'data-state':task.state}, stateLabel(task.state))),
      endpoints(task, receipt, result),
      h('div', {className:'ft-review-progress', id:'ft-review-progress', hidden:!active(task)},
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
      notice = latest.error || (active(latest) && latest.cancel_requested ? '已请求取消' : '');
      paint();
    }
    if (active(task)) taskClient.watchResult(task, ctx, update, current).catch(error => {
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
      const transfers = (data.tasks || []).filter(fileTransferName);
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
    if (!ctx?.key || (task && !fileTransferName(task))) return;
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
import type {taskModule} from '../tasks';
