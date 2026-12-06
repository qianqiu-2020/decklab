/* Read-only projections of a flash task, its archive stream and its preparation stages. */
export interface FlashTransferView {visible: boolean; canCancel: boolean; cancelling: boolean}

export const deckLabFlashProgress = (function (browser: Window) {
  'use strict';

  const {h, render, Fragment} = browser.preact;
  const translate = (label: string) => browser.DeckLabI18n?.translate(label) ?? label;
  const mib = 1024 ** 2;
  type Bytes = (amount: number) => string;
  type Sample = {phase: string; done: number; total: number; time: number};
  interface Counter {
    phase?: string; partition?: string; done?: number; total?: number; bytes_per_second?: number; step_started_ms?: number;
  }
  interface Counters {read?: Counter; write?: Counter}
  interface Progress extends Counter {
    stream?: Counters; component?: string; storage?: string; partition_total?: number; partition_done?: number;
  }
  interface Write {
    component?: string; storage?: string; partition?: string; target?: string; kind?: string; size?: number; write_size?: number;
  }
  interface Plan {
    catalogue?: {selected?: boolean; format?: string}[]; writes?: Write[];
    storage_layouts?: {id?: string; component?: string; physical_device?: string; capacity_source?: string}[];
    physical_storage?: string; target_storage?: string; skip_ec?: boolean; ec?: {state?: string};
  }
  interface Task {id: string; state: string; flash?: {operation?: string; plan?: Plan}; progress?: Progress}
  interface Device {link?: number; configuration?: {tuning?: {write_bps?: number}; system_disk?: string}}
  interface Stage {
    medium: 'ec' | 'nor' | 'disk' | ''; name?: string; seconds: number; storage?: string; disk?: string;
    component?: string; target?: string; layout?: boolean; size: number;
  }
  interface Timing {id: string; rates: Map<string, number>; index: number; started: number; count: number}
  const phaseLabels: Record<string, string> = {
    'checking-upload':'核对上传文件 SHA-256', 'checking-image-sha256':'核对镜像 SHA-256',
    'expanding-image':'解压镜像（压缩包读取）', 'checking-payloads':'核对包内载荷', 'checking-layout':'核对现场布局',
    'reading-payload-metadata':'读取分区文件系统信息', 'sealing-preview':'DeckLab 保存预览',
    'reading-nor':'读取整片 NOR', 'checking-nor-baseline':'检查备份后板上内容是否变化',
    'checking-image':'核对写入计划与载荷', verifying:'回读校验', 'verifying-nor':'回读整片 NOR 并校验',
    'verifying-system':'回读所选系统盘分区', writing:'整体写入', resetting:'刷写完成，正在复位', 'preparing-loader':'加载临时刷机器',
    prepare:'准备临时刷机器', calibrating:'实测刷写参数', 'awaiting-selection':'等候核对写入范围', 'writing-nor':'写入 NOR',
    'streaming-image':'压缩包读取', 'reading-zip-directory':'读取 ZIP 目录', 'reading-archive-checksum':'读取镜像摘要',
    'writing-gpt':'写入系统盘分区表', 'image-ready':'镜像已准备', 'ramboot-identify':'核对板型与内存', 'ramboot-prepare':'准备临时内存镜像',
    'ramboot-transfer':'传送并核验内存载荷', 'ramboot-handoff':'交接给临时系统', 'reading-system-layout':'读取系统盘分区表',
    'reading-system-metadata':'读取系统盘版本信息',
    'boot-priority-pending':'等待核对板卡与启动介质', 'writing-boot-priority':'正在保存 EEPROM…',
    'boot-priority-completed':'已回读校验，下次启动生效。', 'boot-priority-recovery':'启动介质修改结果待确认',
    'boot-priority-cancelled':'已取消启动介质修改', 'boot-priority-failed':'启动介质修改失败',
  };
  const stepLabels: Record<string, string> = {
    pending:'等待', running:'进行中', completed:'完成', skipped:'无需执行', failed:'未完成',
  };

  function norSeconds(bytes: number) {
    // K3 erase time is approximately 50 ms per 4 KiB sector, plus transfer and write.
    return 1 + Math.ceil(bytes / 4096) * .05 + bytes / mib;
  }
  function duration(value: number) {
    const seconds = Math.ceil(value), minutes = Math.floor(seconds / 60), rest = seconds % 60;
    return minutes ? minutes + ' ' + translate('分钟') + (rest ? ' ' + rest + ' ' + translate('秒') : '')
      : seconds + ' ' + translate('秒');
  }
  function roundedDuration(seconds: number) {
    return seconds < 60 ? seconds + ' ' + translate('秒') : Math.ceil(seconds / 60) + ' ' + translate('分钟');
  }
  function stagesOf(plan: Plan): Stage[] {
    const tables = (plan.catalogue || []).filter(t => t.selected);
    const gpt = tables.some(t => t.format === 'gpt'), norOnly = !gpt && tables.some(t => t.format === 'mtd');
    const stages: Stage[] = (plan.writes || []).map(write => {
      const layout = plan.storage_layouts?.find(s => s.id === write.storage && (!s.component || s.component === write.component));
      const disk = layout?.physical_device || plan.physical_storage || plan.target_storage;
      const nor = write.component !== 'OS' && (write.component === 'Firmware' || write.storage === 'NOR'
        || write.target === 'mtd' || layout?.capacity_source === 'spacemit-ram-v1' || norOnly);
      const system = write.component === 'OS' || disk || write.target === 'gpt' || gpt || /^(nvme|scsi|mmc|usb):\d+$/.test(write.storage || '');
      return {medium:nor ? 'nor' : system ? 'disk' : '', disk, storage:write.storage, component:write.component || '',
        name:write.partition || write.target, target:write.target, layout:write.kind === 'layout', size:write.size || 0,
        seconds:write.kind === 'layout' ? 2 : norSeconds(write.write_size || write.size || 0)};
    });
    if (!plan.skip_ec && plan.ec?.state === 'selected') stages.unshift({medium:'ec', name:'EC', seconds:20, size:0});
    return stages;
  }
  function remaining(sample: Sample | null, done: number, total: number, now: number) {
    if (!sample || now - sample.time < 3000 || done <= sample.done || total <= done) return '';
    return ' · ' + translate('预计剩余') + ' ' + roundedDuration(Math.ceil((total - done) * (now - sample.time) / (1000 * (done - sample.done))));
  }
  function sampleFor(last: Sample | null, phase: string, done: number, total: number, time: number): Sample {
    return !last || last.phase !== phase || done < last.done || total !== last.total ? {phase, done, total, time} : last;
  }
  function writeTiming(task: Task, report: Progress, now: number, device: Device, timing: Timing) {
    const stages = stagesOf(task.flash?.plan || {});
    const index = stages.findIndex(step => step.medium === 'ec' ? report.storage === 'EC' && report.partition === 'EC'
      : step.component === (report.component || '') && (step.name === report.partition || step.target === report.partition)
        && (step.storage === report.storage || report.storage === 'active'));
    if (index < 0) return;
    if (timing.index !== index) { timing.index = index; timing.started = now; timing.count = -1; }
    const step = stages[index];
    const elapsed = Math.max(0, now - (report.step_started_ms || timing.started)) / 1000;
    const size = report.partition_total || step.size, done = Number(report.partition_done) || 0;
    const confirmed = size > 0 && done >= size, firmware = step.medium === 'ec' || step.medium === 'nor';
    const measured = report.bytes_per_second || 0;
    if (step.medium === 'disk' && done !== timing.count && elapsed >= 2 && done >= mib && measured > 0) {
      timing.count = done;
      const key = step.disk || step.storage || '', last = timing.rates.get(key);
      timing.rates.set(key, last ? (last + measured) / 2 : measured);
    }
    function estimate(stage: Stage, left: number) {
      if (stage.medium !== 'disk' || stage.layout) return stage.seconds;
      const measured = timing.rates.get(stage.disk || stage.storage || '');
      const link = device.link;
      let rate = measured || (link && link >= 4 ? 100 : link && link < 3 ? 1 : 24) * mib;
      const calibrated = device.configuration?.tuning?.write_bps || 0;
      if (!measured && calibrated > 0 && stage.disk && device.configuration?.system_disk === stage.disk) rate = Math.min(rate, calibrated);
      return left / rate;
    }
    const overdue = firmware && !confirmed && elapsed >= step.seconds;
    const rest = stages.slice(index);
    let eta = '';
    if (!overdue && rest.every(stage => stage.medium)) {
      const current = confirmed ? 0 : firmware ? step.seconds - elapsed : estimate(step, Math.max(0, size - done));
      const seconds = rest.slice(1).reduce((sum, stage) => sum + estimate(stage, stage.size), current);
      if (seconds > 0) eta = ' · ' + translate('预计剩余写入时间') + ' ' + duration(seconds);
    }
    return {stages, index, elapsed, confirmed, firmware, overdue, eta};
  }
  type WriteEstimate = NonNullable<ReturnType<typeof writeTiming>>;
  function FirmwareSteps({estimate}: {estimate: WriteEstimate}) {
    return h(Fragment, null, estimate.stages.map((stage, i) => {
      if (stage.medium !== 'ec' && (stage.medium !== 'nor' || stage.layout)) return null;
      const state = i < estimate.index || (i === estimate.index && estimate.confirmed) ? 'completed' : i === estimate.index ? 'running' : 'pending';
      const name = stage.name || stage.target;
      return h('li', {key:i, 'data-state':state, 'aria-current':state === 'running' ? 'step' : undefined,
        'aria-label':name + ' · ' + translate({completed:'已完成', running:'进行中', pending:'等待开始'}[state])}, name);
    }));
  }
  interface Meter {title: string; count: string; max: number; value?: number}
  function Partition({meter}: {meter: Meter}) {
    return h(Fragment, null, h('div', {class:'fl-progress-heading'},
      h('strong', {id:'fl-write-target'}, meter.title), h('span', {id:'fl-write-count'}, meter.count)),
      h('progress', {id:'fl-partition-progress', max:meter.max, value:meter.value, 'aria-label':'当前分区写入进度',
        'aria-valuetext':meter.title + ' · ' + meter.count}));
  }
  function archiveMeter(part: Counter | undefined, format: Bytes) {
    const size = Math.max(0, part?.total || 0), done = part?.done || 0;
    const count = !part ? translate('等待开始') : size || done
      ? format(done) + (size ? ' / ' + format(size) + ' · ' + Math.floor(Math.min(done, size) / size * 100) + '%' : '')
      : translate('进行中');
    return {max:size || 1, value:size ? Math.min(done, size) : part ? undefined : 0, count};
  }
  function Stream({counters, format, now}: {counters: Counters; format: Bytes; now: number}) {
    const write = counters.write;
    const writeSize = write?.total || 0, written = write?.done || 0;
    const name = write?.phase === 'writing-gpt' ? translate('写入系统盘分区表')
      : translate(write?.phase === 'writing-nor' ? '写入 NOR' : '当前分区写入') + (write?.partition ? ' · ' + write.partition : '');
    let rateText = '';
    if (write && writeSize > 0 && written < writeSize) {
      if (write.phase === 'writing-nor') {
        const elapsed = write.step_started_ms ? Math.max(0, now - write.step_started_ms) / 1000 : 0;
        const left = norSeconds(writeSize) - elapsed;
        rateText = translate('擦除并写入') + ' · ' + translate('已用') + ' ' + duration(elapsed) + ' · '
          + (left > 0 ? translate('本分区预计剩余') + ' ' + duration(left) : translate('等待板卡确认'));
      } else {
        const rate = write.bytes_per_second || 0;
        const left = rate > 0 ? Math.ceil((writeSize - written) / rate) : 0;
        rateText = left ? translate('平均写入速率') + ' ' + format(rate) + '/s · ' + translate('本分区预计剩余') + ' ' + roundedDuration(left)
          : translate('测速中…');
      }
    }
    return h(Fragment, null, (['read', 'write'] as const).map(kind => {
      const meter = archiveMeter(counters[kind], format), id = 'fl-stream-' + kind;
      return h(Fragment, {key:kind}, h('div', {class:'fl-progress-heading'},
        h('strong', {id:kind === 'write' ? id + '-title' : undefined}, kind === 'write' ? name : translate('压缩包读取')),
        h('span', {id:id + '-count'}, meter.count)),
        h('progress', {id:id + '-bar', max:meter.max, value:meter.value, 'aria-label':kind === 'read' ? '压缩包读取进度' : '当前分区写入进度'}));
    }), h('span', {id:'fl-stream-write-rate', class:'fl-hint', hidden:!rateText}, rateText));
  }
  function preparationStages(model: FlashStageProgress, names: Record<string, string>, title: string, compact = false) {
    let pending = 0, completed = 0;
    const now = Date.now() / 1000;
    const rows = (model.stages || []).map((step, index) => {
      let elapsed = Number(step.elapsed_seconds) || 0, estimate = Number(step.estimated_seconds) || 0;
      if (step.state === 'running' && model.active) elapsed += Math.max(0, now - model.updated);
      // A quiet hashing/layout stage can outlive its initial estimate.
      if (step.state === 'running') estimate = Math.max(estimate, elapsed * 1.25);
      pending += step.state === 'pending' ? estimate : step.state === 'running' ? Math.max(1, estimate - elapsed) : 0;
      completed += ['completed', 'skipped'].includes(step.state) ? estimate : step.state === 'running' ? Math.min(elapsed, estimate * .98) : 0;
      const name = translate(names[step.phase] || step.phase), state = translate(stepLabels[step.state] || step.state);
      return h('li', {key:index, 'data-state':step.state, 'aria-label':compact ? name + ' · ' + state : undefined,
        'aria-current':compact && step.state === 'running' ? 'step' : undefined},
        name + (compact ? '' : ' · ' + state + (step.state === 'completed' ? ' · ' + Math.ceil(elapsed) + ' ' + translate('秒') : '')));
    });
    const percent = model.state === 'completed' ? 100 : Math.min(99, Math.floor(100 * completed / Math.max(1, completed + pending)));
    const label = translate(title) + ' · ' + percent + '%' + (model.active ? ' · '
      + translate(model.sample_count ? '预计剩余' : '初步估算剩余') + ' ' + roundedDuration(Math.ceil(pending)) : '');
    return {rows, percent, label};
  }

  interface Preview {calculating: boolean; model?: FlashStageProgress}
  function ProgressHeading(props: {title: string; text: string; preview?: boolean}) {
    return h(Fragment, null, props.preview
      ? h('strong', {id:'fl-preview-phase', role:'status'}, props.title)
      : h('h3', {id:'fl-execution-title'}, props.title),
    h('span', {id:props.preview ? 'fl-overall-text' : 'fl-progress-text', role:props.preview ? undefined : 'status'}, props.text));
  }

  interface ExecutionMeters {
    title: string;
    text: string;
    overall: {hidden: boolean; max: number; value?: number; label: string};
    partition?: Meter;
    firmware?: WriteEstimate;
    stream?: {counters: Counters; now: number};
  }

  function ExecutionProgress({view, format}: {view: ExecutionMeters; format: Bytes}) {
    const {overall, partition, firmware, stream} = view;
    return h(Fragment, null,
      h('div', {class:'fl-progress-heading'}, h(ProgressHeading, {title:view.title, text:view.text})),
      h('progress', {id:'fl-progress', hidden:overall.hidden, max:overall.max, value:overall.value,
        'aria-label':'当前阶段进度', 'aria-valuetext':overall.label}),
      h('div', {id:'fl-stream-progress', hidden:!stream}, stream && h(Stream, {...stream, format})),
      h('div', {id:'fl-write-partition', hidden:!partition,
        'data-estimated':partition ? String(!!firmware && !firmware.confirmed) : undefined,
        title:partition ? translate(firmware ? '按预计耗时显示，完成以板卡应答为准' : '按展开载荷字节计算') : undefined},
        partition && h(Partition, {meter:partition})),
      h('ol', {id:'fl-firmware-steps', hidden:!firmware, 'aria-label':'固件刷写顺序'},
        firmware && h(FirmwareSteps, {estimate:firmware})));
  }

  function executionMeterHost(byId: (id: string) => HTMLElement) {
    const existing = byId('fl-execution-meters');
    if (existing) return existing;
    // An independently upgraded Web can still be served with the original HTML.
    const heading = byId('fl-execution-title').parentElement!;
    const host = heading.ownerDocument.createElement('div');
    host.id = 'fl-execution-meters';
    heading.before(host);
    heading.remove();
    for (const id of ['fl-progress', 'fl-stream-progress', 'fl-write-partition', 'fl-firmware-steps']) byId(id).remove();
    return host;
  }

  type TransferView = FlashTransferView;
  interface TransferMeter {text: string; max: number; value?: number}
  function ImageTransfer({meter, view, cancel}: {meter: TransferMeter; view: TransferView; cancel(): void}) {
    return h(Fragment, null,
      h('div', {class:'fl-image-transfer-head'},
        h('div', {id:'fl-image-transfer-text'}, view.cancelling ? translate('正在取消上传…') : meter.text),
        h('button', {id:'fl-upload-cancel', type:'button', hidden:!view.canCancel, disabled:view.cancelling, onClick:cancel},
          translate('取消上传'))),
      h('progress', {id:'fl-image-transfer-progress', 'aria-labelledby':'fl-image-transfer-text', max:meter.max, value:meter.value}));
  }

  function PreviewProgress({title, text, timing}: {title: string; text: string; timing?: ReturnType<typeof preparationStages>}) {
    return h(Fragment, null,
      h('div', {class:'fl-progress-heading'}, h(ProgressHeading, {title, text, preview:true})),
      h('progress', {id:'fl-overall-bar', max:100, value:timing?.percent, 'aria-label':'整体预览进度'}),
      h('details', {id:'fl-stage-timing', hidden:!timing},
        h('summary', null, translate('查看各阶段耗时')),
        h('ol', {id:'fl-preview-stages', class:'fl-preview-stages'}, timing?.rows)));
  }

  function mountProgress(byId: (id: string) => HTMLElement, format: Bytes, cancelUpload: () => boolean) {
    let sample: Sample | null = null, transfer: Sample | null = null, timing: Timing | undefined;
    let counters: Counters = {};
    let execution: ExecutionMeters = {title:translate('刷写与校验'), text:translate('尚未开始'),
      overall:{hidden:false, max:1, value:0, label:''}};
    let readTaskId = '';
    const executionHost = executionMeterHost(byId);
    const previewHost = byId('fl-preview-overall');
    const readStatus = byId('fl-read-status');
    const transferHost = byId('fl-image-transfer');
    let transferView: TransferView = {visible:false, canCancel:false, cancelling:false};
    let transferMeter: TransferMeter = {text:'', max:1};
    previewHost.textContent = transferHost.textContent = '';
    paintExecution(execution);
    render(h(PreviewProgress, {title:'', text:''}), previewHost);
    paintTransfer();
    function paintExecution(view: ExecutionMeters) {
      execution = view;
      render(h(ExecutionProgress, {view, format}), executionHost);
    }
    function showExecution(visible: boolean) { byId('fl-execution').hidden = !visible; }
    function resetPreview() {
      previewHost.hidden = true;
      render(h(PreviewProgress, {title:'', text:''}), previewHost);
    }
    function paintPreview(title: string, timing?: ReturnType<typeof preparationStages>) {
      render(h(PreviewProgress, {title, text:timing?.label ?? '', timing}), previewHost);
      previewHost.hidden = false;
      showExecution(false);
    }
    function showStage(view: FlashWorkspaceProgress) {
      const {task, preview, stage, selecting, reading, flow} = view;
      const flash = task?.flash;
      if (stage !== 'setup' || !view.previewVisible) previewHost.hidden = true;
      if (view.preparingReview) {
        paintPreview(translate('准备设备并核对现场写入范围…'));
      }
      readStatus.hidden = !reading;
      if (task && (reading || selecting && flash?.operation === 'nor-workspace') && readTaskId !== task.id) {
        (byId('fl-storage-details') as HTMLDetailsElement).open = true;
        readTaskId = task.id;
      }
      if (reading) {
        render(task?.progress?.phase ? execution.text : translate('等待读取板上存储…'), readStatus);
        showExecution(flow !== 'normal' || flash?.operation === 'storage-inventory');
      }
      if (preview && !task && !['queued', 'running'].includes(preview.state)
          || view.readEnded && stage === 'setup' || view.reviewVisible) showExecution(false);
      if (stage !== 'run' || view.active || !task) return;

      showExecution(true);
      const stateLabels: Record<string, string> = {completed:'已完成', failed:'失败', cancelled:'已取消', interrupted:'已中断'};
      const title = view.builtinLayout ? translate('等待确认分区表')
        : translate('执行结果') + ' · ' + translate(stateLabels[task.state] || task.state);
      if (view.builtinLayout) byId('flash-dialog').dataset.taskState = 'awaiting-layout';
      const finishedWrite = task.kind === 'flash' && task.state === 'completed';
      let text = task.progress?.phase ? execution.text : '';
      if (finishedWrite) {
        const written = task.result?.written_bytes ?? flash?.written_bytes, payload = task.result?.payload_bytes;
        text = typeof written === 'number' && Number.isSafeInteger(written) && written >= 0
          ? translate('本次写入') + ' · ' + format(written)
          : typeof payload === 'number' && Number.isSafeInteger(payload) && payload >= 0
            ? translate('本次镜像载荷') + ' · ' + format(payload) : '';
      } else if (view.builtinLayout) {
        text = translate('已读取包头，等待确认后开始写入。');
      }
      paintExecution({title, text, overall:{...execution.overall,
        hidden:view.builtinLayout || finishedWrite || !task.progress?.total}});
    }

    function paintTransfer() {
      transferHost.hidden = !transferView.visible;
      render(h(ImageTransfer, {meter:transferMeter, view:transferView, cancel:() => {
        if (!transferView.visible || !transferView.canCancel || transferView.cancelling || !cancelUpload()) return;
        transferView = {...transferView, cancelling:true};
        paintTransfer();
      }}), transferHost);
    }
    function showTransfer(view: TransferView) {
      transferView = view;
      if (!view.visible) { transfer = null; transferMeter = {text:'', max:1}; }
      paintTransfer();
    }
    function setTransferNotice(label: string) {
      transferMeter = {...transferMeter, text:translate(label)};
      paintTransfer();
    }
    function setTransfer(label: string, done = 0, total = 0) {
      done = Math.max(0, Number(done) || 0); total = Math.max(0, Number(total) || 0);
      const now = Date.now();
      transfer = sampleFor(transfer, label, done, total, now);
      const text = label
        + (total ? ' · ' + format(done) + ' / ' + format(total) + ' · ' + Math.floor(100 * Math.min(done, total) / total) + '%'
          : done ? ' · ' + format(done) : '') + remaining(transfer, done, total, now);
      transferMeter = {text, max:total || 1, value:total ? Math.min(done, total) : undefined};
      paintTransfer();
    }
    function setPreview(preview: Preview, label: string) {
      if (!preview.calculating) { resetPreview(); return; }
      const model = preview.model;
      paintPreview(label, model?.active ? preparationStages(model, phaseLabels, '整体预览进度') : undefined);
    }
    function setPhase(title: string, phase: string, done: number, total: number, active: boolean,
      report: Progress | undefined, task: Task | null, device: Device, preview: Preview) {
      done = Math.max(0, Number(done) || 0); total = Math.max(0, Number(total) || 0);
      const hidden = phase === 'awaiting-selection';
      showExecution(!!phase && !hidden);
      const counts = total ? (['prepare', 'preparing-loader', 'calibrating'].includes(phase)
        ? done + ' / ' + total + ' ' + translate('步骤') : format(done) + ' / ' + format(total)) : done ? format(done) : '';
      let label = translate(phaseLabels[phase] || phase || '尚未开始') + (counts ? ' · ' + counts : '')
        + (total ? ' · ' + Math.floor(Math.min(done, total) / total * 100) + '%' : '');
      const now = Date.now();
      sample = active ? sampleFor(sample, phase, done, total, now) : null;
      if (active && phase !== 'writing') label += remaining(sample, done, total, now);

      let estimate: WriteEstimate | undefined;
      if (active && phase === 'writing' && task) {
        if (timing?.id !== task.id) timing = {id:task.id, rates:new Map(), index:-1, started:now, count:-1};
        estimate = writeTiming(task, report || {}, now, device, timing);
        if (estimate) label += estimate.eta;
      }
      let meter: Meter | undefined;
      if (estimate?.firmware) {
        const step = estimate.stages[estimate.index];
        const action = step.medium === 'ec' ? '更新固件' : step.layout ? '准备 NOR 分区映射' : '擦除并写入';
        const detail = estimate.confirmed ? translate('写入已确认') : translate(action) + ' · ' + translate('已用') + ' ' + duration(estimate.elapsed)
          + ' · ' + (estimate.overdue ? translate('等待板卡确认') : translate('预计') + ' ' + duration(step.seconds));
        meter = {title:step.medium === 'ec' ? 'EC' : 'NOR · ' + report?.partition, count:detail, max:1,
          value:estimate.overdue ? undefined : estimate.confirmed ? 1 : Math.min(.95, estimate.elapsed / step.seconds)};
      } else if (active && phase === 'writing' && report?.partition && report.partition_total && report.partition_total > 0) {
        const size = report.partition_total, current = report.partition_done || 0, speed = report.bytes_per_second || 0;
        meter = {title:[report.component || report.storage, report.partition].filter(Boolean).join(' · '),
          count:format(current) + ' / ' + format(size) + ' · ' + Math.floor(100 * current / size) + '% · '
            + (speed > 0 ? translate('平均写入速率') + ' ' + format(speed) + '/s' : translate('测速中…')), max:size, value:current};
      }
      paintExecution({title:translate(title), text:label, partition:meter, firmware:estimate?.firmware ? estimate : undefined,
        overall:{hidden, max:Math.max(1, total), value:total ? Math.min(done, total) : active && !hidden ? undefined : 0,
          label}});
      setPreview(preview, label);
    }
    function rememberStream(report?: Progress) {
      if (!report) return;
      if (report.stream) { counters = {...report.stream}; return; }
      const done = report.done ?? 0;
      if (!Number.isSafeInteger(done) || done < 0) return;
      if (report.phase === 'streaming-image' && (!counters.read || done >= (counters.read.done || 0))) counters.read = {...report, done};
      else if (report.phase === 'writing-gpt' || (['writing', 'writing-nor'].includes(report.phase || '') && report.partition)) {
        counters.write = {...report, done};
      }
    }
    function showStream(task?: Task) {
      if (task?.flash?.operation !== 'stream' || !['queued', 'running'].includes(task.state)
          || !['streaming-image', 'writing-gpt', 'writing', 'writing-nor'].includes(task.progress?.phase || '')) return false;
      showExecution(true);
      paintExecution({title:translate('URL 极速刷机'), text:translate(counters.write ? '边读边写' : '读取压缩包并准备写入'),
        overall:{hidden:true, max:1, value:0, label:''}, stream:{counters, now:Date.now()}});
      return true;
    }
    return {setPhase, setTransfer, setTransferNotice, showTransfer, preparationStages, rememberStream, showStream, showStage,
      showExecution, resetPreview, resetTask() { counters = {}; sample = null; timing = undefined; }};
  }
  return {mountProgress};
})(window);
