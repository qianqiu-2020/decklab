import type {ComponentChildren as Child} from 'preact';
import {describeUsbPath, usbRate, type Translate} from './usb-labels';

interface UsbBinding {
  kind: 'serial' | 'adb' | 'flash' | 'channel';
  channel?: string;
  protocol?: string;
  management_mode?: 'port' | 'board';
  connection_id?: string;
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
  hub?: boolean;
  serial_state?: 'no_callout' | 'unbound' | 'connected';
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
type UsbPlatform = 'linux' | 'windows' | 'darwin';
interface UsbSnapshot {
  available: true;
  platform?: UsbPlatform;
  throughput_scope?: 'payload';
  buses: UsbBus[];
  physical?: UsbGroup[];
  recorded?: RecordedBinding[];
  port_protocols?: Record<string, number>;
}
type UsbReply = UsbSnapshot | {available: false; platform?: UsbPlatform; reason?: string; error?: string};
interface UsbRate {
  instance: string;
  supported?: boolean;
  sources?: string[];
  tx_bytes_per_second?: number;
  rx_bytes_per_second?: number;
}
interface RateReply {available: boolean; throughput_scope?: 'payload'; pending?: boolean; dropped?: number; devices?: Record<string, UsbRate>; reason?: string}
interface NodeOptions {detail?: boolean; port?: number; hidePath?: boolean; recordedPaths?: string[]}
interface PhysicalLinks {cards: Child[]; unpaired: Child[]; revealUnpaired: boolean}
type TopologyView = 'physical' | 'devices' | 'bus';
interface TopologyLayout {session: number; physical?: PhysicalLinks; bus?: Child; devices?: Child}
interface TopologyControls {
  ready: boolean; reading: boolean; platform?: UsbPlatform; view: TopologyView; managed: boolean; measuring: boolean;
  status: string; throughputStatus: string; payloadOnly: boolean;
}
interface TopologyActions {
  switchView(value: TopologyView): void; filter(value: boolean): void;
  load(): void; measure(): void; close(): void;
}

export function bindUsbTopology(byId: (id: string) => HTMLElement, fetch: typeof window.fetch, openDevice: (key: string) => void) {
  const {h, render: mount, Fragment, Component, createContext} = window.preact;
  const translate = window.DeckLabI18n?.translate || ((value: string) => value);
  const dialog = byId('usb-topology-dialog') as HTMLDialogElement;
  let data: UsbReply | null = null;
  let topologyRequest: AbortController | null = null, sampleRequest: AbortController | null = null;
  let view: TopologyView = 'physical', onlyManaged = false, session = 0, status = '', throughputStatus = '';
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
          h('button', {id:'usb-throughput-toggle', type:'button', hidden:!state.platform || state.platform === 'darwin' && !state.payloadOnly,
            disabled:!state.ready || state.platform === 'darwin' && !state.payloadOnly,
            'aria-pressed':String(state.measuring), onClick:actions.measure}, '实时测速'),
          h('button', {id:'usb-topology-refresh', type:'button', disabled:state.reading, onClick:actions.load}, '刷新'),
          h('button', {id:'usb-topology-close', type:'button', onClick:actions.close}, '关闭'))),
      h('div', {class:'board-tests-body'},
        h('div', {class:'usb-topology-toolbar'}, h('div', {class:'is-tabs', role:'group', 'aria-label':'USB 拓扑视图'},
          h('button', {id:'usb-topology-physical-view', type:'button', 'aria-pressed':String(state.view === 'physical'),
            'aria-controls':'usb-topology-physical', onClick:() => actions.switchView('physical')}, '物理接线'),
          h('button', {id:'usb-topology-devices-view', type:'button', 'aria-pressed':String(state.view === 'devices'),
            'aria-controls':'usb-topology-devices', onClick:() => actions.switchView('devices')}, '按设备'),
          h('button', {id:'usb-topology-linux-view', type:'button', 'aria-pressed':String(state.view === 'bus'),
            'aria-controls':'usb-topology-tree', onClick:() => actions.switchView('bus')},
          state.platform === 'darwin' ? 'macOS USB 树' : state.platform === 'windows' ? 'Windows USB 树'
            : state.platform === 'linux' ? 'Linux 总线（lsusb -t）' : 'USB 树')),
        h('label', {class:'usb-topology-filter', hidden:state.view === 'devices'}, h('input', {id:'usb-topology-managed', type:'checkbox', checked:state.managed,
          onChange:(event) => actions.filter(event.currentTarget.checked)}), '只看 DeckLab 相关分支')),
        h('p', {id:'usb-topology-status', role:'status'}, state.status,
          state.platform === 'darwin' && !state.ready && !state.reading && h('span', null, ' ', '请点「刷新」重试。')),
        state.measuring && state.payloadOnly && h('p', {id:'usb-throughput-scope'},
          '仅统计 DeckLab 串口、原生 ADB、系统记录的 USB 存储读写，以及刷机工具上报的已完成 USB 传输。'),
        h('p', {id:'usb-throughput-status', role:'status', hidden:!state.throughputStatus}, state.throughputStatus),
        h('details', {class:'usb-topology-path-help'},
          h('summary', null, '怎么看 USB 路径'),
          state.platform === 'darwin' && h('p', null, 'USB-C 编号表示 Mac 的插口。同一插口的 USB 2 和 USB 3 路径可能不同。'),
          h('p', null, '例如 3-4.4.1 是从总线 3 的主机 4 号口出发，再走一级集线器的 4 号口和下一级集线器的 1 号口。'),
          h('p', null, '集线器也是 USB 设备。设备地址由主机临时分配，重新枚举时可能变化。')),
        h(TopologyPanels, {layout})));
  }

  class TopologyPanels extends Component<{layout: TopologyLayout}> {
    shouldComponentUpdate(next: {layout: TopologyLayout}) { return next.layout !== this.props.layout; }
    render({layout: {session, physical, bus, devices}}: {layout: TopologyLayout}) {
      return h(Fragment, null,
        h('div', {id:'usb-topology-physical', hidden:!physical},
          h('ul', {id:'usb-topology-connections', class:'usb-topology-card-list'}, physical?.cards),
          h('details', {id:'usb-topology-other', key:session, hidden:!physical?.unpaired.length,
            ref:(details: HTMLDetailsElement | null) => { if (details && physical?.revealUnpaired) details.open = true; }},
          h('summary', null, '其他 USB 连接'), h('ul', {id:'usb-topology-other-devices'}, physical?.unpaired))),
        h('div', {id:'usb-topology-devices', hidden:!devices}, devices),
        h('div', {id:'usb-topology-tree', hidden:!bus}, bus));
    }
  }

  function draw() {
    mount(h(LiveRates.Provider, {value:measuring ? rates : false},
      h(HighlightedBoard.Provider, {value:hoveredBoard || focusedBoard},
        h(TopologyShell, {state:{ready:!!data?.available, reading:!!topologyRequest,
          platform:data ? data.platform || 'linux' : undefined,
          payloadOnly:data?.available && data.throughput_scope === 'payload' || false,
          view, managed:onlyManaged, measuring, status, throughputStatus}, actions:controls, layout}))), dialog);
  }
  function bytesPerSecond(bytes: number) {
    const units = ['B/s', 'KB/s', 'MB/s', 'GB/s'];
    let value = bytes, index = 0;
    while (value >= 1000 && index < units.length - 1) { value /= 1000; index++; }
    return value.toLocaleString(undefined, {maximumFractionDigits:1}) + ' ' + units[index];
  }
  function rateLabel(rate: UsbRate) {
    const tx = rate.tx_bytes_per_second, rx = rate.rx_bytes_per_second;
    if (rate.supported === false || typeof tx !== 'number' || typeof rx !== 'number' ||
        !Number.isFinite(tx) || !Number.isFinite(rx) || tx < 0 || rx < 0) return '实时速率不可用';
    const prefix: string[] = [];
    if (data?.platform === 'darwin') {
      if (rate.sources?.includes('serial')) prefix.push(translate('串口'));
      if (rate.sources?.includes('adb')) prefix.push('ADB');
      if (rate.sources?.includes('flash')) prefix.push(translate('USB 刷机'));
      if (rate.sources?.includes('storage')) prefix.push(translate('USB 存储'));
      if (!prefix.length) return '实时速率不可用';
    }
    return (prefix.length ? prefix.join(' + ') + ' · ' : '') + translate('发送') + ' ' + bytesPerSecond(tx)
      + ' · ' + translate('接收') + ' ' + bytesPerSecond(rx);
  }
  function Throughput({path, instance}: {path: string; instance: string}) {
    // Only these badges subscribe to samples. The keyed port tree keeps its focus and expanded rows.
    return h(LiveRates.Consumer, {children:samples => {
      const rate = samples ? samples[path] : undefined;
      const text = samples === false ? '' : samples === null ? '采样中…'
        : rate?.instance !== instance ? '连接已变化，请刷新拓扑'
        : rateLabel(rate);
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
      if (result.pending) {
        // Another window owns this sample. Retire our last transfer rate until we have a fresh one.
        if (rates !== null) {
          rates = null;
          throughputStatus = '';
          draw();
        }
      } else {
        if (data?.platform === 'darwin' && result.throughput_scope !== 'payload') throw new Error('当前控制机无法读取 USB 实时速率。');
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
  function bindingGroup(row: UsbBinding) {
    if (row.management_mode === 'port') return row.connection_id ? 'port/' + row.connection_id : '';
    return row.serial ? 'board/' + row.serial : '';
  }
  function bindingKind(row: UsbBinding, history = false) {
    if (row.kind === 'channel') return row.protocol;
    if (row.state === 'unidentified' && row.management_mode !== 'port') return translate('串口待识别');
    return translate({serial:'串口', adb:history ? 'ADB' : 'ADB / 刷机口', flash:'刷机口'}[row.kind]);
  }
  function BoardBinding({row, history}: {row: UsbBinding; history: boolean}) {
    const group = bindingGroup(row);
    const label = [row.label, bindingKind(row, history), row.device].filter(Boolean).join(' · ');
    if (!row.key && row.kind === 'channel') return h('span', {...raw, class:'usb-topology-binding'}, label);
    const boardEvents = group ? {
      'data-board-tone':boardTones.get(group),
      onMouseEnter() { hoveredBoard = group; draw(); },
      onMouseLeave() { if (hoveredBoard === group) { hoveredBoard = ''; draw(); } },
      onFocus() { focusedBoard = group; draw(); },
      onBlur() { if (focusedBoard === group) { focusedBoard = ''; draw(); } },
    } : {};
    return h(Fragment, null,
      h(HighlightedBoard.Consumer, {children:highlighted => h('button', {...raw, ...boardEvents, type:'button',
        class:['usb-topology-binding', history && 'usb-topology-history', group && group === highlighted && 'same-board']
          .filter(Boolean).join(' '),
        onClick:() => { closeDialog(); openDevice(row.key); }}, label)}),
      row.serial ? h('small', {...raw, class:'usb-topology-board-id'},
        [row.key !== row.label && row.key !== row.device ? 'ID ' + row.key : '', 'SN ' + row.serial].filter(Boolean).join(' · ')) : null);
  }
  function binding(row: UsbBinding, history = false) {
    return h(BoardBinding, {key:[row.kind, row.key, history, row.device, row.channel].join('/'), row, history});
  }
  // Only group live bindings. A saved path, a matching label, or two ports on
  // one hub cannot prove that the devices currently connected belong together.
  function deviceLinks(snapshot: UsbSnapshot) {
    type Attached = {node: UsbNode; bindings: UsbBinding[]};
    const groups = new Map<string, Map<string, Attached>>();
    function collect(node: UsbNode) {
      for (const row of node.bindings) {
        const id = bindingGroup(row) || (row.kind === 'channel' && !row.key ? 'station' : 'path/' + node.path);
        let ports = groups.get(id);
        if (!ports) groups.set(id, ports = new Map());
        const port = ports.get(node.path);
        if (port) port.bindings.push(row);
        else ports.set(node.path, {node, bindings:[row]});
      }
      node.children.forEach(collect);
    }
    for (const bus of snapshot.buses) bus.children.forEach(collect);
    if (!groups.size) return h('p', {class:'usb-topology-empty'}, '当前没有关联到 DeckLab 的 USB 接口。');
    function card([id, ports]: [string, Map<string, Attached>]) {
      const rows = [...ports.values()].flatMap(port => port.bindings);
      const target = rows.find(row => row.kind === 'serial') || rows.find(row => row.kind !== 'channel') || rows[0];
      const label = target.kind !== 'channel' && target.label || target.key || target.device;
      const mode = target.management_mode === 'port' ? '接口模式' : target.serial ? '板卡模式' : '';
      return h('li', {key:id, class:'usb-topology-card'},
        h('div', {class:'usb-topology-card-head'},
          id === 'station' ? h('strong', null, '工位扩展通路') :
            target.key ? h('button', {...raw, type:'button', class:'usb-topology-binding',
              'data-board-tone':boardTones.get(id), onClick:() => { closeDialog(); openDevice(target.key); }}, label)
              : h('strong', raw, label),
          mode && h('small', null, mode),
          target.serial && h('code', raw, 'SN ' + target.serial)),
        h('ul', {class:'usb-topology-card-body'}, [...ports.values()].map(({node, bindings}) =>
          h('li', {key:node.path, class:'usb-topology-node usb-device-link'},
            nodePath(node.path),
            h('div', {class:'usb-device-roles'}, bindings.map(row => h('span', raw, row.kind === 'channel'
              ? [row.label, row.protocol].filter(Boolean).join(' · ')
              : [bindingKind(row), row.device].filter(Boolean).join(' · ')))),
            linkRate(node.speed_mbps, '当前协商速率', node.speed_label), throughput(node)))));
    }
    const station = groups.get('station');
    groups.delete('station');
    return h(Fragment, null,
      h('p', {class:'usb-topology-path-help'}, '仅显示本次检测到的接线。选择设备名打开工作台。'),
      h('ul', {class:'usb-topology-card-list'}, [...groups].map(card), station && card(['station', station])));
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
  let canFlash = false;
  function setFlashing(enabled: boolean) {
    canFlash = enabled;
    if (dialog.open && data?.available && data.platform === 'darwin' && !topologyRequest) {
      status = macStatus(data);
      draw();
    }
  }
  function macStatus(snapshot: UsbSnapshot) {
    if (snapshot.platform !== 'darwin') return '';
    const roots = snapshot.buses.flatMap(bus => bus.children);
    if (!roots.length) return 'macOS 未列出 USB 设备。请解锁 Mac 后重新连接，在提示时允许配件连接，再刷新。';
    const isHub = (node: UsbNode) => !!(node.hub || node.hub_ports);
    const hasSerial = (node: UsbNode): boolean => !!node.serial_state ||
      node.bindings.some(row => row.kind === 'serial') || node.children.some(hasSerial);
    if (roots.some(hasSerial)) return '';
    // A non-hub device could be a download port or an unrelated accessory.
    const hubsOnly = (node: UsbNode): boolean => isHub(node) && node.children.every(hubsOnly);
    if (roots.every(hubsOnly)) return '已发现 USB 集线器。若设备未显示，请检查数据线和供电。';
    return canFlash ? '下载模式下，仅接 USB 即可刷机，无需串口。' : '';
  }
  function serialStatus(node: UsbNode) {
    if (node.serial_state === 'no_callout') return h('small', null, '已发现串口转换器，macOS 尚未列出串口。请核对芯片型号和驱动。');
    if (node.serial_state === 'unbound') return h('small', null, 'macOS 已列出串口，工位尚未采集。请检查串口目录和占用情况。');
    return null;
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
      node.hub && !node.hub_ports ? h('small', null, '集线器') : null,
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
      detail || !node.bindings.length || data?.platform === 'darwin' ? h('strong', {...(node.billboard ? {} : raw),
        title:node.billboard ? translate('扩展坞报告的备用模式信息，例如 DisplayPort。') : undefined},
        node.billboard ? 'USB-C 模式提示' : node.product || node.usb_id) : null,
      data?.platform === 'darwin' && node.product && node.usb_id ? h('code', raw, node.usb_id) : null,
      detail ? nodeDetails(node) : null, serialStatus(node),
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
      if (node.hub_ports || node.hub) return [{kind:'hub', paths:[node.path]}];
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
        : direct ? nodeLine('li', branches[0], {hidePath:snapshot.platform !== 'darwin' || !group.connector}) : visibleBranches.map(node => branch(node));
      return [h('li', {key:branches[0].path, class:'usb-topology-card', 'data-tone':groupTones.get(branches[0].path)},
        head, h('ul', {class:'usb-topology-card-body'}, body))];
    });
    const unpaired = roots.filter(node => !placed.has(node.path) && (!onlyManaged || managed(node)));
    if (!cards.length && !unpaired.length && (onlyManaged || snapshot.platform !== 'darwin')) {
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
        if (bindingGroup(row)) serials.add(bindingGroup(row));
        if (row.kind === 'adb') liveAdb.add(row.serial || row.key);
      }
      node.children.forEach(collect);
    }
    for (const bus of snapshot.buses) bus.children.forEach(collect);
    for (const row of snapshot.recorded || []) {
      if (row.kind === 'flash' && liveAdb.has(row.serial || row.key)) continue;
      if (bindingGroup(row)) serials.add(bindingGroup(row));
      const rows = recordedByPath.get(row.path);
      if (rows) rows.push(row);
      else recordedByPath.set(row.path, [row]);
    }
    [...serials].sort().forEach((serial, index) => boardTones.set(serial, index % 6));
  }
  function paint(keepHighlight = false) {
    boardTones.clear();
    groupTones.clear();
    recordedByPath.clear();
    pairedPortRates.clear();
    activeHubCompanions.clear();
    if (!keepHighlight) hoveredBoard = focusedBoard = '';
    layout = {session};
    if (data?.available) {
      const physical = physicalGroups(data);
      indexBindings(data, physical);
      if (view === 'devices') layout.devices = deviceLinks(data);
      else if (view === 'bus') layout.bus = busTree(data);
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
      status = result.available ? macStatus(result) : result.reason || '';
      if (!result.available || result.platform === 'darwin' && result.throughput_scope !== 'payload') stopThroughput();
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
    if (!data?.available || data.platform === 'darwin' && data.throughput_scope !== 'payload' || !dialog.open) return;
    measuring = true;
    throughputStatus = '';
    draw();
    void sampleThroughput(++measurement);
  }
  const controls: TopologyActions = {
    switchView(value) { if (view !== value) { view = value; paint(); } },
    filter(value) { onlyManaged = value; paint(); },
    close:closeDialog, load, measure,
  };
  const launcher = byId('b-usb-topology');
  function open() {
    if (launcher.hidden || dialog.open) return;
    resetRequests();
    data = null;
    view = 'physical';
    session++;
    paint();
    dialog.showModal();
    void load();
  }
  launcher.addEventListener('click', open);
  // The cached tree mixes translated labels with raw device names and paths.
  window.addEventListener('decklab-language-change', () => { if (dialog.open && data?.available) paint(true); });
  dialog.addEventListener('close', () => { if (!dialog.open) resetRequests(); });
  return {open, setFlashing};
}
