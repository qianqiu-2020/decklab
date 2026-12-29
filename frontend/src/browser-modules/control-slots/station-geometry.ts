// U4 uses millimetres, +Y toward the back of the desk, +Z up.
import * as T from 'three';
import {RoundedBoxGeometry} from 'three/examples/jsm/geometries/RoundedBoxGeometry.js';
import {rails, lineColor, musePiPro, pcb1, headerPosition, type BoardType, type LineKind, type Point3, type Route} from './station-plan';
import type {Plan} from './station-planner';

export const position = ([x, y, z]: Point3) => new T.Vector3(x, z, -y);

export function disposeObjects(root: T.Object3D) {
  root.traverse((mesh) => {
    if (!(mesh instanceof T.Mesh)) return;
    mesh.geometry.dispose();
    mesh.material.map?.dispose();
    mesh.material.dispose();
  });
}

const dark = '#27384a',
  metal = '#53677b',
  silver = '#a6b6c4';
function item(parent: T.Group, geo: T.BufferGeometry, p: Point3, c: string, name?: string) {
  const mesh = new T.Mesh(geo, new T.MeshStandardMaterial({color: c, roughness: 0.72}));
  mesh.name = name || 'Part';
  mesh.position.copy(position(p));
  parent.add(mesh);
  return mesh;
}
function box(parent: T.Group, p: Point3, [w, d, h]: Point3, c: string, r = 0, name?: string) {
  return item(parent, r ? new RoundedBoxGeometry(w, h, d, 2, r) : new T.BoxGeometry(w, h, d), p, c, name);
}
function disk(parent: T.Group, p: Point3, r: number, h: number, c: string) {
  return item(parent, new T.CylinderGeometry(r, r, h, 24), p, c);
}
function barrel(parent: T.Group, p: Point3, radius: number, depth: number, c: string, name: string) {
  const plug = disk(parent, p, radius, depth, c);
  plug.name = name;
  plug.rotation.x = Math.PI / 2;
}
function textPlate(
  parent: T.Group,
  label: string,
  p: Point3,
  w: number,
  d: number,
  fg: string,
  bg: string,
  front = false,
) {
  const cv = document.createElement('canvas');
  cv.width = w < 15 ? 192 : 512;
  cv.height = Math.max(36, Math.round((cv.width * d) / w));
  const ctx = cv.getContext('2d')!;
  ctx.fillStyle = bg;
  ctx.fillRect(0, 0, 512, cv.height);
  ctx.fillStyle = fg;
  ctx.textAlign = 'center';
  ctx.textBaseline = 'middle';
  ctx.font = 'bold ' + Math.round(cv.height * 0.7) + 'px sans-serif';
  ctx.fillText(label, cv.width / 2, cv.height * 0.54, cv.width * .94);
  const map = new T.CanvasTexture(cv);
  map.colorSpace = T.SRGBColorSpace;
  const m = new T.Mesh(new T.PlaneGeometry(w, d), new T.MeshBasicMaterial({map}));
  m.name = label;
  m.position.copy(position(p));
  m.rotation.x = front ? 0 : -Math.PI / 2;
  parent.add(m);
  return m;
}
function wire(parent: T.Group, points: Point3[], r: number, c: string, name: string) {
  const curve = new T.CurvePath<T.Vector3>();
  for (let i = 1; i < points.length; i++) curve.add(new T.LineCurve3(position(points[i - 1]), position(points[i])));
  return item(parent, new T.TubeGeometry(curve, Math.ceil(curve.getLength()), r, 10, false), [0, 0, 0], c, name);
}
function group(parent: T.Group, name: string, kind?: string, layer?: number) {
  const g = new T.Group();
  g.name = name;
  g.userData = {kind, layer};
  parent.add(g);
  return g;
}
const diameters: Record<LineKind, number> = {
  power: 4.8,
  dcIn: 4.8,
  lan: 5.6,
  usb: 4,
  uart: 2.7,
  control: 3.4,
  controller: 4,
  host: 4,
  hubPower: 4,
};
// Place mating connectors from the very same centre points as the leads.
const insulation = {red:'#e43b32', white:'#faf7ed', green:'#13ac72', black:'#19232c'};
function splitEnd(g: T.Group, r: Route) {
  for (const {color, pin, points} of r.conductors) {
    const [x, y, z] = points[0];
    // The J14 sockets belong to the ESP32 cable. Soldered board leads can be any color.
    const jacket = r.kind === 'uart' ? lineColor.uart : pin.startsWith('J14.') ? insulation[color] : '#8796a6';
    wire(g, points, .52, jacket, pin);
    if (pin.startsWith('J14.')) {
      box(g, [x, y+4.6, z], [2.3, 9.4, 2.4], dark, .24, pin+' sleeve');
      box(g, [x, y+8.8, z], [2.3, 1.1, 2.45], jacket, .18);
      textPlate(g, String(headerPosition(pin)), [x,y+4.5,z+1.22], 2.2, 3, 'white', dark).rotateZ(Math.PI);
    } else if (pin.startsWith('J24.')) {
      box(g, [x, y, z+.76], [2.4, 2.35, 8.3], dark, .22, pin+' sleeve');
      box(g, [x, y, z+4.25], [2.43, 2.38, 1], jacket, .15);
      // Mark positions beside the header so the vertical lead cannot hide them.
      textPlate(g, String(headerPosition(pin)), [x-6.8,y,z-7.15], 3, 2.2, 'white', dark);
    } else if (r.kind === 'uart') {
      box(g, [x, y, z-.9], [2.3, 2.4, 8.3], dark, .22, pin+' sleeve');
      box(g, [x, y, z-4.7], [2.3, 2.4, 1], jacket, .15);
    } else {
      // Soldered switch tails.
      disk(g, [x, y, z-.22], .77, 1.02, silver);
    }
  }
}

function dcPlug(g: T.Group, r: Route, c: string) {
  const [x, y, z] = r.points[r.points.length-1];
  const rear = r.kind === 'dcIn';
  const name = rear ? 'IN' : 'OUT';
  const p: Point3 = rear ? [x,y+9,z] : [x+9,y,z];
  box(g, p, rear ? [10,18,10] : [18,10,10], c, 2, 'slot0-DC-'+name);
  textPlate(g, name, [p[0],p[1],z+5.15], rear ? 8 : 12, 5, 'white', c);
}

// The two close-ups carry the same diagram number. Stay inside the existing
// 13 × 29 × 11 mm plug envelope used in the layout and removal checks.
function ethernetPlug(parent:T.Group, [x,y,z]:Point3, color:string, port:number) {
  box(parent,[x,y-5.5,z],[11.8,10,8.5],'#abc2cf',.65);
  box(parent,[x,y-7,z+4.6],[5.4,9,.85],silver,.35);
  box(parent,[x,y-15,z],[13,12,10.8],color,1.35);
  textPlate(parent,'LAN '+port,[x,y-15,z+5.5],11,5.7,'white',color);
  barrel(parent,[x,y-24,z],3.85,11,color,'RJ45-boot');
  for (const d of [21,23.3,25.6,27.9])
    barrel(parent,[x,y-d,z],4.55,.95,color,'RJ45-rib');
}

export function build(root: T.Group, plan: Plan, inspect = false) {
  disposeObjects(root);
  root.clear();
  const hardware = group(root, 'Desk');
  const {hub, pc, ports, routes, switchX, lanPorts, boards} = plan;
  const jacks = group(root, 'PCB1-jacks');
  const [rx, ry, rz] = pcb1.dcIn;
  const [sx, sy, sz] = pcb1.dcOut;
  box(jacks, [rx, ry-6.5, rz], [10, 13, 10], dark, 1, 'PCB1-rear-jack');
  box(jacks, [sx-6.5, sy, sz], [13, 10, 10], dark, 1, 'PCB1-side-jack');
  for (const [x,y,z] of pcb1.slots) {
    box(jacks, [x,y-.02,z], [12.5,.23,5.8], '#151f2d', .1, 'USB-A');
    box(jacks, [x,y-.17,z+.86], [10.9,.2,1.6], metal, .08);
  }
  const sw = group(hardware, 'Ethernet-switch');
  box(sw, [switchX, 42, 14], [150, 84, 28], dark, 3);
  box(sw, [switchX, 43, 28], [147, 78, 1], metal, 1);
  textPlate(sw, 'LAN    /    8', [switchX, 51, 28.7], 82, 19, 'white', metal);
  for (const [i, [x, y, z]] of lanPorts.entries()) {
    box(sw, [x, y, z], [16.4, 2, 14], silver, 0.5);
    box(sw, [x, y - 1, z], [14, 1, 11], dark);
    textPlate(sw, String(i + 1), [x, 10, 28.7], 10, 9, 'white', metal);
    disk(sw, [x, 22, 29], 1.7, 1, !inspect && (i === 4 || (i < 4 && boards[i].board !== 'empty')) ? '#3feed0' : dark);
  }
  const supply = group(sw, 'Switch-supply');
  supply.visible = !inspect;
  const supplyX = switchX - 72;
  box(supply, [supplyX, 164, 16], [42, 62, 32], metal, 4, 'Switch-adapter');
  textPlate(supply, 'LAN', [supplyX, 164, 32.3], 32, 14, 'white', metal);
  wire(
    supply,
    [
      [switchX - 44, 84, 14],
      [switchX - 44, 109, 14],
      [supplyX, 116, 14],
      [supplyX, 133, 14],
    ],
    2,
    metal,
    'Switch-DC',
  );
  wire(
    supply,
    [
      [supplyX, 195, 15],
      [supplyX - 27, 200, 14],
      [supplyX - 27, 352, 12],
      [-288, 371, 12],
      [-288, 390, 15],
    ],
    2.5,
    metal,
    'Switch-AC',
  );
  box(supply, [-288, 391, 15], [24, 23, 25], dark, 4);
  const dock = group(hardware, 'Hub-10');
  box(dock, [hub, 35, 12], [60, 220, 24], metal, 4);
  box(dock, [hub, 35, 23.6], [57, 215, 1.1], dark, 1);
  for (let i = 0; i < 10; i++) {
    const [x, y] = ports[i];
    box(dock, [x, y, 24], [15, 7, 1], '#091620');
    box(dock, [x, y + 1, 24.6], [12, 2, 1], '#2974bf');
    disk(dock, [hub - 17, y, 25], 5.8, 3, '#142337');
    disk(dock, [hub - 17, y, 26.7], 4.5, 0.8, metal);
    // The drawing can indicate planned occupancy. We cannot read the hub LEDs.
    const planned = i === 8 || (i < 8 && boards[Math.floor(i/2)].board !== 'empty');
    disk(dock, [hub - 6, y, 24.5], 1.5, 1, !inspect && planned ? '#5ff3ba' : '#57697a');
    textPlate(dock, String(i + 1).padStart(2, '0'), [x, y - 7, 24.5], 11, 6, 'white', dark);
  }
  textPlate(dock, 'USB   /   10', [hub, 132, 24.6], 36, 8, 'white', dark);
  const lap = group(hardware, 'Computer');
  const cx = pc + 150;
  box(lap, [cx, 45, 7], [300, 206, 14], silver, 5);
  box(lap, [cx, 82, 14], [272, 104, 2], metal, 2);
  for (let i = 0; i < 6; i++)
    for (let k = 0; k < 15; k++) {
      if (i === 5 && k >= 3 && k < 10) continue;
      box(lap, [cx + 17.6 * (k - 7), 124 - i * 16, 16], [15, 13, 3], dark, 1);
    }
  box(lap, [cx - 17, 124 - 5 * 16, 16.1], [119, 13, 3], dark, 1);
  box(lap, [cx, -9, 14], [112, 65, 1], metal, 1);
  box(lap, [cx, -9, 14.6], [110, 63, 1], silver, 1);
  box(lap, [cx, 146, 111], [300, 10, 202], dark, 4);
  box(lap, [cx, 140.5, 111], [282, 1, 183], '#10304a');
  textPlate(lap, 'DeckLab', [cx, 139, 142], 159, 43, '#f9ffff', '#10304a', true);
  for (let i = 0; i < 4; i++) {
    box(lap, [cx - 90, 139, 103 - 14 * i], [9, 1, 8], '#4adfb9');
    box(lap, [cx + 10, 139, 103 - 14 * i], [169, 1, 4], ['#47abff', '#49ddbe', '#47abff', '#47abff'][i]);
  }
  for (let i = 0; i < 4; i++) {
    if (boards[i].board === 'empty' || boards[i].board === musePiPro) continue;
    const x = -225 + i * 62;
    const brick = group(hardware, 'Supply-' + (i + 1), 'supply', i + 1);
    box(brick, [x, 391, 15], [24, 23, 25], dark, 4);
    box(brick, [x, 272, 16], [54, 120, 32], dark, 5);
    box(brick, [x, 272, 17], [54.3, 119, 1.6], metal);
    textPlate(brick, 'DC ' + (i + 1), [x, 267, 32.3], 43, 21, '#ffffff', dark);
    textPlate(brick, '12V   6A', [x, 236, 32.3], 40, 11, '#bcd5e0', dark);
    box(brick, [x, 210, 17], [8, 13, 8], dark, 2);
    box(brick, [x, 337, 16], [15, 18, 12], dark, 2);
    wire(
      brick,
      [
        [x, 345, 16],
        [x, 373, 12],
        [x, 387, 12],
      ],
      3,
      dark,
      'AC',
    );
  }
  box(hardware, [-128, 403, 12], [390, 35, 24], '#d2dce3', 6, 'AC-strip');
  box(hardware, [hub - 48, 284, 15], [44, 72, 30], metal, 4, 'Hub-adapter');
  textPlate(hardware, 'HUB', [hub - 48, 284, 30.5], 39, 14, 'white', metal);
  wire(
    hardware,
    [
      [hub - 48, 320, 15],
      [hub - 48, 351, 12],
      [hub - 62, 362, 12],
      [39, 362, 12],
      [39, 391, 15],
    ],
    2.5,
    metal,
    'Hub-AC',
  );
  box(hardware, [39, 391, 15], [24, 23, 25], dark, 4);
  routes.forEach((r) => {
    const bay = boards[r.layer-1];
    const pico = bay?.board === 'Pico';
    const muse = bay?.board === musePiPro;
    const c = lineColor[r.kind],
      g = group(root, r.kind + '-' + r.layer, r.kind, r.layer);
    const [x, y, z] = r.points[0];
    const device = group(g, 'Board-end');
    const controller = group(g, 'PCB1-end');
    const desktop = group(g, 'Desk-end');
    let jacket = r.points;
    if (r.kind === 'power' && pico) {
      // Keep two conductors visible between the keyed ATX plug and the DC
      // coupling. Both use the supply colour. The model encodes no polarity.
      const split = r.points.findIndex(point => point[1] < -13);
      const low = r.points[split][2];
      const coupling: Point3 = [x,-13,low];
      for (const side of [-1,1]) {
        const cores = r.points.slice(0,split).filter(point => point[1] > -5)
          .map(([a,b,h]): Point3 => [a+side*2.1,b,h]);
        wire(device, [...cores,[x+side*1.7,-11,low]], 1.08, c, 'ATX-core');
      }
      jacket = [coupling,...r.points.slice(split)];
      box(device, [x,y,z-5.4], [9.7,5.8,10.8], '#f4f2ea', .65, 'ATX-2P');
      box(device, [x,y,z-9.9], [9.8,5.9,1.8], c, .32);
      barrel(device, coupling, 5, 16, dark, 'DC-ATX');
      barrel(device, [x,-27,low], 4.9, 12, c, 'DC-plug');
    }
    wire(g, jacket, diameters[r.kind] / 2, c, 'Lead');
    splitEnd(device, r);
    if (r.conductors.length) {
      const join = r.kind === 'control' ? r.points[r.points.length-1] : r.points[0];
      item(device, new T.SphereGeometry(diameters[r.kind]/2, 12, 8), join, c, 'Sleeve');
    }
    if (r.kind === 'control') {
      box(controller, [x,y-11,z], [15.4,22,7.4], c, 1.1, 'Board'+r.port);
      textPlate(controller, String(r.port), [x-Math.sign(x)*4.55,y-22.04,z], 4.9, 5.6, 'white', c, true);
      if (pico || muse) {
        // Only the short soldered tail moves with the tray.
        const [cx, cy, cz] = r.points[r.points.length-1];
        box(device, [cx,cy-2.5,cz], [11.4,5,4.8], dark, .45, 'Pigtail');
        box(device, [cx,cy+2.5,cz], [11.4,5,4.8], metal, .45, 'Fixed-half');
        const key = r.port === 0 ? 'PWR' : 'RST';
        if (muse) {
          textPlate(device, 'FDL', [25.25,23.6,cz-8.5], 3.2, 1.9, 'white', '#155d4b');
          textPlate(device, key, [r.port === 0 ? 18.53 : 21.88,23.6,cz-8.5], 3.2, 1.9, 'white', '#155d4b');
        } else {
          textPlate(device, 'FDL', [33.92,91,cz-.82], 5.3, 2.5, 'white', '#155d4b');
          textPlate(device, key, [r.port === 0 ? 39.92 : 27.92,91,cz-.82], 5.3, 2.5, 'white', '#155d4b');
        }
      }
    } else if (r.kind === 'lan') {
      const [lx, ly, lz] = lanPorts[r.port - 1];
      if (inspect && r.layer) {
        ethernetPlug(desktop,[lx,ly,lz],c,r.port);
        // Isolate the plug before the vertical run passes in front of the numbers.
        barrel(desktop,[lx,ly-32,lz],diameters.lan/2,9,c,'RJ45-tail');
        ethernetPlug(device,[x,y,z],c,r.port);
      } else {
        box(desktop, [lx, ly - 15, lz], [13, 29, 11], c, 1.6);
        if (r.layer) box(device, [x, y - 15, z], [13, 29, 11], c, 1.6);
        else box(desktop, [pc - 15, 34, 8], [30, 13, 11], c, 1.6);
      }
    } else if (r.kind === 'uart' || r.kind === 'usb' || r.kind === 'controller') {
      const [px, py] = ports[r.port - 1];
      box(desktop, [px, py, 37], [15, 9, 26], c, 1.5);
      box(desktop, [px, py, 52], [7, 7, 7], dark, 1);
      if (r.kind === 'uart') textPlate(desktop, 'TTL', [px, py - 4.6, 38], 13, 8, 'white', c, true);
    }
    if (r.kind === 'usb') {
      if (muse) {
        box(device,[x-12,y,z],[24,10,6],c,1.5,'PD-OTG');
        textPlate(device,'PD / OTG',[x-12,y,z+3.1],19,5,'white',c);
      } else box(device, [x,y-12,z], pico ? [6,24,10] : [10,24,6], c, 1.5, 'OTG');
    }
    if (r.kind === 'power' && !pico) {
      barrel(device, [x,y-11,z], 5.3, 22, c, 'CoM260-DC');
      if (bay.switched) dcPlug(controller, r, c);
    }
    if (r.kind === 'dcIn') dcPlug(controller, r, c);
    if (r.kind === 'controller') box(controller, [x,y+9,z], [11,18,5.8], c, 1.5, 'PCB1-USB');
    if (r.kind === 'host') box(g, [pc - 12, 87, 12], [24, 15, 8], c, 1.5);
    if (['host', 'hubPower'].includes(r.kind)) box(g, [x, y + 10, z], [10, 20, 9], c, 2);
  });
}
// The same deflection used in the CAD drawer clearance check. The left button
// moves towards the tray while the root of the beam stays put. Do this in mm
// because gltfpack quantizes and rescales every mesh.
function addButtonMotion(mesh: T.Mesh) {
  const pos = mesh.geometry.getAttribute('position');
  const delta = new Float32Array(pos.count*3);
  const localX = new T.Vector3(1,0,0).applyMatrix3(new T.Matrix3().setFromMatrix4(mesh.matrixWorld).invert());
  const p = new T.Vector3();
  for (let i = 0; i < pos.count; i++) {
    p.fromBufferAttribute(pos,i).applyMatrix4(mesh.matrixWorld);
    if (p.x >= -62.49 || -p.z >= 55) continue;
    const travel = 5 * Math.min((55+p.z)/64,1.1)**1.45;
    p.copy(localX).multiplyScalar(travel).toArray(delta,3*i);
  }
  mesh.geometry.morphTargetsRelative = true;
  mesh.geometry.morphAttributes.position = [new T.BufferAttribute(delta,3)];
  mesh.updateMorphTargets();
}

// Each layer already has its own universal tray. Only the boards and their
// attached parts need alternatives. Parent transforms use metres.
function addBayOptions(root: T.Group) {
  const add = (part: string, source: number, index: number, board: BoardType, acrylic?: boolean) => {
    const original = root.getObjectByName(part+'-'+(source+1))!;
    const group = source === index ? original : original.clone();
    if (group !== original) {
      group.name += '-in-'+(index+1);
      group.position.y += (rails[index]-rails[source])/1000;
      root.add(group);
    }
    group.traverse(m => {
      if (m instanceof T.Mesh) Object.assign(m.userData, {board, acrylic, layer:index+1});
    });
  };
  rails.forEach((_,i) => {
    add('muse',0,i,musePiPro);
    add('com260',1,i,'CoM260');
    for (const part of ['pico','cooler','drive','module']) {
      add(part,i === 3 ? 3 : 0,i,'Pico',true);
      add(part,2,i,'Pico',false);
    }
  });
}

// The compact GLB contains hardware only. Named parts survive meshopt packing.
export function prepareRack(root: T.Group) {
  root.scale.setScalar(1000);
  root.updateMatrixWorld(true);
  if (!root.getObjectByName('pcb1')) throw new Error('Incompatible U4 rack model');
  root.traverse((m) => {
    if (!(m instanceof T.Mesh)) return;
    const [part, index] = m.parent!.name.split('-');
    m.userData = {part, layer:Number(index) || 0, rest:m.parent!.position.z};
    if (part === 'tray') addButtonMotion(m);
    if (!m.geometry.attributes.normal) m.geometry.computeVertexNormals();
    const color = m.geometry.attributes.color;
    if (color) {
      const c = new T.Color();
      for (let i = 0; i < color.count; i++) {
        c.fromBufferAttribute(color, i).convertSRGBToLinear();
        if (part === 'tray') {
          c.set(c.r > c.b && c.r > c.g ? '#f58923' : c.g > c.b ? '#13af99' : '#2882bd');
        }
        color.setXYZ(i, c.r, c.g, c.b);
      }
    }
    m.material.dispose();
    m.material = new T.MeshStandardMaterial({
      vertexColors: !!color && part !== 'cooler', side:T.DoubleSide, roughness:.78,
      color:part === 'cooler' ? '#4e6274' : '#ffffff',
    });
  });
  addBayOptions(root);
}
