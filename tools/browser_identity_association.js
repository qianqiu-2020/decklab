'use strict';

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const delay = ms => new Promise(resolve => setTimeout(resolve, ms));

module.exports = async function identityAssociation({evaluate, rpc, out, fixtures, identifyPosts, identifyReplies}) {
  const id = name => 'document.getElementById(' + JSON.stringify(name) + ')';
  const dialog = id('identity-association-dialog'), confirm = id('ia-confirm');
  const status = id('d-status'), identify = id('b-identify') + '.click()';
  const select = key => evaluate(`document.querySelector('[data-key="${key}"]').click()`);
  let board = fixtures.find(device => device.key === 'unprovisioned-demo');
  let archive = fixtures.find(device => device.key === 'riscv-118');
  // The real live-device API includes a null input_owner when the serial port is shared.
  board.input_owner = null;
  archive.input_owner = null;
  const originalGeneration = board.connection_id;
  const label = '<img src=x onerror="window.identityInjected=true">';
  const reason = 'Matched the physical label to the saved archive';
  let sequence = 0;
  async function wait(expression, message) {
    for (let i = 0; i < 100; i++) {
      if (await evaluate(expression)) return;
      await delay(60);
    }
    const detail = await evaluate(`[${id('d-name')}.textContent, ${status}.textContent, ${dialog}.open]`);
    const changes = await evaluate('window.identityStatusChanges || []');
    assert.fail(message + ' (' + detail.join(' / ') + ') ' + JSON.stringify(changes));
  }
  // Hold the actual HTTP reply so the browser can change views before it arrives.
  function nextTask() {
    const index = identifyPosts.length;
    let send;
    identifyReplies.push(reply => { send = reply; });
    async function received() {
      for (let i = 0; i < 50 && !send; i++) await delay(50);
      assert.ok(send, 'missing identification submission');
      return identifyPosts[index];
    }
    async function respond(task) {
      await received();
      send({id:'identity-fixture-' + (++sequence), ...task});
      await evaluate('new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)))');
    }
    return {received, respond};
  }
  const rejected = (why, offer) => ({state:'failed', error:why, result:{
    code:'identity-confirmation-required', identity_confirmation:offer
  }});
  const offer = nonce => ({nonce, connection_id:board.connection_id, serial:archive.serial, label,
    hostname:'example-fixture', last_dev:'/dev/ttyUSB4', last_seen:1700000000});
  const success = {state:'completed', result:{ok:true, identified:true, device_key:archive.key, serial:archive.serial}};
  async function open(nonce) {
    const start = nextTask();
    await evaluate(identify);
    const payload = await start.received();
    assert.equal(payload.key, board.key);
    assert.equal(payload.connection_id, board.connection_id);
    assert.equal(Object.hasOwn(payload, 'association'), false);
    await start.respond(rejected('board serial requires confirmation', offer(nonce)));
    await wait(dialog + '.open', 'eligible offer did not open');
  }
  const check = () => evaluate(id('ia-verified') + '.click()');
  const explain = text => evaluate(`${id('ia-reason')}.value = ${JSON.stringify(text)};
    ${id('ia-reason')}.dispatchEvent(new Event('input', {bubbles:true}))`);
  const closed = () => wait('!' + dialog + '.open', 'association prompt did not close');
  await select(board.key);

  // A change in the measured host also tells the serial shell to resize.
  const terminalBox = () => evaluate(`(() => {
    const r = ${id('d-term')}.getBoundingClientRect();
    return [r.x, r.y, r.width, r.height];
  })()`);
  await wait('!!document.querySelector("#d-term .xterm-screen")', 'terminal not ready');
  const before = await terminalBox();
  assert.ok(before[3] > 0);
  const invalid = nextTask();
  await evaluate(identify);
  await invalid.received();
  assert.deepEqual(await terminalBox(), before, 'identification progress must not take space from the terminal');
  await invalid.respond(rejected('offer lacks a serial', {...offer('invalid-offer'), serial:''}));
  await wait(status + '.textContent.includes("offer lacks a serial")', 'rejection not visible');
  assert.equal(await evaluate(dialog + '.open'), false);
  assert.deepEqual(await terminalBox(), before, 'identification failure must not resize the terminal');
  await evaluate(`${id('terminal-notice-close')}.querySelector('button').click()`);
  assert.equal(await evaluate(status + '.textContent'), '');
  assert.deepEqual(await terminalBox(), before, 'dismissing a notice must not resize the terminal');

  await open('first-offer');
  assert.deepEqual(await evaluate(`[document.activeElement.id, ${dialog}.matches(':modal'),
    ${id('ia-port')}.textContent, ${id('ia-serial')}.textContent, ${confirm}.disabled]`),
    ['ia-cancel', true, board.dev, archive.serial, true]);
  assert.equal(await evaluate(id('ia-board') + '.textContent'), label + ' · example-fixture');
  assert.equal(await evaluate(id('ia-board') + ".querySelector('img')"), null);
  assert.equal(await evaluate('window.identityInjected'), undefined);
  assert.match(await evaluate(id('ia-last') + '.textContent'), /ttyUSB4/);
  await explain(reason);
  assert.equal(await evaluate(confirm + '.disabled'), true, 'reason alone is insufficient');
  await check(); await explain('  ');
  assert.equal(await evaluate(confirm + '.disabled'), true, 'whitespace alone is insufficient');
  await explain('  ' + reason + '  ');
  assert.equal(await evaluate(confirm + '.disabled'), false);
  const screenshot = await rpc('Page.captureScreenshot', {format:'png'});
  fs.writeFileSync(path.join(out, 'ui-identity-association.png'), Buffer.from(screenshot.data, 'base64'));
  const beforeCancel = identifyPosts.length;
  await evaluate(`window.retiredIdentityControls = [${id('ia-cancel')}, ${confirm}];
    ${id('ia-cancel')}.click()`);
  await closed();
  assert.equal(identifyPosts.length, beforeCancel);

  await open('current-offer');
  await evaluate('window.retiredIdentityControls.forEach(control => control.click()); delete window.retiredIdentityControls');
  assert.deepEqual(await evaluate(`[${dialog}.open, ${confirm}.disabled, ${id('ia-verified')}.checked, ${id('ia-reason')}.value]`),
    [true, true, false, '']);
  await check(); await explain('  ' + reason + '  ');
  const beforeConfirm = identifyPosts.length, retry = nextTask();
  await evaluate(`{ const button = ${confirm}; button.click(); button.click(); }`);
  const payload = await retry.received();
  assert.equal(payload.key, board.key);
  assert.equal(payload.connection_id, originalGeneration);
  assert.deepEqual(payload.association, {nonce:'current-offer', serial:archive.serial, reason});
  await closed();
  await retry.respond(rejected('confirmation expired', offer('expired-reoffer')));
  await wait(status + '.textContent.includes("confirmation expired")', 'confirmation rejection not shown');
  assert.equal(identifyPosts.length, beforeConfirm + 1);
  assert.equal(await evaluate(dialog + '.open'), false, 'rejected confirmation cannot submit or prompt again');

  await open('escape-offer');
  const beforeEscape = identifyPosts.length;
  await rpc('Input.dispatchKeyEvent', {type:'keyDown', key:'Escape', code:'Escape', windowsVirtualKeyCode:27});
  await rpc('Input.dispatchKeyEvent', {type:'keyUp', key:'Escape', code:'Escape', windowsVirtualKeyCode:27});
  await closed();
  assert.equal(identifyPosts.length, beforeEscape);
  await open('switch-away');
  const beforeSwitch = identifyPosts.length;
  await select('milkv2');
  await closed();
  assert.equal(identifyPosts.length, beforeSwitch, 'switching away must not confirm an offer');
  await select(board.key);

  await open('retired-port');
  const beforeReplacement = identifyPosts.length;
  board.connection_id += '-replacement';
  await closed(); // A normal /api/devices poll sees the same port with a new connection ID.
  assert.equal(identifyPosts.length, beforeReplacement);
  await select('milkv2');
  await select(board.key);
  const wrongGeneration = nextTask();
  await evaluate(identify);
  await wrongGeneration.respond(rejected('different connection', {...offer('wrong-port'), connection_id:originalGeneration}));
  await wait(status + '.textContent.includes("different connection")', 'stale offer was accepted');
  assert.equal(await evaluate(dialog + '.open'), false);

  await open('retired-view');
  await check(); await explain(reason);
  const late = nextTask();
  await evaluate(confirm + '.click()');
  assert.equal((await late.received()).association.nonce, 'retired-view');
  await select('milkv2');
  await late.respond(success);
  assert.equal(await evaluate(id('d-name') + '.textContent'), 'milkv2', 'late success cannot rebind another board');
  assert.equal(await evaluate(dialog + '.open'), false);
  assert.doesNotMatch(await evaluate(status + '.textContent'), /识别完成/);

  await select(board.key);
  const pendingBox = await terminalBox();
  await open('accepted-view');
  await check(); await explain(reason);
  const completed = nextTask();
  await evaluate(confirm + '.click()');
  assert.equal((await completed.received()).association.nonce, 'accepted-view');
  // This scenario checks the task receipt itself. Hold the next directory refresh
  // until the receipt has selected the archive, then verify the server snapshot agrees.
  await evaluate(`(() => {
    const previous = window.fetch;
    const hold = new Promise(resolve => {
      window.resumeIdentityDirectory = () => { window.fetch = previous; resolve(); };
    });
    window.fetch = async function (url, options) {
      if (new URL(url, location.href).pathname === '/api/devices') await hold;
      return previous.call(this, url, options);
    };
  })()`);
  try {
    Object.assign(archive, {state:'online', alive:true, dev:board.dev, connection_id:board.connection_id});
    fixtures.splice(fixtures.indexOf(board), 1);
    await completed.respond(success);
    await wait(`${id('d-name')}.textContent === ${JSON.stringify(archive.key)}
      && ${status}.textContent.includes('识别完成')`, 'successful confirmation did not open the archived board');
    assert.equal(await evaluate(id('d-dev') + '.textContent'), board.dev,
      'receipt must select the live serial port even when the historical record was listed first');
    assert.deepEqual(await terminalBox(), pendingBox, 'associating this connection keeps its terminal viewport');
  } finally {
    await evaluate('resumeIdentityDirectory(); delete window.resumeIdentityDirectory');
  }
  await wait(`document.querySelectorAll('#grid [data-key="${archive.key}"]').length === 1
    && !document.querySelector('#grid [data-key="${board.key}"]')`, 'directory did not converge to the accepted archive');

  // Reverse the delivery order on a separate physical connection. The directory
  // must adopt the archive first; only its own later task may report completion.
  board = {...board, key:'pending-poll-first', label:'pending-poll-first', dev:'/dev/ttyUSB7',
    by_path:'fixture-port-7', connection_id:'poll-first-connection'};
  archive = {...archive, key:'history-poll-first', label:'history-poll-first', serial:'FIXTURE-SN-7',
    alive:false, state:'offline', last_dev:board.dev, dev:'', connection_id:''};
  // Older directory snapshots may omit input_owner; an absent owner cannot
  // replace a successful identification status with a spurious release notice.
  delete board.input_owner;
  delete archive.input_owner;
  fixtures.push(board, archive);
  await wait(`!!document.querySelector('#grid [data-key="${board.key}"]')`, 'second pending fixture did not appear');
  await select(board.key);
  const pollFirstBox = await terminalBox();
  await open('directory-before-receipt');
  await check(); await explain(reason);
  const pollFirst = nextTask();
  await evaluate(confirm + '.click()');
  const submitted = await pollFirst.received();
  assert.equal(submitted.connection_id, board.connection_id);
  assert.equal(submitted.association.nonce, 'directory-before-receipt');
  Object.assign(archive, {state:'online', alive:true, dev:board.dev, by_path:board.by_path, connection_id:board.connection_id});
  fixtures.splice(fixtures.indexOf(board), 1);
  await wait(`${id('d-name')}.textContent === ${JSON.stringify(archive.key)}`,
    'directory could not promote the pending connection before the task receipt');
  await evaluate(`window.identityStatusChanges = [];
    window.identityStatusObserver = new MutationObserver(() => identityStatusChanges.push(${status}.textContent));
    identityStatusObserver.observe(${status}, {childList:true, characterData:true, subtree:true});`);
  await pollFirst.respond({state:'completed', result:{ok:true, identified:true, device_key:archive.key, serial:archive.serial}});
  await wait(`${id('d-name')}.textContent === ${JSON.stringify(archive.key)}
    && ${status}.textContent.includes('识别完成')`, 'receipt did not finish the board already promoted on the same connection');
  assert.deepEqual(await terminalBox(), pollFirstBox, 'a directory update before the receipt keeps the terminal viewport');
  await evaluate('identityStatusObserver.disconnect(); delete window.identityStatusObserver; delete window.identityStatusChanges');

  // USB adapters often differ only in the last digit. On a phone both
  // the port suffix and the pending state must survive the status pill.
  const adapters = ['14700123', '14700124'].map(n => ({
    key:'unprovisioned-' + n, label:'unprovisioned-' + n, state:'pending', alive:true,
    dev:'/dev/cu.usbserial-' + n, by_path:'usb-' + n, connection_id:'connection-' + n
  }));
  adapters.push({...adapters[0], key:'pending3', label:'pending3', by_path:'usb-3',
    dev:'/dev/cu.usbmodem00000000000000013', connection_id:'connection-3'});
  fixtures.push(...adapters);
  await wait("document.querySelectorAll('#grid .pending-name').length >= 3", 'USB serial devices did not appear');
  async function revealAdapters() {
    if (!await evaluate(id('device-pane') + '.clientWidth')) {
      await evaluate(id('b-device-pane') + '.click()');
      await wait(id('device-pane') + '.clientWidth > 0', 'device list did not open');
    }
  }
  for (const [port, width, english] of [[adapters[0],390], [adapters[1],320], [adapters[2],320,true]]) {
    if (english) {
      await evaluate('{const s=' + id('language-select') + ';s.value="en";s.dispatchEvent(new Event("change",{bubbles:true}));}');
    }
    await rpc('Emulation.setDeviceMetricsOverride', {width,height:844,deviceScaleFactor:1,mobile:true});
    await select(port.key);
    await wait(`${id('d-dev')}.textContent === ${JSON.stringify(port.dev)}`, 'not the selected port');
    await revealAdapters();
    await evaluate(`document.querySelector('#grid [data-key="${port.key}"]').scrollIntoView({inline:'center',block:'nearest'})`);
    const shot = await rpc('Page.captureScreenshot', {format:'png'});
    fs.writeFileSync(path.join(out, 'pending-adapters-' + width + (english ? '-en' : '') + '.png'), Buffer.from(shot.data, 'base64'));
    const visible = await evaluate(`Array.from(document.querySelectorAll('#grid .pending-name')).map(node => {
      const card = node.closest('[data-key]');
      const bounds = card.getBoundingClientRect();
      const end = node.lastElementChild.getBoundingClientRect();
      return !node.clientWidth || node.scrollWidth > node.clientWidth + 1 || end.bottom > bounds.bottom ||
        end.right > bounds.right || end.left < bounds.left ? '' : node.lastElementChild.textContent;
    })`);
    for (const a of adapters) assert.ok(visible.includes(a.dev.slice(5)), 'hidden port suffix ' + a.dev + ' at ' + width);
    assert.equal(await evaluate(id('d-name') + '.textContent'), english ? 'Unidentified' : '待识别');
    assert.ok(await evaluate(id('d-dev') + '.getBoundingClientRect().right <= ' +
      id('d-dev') + '.closest(".board-heading").getBoundingClientRect().right + 1'));
  }
  // A saved cable label must be just as visible next to the longer English status.
  const named = {...adapters[0], key:'labelled-cable', label:'uart-left', attachment_label:'uart-left',
    dev:'/dev/cu.usbserial-14700125', connection_id:'connection-5', by_path:'usb-5'};
  fixtures.push(named);
  const name = `document.querySelector('#grid [data-key="${named.key}"] .nm')`;
  await wait(`${name}?.textContent === 'uart-left'`, 'saved label missing');
  await select(named.key);
  await revealAdapters();
  await wait(`${id('d-name')}.textContent === 'uart-left'`, 'saved label not in heading');
  assert.ok(await evaluate(`${name}.clientWidth > 0 && ${name}.scrollWidth <= ${name}.clientWidth + 1`),
    'status hides the saved cable label');
};
