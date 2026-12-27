'use strict';

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

// All sockets and clipboard providers are local fixtures; the renderer, focus,
// keyboard events, and noVNC input path run in an actual browser.
module.exports = async function checkInput({rpc, evaluate, until, output}) {
  const click = name => evaluate("$(" + JSON.stringify(name) + ").click()");
  const settled = () => evaluate('new Promise(done => requestAnimationFrame(() => requestAnimationFrame(done)))');
  const receipt = {engine:(await rpc('Browser.getVersion')).product, scenarios:[]};
  const marker = 'old fixture clipboard';
  await evaluate(`fixture.reads = []; fixture.localCopies = [];
    Object.defineProperty(navigator, 'clipboard', {configurable:true, value:{
      readText: () => new Promise(done => { fixture.reads.push(done); }),
      writeText: async value => { fixture.localCopies.push(value); }
    }})`);
  const first = await evaluate('fixture.board');
  async function ready() {
    await until("fixture.sockets.at(-1)?.readyState===1 && $('desktop-overlay').hidden && !$('desktop-panel').hidden", 'writable fixture desktop');
  }
  async function open() { await click('b-desktop'); await ready(); }
  async function showClipboard() {
    if (await evaluate("$('desktop-clipboard').hidden")) await click('desktop-clipboard-toggle');
    await until("!$('desktop-clipboard').hidden && !$('desktop-paste-submit').disabled", 'paste toolbar open');
  }
  async function holdPaste() {
    await showClipboard();
    const reads = await evaluate('fixture.reads.length');
    await click('desktop-paste-submit');
    await click('desktop-paste-submit');
    await until('fixture.reads.length === ' + (reads + 1), 'one native read for two paste clicks');
    return reads;
  }
  async function switchBoard(board, sid) {
    await evaluate(`fixture.board = ${JSON.stringify(board)}; fixture.sessionId = ${JSON.stringify(sid)};
      fixture.select('serial'); fixture.desktop.refresh(fixture.controller.current)`);
    await open();
  }
  async function noLatePaste(index) {
    await evaluate('fixture.reads[' + index + '](' + JSON.stringify(marker) + ')');
    await settled();
    assert.equal(await evaluate('fixture.sockets.some(socket => socket.inputs.some(e => e.text === ' + JSON.stringify(marker) + '))'), false,
      'late local clipboard content must not be transmitted on either socket');
    assert.notEqual(await evaluate("$('desktop-paste-text').value"), marker);
  }
  await open();
  await evaluate(`fixture.initialCanvas = $('desktop-image')`);
  await click('desktop-close');
  await open();
  assert.equal(await evaluate(`$('desktop-image') === fixture.initialCanvas`), true,
    'returning to the same connection retains the painted canvas');
  receipt.scenarios.push('same-session-retains-canvas');
  await click('desktop-super');
  await until("fixture.sockets[0].inputs.filter(e=>e.code==='MetaLeft').length===2", 'one Super press and release');
  await evaluate(`$('desktop-keys').value='AltLeft Tab'; $('desktop-keys').dispatchEvent(new Event('change',{bubbles:true}));`);
  await click('desktop-key');
  await until("fixture.sockets[0].inputs.filter(e=>e.code==='Tab').length===2", 'combo keyup');
  assert.deepEqual(await evaluate("fixture.sockets[0].inputs.filter(e=>['Tab','AltLeft'].includes(e.code)).map(e=>[e.code,e.down])"),
    [['AltLeft',true],['Tab',true],['Tab',false],['AltLeft',false]]);
  await click('desktop-release');
  await until("fixture.sent.some(e=>e.type==='release_all') && $('desktop-overlay').hidden", 'release and observe again');
  receipt.scenarios.push('super-combo-and-release');

  await showClipboard();
  await until("!$('desktop-copy-local').disabled && $('desktop-text').value === 'Remote fixture text'", 'remote clipboard');
  await click('desktop-copy-local');
  await until("fixture.localCopies.includes('Remote fixture text')", 'remote content copied locally');
  await evaluate("$('desktop-paste-text').focus()");
  await rpc('Input.insertText', {text:'模拟剪贴板'});
  await click('desktop-paste-submit');
  await until("fixture.sockets[0].inputs.some(e => e.type==='clipboard' && e.text==='模拟剪贴板')", 'typed content sent through clipboard protocol');
  const screenshot = await rpc('Page.captureScreenshot', {format:'png'});
  fs.writeFileSync(path.join(output, 'input-toolbar.png'), Buffer.from(screenshot.data, 'base64'));
  await click('desktop-clipboard-toggle');
  receipt.scenarios.push('clipboard-read-copy-and-native-text');

  const hidden = await holdPaste();
  await click('desktop-clipboard-toggle');
  await showClipboard();
  await noLatePaste(hidden);
  receipt.scenarios.push('close-and-reopen-same-socket');

  const reconnect = await holdPaste();
  const oldSocket = await evaluate('fixture.sockets.length');
  await click('desktop-refresh');
  await until('fixture.sockets.length > ' + oldSocket, 'fresh transport for the same board');
  await ready();
  assert.equal(await evaluate(`!fixture.initialCanvas.isConnected && $('desktop-image') !== fixture.initialCanvas`), true,
    'a replaced connection detaches its old canvas before painting the new stream');
  await showClipboard();
  await noLatePaste(reconnect);
  receipt.scenarios.push('stale-native-read-after-same-board-reconnect');

  const replacement = await holdPaste();
  const beforeReplacement = await evaluate('fixture.sockets.length');
  await switchBoard({...first, connection_id:'fixture-replug'}, 'fixture-replug-desktop');
  await showClipboard();
  await noLatePaste(replacement);
  assert.ok(await evaluate('fixture.sockets.length') > beforeReplacement, 'same serial on a replacement connection needs fresh transport');
  assert.equal(await evaluate('fixture.sockets.at(-1).sid'), 'fixture-replug-desktop');
  receipt.scenarios.push('stale-native-read-after-same-serial-replug');

  // Hold a remote reply as well. The retired transport's message callback can
  // already be queued when the user switches boards.
  await click('desktop-clipboard-toggle');
  await evaluate('fixture.holdRemoteClipboard = true');
  await showClipboard();
  await until("typeof fixture.sockets.at(-1).finishClipboard === 'function'", 'held remote clipboard message');
  const oldRemote = await evaluate('fixture.sockets.length - 1'), other = await holdPaste();
  await switchBoard({key:'second-board', serial:'SECOND-FIXTURE', connection_id:'second-link'}, 'second-desktop');
  await showClipboard();
  await until("typeof fixture.sockets.at(-1).finishClipboard === 'function'", 'fresh board requested its own clipboard');
  await noLatePaste(other);
  await evaluate('fixture.sockets[' + oldRemote + "].finishClipboard('stale remote fixture')");
  await settled();
  assert.equal(await evaluate("$('desktop-text').value"), '');
  assert.equal(await evaluate("fixture.localCopies.includes('stale remote fixture')"), false);
  await evaluate("fixture.sockets.at(-1).finishClipboard('fresh remote fixture')");
  await until("$('desktop-text').value === 'fresh remote fixture' && !$('desktop-copy-local').disabled", 'fresh reply accepted for current board');
  await click('desktop-copy-local');
  await until("fixture.localCopies.includes('fresh remote fixture')", 'fresh board clipboard copied locally');
  receipt.scenarios.push('stale-local-and-remote-clipboard-after-board-switch');

  // A textarea exposes LF. The explicit copy and paste actions use the original
  // clipboard value, including a possible CRLF from an RDP peer.
  for (const text of ['中文 🐧\n第二行\n', '中文 🐧\r\n第二行\r\n']) {
    await click('desktop-clipboard-toggle');
    await evaluate('delete fixture.sockets.at(-1).finishClipboard');
    await showClipboard();
    await until("typeof fixture.sockets.at(-1).finishClipboard === 'function'", 'new clipboard request');
    await evaluate('fixture.sockets.at(-1).finishClipboard(' + JSON.stringify(text) + ')');
    await until("!$('desktop-copy-local').disabled", 'new multiline clipboard is ready');
    assert.equal(await evaluate("$('desktop-text').value"), '中文 🐧\n第二行\n');
    const copies = await evaluate('fixture.localCopies.length');
    await click('desktop-copy-local');
    await until('fixture.localCopies.length > ' + copies, 'multiline clipboard copied locally');
    assert.deepEqual(await evaluate('fixture.localCopies.slice(' + copies + ')'), [text]);

    const read = await holdPaste();
    const start = await evaluate('fixture.sockets.at(-1).inputs.length');
    await evaluate('fixture.reads[' + read + '](' + JSON.stringify(text) + ')');
    const sent = 'fixture.sockets.at(-1).inputs.slice(' + start + ')';
    await until(sent + '.length >= 5', 'clipboard transfer and Ctrl+V press and release');
    assert.deepEqual(await evaluate(sent + ".map(e => e.type === 'key' ? [e.code, e.down] : e)"),
      [{type:'clipboard',text}, ['ControlLeft',true], ['KeyV',true], ['KeyV',false], ['ControlLeft',false]]);
  }
  receipt.scenarios.push('unicode-clipboard-lf-crlf-and-paste-order');

  receipt.sockets = await evaluate('fixture.sockets.map(s => ({sid:s.sid,serial:s.serial,events:s.inputs.length}))');
  fs.writeFileSync(path.join(output, 'input-receipt.json'), JSON.stringify(receipt, null, 2) + '\n');
  console.log('Desktop toolbar inputs passed: ' + receipt.scenarios.join(', '));
};
