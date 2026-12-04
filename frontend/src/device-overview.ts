type DeviceConnectionStatus =
  | {kind: 'connecting' | 'unreachable'}
  | {kind: 'connected'; devices: number; checkedAt: number; storage?: 'low' | 'unavailable'};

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
  function StationConnection({status}: {status: DeviceConnectionStatus}) {
    let text: string;
    if (status.kind === 'connected') {
      const time = new Date(status.checkedAt).toLocaleTimeString(global.DeckLabI18n?.locale ?? 'zh-CN');
      const storage = status.storage === 'low' ? '日志磁盘空间不足' :
        status.storage === 'unavailable' ? '日志磁盘状态不可用' : '';
      text = translate('已连接 · ') + status.devices + translate(' 台设备 · ') + time;
      if (storage) text += ' · ' + translate(storage);
    } else {
      text = translate(status.kind === 'unreachable' ? '服务不可达' : '连接中…');
    }
    const warning = status.kind === 'unreachable' || status.kind === 'connected' && !!status.storage;
    return h(Fragment, null,
      h('span', {id:'conn-dot', className:warning ? 'dot bad' : 'dot', 'aria-hidden':'true'}),
      h('span', {id:'conn-txt', 'data-i18n-ignore':''}, text));
  }

  function mountConnection(host: HTMLElement | null) {
    if (!host) return (_status: DeviceConnectionStatus) => {};
    // The existing button is also the diagnostics entry and keeps native focus
    // while Preact replaces the old package's static connection display.
    host.textContent = '';
    let status: DeviceConnectionStatus = {kind:'connecting'};
    const draw = () => render(h(StationConnection, {status}), host);
    global.addEventListener?.('decklab-language-change', draw);
    draw();
    return (next: DeviceConnectionStatus) => { status = next; draw(); };
  }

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

  type UsageKey = DeviceUsageKey;
  type UsageNumber = DeviceUsageNumber;
  type UsagePoint = DeviceUsagePoint;
  type Resource = DeviceUsageResource;
  type Usage = DeviceUsage;
  type Metric = DeviceUsageMetric;
  interface UsageBoard {key: string; serial?: string; system_usage?: Usage}
  interface UsageRange {start: number; end: number; usage?: Usage}
  interface Sample {time: number; value: number; gap?: boolean}
  interface MetricHistory {metric: Metric; samples: Sample[]; plot: Sample[]; peak?: number}
  interface HistoryData extends UsageRange {
    trend: UsagePoint[];
    metrics: Metric[];
    histories: Map<UsageKey, MetricHistory>;
  }
  const timeRanges = [['hour', '近 1 小时'], ['day', '近 24 小时'], ['week', '近 7 天']] as const;
  type Period = typeof timeRanges[number][0];
  const pageSize = 12;

  function usageValue(point: UsagePoint, key: UsageKey) {
    return typeof key === 'string' ? point[4]?.[key] : point[key];
  }
  function defined(value: UsageNumber): value is number {
    return typeof value === 'number' && Number.isFinite(value);
  }
  function translate(value: string) { return global.DeckLabI18n?.translate(value) ?? value; }
  function capacity(metric?: Resource) {
    if (!metric || !defined(metric.total_kib) || metric.total_kib <= 0) return '—';
    const units = ['KiB', 'MiB', 'GiB', 'TiB'];
    let amount = metric.total_kib, scale = 1, index = 0;
    while (amount >= 1024 && index < units.length - 1) { amount /= 1024; scale *= 1024; index++; }
    return (defined(metric.used_kib) ? (metric.used_kib / scale).toFixed(1) : '—') +
      ' / ' + amount.toFixed(1) + ' ' + units[index];
  }
  function usageMetrics(usage: Usage) {
    function formatCores(used: UsageNumber, total: number) {
      const value = defined(used) ? used.toLocaleString(undefined, {minimumFractionDigits:1, maximumFractionDigits:2}) : '—';
      return value + ' / ' + total + ' ' + translate('核');
    }
    const cores = usage.cpu_cores, groups = cores?.models || [];
    const metrics: Metric[] = groups.map(group => {
      const aggregate = groups.length === 1 && !defined(group.used);
      return [group.name, formatCores(aggregate ? cores?.used : group.used, group.count),
        aggregate ? 1 : group.name, aggregate ? usage.cpu : group.percent, !aggregate];
    });
    if (!metrics.length) {
      const cpu = cores ? formatCores(cores.used, cores.total) : defined(usage.cpu) ? usage.cpu + '%' : '—';
      metrics.push(['CPU', cpu, 1, usage.cpu]);
    }
    metrics.push(['内存', capacity(usage.memory), 2, usage.memory?.percent],
      ['磁盘 /', capacity(usage.disk), 3, usage.disk?.percent]);
    return metrics;
  }
  function plotUsageSamples(samples: Sample[], start: number, end: number, width: number) {
    const result: Sample[] = [];
    let bucket = -1, first: Sample | undefined, low: Sample | undefined, high: Sample | undefined, last: Sample | undefined;
    function flush() {
      if (!first || !low || !high || !last) return;
      result.push(...[...new Set([first, low, high, last])].sort((a, b) => a.time - b.time));
    }
    for (const sample of samples) {
      const index = Math.floor(width * (sample.time - start) / (end - start));
      sample.gap = !last || sample.time - last.time > 105;
      if (index !== bucket || sample.gap) {
        flush();
        first = low = high = sample;
        bucket = index;
      }
      if (!low || sample.value < low.value) low = sample;
      if (!high || sample.value > high.value) high = sample;
      last = sample;
    }
    flush();
    return result;
  }
  function drawUsageHistory(chart: HTMLCanvasElement, points: Sample[], start: number, end: number, selected: Sample) {
    const context = chart.getContext?.('2d');
    if (!context) return;
    const design = getComputedStyle(document.documentElement);
    const w = chart.width, h = chart.height, edge = 7;
    const xAt = (time: number) => edge + (w - edge * 2) * (time - start) / (end - start);
    const yAt = (percent: number) => edge + (h - edge * 2) * (100 - percent) / 100;
    context.clearRect(0, 0, w, h);
    context.strokeStyle = design.getPropertyValue('--line-strong').trim();
    context.lineWidth = 1;
    context.beginPath();
    [0, 50, 100].forEach(percent => {
      context.moveTo(edge, yAt(percent));
      context.lineTo(w - edge, yAt(percent));
    });
    context.stroke();
    context.strokeStyle = context.fillStyle = design.getPropertyValue('--accent').trim();
    context.lineWidth = 2;
    context.beginPath();
    points.forEach(sample => {
      const x = xAt(sample.time), y = yAt(sample.value);
      if (sample.gap) context.moveTo(x, y);
      else context.lineTo(x, y);
    });
    context.stroke();
    points.forEach(sample => {
      context.beginPath();
      context.arc(xAt(sample.time), yAt(sample.value), points.length > 90 ? 1 : 2, 0, Math.PI * 2);
      context.fill();
    });
    const x = xAt(selected.time), y = yAt(selected.value);
    context.lineWidth = 1;
    context.beginPath();
    context.moveTo(x, edge);
    context.lineTo(x, h - edge);
    context.stroke();
    context.beginPath();
    context.arc(x, y, 5, 0, Math.PI * 2);
    context.fill();
  }
  function toHistory(range: UsageRange): HistoryData {
    const {start, end, usage} = range;
    const trend = (usage?.trend || []).filter(([time]) => time >= start && time <= end);
    const metrics = usageMetrics(usage || {});
    if (!metrics.some(metric => metric[2] === 1) && trend.some(point => defined(point[1]) && !point[4]))
      metrics.unshift(['CPU', '', 1]);
    for (const key of ['X100', 'A100', 'X60']) {
      if (!metrics.some(metric => metric[0] === key) && trend.some(point => defined(point[4]?.[key])))
        metrics.unshift([key, '', key]);
    }
    return {...range, trend, metrics, histories:new Map()};
  }
  function metricHistory(data: HistoryData, key: UsageKey) {
    let current = data.histories.get(key);
    if (current) return current;
    const metric = data.metrics.find(entry => entry[2] === key);
    if (!metric) return;
    const samples = data.trend.flatMap(point => {
      const value = usageValue(point, key);
      return defined(value) ? [{time:point[0], value}] : [];
    });
    current = {metric, samples, plot:plotUsageSamples(samples, data.start, data.end, 160),
      peak:samples.length ? Math.max(...samples.map(sample => sample.value)) : undefined};
    data.histories.set(key, current);
    return current;
  }
  function percent(value: UsageNumber) {
    return defined(value) ? value.toLocaleString(undefined, {maximumFractionDigits:2}) + '%' : '—';
  }
  function timeLabel(time: number, period: Period) {
    const date = new Date(time * 1000);
    const clock = date.toLocaleTimeString(undefined, {hour12:false});
    return period === 'hour' ? clock : date.toLocaleDateString(undefined, {month:'numeric',day:'numeric'}) + ' ' + clock;
  }
  function closestSample(samples: Sample[], time: number) {
    let lower = 0, upper = samples.length - 1;
    while (lower < upper) {
      const middle = Math.floor((lower + upper) / 2);
      if (samples[middle].time < time) lower = middle + 1;
      else upper = middle;
    }
    return lower && time - samples[lower - 1].time <= samples[lower].time - time ? lower - 1 : lower;
  }
  interface HistorySelection {sampleTime?: number; offset: number; showRecords: boolean}
  interface InspectorProps {
    data: HistoryData;
    history: MetricHistory;
    selected: HistorySelection;
    period: Period;
    onSample(time: number): void;
    onPage(offset: number): void;
    onToggle(open: boolean): void;
  }
  function HistoryInspector({data, history, selected, period, onSample, onPage, onToggle}: InspectorProps) {
    const {start, end} = data, {samples, plot, metric, peak} = history;
    if (!samples.length) return h('div', {class:'usage-inspector'}, h('p', {class:'empty-output'}, '该指标暂无采样。'));
    const previous = samples.findIndex(sample => sample.time === selected.sampleTime);
    const index = previous >= 0 ? previous : samples.length - 1;
    const sample = samples[index], date = new Date(sample.time * 1000);
    const stamped = timeLabel(sample.time, period), reading = percent(sample.value);
    const label = timeRanges.find(([range]) => range === period)?.[1] || '';
    const offset = Math.min(selected.offset, Math.floor((samples.length - 1) / pageSize) * pageSize);
    const endIndex = samples.length - offset;
    function pick(event: import('preact').TargetedMouseEvent<HTMLCanvasElement>) {
      const canvas = event.currentTarget, box = canvas.getBoundingClientRect();
      if (!box.width) return;
      const ratio = ((event.clientX - box.left) / box.width * canvas.width - 7) / (canvas.width - 14);
      const closest = closestSample(samples, start + ratio * (end - start));
      if (closest !== index) onSample(samples[closest].time);
    }
    return h('div', {class:'usage-inspector'},
      h('div', {class:'usage-summary'},
        h('div', {class:'usage-current'}, h('span', null, '所选采样'),
          h('strong', {class:sample.value > 80 ? 'usage-high' : undefined}, reading),
          h('time', {dateTime:date.toISOString(), title:date.toLocaleString()}, stamped)),
        h('div', {class:'usage-peak'}, h('span', null, '时段峰值'), h('strong', null, percent(peak)))),
      h('div', {class:'usage-chart-frame'},
        h('div', {class:'usage-history-y'}, ['100%','50%','0%'].map(value => h('span', {key:value}, value))),
        h('canvas', {class:'usage-history-chart', width:520, height:170, role:'img',
          'aria-label':translate(metric[0]) + ' · ' + translate(label), onClick:pick,
          onPointerMove(event: import('preact').TargetedPointerEvent<HTMLCanvasElement>) {
            if (event.pointerType !== 'touch') pick(event);
          },
          ref(chart: HTMLCanvasElement | null) { if (chart) drawUsageHistory(chart, plot, start, end, sample); }}),
        h('div', {class:'usage-history-x'}, [start, (start + end) / 2, end].map((time, index) => {
          const tick = new Date(time * 1000);
          const text = period === 'week' ? tick.toLocaleDateString(undefined, {month:'numeric',day:'numeric'})
            : tick.toLocaleTimeString(undefined, {hour:'2-digit',minute:'2-digit',hour12:false});
          return h('time', {key:index, dateTime:tick.toISOString()}, text);
        }))),
      h('input', {class:'usage-history-slider', type:'range', min:'0', max:String(samples.length - 1), step:'1',
        disabled:samples.length < 2, value:String(index), 'aria-label':translate('选择采样时间'),
        'aria-valuetext':stamped + ' · ' + reading, onInput(event: import('preact').TargetedInputEvent<HTMLInputElement>) {
          const current = samples[Number(event.currentTarget.value)];
          if (current) onSample(current.time);
        }}),
      h('details', {class:'usage-records', open:selected.showRecords,
        onToggle(event: import('preact').TargetedEvent<HTMLDetailsElement>) { onToggle(event.currentTarget.open); }},
        h('summary', null, '采样记录'),
        h('table', null, h('thead', null, h('tr', null, h('th', {scope:'col'}, '采样时间'), h('th', {scope:'col'}, '占用率'))),
          h('tbody', null, samples.slice(Math.max(0, endIndex - pageSize), endIndex).reverse().map(entry =>
            h('tr', {key:entry.time}, h('td', null, h('time', {dateTime:new Date(entry.time * 1000).toISOString()}, timeLabel(entry.time, period))),
              h('td', null, percent(entry.value)))))),
        h('div', {class:'usage-records-page', hidden:samples.length <= pageSize},
          h('button', {type:'button', disabled:offset === 0, onClick:() => onPage(offset - pageSize)}, '较新'),
          h('button', {type:'button', disabled:offset + pageSize >= samples.length, onClick:() => onPage(offset + pageSize)}, '较早'))));
  }

  interface HistoryProps {
    hasSerial: boolean;
    period: Period;
    state: 'loading' | 'failed' | 'ready';
    data?: HistoryData;
    selectedMetric?: UsageKey;
    selection: HistorySelection;
    changePeriod(period: Period): void;
    changeMetric(key: UsageKey): void;
    changeSample(time: number): void;
    changePage(offset: number): void;
    showRecords(open: boolean): void;
    retry(): void;
  }
  function UsageHistoryPanel(props: HistoryProps) {
    const {data, period, state} = props;
    const status = state === 'loading' ? h('p', {class:'empty-output', role:'status'}, '正在读取性能历史…')
      : state === 'failed' ? h(Fragment, null, h('p', {class:'empty-output'}, '读取性能历史失败。'),
        h('button', {type:'button', onClick:props.retry}, '重试'))
      : !data?.trend.length ? h('p', {class:'empty-output'}, '所选时段暂无采样。') : null;
    const metric = data?.metrics.find(entry => entry[2] === props.selectedMetric) || data?.metrics[0];
    const history = data && metric ? metricHistory(data, metric[2]) : undefined;
    return h(Fragment, null,
      h('div', {class:'usage-history-range'},
        h('select', {value:period, disabled:!props.hasSerial, 'aria-label':translate('性能历史时间范围'),
          onChange(event: import('preact').TargetedEvent<HTMLSelectElement>) {
            const requested = timeRanges.find(([key]) => key === event.currentTarget.value);
            if (requested) props.changePeriod(requested[0]);
          }}, timeRanges.map(([key, label]) => h('option', {key, value:key}, label))),
        h('small', null, '保留最近 7 天')),
      status || (data && history ? h(Fragment, null, h('div', {class:'usage-sample-count'}, data.trend.length + ' 个采样点'),
        h('div', {class:'usage-metrics', 'aria-label':translate('选择性能指标')},
          data.metrics.map(([label, , key]) => h('button', {type:'button', key, 'data-metric':String(key),
            'aria-pressed':String(key === metric?.[2]), onClick:() => props.changeMetric(key)}, label))),
        h(HistoryInspector, {data, history, selected:props.selection, period,
          onSample:props.changeSample, onPage:props.changePage, onToggle:props.showRecords})) : null));
  }
  function mountUsageHistory(host: HTMLElement, fetch: typeof global.fetch) {
    let board: UsageBoard | null | undefined;
    let period: Period = 'hour';
    let state: HistoryProps['state'] = 'ready';
    let data: HistoryData | undefined, selectedMetric: UsageKey | undefined;
    let selection: HistorySelection = {offset:0, showRecords:false};
    let fingerprint = '', pending: AbortController | null = null;

    function draw() {
      render(h(UsageHistoryPanel, {hasSerial:!!board?.serial, period, state, data, selectedMetric, selection,
        changePeriod(value) {
          if (value === period) return;
          period = value; selection = {...selection, sampleTime:undefined, offset:0};
          update(board);
        },
        changeMetric(key) { selectedMetric = key; selection = {...selection, offset:0}; draw(); },
        changeSample(time) { selection = {...selection, sampleTime:time}; draw(); },
        changePage(offset) { selection = {...selection, offset}; draw(); },
        showRecords(open) { selection = {...selection, showRecords:open}; },
        retry() { fingerprint = ''; update(board); },
      }), host);
    }
    function update(next: UsageBoard | null | undefined) {
      if (next?.key !== board?.key || (next?.serial || '') !== (board?.serial || '')) {
        period = 'hour'; selectedMetric = undefined;
        selection = {offset:0, showRecords:false};
      }
      board = next;
      const usage = board?.system_usage;
      const signature = JSON.stringify([board?.key, board?.serial, period, usage?.sampled_at, usage?.trend?.[0]?.[0]]);
      if (signature === fingerprint) return;
      fingerprint = signature;
      pending?.abort();
      pending = null;
      const end = Math.max(Date.now() / 1000, usage?.sampled_at || 0);
      if (!board?.serial || period === 'hour' && usage?.sampled_at) {
        state = 'ready';
        data = toHistory({start:end - 3600, end, usage});
        draw();
        return;
      }
      const key = board.key, serial = board.serial;
      const request = new AbortController();
      pending = request;
      state = 'loading'; data = undefined; draw();
      fetch('/api/board-usage-history?' + new URLSearchParams({key, serial, range:period}), {cache:'no-store', signal:request.signal})
        .then(async response => {
          if (!response.ok) throw new Error('Performance history unavailable');
          const result: UsageRange = await response.json();
          if (!result || !Number.isFinite(result.start) || !Number.isFinite(result.end)) throw new Error('Invalid performance range');
          return toHistory(result);
        }).then(result => {
          if (pending !== request) return;
          data = result; state = 'ready';
        }, () => {
          if (pending !== request) return;
          state = 'failed';
        }).then(() => {
          if (pending !== request) return;
          pending = null;
          draw();
        });
    }
    return update;
  }

  Object.assign(global, {DeckLabDeviceOverview: {mount, mountConnection, mountUsageHistory, usageMetrics, usageValue}});
}(window));
