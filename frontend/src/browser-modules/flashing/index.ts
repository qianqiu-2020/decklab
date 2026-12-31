import {createClient, taskError as requestError, errorMessage as taskErrorMessage} from '../tasks/client';
import {phaseLabel} from '../tasks/presentation';
import type {imageStore as imageStoreModule} from '../image-store';
import type {imageWorkspaces} from '../image-workspaces';
import {mountFlashTaskRecord} from './evidence/task-record';
import {mountCatalogue, mountInspectedCatalogue} from './evidence/catalogue';
import {mountBoundBoards, type BoundBoardsOptions} from './evidence/bound-boards';
import {createControlledDownload, createDownloadPreparation} from './evidence/controlled-download';
import {createDeviceLaunch} from './evidence/device-launch';
import {mountEEPROM, matchesEEPROMPort, type EEPROMHandoff} from './evidence/eeprom';
import {mountFastbootSequence} from './evidence/fastboot-sequence';
import {mountFirmwareInputs} from './evidence/firmware-inputs';
import {mountImageDelete} from './evidence/image-delete';
import {mountImageInputs} from './evidence/image-inputs';
import {createImagePreparation, mountImagePreparation} from './evidence/image-preparation';
import {createImageSelection} from './evidence/image-selection';
import {createImageTransfer} from './evidence/image-transfer';
import {createPackageSource} from './evidence/package-source';
import {planPreview} from './evidence/plan-preview';
import {createPreviewSubmission, needsDevicePreparation} from './evidence/preview-submission';
import {mountProgress} from './evidence/progress';
import {createStorageInventory, k3PriorityDisk} from './evidence/storage-inventory';
import {mountReadout, mountSelectors, mountPartitionWorkspace} from './evidence/storage-view';
import {mountStreamSource} from './evidence/stream-source';
import {createTargetEntry, createConnectedTarget, streamTargetHint} from './evidence/target-entry';
import {mountTargets, mountStorageControls, createTargetDiscovery} from './evidence/targets';
import {createTaskObservation} from './evidence/task-observation';
import {createTaskPresentation, failedBeforeWriting} from './evidence/task-presentation';
import {createTaskRestore, createRecoveryNavigation} from './evidence/task-restore';
import {cardMode, mountMedia, selectedMedium} from './evidence/media';
import {createWorkspaceControls} from './evidence/workspace-controls';
import {createWorkspaceLifecycle} from './evidence/workspace-lifecycle';
import {mountWorkspaceFrame, mountWorkspace, mountRecovery, mountDownloadReview, mountFlashNotices} from './evidence/workspace';
import {createWriteConfirmation} from './evidence/write-confirmation';
import {mountReview} from './evidence/write-review';
import type {FlashImageArtifact, FlashImageVerification} from './evidence/image-inputs';
import {pairingHint, scope, query, taskQuery} from './target-scope';
import type {USBOnlyTask, USBOnlyTaskResult} from './evidence/usb-only-download';


type OptionsOf<Factory> = Factory extends (options: infer Options) => unknown ? Options : never;
type ImageStore = ReturnType<typeof imageStoreModule.create>;
type ImageWorkspaces = ReturnType<typeof imageWorkspaces.create>;
type Flow = FlashWorkspaceProgress['flow'];
type Board = FlashBoard;
type Capabilities = FlashCapabilities;
type Artifact = FlashImageArtifact;
type Plan = FlashPlanReceipt;
type Task = FlashTaskReceipt;
type Inspection = FlashInspectionReceipt;
type Wiring = Parameters<OptionsOf<typeof createTargetDiscovery>['setWiring']>[0];
type Candidate = Parameters<OptionsOf<typeof createPackageSource>['show']>[2][number];
type PreviewProgress = NonNullable<ReturnType<OptionsOf<typeof createWorkspaceControls>['view']>['previewProgress']>;
type StorePicker = Parameters<ImageStore['open']>[1];
type FormField = 'fl-firmware-local' | 'fl-files';
type Button = 'fl-download' | 'fl-plan' | 'fl-store' | 'fl-stream-use-builtin' | 'fl-stream-use-normal'
  | 'fl-fast-start' | 'fl-ram-boot' | 'fl-skip-verify';
type Details = 'fl-identity' | 'fl-image-information-details' | 'fl-storage-details';
type Dialog = 'flash-dialog' | 'fl-reenter-dialog';
interface FlashingOptions {
  byId(id: string): HTMLElement;
  fetch: typeof window.fetch;
  formatBytes(bytes?: number | null): string;
  copyText(text: string, silent?: boolean, container?: HTMLElement): boolean;
  clientId?: string;
  isOwner?(): boolean;
  degraded?(): boolean;
  openPendingPorts?: BoundBoardsOptions['openPendingPorts'];
  openWiring?: BoundBoardsOptions['openWiring'];
  canRecoverHolds?(): boolean;
  maintenanceActor?(): string;
  canManageFastbootSequences?(): boolean;
  bindControl(target: Board): void;
  openImageStore: ImageStore['open'];
  storage?(): (() => void) | undefined;
  openImageWorkspace?: ImageWorkspaces['open'];
}

function create(options: FlashingOptions) {
  function $(id: FormField): HTMLInputElement;
  function $(id: Button): HTMLButtonElement;
  function $(id: Details): HTMLDetailsElement;
  function $(id: Dialog): HTMLDialogElement;
  function $(id: string): HTMLElement;
  function $(id: string): HTMLElement { return options.byId(id); }
  const setWorkspaceTitle = mountWorkspaceFrame($, () => {
    closeDownloadConfirmation();
    $('flash-dialog').close();
  });
  const client = createClient(options.fetch);
  const resultClient = {request:client.request, watch:client.watchResult};
  var progressView = mountProgress($, format, function () { return imageTransfer.cancelUpload(); });
  var notices = mountFlashNotices($), status = notices.status;
  var boundBoards = mountBoundBoards({
    byId:$, request:client.request, requestId:id,
    clientId:function () { return options.clientId || window.DeckLabUI?.clientId || ''; },
    isOwner:function () { return !!options.isOwner?.(); },
    degraded:options.degraded,
    openWiring:options.openWiring,
    openPendingPorts:options.openPendingPorts && function (hint) {
      $('flash-dialog').close();
      options.openPendingPorts?.(hint);
    },
    currentTarget:() => board,
    targetSerial:() => board?.target_id ? targetView.linkedSerial(board) || capabilities?.board_serial : undefined,
    dialogOpen:() => $('flash-dialog').open,
    entryOpen:function (includeBusy) {
      return $('flash-dialog').dataset.entry === 'home' && !pageBoard && !task && (includeBusy || !busy) && !preparingBoard
        && !submissionUnknown && !imageTransfer?.active && !plan && !previewTask && !imageInputs?.artifactId;
    },
    status:status,
    openBoard:function (selected) { return open(selected); },
    select:function (target, capabilities, stillBound) {
      return selectTarget(target, true, {target, capabilities}, null, false, stillBound).then(function (result) {
        // targetEntry.select reports its own failures through status() and
        // never rethrows, and a changed connection or a history flow makes it
        // return without adopting the target. Do not let the USB-only success
        // notice overwrite that: only an adopted published target is success.
        if (!capabilities || board?.target_id !== target.target_id
            || target.target_generation && board?.target_generation !== target.target_generation
            || !hasVerifiedDownloadTarget())
          throw new Error('USB 刷机目标没有被网页采用，请重新检测设备。');
        return result;
      });
    },
    watch:function (task, serial, update, current) {
      return client.watchResult<USBOnlyTask, USBOnlyTaskResult>(task, {key:'', serial}, update, current);
    },
    translate:translate
  });
  var imageTransfer = createImageTransfer({
    request:client.request, current:same, scope:scope,
    view:function () {
      return {board:board, sequence:sequence, flow:flow, busy:busy, task:task,
        awaitingSelection:awaitingSelection(task), readingStorage:storage.isStorageRead(task),
        canStageForBoard:!!capabilities && (capabilities.supported !== false || preparationPending())};
    },
    canUpload:function (companion) { return !$(companion ? 'fl-firmware-local' : 'fl-files').disabled; },
    canDownload:function () { return !$('fl-download').disabled; },
    draft:function () { return imageInputs.downloadDraft(); },
    ramSource:ramSource, firmwareSource:function (name) { return firmwareInputs.accepts(name); },
    newRequestId:id, clientId:options.clientId || '', translate:translate, errorMessage:taskErrorMessage,
    busy:function (value) { busy = value; updateControls(); },
    repaint:updateControls, invalidate:invalidatePlan, status:status,
    progress:progressView.setTransfer, notice:progressView.setTransferNotice,
    acceptUpload:function (artifact) { artifacts.push(artifact); },
    uploaded:function (items) { imageSelection.uploaded(items); },
    downloaded:function (artifact) { return imageSelection.downloaded(artifact); },
    afterUpload:function (companion, fileCount) { return imageSelection.afterUpload(companion, fileCount); },
    refreshUploadSelection:function () { imageInputs.setArtifacts(artifacts, imageInputs.artifactId); }
  });
  var review = mountReview($('fl-preview'), format);
  var catalogueView = mountCatalogue($('fl-image-information'), $('fl-image-information-details'), {
    format:format, review:review, client:resultClient, requestId:id, begin:beginTableRevision, apply:useTableRevision, status:status,
    artifact:function (id) { return artifacts.find(function (item) { return item.id === id; }); }
  });
  var showInspectedCatalogue = mountInspectedCatalogue($('fl-package-contents'));
  var packageSource = createPackageSource({
    request:client.request, scope:scope, current:same, paint:updateControls, status:status, progress:setProgress, translate:translate,
    view:function () {
      return {board:board, page:pageBoard, sequence:sequence, epoch:downloadEpoch, workspace:workspaceSession, flow:flow,
        open:$('flash-dialog').open, task:task, selecting:!!workspaceSelection(), reading:storage.isStorageRead(task),
        nor:!!norContext(), norOnly:!!currentNOROnly(), busy:busy, transferring:imageTransfer.active, canPick:!$('fl-store').disabled,
        imageReady:imageReady(), needsDisk:!!needsWorkspaceDisk(), hasCapabilities:!!capabilities, canPlan:!$('fl-plan').disabled,
        awaitingSelection:!!task && awaitingSelection(task)};
    },
    fields:function () {
      var mode = imageInputs.mode();
      return {artifact:artifacts.find(item => item.id === imageInputs.artifactId), companion:firmwareInputs.choice, mode:mode,
        verify:imageInputs.verify, reset:!!capabilities?.reset_after_supported && imageInputs.resetAfter,
        firmware:firmwareInputs.intent(mode), disk:selectors.destination()};
    },
    busy:function (value) { busy = value; },
    show:function (value, review, candidates) {
      inspection = value; payloadCandidates = candidates;
      renderPartitions(); renderStorages(); renderReplacementInfo(review); imageInputs.applyWrite(review.verify || undefined);
    },
    openStore:options.openImageStore, openFastbootSequence:directory => sequences.open(directory),
    select:addSource, fullMode:function () { imageInputs.setMode('full'); },
    ramStatus:ramImageStatus, waitingStatus:imageWaitingForBoard, diskStatus:diskSelectionMessage, capabilityReason:capabilityReason,
    fallbackSource:function () { return $('fl-stream-use-normal').disabled ? undefined : streamFallbackSource(); },
    openNormal:function (origin) { return open(origin, null, false, 'normal'); },
    download:function (url, sha) { imageInputs.restoreDownload(url, sha); return imageTransfer.downloadImage(true); }
  });
  var imagePreparation = createImagePreparation({
    request:client.request, watch:client.watchResult, requestId:id,
    canPrepare:function (hasReceipt) { return flow === 'normal' && (!capabilities || capabilities.image_preparation_supported || hasReceipt); },
    selected:preparationSelected, open:function () { return $('flash-dialog').open; },
    visible:function (artifactId) { return flow === 'normal' && preparationSelected(artifactId); },
    recoveryErrorVisible:function (artifactId) {
      var selected = board, seq = sequence;
      return function () { return same(selected, seq) && artifactId === imageInputs.artifactId; };
    },
    paint:updateControls, status:status,
    completed:function (artifact) { if (workspaceSelection() && packageFile(artifact)) inspectSource(); }
  });
  var preparationView = mountImagePreparation({
    storage:options.storage,
    byId:$, format:format, timing:progressView.preparationStages, cancel:imagePreparation.cancel,
    recover:imagePreparation.recover,
    retry:function (artifactId) {
      var artifact = artifacts.find(function (item) { return item.id === artifactId; });
      imagePreparation.prepare(artifact, null, true);
    },
    copy:function (error) { status(options.copyText(error, true) ? '错误详情已复制' : '复制失败，请手动选中错误详情。'); }
  });
  var selectors = mountSelectors($, format, function () {
    invalidatePlan();
    if (workspaceSelection()) inspectSource();
  }, function () {
    if (board?.fastDiskCheck && selectors.fastDisk()) {
      delete board.fastDiskCheck;
      status('');
    }
    renderSystemInventory();
    updateControls();
  });
  var readout = mountReadout({
    byId:$, format:format, workspaceSelection:workspaceSelection, norOnly:currentNOROnly,
    fastDisk:selectors.fastDisk,
    showBoot:function (refresh) { eeprom.showBoot(refresh); }, showDestinations:selectors.showDestinations,
    view:function () {
      return {flow:flow, task:task, board:board, capabilities:capabilities, inspection:inspection,
        packageInspection:packageSource.inspection};
    }
  });
  var {renderBackups, renderCurrentNOR, renderSystemInventory, renderStorages} = readout;
  var targetView = mountTargets({
    byId:$, select:chooseTarget, discover:discover, bind:function () { if (pageBoard) options.bindControl(pageBoard); }
  });
  var downloadTargets = createTargetDiscovery({
    request:client.request, probe:target => targetEntry.probe(target), current:same, canRefresh:canWatchUSB,
    view:function () { return {board:board, page:pageBoard, sequence:sequence, epoch:downloadEpoch}; },
    canDiscover:function () {
      return !busy && !imageTransfer.active && !downloadControl.recoverable && !(task && ['queued', 'running'].includes(task.state));
    },
    isOpen:function () { return $('flash-dialog').open; },
    canBind:function () { return !!options.isOwner?.(); },
    hasTarget:hasDownloadTarget, readWiring:function (context) { return downloadControl.readWiring(context); },
    reset:resetDiscovery,
    setWiring:function (wiring) { downloadWiring = wiring; },
    setBusy:function (value) { busy = value; },
    verifyIdentity:verifyDownloadIdentity,
    select:selectTarget, draw:renderTarget, controls:updateControls, status:status
  });
  var downloadControl = createControlledDownload({
    request:client.request, watch:client.watchResult, query:query,
    clientId:function () { return options.clientId || window.DeckLabUI?.clientId || ''; },
    actor:() => options.maintenanceActor?.() || 'web',
    view:function () { return {pageBoard:pageBoard, board:board, epoch:downloadEpoch,
      open:$('flash-dialog').open, preparing:preparingBoard, task:task}; },
    hasTarget:hasDownloadTarget, phaseLabel,
    preparing:function (value) { preparingBoard = value; }, uncertain:function (value) { submissionUnknown = value; },
    status:status, paint:updateControls, remember:downloadTargets.remember,
    select:function (target, capabilities) { return selectTarget(target, true, {target:target, capabilities:capabilities}); }
  });
  var downloadPreparation = createDownloadPreparation({
    request:client.request, canRecoverBoard:function () { return !!(options.canRecoverHolds ?? options.isOwner)?.(); },
    control:downloadControl, targets:downloadTargets, discover:async function (preserveBootROM) {
      return !!await downloadTargets.discover(undefined, true, preserveBootROM);
    },
    hasTarget:hasVerifiedDownloadTarget,
    select:selectTarget, start:client.start, confirm:showDownloadDialog, confirming:function () { return downloadReview.isOpen(); },
    view:function () { return {page:pageBoard, board:board, sequence:sequence, epoch:downloadEpoch, flow:flow, task:task,
      preparing:preparingBoard, open:$('flash-dialog').open, uncertain:submissionUnknown, wiring:downloadWiring, capabilities:capabilities}; },
    failedBeforeWriting:failedBeforeWriting, destination:selectors.destination,
    canRead:function () { return storage.canRead(); }, readStorage:function (inventoryOnly) { return storage.read(inventoryOnly); },
    requestId:id, preparing:function (value) { preparingBoard = value; }, paint:updateControls, status:status, translate:translate,
    clientId:function () { return options.clientId || window.DeckLabUI?.clientId || ''; }
  });
  var flashTasks = createTaskRestore({
    request:client.request, query:query, taskQuery:taskQuery, scope:scope, current:same,
    flow:function () { return flow; }, validURL:function (url) { return fastSource.validURL(url); },
    translate:translate, observe:observe, resumePreview:resumePreview,
    unknownSubmission:function (originalId, awaitingReceipt, message) {
      submissionUnknown = true;
      if (awaitingReceipt) requestId = originalId;
      else previewRequestId = originalId;
      status(message, true); updateControls();
    },
    enumerate:downloadTargets.enumerate, replaceTargets:downloadTargets.replace, linkedSerial:targetView.linkedSerial,
    expectedSerial:function () { return pageBoard?.serial; }
  });
  var {loadHistory, operationReference, preparedStream, retainedTask, streamPreparation} = flashTasks;
  var targetEntry = createTargetEntry({
    request:client.request, scope:scope, current:same, loadHistory:loadHistory,
    view:function () { return {page:pageBoard, flow:flow, task:task, busy:busy, preparing:preparingBoard,
      uncertain:submissionUnknown, transferring:imageTransfer.active, open:$('flash-dialog').open}; },
    begin:beginTargetSelection, release:function () { busy = false; updateControls(); },
    restorePage:function (page, original) {
      if (original) { pageBoard = original; downloadTargets.allowManual(true); }
      board = original || page || {}; busy = false; renderTarget(); updateControls();
    },
    rejectIdentity:downloadTargets.rejectIdentity,
    detachManualPage:function () {
      pageBoard = null; downloadTargets.allowManual(false); downloadWiring = null; downloadControl.reset();
    },
    beginManualChoice:function () { workspaceSession = {}; if (flow === 'fast') storage.setFastDisks(null); },
    clearManualChoice:clearTargetSelection,
    manualAllowed:function () { return downloadTargets.manual; }, eligible:targetView.eligible, linkedSerial:targetView.linkedSerial,
    showCapabilities:function (value) { capabilities = value; connectedTarget.renderCapabilities(value); },
    showAttachment:function (selected) {
      downloadTargets.rememberVerifiedPort(selected);
      connectedTarget.showAttachment(selected);
    },
    discover:discover, paint:updateControls, hasTarget:hasDownloadTarget,
    readWiring:function (page) { return downloadControl.readWiring(page); },
    showWiring:function (wiring) { downloadWiring = wiring; updateControls(); },
    showUnselectedImage:function (selected, seq) {
      imageInputs.setArtifacts(artifacts); renderFirmwareOptions('');
      status('请选择下载模式设备。'); updateControls(); imageTransfer.resumeDownload(selected, seq);
      return imageSelection.saved;
    },
    selectedImage:function () { return imageInputs.artifactId; },
    restoreImage:function (image, saved) {
      imageInputs.setMode(saved.mode || 'full'); addSource(image);
      if (saved.firmware?.startsWith('table:')) { imageSelection.restoreSaved(saved); renderFirmwareOptions(saved.firmware); }
      status(flow === 'ram' ? ramImageStatus() : imageWaitingForBoard());
    },
    status:status, translate:translate
  });
  var storage = createStorageInventory({
    view:function () { return {board:board, pageBoard:pageBoard, sequence:sequence, flow:flow, task:task,
      capabilities:capabilities, busy:busy, transferring:imageTransfer.active, submissionUnknown:submissionUnknown}; },
    scope:scope, current:same, request:client.request, operationReference:operationReference, observe:observe,
    reconnect:flashTasks.reconnectInventory, prepareDevice:prepareDevice, hasTarget:hasDownloadTarget,
    open:function () { return $('flash-dialog').open; },
    boardToolsOpen:function () { return ['fl-identity', 'fl-fastboot-sequence']
      .some(id => ($(id) as HTMLDetailsElement).open && !$(id).hidden); },
    norOnly:currentNOROnly, mode:function () { return imageInputs.mode(); },
    setMode:function (value) { imageInputs.setMode(value); },
    applyWrite:function (verify) { imageInputs.applyWrite(verify); },
    begin:beginStorageRead, uncertain:function () { submissionUnknown = true; }, status:status,
    busy:function (value) { busy = value; }, paint:updateControls, reset:resetDiscovery,
    renderSystemInventory:renderSystemInventory, adoptNormal:adoptNormalInventory,
    reopenFast:function (target, cached) { return selectTarget(target, true, cached); },
    showDetails:function (inventory) {
      $('fl-storage-details').open = true;
      status(inventory.inventory_scope === 'physical'
        ? inventory.storages.length ? '已读取磁盘列表。' : '未发现可读取的系统盘。'
        : inventory.versions_supported === false ? '已读取当前系统盘的 GPT 分区表。' : '已读取板上分区和系统版本。');
    },
    fastDisk:selectors.fastDisk, destination:selectors.destination,
    streamDiskSupported:streamDiskSupported, showFastDisks:selectors.showFastDisks
  });
  var showStorageControls = mountStorageControls($, {
    prepare:storage.prepareNormal, readNormal:storage.read, readVersions:() => storage.read(true, true), readFast:storage.prepareFast,
    toggleSlots:storage.toggleSlots, lockFastDisk:function (locked) { selectors.lockFastDisk(locked, activeStreamOnly()); }
  });
  var imageInputs = mountImageInputs({
    byId:$, upload:imageTransfer.upload, directory:function () { openWorkspace(true); }, download:imageTransfer.downloadImage,
    store:function (local) { chooseSource(local ? {source:'local'} : undefined); },
    cancelDownload:imageTransfer.cancelDownload, clear:clearSource, writeOption:changeWriteOption, writeMode:changeMode,
    format:format, select:selectArtifact, openWorkspace:function () { openWorkspace(false); }
  });
  var imageDelete = mountImageDelete({byId:$, format:format,
    begin:function (artifact) { return imageSelection.beginDelete(artifact); }, status:status});
  var firmwareInputs = mountFirmwareInputs({
    byId:$, scope:firmwarePickScope, store:options.openImageStore, upload:imageTransfer.upload, accept:setFirmware, select:setFirmware,
    selectTable:function () { imageSelection.selectFirmwareTable(); },
    firmwareOnly:selectFirmwareOnly, cancel:imagePreparation.cancel,
    retry:function (id) { var item = artifacts.find(function (source) { return source.id === id; }); if (item) imagePreparation.prepare(item, null, true); },
    loaderChanged:function () { rememberImage(); invalidatePlan(); },
    ecChanged:function () { invalidatePlan(); if (workspaceSelection()) inspectSource(); },
    error:function (message) { status(message, true); }
  });
  var fastSource = mountStreamSource({
    byId:$, extended:extendedStream, activeOnly:activeStreamOnly, k1DiskWrite, norSupported:streamNORSupported,
    openStore:options.openImageStore, change:updateControls,
    pickScope:function () {
      if (!board || flow !== 'fast') return;
      var draft = board.fastDraft || (board.fastDraft = {}), epoch = downloadEpoch;
      var pick = draft.pick = {};
      return {chip:capabilities?.chip || board.chip,
        current:function () { return draft === board?.fastDraft && pick === draft.pick && epoch === downloadEpoch && flow === 'fast'; }};
    }
  });
  function clearStorageReceipts() {
    if (!board) return;
    delete board.diskInventory;
    delete board.diskDetails;
    delete board.priorityInventory;
    delete board.fastInventory;
    delete board.fastInventoryReceipt;
  }
  var eeprom = mountEEPROM({
    byId:$, client:resultClient, requestId:id, scope:scope, current:same, port:targetView.portLabel, observe:observe, status:status,
    copyText:options.copyText,
    readPriority:() => storage.read(true, false),
    context:function () { return {board:board, task:task, flow:flow, sequence:sequence, busy:busy || preparingBoard || submissionUnknown,
      identitySupported:(capabilities || board)?.eeprom_identity_supported === true,
      prioritySupported:flow === 'normal' && !board?.card && capabilities?.chip === 'k3'
        && !!capabilities.storage_inventory_preferred && !!capabilities.storage_inventory_supported && storage.canRead(),
      identityWriteSupported:!!options.isOwner?.() && (capabilities || board)?.eeprom_identity_write_supported !== false,
      identityTaskResume:typeof (capabilities?.eeprom_identity_write_supported ?? board?.eeprom_identity_write_supported) === 'boolean',
      needsIdentity:capabilities?.reason === 'board-identity-read-required',
      selecting:!!task && awaitingSelection(task)}; },
    busy:function (value) { busy = value; updateControls(); },
    invalidate:function () {
      capabilities = null;
      clearStorageReceipts();
      if (flow === 'fast') storage.setFastDisks(null);
      selectors.restoreDestination(''); renderSystemInventory(); invalidatePlan();
    },
    refreshIdentity:async function (selected, seq, serial) {
      const generation = selected.target_generation;
      try {
        const {target, capabilities: inspected} = await client.request<FlashTargetProbe>('/api/flash-target', scope(selected));
        if (!same(selected, seq) || selected.target_generation !== generation) return false;
        if (!target?.serial || !target.target_id || target.target_id !== selected.target_id || target.target_generation !== generation || !inspected) return false;
        if (target.serial !== serial || targetView.portOf(target) !== targetView.portOf(selected)
            || selected.serialIdentity && target.serial !== selected.serialIdentity) {
          status('USB 设备身份已变化，请检查当前开发板的接线。', true);
          return false;
        }
        delete selected.pairingIssue;
        Object.assign(selected, target);
        capabilities = inspected;
        downloadTargets.update(target.target_id, target);
        downloadTargets.rememberVerifiedPort(selected);
        connectedTarget.renderCapabilities(inspected);
        connectedTarget.showAttachment(selected);
        return true;
      } catch (error) {
        if (same(selected, seq) && selected.target_generation === generation) {
          const message = error instanceof Error ? error.message : String(error);
          const hint = pairingHint(message);
          if (hint) selected.pairingIssue = {generation, hint};
          else status(message, true);
        }
        return false;
      }
    }
  });

  async function verifyDownloadIdentity(selected: Board, serial: string, current: () => boolean) {
    const target = selected.target_id || selected.id;
    const generation = selected.target_generation || selected.generation;
    const port = targetView.portOf(selected);
    if (!target || !generation || !port || !current()) return null;
    const requestId = id();
    let task: Task;
    try {
      ({task} = await client.request<{task: Task}>('/api/flash-target', {actor:'web', action:'eeprom-read',
        target_id:target, target_generation:generation, expected_serial:serial, request_id:requestId}));
    } catch (error) {
      const code = requestError(error).status;
      if (code && code < 500 && code !== 408 || !current()) throw error;
      const original = new URLSearchParams({request_id:requestId,target_id:target});
      ({task} = await client.request<{task: Task}>('/api/task?' + original));
    }
    const result = await client.watchResult<Task, FlashTargetSnapshot & EEPROMHandoff & {operation?: string}>(task,
      {key:'',targetId:target}, null, current);
    if (!result || !current()) return null;
    if (result.operation !== 'eeprom-read' || result.target_id !== target || !result.target_generation
        || result.serial !== serial || !matchesEEPROMPort(result, port, generation)) {
      throw new Error(translate('任务响应与请求不匹配'));
    }
    const checked = await client.request<FlashTargetProbe>('/api/flash-target', {
      actor:'web',target_id:target,target_generation:result.target_generation});
    if (!current()) return null;
    if (checked.target?.serial !== serial || checked.target.target_id !== target
        || checked.target.target_generation !== result.target_generation || !checked.capabilities
        || targetView.portOf(checked.target) !== targetView.portOf(result)) {
      throw new Error(translate('USB 设备身份已变化，请检查当前开发板的接线。'));
    }
    return checked;
  }
  var sequences = mountFastbootSequence({
    host:$('fl-fastboot-sequence') as HTMLDetailsElement, request:client.request, current:same, observe:observe,
    scope:scope, port:targetView.portLabel, requestId:id, clientId:options.clientId,
    upload:imageTransfer.uploadPayload, cancelUpload:imageTransfer.cancelUpload,
    prepareTarget:function (preserveBootROM) {
      return downloadPreparation.prepareSequence('确认后将重启此板、核对 USB 连接，然后返回核对命令序列。', preserveBootROM);
    },
    view:function () {
      const supported = hasVerifiedDownloadTarget() && capabilities?.custom_fastboot_sequence === true;
      return {board, flow, sequence, busy:busy || preparingBoard || submissionUnknown || !!task && ['queued','running'].includes(task.state),
        canManage:options.canManageFastbootSequences?.() ?? supported, supported,
        canPrepare:!!pageBoard?.serial && !hasVerifiedDownloadTarget()};
    },
  });
  var writeConfirmation = createWriteConfirmation({
    request:client.request, scope:scope, current:same, operationReference:operationReference, requestId:id,
    status:status, observe:observe, inspectSource:inspectSource,
    view:function () {
      var selected = artifacts.find(function (item) { return item.id === imageInputs.artifactId; });
      return {board:board, sequence:sequence, task:task, plan:plan, busy:busy, uploading:imageTransfer.active,
        submissionUnknown:submissionUnknown, requestId:requestId, selectionPlan:selectionPlan,
        selectionRequestId:selectionRequestId, catalogue:packageSource.catalogue, inspection:inspection,
        awaitingSelection:!!task && ['queued','running'].includes(task.state) && awaitingSelection(task)
          && task.id !== confirmedTaskId && !task.flash?.selection_request,
        workspace:!!workspaceSelection(), fullConfirmation:!!fullConfirmation(), packageSelected:!!packageFile(selected),
        resetSupported:!!capabilities?.reset_after_supported,
        retainBackup:flashWorkspace.retainBackup(),
        mode:imageInputs.mode(), bindingRevision:capabilities?.binding_revision};
    },
    selectionFields:function () {
      var mode = imageInputs.mode();
      return {artifactId:imageInputs.artifactId, mode:mode, choose:partitionView.chosen,
        verify:imageInputs.verify, reset:imageInputs.resetAfter, skipEC:firmwareInputs.skipEC,
        firmware:firmwareInputs.intent(mode),
        disk:currentNOROnly() || !packageSource.inspection?.storages.some(function (item) { return item.physical_device; })
          ? '' : selectors.destination()};
    },
    selectionScope:function () {
      return JSON.stringify([packageSource.identity(), inspection?.layout_digest, partitionView.chosen()]);
    },
    busy:function (value) { busy = value; updateControls(); },
    planRequestId:function (value) { requestId = value; },
    uncertain:function () { submissionUnknown = true; },
    planSubmitted:function (current, forReview) {
      if (forReview) preparingReviewTaskId = current.id;
      plan = null; previewProgress = null;
    },
    selectionRequestId:function (value) { selectionRequestId = value; },
    selectionPlan:function (value) {
      selectionPlan = value; renderPlan(value);
      status(norContext() ? '' : '计划已准备，请核对板卡和全部写入范围后开始。');
    },
    confirmSelection:function (current) { confirmedTaskId = current.id; },
    expireCatalogue:function () { packageSource.expire(); selectionPlan = null; }
  });
  var deviceLaunch = createDeviceLaunch({
    request:client.request, scope:scope, query:query, current:same, requestId:id, clientId:options.clientId || '',
    observe:observe, operationReference:operationReference, preparedStream:preparedStream,
    prepareDevice:prepareDevice, invalidatePlan:invalidatePlan, status:status, translate:translate, ramImageStatus:ramImageStatus,
    reprepareStream:function (target) { return prepareDevice('fast', '', undefined, target); },
    readStorage:storage.readFast,
    view:function () {
      return {board:board, pageBoard:pageBoard, task:task, sequence:sequence, epoch:downloadEpoch, flow:flow, busy:busy, requestId:requestId,
        open:$('flash-dialog').open, hasTarget:hasDownloadTarget(), ramSupported:!!capabilities?.ram_boot_supported,
        streamHint:streamTargetHint(capabilities), streamPrepare:!!capabilities?.stream_prepare_only,
        streamPreferUSB3:!!capabilities?.stream_prefer_usb3,
        needsFastInventory:storage.needsFastInventory(), inventoryBeforeWrite:capabilities?.storage_inventory_preferred === true,
        bindingRevision:capabilities?.binding_revision};
    },
    setRequestId:function (value) { requestId = value; },
    busy:function (value, render) { busy = value; if (render !== false) updateControls(); },
    uncertain:function (value) { submissionUnknown = value; },
    artifactId:function () { return imageInputs.artifactId; },
    disabled:function (mode) { return $(mode === 'fast' ? 'fl-fast-start' : 'fl-ram-boot').disabled; },
    values:fastSource.values,
    limitation:function (disk, draft) { return fastSource.limitation(streamDiskSupported(disk), draft); },
    disk:selectors.fastDisk,
    resetAfter:function () { return imageInputs.resetAfter; },
    canChooseLayout:function () {
      return !!canUseStreamBuiltinLayout() && !$('fl-stream-use-builtin').disabled && !downloadReview.isOpen();
    },
    chooseLayout:showDownloadDialog
  });
  var taskPresentation = createTaskPresentation({
    byId:$, writeOptions:imageInputs, status:status, notice:notices.task, format:format, translate:translate, paint:updateControls,
    view:function () {
      return {board:board, task:task, flow:flow, hasCapabilities:!!capabilities, extendedStream:extendedStream(),
        workspace:!!workspaceSelection(), inspection:inspection, selectionPlan:selectionPlan, confirmedTaskId:confirmedTaskId,
        backupKey:renderedBackup, busy:busy, plan:plan, previewTask:previewTask, previewRequestId:previewRequestId,
        previewProgress:previewProgress, loaderSpeed:loaderLinkSpeed, configuration:capabilities?.flash_configuration ?? undefined};
    },
    adoptTask:function (current) { task = current; },
    applyTaskOptions,
    clearPreviewProgress:function () { previewProgress = null; },
    configuration:function (value) { if (capabilities) capabilities.flash_configuration = value; },
    rememberBackupKey:function (key) { renderedBackup = key; },
    awaitingSelection:awaitingSelection, expiredSelection:selectionExpired, missingTarget:missingFlashTarget,
    fastPreparationBlocks:fastPreparationBlocks, streamPreparation:streamPreparation,
    storageRead:storage.isStorageRead, validURL:fastSource.validURL, packageSource:packageSource,
    readout:{backups:renderBackups, system:renderSystemInventory, storages:renderStorages, partitions:renderPartitions},
    review:{
      setInspection:function (value, candidates) { inspection = value; payloadCandidates = candidates; },
      clear:function () { selectionRequestId = ''; selectionPlan = null; review.reset(); },
      accept:function (value) { selectionPlan = value; renderPlan(value); }
    },
    progress:progressView, showTask:function (current, layout, blocked) { return evidence.showTask(current, layout, blocked); },
    restorePreparation:fastSource.restorePreparation, restoreFastDisk:selectors.restoreFastDisk
  });
  function recoveryActor(task: Task, target: Board) {
    const actor = options.maintenanceActor?.();
    if (!actor) return 'web';
    return target.target_id && task.actor === actor ? actor : '';
  }
  var taskObservation = createTaskObservation({
    view:function () { return {board:board, plan:plan, task:task, preview:previewTask, sequence:sequence, busy:busy,
      flow:flow, open:$('flash-dialog').open, hasCapabilities:!!capabilities, requestId:requestId}; },
    current:same, query:query, scope:scope, request:client.request, operationReference:operationReference,
    setFlow:applyFlow, retainedTask:retainedTask, streamPreparation:streamPreparation, preparedStream:preparedStream,
    fastPreparationBlocks:fastPreparationBlocks, resetCancelled:resetCancelled,
    clearCapabilities:function () { capabilities = null; }, adoptCapabilities:restoreCachedCapabilities,
    renderTask:renderTask, showPrepared:showPreparedStream, offerReenter:offerReenter, observeInventory:storage.observeReadout,
    adoptOriginal:function () { submissionUnknown = false; plan = null; },
    translate:translate, status:status, busy:function (value) { busy = value; }, paint:updateControls,
    recoveryActor, maySkip:function () { return !$('fl-skip-verify').disabled; },
    trace:{
      reset:resetEventDisplay, startPage:function (truncated) { evidence.startPage(truncated); }, append:appendEvent,
      flush:function (current, stream) {
        if (stream) { progressView.rememberStream(current.progress); progressView.showStream(current); }
        evidence.flush();
      },
      error:function (message) { evidence.error(message); }, rememberStream:progressView.rememberStream
    }
  });
  var flashWorkspace = mountWorkspace($, {
    edit:editPlan, new:newFlash, 'fast-start':deviceLaunch.startFast, 'ram-boot':deviceLaunch.startRam, plan:makePlan, reenter:showReenter,
    'stream-use-builtin':deviceLaunch.useBuiltinLayout, 'stream-use-normal':useNormalFlash, recover:recover,
    'skip-verify':taskObservation.skipVerification, cancel:taskObservation.cancel, select:writeConfirmation.submitSelection, start:writeConfirmation.start
  }, {progress:progressView.showStage, confirmation:imageInputs.showConfirmation});
  var showRecovery = mountRecovery($('fl-recovery-field'), taskObservation.release);
  var downloadReview = mountDownloadReview($('fl-reenter-dialog'));
  var partitions = mountPartitionWorkspace({
    byId:$, format:format,
    view:function () {
      return {board:board, sequence:sequence, task:task, confirmedTaskId:confirmedTaskId, mode:imageInputs.mode(),
        nor:!!norContext(), busy:busy || imageTransfer.active || submissionUnknown, imageId:imageInputs.artifactId,
        storages:(inspection || capabilities || {}).storages || [], catalogue:packageSource.catalogue,
        packageInspection:packageSource.inspection, payloadCandidates:payloadCandidates, artifacts:artifacts};
    },
    awaitingSelection:awaitingSelection, isPackage:packageFile, sourceIdentity:sourceIdentity, destination:selectors.destination,
    selectionChanged:function () { invalidatePlan(); renderReplacementInfo(null); },
    openImageStore:options.openImageStore, select:addSource, status:status
  });
  var partitionView = partitions.editor;
  var evidence = mountFlashTaskRecord({
    byId:$, request:client.request, formatBytes:options.formatBytes, copyText:options.copyText,
    hasLayout:hasBuiltinLayoutOffer, taskError:taskError, resumeLayout:resumeHistoryLayout
  });
  var cardControls = mountMedia($('fl-purpose'), {
    view:() => ({board, flow, capabilities,
      available:!!board?.serial && !!board.target_id && !board.observingTask && !workspaceSelection() && !task?.flash?.recovery_required,
      locked:busy || preparingBoard || submissionUnknown || downloadControl.unresolved || imageTransfer.active || !!previewTask
        || !!task || !!plan}),
    format,
    change(newPurpose) {
      if (board?.card) {
        imageInputs.setMode('full');
        if (newPurpose) imageInputs.applyWrite('none', false);
        selectors.restoreDestination('');
        ($('fl-fastboot-sequence') as HTMLDetailsElement).open = false;
        $('fl-identity').open = false;
      } else if (newPurpose) {
        imageInputs.applyWrite(writeOptions.verify, !!capabilities?.reset_after_supported && writeOptions.reset_after);
      }
      invalidatePlan();
    },
    scan() {
      if (!board?.card || !capabilities?.removable_media_supported || busy || task || plan || submissionUnknown) return;
      delete board.card.selected;
      delete capabilities.removable_media;
      void storage.read(true, false, undefined, true);
    }
  });
  var workspaceControls = createWorkspaceControls({
    view:function () {
      return {board:board, pageBoard:pageBoard, capabilities:capabilities, flow:flow, sequence:sequence, artifacts:artifacts,
        task:task, previewTask:previewTask, plan:plan, selectionPlan:selectionPlan, busy:busy, preparingBoard:preparingBoard,
        submissionUnknown:submissionUnknown, unresolvedControl:downloadControl.unresolved, wired:!!downloadWiring,
        confirmedTaskId:confirmedTaskId, preparingReviewId:preparingReviewTaskId, previewRequestId:previewRequestId,
        previewProgress:previewProgress};
    },
    byId:$, hasTarget:hasDownloadTarget, format:format, fastDisk:selectors.fastDisk,
    streamDiskSupported:streamDiskSupported, streamSource:fastSource, image:imageInputs, firmware:firmwareInputs,
    preparation:imagePreparation, packages:packageSource, transfer:imageTransfer, eeprom:eeprom, storage:storage, progress:progressView,
    storageView:showStorageControls, workspaceView:flashWorkspace.show,
    recoveryView:(binding, locked) => showRecovery(board && task && recoveryActor(task, board) ? binding : null, locked),
    deleteView:imageDelete.show,
    renderTarget:renderTarget, renderPreparation:renderPreparation, renderCurrentNor:renderCurrentNOR,
    showSkippedFirmware:function () { notices.skippedFirmware(fastFirmwareTables); },
    hasLiveLayout:readout.hasLiveLayout, destination:selectors.destination, lockDestination:selectors.lockDestination,
    workspaceAvailable:function () { return !!options.openImageWorkspace; },
    hostImportAvailable:() => !options.maintenanceActor?.(),
    partitionCount:function () { return partitionView.count; }, paintPartitionRows:paintPartitionRows,
    selectionProgress:function (value) {
      previewProgress = value;
      if (value) setProgress(value.phase, value.done, value.total, true);
      else setProgress('awaiting-selection', 0, 0, false);
    },
    isPackage:function (artifact) { return !!packageFile(artifact); },
    isRamImage:function (artifact) { return !!ramSource(artifact); },
    isNorOnly:function (artifact) { return !!norOnlySource(artifact); },
    currentNorOnly:function () { return !!currentNOROnly(); },
    preparedStream:function (current, selected) { return !!preparedStream(current, selected); },
    prepareOnly:function (candidate) { return !!prepareOnly(candidate); },
    reviewAvailable:review.available, cancellingTask:function () { return taskObservation.cancelling; },
    streamLayoutFallback:function () { return !!streamFallbackSource(); },
    streamMediaMismatch:function () { return !!streamMediaMismatch(); },
    canUseStreamBuiltinLayout:function () { return !!canUseStreamBuiltinLayout(); },
    canReenter:function () { return !!canReenter(); },
    failedBeforeWriting:failedBeforeWriting
  });
  var board: Board | null = null, capabilities: Capabilities | null = null, artifacts: Artifact[] = [];
  var plan: Plan | null = null, task: Task | null = null;
  var flow: Flow = 'normal';
  var pageBoard: Board | null = null, preparingBoard = false, downloadWiring: Wiring = null;
  var downloadEpoch = 0;
  var fastFirmwareTables = new Set<string>();
  var loaderLinkSpeed: number | null = null;
  var sequence = 0, busy = false, requestId = '';
  var workspaceSession = {};
  var selectionRequestId = '', selectionPlan: Plan | null = null, payloadCandidates: Candidate[] = [];
  var inspection: Inspection | null = null;
  var submissionUnknown = false;
  var renderedBackup = '';
  var previewTask: Task | null = null, previewRequestId = '';
  var previewProgress: PreviewProgress | null = null, preparingReviewTaskId = '', confirmedTaskId = '';
  var imageSelection = createImageSelection({
    view:function () {
      return {board:board, sequence:sequence, flow:flow, task:task, open:$('flash-dialog').open,
        selecting:!!workspaceSelection(), reading:storage.isStorageRead(task),
        busy:busy, transferring:imageTransfer.active, submissionUnknown:submissionUnknown, capabilities:capabilities,
        preparingFromImage:preparationPending(), awaitingSelection:awaitingSelection(task), nor:norContext()};
    },
    artifacts:function () { return artifacts; }, replaceArtifacts:function (items) { artifacts = items; },
    image:imageInputs, firmware:firmwareInputs, preparation:imagePreparation, preparationView:preparationView, catalogueView:catalogueView,
    inspectedCatalogue:function () { return packageSource.catalogue?.catalogue; }, showInspectedCatalogue:showInspectedCatalogue,
    isPackage:packageSource.isPackage, isNorOnly:packageSource.isNorOnly, clearPackage:packageSource.clear,
    clearInspection:function () { payloadCandidates = []; inspection = task?.flash?.inspection || null; },
    restoreTaskInspection:function () { inspection = task?.flash?.inspection || null; },
    clearDestination:function () { selectors.restoreDestination(''); },
    hasPartitionOverrides:function () { return !!partitionView.chosen().length; }, assignPartition:partitionView.assign,
    canAutoRead:storage.canAutoRead, read:storage.readForPreview, inspect:inspectSource,
    scope:scope, requestDelete:function (payload) { return client.request('/api/artifact-delete', payload); },
    ramStatus:ramImageStatus, waitingStatus:imageWaitingForBoard, diskStatus:diskSelectionMessage, capabilityReason:capabilityReason,
    normalFlow:function () { applyFlow('normal'); }, renderPartitions:renderPartitions,
    clearReplacement:function () { renderReplacementInfo(null); }, invalidatePlan:invalidatePlan,
    busy:function (value) { busy = value; }, paint:updateControls, translate:translate, status:status
  });
  var writeOptions = imageInputs.loadWriteDefaults(imageSelection.saved?.write_options);
  var connectedTarget = createConnectedTarget({
    byId:$, view:function () {
      return {board:board, page:pageBoard, capabilities:capabilities, flow:flow, sequence:sequence, task:task,
        busy:busy, preparing:preparingBoard, uncertain:submissionUnknown, transferring:imageTransfer.active,
        loaderSpeed:loaderLinkSpeed, wired:!!downloadWiring};
    },
    picker:targetView.show, targets:downloadTargets, canBind:function () { return !!options.isOwner?.(); },
    preparationPending:preparationPending, capabilityReason:capabilityReason, ramStatus:ramImageStatus,
    writeOptions:writeOptions, savedImage:function () { return imageSelection.saved; }, image:imageInputs, firmware:firmwareInputs,
    setArtifacts:function (items) { artifacts = items; }, showFirmware:renderFirmwareOptions,
    prepareImage:imagePreparation.prepare, resumeDownload:imageTransfer.resumeDownload,
    renderSystem:renderSystemInventory, renderPartitions:renderPartitions, renderStorages:renderStorages,
    clearDestination:function () { selectors.restoreDestination(''); },
    replaceBoard:function (selected) { rememberImage(); board = selected; return ++sequence; },
    stopPolling:taskObservation.stopPolling, clearFastDisks:function () { storage.setFastDisks(null); },
    clearPackage:packageSource.clear, clearAttachmentEvidence:clearAttachmentEvidence,
    restoreFastDisks:storage.restoreFastDisks, paint:updateControls, status:status
  });
  var workspaceLifecycle = createWorkspaceLifecycle({
    byId:$, translate:translate, pageHidden:function () { return !!document.hidden; },
    view:function () {
      return {board:board, page:pageBoard, flow:flow, task:task, sequence:sequence, workspace:workspaceSession,
        busy:busy, preparing:preparingBoard, transferring:imageTransfer.active, uncertain:submissionUnknown,
        hasPlan:!!plan, hasPreview:!!previewTask, hasPreparation:!!selectedPreparation(),
        reviewingDownload:downloadReview.isOpen(), unresolvedDownload:downloadControl.unresolved};
    },
    setFlow:function (next) { flow = next; setWorkspaceTitle(next); }, retained:retainedTask, streamPreparation:streamPreparation,
    recoverableDownload:function () { return downloadControl.recoverable; },
    resumeDownload:downloadControl.resume, loadTarget:targetEntry.loadOpened,
    image:function () { return artifacts.find(item => item.id === imageInputs.artifactId); },
    firmware:function () { return artifacts.find(item => item.id === firmwareInputs.choice); },
    ramImage:ramSource, chooseImage:addSource, openImageWorkspace:options.openImageWorkspace,
    reset:{
      state:{
        useBoard:function (selected) { board = selected; return ++sequence; },
        usePage:function (page) { pageBoard = page; }, newSession:function () { workspaceSession = {}; boundBoards.reset(); },
        busy:function (value) { busy = value; }, clearTask:function () { task = null; }, clearAttachmentDraft:clearAttachmentDraft,
        clearPreview:function () { previewTask = null; previewRequestId = ''; },
        clearImageDraft:function () { artifacts = []; selectionRequestId = ''; selectionPlan = null; renderedBackup = ''; },
        wiring:function () { return downloadWiring; }, setWiring:function (value) { downloadWiring = value; }
      },
      targets:downloadTargets, prepareDownload:downloadPreparation, downloadReview:downloadReview, downloadControl:downloadControl,
      observation:taskObservation, packageSource:packageSource, imageInputs:imageInputs, transfer:imageTransfer,
      fastSource:fastSource, writeOptions:writeOptions, eeprom:eeprom, evidence:evidence, notices:notices,
      readout:readout, progress:progressView, rememberImage:rememberImage,
      clearFastDisks:function () { storage.setFastDisks(null); }, clearDestination:function () { selectors.restoreDestination(''); },
      clearPartitions:clearPartitions, clearRecovery:function () { showRecovery(null); }, invalidatePlan:invalidatePlan,
      resetProgress:function () { setProgress('', 0, 0, false); }, discover:discover, renderTarget:renderTarget, paint:updateControls, status:status
    }
  });
  function rememberImage() { return imageSelection.remember(); }
  function selectedPreparation() { return imageSelection.selectedPreparation(); }
  function preparationSelected(artifactId: string) { return imageSelection.preparationSelected(artifactId); }
  function imageReady() { return workspaceControls.imageReady(); }
  function ramSource(...args: Parameters<typeof packageSource.isRamImage>) { return packageSource.isRamImage(...args); }
  function extendedStream() {
    return (capabilities || board)?.stream_flash_extended === true;
  }
  function activeStreamOnly() {
    // A restored task can arrive before the new loader's capabilities.
    return (capabilities || board)?.stream_active_only === true
      || task?.flash?.operation === 'stream-prepare' && task.flash.bootrom_chip === 'k1' && !task.flash.prepared_k1_disk_loader;
  }
  function k1DiskWrite() {
    return (capabilities || board)?.k1_disk_write === true || task?.flash?.prepared_k1_disk_loader === true;
  }
  function streamNORSupported() {
    // Older physical K1 executors shared the ZIP flag but could only write the disk.
    return (capabilities || board)?.stream_nor_supported
      ?? (!k1DiskWrite() || task?.result?.stream_preparation?.media?.includes('nor') === true);
  }
  function streamDiskSupported(disk?: string) {
    if (activeStreamOnly()) return !disk || disk === 'auto' || disk === 'active';
    if (k1DiskWrite()) return !disk || disk === 'auto' || /^(nvme|mmc|usb):[0-3]$/.test(disk);
    if (extendedStream() || !disk || disk === 'auto') return true;
    return (capabilities?.chip || board?.chip) === 'k3' ? /^(nvme|scsi|mmc|usb):[0-3]$/.test(disk) : disk === 'active';
  }
  function renderFirmwareOptions(selected?: string) { return imageSelection.renderFirmwareOptions(selected); }
  function renderPreparation() { return imageSelection.renderPreparation(); }
  function beginTableRevision() { return imageSelection.beginTableRevision(); }
  function useTableRevision(...args: Parameters<typeof imageSelection.useTableRevision>) { return imageSelection.useTableRevision(...args); }
  // The preview hint already explains the failure. Keep its diagnostic and the original task error.
  function previewError(message: string, task?: Task) {
    if (message === 'task cancelled') return translate('预览已取消。');
    if (task?.kind === 'flash-preview' && task.state === 'failed'
        && /^flashing executor reported failure(?:（诊断 [a-f0-9]{12}）)?$/.test(message)) {
      const code = task.flash?.error_code;
      const hint = code === 'nor-storage-unavailable' ? '无法核实板载 NOR 或分区布局，未开始刷写。请核对板卡和固件。只更新系统时，可选「仅刷系统盘」重新预览。'
        : code === 'ec-target-unavailable' ? '无法核实 EC 固件适用的板型，未开始刷写。请核对板卡型号和配套固件。'
        : '';
      if (hint) return message.replace('flashing executor reported failure', translate(hint));
    }
    return message.replace(/。 flashing executor reported failure(?=(?:（诊断 [a-f0-9]{12}）)?$)/, '。');
  }
  function previewStatus(message: string, failed?: boolean, task?: Task) {
    status(failed ? previewError(message, task) : message, failed);
  }
  var previewRestore = planPreview.createPreviewRestore({
    client:resultClient, query:query, current:same, reference:operationReference, mode:imageInputs.mode,
    pendingId:function () { return previewRequestId; },
    enqueue:function (original) { busy = true; previewRequestId = original; updateControls(); },
    finish:function () { busy = false; previewTask = null; updateControls(); },
    clearUnknown:function () { submissionUnknown = false; updateControls(); },
    showProgress:function (current, progress, active) {
      previewTask = current; previewProgress = progress;
      if (current.state === 'cancelled') previewRequestId = '';
      updateControls();
      var measured = current.progress || {};
      setProgress(measured.phase || 'checking-image', measured.done, measured.total, active);
      $('fl-task-details').hidden = false;
      if (!active) progressView.showExecution(false);
      evidence.showLabel(current.id + ' · ' + current.state);
      notices.task(previewError(current.error || '', current));
    },
    restoreDraft:function (intent, source, companion) {
      if (source) artifacts = [source];
      if (companion) artifacts.push(companion);
      if (cardMode(intent.mode) && board) board.card = {mode:intent.mode, selected:intent.media_id};
      else if (intent.mode) imageInputs.setMode(intent.mode);
      imageInputs.applyWrite(intent.verify || undefined, !!intent.reset_after);
      if (intent.loader_source) firmwareInputs.restoreLoader(intent.loader_source);
      if (intent.artifact_id) imageInputs.setArtifacts(artifacts, intent.artifact_id);
      if (intent.firmware_table) renderFirmwareOptions('table:' + intent.firmware_table);
      if (intent.firmware_artifact_id) renderFirmwareOptions(intent.firmware_artifact_id);
      if (!cardMode(intent.mode) && intent.target_storage) selectors.restoreDestination(intent.target_storage);
    },
    restorePlan:function (value, liveInspection) {
      if (cardMode(value.mode) && board) board.card = {mode:value.mode, selected:value.media_id, inspected:value.media && {...value.media}};
      else if (value.mode) imageInputs.setMode(value.mode);
      if (value.loader_source) firmwareInputs.restoreLoader(value.loader_source);
      if (value.firmware_table) renderFirmwareOptions('table:' + value.firmware_table);
      if (value.firmware_artifact_id) {
        for (var component of value.components || []) {
          if (component.id && !artifacts.some(item => item.id === component.id)) artifacts.push(component);
        }
        renderFirmwareOptions(value.firmware_artifact_id);
      }
      plan = value; requestId = id();
      if (liveInspection) { inspection = liveInspection; renderPartitions(); renderStorages(); }
      previewRequestId = ''; previewProgress = null; setProgress('image-ready', 0, 0, false); renderPlan(plan);
      status('计划已准备，请核对板卡和全部写入范围后开始。');
    },
    needsDevicePreparation:needsDevicePreparation, prepareForReview:function (value) { return writeConfirmation.submitPlan(value, true); },
    hasCapabilities:function () { return !!capabilities; },
    useCapabilities:function (latest, targetId) {
      if (targetId) { downloadTargets.update(targetId, latest); downloadTargets.prefer(targetId); }
      capabilities = latest;
    },
    observe:observe, status:previewStatus
  });
  function usePreview(...args: Parameters<typeof previewRestore.show>) { return previewRestore.show(...args); }
  function previewRequest(...args: Parameters<typeof previewRestore.request>) { return previewRestore.request(...args); }
  function adoptPreparedPreview(...args: Parameters<typeof previewRestore.adopt>) {
    return previewRestore.adopt(...args);
  }
  function resumePreview(...args: Parameters<typeof previewRestore.resume>) { return previewRestore.resume(...args); }
  function workspaceSelection() { return workspaceControls.workspaceSelection(task); }
  function changeMode() {
    rememberImage(); invalidatePlan();
    $('fl-storage-details').open = imageInputs.mode() === 'partitions' && !task;
    if (workspaceSelection()) inspectSource();
    else if (!task && storage.canAutoRead()) storage.readForPreview();
    renderReplacementInfo(imageInputs.mode() === 'full' ? packageSource.catalogue : null);
  }
  function translate(value: string) { return window.DeckLabI18n ? window.DeckLabI18n.translate(value) : value; }
  function same(selected: Board | null, seq: number) { return board === selected && sequence === seq; }
  function format(size?: number | null) { return options.formatBytes(size); }
  function id() {
    if (window.crypto && window.crypto.getRandomValues) {
      var values = new Uint8Array(16); window.crypto.getRandomValues(values);
      return Array.from(values, function (value) { return value.toString(16).padStart(2, '0'); }).join('');
    }
    return Date.now().toString(36) + '-' + Math.random().toString(36).slice(2);
  }
  function packageFile(artifact?: Artifact | null) {
    return packageSource.isPackage(artifact);
  }
  function norOnlySource(artifact?: Artifact) { return imageSelection.isNorOnly(artifact); }
  function currentNOROnly() { return imageSelection.currentNorOnly(); }
  function selectFirmwareOnly(...args: Parameters<typeof imageSelection.selectFirmwareOnly>) { return imageSelection.selectFirmwareOnly(...args); }
  function addSource(...args: Parameters<typeof imageSelection.addSource>) { return imageSelection.addSource(...args); }
  function invalidatePlan() {
    imageDelete.dismiss();
    if (plan && board) operationReference(board, null);
    plan = null; requestId = ''; submissionUnknown = downloadControl.recoverable;
    selectionPlan = null; selectionRequestId = '';
    previewProgress = null; progressView.resetPreview();
    review.reset();
    status('');
    updateControls();
  }
  function prepareOnly(value: Plan | null) {
    return planPreview.prepareOnly(value, imageInputs.mode());
  }
  function fullConfirmation() { return workspaceControls.fullConfirmation(task); }
  function systemPlan(value: Plan | null) { return workspaceControls.systemPlan(value); }
  function selectionExpired(current: Task | null) { return workspaceControls.selectionExpired(current); }
  function preparationPending() { return workspaceControls.preparationPending(capabilities); }
  function applyTaskOptions(current: Task) {
    const details = current.flash || {};
    // Scanning the card slots is read-only. Keep the user's current card choice.
    if (board?.card && details.removable) return;
    const original: {verify?: FlashImageVerification; reset_after?: boolean} = current.result?.stream_preparation
      || (details.operation !== 'nor-workspace' && (details.prepared_plan || details.plan)) || writeOptions;
    imageInputs.applyWrite(original.verify || writeOptions.verify, capabilities?.reset_after_supported === true && original.reset_after === true);
  }
  function updateControls() { workspaceControls.update(); sequences?.draw(); boundBoards?.sync(); cardControls.draw(); }
  function awaitingSelection(current: Task | null) { return workspaceControls.awaitingSelection(current); }
  function fastPreparationBlocks(current: Task | null) { return workspaceControls.fastPreparationBlocks(flow, current); }
  function norContext() { return workspaceControls.norContext(task, capabilities); }
  function renderReplacementInfo(...args: Parameters<typeof partitions.showPreview>) { partitions.showPreview(...args); }
  function setProgress(...args: Parameters<typeof taskPresentation.setProgress>) {
    taskPresentation.setProgress(...args);
  }
  function paintPartitionRows() { partitions.paint(); }
  function clearPartitions() { partitions.clear(); }
  function renderPartitions() { partitions.show(); }

  function diskSelectionMessage(artifact?: Artifact) { return workspaceControls.diskSelectionMessage(board, artifact); }
  function needsWorkspaceDisk() { return workspaceControls.needsWorkspaceDisk(); }

  function clearSource() { return imageSelection.clearSource(); }
  function capabilityReason() { return targetEntry.capabilityReason(capabilities); }
  function renderTarget() { connectedTarget.renderTarget(); }
  function selectTarget(...args: Parameters<typeof targetEntry.select>) {
    return targetEntry.select(...args);
  }
  function beginTargetSelection(...args: Parameters<typeof connectedTarget.beginSelection>) { return connectedTarget.beginSelection(...args); }
  function clearAttachmentDraft() { capabilities = null; task = null; inspection = null; payloadCandidates = []; }
  function clearAttachmentEvidence() {
    busy = true; clearAttachmentDraft();
    eeprom.resetBoot();
    renderedBackup = ''; $('flash-dialog').dataset.taskState = ''; renderBackups(); renderSystemInventory(); setProgress('', 0, 0, false);
    invalidatePlan(); clearPartitions();
    evidence.clearTask();
    notices.task('');
    taskObservation.resetTrace();
  }
  function hasDownloadTarget() { return connectedTarget.hasAttachment(); }
  function hasVerifiedDownloadTarget() {
    return hasDownloadTarget() && (!pageBoard?.serial || board?.serial === pageBoard.serial);
  }
  function showDownloadDialog(...args: Parameters<typeof recoveryNavigation.showDownloadDialog>) {
    return recoveryNavigation.showDownloadDialog(...args);
  }
  function canReenter() { return downloadPreparation.canReenter(); }
  function showReenter() { return downloadPreparation.showReenter(); }
  function offerReenter(...args: Parameters<typeof downloadPreparation.offerReenter>) { return downloadPreparation.offerReenter(...args); }
  function prepareDevice(...args: Parameters<typeof downloadPreparation.prepare>) { return downloadPreparation.prepare(...args); }
  function resetDiscovery(keepWiring?: boolean) { workspaceLifecycle.resetDiscovery(keepWiring); }
  function canWatchUSB() { return !boundBoards.active() && workspaceLifecycle.canWatchUSB(); }
  function discover(expectedTargetId?: string) { return downloadTargets.discover(expectedTargetId); }
  function renderPlan(value: Plan) {
    if (value.reset_after) status('本次写入和所选校验成功后，将自动复位；复位请求不自动重发。');
    renderReplacementInfo(value);
    const disk = selectors.destination(), inventory = board?.diskInventory;
    let reason = '';
    if (capabilities?.chip === 'k3' && inventory?.read_only && disk) {
      if (selectors.manualDestination()) reason = '手动选择';
      else if (k3PriorityDisk(inventory) === disk)
        reason = inventory.priority_source?.startsWith('eeprom:') ? '按启动介质匹配' : '唯一可用系统盘';
    }
    review.show(value, {observed:task && task.flash || {}, inventory, capabilities:capabilities ?? undefined,
      diskOrigin:reason ? {disk,reason} : undefined,
      nor:norContext(), prepareOnly:!!prepareOnly(value), beforeComparison:partitions.beforeComparison});
  }
  var previewSubmission = createPreviewSubmission({
    view:function () {
      return {board:board, page:pageBoard, capabilities:capabilities, sequence:sequence, flow:flow,
        allowed:$('flash-dialog').open && !$('fl-plan').disabled && !$('fl-plan').hidden,
        preparing:!!preparationPending(), hasTarget:hasDownloadTarget()};
    },
    fields:function () {
      const card = board?.card;
      return {card, artifactId:imageInputs.artifactId, mode:imageInputs.mode(), verify:imageInputs.verify,
        reset:imageInputs.resetAfter, disk:card ? selectedMedium(board, capabilities)?.id || '' : selectors.destination(), norOnly:!!currentNOROnly()};
    },
    choose:partitionView.chosen, firmware:function (mode) { return firmwareInputs.intent(mode, true); },
    prepare:function (description) { return prepareDevice('normal', description); },
    autoRead:storage.canAutoRead, readStorage:storage.readForPreview,
    scope:scope, requestId:id, current:same, remember:operationReference, request:previewRequest,
    begin:function (id) { invalidatePlan(); busy = true; previewTask = null; previewRequestId = id; updateControls(); },
    finish:function () { busy = false; previewTask = null; updateControls(); },
    readyToWait:function (message) {
      $('fl-stage-body').scrollTop = 0; setProgress('checking-upload', 0, 0, true); status(message);
    },
    normalize:planPreview.normalizePreview, adoptLoader:adoptPreparedPreview, showPrepared:usePreview,
    inspection:function (value) { inspection = value; renderPartitions(); renderStorages(); },
    accept:function (value) {
      plan = value; requestId = id();
      previewRequestId = ''; previewProgress = null; setProgress('image-ready', 0, 0, false);
    },
    prepareForReview:function (value) { return writeConfirmation.submitPlan(value, true); },
    renderPlan:renderPlan, prepareOnly:planPreview.prepareOnly,
    reject:function (uncertain) { if (uncertain) submissionUnknown = true; else previewRequestId = ''; },
    observe:observe, status:previewStatus
  });
  function makePlan() { return previewSubmission.start(); }
  function renderTask(current: Task) { taskPresentation.renderTask(current); }
  function missingFlashTarget(current: Task) { return workspaceControls.missingFlashTarget(current); }
  function taskError(current: Task) { return taskPresentation.taskError(current); }
  function streamFallbackSource() {
    if (task) return taskPresentation.streamLayoutFallback() ? task.flash : undefined;
    if (flow !== 'fast' || !capabilities?.stream_flash_supported || board?.observingTask || busy || preparingBoard || submissionUnknown) return;
    const url = fastSource.normalURL();
    if (url) return {source_url:url};
  }
  function streamMediaMismatch() { return taskPresentation.streamMediaMismatch(); }
  function canUseStreamBuiltinLayout() { return taskPresentation.canUseStreamBuiltinLayout(); }
  function hasBuiltinLayoutOffer(current: Task | null) { return taskPresentation.hasBuiltinLayoutOffer(current); }
  function resetEventDisplay() {
    fastFirmwareTables.clear();
    loaderLinkSpeed = null;
    progressView.resetTask();
    evidence.reset();
  }
  function appendEvent(event: Parameters<NonNullable<OptionsOf<typeof createTaskObservation>['trace']['append']>>[0]) {
    if (event.event === 'firmware-skipped' && event.partition) fastFirmwareTables.add(event.partition);
    const measured = event.usb_link_speed;
    const speed = event.event === 'usb-link' && typeof measured === 'number' && Number.isInteger(measured) && targetView.speedLabel(measured);
    if (speed && measured !== undefined) loaderLinkSpeed = measured;
    evidence.append(event, speed || undefined);
  }
  function restoreCachedCapabilities(value: Capabilities, current: Task) {
    capabilities = value;
    applyTaskOptions(current);
    // Rendering the full capabilities panel would reset image and partition choices.
    updateControls();
  }
  function resetCancelled(...args: Parameters<typeof workspaceLifecycle.resetCancelled>) { workspaceLifecycle.resetCancelled(...args); }
  function showPreparedStream(prepared: FlashStreamPreparationReceipt) {
    downloadTargets.update(prepared.target_id, {target_generation:prepared.target_generation,
      mode:'loader', usb_link_speed:board?.usb_link_speed});
    taskPresentation.showPreparedStream(prepared);
  }
  function observe(...args: Parameters<typeof taskObservation.observe>) { taskObservation.observe(...args); }
  function adoptNormalInventory(...[target, generation, refreshedCapabilities, current, inventory]:
    Parameters<OptionsOf<typeof createStorageInventory>['adoptNormal']>) {
    if (!board) return;
    // Refreshing metadata cannot redirect a manual selection to another disk.
    // A changed attachment or drive requires a new choice even with a valid default.
    const manual = current.flash?.operation === 'storage-inventory' && selectors.manualDestination();
    const previous = manual && generation === board.target_generation
      ? board.diskInventory?.storages.find(d => d.id === selectors.destination() && d.capacity_verified) : undefined;
    const keep = previous && inventory.storages.some(d => d.id === previous.id && d.capacity_verified && d.size === previous.size);
    Object.assign(board, target, {target_generation:generation, observingTask:false,
      diskInventory:inventory.removable ? undefined : inventory, priorityInventory:inventory.boot_priority_editable ? current : null});
    capabilities = refreshedCapabilities; task = null; inspection = null;
    $('flash-dialog').dataset.taskState = '';
    notices.task('');
    selectors.restoreDestination(keep ? previous.id : '', manual);
    renderTarget(); renderStorages(); renderSystemInventory(); renderPartitions();
    setProgress('', 0, 0, false); updateControls();
  }
  function beginStorageRead() {
    if (capabilities?.chip === 'k1') {
      // Never show old disks or GPT data if a new read fails.
      clearStorageReceipts();
      capabilities = {...capabilities, storages:[]};
      renderSystemInventory();
    }
    invalidatePlan(); requestId = id(); busy = true; updateControls();
    packageSource.clear();
    return requestId;
  }
  var recoveryNavigation = createRecoveryNavigation({
    view:function () {
      return {board:board, sequence:sequence, busy:busy, flow:flow, requestId:requestId, previewRequestId:previewRequestId};
    },
    control:downloadControl, recoverLaunch:deviceLaunch.recover, recoverPreview:previewRestore.recover, recoverWrite:taskObservation.findOriginal,
    enumerate:downloadTargets.enumerate, waitForProbe:targetEntry.waitForProbe,
    openFast:function (target, record) { return open(target, record, false, 'fast'); },
    boardName:pageBoardName, nextDownloadEpoch:function () { ++downloadEpoch; }, downloadReview:downloadReview, translate:translate
  });
  function recover() { return recoveryNavigation.recover(); }
  function ramImageStatus() {
    if (pageBoard && !board?.target_id) return '';
    if (!capabilities) return '请选择下载模式设备。';
    return capabilities.ram_boot_reason || (capabilities.ram_boot_supported ? '' : '当前目标不支持内存启动。');
  }
  function imageWaitingForBoard() {
    return pageBoard ? '镜像已选择；请准备当前开发板。' : '镜像已选择；请选择下载模式设备。';
  }
  function pageBoardName() {
    if (!pageBoard) return board ? targetView.targetName(board) : '';
    return (pageBoard.label || pageBoard.key) + ' · SN ' + (pageBoard.serial || translate('序列号待识别'));
  }
  function applyFlow(next: Flow) { workspaceLifecycle.setFlow(next); }
  function open(...args: Parameters<typeof workspaceLifecycle.open>) { return workspaceLifecycle.open(...args); }
  function setFirmware(...args: Parameters<typeof imageSelection.setFirmware>) { return imageSelection.setFirmware(...args); }
  function firmwarePickScope() { return imageSelection.firmwarePickScope(); }
  function openWorkspace(empty: boolean) { workspaceLifecycle.openImageWorkspace(empty); }
  function closeDownloadConfirmation() { recoveryNavigation.closeDownloadConfirmation(); }
  function resumeHistoryLayout(...args: Parameters<typeof recoveryNavigation.resumeHistoryLayout>) { return recoveryNavigation.resumeHistoryLayout(...args); }
  $('flash-dialog').addEventListener('close', function () {
    if (!$('flash-dialog').open) {
      closeDownloadConfirmation();
      imageDelete.dismiss();
      boundBoards.sync();
    }
  });
  function editPlan() {
    invalidatePlan(); setProgress('', 0, 0, false);
    imageInputs.focusMode();
  }
  function newFlash() {
    if (task?.flash && streamMediaMismatch()) {
      fastSource.restoreURL(task.flash.source_url || '');
      discover(task.flash.target_id);
    } else discover();
  }
  function chooseTarget(...args: Parameters<typeof targetEntry.choose>) { targetEntry.choose(...args); }
  function clearTargetSelection() { workspaceLifecycle.clearTargetSelection(); }
  function selectArtifact(id: string) { return imageSelection.selectArtifact(id); }
  function changeWriteOption(verify: boolean) {
    var reviewed = !!plan, selected = !!selectionPlan;
    invalidatePlan();
    if (selected) writeConfirmation.submitSelection(true);
    else if (reviewed && !(task && awaitingSelection(task))) makePlan();
    else if (verify && workspaceSelection()) inspectSource();
  }
  function sourceIdentity() { return packageSource.identity(); }
  function inspectSource() { return packageSource.inspect(); }
  function chooseSource(configuration?: StorePicker) { packageSource.chooseSource(configuration); }
  function useNormalFlash() { return packageSource.useNormalFlash(); }
  if (window.addEventListener) window.addEventListener('decklab-language-change', function () {
    if (!board || !$('flash-dialog').open) return;
    renderTarget(); renderStorages(); renderPartitions();
    selectors.refreshFastDisk();
    $('fl-image-information').dataset.signature = '';
    readout.refreshLanguage();
    renderReplacementInfo(selectionPlan || plan);
    updateControls();
  });
  updateControls();
  return { open: open, refreshUSB() { boundBoards.sync(); return downloadTargets.refreshUSB(); },
    invalidateUSB() { downloadTargets.invalidateUSB(); boundBoards.sync(); },
    discover: function () { return open(null, null, true, 'normal'); },
    refreshWiring: function () {
      boundBoards.refresh();
      if (pageBoard && $('flash-dialog').open && !task && !preparingBoard && !hasDownloadTarget()) discover();
    } };
}

export const flashing = {create};
