'use strict';
// Compare the archived boots served by the demo, then exercise delayed and boundary responses.
const assert = require('node:assert/strict');

module.exports = async function bootCompare({evaluate, rpc, until}) {
  const dialog = '#boot-compare-dialog';
  const runButton = '#bc-run';
  const leftBoot = '#bc-left-boot';
  const rightBoot = '#bc-right-boot';
  const diff = '#bc-diff';
  const leftDevice = '#bc-left-device';
  const rightDevice = '#bc-right-device';
  const rightClue = '#bc-clues .bc-clue-text';
  const click = selector => evaluate(`document.querySelector(${JSON.stringify(selector)}).click()`);
  const text = selector => evaluate(`document.querySelector(${JSON.stringify(selector)})?.textContent`);
  const value = selector => evaluate(`document.querySelector(${JSON.stringify(selector)}).value`);
  const waitText = (selector, expected, label) => until(async () => (await text(selector))?.includes(expected), label);
  const choose = (selector, choice) => evaluate(`(() => {
    const field = document.querySelector(${JSON.stringify(selector)});
    field.value = ${JSON.stringify(choice)};
    field.dispatchEvent(new Event('change', {bubbles:true}));
  })()`);
  const bootOptions = selector => evaluate(`Array.from(document.querySelector(${JSON.stringify(selector)}).options, option => option.value)`);
  const listed = () => until(() => evaluate(`document.querySelector('${dialog}').open &&
    document.querySelector('${leftBoot}').options.length === 2 && document.querySelector('${rightBoot}').options.length === 2`),
  'both recorded boots are listed');
  const compare = mode => evaluate(`(() => {
    bootCompareFixture.mode = ${JSON.stringify(mode || '')};
    document.querySelector('${runButton}').click();
  })()`);
  const pending = () => until(() => evaluate('bootCompareFixture.pending.length === 1'), 'comparison request is awaiting its reply');
  const release = () => evaluate('bootCompareFixture.pending.shift()()');
  const paint = () => evaluate('new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(() => resolve(true))))');
  const width = mode => ({width:mode === 'phone' ? 390 : 1440, height:mode === 'phone' ? 844 : 960, deviceScaleFactor:1, mobile:mode === 'phone'});
  const mobileLine = 'fixture timeout <' + 'long-cell-content-'.repeat(30) + '> & readonly';

  await evaluate(`(() => {
    const original = window.fetch;
    const fixture = window.bootCompareFixture = {original, requests:[], pending:[], boots:{}, signal:null};
    const empty = {counts:{added:0,removed:0,changed:0},clues:[],rows:[],truncated:false};
    const resultWith = (line, truncated) => ({counts:{added:truncated ? 1600 : 1,removed:0,changed:0},
      clues:[{line:9,text:line}], rows:[{type:'insert',left_no:null,left:'',right_no:9,right:line}],truncated});
    window.fetch = async (input, options) => {
      const url = new URL(typeof input === 'string' ? input : input.url, location.origin);
      if (url.pathname === '/api/logs') {
        const key = url.searchParams.get('key');
        if (key === fixture.emptyBoard) return Response.json({boots:[],files:[]});
        const response = await original(input, options);
        const records = await response.clone().json();
        fixture.boots[key] = records.boots || [];
        return response;
      }
      if (url.pathname !== '/api/boot-compare') return original(input, options);
      fixture.requests.push(Object.fromEntries(url.searchParams));
      const mode = fixture.mode;
      fixture.mode = '';
      if (mode === 'hold') {
        fixture.signal = options.signal;
        return new Promise(resolve => fixture.pending.push(() =>
          resolve(Response.json(resultWith('discard this stale boot comparison', false)))));
      }
      if (mode === 'error') return Response.json({error:'fixture comparison unavailable'}, {status:404});
      if (mode === 'empty') return Response.json(empty);
      if (mode === 'truncated') return Response.json(resultWith(${JSON.stringify(mobileLine)}, true));
      const response = await original(input, options);
      fixture.realResult = await response.clone().json();
      return response;
    };
  })()`);

  try {
    await click('#grid > .dev[data-key="demo-k3"]');
    await click('#b-boot-compare');
    await listed();
    assert.deepEqual([await value(leftDevice), await value(rightDevice)], ['demo-k3','demo-k3']);
    assert.deepEqual((await bootOptions(leftDevice)).sort(), ['demo-k1','demo-k3','demo-offline']);
    assert.deepEqual((await bootOptions(rightDevice)).sort(), ['demo-k1','demo-k3','demo-offline']);
    const [latest, older] = await evaluate('bootCompareFixture.boots["demo-k3"].map(boot => boot.id)');
    assert.deepEqual([await value(leftBoot), await value(rightBoot)], [older,latest], 'left defaults to the prior boot, right to the newest');

    await choose(leftBoot, latest);
    await compare();
    await waitText('#bc-status','请选择不同的启动记录','reject identical boots on the same board');
    assert.equal(await evaluate('bootCompareFixture.requests.length'), 0);
    await choose(leftBoot, older);
    await compare();
    await waitText('#bc-status','对比完成','same-device archived comparison');
    assert.deepEqual(await evaluate('bootCompareFixture.requests[0]'), {
      left_key:'demo-k3',left_serial:'DEMO-002',left_id:older,right_key:'demo-k3',right_serial:'DEMO-002',right_id:latest,
    });
    assert.match(await text(diff), /Linux version 6\.17\.0-demo.*Linux version 6\.18\.0-demo/s);
    assert.deepEqual(await evaluate(`(() => {
      const rows = [...document.querySelectorAll('${diff} .bc-replace')];
      const kernel = rows.find(row => row.textContent.includes('Linux version'));
      return [...kernel.querySelectorAll('.bc-inline-remove,.bc-inline-add')].map(part => part.textContent);
    })()`), ['7','8']);
    const counts = await evaluate('bootCompareFixture.realResult.counts');
    assert.equal(await text('#bc-summary'), `新增 ${counts.added} 行 · 缺少 ${counts.removed} 行 · 变化 ${counts.changed} 行`);
    assert.equal(await text(rightClue), 'mmc0: timeout');

    await choose(leftDevice, 'demo-k1');
    await until(() => evaluate(`document.querySelector('${leftBoot}').options.length === 2 &&
      bootCompareFixture.boots['demo-k1']?.length === 2`), 'list the other device’s archived boots');
    const k1Latest = await evaluate('bootCompareFixture.boots["demo-k1"][0].id');
    await choose(leftBoot, k1Latest);
    await compare();
    await waitText('#bc-status','对比完成','cross-device archived comparison');
    assert.deepEqual(await evaluate('bootCompareFixture.requests.at(-1)'), {
      left_key:'demo-k1',left_serial:'DEMO-001',left_id:k1Latest,right_key:'demo-k3',right_serial:'DEMO-002',right_id:latest,
    });
    assert.match(await text(diff), /mmc0: initialized.*mmc0: timeout/s);
    assert.equal(await text(rightClue), 'mmc0: timeout');
    assert.equal(await evaluate(`document.querySelectorAll('${diff} a,${diff} button').length`), 0, 'comparison rows are read-only text');

    await compare('hold');
    await pending();
    await evaluate('bootCompareFixture.emptyBoard = "demo-offline"');
    await choose(rightDevice, 'demo-offline');
    await waitText('#bc-status','该设备暂无可识别的启动记录','empty boot archive on the newly selected device');
    assert.deepEqual(await bootOptions(rightBoot), []);
    await release();
    await paint();
    assert.ok(await evaluate(`document.querySelector('#bc-results').hidden`));
    assert.doesNotMatch(await text('#bc-clues'), /discard this stale boot comparison/);
    assert.match(await text('#bc-status'), /该设备暂无可识别的启动记录/);

    await choose(rightDevice, 'demo-k3');
    await listed();
    await compare('hold');
    await pending();
    await rpc('Input.dispatchKeyEvent', {type:'keyDown',key:'Escape',code:'Escape',windowsVirtualKeyCode:27});
    await rpc('Input.dispatchKeyEvent', {type:'keyUp',key:'Escape',code:'Escape',windowsVirtualKeyCode:27});
    await until(() => evaluate(`!document.querySelector('${dialog}').open`), 'Escape closes the modal while a comparison is pending');
    await until(() => evaluate('bootCompareFixture.signal.aborted'), 'closing cancels the comparison request');
    await click('#b-boot-compare');
    await listed();
    assert.deepEqual([await value(leftDevice), await value(rightDevice), await value(leftBoot), await value(rightBoot)],
      ['demo-k3','demo-k3',older,latest]);
    await release();
    await paint();
    assert.ok(await evaluate(`document.querySelector('#bc-results').hidden`));
    assert.doesNotMatch(await text('#bc-clues'), /discard this stale boot comparison/);

    await compare('error');
    await waitText('#bc-status','fixture comparison unavailable','display a failed lookup without painting a result');
    assert.ok(await evaluate(`document.querySelector('#bc-results').hidden && !document.querySelector('${runButton}').disabled`));
    await compare('empty');
    await waitText(diff,'两次启动的日志内容一致','no semantic changes after normalization');
    assert.equal(await text('#bc-summary'), '新增 0 行 · 缺少 0 行 · 变化 0 行');
    assert.match(await text('#bc-clues'), /未发现新增的错误或超时关键词/);

    await rpc('Emulation.setDeviceMetricsOverride', width('phone'));
    await compare('truncated');
    await waitText('#bc-summary','仅显示前 1500 行','show the backend truncation notice');
    assert.equal(await text(rightClue), mobileLine);
    assert.match(await text('#bc-clues'), /第 9 行/);
    assert.deepEqual(await evaluate(`Array.from(document.querySelectorAll('${diff} .bc-line-no'), node => node.textContent)`), ['', '9']);
    assert.ok(await evaluate(`(() => {
      const modal = document.querySelector('${dialog}').getBoundingClientRect();
      const [baseline,target] = [...document.querySelectorAll('.bc-pickers > div')].map(card => card.getBoundingClientRect());
      const cell = document.querySelector('${diff} .bc-cell:last-child .bc-content');
      cell.scrollLeft = 100;
      return modal.left >= 0 && modal.right <= innerWidth && target.top >= baseline.bottom &&
        Math.abs(baseline.width - target.width) < 2 && cell.getBoundingClientRect().right <= modal.right && cell.scrollLeft > 0;
    })()`), 'mobile pickers stack and long diff text scrolls inside its cell');
  } finally {
    await rpc('Emulation.setDeviceMetricsOverride', width('desktop'));
    await evaluate(`(() => {
      const fixture = bootCompareFixture;
      if (document.querySelector('${dialog}').open) document.querySelector('#bc-close').click();
      window.fetch = fixture.original;
      for (const release of fixture.pending) release();
      document.querySelector('#b-home').click();
    })()`);
    await rpc('Page.reload');
    await until(() => evaluate(`typeof bootCompareFixture === 'undefined' && document.querySelectorAll('#grid > .dev').length === 3`),
      'restore the demo workbench');
  }
  console.log('ok - archived boot defaults, cross-device diff and clues, delayed responses, empty/truncated data and phone layout');
};
