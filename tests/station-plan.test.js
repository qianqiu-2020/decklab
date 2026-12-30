'use strict';

// Test the same TypeScript planner the estimator and the 3D guide use.
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const {buildSync} = require('../frontend/node_modules/esbuild');
const {outputFiles} = buildSync({
  stdin:{contents:"export * from './station-plan'; export {jack, portTitle} from './station-status';",
    resolveDir:path.join(__dirname, '../frontend/src/browser-modules/control-slots')},
  bundle:true, format:'iife', globalName:'planner', write:false,
});
const {stationPlan, defaults, cableList, pcb1, jack, portTitle} = vm.runInNewContext(outputFiles[0].text + ';planner');
const routes = options => JSON.parse(JSON.stringify(stationPlan({...defaults, ...options}).routes));
const rear = routes({});
const line = (kind, layer, all = rear) => all.find(row => row.kind === kind && row.layer === layer);
assert.equal(rear.length, 25);
assert.equal(new Set(rear.map(r => r.kind + r.layer)).size, rear.length);
assert.deepEqual(rear.filter(r => ['usb','uart','controller'].includes(r.kind)).map(r => r.port),
  [1,2,3,4,5,6,7,8,9]);
assert.deepEqual(line('controller', 0).points[0], [12.31,77.17,19.27]);
assert.deepEqual(rear.filter(r => r.kind === 'control').map(r => [r.port, r.points[0]]), [
  [3,[-9,.12,20.84]], [0,[9.28,.12,29.44]], [2,[-9,.12,29.44]], [1,[9.28,.12,20.84]],
]);

// The two mounting heights differ. ATX points down and its DC coupling exits
// at the front. The keys are on the cooler side, mirrored from the PCB photo.
for (const [layer,z] of [[1,58.41],[3,177.01],[4,244.41]]) {
  const atx = line('power',layer).points;
  assert.deepEqual(atx[0].slice(0,2),[43.9,28.88]);
  assert.ok(Math.abs(atx[0][2]-z) < .001 && atx[1][2] < z);
  const barrelHeight = {1:41,3:165,4:227}[layer];
  assert.equal(atx.find(p => p[1] < -13)[2],barrelHeight);
  const pads = line('control',layer).conductors;
  assert.deepEqual(pads.map(c => [c.color,c.pin,...c.points[0].slice(0,2)]),[
    ['red','FDL REC',32.42,94.35], ['white','FDL GND',35.42,94.35],
    ['green','RST RESET',29.42,94.35], ['black','RST GND',26.42,94.35],
  ]);
  assert.deepEqual(line('uart',layer).conductors.map(c => [c.pin,c.points[0][0]]),
    [['TX',47.45],['RX',44.91],['GND',42.37]]);
  const acrylic = [...defaults.acrylic];
  acrylic[layer-1] = !acrylic[layer-1];
  const alternate = routes({acrylic});
  assert.equal(line('power',layer,alternate).points.find(p => p[1] < -13)[2],barrelHeight);
  const dz = acrylic[layer-1] ? 5.4 : -5.4;
  const endpoints = plan => [
    ...['power','usb','lan'].map(kind => line(kind,layer,plan).points[0]),
    ...['uart','control'].flatMap(kind => line(kind,layer,plan).conductors.map(c => c.points[0])),
  ];
  const before = endpoints(rear);
  endpoints(alternate).forEach(([x,y,height],i) => {
    assert.deepEqual([x,y],before[i].slice(0,2));
    assert.ok(Math.abs(height-before[i][2]-dz) < .001);
  });
  assert.deepEqual(alternate.filter(r => r.layer !== layer),rear.filter(r => r.layer !== layer));
}
const contacts = kind => line(kind,2).conductors.map(c => [c.color,c.pin]);
assert.deepEqual(contacts('control'),[
  ['red','J14.3 FC_REC'], ['white','J14.4 GND'], ['green','J14.1 PWR_BTN'], ['black','J14.2 GND'],
]);
assert.deepEqual(contacts('uart'),[['black','J14.6 GND'],['white','J14.9 TX'],['green','J14.10 RX']]);
for (const contact of [...line('control',2).conductors, ...line('uart',2).conductors]) {
  const pin = Number(contact.pin.match(/J14\.(\d+)/)[1]);
  const [x,y,z] = contact.points[0];
  assert.ok(Math.abs(x-(-28.24+2.54*(pin-1))) < .001 && y === 91.1 && z === 124.94);
}
// At x=43.9 the first Pico barrel passes through y=-37 as the tray is pulled.
// A flat Board0 lead used to touch it after only 16 mm of travel.
const control = line('control',2).points;
const crossing = control.findIndex(([x]) => x > 43.9);
assert.ok(crossing > 0 && control[crossing-1][2] < 25 && control[crossing][2] < 25);
// The rear jack is always the input. Only bay 2 is supplied from the side jack.
for (const plan of [rear, routes({gap:60, switchGap:40, computer:120}), routes({acrylic:[false,false,true,false]})]) {
  assert.deepEqual(plan.filter(r => r.kind === 'dcIn').map(r => r.layer),[2]);
  assert.deepEqual(line('dcIn',2,plan).points.at(-1),[-12.92,78,22.7]);
  assert.deepEqual(line('power',2,plan).points[0],[-44,10.75,130.16]);
  assert.deepEqual(line('power',2,plan).points.at(-1),[20,36.75,22.7]);
  for (const row of plan) {
    assert.equal(row.needed,row.path+defaults.reserve);
    assert.ok(row.stock >= row.needed);
  }
}
assert.deepEqual([line('dcIn',2).needed,line('power',2).needed],[39,60]);
const mixed = routes({bays:['Pico','CoM260','Pico','K1 MUSE Pi Pro']});
assert.deepEqual(['usb','uart','control','lan'].map(kind => line(kind,4,mixed).needed),[103,56,94,74]);
assert.equal(line('usb',4,mixed).stock,150);

// No baked harness may reappear when the viewer hides a cable or pulls a bay.
const glb = fs.readFileSync(path.join(__dirname,'../static/wiring/u4-rack.glb'));
const model = JSON.parse(glb.subarray(20,20+glb.readUInt32LE(12)));
const names = model.nodes.map(n => n.name).filter(Boolean);
assert.equal(names.length,36);
assert.equal(model.scenes[model.scene].nodes.length,35);
assert.deepEqual(model.scenes[1].nodes.map(i => model.nodes[i].name),['muse-1']);
assert.deepEqual(names.filter(name => name.startsWith('tray-')).sort(),['tray-1','tray-2','tray-3','tray-4']);
for (const name of ['pcb1','arch-front']) assert.ok(names.includes(name),name);
assert.ok(names.every(name => !/plug|lead|cable|_rack_|_drawer_/i.test(name)));

// The mesh is quantized in rack mm before the named parent converts to metres.
// Check the installed heights too, so a stale model cannot pass by name alone.
function checkHeight(name, rail, bottom, top) {
  const parent = model.nodes.find(n => n.name === name);
  const {mesh, translation, scale} = model.nodes[parent.children[0]];
  const {POSITION} = model.meshes[mesh].primitives[0].attributes;
  const {min, max} = model.accessors[POSITION];
  const z = p => translation[2]+p[2]*scale[2]-rail;
  assert.ok(Math.abs(z(min)-bottom)<.05 && Math.abs(z(max)-top)<.05, name);
}
for (const [i,rail] of [43,105,167,229].entries()) checkHeight('tray-'+(i+1),rail,0,14.6);
checkHeight('pico-1',43,10.6,34.57);
checkHeight('com260-2',105,12.2,46.97);
checkHeight('pico-3',167,6.61,29.17);
checkHeight('pico-4',229,10.6,34.57);
// K1 keeps its original brass posts, nominally 6 mm below and 13 mm above.
checkHeight('muse-1',43,10.6,33.8);

// Each bay independently takes a Pico on posts, a Pico with acrylic,
// a CoM260, a K1 or no tray. Exercise automatic and pinned Board0 assignments.
const variants = ['empty','Pico','Pico','CoM260','K1 MUSE Pi Pro'];
for (let mask = 0; mask < variants.length**4; mask++) {
  const values = Array.from({length:4}, (_,i) => Math.floor(mask / variants.length**i) % variants.length);
  const bays = values.map(v => variants[v]);
  const acrylic = values.map(v => v === 2);
  for (const slot0 of [0,1,2,3,4]) {
    const plan = stationPlan({...defaults, bays, acrylic, slot0});
    const used = plan.boards.filter(b => b.board !== 'empty');
    const pinned = slot0 && bays[slot0-1] !== 'empty';
    const com = used.find(b => b.board === 'CoM260');
    const primary = pinned ? slot0 : bays[1] === 'CoM260' ? 2 : com?.layer ?? 2;
    const powered = bays[primary-1] === 'CoM260';
    // With Board0 on the bottom, each floor keeps its own socket even
    // across gaps and repeated board models. The demo harness is crossed.
    if (pinned && slot0 === 1) assert.deepEqual(Array.from(plan.boards, b => b.slot), [0,1,2,3]);
    assert.equal(new Set(used.map(b => b.slot)).size, used.length);
    assert.equal(plan.boards[primary-1].slot,0);
    const sharedUSB = used.filter(b => b.board === 'K1 MUSE Pi Pro').length;
    assert.equal(plan.routes.length, 4 + used.length * 5 + Number(powered) - sharedUSB);
    const dc = plan.routes.filter(r => r.kind === 'dcIn');
    assert.equal(dc.length, Number(powered));
    if (powered) {
      assert.equal(dc[0].layer, primary);
      assert.deepEqual(dc[0].points.at(-1), pcb1.dcIn);
    }
    const csv = cableList(plan).trim().split('\r\n');
    assert.equal(csv.length, plan.routes.length+1);
    for (const {board,rail,layer,slot,switched} of plan.boards) {
      const forBay = plan.routes.filter(r => r.layer === layer);
      // A saved binding on an empty bay must still locate a real PCB1 socket.
      assert.equal(portTitle({kind:'control',layer},plan),'Board'+slot);
      assert.deepEqual(jack(plan,{kind:'control',layer},true),pcb1.slots[slot]);
      if (board === 'empty') {
        assert.deepEqual(jack(plan,{kind:'control',layer},false),pcb1.slots[slot]);
        assert.equal(forBay.length, 0);
        assert.equal(csv.some(row => row.startsWith(layer+',')), false);
        continue;
      }
      const get = kind => line(kind,layer,forBay);
      assert.equal(get('usb').port,layer*2-1);
      assert.equal(get('uart').port,layer*2);
      for (const kind of ['usb','uart']) {
        const route = get(kind);
        assert.equal(portTitle({layer,kind},plan),(kind==='usb'?'OTG ':'UART ')+String(route.port).padStart(2,'0'));
        assert.deepEqual(jack(plan,{layer,kind},true),route.points.at(-1));
      }
      assert.deepEqual(jack(plan,{layer,kind:'usb'},false),get('usb').points[0]);
      assert.equal(get('lan').port,layer);
      assert.equal(portTitle({layer,kind:'lan'},plan),'LAN '+layer);
      assert.deepEqual(jack(plan,{layer,kind:'lan'},false),get('lan').points[0]);
      assert.deepEqual(jack(plan,{layer,kind:'lan'},true),get('lan').points.at(-1));
      assert.deepEqual(jack(plan,{layer,kind:'lan'},true),plan.lanPorts[layer-1]);
      assert.equal(get('control').port,slot);
      assert.deepEqual(get('control').points[0],pcb1.slots[slot]);
      const control = get('control').conductors;
      const uart = get('uart').conductors;
      assert.equal(switched,board === 'CoM260' && slot === 0);
      const cable = csv.find(row => row.startsWith(layer+','+board+',板控,PCB1 Board'+slot+','));
      assert.ok(cable);
      assert.doesNotMatch(csv.find(row => row.startsWith(layer+','+board+',日志串口,')), /母头|飞线/);
      if (board === 'CoM260') {
        assert.match(cable, slot === 0 ? /第 1 根 PWR_BTN → 绿线母头.*第 2 根 GND → 黑线母头/ :
          /第 5 根 SYS_RST → 绿线母头.*第 6 根 GND → 黑线母头/);
        assert.match(cable, /第 3 根 FC_REC → 红线母头.*第 4 根 GND → 白线母头/);
      } else {
        assert.match(cable, /按焊点认公头，飞线颜色不限/);
        const key = slot === 0 ? 'PWR' : 'RST';
        if (board === 'Pico') {
          assert.match(cable, /3 FDL 左脚 · GND → 白线母头.*4 FDL 右脚 · REC → 红线母头/);
          assert.ok(cable.includes(key+' 右脚 · GND → 黑线母头'));
        } else {
          assert.match(cable, /5 FDL 左脚 · 隔离触点 → 红线母头.*6 FDL 右脚 · 隔离触点 → 白线母头/);
          assert.ok(cable.includes(key+' 左脚 · GND → 黑线母头'));
        }
      }
      for (const r of forBay) {
        assert.ok(r.path > 0 && r.needed === r.path + defaults.reserve && r.stock >= r.needed);
      }
      if (board === 'K1 MUSE Pi Pro') {
        assert.equal(get('power'),undefined);
        assert.equal(get('dcIn'),undefined);
        assert.equal(get('usb').points[0].join(','),[-29.66,83.79,rail+19.8].join(','));
        assert.equal(get('lan').points[0].join(','),[-17.8,3.35,rail+25.4].join(','));
        const serial = jack(plan,{layer,kind:'uart'},false);
        assert.ok(Math.abs(serial[1]-79.014)<.001 && Math.abs(serial[2]-rail-25.5)<.001);
        const keys = jack(plan,{layer,kind:'control'},false);
        assert.ok(Math.abs(keys[1]-27.74)<.001 && Math.abs(keys[2]-rail-18.5)<.001);
        assert.equal(uart.map(c => c.pin).join('/'),'J24.6 GND/J24.8 DEBUG_TX/J24.10 DEBUG_RX');
        const log = csv.find(row => row.startsWith(layer+','+board+',日志串口,'));
        assert.match(log, /J24 外排从 USB-C 端第 3 根 GND.*第 4 根 DEBUG_TX.*第 5 根 DEBUG_RX/);
        assert.doesNotMatch(log, /J24\./);
        assert.equal(control.slice(0,2).map(c => c.pin).join('/'),'FDL 隔离触点/FDL 隔离触点');
        assert.notDeepEqual(control[0].points[0],control[1].points[0]);
        assert.equal(control[2].pin,slot === 0 ? 'PWR POWERKEY' : 'RST RESET');
        assert.ok(csv.some(row => row.startsWith(layer+','+board+',刷机及供电,') && row.includes('USB-C PD / OTG')));
        continue;
      }
      const power = get('power').points;
      if (switched) assert.deepEqual(power.at(-1),pcb1.dcOut);
      else assert.equal(power.at(-1)[1],206);
      if (board === 'CoM260') {
        assert.ok(Math.abs(power[0][2]-rail-25.16)<.001);
        assert.ok(Math.abs(get('usb').points[0][2]-rail-19.5)<.001);
        assert.ok(Math.abs(get('lan').points[0][2]-rail-25.4)<.001);
        assert.equal(uart[0].pin,slot === 0 ? 'J14.6 GND' : 'J14.2 GND');
        assert.equal(control[2].pin,slot === 0 ? 'J14.1 PWR_BTN' : 'J14.5 SYS_RST');
        const log = csv.find(row => row.startsWith(layer+','+board+',日志串口,'));
        assert.ok(log.includes('J14 从 PWR_BTN 起第 '+(slot === 0 ? 6 : 2)+' 根 GND'));
        assert.match(log, /第 9 根 TX.*第 10 根 RX/);
        assert.equal(new Set([...control,...uart].map(c => c.pin.split(' ')[0])).size,7);
        for (const c of [...control,...uart]) assert.ok(Math.abs(c.points[0][2]-rail-19.94)<.001);
      } else {
        assert.equal(power[0][0],43.9);
        assert.equal(control[2].pin,slot === 0 ? 'PWR POWERKEY' : 'RST RESET');
        assert.equal(control[3].points[0][0],slot === 0 ? 38.42 : 26.42);
        assert.ok(Math.abs(get('usb').points[0][2]-rail-(acrylic[layer-1] ? 23.2 : 17.8))<.001);
      }
    }
  }
}
