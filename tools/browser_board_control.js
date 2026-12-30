'use strict';

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const wait = ms => new Promise(resolve => setTimeout(resolve, ms));
const actions = ['reset', 'enter-download', 'power-on', 'power-off', 'wake'];

function fixture() {
  const starts = [], reads = [], slots = [], taskReads = [], replies = new Map();
  const tasks = new Map(), requestIds = new Map();
  const usbReads = [];
  const bootrom = {target_id:'fixture-rom', target_generation:'fixture-generation', mode:'bootrom',
    supported:true, present:true, chip:'k3', usb:{port_path:[3,4,2]}, eeprom_identity_supported:true};
  const wiring = {name:'Bench <fixture>', number:2, revision:'wiring-revision-1'};
  const replacement = {boards:[]};
  const origin = 'https://control.example.test';
  const controller = {id:'Bench', origin, name:'Bench', area:'', credential_saved:true};
  const caps = key => ({supported:true, actions:key === 'milkv2' ? actions : ['reset'],
    controlled_download_supported:key === 'milkv2' && wiring.controller_state !== 'replaced',
    routes:key === 'milkv2' ? replacement.boards.length
      ? Object.fromEntries(actions.map(action => [action, ['esphome-board','home-assistant']]))
      : {reset:['esphome-board','home-assistant'], 'power-on':['esphome-board']} : {reset:['bmc']},
    wiring:key === 'milkv2' ? wiring : {name:'Second', number:3, revision:'wiring-revision-2'}});
  // Arm one HTTP boundary at a time. A held reply can arrive after the person
  // closes the dialog or switches boards, without replaying the original action.
  function hold(route) {
    assert.equal(replies.has(route), false);
    let release;
    replies.set(route, handler => { release = handler; });
    async function received() {
      for (let n = 0; !release && n < 100; n++) await wait(35);
      assert.ok(release, 'expected request to ' + route);
    }
    return {received, async send(payload) { await received(); release(payload); }};
  }
  function serve(req, res, url, json) {
    const route = url.pathname;
    const resume = send => {
      const next = replies.get(route);
      if (next) { replies.delete(route); next(send); } else send();
    };
    if (route === '/api/access') {
      json({board_recovery_authorized:true, share_enabled:false, agent_share_enabled:true, mcp_enabled:false});
      return true;
    }
    if (route === '/api/hardware') {
      const view = Object.fromEntries(url.searchParams);
      reads.push(view);
      resume(data => json(data || caps(view.key)));
      return true;
    }
    if (route === '/api/flash-discover' || route === '/api/flash-capabilities' || route === '/api/flash-target') {
      usbReads.push({route, ...Object.fromEntries(url.searchParams)});
      const target = [...tasks.values()].find(task => task.result?.flash_target)?.result.flash_target;
      if (route === '/api/flash-discover') json({available:true,targets:target ? [{...bootrom,...target}] : []});
      else if (route === '/api/flash-capabilities' && target && url.searchParams.has('target_id'))
        json({...bootrom, ...target, board_serial:target.serial, custom_fastboot_sequence:true,
          modes:['full'], artifacts:[], storages:[], binding_revision:7});
      else json({supported:false, controlled_download_supported:wiring.controller_state !== 'replaced', board_serial:url.searchParams.get('serial')});
      return true;
    }
    if (route === '/api/task') {
      const id = url.searchParams.get('id') || requestIds.get(url.searchParams.get('request_id'));
      if (!tasks.has(id)) return false;
      taskReads.push(Object.fromEntries(url.searchParams));
      resume(data => {
        if (data) tasks.set(id, {...tasks.get(id), ...data});
        json({task:tasks.get(id)});
      });
      return true;
    }
    if (route !== '/api/task-start' && route !== '/api/control-slots') return false;
    let raw = '';
    req.on('data', buf => { raw += buf; });
    req.on('end', () => {
      const body = JSON.parse(raw);
      if (route === '/api/task-start') {
        if (!actions.some(action => body.kind === 'hardware-' + action)) {
          res.statusCode = 400;
          return json({error:'Unexpected task in board control fixture'});
        }
        starts.push(body);
        const existing = requestIds.get(body.request_id);
        if (existing) return json({ok:true, task:tasks.get(existing)});
        const id = 'board-control-fixture-' + (requestIds.size + 1);
        requestIds.set(body.request_id, id);
        resume(({drop, truncated, invalidReceipt, ...result} = {}) => {
          const task = {id, request_id:body.request_id, kind:body.kind, actor:body.actor,
            targets:[{serial:body.serial, connection_id:body.connection_id}],
            state:'completed', result:{control_result:'acknowledged'}, ...result};
          tasks.set(id, task);
          if (drop) return res.destroy();
          if (truncated) {
            res.setHeader('Content-Type', 'application/json');
            return res.end('{"ok":');
          }
          json({ok:true, task:invalidReceipt ? {...task, targets:[{serial:'wrong-board'}]} : task});
        });
      } else {
        slots.push(body);
        if (replacement.boards.length) {
          const preview = Object.fromEntries(replacement.boards.map((b, i) => [i, b.serial]));
          if (body.action === 'list') return json({revision:wiring.revision, connections:[], controllers:[],
            boards:replacement.boards, bindings:[], serial_slot_control:true,
            serial_controllers:[{key:'uart', label:'ESPHome #2', port:'COM14', number:2,
              connection_id:'second-controller', slots:[0,1,2,3], power_slots:[0],
              replacement_slots:wiring.controller_state === 'replaced' ? preview : undefined}],
            serial_bindings:replacement.boards.map(({serial}, slot) => ({serial, slot, controller_key:'uart',
              controller_current:wiring.controller_state === 'connected', allow_agent:!!(slot % 2)}))});
          if (body.action === 'replace-serial') {
            assert.deepEqual(body, {action:'replace-serial', controller_key:'uart', connection_id:'second-controller',
              revision:wiring.revision, replacement_slots:preview});
            wiring.controller_state = 'connected';
            wiring.revision = 'new-wiring-revision';
            return json({ok:true, revision:wiring.revision});
          }
        }
        if (body.action === 'list') return json({revision:'slot-revision', connections:[origin], controllers:[controller],
          boards:[{serial:body.serial, label:'Simulated board'}], bindings:[]});
        if (body.action === 'discover') return json({scan:'slot-scan', origin,
          controllers:[controller],
          slots:[{key:'Bench/2', name:'Bench', area:'', number:2, entities:{reset:'reset'}, serial:'',
            allow_agent:false, present:true}]});
        if (body.action === 'save') return json({ok:true});
        res.statusCode = 400;
        json({error:'Unexpected slot action in browser fixture'});
      }
    });
    return true;
  }
  return {serve, hold, starts, reads, slots, taskReads, tasks, requestIds, caps, bootrom, usbReads, replacement};
}

async function run({evaluate, rpc, out, fixtures, mock}) {
  const el = name => 'document.getElementById(' + JSON.stringify(name) + ')';
  const dlg = el('board-control-dialog'), entrance = el('b-board-control');
  const status = el('board-control-status'), terminalStatus = el('d-status');
  const first = fixtures.find(device => device.key === 'milkv2');
  const second = fixtures.find(device => device.key === 'musepi2');
  // /api/devices returns explicit null for an unclaimed board.
  first.input_owner = second.input_owner = null;
  const frames = () => evaluate('new Promise(done => requestAnimationFrame(() => requestAnimationFrame(done)))');
  async function until(expr) {
    for (let n = 0; n < 120; n++) { if (await evaluate(expr)) return; await wait(45); }
    assert.fail('browser did not reach ' + expr + ' | ' + await evaluate(`[
      document.querySelector('#d-status').textContent,
      document.querySelector('.wiring-dialog')?.textContent || '',
    ].join(' | ')`));
  }
  const click = name => evaluate(el(name) + '.click()');
  const select = d => evaluate('document.querySelector(\'[data-key="' + d.key + '"]\').click()');
  async function open() {
    await until('!' + entrance + '.hidden');
    await click('b-board-control');
    await until(dlg + '.open');
  }
  async function act(action, board = first) {
    const hold = mock.hold('/api/task-start');
    const count = mock.starts.length;
    const button = el('board-control-' + action);
    await evaluate(button + '.click();' + button + '.click()');
    await hold.received();
    assert.match(mock.starts[count].request_id, /^[a-f0-9]{32}$/);
    const revision = mock.caps(board.key).wiring.revision;
    assert.deepEqual(mock.starts.slice(count).map(body =>
      [body.kind, body.key, body.serial, body.connection_id, body.actor, body.wiring_revision]),
      [['hardware-' + action, board.key, board.serial, board.connection_id, 'web', revision]]);
    assert.equal(await evaluate(button + '.disabled'), true);
    assert.match(await evaluate(status + '.textContent'), /执行/);
    return hold;
  }
  async function completed() {
    await until('!' + dlg + '.open');
    await until(terminalStatus + '.textContent.includes("控制请求已确认")');
  }
  await select(first);
  await open();
  await evaluate('window.originalPowerLauncher = ' + entrance);
  assert.deepEqual(mock.reads.at(-1), {key:first.key, serial:first.serial, connection_id:first.connection_id});
  assert.equal(mock.starts.length, 0);
  assert.equal(await evaluate(el('board-control-target') + '.textContent'), first.serial + ' · Bench <fixture> / 2');
  assert.deepEqual(await evaluate("Array.from(document.querySelectorAll('#board-control-actions button:not([hidden])')).map(b=>[b.id,b.querySelector('use').getAttribute('href')])"),
    actions.map((name, index) => ['board-control-' + name, '/static/icons.svg#i-' + ['refresh','device-usb','power','power-off','bolt'][index]]));
  const resetRoute = el('board-control-reset-route');
  assert.equal(await evaluate(resetRoute + '.textContent'), 'USB 串口 · 备用 Home Assistant（网络）');
  assert.equal(await evaluate(el('board-control-power-on-route') + '.textContent'), 'USB 串口');
  await evaluate("window.DeckLabI18n.setLocale('en')");
  await until(resetRoute + '.textContent.includes("USB serial · Fallback Home Assistant (network)")');
  await until(el('board-control-verify-usb') + '.parentElement.textContent.includes("Verify the flashing USB")');
  await rpc('Emulation.setDeviceMetricsOverride', {width:360,height:800,deviceScaleFactor:1,mobile:true});
  await frames();
  assert.ok(await evaluate(`${dlg}.scrollWidth <= ${dlg}.clientWidth && ${resetRoute}.getBoundingClientRect().width > 0`));
  await rpc('Emulation.setDeviceMetricsOverride', {width:1500,height:1200,deviceScaleFactor:1,mobile:false});
  await evaluate("window.DeckLabI18n.setLocale('zh-CN')");
  const shot = await rpc('Page.captureScreenshot', {format:'png'});
  fs.writeFileSync(path.join(out, 'ui-board-control.png'), Buffer.from(shot.data, 'base64'));

  // Saving a wiring mapping must never submit a power or boot action.
  await click('board-slot-bind');
  await until("document.querySelector('.wiring-source select option[value=Bench]')");
  await evaluate(`{
    const select = document.querySelector('.wiring-source select');
    select.value = 'Bench';
    select.dispatchEvent(new Event('change', {bubbles:true}));
  }`);
  await until("document.querySelector('.wiring-row button')");
  await evaluate(`window.fixtureConfirms = [];
    window.confirm = message => { fixtureConfirms.push(message); return true; };
    document.querySelector('.wiring-row button').click();
    document.querySelector('.wiring-footer button').click()`);
  await until("!document.querySelector('.wiring-dialog')");
  assert.equal(await evaluate('fixtureConfirms.length'), 1);
  assert.match(await evaluate('fixtureConfirms[0]'), /Bench.*2/);
  // The workbench refreshes its inventory on entry and after the save.
  for (let n = 0; n < 60 && mock.slots.length < 5; n++) await wait(30);
  assert.deepEqual(mock.slots.map(s => s.action), ['list', 'list', 'discover', 'save', 'list']);
  assert.deepEqual(mock.slots[0], {action:'list'});
  assert.equal(mock.slots[1].serial, first.serial);
  assert.equal(mock.slots[2].controller, 'Bench');
  assert.deepEqual(mock.slots[3].changes, {'Bench/2':{serial:first.serial,allow_agent:true}});
  assert.deepEqual(mock.slots[4], {action:'list'});
  assert.equal(mock.starts.length, 0);
  if (await evaluate(dlg + '.open')) await click('board-control-close');

  for (const action of actions) {
    await open();
    if (action === 'enter-download') await click('board-control-verify-usb');
    const start = await act(action);
    assert.equal(mock.starts.at(-1).resolve_flash_target, undefined);
    if (action === 'reset') {
      const watch = mock.hold('/api/task');
      await start.send({state:'running', outcome:'issued', result:{control:{provider:'esphome-board', transport:'home-assistant'}}});
      await watch.received();
      assert.equal(await evaluate(dlg + '.open'), true);
      await until(el('board-control-used-route') + '.textContent.includes("Home Assistant（网络）")');
      await watch.send({state:'completed', outcome:'acknowledged', result:{control_result:'acknowledged',
        control:{provider:'esphome-board', transport:'home-assistant'}}});
    } else await start.send();
    await completed();
    if (action === 'reset') {
      await evaluate(terminalStatus + ".querySelector('button').click()");
      await until(el('diagnostics-body') + '.textContent.includes("board-control-fixture-1")');
      await click('diagnostics-close');
    }
  }
  assert.deepEqual(mock.starts.map(body => body.kind), actions.map(name => 'hardware-' + name));

  await open();
  const rejected = await act('reset');
  await rejected.send({state:'failed', outcome:'unknown', error:'Controller rejected fixture operation',
    progress:{stages:[{phase:'sending-board-control'}]}, result:{control:{provider:'esphome-board', transport:'home-assistant'}}});
  await until(status + '.textContent.includes("Controller rejected fixture operation")');
  assert.match(await evaluate(el('board-control-used-route') + '.textContent'), /Home Assistant/);
  await evaluate(status + ".querySelector('button').click()");
  await until(el('diagnostics-dialog') + '.open');
  await until(el('diagnostics-body') + '.textContent.includes("Controller rejected fixture operation")');
  assert.equal(mock.taskReads.at(-1).id, 'board-control-fixture-' + (actions.length + 1));
  await click('diagnostics-close');
  await click('board-control-reset');
  assert.equal(mock.starts.length, actions.length + 1);
  await click('board-control-close');

  // The current board can operate while an older board has a response in flight.
  await open();
  await evaluate('window.detachedControlClose = ' + el('board-control-close'));
  const oldStart = await act('power-off');
  await click('board-control-close');
  await click('b-board-control');
  assert.equal(await evaluate(dlg + '.open'), false, 'same connection stays pending after dismissal');
  await select(second);
  await open();
  assert.ok(await evaluate(entrance + ' === originalPowerLauncher'));
  await evaluate('detachedControlClose.click()');
  assert.equal(await evaluate(dlg + '.open'), true, 'dismissed controls cannot affect the replacement');
  assert.deepEqual(await evaluate("Array.from(document.querySelectorAll('#board-control-actions button:not([hidden])')).map(b => b.id)"),
    ['board-control-reset']);
  const failedOnSecond = await act('reset', second);
  await failedOnSecond.send({state:'failed', error:'Second board fixture receipt'});
  await until(status + '.textContent.includes("Second board fixture receipt")');
  assert.equal(await evaluate('Boolean(' + el('board-control-used-route') + ')'), false);
  const completedStarts = "performance.getEntriesByType('resource').filter(e=>new URL(e.name).pathname === '/api/task-start').length";
  const count = await evaluate(completedStarts);
  await oldStart.send();
  await until(completedStarts + ' > ' + count);
  await frames();
  assert.equal(await evaluate(dlg + '.open'), true);
  assert.match(await evaluate(status + '.textContent'), /Second board fixture receipt/);
  assert.equal(await evaluate(el('board-control-target') + '.textContent'), second.serial + ' · Second / 3');
  await click('board-control-close');

  // A hardware discovery for the old view may also finish after the switch.
  const prior = mock.hold('/api/hardware');
  await select(first);
  await prior.received();
  await select(second);
  await open();
  await prior.send(mock.caps(first.key));
  await frames();
  assert.equal(await evaluate(el('board-control-power-off') + '.hidden'), true);
  await click('board-control-close');

  await open();
  const lost = await act('reset', second);
  const lostRequest = mock.starts.at(-1).request_id;
  await lost.send({truncated:true});
  await completed();
  assert.deepEqual(mock.taskReads.at(-1), {key:second.key, serial:second.serial,
    connection_id:second.connection_id, request_id:lostRequest});
  assert.equal(mock.starts.length, actions.length + 4, 'a lost response reads its original task once');

  await open();
  const mismatched = await act('reset', second);
  const mismatchRequest = mock.starts.at(-1).request_id;
  const mismatchedLookup = mock.hold('/api/task');
  await mismatched.send({invalidReceipt:true});
  await mismatchedLookup.send({targets:[{serial:second.serial, connection_id:'prior-serial-connection'}]});
  await until(status + '?.textContent.includes(' + JSON.stringify(mismatchRequest) + ')');
  assert.match(await evaluate(status + '.textContent'), /提交结果未知/);
  await click('board-control-reset');
  assert.equal(mock.starts.length, actions.length + 5, 'a stale task cannot trigger another control action');
  await click('board-control-close');

  // Chromium can transparently resend a POST on a reused HTTP connection that
  // goes down before the response headers. Both transports must refer to one
  // durable task; a different explicit click must get its own identifier.
  await open();
  const beforeLastAction = mock.starts.length;
  const next = await act('reset', second);
  await next.send({drop:true});
  await until('!' + dlg + '.open || ' + status + '?.textContent.includes("提交结果未知")');
  const attempted = mock.starts.slice(beforeLastAction);
  assert.ok(attempted.length >= 1);
  assert.equal(new Set(attempted.map(p => p.request_id)).size, 1, 'a transport replay retains its request ID');
  assert.equal(mock.requestIds.size, beforeLastAction + 1, 'each explicit action has a distinct ID');
  assert.equal(mock.tasks.size, beforeLastAction + 1, 'one durable task per action, even if the transport resends the POST');
  console.log('Simulated board actions:', mock.tasks.size, 'HTTP POSTs:', mock.starts.length,
    'POSTs after dropping the last socket:', attempted.length);

  // Open the ordinary power dialog, then the flash workspace on the same
  // board. A verified attachment needs no second task or EEPROM probe.
  if (await evaluate(dlg + '.open')) await click('board-control-close');
  await select(first);
  await open();
  assert.equal(await evaluate(el('board-control-verify-usb') + '.checked'), true);
  const before = mock.starts.length;
  const start = await act('enter-download');
  assert.equal(mock.starts.at(-1).resolve_flash_target, true);
  const watch = mock.hold('/api/task');
  await start.send({state:'running',progress:{phase:'checking-usb-identity'}});
  await watch.received();
  await until(status + '.textContent.includes("等待新 USB 连接")');
  const {target_id, target_generation} = mock.bootrom;
  await watch.send({state:'completed',outcome:'observed',result:{control_result:'acknowledged',
    control:{transport:'serial',observation:'usb-identity-verified'},flash_target:{serial:first.serial,target_id,target_generation}}});
  await until('!' + dlg + '.open');
  await until(terminalStatus + '.textContent.includes("已核对刷机 USB")');
  await click('b-flash');
  await until(el('fl-board') + '?.textContent.includes("3.4.2")');
  await frames();
  assert.equal(mock.starts.length, before + 1);
  assert.ok(mock.usbReads.some(q => q.route === '/api/flash-capabilities' && q.target_id === target_id &&
    q.target_generation === target_generation && q.serial === first.serial));
  assert.ok(!mock.usbReads.some(q => q.route === '/api/flash-target'));
  assert.doesNotMatch(await evaluate(el('flash-dialog') + '.innerText'), /请点击「读取板载身份」|请绑定控制槽位/);
  await click('fl-close');

  // The USB controller can be replaced without reconnecting any board UART.
  const submitted = mock.starts.length;
  mock.replacement.boards = [first, second, {serial:'DEMO-2'}, {serial:'DEMO-3'}].map(({serial}, i) =>
    ({serial, label:'Fixture ' + i, uart:'COM' + (i + 1)}));
  const wiring = mock.caps(first.key).wiring;
  Object.assign(wiring, {name:'USB 串口控制器', controller_state:'replaced', number:0});
  await select(second);
  await select(first);
  await open();
  await until(el('board-slot-bind') + '?.textContent === "重新绑定控制器" && !' + el('board-slot-bind') + '.disabled');
  for (const action of actions) assert.equal(await evaluate(el('board-control-' + action) + '.disabled'), true);
  assert.equal(await evaluate('Boolean(' + el('board-control-verify-usb') + ')'), false);
  await frames();
  const alert = await rpc('Page.captureScreenshot', {format:'png'});
  fs.writeFileSync(path.join(out, 'ui-replaced-controller.png'), Buffer.from(alert.data, 'base64'));
  await click('board-slot-bind');
  await until(el('wiring-replace-controller'));
  await frames();
  const preview = await rpc('Page.captureScreenshot', {format:'png'});
  fs.writeFileSync(path.join(out, 'ui-controller-wiring.png'), Buffer.from(preview.data, 'base64'));
  await click('wiring-replace-controller');
  await until("!document.querySelector('.wiring-dialog')");
  assert.equal(mock.slots.filter(s => s.action === 'replace-serial').length, 1);
  assert.equal(mock.starts.length, submitted);
  await open();
  await until('!' + el('board-control-reset') + '.disabled && !' + el('board-controller-conflict'));
  assert.equal(await evaluate(el('board-control-verify-usb') + '.checked'), true);
  await click('board-control-close');
}
module.exports = {fixture, run};
