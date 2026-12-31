// The collector owns all quota math and selects the verified extractions.
// A storage check never prepares an image or accesses a board.
import {createRequest} from '../tasks/client';

const {h, render, Fragment} = window.preact;
const tr = (value: string) => window.DeckLabI18n?.translate(value) ?? value;
const endpoint = '/api/image-workspace';
interface StorageInfo {
  disk: {available: boolean; total: number; free: number; margin: number};
  flash: {temporary: number; images: number; workdirs: number; reserved: number; limit: number;
    used: number; remaining: number; available: number; expansion_limit: number};
  transfers: {used: number; count: number; max_files: number; limit: number; max_file: number; pending: number};
  reclaim: {bytes: number; count: number; revision: string; status: string; in_use?: number; unverified?: number};
}

function size(bytes: number) {
  const units = ['B','KiB','MiB','GiB','TiB'];
  let index = 0;
  while (bytes >= 1024 && index < units.length - 1) { bytes /= 1024; index++; }
  return Number(bytes.toFixed(2)) + ' ' + units[index];
}

function Summary({info, clear, busy}: {info: StorageInfo; clear(): void; busy: boolean}) {
  const {disk, flash, reclaim, transfers} = info;
  const parts = [
    {key:'images', name:'镜像缓存', amount:flash.images},
    {key:'work', name:'工作副本', amount:flash.workdirs},
    {key:'temp', name:'刷机临时文件', amount:flash.temporary},
    {key:'reserved', name:'任务预留', amount:flash.reserved},
  ];
  const explanation = !disk.available ? '无法确认磁盘余量。' :
    flash.available < flash.remaining ? '可用空间受数据盘余量限制。' :
    flash.reserved ? '已扣除运行中任务预留的额度。' : '可用空间受刷机缓存额度限制。';
  const canClear = reclaim.status === 'ready' && reclaim.bytes > 0 && !!reclaim.revision;
  const counts = (canClear || reclaim.status === 'protected') &&
    Number.isSafeInteger(reclaim.in_use) && Number.isSafeInteger(reclaim.unverified);
  const hint = canClear ? '保留原包和工作副本。下次使用时会重新解包。'
    : reclaim.status === 'busy' ? '任务正在使用缓存，请在结束后刷新。'
    : reclaim.status === 'unavailable' ? '暂时无法核实缓存占用，已暂停清理。'
    : reclaim.status === 'protected' ? '保留正在使用、已修改或无法核实的文件。'
    : flash.images > 0 ? '没有闲置解包缓存。加载器、刷机备份等文件单独保留。' : '没有闲置解包缓存。';
  return h(Fragment, null,
    h('div', {class:'storage-overview'},
      h('div', null, h('span', null, '刷机可用空间'),
        h('strong', {id:'storage-available'}, disk.available ? size(flash.available) : '—')),
      h('div', null, h('span', null,'数据盘可用空间'),
        h('strong', null, disk.available ? size(disk.free) : '—'),
        disk.available && h('small', null, ' / ', size(disk.total)))),
    h('p', {class:'storage-explanation'}, explanation),
    h('section', {class:'storage-section'},
      h('div', {class:'storage-line'}, h('strong', null,'刷机缓存'),
        h('span', null, size(flash.used), ' / ', size(flash.limit))),
      h('div', {class:'storage-bar','aria-hidden':'true'}, parts.map(part =>
        h('span', {key:part.key, class:'storage-'+part.key, style:{width:(part.amount/flash.limit*100)+'%'}}))),
      h('dl', {class:'storage-parts'}, parts.map(part => h('div', {key:part.key},
        h('dt', null, h('i', {class:'storage-'+part.key, 'aria-hidden':'true'}), part.name), h('dd', null, size(part.amount))))),
      h('div', {class:'storage-clean'},
        h('div', null, h('strong', null, '可清理的解包缓存', ' · ', canClear ? size(reclaim.bytes) :
          ['busy','unavailable'].includes(reclaim.status) ? '—' : '0 B'),
        counts && h('p', {class:'storage-counts'},
          h('span', null, '可清理', ' ', reclaim.count),
          h('span', null, '占用中', ' ', reclaim.in_use),
          h('span', null, '无法核实', ' ', reclaim.unverified)),
        h('p', null, counts && !canClear && reclaim.unverified
          ? '没有有效回执或解包内容有变动时会保留文件。' : hint)),
        h('button', {id:'storage-clear', type:'button', disabled:busy || !canClear, onClick:clear}, '清理闲置缓存'))),
    h('section', {class:'storage-section'},
      h('div', {class:'storage-line'}, h('strong', null, '文件传输额度'),
        h('span', null, size(transfers.used), ' / ', size(transfers.limit))),
      h('p', null, '已登记文件', ' ', transfers.count, ' / ', transfers.max_files, ' · ', '单文件上限', ' ', size(transfers.max_file)),
      h('p', null, '上传、下载和从控制机引用的原包共用这份额度。')),
    h('p', {class:'storage-footnote'},
      h('span', null, '单个镜像最多可展开', ' ', size(flash.expansion_limit)),
      h('span', null, '数据盘保留', ' ', size(disk.margin))));
}

export function createStorage(byId: (id: string) => HTMLElement, fetch: typeof window.fetch, authorized: () => boolean) {
  const request = createRequest(fetch);
  let generation = 0, busy = false, clearing = false;
  let report: StorageInfo | undefined;
  let note = '';
  const dialog = () => byId('image-storage-dialog') as HTMLDialogElement;
  function paint() {
    const view = dialog();
    render(h(Fragment, null,
      h('div', {class:'agent-share-head'}, h('strong', {id:'storage-title'}, '磁盘占用'),
        h('div', {class:'is-actions'},
          h('button', {id:'storage-refresh', type:'button', disabled:busy, onClick:() => refresh()}, '刷新'),
          h('button', {id:'storage-close', type:'button', disabled:clearing, onClick:() => view.close()}, '关闭'))),
      h('p', {id:'storage-status', role:'status', hidden:!note}, note),
      report && h(Summary, {info:report, busy, clear})), view);
  }
  function current(seq: number) {
    return seq === generation && dialog().open && authorized();
  }
  async function refresh(message = '') {
    if (busy || !authorized()) return;
    const seq = ++generation;
    busy = true;
    note = '正在统计磁盘占用…';
    paint();
    try {
      const result = await request<StorageInfo>(endpoint, {action:'usage'});
      if (!current(seq)) return;
      if (!result.flash || !result.disk || !result.transfers || !result.reclaim) throw new Error();
      report = result;
      note = message;
    } catch {
      if (!current(seq)) return;
      report = undefined;
      note = [message, tr('无法读取磁盘占用，请确认工位版本和管理权限后刷新。')].filter(Boolean).join(' ');
    } finally {
      if (current(seq)) { busy = false; paint(); }
    }
  }
  async function clear() {
    const choice = report?.reclaim;
    if (!choice?.revision || choice.status !== 'ready' || busy || !authorized()) return;
    if (!window.confirm(tr('清理闲置解包缓存？') + ' ' + size(choice.bytes) + '\n' +
      tr('保留原包和工作副本。下次使用时会重新解包。'))) return;
    const seq = ++generation;
    clearing = busy = true;
    note = '正在清理闲置缓存…';
    paint();
    let result = '';
    try {
      const reply = await request<{released_bytes: number; skipped: number}>(endpoint, {action:'clear-cache', revision:choice.revision});
      if (!Number.isSafeInteger(reply.released_bytes) || reply.released_bytes < 0) throw new Error();
      result = tr('已清理') + ' ' + size(reply.released_bytes) + (reply.skipped ? ' · ' + tr('部分缓存已跳过') : '');
    } catch (error) {
      result = error instanceof Error && 'status' in error && error.status === 409
        ? tr('缓存占用已变化，请重新核对。') : tr('清理结果未确认，请核对当前用量。');
    } finally {
      // Even when the reply is lost, only read the new state. Never replay a clear.
      clearing = false;
      if (current(seq)) { busy = false; await refresh(result); }
    }
  }
  function open() {
    if (!authorized() || clearing || dialog().open) return;
    const view = dialog();
    view.oncancel = event => { if (clearing) event.preventDefault(); };
    view.onclose = () => { if (!view.open) { ++generation; report = undefined; } };
    report = undefined;
    busy = false;
    note = '';
    paint();
    view.showModal();
    void refresh();
  }
  function updateAccess() {
    if (!authorized() && dialog()?.open) dialog().close();
  }
  return {open,updateAccess};
}
