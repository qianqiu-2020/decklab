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

const macEmpty = {
  available:true, platform:'darwin', buses:[{bus:1,children:[]}, {bus:2,children:[]}], recorded:[], physical:[],
};
const macUnavailable = {...macEmpty, available:false, buses:[], reason:'无法读取控制机的 USB 拓扑。'};
const macHub = {
  ...macEmpty,
  buses:[macEmpty.buses[0], {bus:2, children:[
    usb('2-1', 'USB 2.0 Hub', 480, {hub:true, connector:'2', device_number:2, usb_id:'0424:2514'}),
    usb('2-2', 'USB 3.0 Hub', 5000, {hub:true, connector:'2', device_number:3, usb_id:'0424:5744'}),
  ]}],
  physical:[{kind:'hub', connector:'2', paths:['2-1','2-2']}],
};
const macDirect = {
  ...macEmpty, buses:[{bus:1, children:[usb('1-1', 'Direct USB', 5000, {instance:'20:5'})]}],
};
const macUSB = {
  ...macHub, throughput_scope:'payload',
  buses:[macEmpty.buses[0], {bus:2, children:[
    macHub.buses[1].children[0],
    {...macHub.buses[1].children[1], children:[
      usb('2-2.1', 'Fixture USB', 5000, {instance:'31:7'}),
      usb('2-2.2', 'Composite', 5000, {instance:'32:8'}),
      usb('2-2.3', 'Reconnected', 5000, {instance:'33:9'}),
      usb('2-2.4', 'Unsupported', 5000, {instance:'34:10'}),
    ]},
  ]}],
};
const mac = {
  ...macHub,
  buses:[macEmpty.buses[0], {bus:2, children:[
    {...macHub.buses[1].children[0], children:[
      usb('2-1.1', 'USB Serial', 12, {instance:'24:4',device_number:4, usb_id:'1a86:7523', serial_state:'no_callout'}),
      usb('2-1.2', 'CP2102', 12, {instance:'25:5',device_number:5, usb_id:'10c4:ea60', serial_state:'unbound'}),
      usb('2-1.3', 'FT232R', 12, {instance:'26:6',device_number:6, usb_id:'0403:6001', serial_state:'connected',
        bindings:[{...uart,device:'/dev/cu.usbserial-example'}]}),
      usb('2-1.4', 'USB 2.1 Hub', 480, {hub:true, children:[
        usb('2-1.4.2', 'USB Serial', 12, {device_number:8, usb_id:'1a86:7523', serial_state:'connected',
          bindings:[{kind:'serial', state:'unidentified', device:'/dev/cu.usbserial-dock', key:'port-fixture'}]}),
        usb('2-1.4.3', 'USB download gadget', 480, {device_number:9, usb_id:'361c:1001'}),
      ]}),
    ]},
    macHub.buses[1].children[1],
  ]}],
};

module.exports = async function usbTopology({evaluate, rpc, until, saveScreenshot, boardKey = uart.key, boardSerial = uart.serial}) {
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
  const macPayload = {...mac, throughput_scope:'payload'};
  const port = {management_mode:'port', connection_id:'a'.repeat(24), key:'port-a', label:'Fixture port'};
  const probe = {kind:'channel', channel:'probe-a', label:'JTAG A', protocol:'cmsis-dap', state:'identified'};
  const channels = {available:true, platform:'linux', physical:[], recorded:[], buses:[
    {bus:2, children:[
      usb('2-1', 'USB serial', 12, {bindings:[uart]}),
      usb('2-2', 'USB serial', 12, {bindings:[{...port, kind:'serial'}]}),
      usb('2-3', 'Debug probe', 480, {bindings:[{...probe, key:uart.key, serial:uart.serial}]}),
      usb('2-4', 'Debug probe', 480, {bindings:[{...port, ...probe, channel:'probe-b', label:'JTAG B'}]}),
    ]},
    {bus:3, children:[
      usb('3-1', 'Fastboot', 5000, {bindings:[{...adb, kind:'flash'}]}),
      usb('3-2', 'Independent', 480, {bindings:[{...probe, key:'', channel:'bench', label:'Bench meter', protocol:'usb'}]}),
    ]},
  ]};
  const fixtures = JSON.stringify({linux, channels, legacyLinux, windows, mac, macEmpty, macHub, macDirect, macUSB, macUnavailable, macPayload}, (field, value) =>
    field === 'key' && value === uart.key ? boardKey : field === 'serial' && value === uart.serial ? boardSerial : value);
  const open = () => evaluate(`(() => {
    const button = document.querySelector('#b-usb-topology'); button.focus(); button.click();
  })()`);
  await evaluate(`(() => {
    const snapshots = ${fixtures};
    const original = window.fetch;
    const fixture = {platform:'linux', sampleCount:0, topologyCount:0, pending:[], replies:[], original, delayTopology:false, failure:false};
    window.usbTopologyFixture = fixture;
    window.fetch = (input, options) => {
      const pathname = new URL(typeof input === 'string' ? input : input.url, location.origin).pathname;
      if (pathname === '/api/usb-topology') {
        fixture.topologyCount++;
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
        if (fixture.platform === 'macUSB') {
          if (fixture.samplerBusy) return Promise.resolve(Response.json({available:true, pending:true}));
          return Promise.resolve(Response.json({available:true, throughput_scope:'payload', devices:{
            '2-2.1':{instance:'31:7', supported:true, sources:['flash'], tx_bytes_per_second:12000000, rx_bytes_per_second:6000},
            '2-2.2':{instance:'32:8', supported:true, sources:['storage','adb'], tx_bytes_per_second:3000, rx_bytes_per_second:4000},
            '2-2.3':{instance:'90:9', supported:true, sources:['flash'], tx_bytes_per_second:7000, rx_bytes_per_second:8000},
            '2-2.4':{instance:'34:10', supported:false, sources:['flash'], tx_bytes_per_second:0, rx_bytes_per_second:0},
          }}));
        }
        if (fixture.platform === 'macPayload') {
          return Promise.resolve(Response.json({available:true, throughput_scope:'payload', devices:{
            '2-1.1':{instance:'24:4', supported:false},
            '2-1.2':{instance:'51:5', sources:['serial'], tx_bytes_per_second:7000, rx_bytes_per_second:8000},
            '2-1.3':{instance:'26:6', sources:['serial'], tx_bytes_per_second:1200, rx_bytes_per_second:6000},
          }}));
        }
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

    const samples = await evaluate('usbTopologyFixture.sampleCount');
    await evaluate("usbTopologyFixture.platform = 'macEmpty'");
    await open();
    await until(() => evaluate(`document.querySelector('#usb-topology-status').textContent.includes('请解锁 Mac')`),
      'macOS did not enumerate accessories');
    assert.ok(await evaluate(`document.querySelector('#usb-throughput-toggle').hidden &&
      document.querySelector('#usb-topology-linux-view').textContent === 'macOS USB 树'`));
    await click('usb-throughput-toggle');
    await saveScreenshot?.('usb-mac-empty.png');
    await evaluate("usbTopologyFixture.platform = 'macHub'");
    await click('usb-topology-refresh');
    await until(() => evaluate(`document.querySelector('#usb-topology-status').textContent.includes('已发现 USB 集线器') &&
      document.querySelector('#usb-topology-status').textContent.includes('数据线和供电')`),
      'hub visibility distinct from serial enumeration');
    await saveScreenshot?.('usb-mac-hub.png');
    await evaluate("usbTopologyFixture.platform = 'mac'");
    await click('usb-topology-refresh');
    await until(() => evaluate(`document.querySelector('#usb-topology-connections').textContent.includes('/dev/cu.usbserial-example')`),
      'current Mac serial binding');
    const macWiring = await evaluate(`(() => {
      const list = document.querySelector('#usb-topology-connections');
      return {cards:list.children.length, body:list.textContent, status:document.querySelector('#usb-topology-status').textContent};
    })()`);
    assert.equal(macWiring.cards, 1);
    assert.equal(macWiring.status, '');
    assert.match(macWiring.body, /USB-C 2.*USB 集线器.*5 Gb\/s.*480 Mb\/s/);
    assert.match(macWiring.body, /2-1\.1.*1a86:7523.*尚未列出串口.*2-1\.2.*10c4:ea60.*尚未采集.*FT232R.*Fixture Pico/);
    assert.match(macWiring.body, /2-1\.4\.2.*1a86:7523.*cu\.usbserial-dock.*2-1\.4\.3.*USB download gadget.*361c:1001/);
    assert.doesNotMatch(macWiring.body, /空闲|个下游端口/);
    await saveScreenshot?.('usb-mac.png');
    await rpc('Emulation.setDeviceMetricsOverride', {width:390,height:844,deviceScaleFactor:1,mobile:true});
    await click('usb-topology-linux-view');
    assert.ok(await evaluate(`(() => {
      const tree = document.querySelector('#usb-topology-tree');
      return !tree.hidden && tree.textContent.includes('USB 总线 2') && tree.textContent.includes('2-1.3') &&
        tree.getBoundingClientRect().right <= innerWidth && tree.scrollWidth <= tree.clientWidth + 1;
    })()`), 'macOS tree on a narrow screen');
    await saveScreenshot?.('usb-mac-narrow.png');
    const topologyReads = await evaluate('usbTopologyFixture.topologyCount');
    assert.ok(await evaluate(`(() => {
      const chip = document.querySelector('#usb-topology-tree .usb-topology-binding');
      chip.focus({preventScroll:true});
      DeckLabI18n.setLocale("en");
      return document.activeElement === chip;
    })()`), 'switching language keeps the same focused board');
    await until(() => evaluate(`document.querySelector('#usb-topology-linux-view').textContent === 'macOS USB tree' &&
      document.querySelector('#usb-topology-tree').textContent.includes('Check the chipset')`), 'Mac USB diagnostics in English');
    const macTree = () => evaluate(`document.querySelector('#usb-topology-tree').textContent`);
    assert.match(await macTree(), /USB bus 2.*Device address 4.*Fixture Pico · Serial · .*SuperSpeed/);
    assert.ok(await evaluate(`document.activeElement.matches('.usb-topology-binding.same-board')`));
    assert.equal(await evaluate('usbTopologyFixture.topologyCount'), topologyReads);
    await saveScreenshot?.('usb-mac-narrow-en.png');
    await evaluate("usbTopologyFixture.platform = 'macUnavailable'");
    await click('usb-topology-refresh');
    await until(() => evaluate(`document.querySelector('#usb-topology-status').textContent.includes('Refresh to try again') &&
      !document.querySelector('#usb-topology-tree').textContent &&
      !document.querySelector('#usb-topology-refresh').disabled`), 'cleared bindings on registry failure');
    await saveScreenshot?.('usb-mac-unavailable.png');
    await evaluate("usbTopologyFixture.platform = 'mac'");
    await click('usb-topology-refresh');
    await until(() => evaluate(`document.querySelector('#usb-topology-tree').textContent.includes('Fixture Pico') &&
      !document.querySelector('#usb-topology-status').textContent`), 'recovered Mac topology after retry');
    await evaluate('DeckLabI18n.setLocale("zh-CN")');
    await click('usb-topology-managed');
    const macManaged = await evaluate(`document.querySelector('#usb-topology-tree').textContent`);
    assert.doesNotMatch(macManaged, /2-1\.1|CP2102|USB download gadget/);
    assert.match(macManaged, /2-1\.4\.2.*1a86:7523.*cu\.usbserial-dock/);
    await click('usb-topology-managed');
    await evaluate("usbTopologyFixture.platform = 'macEmpty'");
    await click('usb-topology-refresh');
    await until(() => evaluate(`document.querySelector('#usb-topology-status').textContent.includes('请解锁 Mac') &&
      !document.querySelector('#usb-topology-tree').textContent.includes('Fixture Pico')`), 'unplug clears stale binding');
    assert.equal(await evaluate('usbTopologyFixture.sampleCount'), samples);
    await evaluate("usbTopologyFixture.platform = 'macDirect'");
    await click('usb-topology-refresh');
    await until(() => evaluate(`document.querySelector('#usb-topology-tree').textContent.includes('Direct USB') &&
      document.querySelector('#usb-topology-status').textContent.includes('无需串口')`), 'direct Mac USB without a hub or serial port');
    await evaluate("usbTopologyFixture.platform = 'macPayload'");
    await click('usb-topology-refresh');
    await until(() => evaluate(`!document.querySelector('#usb-throughput-toggle').disabled`), 'Mac payload sampling enabled');
    await click('usb-throughput-toggle');
    await until(() => evaluate(`document.querySelector('#usb-topology-tree').textContent.includes('串口 · 发送 1.2 KB/s · 接收 6 KB/s')`),
      'only the current Mac serial attachment reports rates');
    const macTraffic = await evaluate(`document.querySelector('#usb-topology-tree').textContent`);
    assert.match(macTraffic, /实时速率不可用/);
    assert.match(macTraffic, /连接已变化，请刷新拓扑/);
    assert.doesNotMatch(macTraffic, /7 KB\/s|NaN|0 B\/s/);
    assert.match(await evaluate(`document.querySelector('#usb-throughput-scope').textContent`), /仅统计 DeckLab 串口/);
    await saveScreenshot?.('usb-mac-narrow-rates.png');
    await evaluate("usbTopologyFixture.platform = 'macUSB'");
    await click('usb-topology-refresh');
    await until(() => evaluate(`document.querySelector('#usb-topology-tree').textContent.includes('Fixture USB') &&
      document.querySelector('#usb-topology-tree').textContent.includes('ADB + USB 存储')`), 'Mac rates without a serial cable');
    const rates = () => evaluate(`Array.from(document.querySelectorAll('#usb-topology-tree .usb-topology-throughput'), el => el.textContent)`);
    const status = () => evaluate(`document.querySelector('#usb-topology-status').textContent`);
    const scope = () => evaluate(`document.querySelector('#usb-throughput-scope').textContent`);
    await saveScreenshot?.('usb-mac-flash-zh.png');
    assert.match(await status(), /下载模式.*无需串口/);
    assert.match(await scope(), /刷机工具.*已完成 USB 传输/);
    assert.deepEqual(await rates(), ['USB 刷机 · 发送 12 MB/s · 接收 6 KB/s', 'ADB + USB 存储 · 发送 3 KB/s · 接收 4 KB/s',
      '连接已变化，请刷新拓扑', '实时速率不可用']);
    await evaluate('usbTopologyFixture.samplerBusy = true');
    await until(async () => (await rates())[0] === '采样中…', 'busy collector must retire the last transfer rate');
    assert.deepEqual(await rates(), Array(4).fill('采样中…'));
    await evaluate('usbTopologyFixture.samplerBusy = false');
    await until(async () => (await rates())[0].includes('12 MB/s'), 'resume after another client finishes sampling');
    await evaluate('DeckLabI18n.setLocale("en")');
    await until(async () => (await rates())[0].includes('USB flashing'), 'Mac flash rates in English');
    assert.match(await status(), /download mode.*without a serial cable/);
    assert.match(await scope(), /completed USB transfers.*flash tool/i);
    assert.deepEqual(await rates(), ['USB flashing · Send 12 MB/s · Receive 6 KB/s', 'ADB + USB storage · Send 3 KB/s · Receive 4 KB/s',
      'Connection changed. Refresh the topology.', 'Live rate unavailable']);
    await saveScreenshot?.('usb-mac-flash-en.png');
    await evaluate('DeckLabI18n.setLocale("zh-CN")');
    await until(async () => (await rates())[0].includes('USB 刷机'), 'Mac flash rates back in Chinese');
    assert.match(await macTree(), /USB 总线 2.*超高速.*设备地址 7/);
    assert.match(await status(), /下载模式.*无需串口/);
    assert.ok(await evaluate(`document.querySelector('#usb-throughput-toggle').getAttribute('aria-pressed') === 'true'`));
    await evaluate("usbTopologyFixture.platform = 'mac'");
    await click('usb-topology-refresh');
    await until(() => evaluate(`document.querySelector('#usb-throughput-toggle').hidden &&
      document.querySelector('#usb-throughput-toggle').getAttribute('aria-pressed') === 'false' &&
      !document.querySelector('#usb-throughput-scope') &&
      !document.querySelector('#usb-topology-tree').textContent.includes('B/s')`), 'legacy Mac refresh stops live sampling');
    await click('usb-topology-close');
    await rpc('Emulation.setDeviceMetricsOverride', {width:1440,height:960,deviceScaleFactor:1,mobile:false});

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

    // Similar adapters on different sockets. Only the verified board or
    // current port connection may tie them together, regardless of bus.
    await evaluate('usbTopologyFixture.platform = "channels"');
    await open();
    const chips = '[...document.querySelectorAll("#usb-topology-connections .usb-topology-binding")]';
    await until(() => evaluate(chips + '.length === 6'), 'bound and independent channel adapters');
    assert.ok(await evaluate(chips + '.some(el => el.textContent.includes("Bench meter") && el.matches("span"))'));
    for (const [probeName, peers] of [['JTAG B', ['Fixture port','JTAG B']], ['JTAG A', ['Fixture Pico','Fixture Pico','JTAG A']]]) {
      const target = chips + '.find(el => el.textContent.includes(' + JSON.stringify(probeName) + '))';
      await evaluate(target + '.focus()');
      const selected = await evaluate(chips + '.filter(el => el.matches(".same-board")).map(el => el.textContent.split(" · ")[0]).sort()');
      assert.deepEqual(selected, peers);
    }
    await saveScreenshot?.('usb-channel-bindings.png');
    await key('Enter', 13);
    await until(() => evaluate(`!document.getElementById('usb-topology-dialog').open &&
      document.getElementById('d-key').textContent === ${JSON.stringify('SN ' + boardSerial)}`), 'probe opens its logical device');
    await click('b-home');
    await open();
    await until(() => evaluate(chips + '.length === 6'), 'connections restored');
    const reads = await evaluate('usbTopologyFixture.topologyCount');
    await click('usb-topology-devices-view');
    const devices = '[...document.querySelectorAll("#usb-topology-devices .usb-topology-card")]';
    const rows = await evaluate(devices + '.map(card => card.textContent)');
    assert.equal(rows.length, 3);
    assert.match(rows[0], /Fixture Pico.*板卡模式.*2-1.*串口.*2-3.*JTAG A.*3-1.*刷机口/);
    assert.match(rows[1], /Fixture port.*接口模式.*2-2.*串口.*2-4.*JTAG B/);
    assert.match(rows[2], /工位扩展通路.*3-2.*Bench meter/);
    assert.ok(await evaluate(devices + '[2].querySelector("button") === null'));
    assert.equal(await evaluate('usbTopologyFixture.topologyCount'), reads, 'view change does not poll devices');
    if (saveScreenshot) {
      await evaluate('Promise.all([...document.querySelector(".usb-topology-toolbar").getAnimations({subtree:true})].map(a => a.finished.catch(() => {})))');
    }
    await saveScreenshot?.('usb-by-device.png');
    await rpc('Emulation.setDeviceMetricsOverride', {width:390,height:844,deviceScaleFactor:1,mobile:true});
    await evaluate('DeckLabI18n.setLocale("en")');
    await until(() => evaluate(devices + '[1].textContent.includes("Port mode")'), 'port mode in English');
    assert.ok(await evaluate(devices + '.every(el => el.scrollWidth <= el.clientWidth + 1 && el.getBoundingClientRect().right <= innerWidth)'));
    await saveScreenshot?.('usb-by-device-narrow.png');
    await rpc('Emulation.clearDeviceMetricsOverride');
    await evaluate(`DeckLabI18n.setLocale("zh-CN"); usbTopologyFixture.platform = 'linux'`);
    await click('usb-topology-refresh');
    await until(() => evaluate(devices + '.length === 1 && !document.querySelector("#usb-topology-devices").textContent.includes("JTAG")'),
      'unplugged and historical devices are omitted');
    await evaluate(devices + '[0].querySelector("button").click()');
    await until(() => evaluate(`!document.getElementById('usb-topology-dialog').open &&
      document.getElementById('d-key').textContent === ${JSON.stringify('SN ' + boardSerial)}`), 'logical device opens workbench');
    await click('b-home');
  } finally {
    await evaluate(`window.fetch = usbTopologyFixture.original; delete window.usbTopologyFixture;`);
  }
  console.log('ok - USB topology grouping, keyboard navigation, stale refresh cancellation, retry, and stable live throughput');
};
