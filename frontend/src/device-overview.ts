(function (global: Window) {
  'use strict';

  const {h, render, Fragment} = global.preact;
  const states = [
    ['online', 'count-online', '在线设备'],
    ['offline', 'count-history', '历史设备'],
    ['pending', 'count-pending', '待识别串口'],
  ] as const;
  const filterOptions = [
    ['all', '全部设备'], ['active', '待识别＋在线'], ['pending', '待识别'],
    ['online', '在线'], ['offline', '历史 / 离线'],
  ] as const;
  const sortOptions = [['status', '状态优先'], ['manual', '手动排序']] as const;

  type DeviceStatus = typeof states[number][0];
  type DeviceFilter = typeof filterOptions[number][0];
  type DeviceSort = typeof sortOptions[number][0];
  type Counts = Record<DeviceStatus, number>;
  interface Filters {query: string; filter: DeviceFilter; sort: DeviceSort}
  type ChangeFilters = (changes: Partial<Filters>) => void;
  type Overview = Counts & Filters;

  function StatusCounts({counts, filter, onChange}: {
    counts: Counts; filter: DeviceFilter; onChange: ChangeFilters;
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

  function DeviceFilters({query, filter, sort, onChange, focusSearch}: Filters & {
    onChange: ChangeFilters; focusSearch: () => void;
  }) {
    return h(Fragment, null,
      h('input', {id: 'device-search', type: 'search', placeholder: '搜索设备或 USB 位置',
        'aria-label': '搜索设备', value: query, onInput: event => onChange({query: event.currentTarget.value})}),
      h(Select<DeviceFilter>, {id: 'device-filter', label: '设备状态', value: filter,
        choices: filterOptions, onSelect: value => onChange({filter: value})}),
      h(Select<DeviceSort>, {id: 'device-sort', label: '设备排序', value: sort,
        choices: sortOptions, onSelect: value => onChange({sort: value})}),
      h('button', {id: 'device-clear-filters', type: 'button', hidden: !query && filter === 'all',
        onClick: () => { onChange({query: '', filter: 'all'}); focusSearch(); }}, '清除筛选'));
  }

  function mount(byId: (id: string) => HTMLElement, onChange: ChangeFilters) {
    const overview = byId('device-overview'), filters = byId('device-filters');
    const focusSearch = () => byId('device-search').focus();
    let previous: Partial<Overview> = {};
    return function update(view: Overview) {
      if (previous.online !== view.online || previous.offline !== view.offline ||
          previous.pending !== view.pending || previous.filter !== view.filter) {
        render(h(StatusCounts, {counts: view, filter: view.filter, onChange}), overview);
      }
      if (previous.query !== view.query || previous.filter !== view.filter || previous.sort !== view.sort) {
        render(h(DeviceFilters, {query: view.query, filter: view.filter, sort: view.sort, onChange, focusSearch}), filters);
      }
      previous = view;
    };
  }

  Object.assign(global, {DeckLabDeviceOverview: {mount}});
}(window));
