import {boardAvailability} from './availability';
import {captureWarning, previousBoard, reconnection} from './serial-conflict';
import type {Board, Translate} from './model';
import {usageMetrics, usageValue, type DeviceUsage, type DeviceUsageKey, type DeviceUsagePoint} from './usage-model';

interface OutputEntry {text?: string; at?: number; archived?: boolean}
type Child = import('preact').ComponentChild;
type OnHistory = (event: MouseEvent) => void;
interface CardOptions {
  openArchive?: OnHistory;
  name: string;
  pending: boolean;
  healthFailed: boolean;
  flashOnly: boolean;
  flashAge: string;
  portAlias: string;
  translate: Translate;
}

interface CardProps {
  openArchive?: OnHistory;
  reconnect?: string;
  name: string;
  pending: boolean;
  status: string;
  occupancy?: string;
  tone: 'dead' | 'flash' | 'live' | 'pending';
  connection: string;
  hostname?: string;
  serial: string;
  boardId?: string;
  flashAge: string;
  addresses: string;
  rescueNote?: string;
  logError?: string;
  conflict?: string;
  healthError: string | null;
  identityWarning: string;
  candidates?: string[];
  candidateHint?: string;
  degraded?: string;
  managementNote: string;
  portAlias: string;
}

interface Telemetry {
  outputSignature: string;
  usageSignature: string;
  activity: Child;
  usage: Child;
}

interface TelemetryOptions {
  now: number;
  language?: string;
  lightTheme?: boolean;
  ambiguous: boolean;
  onHistory: OnHistory;
  translate: Translate;
}

export interface DirectoryRow {
  id: string;
  deviceKey: string;
  dragLabel: string;
  reachable: boolean;
  ambiguous: boolean;
  title: string;
  ref: import('preact').RefCallback<HTMLDivElement>;
  content: CardProps;
  telemetry: Telemetry;
}

const managementStatuses = {online:'管理代理在线', offline:'管理代理离线', unknown:'管理代理状态未知'};

export function cardContent(d: Board, props: CardOptions): CardProps {
  var inf = d.info || {}, translate = props.translate;
  const observation = d.management_observation;
  const availability = observation?.reachable && observation.identity_verified ? observation.availability : 'unknown';
  const managementNote = observation && (observation.reachable
    ? observation.identity_verified ? 'BMC 可达，管理记录已匹配' : 'BMC 可达，未能匹配管理记录'
    : '未确认 BMC 可达');
  var status: string, tone: CardProps['tone'];
  const silent = d.alive && d.serial_health?.no_rx_since;
  const conflict = captureWarning(d, translate);
  const prior = previousBoard(d);
  if (conflict) { status = conflict.label; tone = 'pending'; }
  else if (silent) { status = '串口无回传'; tone = 'pending'; }
  else if (props.healthFailed) { status = '探测异常'; tone = 'dead'; }
  else if (props.flashOnly) { status = 'USB 下载模式'; tone = 'flash'; }
  else if (d.controller) { status = '板卡控制器'; tone = d.alive ? 'live' : 'dead'; }
  else if (d.management && !d.alive) {
    status = d.management.reachable ? 'BMC 在线' : 'BMC 离线';
    tone = d.management.reachable ? 'live' : 'dead';
  } else if (observation && !d.alive) {
    status = managementStatuses[availability] || managementStatuses.unknown;
    tone = availability === 'online' ? 'live' : 'dead';
  } else if (d.management_mode === 'port') { status = '接口模式'; tone = d.alive ? 'live' : 'dead'; }
  else if (d.state === 'pending') { status = prior ? '板号待核' : 'USB 临时身份'; tone = 'pending'; }
  else { status = d.alive ? '在线' : '历史设备'; tone = d.alive ? 'live' : 'dead'; }

  var connection = d.dev || ('上次连接 ' + (d.last_dev || '—'));
  if (props.flashOnly) connection = '串口离线，刷机 USB 已连接';
  else if (d.management && !d.dev) connection = 'Redfish · ' + translate('电源状态') + ' ' + d.management.power_state;
  else if (observation && !d.dev && !d.last_dev) connection = translate('仅通过 BMC 观察');
  var identityWarning = '';
  const observedOnly = inf.serial_source === 'bmc' && !d.alive;
  if (!d.controller && (d.identity_error || !observedOnly &&
      ((d.needs_provisioning && Object.keys(inf).length) || inf.identity_status === 'provisional'))) {
    identityWarning = (d.reported_serial ? 'SN ' + d.reported_serial + '：' : '') +
      (d.identity_error ? translate(d.identity_error) : (d.needs_provisioning
        ? 'EEPROM 尚未写入序列号；当前身份仅作过渡，请写入 ONIE TLV 0x23'
        : '该身份来源尚未正式确认；确认后迁入正式序列号档案'));
  }
  return {
    openArchive:props.openArchive,
    reconnect:prior ? translate('串口已重连') + ' · ' + prior.reconnect_ms + ' ms' : undefined,
    candidates:!prior && d.state === 'pending' && d.port_candidate
      ? [d.port_candidate, ...d.port_candidate.others].map(row =>
        translate('上次是') + ' ' + row.label + ' (' + row.serial + ', ' + translate('见于') + ' '
        + new Date(row.observed_at * 1000).toLocaleString() + ')') : undefined,
    candidateHint:reconnection(d),
    degraded:d.registry_degraded ? translate('注册库响应慢，暂时无法写入，请等待恢复') : undefined,
    occupancy:translate(boardAvailability(d).badge),
    name:props.name, pending:props.pending, status:conflict?.label ?? translate(status), tone, connection,
    hostname:d.hostname !== d.label ? d.hostname : '',
    serial:d.serial ? 'SN ' + d.serial : prior ? translate('上次是') + ' SN ' + prior.serial
      : d.by_path || (d.controller ? '' : '尚未绑定开发板序列号'),
    boardId:d.serial && d.key !== d.label ? d.key : '', flashAge:props.flashAge,
    addresses:(inf.ips || []).map(function (x) { return x.split(' ')[1].split('/')[0]; }).join(' '),
    conflict:conflict?.detail, rescueNote:d.rescue_note, logError:d.log_error,
    healthError:silent ? translate('采集器在线，串口命令发出后一直未收到数据。')
      : props.healthFailed ? d.serial_health?.reason || '' : null,
    identityWarning, managementNote:managementNote ? translate(managementNote) : '', portAlias:props.portAlias,
  };
}

function DeviceCard(props: CardProps & {telemetry: Telemetry}) {
  var h = window.preact.h;
  return h(window.preact.Fragment, null,
    h('div', {className:'r1'},
      props.pending ? h('span', {className:'nm pending-name'}, h('span', null, '待识别 · '),
        h('span', {'data-i18n-ignore':''}, props.name)) : h('span', {className:'nm', 'data-i18n-ignore':''}, props.name),
      props.portAlias ? h('span', {className:'pill port-alias', title:'接口别名'},
        h('span', {'data-i18n-ignore':''}, props.portAlias)) : null,
      h('span', {className:'pill ' + props.tone}, props.status),
      props.occupancy ? h('span', {className:'pill ' + (props.occupancy === '待恢复' ? 'pending' : 'flash')},
        props.occupancy) : null,
      props.hostname ? h('span', {className:'pill sniff'}, props.hostname) : null),
    h('div', {className:'meta'},
      h('span', null, props.connection),
      props.reconnect ? h('span', {title:props.serial}, props.reconnect, ' ',
        props.openArchive ? h('button', {type:'button', className:'device-usage-history-link', onClick:props.openArchive},
          '原板记录') : null) : h('span', null, props.serial),
      props.boardId ? h('span', null, 'ID ' + props.boardId) : null,
      props.managementNote ? h('span', null, props.managementNote) : null,
      props.flashAge ? h('span', null, '上次检测刷机 USB：' + props.flashAge) : null,
      props.addresses ? h('span', {className:'device-addresses'}, props.addresses) : null,
      props.candidates?.map(text => h('span', {'data-i18n-ignore':''}, text)),
      props.candidates?.length ? h('span', null, props.candidateHint || '请重新识别串口以核对板号') : null),
    props.conflict ? h('div', {className:'identity-error', role:'status'}, props.conflict) : null,
    props.degraded ? h('div', {className:'identity-error'}, props.degraded) : null,
    props.telemetry.activity, props.telemetry.usage,
    props.rescueNote ? h('div', {className:'last', style:{color:'var(--dead)'}}, props.rescueNote) : null,
    props.logError ? h('div', {className:'identity-error'}, '串口日志写入失败：' + props.logError) : null,
    props.healthError != null ? h('div', {className:'identity-error'}, props.healthError) : null,
    props.identityWarning ? h('div', {className:'identity-error'}, props.identityWarning) : null);
}

let timeFormatters: {clock: Intl.DateTimeFormat; day: Intl.DateTimeFormat; date: Intl.DateTimeFormat} | undefined;
window.addEventListener('languagechange', () => { timeFormatters = undefined; });

function sampleTime(at: number, today: Date, archived = false) {
  const date = new Date(at * 1000);
  timeFormatters ??= {
    clock:new Intl.DateTimeFormat(undefined, {hour:'numeric', minute:'numeric', second:'numeric', hour12:false}),
    day:new Intl.DateTimeFormat(undefined, {month:'2-digit', day:'2-digit'}),
    date:new Intl.DateTimeFormat(undefined, {year:'numeric', month:'2-digit', day:'2-digit'}),
  };
  const clock = timeFormatters.clock.format(date);
  const day = archived && date.toDateString() !== today.toDateString()
    ? (date.getFullYear() !== today.getFullYear() ? timeFormatters.date : timeFormatters.day).format(date) : '';
  return window.preact.h('time', {dateTime:date.toISOString(), title:date.toLocaleString()}, day ? day + ' ' + clock : clock);
}

function recentOutput(rows: OutputEntry[], today: Date) {
  const {h} = window.preact;
  const copies = new Map<string, number>();
  return h('div', {className:'device-activity' + (rows.length ? '' : ' empty-output')},
    rows.length ? rows.map(row => {
      // Keep surviving rows and text nodes when the three-line window advances.
      const identity = JSON.stringify([row.text, row.at, !!row.archived]);
      const copy = copies.get(identity) ?? 0;
      copies.set(identity, copy + 1);
      return h('div', {className:'device-output-line', key:identity + ':' + copy},
        row.at && row.at > 0 ? sampleTime(row.at, today, row.archived) : null,
        h('span', {title:row.text, 'data-i18n-ignore':''}, row.text));
    }) : '—');
}

type PlotPoint = [timestamp: number, value: number];
interface TrendProps {points: PlotPoint[]; start: number; label: string; min: number; max: number}
let trendColor: string | undefined;

class UsageTrend extends window.preact.Component<TrendProps> {
  private canvas = window.preact.createRef<HTMLCanvasElement>();

  componentDidMount() { this.draw(); }
  componentDidUpdate() { this.draw(); }

  private draw() {
    const canvas = this.canvas.current;
    const context = canvas?.getContext?.('2d');
    if (!canvas || !context) return;
    const {points, start, min, max} = this.props;
    const low = Math.max(0, min - 2), high = Math.min(100, max + 2);
    trendColor ??= window.getComputedStyle(document.documentElement).getPropertyValue('--accent').trim();
    context.clearRect(0, 0, canvas.width, canvas.height);
    context.lineWidth = 2.5;
    context.strokeStyle = context.fillStyle = trendColor;
    context.beginPath();
    const dots: Array<[number, number]> = [];
    let last = 0;
    points.forEach(([at, value], index) => {
      const x = 3 + (canvas.width - 6) * Math.min(1, (at - start) / 3600);
      const y = 3 + (canvas.height - 6) * (high - value) / (high - low);
      const gap = at - last > 105;
      if (gap) context.moveTo(x, y);
      else context.lineTo(x, y);
      if (gap || index === points.length - 1) dots.push([x, y]);
      last = at;
    });
    context.stroke();
    for (const [x, y] of dots) {
      context.beginPath();
      context.arc(x, y, 3, 0, Math.PI * 2);
      context.fill();
    }
  }

  render({label, min, max}: TrendProps) {
    return window.preact.h('canvas', {ref:this.canvas, className:'device-usage-trend', width:144, height:38,
      role:'img', 'aria-label':label, title:label + ' · ' + min + '–' + max + '%'});
  }
}

function usageTrend(trend: DeviceUsagePoint[], key: DeviceUsageKey, end: number, label: string) {
  const start = end - 3600, points: PlotPoint[] = [];
  for (const point of trend) {
    const value = usageValue(point, key);
    if (point[0] >= start && point[0] <= end + 5 && typeof value === 'number' && Number.isFinite(value)) {
      points.push([point[0], value]);
    }
  }
  if (!points.length) return null;
  const values = points.map(point => point[1]);
  return window.preact.h(UsageTrend, {points, start, label, min:Math.min(...values), max:Math.max(...values)});
}

const sampleSources = new Map([['adb','ADB'], ['ssh','SSH'], ['serial','串口']]);

function usageSummary(d: Board, usage: DeviceUsage, sampledAt: number, stale: boolean, opts: TelemetryOptions) {
  const {h} = window.preact;
  const {translate} = opts;
  const metrics = sampledAt ? usageMetrics(usage, translate) : [];
  const values = sampledAt ? h('div', {className:'device-usage-values'}, metrics.map(metric => {
    const [label, capacity, key, percent, split] = metric;
    const high = typeof percent === 'number' && percent > 80;
    return h('div', {key:label, className:high ? 'device-usage-high' : ''},
      h('span', null, label),
      h('strong', {'data-i18n-ignore':'', title:high ? translate('占用率高于 80%') : undefined}, capacity,
        split && typeof percent === 'number' && Number.isFinite(percent)
          ? h('span', {className:'device-usage-percent'}, ' · ' + percent.toLocaleString(undefined, {maximumFractionDigits:2}) + '%')
          : null),
      usageTrend(usage.trend || [], key, opts.now / 1000, translate(label) + ' · ' + translate('近 1 小时')));
  })) : h('span', null, d.alive ? '暂无用量数据' : '—');
  const source = sampleSources.get(usage.source || '');
  return h('div', {className:'device-usage' + (sampledAt ? '' : ' empty-output') + (stale ? ' device-usage-stale' : '')},
    values,
    sampledAt ? h('div', {className:'device-usage-sample'}, h('small', null, '采样'),
      sampleTime(sampledAt, new Date(opts.now)), source ? h('small', null, source) : null,
      stale ? h('small', null, '采样过期') : null) : null,
    d.serial || sampledAt ? h('button', {type:'button', className:'device-usage-history-link', key:'history',
      disabled:opts.ambiguous, onClick:opts.onHistory},
      h('svg', {className:'icon', 'aria-hidden':'true'}, h('use', {href:'/static/icons.svg#i-cpu-2'})),
      h('span', null, '性能历史')) : null);
}

export function cardTelemetry(d: Board, before: Telemetry | undefined, opts: TelemetryOptions): Telemetry {
  const today = new Date(opts.now);
  const output = (d.recent_output || [{text:d.last_line, at:d.last_rx}])
    .filter(row => row.text && !/^--- (以下为历史串口日志|历史结束)/.test(row.text)).slice(-3);
  const outputSignature = JSON.stringify(output.map(row => [row.text, row.at, row.archived ? today.toDateString() : '']));
  const usage = d.system_usage || {};
  const sampledAt = (d.alive && usage.sampled_at) || 0;
  const stale = !!sampledAt && opts.now / 1000 - sampledAt > 130;
  // Advance the one-hour view on minute boundaries even without a new sample.
  const usageSignature = JSON.stringify([!!d.alive, !!d.serial, opts.language, opts.ambiguous, sampledAt && usage, stale,
    sampledAt && usage.trend?.length ? [Math.floor(opts.now / 60000), opts.lightTheme] : null]);
  if (before?.outputSignature === outputSignature && before.usageSignature === usageSignature) return before;
  return {
    outputSignature, usageSignature,
    activity:before?.outputSignature === outputSignature ? before.activity : recentOutput(output, today),
    usage:before?.usageSignature === usageSignature ? before.usage : usageSummary(d, usage, sampledAt, stale, opts),
  };
}

interface RowProps {row: DirectoryRow; selected: boolean; dragging: boolean}

function sameCard(a: DirectoryRow, b: DirectoryRow) {
  return a.id === b.id && a.deviceKey === b.deviceKey && a.title === b.title && a.reachable === b.reachable &&
    a.ambiguous === b.ambiguous && a.dragLabel === b.dragLabel && a.ref === b.ref &&
    a.content === b.content && a.telemetry === b.telemetry;
}

class DeviceRow extends window.preact.Component<RowProps> {
  shouldComponentUpdate(next: RowProps) {
    const {row, selected, dragging} = this.props;
    return selected !== next.selected || dragging !== next.dragging || !sameCard(row, next.row);
  }

  render({row, selected, dragging}: RowProps) {
    const {h} = window.preact;
    return h('div', {
      ref:row.ref, className:'dev' + (row.reachable ? '' : ' offline') + (selected ? ' sel' : '') + (dragging ? ' order-dragging' : ''),
      tabIndex:0, role:'button', title:row.title, 'aria-keyshortcuts':'Alt+ArrowUp Alt+ArrowDown',
      'aria-disabled':String(row.ambiguous), 'data-key':row.deviceKey, 'data-order-id':row.id, 'data-drag-label':row.dragLabel,
    }, h(DeviceCard, {...row.content, telemetry:row.telemetry}));
  }
}

/** An aliased physical port with no board, shown only in port order. */
export interface EmptyPortRow {
  id: string;
  port: string;
  alias: string;
  remove?: () => void;
}

function EmptyPort({row}: {row: EmptyPortRow}) {
  const {h} = window.preact;
  return h('div', {className:'dev offline empty-port', title:row.port, 'data-port':row.port},
    h('div', {className:'r1'},
      h('span', {className:'nm', 'data-i18n-ignore':''}, row.alias),
      h('span', {className:'pill dead'}, '空接口')),
    h('div', {className:'meta'}, h('code', {'data-i18n-ignore':''}, row.port)),
    row.remove ? h('button', {type:'button', className:'empty-port-remove', onClick:row.remove}, '移除别名') : null);
}

function renderDirectory(host: HTMLElement, rows: (DirectoryRow | EmptyPortRow)[], emptyText: string,
                         selected: string | null, dragging: string) {
  const {h, render} = window.preact;
  const focus = host.ownerDocument?.activeElement as HTMLElement | null;
  const selection = window.getSelection?.();
  const anchor = selection?.anchorNode;
  const end = selection?.focusNode;
  const anchorOffset = selection?.anchorOffset ?? 0;
  const endOffset = selection?.focusOffset ?? 0;
  const preserveSelection = selection && !selection.isCollapsed && anchor && end &&
    (host.contains(anchor) || host.contains(end));

  trendColor = undefined;
  render(rows.length ? rows.map(row => 'port' in row ? h(EmptyPort, {key:row.id, row}) : h(DeviceRow, {
    key:row.id, row, selected:row.deviceKey === selected, dragging:row.id === dragging,
  })) : h('p', {className:'empty'}, emptyText), host);

  // Reordering DOM nodes can move keyboard focus and collapse a selection.
  if (focus && focus !== host.ownerDocument.activeElement && host.contains(focus)) focus.focus({preventScroll:true});
  if (preserveSelection && anchor.isConnected && end.isConnected &&
      (anchor !== selection.anchorNode || anchorOffset !== selection.anchorOffset ||
       end !== selection.focusNode || endOffset !== selection.focusOffset)) {
    selection.setBaseAndExtent(anchor, anchorOffset, end, endOffset);
  }
}

export function mountDirectory(host: HTMLElement) {
  type Rows = (DirectoryRow | EmptyPortRow)[];
  let previous: {rows: Rows; selected: string | null; dragging: string} | undefined;
  return (rows: (DirectoryRow | EmptyPortRow)[], emptyText: string, selected: string | null, dragging: string) => {
    if (!previous) {
      // The static page shows its scan message until the first device reply.
      while (host.firstChild) host.removeChild(host.firstChild);
    } else if (rows.length && rows.length === previous.rows.length &&
        previous.selected === selected && previous.dragging === dragging) {
      // Polling still updates connection and action state. Reuse only the rendered cards.
      const prior = previous.rows;
      if (rows.every((row, index) => {
        const old = prior[index];
        return !('port' in row) && !('port' in old) && sameCard(row, old);
      })) return;
    }
    renderDirectory(host, rows, emptyText, selected, dragging);
    previous = {rows, selected, dragging};
  };
}
