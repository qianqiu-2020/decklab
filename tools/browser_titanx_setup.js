'use strict';
// Use the real settings and case-library entries with simulated TitanX HTTP replies.
const assert = require('node:assert/strict');

module.exports = async function titanxSetup({evaluate, rpc, until}) {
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
    const candidates = [{serial:'DEMO-002',label:'Pico fixture',online:true,project:'K3'},
      {serial:'DEMO-001',label:'K1 fixture',online:false,project:'K1'}];
    const available = [{serial:'DEMO-003',label:'Offline fixture',online:false,project:'Buildroot'}];
    const station = fixture.station = {configured:true,node_id:'fixture-station',lab_id:12,lab_name:'Fixture lab',
      first_com:90,next_slot:3,revision:'revision-1',worker_state:'active',platform_state:'online',
      slots:{1:'DEMO-002',2:'DEMO-001'},registered:['DEMO-002','DEMO-001'],paused_slots:['2'],
      applied_slots:{1:'DEMO-002'},board_states:{'DEMO-002':'busy','DEMO-001':'idle'},available_boards:available,
      connection:{lab_id:12,api_url:${JSON.stringify(platform)},broker:${JSON.stringify(broker)},project:'K3',username:'',accept_dispatch:true}};
    const environment = {TEAM_CATALOGUE_URL:'',TEAM_CATALOGUE_TOKEN:{$redacted:true}};
    window.confirm = () => fixture.allowPause;
    window.fetch = async (input, options) => {
      const url = new URL(typeof input === 'string' ? input : input.url, location.origin);
      if (url.pathname === '/api/team-test-cases') return reply({configured:true,groups:[],page:1,page_size:20,total:0,cases:[]});
      if (url.pathname === '/api/components/titanx/install') {
        const body = JSON.parse(options.body);
        fixture.installs.push(body);
        if (Object.keys(body).length !== 1 || body.version !== ${JSON.stringify(version)}) return reply({error:'fixture refused installer body'},400);
        if (!fixture.allowInstall) return reply({error:'请在控制机本机的 DeckLab 网页更新'},403);
        fixture.phase = 'unconfigured';
        return reply({ok:true,state:'installer-opened'});
      }
      if (url.pathname !== '/api/settings') return original(input, options);
      if (!options || options.method !== 'POST') return reply({revision:'fixture',active_revision:'fixture',document_names:[],
        fields:Object.keys(environment).map(name => ({name,secret:name.endsWith('_TOKEN')})), configuration:{environment,documents:{}}});
      const {client_id,...body} = JSON.parse(options.body);
      fixture.requests.push(body);
      switch (body.action) {
        case 'titanx-status':
          if (fixture.holdStatus) {
            fixture.holdStatus = false;
            return new Promise(resolve => fixture.pending.push({kind:'status',resolve,signal:options.signal}));
          }
          if (fixture.phase === 'unauthorized') return reply({error:'只有主访问凭证可以管理系统配置'},403);
          if (fixture.phase.endsWith('-component')) return reply({component:{version:${JSON.stringify(version)},local_install:fixture.phase === 'local-component'}});
          if (fixture.phase === 'unconfigured') return reply({configured:false,node_id:station.node_id,boards:candidates});
          return reply(station);
        case 'titanx-labs':
          if (body.api_token === 'fixture-old') return new Promise(resolve => fixture.pending.push({kind:'labs',resolve,signal:options.signal}));
          return reply({labs:[{id:12,name:'Fixture lab'}]});
        case 'titanx-initialize':
          fixture.phase = 'configured';
          return reply(station);
        case 'titanx-add-board':
          if (body.revision !== station.revision || body.slot !== station.next_slot
              || body.com !== station.first_com + body.slot - 1
              || !station.available_boards.some(item => item.serial === body.serial)) {
            return reply({error:'fixture rejected the board mapping'},409);
          }
          station.slots[body.slot] = body.serial;
          station.available_boards = station.available_boards.filter(item => item.serial !== body.serial);
          station.next_slot++;
          station.revision = 'revision-' + (Number(station.revision.split('-')[1]) + 1);
          return reply(station);
        case 'titanx-maintain':
          if (body.revision !== station.revision) return reply({error:'fixture stale revision'},409);
          station.revision = 'revision-' + (Number(station.revision.split('-')[1]) + 1);
          if (body.operation === 'pause') {
            station.paused_slots.push(body.slot);
            delete station.applied_slots[body.slot];
          } else if (body.operation === 'resume') {
            station.paused_slots = station.paused_slots.filter(slot => slot !== body.slot);
            station.applied_slots[body.slot] = body.serial;
          } else if (body.operation === 'connection') Object.assign(station.connection, body.connection);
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
    assert.equal(await evaluate(`document.querySelector('#titanx-all').indeterminate &&
      document.querySelectorAll('#titanx-boards .tx-pick-board input:not([type="checkbox"])')[1].disabled`), true);
    await evaluate(`document.querySelectorAll('${boardChecks}')[1].click()`);
    await fill(input('api_url'), platform);
    await fill(input('api_token'), 'fixture-old');
    await click('#titanx-labs');
    await until(() => evaluate(`titanxSetupFixture.pending.some(request => request.kind === 'labs')`), 'delay the first laboratory list');
    await fill(input('api_token'), 'fixture-new');
    assert.equal(await evaluate('titanxSetupFixture.pending[0].signal.aborted'), true);
    await click('#titanx-labs');
    await until(() => evaluate(`document.querySelector('${input('lab_id')}').value === '12'`), 'use the latest token’s laboratory');
    await evaluate(`titanxSetupFixture.pending.shift().resolve(Response.json({labs:[{id:99,name:'Outdated lab'}]}));`);
    await paint();
    assert.equal(await evaluate(`document.querySelector('${input('lab_id')}').value`), '12');
    assert.doesNotMatch(await text(input('lab_id')), /Outdated lab/);
    await fill(input('broker'), broker);
    await fill(input('project'), 'K3');
    await fill(input('first_com'), '65535');
    assert.equal(await evaluate(`document.querySelector('#titanx-submit').disabled`), true, 'a second COM cannot overflow');
    await fill(input('first_com'), '90');
    await click(input('accept_dispatch'));
    assert.match(await text('#titanx-boards'), /槽位 1 · COM 90.*槽位 2 · COM 91/s);
    await click('#titanx-submit');
    await waitText(boards + ':nth-child(2)','已暂停','configured slots remain visible while paused');
    assert.deepEqual(await requests('titanx-initialize'), [{action:'titanx-initialize',configuration:{
      slots:{1:'DEMO-002',2:'DEMO-001'},projects:{1:'K3',2:'K1'},first_com:90,lab_id:12,accept_dispatch:true,
      api_url:platform,api_token:'fixture-new',node_id:'fixture-station',broker,project:'K3',
    }}]);
    assert.equal(await text('#titanx-worker-state'), '运行中');
    assert.match(await text(boards + ':first-child'), /DEMO-002.*槽位 1 · COM 90.*已登记.*运行中/s);
    await click('#titanx-add-panel > summary');
    assert.equal(await text('#titanx-add-preview'), '槽位 3 · COM 92 · 服务器 100');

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
    assert.match(await text(boards + ':first-child'), /槽位 1 · COM 90.*已登记/s);

    await click('#titanx-connection-tab');
    assert.deepEqual(await evaluate(`(() => {
      const fields = document.querySelector('${maintenance}').elements;
      return [fields.api_url.readOnly,fields.lab_id.readOnly,fields.api_token.value,fields.password.value];
    })()`), [true,true,'','']);
    await click(maintenance + ' button[type="submit"]');
    await waitText(message,'连接配置没有改动','unchanged settings do not send a mutation');
    await fill(maintenance + ' [name="broker"]', 'ssl://mqtt2.example.test:8883');
    await click(maintenance + ' button[type="submit"]');
    await waitText(message,'连接配置已保存','connection update was applied and read back');
    assert.deepEqual((await requests('titanx-maintain')).at(-1), {action:'titanx-maintain',operation:'connection',
      connection:{broker:'ssl://mqtt2.example.test:8883'},revision:'revision-3'});
    await rpc('Emulation.setDeviceMetricsOverride', {width:390,height:844,deviceScaleFactor:1,mobile:true});
    assert.ok(await evaluate(`['#titanx-setup','#titanx-connection-tab','#titanx-close'].every(selector => {
      const bounds = document.querySelector(selector).getBoundingClientRect();
      return bounds.width > 0 && bounds.left >= 0 && bounds.right <= innerWidth;
    })`), 'settings remain usable on a phone');
    await rpc('Emulation.setDeviceMetricsOverride', {width:1440,height:960,deviceScaleFactor:1,mobile:false});
    await click('#titanx-boards-tab');
    assert.match(await text('#titanx-add-serial'), /DEMO-003（离线）/);
    await evaluate(`if (!document.querySelector('#titanx-add-panel').open)
      document.querySelector('#titanx-add-panel > summary').click();`);
    await fill('#titanx-add-com', '91');
    assert.equal(await evaluate(`document.querySelector('#titanx-add-submit').disabled`), true, 'occupied COM cannot be reused');
    await fill('#titanx-add-com', '92');
    await click('#titanx-add-submit');
    await waitText(boards + ':nth-child(3)', '等待执行器应用', 'offline board keeps its assigned slot until readback');
    assert.deepEqual(await requests('titanx-add-board'), [{action:'titanx-add-board', node_id:'fixture-station',
      lab_id:12, serial:'DEMO-003', project:'Buildroot', slot:3, com:92, revision:'revision-4'}]);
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

    await evaluate(`titanxSetupFixture.phase = 'configured';
      titanxSetupFixture.station.worker_state = 'inactive'; titanxSetupFixture.station.platform_state = 'offline';`);
    await click('#titanx-setup-open');
    await waitText('#titanx-scope','当前板卡','the case-library route scopes the station to the current board');
    assert.equal(await evaluate(`document.querySelectorAll('${boards}').length`), 1);
    assert.match(await text(boards), /DEMO-002.*槽位 1 · COM 90.*已暂停/s);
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
  console.log('ok - TitanX setup entries, scoped component installation, laboratory race, revisions, offline slot addition, paused slots, unauthorized status and mobile layout');
};
