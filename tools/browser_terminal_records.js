'use strict';

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

module.exports = async function terminalRecords({evaluate, rpc, out, marker}) {
  const id = name => 'document.getElementById(' + JSON.stringify(name) + ')';
  const click = name => evaluate(id(name) + '.click()');
  const focus = name => evaluate(id(name) + '.focus()');
  const frames = () => evaluate('new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)))');
  const triggers = {logs:'b-records', sessions:'b-records', events:'b-records', tasks:'b-tasks',
    inputs:'b-command-nav', commands:'b-commands', usage:'b-usage'};
  const histories = ['logs', 'sessions', 'events'];
  const sidebar = id('d-records'), resize = id('records-resize');
  const keys = {Tab:9, ArrowLeft:37, ArrowRight:39, Home:36, End:35};
  async function key(name, modifiers = 0) {
    const params = {key:name, code:name, modifiers, windowsVirtualKeyCode:keys[name]};
    await rpc('Input.dispatchKeyEvent', {...params, type:'keyDown'});
    await rpc('Input.dispatchKeyEvent', {...params, type:'keyUp'});
  }
  async function wait(expression, message) {
    for (let i = 0; i < 90; i++) {
      if (await evaluate(expression)) return;
      await new Promise(resolve => setTimeout(resolve, 50));
    }
    assert.fail(message);
  }
  async function assertTerminal() {
    assert.deepEqual(await evaluate(`[recordsTerminals.length,
      recordsTerminals[0].element === recordsTerminalNode, recordsTerminalNode.isConnected, recordsHasOutput()]`),
      [1, true, true, true], 'sidebar must preserve the live xterm and its previous serial output');
  }
  async function panel(name) {
    assert.equal(await evaluate(sidebar + '.hidden'), false);
    const visible = await evaluate("Array.from(document.querySelectorAll('#d-records .records-panel')).filter(el => !el.hidden).map(el => el.id)");
    assert.deepEqual(visible, ['record-panel-' + name]);
    assert.equal(await evaluate(id(triggers[name]) + ".getAttribute('aria-expanded')"), 'true');
    assert.equal(await evaluate(id('task-refresh') + '.hidden'), name !== 'tasks');
    assert.equal(await evaluate(id('history-tabs') + '.hidden'), !histories.includes(name));
    assert.equal(await evaluate(id('records-heading') + '.hidden'), histories.includes(name));
    if (histories.includes(name)) {
      assert.deepEqual(await evaluate("Array.from(document.querySelectorAll('#history-tabs [role=tab]')).map(el => [el.id,el.tabIndex,el.getAttribute('aria-selected')])"),
        histories.map(tab => ['record-tab-' + tab, tab === name ? 0 : -1, String(tab === name)]));
    }
    await assertTerminal();
  }
  async function closeTo(trigger) {
    await click('b-records-close');
    assert.deepEqual(await evaluate(`[${sidebar}.hidden, document.activeElement.id]`), [true, trigger]);
  }

  await evaluate(`window.recordsTerminals = [];
    const OriginalTerminal = window.Terminal;
    window.Terminal = class extends OriginalTerminal {
      constructor(...args) { super(...args); recordsTerminals.push(this); }
    };
    window.recordsHasOutput = () => {
      const buffer = recordsTerminals[0]?.buffer.active;
      return !!buffer && Array.from({length:buffer.length}, (_, n) =>
        buffer.getLine(n)?.translateToString(true) || '').some(line => line.includes(${JSON.stringify(marker)}));
    };
    document.querySelector('[data-key="milkv2"]').click()`);
  await wait('recordsHasOutput()', 'simulated serial output did not reach the terminal before opening the sidebar');
  await evaluate(`window.recordsTerminalNode = recordsTerminals[0].element;
    window.recordsLaunchers = [${id('b-records')}, ${id('b-tasks')}, ${id('b-boot-compare')}, ${id('b-file-transfer')}];`);

  await click('b-records');
  await panel('logs');
  await focus('record-tab-logs');
  for (const [action, next] of [['ArrowRight','sessions'], ['End','events'], ['ArrowRight','logs'],
    ['ArrowLeft','events'], ['Home','logs']]) {
    await key(action);
    assert.equal(await evaluate('document.activeElement.id'), 'record-tab-' + next);
    await panel(next);
  }
  await key('Tab');
  assert.equal(await evaluate('document.activeElement.id'), 'b-records-close', 'Tab skips unselected history tabs');
  await key('Tab', 8); // Shift+Tab returns to the single history tab in the natural focus order.
  assert.equal(await evaluate('document.activeElement.id'), 'record-tab-logs');
  await click('record-tab-events');
  await panel('events');
  await closeTo('b-records');
  assert.deepEqual(await evaluate(`[recordsLaunchers[0] === ${id('b-records')}, recordsLaunchers[1] === ${id('b-tasks')},
    recordsLaunchers[2] === ${id('b-boot-compare')}, recordsLaunchers[3] === ${id('b-file-transfer')},
    ${id('b-records')}.getAttribute('aria-expanded'), ${id('b-tasks')}.getAttribute('aria-pressed')]`),
  [true, true, true, true, 'false', 'false'], 'navigation patches the existing controls and closes their ARIA state');

  for (const name of ['inputs', 'commands', 'usage']) {
    await click('terminal-tools-trigger');
    await click(triggers[name]);
    await panel(name);
    await closeTo('terminal-tools-trigger');
  }

  // Count the requests initiated by a click in the same JS call, independently
  // of the five-second background poll for a visible task list.
  await evaluate(`window.recordsTaskReads = [];
    const previousFetch = window.fetch;
    window.fetch = function (url, ...options) {
      const endpoint = new URL(url, location.href);
      if (endpoint.pathname === '/api/tasks') recordsTaskReads.push(endpoint.searchParams.get('key'));
      return previousFetch.call(this, url, ...options);
    };`);
  async function singleTaskRead(button) {
    assert.deepEqual(await evaluate(`(() => {
      const count = recordsTaskReads.length;
      ${id(button)}.click();
      return recordsTaskReads.slice(count);
    })()`), ['milkv2'], 'one scoped task read per ' + button + ' click');
  }
  for (let i = 0; i < 2; i++) {
    await singleTaskRead('b-tasks');
    await panel('tasks');
    await singleTaskRead('task-refresh');
    await closeTo('b-tasks');
  }

  await click('b-records');
  await panel('logs');
  await focus('records-resize');
  await key('Home');
  await key('ArrowLeft');
  await frames();
  assert.equal(await evaluate(resize + ".getAttribute('aria-valuenow')"), '332');
  const point = await evaluate(`(() => {const r=${resize}.getBoundingClientRect(); return {x:r.left+r.width/2,y:r.top+40};})()`);
  const hit = await evaluate(`(() => {
    const handle = ${resize}, panel = ${sidebar};
    const hit = document.elementFromPoint(${point.x}, ${point.y});
    const rect = node => {const r = node.getBoundingClientRect(); return [r.x,r.y,r.width,r.height]};
    return {handle:rect(handle), panel:rect(panel), hit:hit?.id || hit?.className,
      viewport:[innerWidth, innerHeight], menu:!!document.querySelector(':popover-open')};
  })()`);
  assert.equal(hit.hit, 'records-resize', 'resize handle must receive pointer at its visible center: ' + JSON.stringify(hit));
  await evaluate(`window.recordDragTrace = [];
    for (const type of ['pointerdown','pointermove','gotpointercapture','pointerup','lostpointercapture']) {
      window.addEventListener(type, e => {
        recordDragTrace.push([type,e.target?.id,e.pointerId,e.clientX,e.clientY,e.buttons,e.button,${sidebar}.offsetWidth,${resize}.className]);
      }, true);
    }`);
  const startWidth = await evaluate(sidebar + '.offsetWidth');
  await rpc('Input.dispatchMouseEvent', {type:'mouseMoved', ...point});
  await rpc('Input.dispatchMouseEvent', {type:'mousePressed', ...point, button:'left', buttons:1, clickCount:1});
  await rpc('Input.dispatchMouseEvent', {type:'mouseMoved', x:point.x-84, y:point.y, buttons:1});
  await rpc('Input.dispatchMouseEvent', {type:'mouseReleased', x:point.x-84, y:point.y, button:'left', clickCount:1});
  await frames();
  assert.equal(await evaluate(sidebar + '.offsetWidth'), startWidth + 84, JSON.stringify({hit,trace:await evaluate('recordDragTrace')}));
  assert.equal(await evaluate("Number(localStorage.getItem('decklab-records-width'))"), startWidth + 84);
  await closeTo('b-records');
  await click('b-records');
  await frames();
  assert.equal(await evaluate(sidebar + '.offsetWidth'), startWidth + 84);
  await focus('records-resize');
  await key('End');
  assert.equal(await evaluate(resize + ".getAttribute('aria-valuenow')"), await evaluate(resize + ".getAttribute('aria-valuemax')"));
  await key('Home');
  await key('ArrowRight');
  assert.equal(await evaluate(resize + ".getAttribute('aria-valuenow')"), '300');
  await panel('logs');
  fs.writeFileSync(path.join(out, 'ui-terminal-records.png'), Buffer.from((await rpc('Page.captureScreenshot', {format:'png'})).data, 'base64'));
  await closeTo('b-records');
  await assertTerminal();
};
