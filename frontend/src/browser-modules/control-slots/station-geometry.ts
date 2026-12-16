// U4 uses millimetres, +Y toward the back of the desk, +Z up.
import * as T from 'three';
import {RoundedBoxGeometry} from 'three/examples/jsm/geometries/RoundedBoxGeometry.js';
import {lineColor, type LineKind, type Point3} from './station-plan';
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
  cv.width = 512;
  cv.height = Math.max(36, Math.round((512 * d) / w));
  const ctx = cv.getContext('2d')!;
  ctx.fillStyle = bg;
  ctx.fillRect(0, 0, 512, cv.height);
  ctx.fillStyle = fg;
  ctx.textAlign = 'center';
  ctx.textBaseline = 'middle';
  ctx.font = 'bold ' + Math.round(cv.height * 0.7) + 'px sans-serif';
  ctx.fillText(label, 256, cv.height * 0.55, 480);
  const map = new T.CanvasTexture(cv);
  map.colorSpace = T.SRGBColorSpace;
  const m = new T.Mesh(new T.PlaneGeometry(w, d), new T.MeshBasicMaterial({map}));
  m.name = label;
  m.position.copy(position(p));
  m.rotation.x = front ? 0 : -Math.PI / 2;
  parent.add(m);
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
  controller: 4,
  host: 4,
  hubPower: 4,
};
export function build(hardware: T.Group, plan: Plan) {
  disposeObjects(hardware);
  hardware.clear();
  const {hub, pc, ports, routes, switchX, lanPorts} = plan;
  // Proxies for the two jack footprints on PCB1. Confirm IN/OUT on the physical board.
  box(hardware, [-13, 71.5, 23], [10, 13, 10], dark, 1, 'PCB1-rear-jack');
  box(hardware, [13.5, 36.8, 23], [13, 10, 10], dark, 1, 'PCB1-side-jack');
  const sw = group(hardware, 'Ethernet-switch');
  box(sw, [switchX, 42, 14], [150, 84, 28], dark, 3);
  box(sw, [switchX, 43, 28], [147, 78, 1], metal, 1);
  textPlate(sw, 'LAN    /    8', [switchX, 51, 28.7], 82, 19, 'white', metal);
  for (const [i, [x, y, z]] of lanPorts.entries()) {
    box(sw, [x, y, z], [16.4, 2, 14], silver, 0.5);
    box(sw, [x, y - 1, z], [14, 1, 11], dark);
    textPlate(sw, String(i + 1), [x, 10, 28.7], 10, 9, 'white', metal);
    disk(sw, [x, 22, 29], 1.7, 1, i < 5 ? '#3feed0' : dark);
  }
  const supplyX = switchX - 72;
  box(sw, [supplyX, 164, 16], [42, 62, 32], metal, 4, 'Switch-adapter');
  textPlate(sw, 'LAN', [supplyX, 164, 32.3], 32, 14, 'white', metal);
  wire(
    sw,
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
    sw,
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
  box(sw, [-288, 391, 15], [24, 23, 25], dark, 4);
  const dock = group(hardware, 'Hub-10');
  box(dock, [hub, 35, 12], [60, 220, 24], metal, 4);
  box(dock, [hub, 35, 23.6], [57, 215, 1.1], dark, 1);
  for (let i = 0; i < 10; i++) {
    const [x, y] = ports[i];
    box(dock, [x, y, 24], [15, 7, 1], '#091620');
    box(dock, [x, y + 1, 24.6], [12, 2, 1], '#2974bf');
    disk(dock, [hub - 17, y, 25], 5.8, 3, '#142337');
    disk(dock, [hub - 17, y, 26.7], 4.5, 0.8, metal);
    disk(dock, [hub - 6, y, 24.5], 1.5, 1, i < 9 ? '#5ff3ba' : '#57697a');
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
    const x = -225 + i * 62;
    const brick = group(hardware, 'Supply-' + (i + 1), 'supply', i + 1);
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
  for (let i = 0; i < 4; i++) box(hardware, [-225 + i * 62, 391, 15], [24, 23, 25], dark, 4);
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
    const c = lineColor[r.kind],
      g = group(hardware, r.kind + '-' + r.layer, r.kind, r.layer);
    wire(g, r.points, diameters[r.kind] / 2, c, 'Lead');
    const [x, y, z] = r.points[0];
    if (r.kind === 'lan') {
      const [lx, ly, lz] = lanPorts[r.port - 1];
      box(g, [lx, ly - 15, lz], [13, 29, 11], c, 1.6);
      if (r.layer) box(g, [x, y - 15, z], [13, 29, 11], c, 1.6);
      else box(g, [pc - 15, 34, 8], [30, 13, 11], c, 1.6);
    } else if (r.port) {
      const [px, py] = ports[r.port - 1];
      box(g, [px, py, 37], [15, 9, 26], c, 1.5);
      box(g, [px, py, 52], [7, 7, 7], dark, 1);
      if (r.kind === 'uart') textPlate(g, 'TTL', [px, py - 4.6, 38], 13, 8, 'white', c, true);
    }
    if (r.kind === 'usb') box(g, [x, y - 12, z], [6, 24, 10], c, 1.5);
    if (r.kind === 'power') {
      if (r.layer === 2) {
        box(g, [x, y - 11, z], [11, 22, 11], c, 3);
        box(g, [29, 36.8, 23], [18, 10, 10], c, 2, 'slot0-DC-OUT');
      } else box(g, [x, y + 4, z], [10, 11, 6], c, 1);
    }
    if (r.kind === 'dcIn') box(g, [-13, 87, 23], [10, 18, 10], c, 2, 'slot0-DC-IN');
    if (r.kind === 'controller') box(g, [x, y + 9, z], [12, 18, 7], c, 1.5);
    if (r.kind === 'host') box(g, [pc - 12, 87, 12], [24, 15, 8], c, 1.5);
    if (['host', 'hubPower'].includes(r.kind)) box(g, [x, y + 10, z], [10, 20, 9], c, 2);
  });
}
// Stable mesh IDs in the U4 export. Remove original leads before drawing the measured routes.
const oldLeads = [
  46, 91, 118, 48, 49, 50, 51, 52, 53, 66, 67, 68, 69, 70, 71, 93, 94, 95, 96, 97, 98, 120, 121, 122, 123, 124, 125,
];

export function prepareRack(root: T.Group) {
  root.scale.setScalar(1000);
  const remove: T.Mesh[] = [];
  root.traverse((m) => {
    if (!(m instanceof T.Mesh)) return;
    const node = m.parent!;
    const id = Number(node.name.split('_').pop());
    if (oldLeads.includes(id)) {
      remove.push(m);
      return;
    }
    if (!m.geometry.attributes.normal) m.geometry.computeVertexNormals();
    const color = m.geometry.attributes.color;
    if (color)
      for (let i = 0; i < color.count; i++) {
        const c = new T.Color().fromBufferAttribute(color, i).convertSRGBToLinear();
        color.setXYZ(i, c.r, c.g, c.b);
      }
    m.material = new T.MeshStandardMaterial({vertexColors: !!color, side: T.DoubleSide, roughness: 0.78});
    if ([44, 45, 56, 64, 74, 89, 90, 101, 116, 117, 128].includes(id)) {
      m.material.vertexColors = false;
      m.material.color.set('#ed9c18');
    } else if ([32, 77, 104].includes(id)) {
      m.material.vertexColors = false;
      m.material.color.set('#4e6274');
    } else if ([30, 57, 75, 102].includes(id) && color) {
      const c = new T.Color();
      for (let i = 0; i < color.count; i++) {
        c.fromBufferAttribute(color, i);
        c.set(
          c.r > c.b && c.r > c.g ? '#f58923' : c.g > c.b ? '#13af99' : id === 57 || c.r > c.g ? '#9669c7' : '#2882bd',
        );
        color.setXYZ(i, c.r, c.g, c.b);
      }
    }
    if ([56, 74, 101, 128].includes(id)) m.userData = {kind: 'control', layer: [56, 74, 101, 128].indexOf(id) + 1};
  });
  remove.forEach((m) => m.removeFromParent());
}
