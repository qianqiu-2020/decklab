import {cardLabel, cardMode, cardName, cardWarning} from './media';
import {DeckLabFlashStorageLayout} from './storage-layout';

/* Review the proposed writes and erase ranges against observed media. */
export const {mountReview} = (function (global: Window) {
  'use strict';

  const {h, render, Fragment} = global.preact;
  const {translate, sizeFact, payloadFacts, mapModel, mapBody, mapClass, unlocalized} = DeckLabFlashStorageLayout;
  type Child = import('preact').ComponentChildren;
  type Bytes = DeckLabFlashStorageLayout.Bytes;
  type Partition = DeckLabFlashStorageLayout.Partition;
  type PayloadFacts = DeckLabFlashStorageLayout.PayloadFacts;
  type PayloadComparison = DeckLabFlashStorageLayout.PayloadComparison;
  type Storage = DeckLabFlashStorageLayout.Storage;
  type Write = DeckLabFlashStorageLayout.Write;
  type EraseRange = DeckLabFlashStorageLayout.EraseRange;
  type Metadata = DeckLabFlashStorageLayout.Metadata;
  type StorageInventory = DeckLabFlashStorageLayout.StorageInventory;
  type MapView = DeckLabFlashStorageLayout.MapView;
  type FlashPlan = FlashPlanReceipt;
  interface ReviewContext {
    diskOrigin?: {disk: string; reason: string};
    observed: {nor_before?: Storage; storage_inventory?: StorageInventory};
    inventory?: StorageInventory;
    capabilities?: {storages?: Storage[]};
    nor: boolean;
    prepareOnly: boolean;
    beforeComparison(item: Metadata): PayloadComparison | null;
  }
  interface Projection {
    key: string;
    title: string;
    medium?: 'Firmware' | 'OS';
    scope?: MapView | null;
    source?: string;
    tableAction?: string;
    status?: string;
    versions?: string;
    changes?: string[][];
    erased?: string[];
    preserved?: string[];
    warnings?: string[];
  }
  interface WriteGroup {storage: Storage; writes: Write[]; erases: EraseRange[]}
  const riskMessages: Record<string, ['Firmware' | 'OS', string]> = {
    'NOR 使用预备刷机环境的标准分区映射；映射仅在内存中建立，请核对分区偏移与板卡固件布局。':['Firmware','按加载器的临时映射定位 NOR 分区，请核对偏移。'],
    '本次不写分区表；擦除风险限定在所选 NOR 分区内。':['Firmware','仅擦除所选 NOR 分区。'],
    'NOR 固件恢复将建立包内 MTD 分区映射，并擦除 env；不能保留原环境设置。':['Firmware','将清除 env 中的原设置。'],
    '下载固件只提供 MTD 容量，未独立报告 NOR/NAND 类型；请核对当前板卡使用 NOR，不能用于 NAND。':['Firmware','请确认板卡使用 NOR。'],
    '擦除风险范围按整片 MTD 保守列出；不宣称只影响载荷字节。':['Firmware','擦除可能涉及整片 NOR。'],
    '将覆盖目标系统盘的 GPT，旧分区可能无法访问。确认新分区表后再写入包内系统分区。':['OS','覆盖 GPT 后，原分区可能无法访问。'],
  };
  const skipECNote = '本计划仅恢复 NOR 固件；包内可选 EC 升级不执行。';

  function diskTitle(id?: string) {
    const types: Record<string, string> = {nvme:'SSD / NVMe', scsi:'UFS / SCSI', mmc:'eMMC / SD', usb:'USB'};
    return [types[(id || '').split(':')[0]] || translate('系统盘'), id].filter(Boolean).join(' · ');
  }
  function partitionName(write: Write) { return write.partition || write.target || write.partition_id || '完整磁盘'; }
  function writeMetadata(value: FlashPlan, write: Write) {
    const matches = (value.payload_metadata || []).filter(item =>
      item.content && (item.partition || '') === (write.partition || '') &&
      (item.storage === (write.storage || write.storage_id) || write.component === 'Firmware' && item.storage === 'active') &&
      (!item.sha256 || item.sha256 === write.sha256));
    return matches.length === 1 ? matches[0] : null;
  }
  function preservedPartitions(storage: Storage, changed: Write[], erases: EraseRange[]) {
    const preserved: string[] = [], erased: string[] = [];
    for (const part of storage.partitions || []) {
      const {name, offset, size} = part;
      if (offset === undefined || size === undefined || !Number.isSafeInteger(offset) || size <= 0
          || !name || changed.some(write => partitionName(write) === name)) continue;
      const overlaps = (from: number, length: number) => from < offset + size && from + length > offset;
      if (erases.some(range => overlaps(range.offset, range.size))) erased.push(name);
      else if (changed.every(write => {
        const length = write.write_size || write.size;
        return write.offset !== undefined && Number.isSafeInteger(write.offset) &&
          length !== undefined && length > 0 && !overlaps(write.offset, length);
      })) preserved.push(name);
    }
    return {preserved, erased};
  }
  function writeScope(value: FlashPlan, context: ReviewContext, format: Bytes) {
    const groups = new Map<string, WriteGroup>();
    function group(id: string | undefined, component?: string) {
      const key = (component || '') + '/' + id;
      let entry = groups.get(key);
      if (!entry) {
        entry = {storage:{id, component, label:[component, id].filter(Boolean).join(' · ')}, writes:[], erases:[]};
        groups.set(key, entry);
      }
      return entry;
    }
    for (const storage of value.storage_layouts || []) group(storage.id, storage.component).storage = storage;
    for (const write of value.writes || []) group(write.storage || write.storage_id, write.component).writes.push(write);
    for (const range of value.erase_ranges || []) group(range.storage, range.component).erases.push(range);

    const observed = context.observed;
    const inventory = observed.storage_inventory || context.inventory;
    const writtenDisks = new Set<string>(), projections: Projection[] = [];
    const formats = (value.catalogue || []).filter(table => table.selected).map(table => table.format);
    let touchesNOR = false, touchesDisk = false;
    for (const [key, {storage, writes, erases}] of groups) {
      if (!writes.length && !erases.length) continue;
      const layout = writes.find(write => write.kind === 'layout');
      const replace = !!layout || !!value.write_layout && groups.size === 1;
      // A replaced table does not describe the future layout of that medium.
      const after = replace ? {...storage, partitions:[]} : storage;
      const disk = storage.physical_device || (/^(scsi|mmc|nvme|usb):[0-9]+$/.test(storage.id || '') ? storage.id : value.physical_storage);
      const isNOR = storage.component === 'Firmware' || storage.id === 'NOR' || layout?.target === 'mtd'
        || !disk && (storage.capacity_source === 'spacemit-ram-v1'
          || groups.size === 1 && formats.includes('mtd') && !formats.includes('gpt'));
      const isDisk = storage.component === 'OS' || !!disk || layout?.target === 'gpt'
        || groups.size === 1 && formats.includes('gpt');
      let title = storage.id === 'active' ? translate('目标介质') : storage.label || storage.id || '';
      if (isNOR) { title = 'NOR'; touchesNOR = true; }
      else if (isDisk) {
        title = diskTitle(disk);
        if (disk && context.diskOrigin?.disk === disk) title += ' · ' + translate(context.diskOrigin.reason);
        touchesDisk = true;
        if (disk) writtenDisks.add(disk);
      }
      let oldDisk: Storage | undefined = inventory?.storages?.find(item => item.id === disk);
      if (!oldDisk && isDisk && !isNOR) oldDisk = context.capabilities?.storages?.find(item =>
        ['gpt-header', 'primary-gpt-header'].includes(item.capacity_source || '') &&
        (disk ? item.id === disk || item.physical_device === disk : item.id === storage.id));
      const before = isNOR ? observed.nor_before : oldDisk;
      if (replace && oldDisk && !isNOR && !after.size) {
        after.size = oldDisk.size;
        after.capacity_verified = oldDisk.capacity_verified === true;
      }
      const component = value.components?.find(item => item.label === storage.component ||
        !storage.component && item.label === (isNOR ? 'Firmware' : isDisk ? 'OS' : ''));
      const source = component && [component.name, isNOR && value.firmware_table].filter(Boolean).join(' · ');
      const action = isNOR ? '按包内布局建立 NOR 映射' : isDisk ? '重写 GPT 分区表' : '重写分区表';
      const scope = mapModel(after, writes, erases, title, {replace, before, source, tableAction:action});
      const changed = writes.filter(write => write.kind !== 'layout');
      const changes = changed.map(write => {
        const name = partitionName(write), next = writeMetadata(value, write);
        const from = DeckLabFlashStorageLayout.payloadTitle(before?.partitions?.find(item => item.name === name)?.content);
        const to = DeckLabFlashStorageLayout.payloadTitle(next?.content);
        const existing = replace ? undefined : storage.partitions?.find(item => item.name === name);
        const capacity = write.capacity || existing?.size;
        return [name, capacity === -1 ? translate('磁盘剩余空间') : capacity && capacity > 0 ? format(capacity) : '—',
          sizeFact(format, write.write_size || write.size || write.bytes), to && from && from !== to ? from + ' → ' + to : to || '—'];
      });
      projections.push({key:'write/' + key, title, medium:isNOR ? 'Firmware' : isDisk ? 'OS' : undefined,
        scope, source, tableAction:replace ? action : undefined, changes,
        ...(replace ? {} : preservedPartitions(storage, changed, erases))});
    }
    const ec = value.ec, installed = inventory?.ec;
    if (ec || value.skip_ec || installed?.state === 'ready') {
      const status = value.skip_ec || !ec ? '本次保留' : ec.state === 'selected' ? '将更新'
        : ec.state === 'not-applicable' ? '板型不适用，本次跳过' : '等待核对板型';
      const versions = [installed?.version && translate('当前版本') + ' · ' + installed.version,
        ec?.version_text && translate('包内版本') + ' · ' + ec.version_text].filter(Boolean).join('　');
      projections.push({key:'retained/ec', title:'EC · ' + translate('控制器固件'), status, versions});
    }
    const disks = inventory?.storages || [];
    if (writtenDisks.size || touchesNOR && !touchesDisk) {
      for (const disk of disks) if (disk.id && !writtenDisks.has(disk.id))
        projections.push({key:'retained/' + disk.id, title:diskTitle(disk.id), status:'本次保留'});
    }
    if (touchesDisk && !touchesNOR && groups.size === 1)
      projections.push({key:'retained/nor', title:'NOR', status:'本次保留'});
    if (touchesNOR && !touchesDisk && groups.size === 1 && !disks.length)
      projections.push({key:'retained/system', title:translate('系统盘'), status:'本次保留'});

    const outside: string[] = [], details: string[] = [];
    const byMedium = new Map(projections.filter(item => item.medium).map(item => [item.medium, item]));
    for (const warning of new Set(value.warnings || [])) {
      const prefix = /^(Firmware|OS):\s*/.exec(warning);
      const text = prefix ? warning.slice(prefix[0].length) : warning;
      if (text === skipECNote) { details.push(text); continue; }
      const note = riskMessages[text], region = byMedium.get((prefix?.[1] as Projection['medium']) || note?.[0]);
      const message = note?.[1] || (region ? text : warning);
      if (region) (region.warnings ||= []).push(message);
      else outside.push(message);
    }
    return {projections, outside, details};
  }
  function projectionView(item: Projection, format: Bytes) {
    const header = item.status ? h('div', {class:'fl-map-heading'}, h('strong', null, item.title), h('span', null, item.status))
      : item.scope ? h('div', {class:mapClass(true)}, mapBody(item.scope, format))
      : h(Fragment, null, h('h4', null, item.title),
        item.source ? h('small', {class:'fl-map-source'}, item.source) : null,
        item.tableAction ? h('p', null, item.tableAction) : null);
    return h('section', {key:item.key, class:'fl-projection'}, header,
      item.versions ? h('small', {class:'fl-map-source'}, item.versions) : null,
      item.changes?.length ? h('table', {class:'fl-scope-table', 'data-compact':'true'}, h('tbody', null,
        h('tr', null, ['分区','分区容量','写入量','写入版本'].map(label => h('th', {key:label}, label))),
        item.changes.map((cells, index) => h('tr', {key:index},
          cells.map((value, col) => h('td', {...unlocalized, key:col}, value)))))) : null,
      item.erased?.length ? h('p', null, translate('涉及擦除') + ' · ' + item.erased.join('、')) : null,
      item.preserved?.length ? h('p', null, translate('保留') + ' · ' + item.preserved.join('、')) : null,
      item.warnings?.map(warning => h('p', {key:warning, class:'fl-risk-summary'}, warning)));
  }

  function writeDetails(value: FlashPlan, context: ReviewContext, format: Bytes, notes: string[]) {
    const writes = value.writes || [], erases = value.erase_ranges || [];
    const showRanges = value.confirm_after_prepare === true || erases.length > 0;
    const compact = context.nor && new Set(writes.map(write => write.storage || write.storage_id)).size === 1;
    const columns = compact ? ['分区', '写入字节'] : ['存储', '分区或范围', '写入字节'];
    if (showRanges) columns.push('偏移 / 容量');
    if (!compact) columns.push('写入范围 SHA-256');
    function extraRow(content: Child, className?: string) {
      return h('tr', null, h('td', {colSpan:columns.length, class:className}, content));
    }
    const rows = writes.map((write, index) => {
      const cells = [partitionName(write), format(write.write_size || write.size || write.bytes || 0)];
      if (!compact) cells.unshift((write.component ? write.component + ' · ' : '') + (write.storage || write.storage_id || '未知'));
      if (showRanges) cells.push(write.kind === 'layout' ? translate(write.target === 'gpt' ? '覆盖系统盘 GPT' : 'MTD 映射 / env 擦除')
        : (write.offset === undefined ? '未知' : write.offset) + ' / ' + (write.capacity === -1 ? translate('磁盘剩余空间') : format(write.capacity || 0)));
      if (!compact) cells.push(write.write_sha256 || write.sha256 || '未知');
      const found = writeMetadata(value, write);
      const facts = found ? payloadFacts({...found.content, sha256:'', payload_comparison:context.beforeComparison(found) || undefined}, format, '', true) : null;
      const padding = write.write_size && write.size !== undefined && write.write_size > write.size
        ? '载荷 ' + write.size + ' 字节，扇区尾部补零 ' + (write.write_size - write.size) + ' 字节' : '';
      const alternate = !compact && write.write_sha256 && write.sha256 && write.write_sha256 !== write.sha256;
      return h(Fragment, {key:index}, h('tr', null, cells.map((cell, col) => h('td', {key:col}, cell))),
        facts ? extraRow(facts, 'fl-content fl-write-content') : null,
        padding ? extraRow(padding) : null, alternate ? extraRow('载荷 SHA-256: ' + write.sha256) : null);
    });
    return h('details', {class:'fl-details'}, h('summary', null, '逐项写入明细'),
      h('table', {'data-compact':String(compact)}, h('tbody', null, h('tr', null, columns.map(label => h('th', {key:label}, label))), rows)),
      compact ? writes.map((write, index) => h(Fragment, {key:index},
        h('p', unlocalized, (write.partition || write.target) + ' · ' + translate('写入范围 SHA-256')),
        h('small', {class:'fl-hash'}, write.write_sha256 || write.sha256 || '未知'),
        write.write_sha256 && write.sha256 && write.write_sha256 !== write.sha256
          ? h('p', unlocalized, '载荷 SHA-256: ' + write.sha256) : null)) : null,
      erases.length ? h(Fragment, null, h('strong', null, '擦除风险范围（保守上限）'),
        erases.map((range, index) => h('p', {...unlocalized, key:index}, range.storage + ' · ' + range.offset + ' + ' + format(range.size)))) : null,
      notes.map(note => h('small', {key:note}, note)));
  }
  function PlanReview({value, context, format}: {value: FlashPlan; context: ReviewContext; format: Bytes}) {
    if (cardMode(value.mode) && value.media) {
      const m = value.media;
      return h(Fragment, null,
        h('h4', {class:'fl-card-summary'}, cardLabel(value.mode) + ' · ' + cardName(m) + ' · ' + format(m.size)),
        h('p', null, '板号 ', h('span', unlocalized, value.board_serial + '  ·  ' + m.id + '  ·  ' + m.media_id.slice(-8))),
        h('p', {class:'fl-risk-summary'}, '将覆盖该介质的分区表和数据。不会写入板内存储或自动重启。'),
        h('p', {class:'fl-hint'}, value.verify === 'none' ? '写入后不回读校验。' : '写入后完整回读校验。'),
        h('p', {class:value.mode === 'production-card' ? 'fl-card-warning' : 'fl-hint'}, cardWarning(value.mode, m)),
        h('p', {class:'fl-card-image'}, h('span', unlocalized, value.artifact?.name || ''),
          h('span', null, '写入量', ' ', format(value.total_bytes || 0))),
        h('details', {class:'fl-details'}, h('summary', null, '写入范围与校验摘要'),
          h('p', unlocalized, m.media_id),
          value.writes?.map((item, index) => h('p', {...unlocalized, key:index},
            item.partition + ' · ' + item.offset + ' + ' + format(item.write_size || item.size || 0)
            + ' · SHA-256 ' + item.write_sha256))));
    }
    const scope = writeScope(value, context, format);
    const sources: Record<string, string> = {builtin:'DeckLab 内置', image:'镜像自带'};
    const source = sources[value.loader_source || ''];
    return h(Fragment, null,
      !value.writes?.length ? value.components?.map(component => h('p', {...unlocalized, key:component.label}, component.label + ' · ' + component.name)) : null,
      value.ram_loaders?.length ? h('details', {class:'fl-details'}, h('summary', unlocalized,
        translate('临时刷机环境（仅内存）') + (source ? ' · ' + translate(source) : '')),
        value.ram_loaders.map(loader => h('p', {...unlocalized, key:loader.name},
          loader.name + ' · ' + format(loader.size) + ' · SHA-256 ' + loader.sha256))) : null,
      context.prepareOnly ? h('p', null, '此步骤不写入存储。') : null,
      scope.projections.map(item => projectionView(item, format)),
      writeDetails(value, context, format, scope.details),
      scope.outside.map(warning => h('p', {key:warning, class:'fl-risk-summary'}, warning)));
  }
  function mountReview(host: HTMLElement, format: Bytes) {
    let available = false;
    return {
      show(value: FlashPlan, context: ReviewContext) {
        render(h(PlanReview, {key:value.id || value.plan_id, value, context, format}), host);
        available = true;
      },
      reset() { render(null, host); available = false; },
      available() { return available; },
      imageMap(partitions: Partition[], payloads: Write[], title: string) {
        const view = mapModel({partitions}, payloads, [], title, {image:true});
        return view ? h('div', {class:mapClass(view.review)}, mapBody(view, format)) : null;
      },
      imagePayload(content: PayloadFacts) { return payloadFacts(content, format, '', true); },
    };
  }

  return {mountReview};
})(window);
