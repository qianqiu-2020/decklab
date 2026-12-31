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
const root = timingArg >= 0 && process.argv[timingArg + 1] && !process.argv[timingArg + 1].startsWith('--')
  ? path.resolve(process.argv[timingArg + 1]) : path.resolve(__dirname, '..');
function optionPath(name) {
  const index = process.argv.indexOf(name);
  if (index < 0) return null;
  const value = process.argv[index + 1];
  if (!value || value.startsWith('--')) throw new Error(name + ' requires a path');
  return path.resolve(value);
}
const gateway = optionPath('--native-gateway');
// --installed-demo <gateway> serves the UI and MCP from its own package.
const installedDemo = optionPath('--installed-demo');
const screenshotDirectory = optionPath('--screenshots-dir') || path.join(root, 'build', 'browser-smoke');
const fleetOnly = process.argv.includes('--fleet-only');
if (process.argv.includes('--archive-preview-only')) {
  throw new Error('Archive alias editing needs the owner fixture: node tools/browser_smoke.js --archive-preview-only');
}
if (installedDemo && (gateway || fleetOnly)) {
  throw new Error('--installed-demo requires a standalone, unregistered demo');
}
const demoArguments = ['tools/demo_station.py', '--port', '0'];
if (gateway) demoArguments.push('--native-gateway', gateway);
const profile = fs.mkdtempSync(path.join(os.tmpdir(), 'decklab-demo-browser-'));
const delay = ms => new Promise(resolve => setTimeout(resolve, ms));
let demo, chrome, ws, fixture;
const errors = [];
const expectedAudit = [];
function expectGrantRevocation(listen) {
  if (listen) expectedAudit.push('listen-rejected method=subscriptions/listen caller=grant status=200');
  expectedAudit.push('rejected method=other caller=unknown status=401');
}
let installedStderr = '';
function assertInstalledDemoAudit(stderr, expected) {
  // Source builds can emit progress (e.g. Go fetching modules on a cold
  // checkout). Only the launcher writes this boundary, before spawning Go.
  if (!installedDemo) {
    const start = /(?:^|\n)Starting DeckLab native demo\r?\n/.exec(stderr);
    if (start) stderr = stderr.slice(start.index + start[0].length);
  }
  // Only the two deliberate MCP rejections may write diagnostics. Avoid
  // echoing unexpected stderr, which could contain private information.
  const lines = stderr.split('\n');
  assert.ok(lines.pop() === '', 'unterminated installed demo diagnostic');
  const actual = lines.map(line => {
    const match = /^\d{4}\/\d\d\/\d\d \d\d:\d\d:\d\d MCP proxy ([a-z-]+ method=[a-z/]+ caller=[a-z]+ status=\d{3}) seconds=\d+\.\d{3} skipped=0\r?$/.exec(line);
    return match && expected.includes(match[1]) ? match[1] : 'unexpected installed demo diagnostic';
  });
  assert.deepEqual(actual, expected);
}
async function until(check, description) {
  for (let n = 0; n < 100; n++) {
    if (await check()) return;
    await delay(100);
  }
  throw new Error('Timed out: ' + description);
}
(async () => {
  let address;
  if (fleetOnly) {
    fixture = await require('./browser_fleet_station').start();
    address = fixture.address;
  } else {
    if (installedDemo) {
      const env = {HOME:profile, TEMP:profile, TMP:profile, TMPDIR:profile, USERPROFILE:profile};
      for (const name of ['PATH', 'SystemRoot', 'LANG', 'LC_ALL']) {
        if (process.env[name]) env[name] = process.env[name];
      }
      demo = spawn(installedDemo, ['demo', '--port', '0'], {cwd:profile, env, windowsHide:true});
    } else {
      demo = spawn(process.env.PYTHON || 'python3', demoArguments, {cwd: root});
    }
    let output = '';
    demo.stdout.on('data', chunk => { output += chunk; });
    demo.stderr.setEncoding('utf8').on('data', chunk => { installedStderr += chunk; });
    demo.on('error', error => errors.push(error.message));
    for (let n = 0; !/http:\/\/127\.0\.0\.1:\d+\//.test(output); n++) {
      if (demo.exitCode !== null || n > 1800) throw new Error('Demo failed to start. Check the native build and frontend inputs.');
      await delay(100);
    }
    address = output.match(/http:\/\/127\.0\.0\.1:\d+\//)[0];
  }
  const launched = await launchBrowser(profile);
  chrome = launched.chrome;
  const port = launched.port;
  const openTab = async url => {
    const tab = await (await fetch('http://127.0.0.1:' + port + '/json/new?' + encodeURIComponent(url),
                                  {method:'PUT'})).json();
    const socket = new WebSocket(tab.webSocketDebuggerUrl);
    await new Promise((resolve, reject) => { socket.onopen = resolve; socket.onerror = reject; });
    return socket;
  };
  ws = await openTab(timingArg >= 0 ? 'about:blank' : address);
  let id = 0;
  const pending = new Map();
  const events = new Map();
  const onEvent = (method, handler) => {
    events.set(method, handler);
    return () => events.delete(method);
  };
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
    } else if (events.has(msg.method)) {
      Promise.resolve().then(() => events.get(msg.method)?.(msg.params)).catch(error => errors.push(String(error)));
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
  const saveScreenshot = async name => {
    const shot = await rpc('Page.captureScreenshot', {format:'png'});
    fs.mkdirSync(screenshotDirectory, {recursive:true});
    fs.writeFileSync(path.join(screenshotDirectory, name), Buffer.from(shot.data, 'base64'));
  };
  await rpc('Runtime.enable');
  await rpc('Page.enable');
  await rpc('Emulation.setDeviceMetricsOverride', {width: 1440, height: 960, deviceScaleFactor: 1, mobile: false});
  if (process.argv.includes('--station-only')) {
    expectGrantRevocation(true);
    await require('./browser_native_web')({evaluate, until, rpc, errors});
    return;
  }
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
  const visualEditorOnly = process.argv.includes('--visual-editor-only');
  const visualHistoryOnly = process.argv.includes('--visual-history-only');
  if (visualEditorOnly || visualHistoryOnly || process.argv.includes('--visual-launch-only')) {
    const {devices} = await (await fetch(address + 'api/devices')).json();
    const {key, serial, connection_id:connection} = devices.find(device => device.key === 'demo-k3');
    const test = visualEditorOnly ? require('./browser_visual_editor') : visualHistoryOnly
      ? require('./browser_visual_history') : require('./browser_visual_launch');
    const result = await test({evaluate, rpc, until, boardKey:key, serial, connection,
      saveScreenshot:optionPath('--screenshots-dir') ? saveScreenshot : undefined});
    assert.deepEqual(errors, []);
    console.log(JSON.stringify({browser:(await rpc('Browser.getVersion')).product, ...result}));
    return;
  }
  if (process.argv.includes('--device-agent-model-only')) {
    const result = await require('./browser_agent_model')({evaluate, rpc, until});
    assert.deepEqual(errors, []);
    console.log(JSON.stringify({browser:(await rpc('Browser.getVersion')).product, ...result}));
    return;
  }
  if (process.argv.includes('--agent-replay-only')) {
    const result = await require('./browser_agent_replay')({evaluate, rpc, until});
    assert.deepEqual(errors, []);
    console.log(JSON.stringify({browser:(await rpc('Browser.getVersion')).product, ...result}));
    return;
  }
  if (process.argv.includes('--image-store-navigation-only')) {
    const result = await require('./browser_image_store_navigation')({evaluate, until});
    assert.deepEqual(errors, []);
    console.log(JSON.stringify({browser:(await rpc('Browser.getVersion')).product, ...result}));
    return;
  }
  if (process.argv.includes('--task-drawer-only')) {
    const {devices} = await (await fetch(address + 'api/devices')).json();
    const {key, serial} = devices.find(device => device.key === 'demo-k3');
    const other = devices.find(device => device.key === 'demo-k1');
    const result = await require('./browser_task_drawer')({evaluate, rpc, until,
      saveScreenshot:optionPath('--screenshots-dir') ? saveScreenshot : undefined,
      boardKey:key, serial, otherKey:other.key, otherSerial:other.serial});
    assert.deepEqual(errors, []);
    console.log(JSON.stringify({browser:(await rpc('Browser.getVersion')).product, ...result}));
    return;
  }
  if (process.argv.includes('--board-round-evidence-only')) {
    const {devices} = await (await fetch(address + 'api/devices')).json();
    const {key, serial, connection_id:connection} = devices.find(device => device.key === 'demo-k3');
    const result = await require('./browser_board_round_evidence')({evaluate, rpc, until, boardKey:key, serial, connection,
      saveScreenshot:optionPath('--screenshots-dir') ? saveScreenshot : undefined});
    assert.deepEqual(errors, []);
    console.log(JSON.stringify({browser:(await rpc('Browser.getVersion')).product, ...result}));
    return;
  }
  if (process.argv.includes('--boot-search-only')) {
    const {devices} = await (await fetch(address + 'api/devices')).json();
    const {key, serial} = devices.find(device => device.key === 'demo-k3');
    const result = await require('./browser_boot_search')({evaluate, rpc, until, boardKey:key, serial});
    assert.deepEqual(errors, []);
    console.log(JSON.stringify({browser:(await rpc('Browser.getVersion')).product, ...result}));
    return;
  }
  if (process.argv.includes('--command-receipt-only')) {
    const {devices} = await (await fetch(address + 'api/devices')).json();
    const {key, serial} = devices.find(device => device.key === 'demo-k3');
    const result = await require('./browser_command_receipt')({evaluate, rpc, until, boardKey:key, serial});
    assert.deepEqual(errors, []);
    console.log(JSON.stringify({browser:(await rpc('Browser.getVersion')).product, ...result}));
    return;
  }
  const scopedTeamCases = process.argv.includes('--scoped-team-cases-only');
  const teamCasesOnly = scopedTeamCases || process.argv.includes('--team-cases-only');
  const teamAuthorOnly = process.argv.includes('--team-author-only');
  const initialOnly = process.argv.includes('--initial-user-only');
  const casePlanOnly = initialOnly || process.argv.includes('--case-plan-only');
  const caseRecordsOnly = process.argv.includes('--case-records-only');
  if (casePlanOnly || caseRecordsOnly || teamCasesOnly || teamAuthorOnly || process.argv.includes('--local-case-launch-only')) {
    const {devices} = await (await fetch(address + 'api/devices')).json();
    const {key, serial, connection_id:connection} = devices.find(device => device.key === 'demo-k3');
    const test = casePlanOnly ? require('./browser_case_plan')
      : caseRecordsOnly ? require('./browser_case_records')
      : teamAuthorOnly ? require('./browser_team_author')
      : teamCasesOnly ? require('./browser_team_cases') : require('./browser_local_case_launch');
    const reopen = async () => {
      const onmessage = ws.onmessage;
      await rpc('Page.close');
      ws.close();
      ws = await openTab(address);
      ws.onmessage = onmessage;
      await rpc('Runtime.enable');
      await rpc('Page.enable');
      await until(() => evaluate('document.querySelectorAll(".dev").length === 3'), 'new tab');
    };
    const result = await test({evaluate, rpc, until, boardKey:key, serial, connection, scoped:scopedTeamCases,
      initialUser:initialOnly ? {reopen,board:{key,serial,connection_id:connection}} : undefined,
      saveScreenshot:optionPath('--screenshots-dir') ? saveScreenshot : undefined});
    assert.deepEqual(errors, []);
    console.log(JSON.stringify({browser:(await rpc('Browser.getVersion')).product, ...result}));
    return;
  }
  if (process.argv.includes('--terminal-composer-only')) {
    const {devices} = await (await fetch(address + 'api/devices')).json();
    const {key, serial} = devices.find(device => device.key === 'demo-k3');
    const other = devices.find(device => device.key !== key && device.alive);
    const result = await require('./browser_terminal_composer')(
      {evaluate, rpc, until, boardKey:key, boardSerial:serial, otherKey:other.key});
    assert.deepEqual(errors, []);
    console.log(JSON.stringify({browser:(await rpc('Browser.getVersion')).product, ...result}));
    return;
  }
  if (process.argv.includes('--terminal-controls-only')) {
    const evidence = await require('./browser_terminal_controls')({evaluate, rpc, until,
      boardKey:'demo-k1', boardSerial:'DEMO-001'});
    assert.deepEqual(errors, []);
    console.log(JSON.stringify({browser:(await rpc('Browser.getVersion')).product, ...evidence}));
    return;
  }
  if (process.argv.includes('--device-agent-directory-only')) {
    const result = await require('./browser_agent_directory')({evaluate, rpc, until});
    const {product} = await rpc('Browser.getVersion');
    assert.deepEqual(errors, []);
    console.log(JSON.stringify({browser:product, ...result}));
    return;
  }
  if (process.argv.includes('--device-agent-composer-only')) {
    const result = await require('./browser_agent_composer')({evaluate, rpc, until,
      saveScreenshot:optionPath('--screenshots-dir') ? saveScreenshot : undefined});
    const {product} = await rpc('Browser.getVersion');
    assert.deepEqual(errors, []);
    console.log(JSON.stringify({browser:product, ...result}));
    return;
  }
  if (process.argv.includes('--board-case-editor-only')) {
    await evaluate(`document.querySelector('#grid [data-key="demo-k3"]').click(); document.querySelector('#b-board-tests').click()`);
    await until(() => evaluate('document.querySelector("#board-tests-new-case")?.disabled === false'), 'local case catalogue');
    if (optionPath('--screenshots-dir')) await saveScreenshot('case-library.png');
    assert.ok(await evaluate(`document.querySelectorAll('#board-tests-local-items button').length === 2 &&
      document.querySelectorAll('#board-tests-case-steps .case-step-result').length === 3`),
    'the local catalogue presents builtin steps and their expected results');
    await evaluate(`window.filterLocal = value => {
      const field = document.querySelector('#board-tests-local-list input[type=search]');
      field.value = value;
      field.dispatchEvent(new Event('input',{bubbles:true}));
    };
    filterLocal('RTC'); document.querySelector('#board-tests-local-items button').click()`);
    assert.ok(await evaluate(`document.querySelectorAll('#board-tests-local-items button').length === 1 &&
      document.querySelector('#board-tests-local-controls h3').textContent.includes('RTC')`), 'filter then select a local case');
    await evaluate(`filterLocal('no matches')`);
    assert.ok(await evaluate(`document.querySelector('#board-tests-local-list .case-clear-filter').checkVisibility()`));
    await evaluate(`document.querySelector('#board-tests-local-list .case-clear-filter').click()`);
    await evaluate(`(() => {
      const el = id => document.getElementById('board-tests-' + id);
      el('new-case').click();
      document.getElementById('case-start-board').click();
      document.getElementById('case-command-mode').click();
      el('case-name').value = 'Shell editor round trip';
      el('commands').querySelector('textarea').value = 'printf ready';
      el('commands').querySelector('input').value = 'ready';
      el('add-command').click();
      el('commands').querySelector(':scope > section:last-child textarea').value = 'printf done';
      el('save-case').click();
    })()`);
    await until(() => evaluate('document.querySelector("#board-tests-definition-view")?.checkVisibility()'), 'saved case in SQLite');
    if (optionPath('--screenshots-dir')) await saveScreenshot('shell-definition.png');
    const id = await evaluate('document.querySelector("#board-tests-case").value');
    const readCase = async () => (await (await fetch(address + 'api/board-test-cases')).json()).cases.find(item => item.id === id);
    const created = await readCase();
    assert.equal(created.revision, 1);
    assert.deepEqual(created.commands, [{command:'printf ready', expected:'ready'}, {command:'printf done', expected:''}]);
    await evaluate(`document.querySelector('#board-tests-edit-case').click();
      document.querySelector('#board-tests-case-timeout').value = '45'; document.querySelector('#board-tests-save-case').click()`);
    await until(() => evaluate('!!document.querySelector("#board-tests-case-rules")?.textContent.includes("45")'), 'revision update');
    const updated = await readCase();
    assert.equal(updated.revision, 2);
    assert.equal(updated.timeout, 45);
    assert.deepEqual(updated.commands, created.commands);
    assert.deepEqual(errors, []);
    await require('./browser_local_scripts')({evaluate,rpc,until,address,
      saveScreenshot:optionPath('--screenshots-dir') ? saveScreenshot : undefined});
    assert.deepEqual(errors, []);
    console.log('Browser checked revisions, board and host scripts, offline definitions and explicit preflight.');
    return;
  }
  if (process.argv.includes('--share-only')) {
    await require('./browser_share')({evaluate, rpc, until});
    assert.deepEqual(errors, []);
    return;
  }
  if (process.argv.includes('--titanx-setup-only')) {
    await require('./browser_titanx_setup')({evaluate, rpc, until,
      saveScreenshot:optionPath('--screenshots-dir') ? saveScreenshot : undefined});
    assert.deepEqual(errors, []);
    return;
  }
  if (process.argv.includes('--archive-catalog-only')) {
    await require('./browser_archive_catalog')({evaluate, rpc, until});
    assert.deepEqual(errors, []);
    return;
  }
  if (process.argv.includes('--boot-compare-only')) {
    await require('./browser_boot_compare')({evaluate, rpc, until});
    assert.deepEqual(errors, []);
    return;
  }
  if (process.argv.includes('--device-records-only')) {
    await require('./browser_device_records')({evaluate, rpc, until});
    assert.deepEqual(errors, []);
    return;
  }
  if (process.argv.includes('--command-lists-only')) {
    await require('./browser_command_lists')({evaluate, rpc, until});
    assert.deepEqual(errors, []);
    return;
  }
  if (process.argv.includes('--device-directory-only')) {
    await require('./browser_device_directory')({evaluate, rpc, until,
      saveScreenshot:optionPath('--screenshots-dir') ? saveScreenshot : undefined});
    assert.deepEqual(errors, []);
    return;
  }
  if (process.argv.includes('--workbench-actions-only')) {
    await require('./browser_workbench_actions')({evaluate, rpc, until});
    assert.deepEqual(errors, []);
    console.log('Workbench launcher keyboard, share, locale and settings checks passed.');
    return;
  }
  if (process.argv.includes('--device-usage-only')) {
    await require('./browser_device_usage')({evaluate, rpc, until});
    assert.deepEqual(errors, []);
    return;
  }
  if (process.argv.includes('--flash-progress-only')) {
    await require('./browser_flash_progress')({evaluate, rpc, until});
    assert.deepEqual(errors, []);
    return;
  }
  if (process.argv.includes('--flash-review-only')) {
    await require('./browser_flash_review')({evaluate, rpc, until, onEvent});
    assert.deepEqual(errors, []);
    return;
  }
  if (fleetOnly) {
    await require('./browser_fleet_station')({address, fixture, evaluate, rpc, until});
    assert.deepEqual(errors, []);
    return;
  }
  // Start the serial history check before other views can resize the demo
  // terminal and leave their own stty/TERM commands in its scrollback.
  if (!process.argv.includes('--usb-topology-only')) await require('./browser_command_lists')({evaluate, rpc, until});
  const fleet = await fetch(address + 'api/fleet-node');
  assert.equal(fleet.status, 409, 'the normal demo cannot enroll with a center');
  await until(() => evaluate('!document.querySelector("#b-usb-topology").hidden'), 'USB topology entry');
  await evaluate('document.querySelector("#b-usb-topology").click()');
  await until(() => evaluate('document.querySelector("#usb-topology-status").textContent.includes("演示环境")'), 'demo USB topology status');
  assert.ok(await evaluate('document.querySelector("#usb-topology-dialog").open'));
  await evaluate('document.querySelector("#usb-topology-close").click()');
  await require('./browser_usb_topology')({evaluate, rpc, until,
    saveScreenshot:optionPath('--screenshots-dir') ? saveScreenshot : undefined});
  if (process.argv.includes('--usb-topology-only')) { assert.deepEqual(errors, []); return; }
  await require('./browser_device_directory')({evaluate, rpc, until});
  await require('./browser_flash_review')({evaluate, rpc, until, onEvent});
  await require('./browser_device_usage')({evaluate, rpc, until});
  await require('./browser_device_records')({evaluate, rpc, until});
  await require('./browser_boot_compare')({evaluate, rpc, until});
  await evaluate(`window.beforeLoginSettingsFetch = window.fetch;
    window.fetch = (url, init) => {
      if (url === '/api/plugins/board-control') {
        const base = {id:'modbus-driver',label:'Modbus 继电器',error:''};
        if (init?.method === 'POST') {
          window.installedPlugin = JSON.parse(init.body).id;
          return Promise.resolve(Response.json({...base,state:'installing'}));
        }
        return Promise.resolve(Response.json({available:true, plugins:[{...base,
          state:window.installedPlugin ? 'installed' : 'available',
          manifest:window.installedPlugin ? '/fixture/drivers/manifest.json' : ''}]}));
      }
      if (url !== '/api/settings' || init) return beforeLoginSettingsFetch(url, init);
      const environment = {PROBE:'linux', PROBE_COMMAND:'', AUTO_CONFIGURE_SSH:window.legacyRootSsh,
        LOG_RETENTION_DAYS:'0', LOG_RETENTION_KEEP_MARKED:'1',
        SSH_USER:'root', CONSOLE_USER:'root', SSH_PASSWORD:{$redacted:true}, CONSOLE_PASSWORD:{$redacted:true}};
      const fields = Object.keys(environment).map(name => ({name, secret:name.endsWith('_PASSWORD'),
        choices:{PROBE:['linux','custom','manual'],AUTO_CONFIGURE_SSH:['0','1','false','true'],LOG_RETENTION_KEEP_MARKED:['0','1']}[name]}));
      return Promise.resolve(Response.json({revision:'fixture', active_revision:'fixture',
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
      table.closest('details').open = true;
      const rect = table.getBoundingClientRect();
      return rect.width > 0 && rect.right <= innerWidth; })()`));
    assert.equal(await evaluate('document.querySelector("#setting-ssh-password").value'), '');
    await evaluate('document.querySelector("#settings-tab-storage").click()');
    assert.equal(await evaluate('document.querySelector("#setting-log-retention-days").value'), '0');
    assert.deepEqual(await evaluate('Array.from(document.querySelector("#setting-log-retention-keep-marked").options, x => [x.value, x.textContent])'),
      [['0', '关闭'], ['1', '开启']]);
    assert.equal(await evaluate('document.querySelector("#setting-log-retention-keep-marked").value'), '1');
    if (legacy === 'true') {
      await evaluate('document.querySelector("#settings-tab-plugins").click()');
      await until(() => evaluate('!!document.querySelector("#settings-panel-plugins .board-plugin button")'), 'board plugin catalog');
      await evaluate('document.querySelector("#settings-panel-plugins .board-plugin button").click()');
      await until(() => evaluate('document.querySelector("#settings-panel-plugins .board-plugin input")?.value === "/fixture/drivers/manifest.json"'),
        'board plugin installation receipt');
      assert.equal(await evaluate('window.installedPlugin'), 'modbus-driver');
    }
    await evaluate('document.querySelector(".settings-header button").click()');
    await until(() => evaluate('!document.querySelector(".settings-dialog")'), 'settings dialog closed');
  }
  await evaluate('window.fetch = beforeLoginSettingsFetch; delete window.beforeLoginSettingsFetch; delete window.legacyRootSsh;');
  await evaluate('document.querySelector("#b-settings").click()');
  await until(() => evaluate('!!document.querySelector("#settings-tab-transfer")'), 'configuration import and export');
  const imported = await evaluate(`(async () => {
    const before = await fetch('/api/settings').then(r => r.json());
    const days = before.configuration.environment.LOG_RETENTION_DAYS === '14' ? '15' : '14';
    document.querySelector('#settings-tab-transfer').click();
    const transfer = new DataTransfer();
    transfer.items.add(new File([JSON.stringify({format:'decklab-settings',version:1,
      configuration:{version:1,environment:{LOG_RETENTION_DAYS:days}}})], 'fixture.json'));
    const input = document.querySelector('#settings-import-file');
    input.files = transfer.files;
    input.dispatchEvent(new Event('change'));
    return {days, revision:before.revision};
  })()`);
  await until(() => evaluate('document.querySelector(".settings-status").textContent.includes("已载入配置")'),
    'configuration pack loaded as draft');
  assert.equal(await evaluate('document.querySelector("#setting-log-retention-days").value'), imported.days);
  assert.equal(await evaluate('fetch("/api/settings").then(r => r.json()).then(s => s.revision)'), imported.revision);
  await evaluate(`(() => {
    const confirm = window.confirm;
    window.confirm = () => true;
    try { document.querySelector('.settings-header button').click(); }
    finally { window.confirm = confirm; }
  })()`);
  await until(() => evaluate('!document.querySelector(".settings-dialog")'), 'configuration draft discarded');
  await rpc('Emulation.setDeviceMetricsOverride', {width:1440,height:960,deviceScaleFactor:1,mobile:false});
  await require('./browser_titanx_setup')({evaluate, rpc, until});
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
  assert.ok(await evaluate(`(() => {
    const version = document.querySelector('#decklab-version');
    const direct = document.querySelector('#b-usb-direct-flash');
    const topology = document.querySelector('#b-usb-topology');
    return version.textContent === '演示工位' && version.disabled &&
      (innerWidth <= 1000 || direct.offsetWidth === topology.offsetWidth);
  })()`), 'demo label and full-width USB action');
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
  await until(() => evaluate('document.getElementById("b-compact-board").clientWidth > 0'), 'compact board controls');
  assert.equal((await bounds('#device-pane')).width, 0, 'phone leaves room for the selected terminal');
  assert.ok((await bounds('#b-device-pane')).width > 0, 'phone switcher remains reachable');
  await evaluate('document.querySelector("#b-device-pane").click()');
  assert.ok((await bounds('#device-pane')).width > 0, 'phone switcher still works with a collapsed desktop list');
  assert.equal(await evaluate('localStorage.getItem("decklab-pane-collapsed")'), '1');
  await rpc('Emulation.setDeviceMetricsOverride', {width:1440,height:960,deviceScaleFactor:1,mobile:false});
  await until(() => evaluate('!document.getElementById("device-pane").clientWidth'), 'restore desktop preference');
  await evaluate('document.querySelector("#b-device-pane").click()');
  assert.equal((await bounds('#d-term')).width, workspaceWidth);
  await rpc('Emulation.setDeviceMetricsOverride', {width:390,height:844,deviceScaleFactor:1,mobile:true});
  for (const [toggle, button] of [['b-compact-board', 'b-agent-share'], ['b-compact-input', 'b-input-owner']]) {
    await until(() => evaluate(`document.getElementById('${toggle}').clientWidth > 0`), toggle);
    await evaluate(`document.getElementById('${toggle}').click()`);
    assert.equal(await evaluate(`['b-send','${button}'].every(id => {
      const rect=document.getElementById(id).getBoundingClientRect();
      return rect.width > 0 && rect.left >= 0 && rect.right <= innerWidth;
    })`), true, button);
    await evaluate(`document.getElementById('${toggle}').click()`);
  }
  await rpc('Emulation.setDeviceMetricsOverride', {width:1440,height:960,deviceScaleFactor:1,mobile:false});
  await evaluate('document.querySelector("#b-agent-share").click()');
  assert.equal(await evaluate('document.querySelector("#agent-share-scope").value'), 'all');
  if (await evaluate('fetch("/api/access").then(response => response.json()).then(access => access.mcp_enabled)')) {
    await evaluate('(() => { const field = document.querySelector("#agent-share-scope"); field.value = "device"; field.dispatchEvent(new Event("change")); })()');
    const selectedSerial = await evaluate(`(async () => {
      const selected = document.querySelector('#grid .dev.sel').dataset.key;
      const {devices} = await (await fetch('/api/devices')).json();
      return devices.find(device => device.key === selected).serial;
    })()`);
    await evaluate('document.querySelector("#agent-share-create").click()');
    await until(() => evaluate('!document.querySelector("#agent-share-copy").hidden && !!document.querySelector("#agent-share-grants button")'), 'issued grant');
    const remote = await evaluate(`(async () => {
      const address = document.querySelector('#agent-share-url');
      address.value = location.origin; address.dispatchEvent(new Event('input'));
      const [{type, url, headers}] = Object.values(JSON.parse(document.querySelector('#agent-share-text').value).mcpServers);
      const response = await fetch(url, {
        method: 'POST',
        headers: {...headers, 'Content-Type': 'application/json', Accept: 'application/json, text/event-stream'},
        body: JSON.stringify({jsonrpc: '2.0', id: 1, method: 'initialize',
          params: {protocolVersion: '2025-06-18', capabilities: {}, clientInfo: {name: 'DeckLab smoke', version: '1'}}})
      });
      const hello = await response.json();
      const call = (method, signal) => fetch(url, {method: 'POST', signal, headers: {...headers,
        'MCP-Protocol-Version': hello.result.protocolVersion,
        'Content-Type': 'application/json', Accept: 'application/json, text/event-stream'},
        body: JSON.stringify({jsonrpc: '2.0', ...method})});
      await call({method: 'notifications/initialized'});
      if (${process.argv.includes('--require-mcp')}) {
        const listen = await call({id: 6, method: 'subscriptions/listen'}, AbortSignal.timeout(1000));
        if (listen.status !== 200 || !listen.headers.get('content-type')?.startsWith('application/json') ||
            (await listen.json()).error?.code !== -32601) throw new Error('Unexpected listen response');
      }
      const tools = await (await call({id: 2, method: 'tools/list'})).json();
      const listed = await (await call({id: 3, method: 'tools/call',
        params: {name: 'list_devices', arguments: {}}})).json();
      const boards = listed.result?.structuredContent?.devices || [];
      const access = await (await call({id: 4, method: 'tools/call',
        params: {name: 'get_workbench_access', arguments: {}}})).json();
      const view = access.result?.structuredContent;
      const webAccess = await (await fetch(new URL('/api/access', url), {headers})).json();
      // Do not send the issued credential through CDP or include it in assertion output.
      window.checkRevokedGrant = async () => (await call({id: 5, method: 'tools/list'})).status;
      return {type, path: new URL(url).pathname, status: response.status,
        hasList: tools.result?.tools.some(tool => tool.name === 'list_devices'),
        scope: view?.grant_scope, matchesWeb: view?.grant_scope === webAccess.grant_scope &&
          view?.workbench_actions?.usb_topology === webAccess.usb_topology_enabled,
        hasTopology: view?.workbench_actions?.usb_topology,
        boardIds: boards.map(board => board.serial)};
    })()`);
    assert.deepEqual(remote, {type: 'http', path: '/mcp', status: 200, hasList: true,
      scope: 'device', matchesWeb: true, hasTopology: false,
      boardIds: [selectedSerial]});
    await evaluate('document.querySelector("#agent-share-grants button").click()');
    await until(() => evaluate('document.querySelector("#agent-share-text").hidden && !document.querySelector("#agent-share-create").disabled'), 'revoked grant cleared');
    assert.equal(await evaluate('checkRevokedGrant()'), 401, 'revoked HTTP MCP grants cannot list tools');
    if (demo) {
      expectGrantRevocation(process.argv.includes('--require-mcp'));
    }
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
  const recordMounts = ['record-panel-logs', 'record-panel-sessions', 'record-panel-events', 'record-panel-inputs',
    'record-panel-commands', 'record-panel-tasks', 'record-panel-usage', 'archive-filter', 'task-refresh'];
  await evaluate(`void (window.recordMounts = ${JSON.stringify(recordMounts)}.map(id => document.getElementById(id)));`);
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
  assert.equal(await evaluate(`recordMounts.every(node => node && node.isConnected &&
    document.querySelectorAll('#' + node.id).length === 1 && document.getElementById(node.id) === node)`), true,
    'switching terminal side panels keeps a single mounted copy of each view and its controls');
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
  await evaluate(`document.querySelector('#terminal-search').value = '6.18.0-demo'; document.querySelector('#terminal-search').dispatchEvent(new Event('input', {bubbles:true}));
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
  await until(() => evaluate('document.querySelector("#b-transport")?.textContent.includes("整板可预约")'),
    'verified idle transport inventory');
  assert.equal(await evaluate('document.querySelector("#transport-panel").offsetHeight'), 0);
  await evaluate('document.querySelector("#terminal-view-menu")?.hidePopover?.()');
  await saveScreenshot('demo-overview.png');
  await evaluate('window.originalDemoTerm=demoTerm;window.originalClientId=DeckLabUI.clientId;DeckLabI18n.setLocale("en")');
  await until(() => evaluate('document.querySelector("#b-input-owner").textContent.includes("Reserve input")'), 'English UI');
  assert.equal(await evaluate('demoTerm===originalDemoTerm && DeckLabUI.clientId===originalClientId'), true);
  assert.equal(await evaluate('document.querySelector("#b-agent-share").textContent.includes("AI access")'), true);
  assert.equal(await evaluate('document.querySelector("#decklab-version").textContent'), 'Demo station');
  await until(() => evaluate('document.querySelector("#b-transport")?.textContent.includes("Board available")'),
    'English resource status');
  await saveScreenshot('demo-overview-en.png');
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
  await until(() => evaluate('peerPage.contentDocument.querySelector("#b-transport")?.textContent.includes("串口占用")'),
    'second page sees the exact keyboard conflict');
  const terminalHeight = () => evaluate('document.querySelector("#d-term").getBoundingClientRect().height');
  const beforePanel = await terminalHeight();
  assert.ok(beforePanel > 0);
  await evaluate('document.querySelector("#b-transport").click()');
  await until(() => evaluate('document.querySelector("#b-transport").getAttribute("aria-expanded") === "true"'
    + ' && document.querySelector("#transport-panel").offsetHeight > 0'), 'channel panel opened');
  assert.equal(await terminalHeight(), beforePanel, 'opening the channel panel does not resize the terminal');
  assert.equal(await evaluate('document.activeElement.id'), 'b-transport', 'keyboard focus leaves the terminal while inspecting channels');
  assert.deepEqual(await evaluate('Array.from(document.querySelectorAll("#transport-panel .transport-name"), el => el.textContent)'),
    ['串口', 'ADB', 'SSH', '远程桌面', '文件传输', '刷机 USB', '板控', '整板']);
  assert.equal(await evaluate('document.querySelector("#transport-panel .transport-restricted")?.textContent'), '需独占');
  assert.ok(await evaluate('document.querySelector("#transport-status .transport-body").textContent.includes("当前页面")'));
  await until(() => evaluate('document.querySelector(\'#grid [data-key="demo-k1"]\')?.textContent.includes("串口占用")'), 'serial ownership badge');
  assert.ok(await evaluate('document.querySelector("#transport-status .transport-body").textContent.includes("远程桌面未占用")'));
  await saveScreenshot('demo-resources.png');
  for (const type of ['keyDown', 'keyUp']) {
    await rpc('Input.dispatchKeyEvent', {type, key:'Escape', code:'Escape', windowsVirtualKeyCode:27});
  }
  await until(() => evaluate('document.querySelector("#b-transport").getAttribute("aria-expanded") === "false"'
    + ' && !document.querySelector("#transport-panel").offsetHeight'), 'channel panel dismissed');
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

  await until(() => evaluate('document.querySelector("#b-transport")?.textContent.includes("整板可预约")'
    + ' && document.querySelector("#transport-panel").textContent.includes("串口可输入")'),
    'keyboard released in the resource summary');

  // The demo SSH transport shares one shell and one input owner across both pages.
  assert.ok(await evaluate(`!performance.getEntriesByType('resource').some(entry =>
    ['/static/terminal-view.js', '/static/terminal-sessions.js'].includes(new URL(entry.name).pathname))`));
  await evaluate(`Array.from(document.querySelectorAll('#d-tabs button'))
    .find(button => button.textContent.includes('+ SSH 会话')).click()`);
  await until(() => evaluate('!!document.querySelector(`#d-tabs .on[data-kind="ssh"]`) && '
    + contents + '.includes("DeckLab simulated SSH session")'), 'SSH session opened from the terminal tabs');
  await until(() => evaluate('!document.querySelector("#d-in").disabled && document.querySelector("#b-takeover").hidden'),
    'the opening page controls SSH without taking over its own session');
  const ssh = (await (await fetch(address + 'api/sessions?key=demo-k1')).json()).sessions.find(s => s.kind === 'ssh');
  assert.ok(ssh?.sid);
  const stream = await (await fetch(address + 'api/session?key=demo-k1&wait=0&sid=' + encodeURIComponent(ssh.sid))).json();
  assert.equal(stream.terminal_state.controller.client_id, await evaluate('DeckLabUI.clientId'));
  assert.equal(stream.terminal_state.control_revision, 1);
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
  await evaluate(`peerPage.contentDocument.querySelector('#d-in').focus()`);
  await rpc('Input.insertText', {text:'echo shared-ssh-output'});
  await evaluate(`peerPage.contentDocument.querySelector('#b-send').click()`);
  await until(() => evaluate(contents + '.split("\\n").some(line => line.trim() === "shared-ssh-output")'),
    'original page sees the peer command result');
  await saveScreenshot('demo-session-takeover.png');
  await evaluate('document.querySelector("#b-takeover").click()');
  await until(() => evaluate('!document.querySelector("#d-in").disabled'
    + ' && peerPage.contentDocument.querySelector("#d-in").disabled'
    + ' && !peerPage.contentDocument.querySelector("#d-status").textContent.includes("已接管 SSH 输入")'),
    'first page takes back SSH and the peer no longer sees its earlier takeover message');
  await evaluate(`document.querySelector('#d-tabs [data-kind="serial"]').click();
    document.querySelector('#b-tasks').click()`);
  const openTaskSession = `Array.from(document.querySelectorAll('#d-tasks .task-card'))
    .find(row => row.textContent.includes(${JSON.stringify(ssh.sid)}))
    ?.querySelectorAll('button')`;
  const openTaskButton = `Array.from(${openTaskSession} || []).find(button => button.textContent === '打开会话')`;
  await until(() => evaluate(`!!(${openTaskButton})`), 'SSH connection receipt');
  await evaluate(`(${openTaskButton}).click()`);
  await until(() => evaluate('!!document.querySelector(`#d-tabs .on[data-kind="ssh"]`)'),
    'original live session opened from its receipt');
  await evaluate(`document.querySelector('#d-tabs .on[data-kind="ssh"] + button.x').click()`);
  await until(() => evaluate('!!document.querySelector(`#d-tabs .on[data-kind="serial"]`)'
    + ' && !document.querySelector(`#d-tabs [data-kind="ssh"]`)'), 'closing SSH returns to serial');
  await until(() => evaluate(`!!(${openTaskButton})`), 'closed session retains its original receipt');
  await evaluate(`(${openTaskButton}).click()`);
  await until(() => evaluate('document.querySelector("#d-status").textContent.includes("原终端当前不可用。")'),
    'closed session receipt explains unavailability');
  assert.equal(await evaluate('!!document.querySelector(`#d-tabs [data-kind="ssh"]`)'), false);
  await evaluate('document.querySelector("#b-tasks").click()');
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
  await evaluate(`{
    const originalFetch = window.fetch.bind(window);
    window.copyAdmission = {requestId:'', submissions:0, lookups:0, restore:() => { window.fetch = originalFetch; }};
    window.fetch = async (input, options) => {
      const url = new URL(input, location.href);
      if (url.pathname === '/api/task-start' && options?.method === 'POST') {
        const task = JSON.parse(options.body);
        if (task.kind === 'file-copy') {
          const response = await originalFetch(input, options);
          if (!response.ok) return response;
          copyAdmission.requestId = task.request_id;
          copyAdmission.submissions++;
          throw new TypeError('Lost response after the collector accepted the copy');
        }
      }
      if (url.pathname === '/api/task' && url.searchParams.get('request_id') === copyAdmission.requestId)
        copyAdmission.lookups++;
      return originalFetch(input, options);
    };
    }
    document.querySelector('#ft-mode').value='copy';
    document.querySelector('#ft-mode').dispatchEvent(new Event('change'));
    document.querySelector('#ft-target-device').value='demo-k3';
    document.querySelector('#ft-target-device').dispatchEvent(new Event('change'));
    document.querySelector('#ft-source').value='/root/log.txt';
    document.querySelector('#ft-source').dispatchEvent(new Event('input'));
    document.querySelector('#ft-target').value='/tmp/browser-copy.log';
    document.querySelector('#ft-target').dispatchEvent(new Event('input'));
    document.querySelector('#ft-start').click();`);
  assert.equal(await evaluate('document.querySelector("#ft-destination-channel-field").hidden'), false);
  await until(() => evaluate('document.querySelector("#ft-status").textContent.includes("板间复制完成")'), 'collector-owned browser copy');
  const recoveredRequest = await evaluate(`(() => {
    const {requestId, submissions, lookups, restore} = copyAdmission;
    restore();
    return {requestId, submissions, lookups};
  })()`);
  assert.match(recoveredRequest.requestId, /^[a-f0-9]{32}$/);
  assert.equal(recoveredRequest.submissions, 1);
  assert.equal(recoveredRequest.lookups, 1);
  const copied = (await (await fetch(address + 'api/tasks?category=file-transfer&target_serial=DEMO-001')).json()).tasks
    .find(task => task.kind === 'file-copy');
  assert.equal(copied.state, 'completed');
  assert.equal(copied.request_id, recoveredRequest.requestId);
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
  await saveScreenshot('demo-transfer-receipt.png');
  await rpc('Emulation.setDeviceMetricsOverride', {width:390,height:844,deviceScaleFactor:1,mobile:true});
  assert.equal(await evaluate(`(() => {
    const receipt = document.querySelector('#ft-review-dialog');
    return receipt.getBoundingClientRect().right <= window.innerWidth && receipt.scrollWidth <= receipt.clientWidth;
  })()`), true, 'file transfer receipt fits a narrow viewport');
  await rpc('Emulation.setDeviceMetricsOverride', {width:1440,height:960,deviceScaleFactor:1,mobile:false});
  await evaluate('document.querySelector("#ft-review-dialog").close()');
  await evaluate('document.querySelector("#ft-close").click()');
  // Start via the real UI, then reload the page and recover server-owned history.
  await evaluate('DeckLabUI.showTerminalStatus(""); void 0');
  const beforeIdentify = await bounds('#d-term');
  await evaluate('document.querySelector("#b-identify").click()');
  await until(() => evaluate('document.querySelector("#d-status").textContent.includes("识别完成")'), 'background identification');
  assert.deepEqual(await bounds('#d-term'), beforeIdentify, 'identifying a board keeps the terminal viewport');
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
  await saveScreenshot('demo-task-drawer-narrow.png');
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
      const originalResponse = await original(url, options);
      const payload = await originalResponse.json();
      gate.sourceHasIdentify = payload.tasks.some(task => task.kind === 'identify');
      gate.signal = options.signal;
      await pending;
      // Simulate a buffered response that reaches the page even after the network read was cancelled.
      const response = Response.json(payload, {status:originalResponse.status});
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
  assert.equal(await evaluate('taskDrawerGate.signal?.aborted'), true, 'switching boards aborts the outstanding source history');
  await evaluate('taskDrawerGate.release()');
  await until(() => evaluate('taskDrawerGate.consumed === true'), 'the deliberately buffered source history reached the task drawer');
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
    document.querySelector('#ft-start').click();`);
  await until(() => evaluate('document.querySelector("#ft-status").textContent.includes("上传完成")'), 'browser staged upload');
  const uploaded=(await (await fetch(address+'api/tasks')).json()).tasks.find(task=>task.kind==='file-upload');
  assert.equal(uploaded.state,'completed');
  await evaluate(`document.querySelector('#ft-mode').value='download';
    document.querySelector('#ft-mode').dispatchEvent(new Event('change'));
    document.querySelector('#ft-source').value='/tmp/browser-upload.bin';
    document.querySelector('#ft-source').dispatchEvent(new Event('input'));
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
  await saveScreenshot('demo-ui.png');

  await rpc('Page.addScriptToEvaluateOnNewDocument', {source: `(() => {
    const fallback = window.fetch.bind(window);
    const visual = '00000000000000000000000000000001';
    const olderVisual = '00000000000000000000000000000002';
    const loginCase = {id:'SIGN-IN', title:'从 GNOME 登录页进入桌面', session:'login', login_action:'sign-in', assertion:'建立用户会话'};
    const desktopCase = {id:'DESKTOP-SCREEN', title:'读取桌面画面', session:'desktop', assertion:'显示 GNOME 桌面'};
    let loginAccount = {username:'', password_saved:false, allow_mcp:false, revision:''};
    let loginRun = null;
    const liveLoginRun = () => ({...loginRun, state:'running', current_case:desktopCase.id,
      login:{desktop_handoff:true}, results:loginRun.results.slice(0,1)});
    const teamId = 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa';
    const teamCase = {id:7, name:'验证桌面服务', code:'FIXTURE-7', personal:true, automated:true, review_status:2, runnable:true,
      execution_mode:'script', target:'board', script_sha256:'c'.repeat(64),
      prerequisite:'可读取系统服务', steps:[{command:'true', expected:'退出码为 0'}]};
    const visualCase = {...teamCase, id:8, code:'FIXTURE-8', name:'验证语言搜索', target:'desktop', script_sha256:undefined,
      execution_mode:'ai_visual', visual_sha256:'a'.repeat(64), desktop_access:'allowed',
      prerequisite:'首次启动', steps:[{command:'搜索语言', expected:'出现匹配项'}]};
    const visualTaskId = 'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb';
    const teamTask = {id:teamId, kind:'team-plan', state:'completed', progress:{total:2}, result:{source:'titanx',
      case_name:teamCase.name, personal:true, platform_device:'fixture-board', platform_task_id:19, completed_rounds:2,
      recent_rounds:[{round:1,status:'passed'}, {round:2,status:'passed'}]}};
    const visualTask = {...teamTask, id:visualTaskId, progress:{total:1},
      result:{...teamTask.result, personal:true, execution_mode:'ai_visual', platform_task_id:20,
        case_name:visualCase.name, recent_rounds:[{round:1,status:'passed'}], completed_rounds:1}};
    const sessions = JSON.parse(sessionStorage.getItem('demo-agent-chats') || '{}');
    const time = Date.now();
    const originalFrame = {id:'fixture-frame',width:1280,height:800};
    const nextFrame = {...originalFrame,id:'fixture-next-frame'};
    const caseTrace = [
      {step:0, phase:'tool-end', tool:'capture_desktop', ok:true, duration_ms:98,
        frame:originalFrame, replay_frame:originalFrame.id},
      {step:1, phase:'tool-end', tool:'click_desktop', ok:true, outcome:'acknowledged', duration_ms:120,
        frame_id:originalFrame.id, input:{action:'click',x:640,y:240}, id:'fixture-click', decision:'点开网络设置'},
      {step:2, phase:'tool-end', tool:'click_desktop', ok:false, outcome:'unknown',
        frame_id:'missing-frame', input:{action:'click',x:80,y:90}, error:'缺少回执'},
      {step:3, phase:'tool-end', tool:'capture_desktop', ok:true, duration_ms:95,
        frame:nextFrame, replay_frame:nextFrame.id, decision:'查看操作后的桌面'}
    ];
    const archivedRun = {run_id:visual, state:'completed', stage:'desktop', cases:[desktopCase],
      results:[{id:desktopCase.id, verdict:'PASS', answer:'桌面显示正常。', turn_id:'fixture-visual',
        desktop_connection:{provider:'vnc', transport:'usb'}, screenshot:nextFrame,
        input_observations:[{frame:originalFrame}]}], lease_released:true};
    const history = (run_id, title, created) =>
      ({run_id, title, state:'completed', completed:1, total:1, created, verdicts:{PASS:1}});
    sessions[visual] = {
      chat: {id:visual, source:'visual', target:'Pico-ITX', title:'检查已登录的 GNOME 桌面', updated:time, board:'DEMO-SN'},
      turns: [{id:'fixture-visual', message:'验证桌面进入后可读取画面。', started:time, state:'completed',
        answer:'桌面显示正常。', verdict:'PASS',
        events:caseTrace}]
    };
    function frameResponse(frame) {
      if (![originalFrame.id, nextFrame.id].includes(frame)) return Promise.resolve(new Response(null,{status:404}));
      const screen = document.createElement('canvas'); screen.width = 1280; screen.height = 800;
      const ctx = screen.getContext('2d');
      ctx.fillStyle = frame === originalFrame.id ? '#28486c' : '#306045'; ctx.fillRect(0,0,1280,800);
      if (frame === originalFrame.id) {
        ctx.fillStyle = '#e4edf5'; ctx.fillRect(535,196,210,88);
        ctx.fillStyle = '#263c54'; ctx.font = '28px sans-serif'; ctx.fillText('Network settings',545,250);
      }
      return new Promise(resolve => screen.toBlob(blob => resolve(new Response(blob)), 'image/png'));
    }
    window.fetch = (input, options) => {
      const url = new URL(typeof input === 'string' ? input : input.url, location.origin);
      if (url.pathname === '/api/team-test-cases') {
        const view = url.searchParams.get('view');
        if (view === 'detail' && url.searchParams.get('id') === '7' &&
            url.searchParams.get('serial') === 'DEMO-002' && url.searchParams.get('connection_id'))
          return Promise.resolve(Response.json({configured:true, case:teamCase, mapped:true}));
        if (view === 'detail' && url.searchParams.get('id') === '8')
          return Promise.resolve(Response.json({configured:true, mapped:true, case:window.demoVisualAllowed ? visualCase :
            {...visualCase, runnable:false, desktop_access:'disabled'}}));
        if (view === 'round' && url.searchParams.get('task_id') === visualTaskId)
          return Promise.resolve(Response.json({round:{round:1}, execution_mode:'ai_visual', logs:['fixture visual result'],
            visual_sha256:visualCase.visual_sha256, plan_url:'https://example.test/task/taskdetail?id=20'}));
        if (view === 'round' && url.searchParams.get('task_id') === teamId && url.searchParams.get('serial') === 'DEMO-002') {
          const round = Number(url.searchParams.get('round'));
          return Promise.resolve(Response.json({round:{}, commands:[{id:'fixture-step-' + round, round, kind:'ssh-command',
            phase:'execute', exit_code:0, command:'true', stdout:'fixture-stdout-' + round, stderr:'fixture-stderr-' + round}],
            logs:['fixture-platform-log-' + round], serial:{data:'fixture-UART-' + round}}));
        }
        if (view === 'cases' && url.searchParams.get('key') === 'demo-k3' &&
            url.searchParams.get('serial') === 'DEMO-002' && url.searchParams.get('connection_id'))
          return Promise.resolve(Response.json({configured:true, personal:true, page:1, page_size:20, total:2, cases:[teamCase,visualCase]}));
        return Promise.resolve(Response.json({error:'TitanX 读取参数不匹配'}, {status:400}));
      }
      if (url.pathname === '/api/task-start' && options?.method === 'POST') {
        const body = JSON.parse(options.body);
        if (body.source === 'titanx') {
          window.boardTestsTeamRequest = body;
          if (body.case === visualCase.id && body.visual_sha256 === visualCase.visual_sha256 && body.rounds === 1 &&
              body.kind === 'board-test' && body.serial === 'DEMO-002' && body.connection_id && body.request_id)
            return Promise.resolve(Response.json({task:visualTask}));
          if (body.kind !== 'board-test' || body.case !== 7 || body.rounds !== 2 ||
              body.serial !== 'DEMO-002' || !body.connection_id || !body.request_id)
            return Promise.resolve(Response.json({error:'TitanX 执行参数不匹配'}, {status:400}));
          return Promise.resolve(Response.json({task:teamTask}));
        }
      }
      if (url.pathname === '/api/task' && url.searchParams.get('id') === teamId)
        return Promise.resolve(Response.json({task:teamTask}));
      if (url.pathname === '/api/task' && url.searchParams.get('id') === visualTaskId)
        return Promise.resolve(Response.json({task:visualTask}));
      if (url.pathname === '/api/visual-case-catalog')
        return Promise.resolve(Response.json({revision:'browser-fixture', cases:[loginCase, desktopCase]}));
      if (url.pathname === '/api/visual-login-account') {
        if (options?.method === 'POST') {
          const body = JSON.parse(options.body);
          if (body.username !== 'fixture' || body.password !== 'synthetic-login-password' || !body.connection_id)
            return Promise.resolve(Response.json({error:'账号提交不完整'}, {status:400}));
          if (body.expected_revision !== loginAccount.revision)
            return Promise.resolve(Response.json({error:'专用测试账号已变化，请重新打开读取'}, {status:409}));
          loginAccount = {username:body.username, password_saved:true, allow_mcp:body.allow_mcp, revision:'1'.repeat(64)};
        }
        return Promise.resolve(Response.json(loginAccount));
      }
      if (url.pathname === '/api/visual-case-run') {
        if (options?.method !== 'POST') {
          if (url.searchParams.has('serial')) {
            const before = url.searchParams.get('before');
            const created = Math.floor(time / 1000);
            const next = created + ':' + visual;
            if (url.searchParams.get('serial') !== 'DEMO-002' || !['', next].includes(before))
              return Promise.resolve(Response.json({error:'历史查询不完整'}, {status:400}));
            if (before === next)
              return Promise.resolve(Response.json({runs:[history(olderVisual,'上一次 GNOME 检查',created - 60)],next:''}));
            return Promise.resolve(Response.json({runs:[history(visual,'历史 GNOME 桌面检查',created)],next}));
          }
          const id = url.searchParams.get('run_id');
          if (id === visual) return Promise.resolve(Response.json(archivedRun));
          return Promise.resolve(loginRun?.run_id === id
            ? Response.json(window.completeVisualFixture ? loginRun : liveLoginRun())
            : Response.json({error:'运行不存在'}, {status:404}));
        }
        const body = JSON.parse(options.body);
        if (body.stage !== 'post-setup' || body.case_id !== null || Object.hasOwn(body, 'password') || !loginAccount.password_saved)
          return Promise.resolve(Response.json({error:'运行请求不完整'}, {status:400}));
        loginRun = {run_id:body.run_id, stage:body.stage, cases:[loginCase,desktopCase], state:'completed',
          results:[{id:loginCase.id, verdict:'PASS', answer:'GNOME 用户会话已建立',
            screenshot:{id:'final'}, input_observations:[{frame:{id:'initial'}}]},
            {id:desktopCase.id, verdict:'PASS', answer:'沿用本轮登录桌面'}], lease_released:true};
        return Promise.resolve(Response.json(liveLoginRun()));
      }
      if (['/api/visual-case-replay', '/api/visual-case-screenshot'].includes(url.pathname)) {
        if (url.searchParams.get('run_id') !== visual || url.searchParams.get('case_id') !== desktopCase.id)
          return Promise.resolve(Response.json({error:'记录不存在'}, {status:404}));
        if (url.pathname === '/api/visual-case-screenshot')
          return frameResponse(url.searchParams.get('before') === '1' ? originalFrame.id : nextFrame.id);
        if (url.searchParams.get('format') === 'png') return frameResponse(url.searchParams.get('frame_id'));
        return Promise.resolve(Response.json({run_id:visual, case_id:desktopCase.id, run_state:archivedRun.state,
          steps:[...caseTrace, {step:4, phase:'tool-end', tool:'run_board_command', ok:true, channel:'ssh', exit_code:0,
            id:'fixture-shell', decision:'记录桌面服务状态'}], frames:{[originalFrame.id]:originalFrame,[nextFrame.id]:nextFrame}}));
      }
      if (sessionStorage.getItem('demo-agent-restricted') && url.pathname.startsWith('/api/device-agent')) {
        if (url.pathname === '/api/device-agent/chats') sessionStorage.setItem('demo-agent-unexpected-chat', '1');
        return Promise.resolve(Response.json({error:'需要主访问凭证'}, {status:403}));
      }
      if (url.pathname === '/api/device-agent/chats') {
        const chat = url.searchParams.get('chat_id'), search = url.searchParams.get('q') || '';
        const source = url.searchParams.get('source');
        const turnId = url.searchParams.get('turn_id');
        if (chat && turnId) {
          const turn = sessions[chat]?.turns.find(item => item.id === turnId);
          if (!turn) return Promise.resolve(Response.json({error:'消息不存在'}, {status:404}));
          window.demoAssistantTurnRead = {chat, turnId};
          return Promise.resolve(Response.json({chat_id:chat,
            turn:turn.state === 'running' ? {...turn, answer:'正在读取工位状态。'} : turn}));
        }
        if (chat) return Promise.resolve(sessions[chat] ? Response.json(sessions[chat]) :
          Response.json({error:'会话不存在'}, {status:404}));
        const chats = Object.values(sessions).filter(row => (!source || source === row.chat.source) &&
          (row.chat.title + ' ' + row.chat.target).includes(search))
          .map(row => ({...row.chat, state:row.turns.at(-1).state}));
        return Promise.resolve(Response.json({chats, next:''}));
      }
      if (url.pathname === '/api/device-agent/frame') {
        const frame = url.searchParams.get('frame_id');
        if (url.searchParams.get('chat_id') !== visual || url.searchParams.get('turn_id') !== 'fixture-visual')
          return Promise.resolve(new Response(null,{status:404}));
        return frameResponse(frame);
      }
      if (url.pathname === '/api/device-agent' && options?.method === 'POST') {
        const req = JSON.parse(options.body);
        window.lastAssistantRequest = req;
        window.assistantStepRequests = [];
        const turn = {id:req.request_id, message:req.message, state:'running', started:Date.now(),
          events:[{phase:'tool-start', step:'model-1', tool:'call_model'}]};
        if (!sessions[req.chat_id]) sessions[req.chat_id] = {
          chat:{id:req.chat_id,title:req.message,source:'web',target:'',board:'',updated:time},turns:[]};
        sessions[req.chat_id].turns.push(turn);
        if (!req.browser_execution) return Promise.resolve(Response.json({error:'网页未启用逐步执行'}, {status:400}));
        return Promise.resolve(Response.json({chat_id:req.chat_id, turn_id:req.request_id,
          browser_step:0, browser_method:'model', browser_token:'a'.repeat(32)}));
      }
      if (url.pathname === '/api/device-agent/step' && options?.method === 'POST') {
        const step = JSON.parse(options.body), req = window.lastAssistantRequest;
        if (step.request_id !== req.request_id || step.token !== 'a'.repeat(32))
          return Promise.resolve(Response.json({error:'步骤编号不符'}, {status:409}));
        window.assistantStepRequests.push([step.step, step.method]);
        const turn = sessions[req.chat_id].turns.find(item => item.id === req.request_id);
        if (step.step === 0 && step.method === 'model') return new Promise(resolve => setTimeout(() => {
          turn.events.push({phase:'tool-end', step:'model-1', tool:'call_model', ok:true, duration_ms:1200});
          resolve(Response.json({browser_step:1,browser_method:'tools/call',browser_token:'a'.repeat(32)}));
        }, 1700));
        if (step.step === 1 && step.method === 'tools/call') {
          if (!turn.events.some(event => event.tool === 'list_devices')) {
            turn.events.push({phase:'tool-end', step:0, tool:'list_devices', ok:true, duration_ms:12});
            return Promise.reject(new TypeError('Simulated lost response after execution'));
          }
          return Promise.resolve(Response.json({browser_step:2,browser_method:'model',browser_token:'a'.repeat(32)}));
        }
        if (step.step !== 2 || step.method !== 'model')
          return Promise.resolve(Response.json({error:'步骤顺序不符'}, {status:409}));
        turn.state = 'completed'; turn.answer = '工位在线。'; turn.completed = Date.now();
        sessionStorage.setItem('demo-agent-chats', JSON.stringify(sessions));
        return Promise.resolve(Response.json({chat_id:req.chat_id, turn_id:req.request_id}));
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
  await evaluate(`document.querySelector('[data-key="demo-k3"]').click(); document.querySelector('#b-board-tests').click();`);
  await until(() => evaluate(`Boolean(document.querySelector('#board-tests-visual-tab'))`), 'case library');
  await evaluate(`document.querySelector('#board-tests-visual-tab').click();`);
  await until(() => evaluate(`!!document.querySelector('#board-tests-visual-case option[value="DESKTOP-SCREEN"]')`),
    'case library shows the desktop case');
  await evaluate(`const picker = document.querySelector('#board-tests-visual-case');
    picker.value = 'DESKTOP-SCREEN'; picker.dispatchEvent(new Event('change'));`);
  assert.ok(await evaluate(`document.querySelector('#board-tests-visual-definition').checkVisibility() &&
    document.querySelector('#board-tests-visual-assertion').textContent === '显示 GNOME 桌面'`));
  await evaluate(`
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
  await until(() => evaluate(`document.querySelector('#board-tests-visual-status').textContent.includes('1 / 2') &&
    document.querySelector('#board-tests-visual-results li:nth-child(2) summary').textContent.includes('运行中')`),
    'live run shows one completed and one current case');
  await evaluate(`window.expandedLiveCase = document.querySelector('#board-tests-visual-results details');
    expandedLiveCase.open = true; window.completeVisualFixture = true;`);
  await until(() => evaluate(`document.querySelector('#board-tests-visual-results').textContent.includes('GNOME 用户会话已建立')
    && document.querySelector('#board-tests-visual-results').textContent.includes('沿用本轮登录桌面')
    && document.querySelector('#board-tests-visual-status').textContent.includes('2 / 2')`),
    'login and desktop results returned together');
  assert.ok(await evaluate(`expandedLiveCase === document.querySelector('#board-tests-visual-results details') && expandedLiveCase.open`));
  const reference = await evaluate(`(() => {
    const copy = document.querySelector('#board-tests-visual-copy-run');
    const before = document.querySelector('#board-tests-visual-results a[href*="frame_id=initial"]');
    return {id:copy.value, visible:copy.checkVisibility(), image:before?.href};
  })()`);
  assert.ok(reference.visible && /^[0-9a-f]{32}$/.test(reference.id));
  const imageReference = new URL(reference.image);
  assert.equal(imageReference.pathname, '/api/visual-case-replay');
  assert.equal(imageReference.searchParams.get('run_id'), reference.id);
  assert.equal(imageReference.searchParams.get('recorded'), '1');
  assert.equal(imageReference.searchParams.get('format'), 'png');
  await evaluate(`document.querySelector('#board-tests-visual-history').click()`);
  await until(() => evaluate(`document.querySelector('#board-tests-visual-history-list li')?.textContent.includes('历史 GNOME 桌面检查') &&
    !document.querySelector('#board-tests-visual-history-more').disabled`), 'case library run history');
  assert.match(await evaluate(`document.querySelector('#board-tests-visual-history-list li p').textContent`),
    /已完成.*1 \/ 1.*通过 1/);
  await evaluate(`document.querySelector('#board-tests-visual-history-more').click()`);
  await until(() => evaluate(`document.querySelectorAll('#board-tests-visual-history-list li').length === 2 &&
    document.querySelector('#board-tests-visual-history-more').hidden`), 'case library appends earlier runs');
  assert.deepEqual(await evaluate(`Array.from(document.querySelectorAll('#board-tests-visual-history-list button'),
    button => button.textContent)`), ['历史 GNOME 桌面检查', '上一次 GNOME 检查']);
  await evaluate(`document.querySelector('#board-tests-visual-history-list button').click()`);
  await until(() => evaluate(`document.querySelector('#board-tests-visual-results summary')?.textContent === '读取桌面画面 · 通过' &&
    document.querySelector('#board-tests-visual-results').textContent.includes('VNC · USB')`), 'history opens the recorded run');
  assert.ok(await evaluate(`document.querySelector('#board-tests-visual-results').textContent.includes('桌面显示正常。') &&
    document.querySelector('#board-tests-visual-archive').checkVisibility()`));
  await evaluate(`document.querySelector('#board-tests-visual-results details').open = true`);
  assert.deepEqual(await evaluate(`(async () => {
    const links = [...document.querySelectorAll('#board-tests-visual-results a')];
    return Promise.all(links.map(async link => {
      const response = await fetch(link.href);
      const image = await createImageBitmap(await response.blob());
      const canvas = document.createElement('canvas');
      canvas.width = image.width; canvas.height = image.height;
      const context = canvas.getContext('2d');
      context.drawImage(image,0,0);
      const dimensions = [image.width,image.height];
      image.close();
      return [link.textContent,...dimensions,...context.getImageData(0,0,1,1).data];
    }));
  })()`), [['最终截图',1280,800,48,96,69,255],['输入前截图 1',1280,800,40,72,108,255]]);
  await evaluate(`document.querySelector('#board-tests-visual-results button').click()`);
  await until(() => evaluate(`document.querySelector('#device-agent-replay').open &&
    !document.querySelector('#device-agent-replay-image').hidden`), 'case replay opens its original screenshot');
  assert.deepEqual(await evaluate(`(() => {
    const canvas = document.querySelector('#device-agent-replay-image');
    const context = canvas.getContext('2d');
    return [canvas.width,canvas.height,...context.getImageData(0,0,1,1).data,...context.getImageData(640,240,1,1).data];
  })()`), [1280,800,40,72,108,255,255,176,0,255]);
  assert.ok(await evaluate(`document.querySelector('#device-agent-replay-decision').textContent === '点开网络设置' &&
    document.querySelector('#device-agent-replay-facts').textContent.includes('(640, 240)') &&
    document.querySelector('#device-agent-replay-facts').textContent.includes('fixture-click')`));
  await saveScreenshot('demo-board-test-replay.png');
  await rpc('Emulation.setDeviceMetricsOverride', {width:390,height:844,deviceScaleFactor:1,mobile:true});
  assert.ok(await evaluate(`(() => {
    const replay = document.querySelector('#device-agent-replay');
    const frame = document.querySelector('#device-agent-replay-image');
    return replay.getBoundingClientRect().right <= 390 && frame.getBoundingClientRect().right <= 390 &&
      frame.width === 1280 && frame.height === 800;
  })()`));
  await rpc('Emulation.setDeviceMetricsOverride', {width:1440,height:960,deviceScaleFactor:1,mobile:false});
  await evaluate(`document.querySelector('#device-agent-replay-next').click()`);
  await until(() => evaluate(`document.querySelector('#device-agent-replay-position').textContent === '2 / 2'`),
    'case replay groups the command under the second screenshot');
  assert.ok(await evaluate(`(() => {
    const rows = document.querySelector('#device-agent-replay-event-list');
    document.querySelector('#device-agent-replay-events').open = true;
    return rows.children.length === 2 && rows.lastElementChild.checkVisibility() &&
      rows.lastElementChild.textContent.includes('记录桌面服务状态') &&
      rows.lastElementChild.textContent.includes('SSH · 退出码 0 · 回执 fixture-shell');
  })()`));
  await evaluate(`document.querySelector('#device-agent-replay button[type=submit]').click()`);
  await evaluate(`document.querySelector('#board-tests-team-tab').click()`);
  await until(() => evaluate(`!document.querySelector('#board-tests-team-group') &&
    document.querySelectorAll('#board-tests-team-list button').length === 2`), 'TitanX personal catalogue loaded');
  await evaluate(`document.querySelectorAll('#board-tests-team-list button')[1].click()`);
  await until(() => evaluate(`document.querySelector('#board-tests-team-detail').textContent.includes('允许 Agent 使用桌面') &&
    !document.querySelector('.team-run-actions')`), 'a disabled desktop never offers a visual run');
  await evaluate(`document.querySelector('#board-tests-team-list button').click()`);
  await until(() => evaluate(`document.querySelector('#board-tests-team-detail h3')?.textContent === '验证桌面服务' &&
    document.querySelector('#board-tests-team-detail').textContent.includes('退出码为 0')`), 'TitanX prerequisites and steps');
  await evaluate(`(() => {
    document.querySelector('.team-run-actions input').value = '2';
    const restore = window.confirm;
    window.confirm = message => { window.boardTestsConfirmation = message; return true; };
    try { document.querySelector('.team-run-actions button').click(); } finally { window.confirm = restore; }
  })()`);
  await until(() => evaluate(`document.querySelector('#board-tests-result').textContent.includes('计划 #19') &&
    document.querySelector('#board-tests-command-results').textContent.includes('fixture-stdout-2')`),
    'TitanX plan executes once and follows into the durable local run views');
  assert.match(await evaluate('window.boardTestsConfirmation'), /demo-k3.*验证桌面服务.*2 轮/);
  const planRequest = await evaluate('window.boardTestsTeamRequest');
  assert.equal(planRequest.case, 7);
  assert.equal(planRequest.visual_sha256, undefined);
  assert.ok(planRequest.request_id && planRequest.connection_id);
  await evaluate(`document.querySelector('#board-tests-rounds button[data-round="1"]').click()`);
  await until(() => evaluate(`document.querySelector('#board-tests-command-results').textContent.includes('fixture-stdout-1') &&
    document.querySelector('#board-tests-rounds button[data-round="1"]').getAttribute('aria-pressed') === 'true'`),
    'selecting another round replaces the transcript and updates selection');
  assert.ok(await evaluate(`(() => {
    const result = document.querySelector('#board-tests-command-results');
    return result.textContent.includes('fixture-stderr-1') && result.textContent.includes('fixture-platform-log-1') &&
      result.textContent.includes('fixture-UART-1') && !result.textContent.includes('fixture-stdout-2');
  })()`));
  await evaluate(`(() => {
    window.demoVisualAllowed = true;
    document.querySelector('#board-tests-team-tab').click();
  })()`);
  await until(() => evaluate(`document.querySelectorAll('#board-tests-team-list button').length === 2`), 'team case list refreshed');
  await evaluate(`document.querySelectorAll('#board-tests-team-list button')[1].click()`);
  await until(() => evaluate(`document.querySelector('.team-run-actions')?.textContent.includes('创建测试账户')`),
    'visual run explains desktop changes before submission');
  await evaluate(`(() => {
    const restore = window.confirm;
    window.confirm = message => { window.boardTestsConfirmation = message; return true; };
    try { document.querySelector('.team-run-actions button').click(); } finally { window.confirm = restore; }
  })()`);
  await until(() => evaluate(`(() => {
    const result = document.querySelector('#board-tests-command-results');
    return result.textContent.includes('fixture visual result') && !result.textContent.includes('脚本正文') &&
      result.querySelector('a')?.href === 'https://example.test/task/taskdetail?id=20';
  })()`), 'personal visual evidence links the original plan without claiming shell output');
  assert.match(await evaluate('window.boardTestsConfirmation'), /创建测试账户/);
  assert.equal(await evaluate('window.boardTestsTeamRequest.visual_sha256'), 'a'.repeat(64));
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
  await saveScreenshot('demo-device-agent-replay.png');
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
  await evaluate(`document.querySelector('#grid .dev[data-key="demo-k3"]').click();
    document.querySelector('#device-agent-new').click();
    const composer=document.querySelector('#device-agent-message');composer.value='有哪些设备在线？';
    composer.dispatchEvent(new Event('input'));`);
  await until(() => evaluate('!document.querySelector("#device-agent-send").disabled'), 'assistant message ready to send');
  await evaluate('document.querySelector("#device-agent-send").click()');
  assert.equal(await evaluate('document.querySelector("#device-agent-form").hidden'), false);
  assert.deepEqual(await evaluate(`(() => {
    const req = window.lastAssistantRequest;
    return [req.desktop, req.allow_visual_cases, req.share_serial, req.allow_board_commands, req.share_terminal];
  })()`), ['interact', true, true, true, true]);
  assert.ok(await evaluate(`!document.querySelector('#device-agent-observe-only')`));
  await until(() => evaluate('document.querySelector("#device-agent-log").textContent.includes("正在执行")'),
    'live assistant tool status');
  assert.ok(await evaluate('document.querySelector("#device-agent-log").textContent.includes("请求模型")'));
  await until(() => evaluate('document.querySelector("#device-agent-log").textContent.includes("正在读取工位状态。")'),
    'live answer from single assistant turn');
  assert.ok(await evaluate('demoAssistantTurnRead.chat === lastAssistantRequest.chat_id && ' +
    'demoAssistantTurnRead.turnId === lastAssistantRequest.request_id'));
  await until(() => evaluate('document.querySelector("#device-agent-log").textContent.includes("工位在线")'),
    'assistant result');
  assert.deepEqual(await evaluate('assistantStepRequests'),
    [[0,'model'],[1,'tools/call'],[1,'tools/call'],[2,'model']]);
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
  await saveScreenshot('demo-device-agent.png');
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
  if (fixture) await fixture.close();
  for (const child of [demo]) {
    if (child && child.exitCode === null) {
      child.kill('SIGTERM');
      for (let n = 0; n < 40 && child.exitCode === null; n++) await delay(100);
      if (child.exitCode === null) child.kill('SIGKILL');
    }
  }
  await fs.promises.rm(profile, {recursive: true, force: true, maxRetries: 10, retryDelay: 100});
  if (demo && !process.exitCode) {
    await until(() => demo.stderr.readableEnded, 'installed demo diagnostics drained');
    assertInstalledDemoAudit(installedStderr, expectedAudit);
    if (expectedAudit.length) console.log('ok - installed demo MCP audit records match the deliberate rejections');
  }
}).catch(error => {console.error(error); process.exitCode = 1;});
