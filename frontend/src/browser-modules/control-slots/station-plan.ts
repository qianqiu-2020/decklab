import {switchPads, wireColors} from './control-contacts';

// All route geometry uses the U4 frame coordinates in mm (+Y rear, +Z up).
export type Point3 = [number, number, number];
export type LineKind = 'usb' | 'uart' | 'control' | 'controller' | 'host' | 'power' | 'dcIn' | 'hubPower' | 'lan';
// Individual conductors run from the actual pad or pin to the cable jacket.
export interface Conductor {
  color: 'red' | 'white' | 'green' | 'black';
  pin: string;
  points: Point3[];
}

export interface Route {
  kind: LineKind;
  layer: number;
  port: number;
  points: Point3[];
  conductors: Conductor[];
  path: number;
  needed: number;
  stock: number;
}

export const musePiPro = 'K1 MUSE Pi Pro';
export const boardTypes = ['Pico', 'CoM260', musePiPro, 'empty'] as const;
export type BoardType = typeof boardTypes[number];

export interface RackLayout {
  bays: readonly BoardType[];
  acrylic: readonly boolean[];
  // One-based physical bay for Board0. Zero means automatic assignment.
  slot0: number;
}

export interface Layout extends RackLayout {
  gap: number;
  computer: number;
  switchGap: number;
  reserve: number;
}

export const defaults: Layout = {
  gap:10, switchGap:5, computer:25, reserve:15, acrylic:[true,false,false,true],
  bays:['Pico','CoM260','Pico','Pico'], slot0:0,
};
export const rails = [43,105,167,229];

function controlPorts({bays, slot0}: RackLayout) {
  const selected = bays[slot0-1];
  const pinned = selected && selected !== 'empty';
  // Explicitly starting with Board0 at the bottom numbers every physical
  // bay in order, including any empty bays.
  if (pinned && slot0 === 1) return [0,1,2,3];

  // Keep the original harness for automatic and other saved placements.
  // Only the lead on bay 2 (Board0) trades places with the target lead.
  const ports = [3,0,2,1];
  const preferred = bays[1] === 'CoM260' ? 1 : bays.indexOf('CoM260');
  const target = pinned ? slot0-1 : preferred < 0 ? 1 : preferred;
  [ports[1], ports[target]] = [ports[target], ports[1]];
  return ports;
}

export function rackBoards(layout: RackLayout) {
  const {bays, acrylic} = layout;
  const ports = controlPorts(layout);
  return rails.map((rail,i) => {
    const board = bays[i];
    const slot = ports[i];
    // K1 sits on its existing short brass posts (nominal 6 mm). The acrylic
    // lifts Pico by 5.4 mm. Heights here refer to the USB-C centre.
    const z = rail + (board === 'CoM260' ? 19.5 : board === musePiPro ? 19.8 : acrylic[i] ? 23.2 : 17.8);
    return {board, slot, rail, z, layer:i+1, switched:slot === 0 && board === 'CoM260'};
  });
}
export const lineColor: Record<LineKind, string> = {
  usb:'#1473d3', uart:'#008775', control:'#cf7900', controller:'#704ace', host:'#344461',
  dcIn:'#a33728', lan:'#b02d83', power:'#d34836', hubPower:'#ad4533',
};

// View from the open front. Centres of the PCB1 USB-A shells in Board0–3 order.
// The STEP gives the jack footprints. The physical PCB1 has DC IN opposite
// its four USB-A ports and DC OUT on the side facing the right panel.
export const pcb1 = {
  slots: [[9.28,.12,29.44], [9.28,.12,20.84], [-9,.12,29.44], [-9,.12,20.84]] as Point3[],
  usb: [12.31,77.17,19.27] as Point3,
  dcIn: [-12.92,78,22.7] as Point3,
  dcOut: [20,36.75,22.7] as Point3,
};

function distance(a: Point3, b: Point3) {
  return Math.hypot(a[0] - b[0], a[1] - b[1], a[2] - b[2]);
}
function mix(a: Point3, b: Point3, f: number): Point3 {
  return [a[0]+f*(b[0]-a[0]), a[1]+f*(b[1]-a[1]), a[2]+f*(b[2]-a[2])];
}

// Round corners on the same sampled centreline used for both the model and the cable list.
function rounded(points: Point3[]) {
  const path = [points[0]];
  for (let i = 1; i < points.length - 1; i++) {
    const corner = points[i];
    const left = distance(points[i-1], corner);
    const right = distance(points[i+1], corner);
    if (!left || !right) continue;
    const trim = Math.min(25, .44 * left, .44 * right);
    const a = mix(corner, points[i-1], trim / left);
    const b = mix(corner, points[i+1], trim / right);
    for (let j = 0; j <= 8; j++) {
      const f = j / 8;
      path.push(mix(mix(a, corner, f), mix(corner, b, f), f));
    }
  }
  return [...path, points[points.length-1]];
}

function lengthOf(points: Point3[]) {
  return points.slice(1).reduce((sum, p, i) => sum + distance(p, points[i]), 0);
}

// J14 positions count from PWR_BTN, at the left with front ports facing us.
// UART ground uses the GND pin left free by the selected control pair.
function j14(end: Point3, leads: [number, Conductor['color'], string][]): Conductor[] {
  return leads.map(([pin, color, name]) => {
    const x = -28.24 + 2.54 * (pin-1);
    const z = end[2];
    // With RESET on pins 5/6, lift the UART ground over the switch leads.
    const bridge: Point3[] = pin === 2 && leads.length === 3 ? [[x,105,z+4],[-12,108,z+4]] : [];
    return {color, pin:'J14.' + pin + ' ' + name, points:rounded([[x,91.1,z],[x,102,z],...bridge,end])};
  });
}

// Installed Pico is component-side down. Mirror the photo in X. Both switch
// pairs exit through the gap between the back of the PCB and the cooler.
// z is the OTG centre for that board (with or without the acrylic).
function picoKeys(z: number, end: Point3, power: boolean): Conductor[] {
  const pads: [number, Conductor['color'], string][] = [
    [32.42,'red','FDL REC'], [35.42,'white','FDL GND'],
    power ? [41.42,'green','PWR POWERKEY'] : [29.42,'green','RST RESET'],
    power ? [38.42,'black','PWR GND'] : [26.42,'black','RST GND'],
  ];
  return pads.map(([x, color, pin]) => ({
    color, pin, points:rounded([[x,94.35,z+7.21],[x,94.35,z+8.1],[x,101,z+8.1],end]),
  }));
}

// K1 MUSE Pi Pro V1.1, components up, RJ45 toward the front. The side
// Type-C port supplies both power and USB. Its centre is the rack Z datum.
// J24's outside row starts at pin 2. Do not confuse FDL with a ground pair.
function museContacts(z: number, serial: Point3, button: Point3, power: boolean) {
  const pins: [number, Conductor['color'], string][] = [
    [6,'black','GND'], [8,'white','DEBUG_TX'], [10,'green','DEBUG_RX'],
  ];
  const uart: Conductor[] = pins.map(([id,color,name]) => {
    const y = 86.634 - (id/2-1)*2.54;
    return {color, pin:'J24.'+id+' '+name, points:rounded([[25.732,y,z+5.7],[25.732,y,z+16],serial])};
  });
  const x = power ? 18.53 : 21.88;
  const pads: [number, number, Conductor['color'], string][] = [
    [25.25,25.74,'red','FDL 隔离触点'], [25.25,29.74,'white','FDL 隔离触点'],
    [x,29.74,'green',power ? 'PWR POWERKEY' : 'RST RESET'], [x,25.74,'black','GND'],
  ];
  const control: Conductor[] = pads.map(([a,b,color,pin]) => {
    const h = z + (a === x ? 10 : 5);
    return {color, pin, points:rounded([[a,b,z-1.3],[a,b,h],[39,b,h],button])};
  });
  return {uart,control};
}

export const usbLengths = [20, 50, 100, 150, 200, 300, 500];

// Round up twice, first to a whole centimetre, then to a stocked cable length.
export function cableSize(mm: number, reserve: number) {
  const needed = Math.ceil(mm / 10 + reserve);
  const stock = usbLengths.find(cm => cm >= needed) ?? Math.ceil(needed / 100) * 100;
  return {needed, stock};
}

export function stationPlan(layout: Layout) {
  const {gap, switchGap, computer, reserve, acrylic, bays, slot0} = layout;
  const boards = rackBoards(layout);
  const hub = 73 + gap * 10 + 30;
  const pc = hub + 30 + computer * 10;
  // Eight-port switch to the left. Its port numbers are independent of the USB hub.
  const switchX = -73 - switchGap*10 - 75;
  const lanPorts = Array.from({length:8}, (_, i): Point3 => [switchX+63-18*i,0,14]);
  const routes: Route[] = [];
  function add(kind: LineKind, layer: number, port: number, anchors: Point3[], conductors: Conductor[] = []) {
    const points = rounded(anchors);
    const mm = lengthOf(points) + Math.max(0, ...conductors.map(c => lengthOf(c.points)));
    routes.push({kind, layer, port, points, conductors, path: Math.ceil(mm / 10), ...cableSize(mm, reserve)});
  }
  // Top-entry 10-port hub. Neighbouring odd/even ports form one drawer pair.
  const ports = Array.from({length:10}, (_, i): Point3 => [hub+10, -55 + 20*i, 24]);
  boards.forEach(({z, slot, board, layer, rail, switched}, i) => {
    if (board === 'empty') return;
    const com = board === 'CoM260';
    const muse = board === musePiPro;
    const powerKey = slot === 0;
    const header = rail + 19.94;
    const x = com ? 42 : 33.94;
    const y = -87 - 9*i;
    const port = 2*i;
    const lane = 102 + 10*i;
    const row = ports[port][1];
    const level = 67 + 10*i;
    const start: Point3[] = muse
      ? [[-29.66,83.79,z],[-118,83.79,z],[-118,y,z-8]]
      : [[x,com ? 10.6 : 8.4,z],[x,y,z]];
    add('usb', layer, port + 1, [...start,[lane,y,z],
      [lane,row,level],[hub+10,row,level],ports[port]]);
    const [lanX] = lanPorts[i];
    const jack = com ? 26.95 : muse ? -17.8 : -16.03;
    const jackZ = com || muse ? rail + 25.4 : z - 2.5;
    const bend = -80 - i*17;
    add('lan', layer, layer, [[jack,com ? 10.45 : muse ? 3.35 : 8.4,jackZ], [jack,bend,jackZ],
      [lanX,bend,jackZ],[lanX,-42,14],lanPorts[i]]);
    const uartY = row + 20;
    const serial: Point3 = com ? [-8.77,112,header] : muse ? [42,79,z+16] : [55,30,z-4];
    const button: Point3 = com ? [powerKey ? -24.43 : -19.35,111,header]
      : muse ? [45,47,z+7] : [powerKey ? 36.92 : 30.92,110,z+8.1];
    const contacts = muse && museContacts(z,serial,button,powerKey);
    const exit: Point3[] = com
      ? [serial,[-8.77,124,header],[110,124,header],[i === 3 ? 165 : 154,99,header]]
      : muse ? [serial,[95,79,z+16],[99,26,z+7]]
      : [serial,[64,28,z],[99,26,z+7.6]];
    const debug: [number, Conductor['color'], string][] = [
      [47.45,'white','TX'], [44.91,'green','RX'], [42.37,'black','GND'],
    ];
    add('uart', layer, port + 2, [...exit,[157,uartY,level+25],[hub+10,uartY,level+25],ports[port+1]],
      contacts ? contacts.uart : com ? j14(serial, [[powerKey ? 6 : 2,'black','GND'],[9,'white','TX'],[10,'green','RX']])
        : debug.map(([x,color,pin],index) => {
          // The gap by the ATX housing fits individual leads. Bundle them
          // only outside the tray wall, with the inner pin running lowest.
          const level = z - 10.5 - 1.3*index;
          return {color, pin, points:rounded([[x,34,z-3.88],[x,34,level],[51,34,level],serial])};
        }));

    // The four orange button leads are independent of both TTL and hub port 09.
    const socket = pcb1.slots[slot];
    const front = [-37,-60,-35,-52][slot];
    const side = [107,119,-91,-79][slot];
    // With Board0 on top the Board1 lead crosses its rear riser.
    const rear = [142,layer === 2 ? 151 : 146,137,129][slot];
    // Keep Board0 below the first tray's DC coupling through its entire stroke.
    const low = powerKey ? 20.5 : socket[2];
    const fall: Point3[] = powerKey ? [[35,front,low]] : [];
    add('control', layer, slot, [socket,[socket[0],front,socket[2]],...fall,[side,front,low],
      [side,rear,low],[side,rear,button[2]],[button[0],rear,button[2]],button],
      contacts ? contacts.control : com ? j14(button, [[3,'red','FC_REC'],[4,'white','GND'],
        powerKey ? [1,'green','PWR_BTN'] : [5,'green','SYS_RST'],[powerKey ? 2 : 6,'black','GND']])
        : picoKeys(z, button, powerKey));

    if (muse) return;
    const supplyX = -225 + 62*i;
    const adapter: Point3 = [supplyX,206,17];
    if (com) {
      const h = Number((rail + 25.16).toFixed(2));
      const dc: Point3[] = [[-44,10.75,h],[-44,switched ? -43 : -62,h]];
      if (switched) {
        // Only one DC-to-DC jumper, below the controller leads.
        add('dcIn', layer, 0, [adapter,[supplyX,189,24],[-12.92,141,22.7],pcb1.dcIn]);
        add('power', layer, 0, [...dc,[-105,-43,h],[-85,-43,7],[53,-43,7],[53,36.75,22.7],pcb1.dcOut]);
      } else {
        const back = 157+9*i;
        add('power', layer, 0, [...dc,[-112,-62,h],[-112,back,h],[supplyX,back,h],adapter]);
      }
    } else {
      // The 4.2 mm pitch ATX pair faces down beside the two Type-C ports.
      // The DC barrel coupling stays in front, accessible before removing the tray.
      const atx: Point3 = [43.9,28.88,z-7.79];
      // Reference the DC socket to the rail. A fixed drop from the PCB
      // would put it in the path of the cooler on the tray below.
      const low = rail-2;
      const around = 91 + 3*i;
      const back = 157 + 9*i;
      add('power', layer, 0, [atx,[43.9,28.88,low-4],[43.9,16,low-4],[43.9,-4,low],
        [43.9,-51,low],[around,-51,low],
        [around,back,low],[supplyX,back,low],adapter]);
    }
  });
  add('controller', 0, 9, [pcb1.usb,[12.31,161,19.27],[hub-48,161,25],[hub-48,105,64],[hub+10,105,64],ports[8]]);
  add('host', 0, 0, [[hub+12,145,13],[hub+12,210,13],[pc-47,210,14],[pc-47,87,12],[pc,87,12]]);
  add('hubPower', 0, 0, [[hub-13,145,13],[hub-13,225,13],[hub-48,225,15],[hub-48,248,15]]);
  // The fifth port goes behind the rack to the computer, below the USB uplink.
  add('lan', 0, 5, [lanPorts[4], [lanPorts[4][0],-52,14], [-100,-52,9],
    [-100,186,4], [pc-78,186,4], [pc-78,34,8], [pc,34,8]]);
  return {hub, pc, ports, switchX, lanPorts, acrylic, bays, slot0, boards, routes};
}

// J24 contact IDs follow the schematic. The outer row is the even pins only.
export function headerPosition(pin: string) {
  const number = Number(pin.split(' ')[0].slice(4));
  return pin.startsWith('J24.') ? number / 2 : number;
}

function contactLabel({pin}: Conductor) {
  if (pin.startsWith('J14.')) return 'J14 从 PWR_BTN 起第 '+headerPosition(pin)+' 根'+pin.slice(pin.indexOf(' '));
  if (pin.startsWith('J24.')) return 'J24 外排从 USB-C 端第 '+headerPosition(pin)+' 根'+pin.slice(pin.indexOf(' '));
  return pin;
}

function controlLabel(route: Route, board: BoardType) {
  if (board === 'CoM260') {
    return [...route.conductors].sort((a,b) => headerPosition(a.pin) - headerPosition(b.pin))
      .map(c => contactLabel(c)+' → '+wireColors[c.color].name).join(' / ');
  }
  const pico = board === 'Pico';
  const orientation = pico ? '元件面朝上，USB 朝下' : '网口和 USB-A 朝左';
  const labels = switchPads(pico ? 'pico' : 'muse-pi-pro', route.port === 0)
    .filter(pad => pad.connected)
    .map(pad => pad.position+' '+pad.pin+' → '+wireColors[pad.wire].name);
  return [orientation+'，按焊点认公头，飞线颜色不限', ...labels].join(' / ');
}

// Fixed labels and numeric planner values only. The downloaded rows use the
// same routes (including the separate DC input) as the interactive preview.
export function cableList(plan: ReturnType<typeof stationPlan>) {
  const lines = ['层,板型,用途,接线起点,接线终点,路径 cm,余量 cm,合计 cm,USB 选购 cm'];
  for (const r of plan.routes) {
    const {layer, kind, port, path, needed, stock} = r;
    const bay = plan.boards[layer-1];
    const pico = bay?.board === 'Pico';
    const hub = 'USB '+String(port).padStart(2,'0');
    const pins = kind === 'control' ? controlLabel(r, bay.board) : r.conductors.map(contactLabel).join(' / ');
    const ends = {
      usb:bay?.board === musePiPro ? ['刷机及供电',hub+'（核对供电能力）','左侧 USB-C PD / OTG']
        : ['刷机',hub,pico ? '内侧 USB-C OTG' : '网口右侧 USB-C OTG'],
      uart:['日志串口',hub+' TTL',pins],
      control:['板控','PCB1 Board'+port,pins],
      controller:['控制器',hub,'PCB1 USB-C'],
      host:['电脑上行','拓展坞上行口','电脑 USB'],
      dcIn:['受控供电输入','独立适配器','PCB1 DC IN'],
      power:['供电',bay?.switched ? 'PCB1 DC OUT' : '独立适配器',pico ? 'DC 转 ATX' : 'DC IN'],
      hubPower:['拓展坞供电','拓展坞适配器','拓展坞电源口'],
      lan:['网线','LAN '+port,layer ? 'RJ45' : '电脑 RJ45'],
    }[kind];
    lines.push([layer || '',bay?.board || '',...ends,path,needed-path,needed,
      ['usb','controller','host'].includes(kind) ? stock : ''].join(','));
  }
  return '\uFEFF'+lines.join('\r\n')+'\r\n';
}
