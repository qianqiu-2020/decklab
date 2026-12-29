import {requireFlashImageArtifact} from './image-inputs';
import type {FlashImageArtifact} from './image-inputs';
import type {FlashImagePreparationJob} from './image-preparation';
import {DeckLabFlashStorageLayout} from './storage-layout';

/* Package layout review in the normal flash workspace. Table revisions change a cached image. */
type FlashCatalogueContent = FlashPayloadFactsReceipt;
interface FlashCataloguePart {
  name?: string; payload?: string; offset?: number; size?: number; remaining?: boolean;
  available?: boolean; sha256?: string; payload_size?: number;
}
interface FlashCatalogueFirmware {name?: string; member?: string; sha256?: string; version?: string | number; cab_digests?: string[]}
export interface FlashFirmwareTable {
  name: string; format: string; selected?: boolean; sha256?: string; partitions?: FlashCataloguePart[];
}
export interface FlashCataloguePreparation {
  reused?: boolean;
  decoder?: string;
  parallel_readback?: boolean;
  layout_version?: number;
  metadata_version?: number;
  chip_families?: string[];
  catalogue?: FlashFirmwareTable[];
  payload_metadata?: {partition: string; sha256?: string; content?: FlashCatalogueContent}[];
  firmware_versions?: FlashCatalogueFirmware[];
  table_choice?: {name: string; destination: string; original_id?: string};
  ec?: {member: string; size?: number; sha256?: string; version_text: string};
}
interface FlashCatalogueRevisionResult {artifact?: FlashImageArtifact; preparation_task?: FlashImagePreparationJob}

export const {mountCatalogue, mountInspectedCatalogue} = (function (browser: Window) {
  'use strict';

  const {h, render, Fragment} = browser.preact;
  const raw = {'data-i18n-ignore':''};
  const tr = (label: string) => browser.DeckLabI18n?.translate(label) ?? label;
  type Child = import('preact').ComponentChildren;
  type Medium = 'mtd' | 'gpt';
  type Content = FlashCatalogueContent;
  type Part = FlashCataloguePart;
  type Firmware = FlashCatalogueFirmware;
  interface Row extends Part {content?: Content; versionText?: string; firmware?: Firmware}
  type Table = FlashFirmwareTable;
  type Prepared = FlashCataloguePreparation;
  type Job = FlashImagePreparationJob;
  type Artifact = FlashImageArtifact;
  interface Source {id: string; name?: string; job?: Job}
  interface Entry {source: Source; table: Table; prepared: Prepared}
  interface Restore {name: string; original: string}
  type Choice = Entry | Restore;
  interface Revision {current(): boolean; finish(): void}
  interface Options {
    format(size: number): string;
    review: {
      imageMap(partitions: Part[], payloads: {partition?: string; offset?: number; size?: number}[], title: string): Child;
      imagePayload(content: Content): Child;
    };
    client: {
      request<T extends object>(url: string, body?: object): Promise<T>;
    watch(job: Omit<Job, 'result'> & {result?: FlashCatalogueRevisionResult}, scope: {key: string}, onUpdate: (job: Job) => void,
      current: () => boolean, missingResult: FlashCatalogueRevisionResult):
        Promise<FlashCatalogueRevisionResult | null>;
    };
    requestId(): string;
    begin(): Revision | undefined;
    artifact(id: string): Artifact | undefined;
    apply(previousId: string, revised: Artifact, preparation?: Job): void;
    status(message: string): void;
  }

  function rowFacts(entry: Entry, medium: Medium): Row[] {
    const metadata = entry.prepared.payload_metadata || [];
    return (entry.table.partitions || []).map(part => {
      const matches = metadata.filter(item => item.partition === part.name);
      const hit = part.sha256 ? matches.find(item => item.sha256 === part.sha256)
        : matches.length === 1 && (entry.prepared.catalogue || []).every(table =>
          !(table.partitions || []).some(other => other.name === part.name && other.payload !== part.payload))
          ? matches[0] : undefined;
      const firmware = medium === 'mtd' && part.sha256 ? entry.prepared.firmware_versions?.find(item =>
        item.member === part.payload && item.sha256 === part.sha256) : undefined;
      return {...part, content:part.available !== false ? hit?.content : undefined, firmware};
    });
  }
  function imageRows(rows: Row[], options: Options, ec = false) {
    return h('table', {class:'fl-image-table'},
      h('tr', null, h('th', null, ec ? '固件文件' : '分区 / 文件'), h('th', null, '载荷大小'),
        h('th', null, ec ? '版本' : '版本 / 文件系统')),
      rows.map((row, index) => {
        const size = Number.isSafeInteger(row.payload_size) ? row.payload_size : row.content?.size;
        const version = [row.versionText || DeckLabFlashStorageLayout.payloadTitle(row.content), row.content?.filesystem?.type].filter(Boolean).join(' · ');
        const cab = row.firmware?.cab_digests || [];
        return h('tr', {key:index}, h('td', null, h('strong', raw, row.name || '镜像文件'),
          row.payload && h('small', raw, row.payload), row.remaining && h('small', null, '分区延伸到磁盘末尾')),
          h('td', null, size !== undefined && Number.isSafeInteger(size) ? options.format(size) : '—'),
          h('td', null, row.available === false ? h('span', null, '未附带载荷') : h(Fragment, null,
            (version || row.firmware?.version == null) && h('span', raw, version || '—'),
            row.firmware?.version != null && h('small', raw, tr(cab.length ? 'CAB 版本' : '发布版本号') + ' ' + row.firmware.version),
            (row.content || cab.length > 0) && h('details', null, h('summary', null, '详细信息'),
              row.content && h('div', null, options.review.imagePayload(row.content)),
              cab.length > 0 && h('small', null, 'CAB SHA-256'),
              cab.map((digest, i) => h('small', {key:i, class:'fl-hash'}, digest))))));
      }));
  }
  function catalogue(sources: Source[], embedded: string, full: boolean) {
    const groups: Record<Medium, Entry[]> = {mtd:[], gpt:[]};
    const ec: Row[] = [], standalone: Row[][] = [];
    for (const source of sources) {
      const prepared = source.job?.result?.preparation;
      if (!prepared) continue;
      const tables = prepared.catalogue || [];
      for (const table of tables) {
        if (table.name === 'partition_flash.json' || (table.format !== 'mtd' && table.format !== 'gpt')) continue;
        if (table.format === 'mtd' && full && embedded && table.name !== embedded) continue;
        groups[table.format].push({source, table, prepared});
      }
      if (!tables.length && prepared.payload_metadata?.length) {
        standalone.push(prepared.payload_metadata.map(item => ({name:item.partition, content:item.content})));
      }
      if (prepared.ec) {
        const part = prepared.ec;
        ec.push({name:part.member, payload_size:part.size, versionText:part.version_text,
          firmware:prepared.firmware_versions?.find(item => item.name === 'EC' && item.member === part.member && item.sha256 === part.sha256)});
      }
    }
    return {groups, ec, standalone};
  }
  function tableChoices(entries: Entry[], canonical: string, full: boolean) {
    const active = entries.find(entry => entry.table.selected && entry.table.name === canonical)
      || entries.find(entry => entry.table.selected);
    const writable = !!active && full && active.table.name === canonical;
    const chosen = active && active.prepared.table_choice?.destination === active.table.name ? active.prepared.table_choice : undefined;
    const ordered = active ? [active, ...entries.filter(entry => entry !== active)] : entries;
    const choices: Choice[] = ordered.filter((entry, index) => {
      if (chosen && entry !== active && entry.table.name === chosen.name && entry.table.sha256 === active?.table.sha256) return false;
      return !ordered.slice(0, index).some(other =>
        other.table.name === entry.table.name && other.table.sha256 && other.table.sha256 === entry.table.sha256);
    });
    if (writable && chosen?.original_id) choices.splice(1, 0, {name:canonical, original:chosen.original_id});
    return {active, writable, chosen, choices};
  }

  function mountCatalogue(host: HTMLElement, details: HTMLDetailsElement, options: Options) {
    let visibleView: object | null = null;

    async function revise(active: Entry, choice: Choice) {
      const revision = options.begin();
      if (!revision) return;
      try {
        if ('original' in choice) {
          let original = options.artifact(choice.original);
          if (!original) original = (await options.client.request<{artifacts: Artifact[]}>('/api/image-library')).artifacts
            .find(item => item.id === choice.original);
          if (!revision.current()) return;
          if (!original) throw new Error('原镜像已移除，请重新选择');
          options.apply(active.source.id, original);
        } else {
          const message = '正在准备所选分区表…';
          options.status(message);
          const response = await options.client.request<{task: Omit<Job, 'result'> & {result?: FlashCatalogueRevisionResult}}>('/api/image-workspace', {action:'select-table',
            id:active.source.id, path:active.table.name, table_id:choice.source.id, table:choice.table.name, request_id:options.requestId()});
          const result = await options.client.watch(response.task, {key:''}, job => {
            if (revision.current() && job.progress?.total) options.status(tr(message) + ' ' +
              options.format(job.progress.done || 0) + ' / ' + options.format(job.progress.total));
          }, revision.current, {});
          if (!revision.current() || !result) return;
          if (!result.artifact) throw new Error('镜像尚未准备好');
          options.apply(active.source.id, requireFlashImageArtifact(result.artifact), result.preparation_task);
        }
      } catch (error) {
        if (revision.current()) options.status(error instanceof Error ? error.message : String(error));
      } finally {
        revision.finish();
      }
    }

    function show(sources: Source[], mode: string, embedded: string, locked: boolean) {
      const signature = JSON.stringify([locked, mode, embedded, sources.map(({id, job}) => [id, job?.id, job?.state])]);
      if (host.dataset.signature === signature) return;
      host.dataset.signature = signature;
      const view = visibleView = {};
      const model = catalogue(sources, embedded, mode === 'full');
      const selected = {mtd:0, gpt:0};

      function mediumSection(medium: Medium) {
        const entries = model.groups[medium];
        if (!entries.length) return null;
        const title = medium === 'mtd' ? 'NOR' : '系统盘（OS）';
        const canonical = medium === 'mtd' ? 'partition_nor.json' : 'partition_universal.json';
        const {choices, active, chosen, writable} = tableChoices(entries, canonical, mode === 'full');
        const index = selected[medium], visible = choices[index];
        if (!visible || 'original' in visible) return null;
        const rows = rowFacts(visible, medium);
        const payloads = rows.filter(part => part.available !== false).map(part =>
          ({partition:part.name, offset:part.offset, size:part.payload_size || part.content?.size}));
        function change(event: import('preact').TargetedEvent<HTMLSelectElement, Event>) {
          if (locked || visibleView !== view) return;
          const next = Number(event.currentTarget.value), choice = choices[next];
          if (!choice) return;
          if (active && ('original' in choice || writable && choice !== active)) void revise(active, choice);
          else { selected[medium] = next; paint(); }
        }
        function label(choice: Choice) {
          if ('original' in choice) return choice.name;
          if (chosen) return choice === active ? chosen.name : choice.table.name;
          const duplicate = choices.some(other => other !== choice && 'table' in other && other.table.name === choice.table.name);
          return choice.table.name + (duplicate ? ' · ' + (choice.source.name || choice.source.id) : '');
        }
        return h('section', {key:medium}, h('h4', null, title),
          sources.length > 1 && active?.source.name && h('small', raw, active.source.name),
          choices.length > 1 ? h('label', null, writable ? '刷写分区表' : '查看分区表',
            h('select', {value:String(index), disabled:locked, onChange:change},
              choices.map((choice, i) => h('option', {...raw, key:i, value:String(i)}, label(choice)))))
            : h('small', raw, label(visible)),
          !active && h('small', null, '随包附带，本次配置未写入此介质'),
          h('div', {key:visible.source.id + ':' + visible.table.name + ':' + index},
            options.review.imageMap(visible.table.partitions || [], payloads, title), imageRows(rows, options)));
      }
      function paint() {
        render(h(Fragment, null,
          model.standalone.map((rows, i) => h('section', {key:'source-' + i}, h('h4', null, '镜像分区'), imageRows(rows, options))),
          mediumSection('mtd'),
          model.ec.length > 0 && h('section', {key:'ec'}, h('h4', null, 'EC'), imageRows(model.ec, options, true)),
          mediumSection('gpt')), host);
      }
      paint();
      details.hidden = !host.childElementCount;
    }
    function clear() {
      if (!visibleView) return;
      visibleView = null;
      delete host.dataset.signature;
      render(null, host);
      details.hidden = true;
    }
    return {show, clear};
  }

  function InspectedCatalogue({tables}: {tables: Table[]}) {
    const entries = tables.filter(table => table.name !== 'partition_flash.json');
    const selected = entries.filter(table => table.selected);
    const bundled = entries.filter(table => !table.selected);
    function group(table: Table, index: number) {
      const title = table.selected
        ? tr(table.format === 'mtd' ? '镜像包内 NOR 分区' : '镜像包内系统分区')
        : table.name;
      const partitionList = (table.partitions || []).map(part => part.name + (part.payload
        ? ' ← ' + part.payload + (part.available === false ? '（' + tr('未附带载荷') + '）' : '')
        : '')).join(' · ');
      return h('div', {key:table.name + ':' + index}, h('strong', raw, title), h('p', raw, partitionList));
    }
    return h(Fragment, null, selected.map(group), bundled.length > 0 && h('details', null,
      h('summary', raw, tr('附带分区表，不在本次刷机配置中')), bundled.map(group)));
  }
  function mountInspectedCatalogue(host: HTMLElement) {
    return (tables?: Table[]) => render(tables?.length ? h(InspectedCatalogue, {tables}) : null, host);
  }
  return {mountCatalogue, mountInspectedCatalogue};
})(window);
