'use strict';

const assert = require('node:assert/strict');

const uart = {key:'demo-k3', label:'Fixture Pico', serial:'DEMO-002', kind:'serial', state:'identified'};
const adb = {key:uart.key, label:uart.label, serial:uart.serial, kind:'adb', state:'verified'};
function usb(path, product, speed_mbps, extra = {}) {
  return {path, product, speed_mbps, device_number:7, drivers:[], children:[], bindings:[], ...extra};
}
function hub(path, speed, children, ports = 4) {
  return usb(path, 'Fixture hub', speed, {children, hub_ports:ports});
}

const linux = {
  available:true, platform:'linux',
  buses:[
    {bus:2, speed_mbps:480, hub_ports:8, children:[
      hub('2-3', 480, [
        usb('2-3.1', 'FTDI', 12, {bindings:[{...uart, device:'/dev/ttyUSB1'}]}),
        usb('2-3.3', 'Fixture storage', 480),
        hub('2-3.4', 480, [], 2),
      ]),
      usb('2-7', 'Unmanaged disk', 480, {drivers:['uas']}),
    ]},
    {bus:3, speed_mbps:5000, hub_ports:8, children:[
      hub('3-4', 5000, [
        usb('3-4.2', 'Fixture ADB', 5000, {bindings:[adb], instance:'fixture-adb-instance'}),
        hub('3-4.4', 5000, [usb('3-4.4.1', 'Fixture camera', 5000)], 2),
      ]),
    ]},
  ],
  physical:[{kind:'hub', connector:'fixture-c', paths:['2-3','3-4'], downstream_ports:5,
    slots:[['1','2-3.1'], ['2','3-4.2'], ['3','2-3.3'], ['4.1','3-4.4.1'], ['4.2','']]
      .map(([port,device_path]) => ({port, paths:['2-3.'+port,'3-4.'+port], device_path}))}],
  port_protocols:{'2-3.3':480, '3-4.3':5000, '3-4.4.2':5000},
  recorded:[
    {key:'old-board', label:'Historical board', kind:'flash', path:'3-4.4.2', state:'last_verified'},
    {...adb, kind:'flash', path:'2-3.2', state:'last_verified'},
  ],
};
const windows = {
  available:true, platform:'windows',
  buses:[{bus:1, speed_mbps:5000, hub_ports:4, children:[
    hub('1-2', 5000, [
      usb('1-2.3', 'Windows UART adapter', 12, {bindings:[{...uart, device:'COM12'}]}),
    ]),
  ]}],
  physical:[{kind:'hub', connector:'1-2', paths:['1-2'], downstream_ports:4}],
  port_protocols:{'1-2':5000, '1-2.3':480},
  recorded:[],
};

module.exports = async function usbTopology({evaluate, rpc, until}) {
  const click = id => evaluate(`document.getElementById(${JSON.stringify(id)}).click()`);
  await evaluate(`(() => {
    const snapshots = ${JSON.stringify({linux, windows})};
    const original = window.fetch;
    const fixture = {platform:'linux', sampleCount:0, pending:[], original};
    window.usbTopologyFixture = fixture;
    window.fetch = (input, options) => {
      const pathname = new URL(typeof input === 'string' ? input : input.url, location.origin).pathname;
      if (pathname === '/api/usb-topology') return Promise.resolve(Response.json(snapshots[fixture.platform]));
      if (pathname === '/api/usb-throughput') {
        fixture.sampleCount += 1;
        if (fixture.platform === 'windows') {
          return Promise.resolve(Response.json({available:false, reason:'Windows 实时测速需要管理员或性能日志权限。'}));
        }
        return new Promise(resolve => fixture.pending.push((rate) => resolve(Response.json({
          available:true, devices:{'3-4.2':{instance:'fixture-adb-instance',
            tx_bytes_per_second:rate, rx_bytes_per_second:1200000}},
        }))));
      }
      return original(input, options);
    };
  })()`);
  try {
    await click('b-usb-topology');
    await until(() => evaluate(`document.querySelector('#usb-topology-connections').textContent.includes('Historical board')`),
      'physical USB group with the recorded vacant port');
    const physical = await evaluate(`(() => {
      const list = document.querySelector('#usb-topology-connections');
      const chip = Array.from(list.querySelectorAll('.usb-topology-binding[data-board-tone]'));
      return {cards:list.children.length, groupTone:list.firstElementChild.dataset.tone,
        heading:list.querySelector('.usb-topology-card-head').textContent,
        identity:Array.from(list.querySelectorAll('.usb-topology-board-id'), el => el.textContent),
        bindings:chip.map(el => el.textContent), tones:chip.map(el => el.dataset.boardTone),
        nested:list.querySelector('.usb-topology-branch .usb-topology-children .usb-topology-vacant')?.textContent,
        hint:list.querySelector('.usb-topology-speed-hint summary')?.textContent,
        groups:Array.from(list.querySelectorAll('.usb-topology-branch > .usb-topology-node strong'), el => el.textContent)};
    })()`);
    assert.equal(physical.cards, 1);
    assert.match(physical.heading, /USB-C fixture-c.*5 个下游端口.*5 Gb\/s.*480 Mb\/s.*2-3 \/ 3-4/);
    assert.deepEqual(physical.identity, ['ID demo-k3 · SN DEMO-002', 'ID demo-k3 · SN DEMO-002']);
    assert.deepEqual(physical.bindings, ['Fixture Pico · 串口 · /dev/ttyUSB1', 'Fixture Pico · ADB / 刷机口']);
    assert.ok(physical.tones.length === 2 && physical.tones[0] === physical.tones[1]);
    assert.match(physical.nested, /端口 2.*空闲.*Historical board/);
    assert.equal(physical.hint, 'USB 3.x 口当前走 USB 2.0');
    assert.ok(physical.groups.includes('内置集线器'));

    const point = await evaluate(`(() => {
      const chip = document.querySelector('#usb-topology-connections .usb-topology-binding[data-board-tone]');
      chip.scrollIntoView({block:'center'});
      const rect = chip.getBoundingClientRect();
      return {x:rect.left+rect.width/2, y:rect.top+rect.height/2};
    })()`);
    await rpc('Input.dispatchMouseEvent', {type:'mouseMoved', ...point});
    await until(() => evaluate(`document.querySelectorAll('#usb-topology-connections .same-board').length === 2`),
      'both connections highlight on pointer hover');
    await rpc('Input.dispatchMouseEvent', {type:'mouseMoved', x:0,y:0});
    await until(() => evaluate(`!document.querySelector('#usb-topology-connections .same-board')`),
      'leaving clears link highlighting');

    await click('usb-topology-linux-view');
    assert.deepEqual(await evaluate(`(() => {
      const tree = document.querySelector('#usb-topology-tree');
      return [...tree.querySelectorAll('.usb-topology-card-head code')].map(el => el.textContent);
    })()`), ['USB 总线 2', 'USB 总线 3']);
    assert.deepEqual(await evaluate(`Array.from(document.querySelectorAll('#usb-topology-tree .usb-topology-branch[data-tone]'),
      branch => branch.dataset.tone)`), [physical.groupTone, physical.groupTone]);
    await click('usb-topology-physical-view');

    await click('usb-topology-managed');
    const managed = await evaluate(`document.querySelector('#usb-topology-connections').textContent`);
    assert.match(managed, /Historical board/);
    assert.doesNotMatch(managed, /Fixture camera|Unmanaged disk/);

    assert.equal(await evaluate('usbTopologyFixture.sampleCount'), 0);
    await click('usb-throughput-toggle');
    await until(() => evaluate('usbTopologyFixture.pending.length > 0'), 'throughput opts in');
    await evaluate('usbTopologyFixture.pending.shift()(32_000_000)');
    await until(() => evaluate(`Array.from(document.querySelectorAll('#usb-topology-connections .usb-topology-throughput'))
      .some(el => !el.hidden && el.textContent.includes('发送 32 MB/s · 接收 1.2 MB/s'))`), 'per-device throughput');
    await until(() => evaluate('usbTopologyFixture.pending.length > 0'), 'second sample pending');
    await click('usb-topology-managed');
    await click('usb-topology-close');

    await evaluate("usbTopologyFixture.platform = 'windows'");
    await click('b-usb-topology');
    await until(() => evaluate(`document.querySelector('#usb-topology-linux-view').textContent === 'Windows USB 树' &&
      document.querySelector('#usb-topology-connections').textContent.includes('COM12')`), 'Windows wiring');
    await evaluate(`usbTopologyFixture.pending.shift()(64_000_000); new Promise(requestAnimationFrame)`);
    assert.equal(await evaluate(`document.getElementById('usb-throughput-toggle').getAttribute('aria-pressed')`), 'false');
    assert.doesNotMatch(await evaluate(`document.querySelector('#usb-topology-dialog').textContent`), /64 MB\/s/);

    await rpc('Emulation.setDeviceMetricsOverride', {width:390,height:844,deviceScaleFactor:1,mobile:true});
    await click('usb-topology-linux-view');
    const windowsTree = await evaluate(`(() => {
      const tree = document.querySelector('#usb-topology-tree');
      const path = Array.from(tree.querySelectorAll('code')).find(el => el.textContent === '1-2.3');
      return {text:tree.textContent, path:path?.title,
        fits:tree.getBoundingClientRect().right <= innerWidth && tree.scrollWidth <= tree.clientWidth + 1};
    })()`);
    assert.match(windowsTree.text, /USB 控制器 1.*Windows UART adapter.*COM12/);
    assert.equal(windowsTree.path, 'USB 控制器 1 › 主机端口 2 › 集线器端口 3');
    assert.ok(windowsTree.fits, 'USB tree fits the mobile viewport');
    await click('usb-throughput-toggle');
    await until(() => evaluate(`document.querySelector('#usb-throughput-status').textContent.includes('Windows 实时测速需要管理员')`),
      'Windows throughput permission notice');
    assert.equal(await evaluate(`document.getElementById('usb-throughput-toggle').getAttribute('aria-pressed')`), 'false');
    await rpc('Emulation.setDeviceMetricsOverride', {width:1440,height:960,deviceScaleFactor:1,mobile:false});

    await evaluate(`document.querySelector('#usb-topology-tree .usb-topology-binding').click()`);
    await until(() => evaluate(`!document.getElementById('usb-topology-dialog').open &&
      !document.getElementById('detail').hidden && document.getElementById('d-key').textContent === 'SN DEMO-002'`),
      'USB binding opens the matching demo board');
    await click('b-home');
  } finally {
    await evaluate(`window.fetch = usbTopologyFixture.original; delete window.usbTopologyFixture;`);
  }
  console.log('ok - USB topology companion grouping, history, live link selection, mobile Windows tree and throughput lifecycle');
};
