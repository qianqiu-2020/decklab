'use strict';
// Real UI against the demo's production HTTP/SSE layers. Never touches boards.
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const os = require('node:os');
const {spawn} = require('node:child_process');
const {launchBrowser, stopBrowser} = require('./browser_launch');
// --measure-homepage [checkout] times a fresh normal visit and the first working filter.
const timingArg = process.argv.indexOf('--measure-homepage');
const root = timingArg >= 0 && process.argv[timingArg + 1]
  ? path.resolve(process.argv[timingArg + 1]) : path.resolve(__dirname, '..');
const profile = fs.mkdtempSync(path.join(os.tmpdir(), 'decklab-demo-browser-'));
const delay = ms => new Promise(resolve => setTimeout(resolve, ms));
let demo, chrome, ws;
const errors = [];
async function until(check, description) {
  for (let n = 0; n < 100; n++) {
    if (await check()) return;
    await delay(100);
  }
  throw new Error('Timed out: ' + description);
}
(async () => {
  demo = spawn(process.env.PYTHON || 'python3', ['decklab_demo.py', '--port', '0'], {cwd: root});
  let output = '';
  demo.stdout.on('data', chunk => { output += chunk; });
  demo.stderr.on('data', chunk => errors.push(String(chunk)));
  demo.on('error', error => errors.push(error.message));
  await until(() => /http:\/\/127.0.0.1:\d+\//.test(output), 'demo launch');
  const address = output.match(/http:\/\/127.0.0.1:\d+\//)[0];
  const launched = await launchBrowser(profile);
  chrome = launched.chrome;
  const port = launched.port;
  const tab = await (await fetch('http://127.0.0.1:' + port + '/json/new?' + encodeURIComponent(timingArg >= 0 ? 'about:blank' : address),
                                {method: 'PUT'})).json();
  ws = new WebSocket(tab.webSocketDebuggerUrl);
  await new Promise((resolve, reject) => { ws.onopen = resolve; ws.onerror = reject; });
  let id = 0;
  const pending = new Map();
  ws.onmessage = event => {
    const msg = JSON.parse(event.data);
    if (msg.id) {
      const call = pending.get(msg.id);
      if (!call) return;
      pending.delete(msg.id);
      clearTimeout(call.timer);
      msg.error ? call.reject(new Error(JSON.stringify(msg.error))) : call.resolve(msg.result);
    } else if (msg.method === 'Runtime.exceptionThrown') {
      errors.push(msg.params.exceptionDetails.exception?.description || msg.params.exceptionDetails.text);
    }
  };
  const rpc = (method, params = {}) => new Promise((resolve, reject) => {
    const mid = ++id;
    const timer = setTimeout(() => {pending.delete(mid); reject(new Error('CDP timeout: ' + method));}, 10000);
    pending.set(mid, {resolve, reject, timer});
    ws.send(JSON.stringify({id: mid, method, params}));
  });
  const evaluate = async expression => {
    const result = await rpc('Runtime.evaluate', {expression, returnByValue: true, awaitPromise: true});
    if (result.exceptionDetails) throw new Error(JSON.stringify(result.exceptionDetails));
    return result.result.value;
  };
  await rpc('Runtime.enable');
  await rpc('Page.enable');
  await rpc('Emulation.setDeviceMetricsOverride', {width: 1440, height: 960, deviceScaleFactor: 1, mobile: false});
  if (timingArg >= 0) {
    await rpc('Performance.enable');
    await rpc('Network.enable');
    await rpc('Network.setCacheDisabled', {cacheDisabled:true});
    await rpc('Page.addScriptToEvaluateOnNewDocument', {source:`
      localStorage.setItem('decklab-language','zh-CN');
      let previous;
      function checkFrame() {
        const cards = document.querySelectorAll('#grid > .dev');
        const button = document.querySelector('.overview button[data-filter="offline"]');
        if (cards.length === 3 && button && button.checkVisibility()) {
          if (previous === cards[0]) {
            const visibleMs = performance.now();
            button.click();
            const filtered = document.querySelectorAll('#grid > .dev');
            if (filtered.length === 1 && filtered[0].dataset.key === 'demo-offline' &&
                button.getAttribute('aria-pressed') === 'true') {
              window.homepageTiming = {visible_ms: visibleMs, filter_worked_ms: performance.now()};
              return;
            }
            throw new Error('First visible directory could not filter its inventory');
          }
          previous = cards[0];
        }
        requestAnimationFrame(checkFrame);
      }
      requestAnimationFrame(checkFrame);`});
    await rpc('Page.navigate', {url:address});
    await until(() => evaluate('!!window.homepageTiming && document.readyState === "complete"'), 'visible, interactive directory');
    const result = await evaluate(`(() => {
      const resources = performance.getEntriesByType('resource').filter(r => ['script','css','link','img'].includes(r.initiatorType));
      const page = performance.getEntriesByType('navigation')[0];
      return {...window.homepageTiming, html_and_assets_encoded_bytes: page.encodedBodySize +
        resources.reduce((bytes, item) => bytes + item.encodedBodySize, 0)};
    })()`);
    await rpc('HeapProfiler.collectGarbage');
    const {metrics} = await rpc('Performance.getMetrics');
    result.js_heap_bytes = metrics.find(row => row.name === 'JSHeapUsedSize').value;
    result.chromium = (await rpc('Browser.getVersion')).product;
    assert.deepEqual(errors, []);
    console.log(JSON.stringify(result));
    return;
  }
  await until(() => evaluate('document.querySelectorAll(".dev").length === 3'), 'device list');
  await evaluate('DeckLabI18n.setLocale("zh-CN")');
  await require('./browser_fleet_station')({address, profile, evaluate, rpc, until});
  if (process.argv.includes('--fleet-only')) { assert.deepEqual(errors, []); return; }
  await until(() => evaluate('!document.querySelector("#b-usb-topology").hidden'), 'USB topology entry');
  await evaluate('document.querySelector("#b-usb-topology").click()');
  await until(() => evaluate('document.querySelector("#usb-topology-status").textContent.includes("演示环境")'), 'demo USB topology status');
  assert.ok(await evaluate('document.querySelector("#usb-topology-dialog").open'));
  await evaluate('document.querySelector("#usb-topology-close").click()');
  await evaluate(`window.beforeLoginSettingsFetch = window.fetch;
    window.fetch = (url, init) => {
      if (url !== '/api/settings' || init) return beforeLoginSettingsFetch(url, init);
      const environment = {PROBE:'linux', PROBE_COMMAND:'', AUTO_CONFIGURE_SSH:window.legacyRootSsh,
        LOG_RETENTION_DAYS:'0', LOG_RETENTION_KEEP_MARKED:'1',
        SSH_USER:'root', CONSOLE_USER:'root', SSH_PASSWORD:{$redacted:true}, CONSOLE_PASSWORD:{$redacted:true}};
      const fields = Object.keys(environment).map(name => ({name, secret:name.endsWith('_PASSWORD'),
        choices:{PROBE:['linux','custom','manual'],AUTO_CONFIGURE_SSH:['0','1','false','true'],LOG_RETENTION_KEEP_MARKED:['0','1']}[name]}));
      return Promise.resolve(Response.json({revision:'fixture', active_revision:'fixture', document_names:[],
        configuration:{environment, documents:{}}, fields}));
    };`);
  for (const [legacy, value] of [['true', '1'], ['false', '0']]) {
    if (legacy === 'false') {
      await rpc('Emulation.setDeviceMetricsOverride', {width:390,height:844,deviceScaleFactor:1,mobile:true});
    }
    await evaluate(`window.legacyRootSsh = ${JSON.stringify(legacy)}; document.querySelector('#b-settings').click();`);
    await until(() => evaluate('!!document.querySelector("#settings-tab-serial")'), 'login settings');
    await evaluate('document.querySelector("#settings-tab-serial").click()');
    assert.deepEqual(await evaluate('Array.from(document.querySelector("#setting-auto-configure-ssh").options, x => [x.value, x.textContent])'),
      [['0', '关闭'], ['1', '开启']]);
    assert.equal(await evaluate('document.querySelector("#setting-auto-configure-ssh").value'), value);
    assert.equal(await evaluate('document.querySelector(".settings-save-state").textContent'), '配置已生效');
    await evaluate(`(() => { const probeSetting = document.querySelector('#setting-probe');
      probeSetting.value = 'manual'; probeSetting.dispatchEvent(new Event('change')); })()`);
    assert.ok(await evaluate('document.querySelector("#setting-auto-configure-ssh").disabled'));
    await evaluate(`(() => { const probeSetting = document.querySelector('#setting-probe');
      probeSetting.value = 'linux'; probeSetting.dispatchEvent(new Event('change')); })()`);
    assert.equal(await evaluate('document.querySelector("#setting-auto-configure-ssh").value'), value);
    assert.equal(await evaluate('document.querySelector(".settings-save-state").textContent'), '配置已生效');
    assert.deepEqual(await evaluate('Array.from(document.querySelectorAll(".settings-login-defaults tbody th"), x => x.textContent)'),
      ['Debian', 'Bianbu', 'Buildroot', '系统未识别']);
    assert.ok(await evaluate(`(() => { const table = document.querySelector('.settings-login-defaults');
      table.closest('.settings-group').open = true;
      return table.getBoundingClientRect().right <= innerWidth; })()`));
    assert.equal(await evaluate('document.querySelector("#setting-ssh-password").value'), '');
    await evaluate('document.querySelector("#settings-tab-storage").click()');
    assert.equal(await evaluate('document.querySelector("#setting-log-retention-days").value'), '0');
    assert.deepEqual(await evaluate('Array.from(document.querySelector("#setting-log-retention-keep-marked").options, x => [x.value, x.textContent])'),
      [['0', '关闭'], ['1', '开启']]);
    assert.equal(await evaluate('document.querySelector("#setting-log-retention-keep-marked").value'), '1');
    await evaluate('document.querySelector(".settings-header button").click()');
    await until(() => evaluate('!document.querySelector(".settings-dialog")'), 'settings dialog closed');
  }
  await evaluate('window.fetch = beforeLoginSettingsFetch; delete window.beforeLoginSettingsFetch; delete window.legacyRootSsh;');
  await rpc('Emulation.setDeviceMetricsOverride', {width:1440,height:960,deviceScaleFactor:1,mobile:false});
  await evaluate(`window.stationFetch = window.fetch;
    window.stationFixture = {configured:false, node_id:'demo-station', boards:[
      {serial:'DEMO-A',label:'Pico',online:true,project:'K3'},
      {serial:'DEMO-B',label:'K1',online:true,project:'K1'}]};
    window.fetch = (url,init) => url === '/api/settings' && JSON.parse(init.body).action === 'titanx-status'
      ? Promise.resolve(Response.json(stationFixture)) : stationFetch(url,init);
    DeckLabTitanX.openBoard({serial:'DEMO-A', label:'Pico'});`);
  await until(() => evaluate('document.querySelectorAll(".tx-pick-board").length === 2'), 'station board picker');
  assert.deepEqual(await evaluate('Array.from(document.querySelectorAll(".tx-pick-board [type=checkbox]"), x=>x.checked)'), [true,false]);
  await evaluate(`document.querySelector('#titanx-close').click();
    window.stationFixture = {configured:true,node_id:'demo-station',lab_id:1,lab_name:'Demo',
      worker_state:'active',platform_state:'online',first_com:1,revision:'abc',
      slots:{1:'DEMO-A',2:'DEMO-B'},registered:['DEMO-A','DEMO-B'],
      applied_slots:{1:'DEMO-A',2:'DEMO-B'},board_states:{'DEMO-A':'idle','DEMO-B':'busy'},
      connection:{lab_id:1,api_url:'https://example.test',broker:'mqtt.example.test',project:'K3'}};
    DeckLabTitanX.open();`);
  await until(() => evaluate('document.querySelectorAll("#titanx-registered li").length === 2'), 'registered station');
  for (const width of [1440,390]) {
    await rpc('Emulation.setDeviceMetricsOverride', {width,height:844,deviceScaleFactor:1,mobile:width<500});
    await evaluate('document.querySelector("#titanx-boards-tab").click()');
    assert.ok(await evaluate('document.querySelector("#titanx-board-panel").checkVisibility()'));
    assert.ok(await evaluate('document.querySelector("#titanx-registered").scrollWidth <= document.querySelector("#titanx-registered").clientWidth'));
    await evaluate('document.querySelector("#titanx-connection-tab").click()');
    assert.ok(await evaluate('document.querySelector("#titanx-maintenance").checkVisibility() && !document.querySelector("#titanx-maintain-mqtt-auth").open'));
  }
  await evaluate('document.querySelector("#titanx-close").click(); window.fetch=window.stationFetch; delete window.stationFixture; delete window.stationFetch;');
  await rpc('Emulation.setDeviceMetricsOverride', {width:1440,height:960,deviceScaleFactor:1,mobile:false});
  await evaluate('document.querySelector("#b-system-diagnostics").click()');
  await until(() => evaluate('document.querySelector("#diagnostics-body").textContent.includes("日志磁盘剩余")'), 'system diagnostics');
  await evaluate('document.querySelector("#diagnostics-close").click()');
  const imageImport = await fetch(address + 'api/image-download', {method:'POST', headers:{'Content-Type':'application/json'},
    body:JSON.stringify({url:address+'fixture.itb',name:'fixture.itb',request_id:'demo-image-observation'})});
  assert.equal(imageImport.status, 202);
  const imageTask = (await imageImport.json()).task;
  await until(async () => (await (await fetch(address+'api/task?id='+imageTask.id)).json()).task.state === 'failed', 'local image rejected');
  await evaluate(`window.originalImageFetch=window.fetch;
    window.fetch=(url,init)=>String(url).startsWith('/api/image-catalog')
      ? Promise.resolve(Response.json({entries:[],sources:[{id:'public',name:'Fixture'}]})) : originalImageFetch(url,init);
    document.querySelector('#b-image-store').click();`);
  assert.equal(await evaluate('document.querySelector("#is-task-history").open'), false);
  await evaluate('document.querySelector("#is-task-history summary").click()');
  await until(() => evaluate('document.querySelector("#is-task-list").textContent.includes("fixture.itb")'), 'image task history');
  await evaluate('document.querySelector("#is-task-list button").click()');
  await until(() => evaluate('document.querySelector("#diagnostics-body").textContent.includes("解析镜像服务器")'), 'durable failed image stage');
  assert.match(await evaluate('document.querySelector("#diagnostics-body").textContent'), /fixture\.itb/);
  await evaluate(`document.querySelector('#diagnostics-close').click();document.querySelector('#is-close').click();
    window.fetch=window.originalImageFetch;`);
  const bounds = selector => evaluate(`(() => { const r=document.querySelector(${JSON.stringify(selector)}).getBoundingClientRect();
    return {left:r.left, width:r.width, height:r.height, right:r.right}; })()`);
  const meta = await bounds('.dev .meta'), header = await bounds('.directory-columns span:nth-child(2)');
  assert.ok(Math.abs(meta.left - header.left) < 2, 'connection details line up with the column title');
  await rpc('Emulation.setDeviceMetricsOverride', {width:390,height:844,deviceScaleFactor:1,mobile:true});
  assert.ok((await bounds('.dev .meta')).right <= 390 && (await bounds('.dev .r1')).right <= 390);
  assert.equal(await evaluate('document.querySelectorAll(".directory-columns>span").length'), 4);
  assert.equal(await evaluate('document.querySelector(".dev").getAttribute("aria-keyshortcuts")'), 'Alt+ArrowUp Alt+ArrowDown');
  await rpc('Emulation.setDeviceMetricsOverride', {width:1440,height:960,deviceScaleFactor:1,mobile:false});
  assert.ok(await evaluate('Number(document.querySelector("#count-online").textContent) > 0'));
  await evaluate('window.homeSearch=document.querySelector("#device-search");homeSearch.focus()');
  await evaluate(`document.querySelector('.overview [data-filter="offline"]').click()`);
  assert.deepEqual(await evaluate('Array.from(document.querySelectorAll(".dev"), card => card.dataset.key)'), ['demo-offline']);
  assert.equal(await evaluate('document.querySelector("#device-filter").value'), 'offline');
  assert.equal(await evaluate('document.querySelector(".overview [data-filter=offline]").getAttribute("aria-pressed")'), 'true');
  await evaluate(`document.querySelector('.overview [data-filter="offline"]').click()`);
  assert.equal(await evaluate('document.querySelector("#device-filter").value'), 'all');
  await evaluate(`document.querySelector('#device-search').value='no match';
    document.querySelector('#device-search').dispatchEvent(new Event('input'));`);
  assert.equal(await evaluate('document.querySelectorAll(".dev").length'), 0);
  await evaluate('document.querySelector("#device-clear-filters").click()');
  assert.ok(await evaluate('document.activeElement === homeSearch && !homeSearch.value && document.querySelector("#device-clear-filters").hidden'));
  assert.equal(await evaluate('document.querySelectorAll(".dev").length'), 3);
  await evaluate('window.BaseTerminal = Terminal; window.Terminal = class extends BaseTerminal {constructor(...args){super(...args);window.demoTerm=this;}}');
  await evaluate(`for (const key of ['demo-k1', 'demo-k3', 'demo-k1']) {
    if (window.demoTerm) demoTerm.reset();
    document.querySelector('[data-key="' + key + '"]').click();
  }`);
  const contents = `Array.from({length: demoTerm.buffer.active.length}, (_,i) =>
    demoTerm.buffer.active.getLine(i).translateToString()).join('\\n')`;
  await until(() => evaluate('!!window.demoTerm && ' + contents + '.includes("DeckLab demo")'), 'serial output');
  await evaluate('document.querySelector("#b-device-diagnostics").click()');
  await until(() => evaluate('document.querySelector("#diagnostics-body").textContent.includes("DEMO-001")'), 'device diagnostics');
  await evaluate('document.querySelector("#diagnostics-close").click()');
  // Use Chromium key events with the real xterm focused. Switching must never send the chord to a board.
  async function chord(key, code, modifiers, repeat = false) {
    await rpc('Input.dispatchKeyEvent', {type:'keyDown',key,code,modifiers,autoRepeat:repeat});
    await rpc('Input.dispatchKeyEvent', {type:'keyUp',key,code,modifiers});
  }
  const device = () => evaluate('document.querySelector(".dev.sel")?.dataset.key');
  const order = await evaluate('Array.from(document.querySelectorAll(".dev"), card => card.dataset.key)');
  await evaluate(`window.shortcutWrites=[]; window.beforeShortcutFetch=window.fetch;
    window.fetch=function(url,...args){if(String(url).includes('/api/session-send'))shortcutWrites.push(url);return beforeShortcutFetch.call(this,url,...args)};
    demoTerm.focus();`);
  await chord('ArrowRight', 'ArrowRight', 9);
  assert.equal(await device(), order[1]);
  await chord('ArrowRight', 'ArrowRight', 9, true);
  assert.equal(await device(), order[1]);
  await chord('!', 'Digit1', 9);
  assert.equal(await device(), order[0]);
  await evaluate('document.querySelector("#b-shortcuts").click();document.querySelector("#shortcut-prev").click()');
  await chord('ArrowRight','ArrowRight',9);
  assert.match(await evaluate('document.querySelector("#shortcuts-status").textContent'), /已用于/);
  await chord('K','KeyK',10);
  assert.equal(await evaluate('document.querySelector("#shortcut-prev").textContent'), 'Ctrl + Shift + K');
  await evaluate('document.querySelector("#shortcuts-close").click();demoTerm.focus()');
  await chord('K','KeyK',10);
  assert.equal(await device(),order.at(-1));
  await evaluate('document.querySelector("#device-search").focus()');
  await chord('ArrowRight','ArrowRight',9);
  assert.equal(await device(),order.at(-1), 'editing a form must not switch boards');
  await evaluate('document.querySelector("#b-shortcuts").click();document.querySelector("#shortcuts-reset").click();document.querySelector("#shortcuts-close").click();demoTerm.focus()');
  await chord('ArrowRight','ArrowRight',9);
  assert.equal(await device(),order[0]);
  assert.equal(await evaluate('shortcutWrites.length'),0);
  await evaluate('window.fetch=window.beforeShortcutFetch');
  const workspaceWidth = (await bounds('#d-term')).width;
  await evaluate('document.querySelector("#b-device-pane").click()');
  assert.equal((await bounds('#device-pane')).width, 0);
  assert.ok((await bounds('#d-term')).width > workspaceWidth + 180);
  assert.equal(await evaluate('localStorage.getItem("decklab-pane-collapsed")'), '1');
  await rpc('Emulation.setDeviceMetricsOverride', {width:390,height:844,deviceScaleFactor:1,mobile:true});
  assert.ok((await bounds('#device-pane')).width > 0, 'phone switcher still works with a collapsed desktop list');
  await rpc('Emulation.setDeviceMetricsOverride', {width:1440,height:960,deviceScaleFactor:1,mobile:false});
  await evaluate('document.querySelector("#b-device-pane").click()');
  assert.equal((await bounds('#d-term')).width, workspaceWidth);
  await rpc('Emulation.setDeviceMetricsOverride', {width:390,height:844,deviceScaleFactor:1,mobile:true});
  assert.equal(await evaluate(`['b-send','b-agent-share','b-input-owner'].every(id => {
    const rect=document.getElementById(id).getBoundingClientRect();
    return rect.width > 0 && rect.left >= 0 && rect.right <= innerWidth;
  })`), true);
  await rpc('Emulation.setDeviceMetricsOverride', {width:1440,height:960,deviceScaleFactor:1,mobile:false});
  await evaluate('document.querySelector("#b-agent-share").click()');
  assert.equal(await evaluate('document.querySelector("#agent-share-scope").value'), 'device');
  if (await evaluate('fetch("/api/access").then(response => response.json()).then(access => access.mcp_enabled)')) {
    await evaluate('document.querySelector("#agent-share-create").click()');
    await until(() => evaluate('!document.querySelector("#agent-share-copy").hidden && !!document.querySelector("#agent-share-grants button")'), 'issued grant');
    const remote = await evaluate(`(async () => {
      const address = document.querySelector('#agent-share-url');
      address.value = location.origin; address.dispatchEvent(new Event('input'));
      const {type, url, headers} = JSON.parse(document.querySelector('#agent-share-text').value).mcpServers.decklab;
      const response = await fetch(url, {
        method: 'POST',
        headers: {...headers, 'Content-Type': 'application/json', Accept: 'application/json, text/event-stream'},
        body: JSON.stringify({jsonrpc: '2.0', id: 1, method: 'initialize',
          params: {protocolVersion: '2025-06-18', capabilities: {}, clientInfo: {name: 'DeckLab smoke', version: '1'}}})
      });
      const hello = await response.json();
      const call = method => fetch(url, {method: 'POST', headers: {...headers,
        'MCP-Protocol-Version': hello.result.protocolVersion,
        'Content-Type': 'application/json', Accept: 'application/json, text/event-stream'},
        body: JSON.stringify({jsonrpc: '2.0', ...method})});
      await call({method: 'notifications/initialized'});
      const tools = await (await call({id: 2, method: 'tools/list'})).json();
      const listed = await (await call({id: 3, method: 'tools/call',
        params: {name: 'list_devices', arguments: {}}})).json();
      const boards = listed.result?.structuredContent?.devices || [];
      // Do not send the issued credential through CDP or include it in assertion output.
      window.checkRevokedGrant = async () => (await call({id: 4, method: 'tools/list'})).status;
      return {type, path: new URL(url).pathname, status: response.status,
        hasList: tools.result?.tools.some(tool => tool.name === 'list_devices'),
        boardIds: boards.map(board => board.serial)};
    })()`);
    assert.deepEqual(remote, {type: 'http', path: '/mcp', status: 200, hasList: true,
      boardIds: [await evaluate('window.DeckLabShareSelection().serial')]});
    await evaluate('document.querySelector("#agent-share-grants button").click()');
    await until(() => evaluate('document.querySelector("#agent-share-text").hidden && !document.querySelector("#agent-share-create").disabled'), 'revoked grant cleared');
    assert.equal(await evaluate('checkRevokedGrant()'), 401, 'revoked HTTP MCP grants cannot list tools');
    await evaluate('delete window.checkRevokedGrant');
    console.log('ok - Chromium Streamable HTTP MCP: initialize, list scoped tools, list one granted board and revoke');
  } else {
    assert.ok(!process.argv.includes('--require-mcp'), 'the requested HTTP MCP acceptance needs a working MCP runtime');
    assert.ok(await evaluate('document.querySelector("#agent-share-create").disabled && !!document.querySelector("#agent-share-mcp-status").textContent'), 'unavailable MCP must prevent minting an unusable grant');
  }
  await evaluate('document.querySelector("#agent-share-close").click()');
  await evaluate('demoTerm.paste("uname -a")');
  await until(() => evaluate(contents + '.includes("root@demo-k1:~# uname -a")'), 'echo before Enter');
  await evaluate('demoTerm.paste("\\r")');
  await until(() => evaluate(contents + '.includes("GNU/Linux")'), 'input POST and output SSE');
  const terminalGrid = () => evaluate('[demoTerm.cols,demoTerm.rows,demoTerm.options.fontSize]');
  const beforeRecords = await terminalGrid();
  await evaluate(`window.recordsTerminalResizes = 0;
    demoTerm.onResize(() => recordsTerminalResizes++);
    document.querySelector('#b-records').click();`);
  await until(() => evaluate('!!document.querySelector("#d-logs details[open] .boot-row")'), 'archive list');
  const handle = await bounds('#records-resize');
  const dragX = handle.left + handle.width / 2;
  const dragY = await evaluate('document.querySelector("#records-resize").getBoundingClientRect().top + 50');
  await rpc('Input.dispatchMouseEvent', {type:'mousePressed',x:dragX,y:dragY,button:'left',buttons:1,clickCount:1});
  await rpc('Input.dispatchMouseEvent', {type:'mouseMoved',x:dragX-240,y:dragY,button:'left',buttons:1});
  await rpc('Input.dispatchMouseEvent', {type:'mouseReleased',x:dragX-240,y:dragY,button:'left',clickCount:1});
  assert.ok((await bounds('#d-records')).width > 550, 'side panel can be widened while the terminal is open');
  assert.ok(await evaluate(`(() => { const viewport = document.querySelector('.terminal-scroll');
    viewport.scrollLeft = 100;
    return viewport.scrollLeft >= 100;
  })()`), 'hidden columns remain reachable by horizontal scrolling');
  assert.deepEqual(await terminalGrid(), beforeRecords);
  await evaluate('document.querySelector("#record-tab-sessions").focus()');
  await rpc('Input.dispatchKeyEvent', {type:'keyDown', key:'End', code:'End'});
  await rpc('Input.dispatchKeyEvent', {type:'keyUp', key:'End', code:'End'});
  assert.equal(await evaluate('document.activeElement.id'), 'record-tab-events');
  await evaluate('document.querySelector("#b-tasks").click()');
  assert.equal(await evaluate('document.querySelector("#history-tabs").hidden'), true);
  await evaluate('document.querySelector("#b-records-close").click()');
  assert.equal(await evaluate('document.activeElement.id'), 'b-tasks');
  await delay(300);
  assert.deepEqual(await terminalGrid(), beforeRecords);
  assert.equal(await evaluate('recordsTerminalResizes'), 0);
  await evaluate('document.querySelector("#terminal-tools-trigger").click(); document.querySelector("#b-commands").click()');
  assert.equal(await evaluate('document.querySelector("#record-panel-commands").hidden'), false);
  await evaluate('document.querySelector("#b-records").click()');
  await rpc('Emulation.setDeviceMetricsOverride', {width:390,height:844,deviceScaleFactor:1,mobile:true});
  assert.equal(await evaluate(`Array.from(document.querySelectorAll('#history-tabs button,#b-records-close')).every(b=>{
    const r=b.getBoundingClientRect(); return r.width>0 && r.left>=0 && r.right<=innerWidth && r.bottom<=innerHeight;
  })`), true);
  await rpc('Emulation.setDeviceMetricsOverride', {width:1440,height:960,deviceScaleFactor:1,mobile:false});
  assert.equal(await evaluate('document.querySelectorAll("#d-logs details[open]").length'), 1);
  await evaluate('document.querySelector("#d-logs details:nth-child(2) summary").click()');
  await until(() => evaluate('!!document.querySelector("#d-logs details:nth-child(2) .boot-row")'), 'earlier boot list');
  await evaluate('document.querySelector("#d-logs details:nth-child(2) .boot-row").click()');
  await until(() => evaluate('document.querySelector("#d-in").disabled && document.querySelector("#d-tabs").textContent.includes("启动 #")'), 'read-only boot tab');
  await until(() => evaluate('!document.querySelector("#archive-position").hidden'), 'whole boot position');
  await evaluate('document.querySelector("#archive-position-seek").focus()');
  await rpc('Input.dispatchKeyEvent', {type:'keyDown', key:'End', code:'End'});
  await rpc('Input.dispatchKeyEvent', {type:'keyUp', key:'End', code:'End'});
  await until(() => evaluate('document.querySelector("#archive-position-value").textContent==="100%"'
    + ' && document.querySelector("#archive-later").hidden'), 'seek to the end of the archived boot');
  await evaluate('document.querySelector("#d-tabs button").click()');
  await until(() => evaluate('!document.querySelector("#d-in").disabled'), 'back to live serial');
  assert.equal(await evaluate('document.querySelector("#archive-position").hidden'), true);
  await evaluate(`document.querySelector('#terminal-search').value = '6.18.0-demo';
    document.querySelector('#terminal-search-boots').click();`);
  await until(() => evaluate(`document.querySelector('#boot-search-matches mark')?.textContent === '6.18.0-demo'`),
    'highlighted match in the boot search sidebar');
  await evaluate(`document.querySelector('#boot-search-matches .boot-search-match').click()`);
  await until(() => evaluate(`document.querySelector('#archive-pages [aria-current="true"] mark')?.textContent
    === '6.18.0-demo' && document.querySelector('#d-in').disabled`), 'search opens the selected matching line in the read-only archive');
  await evaluate(`document.querySelector('#boot-search-close').click(); document.querySelector('#d-tabs button').click();`);
  await until(() => evaluate('!document.querySelector("#d-in").disabled'), 'return to live serial after search');
  console.log('ok - boot search highlights the matching command output and opens the original archive line');
  const logs = await (await fetch(address + 'api/logs?key=demo-k1')).json();
  assert.equal(logs.boots.length, 2);
  assert.ok(logs.boots.some(boot => boot.cross_day));
  await evaluate('demoTerm.paste("dmesg\\r")');
  await until(() => evaluate(contents + '.includes("mmc0: initialized")'), 'demo overview output');
  const overview = await rpc('Page.captureScreenshot', {format: 'png'});
  fs.mkdirSync(path.join(root, 'dist'), {recursive: true});
  fs.writeFileSync(path.join(root, 'dist', 'demo-overview.png'), Buffer.from(overview.data, 'base64'));
  await evaluate('window.originalDemoTerm=demoTerm;window.originalClientId=DeckLabUI.clientId;DeckLabI18n.setLocale("en")');
  await until(() => evaluate('document.querySelector("#b-input-owner").textContent.includes("Reserve input")'), 'English UI');
  assert.equal(await evaluate('demoTerm===originalDemoTerm && DeckLabUI.clientId===originalClientId'), true);
  assert.equal(await evaluate('document.querySelector("#b-agent-share").textContent.includes("AI access")'), true);
  const englishOverview = await rpc('Page.captureScreenshot', {format: 'png'});
  fs.writeFileSync(path.join(root, 'dist', 'demo-overview-en.png'), Buffer.from(englishOverview.data, 'base64'));
  await evaluate('DeckLabI18n.setLocale("zh-CN")');
  // Two independent page instances use the production ownership API and UI.
  await evaluate('document.querySelector("#b-input-owner").click()');
  await until(() => evaluate('document.querySelector("#input-owner-label").textContent === "释放输入"'), 'first page ownership');
  await evaluate(`window.peerPage=document.createElement('iframe');
    peerPage.style.cssText='position:fixed;left:-2000px;top:0;width:1024px;height:768px';
    peerPage.src=${JSON.stringify(address)};document.body.appendChild(peerPage);`);
  await until(() => evaluate('peerPage.contentDocument.querySelectorAll(".dev").length === 3'), 'second page list');
  assert.equal(await evaluate('DeckLabUI.clientId !== peerPage.contentWindow.DeckLabUI.clientId'), true);
  await evaluate('peerPage.contentDocument.querySelector(\'[data-key="demo-k1"]\').click()');
  await until(() => evaluate('peerPage.contentDocument.querySelector("#d-in").disabled'
    + ' && peerPage.contentDocument.querySelector("#input-owner-label").textContent === "接管输入"'), 'second page spectator');
  const deniedInput = await evaluate(`peerPage.contentWindow.DeckLabUI.fetch('/api/session-send', {
    method:'POST',headers:{'Content-Type':'application/json'},
    body:JSON.stringify({key:'demo-k1',sid:'serial',data:'blocked\\r',actor:'web'})
  }).then(async response=>({status:response.status, body:await response.json()}))`);
  assert.equal(deniedInput.status, 423, JSON.stringify(deniedInput.body));
  await evaluate('peerPage.contentDocument.querySelector("#b-input-owner").click()');
  await until(() => evaluate('peerPage.contentDocument.querySelector("#input-owner-label").textContent === "交还原操作者"'), 'second page takeover');
  await until(() => evaluate('document.querySelector("#d-in").disabled'), 'first page becomes spectator');
  await evaluate('peerPage.contentDocument.querySelector("#b-input-owner").click()');
  await until(() => evaluate('document.querySelector("#input-owner-label").textContent === "释放输入"'), 'serial input returned to the first page');
  await evaluate('document.querySelector("#b-input-owner").click()');
  await until(() => evaluate('document.querySelector("#input-owner-label").textContent === "占用输入"'), 'shared input restored');

  // The demo SSH transport shares one shell and one input owner across both pages.
  assert.ok(await evaluate(`typeof DeckLabTerminalSessions?.create === 'function'
    && performance.getEntriesByType('resource').some(entry =>
      new URL(entry.name).pathname === '/static/terminal-sessions.js')`));
  await evaluate(`Array.from(document.querySelectorAll('#d-tabs button'))
    .find(button => button.textContent.includes('+ SSH 会话')).click()`);
  await until(() => evaluate('!!document.querySelector(`#d-tabs .on[data-kind="ssh"]`) && '
    + contents + '.includes("DeckLab simulated SSH session")'), 'SSH session opened from the terminal tabs');
  if (await evaluate('!document.querySelector("#b-takeover").hidden')) {
    await evaluate('document.querySelector("#b-takeover").click()');
  }
  await until(() => evaluate('!document.querySelector("#d-in").disabled'), 'first page controls SSH');
  const ssh = (await (await fetch(address + 'api/sessions?key=demo-k1')).json()).sessions.find(s => s.kind === 'ssh');
  assert.ok(ssh?.sid);
  await evaluate(`{
    const peer = peerPage.contentWindow;
    const Base = peer.Terminal;
    peer.Terminal = class extends Base {
      constructor(...args) { super(...args); peer.demoTerm = this; }
    };
  }`);
  await until(() => evaluate('!!peerPage.contentDocument.querySelector(`#d-tabs [data-kind="ssh"]`)'), 'peer discovers same SSH session');
  await evaluate('peerPage.contentDocument.querySelector(`#d-tabs [data-kind="ssh"]`).click()');
  const peerContents = contents.replaceAll('demoTerm', 'peerPage.contentWindow.demoTerm');
  await until(() => evaluate('!!peerPage.contentWindow.demoTerm && '
    + peerContents + '.includes("DeckLab simulated SSH session")'
    + ' && peerPage.contentDocument.querySelector("#d-in").disabled'
    + ' && peerPage.contentDocument.querySelector("#terminal-controller").textContent.endsWith(DeckLabUI.clientId.slice(-6))'),
    'peer watches live SSH output and sees the original controller');
  const rejectedSSH = await evaluate(`peerPage.contentWindow.DeckLabUI.fetch('/api/session-send', {
    method:'POST',headers:{'Content-Type':'application/json'},
    body:JSON.stringify({key:'demo-k1',serial:'DEMO-001',sid:${JSON.stringify(ssh.sid)},data:'echo blocked-ssh\\r',actor:'web'})
  }).then(async response=>({status:response.status, body:await response.json()}))`);
  assert.equal(rejectedSSH.status, 409, JSON.stringify(rejectedSSH.body));
  assert.match(rejectedSSH.body.error, /SSH/);
  await evaluate('peerPage.contentDocument.querySelector("#b-takeover").click()');
  await until(() => evaluate('!peerPage.contentDocument.querySelector("#d-in").disabled'
    + ' && document.querySelector("#d-in").disabled'
    + ' && document.querySelector("#terminal-controller").textContent.endsWith(peerPage.contentWindow.DeckLabUI.clientId.slice(-6))'),
    'peer takes over and the original page becomes a spectator');
  await evaluate(`peerPage.contentDocument.querySelector('#d-in').value='echo shared-ssh-output';
    peerPage.contentDocument.querySelector('#b-send').click()`);
  await until(() => evaluate(contents + '.split("\\n").some(line => line.trim() === "shared-ssh-output")'),
    'original page sees the peer command result');
  const takeover = await rpc('Page.captureScreenshot', {format:'png'});
  fs.writeFileSync(path.join(root, 'dist', 'demo-session-takeover.png'), Buffer.from(takeover.data, 'base64'));
  await evaluate('document.querySelector("#b-takeover").click()');
  await until(() => evaluate('!document.querySelector("#d-in").disabled'
    + ' && peerPage.contentDocument.querySelector("#d-in").disabled'
    + ' && !peerPage.contentDocument.querySelector("#d-status").textContent.includes("已接管 SSH 输入")'),
    'first page takes back SSH and the peer no longer sees its earlier takeover message');
  await evaluate(`document.querySelector('#d-tabs .on[data-kind="ssh"] + button.x').click()`);
  await until(() => evaluate('!!document.querySelector(`#d-tabs .on[data-kind="serial"]`)'
    + ' && !document.querySelector(`#d-tabs [data-kind="ssh"]`)'), 'closing SSH returns to serial');
  console.log('ok - shared SSH tabs, live spectator output, read-only enforcement, and two-way control');
  await evaluate('peerPage.remove()');
  // Use the production copy task API through the actual file-transfer dialog.
  await evaluate('document.querySelector("#b-file-transfer").click()');
  await evaluate('DeckLabI18n.setLocale("en")');
  await until(() => evaluate('document.querySelector("#ft-channel-label").textContent === "Transfer channel"'),
    'translated file transfer channel');
  assert.deepEqual(await evaluate('Array.from(document.querySelector("#ft-channel").options, option => option.value)'),
    ['serial', 'adb', 'ssh']);
  assert.equal(await evaluate('document.querySelector("#ft-destination-channel-field").hidden'), true);
  await evaluate('DeckLabI18n.setLocale("zh-CN")');
  await evaluate(`document.querySelector('#ft-mode').value='copy';
    document.querySelector('#ft-mode').dispatchEvent(new Event('change'));
    document.querySelector('#ft-target-device').value='demo-k3';
    document.querySelector('#ft-source').value='/root/log.txt';
    document.querySelector('#ft-target').value='/tmp/browser-copy.log';
    document.querySelector('#ft-start').click();`);
  assert.equal(await evaluate('document.querySelector("#ft-destination-channel-field").hidden'), false);
  await until(() => evaluate('document.querySelector("#ft-status").textContent.includes("板间复制完成")'), 'collector-owned browser copy');
  const copied = (await (await fetch(address + 'api/tasks?category=file-transfer&target_serial=DEMO-001')).json()).tasks
    .find(task => task.kind === 'file-copy');
  assert.equal(copied.state, 'completed');
  assert.equal(copied.targets.length, 2);
  const expected = Buffer.from(('[    0.000000] Linux version 6.18.0-demo\n[    1.234000] mmc0: initialized\n').repeat(512));
  assert.equal(copied.result.sha256, require('node:crypto').createHash('sha256').update(expected).digest('hex'));
  assert.equal(copied.progress.transfer.source.verified_bytes, expected.length);
  assert.equal(copied.progress.transfer.destination.verified_bytes, expected.length);
  await evaluate('document.querySelector("#ft-history").click()');
  await until(() => evaluate(`document.querySelector('#ft-review-dialog').open &&
    document.querySelector('#ft-review-list button')`), 'file transfer history from the transfer dialog');
  await evaluate('document.querySelector("#ft-review-list button").click()');
  await until(() => evaluate(`document.querySelector('#ft-review-record').textContent.includes(${JSON.stringify(copied.result.sha256)})`),
    'copy receipt retains the verified digest');
  assert.equal(await evaluate(`document.querySelector('#ft-review-record').textContent.includes('mmc0: initialized')`), false);
  assert.deepEqual(await evaluate(`Array.from(document.querySelectorAll('#ft-review-endpoints .ft-review-endpoint'), endpoint =>
    [endpoint.querySelector('code')?.textContent,
     [...endpoint.querySelectorAll('dt')].some(label => label.textContent === '已校验')])`),
    [['/root/log.txt', true], ['/tmp/browser-copy.log', true]], 'receipt links both original paths to independently verified bytes');
  const transferReceipt = await rpc('Page.captureScreenshot', {format:'png'});
  fs.writeFileSync(path.join(root, 'dist', 'demo-transfer-receipt.png'), Buffer.from(transferReceipt.data, 'base64'));
  await rpc('Emulation.setDeviceMetricsOverride', {width:390,height:844,deviceScaleFactor:1,mobile:true});
  assert.equal(await evaluate(`(() => {
    const receipt = document.querySelector('#ft-review-dialog');
    return receipt.getBoundingClientRect().right <= window.innerWidth && receipt.scrollWidth <= receipt.clientWidth;
  })()`), true, 'file transfer receipt fits a narrow viewport');
  await rpc('Emulation.setDeviceMetricsOverride', {width:1440,height:960,deviceScaleFactor:1,mobile:false});
  await evaluate('document.querySelector("#ft-review-dialog").close()');
  await evaluate('document.querySelector("#ft-close").click()');
  // Start via the real UI, then reload the page and recover server-owned history.
  await evaluate('document.querySelector("#b-identify").click()');
  await until(() => evaluate('document.querySelector("#d-status").textContent.includes("识别完成")'), 'background identification');
  await evaluate('document.querySelector("#b-tasks").click()');
  await until(() => evaluate('document.querySelector("#d-tasks").textContent.includes("已完成")'), 'persisted task result');
  await evaluate('Array.from(document.querySelector("#d-tasks").firstElementChild.querySelectorAll("button")).find(b => b.textContent === "任务详情").click()');
  await until(() => evaluate('document.querySelector("#diagnostics-body").textContent.includes("探测结束")'), 'persisted task stages');
  await evaluate('document.querySelector("#diagnostics-close").click()');
  await evaluate(`window.originalTasksFetch=window.fetch;
    window.fetch=(url,init)=>String(url).startsWith('/api/tasks?') ? Promise.resolve(Response.json({tasks:[{
      id:'layout-fixture',kind:'board-test',state:'running',actor:'web',created:Date.now()/1000-51,
      progress:{phase:'board-test-round',done:1,total:5},result:{adb_receipt:{state:'exited'}}
    }]})) : originalTasksFetch(url,init);
    document.querySelector('#task-refresh').click();`);
  await until(() => evaluate('document.querySelectorAll("#d-tasks .task-card-actions button").length === 4'), 'task card has four actions');
  assert.deepEqual(await evaluate(`Array.from(document.querySelectorAll('#d-tasks .task-card-actions button'),
    button => button.textContent.trim())`), ['查看轮次', 'ADB 回执', '取消', '任务详情']);
  for (const width of [1440,390,320]) {
    await rpc('Emulation.setDeviceMetricsOverride', {width,height:844,deviceScaleFactor:1,mobile:width<500});
    assert.ok(await evaluate(`(() => {
      const row=document.querySelector('#d-tasks .task-card');
      const main=row.querySelector('.activity-main').getBoundingClientRect();
      const actions=row.querySelector('.task-card-actions').getBoundingClientRect();
      return main.width > row.clientWidth - 28 && main.height < 130 && actions.top >= main.bottom &&
        [...row.querySelectorAll('button')].every(button =>
          getComputedStyle(button).whiteSpace === 'nowrap' && button.getBoundingClientRect().right <= row.getBoundingClientRect().right);
    })()`), 'task text remains readable above wrapping actions at ' + width + 'px');
  }
  await rpc('Emulation.setDeviceMetricsOverride', {width:320,height:1200,deviceScaleFactor:1,mobile:true});
  await evaluate('document.querySelector("#d-tasks .task-card").scrollIntoView({block:"center",inline:"nearest"})');
  const narrowTasks = await rpc('Page.captureScreenshot', {format:'png'});
  fs.writeFileSync(path.join(root, 'dist', 'demo-task-drawer-narrow.png'), Buffer.from(narrowTasks.data, 'base64'));
  await evaluate('window.fetch=window.originalTasksFetch; delete window.originalTasksFetch;');
  await rpc('Emulation.setDeviceMetricsOverride', {width:1440,height:960,deviceScaleFactor:1,mobile:false});
  const previousClient = await evaluate('DeckLabUI.clientId');
  await rpc('Page.reload');
  await until(() => evaluate('typeof DeckLabUI !== "undefined" && DeckLabUI.clientId !== ' + JSON.stringify(previousClient)
    + ' && document.querySelectorAll(".dev").length === 3'), 'fresh page');
  await evaluate('document.querySelector(\'[data-key="demo-k1"]\').click(); document.querySelector("#b-tasks").click()');
  await until(() => evaluate('document.querySelector("#d-tasks").textContent.includes("已完成")'), 'task history after reload');
  await until(() => evaluate('document.querySelector("#d-tasks").textContent.includes("/tmp/browser-copy.log")'), 'copy history after reload');
  // Hold one genuine history response from the source board until the destination drawer has rendered.
  await evaluate(`(() => {
    const original = window.fetch;
    let release;
    const pending = new Promise(resolve => { release = resolve; });
    const gate = window.taskDrawerGate = {release: () => { window.fetch = original; release(); }};
    window.fetch = async (url, options) => {
      const request = new URL(url, location.href);
      if (request.pathname !== '/api/tasks' || request.searchParams.get('key') !== 'demo-k1' || gate.requested) {
        return original(url, options);
      }
      gate.requested = true;
      const response = await original(url, options);
      gate.sourceHasIdentify = (await response.clone().json()).tasks.some(task => task.kind === 'identify');
      await pending;
      const read = response.json.bind(response);
      response.json = async () => {
        const payload = await read();
        gate.consumed = true;
        return payload;
      };
      return response;
    };
    document.querySelector('#task-refresh').click();
  })()`);
  await until(() => evaluate('taskDrawerGate.sourceHasIdentify === true'), 'held source history includes its identification task');
  await evaluate('document.querySelector(\'[data-key="demo-k3"]\').click()');
  await until(() => evaluate('document.querySelector("#d-tasks").textContent.includes("/tmp/browser-copy.log")'), 'copy visible under destination board');
  const taskTitles = `Array.from(document.querySelectorAll('#d-tasks .task-card strong'), title => title.textContent)`;
  const destinationTitles = await evaluate(taskTitles);
  assert.ok(destinationTitles.every(title => !title.includes('识别设备')), 'source-only identification is absent on destination');
  await evaluate('taskDrawerGate.release()');
  await until(() => evaluate('taskDrawerGate.consumed === true'), 'late source history reached the task drawer');
  assert.deepEqual(await evaluate(taskTitles), destinationTitles, 'late source history cannot replace the destination drawer');
  await evaluate('delete window.taskDrawerGate');
  await evaluate(`Array.from(document.querySelectorAll('#d-tasks button'))
    .find(button => button.textContent.trim() === '查看传输记录').click()`);
  await until(() => evaluate(`document.querySelector('#ft-review-record').textContent.includes(${JSON.stringify(copied.result.sha256)}) &&
    document.querySelector('#ft-review-timeline').childElementCount > 1`), 'copy receipt recovered under the destination board');
  assert.match(await evaluate('document.querySelector("#ft-review-board").textContent'), /demo-k3.*DEMO-002/);
  console.log('ok - task drawer stays on the selected board after a delayed response and opens the shared copy receipt');
  await evaluate('document.querySelector("#ft-review-dialog").close()');
  await evaluate('document.querySelector("#b-records-close").click()');
  let requestedSizeSync = false;
  // Wait for the idle prompt and confirm terminal setup before sending UART
  // work. Use the UI's size sync if switching screens cancelled automatic setup.
  await until(async () => {
    const [operation, packet] = await Promise.all([
      fetch(address + 'api/operation?key=demo-k3').then(response => response.json()),
      fetch(address + 'api/session?key=demo-k3&sid=serial&off=0&screen=1').then(response => response.json())
    ]);
    const state = packet.terminal_state || {};
    const ready = packet.key === 'demo-k3' && !operation.operation && state.serial_ready && !state.internal_output;
    if (ready && !state.serial_configured && !requestedSizeSync) {
      requestedSizeSync = await evaluate(`(() => {
        const control = document.querySelector('#b-serial-size');
        if (control.disabled || control.hidden) return false;
        const menu = document.querySelector('#terminal-view-menu');
        if (!menu.matches(':popover-open')) document.querySelector('#terminal-tools-trigger').click();
        if (!control.getClientRects().length) return false;
        control.click();
        if (menu.matches(':popover-open')) menu.hidePopover();
        return true;
      })()`);
    }
    return ready && state.serial_configured;
  }, 'destination serial setup and idle console');
  // Submit upload/download through the real dialog, never the foreground UART API.
  const uploadedBytes = Buffer.from('browser upload verified\n'.repeat(8192));
  await evaluate('document.querySelector("#b-file-transfer").click()');
  await evaluate(`const input=document.querySelector('#ft-file'); const dt=new DataTransfer();
    dt.items.add(new File([${JSON.stringify(uploadedBytes.toString())}], 'browser-upload.bin'));
    input.files=dt.files; input.dispatchEvent(new Event('change'));
    document.querySelector('#ft-target').value='/tmp/browser-upload.bin';
    document.querySelector('#ft-start').click();`);
  await until(() => evaluate('document.querySelector("#ft-status").textContent.includes("上传完成")'), 'browser staged upload');
  const uploaded=(await (await fetch(address+'api/tasks')).json()).tasks.find(task=>task.kind==='file-upload');
  assert.equal(uploaded.state,'completed');
  await evaluate(`document.querySelector('#ft-mode').value='download';
    document.querySelector('#ft-mode').dispatchEvent(new Event('change'));
    document.querySelector('#ft-source').value='/tmp/browser-upload.bin';
    document.querySelector('#ft-start').click(); document.querySelector('#ft-close').click();`);
  await until(async () => {
    const task=(await (await fetch(address+'api/tasks')).json()).tasks.find(task=>task.kind==='file-download');
    if (task && task.state==='failed') throw new Error(task.error);
    return task && task.state==='completed';
  }, 'browser background download after closing');
  await rpc('Page.reload');
  await until(() => evaluate(`!!document.querySelector('[data-key="demo-k3"]')`), 'reload downloaded board');
  await evaluate(`document.querySelector('[data-key="demo-k3"]').click()`);
  await evaluate('document.querySelector("#b-tasks").click()');
  await evaluate('document.querySelector("#task-refresh").click()');
  await until(() => evaluate('!!document.querySelector("#d-tasks a[download]")'), 'recovered download link');
  const downloaded = await evaluate(`(async () => {
    const link=document.querySelector('#d-tasks a[download]');
    const response=await fetch(link.href); const data=await response.arrayBuffer();
    const hash=await crypto.subtle.digest('SHA-256',data);
    return {size:data.byteLength,header:response.headers.get('X-Checksum-SHA256'),
      sha:Array.from(new Uint8Array(hash),value=>value.toString(16).padStart(2,'0')).join('')};
  })()`);
  assert.equal(downloaded.size, uploadedBytes.length);
  assert.equal(downloaded.sha, uploaded.result.sha256);
  assert.equal(downloaded.header, uploaded.result.sha256);
  const shot = await rpc('Page.captureScreenshot', {format: 'png'});
  fs.mkdirSync(path.join(root, 'dist'), {recursive: true});
  fs.writeFileSync(path.join(root, 'dist', 'demo-ui.png'), Buffer.from(shot.data, 'base64'));

  await rpc('Page.addScriptToEvaluateOnNewDocument', {source: `(() => {
    const fallback = window.fetch.bind(window);
    const visual = '00000000000000000000000000000001';
    const loginCase = {id:'SIGN-IN', title:'从 GNOME 登录页进入桌面', session:'login', login_action:'sign-in', assertion:'建立用户会话'};
    const desktopCase = {id:'DESKTOP-SCREEN', title:'读取桌面画面', session:'desktop', assertion:'显示 GNOME 桌面'};
    let loginAccount = {username:'', password_saved:false, allow_mcp:false};
    let loginRun = null;
    const sessions = JSON.parse(sessionStorage.getItem('demo-agent-chats') || '{}');
    const time = Date.now();
    sessions[visual] = {
      chat: {id:visual, source:'visual', target:'Pico-ITX', title:'检查已登录的 GNOME 桌面', updated:time, board:'DEMO-SN'},
      turns: [{id:'fixture-visual', message:'验证桌面进入后可读取画面。', started:time, state:'completed',
        answer:'桌面显示正常。', verdict:'PASS',
        events:[{step:0, phase:'tool-end', tool:'capture_desktop', ok:true, duration_ms:98,
          frame:{id:'fixture-frame',width:1280,height:800}, replay_frame:'fixture-frame'},
          {step:1, phase:'tool-end', tool:'click_desktop', ok:true, outcome:'acknowledged', duration_ms:120,
            frame_id:'fixture-frame', input:{action:'click',x:640,y:240}, id:'fixture-click', decision:'点开网络设置'},
          {step:2, phase:'tool-end', tool:'click_desktop', ok:false, outcome:'unknown',
            frame_id:'missing-frame', input:{action:'click',x:80,y:90}, error:'缺少回执'},
          {step:3, phase:'tool-end', tool:'capture_desktop', ok:true, duration_ms:95,
            frame:{id:'fixture-next-frame',width:1280,height:800}, replay_frame:'fixture-next-frame',
            decision:'查看操作后的桌面'}]}]
    };
    window.fetch = (input, options) => {
      const url = new URL(typeof input === 'string' ? input : input.url, location.origin);
      if (url.pathname === '/api/visual-case-catalog')
        return Promise.resolve(Response.json({revision:'browser-fixture', cases:[loginCase, desktopCase]}));
      if (url.pathname === '/api/visual-login-account') {
        if (options?.method === 'POST') {
          const body = JSON.parse(options.body);
          if (body.username !== 'fixture' || body.password !== 'synthetic-login-password' || !body.connection_id)
            return Promise.resolve(Response.json({error:'账号提交不完整'}, {status:400}));
          loginAccount = {username:body.username, password_saved:true, allow_mcp:body.allow_mcp};
        }
        return Promise.resolve(Response.json(loginAccount));
      }
      if (url.pathname === '/api/visual-case-run') {
        if (options?.method !== 'POST') {
          return Promise.resolve(loginRun?.run_id === url.searchParams.get('run_id') ? Response.json(loginRun)
            : Response.json({error:'运行不存在'}, {status:404}));
        }
        const body = JSON.parse(options.body);
        if (body.stage !== 'post-setup' || body.case_id !== null || Object.hasOwn(body, 'password') || !loginAccount.password_saved)
          return Promise.resolve(Response.json({error:'运行请求不完整'}, {status:400}));
        loginRun = {run_id:body.run_id, stage:body.stage, cases:[loginCase,desktopCase], state:'completed',
          results:[{id:loginCase.id, verdict:'PASS', answer:'GNOME 用户会话已建立',
            screenshot:{id:'final'}, input_observations:[{frame:{id:'initial'}}]},
            {id:desktopCase.id, verdict:'PASS', answer:'沿用本轮登录桌面'}], lease_released:true};
        return Promise.resolve(Response.json(loginRun));
      }
      if (sessionStorage.getItem('demo-agent-restricted') && url.pathname.startsWith('/api/device-agent')) {
        if (url.pathname === '/api/device-agent/chats') sessionStorage.setItem('demo-agent-unexpected-chat', '1');
        return Promise.resolve(Response.json({error:'需要主访问凭证'}, {status:403}));
      }
      if (url.pathname === '/api/device-agent/chats') {
        const chat = url.searchParams.get('chat_id'), search = url.searchParams.get('q') || '';
        const source = url.searchParams.get('source');
        if (chat) return Promise.resolve(sessions[chat] ? Response.json(sessions[chat]) :
          Response.json({error:'会话不存在'}, {status:404}));
        const chats = Object.values(sessions).filter(row => (!source || source === row.chat.source) &&
          (row.chat.title + ' ' + row.chat.target).includes(search))
          .map(row => ({...row.chat, state:row.turns.at(-1).state}));
        return Promise.resolve(Response.json({chats, next:''}));
      }
      if (url.pathname === '/api/device-agent/frame') {
        const frame = url.searchParams.get('frame_id');
        if (url.searchParams.get('chat_id') !== visual || url.searchParams.get('turn_id') !== 'fixture-visual' ||
            !['fixture-frame', 'fixture-next-frame'].includes(frame)) return Promise.resolve(new Response(null,{status:404}));
        const screen = document.createElement('canvas'); screen.width = 1280; screen.height = 800;
        const ctx = screen.getContext('2d');
        ctx.fillStyle = frame === 'fixture-frame' ? '#28486c' : '#306045'; ctx.fillRect(0,0,1280,800);
        if (frame === 'fixture-frame') {
          ctx.fillStyle = '#e4edf5'; ctx.fillRect(535,196,210,88);
          ctx.fillStyle = '#263c54'; ctx.font = '28px sans-serif'; ctx.fillText('Network settings',545,250);
        }
        return new Promise(resolve => screen.toBlob(blob => resolve(new Response(blob)), 'image/png'));
      }
      if (url.pathname === '/api/device-agent' && options?.method === 'POST') {
        const req = JSON.parse(options.body);
        window.lastAssistantRequest = req;
        const turn = {id:req.request_id, message:req.message, state:'running', started:Date.now(),
          events:[{phase:'tool-start', step:'model-1', tool:'call_model'}]};
        if (!sessions[req.chat_id]) sessions[req.chat_id] = {
          chat:{id:req.chat_id,title:req.message,source:'web',target:'',board:'',updated:time},turns:[]};
        sessions[req.chat_id].turns.push(turn);
        return new Promise(resolve => setTimeout(() => {
          turn.state = 'completed'; turn.answer = '工位在线。'; turn.completed = Date.now();
          turn.events.push({phase:'tool-end', step:'model-1', tool:'call_model', ok:true, duration_ms:1200},
            {phase:'tool-end', step:0, tool:'list_devices', ok:true, duration_ms:12});
          sessionStorage.setItem('demo-agent-chats', JSON.stringify(sessions));
          resolve(Response.json({chat_id:req.chat_id, turn_id:req.request_id}));
        }, 1700));
      }
      if (url.pathname === '/api/device-agent/check' && options?.method === 'POST')
        return Promise.resolve(Response.json({ready:false,answer:'模型服务连接或响应超时'}));
      if (url.pathname === '/api/device-agent')
        return Promise.resolve(Response.json({available:true,configured:true,runtime:'ready',board_commands:true,terminal_observe:true}));
      return fallback(input, options);
    };
  })()`});
  await rpc('Page.reload');
  await until(() => evaluate('document.querySelector("#b-device-agent")?.hidden === false'), 'device assistant loaded');
  await until(() => evaluate('!!document.querySelector(\'[data-key="demo-k3"]\')'), 'board list for login checks');
  await evaluate(`document.querySelector('[data-key="demo-k3"]').click();
    document.querySelector('#b-board-tests').click(); document.querySelector('#board-tests-visual-tab').click();
    const stage = document.querySelector('#board-tests-visual-stage');
    stage.value = 'post-setup'; stage.dispatchEvent(new Event('change'));`);
  await until(() => evaluate(`document.querySelector('#board-tests-visual-login').checkVisibility()
    && !document.querySelector('#board-tests-visual-login-save').disabled`), 'test login account form');
  assert.ok(await evaluate("document.querySelector('#board-tests-visual-run').disabled"));
  assert.ok(await evaluate("document.querySelector('#board-tests-visual-case').disabled"));
  await evaluate(`document.querySelector('#board-tests-visual-login-user').value = 'fixture';
    document.querySelector('#board-tests-visual-login-password').value = 'synthetic-login-password';
    document.querySelector('#board-tests-visual-login-save').click();`);
  await until(() => evaluate("!document.querySelector('#board-tests-visual-run').disabled"), 'saved account enables login');
  assert.equal(await evaluate("document.querySelector('#board-tests-visual-login-password').value"), '');
  await evaluate("document.querySelector('#board-tests-visual-run').click()");
  await until(() => evaluate(`document.querySelector('#board-tests-visual-results').textContent.includes('GNOME 用户会话已建立')
    && document.querySelector('#board-tests-visual-results').textContent.includes('沿用本轮登录桌面')
    && document.querySelector('#board-tests-visual-status').textContent.includes('2 / 2')`),
    'login and desktop results returned together');
  const reference = await evaluate(`(() => {
    const copy = document.querySelector('#board-tests-visual-copy-run');
    const before = document.querySelector('#board-tests-visual-results a[href*="before=1"]');
    return {id:copy.value, visible:copy.checkVisibility(), image:before?.href};
  })()`);
  assert.ok(reference.visible && /^[0-9a-f]{32}$/.test(reference.id));
  assert.equal(new URL(reference.image).searchParams.get('run_id'), reference.id);
  await evaluate("document.querySelector('#board-tests-close').click()");
  await evaluate('document.querySelector("#b-device-agent").click()');
  await evaluate(`document.querySelector('#device-agent-config').open = true;
    document.querySelector('#device-agent-check').click();`);
  await until(() => evaluate('document.querySelector("#device-agent-runtime").textContent.includes("超时")'),
    'configured model check shows failure without a board');
  await evaluate('document.querySelector("#device-agent-config").open = false');
  await until(() => evaluate('!!document.querySelector("#device-agent-chat-list button")'), 'all assistant conversations');
  await evaluate('document.querySelector("#device-agent-chat-list button").click()');
  await until(() => evaluate('document.querySelector("#device-agent-log").textContent.includes("桌面显示正常")'),
    'automation conversation opened');
  assert.ok(await evaluate('document.querySelector("#device-agent-message").disabled'));
  assert.ok(await evaluate(`document.querySelector('#device-agent-form').hidden &&
    !document.querySelector('#device-agent-config').open &&
    document.querySelector('#device-agent-target').textContent.includes('只读') &&
    document.querySelector('#device-agent-title').textContent === '图形用例执行器'`));
  await evaluate(`const trace = document.querySelector('.device-agent-trace'); trace.open = true;
    trace.querySelector('[aria-label="看此步画面 · 桌面点击"]').click()`);
  await until(() => evaluate(`document.querySelector('#device-agent-replay').open &&
    !document.querySelector('#device-agent-replay-image').hidden`), 'original screenshot loaded for clicked step');
  assert.deepEqual(await evaluate(`(() => {
    const canvas = document.querySelector('#device-agent-replay-image');
    return [canvas.width, canvas.height, ...canvas.getContext('2d').getImageData(640,240,1,1).data];
  })()`), [1280,800,255,176,0,255]);
  assert.ok(await evaluate(`document.querySelector('#device-agent-replay-decision').textContent === '点开网络设置' &&
    document.querySelector('#device-agent-replay-facts').textContent.includes('fixture-click')`));
  assert.equal(await evaluate(`document.querySelector('#device-agent-replay-position').textContent`), '1 / 2');
  assert.deepEqual(await evaluate(`(() => {
    const steps = document.querySelector('#device-agent-replay-event-list').children;
    return [steps.length, !!steps[1]?.querySelector('button'), steps[2]?.textContent.includes('缺少回执'),
      !!steps[2]?.querySelector('button')];
  })()`), [3, true, true, false], 'steps without a source frame stay in the timeline without a click marker');
  const replayShot = await rpc('Page.captureScreenshot', {format:'png'});
  fs.writeFileSync(path.join(root, 'dist', 'demo-device-agent-replay.png'), Buffer.from(replayShot.data, 'base64'));
  await evaluate(`document.querySelector('#device-agent-replay-play').click()`);
  await until(() => evaluate(`document.querySelector('#device-agent-replay-position').textContent === '2 / 2' &&
    document.querySelector('#device-agent-replay-play').textContent === '播放' &&
    !document.querySelector('#device-agent-replay-image').hidden`), 'replay advances to the second screenshot and stops');
  assert.deepEqual(await evaluate(`(() => {
    const canvas = document.querySelector('#device-agent-replay-image');
    return Array.from(canvas.getContext('2d').getImageData(640,240,1,1).data);
  })()`), [48,96,69,255]);
  assert.equal(await evaluate(`document.querySelector('#device-agent-replay-decision').textContent`), '查看操作后的桌面');
  await evaluate(`document.querySelector('#device-agent-replay button[type=submit]').click()`);
  assert.equal(await evaluate(`document.querySelector('#device-agent-replay').open`), false);
  await evaluate(`DeckLabShareSelection=()=>({key:'demo-k3',serial:'DEMO-SN',connection_id:'fixture'});
    document.querySelector('#device-agent-new').click();
    const composer=document.querySelector('#device-agent-message');composer.value='有哪些设备在线？';
    composer.dispatchEvent(new Event('input'));document.querySelector('#device-agent-send').click();`);
  assert.equal(await evaluate('document.querySelector("#device-agent-form").hidden'), false);
  assert.deepEqual(await evaluate(`(() => {
    const req = window.lastAssistantRequest;
    return [req.desktop, req.allow_visual_cases, req.share_serial, req.allow_board_commands, req.share_terminal];
  })()`), ['interact', true, true, true, true]);
  assert.ok(await evaluate(`!document.querySelector('#device-agent-observe-only')`));
  await until(() => evaluate('document.querySelector("#device-agent-log").textContent.includes("正在执行")'),
    'live assistant tool status');
  assert.ok(await evaluate('document.querySelector("#device-agent-log").textContent.includes("请求模型")'));
  await until(() => evaluate('document.querySelector("#device-agent-log").textContent.includes("工位在线")'),
    'assistant result');
  await rpc('Page.reload');
  await until(() => evaluate('document.querySelector("#b-device-agent")?.hidden === false'), 'reloaded assistant');
  await evaluate('document.querySelector("#b-device-agent").click()');
  await until(() => evaluate('document.querySelector("#device-agent-log").textContent.includes("工位在线")'),
    'conversation restored after reload');
  await evaluate('document.querySelector("#device-agent-history-toggle").click()');
  await until(() => evaluate('document.querySelectorAll("#device-agent-chat-list button").length === 2'),
    'history includes web chat and automation');
  await evaluate(`const type = document.querySelector('#device-agent-source');
    type.value='visual'; type.dispatchEvent(new Event('change'));`);
  await until(() => evaluate(`document.querySelectorAll('#device-agent-chat-list button').length === 1
    && document.querySelector('#device-agent-chat-list button').textContent.includes('图形用例执行')`),
    'history role filter shows the graphical runner archive');
  for (const width of [1440, 390]) {
    await rpc('Emulation.setDeviceMetricsOverride', {width,height:844,deviceScaleFactor:1,mobile:width<500});
    assert.ok(await evaluate('document.querySelector("#device-agent").getBoundingClientRect().right <= innerWidth'));
  }
  const assistant = await rpc('Page.captureScreenshot', {format: 'png'});
  fs.writeFileSync(path.join(root, 'dist', 'demo-device-agent.png'), Buffer.from(assistant.data, 'base64'));
  await evaluate(`sessionStorage.setItem('demo-agent-restricted', '1')`);
  await rpc('Page.reload');
  await until(() => evaluate('document.querySelector("#b-device-agent")?.hidden === false'), 'restricted assistant entry');
  await evaluate('document.querySelector("#b-device-agent").click()');
  assert.ok(await evaluate(`(() => {
    const notice = document.querySelector('#device-agent-restricted');
    return !notice.hidden && notice.getBoundingClientRect().height > 0 &&
      document.querySelector('#device-agent-access-message').textContent.includes('设备助手需要主访问权限') &&
      ['config', 'history-toggle', 'new', 'history', 'log', 'form'].every(id => document.querySelector('#device-agent-' + id).hidden) &&
      !sessionStorage.getItem('demo-agent-unexpected-chat');
  })()`));
  await evaluate('document.querySelector("#device-agent-close").click()');
  assert.ok(await evaluate('document.querySelector("#device-agent").hidden'));
  assert.deepEqual(errors, []);
  console.log('ok - demo browser: terminal/SSE, task and transfer history, device assistant threads, live tool receipts and limited access');
})().catch(error => {console.error(error); process.exitCode = 1;}).finally(async () => {
  if (ws) ws.close();
  await stopBrowser(chrome);
  for (const child of [demo]) {
    if (child && child.exitCode === null) {
      child.kill('SIGTERM');
      for (let n = 0; n < 40 && child.exitCode === null; n++) await delay(100);
      if (child.exitCode === null) child.kill('SIGKILL');
    }
  }
  await fs.promises.rm(profile, {recursive: true, force: true, maxRetries: 10, retryDelay: 100});
});
