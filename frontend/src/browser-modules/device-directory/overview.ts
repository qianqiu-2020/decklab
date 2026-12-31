import type {ById, Filter, Filters, Overview, Sort} from './model';

type DeviceConnectionStatus =
  | {kind: 'connecting' | 'unreachable'}
  | {kind: 'connected'; devices: number; checkedAt: number; storage?: 'low' | 'unavailable'};

const {h, render, Fragment} = window.preact;
function translate(value: string) { return window.DeckLabI18n?.translate(value) ?? value; }
const states = [
  ['online', 'count-online', '在线设备'],
  ['offline', 'count-history', '历史设备'],
  ['pending', 'count-pending', '待识别串口'],
] as const;
const filterOptions = [
  ['all', '全部设备'], ['active', '待识别＋在线'], ['pending', '待识别'],
  ['online', '在线'], ['offline', '历史 / 离线'],
] as const;
const sortOptions = [['status', '状态优先'], ['port', '按接口'], ['manual', '手动排序']] as const;
const filterStorageKey = 'decklab.device-filter.v1';

export function loadStatusFilter(): Filter {
  try {
    const saved = window.localStorage.getItem(filterStorageKey);
    return filterOptions.find(([key]) => key === saved)?.[0] ?? 'all';
  } catch { return 'all'; }
}

export function saveStatusFilter(filter: Filter) {
  try { window.localStorage.setItem(filterStorageKey, filter); }
  catch { /* Filtering still works on this page when storage is blocked. */ }
}

type Counts = Pick<Overview, 'online' | 'offline' | 'pending'>;
type ChangeFilters = (changes: Partial<Filters>) => void;
function StationConnection({status}: {status: DeviceConnectionStatus}) {
  let text: string;
  let detail = '', storage = '';
  if (status.kind === 'connected') {
    const time = new Date(status.checkedAt).toLocaleTimeString(window.DeckLabI18n?.locale ?? 'zh-CN');
    storage = status.storage === 'low' ? '日志磁盘空间不足' :
      status.storage === 'unavailable' ? '日志磁盘状态不可用' : '';
    text = translate('已连接');
    detail = ' · ' + status.devices + translate(' 台设备 · ') + time;
  } else {
    text = translate(status.kind === 'unreachable' ? '服务不可达' : '连接中…');
  }
  const warning = status.kind === 'unreachable' || status.kind === 'connected' && !!status.storage;
  return h(Fragment, null,
    h('span', {id:'conn-dot', className:warning ? 'dot bad' : 'dot', 'aria-hidden':'true'}),
    h('span', {id:'conn-txt', 'data-i18n-ignore':''}, text,
      detail && h('span', {className:'connection-details'}, detail),
      storage && h('span', {className:'connection-warning'}, ' · ' + translate(storage))));
}

export function mountConnection(host: HTMLElement | null) {
  if (!host) return (_status: DeviceConnectionStatus) => {};
  // The existing button is also the diagnostics entry and keeps native focus
  // while Preact replaces the old package's static connection display.
  host.textContent = '';
  let status: DeviceConnectionStatus = {kind:'connecting'};
  const draw = () => render(h(StationConnection, {status}), host);
  window.addEventListener?.('decklab-language-change', draw);
  draw();
  return (next: DeviceConnectionStatus) => { status = next; draw(); };
}

function StatusCounts({counts, filter, onChange}: {
  counts: Counts; filter: Filter; onChange: ChangeFilters;
}) {
  return states.map(([status, id, label]) => h('button', {
    key: status, type: 'button', 'data-filter': status, 'aria-pressed': filter === status,
    onClick: () => onChange({filter: filter === status ? 'all' : status}),
  }, h('strong', {id}, counts[status]), h('span', null, label)));
}

interface SelectProps<T extends string> {
  id: string;
  label: string;
  value: T;
  choices: readonly (readonly [T, string])[];
  onSelect: (value: T) => void;
}

function Select<T extends string>({id, label, value, choices, onSelect}: SelectProps<T>) {
  return h('select', {id, 'aria-label': label, value, onChange: event => {
    const value = (event.currentTarget as HTMLSelectElement).value;
    const choice = choices.find(([key]) => key === value);
    if (choice) onSelect(choice[0]);
  }},
    choices.map(([key, text]) => h('option', {key, value: key}, text)));
}

function DeviceFilters({query, filter, sort, canNumber, onNumber, onChange, focusSearch}: Filters & {
  canNumber?: boolean; onNumber: () => void; onChange: ChangeFilters; focusSearch: () => void;
}) {
  return h(Fragment, null,
    h('input', {id: 'device-search', type: 'search', placeholder: '搜索设备或 USB 位置',
      'aria-label': '搜索设备', value: query, onInput: event => onChange({query: event.currentTarget.value})}),
    h(Select<Filter>, {id: 'device-filter', label: '设备状态', value: filter,
      choices: filterOptions, onSelect: value => onChange({filter: value})}),
    h(Select<Sort>, {id: 'device-sort', label: '设备排序', value: sort,
      choices: sortOptions, onSelect: value => onChange({sort: value})}),
    h('button', {id: 'device-number-ports', type: 'button', disabled: !canNumber,
      title: '按当前列表的接口顺序写入 0…N-1 别名', onClick: onNumber}, '按当前接口顺序编号'),
    h('button', {id: 'device-clear-filters', type: 'button', hidden: !query && filter === 'all',
      onClick: () => { onChange({query: '', filter: 'all'}); focusSearch(); }}, '清除筛选'));
}

export function mountOverview(byId: ById, onChange: ChangeFilters, onNumber: () => void = () => {}) {
  const overview = byId('device-overview'), filters = byId('device-filters');
  const focusSearch = () => byId('device-search').focus();
  let previous: Partial<Overview> = {};
  return function update(view: Overview) {
    if (previous.online !== view.online || previous.offline !== view.offline ||
        previous.pending !== view.pending || previous.filter !== view.filter) {
      render(h(StatusCounts, {counts: view, filter: view.filter, onChange}), overview);
    }
    if (previous.query !== view.query || previous.filter !== view.filter || previous.sort !== view.sort ||
        previous.canNumber !== view.canNumber) {
      render(h(DeviceFilters, {query: view.query, filter: view.filter, sort: view.sort,
        canNumber: view.canNumber, onNumber, onChange, focusSearch}), filters);
    }
    previous = view;
  };
}
