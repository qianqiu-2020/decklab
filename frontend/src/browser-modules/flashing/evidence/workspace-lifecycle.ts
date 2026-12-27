import type {FlashImageArtifact} from './image-inputs';

/* Open and resume a workspace without carrying a draft to a different connection. */
export const {createWorkspaceLifecycle} = (function (browser: Window) {
  'use strict';

  type Flow = 'normal' | 'fast' | 'ram';
  type Board = FlashBoard;
  type Task = FlashTaskReceipt;
  type Artifact = FlashImageArtifact;
  interface View {
    board: Board | null; page: Board | null; flow: Flow; task: Task | null; sequence: number; workspace: object;
    busy: boolean; preparing: boolean; transferring: boolean; uncertain: boolean;
    hasPlan: boolean; hasPreview: boolean; hasPreparation: boolean;
    reviewingDownload: boolean; unresolvedDownload: boolean;
  }
  type Verification = 'none' | 'if-supported' | 'required';
  interface ResetState {
    useBoard(board: Board): number;
    usePage(board: Board | null): void;
    newSession(): void;
    busy(value: boolean): void;
    clearTask(): void;
    clearAttachmentDraft(): void;
    clearPreview(): void;
    clearImageDraft(): void;
    wiring(): object | null;
    setWiring(value: object | null): void;
  }
  interface ResetOptions {
    state: ResetState;
    targets: {prefer(id: string): void; resetHints(): void; replace(targets: Board[]): void};
    prepareDownload: {reset(recheck?: boolean): void};
    downloadReview: {close(): void};
    downloadControl: {reset(): void; restore(board: Board): void};
    observation: {stopPolling(): void; resetTrace(): void};
    packageSource: {clear(): void};
    imageInputs: {reset(): void; applyWrite(verify?: Verification, resetAfter?: boolean): void};
    transfer: {reset(): void};
    fastSource: {reset(): void};
    writeOptions: {verify: Verification; reset_after: boolean};
    eeprom: {resetBoot(): void};
    evidence: {clearTask(): void};
    notices: {task(message: string): void};
    readout: {resetSystem(): void; renderBackups(): void; renderStorages(): void; renderSystemInventory(): void};
    progress: {showExecution(show: boolean): void};
    rememberImage(): void;
    clearFastDisks(): void;
    clearDestination(): void;
    clearPartitions(): void;
    clearRecovery(): void;
    invalidatePlan(): void;
    resetProgress(): void;
    discover(targetId?: string): Promise<unknown>;
    renderTarget(): void;
    paint(): void;
    status(message: string): void;
  }
  interface Options {
    byId(id: string): HTMLElement;
    pageHidden(): boolean;
    view(): View;
    setFlow(flow: Flow): void;
    retained(task: Task): boolean;
    streamPreparation(task: Task): boolean;
    reset: ResetOptions;
    recoverableDownload(): boolean;
    resumeDownload(): Promise<unknown>;
    loadTarget(selected: Board, sequence: number, task: Task | null, detect: boolean): Promise<unknown>;
    image(): Artifact | undefined;
    firmware(): Artifact | undefined;
    ramImage(artifact: Artifact): boolean;
    chooseImage(artifact: Artifact): void;
    openImageWorkspace?(artifact: Artifact | null | undefined, choose: (artifact: Artifact) => void, options: {archiveOnly: boolean}): void;
    translate(message: string): string;
  }

  const identity = (board: Board | null) => board?.target_id || board?.serial || board?.key;
  const generation = (board: Board | null) => board?.target_generation || board?.generation;

  function sameEntry(view: View, requested: Board | null) {
    if (!requested) return !view.page;
    if (!view.board) return false;
    const requestedId = identity(requested), requestedGeneration = generation(requested), currentGeneration = generation(view.board);
    if (identity(view.board) !== requestedId
        && (requested.target_id || !view.board.serialIdentity || view.board.serialIdentity !== requestedId)) return false;
    if (requestedGeneration && currentGeneration && requestedGeneration !== currentGeneration) return false;
    const currentConnection = requested.target_id ? view.board.connection_id : view.page?.connection_id || view.board.connection_id;
    return !requested.connection_id || !currentConnection || requested.connection_id === currentConnection;
  }

  function createWorkspaceLifecycle(options: Options) {
    const {byId, translate, reset} = options;
    const {state, targets, observation, packageSource, prepareDownload, imageInputs, writeOptions, readout, evidence} = reset;
    const dialog = byId('flash-dialog') as HTMLDialogElement;
    let opening: object | null = null;

    function setFlow(flow: Flow) {
      options.setFlow(flow);
      dialog.dataset.flow = flow;
      byId('fl-image-title').textContent = flow === 'ram' ? '启动镜像' : '待刷镜像';
    }

    function beginWorkspace(selected: Board, page: Board | null, preserveDownload: boolean, flow: Flow, directUSB: boolean) {
      targets.prefer(selected.target_id || '');
      state.newSession();
      prepareDownload.reset(true);
      reset.downloadReview.close();
      setFlow(flow);
      packageSource.clear();
      reset.rememberImage();
      imageInputs.applyWrite(writeOptions.verify, writeOptions.reset_after);
      const sequence = state.useBoard(selected);
      observation.stopPolling();
      if (!preserveDownload) reset.downloadControl.reset();
      state.usePage(page);
      if (page) reset.downloadControl.restore(page);
      dialog.dataset.entry = page ? 'device' : directUSB ? 'usb' : 'home';
      byId('fl-setup').insertBefore(byId('fl-connect'), byId(page || directUSB ? 'fl-image-section' : 'fl-fast'));
      state.setWiring(null);
      state.busy(false);
      state.clearPreview();
      state.clearAttachmentDraft();
      state.clearImageDraft();
      dialog.dataset.taskState = '';
      reset.progress.showExecution(false);
      observation.resetTrace();
      reset.transfer.reset();
      imageInputs.reset();
      reset.fastSource.reset();
      targets.resetHints();
      reset.clearFastDisks();
      (byId('fl-image-tools') as HTMLDetailsElement).open = false;
      (byId('fl-identity') as HTMLDetailsElement).open = false;
      (byId('fl-fastboot-sequence') as HTMLDetailsElement).open = false;
      (byId('fl-fast-read-versions') as HTMLInputElement).checked = false;
      (byId('fl-image-information-details') as HTMLDetailsElement).open = false;
      reset.clearDestination();
      reset.clearRecovery();
      reset.invalidatePlan();
      evidence.clearTask();
      reset.notices.task('');
      reset.eeprom.resetBoot();
      (byId('fl-storage-details') as HTMLDetailsElement).open = false;
      readout.resetSystem();
      reset.clearPartitions();
      reset.resetProgress();
      readout.renderBackups();
      targets.replace([]);
      reset.renderTarget();
      reset.paint();
      dialog.show();
      reset.status('正在读取刷机能力…');
      return sequence;
    }

    function resetDiscovery(keepWiring = false) {
      const {page, flow} = options.view();
      const wiring = keepWiring ? state.wiring() : null;
      reset.rememberImage();
      observation.stopPolling();
      state.useBoard({...page});
      state.clearAttachmentDraft();
      state.clearPreview();
      prepareDownload.reset();
      state.setWiring(null);
      targets.resetHints();
      if (flow === 'fast') reset.clearFastDisks();
      packageSource.clear();
      dialog.dataset.taskState = '';
      reset.clearDestination();
      reset.clearPartitions();
      readout.renderStorages();
      reset.notices.task('');
      evidence.clearTask();
      observation.resetTrace();
      readout.renderBackups();
      readout.renderSystemInventory();
      reset.resetProgress();
      imageInputs.applyWrite(undefined, writeOptions.reset_after);
      reset.invalidatePlan();
      if (keepWiring) state.setWiring(wiring);
    }

    function resetCancelled(selected: Board, redetect: boolean) {
      state.busy(false);
      if (redetect && dialog.open) {
        state.clearTask();
        void reset.discover(selected.target_id);
        return;
      }
      resetDiscovery();
      reset.status('任务已取消，尚未写盘。可重新选择镜像。');
    }

    function clearTargetSelection() {
      targets.prefer('');
      state.useBoard({});
      observation.stopPolling();
      state.clearAttachmentDraft();
      packageSource.clear();
      readout.renderStorages();
      observation.resetTrace();
      reset.invalidatePlan();
      reset.clearPartitions();
      evidence.clearTask();
      reset.status('选择下载模式设备');
    }

    async function open(requested: Board | null = null, task: Task | null = null, detect: boolean | 'usb' = false, requestedFlow?: Flow) {
      const token = {};
      opening = token;
      try {
        const view = options.view();
        if (view.transferring || view.preparing || !task && view.board && (!requestedFlow || requestedFlow === view.flow)
            && sameEntry(view, requested) && (view.task?.state !== 'completed' || options.retained(view.task))
            && (view.busy || view.task || view.hasPlan || view.uncertain || view.hasPreparation)) {
          dialog.show();
          return;
        }
        const flow = requestedFlow || (task?.kind === 'ram-boot' ? 'ram'
          : task && (task.flash?.operation === 'stream' || options.streamPreparation(task)) ? 'fast' : 'normal');
        // Task recovery can replace the attachment without changing the caller's device row.
        const selected = {...requested};
        if (selected.target_id) selected.discoveryGeneration = generation(selected);
        const page = selected.key && !selected.target_id ? {...selected} : null;
        const preserveDownload = !!page && !!view.page && identity(page) === identity(view.page)
          && page.connection_id === view.page.connection_id;
        // The dedicated shortcut is for boards already in download mode.
        // Keep slot controls in the general workspace, including after returning from this shortcut.
        const directUSB = detect === 'usb' && !requested && !task && flow === 'normal';
        const sequence = beginWorkspace(selected, page, preserveDownload, flow, directUSB);
        if (options.recoverableDownload()) {
          await options.resumeDownload();
          const current = options.view();
          if (options.recoverableDownload() || current.board !== selected || current.sequence !== sequence) return;
        }
        await options.loadTarget(selected, sequence, task, !!detect);
      } finally {
        if (opening === token) opening = null;
      }
    }

    function canWatchUSB() {
      const view = options.view();
      return dialog.open && !options.pageHidden() && dialog.dataset.stage === 'setup' && !opening
        && !view.busy && !view.preparing && !view.transferring && !view.uncertain
        && !view.reviewingDownload && !view.unresolvedDownload && !view.task && !view.hasPlan && !view.hasPreview;
    }

    function openImageWorkspace(empty: boolean) {
      const view = options.view(), firmware = options.firmware();
      const taskId = view.task?.id, openedGeneration = generation(view.board), target = view.board?.target_id;
      const source = empty ? null : options.image();
      let selectedImage = source?.id;
      options.openImageWorkspace?.(source, artifact => {
        const current = options.view();
        const sameWorkspace = dialog.open && current.workspace === view.workspace && current.page === view.page
          && current.flow === view.flow && current.task?.id === taskId;
        // A new import may finish after automatic discovery replaces its provisional board.
        const sameSelection = empty ? !!view.page || !target || target === current.board?.target_id
          : current.board === view.board && current.sequence === view.sequence && generation(current.board) === openedGeneration
            && options.image()?.id === selectedImage;
        if (!sameWorkspace || !sameSelection) throw new Error(translate('板卡已变化，请从已下载重新选择镜像。'));
        if (current.flow === 'ram' && !options.ramImage(artifact))
          throw new Error(translate('请选择一个原始系统镜像包（tar.gz、tgz、tar 或 zip）。'));
        if (firmware) artifact.firmware = firmware;
        options.chooseImage(artifact);
        selectedImage = options.image()?.id;
      }, {archiveOnly:view.flow === 'ram'});
    }

    return {open, setFlow, canWatchUSB, openImageWorkspace, resetDiscovery, resetCancelled, clearTargetSelection};
  }

  return {createWorkspaceLifecycle};
})(window);
