'use strict';
// Use the normal workbench and terminal entry points with the simulated inventory.
const assert = require('node:assert/strict');

module.exports = async function deviceDirectory({evaluate, rpc, until}) {
  const grid = '#grid > .dev';
  const row = key => `${grid}[data-key="${key}"]`;
  const order = () => evaluate(`Array.from(document.querySelectorAll('${grid}'), card => card.dataset.key)`);
  const selected = () => evaluate(`document.querySelector('${grid}.sel')?.dataset.key`);
  const focus = key => evaluate(`document.querySelector('${row(key)}').focus()`);
  const click = selector => evaluate(`document.querySelector(${JSON.stringify(selector)}).click()`);
  const keyPress = async (key, code, windowsVirtualKeyCode, modifiers = 0) => {
    const keys = {key, code, windowsVirtualKeyCode, modifiers};
    await rpc('Input.dispatchKeyEvent', {type:'keyDown', ...keys});
    await rpc('Input.dispatchKeyEvent', {type:'keyUp', ...keys});
  };
  const desktop = {width:1440, height:960, deviceScaleFactor:1, mobile:false};
  const mobile = {width:390, height:844, deviceScaleFactor:1, mobile:true};
  const search = query => evaluate(`(() => {
    const field = document.querySelector('#device-search');
    field.focus();
    field.value = ${JSON.stringify(query)};
    field.dispatchEvent(new Event('input', {bubbles:true}));
  })()`);

  const originalOrder = await order();
  assert.deepEqual(originalOrder, ['demo-k1', 'demo-k3', 'demo-offline']);
  assert.equal(await evaluate(`document.querySelector('#grid').children.length`), originalOrder.length,
    'the initial scanning placeholder must leave the DOM once the first inventory is shown');
  assert.deepEqual(await evaluate(`Array.from(document.querySelectorAll('${grid}'), card => [
    card.dataset.orderId, card.getAttribute('role'), card.tabIndex, card.getAttribute('aria-keyshortcuts'),
    card.getAttribute('aria-disabled'), card.title.split('\\n')[0], card.classList.contains('offline')])`), [
    ['board:DEMO-001', 'button', 0, 'Alt+ArrowUp Alt+ArrowDown', 'false', 'demo-usb-0', false],
    ['board:DEMO-002', 'button', 0, 'Alt+ArrowUp Alt+ArrowDown', 'false', 'demo-usb-1', false],
    ['board:DEMO-003', 'button', 0, 'Alt+ArrowUp Alt+ArrowDown', 'false', 'demo-usb-2', true],
  ]);
  await evaluate(`window.directoryFixture = {original:window.fetch, storage:localStorage.getItem('decklab.device-order.v1')}`);
  try {
    await focus('demo-k1');
    await keyPress('Enter', 'Enter', 13);
    assert.equal(await selected(), 'demo-k1', 'Enter immediately selects the card');
    assert.equal(await evaluate(`document.querySelector('#d-key').textContent`), 'SN DEMO-001');
    await focus('demo-k3');
    await keyPress(' ', 'Space', 32);
    assert.equal(await selected(), 'demo-k3', 'Space immediately changes the active card');
    assert.equal(await evaluate(`document.querySelector('#d-key').textContent`), 'SN DEMO-002');
    await click('#b-home');
    assert.equal(await selected(), undefined);

    await evaluate(`(() => {
      const fixture = window.directoryFixture;
      const originalFetch = fixture.original;
      const time = Math.floor(Date.now() / 1000);
      const retained = {text:'retain this text across polling', at:time-2};
      const previous = {text:'previous line', at:time-1};
      const pending = {key:'fixture-pending', hostname:'fixture-pending', state:'pending', alive:true,
        by_path:'fixture-port-1', dev:'/dev/fixture-serial', connection_id:'fixture-pending-1'};
      const duplicate = {key:'fixture-ambiguous', label:'fixture duplicate', state:'online', alive:true};
      fixture.snapshot = 0;
      window.fetch = async (input, options) => {
        const raw = await originalFetch(input, options);
        if (new URL(typeof input === 'string' ? input : input.url, location.origin).pathname !== '/api/devices') return raw;
        const data = await raw.json();
        const board = data.devices.find(device => device.key === 'demo-k3');
        board.recent_output = fixture.snapshot
          ? [retained, previous, {text:'new live fixture line', at:time}]
          : [{text:'old fixture line', at:time-3}, retained, previous];
        data.devices.push(pending, {...duplicate, serial:'FIXTURE-A'}, {...duplicate, serial:'FIXTURE-B'});
        return Response.json(data);
      };
    })()`);
    await until(() => evaluate(`document.querySelectorAll('${grid}').length === 6`), 'pending and duplicate device rows');
    const pendingInfo = await evaluate(`(() => {
      const card = document.querySelector('${row('fixture-pending')}');
      return [card.dataset.orderId, card.title.split('\\n')[0], card.querySelector('.pending-name').textContent];
    })()`);
    assert.deepEqual(pendingInfo, ['port:fixture-port-1', 'fixture-port-1', '待识别 · fixture-pending']);
    assert.equal(await evaluate(`document.querySelector('#count-pending').textContent`), '1');
    await click('.overview [data-filter="pending"]');
    assert.deepEqual(await order(), ['fixture-pending']);
    assert.equal(await evaluate(`document.querySelector('#device-filter').value`), 'pending');
    await search('missing fixture identifier');
    assert.deepEqual(await order(), []);
    assert.equal(await evaluate(`document.querySelector('#grid').children.length`), 1);
    assert.match(await evaluate(`document.querySelector('#grid > .empty').textContent`), /没有符合/);
    await click('#device-clear-filters');
    assert.equal(await evaluate(`document.activeElement.id`), 'device-search');
    assert.equal((await order()).length, 6);

    const ambiguousRows = await evaluate(`Array.from(document.querySelectorAll('${row('fixture-ambiguous')}'), card => [
      card.dataset.orderId, card.getAttribute('aria-disabled'), card.title.includes('设备标识重复')])`);
    assert.deepEqual(ambiguousRows, [['board:FIXTURE-A','true',true], ['board:FIXTURE-B','true',true]]);
    await click(row('fixture-ambiguous'));
    assert.equal(await selected(), undefined, 'duplicate keys cannot open an ambiguous board');

    await evaluate(`(() => {
      const savedRow = directoryFixture.row = document.querySelector('${row('demo-k3')}');
      directoryFixture.line = [...savedRow.querySelectorAll('.device-output-line span')]
        .find(line => line.textContent.startsWith('retain')).firstChild;
      savedRow.focus();
      getSelection().setBaseAndExtent(directoryFixture.line, 16, directoryFixture.line, 0);
      directoryFixture.snapshot = 1;
    })()`);
    const selection = () => evaluate(`(() => {
      const fixture = directoryFixture, range = getSelection();
      return [document.querySelector('${row('demo-k3')}') === fixture.row, document.activeElement === fixture.row,
        range.anchorNode === fixture.line, range.anchorOffset, range.focusNode === fixture.line, range.focusOffset,
        String(range)];
    })()`);
    const retainedSelection = [true, true, true, 16, true, 0, 'retain this text'];
    await until(() => evaluate(`document.querySelector('${row('demo-k3')} .device-activity').textContent.includes('new live fixture line')`),
      'next device poll with a rotating live log');
    assert.deepEqual(await selection(), retainedSelection);
    await keyPress('ArrowUp', 'ArrowUp', 38, 1);
    const moved = await order();
    assert.equal(moved.indexOf('demo-k3') + 1, moved.indexOf('demo-k1'), 'Alt+Up reorders the visible rows');
    assert.deepEqual(await selection(), retainedSelection, 'reordering retains backwards selection and row focus');
    await evaluate(`directoryFixture.line.parentElement.dispatchEvent(new MouseEvent('click', {bubbles:true, detail:1}))`);
    assert.equal(await selected(), undefined, 'selecting recent output does not open the terminal');

    await evaluate(`(() => {
      const parentHeading = document.querySelector('.directory-columns > span:first-child');
      directoryFixture.heading = parentHeading.firstChild;
      getSelection().setBaseAndExtent(directoryFixture.line, 9, directoryFixture.heading, 1);
    })()`);
    await keyPress('ArrowDown', 'ArrowDown', 40, 1);
    const restored = await order();
    assert.equal(restored.indexOf('demo-k1') + 1, restored.indexOf('demo-k3'));
    assert.deepEqual(await evaluate(`(() => {
      const {row, line, heading} = directoryFixture;
      const range = getSelection();
      return [document.activeElement === row, range.anchorNode === line, range.anchorOffset,
        range.focusNode === heading, range.focusOffset, !range.isCollapsed];
    })()`), [true, true, 9, true, 1, true], 'backwards selection extending outside the grid survives reordering');
    await evaluate('getSelection().removeAllRanges()');

    await rpc('Emulation.setDeviceMetricsOverride', mobile);
    await rpc('Emulation.setTouchEmulationEnabled', {enabled:true, maxTouchPoints:1});
    const point = await evaluate(`(() => {
      const card = document.querySelector('${row('demo-k3')}');
      card.scrollIntoView({block:'center', inline:'nearest'});
      const box = card.querySelector('.r1').getBoundingClientRect();
      return {x:Math.round(box.left+12), y:Math.round(box.top+box.height/2), id:1,
        width:box.width, right:box.right, viewport:innerWidth};
    })()`);
    assert.ok(point.width > 0 && point.right <= point.viewport, 'device row content fits the phone viewport');
    await rpc('Input.dispatchTouchEvent', {type:'touchStart', touchPoints:[{x:point.x, y:point.y, id:point.id}]});
    await until(() => evaluate(`document.querySelector('#grid').classList.contains('reordering') &&
      document.querySelector('${row('demo-k3')}').classList.contains('order-dragging')`), 'mobile long press preview');
    await rpc('Input.dispatchTouchEvent', {type:'touchCancel', touchPoints:[]});
    await until(() => evaluate(`!document.querySelector('#grid').classList.contains('reordering') &&
      !document.querySelector('.device-drag-preview')`), 'mobile touch cancellation');
    assert.deepEqual(await order(), restored);
    assert.equal(await selected(), undefined);
  } finally {
    await rpc('Emulation.setTouchEmulationEnabled', {enabled:false});
    await rpc('Emulation.setDeviceMetricsOverride', desktop);
    await evaluate(`(() => {
      const fixture = directoryFixture;
      window.fetch = fixture.original;
      if (fixture.storage === null) localStorage.removeItem('decklab.device-order.v1');
      else localStorage.setItem('decklab.device-order.v1', fixture.storage);
    })()`);
    await rpc('Page.reload');
    await until(() => evaluate(`typeof directoryFixture === 'undefined' &&
      document.querySelectorAll('${grid}').length === 3`), 'restore the unmodified demo workbench');
    assert.deepEqual(await order(), originalOrder);
  }
  console.log('ok - device directory row hooks, keyboard selection and ordering, pending and duplicate devices, live text selection and mobile touch cancellation');
};
