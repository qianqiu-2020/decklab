export const diskMedia: Record<string, string> = {nvme:'SSD / NVMe', scsi:'UFS / SCSI', mmc:'eMMC / SD', usb:'USB'};

/* Read the attached storage and restore only receipts for the same USB attachment. */
export function activeGPT(inventory?: Partial<FlashStorageInventoryReceipt> | null) {
  return inventory?.default_storage === 'active' && inventory.storages?.length === 1
    && inventory.storages[0].id === 'active' && inventory.storages[0].capacity_source === 'gpt-header';
}

// Both generations of K1 loaders produce a read-only inventory. Only the
// disk-aware loader can target the verified device on a later write.
export function k1Readout(inventory?: Partial<FlashStorageInventoryReceipt> | null) {
  return activeGPT(inventory) || inventory?.inventory_scope === 'physical' && inventory.read_only === true;
}

export function k1Writable(inventory?: Partial<FlashStorageInventoryReceipt> | null, capabilities?: Pick<FlashCapabilities, 'k1_disk_write'> | null) {
  return capabilities?.k1_disk_write === true && inventory?.inventory_scope === 'physical' && inventory.read_only === true;
}

export function k1VerifiedDisk(disk: FlashInspectionDiskReceipt) {
  const sector = disk.sector_size;
  return /^(nvme|mmc|usb):[0-3]$/.test(disk.id) && disk.capacity_verified === true && disk.capacity_source === 'block-count'
    && (sector === 512 || sector === 4096) && !!disk.size && disk.size > 0 && disk.size % sector === 0 && disk.size / sector < 2 ** 32;
}

export const eepromMedia: Record<string, string> = {'eeprom:UFS':'scsi', 'eeprom:SSD':'nvme', 'eeprom:MMC':'mmc', 'eeprom:USB':'usb'};

// Match stationflash.AutoSystemDisk. A single attached drive can still
// conflict with the board's explicit preference for another medium.
export function k3PriorityDisk(inventory: Partial<FlashStorageInventoryReceipt>) {
  const disks = inventory.storages || [], source = inventory.priority_source || '';
  if (inventory.read_only !== true || !inventory.default_storage) return '';
  const kind = eepromMedia[source];
  const candidates = kind ? disks.filter(d => d.id?.startsWith(kind + ':') && d.size !== 0)
    : source === 'ram-policy' || source === 'eeprom-unavailable' ? disks : [];
  const disk = candidates[0];
  return candidates.length === 1 && disk.id === inventory.default_storage && /^(nvme|scsi|mmc|usb):[0-3]$/.test(disk.id)
    && disk.capacity_verified === true && Number.isSafeInteger(disk.size) && Number(disk.size) > 0 ? disk.id : '';
}

export function matchesDiskRead(task: FlashTaskReceipt, board: FlashBoard, requestId: string, removable = false) {
  // The loader can change generation, but it cannot change the request, target or board.
  const flash = task.flash;
  if (removable !== (flash?.removable === true)) return false;
  if (removable && (!board.serial || task.kind !== 'flash' || task.request_id !== requestId
      || flash?.operation !== 'storage-inventory' || !flash.storage_inventory_only ||
      flash.target_id !== board.target_id || flash.request_serial !== board.serial)) return false;
  return (!task.request_id || task.request_id === requestId) && (!flash?.request_id || flash.request_id === requestId)
    && (!flash?.target_id || flash.target_id === board.target_id)
    && (!flash?.request_serial || !board.serial || flash.request_serial === board.serial);
}

export const {createStorageInventory} = (function (browser: Window) {
  'use strict';

  type Flow = 'normal' | 'fast' | 'ram';
  type Disk = FlashInspectionDiskReceipt;
  type Inventory = FlashStorageInventoryReceipt;
  type Attachment = FlashBoard;
  type Board = FlashBoard;
  type Capabilities = FlashCapabilities;
  type Task = FlashTaskReceipt;
  interface Reattached {target: Attachment; generation: string; capabilities: Capabilities | null}
  interface View {
    board: Board | null;
    pageBoard: object | null;
    sequence: number;
    flow: Flow;
    busy: boolean;
    transferring: boolean;
    submissionUnknown: boolean;
    task: Task | null;
    capabilities: Capabilities | null;
  }
  interface Options {
    view(): View;
    scope(board: Board): object;
    current(board: Board, sequence: number): boolean;
    request<T extends object>(url: string, payload?: object): Promise<T>;
    operationReference(board: Board, value: string | null): void;
    observe(task: Task, board: Board, sequence: number): void;
    reconnect(task: Task, board: Board, sequence: number, normal: boolean, currentReceipt: () => boolean): Promise<Reattached | null>;
    prepareDevice(flow: 'normal' | 'fast', confirmation: string): Promise<boolean>;
    hasTarget(): boolean;
    open(): boolean;
    boardToolsOpen(): boolean;
    norOnly(): boolean;
    mode(): string;
    setMode(mode: string): void;
    applyWrite(verify: 'required'): void;
    begin(): string;
    uncertain(): void;
    status(message: string, error?: boolean): void;
    busy(value: boolean): void;
    paint(): void;
    reset(): void;
    renderSystemInventory(): void;
    adoptNormal(target: Attachment, generation: string, capabilities: Capabilities, task: Task, inventory: Inventory): void;
    reopenFast(target: Attachment, cached: {target: Attachment; capabilities: Capabilities} | null): Promise<void>;
    showDetails(inventory: Inventory): void;
    fastDisk(): string;
    destination(): string;
    streamDiskSupported(id: string): boolean;
    showFastDisks(disks: Disk[], usable: Disk[], source: 'physical' | 'active' | 'unknown', manual: boolean, choice: string, pending?: string): void;
  }

  const active = (task: Task | null) => task?.state === 'queued' || task?.state === 'running';
  const editablePriority = (task: Task) => task.flash?.native_priority === 'native-boot-priority-v1';
  const manualDisk = (id: string) => /^(usb|mmc):[0-3]$/.test(id);
  const errorText = (error: unknown) => error && typeof error === 'object' && 'message' in error
    ? String(error.message) : String(error);
  const isStorageRead = (task: Task | null) => {
    const details = task?.flash;
    return active(task) && (details?.operation === 'nor-workspace' || details?.operation === 'storage-inventory')
      && details.write_result === 'not-started' && !details.selection_request
      && task?.progress?.phase !== 'awaiting-selection' && details.phase !== 'awaiting-selection';
  };

  function createStorageInventory(options: Options) {
    let readSequence = 0;
    let afterInventory: {taskId: string; run: () => void} | undefined;
    function supports(capabilities: Capabilities | null, mode: string) {
      if (capabilities?.chip === 'k1') {
        return !!capabilities.nor_workspace_supported || !!capabilities.storage_inventory_supported
          && (options.view().flow === 'fast' || mode === 'full' && !options.norOnly());
      }
      return capabilities?.storage_inventory_only === true || !!(capabilities?.nor_workspace_supported
        && (capabilities.storage_inventory_supported || mode === 'partitions'));
    }
    function canRead() { return supports(options.view().capabilities, options.mode()); }
    function needsFastInventory() {
      const {board, capabilities} = options.view();
      return !!(board?.target_id && !board.fastInventory && options.fastDisk() === 'auto'
        && (capabilities?.chip !== 'k1' || capabilities.k1_disk_write) && capabilities?.storage_inventory_supported && canRead());
    }
    function prefersInventory(flow: Flow, capabilities: Capabilities | null, mode: string) {
      return flow === 'normal' && mode === 'full' && !options.norOnly()
        && (capabilities?.storage_inventory_preferred === true || capabilities?.chip === 'k1' && !!capabilities.storage_inventory_supported);
    }
    function preferred() {
      const {flow, capabilities} = options.view();
      return prefersInventory(flow, capabilities, options.mode());
    }
    function canAutoRead() {
      if (options.view().board?.card) return false;
      const {flow, board, capabilities} = options.view(), mode = options.mode();
      return flow === 'normal' && !options.boardToolsOpen() && options.open() && !!board?.target_id && !board.observingTask
        && (!prefersInventory(flow, capabilities, mode) || !board.diskInventory)
        && !['mismatch', 'ambiguous', 'bind-failed'].includes(board.console_link?.state || '')
        && capabilities?.bootrom_preview_supported !== true && supports(capabilities, mode) && capabilities?.supported === true
        && (capabilities.chip === 'k3' && (board.mode === 'bootrom' || board.mode === 'loader')
          || capabilities.chip === 'k1' && mode === 'partitions' && !!capabilities.nor_workspace_supported);
    }

    function setFastDisks(inventory?: Inventory | null, previous = '', expected?: Board['fastDiskCheck']) {
      const {capabilities, board} = options.view();
      const source = k1Readout(inventory) && !k1Writable(inventory, capabilities) ? 'active' : inventory ? 'physical' : 'unknown';
      const disks = source === 'physical' ? inventory?.storages || [] : [];
      const manual = !capabilities?.k1_disk_write && options.streamDiskSupported('usb:0') && board?.fastManualDisks === true;
      const usable = disks.filter(disk => disk.capacity_verified === true && Number(disk.size) > 0 && options.streamDiskSupported(disk.id)
        && (!capabilities?.k1_disk_write || k1VerifiedDisk(disk)));
      const preferred = capabilities?.chip === 'k3' && inventory?.read_only === true ? k3PriorityDisk(inventory)
        : usable.length === 1 && disks.length === 1 ? usable[0].id : '';
      let chosen = source !== 'physical' ? 'auto' : usable.some(disk => disk.id === preferred) ? preferred : '';
      if (usable.some(disk => disk.id === previous) || (manual && manualDisk(previous) && !disks.some(disk => disk.id === previous)))
        chosen = previous;
      if (expected) {
        const matches = disks.filter(disk => disk.id === expected.id);
        const disk = matches[0];
        chosen = matches.length === 1 && usable.includes(disk) && (expected.size === undefined || disk.size === expected.size)
          && (!expected.physical_device || disk.physical_device === expected.physical_device) ? expected.id : '';
      }
      options.showFastDisks(disks, usable, source, manual, chosen, source === 'physical' ? undefined : expected?.id);
      return chosen;
    }

    function toggleSlots() {
      const {board} = options.view();
      if (!board) return;
      board.fastManualDisks = !board.fastManualDisks;
      setFastDisks(board.fastInventory, options.fastDisk(), board.fastDiskCheck);
      options.paint();
    }

    function restoreFastDisks(board: Board) {
      const receipt = board.fastInventoryReceipt, inventory = receipt?.flash?.storage_inventory;
      if (!inventory || !receipt?.result?.target_generation || receipt.result.target_generation !== board.target_generation) return;
      board.fastInventory = inventory;
      setFastDisks(inventory, '', board.fastDiskCheck);
      if (k1Readout(inventory)) {
        board.diskDetails = inventory;
        options.renderSystemInventory();
      }
    }

    async function read(inventoryOnly?: boolean, includeVersions?: boolean, afterRead?: () => void, removable = false) {
      const {board, capabilities, flow, sequence, busy, transferring, submissionUnknown, task} = options.view();
      const mode = options.mode();
      if (!board || !capabilities || busy || transferring || submissionUnknown || active(task)) return;
      if (removable ? flow !== 'normal' || !board.card || !board.serial || !capabilities.removable_media_supported
        : !!board.card || !supports(capabilities, mode)) return;
      if (capabilities.storage_inventory_only === true || inventoryOnly === undefined && prefersInventory(flow, capabilities, mode)) {
        inventoryOnly = true;
        if (flow === 'normal' && includeVersions === undefined) includeVersions = !prefersInventory(flow, capabilities, mode);
      }
      if (capabilities.storage_inventory_versions_supported === false || capabilities.chip === 'k1') includeVersions = false;
      if (capabilities.chip === 'k1' && !inventoryOnly) {
        options.setMode('partitions');
        options.applyWrite('required');
      }
      const readSystem = removable || capabilities.storage_inventory_supported && (inventoryOnly || capabilities.chip !== 'k1');
      if (flow === 'fast' && inventoryOnly === true) {
        board.diskDetails = null;
        options.renderSystemInventory();
      }
      afterInventory = undefined;
      const reading = ++readSequence, requestId = options.begin();
      options.status(removable ? '正在查找板上的制卡介质…' : includeVersions ? '正在读取分区布局和系统版本…' : inventoryOnly === true ? '正在读取系统盘列表…'
        : readSystem ? '正在读取 NOR 和系统盘信息…' : '正在提交 NOR 读取与备份任务…');
      const current = () => reading === readSequence && options.current(board, sequence);
      try {
        const payload = {...options.scope(board), kind:'nor-backup',
          ...(removable ? {removable:true} : inventoryOnly && capabilities.chip === 'k1' ? {} : {temporary_snapshot:true}),
          binding_revision:capabilities.binding_revision, request_id:requestId,
          ...(readSystem ? {read_system:true} : {}),
          ...(inventoryOnly === true ? {inventory_only:true} : {}), ...(includeVersions ? {include_versions:true} : {})};
        options.operationReference(board, 'write/' + requestId);
        const {task} = await options.request<{task?: Task}>('/api/task-start', payload);
        if (!current()) return;
        if (!task?.id) throw new Error('缺少备份任务回执');
        if (inventoryOnly && !matchesDiskRead(task, board, requestId, removable)) throw new Error('任务响应与请求不匹配');
        if (afterRead && flow === 'normal' && inventoryOnly) afterInventory = {taskId:task.id, run:afterRead};
        options.observe(task, board, sequence);
      } catch (error) {
        if (!current()) return;
        if (!error || typeof error !== 'object' || !('result' in error) || !error.result || ('status' in error && Number(error.status) >= 500)) {
          options.uncertain();
          options.status('提交结果未确认；请查询原读取任务。');
        } else {
          options.operationReference(board, null);
          options.status(errorText(error));
        }
      } finally {
        if (current()) { options.busy(false); options.paint(); }
      }
    }

    function readForPreview(afterRead?: () => void) {
      const {flow, capabilities} = options.view();
      return prefersInventory(flow, capabilities, options.mode()) ? read(true, false, afterRead) : read();
    }

    async function readFast(expected?: Board['fastDiskCheck']) {
      const {board, capabilities} = options.view();
      if (expected && board) {
        // Keep the selection requirement on this attachment, including on a
        // failed read. Never borrow the previous loader's list or default disk.
        board.fastDiskCheck = expected;
        setFastDisks(null, '', expected);
        options.paint();
        if (!capabilities?.stream_flash_supported || !capabilities.storage_inventory_supported || !canRead()) {
          options.status('当前加载器无法读取板上存储。', true);
          return;
        }
      }
      await read(true, false);
    }

    async function prepareNormal(inline?: boolean) {
      const entering = !options.hasTarget(), mode = options.mode();
      if (entering && !await options.prepareDevice('normal', '')) return;
      if (entering && options.view().capabilities?.modes?.includes(mode)) options.setMode(mode);
      if (canRead() && (!entering || inline || mode === 'partitions')) await read();
      else { options.status('已进入下载模式。'); options.paint(); }
    }

    async function prepareFast(includeVersions?: boolean) {
      const confirmation = includeVersions
        ? '确认后将重启此板、核对 USB 连接，再读取分区与系统版本。'
        : '确认后将重启此板、核对 USB 连接，再读取磁盘列表。';
      if (options.view().pageBoard && !options.hasTarget()
          && !await options.prepareDevice('fast', confirmation)) return;
      const {board, capabilities} = options.view();
      if (!board?.target_id || !capabilities?.storage_inventory_supported) {
        options.status('当前加载器无法读取板上存储。', true);
        return;
      }
      await read(true, includeVersions);
    }

    async function reopen(task: Task, selected: Board, sequence: number, inventory: Inventory) {
      const normal = options.view().flow === 'normal', reading = readSequence;
      // A new read can be submitted while the previous receipt is rechecking this same attachment.
      const current = () => reading === readSequence && options.current(selected, sequence) && options.view().task?.id === task.id;
      if (!normal) {
        options.busy(true);
        options.status('已读取磁盘列表，正在核对刷机 USB 连接…');
      }
      options.paint();
      try {
        const restored = await options.reconnect(task, selected, sequence, normal, current);
        if (!restored || !current()) return;
        const {target, generation, capabilities: refreshed} = restored;
        if (normal) {
          if (!refreshed) return;
          const next = afterInventory?.taskId === task.id ? afterInventory.run : undefined;
          afterInventory = undefined;
          options.adoptNormal(target, generation, refreshed, task, inventory);
          if (inventory.removable) {
            options.status(inventory.media?.length ? '请选择要覆盖的介质。' : '未发现可写介质。');
          } else if (k1Readout(inventory)) options.showDetails(inventory);
          else options.status(editablePriority(task) ? '已回读校验，下次启动生效。' : inventory.storages.length && !options.destination()
            ? '已读取磁盘列表，请选择本次要写入的目标系统盘。'
            : !inventory.storages.length ? '未发现可读取的系统盘。'
            : task.flash?.include_versions ? '已读取板上分区和系统版本。' : '已读取磁盘列表。');
          next?.();
          return;
        }
        const {capabilities} = options.view();
        const cached = target.supported !== false && capabilities?.supported !== false
          && capabilities?.target_generation === generation && selected.target_generation === generation
          ? {target, capabilities} : null;
        const previousDisk = cached ? options.fastDisk() : '';
        // Re-reading versions may return a different disk list. Check the
        // selected drive before allowing a new default to take its place.
        const selectedDrive = capabilities?.chip === 'k3' && selected.fastInventory?.read_only === true
          ? selected.fastInventory.storages.find(disk => disk.id === options.fastDisk()) : undefined;
        const expected = selected.fastDiskCheck || selectedDrive;
        options.busy(false);
        const reopened = options.reopenFast(target, cached);
        const {board, sequence: nextSequence} = options.view();
        if (!board) { await reopened; return; }
        // Keep a picker opened during the read bound to the same USB attachment.
        const draft = board.fastDraft = selected.fastDraft || {};
        draft.refreshing = true;
        options.paint();
        try {
          await reopened;
          const ready = options.view();
          if (!options.current(board, nextSequence) || ready.flow !== 'fast' || ready.task || board.target_id !== selected.target_id
              || board.target_generation !== generation || !ready.capabilities) return;
          board.fastInventory = inventory;
          const choice = setFastDisks(inventory, previousDisk, expected);
          board.diskDetails = k1Readout(inventory) || task.flash?.include_versions === true ? inventory : null;
          if (board.diskDetails) options.showDetails(inventory);
          if (expected) {
            if (choice) options.status('已核对系统盘的盘位和容量，请确认后再刷写。');
            else {
              board.fastDiskCheck = expected;
              options.status(selected.fastDiskCheck ? 'USB 切换后无法核对原系统盘，请重新选择。'
                : '原系统盘已变化，请重新选择。', true);
            }
          }
          options.renderSystemInventory();
        } finally {
          draft.refreshing = false;
          if (options.current(board, nextSequence)) options.paint();
        }
      } catch (error) {
        if (!current()) return;
        if (normal) { options.reset(); options.busy(false); }
        options.status(errorText(error), true);
      } finally {
        if (current()) {
          if (!normal) options.busy(false);
          options.paint();
        }
      }
    }

    function observeReadout(task: Task, board: Board, sequence: number) {
      const flow = options.view().flow, details = task.flash;
      if (task.state !== 'completed' || !details?.storage_inventory || details.recovery_required ||
          !(details.operation === 'storage-inventory' && (flow === 'normal' || flow === 'fast') || editablePriority(task) && flow === 'normal')) return false;
      if ((details.removable === true) !== (details.storage_inventory.removable === true) ||
          (details.removable && flow !== 'normal')) return false;
      void reopen(task, board, sequence, details.storage_inventory);
      return true;
    }

    return {read, readFast, readForPreview, canRead, canAutoRead, needsFastInventory, preferred, isStorageRead, prepareNormal, prepareFast,
      observeReadout, setFastDisks, restoreFastDisks, toggleSlots};
  }

  return {createStorageInventory};
})(window);
