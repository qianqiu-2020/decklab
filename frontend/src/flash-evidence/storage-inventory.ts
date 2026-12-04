/* Read the attached storage and restore only receipts for the same USB attachment. */
(function (browser: Window) {
  'use strict';

  type Flow = 'normal' | 'fast' | 'ram';
  interface Disk {id: string; size?: number; capacity_verified?: boolean}
  interface Inventory {storages: Disk[]; boot_priority_editable?: boolean}
  interface Attachment {id?: string; target_id?: string; target_generation?: string; generation?: string}
  interface Board extends Attachment {
    mode?: string;
    observingTask?: boolean;
    console_link?: {state?: string};
    fastDraft?: {refreshing?: boolean};
    fastManualDisks?: boolean;
    fastInventory?: Inventory;
    fastInventoryReceipt?: Task;
    diskDetails?: Inventory | null;
  }
  interface Capabilities {
    chip?: string;
    supported?: boolean;
    target_generation?: string;
    binding_revision?: number;
    modes?: string[];
    bootrom_preview_supported?: boolean;
    nor_workspace_supported?: boolean;
    storage_inventory_only?: boolean;
    storage_inventory_supported?: boolean;
    storage_inventory_preferred?: boolean;
  }
  interface Task {
    id: string;
    state: string;
    progress?: {phase?: string};
    result?: {target_generation?: string};
    flash?: {
      operation?: string;
      native_priority?: string;
      phase?: string;
      write_result?: string;
      selection_request?: object;
      storage_inventory?: Inventory;
      include_versions?: boolean;
    };
  }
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
    identityOpen(): boolean;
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
    showVersions(): void;
    fastDisk(): string;
    selectFastDisk(value: string): void;
    streamDiskSupported(id: string): boolean;
    showFastDisks(disks: Disk[], usable: Disk[], inspected: boolean, manual: boolean): void;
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
    function supports(capabilities: Capabilities | null, mode: string) {
      return capabilities?.storage_inventory_only === true || !!(capabilities?.nor_workspace_supported
        && (capabilities.storage_inventory_supported || capabilities.chip === 'k1' || mode === 'partitions'));
    }
    function canRead() { return supports(options.view().capabilities, options.mode()); }
    function prefersInventory(flow: Flow, capabilities: Capabilities | null, mode: string) {
      return flow === 'normal' && capabilities?.storage_inventory_preferred === true && mode === 'full' && !options.norOnly();
    }
    function preferred() {
      const {flow, capabilities} = options.view();
      return prefersInventory(flow, capabilities, options.mode());
    }
    function canAutoRead() {
      const {flow, board, capabilities} = options.view(), mode = options.mode();
      return flow === 'normal' && !options.identityOpen() && options.open() && !!board?.target_id && !board.observingTask
        && !['mismatch', 'ambiguous', 'bind-failed'].includes(board.console_link?.state || '')
        && capabilities?.bootrom_preview_supported !== true && supports(capabilities, mode) && capabilities?.supported === true
        && (capabilities.chip === 'k3' && (board.mode === 'bootrom' || board.mode === 'loader')
          || capabilities.chip === 'k1' && mode === 'partitions');
    }

    function setFastDisks(inventory?: Inventory | null, previous = '') {
      const disks = inventory?.storages || [];
      const manual = options.streamDiskSupported('usb:0') && options.view().board?.fastManualDisks === true;
      const usable = disks.filter(disk => disk.capacity_verified === true && Number(disk.size) > 0 && options.streamDiskSupported(disk.id));
      options.showFastDisks(disks, usable, !!inventory, manual);
      let chosen = !inventory || usable.length === 1 && disks.length === 1 ? 'auto' : '';
      if (usable.some(disk => disk.id === previous) || (manual && manualDisk(previous) && !disks.some(disk => disk.id === previous)))
        chosen = previous;
      options.selectFastDisk(chosen);
    }

    function toggleSlots() {
      const {board} = options.view();
      if (!board) return;
      board.fastManualDisks = !board.fastManualDisks;
      setFastDisks(board.fastInventory, options.fastDisk());
      options.paint();
    }

    function restoreFastDisks(board: Board) {
      const receipt = board.fastInventoryReceipt, inventory = receipt?.flash?.storage_inventory;
      if (!inventory || !receipt?.result?.target_generation || receipt.result.target_generation !== board.target_generation) return;
      board.fastInventory = inventory;
      setFastDisks(inventory);
    }

    async function read(inventoryOnly?: boolean, includeVersions?: boolean) {
      const {board, capabilities, flow, sequence, busy, transferring, submissionUnknown, task} = options.view();
      const mode = options.mode();
      if (!board || !capabilities || busy || transferring || submissionUnknown || active(task) || !supports(capabilities, mode)) return;
      if (capabilities.storage_inventory_only === true || inventoryOnly === undefined && prefersInventory(flow, capabilities, mode)) {
        inventoryOnly = true;
        if (flow === 'normal' && includeVersions === undefined) includeVersions = true;
      }
      if (capabilities.chip === 'k1') {
        options.setMode('partitions');
        options.applyWrite('required');
      }
      if (flow === 'fast' && inventoryOnly === true) {
        board.diskDetails = null;
        options.renderSystemInventory();
      }
      const reading = ++readSequence, requestId = options.begin();
      options.status(includeVersions ? '正在读取分区布局和系统版本…' : inventoryOnly === true ? '正在读取系统盘列表…'
        : capabilities.storage_inventory_supported ? '正在读取 NOR 和系统盘信息…' : '正在提交 NOR 读取与备份任务…');
      const current = () => reading === readSequence && options.current(board, sequence);
      try {
        const payload = {...options.scope(board), kind:'nor-backup', temporary_snapshot:true,
          binding_revision:capabilities.binding_revision, request_id:requestId,
          ...(capabilities.storage_inventory_supported ? {read_system:true} : {}),
          ...(inventoryOnly === true ? {inventory_only:true} : {}), ...(includeVersions ? {include_versions:true} : {})};
        options.operationReference(board, 'write/' + requestId);
        const {task} = await options.request<{task?: Task}>('/api/task-start', payload);
        if (!current()) return;
        if (!task?.id) throw new Error('缺少备份任务回执');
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

    async function prepareNormal(inline?: boolean) {
      const entering = !options.hasTarget(), mode = options.mode();
      if (entering && !await options.prepareDevice('normal', '')) return;
      if (entering && options.view().capabilities?.modes?.includes(mode)) options.setMode(mode);
      if (canRead() && (!entering || inline || mode === 'partitions')) await read();
      else { options.status('已进入下载模式。'); options.paint(); }
    }

    async function prepareFast(includeVersions?: boolean) {
      if (options.view().pageBoard && !options.hasTarget()
          && !await options.prepareDevice('fast', '当前开发板还未进入下载模式。确认后将重启此板、核对 USB 连接，再读取磁盘列表。')) return;
      const {board, capabilities} = options.view();
      if (!board?.target_id || !capabilities?.storage_inventory_supported) {
        options.status('当前下载环境无法读取磁盘列表。', true);
        return;
      }
      await read(true, includeVersions);
    }

    async function reopen(task: Task, selected: Board, sequence: number, inventory: Inventory) {
      const normal = options.view().flow === 'normal', reading = readSequence;
      // A new read can be submitted while the previous receipt is rechecking this same attachment.
      const current = () => reading === readSequence && options.current(selected, sequence) && options.view().task?.id === task.id;
      if (!normal) options.busy(true);
      options.paint();
      try {
        const restored = await options.reconnect(task, selected, sequence, normal, current);
        if (!restored || !current()) return;
        const {target, generation, capabilities: refreshed} = restored;
        if (normal) {
          if (!refreshed) return;
          options.adoptNormal(target, generation, refreshed, task, inventory);
          options.status(editablePriority(task) ? '已回读校验，下次启动生效。' : inventory.storages.length > 1
            ? '已读取磁盘列表，请选择本次要写入的目标系统盘。'
            : inventory.storages.length ? '已读取磁盘列表。' : '未发现可读取的系统盘。');
          return;
        }
        const {capabilities} = options.view();
        const cached = capabilities?.target_generation === generation && selected.target_generation === generation
          ? {target, capabilities} : null;
        const previousDisk = cached ? options.fastDisk() : '';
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
          setFastDisks(inventory, previousDisk);
          board.diskDetails = task.flash?.include_versions === true ? inventory : null;
          if (task.flash?.include_versions) options.showVersions();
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
      if (task.state !== 'completed' || !details?.storage_inventory ||
          !(details.operation === 'storage-inventory' && (flow === 'normal' || flow === 'fast') || editablePriority(task) && flow === 'normal')) return false;
      void reopen(task, board, sequence, details.storage_inventory);
      return true;
    }

    return {read, canRead, canAutoRead, preferred, isStorageRead, prepareNormal, prepareFast,
      observeReadout, setFastDisks, restoreFastDisks, toggleSlots};
  }

  Object.assign((browser as Window & {DeckLabFlashEvidence: object}).DeckLabFlashEvidence, {createStorageInventory});
})(window);
