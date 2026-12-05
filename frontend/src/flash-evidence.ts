/* Read-only flash receipts shared by ordinary flash, URL flash and memory boot. */
interface FlashPayloadCandidate {
  id?: string; artifact_id?: string; name?: string; size?: number; sha256?: string; storage?: string; partition?: string;
}

const deckLabFlashViews = (function (global: Window) {
  'use strict';

  const {h, render, Fragment} = global.preact;
  type Outcome = FlashOperationOutcome;
  type Medium = FlashWrittenMedium;
  type FlashTask = FlashTaskReceipt;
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
    received_ms?: number;
    elapsed_ms?: number;
    invocation?: string;
    decklab_version?: string;
    executor_sha256?: string;
    usb_port?: string;
    usb_address?: number;
    vendor_id?: number;
    product_id?: number;
    usb_link_speed?: number;
    usb_speed_policy?: string;
    usb_observation?: string;
    watched_usb_ports?: string[];
    image_sha256?: string;
    fsbl_sha256?: string;
    uboot_sha256?: string;
    diagnostic_id?: string;
    boundary?: string;
    code?: string;
    exit_status?: number;
    step?: number;
    step_kind?: string;
    step_elapsed_ms?: number;
    selector?: FlashUSBSelector;
    observed_selector?: FlashUSBSelector;
    expected?: {product_id:number; version_ic:string; seconds:number};
    artifact?: {name:string; size:number; sha256:string};
    reply?: string;
    error?: string;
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
    attachment?: string;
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
    copyText?: (value: string, silent?: boolean, container?: HTMLElement) => boolean;
    hasLayout: (task: FlashTask) => boolean;
    taskError: (task: FlashTask) => string;
    resumeLayout: (task: FlashTask, current: () => boolean, close: () => void) => Promise<void>;
  }
  interface HistoryActions {
    close: () => void;
    page: (offset: number) => void;
    read: (entry: HistoryEntry, copyAll?: boolean) => void;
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

  function boardSerials(task: FlashTask) {
    return (task.board_targets || []).map(value => typeof value === 'string' ? value : value.serial).filter(Boolean).join(', ');
  }

  function attachmentLabel(task: FlashTask) {
    const target = task.flash_targets?.[0];
    const generation = task.flash?.target_generation || target?.generation || target?.target_generation;
    return [boardSerials(task), task.flash?.target_id || target?.target_id, generation].filter(Boolean).join(' · ');
  }

  function eventTime(event: TraceEvent) {
    return typeof event.received_ms === 'number' && Math.abs(event.received_ms) <= 8.64e15
      ? new Date(event.received_ms).toISOString() : '';
  }

  function evidenceText(event: TraceEvent, usbLabel?: string) {
    const fields = [eventTime(event), event.invocation, event.operation, event.event];
    if (event.decklab_version) fields.push('DeckLab ' + event.decklab_version);
    if (event.usb_port) fields.push('USB ' + event.usb_port + (event.usb_address ? ' @' + event.usb_address : ''));
    if (event.vendor_id && event.product_id) fields.push(event.vendor_id.toString(16).padStart(4, '0') + ':' + event.product_id.toString(16).padStart(4, '0'));
    if (event.usb_speed_policy) fields.push(event.usb_speed_policy);
    if (event.usb_observation) fields.push('host USB: ' + event.usb_observation +
      (event.watched_usb_ports?.length ? ' (' + event.watched_usb_ports.join(', ') + ')' : ''));
    if (event.executor_sha256) fields.push('Executor SHA-256 ' + event.executor_sha256);
    if (event.image_sha256) fields.push(translate('镜像') + ' SHA-256 ' + event.image_sha256);
    if (event.fsbl_sha256) fields.push('FSBL SHA-256 ' + event.fsbl_sha256);
    if (event.uboot_sha256) fields.push('U-Boot SHA-256 ' + event.uboot_sha256);
    if (usbLabel) fields.push(usbLabel);
    else if (event.usb_link_speed) fields.push('USB speed=' + event.usb_link_speed);
    fields.push(event.boundary, event.code, event.diagnostic_id, event.status);
    if (typeof event.exit_status === 'number') fields.push('exit=' + event.exit_status);
    if (typeof event.elapsed_ms === 'number') fields.push('+' + event.elapsed_ms + ' ms');
    return fields.filter(Boolean).join(' · ');
  }

  function sequenceText(event: TraceEvent) {
    function port(selector?: FlashUSBSelector) {
      const path = selector?.port_path;
      return path?.length ? 'USB ' + path[0] + '-' + path.slice(1).join('.') +
        (selector?.usb_address ? ' @' + selector.usb_address : '') : '';
    }
    const expected = event.expected;
    const description = event.command || (event.artifact ? [event.artifact.name, event.artifact.size + ' B',
      'SHA-256 ' + event.artifact.sha256].join(' · ') : expected
      ? '0x' + expected.product_id.toString(16) + ' ' + expected.version_ic + ' ' + expected.seconds + ' s' : '');
    const wire = event.step_kind === 'command' && event.status === 'completed' ? 'OKAY' : '';
    return [eventTime(event), event.invocation, translate('步骤') + ' ' + event.step, event.step_kind,
      description, port(event.selector), port(event.observed_selector), event.status, wire, event.reply || event.error,
      typeof event.step_elapsed_ms === 'number' ? event.step_elapsed_ms + ' ms' : ''].filter(Boolean).join(' · ');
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
    const title = [finiteTime(record.created), translate(record.flash?.operation === 'fastboot-sequence' ? '自定义 Fastboot' : historyKinds[record.kind] || ''),
      translate(entry.awaitingLayout ? '等待确认分区表' : historyStates[record.state] || record.state),
      boardSerials(record)].filter(Boolean).join(' · ');
    return h('details', {onToggle:(event: import('preact').TargetedEvent<HTMLDetailsElement>) => {
      if (event.currentTarget.open && !entry.loaded) actions.read(entry);
    }},
    h('summary', null, title), h('small', {'data-i18n-ignore':''}, record.id),
    record.error ? h('p', null, entry.problem) : null,
    entry.awaitingLayout ? h('button', {type:'button', disabled:entry.resuming, onClick:() => actions.resume(entry)}, '继续确认分区表') : null,
    h('pre', {'data-i18n-ignore':''}, entry.trace),
    h('div', {className:'ft-actions'},
      h('button', {type:'button', hidden:!entry.more, disabled:entry.reading, onClick:() => actions.read(entry)}, '更多命令'),
      h('button', {type:'button', disabled:entry.reading, onClick:() => actions.read(entry, true)}, '复制完整协议日志')));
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
    let version = 0, resumeAttempt = 0;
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

    async function read(entry: HistoryEntry, copyAll = false) {
      const generation = version;
      if (!current(generation) || !state.entries.includes(entry) || entry.reading) return;
      entry.reading = true;
      draw();
      try {
        while (!entry.loaded || entry.more) {
          const result = await options.request<EventPage>(
            '/api/flash-events?id=' + encodeURIComponent(entry.record.id) + '&after=' + entry.after);
          if (!current(generation)) return;
          const lines = (result.events || []).map(event => [event.cursor || event.seq,
            event.event === 'sequence-step' ? sequenceText(event) :
            event.event?.startsWith('executor-') || event.event === 'usb-link' || event.event === 'host-usb' ? evidenceText(event) : [
              event.command || event.partition || event.phase || event.event, event.status || event.message,
              eventTime(event), event.invocation, event.operation, event.total ? event.done + ' / ' + event.total : '',
            ].filter(Boolean).join(' · '),
          ].filter(Boolean).join(' · '));
          if (result.truncated_before) lines.unshift(translate('较早的进度事件已超出保留范围。'));
          entry.trace += (entry.trace && lines.length ? '\n' : '') + lines.join('\n');
          entry.loaded = true;
          entry.more = !!result.has_more && (result.next_after ?? 0) > entry.after;
          entry.after = result.next_after ?? entry.after;
          if (!copyAll) break;
        }
        if (!entry.trace) entry.trace = translate('暂无执行事件');
        state.note = copyAll ? (options.copyText?.([
          translate('任务 ID') + ' ' + entry.record.id, attachmentLabel(entry.record), entry.problem, entry.trace,
        ].filter(Boolean).join('\n\n'), true, dialog) ? '执行记录已复制' : '复制失败，请手动选中执行记录。') : '';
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
      const attempt = ++resumeAttempt;
      const currentResume = () => current(generation) && resumeAttempt === attempt;
      entry.resuming = true;
      draw();
      try {
        await options.resumeLayout(entry.record, currentResume, () => dialog.close());
      } catch (error) {
        if (currentResume()) state.note = errorText(error);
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
    let pending: (KeyCommand & {received: string; last: string; invocation?: string}) | null = null;
    const sequenceCommands = new Map<number, KeyCommand>();
    let lines: string[] = [];

    function draw() { render(h(TaskRecord, {report, trace, copy}), record); }
    function copy() {
      if (!trace.raw) return;
      trace.note = options.copyText?.([report.label, report.attachment, trace.raw].filter(Boolean).join('\n\n'), true, record)
        ? '执行记录已复制' : '复制失败，请手动选中执行记录。';
      draw();
    }

    function command(event: TraceEvent) {
      const label = 'Fastboot ' + (event.command || translate('命令参数已隐藏'));
      if (event.status === 'issuing' || !pending || label !== pending.command || event.invocation !== pending.invocation) {
        pending = {command:label, line:lines.length, replies:[], received:eventTime(event), last:'', invocation:event.invocation};
        const stage = commandStage(event);
        trace.counts[stage] = (trace.counts[stage] || 0) + 1;
        trace.commandCount++;
        if (isKeyCommand(event)) trace.keyCommands.push(pending);
        lines.push('');
      }
      if (event.status && event.status !== 'issuing')
        pending.replies.push(commandErrors[event.status] ? translate(commandErrors[event.status]) : event.status);
      if (event.status && event.status !== 'issuing') pending.last = eventTime(event);
      const time = [pending.received, pending.last !== pending.received ? pending.last : ''].filter(Boolean).join(' → ');
      lines[pending.line] = [label, pending.replies.join(' → ') || translate('发送中'), pending.invocation, time].filter(Boolean).join(' · ');
    }

    function append(event: TraceEvent, usbLabel?: string) {
      switch (event.event) {
        case 'sequence-step': {
          if (typeof event.step === 'number') {
            let step = sequenceCommands.get(event.step);
            if (!step) {
              step = {line:lines.length, command:translate('步骤') + ' ' + event.step + ' · ' +
                (event.command || event.artifact?.name || event.step_kind || ''), replies:[]};
              sequenceCommands.set(event.step, step);
              trace.keyCommands.push(step);
            }
            const label = event.status === 'completed' ? (event.step_kind === 'command' ? 'OKAY' : translate('已完成'))
              : event.status === 'failed' ? translate('失败') : translate('进行中');
            step.replies = [label, event.reply || event.error || '',
              typeof event.step_elapsed_ms === 'number' ? event.step_elapsed_ms + ' ms' : ''].filter(Boolean);
          }
          lines.push(sequenceText(event)); return;
        }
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
          lines.push([translate('刷机环境 USB 连接'), evidenceText(event, usbLabel)].join(' · ')); return;
        case 'executor-start': case 'executor-end': case 'executor-error': case 'host-usb':
          lines.push(evidenceText(event)); return;
      }
      lines.push([event.phase || event.event || event.type, event.message,
        event.done === undefined ? '' : event.total ? event.done + ' / ' + event.total : event.done]
        .filter(part => part !== undefined && part !== '').join(' · '));
    }

    function showTask(task: FlashTask, waitingLayout: boolean, waiting: boolean) {
      report.label = [translate(waitingLayout ? '等待确认分区表' : waiting ? '等待确认' : runningStates[task.state] || task.state),
        finiteTime(task.started || task.created), translate('任务 ID') + ' ' + task.id].filter(Boolean).join(' · ');
      report.attachment = attachmentLabel(task);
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
      clearTask() { report.label = ''; report.attachment = ''; report.fields = []; render(null, results); draw(); },
      startPage(truncated: boolean) {
        if (truncated) lines.push(translate('较早的进度事件已超出保留范围。'));
        trace.note = '';
      },
      flush() { trace.raw = lines.map((line, index) => (index + 1) + ' · ' + line).join('\n'); draw(); },
      error(message: string) { trace.note = '事件读取失败，将继续查询：' + message; draw(); },
      reset() {
        pending = null; lines = []; trace = emptyTrace(); sequenceCommands.clear();
        draw();
        (options.byId('fl-event-raw') as HTMLDetailsElement).open = false;
      },
    };
  }

  type Child = import('preact').ComponentChildren;
  type Bytes = (size?: number) => string;
  type Partition = FlashPartitionReceipt;
  type PayloadFacts = FlashPayloadFactsReceipt;
  type PayloadComparison = FlashPayloadComparisonReceipt;
  type VersionFact = FlashVersionFact;
  type Filesystem = FlashFilesystemReceipt;
  interface Storage {
    id?: string;
    label?: string;
    name?: string;
    component?: string;
    physical_device?: string;
    capacity_source?: string;
    capacity_verified?: boolean;
    size?: number;
    partitions?: Partition[];
    error?: string;
  }
  type Disk = Storage & {id: string};
  interface StorageLayout {storages?: Disk[]}
  interface Write {
    storage?: string;
    storage_id?: string;
    component?: string;
    partition?: string;
    partition_id?: string;
    target?: string;
    kind?: string;
    offset?: number;
    capacity?: number;
    write_size?: number;
    size?: number;
    bytes?: number;
    write_sha256?: string;
    sha256?: string;
  }
  interface EraseRange {storage: string; component?: string; name?: string; id?: string; offset: number; size: number}
  type Metadata = FlashPayloadMetadataReceipt;
  interface FlashPlan {
    id?: string; plan_id?: string;
    loader_source?: string;
    ram_loaders?: {name: string; sha256: string; size: number}[];
    confirm_after_prepare?: boolean;
    storage_layouts?: Storage[];
    writes?: Write[];
    erase_ranges?: EraseRange[];
    write_layout?: boolean;
    physical_storage?: string;
    catalogue?: {selected?: boolean; format?: string}[];
    components?: {label?: string; name?: string}[];
    payload_metadata?: Metadata[];
    warnings?: string[];
    firmware_table?: string;
    ec?: {state?: string; version_text?: string};
    skip_ec?: boolean;
  }
  interface ReviewContext {
    observed: {nor_before?: Storage; storage_inventory?: StorageInventory};
    inventory?: StorageInventory;
    capabilities?: {storages?: Storage[]};
    nor: boolean;
    prepareOnly: boolean;
    beforeComparison(item: Metadata): PayloadComparison | null;
  }
  interface StorageInventory extends StorageLayout {
    default_storage?: string;
    priority_source?: string;
    ec?: {state?: string; version?: string; copy?: string};
  }
  interface Backup {
    artifact?: {id?: string; name?: string; sha256?: string; size: number};
    partitions?: Partition[];
  }
  interface FlashReadout {
    nor_before?: Backup;
    nor_after?: Backup;
    temporary_snapshot?: boolean;
    retain_backup?: boolean;
    selection_request?: {retain_backup?: boolean};
    write_result?: string;
    recovery_required?: boolean;
  }
  interface ReadoutView {
    flow: 'normal' | 'fast' | 'ram';
    task?: {state?: string; flash?: FlashReadout & {storage_inventory?: StorageInventory}} | null;
    board?: {serial?: string; diskDetails?: StorageInventory | null; diskInventory?: StorageInventory;
      recoveryStorage?: string} | null;
    capabilities?: StorageLayout | null;
    inspection?: StorageLayout | null;
    packageInspection?: {storages: Disk[]} | null;
  }
  interface ReadoutOptions {
    byId: EvidenceOptions['byId'];
    format: Bytes;
    view(): ReadoutView;
    workspaceSelection(): boolean;
    norOnly(): boolean;
    fastDisk(): string;
    showBoot(refresh?: boolean): void;
    showDestinations(disks: Disk[], hasInventory: boolean, norOnly: boolean, recovered?: string, physical?: string): void;
  }
  interface MapReview {replace?: boolean; before?: Storage; source?: string; tableAction?: string; image?: boolean}
  interface MapSpan {name?: string; offset: number; size: number; remaining?: boolean}
  interface MapLane {label: string; kind: 'original' | 'partition' | 'erase' | 'write'; rows: MapSpan[]}
  interface MapView {
    lanes: MapLane[]; total: number; capacityKnown: boolean;
    title: string; source?: string; tableAction?: string; review: boolean;
  }

  const unlocalized = {'data-i18n-ignore':''};

  function sizeFact(format: Bytes, size: number | undefined) {
    return Number.isSafeInteger(size) ? format(size as number) : '—';
  }
  function systemSummary(fs?: Filesystem) { return [fs?.type, fs?.label].filter(Boolean).join(' · '); }
  function fact(label: string, value: string | number) { return h('small', unlocalized, translate(label) + ' · ' + value); }
  function systemFacts(content: PayloadFacts, format: Bytes) {
    const kernels = content.kernels || [], boot = content.boot || {}, partitions = content.partitions || [];
    return h(Fragment, null,
      content.sparse ? fact('Android sparse，展开后', format(content.expanded_size || 0)) : null,
      content.filesystem ? fact('文件系统', systemSummary(content.filesystem)) : null,
      kernels.slice(0, 3).map((kernel, index) => h(Fragment, {key:index}, fact('内核', kernel.release))),
      !kernels.length && content.kernel_modules?.length ? fact('内核模块', content.kernel_modules.join(', ')) : null,
      boot.loader && boot.loader !== content.version ? fact('引导程序', boot.loader) : null,
      boot.entries?.length ? fact('引导项', boot.entries.slice(0, 4).join(' ; ')) : null,
      partitions.length ? h('details', null, h('summary', unlocalized, translate('磁盘分区') + ' · ' + partitions.length),
        partitions.map((part, index) => {
          const details = [part.name || ('#' + part.index), sizeFact(format, part.size)];
          if (part.filesystem) details.push(systemSummary(part.filesystem));
          const version = part.versions?.[0]?.value || (part.content || part).version;
          if (version) details.push(version);
          const kernel = part.kernels?.[0];
          if (kernel) details.push('Linux ' + kernel.release);
          return h('small', {...unlocalized, key:index}, details.join(' · '));
        })) : null);
  }
  function payloadComparison(comparison: PayloadComparison | undefined) {
    if (!comparison || !Number.isSafeInteger(comparison.size) || comparison.size <= 0) return null;
    const before = comparison.phase === 'before';
    const label = before ? (comparison.matches ? '与替换文件一致' : '与替换文件不同')
      : comparison.matches ? '与本次载荷一致' : '与本次载荷不同';
    const size = comparison.size + ' ' + translate('字节');
    return h(Fragment, null, fact(label, size),
      h('details', null, h('summary', unlocalized,
        translate(before ? '按替换文件长度 SHA-256' : '载荷范围 SHA-256') + ' · ' + size),
        h('small', {class:'fl-hash'}, translate(before ? '板上备份' : '板上回读') + ' · ' + comparison.sha256),
        h('small', {class:'fl-hash'}, translate(before ? '替换文件' : '本次载荷') + ' · ' + comparison.expected_sha256)));
  }
  function payloadFacts(content: PayloadFacts | null | undefined, format: Bytes, fallback = '', omitSize = false, hashScope?: string) {
    if (!content) return h('small', null, fallback || '尚未读取');
    const labels: Record<string, string> = {'unknown':content.format === 'compressed' ? '压缩镜像，未解析内容' : '版本未知',
      'not-applicable':'配置内容，无软件版本', 'empty':'空白分区', 'invalid-format':'无法解析内容格式',
      'no-version-files':'未找到版本文件'};
    const scope = hashScope || content.sha256_scope;
    const hashLabel = scope === 'partition' ? '整分区 SHA-256' : '载荷 SHA-256';
    return h(Fragment, null,
      h('span', {class:'fl-content-title', ...(content.version ? unlocalized : {})},
        content.version || labels[content.version_state || ''] || '版本未知'),
      content.description ? h('small', unlocalized, content.description) : null,
      content.built_at ? fact('构建时间', content.built_at) : null,
      !omitSize && content.size !== undefined ? h('small', unlocalized, format(content.size)) : null,
      systemFacts(content, format), payloadComparison(content.payload_comparison),
      content.sha256 ? h('details', null, h('summary', unlocalized, translate(hashLabel) +
        (Number.isSafeInteger(content.size) ? ' · ' + content.size + ' ' + translate('字节') : '')),
        h('small', {class:'fl-hash'}, content.sha256)) : null);
  }

  function extent(offset: number | undefined, size: number | undefined) {
    return offset !== undefined && offset >= 0 && size !== undefined && size > 0
      && Number.isSafeInteger(offset) && Number.isSafeInteger(size) && Number.isSafeInteger(offset + size);
  }
  function mapParts(rows: Partition[] | undefined): MapSpan[] {
    return (rows || []).flatMap(part => part.offset !== undefined && part.size !== undefined && extent(part.offset, part.size)
      ? [{name: part.name || part.id, offset:part.offset, size:part.size}] : []);
  }
  function mapModel(storage: Storage, writes: Write[], erases: EraseRange[], title: string, review?: MapReview): MapView | null {
    const partitions = mapParts(storage.partitions), payloads: MapSpan[] = [], lanes: MapLane[] = [];
    for (const write of writes) {
      if (write.kind === 'layout' || write.offset === undefined) continue;
      const offset = write.offset, name = write.partition || write.target || translate('完整磁盘');
      const size = write.write_size || write.size;
      if (size !== undefined && extent(offset, size)) {
        payloads.push({name, offset, size});
        if (review?.replace && write.capacity === -1) {
          const remaining = storage.size !== undefined && storage.size > offset ? storage.size - offset : size;
          partitions.push({name, offset, size:remaining, remaining:true});
        }
      }
      const capacity = write.capacity;
      if (capacity !== undefined && extent(offset, capacity)
          && !partitions.some(part => part.offset === offset && part.size === capacity)) {
        partitions.push({name, offset, size:capacity});
      }
    }
    if (review?.image) {
      for (const part of storage.partitions || []) {
        if (!part.remaining || part.offset === undefined || !extent(part.offset, 1)) continue;
        const payload = payloads.find(item => item.name === part.name && item.offset === part.offset);
        partitions.push({name:part.name, offset:part.offset, size:payload?.size || 1, remaining:true});
      }
    }
    function lane(label: string, kind: MapLane['kind'], rows: MapSpan[]) {
      if (rows.length) lanes.push({label, kind, rows:rows.sort((a, b) => a.offset - b.offset)});
    }
    if (review?.replace) lane('原有分区', 'original', mapParts(review.before?.partitions));
    else lane(review?.image ? '镜像分区' : storage.capacity_source === 'spacemit-ram-v1' ? '加载器分区映射'
      : storage.partitions?.length ? '现有分区' : '目标分区', 'partition', partitions);
    lane('擦除上限', 'erase', mapParts(erases));
    if (review?.replace) lane('新分区', 'partition', partitions);
    lane(review?.image ? '包内载荷' : '将写入', 'write', payloads);
    if (!lanes.length) return null;
    const end = Math.max(...lanes.flatMap(item => item.rows.map(span => span.offset + span.size)));
    const size = storage.size;
    const known = size !== undefined && extent(0, size) && size >= end;
    return {lanes, total:known ? size : end, capacityKnown:known && storage.capacity_verified !== false,
      title:review ? title : translate(title) + ' · ' + (storage.physical_device || storage.label || storage.id),
      source:review?.source, tableAction:review?.replace ? review.tableAction || '重写分区表' : undefined, review:!!review};
  }
  function mapBody(view: MapView, format: Bytes) {
    const tracks: Child[] = [], legends: Child[] = [];
    for (const lane of view.lanes) {
      const blocks: Child[] = [], items: Child[] = [], edges = new Set<number>();
      for (const [index, part] of lane.rows.entries()) {
        const range = format(part.offset) + '–' + (part.remaining ? translate('磁盘末尾') : format(part.offset + part.size));
        const size = part.remaining ? translate('磁盘剩余空间') : format(part.size);
        let block: HTMLSpanElement | null = null;
        const highlight = (on: boolean) => { if (block) block.dataset.highlight = String(on); };
        blocks.push(h('span', {key:index, 'data-kind':lane.kind, title:[part.name, size, range].filter(Boolean).join(' · '),
          style:{left:(100 * part.offset / view.total) + '%', width:(100 * part.size / view.total) + '%'},
          ref:(element: HTMLSpanElement | null) => { block = element; }},
          part.name && lane.kind !== 'erase' ? h('b', unlocalized, part.name) : null));
        edges.add(part.offset);
        edges.add(part.offset + part.size);
        items.push(h('li', {key:index, 'data-kind':lane.kind, tabIndex:0,
          onMouseEnter:() => highlight(true),
          onMouseLeave:(event: import('preact').TargetedMouseEvent<HTMLLIElement>) =>
            highlight(document.activeElement === event.currentTarget),
          onFocus:() => highlight(true), onBlur:() => highlight(false)},
          part.name ? h('strong', unlocalized, part.name) : null, h('span', unlocalized, size + ' · ' + range)));
      }
      const boundaries = [...edges].filter(offset => offset > 0 && offset < view.total).map(offset =>
        h('i', {key:offset, class:'fl-map-boundary', style:{left:(100 * offset / view.total) + '%'}}));
      const track = h('div', {class:'fl-map-track', 'aria-hidden':'true'}, blocks, boundaries);
      tracks.push(h('div', {key:lane.kind, class:'fl-map-lane'},
        view.review ? h('span', {class:'fl-lane-label'}, lane.label) : null, track));
      const legend = h('ul', {class:'fl-map-legend'}, items);
      if (view.review) legends.push(h(Fragment, {key:lane.kind}, h('strong', null, lane.label), legend));
      else tracks.push(h(Fragment, {key:lane.kind + '-legend'}, legend));
    }
    return h(Fragment, null, h('div', {class:'fl-map-heading'}, h('strong', unlocalized, view.title),
      h('span', null, (view.capacityKnown ? '' : translate('范围参考') + ' · ') + format(view.total))),
      view.source ? h('small', {class:'fl-map-source'}, view.source) : null,
      view.tableAction ? h('p', null, view.tableAction) : null,
      tracks, view.review ? h('details', null, h('summary', null, '查看范围坐标'), legends) : null);
  }
  function mapClass(review: boolean) { return 'fl-map' + (review ? ' fl-map-review' : ''); }
  function appendStorageMap(parent: HTMLElement, storage: Storage, writes: Write[], erases: EraseRange[],
      title: string, format: Bytes, review?: MapReview) {
    const view = mapModel(storage, writes, erases, title, review);
    if (!view) return;
    const box = document.createElement('div');
    box.className = mapClass(view.review);
    render(mapBody(view, format), box);
    parent.appendChild(box);
  }

  function observedMap(storage: Storage, format: Bytes) {
    const view = mapModel(storage, [], [], '板上已有布局');
    return view ? h('div', {class:mapClass(view.review)}, mapBody(view, format)) : null;
  }

  function ObservedPartition({part, format, nor}: {part: Partition; format: Bytes; nor?: boolean}) {
    const sizes = sizeFact(format, part.size) + (nor ? '' : ' · ' + translate('偏移') + ' ' + part.offset);
    return h('div', {class:'fl-system-part'},
      h('div', null, h('strong', unlocalized, part.name), h('small', unlocalized, sizes)),
      h('div', {class:'fl-content'}, payloadFacts(part.content, format, '尚未读取', true, nor ? 'partition' : undefined)));
  }

  function backupLinks(details: FlashReadout, state: string | undefined, serial: string | undefined, format: Bytes) {
    const hideTemporary = details.temporary_snapshot && !details.retain_backup && !details.selection_request?.retain_backup
      && (state === 'completed' || (state === 'cancelled' || state === 'failed') && details.write_result === 'not-started')
      && !details.recovery_required;
    return ([['before', details.nor_before], ['after', details.nor_after]] as const).map(([stage, backup]) => {
      const artifact = backup?.artifact, before = stage === 'before';
      if (!artifact || before && hideTemporary) return null;
      // The server-issued id is the only route for downloading an artifact.
      const id = artifact.id;
      const href = typeof id === 'string' && /^[a-f0-9]{24}$/.test(id)
        ? '/api/artifact-download?id=' + encodeURIComponent(id) + (serial ? '&serial=' + encodeURIComponent(serial) : '') : null;
      return h(Fragment, {key:stage},
        h('div', {class:'fl-backup-row'},
          h('span', null, translate(before ? '写前整片备份' : '写后整片回读') + ' · ' + format(artifact.size)),
          href ? h('a', {href, download:artifact.name || 'nor.bin'}, before ? '下载备份' : '下载回读') : null),
        h('details', null, h('summary', null, '整片 SHA-256'), h('small', {class:'fl-hash'}, artifact.sha256 || '未知')));
    });
  }

  const diskMedia: Record<string, string> = {nvme:'SSD / NVMe', scsi:'UFS / SCSI', mmc:'eMMC / SD', usb:'USB'};
  const eepromMedia: Record<string, string> = {'eeprom:UFS':'scsi', 'eeprom:SSD':'nvme', 'eeprom:MMC':'mmc', 'eeprom:USB':'usb'};

  function diskReadout(disk: Storage, preferred: string, boot: boolean, fastSelection: string | undefined, format: Bytes) {
    const id = disk.id || '', medium = id.split(':')[0], partitions = disk.partitions || [];
    const versions = fastSelection === undefined ? [] : [...new Set(partitions.flatMap(part =>
      (part.content?.versions || []).filter(item => item.source === 'os-release').map(item => item.value)))];
    const heading = [diskMedia[medium] || medium, id, disk.size ? format(disk.size) : '容量未知',
      versions.join(' / '), boot ? '优先启动' : ''].filter(Boolean).join(' · ');
    return h('details', {class:'fl-details fl-disk', key:id, open:preferred === id || fastSelection === id},
      h('summary', null, heading),
      disk.size ? [observedMap(disk, format), partitions.length
        ? partitions.map((part, index) => h(ObservedPartition, {key:part.id || index, part, format}))
        : h('p', null, disk.error || '未读取到有效的系统盘分区表。')]
        : h('p', null, disk.error || '未能读取容量'));
  }

  function mountReadout(options: ReadoutOptions) {
    const {byId, format} = options;
    const live = byId('fl-live-gpt');
    const backupHost = byId('fl-backups'), norHost = byId('fl-nor-current'), systemHost = byId('fl-system');

    function renderBackups() {
      const {task, board} = options.view(), details = task?.flash || {};
      const signature = JSON.stringify([details.nor_before, details.nor_after, task?.state, details.write_result,
        details.temporary_snapshot, details.retain_backup, details.selection_request?.retain_backup,
        details.recovery_required, board?.serial]);
      if (backupHost.dataset.signature === signature) return;
      backupHost.dataset.signature = signature;
      render(backupLinks(details, task?.state, board?.serial, format), backupHost);
      byId('fl-backup-files').hidden = !backupHost.childElementCount;
    }

    function renderCurrentNOR() {
      const {task} = options.view(), before = task?.flash?.nor_before, after = task?.flash?.nor_after;
      const backup = after || before, signature = JSON.stringify([!!after, backup]);
      if (norHost.dataset.signature === signature) return;
      norHost.dataset.signature = signature;
      norHost.hidden = byId('fl-nor-medium').hidden = !backup;
      if (backup) render(['NOR', '启动固件', backup.artifact && format(backup.artifact.size)]
        .filter(Boolean).join(' · '), byId('fl-nor-summary'));
      render(backup ? h(Fragment, null,
        observedMap({id:'NOR', size:backup.artifact?.size, partitions:backup.partitions}, format),
        h('details', null, h('summary', null, after ? 'NOR 写后回读内容' : 'NOR 分区与版本'),
          (backup.partitions || []).map((part, index) => h(ObservedPartition, {key:part.id || index, part, format, nor:true}))))
        : null, norHost);
    }

    function showLive(disks: Storage[]) {
      render(disks.filter(disk => ['gpt-header', 'primary-gpt-header'].includes(disk.capacity_source || ''))
        .map(disk => h(Fragment, {key:disk.id}, observedMap(disk, format))), live);
      live.hidden = !live.childElementCount;
    }

    function showSystem(inventory?: StorageInventory, fastSelection?: string) {
      const disks = inventory?.storages || [], source = inventory?.priority_source || '';
      const kind = eepromMedia[source], matches = disks.filter(disk => disk.id?.split(':')[0] === kind);
      const preferred = inventory?.default_storage || (kind && matches.length === 1 ? matches[0].id || '' : '');
      render(!inventory ? null : !disks.length ? '未发现可读取的系统盘。'
        : preferred && kind ? translate('EEPROM 优先启动介质') + ' · ' + source.slice(7)
        : !kind ? '未能确认默认介质。' : matches.length > 1 ? '有多个匹配的系统盘。' : '未发现与优先启动介质匹配的系统盘。',
      byId('fl-system-origin'));
      const ec = inventory?.ec, ecHost = byId('fl-ec-running');
      ecHost.hidden = !ec || ec.state === 'not-applicable';
      render(!ec ? null : ec.state === 'ready' ? 'EC · 控制器固件 · ' + ec.version + ' · ' + ec.copy
        : 'EC · 控制器固件 · 版本未知', ecHost);
      render(disks.map(disk => diskReadout(disk, preferred, preferred === disk.id && matches.length === 1
        && matches[0].id === disk.id, fastSelection, format)), byId('fl-system-parts'));
    }

    function renderSystemInventory() {
      const {flow, task, board, capabilities} = options.view();
      const inventory = flow === 'fast' ? board?.diskDetails : task?.flash?.storage_inventory || board?.diskInventory;
      showLive(inventory ? [] : capabilities?.storages || []);
      systemHost.hidden = !inventory;
      if (!inventory) {
        if (systemHost.dataset.signature !== '') showSystem();
        systemHost.dataset.signature = '';
        return;
      }
      const fastSelection = flow === 'fast' ? options.fastDisk() : undefined;
      const signature = JSON.stringify([inventory, fastSelection]);
      if (signature === systemHost.dataset.signature) { options.showBoot(); return; }
      systemHost.dataset.signature = signature;
      options.showBoot(true);
      showSystem(inventory, fastSelection);
    }

    function renderStorages() {
      const {task, board, inspection, capabilities, packageInspection} = options.view();
      const inventory = (options.workspaceSelection() && task?.flash?.storage_inventory) || board?.diskInventory;
      const disks = ((inventory || inspection || capabilities)?.storages || []).slice();
      const actual = packageInspection?.storages.find(disk => disk.physical_device);
      if (!inventory && actual && !disks.some(disk => (disk.physical_device || disk.id) === actual.physical_device)) disks.push(actual);
      options.showDestinations(disks, !!inventory, options.norOnly() || !!packageInspection && !actual,
        inventory ? board?.recoveryStorage : undefined, actual?.physical_device);
      if (inventory && board?.recoveryStorage) delete board.recoveryStorage;
    }

    function resetSystem() {
      showLive([]);
      showSystem();
      systemHost.hidden = true;
      systemHost.dataset.signature = '';
    }

    function refreshLanguage() {
      backupHost.dataset.signature = '';
      renderBackups();
      norHost.dataset.signature = '';
      renderCurrentNOR();
      systemHost.dataset.signature = '';
      renderSystemInventory();
    }

    return {hasLiveLayout:() => !live.hidden, renderBackups, renderCurrentNOR, renderSystemInventory, renderStorages,
      resetSystem, refreshLanguage};
  }

  function mountSelectors(byId: EvidenceOptions['byId'], format: Bytes, changeDestination: () => void, changeFastDisk: () => void) {
    const destination = () => byId('fl-target-storage') as HTMLSelectElement;
    const field = byId('fl-target-storage-field');
    // Older station shells have the select inside the label without a mount ID.
    const fastField = byId('fl-fast-disk-field') || byId('fl-fast-storage').parentElement!;
    field.textContent = fastField.textContent = '';
    let stores: Disk[] = [], inspected = false, locked = false, restored = '';
    let fastDisks: Disk[] = [], fastUsable: Disk[] = [], fastManual = false, fastInspected = false, fastLocked = false;
    let fastChoice = 'auto', preparedDisk = '';
    const diskId = (disk: Disk) => disk.physical_device || disk.id;
    const eligible = (disk: Disk) => !inspected || !!disk.size && disk.capacity_verified !== false;

    function paintDestination(value: string) {
      render(h(Fragment, null, translate('目标系统盘') + ' ',
        h('select', {id:'fl-target-storage', disabled:locked, value,
          onChange:(event: import('preact').TargetedEvent<HTMLSelectElement>) => {
            const choice = event.currentTarget.value;
            if (!locked && (!choice || stores.some(disk => diskId(disk) === choice && eligible(disk)))) changeDestination();
          }}, h('option', {value:''}, translate(inspected && stores.length > 1 ? '请选择要覆盖的磁盘' : '预览时核对目标磁盘')),
          stores.map(disk => {
            const id = diskId(disk), medium = diskMedia[id.split(':')[0]];
            const name = disk.label || disk.name || (medium ? medium + ' · ' + id : id);
            const pending = disk.capacity_verified !== false ? '' : disk.capacity_source
              ? translate('（GPT 声明，容量待核验）') : ' · ' + translate('容量尚未独立核验');
            return h('option', {...unlocalized, key:id, value:id, disabled:!eligible(disk)}, name + ' · ' + format(disk.size || 0) + pending);
          }))), field);
    }

    function paintFastDisk() {
      const requireChoice = fastInspected && (fastDisks.length !== 1 || !fastUsable.length);
      const manualSlots: {label: string; id: string}[] = [];
      if (fastManual) {
        for (let slot = 0; slot < 4; slot++) {
          for (const [medium, label] of [['usb', translate('板载 USB 存储')], ['mmc', 'eMMC / SD']]) {
            const id = medium + ':' + slot;
            if (!fastDisks.some(disk => disk.id === id)) manualSlots.push({id, label});
          }
        }
      }
      function choose(event: import('preact').TargetedEvent<HTMLSelectElement>) {
        const next = event.currentTarget.value;
        const allowed = next === '' && requireChoice || next === 'auto' && !requireChoice
          || fastUsable.some(disk => disk.id === next) || manualSlots.some(slot => slot.id === next);
        if (fastLocked || preparedDisk || !allowed) {
          event.currentTarget.value = fastChoice;
        } else if (fastChoice !== next) {
          fastChoice = next;
          changeFastDisk();
        }
      }
      const showPrepared = preparedDisk && preparedDisk !== 'auto' && !fastDisks.some(disk => disk.id === preparedDisk)
        && !manualSlots.some(slot => slot.id === preparedDisk);
      render(h(Fragment, null, translate('目标系统盘'),
        h('select', {id:'fl-fast-storage', value:fastChoice, disabled:fastLocked, onInput:choose, onChange:choose},
          h('option', {value:'auto', disabled:requireChoice}, translate('自动选择（仅在只有一块盘时）')),
          requireChoice ? h('option', {value:''}, translate('请选择要覆盖的磁盘')) : null,
          fastDisks.map(disk => {
            const medium = disk.id.split(':')[0];
            return h('option', {...unlocalized, key:disk.id, value:disk.id, disabled:!fastUsable.includes(disk)},
              (diskMedia[medium] || medium) + ' · ' + disk.id + ' · ' +
              (disk.size ? format(disk.size) : translate('未能读取容量')));
          }),
          fastManual ? h('optgroup', {label:translate('手动槽位（尚未探测）')}, manualSlots.map(({id, label}) =>
            h('option', {...unlocalized, key:id, value:id}, label + ' · ' + id))) : null,
          showPrepared ? h('option', {...unlocalized, value:preparedDisk}, preparedDisk) : null)), fastField);
      render(translate(fastInspected ? fastUsable.length ? '请确认要覆盖的磁盘。' : '未发现容量已核验的系统盘。'
        : '有多块盘时，先读取磁盘列表再选择。'), byId('fl-fast-disk-status'));
    }

    paintDestination('');
    paintFastDisk();
    return {
      destination:() => destination().value,
      restoreDestination(value: string) {
        restored = value;
        destination().value = value;
      },
      lockDestination(value: boolean) {
        if (locked !== value) { locked = value; paintDestination(destination().value); }
      },
      showDestinations(next: Disk[], hasInventory: boolean, norOnly: boolean, recovered?: string, physical?: string) {
        const previous = destination().value;
        stores = next; inspected = hasInventory;
        const desired = norOnly ? '' : previous || restored || recovered ||
          (inspected && stores.length === 1 ? diskId(stores[0]) : !inspected ? physical || '' : '');
        if (stores.length || inspected || norOnly) restored = '';
        paintDestination(stores.some(disk => diskId(disk) === desired && eligible(disk)) ? desired : '');
      },
      fastDisk:() => fastChoice,
      showFastDisks(disks: Disk[], usable: Disk[], inspected: boolean, manual: boolean, choice: string) {
        fastDisks = disks;
        fastUsable = usable;
        fastInspected = inspected;
        fastManual = manual;
        fastChoice = choice;
        preparedDisk = '';
        paintFastDisk();
      },
      restoreFastDisk(value: string) {
        preparedDisk = value;
        fastChoice = value || 'auto';
        paintFastDisk();
      },
      lockFastDisk(value: boolean) {
        if (fastLocked !== value) { fastLocked = value; paintFastDisk(); }
      },
      refreshFastDisk:paintFastDisk,
    };
  }

  interface PartitionEntry {
    key: string;
    storageId: string;
    partitionId: string;
    partitionName: string;
    name: string;
    accessibleName: string;
    size?: number;
    offset?: number;
    choices: {id: string; label: string}[];
    sourceName: string;
    current?: PayloadFacts;
    currentHashScope?: string;
    currentLabel: string;
  }
  interface PartitionSelection {checked: boolean; artifact: string}
  interface PartitionChoiceView extends PartitionEntry, PartitionSelection {
    replacement?: PayloadFacts;
    wholePackage: boolean;
    checkboxDisabled: boolean;
    pickerHidden: boolean;
    pickerDisabled: boolean;
    replacementEmpty: boolean;
    chooseDisabled: boolean;
    chooseFile?: () => void;
    select(checked: boolean): void;
    selectArtifact(id: string): void;
  }
  interface PartitionControls {
    busy: boolean; nor: boolean; selecting: boolean; wholePackage: boolean;
    payloads?: {storage?: string; partition?: string}[];
  }
  interface PartitionEditorOptions {
    controls(): PartitionControls;
    source(): {id: string; packaged: boolean} | undefined;
    matchesPreview(artifact: string, match: Metadata): boolean;
    beforeComparison(item: Metadata): PayloadComparison | null;
    change(): void;
    openFile?(row: PartitionEntry, current: () => boolean): void;
  }
  type PartitionArtifact = FlashImageArtifact;
  type PartitionCandidate = FlashPayloadCandidate;
  type PartitionLayout = Storage & {id: string};
  interface PartitionSnapshot {artifact?: {id?: string; sha256?: string}; partitions?: Partition[]}
  interface PartitionCatalogue {
    catalogue?: {selected?: boolean; partitions?: {name?: string; payload?: string}[]}[];
    payload_metadata?: Metadata[];
  }
  interface PartitionWorkspaceBoard {serial?: string; target_generation?: string; generation?: string}
  type PartitionWorkspaceTask = FlashTaskReceipt;
  interface PartitionWorkspaceOptions {
    view(): {
      board: PartitionWorkspaceBoard | null; sequence: number; task: PartitionWorkspaceTask | null;
      busy: boolean; mode: string; nor: boolean; confirmedTaskId: string;
      imageId: string; artifacts: PartitionArtifact[]; payloadCandidates: PartitionCandidate[];
      storages: PartitionLayout[]; packageInspection?: {storages: Storage[]} | null;
      catalogue?: PartitionCatalogue | null;
    };
    byId: EvidenceOptions['byId']; format: Bytes;
    awaitingSelection(task: PartitionWorkspaceTask): boolean;
    isPackage(item?: PartitionArtifact): boolean;
    sourceIdentity(): string; destination(): string;
    selectionChanged(): void;
    openImageStore?: FlashImageStoreOpen;
    select(artifact: PartitionArtifact, target: {storage: string; partition: string}): void;
    status(message: string): void;
  }

  function mountPartitionWorkspace(options: PartitionWorkspaceOptions) {
    const {byId, format, view, isPackage} = options;
    let preview: PartitionCatalogue | null | undefined;
    const source = () => {
      const {artifacts, imageId} = view();
      return artifacts.find(item => item.id === imageId);
    };
    const attachment = (board: PartitionWorkspaceBoard | null) => board?.target_generation || board?.generation;
    function controls(): PartitionControls {
      const {task, nor, packageInspection, confirmedTaskId, busy, catalogue, mode, payloadCandidates} = view();
      const active = !!task && ['queued', 'running'].includes(task.state);
      const selecting = active && options.awaitingSelection(task) && task.id !== confirmedTaskId && !task.flash?.selection_request;
      return {nor:nor && !packageInspection?.storages.some(item => item.physical_device), selecting,
        wholePackage:!!catalogue && mode === 'full', busy:busy || active && !selecting,
        payloads:catalogue ? payloadCandidates : undefined};
    }
    function beforeComparison(item: Metadata) {
      const {task} = view();
      const backup = task?.flash?.nor_after ? undefined : task?.flash?.nor_before?.artifact;
      const comparison = item.board_comparison;
      return backup?.id && backup.sha256 && comparison?.phase === 'before'
        && comparison.backup_id === backup.id && comparison.backup_sha256 === backup.sha256
        && comparison.size === item.content.size && comparison.expected_sha256 === item.sha256 ? comparison : null;
    }
    function openFile(row: PartitionEntry, currentRow: () => boolean) {
      const {board, sequence, task} = view();
      const generation = attachment(board), sourceKey = options.sourceIdentity(), disk = options.destination();
      options.openImageStore?.(item => {
        const current = view();
        if (current.board !== board || current.sequence !== sequence || current.task?.id !== task?.id
            || attachment(current.board) !== generation || options.sourceIdentity() !== sourceKey
            || options.destination() !== disk || !currentRow())
          throw new Error('当前设备或任务状态已变化，请重新选择。');
        const artifact = requireFlashImageArtifact(item);
        if (isPackage(artifact)) throw new Error('请选择直接写入该分区的文件；整包请在镜像来源中导入。');
        options.select(artifact, {storage:row.storageId, partition:row.partitionId});
        options.status('已选择分区文件；请预览写入范围。');
      }, {fileOnly:true, partition:row.partitionName, serial:board?.serial || ''});
    }
    const editor = mountPartitions(byId, format, {
      controls, beforeComparison,
      source() {
        const item = source();
        return item?.id ? {id:item.id, packaged:isPackage(item)} : undefined;
      },
      matchesPreview(id, match) {
        const artifact = view().artifacts.find(item => item.id === id);
        return !artifact || isPackage(artifact) || artifact.sha256 === match.sha256;
      },
      change:options.selectionChanged,
      openFile:options.openImageStore ? openFile : undefined
    });

    function choices(storage: string, partition: string) {
      const {artifacts, catalogue, payloadCandidates} = view();
      const selected = source(), packaged = !!selected && isPackage(selected);
      const byArtifact = new Map<string, {id: string; label: string}>();
      const add = (item: PartitionCandidate, mapped: boolean) => {
        const id = item.id || item.artifact_id;
        if (id && !byArtifact.has(id)) byArtifact.set(id, {id, label:mapped
          ? translate('匹配包内分区') + ' ' + partition + ' · ' + item.name
          : item.name + ' · ' + format(item.size)});
      };
      for (const artifact of artifacts) if (!isPackage(artifact)) add(artifact, false);
      if (packaged && (!catalogue || payloadCandidates.some(item => item.storage === storage && item.partition === partition)))
        add(selected, !!catalogue);
      // Prepared candidates are bound to the executor's partition map.
      for (const candidate of payloadCandidates) {
        if ((candidate.storage && candidate.storage !== storage) || (candidate.partition && candidate.partition !== partition)) continue;
        const known = artifacts.find(item => item.id === (candidate.id || candidate.artifact_id));
        if (known && isPackage(known)) {
          if (!packaged || selected.id === known.id) add(known, true);
        } else add(known || candidate, !!(candidate.storage && candidate.partition));
      }
      return Array.from(byArtifact.values());
    }
    function paint() { editor.paint(preview?.payload_metadata); }
    function clear() {
      editor.replace([]);
      preview = null;
      editor.layout([], '分区选择范围');
      paint();
    }
    function show() {
      const {storages, task, catalogue, packageInspection, nor, mode} = view();
      const after = task?.flash?.nor_after, existing = after || task?.flash?.nor_before;
      const diskView = storages.some(item => item.physical_device);
      byId('fl-current-heading').textContent = after && !diskView ? '写后回读内容' : '板上现有内容';
      editor.layout(storages, packageInspection && mode === 'full' ? '整包拟写入布局' : '分区选择范围');
      preview = null;
      const members = catalogue?.catalogue?.filter(table => table.selected).flatMap(table => table.partitions || []) || [];
      editor.replace(storages.flatMap(storage => {
        const storageName = storage.capacity_source === 'spacemit-ram-v1' ? 'NOR' : storage.label || storage.name || storage.id;
        const prefix = nor && storages.length === 1 ? '' : storageName + ' / ';
        const snapshot = storage.physical_device
          ? task?.flash?.storage_inventory?.storages?.find(disk => disk.id === storage.physical_device) : existing;
        return (storage.partitions || []).flatMap(partition => {
          const name = partition.name || partition.id, partitionId = partition.id || partition.name;
          if (!name || !partitionId) return [];
          const old = snapshot?.partitions?.find(part => part.name === name);
          const member = members.find(part => part.name === partitionId && part.payload);
          return [{key:JSON.stringify([storage.physical_device || storage.id, storage.id, partitionId]),
            storageId:storage.id, partitionId, partitionName:name, name:prefix + name, accessibleName:storageName + ' / ' + name,
            size:partition.size, offset:partition.offset, current:old?.content,
            currentHashScope:existing && !storage.physical_device ? 'partition' : undefined,
            currentLabel:translate(after && !storage.physical_device ? '写后回读内容' : '板上现有内容'),
            sourceName:member?.payload || '本次不写入', choices:choices(storage.id, partitionId)}];
        });
      }));
      paint();
    }
    return {editor, beforeComparison, show, clear, paint,
      showPreview(value: PartitionCatalogue | null) { preview = value || view().catalogue; paint(); }};
  }
  function PartitionChoice({row, format}: {row: PartitionChoiceView; format: Bytes}) {
    const size = (row.size === undefined ? '—' : format(row.size)) +
      (row.offset === undefined ? '' : ' · ' + translate('偏移') + ' ' + row.offset);
    return h('div', {class:'fl-partition', 'data-storage-id':row.storageId, 'data-partition-id':row.partitionId},
      h('label', null,
        h('input', {type:'checkbox', 'aria-label':row.accessibleName, hidden:row.wholePackage,
          checked:row.checked, disabled:row.checkboxDisabled,
          onChange:(event: import('preact').TargetedEvent<HTMLInputElement>) => row.select(event.currentTarget.checked)}),
        h('span', unlocalized, row.name, h('small', unlocalized, size))),
      h('div', {class:'fl-content', 'data-label':row.currentLabel},
        payloadFacts(row.current, format, '尚未读取', true, row.currentHashScope)),
      h('div', {class:'fl-content', 'data-label':translate('将写入的文件'), 'data-empty':row.replacementEmpty ? 'true' : ''},
        h('select', {'aria-label':translate('替换文件') + ' · ' + row.partitionName, hidden:row.pickerHidden,
          disabled:row.pickerDisabled, value:row.artifact,
          onChange:(event: import('preact').TargetedEvent<HTMLSelectElement>) => row.selectArtifact(event.currentTarget.value)},
          h('option', {value:''}, '选择分区内容'),
          row.choices.map(({id, label}) => h('option', {...unlocalized, key:id, value:id}, label))),
        h('div', {class:'fl-partition-payload'}, row.replacement ? payloadFacts(row.replacement, format) : null),
        h('strong', {...unlocalized, class:'fl-partition-source', hidden:!row.wholePackage}, row.sourceName),
        row.chooseFile ? h('button', {type:'button', class:'fl-choose-file', hidden:row.wholePackage,
          onClick:row.chooseFile, disabled:row.chooseDisabled}, '从商店选择文件') : null));
  }

  function mountPartitions(byId: EvidenceOptions['byId'], format: Bytes, editor: PartitionEditorOptions) {
    const tools = byId('fl-partition-tools');
    tools.textContent = '';
    let entries: PartitionEntry[] = [], selections = new Map<string, PartitionSelection>();
    const empty = {checked:false, artifact:''};
    const selected = (row: PartitionEntry) => selections.get(row.key) || empty;
    const offers = (row: PartitionEntry, id: string) => row.choices.some(choice => choice.id === id);
    const locked = (state: PartitionControls) => state.busy || state.nor && !state.selecting;
    function mapped(row: PartitionEntry, state: PartitionControls) {
      return !state.payloads || state.payloads.some(item => item.storage === row.storageId && item.partition === row.partitionId);
    }
    function samePartition(row: PartitionEntry, other: PartitionEntry) {
      return row.key === other.key && (row.offset === undefined || other.offset === undefined || row.offset === other.offset)
        && (row.size === undefined || other.size === undefined || row.size === other.size);
    }

    function toggle(row: PartitionEntry, checked: boolean) {
      const state = editor.controls();
      if (state.wholePackage || locked(state) || !entries.includes(row) || !mapped(row, state)) return;
      let {artifact} = selected(row);
      if (checked && !artifact) {
        const source = editor.source();
        if (source && offers(row, source.id) && (source.packaged || !entries.some(other => other !== row && selected(other).checked))) artifact = source.id;
      }
      selections.set(row.key, {checked, artifact}); editor.change();
    }

    function selectArtifact(row: PartitionEntry, artifact: string) {
      const state = editor.controls(), {checked} = selected(row);
      if (!entries.includes(row) || state.wholePackage || state.busy || state.nor && (!state.selecting || !checked)
        || artifact && !offers(row, artifact)) return;
      selections.set(row.key, {checked, artifact}); editor.change();
    }

    function toggleAll(checked: boolean) {
      const state = editor.controls(), source = editor.source();
      if (state.wholePackage || locked(state) || !entries.some(row => mapped(row, state))) return;
      for (const row of entries) {
        if (!mapped(row, state)) continue;
        let {artifact} = selected(row);
        if (checked && !artifact && source?.packaged && offers(row, source.id)) artifact = source.id;
        selections.set(row.key, {checked, artifact});
      }
      editor.change();
    }

    function chooseFile(row: PartitionEntry) {
      const available = () => { const state = editor.controls(); return !state.wholePackage && !locked(state); };
      if (entries.includes(row) && available()) editor.openFile?.(row, () => entries.some(entry => samePartition(row, entry)) && available());
    }

    function paint(metadata: Metadata[] = []) {
      const state = editor.controls(), selectable = entries.filter(row => mapped(row, state));
      const all = selectable.length > 0 && selectable.every(row => selected(row).checked);
      tools.hidden = state.wholePackage;
      render(h('label', null,
        h('input', {id:'fl-all-partitions', type:'checkbox', checked:all,
          indeterminate:!all && selectable.some(row => selected(row).checked), disabled:locked(state) || !selectable.length,
          onChange:(event: import('preact').TargetedEvent<HTMLInputElement>) => toggleAll(event.currentTarget.checked)}),
        h('span', {id:'fl-all-label'}, translate(state.nor ? '全选 NOR 分区' : '全选分区'))), tools);
      render(entries.map(row => {
        const selection = selected(row);
        const match = metadata.find(item => item.storage === row.storageId && item.partition === row.partitionId);
        const content = match?.content && (selection.checked || state.wholePackage) && editor.matchesPreview(selection.artifact, match)
          ? match.content : undefined;
        const comparison = match && content && editor.beforeComparison(match);
        const view: PartitionChoiceView = {...row, ...selection, wholePackage:state.wholePackage, replacement:content,
          current:comparison && row.current ? {...row.current, payload_comparison:comparison} : row.current,
          checkboxDisabled:locked(state) || !mapped(row, state), pickerHidden:state.wholePackage || state.nor && !selection.checked,
          pickerDisabled:state.busy || state.nor && (!state.selecting || !selection.checked),
          replacementEmpty:state.nor && !selection.checked && !editor.openFile, chooseDisabled:locked(state),
          chooseFile:editor.openFile ? () => chooseFile(row) : undefined,
          select:checked => toggle(row, checked), selectArtifact:id => selectArtifact(row, id)};
        return h(PartitionChoice, {key:row.key, row:view, format});
      }), byId('fl-partitions'));
    }
    return {
      paint,
      get count() { return entries.length; },
      replace(next: PartitionEntry[]) {
        const prior = new Map(entries.map(row => [row.key, row]));
        const retained = new Map<string, PartitionSelection>();
        for (const row of next) {
          const previous = selections.get(row.key);
          const old = prior.get(row.key);
          if (previous && old && samePartition(row, old)) {
            retained.set(row.key, {checked:previous.checked, artifact:offers(row, previous.artifact) ? previous.artifact : ''});
          }
        }
        entries = next; selections = retained;
      },
      chosen() {
        return entries.filter(row => selected(row).checked).map(row => ({storage:row.storageId, partition:row.partitionId, artifact_id:selected(row).artifact}));
      },
      assign(id: string, packaged: boolean, target?: {storage: string; partition: string}) {
        const rows = target ? entries.filter(row => row.storageId === target.storage && row.partitionId === target.partition)
          : entries.filter(row => selected(row).checked);
        if (target && !rows.length) throw new Error('当前设备或任务状态已变化，请重新选择。');
        if (packaged || rows.length === 1) {
          for (const row of rows) if (offers(row, id)) selections.set(row.key, {checked:true, artifact:id});
        }
      },
      layout(storages: Storage[], title: string) {
        render(storages.map((storage, index) => {
          const view = mapModel(storage, [], [], title);
          return view ? h('div', {key:storage.id ?? index, class:mapClass(view.review)}, mapBody(view, format)) : null;
        }), byId('fl-current-layout'));
      },
    };
  }

  interface Projection {
    key: string;
    title: string;
    medium?: 'Firmware' | 'OS';
    scope?: MapView | null;
    source?: string;
    tableAction?: string;
    status?: string;
    versions?: string;
    changes?: string[][];
    erased?: string[];
    preserved?: string[];
    warnings?: string[];
  }
  interface WriteGroup {storage: Storage; writes: Write[]; erases: EraseRange[]}
  const riskMessages: Record<string, ['Firmware' | 'OS', string]> = {
    'NOR 使用预备刷机环境的标准分区映射；映射仅在内存中建立，请核对分区偏移与板卡固件布局。':['Firmware','按加载器的临时映射定位 NOR 分区，请核对偏移。'],
    '本次不写分区表；擦除风险限定在所选 NOR 分区内。':['Firmware','仅擦除所选 NOR 分区。'],
    'NOR 固件恢复将建立包内 MTD 分区映射，并擦除 env；不能保留原环境设置。':['Firmware','将清除 env 中的原设置。'],
    '下载固件只提供 MTD 容量，未独立报告 NOR/NAND 类型；请核对当前板卡使用 NOR，不能用于 NAND。':['Firmware','请确认板卡使用 NOR。'],
    '擦除风险范围按整片 MTD 保守列出；不宣称只影响载荷字节。':['Firmware','擦除可能涉及整片 NOR。'],
    '将覆盖目标系统盘的 GPT，旧分区可能无法访问。确认新分区表后再写入包内系统分区。':['OS','覆盖 GPT 后，原分区可能无法访问。'],
  };
  const skipECNote = '本计划仅恢复 NOR 固件；包内可选 EC 升级不执行。';

  function diskTitle(id?: string) {
    const types: Record<string, string> = {nvme:'SSD / NVMe', scsi:'UFS / SCSI', mmc:'eMMC / SD', usb:'USB'};
    return [types[(id || '').split(':')[0]] || translate('系统盘'), id].filter(Boolean).join(' · ');
  }
  function partitionName(write: Write) { return write.partition || write.target || write.partition_id || '完整磁盘'; }
  function writeMetadata(value: FlashPlan, write: Write) {
    const matches = (value.payload_metadata || []).filter(item =>
      item.content && (item.partition || '') === (write.partition || '') &&
      (item.storage === (write.storage || write.storage_id) || write.component === 'Firmware' && item.storage === 'active') &&
      (!item.sha256 || item.sha256 === write.sha256));
    return matches.length === 1 ? matches[0] : null;
  }
  function preservedPartitions(storage: Storage, changed: Write[], erases: EraseRange[]) {
    const preserved: string[] = [], erased: string[] = [];
    for (const part of storage.partitions || []) {
      const {name, offset, size} = part;
      if (offset === undefined || size === undefined || !Number.isSafeInteger(offset) || size <= 0
          || !name || changed.some(write => partitionName(write) === name)) continue;
      const overlaps = (from: number, length: number) => from < offset + size && from + length > offset;
      if (erases.some(range => overlaps(range.offset, range.size))) erased.push(name);
      else if (changed.every(write => {
        const length = write.write_size || write.size;
        return write.offset !== undefined && Number.isSafeInteger(write.offset) &&
          length !== undefined && length > 0 && !overlaps(write.offset, length);
      })) preserved.push(name);
    }
    return {preserved, erased};
  }
  function writeScope(value: FlashPlan, context: ReviewContext, format: Bytes) {
    const groups = new Map<string, WriteGroup>();
    function group(id: string | undefined, component?: string) {
      const key = (component || '') + '/' + id;
      let entry = groups.get(key);
      if (!entry) {
        entry = {storage:{id, component, label:[component, id].filter(Boolean).join(' · ')}, writes:[], erases:[]};
        groups.set(key, entry);
      }
      return entry;
    }
    for (const storage of value.storage_layouts || []) group(storage.id, storage.component).storage = storage;
    for (const write of value.writes || []) group(write.storage || write.storage_id, write.component).writes.push(write);
    for (const range of value.erase_ranges || []) group(range.storage, range.component).erases.push(range);

    const observed = context.observed;
    const inventory = observed.storage_inventory || context.inventory;
    const writtenDisks = new Set<string>(), projections: Projection[] = [];
    const formats = (value.catalogue || []).filter(table => table.selected).map(table => table.format);
    let touchesNOR = false, touchesDisk = false;
    for (const [key, {storage, writes, erases}] of groups) {
      if (!writes.length && !erases.length) continue;
      const layout = writes.find(write => write.kind === 'layout');
      const replace = !!layout || !!value.write_layout && groups.size === 1;
      // A replaced table does not describe the future layout of that medium.
      const after = replace ? {...storage, partitions:[]} : storage;
      const disk = storage.physical_device || (/^(scsi|mmc|nvme|usb):[0-9]+$/.test(storage.id || '') ? storage.id : value.physical_storage);
      const isNOR = storage.component === 'Firmware' || storage.id === 'NOR' || layout?.target === 'mtd'
        || !disk && (storage.capacity_source === 'spacemit-ram-v1'
          || groups.size === 1 && formats.includes('mtd') && !formats.includes('gpt'));
      const isDisk = storage.component === 'OS' || !!disk || layout?.target === 'gpt'
        || groups.size === 1 && formats.includes('gpt');
      let title = storage.id === 'active' ? translate('目标介质') : storage.label || storage.id || '';
      if (isNOR) { title = 'NOR'; touchesNOR = true; }
      else if (isDisk) { title = diskTitle(disk); touchesDisk = true; if (disk) writtenDisks.add(disk); }
      let oldDisk: Storage | undefined = inventory?.storages?.find(item => item.id === disk);
      if (!oldDisk && isDisk && !isNOR) oldDisk = context.capabilities?.storages?.find(item =>
        ['gpt-header', 'primary-gpt-header'].includes(item.capacity_source || '') &&
        (disk ? item.id === disk || item.physical_device === disk : item.id === storage.id));
      const before = isNOR ? observed.nor_before : oldDisk;
      if (replace && oldDisk && !isNOR && !after.size) {
        after.size = oldDisk.size;
        after.capacity_verified = oldDisk.capacity_verified === true;
      }
      const component = value.components?.find(item => item.label === storage.component ||
        !storage.component && item.label === (isNOR ? 'Firmware' : isDisk ? 'OS' : ''));
      const source = component && [component.name, isNOR && value.firmware_table].filter(Boolean).join(' · ');
      const action = isNOR ? '按包内布局建立 NOR 映射' : isDisk ? '重写 GPT 分区表' : '重写分区表';
      const scope = mapModel(after, writes, erases, title, {replace, before, source, tableAction:action});
      const changed = writes.filter(write => write.kind !== 'layout');
      const changes = changed.map(write => {
        const name = partitionName(write), next = writeMetadata(value, write);
        const from = before?.partitions?.find(item => item.name === name)?.content?.version;
        const to = next?.content.version;
        const existing = replace ? undefined : storage.partitions?.find(item => item.name === name);
        const capacity = write.capacity || existing?.size;
        return [name, capacity === -1 ? translate('磁盘剩余空间') : capacity && capacity > 0 ? format(capacity) : '—',
          sizeFact(format, write.write_size || write.size || write.bytes), to && from && from !== to ? from + ' → ' + to : to || '—'];
      });
      projections.push({key:'write/' + key, title, medium:isNOR ? 'Firmware' : isDisk ? 'OS' : undefined,
        scope, source, tableAction:replace ? action : undefined, changes,
        ...(replace ? {} : preservedPartitions(storage, changed, erases))});
    }
    const ec = value.ec, installed = inventory?.ec;
    if (ec || value.skip_ec || installed?.state === 'ready') {
      const status = value.skip_ec || !ec ? '本次保留' : ec.state === 'selected' ? '将更新'
        : ec.state === 'not-applicable' ? '板型不适用，本次跳过' : '等待核对板型';
      const versions = [installed?.version && translate('当前版本') + ' · ' + installed.version,
        ec?.version_text && translate('包内版本') + ' · ' + ec.version_text].filter(Boolean).join('　');
      projections.push({key:'retained/ec', title:'EC · ' + translate('控制器固件'), status, versions});
    }
    const disks = inventory?.storages || [];
    if (writtenDisks.size || touchesNOR && !touchesDisk) {
      for (const disk of disks) if (disk.id && !writtenDisks.has(disk.id))
        projections.push({key:'retained/' + disk.id, title:diskTitle(disk.id), status:'本次保留'});
    }
    if (touchesDisk && !touchesNOR && groups.size === 1)
      projections.push({key:'retained/nor', title:'NOR', status:'本次保留'});
    if (touchesNOR && !touchesDisk && groups.size === 1 && !disks.length)
      projections.push({key:'retained/system', title:translate('系统盘'), status:'本次保留'});

    const outside: string[] = [], details: string[] = [];
    const byMedium = new Map(projections.filter(item => item.medium).map(item => [item.medium, item]));
    for (const warning of new Set(value.warnings || [])) {
      const prefix = /^(Firmware|OS):\s*/.exec(warning);
      const text = prefix ? warning.slice(prefix[0].length) : warning;
      if (text === skipECNote) { details.push(text); continue; }
      const note = riskMessages[text], region = byMedium.get((prefix?.[1] as Projection['medium']) || note?.[0]);
      const message = note?.[1] || (region ? text : warning);
      if (region) (region.warnings ||= []).push(message);
      else outside.push(message);
    }
    return {projections, outside, details};
  }
  function projectionView(item: Projection, format: Bytes) {
    const header = item.status ? h('div', {class:'fl-map-heading'}, h('strong', null, item.title), h('span', null, item.status))
      : item.scope ? h('div', {class:mapClass(true)}, mapBody(item.scope, format))
      : h(Fragment, null, h('h4', null, item.title),
        item.source ? h('small', {class:'fl-map-source'}, item.source) : null,
        item.tableAction ? h('p', null, item.tableAction) : null);
    return h('section', {key:item.key, class:'fl-projection'}, header,
      item.versions ? h('small', {class:'fl-map-source'}, item.versions) : null,
      item.changes?.length ? h('table', {class:'fl-scope-table', 'data-compact':'true'}, h('tbody', null,
        h('tr', null, ['分区','分区容量','写入量','写入版本'].map(label => h('th', {key:label}, label))),
        item.changes.map((cells, index) => h('tr', {key:index},
          cells.map((value, col) => h('td', {...unlocalized, key:col}, value)))))) : null,
      item.erased?.length ? h('p', null, translate('涉及擦除') + ' · ' + item.erased.join('、')) : null,
      item.preserved?.length ? h('p', null, translate('保留') + ' · ' + item.preserved.join('、')) : null,
      item.warnings?.map(warning => h('p', {key:warning, class:'fl-risk-summary'}, warning)));
  }

  function writeDetails(value: FlashPlan, context: ReviewContext, format: Bytes, notes: string[]) {
    const writes = value.writes || [], erases = value.erase_ranges || [];
    const showRanges = value.confirm_after_prepare === true || erases.length > 0;
    const compact = context.nor && new Set(writes.map(write => write.storage || write.storage_id)).size === 1;
    const columns = compact ? ['分区', '写入字节'] : ['存储', '分区或范围', '写入字节'];
    if (showRanges) columns.push('偏移 / 容量');
    if (!compact) columns.push('写入范围 SHA-256');
    function extraRow(content: Child, className?: string) {
      return h('tr', null, h('td', {colSpan:columns.length, class:className}, content));
    }
    const rows = writes.map((write, index) => {
      const cells = [partitionName(write), format(write.write_size || write.size || write.bytes || 0)];
      if (!compact) cells.unshift((write.component ? write.component + ' · ' : '') + (write.storage || write.storage_id || '未知'));
      if (showRanges) cells.push(write.kind === 'layout' ? translate(write.target === 'gpt' ? '覆盖系统盘 GPT' : 'MTD 映射 / env 擦除')
        : (write.offset === undefined ? '未知' : write.offset) + ' / ' + (write.capacity === -1 ? translate('磁盘剩余空间') : format(write.capacity || 0)));
      if (!compact) cells.push(write.write_sha256 || write.sha256 || '未知');
      const found = writeMetadata(value, write);
      const facts = found ? payloadFacts({...found.content, sha256:'', payload_comparison:context.beforeComparison(found) || undefined}, format, '', true) : null;
      const padding = write.write_size && write.size !== undefined && write.write_size > write.size
        ? '载荷 ' + write.size + ' 字节，扇区尾部补零 ' + (write.write_size - write.size) + ' 字节' : '';
      const alternate = !compact && write.write_sha256 && write.sha256 && write.write_sha256 !== write.sha256;
      return h(Fragment, {key:index}, h('tr', null, cells.map((cell, col) => h('td', {key:col}, cell))),
        facts ? extraRow(facts, 'fl-content fl-write-content') : null,
        padding ? extraRow(padding) : null, alternate ? extraRow('载荷 SHA-256: ' + write.sha256) : null);
    });
    return h('details', {class:'fl-details'}, h('summary', null, '逐项写入明细'),
      h('table', {'data-compact':String(compact)}, h('tbody', null, h('tr', null, columns.map(label => h('th', {key:label}, label))), rows)),
      compact ? writes.map((write, index) => h(Fragment, {key:index},
        h('p', unlocalized, (write.partition || write.target) + ' · ' + translate('写入范围 SHA-256')),
        h('small', {class:'fl-hash'}, write.write_sha256 || write.sha256 || '未知'),
        write.write_sha256 && write.sha256 && write.write_sha256 !== write.sha256
          ? h('p', unlocalized, '载荷 SHA-256: ' + write.sha256) : null)) : null,
      erases.length ? h(Fragment, null, h('strong', null, '擦除风险范围（保守上限）'),
        erases.map((range, index) => h('p', {...unlocalized, key:index}, range.storage + ' · ' + range.offset + ' + ' + format(range.size)))) : null,
      notes.map(note => h('small', {key:note}, note)));
  }
  function PlanReview({value, context, format}: {value: FlashPlan; context: ReviewContext; format: Bytes}) {
    const scope = writeScope(value, context, format);
    const sources: Record<string, string> = {builtin:'DeckLab 内置', image:'镜像自带'};
    const source = sources[value.loader_source || ''];
    return h(Fragment, null,
      !value.writes?.length ? value.components?.map(component => h('p', {...unlocalized, key:component.label}, component.label + ' · ' + component.name)) : null,
      value.ram_loaders?.length ? h('details', {class:'fl-details'}, h('summary', unlocalized,
        translate('临时刷机环境（仅内存）') + (source ? ' · ' + translate(source) : '')),
        value.ram_loaders.map(loader => h('p', {...unlocalized, key:loader.name},
          loader.name + ' · ' + format(loader.size) + ' · SHA-256 ' + loader.sha256))) : null,
      context.prepareOnly ? h('p', null, '此步骤不写入存储。') : null,
      scope.projections.map(item => projectionView(item, format)),
      writeDetails(value, context, format, scope.details),
      scope.outside.map(warning => h('p', {key:warning, class:'fl-risk-summary'}, warning)));
  }
  function mountReview(host: HTMLElement, format: Bytes) {
    let available = false;
    return {
      show(value: FlashPlan, context: ReviewContext) {
        render(h(PlanReview, {key:value.id || value.plan_id, value, context, format}), host);
        available = true;
      },
      reset() { render(null, host); available = false; },
      available() { return available; },
      imageMap(partitions: Partition[], payloads: Write[], title: string) {
        const view = mapModel({partitions}, payloads, [], title, {image:true});
        return view ? h('div', {class:mapClass(view.review)}, mapBody(view, format)) : null;
      },
      imagePayload(content: PayloadFacts) { return payloadFacts(content, format, '', true); },
      appendStorageMap(parent: HTMLElement, storage: Storage, writes: Write[], erases: EraseRange[], title: string, options?: MapReview) {
        appendStorageMap(parent, storage, writes, erases, title, format, options);
      },
      showPayload(parent: HTMLElement, content: PayloadFacts | undefined, fallback?: string, omitSize?: boolean, scope?: string) {
        render(payloadFacts(content, format, fallback, omitSize, scope), parent);
      },
      clearPayload(parent: HTMLElement) { render(null, parent); },
    };
  }

  return {mount, mountReview, mountReadout, mountSelectors, mountPartitions, mountPartitionWorkspace};
})(window);
