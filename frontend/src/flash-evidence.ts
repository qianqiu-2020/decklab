/* Read-only flash receipts shared by ordinary flash, URL flash and memory boot. */
(function (global: Window) {
  'use strict';

  const {h, render, Fragment} = global.preact;
  type Outcome = string | {status?: string; message?: string};
  interface Extent {offset: number; size: number}
  interface Medium {
    target: string;
    partition_table: string;
    writes?: {partition: string; extents?: Extent[]}[];
  }
  interface Receipt {
    layout_source?: string;
    handoff?: string;
    ram_boot?: {limitations?: string[]};
    ec_result?: Outcome;
    write_result?: Outcome;
    verify_result?: Outcome;
    boot_result?: Outcome;
    media_written?: {system?: Medium; nor?: Medium};
    verification_scope?: string;
    readback_bytes?: number;
    verified_bytes?: number;
  }
  interface FlashTask {
    id: string;
    kind: string;
    state: string;
    error?: string;
    created?: number;
    started?: number;
    board_targets?: string[];
    result?: Receipt;
    flash?: Receipt;
  }
  interface TraceEvent {
    cursor?: number;
    seq?: number;
    event?: string;
    phase?: string;
    command?: string;
    operation?: string;
    status?: string;
    partition?: string;
    message?: string;
    type?: string;
    done?: number;
    total?: number;
  }
  interface EventPage {
    events?: TraceEvent[];
    next_after?: number;
    has_more?: boolean;
    truncated_before?: number;
  }
  interface HistoryEntry {
    record: FlashTask;
    awaitingLayout: boolean;
    problem: string;
    trace: string;
    after: number;
    loaded: boolean;
    reading: boolean;
    more: boolean;
    resuming: boolean;
  }
  interface History {
    entries: HistoryEntry[];
    note: string;
    offset: number;
    next: boolean;
  }
  interface TaskReport {
    label: string;
    fields: [label: string, value: string][];
  }
  interface TraceView {
    counts: Partial<Record<Stage, number>>;
    commandCount: number;
    keyCommands: KeyCommand[];
    raw: string;
    note: string;
  }
  interface EvidenceOptions {
    byId: (id: string) => HTMLElement;
    request: <T>(url: string) => Promise<T>;
    formatBytes: (value: number) => string;
    copyText?: (value: string, silent?: boolean) => boolean;
    hasLayout: (task: FlashTask) => boolean;
    taskError: (task: FlashTask) => string;
    resumeLayout: (task: FlashTask, current: () => boolean, close: () => void) => Promise<void>;
  }
  interface HistoryActions {
    close: () => void;
    page: (offset: number) => void;
    read: (entry: HistoryEntry) => void;
    resume: (entry: HistoryEntry) => void;
  }
  const stages = {loader:'加载临时环境', read:'读取与核对', write:'写入分区', verify:'回读校验', boot:'复位与启动'};
  type Stage = keyof typeof stages;
  interface KeyCommand {command: string; line: number; replies: string[]}
  const outcomes: Record<string, string> = {'not-started':'未开始', 'not-completed':'未完成', pending:'等待执行',
    skipped:'用户跳过，校验未完成', 'not-applicable':'板型不适用，本次跳过',
    running:'进行中', writing:'正在写入', written:'写入完成', completed:'已完成', verified:'校验通过',
    unsupported:'不支持回读校验', 'not-supported':'不支持回读校验',
    'not-requested':'未请求', 'reset-command-acknowledged':'复位已应答', unknown:'结果待确认', failed:'失败',
    'pinned-archive':'镜像逐块校验通过', 'zip-crc':'ZIP 条目校验通过',
    'archive-sha256':'整包 SHA-256 校验通过', 'archive-md5':'整包 MD5 校验通过',
    'partial-or-unknown':'可能部分写入，结果待确认', 'unknown-or-partial':'写入结果未知或可能部分完成'};
  const runningStates: Record<string, string> = {
    queued:'排队中', running:'运行中', completed:'已完成', failed:'失败', cancelled:'已取消', interrupted:'已中断',
  };
  const historyStates: Record<string, string> = {...runningStates, queued:'等待执行', running:'执行中'};
  const historyKinds: Record<string, string> = {'ram-boot':'内存启动', 'flash-inspect':'刷机预检', 'flash-preview':'预览写入范围', flash:'刷机'};
  const commandErrors: Record<string, string> = {'issuing':'发送中', 'send-error':'发送失败',
    'read-error':'未收到完整应答', 'invalid-reply':'应答格式无效'};

  function translate(value: string) { return global.DeckLabI18n?.translate(value) ?? value; }
  function errorText(error: unknown) { return error instanceof Error ? error.message : String(error); }
  function reportedOutcome(value: Outcome) {
    if (typeof value === 'string') return outcomes[value] || value;
    return value.message || outcomes[value.status || ''] || value.status || JSON.stringify(value);
  }
  function finiteTime(seconds: number | undefined) {
    return seconds && Number.isFinite(Number(seconds)) ? new Date(Number(seconds) * 1000).toLocaleString() : '';
  }

  function WriteScope({medium, caption, format}: {medium: Medium; caption: string; format: EvidenceOptions['formatBytes']}) {
    return h(Fragment, null,
      h('dt', null, caption),
      h('dd', null, medium.target + ' · ' + medium.partition_table,
        h('details', null,
          h('summary', null, '查看写入范围'),
          (medium.writes || []).map((write, index) => h('div', {key:index, 'data-i18n-ignore':''},
            write.partition + ' · ' + (write.extents || []).map(extent =>
              '0x' + extent.offset.toString(16) + ' · ' + format(extent.size)).join('、'))))));
  }

  function WriteResult({task, format}: {task: FlashTask; format: EvidenceOptions['formatBytes']}) {
    const result = task.result || {}, details = task.flash || {};
    const ram = result.ram_boot || details.ram_boot;
    const fields: [string, Outcome | undefined][] = [
      ['EC 更新', result.ec_result || details.ec_result], ['写入结果', result.write_result || details.write_result],
      ['校验结果', result.verify_result || details.verify_result], ['启动结果', result.boot_result || details.boot_result],
    ];
    const written = result.media_written || details.media_written || {};
    return h(Fragment, null,
      result.layout_source === 'builtin' ? h(Fragment, null, h('dt', null, '分区表来源'), h('dd', null, 'DeckLab 内置分区表')) : null,
      task.kind === 'ram-boot' && result.handoff === 'acknowledged' ? h(Fragment, null,
        h('dt', null, '内存启动'), h('dd', null, '临时加载器已确认启动命令，请在串口确认系统和根文件系统。')) : null,
      task.kind === 'ram-boot' && Array.isArray(ram?.limitations) && ram.limitations.includes('k1-bianbu-rcpu-disabled') ? h(Fragment, null,
        h('dt', null, '本次内存启动限制'), h('dd', null, '此 Bianbu 镜像在内存启动期间停用 RCPU（远程处理器）及依赖它的功能。')) : null,
      fields.map(([label, value]) => {
        const state = typeof value === 'string' ? value : value?.status;
        if (label === '校验结果' && state === 'not-requested' && task.kind === 'flash' && task.state === 'completed')
          return h(Fragment, {key:label}, h('dt', null, label), h('dd', null, '未执行'));
        if (!value || state === 'not-requested' || state === 'not-started') return null;
        return h(Fragment, {key:label}, h('dt', null, label),
          h('dd', {'data-result':typeof value === 'string' ? value : ''}, reportedOutcome(value)));
      }),
      written.system ? h(WriteScope, {key:'system', medium:written.system, caption:'系统盘', format}) : null,
      written.nor ? h(WriteScope, {key:'nor', medium:written.nor, caption:'NOR 启动固件', format}) : null);
  }

  function TaskRecord({report, trace, copy}: {report: TaskReport; trace: TraceView; copy: () => void}) {
    const summary = Object.entries(stages).filter(([stage]) => trace.counts[stage as Stage]);
    return h(Fragment, null,
      h('summary', null, '本次任务记录'),
      h('p', {id:'fl-task-id', className:'fl-task-label', 'data-i18n-ignore':''}, report.label),
      h('dl', {id:'fl-verification', className:'fl-connections'},
        report.fields.map(([label, value]) => h(Fragment, {key:label},
          h('dt', null, label), h('dd', {'data-i18n-ignore':label === '回读 / 比较' ? '' : undefined}, value)))),
      h('section', {id:'fl-key-commands', className:'fl-key-commands', hidden:!trace.keyCommands.length},
        h('strong', null, '本次执行命令'),
        h('ol', {id:'fl-key-command-list'}, trace.keyCommands.map(entry =>
          h('li', {key:entry.line}, h('code', {'data-i18n-ignore':''}, entry.command),
            h('span', {'data-i18n-ignore':''}, entry.replies.join(' → ') || translate('发送中')))))),
      h('details', {id:'fl-event-raw', className:'fl-event-raw'},
        h('summary', {id:'fl-event-caption'}, translate('完整协议日志') +
          (trace.commandCount ? ' · ' + trace.commandCount + ' ' + translate('条命令') : '')),
        h('ul', {id:'fl-event-summary', className:'fl-event-summary', hidden:!summary.length},
          summary.map(([stage, label]) => h('li', {key:stage}, h('strong', null, translate(label)),
            h('span', {'data-i18n-ignore':''}, translate('命令') + ' ' + trace.counts[stage as Stage])))),
        h('div', {className:'ft-actions'}, h('button', {id:'fl-copy-events', type:'button', disabled:!trace.raw, onClick:copy}, '复制完整协议日志')),
        h('pre', {id:'fl-events', 'data-i18n-ignore':''}, trace.raw)),
      h('p', {id:'fl-event-status', role:'status'}, translate(trace.note)));
  }

  function commandStage(event: TraceEvent): Stage {
    const command = event.command || '', phase = event.phase || '';
    if (/^(?:reboot|ACmd:)/i.test(command) || /^(?:resetting|ramboot-handoff)$/.test(phase)) return 'boot';
    if (/^(?:flash:|erase:|oem ec:flash\b)|^(?:UCmd:)?(?:mtd (?:erase|write)|gpt write|(?:mmc|nvme|scsi|usb) (?:write|erase))\b/i.test(command)) return 'write';
    if (/^verifying/.test(phase)) return 'verify';
    if (event.operation === 'prepare' || phase === 'preparing-loader' || /^continue$/.test(command)) return 'loader';
    if (event.operation === 'ram-boot') return 'boot';
    return /^writ/.test(phase) ? 'write' : 'read';
  }

  function isKeyCommand(event: TraceEvent) {
    return /^(?:flash:|erase:|oem ec:flash\b|continue$|reboot|ACmd:|UCmd:(?:gpt (?:write|verify)|mtd (?:erase|write)|(?:mmc|nvme|scsi|usb) (?:write|erase))\b)/i.test(event.command || '');
  }

  function emptyTrace(): TraceView { return {counts:{}, commandCount:0, keyCommands:[], raw:'', note:''}; }

  function HistoryRow({entry, actions}: {entry: HistoryEntry; actions: HistoryActions}) {
    const record = entry.record;
    const title = [finiteTime(record.created), translate(historyKinds[record.kind] || ''),
      translate(entry.awaitingLayout ? '等待确认分区表' : historyStates[record.state] || record.state),
      (record.board_targets || []).join(', ')].filter(Boolean).join(' · ');
    return h('details', {onToggle:(event: import('preact').TargetedEvent<HTMLDetailsElement>) => {
      if (event.currentTarget.open && !entry.loaded && record.kind !== 'flash-preview') actions.read(entry);
    }},
    h('summary', null, title), h('small', {'data-i18n-ignore':''}, record.id),
    record.error ? h('p', null, entry.problem) : null,
    entry.awaitingLayout ? h('button', {type:'button', disabled:entry.resuming, onClick:() => actions.resume(entry)}, '继续确认分区表') : null,
    record.kind === 'flash-preview' ? null : h(Fragment, null,
      h('pre', {'data-i18n-ignore':''}, entry.trace),
      h('button', {type:'button', hidden:!entry.more, disabled:entry.reading, onClick:() => actions.read(entry)}, '更多命令')));
  }

  function HistoryDialog({state, actions}: {state: History; actions: HistoryActions}) {
    return h(Fragment, null,
      h('header', {className:'ft-head'}, h('strong', {id:'fl-history-title'}, '控制机刷机记录'),
        h('button', {id:'fl-history-close', type:'button', onClick:actions.close}, '关闭')),
      h('div', {id:'fl-history-list'}, state.entries.map(entry => h(HistoryRow, {key:entry.record.id, entry, actions}))),
      h('p', {id:'fl-history-status', role:'status'}, translate(state.note)),
      h('div', {className:'ft-actions'},
        h('button', {id:'fl-history-prev', type:'button', disabled:!state.offset,
          onClick:() => actions.page(Math.max(0, state.offset - 10))}, '上一页'),
        h('button', {id:'fl-history-next', type:'button', disabled:!state.next,
          onClick:() => actions.page(state.offset + 10)}, '下一页')));
  }

  function history(options: EvidenceOptions) {
    const dialog = options.byId('fl-history-dialog') as HTMLDialogElement;
    const state: History = {entries:[], note:'', offset:0, next:false};
    let version = 0;
    const pageSize = 10;

    function current(generation: number) { return dialog.open && version === generation; }
    function draw() { render(h(HistoryDialog, {state, actions}), dialog); }

    async function page(offset: number) {
      const generation = ++version;
      state.entries = []; state.note = '正在读取刷机记录…'; state.offset = offset; state.next = false;
      draw();
      try {
        const receipt = await options.request<{tasks?: FlashTask[]}>(
          '/api/tasks?category=flashing&limit=' + (pageSize + 1) + '&offset=' + offset);
        if (!current(generation)) return;
        const records = receipt.tasks || [];
        state.note = records.length ? '' : '暂无刷机记录';
        state.next = records.length > pageSize;
        state.entries = records.slice(0, pageSize).map(record => ({
          record, awaitingLayout:options.hasLayout(record), problem:record.error ? options.taskError(record) : '',
          trace:'', after:0, loaded:false, reading:false, more:false, resuming:false,
        }));
      } catch (error) {
        if (current(generation)) state.note = errorText(error);
      } finally {
        if (current(generation)) draw();
      }
    }

    async function read(entry: HistoryEntry) {
      const generation = version;
      if (!current(generation) || !state.entries.includes(entry) || entry.reading) return;
      entry.reading = true;
      draw();
      try {
        const result = await options.request<EventPage>(
          '/api/flash-events?id=' + encodeURIComponent(entry.record.id) + '&after=' + entry.after);
        if (!current(generation)) return;
        const lines = (result.events || []).map(event => [
          event.cursor || event.seq, event.command || event.partition || event.phase || event.event,
          event.status || event.message, event.total ? event.done + ' / ' + event.total : '',
        ].filter(Boolean).join(' · '));
        if (result.truncated_before) lines.unshift(translate('较早的进度事件已超出保留范围。'));
        entry.trace += (entry.trace && lines.length ? '\n' : '') + lines.join('\n');
        if (!entry.trace) entry.trace = translate('暂无执行事件');
        entry.loaded = true;
        entry.more = !!result.has_more && (result.next_after ?? 0) > entry.after;
        entry.after = result.next_after ?? entry.after;
        state.note = '';
      } catch (error) {
        if (current(generation)) { state.note = errorText(error); entry.more = true; }
      } finally {
        entry.reading = false;
        if (current(generation)) draw();
      }
    }

    async function resume(entry: HistoryEntry) {
      const generation = version;
      if (!current(generation) || !state.entries.includes(entry) || entry.resuming) return;
      entry.resuming = true;
      draw();
      try {
        await options.resumeLayout(entry.record, () => current(generation), () => dialog.close());
      } catch (error) {
        if (current(generation)) state.note = errorText(error);
      } finally {
        entry.resuming = false;
        if (current(generation)) draw();
      }
    }

    const actions = {close:() => dialog.close(), page, read, resume};
    draw();
    options.byId('fl-history').addEventListener('click', () => {
      dialog.showModal();
      void page(0);
    });
    dialog.addEventListener('close', () => { if (!dialog.open) version++; });
  }

  function mount(options: EvidenceOptions) {
    const results = options.byId('fl-results');
    const record = options.byId('fl-task-details');
    const report: TaskReport = {label:'', fields:[]};
    let trace = emptyTrace();
    let pending: KeyCommand | null = null;
    let lines: string[] = [];

    function draw() { render(h(TaskRecord, {report, trace, copy}), record); }
    function copy() {
      if (!trace.raw) return;
      trace.note = options.copyText?.(report.label + '\n\n' + trace.raw, true)
        ? '执行记录已复制' : '复制失败，请手动选中执行记录。';
      draw();
    }

    function command(event: TraceEvent) {
      const label = 'Fastboot ' + (event.command || translate('命令参数已隐藏'));
      if (event.status === 'issuing' || !pending || label !== pending.command) {
        pending = {command:label, line:lines.length, replies:[]};
        const stage = commandStage(event);
        trace.counts[stage] = (trace.counts[stage] || 0) + 1;
        trace.commandCount++;
        if (isKeyCommand(event)) trace.keyCommands.push(pending);
        lines.push('');
      }
      if (event.status && event.status !== 'issuing')
        pending.replies.push(commandErrors[event.status] ? translate(commandErrors[event.status]) : event.status);
      lines[pending.line] = label + ' · ' + (pending.replies.join(' → ') || translate('发送中'));
    }

    function append(event: TraceEvent, usbLabel?: string) {
      switch (event.event) {
        case 'command': command(event); return;
        case 'command-limit': lines.push(translate('本次执行器命令记录达到上限，后续命令未记录。')); return;
        case 'loader-material': {
          const material = translate('加载文件到板上 RAM') + ' · ' + event.partition;
          trace.keyCommands.push({command:material, line:lines.length, replies:[translate('开始传输')]});
          lines.push(material);
          return;
        }
        case 'firmware-skipped': lines.push([translate('包内 NOR 固件已跳过'), event.partition].join(' · ')); return;
        case 'usb-link':
          if (usbLabel) { lines.push([translate('刷机环境 USB 连接'), usbLabel].join(' · ')); return; }
      }
      lines.push([event.phase || event.event || event.type, event.message,
        event.done === undefined ? '' : event.total ? event.done + ' / ' + event.total : event.done]
        .filter(part => part !== undefined && part !== '').join(' · '));
    }

    function showTask(task: FlashTask, waitingLayout: boolean, waiting: boolean) {
      report.label = [translate(waitingLayout ? '等待确认分区表' : waiting ? '等待确认' : runningStates[task.state] || task.state),
        finiteTime(task.started || task.created), translate('任务 ID') + ' ' + task.id].filter(Boolean).join(' · ');
      const result = task.result || {}, details = task.flash || {};
      report.fields = (result.verification_scope || details.verification_scope) === 'payloads-and-outside-selected-partitions'
        ? [['校验范围', '写入文件与所选分区之外的全部内容'], ['回读 / 比较',
          options.formatBytes(result.readback_bytes || details.readback_bytes || 0) + ' / '
          + options.formatBytes(result.verified_bytes || details.verified_bytes || 0)]] : [];
      render(h(WriteResult, {key:task.id, task, format:options.formatBytes}), results);
      draw();
      return results.childElementCount > 0;
    }

    draw();
    history(options);
    return {
      append, showTask,
      showLabel(label: string) { report.label = label; draw(); },
      clearTask() { report.label = ''; report.fields = []; render(null, results); draw(); },
      startPage(truncated: boolean) {
        if (truncated) lines.push(translate('较早的进度事件已超出保留范围。'));
        trace.note = '';
      },
      flush() { trace.raw = lines.map((line, index) => (index + 1) + ' · ' + line).join('\n'); draw(); },
      error(message: string) { trace.note = '事件读取失败，将继续查询：' + message; draw(); },
      reset() {
        pending = null; lines = []; trace = emptyTrace();
        draw();
        (options.byId('fl-event-raw') as HTMLDetailsElement).open = false;
      },
    };
  }

  Object.assign(global, {DeckLabFlashEvidence:{mount}});
})(window);
