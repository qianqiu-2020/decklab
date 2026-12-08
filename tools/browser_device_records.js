'use strict';
// Exercise production device/record routes with synthetic peers and captured-file responses.
const assert = require('node:assert/strict');

module.exports = async function deviceRecords({evaluate, rpc, until}) {
  const click = selector => evaluate(`document.querySelector(${JSON.stringify(selector)}).click()`);
  const text = selector => evaluate(`document.querySelector(${JSON.stringify(selector)})?.textContent`);
  const open = key => click(`#grid > .dev[data-key="${key}"]`);
  const view = () => click('#b-info');
  const sessionText = '#d-activity .activity-row';
  const eventText = '#d-events .activity-row';
  const serialTab = '#d-tabs [data-kind="serial"]';
  const waitText = (selector, expected, label) => until(async () => (await text(selector))?.includes(expected), label);
  const paint = () => evaluate('new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(() => resolve(true))))');
  const typeFilter = value => evaluate(`(() => {
    const select = document.querySelector('#activity-kind');
    select.value = ${JSON.stringify(value)};
    select.dispatchEvent(new Event('change', {bubbles:true}));
  })()`);
  const sessionAction = (title, files) => evaluate(`(() => {
    if (${JSON.stringify(Boolean(files))}) recordsFixture.nextLogs = ${JSON.stringify(files || '')};
    const row = [...document.querySelectorAll('${sessionText}')].find(item => item.querySelector('code').textContent.includes(${JSON.stringify(title)}));
    row.querySelector(':scope > button').click();
  })()`);
  const openFile = file => until(() => evaluate(`document.querySelector('#d-in').disabled &&
    document.querySelector('#archive-pages .archive-line')?.textContent === ${JSON.stringify('archived fixture ' + file)}`),
  'open file ' + file);
  const adbFile = 'adb-adb-fixture-completed-20260102.log';
  const sshNewest = 'ssh-ssh-fixture-completed-20260103.log';

  await evaluate(`(() => {
    const fetchLive = window.fetch, Events = window.EventSource, Term = window.Terminal;
    const time = 1767323045;
    const fixture = window.recordsFixture = {fetchLive, Events, Term, requests:[], pending:[], path:'2-3.1', infoByKey:{}};
    const make = (sid, kind, title, status, actor, extra) => ({sid,kind,title,status,actor,
      started:time, ip:kind === 'adb' ? 'usb-fixture' : '192.0.2.42', ...extra});
    const peers = [make('adb-fixture-live','adb','USB ADB','active','operator'),
      make('ssh-fixture-live','ssh','SSH live peer','active','operator')];
    const completed = [make('adb-fixture-completed','adb','Finished ADB','completed','device-agent/fixture',{exit_code:7}),
      make('ssh-fixture-completed','ssh','Finished SSH','closed','operator')];
    const events = [{id:1,action:'identified',actor:'device-agent/fixture',ts:time,detail:'serial <fixture> & USB'},
      {id:2,action:'fixture-custom-action',ts:time-1,detail:'original action detail'}];
    const olderEvents = [{id:3,action:'session-release',actor:'operator',ts:time-2,detail:'older activity record'}];
    const files = [{name:${JSON.stringify(adbFile)}},{name:${JSON.stringify(sshNewest)}},
      {name:'ssh-ssh-fixture-completed-20260101.log'},{name:'ssh-ssh-fixture-completed-not-a-day.log'}];
    window.Terminal = class extends Term { constructor(...args) { super(...args); fixture.terminal = this; } };
    window.EventSource = function (input, options) {
      const params = new URL(input, location.origin).searchParams;
      const sid = params.get('sid');
      const peer = params.get('key') === 'demo-k3' && peers.find(row => row.sid === sid);
      if (!peer) return new Events(input, options);
      const stream = {closed:false, close() { this.closed = true; }};
      queueMicrotask(() => {
        if (stream.closed) return;
        const output = 'live fixture ' + peer.kind + '\\r\\n';
        stream.onmessage?.({data:JSON.stringify({key:'demo-k3',sid,off:output.length,alive:true,ip:peer.ip,
          data_b64:btoa(output), terminal_writable:false,terminal_state:{control_revision:1,controller:{actor:peer.actor}}})});
      });
      return stream;
    };
    window.fetch = async (input, options) => {
      const url = new URL(typeof input === 'string' ? input : input.url, location.origin);
      const params = url.searchParams, key = params.get('key');
      if (url.pathname === '/api/devices') {
        const response = await fetchLive(input, options);
        const result = await response.json();
        for (const board of result.devices) {
          if (!['demo-k1','demo-k3'].includes(board.key)) continue;
          const k3 = board.key === 'demo-k3';
          board.usb_wiring = {serial:{state:'identified',device:k3 ? '/dev/ttyFIXTURE3' : '/dev/ttyFIXTURE1',
            path:k3 ? '3-4.2' : '3-7',speed_mbps:12},
            adb:{state:'verified',device:'fixture adb',path:k3 ? fixture.path : '2-7',speed_mbps:5000},
            flash:{state:'registered',path:'9-9.9'}};
          board.links = {serial:{state:'connected',location:board.usb_wiring.serial.path,capabilities:['serial']}};
          if (k3) board.info = {...board.info,reported_serial:'FIXTURE-FW',
            raw:'first fixture probe\\nline two',serial_source:'eeprom-onie',...(fixture.probeInfo || {})};
          fixture.infoByKey[board.key] = board.connection_id;
        }
        return Response.json(result);
      }
      if (url.pathname === '/api/sessions' && key === 'demo-k3') {
        return Response.json({key,sessions:[{sid:'serial',kind:'serial'},...peers]});
      }
      if (url.pathname === '/api/session-resize' && peers.some(peer => peer.sid === JSON.parse(options.body).sid)) {
        return Response.json({ok:true});
      }
      if (url.pathname === '/api/activity') {
        fixture.requests.push(['activity', Object.fromEntries(params)]);
        if (key === 'demo-k1') return Response.json({sessions:[],events:[{id:8,action:'fixture-other-board',ts:time}]});
        if (fixture.holdActivity) return new Promise(resolve => fixture.pending.push({kind:'activity',resolve}));
        const rows = [...peers,...completed].filter(row => !params.get('session_kind') || row.kind === params.get('session_kind'));
        return Response.json({sessions:rows,session_total:rows.length,event_total:11,
          events:params.get('event_offset') === '10' ? olderEvents : events});
      }
      if (url.pathname === '/api/logs' && key === 'demo-k3' && fixture.nextLogs) {
        const mode = fixture.nextLogs; fixture.nextLogs = '';
        return Response.json(mode === 'error' ? {error:'fixture archive unreadable'} : {files});
      }
      if (url.pathname === '/api/log' && key === 'demo-k3' && files.some(file => file.name === params.get('file'))) {
        const file = params.get('file');
        fixture.requests.push(['file', Object.fromEntries(params)]);
        return Response.json({file,complete:true,lines:[{file,off:0,text:'archived fixture ' + file}],range:{start:0,end:70,size:70}});
      }
      if (url.pathname === '/api/hardware' && params.get('adb_binding')) {
        fixture.requests.push(['wiring', Object.fromEntries(params)]);
        if (fixture.holdWiring) return new Promise(resolve => fixture.pending.push({kind:'wiring',resolve}));
        if (fixture.wiringError) return Response.json({error:'fixture binding unavailable'},{status:409});
        fixture.path = '2-3.2';
        return Response.json({adb_binding:{connection_id:params.get('connection_id'),path:fixture.path}});
      }
      if (url.pathname === '/api/task-start') {
        const request = JSON.parse(options.body);
        if (request.kind === 'identify') {
          fixture.requests.push(['identify', request]);
          fixture.probeInfo = {ts:time+10, hostname:'reprobed-fixture',raw:'fixture probe updated\\nsecond line'};
          return Response.json({task:{id:'fixture-identify',state:'completed',result:{ok:true,identified:true,
            serial:'DEMO-002',identity_status:'confirmed',serial_source:'eeprom-onie',...fixture.probeInfo}}});
        }
      }
      return fetchLive(input, options);
    };
  })()`);

  try {
    await open('demo-k3');
    await view();
    await waitText('#d-info .dev-wiring', 'ADB / 刷机口 · 2-3.1', 'selected board exposes its merged ADB/flash path');
    assert.equal(await evaluate(`document.querySelector('#d-info').checkVisibility() &&
      document.querySelector('#b-info').getAttribute('aria-expanded') === 'true'`), true);
    const tags = () => evaluate(`Array.from(document.querySelectorAll('#d-info .dev-wiring-tag'), item => item.textContent)`);
    assert.deepEqual(await tags(), ['串口 · 3-4.2','ADB / 刷机口 · 2-3.1']);
    await click('#d-info .dev-wiring summary');
    assert.deepEqual(await evaluate(`Array.from(document.querySelectorAll('#d-info .dev-wiring-path'), node => node.textContent)`),
      ['USB 总线 3 › 主机端口 4 › 集线器端口 2','USB 总线 2 › 主机端口 3 › 集线器端口 1']);
    assert.equal(await text('#d-info .usb-topology-link-speed[data-speed-tier="super"]'), '超高速 5 Gb/s');
    assert.equal(await text('#d-info .board-link-state'), '已连接');
    assert.equal(await text('#d-info .board-link-capabilities'), '终端');
    assert.deepEqual(await evaluate(`Array.from(document.querySelectorAll('#d-info .device-info-group h3'),
      heading => heading.textContent)`), ['设备链路', '板卡身份', '网络与登录']);
    assert.match(await text('#d-info .device-info-summary'), /板载 EEPROM.*FIXTURE-FW/s);
    assert.equal(await evaluate(`document.querySelector('#d-info .device-info-probe').open`), false);
    await click('#d-info .device-info-probe summary');
    assert.equal(await evaluate(`document.querySelector('#d-info .device-info-probe').open`), true);
    assert.equal(await text('#d-info .device-info-probe pre'), 'first fixture probe\nline two');
    await evaluate('recordsFixture.wiringError = true');
    await click('#d-info .dev-wiring-actions button');
    await waitText('#d-info .dev-wiring > [role="status"]','fixture binding unavailable','ADB verification error');
    assert.equal(await evaluate(`document.querySelector('#d-info .dev-wiring-actions button').disabled`), false);
    await evaluate('recordsFixture.wiringError = false');
    await click('#d-info .dev-wiring-actions button');
    await waitText('#d-info .dev-wiring', '2-3.2', 'verified ADB location follows the refreshed status');
    assert.equal(await evaluate(`document.querySelector('#d-info .dev-wiring').open`), true);
    await click('#b-identify');
    await waitText('#d-info', 'fixture probe updated\nsecond line', 'identified probe report on the same board');
    assert.match(await text('#d-info'), /reprobed-fixture/);

    await click('#b-records');
    await click('#record-tab-sessions');
    await waitText('#d-activity', 'SSH live peer', 'session rows for the selected board');
    assert.deepEqual(await evaluate(`Array.from(document.querySelectorAll('${sessionText}'), item => [
      item.querySelector('code').textContent, item.querySelector(':scope > button').textContent])`), [
      ['ADB · usb-fixture','实时查看'], ['SSH · SSH live peer','实时查看'],
      ['ADB · Finished ADB','查看记录'], ['SSH · Finished SSH','查看记录'],
    ]);
    assert.match(await text(sessionText + ':nth-child(3) .activity-meta'), /设备助手.*已完成.*退出码 7/);
    await rpc('Emulation.setDeviceMetricsOverride', {width:390,height:844,deviceScaleFactor:1,mobile:true});
    await paint();
    assert.deepEqual(await evaluate(`['#d-info .dev-wiring','#d-info .device-info-summary','#d-activity .activity-row'].map(selector => {
      const node = document.querySelector(selector), bounds = node.getBoundingClientRect();
      return node.checkVisibility() && bounds.width > 0 && bounds.left >= 0 && bounds.right <= innerWidth + 1;
    })`), [true,true,true], 'wiring, device information and activity rows fit the mobile viewport');
    await rpc('Emulation.setDeviceMetricsOverride', {width:1440,height:960,deviceScaleFactor:1,mobile:false});
    await typeFilter('adb');
    await until(() => evaluate(`document.querySelectorAll('${sessionText}').length === 2`), 'ADB filter uses the session route');
    await typeFilter('');
    await waitText('#d-activity', 'SSH live peer', 'all session types are visible again');
    for (const [kind,title] of [['adb','usb-fixture'],['ssh','SSH live peer']]) {
      await sessionAction(title);
      await until(() => evaluate(`!!document.querySelector('#d-tabs .on[data-kind="${kind}"]') &&
        Array.from({length:recordsFixture.terminal.buffer.active.length}, (_,i) =>
          recordsFixture.terminal.buffer.active.getLine(i).translateToString(true)).includes('live fixture ${kind}')`),
      'active ' + kind + ' opens its live simulated session');
    }
    await click(serialTab);
    await sessionAction('Finished ADB', 'files');
    await openFile(adbFile);
    await click(serialTab);
    await sessionAction('Finished SSH', 'error');
    await waitText('#d-status','读取归档失败：fixture archive unreadable','archive error permits retry');
    await sessionAction('Finished SSH', 'files');
    const fileButtons = '#d-activity .activity-files button';
    await until(() => evaluate(`document.querySelectorAll('${fileButtons}').length === 2`), 'multiple days in the SSH archive');
    assert.deepEqual(await evaluate(`Array.from(document.querySelectorAll('${fileButtons}'), button => button.textContent)`),
      ['2026-01-03','2026-01-01']);
    assert.equal(await evaluate(`document.activeElement === document.querySelector('${fileButtons}')`), true);
    await rpc('Input.dispatchKeyEvent', {type:'keyDown',key:'Enter',code:'Enter',windowsVirtualKeyCode:13,text:'\r',unmodifiedText:'\r'});
    await rpc('Input.dispatchKeyEvent', {type:'keyUp',key:'Enter',code:'Enter',windowsVirtualKeyCode:13});
    await openFile(sshNewest);
    await click(serialTab);

    await click('#record-tab-events');
    await waitText(eventText, '识别完成', 'named operating action');
    assert.equal(await text(eventText + ':first-child code'), 'serial <fixture> & USB');
    assert.equal(await text(eventText + ':first-child .actor'), '设备助手');
    assert.equal(await text(eventText + ':nth-child(2) strong'), 'fixture-custom-action');
    await click('#event-next');
    await waitText(eventText, '释放终端控制权', 'older action page');
    assert.equal(await text('#event-page'), '第 2 / 2 页 · 11 条');
    await click('#event-prev');
    await waitText(eventText, '识别完成', 'back to newest action page');

    await evaluate('recordsFixture.holdActivity = recordsFixture.holdWiring = true');
    await click('#d-info .dev-wiring-actions button');
    await click('#record-tab-sessions');
    await until(() => evaluate(`['activity','wiring'].every(kind => recordsFixture.pending.some(request => request.kind === kind))`),
      'old-board verification and activity are both in flight');
    await open('demo-k1');
    await view();
    await waitText('#d-info .dev-wiring','ADB / 刷机口 · 2-7','newly selected board preserves its own USB wiring');
    await waitText('#d-events','fixture-other-board','newly selected board has its own activity');
    await evaluate(`recordsFixture.pending.splice(0).forEach(({kind,resolve}) => resolve(Response.json(kind === 'wiring'
      ? {error:'late board binding'} : {sessions:[],events:[{action:'late board activity',ts:1767323045}]})));`);
    await paint();
    assert.doesNotMatch(await text('#d-info'), /late board binding|reprobed-fixture/);
    assert.doesNotMatch(await text('#d-events'), /late board activity/);
    assert.deepEqual(await evaluate(`(() => {
      const fixture = recordsFixture;
      const activity = fixture.requests.filter(([kind]) => kind === 'activity').map(([, request]) => request);
      const identify = fixture.requests.find(([kind]) => kind === 'identify')?.[1];
      const files = fixture.requests.filter(([kind]) => kind === 'file').map(([, request]) => [request.key, request.file, request.view]);
      return [activity.some(request => request.serial === 'DEMO-002' && request.session_kind === 'adb'),
        activity.some(request => request.event_offset === '10' && request.session_offset === '0'),
        [identify?.key, identify?.serial, identify?.connection_id === fixture.infoByKey['demo-k3']], files];
    })()`), [true,true,['demo-k3','DEMO-002',true],[['demo-k3',adbFile,'preview'],['demo-k3',sshNewest,'preview']]]);
    assert.deepEqual(await evaluate(`recordsFixture.requests.filter(row => row[0] === 'wiring').map(row => [
      row[1].key,row[1].serial,row[1].connection_id === recordsFixture.infoByKey['demo-k3'],row[1].adb_binding])`),
    [['demo-k3','DEMO-002',true,'1'],['demo-k3','DEMO-002',true,'1'],['demo-k3','DEMO-002',true,'1']]);
  } finally {
    await rpc('Emulation.setDeviceMetricsOverride', {width:1440,height:960,deviceScaleFactor:1,mobile:false});
    await evaluate(`(() => {
      const fixture = recordsFixture;
      window.fetch = fixture.fetchLive; window.Terminal = fixture.Term; window.EventSource = fixture.Events;
      fixture.pending.splice(0).forEach(({resolve}) => resolve(Response.json({sessions:[],events:[]})));
    })()`);
    await rpc('Page.reload');
    await until(() => evaluate(`typeof recordsFixture === 'undefined' && document.querySelectorAll('#grid > .dev').length === 3`),
      'restore the demo workbench');
  }
  console.log('ok - device details and USB verification, active ADB/SSH, archived session days and retry, action rows and late other-board responses');
};
