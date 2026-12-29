import {requireFlashImageArtifact} from './image-inputs';
import type {FlashImageArtifact, FlashImageStoreOpen} from './image-inputs';
import {DeckLabFlashStorageLayout} from './storage-layout';
import {activeGPT, eepromMedia, k1Readout, k1VerifiedDisk, k1Writable, k3PriorityDisk} from './storage-inventory';

/* Present observed storage and collect disk and partition selections. */
export const {mountReadout, mountSelectors, mountPartitions, mountPartitionWorkspace} = (function (global: Window) {
  'use strict';

  const {h, render, Fragment} = global.preact;
  const {translate, sizeFact, payloadFacts, mapModel, mapBody, mapClass, unlocalized} = DeckLabFlashStorageLayout;
  type Child = import('preact').ComponentChildren;
  type Bytes = DeckLabFlashStorageLayout.Bytes;
  type Partition = DeckLabFlashStorageLayout.Partition;
  type PayloadFacts = DeckLabFlashStorageLayout.PayloadFacts;
  type PayloadComparison = DeckLabFlashStorageLayout.PayloadComparison;
  type Storage = DeckLabFlashStorageLayout.Storage;
  type Disk = DeckLabFlashStorageLayout.Disk;
  type StorageLayout = DeckLabFlashStorageLayout.StorageLayout;
  type Metadata = DeckLabFlashStorageLayout.Metadata;
  type StorageInventory = DeckLabFlashStorageLayout.StorageInventory;
  type VersionFact = FlashVersionFact;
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
    prepared_k1_disk_loader?: boolean;
    recovery_required?: boolean;
  }
  interface ReadoutView {
    flow: 'normal' | 'fast' | 'ram';
    task?: {state?: string; flash?: FlashReadout & {storage_inventory?: StorageInventory}} | null;
    board?: {serial?: string; diskDetails?: StorageInventory | null; diskInventory?: StorageInventory;
      recoveryStorage?: string} | null;
    capabilities?: StorageLayout & Pick<FlashCapabilities, 'chip' | 'storage_inventory_scope' | 'k1_disk_write'> | null;
    inspection?: StorageLayout | null;
    packageInspection?: {storages: Disk[]} | null;
  }
  interface ReadoutOptions {
    byId: (id: string) => HTMLElement;
    format: Bytes;
    view(): ReadoutView;
    workspaceSelection(): boolean;
    norOnly(): boolean;
    fastDisk(): string;
    showBoot(refresh?: boolean): void;
    showDestinations(disks: Disk[], hasInventory: boolean, norOnly: boolean, recovered?: string, physical?: string, suggested?: string): void;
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

  function diskReadout(disk: Storage, preferred: string, boot: boolean, fastSelection: string | undefined, format: Bytes, layoutOnly: boolean) {
    const id = disk.id || '', medium = id.split(':')[0], partitions = disk.partitions || [];
    if (id === 'active' && disk.capacity_source === 'gpt-header') return observedMap(disk, format);
    const versions = fastSelection === undefined ? [] : [...new Set(partitions.flatMap(part =>
      (part.content?.versions || []).filter(item => item.source === 'os-release').map(item => item.value)))];
    const media = disk.media_type === 'emmc' ? 'eMMC' : disk.media_type === 'sd' ? 'SD' : diskMedia[medium] || medium;
    const approximate = disk.capacity_source === 'mmc-info' ? '≈ ' : '';
    const heading = [media, id, disk.size ? approximate + format(disk.size) : '容量未知',
      versions.join(' / '), boot ? '优先启动' : ''].filter(Boolean).join(' · ');
    // The K1 map already includes partition names, offsets and sizes.
    // Only show the content rows for inventories that can inspect payloads.
    let details: Child = null;
    if (!disk.size) details = h('p', null, disk.error || '未能读取容量');
    else if (!partitions.length) details = h('p', null, disk.error || '未读取到有效的系统盘分区表。');
    else if (!layoutOnly) details = partitions.map((part, index) => h(ObservedPartition, {key:part.id || index, part, format}));
    return h('details', {class:'fl-details fl-disk', key:id, open:preferred === id || fastSelection === id},
      h('summary', null, heading), disk.size ? observedMap(disk, format) : null, details);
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

    function showSystem(inventory?: StorageInventory, fastSelection?: string, selectable = false) {
      const disks = inventory?.storages || [], source = inventory?.priority_source || '';
      const kind = eepromMedia[source], matches = disks.filter(disk => disk.id?.split(':')[0] === kind);
      const preferred = inventory?.read_only === true ? k3PriorityDisk(inventory)
        : inventory?.default_storage || (kind && matches.length === 1 ? matches[0].id || '' : '');
      const layoutOnly = k1Readout(inventory);
      const origin = !inventory ? null : !disks.length ? translate('未发现可读取的系统盘。')
        : activeGPT(inventory) ? translate('容量来自 GPT 分区表，未核实物理介质和实际容量。')
        : selectable ? translate('请在「目标系统盘」核对本次写入的磁盘。容量未核实的磁盘不可选。')
        : layoutOnly ? translate('磁盘列表仅供查看，不会更改刷写目标。≈ 表示容量约数。')
        : preferred && kind ? translate('EEPROM 优先启动介质') + ' · ' + source.slice(7)
        : preferred ? translate('唯一可用系统盘')
        : !kind || matches.length === 1 ? '未能确认默认介质。' : matches.length > 1 ? '有多个匹配的系统盘。' : '未发现与优先启动介质匹配的系统盘。';
      const slots = inventory?.unresponsive_slots;
      render(slots?.length ? [origin, ' ', translate('未响应的槽位'), ' · ', slots.join(', ')] : origin, byId('fl-system-origin'));
      const ec = inventory?.ec, ecHost = byId('fl-ec-running');
      ecHost.hidden = !ec || ec.state === 'not-applicable';
      render(!ec ? null : ec.state === 'ready' ? 'EC · 控制器固件 · ' + ec.version + ' · ' + ec.copy
        : 'EC · 控制器固件 · 版本未知', ecHost);
      render(disks.map(disk => diskReadout(disk, preferred, preferred === disk.id && matches.length === 1
        && matches[0].id === disk.id, fastSelection, format, layoutOnly)), byId('fl-system-parts'));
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
      const selectable = k1Writable(inventory, capabilities) || task?.flash?.prepared_k1_disk_loader === true;
      const signature = JSON.stringify([inventory, fastSelection, selectable]);
      if (signature === systemHost.dataset.signature) { options.showBoot(); return; }
      systemHost.dataset.signature = signature;
      options.showBoot(true);
      showSystem(inventory, fastSelection, selectable);
    }

    function renderStorages() {
      const {task, board, inspection, capabilities, packageInspection} = options.view();
      const inventory = (options.workspaceSelection() && task?.flash?.storage_inventory) || board?.diskInventory;
      if (k1Writable(inventory, capabilities) && inventory) {
        const disks = (inventory.storages || []).map(disk => ({...disk, capacity_verified:k1VerifiedDisk(disk)}));
        options.showDestinations(disks, true, options.norOnly(), board?.recoveryStorage);
        if (board?.recoveryStorage) delete board.recoveryStorage;
        return;
      }
      if (k1Readout(inventory) || capabilities?.chip === 'k1' && capabilities.storage_inventory_scope === 'physical') {
        options.showDestinations([], false, true);
        return;
      }
      const disks = ((inventory || inspection || capabilities)?.storages || []).slice();
      const actual = packageInspection?.storages.find(disk => disk.physical_device);
      if (!inventory && actual && !disks.some(disk => (disk.physical_device || disk.id) === actual.physical_device)) disks.push(actual);
      options.showDestinations(disks, !!inventory, options.norOnly() || !!packageInspection && !actual,
        inventory ? board?.recoveryStorage : undefined, actual?.physical_device,
        capabilities?.chip === 'k3' && inventory?.read_only === true ? k3PriorityDisk(inventory) : undefined);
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

  function mountSelectors(byId: (id: string) => HTMLElement, format: Bytes, changeDestination: () => void, changeFastDisk: () => void) {
    const destination = () => byId('fl-target-storage') as HTMLSelectElement;
    const field = byId('fl-target-storage-field');
    const fastField = byId('fl-fast-disk-field');
    field.textContent = fastField.textContent = '';
    let stores: Disk[] = [], inspected = false, locked = false, restored = '', manual = false;
    let fastDisks: Disk[] = [], fastUsable: Disk[] = [], fastManual = false, fastLocked = false;
    let fastSource: 'physical' | 'active' | 'unknown' = 'unknown';
    let fastChoice = 'auto', preparedDisk = '', pendingDisk = '', activeOnly = false;
    const diskId = (disk: Disk) => disk.physical_device || disk.id;
    const eligible = (disk: Disk) => !inspected || !!disk.size && disk.capacity_verified !== false;

    function paintDestination(value: string) {
      render(h(Fragment, null, translate('目标系统盘') + ' ',
        h('select', {id:'fl-target-storage', disabled:locked, value,
          onChange:(event: import('preact').TargetedEvent<HTMLSelectElement>) => {
            const choice = event.currentTarget.value;
            if (!locked && (!choice || stores.some(disk => diskId(disk) === choice && eligible(disk)))) {
              manual = true;
              changeDestination();
            }
          }}, h('option', {value:''}, translate(inspected && stores.length ? '请选择要覆盖的磁盘' : '预览时核对目标磁盘')),
          stores.map(disk => {
            const id = diskId(disk), medium = diskMedia[id.split(':')[0]];
            const name = disk.label || disk.name || (medium ? medium + ' · ' + id : id);
            const pending = disk.capacity_verified !== false ? '' : disk.capacity_source === 'gpt-header'
              ? translate('（GPT 声明，容量待核验）') : ' · ' + translate('容量尚未独立核验');
            return h('option', {...unlocalized, key:id, value:id, disabled:!eligible(disk)}, name + ' · ' + format(disk.size || 0) + pending);
          }))), field);
    }

    function paintFastDiskStatus() {
      const message = fastSource !== 'physical' ? ''
        : !fastUsable.length ? '未发现容量已核验的系统盘。' : !fastChoice ? '请选择要覆盖的磁盘。' : '';
      render(translate(message), byId('fl-fast-disk-status'));
    }

    function paintFastDisk() {
      const fastInspected = fastSource === 'physical';
      const requireChoice = !fastChoice || fastInspected && (fastDisks.length !== 1 || !fastUsable.length);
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
        const allowed = next === '' && requireChoice || next === 'auto' && !fastInspected && !pendingDisk
          || fastUsable.some(disk => disk.id === next) || manualSlots.some(slot => slot.id === next);
        if (fastLocked || preparedDisk || !allowed) {
          event.currentTarget.value = fastChoice;
        } else if (fastChoice !== next) {
          fastChoice = next;
          paintFastDiskStatus();
          changeFastDisk();
        }
      }
      const showPrepared = preparedDisk && preparedDisk !== 'auto' && !fastDisks.some(disk => disk.id === preparedDisk)
        && !manualSlots.some(slot => slot.id === preparedDisk);
      render(h(Fragment, null, translate('目标系统盘'),
        h('select', {id:'fl-fast-storage', value:fastChoice, disabled:fastLocked, onInput:choose, onChange:choose},
          h('option', {value:preparedDisk === 'active' ? 'active' : 'auto', disabled:fastInspected || !!pendingDisk},
            translate(activeOnly || fastSource === 'active' || preparedDisk === 'active' ? '当前系统盘（active）' : '准备时核对目标磁盘')),
          requireChoice ? h('option', {value:''}, pendingDisk ? pendingDisk + ' · ' + translate('待核对') : translate('请选择要覆盖的磁盘')) : null,
          fastDisks.map(disk => {
            const medium = disk.id.split(':')[0];
            return h('option', {...unlocalized, key:disk.id, value:disk.id, disabled:!fastUsable.includes(disk)},
              (diskMedia[medium] || medium) + ' · ' + disk.id + ' · ' +
              (disk.size ? format(disk.size) : translate('未能读取容量')));
          }),
          fastManual ? h('optgroup', {label:translate('手动槽位（尚未探测）')}, manualSlots.map(({id, label}) =>
            h('option', {...unlocalized, key:id, value:id}, label + ' · ' + id))) : null,
          showPrepared && preparedDisk !== 'active' ? h('option', {...unlocalized, value:preparedDisk}, preparedDisk) : null)), fastField);
      paintFastDiskStatus();
    }

    paintDestination('');
    paintFastDisk();
    return {
      destination:() => destination().value,
      manualDestination:() => manual,
      restoreDestination(value: string, explicit = false) {
        manual = explicit;
        restored = value;
        destination().value = value;
      },
      lockDestination(value: boolean) {
        if (locked !== value) { locked = value; paintDestination(destination().value); }
      },
      showDestinations(next: Disk[], hasInventory: boolean, norOnly: boolean, recovered?: string, physical?: string, suggested?: string) {
        const previous = destination().value;
        // A loader may advertise verification before it can name any disk.
        // Such capability entries are not destinations, even on USB-only boards.
        stores = next.filter(disk => disk && typeof diskId(disk) === 'string' && diskId(disk).trim());
        inspected = hasInventory;
        const desired = norOnly ? '' : previous || restored || recovered ||
          (manual && inspected ? '' : suggested ?? (inspected && next.length === 1 && stores.length === 1 ? diskId(stores[0]) : !inspected ? physical || '' : ''));
        if (stores.length || inspected || norOnly) restored = '';
        paintDestination(stores.some(disk => diskId(disk) === desired && eligible(disk)) ? desired : '');
      },
      fastDisk:() => fastChoice,
      showFastDisks(disks: Disk[], usable: Disk[], source: typeof fastSource, manual: boolean, choice: string, pending = '') {
        fastDisks = disks;
        fastUsable = usable;
        fastSource = source;
        fastManual = manual;
        fastChoice = choice;
        pendingDisk = pending;
        preparedDisk = '';
        paintFastDisk();
      },
      restoreFastDisk(value: string) {
        pendingDisk = '';
        preparedDisk = value;
        fastChoice = value || 'auto';
        paintFastDisk();
      },
      lockFastDisk(value: boolean, active: boolean) {
        if (fastLocked !== value || activeOnly !== active) {
          fastLocked = value;
          activeOnly = active;
          paintFastDisk();
        }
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
    byId: (id: string) => HTMLElement; format: Bytes;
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

  function mountPartitions(byId: (id: string) => HTMLElement, format: Bytes, editor: PartitionEditorOptions) {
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

  return {mountReadout, mountSelectors, mountPartitions, mountPartitionWorkspace};
})(window);
