// A USB bus path is not the number printed on a hub. Resolve boards exclusively
// through the selected serial controller's saved slots; the physical bay comes
// from the user's drawing. No probe, task history or cached USB path is a live test.
import {serialWarning} from '../device-directory/serial-conflict';
import type {Board} from '../device-directory/model';
import {fixedPort, type Inventory} from './model';
import type {Plan} from './station-planner';
import type {Point3} from './station-plan';
import {boardSignals, type BoardSignals, type NicChoices} from './station-runtime';
import {pcb1} from './station-plan';

export type RackSnapshot =
  | {state:'loading'|'stale'|'denied'|'degraded'|'unsupported'}
  | {state:'ready'; inventory:Inventory; devices:Board[]; checked:number; serverTime?:number};
export type WatchRack = (update: (snapshot: RackSnapshot) => void) => () => void;
export type Signal = 'uart'|'usb'|'lan'|'control'|'controller';
export type Tone = 'good'|'warn'|'bad'|'idle'|'bound';
export type Reading = {tone:Tone; label:string; detail?:string};
export type Target = {layer:number; kind:Signal};
export type Bay = Plan['boards'][number];
export type BayStatus = BoardSignals & {bay:Bay; serial?:string; name?:string; device?:Board;
  uart:Reading; usb:Reading; control:Reading};
const idle = (label = '未核实'): Reading => ({tone:'idle', label});
export const problem = ({tone}: Reading) => tone === 'bad' || tone === 'warn';
export const samePort = (a: Target, b: Target) => a.kind === b.kind && a.layer === b.layer;
export const portTitle = ({kind, layer}: Target, plan: Plan) => {
  if (kind === 'control') return 'Board'+plan.boards[layer-1].slot;
  if (kind === 'controller') return 'PCB1 · USB 09';
  if (kind === 'lan') return 'LAN '+layer;
  return (kind === 'uart' ? 'UART 0' : 'OTG 0')+(2*layer-(kind === 'usb' ? 1 : 0));
};

function serialLink(board: Board): Reading {
  const conflict = serialWarning(board, text => text);
  if (conflict) return {tone:'warn', label:conflict.label, detail:board.dev};
  const h = board.serial_health;
  if (board.alive === false || board.links?.serial?.state === 'offline') {
    return board.last_dev || board.last_path || board.links?.serial?.state === 'offline'
      ? {tone:'warn', label:'串口离线', detail:board.last_dev} : idle();
  }
  if (!board.alive || !board.connection_id) return idle();
  if (board.capture_paused) return idle('采集暂停');
  if (h?.status === 'error') return {tone:'bad', label:'收发异常', detail:h.reason};
  if (h?.no_rx_since) return {tone:'warn', label:'未收到数据'};
  return {tone:'good', label:'已连接', detail:board.dev};
}

function flashLink(board: Board): Reading {
  const wire = board.usb_wiring?.flash;
  if (wire?.state === 'ambiguous' || board.links?.fastboot?.state === 'ambiguous')
    return {tone:'warn', label:'多个候选口'};
  if (wire?.current && wire.state === 'verified' && wire.path) {
    return {tone:'good', label:'已核实', detail:wire.path};
  }
  return idle(wire?.state === 'last_verified' ? '仅历史记录' : '未核实');
}

function resolveBay(bay: Bay, key: string, snapshot: RackSnapshot, controllerOK: boolean, choices?:NicChoices): BayStatus {
  const none = (control: Reading, serial?: string): BayStatus =>
    ({bay, control, serial, uart:idle(), usb:idle(), ...boardSignals()});
  if (!key || snapshot.state !== 'ready') return none(idle());
  const {inventory, devices} = snapshot;
  const bindings = inventory.serial_bindings || [];
  const rows = bindings.filter(b => b.controller_key === key && b.slot === bay.slot);
  if (!rows.length) return none(idle('未绑定'));
  const serial = rows[0].serial;
  if (!serial || rows.length !== 1 || bindings.filter(b => b.serial === serial).length !== 1)
    return none({tone:'warn', label:'绑定冲突'});
  if (!controllerOK) return none(idle('已存绑定'));
  // The saved key can still point at a socket now occupied by a different PCB1.
  // Older collectors do not distinguish the fallback key from a current match.
  if (rows[0].controller_current === false) return none({tone:'warn', label:'控制器不匹配'});
  if (rows[0].controller_current !== true) return none(idle('控制器未核实'));
  if (bay.board === 'empty') return none({tone:'warn', label:'空层有绑定'});
  const managed = fixedPort(serial);
  if (!managed && serial.startsWith('@port:')) return none(idle('未见设备'));
  const ports = inventory.managed_ports?.filter(p => p.port_ref === serial) || [];
  // An interface-mode binding belongs to a specific live attachment, never
  // to a historical board last seen on this port.
  const matches = devices.filter(d => !d.controller && (managed
    ? ports.length === 1 && d.management_mode === 'port' && d.key === ports[0].key &&
      !!d.connection_id && d.connection_id === ports[0].connection_id
    : d.management_mode !== 'port' && d.serial === serial));
  const sn = managed ? undefined : serial;
  if (matches.length > 1) return none({tone:'warn', label:'身份冲突'});
  const device = matches[0];
  if (!device) return none(idle('未见设备'), sn);
  // The firmware's factory serial may differ from a confirmed provisioned SN.
  const info = device.info;
  const mismatch = !managed && (info?.serial && info.serial !== serial ||
    device.reported_serial && device.reported_serial !== serial &&
    !(info?.identity_status === 'confirmed' && info.serial === serial));
  if (device.identity_error || mismatch ||
      device.state === 'pending' || device.needs_provisioning || device.info?.identity_status === 'provisional') {
    return none({tone:'warn', label:'身份待核对'});
  }
  const uart = inventory.boards?.find(board => board.serial === serial)?.uart;
  if (uart !== undefined && uart !== (device.alive ? device.dev || '' : '')) return none(idle('等待同步'));
  const signals = boardSignals(device, snapshot.serverTime ?? snapshot.checked/1000, choices);
  const name = device.label || device.hostname || sn || ports[0]?.label;
  return {bay, serial:sn, name, device, ...signals, uart:serialLink(device), usb:managed ? idle() : flashLink(device),
    control:{tone:'bound', label:managed ? '接口绑定' : '已绑定'}};
}

function rackControllers(inventory?: Inventory) {
  const controls = inventory?.serial_controllers || [];
  const keys = Array.from(new Set([...controls.map(c => c.key),
    ...(inventory?.serial_bindings || []).map(b => b.controller_key)].filter(Boolean)));
  return keys.map(key => {
    const c = controls.find(c => c.key === key);
    return {key, name:c ? [c.label || 'PCB1', c.port].filter(Boolean).join(' · ') :
      key.length > 14 ? 'PCB1 · …'+key.slice(-8) : key};
  });
}

// Keep a controller choice only for the lifetime of the open guide. A move
// to a different USB socket can change its key without changing its identity.
export type RackChoice = {key:string; identity?:string};
export function followController(snapshot:RackSnapshot, previous:RackChoice): RackChoice {
  if (snapshot.state !== 'ready') return previous;
  const {inventory,devices} = snapshot;
  const options = rackControllers(inventory);
  const identity = (key:string) => {
    const controls = inventory.serial_controllers?.filter(c=>c.key === key);
    const rows = devices.filter(d=>d.key === key);
    return controls?.length === 1 && rows.length === 1 && rows[0].alive && controls[0].connection_id &&
      rows[0].connection_id === controls[0].connection_id ? rows[0].controller?.controller_identity : undefined;
  };
  if (previous.identity) {
    const matches = options.filter(o=>identity(o.key) === previous.identity);
    if (matches.length === 1) return {key:matches[0].key,identity:previous.identity};
    // The old socket now contains another board. Ask for a fresh choice.
    if (matches.length || identity(previous.key)) return {key:'',identity:previous.identity};
    return previous;
  }
  const key = previous.key || (options.length === 1 ? options[0].key : '');
  return {key,identity:identity(key)};
}

export function rackStatus(plan: Plan, snapshot: RackSnapshot, selected: string, expected?:string, choices?:NicChoices) {
  const inventory = snapshot.state === 'ready' ? snapshot.inventory : undefined;
  const controls = inventory?.serial_controllers || [];
  const options = rackControllers(inventory);
  const key = inventory ? selected || (!expected && options.length === 1 ? options[0].key : '') : '';
  const current = controls.filter(c => c.key === key);
  const controller = current[0];
  const directory = snapshot.state === 'ready' ? snapshot.devices.filter(d => d.key === key) : [];
  const compatible = inventory && Array.isArray(inventory.serial_bindings) && Array.isArray(inventory.serial_controllers);
  const valid = compatible && current.length === 1 && !!controller.connection_id &&
    directory.length === 1 && directory[0].controller && directory[0].alive &&
    directory[0].connection_id === controller.connection_id &&
    (!expected || directory[0].controller.controller_identity === expected);
  let link: Reading = idle();
  if (compatible && key) {
    if (!controller && !directory.length) link = {tone:'warn', label:'未检测到控制器'};
    else if (!valid) link = idle('等待同步');
    else link = {tone:'good', label:'控制器在线', detail:controller.port};
  }
  const rows = plan.boards.map(bay => resolveBay(bay, compatible ? key : '', snapshot,
    !!valid && controller.slots?.includes(bay.slot), choices));
  const issues: Target[] = [];
  if (problem(link)) issues.push({kind:'controller',layer:0});
  for (const row of rows) {
    for (const kind of ['uart','usb','lan','control'] as const)
      if (problem(row[kind])) issues.push({layer:row.bay.layer, kind});
  }
  issues.sort((a,b) => Number(reading(b).tone === 'bad')-Number(reading(a).tone === 'bad'));
  function reading({layer, kind}: Target) {
    return kind === 'controller' ? link : rows[layer-1][kind];
  }
  let message = '';
  if (snapshot.state !== 'ready') {
    message = {loading:'正在读取工位…',stale:'状态已过期',denied:'无查看权限',degraded:'设备目录暂不可用',
      unsupported:'工位未提供槽位信息'}[snapshot.state];
  } else if (!compatible) message = '工位未提供槽位信息';
  else if (!options.length && !selected) message = '未检测到 PCB1';
  else if (!key) message = expected ? '请重新选择控制器' : '选择控制器';
  else if (!valid) message = link.label;
  else if (!rows.some(r => r.device) && !issues.length) {
    const legacy = inventory.serial_bindings?.some(b => b.controller_key === key && b.controller_current == null);
    message = legacy ? '工位未提供控制器核验结果' : '暂无可定位的板卡';
  }
  return {rows, link, options, key, issues, reading, message};
}

export type StatusResult = ReturnType<typeof rackStatus>;
export type InspectionAngle = 'rack'|'device'|'peer';
export type Marker = {id:string; point:Point3; caption:string; tone:Tone; activity?:Reading; hint?:Reading; target:Target; side:'left'|'right'; active:boolean};
export type Inspection = {angle:InspectionAngle; selected:Target; markers:Marker[]; pick:(port:Target, zoom:boolean) => void};

export function jack(plan: Plan, {layer, kind}: Target, peer: boolean): Point3 {
  if (kind === 'controller') return peer ? plan.ports[8] : pcb1.usb;
  if (kind === 'control' && (peer || plan.boards[layer-1].board === 'empty'))
    return pcb1.slots[plan.boards[layer-1].slot];
  const route = plan.routes.find(r => r.layer === layer && r.kind === kind)!;
  if (peer) return (kind === 'lan' ? plan.lanPorts : plan.ports)[route.port-1];
  if (kind === 'uart' || kind === 'control') {
    const pins = route.conductors.map(c => c.points[0]);
    return [0,1,2].map(i => pins.reduce((n,p) => n+p[i],0)/pins.length) as Point3;
  }
  return route.points[0];
}
