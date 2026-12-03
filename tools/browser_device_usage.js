'use strict';
// Exercise the workbench's real performance panel with simulated history only.
const assert = require('node:assert/strict');

module.exports = async function deviceUsage({evaluate, rpc, until}) {
  const now = Math.floor(Date.now() / 1000) - 10;
  const iso = time => new Date(time * 1000).toISOString();
  const grouped = {sampled_at:now, source:'ssh', cpu_cores:{used:9.76,total:16,models:[
    {name:'X100',count:8,used:7.06,percent:88.25},
    {name:'A100',count:8,used:2.7,percent:33.75},
  ]}, trend:[
    [now - 120, 22.5, 21, 38, {X100:14.75,A100:30.25}],
    [now - 60, 35.5, 31, 39, {X100:42.5,A100:28.5}],
    [now, 61, 51, 40, {X100:88.25,A100:33.75}],
  ]};
  const makeHistory = (rangeSeconds, trend, summary = {}) =>
    ({start:now - rangeSeconds, end:now, usage:{sampled_at:trend.at(-1)[0], trend, ...summary}});
  const oldSamples = Array.from({length:15}, (_, index) =>
    [now - (15 - index) * 39600, 20 + index, null, null]);
  oldSamples.at(-1).push({X100:52.25,A100:15.75});
  const daySamples = [[now - 21600, 97.25, null, null]];
  const otherLive = {sampled_at:now, source:'serial', cpu:44.5, trend:[[now,44.5,24,32]]};
  const boardData = {
    'demo-k3': {serial:'DEMO-002', live:grouped, day:makeHistory(86400, daySamples),
      week:makeHistory(604800, oldSamples, {cpu_cores:grouped.cpu_cores})},
    'demo-k1': {serial:'DEMO-001', live:otherLive, day:makeHistory(86400, [[now - 14400,98.75,null,null]])},
  };
  const panel = '#d-usage-history';
  const range = panel + ' .usage-history-range select';
  const slider = panel + ' .usage-history-slider';
  const reading = panel + ' .usage-current strong';
  const stamp = panel + ' .usage-current time';
  const read = selector => evaluate(`document.querySelector(${JSON.stringify(selector)})?.textContent`);
  const click = selector => evaluate(`document.querySelector(${JSON.stringify(selector)}).click()`);
  const selectRange = value => evaluate(`(() => {
    const field = document.querySelector(${JSON.stringify(range)});
    field.value = ${JSON.stringify(value)};
    field.dispatchEvent(new Event('change', {bubbles:true}));
  })()`);
  const openBoard = key => click(`#grid .dev[data-key="${key}"] .device-usage-history-link`);
  const waitForReading = (value, label) => until(() => evaluate(
    `document.querySelector(${JSON.stringify(reading)})?.textContent === ${JSON.stringify(value)}`), label);
  const selectMetric = label => evaluate(`Array.from(document.querySelectorAll(${JSON.stringify(panel + ' .usage-metrics button')}))
    .find(button => button.textContent === ${JSON.stringify(label)}).click()`);
  const pending = (key, value) => until(() => evaluate(`usageFixture.pending.some(request =>
    request.key === ${JSON.stringify(key)} && request.range === ${JSON.stringify(value)})`), key + ' history request for ' + value);
  const release = (key, value) => evaluate(`(() => {
    const index = usageFixture.pending.findIndex(request =>
      request.key === ${JSON.stringify(key)} && request.range === ${JSON.stringify(value)});
    usageFixture.pending.splice(index, 1)[0].release();
  })()`);
  const paint = () => evaluate('new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(() => resolve(true))))');
  const recordTimes = () => evaluate(`Array.from(document.querySelectorAll(${JSON.stringify(panel + ' .usage-records tbody time')}),
    time => time.dateTime)`);

  await evaluate(`(() => {
    const boards = ${JSON.stringify(boardData)};
    const original = window.fetch;
    const fixture = {requests:[], pending:[], immediate:new Set(), original};
    window.usageFixture = fixture;
    window.fetch = async (input, options) => {
      const url = new URL(typeof input === 'string' ? input : input.url, location.origin);
      if (url.pathname === '/api/devices') {
        const raw = await original(input, options);
        const data = await raw.json();
        for (const device of data.devices) {
          if (boards[device.key]) device.system_usage = boards[device.key].live;
        }
        return Response.json(data);
      }
      if (url.pathname === '/api/board-usage-history') {
        const request = {key:url.searchParams.get('key'), serial:url.searchParams.get('serial'),
          range:url.searchParams.get('range'), method:options?.method || 'GET'};
        fixture.requests.push(request);
        const board = boards[request.key], result = board?.[request.range];
        if (!result || request.serial !== board.serial || request.method !== 'GET') {
          return Response.json({error:'unexpected simulated history scope'},{status:400});
        }
        if (fixture.immediate.has(request.key + ':' + request.range)) return Response.json(result);
        // Allow an old response to win the network race even if the client requests cancellation.
        return new Promise(resolve => fixture.pending.push({...request, release:() => resolve(Response.json(result))}));
      }
      return original(input, options);
    };
  })()`);

  try {
    await until(() => evaluate(`document.querySelector('#grid .dev[data-key="demo-k3"] .device-usage-values')
      ?.textContent.includes('X100')`), 'updated live usage on the workbench');
    await openBoard('demo-k3');
    await until(() => evaluate(`document.querySelector('#record-panel-usage').checkVisibility() &&
      document.querySelector('.usage-history-chart')?.checkVisibility()`), 'workbench performance history action');
    assert.equal(await evaluate("document.querySelector('#d-key').textContent"), 'SN DEMO-002');
    assert.equal(await evaluate(`document.querySelector(${JSON.stringify(range)}).value`), 'hour');
    assert.equal(await evaluate('usageFixture.requests.length'), 0, 'recent samples come from the live board inventory');
    assert.equal(await read(panel + ' .usage-sample-count'), '3 个采样点');
    assert.deepEqual(await evaluate(`Array.from(document.querySelectorAll(${JSON.stringify(panel + ' .usage-metrics button')}),
      button => button.textContent)`), ['X100','A100','内存','磁盘 /']);

    await selectMetric('X100');
    await waitForReading('88.25%', 'latest X100 sample');
    assert.equal(await read(panel + ' .usage-peak strong'), '88.25%');
    assert.equal(await evaluate(`document.querySelector(${JSON.stringify(stamp)}).dateTime`), iso(now));
    assert.equal(await evaluate(`document.querySelector(${JSON.stringify(reading)}).classList.contains('usage-high')`), true);
    await evaluate(`document.querySelector(${JSON.stringify(slider)}).focus()`);
    await rpc('Input.dispatchKeyEvent', {type:'keyDown',key:'ArrowLeft',code:'ArrowLeft',windowsVirtualKeyCode:37});
    await rpc('Input.dispatchKeyEvent', {type:'keyUp',key:'ArrowLeft',code:'ArrowLeft',windowsVirtualKeyCode:37});
    await waitForReading('42.5%', 'keyboard selection of the previous sample');
    assert.deepEqual(await evaluate(`(() => {
      const time = document.querySelector(${JSON.stringify(stamp)});
      const slider = document.querySelector(${JSON.stringify(slider)});
      return [time.dateTime, /42\\.5%$/.test(slider.getAttribute('aria-valuetext')),
        time.title === new Date(time.dateTime).toLocaleString(),
        time.textContent === new Date(time.dateTime).toLocaleTimeString(undefined, {hour12:false}),
        document.activeElement === slider, time.previousElementSibling.classList.contains('usage-high')];
    })()`), [iso(now - 60), true, true, true, true, false]);
    const chartPoint = await evaluate(`(() => {
      const chart = document.querySelector(${JSON.stringify(panel + ' .usage-history-chart')});
      chart.scrollIntoView({block:'nearest',inline:'nearest'});
      const box = chart.getBoundingClientRect();
      return {x:box.right - 2, y:box.top + box.height / 2};
    })()`);
    await rpc('Input.dispatchMouseEvent', {type:'mouseMoved', ...chartPoint});
    await waitForReading('88.25%', 'canvas hover selects the most recent visible sample');
    await selectMetric('A100');
    await waitForReading('33.75%', 'A100 remains a separate metric');

    await selectRange('day');
    await pending('demo-k3', 'day');
    await selectRange('week');
    await pending('demo-k3', 'week');
    await release('demo-k3', 'week');
    await until(() => read(panel + ' .usage-sample-count').then(value => value === '15 个采样点'), 'seven-day response displays');
    await selectMetric('CPU');
    await waitForReading('34%', 'historical aggregate CPU remains selectable when model records are mixed');
    assert.equal(await evaluate(`document.querySelector(${JSON.stringify(stamp)}).dateTime`), iso(oldSamples.at(-1)[0]));
    await release('demo-k3', 'day');
    await paint();
    assert.equal(await evaluate(`document.querySelector(${JSON.stringify(range)}).value`), 'week');
    assert.equal(await read(reading), '34%', 'an old 24h response must not replace the selected 7d range');

    await click(panel + ' .usage-records summary');
    assert.deepEqual(await recordTimes(), oldSamples.slice(-12).reverse().map(row => iso(row[0])));
    await click(panel + ' .usage-records-page button:last-child');
    assert.deepEqual(await recordTimes(), oldSamples.slice(0,3).reverse().map(row => iso(row[0])));
    assert.equal(await evaluate(`document.querySelector(${JSON.stringify(panel + ' .usage-records-page button:last-child')}).disabled`), true);
    await click(panel + ' .usage-records-page button:first-child');
    assert.deepEqual(await recordTimes(), oldSamples.slice(-12).reverse().map(row => iso(row[0])));

    await evaluate("usageFixture.immediate.add('demo-k3:day')");
    await selectRange('day');
    await waitForReading('97.25%', '24h samples can also be selected normally');
    assert.equal(await evaluate(`document.querySelector(${JSON.stringify(stamp)}).dateTime`), iso(daySamples[0][0]));

    await click('#b-home');
    await openBoard('demo-k1');
    await waitForReading('44.5%', 'second board shows its own live samples');
    await selectRange('day');
    await pending('demo-k1', 'day');
    await click('#b-home');
    await openBoard('demo-k3');
    await selectMetric('X100');
    await waitForReading('88.25%', 'reopened first board resets to its live samples');
    await release('demo-k1', 'day');
    await paint();
    assert.equal(await evaluate("document.querySelector('#d-key').textContent"), 'SN DEMO-002');
    assert.equal(await read(reading), '88.25%', 'a response for another board must not paint');
    const requests = await evaluate('usageFixture.requests');
    assert.deepEqual(requests[0], {key:'demo-k3', serial:'DEMO-002', range:'day', method:'GET'});
    assert.deepEqual(requests[1], {key:'demo-k3', serial:'DEMO-002', range:'week', method:'GET'});
    assert.deepEqual(requests.at(-1), {key:'demo-k1', serial:'DEMO-001', range:'day', method:'GET'});
  } finally {
    await evaluate(`(() => {
      window.fetch = usageFixture.original;
      for (const request of usageFixture.pending) request.release();
      delete window.usageFixture;
      if (!document.querySelector('#d-records').hidden) {
        document.querySelector('#b-records').click();
        document.querySelector('#b-records-close').click();
      }
      document.querySelector('#b-home').click();
    })()`);
  }
  console.log('ok - device usage history ranges, CPU models, sample hover and keyboard, pagination and stale responses');
};
