const deckLabBoardLinks = (function () {
  'use strict';

  interface BoardLink {
    state: string;
    label?: string;
    capabilities?: string[];
    location?: string;
    routes?: Record<string, string[]>;
  }

  const legacyLabels: Record<string, string> = {serial: '串口', adb: 'ADB', fastboot: 'Fastboot', ssh: 'SSH', control: '板卡控制'};
  const states: Record<string, string> = {connected: '已连接', observed: '已探测', configured: '已配置',
    last_seen: '曾检测到', offline: '离线', ambiguous: '绑定冲突', unknown: '待检测'};
  const actions: Record<string, string> = {'hardware-reset': '复位', 'hardware-power-on': '上电', 'hardware-power-off': '断电', 'hardware-wake': '唤醒',
    'hardware-enter-download': '进入下载模式', flash: '刷写', adb: '终端', serial: '终端', ssh: '终端'};

  function lookup(table: Record<string, string>, key: string) {
    return Object.prototype.hasOwnProperty.call(table, key) ? table[key] : undefined;
  }

  function controlDetails(link: BoardLink) {
    const taskUi = (window as Window & {DeckLabTasks?: Pick<typeof import('./browser-modules/tasks').taskModule, 'configuredControlRoute'>}).DeckLabTasks;
    if (!link.routes || !taskUi?.configuredControlRoute) return [];
    const groups = new Map<string, string[]>();
    for (const capability of link.capabilities || []) {
      if (typeof capability !== 'string' || !capability.startsWith('hardware-')) continue;
      const route = taskUi.configuredControlRoute(link.routes[capability.slice('hardware-'.length)]);
      if (!route) continue;
      const label = lookup(actions, capability) || capability;
      const labels = groups.get(route) || [];
      labels.push(label);
      groups.set(route, labels);
    }
    return [...groups].map(([route, labels]) => window.preact.h('div', {key:route},
      labels.join(' / ') + ' · ' + route));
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
      rows.push(h(Fragment, {key:kind}, h('dt', {'data-i18n-ignore':name !== legacyLabel ? '' : undefined}, name),
        h('dd', {title:link.location}, routes.length ? [lookup(states, link.state) || states.unknown, routes]
          : [lookup(states, link.state) || states.unknown, ...details].join(' · '))));
    }
    return rows.length ? h('div', {key:'links'}, h('span', {className:'k'}, '设备链路'),
      h('dl', {className:'board-link-list'}, rows)) : null;
  }
  type Translate = (value: string) => string;
  type Child = import('preact').ComponentChildren;
  type WireKind = 'serial' | 'adb' | 'flash';
  interface Wire {
    state: string;
    path?: string;
    device?: string;
    attachment?: string;
    mode?: string;
    speed_mbps?: number;
  }
  interface Wiring {
    id: string;
    rows: Partial<Record<WireKind, Wire>>;
    expanded: boolean;
    setExpanded(open: boolean): void;
    check?: {pending?: boolean; error?: string};
    verify?: () => void;
    translate: Translate;
  }
  interface DeviceInfo {
    serial?: string;
    serial_source?: string;
    identity_status?: string;
    reported_serial?: string;
    hostname?: string;
    ips?: string[];
    sshd?: string;
    ts?: number;
    raw?: string;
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

  function WiringDetails({rows, expanded, setExpanded, check, verify, translate}: Wiring) {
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
          row.attachment ? h('code', null, row.attachment) : null)));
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

  function renderDeviceInfo(host: HTMLElement, info: DeviceInfo = {}, links?: Record<string, BoardLink>, wiring?: Wiring) {
    const {h, render} = window.preact;
    const linkDetails = boardLinks(links);
    const visible = !!(linkDetails || wiring || info.serial || info.hostname || info.ips?.length || info.raw);
    const identityConfirmed = info.identity_status === 'confirmed';
    const rows: Array<[string, string | undefined, boolean?]> = [
      [identityConfirmed ? '板卡序列号' : '候选身份编号', info.serial, true],
      ['身份来源', identitySources.get(info.serial_source || '')],
      ['身份状态', !info.serial ? '' : identityConfirmed ? '已确认' : '待确认（直接读取 EEPROM 或匹配厂商固件约定后自动确认）'],
      ['固件原始编号', info.reported_serial !== info.serial ? info.reported_serial : ''],
      ['主机名', info.hostname], ['IP', (info.ips || []).join('   ')], ['sshd', info.sshd],
      ['识别时间', info.ts ? new Date(info.ts * 1000).toLocaleString('zh-CN') : ''], ['最近探测输出', info.raw],
    ];
    render(visible ? [
      wiring ? h('div', {key:wiring.id, className:'device-info-wiring'}, h(WiringDetails, wiring)) : null,
      linkDetails,
      ...rows.filter(([,value]) => value).map(([label,value,high]) => h('div', {key:label}, h('span', {className:'k'}, label),
        h('span', {className:high ? 'v hi' : 'v', style:label === '最近探测输出' ? {whiteSpace:'pre-wrap'} : undefined,
          'data-i18n-ignore':['身份来源','身份状态','识别时间'].includes(label) ? undefined : ''}, value))),
    ] : null, host);
    return visible;
  }
  interface UsbBinding {
    kind: 'serial' | 'adb' | 'flash';
    key: string;
    label: string;
    state?: string;
    serial?: string;
    device?: string;
  }
  interface RecordedBinding extends UsbBinding {path: string}
  interface UsbNode {
    path: string;
    speed_mbps?: number | null;
    speed_label?: string;
    device_number?: number;
    instance?: string;
    connector?: string;
    usb_id?: string;
    product?: string;
    hub_ports?: number;
    adb_state?: string;
    billboard?: boolean;
    drivers?: string[];
    network?: string[];
    bindings: UsbBinding[];
    children: UsbNode[];
  }
  interface UsbBus {
    bus: number;
    driver?: string;
    speed_mbps?: number | null;
    hub_ports?: number;
    children: UsbNode[];
  }
  interface HubSlot {paths: string[]; device_path: string}
  interface UsbGroup {
    kind: 'dock' | 'hub' | 'direct_serial' | 'direct_usb' | 'typec';
    paths: string[];
    connector?: string;
    downstream_ports?: number;
    slots?: HubSlot[];
  }
  interface UsbSnapshot {
    available: true;
    platform?: 'linux' | 'windows';
    buses: UsbBus[];
    physical?: UsbGroup[];
    recorded?: RecordedBinding[];
    port_protocols?: Record<string, number>;
  }
  type UsbReply = UsbSnapshot | {available: false; platform?: 'linux' | 'windows'; reason?: string; error?: string};
  interface UsbRate {
    instance: string;
    supported?: boolean;
    tx_bytes_per_second: number;
    rx_bytes_per_second: number;
  }
  interface RateReply {available: boolean; pending?: boolean; dropped?: number; devices?: Record<string, UsbRate>; reason?: string}
  interface NodeOptions {detail?: boolean; port?: number; hidePath?: boolean; recordedPaths?: string[]}
  interface PhysicalLinks {cards: Child[]; unpaired: Child[]; revealUnpaired: boolean}
  interface TopologyLayout {session: number; physical?: PhysicalLinks; bus?: Child}
  interface TopologyControls {
    ready: boolean; reading: boolean; windows: boolean; showBus: boolean; managed: boolean; measuring: boolean;
    status: string; throughputStatus: string;
  }
  interface TopologyActions {
    showBus(value: boolean): void; filter(value: boolean): void;
    load(): void; measure(): void; close(): void;
  }

  function describeUsbPath(translate: Translate, path?: string, windows = false) {
    const parts = /^([1-9]\d*)-([1-9]\d*(?:\.[1-9]\d*)*)$/.exec(path || '');
    if (!parts) return '';
    const root = translate(windows ? 'USB 控制器' : 'USB 总线') + ' ' + parts[1];
    return [root, ...parts[2].split('.').map((port, depth) =>
      translate(depth ? '集线器端口' : '主机端口') + ' ' + port)].join(' › ');
  }

  function usbRate(translate: Translate, speed: number | null | undefined, title?: string, override?: string) {
    const value = speed ?? 0;
    const [tier, label] = value >= 1000 ? ['super', '超高速'] : value >= 480 ? ['high', '高速'] :
      value >= 12 ? ['full', '全速'] : value > 0 ? ['low', '低速'] : ['unknown', '速率未知'];
    const rate = override || (value >= 1000 ? value / 1000 + ' Gb/s' : value > 0 ? value + ' Mb/s' : '');
    return {tier, text:[translate(label), rate].filter(Boolean).join(' '), title:title ? translate(title) : undefined};
  }

  function bindUsbTopology(byId: (id: string) => HTMLElement, fetch: typeof window.fetch, openDevice: (key: string) => void) {
    const {h, render: mount, Fragment, Component, createContext} = window.preact;
    const translate = window.DeckLabI18n?.translate || ((value: string) => value);
    const dialog = byId('usb-topology-dialog') as HTMLDialogElement;
    // Older installed pages contain their original controls and tree hosts.
    dialog.textContent = '';
    let data: UsbReply | null = null;
    let topologyRequest: AbortController | null = null, sampleRequest: AbortController | null = null;
    let showBus = false, onlyManaged = false, session = 0, status = '', throughputStatus = '';
    let measuring = false, measurement = 0, timer: number | undefined;
    let layout: TopologyLayout = {session};
    let rates: Record<string, UsbRate> | null = null;
    let hoveredBoard = '', focusedBoard = '';
    const boardTones = new Map<string, number>(), groupTones = new Map<string, number>();
    const recordedByPath = new Map<string, RecordedBinding[]>(), pairedPortRates = new Map<string, number>();
    const activeHubCompanions = new Set<string>();
    const LiveRates = createContext<Readonly<Record<string, UsbRate>> | null | false>(false);
    const HighlightedBoard = createContext('');
    const raw = {'data-i18n-ignore':''};

    function TopologyShell({state, actions, layout}: {state: TopologyControls; actions: TopologyActions; layout: TopologyLayout}) {
      return h(Fragment, null,
        h('header', {class:'board-tests-head'},
          h('h2', {id:'usb-topology-title'}, 'USB 拓扑'),
          h('div', {class:'usb-topology-actions'},
            h('button', {id:'usb-throughput-toggle', type:'button', disabled:!state.ready,
              'aria-pressed':String(state.measuring), onClick:actions.measure}, '实时测速'),
            h('button', {id:'usb-topology-refresh', type:'button', disabled:state.reading, onClick:actions.load}, '刷新'),
            h('button', {id:'usb-topology-close', type:'button', onClick:actions.close}, '关闭'))),
        h('div', {class:'board-tests-body'},
          h('div', {class:'usb-topology-toolbar'}, h('div', {class:'is-tabs', role:'group', 'aria-label':'USB 拓扑视图'},
            h('button', {id:'usb-topology-physical-view', type:'button', 'aria-pressed':String(!state.showBus),
              'aria-controls':'usb-topology-physical', onClick:() => actions.showBus(false)}, '物理接线'),
            h('button', {id:'usb-topology-linux-view', type:'button', 'aria-pressed':String(state.showBus),
              'aria-controls':'usb-topology-tree', onClick:() => actions.showBus(true)},
            state.windows ? 'Windows USB 树' : 'Linux 总线（lsusb -t）')),
          h('label', {class:'usb-topology-filter'}, h('input', {id:'usb-topology-managed', type:'checkbox', checked:state.managed,
            onChange:(event) => actions.filter(event.currentTarget.checked)}), '只看 DeckLab 相关分支')),
          h('p', {id:'usb-topology-status', role:'status'}, state.status),
          h('p', {id:'usb-throughput-status', role:'status', hidden:!state.throughputStatus}, state.throughputStatus),
          h('details', {class:'usb-topology-path-help'},
            h('summary', null, '怎么看 USB 路径'),
            h('p', null, '例如 3-4.4.1 是从总线 3 的主机 4 号口出发，再走一级集线器的 4 号口和下一级集线器的 1 号口。'),
            h('p', null, '集线器也是 USB 设备。设备地址由主机临时分配，重新枚举时可能变化。')),
          h(TopologyPanels, {layout})));
    }

    class TopologyPanels extends Component<{layout: TopologyLayout}> {
      shouldComponentUpdate(next: {layout: TopologyLayout}) { return next.layout !== this.props.layout; }
      render({layout: {session, physical, bus}}: {layout: TopologyLayout}) {
        return h(Fragment, null,
          h('div', {id:'usb-topology-physical', hidden:!physical},
            h('ul', {id:'usb-topology-connections', class:'usb-topology-card-list'}, physical?.cards),
            h('details', {id:'usb-topology-other', key:session, hidden:!physical?.unpaired.length,
              ref:(details: HTMLDetailsElement | null) => { if (details && physical?.revealUnpaired) details.open = true; }},
            h('summary', null, '其他 USB 连接'), h('ul', {id:'usb-topology-other-devices'}, physical?.unpaired))),
          h('div', {id:'usb-topology-tree', hidden:!bus}, bus));
      }
    }

    function draw() {
      mount(h(LiveRates.Provider, {value:measuring ? rates : false},
        h(HighlightedBoard.Provider, {value:hoveredBoard || focusedBoard},
          h(TopologyShell, {state:{ready:!!data?.available, reading:!!topologyRequest, windows:data?.platform === 'windows',
            showBus, managed:onlyManaged, measuring, status, throughputStatus}, actions:controls, layout}))), dialog);
    }
    function bytesPerSecond(bytes: number) {
      const units = ['B/s', 'KB/s', 'MB/s', 'GB/s'];
      let value = bytes, index = 0;
      while (value >= 1000 && index < units.length - 1) { value /= 1000; index++; }
      return value.toLocaleString(undefined, {maximumFractionDigits:1}) + ' ' + units[index];
    }
    function Throughput({path, instance}: {path: string; instance: string}) {
      // Only these badges subscribe to samples. The keyed port tree keeps its focus and expanded rows.
      return h(LiveRates.Consumer, {children:samples => {
        const rate = samples ? samples[path] : undefined;
        const text = samples === false ? '' : samples === null ? '采样中…'
          : rate?.instance !== instance ? '连接已变化，请刷新拓扑'
          : rate.supported === false ? '实时速率不可用' : translate('发送') + ' ' + bytesPerSecond(rate.tx_bytes_per_second)
            + ' · ' + translate('接收') + ' ' + bytesPerSecond(rate.rx_bytes_per_second);
        return h('small', {class:'usb-topology-throughput', hidden:samples === false}, text);
      }});
    }
    function throughput(node: UsbNode) {
      return node.instance ? h(Throughput, {path:node.path, instance:node.instance}) : null;
    }
    function stopThroughput() {
      measuring = false;
      measurement++;
      window.clearTimeout(timer);
      timer = undefined;
      rates = null;
      sampleRequest?.abort();
      sampleRequest = null;
      throughputStatus = '';
    }
    async function sampleThroughput(current: number) {
      const reading = sampleRequest = new AbortController();
      try {
        const response = await fetch('/api/usb-throughput', {cache:'no-store', signal:reading.signal});
        const result: RateReply = await response.json();
        if (current !== measurement || !dialog.open) return;
        if (!response.ok || !result.available) throw new Error(result.reason || '当前控制机无法读取 USB 实时速率。');
        if (!result.pending) {
          rates = result.devices || {};
          throughputStatus = result.dropped ? '本轮有采样丢失，显示的速率可能偏低。' : '';
          draw();
        }
        timer = window.setTimeout(() => sampleThroughput(current), 350);
      } catch (error) {
        if (current !== measurement || !dialog.open) return;
        stopThroughput();
        throughputStatus = error instanceof Error && error.message || '当前控制机无法读取 USB 实时速率。';
        draw();
      } finally {
        if (sampleRequest === reading) sampleRequest = null;
      }
    }
    function BoardBinding({row, history}: {row: UsbBinding; history: boolean}) {
      const serial = row.serial || '';
      const kind = row.state === 'unidentified' ? '串口待识别'
        : {serial:'串口', adb:history ? 'ADB' : 'ADB / 刷机口', flash:'刷机口'}[row.kind];
      const label = [row.label, translate(kind), row.device].filter(Boolean).join(' · ');
      const boardEvents = serial ? {
        'data-board-tone':boardTones.get(serial),
        onMouseEnter() { hoveredBoard = serial; draw(); },
        onMouseLeave() { if (hoveredBoard === serial) { hoveredBoard = ''; draw(); } },
        onFocus() { focusedBoard = serial; draw(); },
        onBlur() { if (focusedBoard === serial) { focusedBoard = ''; draw(); } },
      } : {};
      return h(Fragment, null,
        h(HighlightedBoard.Consumer, {children:highlighted => h('button', {...raw, ...boardEvents, type:'button',
          class:['usb-topology-binding', history && 'usb-topology-history', serial && serial === highlighted && 'same-board']
            .filter(Boolean).join(' '),
          onClick:() => { closeDialog(); openDevice(row.key); }}, label)}),
        serial ? h('small', {...raw, class:'usb-topology-board-id'},
          [row.key !== row.label ? 'ID ' + row.key : '', 'SN ' + serial].filter(Boolean).join(' · ')) : null);
    }
    function binding(row: UsbBinding, history = false) {
      return h(BoardBinding, {key:[row.kind, row.key, history, row.device].join('/'), row, history});
    }
    function historyAt(paths: string[]) {
      return paths.flatMap(path => (recordedByPath.get(path) || []).map(row =>
        h(Fragment, {key:path + '/' + row.kind + '/' + row.key}, binding(row, true))));
    }
    function hasRecordedPort(prefix: string, count = 0) {
      for (let port = 1; port <= count; port++) {
        if (recordedByPath.has(prefix + port)) return true;
      }
      return false;
    }
    function managed(node: UsbNode): boolean {
      return !!node.bindings.length || recordedByPath.has(node.path) ||
        hasRecordedPort(node.path + '.', node.hub_ports) || node.children.some(managed);
    }
    function adbStatus(node: UsbNode) {
      const states: Record<string, string> = {offline:'ADB 离线', unauthorized:'ADB 未授权', unavailable:'ADB 会话不可用'};
      const state = node.adb_state;
      if (!state) return null;
      const label = states[state] || (node.bindings.some(row => row.kind === 'adb') ? '' : 'ADB 板号待核实');
      return label ? h('small', null, label) : null;
    }
    function linkRate(speed?: number | null, title?: string, override?: string) {
      const rate = usbRate(translate, speed, title, override);
      return h('small', {...raw, class:'usb-topology-link-speed', 'data-speed-tier':rate.tier, title:rate.title}, rate.text);
    }
    function portRate(paths: string[]) {
      const protocols = data?.available ? data.port_protocols : undefined;
      return Math.max(0, ...paths.map(path => pairedPortRates.get(path) || protocols?.[path] || 0));
    }
    function portProtocol(rate: number) {
      const labels: Record<number, string> = {12:'USB 1.1 · 12 Mb/s', 480:'USB 2.0 · 480 Mb/s', 5000:'USB 3.x · ≥5 Gb/s'};
      const label = labels[rate];
      return label ? h('small', {...raw, class:'usb-topology-port-protocol',
        title:translate('系统识别的端口协议能力')}, translate('端口能力') + ' ' + label) : null;
    }
    function speedHint(node: UsbNode, rate: number) {
      if (node.speed_mbps !== 480 || node.billboard ||
          (node.hub_ports && (node.path.includes('.') || activeHubCompanions.has(node.path)))) return null;
      const hints: Record<number, [string, string]> = {
        480:['端口识别为 USB 2.0', '这个口识别到的档位为 480 Mb/s。要使用 USB 3.x，先换一个支持 USB 3.x 的口。'],
        5000:['USB 3.x 口当前走 USB 2.0', '若设备支持 USB 3.x，请在同一个口换一根已知支持 USB 3.x 的线复测，并检查转接头和接触。'],
      };
      const hint = hints[rate];
      return hint ? h('details', {class:'usb-topology-speed-hint'},
        h('summary', null, hint[0]), h('p', null, hint[1])) : null;
    }
    function emptyPort(port: number, path: string, recordedPaths = [path]) {
      return h('li', {key:recordedPaths[0], class:'usb-topology-node usb-topology-vacant'},
        h('code', raw, path || translate('端口 ') + port), h('small', null, '空闲'),
        portProtocol(portRate(recordedPaths)), historyAt(recordedPaths));
    }
    function emptyPorts(children: UsbNode[], prefix: string, count = 0) {
      const used = new Set(children.map(child => child.path));
      const vacant = [];
      for (let port = 1; port <= count; port++) {
        const path = prefix + port;
        if (!used.has(path) && (!onlyManaged || recordedByPath.has(path))) vacant.push(emptyPort(port, path));
      }
      return vacant;
    }
    function cardHeading(location: string, title?: string, ...details: Child[]) {
      return h('div', {class:'usb-topology-card-head'}, h('code', raw, location),
        title && h('strong', null, title), details);
    }
    function connectorName(connector: string) {
      return data?.platform === 'windows' ? translate('主机端口') + ' ' + connector : 'USB-C ' + connector;
    }
    function nodePath(path: string) {
      return h('code', {...raw, title:describeUsbPath(translate, path, data?.platform === 'windows')}, path);
    }
    function nodeDetails(node: UsbNode) {
      const driverNames: Record<string, string> = {btusb:'蓝牙驱动', uas:'USB 存储驱动'};
      return h(Fragment, null,
        node.hub_ports ? h('small', raw, translate('集线器') + ' · ' + node.hub_ports + ' ' + translate('个下游端口')) : null,
        Number.isInteger(node.device_number) ? h('small', {...raw,
          title:translate('由主机为本次连接分配，重新枚举时可能变化。')}, translate('设备地址') + ' ' + node.device_number) : null,
        (node.drivers || []).map(driver => h('small', {...raw, key:driver, title:driver === 'uas' ? 'USB Attached SCSI' : undefined},
          driverNames[driver] ? translate(driverNames[driver]) + ' (' + driver + ')' : driver)));
    }
    function nodeLine(tag: 'div' | 'li', node: UsbNode,
        {detail = false, port, hidePath = false, recordedPaths = [node.path]}: NodeOptions = {}) {
      const rate = portRate(recordedPaths);
      return h(tag, {key:node.path, class:'usb-topology-node'},
        port ? h('code', raw, translate('端口 ') + port) : null,
        hidePath ? null : nodePath(node.path),
        linkRate(node.speed_mbps, '当前协商速率', node.speed_label), portProtocol(rate), speedHint(node, rate),
        detail && node.connector ? h('small', raw, connectorName(node.connector)) : null,
        detail || !node.bindings.length ? h('strong', {...(node.billboard ? {} : raw),
          title:node.billboard ? translate('扩展坞报告的备用模式信息，例如 DisplayPort。') : undefined},
          node.billboard ? 'USB-C 模式提示' : node.product || node.usb_id) : null,
        detail ? nodeDetails(node) : null,
        (node.network || []).map(name => h('code', {...raw, key:name}, name)),
        node.bindings.map(row => binding(row)), historyAt(recordedPaths), adbStatus(node), throughput(node));
    }
    function branch(node: UsbNode, root = false): Child {
      const children = onlyManaged ? node.children.filter(managed) : node.children;
      const ports = emptyPorts(node.children, node.path + '.', node.hub_ports);
      return h('li', {key:node.path, class:'usb-topology-branch', 'data-tone':root ? groupTones.get(node.path) : undefined},
        nodeLine('div', node, {detail:true}),
        children.length || ports.length ? h('ul', {class:'usb-topology-children'}, children.map(child => branch(child)), ports) : null);
    }
    function physicalPorts(branches: UsbNode[], slots: Map<string, HubSlot>, nodes: Map<string, UsbNode>): Child[] {
      const ports: Child[] = [];
      for (let port = 1; port <= (branches[0]?.hub_ports ?? 0); port++) {
        const paths = branches.map(item => item.path + '.' + port);
        const slot = slots.get(paths[0]);
        if (slot) {
          const node = nodes.get(slot.device_path);
          const hasRecord = paths.some(path => recordedByPath.has(path));
          if (node && (!onlyManaged || hasRecord || managed(node))) {
            ports.push(nodeLine('li', node, {port, recordedPaths:paths}));
          } else if (!slot.device_path && (!onlyManaged || hasRecord)) {
            ports.push(emptyPort(port, '', paths));
          }
          continue;
        }
        // The collector only merges port layouts that match across companion hubs.
        const hubs = paths.map(path => nodes.get(path)).filter((node): node is UsbNode => Boolean(node));
        if (!hubs.length || onlyManaged && !hubs.some(managed)) continue;
        ports.push(h('li', {key:paths[0], class:'usb-topology-branch'},
          h('div', {class:'usb-topology-node'}, h('code', raw, translate('端口 ') + port),
            h('strong', null, '内置集线器'),
            h('small', raw, hubs[0].hub_ports + ' ' + translate('个下游端口')),
            hubs.map(hub => h(Fragment, {key:hub.path}, nodePath(hub.path),
              linkRate(hub.speed_mbps, '当前协商速率', hub.speed_label), throughput(hub))),
            portProtocol(portRate(paths)), historyAt(paths)),
          h('ul', {class:'usb-topology-children'}, physicalPorts(hubs, slots, nodes))));
      }
      return ports;
    }
    function physicalGroups(snapshot: UsbSnapshot): UsbGroup[] {
      const groups = snapshot.physical || [];
      const placed = new Set(groups.flatMap(group => group.paths));
      const recordedPaths = new Set(snapshot.recorded?.map(row => row.path) || []);
      // Older collectors could omit standalone hubs and direct board connections.
      const independent = snapshot.buses.flatMap(bus => bus.children.flatMap((node): UsbGroup[] => {
        if (placed.has(node.path)) return [];
        if (node.hub_ports) return [{kind:'hub', paths:[node.path]}];
        if (node.bindings.some(row => row.kind === 'serial')) return [{kind:'direct_serial', paths:[node.path]}];
        return node.bindings.length || recordedPaths.has(node.path) ? [{kind:'direct_usb', paths:[node.path]}] : [];
      }));
      return groups.concat(independent);
    }
    function physicalLinks(snapshot: UsbSnapshot, groups: UsbGroup[]): PhysicalLinks {
      const roots = snapshot.buses.flatMap(bus => bus.children);
      const byPath = new Map<string, UsbNode>();
      function indexNode(node: UsbNode) {
        byPath.set(node.path, node);
        node.children.forEach(indexNode);
      }
      roots.forEach(indexNode);
      const placed = new Set<string>();
      const titles: Record<UsbGroup['kind'], string> = {dock:'带网口的 USB 扩展坞', hub:'USB 集线器',
        direct_serial:'直连串口', direct_usb:'USB 设备',
        typec:snapshot.platform === 'windows' ? 'USB 设备' : 'USB-C 设备'};
      const cards: Child[] = groups.flatMap(group => {
        const branches = group.paths.map(path => byPath.get(path)).filter((node): node is UsbNode => Boolean(node));
        if (!branches.length) return [];
        branches.forEach(node => placed.add(node.path));
        const visibleBranches = onlyManaged ? branches.filter(managed) : branches;
        if (!visibleBranches.length) return [];
        const meta = [];
        if (group.downstream_ports) meta.push(group.downstream_ports + ' ' + translate('个下游端口'));
        if (group.slots && !onlyManaged) {
          meta.push(group.slots.filter(slot => !slot.device_path).length + ' ' + translate('个空闲端口'));
        }
        const uplinks = new Map<string | number, UsbNode>();
        for (const node of branches) {
          if (node.speed_mbps) uplinks.set(node.speed_label || node.speed_mbps, node);
        }
        const speeds = [...uplinks.values()].sort((a, b) => (b.speed_mbps ?? 0) - (a.speed_mbps ?? 0));
        const paths = branches.map(node => node.path).join(' / ');
        const direct = group.kind === 'direct_serial' || group.kind === 'direct_usb';
        const head = cardHeading(group.connector ? connectorName(group.connector) : paths, titles[group.kind],
          meta.length ? h('small', raw, meta.join(' · ')) : null,
          !direct && speeds.length ? h(Fragment, null, h('small', null, '上联速率'),
            speeds.map(node => h(Fragment, {key:node.path}, linkRate(node.speed_mbps, '上联速率', node.speed_label)))) : null,
          group.slots && group.connector ? h('code', raw, paths) : null);
        const body = group.slots ? physicalPorts(branches, new Map(group.slots.map(slot => [slot.paths[0], slot])), byPath)
          : direct ? nodeLine('li', branches[0], {hidePath:true}) : visibleBranches.map(node => branch(node));
        return [h('li', {key:branches[0].path, class:'usb-topology-card', 'data-tone':groupTones.get(branches[0].path)},
          head, h('ul', {class:'usb-topology-card-body'}, body))];
      });
      const unpaired = roots.filter(node => !placed.has(node.path) && (!onlyManaged || managed(node)));
      if (!cards.length && !unpaired.length) {
        cards.push(h('li', {key:'empty'}, onlyManaged ? '暂无已标记的 USB 分支。' : '暂无已连接的 USB 设备。'));
      }
      return {cards, unpaired:unpaired.map(node => branch(node)), revealUnpaired:!cards.length && !!unpaired.length};
    }
    function busTree(snapshot: UsbSnapshot) {
      const buses = onlyManaged ? snapshot.buses.filter(bus =>
        bus.children.some(managed) || hasRecordedPort(bus.bus + '-', bus.hub_ports)) : snapshot.buses;
      if (!buses.length) {
        return h('p', null, onlyManaged ? '暂无已标记的 USB 分支。' : '未发现 USB 总线。');
      }
      return h('ul', {class:'usb-topology-card-list'}, buses.map(bus => {
        const label = translate(snapshot.platform === 'windows' ? 'USB 控制器' : 'USB 总线') + ' ' + bus.bus;
        const children = onlyManaged ? bus.children.filter(managed) : bus.children;
        const ports = emptyPorts(bus.children, bus.bus + '-', bus.hub_ports);
        return h('li', {key:bus.bus, class:'usb-topology-card'},
          cardHeading(label, undefined, bus.driver ? h('small', raw, bus.driver) : null,
            bus.speed_mbps ? linkRate(bus.speed_mbps) : null),
          children.length || ports.length ? h('ul', {class:'usb-topology-card-body'},
            children.map(node => branch(node, true)), ports) : null);
      }));
    }
    function indexBindings(snapshot: UsbSnapshot, physical: UsbGroup[]) {
      const roots = new Map(snapshot.buses.flatMap(bus => bus.children.map(node => [node.path, node] as const)));
      for (const [index, group] of physical.entries()) {
        group.paths.forEach(path => groupTones.set(path, index % 4));
        if (group.paths.some(path => {
          const root = roots.get(path);
          return root?.hub_ports && (root.speed_mbps ?? 0) >= 5000;
        })) group.paths.forEach(path => activeHubCompanions.add(path));
        for (const slot of group.slots || []) {
          const rate = portRate(slot.paths);
          if (rate > 0) slot.paths.forEach(path => pairedPortRates.set(path, rate));
        }
      }
      const serials = new Set<string>(), liveAdb = new Set<string>();
      function collect(node: UsbNode) {
        for (const row of node.bindings) {
          if (row.serial) serials.add(row.serial);
          if (row.kind === 'adb') liveAdb.add(row.serial || row.key);
        }
        node.children.forEach(collect);
      }
      for (const bus of snapshot.buses) bus.children.forEach(collect);
      for (const row of snapshot.recorded || []) {
        if (row.kind === 'flash' && liveAdb.has(row.serial || row.key)) continue;
        if (row.serial) serials.add(row.serial);
        const rows = recordedByPath.get(row.path);
        if (rows) rows.push(row);
        else recordedByPath.set(row.path, [row]);
      }
      [...serials].sort().forEach((serial, index) => boardTones.set(serial, index % 6));
    }
    function paint() {
      boardTones.clear();
      groupTones.clear();
      recordedByPath.clear();
      pairedPortRates.clear();
      activeHubCompanions.clear();
      hoveredBoard = focusedBoard = '';
      layout = {session};
      if (data?.available) {
        const physical = physicalGroups(data);
        indexBindings(data, physical);
        if (showBus) layout.bus = busTree(data);
        else layout.physical = physicalLinks(data, physical);
      }
      draw();
    }
    async function load() {
      if (!dialog.open || topologyRequest) return;
      const reading = topologyRequest = new AbortController();
      status = '正在读取控制机 USB 拓扑…';
      draw();
      try {
        const response = await fetch('/api/usb-topology', {cache:'no-store', signal:reading.signal});
        const result: UsbReply = await response.json();
        if (reading.signal.aborted || !dialog.open) return;
        if (!response.ok) throw new Error(('error' in result && result.error) || '读取 USB 拓扑失败。');
        data = result;
        status = result.available ? '' : result.reason || '';
        if (!result.available) stopThroughput();
        paint();
      } catch (error) {
        if (reading.signal.aborted || !dialog.open) return;
        status = error instanceof Error && error.message || '读取 USB 拓扑失败。';
        stopThroughput();
        data = null;
        paint();
      } finally {
        if (topologyRequest === reading) { topologyRequest = null; draw(); }
      }
    }
    function resetRequests() {
      if (!topologyRequest && !measuring && !throughputStatus) return;
      topologyRequest?.abort();
      topologyRequest = null;
      stopThroughput();
      draw();
    }
    function closeDialog() {
      resetRequests();
      dialog.close();
    }
    function measure() {
      if (measuring) { stopThroughput(); draw(); return; }
      if (!data?.available || !dialog.open) return;
      measuring = true;
      throughputStatus = '';
      draw();
      void sampleThroughput(++measurement);
    }
    const controls: TopologyActions = {
      showBus(value) { if (showBus !== value) { showBus = value; paint(); } },
      filter(value) { onlyManaged = value; paint(); },
      close:closeDialog, load, measure,
    };
    byId('b-usb-topology').addEventListener('click', () => {
      if (dialog.open) return;
      resetRequests();
      data = null;
      showBus = false;
      session++;
      paint();
      dialog.showModal();
      void load();
    });
    dialog.addEventListener('close', () => { if (!dialog.open) resetRequests(); });
  }

  const registered = {renderDeviceInfo, describeUsbPath, usbRate, bindUsbTopology};
  Object.assign(window, {DeckLabBoardLinks:registered});
  return registered;
}());
