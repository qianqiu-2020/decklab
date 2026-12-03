'use strict';

const assert = require('node:assert/strict');
const {spawn} = require('node:child_process');
const path = require('node:path');

async function checkTerminalObserver({origin, token, api, rpc, evaluate, click, wait, until}) {
  // The project client already owns the terminal when the observer opens its receipt.
  const {allocation} = await api('/allocations', {request_id:'browser-lease', capabilities:['ssh']});
  const base = '/allocations/' + allocation.id;
  const commands = base + '/commands';
  const submit = (kind, args) => api(commands, {request_id:'browser-' + kind, kind, args});
  const completed = command => until(async () => {
    const row = (await api(commands + '/' + command.id)).command;
    if (['queued', 'sent'].includes(row.status)) return false;
    assert.equal(row.status, 'ok', JSON.stringify(row));
    return true;
  }, command.kind);
  await until(async () => (await api(base)).allocation.state === 'active', 'activate the observer fixture lease');
  assert.equal((await api(base)).allocation.serial, 'DEMO-002');
  const {command: open} = await submit('terminal-open', {channel:'ssh'});
  await completed(open);
  const {session_id} = (await api(commands + '/' + open.id)).command.result;

  await rpc('Page.navigate', {url:origin});
  await wait('!!document.querySelector("#auth-form button") && document.readyState === "complete"', 'open the center');
  await evaluate('document.querySelector("[name=token]").value=' + JSON.stringify(token));
  await click('#auth-form button');
  const receiptButton = `Array.from(document.querySelectorAll('#commands button')).find(b => b.textContent.includes(${JSON.stringify(open.id.slice(0, 8))}))`;
  await wait('!!' + receiptButton, 'find the existing terminal receipt');
  await evaluate(receiptButton + '.click()');
  await wait('document.querySelector("#watch-terminal")?.hidden === false', 'offer continuous observation');
  await click('#watch-terminal');
  await wait('document.querySelector("#watch-output").textContent.includes("root@demo-k3:~#")', 'see the existing SSH prompt without entering a command');
  const history = async () => (await api(commands)).commands;
  await until(async () => (await history()).filter(row => row.kind === 'terminal-read' && row.status === 'ok').length >= 2,
    'keep reading after the first output');
  await click('#watch-terminal');
  assert.equal(await evaluate('document.querySelector("#watch-terminal").getAttribute("aria-pressed")'), 'false');
  const rows = await history();
  assert.deepEqual(rows.filter(row => row.kind !== 'terminal-read').map(row => row.kind), ['terminal-open', 'claim']);
  assert.deepEqual((await api('/allocations')).allocations.map(a => a.id), [allocation.id]);
  for (const row of rows.filter(row => row.kind === 'terminal-read' && row.status === 'ok')) {
    assert.equal((await api(commands + '/' + row.id)).command.result.session_id, session_id);
  }

  await completed((await submit('terminal-close', {session_id})).command);
  await completed((await submit('release', {})).command);
  assert.equal((await api(base)).allocation.state, 'released');
  console.log('ok - center follows the existing lease and terminal with read operations only');
}

// Register through the workstation Web UI and verify which boards the real center receives.
module.exports = async function checkFleetStation({address, profile, evaluate, rpc, until}) {
  const fixture = [
    'import json, sys',
    'from decklab_fleet.http import FleetHTTP',
    'from decklab_fleet.store import FleetStore',
    'store = FleetStore(sys.argv[1])',
    'with FleetHTTP(("127.0.0.1", 0), store) as server:',
    '    print(json.dumps({"port": server.server_port, "invite": store.invite("demo", "personal"), "token": store.project_token("demo")}), flush=True)',
    '    server.serve_forever()',
  ].join('\n');
  const center = spawn(process.env.PYTHON || 'python3', ['-c', fixture, path.join(profile, 'center.sqlite3')], {
    cwd:path.resolve(__dirname, '..'), stdio:['ignore', 'pipe', 'ignore'],
  });
  let ready = '';
  center.stdout.on('data', chunk => { ready += chunk; });
  try {
    await until(() => ready.includes('\n'), 'start temporary resource scheduler');
    const {port, invite, token} = JSON.parse(ready);
    const origin = 'http://127.0.0.1:' + port;
    const pane = '#settings-panel-fleet';
    const wait = (condition, label) => until(() => evaluate(condition), label);
    const click = selector => evaluate('document.querySelector(' + JSON.stringify(selector) + ').click()');
    const api = async (route, body) => {
      const response = await fetch(origin + '/api/fleet' + route, {method:body ? 'POST' : 'GET',
        headers:{Authorization:'Bearer ' + token, 'Content-Type':'application/json'}, body:JSON.stringify(body)});
      assert.equal(response.status, 200);
      return response.json();
    };
    const resources = async () => (await api('/resources')).resources;
    const state = async () => (await fetch(address + 'api/fleet-node')).json();
    const apply = () => click(pane + ' button[type=submit]');
    const feedback = async text => {
      const read = () => evaluate('document.querySelector("#settings-panel-fleet [role=status]").textContent');
      try { await until(async () => await read() === text, text); }
      catch (error) { throw new Error(error.message + ' (status: ' + await read() + ')'); }
    };
    await click('#b-settings');
    await wait('document.querySelector(".settings-dialog")?.open', 'open real workstation settings');
    await click('#settings-tab-fleet');
    await wait('document.querySelector("#settings-panel-fleet input[type=password]") !== null', 'show station registration');
    await evaluate(`DeckLabI18n.setLocale("en");`);
    await wait('document.querySelector("#settings-tab-fleet").textContent === "Resource sharing"', 'English resource sharing tab');
    assert.equal(await evaluate('document.querySelector(".settings-footer").checkVisibility()'), false);
    await evaluate(`(() => {const fields=document.querySelectorAll("#settings-panel-fleet input");
      fields[0].value=${JSON.stringify(origin)}; fields[1].value="Sample 工位名称"; fields[2].value="bad";})()`);
    await apply();
    await feedback('Enter a valid scheduler registration code.');
    await evaluate(`(async () => {
      const before = confirm;
      let asked = 0;
      try {
        window.confirm = () => { asked++; return false; };
        document.querySelector('.settings-header button:last-child').click();
        await Promise.resolve();
        if (asked !== 1 || !document.querySelector('.settings-dialog').open ||
            document.querySelector('#settings-panel-fleet input[type=password]').value !== 'bad') {
          throw new Error('Registration draft lost while correcting the rejected code');
        }
      } finally { window.confirm = before; }
    })()`);
    await evaluate('document.querySelector("#settings-panel-fleet input[type=password]").value=' + JSON.stringify(invite));
    await apply();
    await feedback('Station registered');
    assert.equal(await evaluate('document.querySelector("#settings-panel-fleet strong").textContent'), 'Sample 工位名称');
    assert.equal((await state()).share_all, false);
    assert.deepEqual(await resources(), []);
    const board = pane + ' input[value=DEMO-002]';
    await click(board);
    await apply();
    await feedback('Sharing settings saved');
    await until(async () => {
      const list = await resources();
      return list.length === 1 && list[0].serial === 'DEMO-002' && list[0].available && !list[0].paused;
    }, 'selected board is available in the scheduler');
    await click('.settings-header button:last-child');
    await wait('!document.querySelector(".settings-dialog")', 'close saved settings before visiting the center');
    await checkTerminalObserver({origin, token, api, rpc, evaluate, click, wait, until});
    await rpc('Page.navigate', {url:address});
    await wait('document.querySelectorAll(".dev").length === 3', 'return to the registered workstation');
    await click('#b-settings');
    await wait('document.querySelector(".settings-dialog")?.open', 'open the saved sharing settings');
    await click('#settings-tab-fleet');
    await wait('document.querySelector("#settings-panel-fleet input[value=DEMO-002]")?.checked', 'restore the shared board context');
    await click(pane + ' form > label:first-of-type input');
    await apply();
    await until(async () => {
      const list = await resources();
      return list.length === 1 && list[0].serial === 'DEMO-002' && list[0].paused && !list[0].available;
    }, 'pausing suspends new allocations for this board');
    await wait('document.querySelector("#settings-panel-fleet form")?.inert === false && document.querySelector("#settings-panel-fleet time")', 'show last successful sync');
    await click('.settings-header button:last-child');
    await wait('!document.querySelector(".settings-dialog")', 'close saved station settings');
    await click('#b-settings');
    await wait('document.querySelector(".settings-dialog")?.open', 'reopen station settings');
    await click('#settings-tab-fleet');
    await wait('document.querySelector("#settings-panel-fleet input[value=DEMO-002]")?.checked', 'persist selected device');
    assert.ok(await evaluate('document.querySelector("#settings-panel-fleet form > label:first-of-type input").checked'));
    await rpc('Emulation.setDeviceMetricsOverride', {width:390, height:844, deviceScaleFactor:1, mobile:true});
    assert.ok(await evaluate('document.querySelector("#settings-panel-fleet").scrollWidth <= document.querySelector("#settings-panel-fleet").clientWidth'));
    await click(pane + ' form > label:first-of-type input');
    await click(pane + ' form > label:nth-of-type(2) input');
    assert.ok(await evaluate('document.querySelector("#settings-panel-fleet fieldset").disabled'));
    assert.ok(await evaluate('Array.from(document.querySelectorAll("#settings-panel-fleet fieldset input")).every(input => input.checked)'));
    await click(pane + ' form > label:nth-of-type(2) input');
    assert.deepEqual(await evaluate('Array.from(document.querySelectorAll("#settings-panel-fleet fieldset input:checked"), input => input.value)'), ['DEMO-002']);
    await click(pane + ' form > label:nth-of-type(2) input');
    await apply();
    await until(async () => {
      const list = await resources();
      return ['DEMO-001', 'DEMO-002'].every(sn => list.some(r => r.serial === sn && r.available && !r.paused));
    }, 'resume and include all online boards');
    await evaluate('DeckLabI18n.setLocale("zh-CN")');
    await wait('document.querySelector("#settings-tab-fleet").textContent === "资源共享"', 'Chinese tab');
    await click('.settings-header button:last-child');
    await wait('!document.querySelector(".settings-dialog")', 'close resource sharing');
    await click('#b-settings');
    await wait('document.querySelector(".settings-dialog")?.open', 'open a fresh settings instance');
    await evaluate(`(() => {
      const before = fetch;
      window.fetch = (url, options) => {
        if (url !== '/api/fleet-node') return before(url, options);
        window.fetch = before;
        window.pendingStationRead = options.signal;
        return new Promise((resolve, reject) => options.signal.addEventListener('abort',
          () => reject(new DOMException('Dialog closed', 'AbortError')), {once: true}));
      };
    })()`);
    await click('#settings-tab-fleet');
    await wait('!!window.pendingStationRead', 'start pending station read');
    await click('.settings-header button:last-child');
    await wait('window.pendingStationRead.aborted', 'closing the settings component cancels its pending read');
    await click('#b-settings');
    await wait('document.querySelector(".settings-dialog")?.open', 'reopen settings to leave the center');
    await click('#settings-tab-fleet');
    await wait('document.querySelector("#settings-panel-fleet .settings-actions button:last-child")?.textContent === "退出中心"',
      'show owner exit action');
    await evaluate(`(() => {
      const before = confirm;
      try {
        window.confirm = () => false;
        document.querySelector('#settings-panel-fleet .settings-actions button:last-child').click();
      } finally { window.confirm = before; }
    })()`);
    assert.equal((await state()).enrolled, true);
    await evaluate(`(() => {
      const before = confirm;
      try {
        window.confirm = () => true;
        document.querySelector('#settings-panel-fleet .settings-actions button:last-child').click();
      } finally { window.confirm = before; }
    })()`);
    await feedback('已退出中心');
    assert.equal((await state()).enrolled, false);
    assert.deepEqual(await resources(), []);
    await wait('document.querySelector("#settings-panel-fleet input[type=password]")?.value === ""', 'show a fresh enrollment form');
    await click('.settings-header button:last-child');
    await wait('!document.querySelector(".settings-dialog")', 'close unregistered station settings');
    await rpc('Emulation.setDeviceMetricsOverride', {width:1440, height:960, deviceScaleFactor:1, mobile:false});
    console.log('ok - workstation Web registration, board selection, pause/resume, persisted settings, mobile viewport and translation');
    console.log('ok - workstation Web unenrollment clears sharing only after center confirmation');
  } finally {
    const stopped = new Promise(resolve => center.once('exit', resolve));
    if (center.exitCode === null && center.signalCode === null) { center.kill('SIGTERM'); await stopped; }
  }
};
