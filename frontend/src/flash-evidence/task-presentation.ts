/* Project the admitted flash task into existing progress, review and result views. */
(function (browser: Window) {
  'use strict';

  type Flow = 'normal' | 'fast' | 'ram';
  type Outcome = string | {status?: string};
  interface Board {target_id?: string; target_generation?: string; generation?: string; observingTask?: boolean; usb_link_speed?: number}
  interface Progress {phase?: string; component?: string; partition?: string; done?: number; total?: number}
  interface Inspection {layout_digest?: string; storages?: {physical_device?: string}[]}
  interface Plan {
    id?: string; plan_id?: string; layout_digest?: string; target_id?: string; target_generation?: string;
    requires_prepare?: boolean; ready?: boolean; writes?: unknown[]; verify?: string; reset_after?: boolean;
  }
  interface Backup {artifact?: {id?: string; size?: number}}
  interface PreparedStream {system_storage: string; media: string[]; reset_after?: boolean}
  interface Task {
    id: string; kind: string; state: string; error?: string; cancel_requested?: boolean; progress?: Progress;
    result?: {write_result?: Outcome};
    flash?: {
      operation?: string; write_result?: Outcome; native_priority?: string; recovery_required?: boolean; target_id?: string;
      target_generation?: string; source_url?: string; builtin_layout?: {choices?: unknown[]}; configuration?: object;
      preview_progress?: Progress; selection_deadline?: number; selection_request?: object; confirmation_mode?: string;
      inspection?: Inspection; write_inspection?: Inspection; nor_before?: Backup; nor_after?: Backup; storage_inventory?: object;
      plan?: Plan; prepared_plan?: Plan; payload_candidates?: unknown[];
    };
  }
  interface View {
    board: Board | null; task: Task | null; flow: Flow; hasCapabilities: boolean; extendedStream: boolean; workspace: boolean;
    inspection: Inspection | null; selectionPlan: Plan | null; confirmedTaskId: string; backupKey: string;
    busy: boolean; plan: Plan | null; previewTask: Task | null; previewRequestId: string; previewProgress?: {active?: boolean} | null;
    loaderSpeed?: number | null; configuration?: object;
  }
  interface PackageView {
    readonly inspection: Inspection | null;
    clear(): void;
    checkTaskScope(): boolean;
    taskInspection(inspection?: Inspection, plan?: Plan): boolean;
    inspectIfNeeded(): void;
  }
  interface Options {
    byId(id: string): HTMLElement;
    view(): View;
    status(message: string, error?: boolean): void;
    notice(message: string): void;
    translate(message: string): string;
    format(bytes: number): string;
    paint(): void;
    adoptTask(task: Task): void;
    applyTaskOptions(task: Task): void;
    clearPreviewProgress(): void;
    configuration(configuration: object): void;
    rememberBackupKey(key: string): void;
    awaitingSelection(task: Task): boolean;
    expiredSelection(task: Task): boolean;
    missingTarget(task: Task): boolean;
    fastPreparationBlocks(task: Task): boolean;
    streamPreparation(task: Task): boolean;
    storageRead(task: Task | null): boolean;
    validURL(value: string): boolean;
    readout: {backups(): void; system(): void; storages(): void; partitions(): void};
    packageSource: PackageView;
    review: {
      setInspection(inspection: Inspection | null, candidates: unknown[]): void;
      clear(): void;
      accept(plan: Plan): void;
    };
    progress: {
      setPhase(title: string, phase: string | undefined, done: number | undefined, total: number | undefined, active: boolean,
        report: Progress | undefined, task: Task | null, hardware: {link?: number; configuration?: object},
        preview: {calculating: boolean; model: View['previewProgress']}): void;
      showExecution(visible: boolean): void;
      rememberStream(report: Progress): void;
      showStream(task: Task): boolean;
    };
    showTask(task: Task, waitingLayout: boolean, blocked: boolean): boolean;
    restorePreparation(prepared: PreparedStream): void;
  }

  const active = (task: Task | null) => task?.state === 'queued' || task?.state === 'running';
  const generationOf = (board: Board | null) => board?.target_generation || board?.generation;
  const writeOutcome = (value?: Outcome) => typeof value === 'string' ? value : value?.status;
  const missingStages: Record<string, string> = {
    'reading-nor':'读取 NOR 时失去原 USB 刷机连接。',
    'reading-system-layout':'识别板上存储介质时失去原 USB 刷机连接。',
    'reading-system-metadata':'读取系统盘版本信息时失去原 USB 刷机连接。',
    'writing-gpt':'写入系统盘分区表时失去原 USB 刷机连接。',
    'writing-nor':'写入 NOR 时失去原 USB 刷机连接。',
    writing:'刷写时失去原 USB 刷机连接。', verifying:'回读校验时失去原 USB 刷机连接。',
    'verifying-nor':'回读 NOR 时失去原 USB 刷机连接。', 'verifying-system':'回读系统盘时失去原 USB 刷机连接。',
  };

  function failedBeforeWriting(task: Task | null) {
    const result = writeOutcome(task?.result?.write_result);
    return task?.state === 'failed' && writeOutcome(task.flash?.write_result) === 'not-started'
      && !task.flash?.recovery_required && (!result || result === 'not-started');
  }

  function createTaskPresentation(options: Options) {
    const {translate, packageSource, readout, review, progress} = options;
    const reset = () => (options.byId('fl-reset-after') as HTMLInputElement).checked;
    const verify = () => (options.byId('fl-verify') as HTMLSelectElement).value;

    function taskError(task: Task) {
      const error = task.error || '', evidence = task.flash, phase = task.progress?.phase;
      const written = writeOutcome(task.result?.write_result) || writeOutcome(evidence?.write_result);
      const diagnostic = error.match(/（诊断 [a-f0-9]+）/)?.[0];
      if (options.missingTarget(task)) {
        const messages = [translate(missingStages[phase || ''] || '找不到本次操作绑定的 USB 刷机设备。')];
        const size = evidence?.nor_before?.artifact?.size;
        if (written === 'not-started' && typeof size === 'number' && Number.isSafeInteger(size) && size > 0)
          messages.push(translate('已读完 NOR') + '（' + options.format(size) + '）。');
        if (written === 'not-started') messages.push(translate('本次未写盘。'));
        else if (written === 'completed') messages.push(translate('写入已完成，请重新连接后核对校验或启动结果。'));
        else messages.push(translate('写入结果需要核对，请查看原任务后再操作。'));
        if (evidence?.recovery_required) messages.push(translate('请先处理恢复占用。'));
        else if (failedBeforeWriting(task)) messages.push(translate('请检查刷机 USB 连接，然后点击「重新检测设备」。'));
        if (diagnostic) messages.push(diagnostic);
        return messages.join(' ');
      }
      if ((phase === 'writing-nor' || phase === 'writing' && task.progress?.component === 'Firmware') && task.progress?.partition
          && ['unknown', 'unknown-or-partial', 'partial-or-unknown'].includes(written || '') && error.endsWith(': protocol-failed'))
        return translate('NOR 分区写入未确认，请先回读核对。') + ' · ' + task.progress.partition + (diagnostic ? ' ' + diagnostic : '');
      return error;
    }

    function failedStream(task: Task | null) {
      return task?.flash?.operation === 'stream' && failedBeforeWriting(task) ? task : null;
    }
    function streamLayoutFallback() {
      const view = options.view(), failed = failedStream(view.task);
      return view.flow === 'fast' && !!failed && options.validURL(failed.flash?.source_url || '')
        && /: (?:stream-layout-order|stream-layout-builtin-available|stream-range-unsupported|archive-checksum-unavailable|image-invalid)$/.test(failed.error || '');
    }
    function streamMediaMismatch() {
      const view = options.view(), failed = failedStream(view.task);
      return view.flow === 'fast' && !!failed && /: stream-layout-media-mismatch$/.test(failed.error || '');
    }
    function hasBuiltinLayoutOffer(task: Task | null) {
      const failed = failedStream(task), url = failed?.flash?.source_url || '';
      return !!failed && /: stream-layout-builtin-available$/.test(failed.error || '') && !!failed.flash?.builtin_layout?.choices?.length
        && options.validURL(url) && !new URL(url).pathname.toLowerCase().endsWith('.zip');
    }
    function canUseStreamBuiltinLayout() {
      const {flow, extendedStream, board, task} = options.view();
      return flow === 'fast' && extendedStream && hasBuiltinLayoutOffer(task)
        && !!board?.target_id && board.target_id === task?.flash?.target_id && generationOf(board) === task?.flash?.target_generation;
    }

    function setProgress(phase: string | undefined, done: number | undefined, total: number | undefined, running: boolean, report?: Progress) {
      const view = options.view(), task = view.task;
      const title = task?.flash?.native_priority === 'native-boot-priority-v1' ? '修改板上启动介质'
        : view.previewProgress || view.previewRequestId ? '预览写入范围'
        : options.storageRead(task) || task?.kind === 'nor-backup' && phase !== 'writing' && !/^verifying/.test(phase || '') && phase !== 'resetting'
          ? '读取设备存储' : view.flow === 'ram' ? '内存启动' : view.flow === 'fast' ? 'URL 极速刷机' : '刷写与校验';
      const calculating = view.previewTask ? active(view.previewTask) && !view.plan
        : !!view.previewRequestId && view.busy && !view.plan || !!(view.workspace && view.previewProgress?.active && !view.selectionPlan);
      progress.setPhase(title, phase, done, total, running, report, task,
        {link:view.loaderSpeed ?? view.board?.usb_link_speed, configuration:view.configuration}, {calculating, model:view.previewProgress});
    }

    function taskNotice(task: Task, blocked: boolean, awaiting: boolean) {
      const details = task.flash, deadline = details?.selection_deadline;
      if (options.expiredSelection(task)) return translate(details?.recovery_required ? '确认已超时。请先处理恢复占用。'
        : '确认已超时，本次未开始写入。请重新检测设备。');
      const error = taskError(task);
      if (error) return error;
      if (task.cancel_requested) return options.streamPreparation(task) ? '已请求取消准备，等待执行器停止。'
        : '已请求取消；等待执行器确认停止，可能已部分写入。';
      if (blocked) return '这块板正在等待普通刷机确认。点「结束准备」释放板卡后，即可继续 URL 极速刷机。';
      if (awaiting && deadline) {
        const remaining = Math.max(0, Math.ceil(deadline - Date.now() / 1000));
        return translate('确认剩余') + ' · ' + Math.floor(remaining / 60) + ':' + String(remaining % 60).padStart(2, '0');
      }
      return options.view().board?.observingTask && !active(task) ? '新刷写请先重新检测设备。' : '';
    }

    function matchesScope(plan: Plan, view: View) {
      return (!plan.layout_digest || plan.layout_digest === view.inspection?.layout_digest)
        && (!plan.target_id || plan.target_id === view.board?.target_id)
        && (!plan.target_generation || plan.target_generation === generationOf(view.board));
    }

    function checkedPlan(task: Task, awaiting: boolean) {
      const view = options.view(), {confirmedTaskId, selectionPlan, inspection} = view, details = task.flash;
      const plan = details?.prepared_plan, digest = inspection?.layout_digest;
      // A prepared-task receipt may use older field sets. Any emitted scope must still match the active device and layout.
      if (task.state !== 'running' || !awaiting || task.id === confirmedTaskId || selectionPlan || details?.selection_request
          || details?.confirmation_mode !== 'full' || !plan || !digest) return null;
      if (plan.ready !== true || plan.requires_prepare === true || !(plan.id || plan.plan_id) || !Array.isArray(plan.writes) || !plan.writes.length
          || !matchesScope(plan, view)
          || plan.verify && plan.verify !== verify() || !!plan.reset_after !== reset()) return null;
      return plan;
    }

    function renderTask(task: Task) {
      const old = options.view(), before = old.task, newTask = before?.id !== task.id;
      if (newTask || before?.state !== task.state || before?.progress?.phase !== task.progress?.phase) options.status('');
      if (before && newTask) packageSource.clear();
      if (newTask && old.hasCapabilities) options.applyTaskOptions(task);
      options.adoptTask(task);
      options.byId('flash-dialog').dataset.taskState = task.state;
      if (packageSource.checkTaskScope()) { review.setInspection(null, []); review.clear(); }
      const details = task.flash || {}, awaiting = options.awaitingSelection(task);
      if (details.operation === 'calibrate' && task.state === 'completed' && details.configuration && old.hasCapabilities)
        options.configuration(details.configuration);
      if (!awaiting) options.clearPreviewProgress();
      readout.backups();
      readout.system();
      if (options.view().workspace && details.storage_inventory) readout.storages();
      if (packageSource.taskInspection(details.write_inspection, details.plan)) {
        review.setInspection(packageSource.inspection, details.payload_candidates || []);
        readout.partitions();
      }
      const backupKey = [details.nor_before?.artifact?.id, details.nor_after?.artifact?.id].join('/');
      if (old.backupKey !== backupKey) { options.rememberBackupKey(backupKey); readout.partitions(); }
      const prior = options.view().inspection, receipt = details.inspection;
      if (!packageSource.inspection && awaiting && receipt && receipt !== prior) {
        review.setInspection(receipt, Array.isArray(details.payload_candidates) ? details.payload_candidates : []);
        if (!prior || (prior.layout_digest || '') !== (receipt.layout_digest || '')) {
          review.clear(); readout.partitions(); readout.storages();
        }
      }
      const view = options.view();
      if (awaiting && view.selectionPlan && !matchesScope(view.selectionPlan, view)) review.clear();
      const prepared = checkedPlan(task, awaiting);
      if (prepared) review.accept(prepared);
      const report = (options.streamPreparation(task) ? details.preview_progress || task.progress : task.progress) || {};
      if (details.operation === 'stream') progress.rememberStream(report);
      if (!progress.showStream(task)) setProgress(report.phase, report.done, report.total, active(task), report);
      const blocked = options.fastPreparationBlocks(task);
      if (options.showTask(task, canUseStreamBuiltinLayout(), blocked) && !awaiting) progress.showExecution(true);
      options.notice(taskNotice(task, blocked, awaiting));
      options.paint();
      packageSource.inspectIfNeeded();
    }

    function showPreparedStream(prepared: PreparedStream) {
      options.restorePreparation(prepared);
      (options.byId('fl-reset-after') as HTMLInputElement).checked = prepared.reset_after === true;
      const disk = options.byId('fl-fast-storage') as HTMLSelectElement, {media, system_storage:storage} = prepared;
      if (media.includes('system') && !Array.from(disk.options || disk.children).some(item => (item as HTMLOptionElement).value === storage)) {
        const option = document.createElement('option'); option.textContent = option.value = storage; disk.appendChild(option);
      }
      disk.value = storage;
      const targets: string[] = [];
      if (media.includes('system')) targets.push(translate('目标系统盘') + ' · ' +
        (storage === 'auto' ? translate('自动选择唯一可用系统盘') : storage));
      if (media.includes('nor')) targets.push(translate('NOR 启动固件'));
      options.status(translate('刷机环境已就绪。请核对镜像和写入介质，再确认覆盖。') + '\n' + targets.join(' · ')
        + '\n' + translate('如需更换镜像或介质，请重新进入下载模式后再准备。'));
      options.notice('');
      progress.showExecution(false);
      options.paint();
    }

    return {renderTask, taskError, streamLayoutFallback, streamMediaMismatch, hasBuiltinLayoutOffer, canUseStreamBuiltinLayout,
      setProgress, showPreparedStream};
  }
  Object.assign((browser as Window & {DeckLabFlashEvidence: object}).DeckLabFlashEvidence, {createTaskPresentation, failedBeforeWriting});
})(window);
