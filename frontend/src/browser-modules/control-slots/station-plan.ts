// All route geometry uses the U4 frame coordinates in mm (+Y rear, +Z up).
export type Point3 = [number, number, number];
export type LineKind = 'usb' | 'uart' | 'controller' | 'host' | 'power' | 'dcIn' | 'hubPower' | 'lan';
export interface Route {
  kind: LineKind;
  layer: number;
  port: number;
  points: Point3[];
  path: number;
  needed: number;
  stock: number;
}

export interface Layout {
  gap: number;
  computer: number;
  switchGap: number;
  reserve: number;
}

export const defaults: Layout = {gap: 10, switchGap: 5, computer: 25, reserve: 15};
// PCB1 ports follow the actual four control leads on the mixed U4 assembly, bottom first.
export const layers = [
  {board:'Pico', slot:3, z:61.6},
  {board:'CoM260', slot:0, z:116.3},
  {board:'Pico', slot:2, z:180.2},
  {board:'Pico', slot:1, z:247.6},
];
export const lineColor: Record<LineKind, string> = {
  usb:'#1473d3', uart:'#008775', controller:'#704ace', host:'#344461',
  dcIn:'#d37319', lan:'#b02d83', power:'#d34836', hubPower:'#ad4533',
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

export const usbLengths = [20, 50, 100, 150, 200, 300, 500];

// Round up twice, first to a whole centimetre, then to a stocked cable length.
export function cableSize(mm: number, reserve: number) {
  const needed = Math.ceil(mm / 10 + reserve);
  const stock = usbLengths.find(cm => cm >= needed) ?? Math.ceil(needed / 100) * 100;
  return {needed, stock};
}

export function stationPlan({gap, switchGap, computer, reserve}: Layout) {
  const hub = 73 + gap * 10 + 30;
  const pc = hub + 30 + computer * 10;
  // Eight-port switch to the left. Its port numbers are independent of the USB hub.
  const switchX = -73 - switchGap*10 - 75;
  const lanPorts = Array.from({length:8}, (_, i): Point3 => [switchX+63-18*i,0,14]);
  const routes: Route[] = [];
  function add(kind: LineKind, layer: number, port: number, anchors: Point3[]) {
    const points = rounded(anchors);
    const mm = points.slice(1).reduce((sum, p, i) => sum + distance(p, points[i]), 0);
    routes.push({kind, layer, port, points, path: Math.ceil(mm / 10), ...cableSize(mm, reserve)});
  }
  // Top-entry 10-port hub. Neighbouring odd/even ports form one drawer pair.
  const ports = Array.from({length:10}, (_, i): Point3 => [hub+10, -55 + 20*i, 24]);
  layers.forEach(({z}, i) => {
    const layer = i+1;
    const com = i === 1;
    const x = com ? 42 : 33.9;
    const y = -87 - 9*i;
    const port = 2*i;
    const lane = 102 + 10*i;
    const row = ports[port][1];
    const level = 67 + 10*i;
    add('usb', layer, port + 1, [[x,com ? 10.6 : 7.8,z],[x,y,z],[lane,y,z],
      [lane,row,level],[hub+10,row,level],ports[port]]);
    const [lanX] = lanPorts[i];
    const jack = com ? 23 : -16;
    const jackZ = com ? 121 : z - 2.5;
    const bend = -80 - i*17;
    add('lan', layer, layer, [[jack,com ? 10.4 : 8.1,jackZ], [jack,bend,jackZ],
      [lanX,bend,jackZ],[lanX,-42,14],lanPorts[i]]);
    const uartY = row + 20;
    const uartZ = z - 11.4;
    const exit: Point3[] = com
      ? [[21,109,116],[21,137,116],[102,137,116],[154,99,116]]
      : [[45,34,uartZ],[50,33,uartZ],[54,28,uartZ+7],[64,25,uartZ+11],[99,26,uartZ+19]];
    add('uart', layer, port + 2, [...exit,[157,uartY,level+25],
      [hub+10,uartY,level+25],ports[port+1]]);
    // 12 V feeds are separate from OTG and the hub. Endpoints at the rack are breakout datums.
    const supplyX = -225 + 62*i;
    if (com) {
      // Only Board0 on this fixture has switched DC. The relay is independent of the button leads.
      // The STEP omits the sockets. Model the rear and right footprints as IN and OUT.
      // Carry the jumper under the four button leads, below the first drawer.
      add('dcIn', layer, 0, [[supplyX,212,17],[-163,189,24],[-13,141,23],[-13,78,23]]);
      add('power', layer, 0, [[-44,10.6,119.3],[-44,-43,119.3],[-105,-43,119.3],
        [-85,-43,7],[53,-43,7],[53,36.8,23],[20,36.8,23]]);
    } else {
      add('power', layer, 0, [[-5,103,z-4],[-5,134+8*i,z-4],[supplyX,161+8*i,z-4],[supplyX,212,17]]);
    }
  });
  add('controller', 0, 9, [[12,78.5,22],[12,161,22],[hub-48,161,25],[hub-48,105,64],[hub+10,105,64],ports[8]]);
  add('host', 0, 0, [[hub+12,145,13],[hub+12,210,13],[pc-47,210,14],[pc-47,87,12],[pc,87,12]]);
  add('hubPower', 0, 0, [[hub-13,145,13],[hub-13,225,13],[hub-48,225,15],[hub-48,248,15]]);
  // The fifth port goes behind the rack to the computer, below the USB uplink.
  add('lan', 0, 5, [lanPorts[4], [lanPorts[4][0],-52,14], [-100,-52,9],
    [-100,186,4], [pc-78,186,4], [pc-78,34,8], [pc,34,8]]);
  return {hub, pc, ports, switchX, lanPorts, routes};
}
