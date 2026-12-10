import type {ComponentChildren as Child} from 'preact';
import type {BoardLink, DeviceInfo, UsbWiring, Wire, WireKind} from './model';
import {describeUsbPath, usbRate, type Translate} from './usb-labels';
import {configuredControlRoute} from '../tasks/presentation';

const legacyLabels: Record<string, string> = {serial: '串口', adb: 'ADB', fastboot: 'Fastboot', ssh: 'SSH', control: '板卡控制'};
const states: Record<string, string> = {connected: '已连接', observed: '已探测', configured: '已配置',
  last_seen: '曾检测到', offline: '离线', ambiguous: '绑定冲突', unknown: '待检测'};
const actions: Record<string, string> = {'hardware-reset': '复位', 'hardware-power-on': '上电', 'hardware-power-off': '断电', 'hardware-wake': '唤醒',
  'hardware-enter-download': '进入下载模式', flash: '刷写', adb: '终端', serial: '终端', ssh: '终端'};

function lookup(table: Record<string, string>, key: string) {
  return Object.prototype.hasOwnProperty.call(table, key) ? table[key] : undefined;
}

function controlDetails(link: BoardLink) {
  if (!link.routes) return [];
  const groups = new Map<string, string[]>();
  for (const capability of link.capabilities || []) {
    if (typeof capability !== 'string' || !capability.startsWith('hardware-')) continue;
    const route = configuredControlRoute(link.routes[capability.slice('hardware-'.length)]);
    if (!route) continue;
    const label = lookup(actions, capability) || capability;
    const labels = groups.get(route) || [];
    labels.push(label);
    groups.set(route, labels);
  }
  return [...groups].map(([route, labels]) => window.preact.h('div', {key:route, className:'board-link-route'},
    labels.join(' / ') + ' · ' + route));
}

function infoGroup(title: string, rows: Child[], className: string) {
  const {h} = window.preact;
  return rows.length ? h('section', {key:title, className:'device-info-group'}, h('h3', null, title),
    h('dl', {className}, rows)) : null;
}

function boardLinks(links: Record<string, BoardLink> | undefined) {
  if (!links) return null;
  const {h, Fragment} = window.preact;
  const rows = [];
  for (const [kind, link] of Object.entries(links)) {
    if (!link || typeof link.state !== 'string' || link.state === 'unknown') continue;
    const label = typeof link.label === 'string' ? link.label.trim() : '';
    const legacyLabel = lookup(legacyLabels, kind);
    const name = label || legacyLabel || kind;
    const details = Array.isArray(link.capabilities)
      ? link.capabilities.filter(value => typeof value === 'string').map(value => lookup(actions, value) || value)
      : [];
    const routes = kind === 'control' ? controlDetails(link) : [];
    const state = lookup(states, link.state) || states.unknown;
    const status = h('span', {className:'board-link-state', 'data-state':link.state}, state);
    rows.push(h(Fragment, {key:kind}, h('dt', {'data-i18n-ignore':name !== legacyLabel ? '' : undefined}, name),
      h('dd', {title:link.location}, status, routes.length ? routes
        : details.length ? h('span', {className:'board-link-capabilities'}, details.join(' · ')) : null)));
  }
  return infoGroup('设备链路', rows, 'board-link-list');
}
interface Wiring {
  id: string;
  rows: UsbWiring;
  expanded: boolean;
  setExpanded(open: boolean): void;
  check?: {pending?: boolean; error?: string};
  verify?: () => void;
  translate: Translate;
  portAlias?: PortAliasProps;
}

interface PortAliasProps {
  port: string;
  value: string;
  save(alias: string): Promise<void>;
}

interface PortAliasState {draft: string; pending: boolean; error: string}

/** Names the physical port that the serial cable uses; the device list can sort by it. */
class PortAliasEditor extends window.preact.Component<PortAliasProps, PortAliasState> {
  state = {draft: this.props.value, pending: false, error: ''};

  componentDidUpdate(previous: PortAliasProps) {
    if (previous.value !== this.props.value && !this.state.pending) this.setState({draft: this.props.value, error: ''});
  }

  submit = (event: Event) => {
    event.preventDefault();
    if (this.state.pending) return;
    this.setState({pending: true, error: ''});
    this.props.save(this.state.draft.trim()).then(() => this.setState({pending: false}),
      (error: unknown) => this.setState({pending: false, error: error instanceof Error ? error.message : String(error)}));
  };

  render({value}: PortAliasProps, {draft, pending, error}: PortAliasState) {
    const {h} = window.preact;
    return h('form', {className:'dev-port-alias', onSubmit:this.submit},
      h('label', null, '接口别名', h('input', {value:draft, maxLength:32, placeholder:'如 A3', disabled:pending,
        onInput:(event: Event) => this.setState({draft:(event.currentTarget as HTMLInputElement).value})})),
      h('button', {type:'submit', disabled:pending || draft.trim() === value}, pending ? '正在保存…' : '保存'),
      error ? h('span', {role:'status'}, error) : null);
  }
}

const wiringNames = {serial:'串口', adb:'ADB', flash:'刷机口'} as const;
const wiringStates = new Map([['identified','串口已识别'], ['unidentified','串口待识别'], ['verified','已核实'],
  ['registered','仅登记'], ['last_verified','上次核实'], ['unverified','待核实'], ['ambiguous','检测到多个刷机口']]);
const identitySources = new Map([
  ['eeprom-onie','板载 EEPROM（ONIE TLV 0x23）'], ['uboot-injected','板载 EEPROM（U-Boot 注入）'],
  ['usb-link','USB 刷机线配对（编号由 USB 读取）'], ['soc-sysfs','SoC / eFuse（内核只读接口）'],
  ['device-tree','开发板固件'], ['boot-marker','/boot 软件标记（随系统文件保留）'],
  ['verified-correction','管理员核实并更正'], ['verified-manual','管理员核实'],
]);

function knownWiringPath(row?: Wire) {
  return !!row?.path && ['identified','verified','last_verified'].includes(row.state);
}

function WiringDetails({rows, expanded, setExpanded, check, verify, translate, portAlias}: Wiring) {
  const {h, Fragment} = window.preact;
  const {adb, flash} = rows;
  const useAdbDataPort = !!(adb?.state === 'verified' && adb.path && !['verified','ambiguous'].includes(flash?.state || ''));
  const kinds = (Object.keys(wiringNames) as WireKind[]).filter(kind => rows[kind] && !(useAdbDataPort && kind === 'flash'));
  const shared = useAdbDataPort || (knownWiringPath(adb) && knownWiringPath(flash) && adb?.path === flash?.path);
  const tags: Child[] = [], content: Child[] = [];
  for (const kind of kinds) {
    const row = rows[kind];
    if (!row) continue;
    const name = wiringNames[kind], state = wiringStates.get(row.state) || '待核实';
    const current = row.state === 'identified' || row.state === 'verified';
    if (!(shared && kind === 'flash')) {
      const known = knownWiringPath(row), location = row.path || row.device;
      const text = [shared && kind === 'adb' ? 'ADB / 刷机口' : name, location,
        known || current && location ? '' : row.state === 'unverified' ? '未记录位置' : state].filter(Boolean).join(' · ');
      tags.push(h('span', {key:kind, className:'dev-wiring-tag' + (known ? ' verified' : ''), title:text}, text));
    }
    const status = row.state === 'last_verified'
      ? kind === 'adb' ? '已记录位置 · 当前 ADB 未核实' : '已记录位置 · 当前下载模式未核实' : state;
    const path = describeUsbPath(translate, row.path);
    const rate = path && (row.speed_mbps ?? 0) > 0 ? usbRate(translate, row.speed_mbps, '当前协商速率') : null;
    content.push(h(Fragment, {key:kind}, h('dt', null, useAdbDataPort && kind === 'adb' ? 'ADB / 刷机口' : name),
      h('dd', null, h('strong', null, [status, row.device, current && row.mode && row.mode !== 'unknown' && row.mode].filter(Boolean).join(' · ')),
        path ? h('span', {className:'dev-wiring-path'}, path) : current ? h('span', null, '上位机 USB 位置不可用') : null,
        rate ? h('small', {className:'usb-topology-link-speed', 'data-speed-tier':rate.tier, 'data-i18n-ignore':'', title:rate.title}, rate.text) : null,
        row.attachment ? h('code', null, row.attachment) : null,
        kind === 'serial' && portAlias ? h(PortAliasEditor, {key:portAlias.port, ...portAlias}) : null)));
  }
  return h('details', {className:'dev-wiring', open:expanded},
    h('summary', {onClick:(event: MouseEvent) => {
      const details = (event.currentTarget as HTMLElement).parentElement as HTMLDetailsElement;
      setExpanded(!details.open);
    }}, h('span', {className:'dev-wiring-title'}, 'USB 接线'), tags),
    h('dl', null, content),
    !useAdbDataPort && flash?.state === 'unverified' ? h('p', null, '进入下载模式后，在刷机工作区检测并核实刷机口。') : null,
    verify ? h('div', {className:'dev-wiring-actions'},
      h('button', {type:'button', disabled:!!check?.pending, onClick:verify}, check?.pending ? '正在核实 ADB…' : '核实 ADB')) : null,
    check?.error ? h('p', {role:'status'}, check.error) : null);
}

export function renderDeviceInfo(host: HTMLElement, info: DeviceInfo = {}, links?: Record<string, BoardLink>,
                                 wiring?: Wiring) {
  const {h, render, Fragment} = window.preact;
  function field(label: string, value: Child, options: {mono?: boolean; highlight?: boolean} = {}) {
    return value ? h(Fragment, {key:label}, h('dt', null, label), h('dd', {
      className:options.mono ? 'device-info-mono' + (options.highlight ? ' device-info-key-value' : '') : undefined,
      'data-i18n-ignore':options.mono ? '' : undefined,
    }, value)) : null;
  }
  const identityConfirmed = info.identity_status === 'confirmed';
  const identity = infoGroup('板卡身份', [
    field(identityConfirmed ? '板卡序列号' : '候选身份编号', info.serial, {mono:true, highlight:true}),
    field('身份状态', info.serial && (identityConfirmed ? '已确认' : '待确认（直接读取 EEPROM 或匹配厂商固件约定后自动确认）')),
    field('身份来源', identitySources.get(info.serial_source || '')),
    field('固件原始编号', info.reported_serial !== info.serial ? info.reported_serial : '', {mono:true}),
    field('识别时间', info.ts ? new Date(info.ts * 1000).toLocaleString() : '', {mono:true}),
  ].filter(Boolean), 'device-info-fields');
  const network = infoGroup('网络与登录', [
    field('主机名', info.hostname, {mono:true}),
    field('IP', info.ips?.length ? h('ul', {className:'device-info-addresses'},
      info.ips.map(address => h('li', {key:address}, address))) : null, {mono:true}),
    field('SSH 服务', info.sshd, {mono:true}),
  ].filter(Boolean), 'device-info-fields');
  const linkDetails = boardLinks(links);
  const summary = linkDetails || identity || network;
  render([
    wiring ? h('div', {key:wiring.id, className:'device-info-wiring'}, h(WiringDetails, wiring)) : null,
    summary ? h('div', {key:'summary', className:'device-info-summary'}, linkDetails, identity, network) : null,
    info.raw ? h('details', {key:'probe', className:'device-info-probe'}, h('summary', null, '最近探测输出'),
      h('pre', {'data-i18n-ignore':''}, info.raw)) : null,
  ], host);
  return !!(summary || wiring || info.raw);
}
