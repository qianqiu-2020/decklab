'use strict';
// Use the normal workbench and terminal entry points with the simulated inventory.
const assert = require('node:assert/strict');

module.exports = async function deviceDirectory({evaluate, rpc, until, saveScreenshot}) {
  const grid = '#grid > .dev';
  const row = key => `${grid}[data-key="${key}"]`;
  const order = () => evaluate(`Array.from(document.querySelectorAll('${grid}'), card => card.dataset.key)`);
  const selected = () => evaluate(`document.querySelector('${grid}.sel')?.dataset.key`);
  const focus = key => evaluate(`document.querySelector('${row(key)}').focus()`);
  const click = selector => evaluate(`document.querySelector(${JSON.stringify(selector)}).click()`);
  const k3 = row('demo-k3');
  const usage = k3 + ' > .device-usage';
  const x100Chart = usage + ' .device-usage-values > div:first-child canvas';
  const paint = () => evaluate('new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(() => resolve(true))))');
  const logPreview = key => evaluate(`Array.from(document.querySelectorAll('${row(key)} .device-output-line'), line => {
    const stamp = line.querySelector('time');
    return {text:line.querySelector('span').textContent, date:stamp?.dateTime, visible:stamp?.textContent};
  })`);
  const keyPress = async (key, code, windowsVirtualKeyCode, modifiers = 0, text) => {
    const keys = {key, code, windowsVirtualKeyCode, modifiers};
    await rpc('Input.dispatchKeyEvent', {type:'keyDown', ...keys, text, unmodifiedText:text});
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
  await rpc('Emulation.setDeviceMetricsOverride', mobile);
  await evaluate(`(() => {
    const filter = document.querySelector('#device-filter');
    filter.value = 'active';
    filter.dispatchEvent(new Event('change', {bubbles:true}));
  })()`);
  assert.deepEqual(await order(), ['demo-k1', 'demo-k3']);
  await search('demo-k3');
  assert.deepEqual(await order(), ['demo-k3']);
  const client = await evaluate('DeckLabUI.clientId');
  await rpc('Page.reload');
  await until(() => evaluate(`typeof DeckLabUI !== 'undefined' && DeckLabUI.clientId !== ${JSON.stringify(client)}
    && document.querySelector('${k3}') !== null`), 'fresh mobile device list');
  assert.equal(await evaluate(`document.querySelector('#device-filter').value`), 'active');
  assert.equal(await evaluate(`document.querySelector('#device-search').value`), '');
  assert.deepEqual(await order(), ['demo-k1', 'demo-k3']);
  await click('#device-clear-filters');
  assert.deepEqual(await order(), originalOrder);
  await rpc('Emulation.setDeviceMetricsOverride', desktop);

  await evaluate(`window.directoryFixture = {original:window.fetch, storage:localStorage.getItem('decklab.device-order.v1')}`);
  try {
    const status = () => evaluate(`document.querySelector('#conn-txt').textContent`);
    await evaluate(`(() => {
      const fixture = directoryFixture;
      const originalFetch = fixture.original;
      fixture.language = localStorage.getItem('decklab-language');
      fixture.locale = DeckLabI18n.locale;
      fixture.healthButton = document.querySelector('#b-system-diagnostics');
      fixture.healthButton.focus();
      fixture.healthState = 'low';
      fixture.agentState = 'offline';
      window.fetch = async (resource, options) => {
        if (new URL(resource, location.href).pathname !== '/api/devices') return originalFetch(resource, options);
        if (fixture.healthState === 'down') return Response.json({error:'collector restarting'}, {status:503});
        const reply = await originalFetch(resource, options);
        const data = await reply.json();
        data.storage = {available:fixture.healthState !== 'unknown', warning:fixture.healthState !== 'ready'};
        const observed = data.devices.find(device => device.key === 'demo-offline');
        observed.info = {...observed.info, serial_source:'bmc', identity_status:'provisional'};
        observed.management_observation = {provider:'bmc', reachable:true, identity_verified:true,
          availability:fixture.agentState, source:'bmc-inventory'};
        return Response.json(data);
      };
    })()`);
    await until(async () => (await status()).includes('日志磁盘空间不足'), 'connected with low log storage');
    const observed = row('demo-offline');
    await until(() => evaluate(`document.querySelector('${observed}').textContent.includes('管理代理离线')`), 'matched BMC with an offline agent');
    await evaluate(`directoryFixture.observedCard = document.querySelector('${observed}'); directoryFixture.agentState = 'online'`);
    await until(() => evaluate(`document.querySelector('${observed}').textContent.includes('管理代理在线')`), 'BMC agent recovery');
    assert.equal(await evaluate(`directoryFixture.observedCard === document.querySelector('${observed}') &&
      document.querySelector('#count-online').textContent === '2'`), true,
    'BMC status refresh keeps the card and serial online count');
    await evaluate(`DeckLabI18n.setLocale('en')`);
    assert.match(await status(), /^Connected · 3 boards · .*Low log disk space$/);
    await evaluate(`directoryFixture.healthState = 'down'`);
    await until(async () => (await status()) === 'Service unreachable', 'failed inventory response');
    assert.deepEqual(await order(), originalOrder, 'collector errors keep the most recently loaded directory');
    assert.equal(await evaluate(`document.activeElement === directoryFixture.healthButton &&
      document.querySelector('#conn-dot').classList.contains('bad')`), true);
    await evaluate(`directoryFixture.healthState = 'unknown'`);
    await until(async () => (await status()).includes('Log disk status unavailable'), 'inventory recovery with unavailable storage');
    await evaluate(`directoryFixture.healthState = 'ready'`);
    await until(() => evaluate(`document.querySelector('#conn-txt').textContent.startsWith('Connected · 3 boards · ') &&
      !document.querySelector('#conn-dot').classList.contains('bad')`), 'healthy storage and connection');
    assert.equal(await evaluate(`document.activeElement === directoryFixture.healthButton`), true);
    await keyPress('Enter', 'Enter', 13, 0, '\r');
    await until(() => evaluate(`document.querySelector('#diagnostics-dialog').open`), 'keyboard runtime diagnostics');
    await click('#diagnostics-close');
    await evaluate(`window.fetch = directoryFixture.original; DeckLabI18n.setLocale(directoryFixture.locale)`);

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

    const pendingPath = 'pci-0000:00:01.0-usb-0:1.2.3.4:1.0-port0';
    await evaluate(`(() => {
      const fixture = window.directoryFixture;
      const originalFetch = fixture.original;
      const time = fixture.time = Math.floor(Date.now() / 1000) - 5;
      const yesterday = new Date(time * 1000);
      yesterday.setDate(yesterday.getDate()-1);
      yesterday.setHours(9,20,30,0);
      const archived = fixture.archived = yesterday.getTime() / 1000;
      const retained = {text:'retain this text across polling', at:time-2};
      const previous = {text:'previous line', at:time-1};
      const sample = (at, x100, a100, memory, disk) => [at, (x100+a100)/2, memory, disk, {X100:x100,A100:a100}];
      const usage = (at, source, x100, a100, trend) => ({sampled_at:at, source, cpu:(x100+a100)/2,
        cpu_cores:{used:(x100+a100)*0.08,total:16,models:[
          {name:'X100',count:8,used:x100*0.08,percent:x100}, {name:'A100',count:8,used:a100*0.08,percent:a100},
        ]}, memory:{used_kib:1048576,total_kib:2097152,percent:50},
        disk:{used_kib:3145728,total_kib:8388608,percent:37.5},trend});
      const latest = [
        usage(time-6, 'adb', 88.25, 33.75, [sample(time-1280,12,25,30,45), sample(time-6,88.25,33.75,50,37.5)]),
        usage(time-1, 'ssh', 21.25, 87.5, [sample(time-1280,73,14,25,35), sample(time-1,21.25,87.5,50,37.5)]),
        usage(time-155, 'serial', 31.25, 43.75, [sample(time-4000,31.25,43.75,50,37.5)]),
      ];
      const pending = {key:'fixture-pending', hostname:'fixture-pending', state:'pending', alive:true,
        by_path:'${pendingPath}', dev:'/dev/fixture-serial', connection_id:'fixture-pending-1',
        probe_mode:'linux', port_candidate:{label:'Earlier board A', serial:'FIXTURE-SERIAL-001', observed_at:time, reconnected:true,
          others:[{label:'Earlier board B', serial:'FIXTURE-SERIAL-002', observed_at:archived}]}};
      const duplicate = {key:'fixture-ambiguous', label:'fixture duplicate', state:'online', alive:true};
      fixture.snapshot = 0;
      window.fetch = async (input, options) => {
        const raw = await originalFetch(input, options);
        const pathname = new URL(typeof input === 'string' ? input : input.url, location.origin).pathname;
        if (fixture.owner && pathname === '/api/access')
          return Response.json({...await raw.json(), board_recovery_authorized:true});
        if (pathname !== '/api/devices') return raw;
        const data = await raw.json();
        const old = data.devices.find(device => device.key === 'demo-k1');
        delete old.recent_output;
        old.last_line = 'legacy last_line fixture';
        old.last_rx = time-4;
        delete old.system_usage;
        data.devices.find(device => device.key === 'demo-offline').system_usage = latest[0];
        const board = data.devices.find(device => device.key === 'demo-k3');
        board.by_path ||= 'fixture-k3';
        if (fixture.restored) {
          board.connection_id = 'restored-k3';
          board.capture_events = [{event:'serial-capture-started', at:time, connection_id:board.connection_id, reconnect_ms:417}];
        }
        board.system_usage = latest[fixture.snapshot];
        board.links = {...board.links, control:{state:'configured', capabilities:['hardware-reset','hardware-power-on'],
          routes:{reset:['esphome-board','home-assistant'],'power-on':['esphome-board']}}};
        board.recent_output = fixture.snapshot
          ? [retained, previous, {text:'new live fixture line', at:time}]
          : [{text:'--- 以下为历史串口日志 ---', at:archived}, {text:'old archived fixture line', at:archived, archived:true},
            retained, {text:'--- 历史结束 ---', at:time-1}, previous];
        if (fixture.short) {
          pending.port_candidate.reconnect_ms = 402;
          data.devices.push({key:'previous-board', label:pending.port_candidate.label, serial:pending.port_candidate.serial,
            last_path:pending.by_path, state:'offline', alive:false});
        }
        data.devices.push({...pending, bytes:fixture.snapshot}, {...duplicate, serial:'FIXTURE-A'}, {...duplicate, serial:'FIXTURE-B'});
        return Response.json(data);
      };
    })()`);
    await until(() => evaluate(`document.querySelectorAll('${grid}').length === 6`), 'pending and duplicate device rows');
    const pendingInfo = await evaluate(`(() => {
      const card = document.querySelector('${row('fixture-pending')}');
      return [card.dataset.orderId, card.title.split('\\n')[0], card.querySelector('.pending-name').textContent];
    })()`);
    assert.deepEqual(pendingInfo, ['port:' + pendingPath, pendingPath, '待识别 · fixture-pending']);
    const reconnectHint = () => evaluate(`document.querySelector('${row('fixture-pending')} .meta').textContent`);
    assert.match(await reconnectHint(), /重新接入，尚未收到数据/);
    const checkPendingLayout = async (brief = false) => {
      const {frame, boxes} = await evaluate(`(() => {
        const card = document.querySelector('${row('fixture-pending')}');
        const boxes = Array.from(card.querySelectorAll('.meta > *'), item => item.getBoundingClientRect().toJSON());
        return {frame:card.getBoundingClientRect().toJSON(), boxes};
      })()`);
      assert.equal(boxes.length, brief ? 2 : 5, 'a short reconnect should only need the port and one notice');
      for (const [i, box] of boxes.entries()) {
        assert.ok(box.width && box.height && box.left >= frame.left && box.right <= frame.right &&
          box.top >= frame.top && box.bottom <= frame.bottom, `connection detail ${i} must fit inside the card`);
        assert.ok(boxes.slice(0, i).every(prev => box.top >= prev.bottom || box.left >= prev.right),
          `connection detail ${i} must follow earlier details without overlap`);
      }
    };
    await checkPendingLayout();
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

    const {time, archived} = await evaluate('({time:directoryFixture.time, archived:directoryFixture.archived})');
    const iso = seconds => new Date(seconds * 1000).toISOString();
    const initialPreview = await logPreview('demo-k3');
    assert.deepEqual(initialPreview.map(({text, date}) => [text, date]), [
      ['old archived fixture line', iso(archived)], ['retain this text across polling', iso(time-2)], ['previous line', iso(time-1)],
    ]);
    const archivedDay = await evaluate(`(() => {
      const date = new Date(${archived} * 1000);
      return date.toLocaleDateString(undefined, {month:'2-digit',day:'2-digit',
        ...(date.getFullYear() === new Date().getFullYear() ? {} : {year:'numeric'})});
    })()`);
    assert.ok(initialPreview[0].visible.startsWith(archivedDay + ' '), 'archive rows show the date and local time');
    assert.match(initialPreview[1].visible, /\d{1,2}:\d{2}:\d{2}/);
    assert.equal((await logPreview('demo-k1'))[0].text, 'legacy last_line fixture');
    const [x100, a100, x100Percent, a100Percent] = await evaluate('[7.06,2.7,88.25,33.75].map(value => value.toLocaleString())');
    assert.deepEqual(await evaluate(`Array.from(document.querySelectorAll('${usage} .device-usage-values > div'), metric =>
      [metric.firstElementChild.textContent, metric.querySelector('strong').textContent, metric.classList.contains('device-usage-high')])`), [
      ['X100', `${x100} / 8 核 · ${x100Percent}%`, true], ['A100', `${a100} / 8 核 · ${a100Percent}%`, false],
      ['内存', '1.0 / 2.0 GiB', false], ['磁盘 /', '3.0 / 8.0 GiB', false],
    ]);
    assert.deepEqual(await evaluate(`(() => {
      const offline = document.querySelector('${row('demo-offline')} > .device-usage');
      const missing = document.querySelector('${row('demo-k1')} > .device-usage');
      return [offline.classList.contains('empty-output'), !offline.querySelector('canvas'), offline.firstElementChild.textContent,
        missing.classList.contains('empty-output'), missing.firstElementChild.textContent, !!missing.querySelector('.device-usage-history-link')];
    })()`), [true, true, '—', true, '暂无用量数据', true]);
    await paint();
    assert.deepEqual(await evaluate(`(() => {
      const fixture = directoryFixture;
      const section = document.querySelector('${usage}');
      const canvas = fixture.canvas = document.querySelector('${x100Chart}');
      fixture.chartPixels = canvas.getContext('2d').getImageData(0, 0, canvas.width, canvas.height).data;
      fixture.historyButton = section.querySelector('.device-usage-history-link');
      return [canvas.width, canvas.height, canvas.getAttribute('role'), canvas.getAttribute('aria-label'),
        fixture.chartPixels.some((value, index) => index % 4 === 3 && value > 0),
        section.querySelector('time').dateTime, section.querySelector('time + small').textContent];
    })()`), [144, 38, 'img', 'X100 · 近 1 小时', true, iso(time-6), 'ADB']);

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
    assert.match(await reconnectHint(), /重新接入，已收到数据/);
    assert.deepEqual(await selection(), retainedSelection);
    assert.deepEqual((await logPreview('demo-k3')).map(({text, date}) => [text, date]), [
      ['retain this text across polling', iso(time-2)], ['previous line', iso(time-1)], ['new live fixture line', iso(time)],
    ]);
    await paint();
    assert.deepEqual(await evaluate(`(() => {
      const fixture = directoryFixture;
      const canvas = document.querySelector('${x100Chart}');
      const pixels = canvas.getContext('2d').getImageData(0, 0, canvas.width, canvas.height).data;
      const section = document.querySelector('${usage}');
      return [canvas === fixture.canvas,
        pixels.some((value, index) => index % 4 === 3 && value === 0 && fixture.chartPixels[index] > 0),
        pixels.some((value, index) => index % 4 === 3 && value > 0 && fixture.chartPixels[index] === 0),
        [...section.querySelectorAll('.device-usage-high > span:first-child')].map(metric => metric.textContent),
        section.querySelector('time').dateTime, section.querySelector('time + small').textContent];
    })()`), [true, true, true, ['A100'], iso(time-1), 'SSH'], 'paint the new data and clear old pixels on the same canvas');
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

    await evaluate(`directoryFixture.historyButton.focus(); directoryFixture.snapshot = 2`);
    await until(() => evaluate(`document.querySelector('${usage}.device-usage-stale')?.textContent.includes('采样过期')`),
      'stale resource sample on the same board card');
    assert.deepEqual(await evaluate(`(() => {
      const section = document.querySelector('${usage}');
      return [!section.querySelector('canvas'), !directoryFixture.canvas.isConnected,
        section.querySelector('time').dateTime, section.querySelector('time + small').textContent,
        section.querySelector('.device-usage-history-link') === directoryFixture.historyButton,
        document.activeElement === directoryFixture.historyButton];
    })()`), [true, true, iso(time-155), '串口', true, true]);
    await keyPress('Enter', 'Enter', 13, 0, '\r');
    await until(() => evaluate(`document.querySelector('#record-panel-usage').checkVisibility()`), 'focused performance-history action');
    assert.equal(await selected(), 'demo-k3');
    assert.equal(await evaluate(`document.querySelector('#d-key').textContent`), 'SN DEMO-002');
    await click('#b-info');
    assert.deepEqual(await evaluate(`Array.from(document.querySelectorAll('#d-info .board-link-list dd > div'),
      row => row.textContent)`), ['复位 · USB 串口 · 备用 Home Assistant（网络）', '上电 · USB 串口']);
    await evaluate('DeckLabI18n.setLocale("en")');
    assert.match(await evaluate(`document.querySelector('#d-info .board-link-list').textContent`),
      /USB serial · Fallback Home Assistant \(network\)/);
    await evaluate('DeckLabI18n.setLocale("zh-CN")');
    await checkPendingLayout();
    await click('#b-home');

    await rpc('Emulation.setDeviceMetricsOverride', mobile);
    await checkPendingLayout();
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
    await evaluate('directoryFixture.short = true');
    await until(async () => (await reconnectHint()).includes('402 ms'), 'short reconnect duration');
    assert.deepEqual(await order(), restored, 'do not duplicate a plain history row');
    const briefCard = row('fixture-pending');
    await evaluate(`document.querySelector('${briefCard}').scrollIntoView({block:'center'})`);
    assert.equal(await evaluate(`document.querySelector('${briefCard} .nm').textContent`), 'Earlier board A');
    assert.match(await evaluate(`document.querySelector('${briefCard}').textContent`), /板号待核.*串口已重连.*402 ms/);
    assert.doesNotMatch(await reconnectHint(), /Earlier board B/);
    await checkPendingLayout(true);
    if (saveScreenshot) await saveScreenshot('short-reconnect-mobile.png');
    await click('.overview [data-filter="pending"]');
    await search('earlier board a');
    assert.deepEqual(await order(), ['fixture-pending']);
    await click('#device-clear-filters');
    await rpc('Emulation.setDeviceMetricsOverride', desktop);
    await paint();
    await checkPendingLayout(true);
    if (saveScreenshot) await saveScreenshot('short-reconnect.png');
    await click(briefCard + ' .meta button');
    await until(() => evaluate("document.querySelector('#d-key').textContent === 'SN FIXTURE-SERIAL-001'"),
      'previous board history has its own identity');
    assert.equal(await evaluate("!!document.getElementById('b-view-reconnect')"), false, 'demo viewer has no recovery controls');
    await evaluate("directoryFixture.owner = true; document.dispatchEvent(new Event('visibilitychange'))");
    await until(() => evaluate("!!document.getElementById('b-view-reconnect')"), 'return to the new terminal from history');
    assert.match(await evaluate("document.getElementById('terminal-serial-conflict').textContent"), /402 ms.*板号待核/);
    await click('#b-view-reconnect');
    await until(() => evaluate("document.getElementById('d-key').textContent === 'fixture-pending' && !!document.getElementById('b-reidentify')"),
      'a new view for the pending connection');
    await click('#b-home');
    await click(k3);
    await until(() => evaluate("document.getElementById('d-key').textContent === 'SN DEMO-002'"), 'original board selected');
    await evaluate("directoryFixture.restored = true; document.dispatchEvent(new Event('visibilitychange'))");
    await until(() => evaluate("!!document.getElementById('b-view-reconnect')"), 'confirmed board reconnected');
    const banner = await evaluate("document.getElementById('terminal-serial-conflict').textContent");
    assert.match(banner, /串口已重连.*417 ms.*查看新连接/);
    assert.doesNotMatch(banner, /板号待核|识别设备/);
    assert.match(await evaluate(`document.querySelector('${k3}').textContent`), /在线/);
    if (saveScreenshot) await saveScreenshot('brief-restore.png');
    await click('#b-view-reconnect');
    assert.equal(await selected(), 'demo-k3');
    assert.equal(await evaluate("!!document.getElementById('b-view-reconnect')"), false);
  } finally {
    await rpc('Emulation.setTouchEmulationEnabled', {enabled:false});
    await rpc('Emulation.setDeviceMetricsOverride', desktop);
    await evaluate(`(() => {
      const fixture = window.directoryFixture;
      if (!fixture) return;
      window.fetch = fixture.original;
      if (fixture.language === null) localStorage.removeItem('decklab-language');
      else if (fixture.language !== undefined) localStorage.setItem('decklab-language', fixture.language);
      if (fixture.storage === null) localStorage.removeItem('decklab.device-order.v1');
      else localStorage.setItem('decklab.device-order.v1', fixture.storage);
    })()`);
    await rpc('Page.reload');
    await until(() => evaluate(`typeof directoryFixture === 'undefined' &&
      document.querySelectorAll('${grid}').length === 3`), 'restore the unmodified demo workbench');
    assert.deepEqual(await order(), originalOrder);
  }
  console.log('ok - connection status, focus and diagnostics; device directory, log preview and usage');
};
