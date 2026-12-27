import {isCardTask, matchesCardRequest, matchesFlashOrigin, matchesRamBootOrigin} from './media';
import {k1VerifiedDisk} from './storage-inventory';

/* Restore observation and confirmation from the original flash task receipts. */
export const {createTaskRestore, createRecoveryNavigation} = (function (browser: Window) {
  'use strict';

  type Target = FlashBoard;
  type Task = FlashTaskReceipt;

  interface TaskRestoreOptions {
    request<T extends object>(url: string, payload?: object): Promise<T>;
    query(target: Target): string;
    taskQuery(target: Target, limit: number): string;
    scope(target: Target): object;
    current(target: Target, sequence: number): boolean;
    flow(): 'normal' | 'fast' | 'ram';
    validURL(url: string): boolean;
    translate(message: string): string;
    observe(task: Task, target: Target, sequence: number): void;
    resumePreview(task: Task, target: Target, sequence: number, requestId?: string): Promise<void>;
    unknownSubmission(requestId: string, awaitingReceipt: boolean, message: string): void;
    enumerate(): Promise<{targets: Target[]}>;
    replaceTargets(targets: Target[]): void;
    linkedSerial(target: Target): string;
    expectedSerial(): string | undefined;
  }

  const retainedKinds = ['flash', 'flash-inspect', 'flash-preview', 'ram-boot'];
  const dispatchedKinds = ['flash', 'flash-inspect', 'ram-boot'];

  function operationReference(target: Target, value?: string | null): string | null {
    try {
      const key = 'decklab-flash-task:' + (target.target_id || target.serial || target.key);
      if (value === undefined) return browser.sessionStorage.getItem(key);
      if (value) browser.sessionStorage.setItem(key, value);
      else browser.sessionStorage.removeItem(key);
    } catch (_) { /* Original tasks remain in server history. */ }
    return null;
  }

  const running = (task: Task) => task.state === 'queued' || task.state === 'running';
  const retainedTask = (task: Task) => running(task) || !!task.flash?.recovery_required;
  const streamPreparation = (task?: Task | null) => task?.flash?.operation === 'stream-prepare';
  const formatError = (error: unknown) => error instanceof Error ? error.message : String(error);

  function recordedStreamOptions(receipt: FlashStreamPreparationReceipt) {
    const {media, system_storage, source_sha256, reset_after, memory_budget, verify_archive, binding_revision} = receipt;
    return Array.isArray(media)
      && (media.length === 1 && (media[0] === 'system' || media[0] === 'nor')
        || media.length === 2 && media[0] === 'system' && media[1] === 'nor')
      && typeof system_storage === 'string' && system_storage.length > 0
      && typeof source_sha256 === 'string' && typeof reset_after === 'boolean' && typeof verify_archive === 'boolean'
      && Number.isSafeInteger(memory_budget) && memory_budget > 0
      && Number.isSafeInteger(binding_revision) && binding_revision > 0;
  }

  function createTaskRestore(options: TaskRestoreOptions) {
    function preparedStream(task?: Task | null, target?: Target | null): FlashStreamPreparationReceipt | null {
      const receipt = task?.result?.stream_preparation, details = task?.flash;
      if (!target || task?.state !== 'completed' || details?.operation !== 'stream-prepare'
          || details.recovery_required || task.result?.write_result !== 'not-started' || !receipt
          || receipt.target_id !== target.target_id || receipt.serial !== target.serial
          || receipt.target_generation !== details.prepared_target_generation
          || receipt.target_generation === details.target_generation || !/^[0-9a-f]{24}$/.test(receipt.target_generation)
          || target.discoveryGeneration && ![details.target_generation, receipt.target_generation].includes(target.discoveryGeneration)
          || typeof receipt.source_url !== 'string' || !options.validURL(receipt.source_url)
          || !recordedStreamOptions(receipt)) return null;
      // Do not turn an old active-disk receipt into a physical selection.
      if (details.bootrom_chip === 'k1' || target.chip === 'k1' || receipt.system_storage === 'active') {
        const inventory = details.storage_inventory, requested = details.stream_options?.media;
        if (details.bootrom_chip !== 'k1' || target.chip && target.chip !== 'k1'
            || details.target_id !== receipt.target_id || details.request_serial !== receipt.serial
            || !details.prepared_loader_observed
            || details.prepared_system_storage !== undefined && details.prepared_system_storage !== receipt.system_storage) return null;
        if (receipt.media.includes('nor') || Array.isArray(requested) && requested.includes('nor')) {
          if (!details.prepared_k1_disk_loader || !Array.isArray(requested) || requested.length !== receipt.media.length
              || requested.some((value, index) => value !== receipt.media[index])) return null;
          if (!receipt.media.includes('system')) {
            return receipt.system_storage === 'auto' && details.prepared_system_storage === undefined && !inventory ? receipt : null;
          }
          if (receipt.system_storage === 'active') return null;
        }
        if (inventory?.inventory_scope !== 'physical' || inventory.read_only !== true
            || inventory.default_storage !== '' || !inventory.storages?.length) return null;
        if (receipt.system_storage !== 'active') {
          const matching = inventory.storages.filter(disk => disk.id === receipt.system_storage);
          if (!details.prepared_k1_disk_loader || details.prepared_system_storage !== receipt.system_storage
              || matching.length !== 1 || !k1VerifiedDisk(matching[0])) return null;
        }
      }
      return receipt;
    }

    async function resume(task: Task, target: Target, sequence: number) {
      if (task.kind === 'flash-preview' && !streamPreparation(task)) await options.resumePreview(task, target, sequence);
      else options.observe(task, target, sequence);
    }

    async function restoreOriginal(reference: string, target: Target, sequence: number, fresh: boolean) {
      const awaitingReceipt = reference.startsWith('write/');
      const requestId = awaitingReceipt ? reference.slice(6) : reference;
      try {
        const reply = await options.request<{task?: Task}>(
          '/api/task?request_id=' + encodeURIComponent(requestId) + options.query(target));
        if (!options.current(target, sequence)) return true;
        const task = reply.task;
        const card = !!task && isCardTask(task);
        if (!task || card && (!matchesFlashOrigin(task, target, requestId)
            || (awaitingReceipt ? task.kind !== 'flash' || !matchesCardRequest(task, task.flash?.plan, requestId)
              : task.kind !== 'flash-preview')))
          throw new Error(options.translate('任务响应与请求不匹配'));
        if (streamPreparation(task) && (retainedTask(task) || preparedStream(task, target))) {
          options.observe(task, target, sequence);
          return true;
        }
        if ((!fresh || card || retainedTask(task)) && task.kind === 'flash-preview'
            && (running(task) || task.updated !== undefined && Date.now() / 1000 - task.updated < 600)) {
          await options.resumePreview(task, target, sequence, requestId);
          return true;
        }
        // Automatic USB discovery is a fresh selection even on a page reload.
        // Show an unseen write once, without adopting a previous attachment on the same port.
        const sameWrite = task.kind === 'flash'
          && (task.flash?.operation === 'stream' || task.flash?.native_execute === 'native-ready-flash-v1' && task.flash.plan_id)
          && matchesFlashOrigin(task, target, requestId);
        const original = task.kind === 'ram-boot' && target.target_id
          ? matchesRamBootOrigin(task, target, requestId) : !fresh || card || sameWrite;
        if ((retainedTask(task) || awaitingReceipt && original) && dispatchedKinds.includes(task.kind)) {
          options.observe(task, target, sequence);
          return true;
        }
      } catch (error) {
        if (!options.current(target, sequence)) return true;
        const status = (error as {status?: number} | null)?.status;
        if (status !== 403 && status !== 404) {
          options.unknownSubmission(requestId, awaitingReceipt, formatError(error));
          return true;
        }
      }
      operationReference(target, null);
      return false;
    }

    async function loadHistory(target: Target, sequence: number, existing?: Task | null, fresh = false) {
      if (existing) {
        await resume(existing, target, sequence);
        return true;
      }
      const reference = operationReference(target);
      if (reference && await restoreOriginal(reference, target, sequence, fresh)) return true;
      if (!options.current(target, sequence)) return true;
      const history = await options.request<{tasks?: Task[] | null}>(options.taskQuery(target, 100));
      if (!options.current(target, sequence)) return true;
      const tasks = history.tasks || [];
      const active = tasks.find(task => retainedKinds.includes(task.kind) && retainedTask(task));
      if (active) {
        await resume(active, target, sequence);
        return true;
      }
      if (options.flow() === 'fast' && target.target_id && target.target_generation) {
        const pending = tasks.find(task => preparedStream(task, target) && !tasks.some(child =>
          child.flash?.prepared_stream_from === task.id && (retainedTask(child) || child.flash.dispatch_issued)));
        if (pending) {
          options.observe(pending, target, sequence);
          return true;
        }
        // A failed refresh on the same attachment supersedes its older snapshot.
        const receipt = tasks.find(task => task.flash?.operation === 'storage-inventory' && !task.flash.removable && !task.flash.storage_inventory?.removable
          && task.flash.target_id === target.target_id && task.result?.target_generation === target.target_generation);
        if (receipt?.state === 'completed' && Array.isArray(receipt.flash?.storage_inventory?.storages))
          target.fastInventoryReceipt = receipt;
        else delete target.fastInventoryReceipt;
      }
      return false;
    }

    async function reconnectInventory(task: Task, target: Target, sequence: number, normal: boolean, currentReceipt: () => boolean) {
      const {targets} = await options.enumerate();
      if (!options.current(target, sequence) || !currentReceipt()) return null;
      const generation = task.result?.target_generation;
      if (!generation) throw new Error(options.translate('缺少磁盘列表对应的 USB 连接，请重新检测设备。'));
      const changed = () => new Error(options.translate('读取后 USB 连接已变化，请重新检测设备。'));
      const attached = targets.find(candidate => candidate.present !== false && (candidate.target_id || candidate.id) === target.target_id
        && (candidate.target_generation || candidate.generation) === generation);
      if (!attached) throw changed();
      options.replaceTargets(targets);
      if (!normal) return {target: attached, generation, capabilities: null};
      const scope = {...attached, target_id:target.target_id, target_generation:generation};
      const refreshed = task.flash?.storage_inventory_only || task.flash?.native_priority === 'native-boot-priority-v1'
        ? {target:attached, capabilities:await options.request<FlashCapabilities>('/api/flash-capabilities?' + options.query(scope).slice(1))}
        : await options.request<FlashTargetProbe>('/api/flash-target', options.scope(scope));
      if (!options.current(target, sequence) || !currentReceipt()) return null;
      const resolved = refreshed.target || attached, serial = options.linkedSerial(resolved), expected = options.expectedSerial();
      if ((resolved.target_generation || resolved.generation) !== generation
          || target.serial && serial !== target.serial || expected && serial !== expected) throw changed();
      return {target: resolved, generation, capabilities: refreshed.capabilities || refreshed};
    }

    return {loadHistory, operationReference, preparedStream, reconnectInventory, retainedTask, streamPreparation};
  }

  interface RecoveryView {
    board: Target | null; sequence: number; busy: boolean; flow: 'normal' | 'fast' | 'ram';
    requestId: string; previewRequestId: string;
  }
  interface DownloadChoice {value: string; text: string}
  interface RecoveryOptions {
    view(): RecoveryView;
    control: {readonly recoverable: boolean; resume(): Promise<unknown>};
    recoverLaunch(): Promise<unknown>;
    recoverPreview(id: string, target: Target, sequence: number): Promise<unknown>;
    recoverWrite(target: Target, sequence: number, id: string): Promise<unknown>;
    enumerate(): Promise<{targets: Target[]}>;
    waitForProbe(target: Target): Promise<void>;
    openFast(target: Target, record: Task): Promise<unknown>;
    boardName(): string;
    nextDownloadEpoch(): void;
    downloadReview: {
      ask(view: {title: string; description: string; label: string; board: string; choices?: DownloadChoice[];
        fieldLabel?: string}): Promise<string | null>;
      close(): void;
    };
    translate(message: string): string;
  }

  function createRecoveryNavigation(options: RecoveryOptions) {
    async function recover() {
      const {board, busy, sequence, flow, requestId, previewRequestId} = options.view();
      if (!board || busy) return;
      if (options.control.recoverable) await options.control.resume();
      else if (requestId && flow !== 'normal') await options.recoverLaunch();
      else if (previewRequestId) await options.recoverPreview(previewRequestId, board, sequence);
      else await options.recoverWrite(board, sequence, requestId);
    }

    async function resumeHistoryLayout(record: Task, current: () => boolean, close: () => void) {
      const {board, sequence, flow} = options.view();
      const stillCurrent = () => {
        const view = options.view();
        return current() && view.board === board && view.sequence === sequence && view.flow === flow;
      };
      const id = record.flash?.target_id, generation = record.flash?.target_generation;
      const changed = () => new Error(options.translate('原 USB 刷机连接已变化，请重新检测设备并提交刷机。'));
      if (!stillCurrent()) return;
      if (typeof id !== 'string' || !id || typeof generation !== 'string' || !generation) throw changed();
      let targets: Target[];
      try { ({targets} = await options.enumerate()); }
      catch (error) {
        if (stillCurrent()) throw error;
        return;
      }
      if (!stillCurrent()) return;
      const matches = targets.filter(target => target.present !== false && (target.target_id || target.id) === id
        && (target.target_generation || target.generation) === generation);
      if (matches.length !== 1) throw changed();
      const [target] = matches;
      if (target.stream_flash_extended !== true) throw new Error(options.translate('当前刷机工具不支持内置分区表。'));
      await options.waitForProbe(target);
      if (!stillCurrent()) return;
      close();
      await options.openFast({...target, target_id:id, target_generation:generation}, record);
    }

    function showDownloadDialog(title: string, description: string, label: string, choices?: DownloadChoice[], fieldLabel?: string) {
      return options.downloadReview.ask({title, description, label, board:options.boardName(), choices, fieldLabel});
    }

    function closeDownloadConfirmation() {
      options.nextDownloadEpoch();
      options.downloadReview.close();
    }

    return {recover, resumeHistoryLayout, showDownloadDialog, closeDownloadConfirmation};
  }

  return {createTaskRestore, createRecoveryNavigation};
})(window);
