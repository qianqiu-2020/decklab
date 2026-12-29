/* Partition maps and payload facts shared by readout and write review. */
export namespace DeckLabFlashStorageLayout {
  const {h, Fragment} = window.preact;
  type Child = import('preact').ComponentChildren;
  export function translate(value: string) { return window.DeckLabI18n?.translate(value) ?? value; }

  export type Bytes = (size?: number) => string;
  export type Partition = FlashPartitionReceipt;
  export type PayloadFacts = FlashPayloadFactsReceipt;
  export type PayloadComparison = FlashPayloadComparisonReceipt;
  type Filesystem = FlashFilesystemReceipt;
  export type Disk = FlashInspectionDiskReceipt;
  export type Storage = Partial<Disk>;
  export interface StorageLayout {storages?: Disk[]}
  export type Write = FlashWriteScopeReceipt;
  export type EraseRange = FlashEraseScopeReceipt;
  export type Metadata = FlashPayloadMetadataReceipt;
  export type StorageInventory = Partial<FlashStorageInventoryReceipt>;
  interface MapReview {replace?: boolean; before?: Storage; source?: string; tableAction?: string; image?: boolean}
  interface MapSpan {name?: string; offset: number; size: number; remaining?: boolean}
  interface MapLane {label: string; kind: 'original' | 'partition' | 'erase' | 'write'; rows: MapSpan[]}
  export interface MapView {
    lanes: MapLane[]; total: number; capacityKnown: boolean;
    title: string; source?: string; tableAction?: string; review: boolean;
  }

  export const unlocalized = {'data-i18n-ignore':''};

  export function sizeFact(format: Bytes, size: number | undefined) {
    return Number.isSafeInteger(size) ? format(size as number) : '—';
  }
  function systemSummary(fs?: Filesystem) { return [fs?.type, fs?.label].filter(Boolean).join(' · '); }
  export function payloadTitle(content?: PayloadFacts) {
    if (!content) return '';
    if (content.version) return content.version;
    const {boot, filesystem:fs} = content;
    if (fs?.empty === true) return translate(fs.label?.toUpperCase() === 'ESP' ? 'ESP 为空' : '空文件系统');
    if (boot?.kernel_files?.length) return translate('内核文件') + ' · ' + boot.kernel_files.slice(0, 3).join(', ');
    if (boot?.efi?.length) return translate('EFI 启动文件') + ' · ' + boot.efi.slice(0, 3).join(', ');
    if (boot?.entries?.length) return translate('引导项') + ' · ' + boot.entries.slice(0, 4).join(', ');
    if (boot?.configs?.length) return translate('引导配置') + ' · ' + boot.configs.slice(0, 3).join(', ');
    if (fs?.label?.toUpperCase() === 'ESP' && fs.type?.startsWith('fat')) return translate('EFI 系统分区');
    return '';
  }
  function fact(label: string, value: string | number) { return h('small', unlocalized, translate(label) + ' · ' + value); }
  function kernelTitle(kernel: FlashKernelReceipt) {
    return [kernel.release, kernel.build].filter(Boolean).join(' ');
  }
  function systemFacts(content: PayloadFacts, format: Bytes) {
    const kernels = content.kernels || [], boot = content.boot || {}, partitions = content.partitions || [];
    return h(Fragment, null,
      content.sparse ? fact('Android sparse，展开后', format(content.expanded_size || 0)) : null,
      content.filesystem ? fact('文件系统', systemSummary(content.filesystem)) : null,
      kernels.slice(0, 3).map((kernel, index) => {
        const title = kernelTitle(kernel);
        if (content.version === 'Linux ' + title)
          return kernel.build_info ? h('small', {...unlocalized, key:index}, kernel.build_info) : null;
        return h(Fragment, {key:index}, fact('内核', [title, kernel.build_info].filter(Boolean).join(' ')));
      }),
      !kernels.length && content.kernel_modules?.length ? fact('内核模块', content.kernel_modules.join(', ')) : null,
      boot.loader && boot.loader !== content.version ? fact('引导程序', boot.loader) : null,
      boot.entries?.length && (content.version || boot.efi?.length || boot.kernel_files?.length)
        ? fact('引导项', boot.entries.slice(0, 4).join(' ; ')) : null,
      boot.efi?.length && content.version ? fact('EFI 启动文件', boot.efi.slice(0, 3).join(', ')) : null,
      partitions.length ? h('details', null, h('summary', unlocalized, translate('磁盘分区') + ' · ' + partitions.length),
        partitions.map((part, index) => {
          const details = [part.name || ('#' + part.index), sizeFact(format, part.size)];
          if (part.filesystem) details.push(systemSummary(part.filesystem));
          const kernel = part.kernels?.[0] || part.content?.kernels?.[0];
          const version = part.versions?.[0]?.value || payloadTitle(part.content || part);
          const label = kernel ? 'Linux ' + kernelTitle(kernel) : '';
          if (version && version !== label && (!kernel || version !== 'Linux ' + kernel.release)) details.push(version);
          if (kernel) details.push([label, kernel.build_info].filter(Boolean).join(' '));
          return h('small', {...unlocalized, key:index}, details.join(' · '));
        })) : null);
  }
  function payloadComparison(comparison: PayloadComparison | undefined) {
    if (!comparison || !Number.isSafeInteger(comparison.size) || comparison.size <= 0) return null;
    const before = comparison.phase === 'before';
    const label = before ? (comparison.matches ? '与替换文件一致' : '与替换文件不同')
      : comparison.matches ? '与本次载荷一致' : '与本次载荷不同';
    const size = comparison.size + ' ' + translate('字节');
    return h(Fragment, null, fact(label, size),
      h('details', null, h('summary', unlocalized,
        translate(before ? '按替换文件长度 SHA-256' : '载荷范围 SHA-256') + ' · ' + size),
        h('small', {class:'fl-hash'}, translate(before ? '板上备份' : '板上回读') + ' · ' + comparison.sha256),
        h('small', {class:'fl-hash'}, translate(before ? '替换文件' : '本次载荷') + ' · ' + comparison.expected_sha256)));
  }
  export function payloadFacts(content: PayloadFacts | null | undefined, format: Bytes, fallback = '', omitSize = false, hashScope?: string) {
    if (!content) return h('small', null, fallback || '尚未读取');
    const labels: Record<string, string> = {'unknown':content.format === 'compressed' ? '压缩镜像，未解析内容' : '版本未知',
      'not-applicable':'配置内容，无软件版本', 'empty':'空白分区', 'invalid-format':'无法解析内容格式',
      'no-version-files':'未找到版本文件'};
    const scope = hashScope || content.sha256_scope;
    const hashLabel = scope === 'partition' ? '整分区 SHA-256' : '载荷 SHA-256';
    return h(Fragment, null,
      h('span', {class:'fl-content-title', ...unlocalized},
        payloadTitle(content) || translate(labels[content.version_state || ''] || '版本未知')),
      content.description ? h('small', unlocalized, content.description) : null,
      content.built_at ? fact('构建时间', content.built_at) : null,
      !omitSize && content.size !== undefined ? h('small', unlocalized, format(content.size)) : null,
      systemFacts(content, format), payloadComparison(content.payload_comparison),
      content.sha256 ? h('details', null, h('summary', unlocalized, translate(hashLabel) +
        (Number.isSafeInteger(content.size) ? ' · ' + content.size + ' ' + translate('字节') : '')),
        h('small', {class:'fl-hash'}, content.sha256)) : null);
  }

  function extent(offset: number | undefined, size: number | undefined) {
    return offset !== undefined && offset >= 0 && size !== undefined && size > 0
      && Number.isSafeInteger(offset) && Number.isSafeInteger(size) && Number.isSafeInteger(offset + size);
  }
  function mapParts(rows: Partition[] | undefined): MapSpan[] {
    return (rows || []).flatMap(part => part.offset !== undefined && part.size !== undefined && extent(part.offset, part.size)
      ? [{name: part.name || part.id, offset:part.offset, size:part.size}] : []);
  }
  export function mapModel(storage: Storage, writes: Write[], erases: EraseRange[], title: string, review?: MapReview): MapView | null {
    const partitions = mapParts(storage.partitions), payloads: MapSpan[] = [], lanes: MapLane[] = [];
    for (const write of writes) {
      if (write.kind === 'layout' || write.offset === undefined) continue;
      const offset = write.offset, name = write.partition || write.target || translate('完整磁盘');
      const size = write.write_size || write.size;
      if (size !== undefined && extent(offset, size)) {
        payloads.push({name, offset, size});
        if (review?.replace && write.capacity === -1) {
          const remaining = storage.size !== undefined && storage.size > offset ? storage.size - offset : size;
          partitions.push({name, offset, size:remaining, remaining:true});
        }
      }
      const capacity = write.capacity;
      if (capacity !== undefined && extent(offset, capacity)
          && !partitions.some(part => part.offset === offset && part.size === capacity)) {
        partitions.push({name, offset, size:capacity});
      }
    }
    if (review?.image) {
      for (const part of storage.partitions || []) {
        if (!part.remaining || part.offset === undefined || !extent(part.offset, 1)) continue;
        const payload = payloads.find(item => item.name === part.name && item.offset === part.offset);
        partitions.push({name:part.name, offset:part.offset, size:payload?.size || 1, remaining:true});
      }
    }
    function lane(label: string, kind: MapLane['kind'], rows: MapSpan[]) {
      if (rows.length) lanes.push({label, kind, rows:rows.sort((a, b) => a.offset - b.offset)});
    }
    if (review?.replace) lane('原有分区', 'original', mapParts(review.before?.partitions));
    else lane(review?.image ? '镜像分区' : storage.capacity_source === 'spacemit-ram-v1' ? '加载器分区映射'
      : storage.partitions?.length ? '现有分区' : '目标分区', 'partition', partitions);
    lane('擦除上限', 'erase', mapParts(erases));
    if (review?.replace) lane('新分区', 'partition', partitions);
    lane(review?.image ? '包内载荷' : '将写入', 'write', payloads);
    if (!lanes.length) return null;
    const end = Math.max(...lanes.flatMap(item => item.rows.map(span => span.offset + span.size)));
    const size = storage.size;
    const known = size !== undefined && extent(0, size) && size >= end;
    return {lanes, total:known ? size : end, capacityKnown:known && storage.capacity_verified !== false,
      title:review ? title : translate(title) + ' · ' + (storage.physical_device || storage.label || storage.id),
      source:review?.source, tableAction:review?.replace ? review.tableAction || '重写分区表' : undefined, review:!!review};
  }
  export function mapBody(view: MapView, format: Bytes) {
    const tracks: Child[] = [], legends: Child[] = [];
    for (const lane of view.lanes) {
      const blocks: Child[] = [], items: Child[] = [], edges = new Set<number>();
      for (const [index, part] of lane.rows.entries()) {
        const range = format(part.offset) + '–' + (part.remaining ? translate('磁盘末尾') : format(part.offset + part.size));
        const size = part.remaining ? translate('磁盘剩余空间') : format(part.size);
        let block: HTMLSpanElement | null = null;
        const highlight = (on: boolean) => { if (block) block.dataset.highlight = String(on); };
        blocks.push(h('span', {key:index, 'data-kind':lane.kind, title:[part.name, size, range].filter(Boolean).join(' · '),
          style:{left:(100 * part.offset / view.total) + '%', width:(100 * part.size / view.total) + '%'},
          ref:(element: HTMLSpanElement | null) => { block = element; }},
          part.name && lane.kind !== 'erase' ? h('b', unlocalized, part.name) : null));
        edges.add(part.offset);
        edges.add(part.offset + part.size);
        items.push(h('li', {key:index, 'data-kind':lane.kind, tabIndex:0,
          onMouseEnter:() => highlight(true),
          onMouseLeave:(event: import('preact').TargetedMouseEvent<HTMLLIElement>) =>
            highlight(document.activeElement === event.currentTarget),
          onFocus:() => highlight(true), onBlur:() => highlight(false)},
          part.name ? h('strong', unlocalized, part.name) : null, h('span', unlocalized, size + ' · ' + range)));
      }
      const boundaries = [...edges].filter(offset => offset > 0 && offset < view.total).map(offset =>
        h('i', {key:offset, class:'fl-map-boundary', style:{left:(100 * offset / view.total) + '%'}}));
      const track = h('div', {class:'fl-map-track', 'aria-hidden':'true'}, blocks, boundaries);
      tracks.push(h('div', {key:lane.kind, class:'fl-map-lane'},
        view.review ? h('span', {class:'fl-lane-label'}, lane.label) : null, track));
      const legend = h('ul', {class:'fl-map-legend'}, items);
      if (view.review) legends.push(h(Fragment, {key:lane.kind}, h('strong', null, lane.label), legend));
      else tracks.push(h(Fragment, {key:lane.kind + '-legend'}, legend));
    }
    return h(Fragment, null, h('div', {class:'fl-map-heading'}, h('strong', unlocalized, view.title),
      h('span', null, (view.capacityKnown ? '' : translate('范围参考') + ' · ') + format(view.total))),
      view.source ? h('small', {class:'fl-map-source'}, view.source) : null,
      view.tableAction ? h('p', null, view.tableAction) : null,
      tracks, view.review ? h('details', null, h('summary', null, '查看范围坐标'), legends) : null);
  }
  export function mapClass(review: boolean) { return 'fl-map' + (review ? ' fl-map-review' : ''); }
}
