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

module.exports = async function usbTopology({evaluate, rpc, until, boardKey = uart.key, boardSerial = uart.serial}) {
  const click = id => evaluate(`document.getElementById(${JSON.stringify(id)}).click()`);
  const key = async (name, code) => {
    const input = {key:name, code:name, windowsVirtualKeyCode:code, nativeVirtualKeyCode:code};
    const text = name === 'Enter' ? {text:'\r', unmodifiedText:'\r'} : {};
    await rpc('Input.dispatchKeyEvent', {type:'keyDown', ...input, ...text});
    await rpc('Input.dispatchKeyEvent', {type:'keyUp', ...input});
  };
  const legacyLinux = {...linux, physical:[], buses:[
    {...linux.buses[0], children:[...linux.buses[0].children,
      usb('2-5', 'Direct UART', 12, {bindings:[{kind:'serial', key:'direct-uart', label:'Direct board UART', device:'/dev/ttyUSB6'}]}),
      usb('2-6', 'Direct ADB', 480, {bindings:[{kind:'adb', key:'direct-adb', label:'Direct board ADB'}]}),
    ]}, linux.buses[1],
  ]};
  const fixtures = JSON.stringify({linux, legacyLinux, windows}, (field, value) =>
    field === 'key' && value === uart.key ? boardKey : field === 'serial' && value === uart.serial ? boardSerial : value);
  const open = () => evaluate(`(() => {
    const button = document.querySelector('#b-usb-topology'); button.focus(); button.click();
  })()`);
  await evaluate(`(() => {
    const snapshots = ${fixtures};
    const original = window.fetch;
    const fixture = {platform:'linux', sampleCount:0, pending:[], replies:[], original, delayTopology:false, failure:false};
    window.usbTopologyFixture = fixture;
    window.fetch = (input, options) => {
      const pathname = new URL(typeof input === 'string' ? input : input.url, location.origin).pathname;
      if (pathname === '/api/usb-topology') {
        if (fixture.failure) {
          fixture.failure = false;
          return Promise.resolve(Response.json({error:'模拟拓扑读取失败'}, {status:503}));
        }
        if (fixture.delayTopology) {
          return new Promise(resolve => fixture.replies.push({signal:options?.signal,
            reply:platform => resolve(Response.json(snapshots[platform]))}));
        }
        return Promise.resolve(Response.json(snapshots[fixture.platform]));
      }
      if (pathname === '/api/usb-throughput') {
        fixture.sampleCount += 1;
        if (fixture.platform === 'windows') {
          return Promise.resolve(Response.json({available:false, reason:'Windows 实时测速需要管理员或性能日志权限。'}));
        }
        return new Promise(resolve => fixture.pending.push((rate, instance = 'fixture-adb-instance') => resolve(Response.json({
          available:true, devices:{'3-4.2':{instance,
            tx_bytes_per_second:rate, rx_bytes_per_second:1200000}},
        }))));
      }
      return original(input, options);
    };
  })()`);
  try {
    await open();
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
    assert.deepEqual(physical.identity, Array(2).fill('ID ' + boardKey + ' · SN ' + boardSerial));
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
    const rateBadge = '#usb-topology-connections .usb-topology-throughput';
    assert.ok(await evaluate(`document.querySelector('${rateBadge}').hidden`), 'the rate badge starts hidden');
    await click('usb-throughput-toggle');
    await until(() => evaluate('usbTopologyFixture.pending.length > 0'), 'throughput opts in');
    await until(() => evaluate(`document.querySelector('${rateBadge}').textContent === '采样中…'`), 'pending sample');
    await evaluate(`document.querySelector('#usb-topology-connections .usb-topology-binding').focus()`);
    await evaluate('usbTopologyFixture.pending.shift()(32_000_000)');
    await until(() => evaluate(`Array.from(document.querySelectorAll('#usb-topology-connections .usb-topology-throughput'))
      .some(el => !el.hidden && el.textContent.includes('发送 32 MB/s · 接收 1.2 MB/s'))`), 'per-device throughput');
    assert.ok(await evaluate(`document.activeElement === document.querySelector('#usb-topology-connections .usb-topology-binding')`),
      'sampling preserves focus on the active board link');
    assert.equal(await evaluate(`document.querySelectorAll('#usb-topology-connections .same-board').length`), 2,
      'sampling preserves the selected board highlight');
    await click('usb-topology-managed');
    await evaluate(`(() => {
      const hint = document.querySelector('#usb-topology-connections .usb-topology-speed-hint');
      hint.open = true;
      usbTopologyFixture.hint = hint;
    })()`);
    await until(() => evaluate('usbTopologyFixture.pending.length > 0'), 'second sample pending');
    await evaluate('usbTopologyFixture.pending.shift()(64_000_000)');
    await until(() => evaluate(`document.querySelector('${rateBadge}').textContent.includes('64 MB/s')`), 'second live rate');
    assert.ok(await evaluate(`usbTopologyFixture.hint.open &&
      usbTopologyFixture.hint === document.querySelector('#usb-topology-connections .usb-topology-speed-hint')`),
      'sampling preserves the mounted, expanded port hint');
    await click('usb-topology-linux-view');
    await until(() => evaluate(`document.querySelector('#usb-topology-tree .usb-topology-throughput').textContent.includes('64 MB/s')`),
      'switching topology view keeps the latest sample');
    await until(() => evaluate('usbTopologyFixture.pending.length > 0'), 'next sample pending');
    await evaluate("usbTopologyFixture.pending.shift()(96_000_000, 're-enumerated-instance')");
    await until(() => evaluate(`document.querySelector('#usb-topology-tree .usb-topology-throughput').textContent === '连接已变化，请刷新拓扑'`),
      'another USB instance cannot populate the existing device badge');
    await until(() => evaluate('usbTopologyFixture.pending.length > 0'), 'sample pending before close');
    await click('usb-topology-close');

    await evaluate("usbTopologyFixture.platform = 'windows'");
    await open();
    await until(() => evaluate(`document.querySelector('#usb-topology-linux-view').textContent === 'Windows USB 树' &&
      document.querySelector('#usb-topology-connections').textContent.includes('COM12')`), 'Windows wiring');
    await evaluate(`usbTopologyFixture.pending.shift()(128_000_000); new Promise(requestAnimationFrame)`);
    assert.equal(await evaluate(`document.getElementById('usb-throughput-toggle').getAttribute('aria-pressed')`), 'false');
    assert.doesNotMatch(await evaluate(`document.querySelector('#usb-topology-dialog').textContent`), /128 MB\/s/);

    assert.equal(await evaluate(`document.querySelector('#usb-topology-linux-view').focus(); document.activeElement.id`),
      'usb-topology-linux-view');
    await key('Enter', 13);
    await until(() => evaluate(`!document.querySelector('#usb-topology-tree').hidden`), 'keyboard activates the USB tree');
    await rpc('Emulation.setDeviceMetricsOverride', {width:390,height:844,deviceScaleFactor:1,mobile:true});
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

    await evaluate('usbTopologyFixture.delayTopology = true');
    await click('usb-topology-refresh');
    await until(() => evaluate('usbTopologyFixture.replies.length === 1'), 'refresh running');
    assert.ok(await evaluate(`document.querySelector('#usb-topology-refresh').disabled &&
      document.querySelector('#usb-topology-status').textContent.includes('正在读取')`));
    await key('Escape', 27);
    await until(() => evaluate(`!document.querySelector('#usb-topology-dialog').open &&
      document.activeElement.id === 'b-usb-topology'`), 'Escape restores the original launcher focus');
    await evaluate('usbTopologyFixture.delayTopology = false');
    await open();
    await until(() => evaluate(`document.querySelector('#usb-topology-connections').textContent.includes('COM12')`), 'fresh Windows snapshot');
    assert.ok(await evaluate(`new Promise(resolve => {
      const old = usbTopologyFixture.replies.shift(); old.reply('linux');
      requestAnimationFrame(() => resolve(old.signal?.aborted === true &&
        document.querySelector('#usb-topology-linux-view').textContent === 'Windows USB 树'));
    })`), 'a closed dialog aborts its refresh, and a late Linux snapshot stays out of a reopened Windows view');
    await evaluate('usbTopologyFixture.failure = true');
    await click('usb-topology-refresh');
    await until(() => evaluate(`document.querySelector('#usb-topology-status').textContent === '模拟拓扑读取失败' &&
      !document.querySelector('#usb-topology-refresh').disabled && document.querySelector('#usb-throughput-toggle').disabled`),
    'failed refresh leaves a retry available');
    await click('usb-topology-refresh');
    await until(() => evaluate(`document.querySelector('#usb-topology-connections').textContent.includes('COM12') &&
      document.querySelector('#usb-topology-status').textContent === ''`), 'successful retry clears the refresh error');
    await click('usb-topology-linux-view');
    await evaluate(`document.querySelector('#usb-topology-tree .usb-topology-binding').click()`);
    await until(() => evaluate(`!document.getElementById('usb-topology-dialog').open &&
      !document.getElementById('detail').hidden && document.getElementById('d-key').textContent === ${JSON.stringify('SN ' + boardSerial)}`),
      'USB binding opens the matching demo board');
    await click('b-home');

    await evaluate("usbTopologyFixture.platform = 'legacyLinux'");
    await open();
    await until(() => evaluate(`document.querySelector('#usb-topology-connections').textContent.includes('Historical board')`),
      'independent hub cards even when the collector omits physical groups');
    const unpaired = await evaluate(`(() => {
      const cards = document.querySelector('#usb-topology-connections');
      const headings = [...cards.querySelectorAll('.usb-topology-card-head')].map(node => node.textContent);
      return {headings, managed:cards.textContent, other:document.querySelector('#usb-topology-other-devices').textContent};
    })()`);
    assert.equal(unpaired.headings.length, 4);
    assert.match(unpaired.headings[0], /^2-3USB 集线器.*480 Mb\/s/);
    assert.equal(unpaired.headings[1], '2-5直连串口');
    assert.equal(unpaired.headings[2], '2-6USB 设备');
    assert.match(unpaired.headings[3], /^3-4USB 集线器.*5 Gb\/s/);
    assert.match(unpaired.managed, /Fixture Pico.*Historical board/);
    assert.match(unpaired.managed, /Direct board UART.*Direct board ADB/);
    assert.match(unpaired.other, /Unmanaged disk/);
    assert.doesNotMatch(unpaired.other, /Fixture Pico|Historical board|Direct board/);
    await click('usb-topology-close');
  } finally {
    await evaluate(`window.fetch = usbTopologyFixture.original; delete window.usbTopologyFixture;`);
  }
  console.log('ok - USB topology grouping, keyboard navigation, stale refresh cancellation, retry, and stable live throughput');
};
