'use strict';

// A drawing predicts physical positions. Only the selected controller and a
// current device observation provide evidence of what is actually connected.
const assert = require('node:assert/strict');
const path = require('node:path');
const vm = require('node:vm');
const {buildSync} = require('../frontend/node_modules/esbuild');
const preact = require('../frontend/node_modules/preact');
const {outputFiles} = buildSync({
  stdin:{contents:`
    export * from './station-status';
    export * from './station-plan';
    export * from './station-markers';
    export * from './station-monitor';
    export {positions, ordered} from '../titanx-setup/slots';`,
    resolveDir:path.join(__dirname, '../frontend/src/browser-modules/control-slots')},
  bundle:true, format:'iife', globalName:'tools', write:false,
});
const {
  stationPlan, defaults, rackStatus, followController, jack, pcb1, markers, placeMarkers, StationMonitor, positions, ordered,
} = vm.runInNewContext(outputFiles[0].text + ';tools', {window:{preact}});
const array = value => JSON.parse(JSON.stringify(value));
const plan = stationPlan(defaults);
const a = {key:'a', connection_id:'ctlA', port:'COM1', slots:[0,1,2,3]};
const b = {...a, key:'b', connection_id:'ctlB', port:'COM2'};
const online = c => ({...c, controller:{provider:'example'}, alive:true});
const bindings = [{serial:'P',controller_key:'a',controller_current:true,slot:2},{serial:'C',controller_key:'a',controller_current:true,slot:0}];
const inventory = {serial_bindings:bindings,serial_controllers:[a]};
const pico = {key:'board',serial:'P',label:'Pico 3',alive:true,connection_id:'uart3',dev:'COM6',
  serial_health:{status:'error', reason:'timeout'},usb_wiring:{flash:{current:true,state:'verified',path:'1-3.2'}}};
const com = {key:'com',serial:'C',label:'CoM260',alive:true,connection_id:'uart2',dev:'COM4',
  usb_wiring:{flash:{state:'ambiguous'}}};
const base = {state:'ready', checked:101, inventory, devices:[online(a),pico,com]};
const read = (snapshot=base,key='',layout=plan) => rackStatus(layout,snapshot,key);
const rack = read();
assert.equal(rack.key,'a');
assert.deepEqual(array(rack.issues),[{layer:3,kind:'uart'},{layer:2,kind:'usb'}]);
assert.equal(rack.rows[2].uart.detail,'timeout');
assert.equal(rack.rows[2].usb.detail,'1-3.2');
assert.equal(rack.rows[1].control.tone,'bound');
assert.equal(rack.rows[0].control.tone,'idle');
const [uart,usb] = rack.issues;
assert.deepEqual(jack(plan,uart,true),plan.ports[5]);
assert.deepEqual(jack(plan,usb,true),plan.ports[2]);
assert.deepEqual(jack(plan,usb,false),plan.routes.find(r=>r.kind==='usb' && r.layer===2).points[0]);
assert.equal(jack(plan,uart,false)[0],44.91);
assert.deepEqual(jack(plan,{layer:2,kind:'control'},true),pcb1.slots[0]);
assert.deepEqual(jack(plan,{layer:0,kind:'controller'},true),plan.ports[8]);
const all = markers(plan,rack,uart,'rack');
assert.deepEqual(array(all.filter(m=>m.side==='right').map(m=>m.caption).sort()),['OTG 03','UART 06']);
assert.equal(markers(plan,rack,uart,'peer').length,1);
assert.deepEqual(markers(plan,rack,uart,'peer')[0].point,plan.ports[5]);
const moved = stationPlan({...defaults,bays:['Pico','Pico','empty','CoM260']});
const next = read(base,'a',moved);
assert.equal(next.rows[3].serial,'C');
assert.equal(next.rows[2].device,undefined);
assert.equal(next.rows[2].control.label,'空层有绑定');
assert.deepEqual(jack(moved,{layer:3,kind:'control'},false),pcb1.slots[2]);
assert.deepEqual(jack(moved,{layer:4,kind:'usb'},true),moved.ports[6]);
assert.equal(markers(moved,next,next.issues[0],'rack').some(m=>m.id==='bay3'),false);

// A saved mixed rack with Board0 at the bottom. Device discovery order,
// USB numbers and the order of the bindings are all independent of the bays.
{
  const layout = {...defaults, bays:['Pico','CoM260','Pico','K1 MUSE Pi Pro'], slot0:1};
  const drawn = stationPlan(layout);
  const boards = ['D','C','B','A'].map((serial, slot) => ({
    serial, key:serial, label:'Fixture '+serial, alive:true, connection_id:'uart'+slot, dev:'COM'+(9-slot),
  }));
  const serial_bindings = [1,0,3,2].map(slot => ({controller_key:'a',controller_current:true,slot,serial:boards[slot].serial}));
  const current = {...inventory, serial_bindings};
  const devices = [...boards].reverse();
  const live = read({...base,inventory:current,devices:[online(a),...devices]},'a',drawn);
  assert.deepEqual(array(live.rows.map(r => [r.bay.layer,r.bay.slot,r.bay.board,r.serial])), [
    [1,0,'Pico','D'], [2,1,'CoM260','C'], [3,2,'Pico','B'], [4,3,'K1 MUSE Pi Pro','A'],
  ]);
  const pins = markers(drawn,live,{layer:4,kind:'uart'},'rack').filter(m => m.side === 'left');
  assert.deepEqual(array(pins.map(m => [m.id,m.caption])), [
    ['bay4','Fixture A'], ['bay3','Fixture B'], ['bay2','Fixture C'], ['bay1','Fixture D'],
  ]);
  const hints = positions(current,layout);
  const candidates = devices.map(b => ({...b,position:hints.get(b.serial)}));
  assert.deepEqual(Array.from(ordered(candidates,'layer'),b => b.serial),boards.map(b => b.serial));
}

const row = data => read({...base,devices:[online(a),{...pico,...data}]}).rows[2];
for (const state of ['loading','stale','degraded','unsupported','denied']) {
  const lost = read({state},'a');
  assert.ok(lost.message);
  assert.equal(lost.issues.length,0);
  assert.ok(lost.rows.every(r=>!r.device && !r.serial && r.uart.tone==='idle'));
}
assert.equal(read({...base,inventory:{}}).issues.length,0);
assert.equal(read({...base,devices:[online({...a,connection_id:'new'}),pico]}).rows[2].serial,undefined);
const absent = read({...base,inventory:{...inventory,serial_controllers:[]},devices:[pico]});
assert.deepEqual(array(absent.issues),[{kind:'controller',layer:0}]);
assert.equal(absent.rows[2].device,undefined);
assert.equal(read({...base,inventory:{...inventory,serial_controllers:[a,a]}}).rows[2].device,undefined);
const pair = {...base,inventory:{serial_bindings:[...bindings,{controller_key:'b',controller_current:true,slot:2,serial:'OTHER'}],
  serial_controllers:[a,b]},devices:[...base.devices,online(b),{...pico,serial:'OTHER',key:'other',connection_id:'uart4'}]};
assert.equal(read(pair).key,'');
assert.equal(read(pair).issues.length,0);
assert.equal(read(pair,'a').rows[2].serial,'P');
assert.equal(read(pair,'b').rows[2].serial,'OTHER');
assert.ok(!read(pair,'removed').rows.some(r=>r.device));
for (const controller_current of [false,undefined]) {
  const cached = read({...base,inventory:{...inventory,serial_bindings:bindings.map(row=>({...row,controller_current}))}});
  assert.ok(cached.rows.every(r=>!r.device && !r.serial));
  assert.equal(cached.rows[2].control.tone,controller_current===false?'warn':'idle');
  assert.equal(cached.issues.some(p=>p.kind==='uart' || p.kind==='usb'),false);
}
const identified = (c,id) => ({...online(c),controller:{provider:'example',controller_identity:id}});
const original = followController({...base,devices:[identified(a,'one'),pico]},{key:''});
assert.deepEqual(array(original),{key:'a',identity:'one'});
const swapped = {...base,devices:[identified(a,'two'),pico]};
const reselect = followController(swapped,original);
assert.equal(reselect.key,'');
assert.equal(rackStatus(plan,swapped,reselect.key,reselect.identity).message,'请重新选择控制器');
assert.equal(rackStatus(plan,swapped,'a','one').rows[2].device,undefined);
assert.equal(followController(swapped,{key:'a'}).identity,'two');
const relocated = {...pair,devices:[identified(a,'two'),identified(b,'one'),pico]};
assert.deepEqual(array(followController(relocated,original)),{key:'b',identity:'one'});
assert.equal(followController({...pair,devices:[identified(a,'one'),identified(b,'one')]},original).key,'');
assert.equal(followController({state:'stale'},original),original);
const duplicate = item => read({...base,inventory:{...inventory,serial_bindings:[...bindings,item]}},'a').rows[2];
for (const item of [{...bindings[0],serial:'OTHER'},{...bindings[0],controller_key:'b'}]) {
  assert.equal(duplicate(item).control.label,'绑定冲突');
  assert.equal(duplicate(item).device,undefined);
}
assert.equal(read({...base, devices:[...base.devices,{...pico,key:'other'}]}).rows[2].control.label,'身份冲突');
for (const fields of [{identity_error:'invalid'},{state:'pending'},{info:{identity_status:'provisional'}},
  {needs_provisioning:true},{reported_serial:'OTHER'},{info:{serial:'OTHER'}}]) {
  assert.equal(row(fields).control.label,'身份待核对');
  assert.equal(row(fields).device,undefined);
}
assert.equal(row({reported_serial:'factory-id',info:{serial:'P',identity_status:'confirmed'}}).serial,'P');
assert.equal(row({management_mode:'port'}).device,undefined);
assert.equal(row({capture_paused:true}).uart.tone,'idle');
assert.equal(row({alive:false,last_dev:'COM6'}).uart.tone,'warn');
assert.equal(row({alive:false}).uart.tone,'idle');
assert.equal(row({serial_conflict:{kind:'reader'}}).uart.label,'串口占用冲突');
assert.equal(row({serial_health:{no_rx_since:11}}).uart.tone,'warn');
assert.equal(row({serial_health:{status:'ok'}}).uart.tone,'good');
assert.equal(row({connection_id:''}).uart.tone,'idle');
// Temporarily mismatched snapshots must not attribute the previous attachment's
// readings to a cable that just moved or disappeared.
for (const uart of ['','COM7']) {
  const changing = read({...base, inventory:{...inventory, boards:[{serial:'P',uart}]}});
  assert.equal(changing.rows[2].control.label,'等待同步');
  assert.equal(changing.rows[2].device,undefined);
}
const disconnected = read({...base,inventory:{...inventory,boards:[{serial:'P',uart:''}]},
  devices:[online(a),{...pico,alive:false,last_dev:'COM6'}]});
assert.equal(disconnected.rows[2].uart.label,'串口离线');
for (const state of ['last_verified','unverified','unknown','verified']) {
  assert.equal(row({usb_wiring:{flash:{state,current:false,path:'stale'}}}).usb.tone,'idle');
}
assert.equal(row({usb_wiring:{adb:{current:true,state:'verified',path:'1-4'}}}).usb.tone,'idle');
const ref = '@port:'+'1'.repeat(24);
const port = {key:'ref',connection_id:'live',port_ref:ref,label:'COM7'};
const fixed = {...base,inventory:{...inventory,managed_ports:[port],serial_bindings:[{...bindings[0],serial:ref}]}};
const byPort = connection_id => read({...fixed,devices:[...base.devices,
  {...pico,serial:'',key:'ref',management_mode:'port',connection_id}]}).rows[2];
assert.equal(byPort('live').serial,undefined);
assert.equal(byPort('live').control.label,'接口绑定');
assert.equal(byPort('live').usb.tone,'idle');
assert.equal(byPort('replaced').device,undefined);

// Every label on a given edge remains distinct even if projected onto the same Y.
const pins = Array.from({length:12},(_,i)=>({side:i<4?'left':'right',point:[40+i,98,0]}));
const buttons = pins.map(()=>({style:{},offsetWidth:84}));
const nodes = buttons.map(button=>({querySelector:s=>s==='button'?button:{setAttribute(){}}}));
placeMarkers({clientWidth:270,clientHeight:288,querySelectorAll:()=>nodes},pins,p=>p);
const ys = buttons.slice(4).map(b=>Number(b.style.transform.match(/px,([\d.]+)px/)[1]));
assert.ok(ys.every((y,i)=>y>=20 && y<=268 && (!i || y-ys[i-1]>=30)));

// The server clock, not the browser clock, dates an observation. A running OS
// and a failed cable can coexist. Never promote cached addresses or UART handles.
const up = {name:'end0',state:'up',speed_mbps:1000};
const down = {name:'eth1',state:'down'};
const runtime = {source:'adb',sampled_at:100,ethernet:[down]};
const live = {serial_health:{status:'pending'},usb_wiring:{},runtime_observation:runtime};
const check = (fields={}, choices, at=110) => rackStatus(plan,{...base,serverTime:at,
  devices:[online(a),{...pico,...live,...fields}]},'a',undefined,choices);
const signal = (...args) => check(...args).rows[2];
const lan = {layer:3,kind:'lan'};
assert.equal(signal().activity.label,'运行中');
assert.equal(signal().lan.tone,'bad');
assert.deepEqual(array(check().issues),[lan]);
assert.deepEqual(jack(plan,lan,true),plan.lanPorts[2]);
assert.deepEqual(jack(plan,lan,false),plan.routes.find(r=>r.layer===3 && r.kind==='lan').points[0]);
assert.equal(markers(plan,check(),lan,'rack').find(m=>m.id==='bay3').activity.label,'运行中');
assert.equal(markers(plan,check(),lan,'rack').find(m=>m.id==='lan3').tone,'bad');
assert.equal(markers(plan,check(),lan,'peer')[0].point,plan.lanPorts[2]);
const sample = (...ethernet) => ({runtime_observation:{...runtime,ethernet}});
for (const source of ['adb','ssh','serial']) {
  const ok = signal({runtime_observation:{...runtime,source,ethernet:[up]}});
  assert.equal(ok.lan.label,'1 Gbps');
  assert.equal(ok.activity.tone,'good');
}
assert.equal(signal({serial_health:{status:'error'}}).lan.tone,'bad');
assert.equal(signal(sample({...up,speed_mbps:100})).lan.label,'100 Mbps');
assert.equal(signal(sample({...up,speed_mbps:-1})).lan.label,'链路接通');
assert.equal(signal(sample({...down,state:'disabled'})).lan.tone,'warn');
assert.equal(signal(sample({...down,state:'disabled'})).lan.label,'网口未启用');
assert.equal(signal(sample({...down,state:'invalid'})).lan.tone,'idle');
assert.equal(signal(sample({...down,name:'wlan0'})).lan.tone,'idle');
assert.equal(signal(sample(up,up)).lan.tone,'idle');
const pci = {...down,name:'enP2p1s0'};
const otherUp = {...pci,state:'up',speed_mbps:100};
for (const ports of [[up,pci],[pci,up],[down,up,{...pci,state:'disabled'}]]) {
  const observed = signal(sample(...ports)).lan;
  assert.equal(observed.label,'1 Gbps');
  assert.equal(observed.picked,'end0');
  assert.match(observed.detail,/^end0 · /);
}
for (const ports of [[up,otherUp],[pci,down],[up,{...pci,state:'unknown'}],[{...pci,state:'invalid'},up]]) {
  const observed = signal(sample(...ports)).lan;
  assert.equal(observed.label,'选择网口');
  assert.equal(observed.picked,undefined);
  assert.equal(observed.tone,'idle');
}
assert.equal(signal(sample({...up,speed_mbps:undefined},pci)).lan.label,'链路接通');
assert.equal(signal(sample(up,pci),undefined,191).lan.picked,undefined);
assert.equal(check(sample(up,down)).issues.length,0);
const pick = new Map([['uart3','eth1']]);
assert.equal(signal(sample(up,down),pick).lan.tone,'bad');
assert.equal(signal(sample(down,up),pick).lan.tone,'bad');
assert.equal(signal(sample(up),pick).lan.label,'网口已变化');
assert.equal(signal({...sample(up,down),connection_id:'replacement'},pick).lan.label,'1 Gbps');
assert.equal(signal(sample(up,down),new Map([['uart3','end0']])).lan.tone,'good');
assert.equal(signal({},undefined,190).lan.tone,'bad');
for (const result of [signal({},undefined,191),signal({},undefined,99),signal({capture_started:101}),
    signal({alive:false}),signal({connection_id:''}),signal({registry_degraded:true}), signal({flash_last_seen:105}),
    signal({identity_error:'unknown'}),signal({serial_health:{no_rx_since:90},runtime_observation:{...runtime,source:'serial'}})]) {
  assert.equal(result.activity.tone,'idle');
  assert.equal(result.lan.tone,'idle');
}
const missing = {runtime_observation:undefined};
// Exercise the inspector with a stream of synthetic observations. In automatic
// mode, a fresh link change must never leave behind a manual selection.
{
  let update;
  const monitor = new StationMonitor({plan,focus:3,selection:{rackPort:lan},
    watch:receive => { update = receive; }, preview:() => null});
  monitor.setState = patch => Object.assign(monitor.state,typeof patch === 'function' ? patch(monitor.state) : patch);
  monitor.componentDidMount();
  const push = fields => update({...base,serverTime:110,devices:[online(a),{...pico,...live,...fields}]});
  const findSelect = node => node?.props?.id === 'station-nic' ? node :
    preact.toChildArray(node?.props?.children).map(findSelect).find(Boolean);
  const select = () => findSelect(monitor.render(monitor.props,monitor.state));
  const options = () => preact.toChildArray(select().props.children);
  const change = value => select().props.onChange({currentTarget:{value}});
  push(sample(up,pci));
  assert.equal(select().props.value,'');
  assert.equal(options()[0].props.children.join(''),'自动 · end0');
  push(sample({...up,state:'down'},otherUp));
  assert.equal(options()[0].props.children.join(''),'自动 · enP2p1s0');
  change('end0');
  assert.equal(select().props.value,'end0');
  push(sample(otherUp));
  assert.equal(select().props.value,'end0');
  assert.ok(options().some(o => o.props.disabled && o.props.value === 'end0'));
  change('');
  assert.equal(select(),undefined);
  assert.equal(monitor.state.nics.size,0);
  push(sample(up,otherUp));
  assert.equal(options()[0].props.children.join(''),'选择网口');
  change(pci.name);
  push(missing);
  assert.equal(select(),undefined);
  push(sample(up,pci));
  assert.equal(select().props.value,pci.name);
  push({...sample(up,pci),serial:'replacement'});
  assert.equal(monitor.state.nics.size,0);
  push(sample(up,pci));
  change(pci.name);
  push({...sample(up,pci),connection_id:'next'});
  assert.equal(select().props.value,'');
  assert.equal(monitor.state.nics.size,0);
  monitor.componentWillUnmount();
}
for (const bit of [0,1]) {
  const historical = signal({...missing,b0:bit,b1:bit,b2:bit,b3:bit,alive:true,info:{ips:['eth0 192.0.2.11/24'],sshd:'active'},
    links:{ssh:{state:'observed'},adb:{state:'last_seen'}},system_usage:{sampled_at:109,cpu:67},
    usb_wiring:{adb:{state:'last_verified',path:'1-2',current:false}},last_rx:109,
    recent_output:[{at:108,text:'boot',archived:true}]});
  assert.equal(historical.lan.tone,'idle');
  assert.equal(historical.activity.tone,'idle');
}
const loader = signal({usb_wiring:{flash:{current:true,state:'verified',path:'1-2',mode:'bootrom'}}});
assert.equal(loader.activity.label,'下载模式');
assert.ok(loader.download);
assert.equal(loader.lan.tone,'idle');
assert.equal(signal({...missing,recent_output:[{at:106,text:'boot'}]}).activity.label,'串口有输出');
assert.equal(signal({...missing,recent_output:[{at:85,text:'boot'}]}).activity.tone,'idle');
assert.equal(signal({...missing,serial_health:{status:'ok',last_success:109}}).activity.label,'运行中');
assert.equal(signal({...missing,links:{ssh:{state:'connected'}}}).activity.label,'SSH 在线');
assert.equal(signal({...missing,usb_wiring:{adb:{current:true,state:'verified',path:'1-4'}}}).activity.label,'ADB 在线');
assert.equal(signal({...missing,links:{ssh:{state:'connected'}}}).lan.tone,'idle');
assert.equal(byPort('live').lan.tone,'idle');
assert.equal(signal({...missing,links:{adb:{state:'connected'}}}).activity.label,'ADB 在线');
const viaConsole = last_attempt => signal({runtime_observation:{...runtime,source:'serial'},
  serial_health:{status:'error',last_attempt}});
assert.equal(viaConsole(99).lan.tone,'bad');
assert.equal(viaConsole(103).lan.tone,'idle');
