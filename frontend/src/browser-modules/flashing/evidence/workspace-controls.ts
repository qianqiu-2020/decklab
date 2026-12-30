import {cardMode, selectedMedium} from './media';
import {sameFlashImage} from './firmware-inputs';
import type {FlashFirmwareInputView, FlashFirmwareJob} from './firmware-inputs';
import type {FlashImageDeleteView} from './image-delete';
import type {FlashImageArtifact, FlashImageInputView} from './image-inputs';
import type {FlashTransferView} from './progress';
import type {FlashStreamSourceView} from './stream-source';
import type {FlashStorageView} from './targets';
import {k1Readout, k1Writable} from './storage-inventory';
import type {FlashRecoveryBinding, FlashWorkspaceFlow, FlashWorkspaceView} from './workspace';

/* Project the current flash workflow into its existing Preact controls. */
export const {createWorkspaceControls} = (function (browser: Window) {
  'use strict';

  interface PartitionTable {format: string; name?: string; selected?: boolean}
  type Plan = FlashPlanReceipt;
  type PreviewProgress = FlashPreviewProgressReceipt;
  type Task = FlashTaskReceipt;
  type Board = FlashBoard;
  type Capabilities = FlashCapabilities;
  type Artifact = FlashImageArtifact;
  interface Preparation extends FlashFirmwareJob {
    result?: {preparation?: {chip_families?: string[]; catalogue?: PartitionTable[]; ec?: {version_text: string}}};
  }
  interface State {
    board: Board | null; pageBoard: Board | null; capabilities: Capabilities | null; flow: FlashWorkspaceFlow;
    sequence: number; artifacts: Artifact[]; task: Task | null; previewTask: Task | null; plan: Plan | null; selectionPlan: Plan | null;
    busy: boolean; preparingBoard: boolean; submissionUnknown: boolean; unresolvedControl: boolean; wired: boolean;
    confirmedTaskId: string; preparingReviewId: string; previewRequestId: string; previewProgress: PreviewProgress | null;
  }
  interface Options {
    view(): State;
    byId(id: string): HTMLElement;
    hasTarget(): boolean;
    format(bytes?: number): string;
    fastDisk(): string;
    streamDiskSupported(disk: string): boolean;
    streamSource: {show(view: FlashStreamSourceView): {system: boolean; ready: boolean}};
    image: {mode(): 'full' | 'partitions'; setMode(mode: 'partitions'): void; applyWrite(mode: 'required'): void;
      artifactId: string; showCompatibility(chip: string | undefined, images: {name: string; families?: string[]}[]): boolean;
      show(view: FlashImageInputView): void};
    firmware: {choice: string; table: string; show(view: FlashFirmwareInputView): boolean};
    preparation: {get(id?: string): Preparation | undefined; isCancelling(job?: Preparation): boolean};
    packages: {readonly catalogue: object | null; readonly inspection: {storages: {physical_device?: string}[]} | null};
    transfer: {active: boolean; retry: boolean; downloading: boolean; cancelPending: boolean; canCancelUpload: boolean; cancellingUpload: boolean};
    eeprom: {showIdentity(): void; showBoot(): void};
    storage: {canRead(): boolean; isStorageRead(task: Task | null): boolean; preferred(): boolean; needsFastInventory(): boolean};
    progress: {showTransfer(view: FlashTransferView): void};
    storageView(view: FlashStorageView): void;
    workspaceView(view: FlashWorkspaceView): void;
    recoveryView(binding: FlashRecoveryBinding | null, locked: boolean): void;
    deleteView(view: FlashImageDeleteView): boolean;
    renderTarget(): void;
    renderPreparation(): void;
    renderCurrentNor(): void;
    showSkippedFirmware(): void;
    hasLiveLayout(): boolean;
    destination(): string;
    lockDestination(locked: boolean): void;
    workspaceAvailable(): boolean;
    hostImportAvailable?(): boolean;
    partitionCount(): number;
    paintPartitionRows(): void;
    selectionProgress(preview: PreviewProgress | null): void;
    isPackage(artifact?: Artifact): boolean;
    isRamImage(artifact?: Artifact): boolean;
    isNorOnly(artifact?: Artifact): boolean;
    currentNorOnly(): boolean;
    preparedStream(task: Task | null, board: Board | null): boolean;
    prepareOnly(plan: Plan | null): boolean;
    reviewAvailable(): boolean;
    cancellingTask(): boolean;
    streamLayoutFallback(): boolean;
    streamMediaMismatch(): boolean;
    canUseStreamBuiltinLayout(): boolean;
    canReenter(): boolean;
    failedBeforeWriting(task: Task | null): boolean;
  }

  const activeTask = (task?: Task | null) => task?.state === 'queued' || task?.state === 'running';
  const awaitingSelection = (task?: Task | null) => task?.progress?.phase === 'awaiting-selection' || task?.flash?.phase === 'awaiting-selection';
  const workspaceSelection = (task?: Task | null) => activeTask(task) && task?.flash?.operation === 'nor-workspace' && awaitingSelection(task);
  const fullConfirmation = (task?: Task | null) => task?.flash?.confirmation_mode === 'full';
  const fastPreparationBlocks = (flow: FlashWorkspaceFlow, task?: Task | null) => flow === 'fast' && task?.state === 'running'
    && awaitingSelection(task) && task.flash?.operation !== 'stream' && task.flash?.write_result === 'not-started' && !task.flash.selection_request;
  const selectionExpired = (task?: Task | null) => task?.state === 'failed' && task.error === 'flash partition selection timed out; storage was not written';
  const missingFlashTarget = (task: Task) => (task.error || '').endsWith(': target-not-found');
  // Supported BootROM targets may still need an image-provided loader before reading the live layout.
  const preparationPending = (capabilities?: Capabilities | null) => capabilities?.can_prepare_from_image === true || capabilities?.preparable === true;
  const norContext = (task: Task | null, capabilities: Capabilities | null) => !!(capabilities?.nor_workspace_supported
    || task?.flash?.nor_before || task?.flash?.operation === 'nor-workspace');
  const systemPlan = (plan?: Plan | null) => !!(plan?.catalogue?.some(table => table.selected && table.format === 'gpt')
    || plan?.components?.some(component => component.label === 'OS'));

  function createWorkspaceControls(options: Options) {
    const {byId: $, storage, streamSource, image, firmware, preparation, packages, transfer, eeprom} = options;

    function companionIssue() {
      const {board, flow, artifacts} = options.view();
      if (flow !== 'normal' || board?.card || image.mode() !== 'full' || !firmware.choice || firmware.table) return '';
      const primary = artifacts.find(item => item.id === image.artifactId);
      const other = artifacts.find(item => item.id === firmware.choice);
      if (sameFlashImage(primary, other))
        return '系统镜像和配套固件是同一份文件。请取消配套固件，或选择当前 OS 包内的 NOR 分区表。';
      const tables = preparation.get(firmware.choice)?.result?.preparation?.catalogue;
      return tables?.some(t => t.selected && t.format === 'gpt' && t.name !== 'partition_flash.json')
        ? '配套固件选中了系统盘分区表。请选择独立 NOR 固件包，或使用当前 OS 包内的 NOR 分区表。' : '';
    }

    function imageReady() {
      if (companionIssue()) return false;
      if (!options.view().capabilities?.image_preparation_supported) return true;
      const ids = [image.artifactId];
      if (!options.view().board?.card && image.mode() === 'full' && !firmware.table) ids.push(firmware.choice);
      return ids.filter(Boolean).every(id => preparation.get(id)?.state === 'completed');
    }

    function needsWorkspaceDisk() {
      const {task} = options.view();
      const disks = workspaceSelection(task) ? task?.flash?.storage_inventory?.storages : undefined;
      const tables = preparation.get(image.artifactId)?.result?.preparation?.catalogue || [];
      return !!disks && disks.length > 1 && !options.destination() && !options.currentNorOnly()
        && (tables.some(table => table.format === 'gpt' && table.name !== 'partition_flash.json')
          || !!packages.inspection?.storages.some(store => store.physical_device));
    }

    function diskSelectionMessage(board: Board | null, artifact?: Artifact) {
      if (board?.card) {
        const boot = board.card.mode === 'boot-card';
        if (artifact && (options.isNorOnly(artifact) || !options.isPackage(artifact) && !(boot && /\.img(?:\.gz)?$/i.test(artifact.name || ''))))
          return boot ? '请选择完整镜像包或启动盘镜像' : '请选择完整镜像包';
        return selectedMedium(board, options.view().capabilities) ? '' : '请选择制卡介质';
      }
      if (!artifact || !board?.diskInventory || image.mode() !== 'full' || options.isNorOnly(artifact) || options.destination()) return '';
      if (k1Readout(board.diskInventory) && !k1Writable(board.diskInventory, options.view().capabilities)) return '';
      return board.diskInventory.storages.length ? '请选择目标系统盘' : '未发现可读取的系统盘。';
    }

    function update() {
      const state = options.view();
      const {board, capabilities, task, previewTask, plan, selectionPlan, pageBoard, flow, sequence,
        busy, preparingBoard, submissionUnknown} = state;
      const observing = !!board?.observingTask;
      const purpose = flow === 'normal' ? board?.card?.mode || (cardMode(plan?.mode) ? plan.mode : undefined) : undefined;
      const medium = purpose && selectedMedium(board, capabilities);
      $('flash-dialog').dataset.purpose = purpose || 'board';
      const available = !!capabilities && capabilities.supported !== false && !observing;
      const preparable = preparationPending(capabilities), active = activeTask(task);
      eeprom.showIdentity();
      const selecting = active && !!task && awaitingSelection(task) && task.id !== state.confirmedTaskId && !task.flash?.selection_request;
      const readingStorage = flow === 'normal' && storage.isStorageRead(task);
      const fastInventory = flow === 'fast' && task?.flash?.operation === 'storage-inventory';
      const readingFastInventory = fastInventory && storage.isStorageRead(task);
      const pickingImage = readingStorage || flow === 'normal' && task?.flash?.operation === 'storage-inventory' && task.state === 'completed';
      const uploadAvailable = selecting || !!board && (!observing || pickingImage);
      const fileInspection = packages.inspection;
      const physicalStores = !!fileInspection?.storages.some(item => item.physical_device);
      const nor = norContext(task, capabilities) && !physicalStores, workspace = workspaceSelection(task);
      const canResolve = !!pageBoard?.serial && !options.hasTarget();
      const fast = !!(board?.target_id && capabilities?.stream_flash_supported && !observing);
      const storageReadable = storage.canRead(), k1 = capabilities?.chip === 'k1';
      const k1NorUnavailable = k1 && capabilities?.nor_workspace_supported === false;
      const k1NorOnly = task?.flash?.k1_nor_only === true && active;
      if (k1NorOnly) {
        image.setMode('partitions');
        image.applyWrite('required');
      }
      const partitionSetup = !purpose && flow === 'normal' && image.mode() === 'partitions' && (!options.partitionCount() || nor && !selecting && !active);
      const canReadPartitions = partitionSetup && (canResolve || storageReadable);
      const targetMissing = task?.state === 'failed' && missingFlashTarget(task);
      const storageReadAction = storageReadable && !active && !targetMissing;
      const readNorWorkspace = (k1 || capabilities?.storage_inventory_preferred === true) && !storage.preferred();
      const listOnly = !purpose && !k1 && capabilities?.storage_inventory_supported === true && storage.preferred();
      $('fl-fast').hidden = flow !== 'fast';
      options.renderTarget();
      const fastLocked = busy || preparingBoard || !!task || submissionUnknown;
      const fastInventoryDraft = readingFastInventory || fastInventory && task?.state === 'completed' && !task.flash?.recovery_required
        || flow === 'fast' && !task && board?.fastDraft?.refreshing;
      const fastSource = streamSource.show({locked:fastLocked && !(fastInventoryDraft && !submissionUnknown),
        diskSupported:options.streamDiskSupported(options.fastDisk()), chipKnown:!!(capabilities || board?.target_id)});
      options.showSkippedFirmware();
      // Preparation can change the companion and selected table, so read them after painting the preparation status.
      options.renderPreparation();
      const artifacts = options.view().artifacts;
      const primary = artifacts.find(item => item.id === image.artifactId);
      const selectedFirmware = !purpose && image.mode() === 'full' && firmware.choice;
      const compatible = image.showCompatibility(capabilities?.chip || board?.chip, artifacts
        .filter(item => item === primary || item.id === selectedFirmware)
        .map(item => ({name:item.name, families:preparation.get(item.id)?.result?.preparation?.chip_families})));
      const onlyNor = options.isNorOnly(primary), companion = artifacts.find(item => item.id === selectedFirmware);
      const ecSource = (companion || primary)?.id, firmwarePreparation = preparation.get(firmware.choice);
      const unsupportedK1Nor = firmware.show({flow, mode:image.mode(), primary, packaged:options.isPackage(primary), norOnly:onlyNor,
        k1NorUnavailable, loaderSources:preparable ? capabilities?.loader_sources || [] : [],
        pending:busy || preparingBoard || transfer.active || submissionUnknown, active, selecting, workspace, observing, pickingImage,
        retryLocked:busy || transfer.active || active, preparation:firmwarePreparation, cancelling:preparation.isCancelling(firmwarePreparation),
        companionNor:options.isNorOnly(companion), companionIssue:companionIssue(), ecSource, ec:preparation.get(ecSource)?.result?.preparation?.ec});
      options.renderCurrentNor();
      eeprom.showBoot();
      $('fl-task-details').hidden = !task;
      const details = task?.flash;
      options.storageView({flow, devicePage:!!pageBoard, targetPresent:!!board?.target_id, canResolve, enterDownload:canResolve && state.wired,
        preparing:preparingBoard, targetMissing, probeReason:capabilities?.reason, preparable, partitionSetup, readPartitions:canReadPartitions,
        inventorySupported:!!capabilities?.storage_inventory_supported, preferBackup:readNorWorkspace, k1, norUnavailable:k1NorUnavailable,
        k1List:k1 && capabilities?.storage_inventory_scope === 'physical',
        normal:{available:storageReadAction, reading:readingStorage, listOnly,
          versions:listOnly && capabilities?.storage_inventory_versions_supported === true,
          prepareLocked:busy || transfer.active || preparingBoard || submissionUnknown || active || state.unresolvedControl || !!previewTask
            || observing || !!details?.recovery_required,
          readLocked:busy || transfer.active || active || submissionUnknown || observing || !storageReadable,
          readout:options.hasLiveLayout() || !!board?.diskInventory || !!(details?.storage_inventory || details?.nor_before || details?.nor_after
            || ['nor-workspace', 'storage-inventory'].includes(details?.operation || ''))},
        fast:{system:fastSource.system, locked:fastLocked, ready:fast, manualSupported:!capabilities?.k1_disk_write && options.streamDiskSupported('usb:0'),
          manualOpen:board?.fastManualDisks === true, readout:!!board?.diskDetails}});
      const deleteVisible = !!image.artifactId;
      const deleteLocked = options.deleteView({board, sequence, visible:deleteVisible, artifact:primary,
        locked:busy || preparingBoard || transfer.active || submissionUnknown || active || observing || !board});
      options.lockDestination(busy || submissionUnknown || (workspace ? transfer.active : preparingBoard || active));
      const requiredSupported = !!purpose || !capabilities || !!capabilities.nor_workspace_supported || (capabilities.verification?.required !== false
        && capabilities.readback_supported !== false && !capabilities.storages?.some(store => store.verify === false));
      image.show({flow, cardMode:purpose, source:primary ? primary.name + ' · ' + options.format(primary.directory_bytes || primary.size) : '',
        sourceLocked:busy || preparingBoard || submissionUnknown || active && !selecting && !pickingImage || !uploadAvailable,
        directoryLocked:busy || preparingBoard || transfer.active || active && !pickingImage || !options.workspaceAvailable(),
        directoryHidden:options.hostImportAvailable?.() === false,
        uploading:transfer.active, retry:transfer.retry, downloading:transfer.downloading, cancelPending:transfer.cancelPending,
        clearable:deleteVisible, clearLocked:deleteLocked, artifactLocked:busy || preparingBoard || submissionUnknown || active,
        modeLocked:k1NorOnly || busy || preparingBoard || submissionUnknown || active && !workspace
          || !workspace && preparable && !capabilities?.modes?.includes('full'),
        allWriteModes:workspace, workspaceVisible:!!primary, workspaceLocked:busy || preparingBoard || transfer.active || active || !options.workspaceAvailable()
          || !(primary && /\.directory$/i.test(primary.name)) && (!capabilities || !!capabilities.image_preparation_supported)
            && preparation.get(image.artifactId)?.state !== 'completed',
        verifyLocked:k1NorOnly || busy || submissionUnknown || (selecting ? transfer.active : preparingBoard || active),
        resetLocked:!!purpose || busy || preparingBoard || transfer.active || submissionUnknown || options.preparedStream(task, board) || active && !selecting
          || (capabilities ? !capabilities.reset_after_supported : active),
        requiredSupported, verifyTitle:requiredSupported ? '' : capabilities?.supported === false || preparable
          ? '回读支持待确认' : '当前下载环境不支持写后回读校验。'});
      options.progress.showTransfer({visible:transfer.active, canCancel:transfer.canCancelUpload, cancelling:transfer.cancellingUpload});
      let previewProgress = state.previewProgress;
      if (nor && selecting && !transfer.active) {
        const preview = details?.preview_progress;
        previewProgress = preview?.active && !selectionPlan && preview.stages ? preview : null;
        options.selectionProgress(previewProgress);
      }
      const confirmFull = fullConfirmation(task);
      $('fl-partitions-field').hidden = !packages.inspection && image.mode() !== 'partitions' && (!selecting || confirmFull);
      $('fl-target-storage-field').hidden = onlyNor || !capabilities && !workspace || (packages.inspection
        ? !packages.inspection.storages.some(item => item.physical_device) : image.mode() !== 'full' && !workspace);
      options.recoveryView(task && details?.recovery_required === true ? {taskId:task.id, attemptId:details.attempt_id} : null, busy || active);
      options.paintPartitionRows();
      const missingDisk = diskSelectionMessage(board, primary);
      const fullMode = image.mode() === 'full';
      const readyImage = imageReady(), chooseDisk = needsWorkspaceDisk();
      options.workspaceView({flow, task, preview:previewTask, plan, hasSelectionPlan:!!selectionPlan, active, selecting,
        fullConfirmation:confirmFull, otherPreparation:fastPreparationBlocks(flow, task), expired:selectionExpired(task),
        confirmedTaskId:state.confirmedTaskId, preparingReviewId:state.preparingReviewId, storageRead:storage.isStorageRead(task),
        busy, uploading:transfer.active, preparingBoard, submissionUnknown, cancelPending:options.cancellingTask(),
        retryBeforeWriting:options.failedBeforeWriting(task), mediaMismatch:options.streamMediaMismatch(), reenter:options.canReenter(),
        fallback:options.streamLayoutFallback(), builtinLayout:options.canUseStreamBuiltinLayout(),
        fastReady:(fast || canResolve) && fastSource.ready && (!fastSource.system || !!options.fastDisk()),
        fastPrepareDevice:canResolve || fast && fastSource.system && capabilities?.storage_inventory_preferred === true
          && !capabilities.stream_prepare_only && storage.needsFastInventory(),
        fastPrepare:capabilities?.stream_prepare_only === true && !task,
        fastPrepared:options.preparedStream(task, board),
        ramReady:(canResolve || !!capabilities?.ram_boot_supported) && options.isRamImage(primary) && compatible,
        ramReason:capabilities?.ram_boot_reason || '', previewPending:!!state.previewRequestId && busy,
        hidePlan:targetMissing || canReadPartitions || readingStorage,
        pairingHint:board?.pairingIssue && board.pairingIssue.generation === board.target_generation
          && !available && !preparable && !canResolve ? board.pairingIssue.hint : '',
        cardMode:purpose,
        planReady:purpose ? !!medium && !missingDisk && !targetMissing && !observing && !!primary && readyImage && compatible
          : !targetMissing && !unsupportedK1Nor && !missingDisk && !observing && (available || preparable || canResolve)
          && !!image.artifactId && readyImage && compatible && !(nor && image.mode() === 'partitions' && !active),
        hasImage:!!primary, prepareDevice:canResolve, preparable, fullMode, unsupportedK1NOR:!purpose && unsupportedK1Nor, missingDisk,
        systemPlan:systemPlan(plan), prepareOnly:options.prepareOnly(plan), nor, chooseDisk,
        needsCatalogue:workspace && options.isPackage(primary) && !packages.catalogue,
        packageReview:workspace && !!packages.catalogue && fullMode || confirmFull && systemPlan(details?.prepared_plan),
        selectionReady:readyImage && compatible && !chooseDisk, reviewedSelection:selectionPlan, reviewAvailable:options.reviewAvailable(),
        previewInSelection:selecting && !!previewProgress?.active, norBackupSupported:!!capabilities?.nor_workspace_supported});
    }

    return {update, imageReady, needsWorkspaceDisk, diskSelectionMessage, awaitingSelection, fastPreparationBlocks, fullConfirmation, workspaceSelection,
      selectionExpired, missingFlashTarget, norContext, preparationPending, systemPlan};
  }

  return {createWorkspaceControls};
})(window);
