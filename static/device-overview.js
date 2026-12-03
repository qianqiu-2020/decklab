(function (global) {
  'use strict';

  const {h, render, Fragment} = global.preact;
  const states = [
    ['online', 'count-online', '在线设备'],
    ['offline', 'count-history', '历史设备'],
    ['pending', 'count-pending', '待识别串口'],
  ];
  const filterOptions = [
    ['all', '全部设备'], ['active', '待识别＋在线'], ['pending', '待识别'],
    ['online', '在线'], ['offline', '历史 / 离线'],
  ];

  function StatusCounts({counts, filter, onChange}) {
    return states.map(([status, id, label]) => h('button', {
      key: status, type: 'button', 'data-filter': status, 'aria-pressed': filter === status,
      onClick: () => onChange({filter: filter === status ? 'all' : status}),
    }, h('strong', {id}, counts[status]), h('span', null, label)));
  }

  function Select({id, label, value, choices, onSelect}) {
    return h('select', {id, 'aria-label': label, value, onChange: event => onSelect(event.currentTarget.value)},
      choices.map(([key, text]) => h('option', {key, value: key}, text)));
  }

  function DeviceFilters({query, filter, sort, onChange, focusSearch}) {
    return h(Fragment, null,
      h('input', {id: 'device-search', type: 'search', placeholder: '搜索设备或 USB 位置',
        'aria-label': '搜索设备', value: query, onInput: event => onChange({query: event.currentTarget.value})}),
      h(Select, {id: 'device-filter', label: '设备状态', value: filter,
        choices: filterOptions, onSelect: value => onChange({filter: value})}),
      h(Select, {id: 'device-sort', label: '设备排序', value: sort,
        choices: [['status', '状态优先'], ['manual', '手动排序']], onSelect: value => onChange({sort: value})}),
      h('button', {id: 'device-clear-filters', type: 'button', hidden: !query && filter === 'all',
        onClick: () => { onChange({query: '', filter: 'all'}); focusSearch(); }}, '清除筛选'));
  }

  function mount(byId, onChange) {
    const overview = byId('device-overview'), filters = byId('device-filters');
    const focusSearch = () => byId('device-search').focus();
    let previous = {};
    return function update(view) {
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

  global.DeckLabDeviceOverview = {mount};
}(window));
