'use strict';
// Use the real settings and case-library entries with simulated TitanX HTTP replies.
const assert = require('node:assert/strict');

module.exports = async function titanxSetup({evaluate, rpc, until, saveScreenshot}) {
  const click = selector => evaluate(`document.querySelector(${JSON.stringify(selector)}).click()`);
  const text = selector => evaluate(`document.querySelector(${JSON.stringify(selector)})?.textContent`);
  const message = '#titanx-message';
  const boards = '#titanx-registered > li';
  const initial = '#titanx-form';
  const maintenance = '#titanx-connection';
  const install = '#titanx-component-install';
  const waitText = (selector, expected, label) => until(async () => (await text(selector))?.includes(expected), label);
  const paint = () => evaluate('new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(() => resolve(true))))');
  const fill = (selector, value) => evaluate(`(() => {
    const field = document.querySelector(${JSON.stringify(selector)});
    field.value = ${JSON.stringify(value)};
    field.dispatchEvent(new Event('input', {bubbles:true}));
  })()`);
  const launcher = `[...document.querySelectorAll('#settings-panel-access button')].find(button => button.textContent === 'TitanX 工位接入')`;
  const openFromSettings = () => evaluate(`${launcher}.click()`);
  const requests = action => evaluate(`titanxSetupFixture.requests.filter(request => request.action === ${JSON.stringify(action)})`);
  const input = name => `${initial} [name=${JSON.stringify(name)}]`;
  const version = '1.2.3';
  const platform = 'https://titanx.example.test';
  const broker = 'ssl://mqtt.example.test:8883';

  assert.equal(await evaluate(`typeof window.DeckLabTitanX === 'undefined' &&
    !performance.getEntriesByType('resource').some(entry => new URL(entry.name).pathname === '/static/titanx-setup.js')`), true);
  await evaluate(`(() => {
    const original = window.fetch;
    const fixture = window.titanxSetupFixture = {original, phase:'remote-component', requests:[], installs:[], pending:[], allowPause:false};
    const reply = (value,status=200) => Response.json(value, {status});
    const candidates = [{serial:'DEMO-002',label:'Pico fixture',online:true,desktop_access:'disabled'},
      {serial:'DEMO-001',label:'K1 fixture',online:false,desktop_access:'unconfigured'}];
    const available = [{serial:'DEMO-003',label:'Offline fixture',online:false}];
    const station = fixture.station = {configured:true,personal:true,node_id:'pc-settings',
      boards:[...candidates,...available],
      next_slot:3,revision:'revision-1',worker_state:'active',platform_state:'online',
      slots:{1:'DEMO-002',2:'DEMO-001'},registered:['DEMO-002','DEMO-001'],paused_slots:['2'],
      applied_slots:{1:'DEMO-002'},board_states:{'DEMO-002':'busy','DEMO-001':'idle'},available_boards:available,
      connection:{mode:'personal',api_url:${JSON.stringify(platform)},broker:${JSON.stringify(broker)},username:''}};
    const environment = {PORT:'8123'};
    window.confirm = message => { fixture.confirmation = message; return fixture.allowPause; };
    window.fetch = async (input, options) => {
      const url = new URL(typeof input === 'string' ? input : input.url, location.origin);
      if (url.pathname === '/api/control-slots') {
        const {client_id, ...body} = JSON.parse(options.body);
        fixture.wiring = body;
        if (fixture.phase !== 'layout') return reply({error:'No controller data'}, 403);
        return reply({
          rack_revision:'demo-layout',
          rack_layout:{bays:['Pico','CoM260','Pico','K1 MUSE Pi Pro'],acrylic:[false,false,true,false],slot0:4},
          serial_controllers:[2,10].map(number => ({number, key:'key-' + number, connection_id:'id-' + number, slots:[0,1,2,3]})),
          serial_bindings:[['A',2,0,true], ['B',2,3,true], ['C',2,1,false], ['Z',10,0,true]]
            .map(([serial, number, slot, controller_current]) => ({serial, controller_key:'key-' + number, slot, controller_current})),
        });
      }
      if (url.pathname === '/api/team-test-cases') return reply({configured:fixture.phase === 'linked',personal:fixture.phase === 'linked',
        page:1,page_size:20,total:0,cases:[]});
      if (url.pathname === '/api/components/titanx/install') {
        const body = JSON.parse(options.body);
        fixture.installs.push(body);
        if (Object.keys(body).length !== 1 || body.version !== ${JSON.stringify(version)}) return reply({error:'fixture refused installer body'},400);
        if (!fixture.allowInstall) return reply({error:'请在控制机本机的 DeckLab 网页更新'},403);
        fixture.phase = 'unconfigured';
        return reply({ok:true,state:'installer-opened'});
      }
      if (url.pathname !== '/api/settings') return original(input, options);
      if (!options || options.method !== 'POST') return reply({revision:'fixture',active_revision:'fixture',
        fields:Object.keys(environment).map(name => ({name,secret:name.endsWith('_TOKEN')})), configuration:{environment,documents:{}}});
      const {client_id,...body} = JSON.parse(options.body);
      fixture.requests.push(body);
      if (fixture.phase === 'overview' && body.action !== 'titanx-status') {
        const profile = fixture.overview;
        if (body.revision !== profile.revision) return reply({error:'stale station'},409);
        if (body.action === 'titanx-add-board' && body.custom_slot === true && body.slot === 12 && body.serial === 'DEMO-004') {
          profile.slots[body.slot] = body.serial;
          profile.available_boards = [];
        } else if (body.action === 'titanx-maintain' && profile.slots[body.slot] === body.serial) {
          if (body.operation === 'pause') {
            profile.paused_slots.push(body.slot);
            delete profile.applied_slots[body.slot];
          } else if (body.operation === 'resume') {
            profile.paused_slots = profile.paused_slots.filter(slot => slot !== body.slot);
            profile.applied_slots[body.slot] = body.serial;
          } else return reply({error:'unexpected operation'},400);
        } else return reply({error:'unexpected board'},409);
        profile.revision += '+';
        if (fixture.dropReply) {
          fixture.dropReply = false;
          throw new Error('模拟配置回执丢失');
        }
        return reply(profile);
      }
      switch (body.action) {
        case 'titanx-status':
          if (fixture.holdStatus) {
            fixture.holdStatus = false;
            return new Promise(resolve => fixture.pending.push({kind:'status',resolve,signal:options.signal}));
          }
          if (fixture.phase === 'unauthorized') return reply({error:'只有主访问凭证可以管理系统配置'},403);
          if (fixture.phase.endsWith('-component')) return reply({component:{version:${JSON.stringify(version)},local_install:fixture.phase === 'local-component'}});
          if (fixture.phase === 'overview') return reply(fixture.overview);
          if (fixture.phase === 'linked') return reply(fixture.personalStation);
          if (fixture.phase === 'configured') return reply(station);
          if (fixture.phase === 'layout') return reply({configured:false,personal_supported:true,
            api_url:${JSON.stringify(platform)},broker:${JSON.stringify(broker)},boards:[
              {serial:'A',label:'A',online:true,usb_kind:'adb',usb_path:'1-2.10'},
              {serial:'B',label:'B',online:true,usb_kind:'serial',usb_path:'1-2.2'},
              {serial:'C',label:'C',online:false},
              {serial:'Z',label:'Z',online:true,usb_kind:'adb',usb_path:'1-2.1'},
            ]});
          return reply({configured:false,personal_supported:true,personal_node_id:fixture.phase === 'unconfigured' ? 'pc-settings' : 'pc-fixture',
            api_url:${JSON.stringify(platform)},broker:fixture.phase === 'plain' ? 'tcp://mqtt.example.test:1883' : ${JSON.stringify(broker)},boards:candidates});
        case 'titanx-initialize':
          if (body.configuration.mode !== 'personal' || body.revision || fixture.phase === 'linked') return reply({error:'unexpected setup'},409);
          if (fixture.phase === 'unconfigured') {
            fixture.phase = 'configured';
            return reply(station);
          }
          fixture.personalStation = {configured:true,personal:true,node_id:'pc-fixture',slots:body.configuration.slots,
            revision:'personal-revision',connection:{mode:'personal',
              api_url:body.configuration.api_url,broker:body.configuration.broker,allow_plain_mqtt:body.configuration.allow_plain_mqtt}};
          fixture.phase = 'linked';
          return reply(fixture.personalStation);
        case 'titanx-add-board':
          if (body.revision !== station.revision || body.slot !== station.next_slot
              || !station.available_boards.some(item => item.serial === body.serial)) {
            return reply({error:'fixture rejected the board mapping'},409);
          }
          station.slots[body.slot] = body.serial;
          station.available_boards = station.available_boards.filter(item => item.serial !== body.serial);
          station.next_slot++;
          station.revision = 'revision-' + (Number(station.revision.split('-')[1]) + 1);
          return reply(station);
        case 'titanx-maintain':
          if (body.operation === 'connection' && fixture.phase === 'linked' && body.revision === 'personal-revision') {
            fixture.personalStation.revision = 'rotated-revision';
            return reply(fixture.personalStation);
          }
          if (body.operation === 'disconnect' && fixture.phase === 'linked' && body.revision === 'personal-revision') {
            fixture.phase = 'personal';
            return reply({configured:false,personal_supported:true,boards:candidates});
          }
          if (body.revision !== station.revision) return reply({error:'fixture stale revision'},409);
          station.revision = 'revision-' + (Number(station.revision.split('-')[1]) + 1);
          if (body.operation === 'pause') {
            station.paused_slots.push(body.slot);
            delete station.applied_slots[body.slot];
          } else if (body.operation === 'resume') {
            station.paused_slots = station.paused_slots.filter(slot => slot !== body.slot);
            station.applied_slots[body.slot] = body.serial;
          } else if (body.operation === 'connection') {
            if (body.connection.broker && !body.connection.agent_key) return reply({error:'missing node token'},400);
            station.connection.broker = body.connection.broker;
          }
          return reply(station);
        default: return reply({error:'unexpected TitanX fixture action'},400);
      }
    };
  })()`);

  try {
    await click('#b-settings');
    await until(() => evaluate(`!!document.querySelector('#settings-tab-access')`), 'settings access tab');
    await click('#settings-tab-access');
    await openFromSettings();
    await waitText(message,'请在控制机本机打开 DeckLab 安装 TitanX 组件','remote browser cannot install the component');
    assert.equal(await evaluate(`document.querySelector('${install}').hidden`), true);
    assert.deepEqual(await evaluate('titanxSetupFixture.installs'), []);
    await click('#titanx-close');

    await evaluate(`titanxSetupFixture.phase = 'local-component'`);
    await openFromSettings();
    await until(() => evaluate(`document.querySelector('${install}').checkVisibility()`), 'local component installer');
    await click(install);
    await waitText(message,'请在控制机本机的 DeckLab 网页更新','local server can still reject installer authorization');
    assert.equal(await evaluate(`document.querySelector('${install}').disabled`), false);
    await evaluate('titanxSetupFixture.allowInstall = true');
    await click(install);
    await until(() => evaluate(`document.querySelector('${initial}').checkVisibility() && document.querySelectorAll('.tx-pick-board').length === 2`),
      'installed component reloads the setup form');
    assert.deepEqual(await evaluate('titanxSetupFixture.installs'), [{version},{version}]);

    const boardChecks = '#titanx-boards .tx-pick-board input[type="checkbox"]';
    assert.deepEqual(await evaluate(`Array.from(document.querySelectorAll('${boardChecks}'), field => field.checked)`), [true,true]);
    await evaluate(`document.querySelectorAll('${boardChecks}')[1].click()`);
    assert.ok(await evaluate(`document.querySelector('#titanx-all').indeterminate`));
    await evaluate(`document.querySelectorAll('${boardChecks}')[1].click()`);
    assert.equal(await evaluate("!!document.querySelector('#titanx-labs,#titanx-form [name=lab_id],#titanx-form [name=first_com],#titanx-form [name=project],#titanx-form [name=api_token]')"), false);
    assert.doesNotMatch(await text(initial), /实验室|COM |服务器 100/);
    const slotInputs = '#titanx-boards .tx-slot-input input';
    const readSlots = () => evaluate(`[...document.querySelectorAll('${slotInputs}')].map(el => [el.dataset.serial,el.value])`);
    assert.deepEqual(await readSlots(), [['DEMO-002','1'],['DEMO-001','2']]);
    assert.match(await text('#titanx-prefilled'), /已预填/);
    assert.match(await text('#titanx-mcp-help'), /生成密钥.*复制密钥.*前缀无效/);
    assert.match(await text('#titanx-key-visibility'), /只在生成时完整显示一次/);
    await evaluate(`(() => {
      const copy = DeckLabUI.copyText;
      try {
        DeckLabUI.copyText = value => { titanxSetupFixture.copied = value; return true; };
        document.querySelector('#titanx-node-preview button').click();
      } finally { DeckLabUI.copyText = copy; }
    })()`);
    assert.equal(await evaluate('titanxSetupFixture.copied'), 'pc-settings');
    assert.match(await text(message), /已复制节点 ID/);
    assert.equal(await evaluate("document.querySelector('#titanx-slot-order button[data-order=controller]').disabled"), true);
    await fill(input('mcp_token'), 'settings-mcp');
    await fill(input('agent_key'), 'settings-node');
    await click('#titanx-submit');
    await waitText(boards + ':nth-child(2)','已暂停','configured slots remain visible while paused');
    assert.deepEqual(await requests('titanx-initialize'), [{action:'titanx-initialize',configuration:{
      mode:'personal', slots:{1:'DEMO-002',2:'DEMO-001'},api_url:platform,broker,
      mcp_token:'settings-mcp',agent_key:'settings-node',allow_plain_mqtt:false,
    }}]);
    assert.equal(await text('#titanx-worker-state'), '运行中');
    assert.match(await text(boards + ':first-child'), /DEMO-002.*槽位 1.*平台已匹配.*运行中/s);
    assert.match(await text('#titanx-available'), /Offline fixture.*DEMO-003.*本机离线.*未接入/s);
    await click('#titanx-available li > button');
    assert.equal(await text('#titanx-add-preview'), '槽位 3');

    await evaluate('titanxSetupFixture.station.personal_supported = false');
    await click('#titanx-refresh');
    await waitText(message, '更新 TitanX 组件', 'a saved profile cannot enable an incompatible worker');
    assert.equal(await text('#titanx-worker-state'), '需更新组件');
    assert.equal(await text('#titanx-platform-state'), '待回查');
    assert.doesNotMatch(await text(boards), /平台已匹配|空闲|运行中/);
    assert.deepEqual(await evaluate(`Array.from(document.querySelectorAll('${boards} button, #titanx-available button'), button => button.disabled)`),
      [false,true,true], 'only pause stays enabled while a component update is required');
    await click(boards + ':nth-child(2) button');
    await click('#titanx-available li > button');
    assert.equal((await requests('titanx-maintain')).length, 0);
    assert.equal((await requests('titanx-add-board')).length, 0);
    await evaluate('titanxSetupFixture.station.personal_supported = true');
    await click('#titanx-refresh');
    await waitText('#titanx-worker-state', '运行中', 'a supported worker restores board controls');
    await click(boards + ':nth-child(2) button');
    await waitText(boards + ':nth-child(2)','空闲','resume the original slot');
    await click(boards + ':first-child button');
    assert.equal((await requests('titanx-maintain')).length, 1, 'cancelling pause sends no mutation');
    await evaluate('titanxSetupFixture.allowPause = true');
    await click(boards + ':first-child button');
    await waitText(boards + ':first-child','已暂停','confirmed pause keeps registration');
    assert.deepEqual(await requests('titanx-maintain'), [
      {action:'titanx-maintain',operation:'resume',slot:'2',serial:'DEMO-001',revision:'revision-1'},
      {action:'titanx-maintain',operation:'pause',slot:'1',serial:'DEMO-002',revision:'revision-2'},
    ]);
    assert.match(await text(boards + ':first-child'), /槽位 1.*已暂停/s);

    await click('#titanx-connection-tab');
    assert.deepEqual(await evaluate(`(() => {
      const fields = document.querySelector('${maintenance}').elements;
      return [fields.api_url.readOnly,fields.mcp_token.value,fields.agent_key.value,fields.password.value];
    })()`), [true,'','','']);
    await click(maintenance + ' button[type="submit"]');
    await waitText(message,'连接配置没有改动','unchanged settings do not send a mutation');
    await fill(maintenance + ' [name="broker"]', 'ssl://mqtt2.example.test:8883');
    await fill(maintenance + ' [name="agent_key"]', 'rotated-node');
    await click(maintenance + ' button[type="submit"]');
    await waitText(message,'连接配置已保存','connection update was applied and read back');
    assert.deepEqual((await requests('titanx-maintain')).at(-1), {action:'titanx-maintain',operation:'connection',
      connection:{broker:'ssl://mqtt2.example.test:8883',agent_key:'rotated-node'},revision:'revision-3'});
    await rpc('Emulation.setDeviceMetricsOverride', {width:390,height:844,deviceScaleFactor:1,mobile:true});
    assert.ok(await evaluate(`['#titanx-setup','#titanx-connection-tab','#titanx-close'].every(selector => {
      const bounds = document.querySelector(selector).getBoundingClientRect();
      return bounds.width > 0 && bounds.left >= 0 && bounds.right <= innerWidth;
    })`), 'settings remain usable on a phone');
    await rpc('Emulation.setDeviceMetricsOverride', {width:1440,height:960,deviceScaleFactor:1,mobile:false});
    await click('#titanx-boards-tab');
    assert.match(await text('#titanx-available'), /DEMO-003.*本机离线/s);
    await click('#titanx-available li > button');
    assert.equal(await text('#titanx-add-preview'), '槽位 3');
    assert.equal(await evaluate("!!document.querySelector('#titanx-add-panel input')"),false);
    await click('#titanx-add-submit');
    await waitText(boards + ':nth-child(3)', '等待执行器应用', 'offline board keeps its assigned slot until readback');
    assert.deepEqual(await requests('titanx-add-board'), [{action:'titanx-add-board', node_id:'pc-settings',
      serial:'DEMO-003', slot:3, revision:'revision-4'}]);
    await click('#titanx-close');

    // A workstation can have active, paused and unassigned boards at once.
    const availableButton = '#titanx-available li > button';
    await evaluate(`(() => {
      const fixture = titanxSetupFixture;
      fixture.phase = 'overview';
      const available = [
        {serial:'DEMO-004',label:'K3 · Pico ITX',online:true,desktop_access:'unconfigured'},
        {serial:'port:ttyUSB4',label:'Unverified port',online:true,management_mode:'port'},
        {serial:'UNCONFIRMED',label:'Provisional board',online:true,identity_status:'provisional'},
        {serial:'DUPLICATE',label:'Duplicate one',online:true},{serial:'DUPLICATE',label:'Duplicate two',online:true},
      ];
      fixture.overview = {configured:true,personal:true,node_id:'pc-demo-workstation',custom_slot_supported:true,
        connection:{mode:'personal',api_url:${JSON.stringify(platform)},broker:${JSON.stringify(broker)}},
        slots:{1:'DEMO-001',2:'DEMO-002',3:'DEMO-003'},applied_slots:{1:'DEMO-001',2:'DEMO-002'},
        registered:['DEMO-001','DEMO-002'],paused_slots:['3'],reported_slots:['1','2','3'],
        revision:'overview',worker_state:'active',platform_state:'online',next_slot:4,
        board_states:{'DEMO-001':'idle','DEMO-002':'busy'},desktop_access:{'DEMO-001':'allowed','DEMO-002':'disabled','DEMO-003':'unconfigured'},
        reported_channels:{'DEMO-001':['uart','adb','ssh'],'DEMO-002':['adb']},
        local_board_states:{'DEMO-001':'serial_adb','DEMO-002':'adb_verified'},
        boards:[{serial:'DEMO-001',label:'K1 · Muse Pi Pro',online:true},
          {serial:'DEMO-002',label:'K3 · Pico ITX',online:true,busy:true},
          {serial:'DEMO-003',label:'K1 · Muse Book',online:false},...available],
        available_boards:[...available,{serial:'DEMO-002',label:'Already assigned',online:true},
          {serial:'STALE',label:'Replacement board',online:true}]};
    })()`);
    await openFromSettings();
    await waitText('#titanx-platform-state','2/2 在线','ignore a stale heartbeat for a paused board');
    assert.match(await text('#titanx-scope'), /已启用 2.*已暂停 1.*未接入 1/);
    assert.equal(await evaluate("document.querySelectorAll('#titanx-available > li').length"), 1);
    assert.match(await text('#titanx-available'), /DEMO-004.*桌面未配置.*未接入/s);
    assert.match(await text(boards), /Muse Pi Pro.*DEMO-001.*本机在线.*串口 · ADB · SSH.*桌面已授权.*空闲/s);
    assert.match(await text(boards + ':nth-child(2)'), /本机占用中.*运行中/s);
    assert.match(await text(boards + ':nth-child(3)'), /本机离线.*已暂停.*恢复接入/s);
    if (saveScreenshot) await saveScreenshot('titanx-access-overview.png');
    await rpc('Emulation.setDeviceMetricsOverride', {width:390,height:844,deviceScaleFactor:1,mobile:true});
    await paint();
    assert.ok(await evaluate(`[...document.querySelectorAll('.tx-inventory li')].every(el =>
      el.scrollWidth <= el.clientWidth + 1 && el.getBoundingClientRect().right <= innerWidth)`));
    if (saveScreenshot) await saveScreenshot('titanx-access-mobile.png');
    await rpc('Emulation.setDeviceMetricsOverride', {width:1440,height:960,deviceScaleFactor:1,mobile:false});
    await rpc('Emulation.setEmulatedMedia',{features:[{name:'prefers-color-scheme',value:'dark'}]});
    await evaluate('DeckLabI18n.setLocale("en")');
    await paint();
    assert.match(await text('#titanx-available'), /DEMO-004.*Not connected.*Add a board/s);
    if (saveScreenshot) await saveScreenshot('titanx-access-dark-en.png');
    await evaluate('DeckLabI18n.setLocale("zh-CN")');
    await rpc('Emulation.setEmulatedMedia',{features:[]});
    await click(availableButton);
    const customSlot = '#titanx-add-preview input';
    assert.equal(await evaluate(`document.querySelector('${customSlot}').value`), '4');
    await fill(customSlot, '3');
    assert.equal(await evaluate("document.querySelector('#titanx-add-submit').disabled"), true, 'paused slots remain assigned');
    await fill(customSlot, '12');
    if (saveScreenshot) await saveScreenshot('titanx-access-add.png');
    await click(availableButton);
    assert.equal((await requests('titanx-add-board')).length, 1, 'cancelling did not add a board');
    await click(availableButton);
    assert.equal(await evaluate(`document.querySelector('${customSlot}').value`), '4');
    await fill(customSlot, '12');
    await evaluate('titanxSetupFixture.dropReply = true');
    await click('#titanx-add-submit');
    await waitText(message,'模拟配置回执丢失','a lost response leaves the old revision unusable');
    assert.ok(await evaluate("document.querySelector('#titanx-readback').inert"));
    await evaluate("document.querySelector('#titanx-add-submit').click()");
    await click('#titanx-reload');
    await waitText(boards + ':nth-child(4)','等待执行器应用','only add the chosen serial');
    assert.equal((await requests('titanx-add-board')).length, 2, 'the original add is reconciled without replay');
    assert.deepEqual((await requests('titanx-add-board')).at(-1), {action:'titanx-add-board',
      node_id:'pc-demo-workstation',serial:'DEMO-004',slot:12,custom_slot:true,revision:'overview'});
    await click(boards + ':nth-child(3) button');
    await waitText(boards + ':nth-child(3)','暂停接入','resume the original personal slot');
    await click(boards + ':nth-child(3) button');
    await waitText(boards + ':nth-child(3)','恢复接入','pause the original personal slot');
    assert.deepEqual((await requests('titanx-maintain')).slice(-2), [
      {action:'titanx-maintain',operation:'resume',slot:'3',serial:'DEMO-003',revision:'overview+'},
      {action:'titanx-maintain',operation:'pause',slot:'3',serial:'DEMO-003',revision:'overview++'},
    ]);
    await evaluate(`(() => {
      const station = titanxSetupFixture.overview;
      station.local_board_states['DEMO-004'] = 'adb_unverified';
      station.available_boards = [{serial:'DEMO-005',label:'USB 5',online:true}];
      station.boards.push(...station.available_boards);
    })()`);
    await click('#titanx-refresh');
    await waitText('#titanx-match-help','USB 数据线','a missing USB link is visible even when other boards are online');
    await evaluate(`titanxSetupFixture.overview.local_board_states['DEMO-004'] = 'adb_verified'`);
    await click('#titanx-refresh');
    await until(() => evaluate("!document.querySelector('#titanx-match-help')"), 'wait for heartbeat');
    await click(availableButton);
    assert.equal(await evaluate(`document.querySelector('${customSlot}').value`), '4');
    await evaluate(`titanxSetupFixture.overview.available_boards[0].serial = 'DEMO-006'`);
    await waitText(message,'板卡或槽位已变化','a replacement at the same port cancels the old preview');
    assert.match(await text('#titanx-available'), /DEMO-006/);
    assert.equal(await evaluate("!!document.querySelector('#titanx-add-submit')"), false);
    assert.equal((await requests('titanx-add-board')).length,2);
    await evaluate('titanxSetupFixture.overview.boards = []; void 0');
    await click('#titanx-refresh');
    await waitText('#titanx-identity-help','确认硬件板号','no confirmed identity');
    assert.equal(await evaluate(`document.querySelector('${boards}:nth-child(3) button').disabled`), true);
    await click('#titanx-connection-tab');
    assert.equal(await evaluate(`document.querySelector('#titanx-connection').checkVisibility()`), true);
    await click('#titanx-close');

    await evaluate('titanxSetupFixture.holdStatus = true');
    await openFromSettings();
    await until(() => evaluate(`titanxSetupFixture.pending.some(request => request.kind === 'status')`), 'delay the former dialog’s state read');
    await click('#titanx-close');
    await until(() => evaluate('titanxSetupFixture.pending[0].signal.aborted'), 'closing cancels the previous state request');
    await evaluate(`titanxSetupFixture.phase = 'unauthorized'`);
    await openFromSettings();
    await waitText(message,'只有主访问凭证可以管理系统配置','unauthorized status hides setup and install controls');
    await evaluate(`titanxSetupFixture.pending.shift().resolve(Response.json({...titanxSetupFixture.station,node_id:'outdated node'}));`);
    await paint();
    assert.deepEqual(await evaluate(`['${initial}','#titanx-readback','${install}','#titanx-reload'].map(selector => document.querySelector(selector).hidden)`),
      [true,true,true,false]);
    assert.equal(await text(message), '只有主访问凭证可以管理系统配置');
    await click('#titanx-close');

    await evaluate("titanxSetupFixture.phase = 'layout'");
    await openFromSettings();
    await waitText('#titanx-boards','Board3','physical position hints for current controllers only');
    assert.deepEqual(await readSlots(), [['A','1'],['B','2'],['Z','3'],['C','4']]);
    assert.doesNotMatch(await text('#titanx-boards'), /Board1/);
    assert.match(await text('#titanx-boards'), /Board0.*第 4 层.*OTG 07.*UART 08/s);
    assert.match(await text('#titanx-boards'), /控制器 2.*Board3.*第 1 层.*OTG 01.*UART 02/s);
    await click('#titanx-slot-order button[data-order=usb]');
    assert.deepEqual(await readSlots(), [['Z','1'],['B','2'],['A','3'],['C','4']]);
    await click('#titanx-slot-order button[data-order=layer]');
    assert.deepEqual(await readSlots(), [['B','1'],['A','2'],['Z','3'],['C','4']]);
    await rpc('Emulation.setDeviceMetricsOverride', {width:1440,height:1200,deviceScaleFactor:1,mobile:false});
    await evaluate("document.querySelector('#titanx-form').scrollIntoView({block:'start'})");
    await paint();
    if (saveScreenshot) await saveScreenshot('titanx-slot-order.png');
    await rpc('Emulation.setDeviceMetricsOverride', {width:390,height:844,deviceScaleFactor:1,mobile:true});
    await evaluate("document.querySelector('#titanx-slot-order').scrollIntoView({block:'start'})");
    await paint();
    assert.ok(await evaluate(`['#titanx-slot-order','#titanx-boards','#titanx-submit'].every(selector => {
      const el = document.querySelector(selector);
      return el.scrollWidth <= el.clientWidth + 1 && el.getBoundingClientRect().right <= innerWidth;
    }) && document.querySelector('#titanx-submit').getBoundingClientRect().bottom <= innerHeight`));
    if (saveScreenshot) await saveScreenshot('titanx-slot-order-mobile.png');
    await rpc('Emulation.setDeviceMetricsOverride', {width:1440,height:960,deviceScaleFactor:1,mobile:false});
    await fill(input('mcp_token'), 'layout-mcp');
    await fill(input('agent_key'), 'layout-node');
    await fill(slotInputs + '[data-serial=A]', '1');
    assert.equal(await evaluate("document.querySelector('#titanx-submit').disabled"), true);
    assert.match(await text(message), /不重复的槽位号/);
    await fill(slotInputs + '[data-serial=A]', '65536');
    assert.equal(await evaluate("document.querySelector('#titanx-submit').disabled"), true);
    await fill(slotInputs + '[data-serial=A]', '21');
    await evaluate(`document.querySelectorAll('${boardChecks}')[0].click()`);
    assert.deepEqual(await readSlots(), [['A','21'],['Z','3'],['C','4']]);
    assert.deepEqual(await evaluate('titanxSetupFixture.wiring'), {action:'list'});
    assert.equal((await requests('titanx-initialize')).length, 1, 'draft edits never transmit credentials');
    await click('#titanx-submit');
    await waitText('#titanx-summary', 'pc-fixture', 'saved manual numbering');
    assert.deepEqual((await requests('titanx-initialize')).at(-1).configuration, {
      mode:'personal',api_url:platform,broker,allow_plain_mqtt:false,agent_key:'layout-node',mcp_token:'layout-mcp',
      slots:{3:'Z',4:'C',21:'A'},
    });
    await click('#titanx-close');
    await click('.settings-header button:last-child');

    await evaluate(`titanxSetupFixture.phase = 'unconfigured'`);
    await click('#grid > .dev[data-key="demo-k3"]');
    await click('#b-board-tests');
    await until(() => evaluate(`document.querySelector('#board-tests-dialog').open &&
      !!document.querySelector('#board-tests-team-tab')`), 'open the on-demand case library');
    await click('#board-tests-team-tab');
    await click('#titanx-setup-open');
    await until(() => evaluate(`document.querySelectorAll('.tx-pick-board input[type="checkbox"]').length === 2`),
      'show the candidate boards for first setup');
    assert.deepEqual(await evaluate(`Array.from(document.querySelectorAll('.tx-pick-board input[type="checkbox"]'),
      input => input.checked)`), [true, false]);
    await click('#titanx-close');

    await evaluate(`titanxSetupFixture.phase = 'personal'`);
    await click('#titanx-setup-open');
    await waitText(initial, 'MCP 个人密钥', 'personal setup');
    assert.deepEqual(await evaluate("Array.from(document.querySelectorAll('#titanx-boards .tx-desktop-policy'), el => el.textContent)"),
      ['桌面未授权', '桌面未配置']);
    assert.match(await text(initial), /全部设备的维护者授权/);
    assert.match(await text('#titanx-node-help'), /按节点 ID 查找本机。已绑定就用原令牌。首次接入点「生成令牌」.*「生成」.*「复制」/);
    assert.match(await text('#titanx-node-preview'), /pc-fixture/);
    await fill(input('api_url'), 'https://other.example.test');
    assert.equal(await evaluate("!!document.querySelector('#titanx-node-preview')"), false);
    await fill(input('api_url'), 'https://example.test/private?token=fixture');
    assert.equal(await evaluate("document.querySelectorAll('#titanx-form a').length"), 0);
    await fill(input('api_url'), platform + '/open/mcp');
    assert.match(await text('#titanx-node-preview'), /pc-fixture/);
    await fill(input('api_url'), platform);
    assert.deepEqual(await evaluate(`[...document.querySelectorAll('${initial} a')].map(link => link.href)`),
      [platform + '/mcp', platform + '/personal']);
    assert.equal(await evaluate(`!!document.querySelector('${input('allow_plain_mqtt')}')`), false);
    const mcp = input('mcp_token'), node = input('agent_key');
    for (const selector of [mcp, node]) {
      assert.equal(await evaluate(`document.querySelector('${selector}').type`), 'password');
    }
    await fill(mcp, 'sample-mcp');
    await fill(node, 'sample-node');
    await click('#titanx-submit');
    await waitText('#titanx-summary', 'pc-fixture', 'saved personal node');
    assert.deepEqual((await requests('titanx-initialize')).at(-1).configuration, {
      mode:'personal', api_url:platform, broker, slots:{1:'DEMO-002'}, mcp_token:'sample-mcp',
      agent_key:'sample-node', allow_plain_mqtt:false,
    });
    assert.doesNotMatch(await text('#titanx-setup'), /sample-mcp|sample-node|COM |实验室编号/);
    const writes = (await requests('titanx-initialize')).length;
    await evaluate(`Object.assign(titanxSetupFixture.personalStation, {
      worker_state:'active',platform_state:'unconfirmed',applied_slots:{1:'DEMO-002'},
      local_board_states:{'DEMO-002':'adb_verified'},registered:[],reported_slots:[],available_boards:[],next_slot:2
    }); void 0`);
    await waitText('#titanx-platform-state', '未匹配', 'read back the new personal profile without resubmitting it');
    assert.equal(await text('#titanx-worker-state'), '运行中');
    assert.match(await text(boards), /平台未匹配.*本机 ADB 已确认/s);
    assert.match(await text(boards), /桌面授权待确认/);
    assert.match(await text('#titanx-match-help'), /原记录的节点令牌/);
    assert.equal(await evaluate("document.querySelector('#titanx-match-help a').href"), platform + '/personal');
    if (saveScreenshot) await saveScreenshot('titanx-personal-pending.png');
    await evaluate(`titanxSetupFixture.personalStation.local_board_states['DEMO-002'] = 'adb_unverified'`);
    await click('#titanx-refresh');
    await waitText('#titanx-match-help', 'USB 数据线', 'an unverified local ADB connection has its own remedy');
    assert.doesNotMatch(await text('#titanx-match-help'), /节点令牌/);
    await evaluate(`titanxSetupFixture.personalStation.local_board_states['DEMO-002'] = 'adb_verified'`);
    await click('#titanx-refresh');
    await waitText('#titanx-match-help', '节点令牌', 'restore waiting for the platform');
    await evaluate('titanxSetupFixture.holdStatus = true');
    await until(() => evaluate("titanxSetupFixture.pending.some(request => request.kind === 'status')"), 'hold background status read');
    await click('#titanx-connection-tab');
    assert.equal(await evaluate('titanxSetupFixture.pending[0].signal.aborted'), true);
    assert.equal(await evaluate(`[...document.querySelectorAll('#titanx-connection input[type=password]')].every(el => !el.value)`), true);
    const agentField = maintenance + ' [name="agent_key"]';
    await fill(agentField, 'fixture-original');
    await evaluate(`titanxSetupFixture.pending.shift().resolve(Response.json(titanxSetupFixture.station))`);
    await paint();
    assert.equal(await evaluate(`document.querySelector('${agentField}').value`), 'fixture-original');
    await click(maintenance + ' button[type="submit"]');
    await waitText(message, '连接配置已保存', 'save only the node credential');
    assert.deepEqual((await requests('titanx-maintain')).at(-1), {
      action:'titanx-maintain',operation:'connection',connection:{agent_key:'fixture-original'},revision:'personal-revision',
    });
    assert.equal(await evaluate("document.querySelector('#titanx-board-panel').checkVisibility()"), true);
    await evaluate(`Object.assign(titanxSetupFixture.personalStation, {
      platform_state:'online',board_states:{'DEMO-002':'idle'},reported_slots:['1'],registered:['DEMO-002'],
      local_board_states:{'DEMO-002':'serial_adb'},reported_channels:{'DEMO-002':['uart','adb','ssh']},
      desktop_access:{'DEMO-002':'disabled'}
    }); void 0`);
    await waitText('#titanx-platform-state', '在线', 'the next heartbeat confirms the matching board');
    assert.match(await text(boards), /已匹配.*空闲/s);
    assert.match(await text(boards), /串口 · ADB · SSH/);
    assert.match(await text(boards), /桌面未授权/);
    assert.match(await text('#titanx-readback'), /持续上报新增串口输出/);
    assert.equal(await evaluate("!!document.querySelector('#titanx-match-help')"), false);
    assert.equal((await requests('titanx-initialize')).length, writes);
    if (saveScreenshot) await saveScreenshot('titanx-personal-matched.png');
    await evaluate('DeckLabI18n.setLocale("en")');
    assert.equal(await text('#titanx-profile'), 'Personal devices');
    assert.match(await text(boards), /Matched on TitanX/);
    assert.equal(await text('#titanx-node-name'), 'pc-fixture');
    await evaluate('DeckLabI18n.setLocale("zh-CN")');
    await click('#titanx-board-panel .tx-desktop-help summary');
    assert.match(await text('#titanx-board-panel .tx-desktop-help'), /有该板操作权限的 AI 默认可以使用桌面.*USB ADB.*连接设置.*同时影响 TitanX 和其他持有该板授权的 Agent/s);
    if (saveScreenshot) await saveScreenshot('titanx-desktop-settings.png');
    await evaluate(`titanxSetupFixture.personalStation.reported_channels['DEMO-002'] = ['adb'];
      titanxSetupFixture.personalStation.desktop_access['DEMO-002'] = 'allowed'`);
    await click('#titanx-refresh');
    await waitText(boards, '平台未收到串口地址', 'a local serial connection alone does not imply a platform terminal');
    assert.match(await text(boards), /桌面已授权/);
    await evaluate(`titanxSetupFixture.personalStation.reported_channels['DEMO-002'] = ['uart'];
      titanxSetupFixture.personalStation.desktop_access['DEMO-002'] = 'unconfigured'`);
    await click('#titanx-refresh');
    await waitText('#titanx-registered .tx-channels', '串口', 'serial only board');
    assert.match(await text(boards), /桌面未配置/);
    assert.doesNotMatch(await text(boards), /平台未收到串口地址/);
    await evaluate(`Object.assign(titanxSetupFixture.personalStation, {
      slots:{1:'DEMO-002',2:'DEMO-001',3:'DEMO-003'},paused_slots:['3'],
      local_board_states:{'DEMO-002':'adb_verified','DEMO-001':'adb_unverified'}
    }); void 0`);
    await click('#titanx-refresh');
    await waitText('#titanx-platform-state', '1/2 在线', 'count matched boards without counting paused slots');
    assert.equal(await evaluate(`document.querySelectorAll('${boards}').length`), 1, 'board entry still shows only the selected board');
    await click('#titanx-close');

    await until(() => evaluate(`!!document.querySelector('#board-tests-team-create #team-new')`), 'personal catalogue applied on dialog close');
    await evaluate(`titanxSetupFixture.phase = 'plain'`);
    await click('#titanx-setup-open');
    await waitText(initial, 'MCP 个人密钥', 'personal setup on an isolated network');
    await paint();
    if (saveScreenshot) await saveScreenshot('titanx-personal-setup.png');
    await rpc('Emulation.setDeviceMetricsOverride', {width:390,height:844,deviceScaleFactor:1,mobile:true});
    await paint();
    assert.ok(await evaluate(`(() => {
      const form = document.querySelector('${initial}');
      return form.scrollWidth <= form.clientWidth + 1;
    })()`), 'personal setup fits the mobile dialog');
    if (saveScreenshot) await saveScreenshot('titanx-personal-mobile.png');
    await rpc('Emulation.setDeviceMetricsOverride', {width:1440,height:960,deviceScaleFactor:1,mobile:false});
    await paint();
    await fill(mcp, 'sample-mcp');
    await fill(node, 'sample-node');
    const plain = input('allow_plain_mqtt');
    const before = (await requests('titanx-initialize')).length;
    await click('#titanx-submit');
    assert.equal((await requests('titanx-initialize')).length, before, 'TCP requires consent');
    await click(plain);
    await fill(input('broker'), 'tcp://other.example.test:1883');
    assert.equal(await evaluate(`document.querySelector('${plain}').checked`), false, 'consent cannot move to another broker');
    await fill(input('broker'), 'tcp://mqtt.example.test:1883');
    await click(plain);
    await click('#titanx-submit');
    await waitText('#titanx-summary', 'pc-fixture', 'personal connection');
    assert.equal((await requests('titanx-initialize')).at(-1).configuration.allow_plain_mqtt, true);
    await evaluate(`Object.assign(titanxSetupFixture.personalStation, {personal_supported:false,
      worker_warning:'旧执行器授权尚未收回。请先确认原板卡空闲并等待复查。'}); void 0`);
    await click('#titanx-refresh');
    await waitText(message, '旧执行器授权尚未收回', 'worker warnings remain visible alongside update instructions');
    if (saveScreenshot) await saveScreenshot('titanx-personal-update.png');
    await click('#titanx-connection-tab');
    const changes = (await requests('titanx-maintain')).length;
    await evaluate('titanxSetupFixture.allowPause = false; DeckLabI18n.setLocale("en")');
    await waitText(message, 'The previous worker grant', 'worker warning in English');
    assert.match(await text(message), /Update the TitanX component/);
    await click('#titanx-disconnect');
    assert.match(await evaluate('titanxSetupFixture.confirmation'), /Disconnect this personal node.*node ID changes/);
    assert.equal((await requests('titanx-maintain')).length, changes);
    await evaluate('titanxSetupFixture.allowPause = true; DeckLabI18n.setLocale("zh-CN")');
    await click('#titanx-disconnect');
    await waitText(initial, 'MCP 个人密钥', 'disconnect returns to setup');
    assert.doesNotMatch(await text('#titanx-setup'), /实验室|COM |服务器 100/);
    assert.ok(await evaluate(`[...document.querySelectorAll('#titanx-form input[type=password]')].every(el => !el.value)`));
    assert.match(await evaluate('titanxSetupFixture.confirmation'), /保留节点绑定.*沿用原节点令牌.*节点 ID 改变请生成新令牌/);
    assert.deepEqual((await requests('titanx-maintain')).at(-1), {
      action:'titanx-maintain', operation:'disconnect', revision:'personal-revision',
    });
    await click('#titanx-close');

    await until(() => evaluate(`!document.querySelector('#board-tests-team-create #team-new')`), 'catalogue is unconfigured after disconnect');
    await evaluate(`titanxSetupFixture.phase = 'configured';
      titanxSetupFixture.station.worker_state = 'inactive'; titanxSetupFixture.station.platform_state = 'offline';`);
    await click('#titanx-setup-open');
    await waitText('#titanx-scope','当前板卡','the case-library route scopes the station to the current board');
    assert.equal(await evaluate(`document.querySelectorAll('${boards}').length`), 1);
    assert.match(await text(boards), /DEMO-002.*槽位 1.*已暂停/s);
    assert.equal(await text('#titanx-worker-state'), '未启动');
    assert.equal(await text('#titanx-platform-state'), '离线');
  } finally {
    await rpc('Emulation.setDeviceMetricsOverride', {width:1440,height:960,deviceScaleFactor:1,mobile:false});
    await evaluate(`(() => {
      const fixture = titanxSetupFixture;
      for (const {resolve} of fixture.pending) resolve(Response.json({error:'fixture finished'},{status:409}));
      window.fetch = fixture.original;
    })()`);
    await rpc('Page.reload');
    await until(() => evaluate(`typeof titanxSetupFixture === 'undefined' && document.querySelectorAll('#grid > .dev').length === 3`),
      'restore the demo workbench');
  }
  console.log('ok - TitanX setup entries, scoped component installation, personal setup, clear settings, revisions, offline slot addition, paused slots, unauthorized status and mobile layout');
};
