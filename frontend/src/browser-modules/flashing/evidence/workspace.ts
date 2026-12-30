/* Shared stage navigation and actions for regular flashing, URL flashing and RAM boot. */
export type FlashWorkspaceFlow = 'normal' | 'fast' | 'ram';
export interface FlashWorkspacePlan {
  mode?: string;
  ready?: boolean; requires_prepare?: boolean; confirm_after_prepare?: boolean;
  id?: string; plan_id?: string; can_backup_nor?: boolean;
}
export interface FlashWorkspaceTaskView extends FlashWorkspaceTask {
  cancel_requested?: boolean;
  flash?: NonNullable<FlashWorkspaceTask['flash']> & {write_result?: string; selection_request?: object; plan?: FlashWorkspacePlan;
    prepared_plan?: FlashWorkspacePlan; recovery_required?: boolean; can_skip_verification?: boolean; verify_skip_requested?: boolean;
    temporary_snapshot?: boolean; nor_before?: object};
}
export interface FlashWorkspaceView {
  flow: FlashWorkspaceFlow; task: FlashWorkspaceTaskView | null; preview: FlashWorkspaceTaskView | null; plan: FlashWorkspacePlan | null; hasSelectionPlan: boolean;
  active: boolean; selecting: boolean; fullConfirmation: boolean; otherPreparation: boolean; expired: boolean;
  confirmedTaskId: string; preparingReviewId: string; storageRead: boolean;
  busy: boolean; uploading: boolean; preparingBoard: boolean; submissionUnknown: boolean; cancelPending: boolean;
  retryBeforeWriting: boolean; mediaMismatch: boolean; reenter: boolean;
  fallback: boolean; builtinLayout: boolean;
  fastReady: boolean; fastPrepareDevice: boolean; fastPrepare: boolean; fastPrepared: boolean; ramReady: boolean; ramReason: string;
  previewPending: boolean; hidePlan: boolean; planReady: boolean; pairingHint?: string; hasImage: boolean; prepareDevice: boolean; preparable: boolean;
  cardMode?: FlashCardMode; fullMode: boolean; unsupportedK1NOR: boolean; missingDisk: string; systemPlan: boolean; prepareOnly: boolean;
  nor: boolean; chooseDisk: boolean; needsCatalogue: boolean; packageReview: boolean; selectionReady: boolean;
  reviewedSelection: FlashWorkspacePlan | null; reviewAvailable: boolean; previewInSelection: boolean; norBackupSupported: boolean;
}
export interface FlashRecoveryBinding {taskId: string; attemptId?: string}

export const {mountWorkspaceFrame, mountWorkspace, mountRecovery, mountDownloadReview, mountFlashNotices} = (function (browser: Window) {
  'use strict';
  const {h, Fragment, render} = browser.preact;
  const tr = (label: string) => browser.DeckLabI18n?.translate(label) ?? label;

  type Stage = 'setup' | 'review' | 'run';
  type View = FlashWorkspaceView;

  function workspacePhase(v: View) {
    const {task, active, selecting} = v, flash = task?.flash;
    const notStarted = !flash?.write_result || flash.write_result === 'not-started';
    const reviewing = !v.otherPreparation && (v.hasSelectionPlan || v.plan);
    const preparingReview = !!(active && task && !selecting && task.id !== v.confirmedTaskId && !flash?.selection_request
      && notStarted && (task.id === v.preparingReviewId || flash?.plan?.requires_prepare && flash.plan.confirm_after_prepare));
    const reading = !!(active && !selecting && (v.storageRead || task?.kind === 'nor-backup')
      && !flash?.selection_request && notStarted && !/^(writing|verifying|resetting)/.test(task?.progress?.phase ?? ''));
    const readEnded = !v.expired && flash?.operation === 'nor-workspace' && !active && !flash.selection_request
      && flash.write_result === 'not-started' && !flash.recovery_required;
    const listReady = v.flow === 'normal' && flash?.operation === 'storage-inventory' && task?.state === 'completed' && !flash.recovery_required;
    let stage: Stage = 'setup';
    if (readEnded && reviewing) stage = 'review';
    else if (!listReady && !reading && !preparingReview && !readEnded && !v.fastPrepared) {
      if (task && !selecting) stage = 'run';
      else if (reviewing) stage = 'review';
    }
    return {stage, reading, preparingReview, readEnded};
  }

  function planLabel(v: View) {
    if (v.pairingHint && !v.planReady) return '请先核对接线';
    if (!v.hasImage) return '请先选择镜像';
    if (v.unsupportedK1NOR) return '当前不支持 K1 NOR 单分区';
    if (v.missingDisk) return v.missingDisk;
    if (v.cardMode) return '预览制卡范围';
    if (v.prepareDevice) return '准备设备并核对写入范围';
    if (!v.preparable) return '预览写入范围';
    return v.fullMode ? '准备设备并预览写入范围' : '预览刷机准备步骤';
  }
  function selectionLabel(v: View) {
    if (v.chooseDisk) return '请选择目标系统盘';
    if (v.needsCatalogue) return '解析镜像并预览写入范围';
    if (v.packageReview) return v.hasSelectionPlan ? '确认包内全部目标分区并刷写' : '预览包内全部目标分区';
    if (v.fullConfirmation) return v.hasSelectionPlan ? '确认固件范围并刷写' : '预览固件写入与擦除范围';
    if (!v.hasSelectionPlan) return '预览分区写入范围';
    return v.nor ? '确认分区并刷写' : '确认分区并继续';
  }
  const editActions = ['edit', 'new'] as const;
  const runActions = ['fast-start', 'ram-boot', 'plan', 'reenter', 'stream-use-builtin', 'stream-use-normal',
    'recover', 'skip-verify', 'cancel', 'select', 'start'] as const;
  type Action = typeof editActions[number] | typeof runActions[number];
  type Handlers = Record<Action, () => void>;
  interface Button {label: string; hidden?: boolean; disabled?: boolean; primary?: boolean; title?: string}
  const titles: Record<FlashWorkspaceFlow, string> = {normal:'刷机工作区', fast:'URL 极速刷机', ram:'内存启动'};

  function actionButtons(v: View, phase: ReturnType<typeof workspacePhase>): Record<Action, Button> {
    const {task, preview, active, selecting} = v, {stage, preparingReview} = phase;
    const locked = v.busy || v.uploading || v.submissionUnknown, preparing = locked || v.preparingBoard;
    const retry = v.expired || v.retryBeforeWriting;
    const skipRequested = !!task?.flash?.verify_skip_requested;
    const verifying = active && task?.flash?.can_skip_verification === true
      && ['verifying', 'verifying-nor', 'verifying-system'].includes(task.progress?.phase ?? '');
    const cancelDisabled = v.cancelPending || (preview ? !['queued', 'running'].includes(preview.state) || preview.cancel_requested
      : !active || task?.cancel_requested || v.uploading);
    const readingStorage = v.storageRead && (v.flow === 'normal' || v.flow === 'fast' && task?.flash?.operation === 'storage-inventory');
    const cancelLabel = preview ? '取消预览' : active && task?.kind === 'ram-boot' ? '取消内存启动'
      : v.otherPreparation || v.nor && selecting || task?.flash?.operation === 'stream-prepare' ? '结束准备'
        : readingStorage || task?.flash?.operation === 'eeprom-read' ? '取消读取' : '取消刷机';
    const startLabel = v.plan?.mode === 'boot-card' ? '确认覆盖并制作启动卡'
      : v.plan?.mode === 'production-card' ? '确认覆盖并制作量产卡' : v.plan?.confirm_after_prepare && v.plan.ready === false
      ? (v.systemPlan ? '准备环境并核对写入范围' : '准备环境并核对固件范围') : v.prepareOnly ? '准备刷机环境并读取布局' : '开始刷写';
    return {
      edit: {label:'返回修改', hidden:stage !== 'review' || !(v.plan && !task || v.hasSelectionPlan && !v.fullConfirmation), disabled:locked},
      new: {label:v.mediaMismatch ? '调整写入介质' : retry ? '重新检测设备' : v.flow === 'ram' ? '再次内存启动'
        : task?.flash?.operation === 'fastboot-sequence' ? '准备下一轮' : '准备下一次刷写',
        hidden:stage !== 'run' && !retry || active || task?.flash?.recovery_required, disabled:preparing, primary:retry},
      'fast-start': {label:v.fastPrepareDevice ? '准备设备并核对写入范围' : v.fastPrepare ? '准备刷机环境' : '确认覆盖并刷写',
        hidden:v.flow !== 'fast' || stage !== 'setup' || v.otherPreparation,
        disabled:v.flow !== 'fast' || preparing || !v.fastPrepared && (!!task || !v.fastReady), primary:true},
      'ram-boot': {label:'从镜像内存启动', title:v.ramReason, hidden:v.flow !== 'ram' || active || task?.kind === 'ram-boot',
        disabled:v.flow !== 'ram' || preparing || active || !v.ramReady, primary:true},
      plan: {label:planLabel(v), hidden:v.flow !== 'normal' || stage !== 'setup' || selecting || preparingReview || !!preview || v.previewPending || v.hidePlan,
        disabled:preparing || active || !v.planReady, primary:true},
      reenter: {label:'重新进入下载模式', hidden:!v.reenter},
      'stream-use-builtin': {label:'使用内置分区表', hidden:!v.builtinLayout, disabled:locked, primary:true},
      'stream-use-normal': {label:'下载镜像并改用普通刷机', hidden:!v.fallback, disabled:locked},
      recover: {label:'查询原任务', hidden:!v.submissionUnknown, disabled:v.busy},
      'skip-verify': {label:skipRequested ? '正在跳过校验…' : '跳过剩余校验',
        hidden:!verifying, disabled:!verifying || v.busy || task?.cancel_requested || skipRequested},
      cancel: {label:cancelLabel, hidden:cancelDisabled && !active && !preview, disabled:cancelDisabled},
      select: {label:selectionLabel(v), hidden:v.flow !== 'normal' || !selecting,
        disabled:v.flow !== 'normal' || !selecting || locked || !v.selectionReady, primary:true},
      start: {label:startLabel, hidden:stage !== 'review' || !v.plan || active, disabled:locked || active || !v.plan, primary:true},
    };
  }

  const steps = {setup:'准备镜像与设备', review:'核对写入范围', run:'执行与结果'};
  function StageSteps({stage}: {stage: Stage}) {
    return h(Fragment, null, (Object.keys(steps) as Stage[]).map(key =>
      h('li', {key, id:'fl-step-' + key, 'aria-current':key === stage ? 'step' : undefined}, tr(steps[key]))));
  }
  function Buttons(props: {actions: readonly Action[]; state: Record<Action, Button>; handlers: Handlers}) {
    return h(Fragment, null, props.actions.map(action => {
      const button = props.state[action];
      return h('button', {key:action, id:'fl-' + action, type:'button', class:button.primary ? 'pri' : undefined,
        hidden:!!button.hidden, disabled:!!button.disabled, title:button.title || undefined,
        'aria-describedby':action === 'plan' && button.disabled ? 'fl-pairing-hint fl-status' : undefined, onClick:() => {
          if (!button.hidden && !button.disabled) props.handlers[action]();
        }}, tr(button.label));
    }));
  }

  function ImageSection() {
    return h('section', {id:'fl-image-section', class:'fl-section', 'aria-labelledby':'fl-image-title'},
      h('h3', {id:'fl-image-title'}, '待刷镜像'),
      h('div', {id:'fl-sources', class:'fl-sources'},
        h('div', {id:'fl-source-menu', class:'fl-source-actions', role:'group', 'aria-label':'选择镜像来源'}),
        h('div', {id:'fl-url-panel', hidden:true}),
        h('div', {id:'fl-source-selection', class:'fl-current-source'}),
        h('div', {id:'fl-image-transfer', hidden:true}),
        h('details', {id:'fl-image-tools', class:'fl-details fl-more', hidden:true},
          h('summary', null, '镜像文件管理'),
          h('div', {class:'fl-source-actions'},
            h('span', {id:'fl-workspace-action', style:'display:contents'}),
            h('span', {id:'fl-image-delete-trigger', style:'display:contents'}))),
        h('fieldset', {id:'fl-delete-field', class:'fl-alert', hidden:true}),
        h('p', {id:'fl-firmware-only-note', class:'fl-hint', hidden:true}, '本次只预览和写入 NOR 固件。'),
        h('select', {id:'fl-artifact', hidden:true, 'aria-label':'当前镜像来源'}),
        h('div', {id:'fl-firmware-field', class:'ft-field', hidden:true}),
        h('p', {id:'fl-chip-warning', role:'status', hidden:true}),
        h('section', {id:'fl-image-preparation', hidden:true, 'aria-live':'polite'},
          h('div', {id:'fl-image-preparation-summary'}),
          h('details', {id:'fl-image-information-details', class:'fl-details', hidden:true},
            h('summary', null, '镜像布局'), h('div', {id:'fl-image-information'})),
          h('div', {id:'fl-image-preparation-recovery'})),
        h('div', {id:'fl-package-contents', 'aria-live':'polite'})),
      h('details', {id:'fl-fastboot-sequence', class:'fl-details', hidden:true}));
  }

  function BoardStorage() {
    return h('details', {id:'fl-storage-details', class:'fl-details'},
      h('summary', {id:'fl-storage-summary'}, '板上已有内容与备份'),
      h('span', {id:'fl-read-status', role:'status', hidden:true}),
      h('div', {id:'fl-live-gpt', hidden:true}),
      h('div', {class:'fl-board-media', 'aria-label':'板上介质'},
        h('details', {id:'fl-nor-medium', class:'fl-details fl-disk', hidden:true},
          h('summary', {id:'fl-nor-summary'}, 'NOR · 启动固件'),
          h('div', {id:'fl-nor-current', class:'fl-system-parts', hidden:true})),
        h('div', {id:'fl-ec-running', class:'fl-disk fl-ec-medium', hidden:true}),
        h('div', {id:'fl-system-parts'})),
      h('div', {id:'fl-board-backup'}, h('details', {id:'fl-backup-files', hidden:true},
        h('summary', null, 'NOR 备份下载'), h('div', {id:'fl-backups', class:'fl-backups'}))),
      h('div', {id:'fl-system', hidden:true},
        h('p', {id:'fl-eeprom-identity', class:'log-note', hidden:true}),
        h('p', {id:'fl-system-origin', class:'log-note', role:'status'}),
        h('details', {id:'fl-boot-config', class:'fl-details', hidden:true})));
  }

  function BoardSection() {
    return h('section', {id:'fl-connect', class:'fl-section', 'aria-labelledby':'fl-connect-title'},
      h('div', {class:'fl-board-heading'},
        h('h3', {id:'fl-connect-title'}, '目标开发板'),
        h('span', {id:'fl-discover-slot', style:'display:contents'})),
      h('div', {id:'fl-board-context', class:'fl-board-context', hidden:true},
        h('div', {id:'fl-board-details'}),
        h('div', {class:'fl-board-actions'},
          h('span', {id:'fl-prepare-board-slot', style:'display:contents'}),
          h('span', {id:'fl-fast-connect', style:'display:contents', hidden:true})),
        h('p', {id:'fl-storage-limit', class:'fl-hint', hidden:true})),
      h('p', {id:'fl-usb-direct-hint', class:'fl-hint', hidden:true},
        '只接刷机 USB 即可。让板卡进入下载模式后，按 USB 位置选板。核对板号后，可刷写板卡或制作启动卡、量产卡。'),
      h('div', {id:'fl-target-picker', class:'fl-discovery'}),
      h('p', {id:'fl-fast-attach-hint', class:'fl-hint', hidden:true},
        '请按物理 USB 位置确认本次目标。选择 USB 设备用于本次刷机。'),
      h('div', {class:'fl-board-storage'},
        h('div', {id:'fl-fast-disk', class:'fl-discovery', hidden:true},
          h('label', {id:'fl-fast-disk-field', class:'ft-field'})),
        h('p', {id:'fl-fast-disk-status', class:'fl-hint', role:'status', hidden:true}),
        h('details', {id:'fl-fast-disk-tools', class:'fl-details', hidden:true},
          h('summary', {id:'fl-fast-tools-summary'}),
          h('div', {class:'fl-board-storage-actions'},
            h('span', {id:'fl-fast-read-disks-slot', style:'display:contents'}),
            h('label', {id:'fl-fast-inventory-options', class:'ft-check', hidden:true},
              h('input', {id:'fl-fast-read-versions', type:'checkbox'}), '同时读取分区与系统版本'),
            h('span', {id:'fl-fast-manual-disks-slot', style:'display:contents'}))),
        h('div', {class:'fl-board-storage-actions'},
          h('span', {id:'fl-read-nor-slot', style:'display:contents'}),
          h('span', {id:'fl-read-versions-slot', style:'display:contents'})),
        h(BoardStorage, null)),
      h('div', {class:'fl-board-maintenance'},
        h('details', {id:'fl-identity', class:'fl-details', hidden:true})));
  }

  function WriteSection() {
    return h('section', {id:'fl-write-section', class:'fl-section', 'aria-labelledby':'fl-replace-title'},
      h('h3', {id:'fl-replace-title'}, '写入目标与方式'),
      h('div', {class:'fl-inputs'},
        h('label', {id:'fl-mode-field', class:'ft-field fl-mode-field'}),
        h('label', {id:'fl-loader-field', class:'ft-field', hidden:true})),
      h('label', {id:'fl-ec-field', class:'ft-check', hidden:true}),
      h('fieldset', {id:'fl-partitions-field', hidden:true},
        h('legend', {class:'visually-hidden'}, '分区内容与替换文件'),
        h('div', {id:'fl-partition-setup', class:'fl-partition-setup', hidden:true},
          h('p', {id:'fl-partition-setup-note', class:'fl-hint', role:'status'}),
          h('span', {id:'fl-partition-read-slot', style:'display:contents'})),
        h('div', {id:'fl-partition-list'},
          h('div', {id:'fl-partition-tools', class:'fl-partition-tools'}),
          h('div', {class:'fl-partition-heading', 'aria-hidden':'true'},
            h('span', null, '分区'), h('span', {id:'fl-current-heading'}, '板上现有内容'),
            h('span', null, '将写入的文件')),
          h('div', {id:'fl-current-layout'}), h('div', {id:'fl-partitions'}))));
  }

  function WorkspaceFrame({close}: {close: () => void}) {
    return h(Fragment, null,
      h('div', {id:'fl-heading', class:'fl-head'},
        h('div', null, h('strong', {id:'fl-title'}), h('small', {id:'fl-board', 'data-i18n-ignore':''}),
          h('div', {id:'fl-usb-link', class:'fl-usb-link', hidden:true, 'aria-live':'polite'})),
        h('div', {class:'fl-head-actions'}, h('button', {id:'fl-history', type:'button'}, '刷机记录'),
          h('button', {id:'fl-close', type:'button', onClick:close}, '关闭'))),
      h('ol', {id:'fl-stage-navigation', class:'fl-stage-list', 'aria-label':'刷机阶段'}),
      h('div', {id:'fl-stage-body', tabIndex:-1},
        h('div', {id:'fl-setup'},
          h('section', {id:'fl-bound-boards', class:'fl-section', 'aria-labelledby':'fl-bound-boards-title', hidden:true}),
          h('section', {id:'fl-preview-overall', class:'fl-section', hidden:true, 'aria-label':'正在预览写入范围'}),
          h('div', {id:'fl-purpose', class:'fl-section', hidden:true}),
          h(ImageSection, null), h(BoardSection, null),
          h('section', {id:'fl-fast', class:'fl-section', 'aria-label':'镜像包 URL', hidden:true}),
          h(WriteSection, null)),
        h('section', {id:'fl-review', class:'fl-section', 'aria-labelledby':'fl-review-title', hidden:true},
          h('h3', {id:'fl-review-title'}, '预计写入后布局'),
          h('div', {id:'fl-preview', class:'fl-preview'}),
          h('label', {id:'fl-keep-field', class:'ft-check', hidden:true}),
          h('div', {id:'fl-review-backup'})),
        h('section', {id:'fl-execution', class:'fl-section fl-execution', 'aria-labelledby':'fl-execution-title', hidden:true},
          h('div', {id:'fl-execution-meters'}),
          h('dl', {id:'fl-results', class:'fl-connections'}),
          h('p', {id:'fl-result-firmware', class:'fl-hint', 'data-i18n-ignore':'', hidden:true}),
          h('div', {id:'fl-result-backup'})),
        h('fieldset', {id:'fl-recovery-field', class:'fl-alert', hidden:true}),
        h('details', {id:'fl-task-details', class:'fl-details', hidden:true})),
      h('div', {id:'fl-footer', class:'ft-actions fl-actions'},
        h('div', {class:'fl-messages'}, h('p', {id:'fl-pairing-hint', role:'status'}),
          h('p', {id:'fl-status', role:'status'}),
          h('p', {id:'fl-task-status', role:'status'}),
          h('p', {id:'fl-bound-run', role:'status', hidden:true})),
        h('span', {id:'fl-edit-actions', style:'display:contents'}),
        h('label', {id:'fl-target-storage-field', hidden:true}), h('div', {id:'fl-confirm-options'}),
        h('span', {id:'fl-run-actions', style:'display:contents'})));
  }

  function mountWorkspaceFrame(byId: (id: string) => HTMLElement, close: () => void) {
    // Keep the panel hosts mounted while the workflow updates their contents.
    render(h(WorkspaceFrame, {close}), byId('flash-dialog'));
    const title = byId('fl-title');
    function setTitle(flow: FlashWorkspaceFlow) { render(titles[flow], title); }
    setTitle('normal');
    return setTitle;
  }

  interface Panels {
    progress(view: FlashWorkspaceProgress): void;
    confirmation(visible: boolean): void;
  }
  function mountWorkspace(byId: (id: string) => HTMLElement, handlers: Handlers, panels: Panels) {
    const edit = byId('fl-edit-actions'), run = byId('fl-run-actions'), navigation = byId('fl-stage-navigation');
    const backupSlots = {setup:byId('fl-board-backup'), review:byId('fl-review-backup'), run:byId('fl-result-backup')};
    const links = byId('fl-backup-files'), backupField = byId('fl-keep-field');
    backupField.textContent = '';
    let backupScope = '', backupVisible = false, retainBackup = false;
    function showPanels(v: View, phase: ReturnType<typeof workspacePhase>) {
      const {stage, reading} = phase;
      byId('fl-setup').hidden = stage !== 'setup';
      if (stage !== 'setup' || reading || v.flow !== 'normal') byId('fl-target-storage-field').hidden = true;
      const reviewVisible = stage === 'review' && v.reviewAvailable;
      byId('fl-review').hidden = !reviewVisible;
      if (links.parentNode !== backupSlots[stage]) backupSlots[stage].appendChild(links);
      const flash = v.task?.flash, candidate = v.reviewedSelection || v.plan || flash?.prepared_plan;
      const nextScope = v.task?.id || candidate?.id || candidate?.plan_id || '';
      if (backupScope !== nextScope) {
        backupScope = nextScope;
        retainBackup = false;
      }
      backupVisible = stage === 'review' && !!(v.selecting && flash?.temporary_snapshot && flash.nor_before
        || candidate?.can_backup_nor && !flash?.nor_before && v.norBackupSupported);
      backupField.hidden = !backupVisible;
      const backupLocked = v.busy || v.submissionUnknown;
      render(h(Fragment, null, h('input', {id:'fl-keep-backup', type:'checkbox', checked:retainBackup, disabled:backupLocked,
        onChange:event => {
          if (backupVisible && !backupLocked) retainBackup = event.currentTarget.checked;
        }}), tr('保留写前 NOR 备份供下载')), backupField);
      panels.confirmation(v.flow !== 'ram' && stage !== 'run' && !reading && !v.otherPreparation);
      panels.progress({...phase, flow:v.flow, task:v.task, preview:v.preview, active:v.active, selecting:v.selecting,
        previewVisible:v.busy || !!v.preview || v.previewInSelection, reviewVisible, builtinLayout:v.builtinLayout});
    }
    function show(v: View) {
      const phase = workspacePhase(v), buttons = actionButtons(v, phase);
      const dialog = byId('flash-dialog');
      if (dialog.dataset.stage !== phase.stage) {
        dialog.dataset.stage = phase.stage;
        byId('fl-stage-body').scrollTop = 0;
      }
      render(h(StageSteps, {stage:phase.stage}), navigation);
      render(!buttons.plan.hidden && !v.planReady && v.pairingHint ? tr(v.pairingHint) : null, byId('fl-pairing-hint'));
      render(h(Buttons, {actions:editActions, state:buttons, handlers}), edit);
      render(h(Buttons, {actions:runActions, state:buttons, handlers}), run);
      showPanels(v, phase);
    }
    return {show, retainBackup:() => backupVisible && retainBackup};
  }
  type RecoveryBinding = FlashRecoveryBinding;
  function mountFlashNotices($: (id: string) => HTMLElement) {
    const status = $('fl-status'), task = $('fl-task-status'), skipped = $('fl-result-firmware');
    const usbErrors = new Map([
      ['bundled flashing executor is unavailable', '刷机组件不可用。请检查工位安装，恢复后重新检测 USB。'],
      ['USB discovery is unavailable; retained tasks can still be managed', '暂时无法检测 USB。仍可查看和管理原有任务。'],
      ['USB connection changed during capability detection', 'USB 连接已变化，请重新检测 USB。'],
      ['selected USB flash target is missing or ambiguous', '无法确认所选设备。请检查接线，重新检测 USB 后按端口选板。'],
    ]);
    for (const host of [status, task, skipped]) host.textContent = '';
    function syncTaskNotice() {
      task.hidden = !!status.textContent && status.textContent === task.textContent;
    }
    return {
      status(message: string, failed = false) {
        const usbError = usbErrors.get(message);
        status.dataset.error = failed || usbError ? 'true' : '';
        // Keep the source text so the page translator can switch back after a
        // preview or task was opened in English, without reissuing the action.
        render(usbError || message, status);
        syncTaskNotice();
      },
      task(message: string) { render(message, task); syncTaskNotice(); },
      skippedFirmware(tables: Set<string>) {
        skipped.hidden = !tables.size;
        render(tables.size > 0 ? tr('包内 NOR 固件已跳过') + ' · ' + [...tables].join('、') : null, skipped);
      },
    };
  }

  function mountRecovery(root: HTMLElement, release: (binding: RecoveryBinding, reason: string) => void) {
    let binding: RecoveryBinding | null = null;
    let locked = false;
    let reason = '';

    function paint() {
      root.hidden = !binding;
      render(h(Fragment, null,
        h('legend', null, tr('恢复占用待处理')),
        h('p', null, tr('执行器退出尚未确认。仅在你已确认外部刷机进程停止后释放占用；释放不表示写入成功，也不改变原任务结果。')),
        h('label', {class:'ft-field'}, tr('确认依据'),
          h('input', {id:'fl-recovery-reason', type:'text', maxLength:1000, disabled:locked, value:reason,
            placeholder:tr('填写已确认进程停止的检查方式和结果'), onInput:event => {
              reason = event.currentTarget.value;
              paint();
            }})),
        h('button', {id:'fl-release', type:'button', disabled:locked || !binding?.attemptId || !reason.trim(),
          onClick:() => { if (binding?.attemptId && !locked && reason.trim()) release(binding, reason.trim()); }},
        tr('确认外部刷机进程已停止，释放占用'))), root);
    }

    return function show(next: RecoveryBinding | null, busy = false) {
      if (next?.taskId !== binding?.taskId || next?.attemptId !== binding?.attemptId) reason = '';
      binding = next;
      locked = busy;
      paint();
    };
  }

  interface DownloadReview {
    title: string; description: string; label: string; board: string;
    choices?: {value: string; text: string}[];
    fieldLabel?: string;
  }

  function mountDownloadReview(root: HTMLDialogElement) {
    root.textContent = '';
    let pending: {view: DownloadReview; resolve: (choice: string | null) => void} | null = null;
    let choice = '';

    function finish(confirmed: boolean) {
      if (!pending || confirmed && (!root.open || pending.view.choices && !choice)) return;
      const {resolve} = pending;
      pending = null;
      if (root.open) root.close();
      resolve(confirmed ? choice : null);
    }

    function paint(view: DownloadReview) {
      render(h(Fragment, null,
        h('div', {class:'agent-share-head'}, h('strong', {id:'fl-reenter-title'}, tr(view.title))),
        h('p', {id:'fl-reenter-board', 'data-i18n-ignore':''}, view.board),
        h('p', {id:'fl-reenter-description'}, tr(view.description)),
        h('label', {id:'fl-builtin-layout-field', class:'ft-field', hidden:!view.choices}, tr(view.fieldLabel || '内置分区表'),
          h('select', {id:'fl-builtin-layout-choice', value:choice, onChange:(event: import('preact').TargetedEvent<HTMLSelectElement>) => {
            choice = event.currentTarget.value;
            paint(view);
          }}, view.choices?.map(item => h('option', {key:item.value, value:item.value}, item.text)))),
        h('div', {class:'ft-actions'},
          h('button', {id:'fl-reenter-cancel', type:'button', autofocus:true, onClick:() => finish(false)}, tr('稍后')),
          h('button', {id:'fl-reenter-submit', type:'button', class:'pri', disabled:!!view.choices && !choice,
            onClick:() => finish(true)}, tr(view.label)))), root);
    }

    root.addEventListener('cancel', event => { event.preventDefault(); finish(false); });
    return {
      isOpen: () => root.open,
      close: () => finish(false),
      ask(view: DownloadReview): Promise<string | null> {
        if (root.open || pending) return Promise.resolve(null);
        return new Promise(resolve => {
          pending = {view, resolve};
          choice = view.choices?.[0]?.value ?? '';
          paint(view);
          root.showModal();
        });
      }
    };
  }

  return {mountWorkspaceFrame, mountWorkspace, mountRecovery, mountDownloadReview, mountFlashNotices};
})(window);
