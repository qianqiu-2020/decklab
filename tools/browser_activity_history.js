'use strict';

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

function page(params) {
  const all = Array.from({length:23}, (_, i) => ({
    sid:i === 0 ? 'ssh123abc' : i === 1 ? 'ssh456def' : (i % 2 ? 'ssh' : 'adb') + i,
    title:params.get('key') + ' session ' + i,
    started:1700000000 - i, status:i === 0 ? 'active' : 'closed', actor:'test-agent'
  }));
  const kind = params.get('session_kind');
  const sessions = all.filter(row => !kind || row.sid.startsWith(kind));
  const events = Array.from({length:19}, (_, i) => ({action:'identified', ts:1700000000 - i, detail:'event ' + i}));
  const limit = Number(params.get('limit'));
  const rows = (entries, key) => {const start = Number(params.get(key)); return entries.slice(start, start + limit);};
  return {sessions:rows(sessions, 'session_offset'), session_total:sessions.length,
    events:rows(events, 'event_offset'), event_total:events.length};
}

async function run({evaluate, rpc, out, posts}) {
  const id = name => 'document.getElementById(' + JSON.stringify(name) + ')';
  const click = name => evaluate(id(name) + '.click()');
  async function wait(expression) {
    for (let i = 0; i < 100; i++) {
      if (await evaluate(expression)) return;
      await new Promise(resolve => setTimeout(resolve, 40));
    }
    assert.fail(expression);
  }
  async function expectPage(prefix, position, total) {
    await wait(id(prefix + '-page') + '.textContent === ' + JSON.stringify(
      '第 ' + position + ' / ' + Math.ceil(total / 10) + ' 页 · ' + total + ' 条'));
  }
  async function filter(value) {
    await evaluate(`(() => {const select=${id('activity-kind')}; select.value=${JSON.stringify(value)};
      select.dispatchEvent(new Event('change',{bubbles:true}));})()`);
  }

  await evaluate('document.querySelector(\'[data-key="milkv2"]\').click()');
  await click('b-records');
  await click('record-tab-sessions');
  await expectPage('activity', 1, 23);
  assert.ok(await evaluate(id('activity-prev') + '.disabled'));
  await wait('!' + id('activity-next') + '.disabled');
  await click('activity-next');
  await wait(id('d-activity') + '.firstElementChild?.textContent.includes("session 10")');
  await expectPage('activity', 2, 23);

  await click('record-tab-events');
  await expectPage('event', 1, 19);
  await wait('!' + id('event-next') + '.disabled');
  await click('event-next');
  await wait(id('d-events') + '.firstElementChild?.textContent.includes("event 10")');
  await expectPage('event', 2, 19);
  assert.ok(await evaluate(id('event-next') + '.disabled'));
  await click('record-tab-sessions');
  await expectPage('activity', 2, 23);

  await filter('adb');
  await expectPage('activity', 1, 11);
  await expectPage('event', 2, 19);
  assert.ok(await evaluate('[...document.querySelectorAll("#d-activity .activity-main > code")].every(el=>el.textContent.startsWith("ADB"))'));
  await wait('!' + id('activity-next') + '.disabled');
  await click('activity-next');
  await wait(id('d-activity') + '.firstElementChild?.textContent.includes("session 22")');
  assert.equal(await evaluate(id('d-activity') + '.children.length'), 1);
  await filter('ssh');
  await expectPage('activity', 1, 12);
  await evaluate('document.querySelectorAll("#d-activity .activity-row > button")[1].click()');
  const days = '#d-activity .activity-files button';
  await wait(`document.querySelectorAll('${days}').length === 2`);
  assert.deepEqual(await evaluate(`[...document.querySelectorAll('${days}')].map(node=>node.textContent)`),
    ['2026-09-21', '2026-09-19']);
  assert.ok(await evaluate(`document.activeElement === document.querySelector('${days}')`));
  fs.writeFileSync(path.join(out, 'ui-activity-history.png'),
    Buffer.from((await rpc('Page.captureScreenshot', {format:'png'})).data, 'base64'));
  await evaluate(`document.querySelectorAll('${days}')[1].click()`);
  await wait(id('d-tabs') + '.textContent.includes("2026-09-19")');
  assert.ok(await evaluate(id('b-send') + '.disabled'));

  await evaluate('document.querySelector(\'[data-key="musepi2"]\').click()');
  await wait(id('d-activity') + '.firstElementChild?.textContent.includes("musepi2 session 0")');
  await expectPage('activity', 1, 12);
  await expectPage('event', 1, 19);
  assert.equal(await evaluate(id('activity-kind') + '.value'), 'ssh');
  await evaluate('document.querySelector("#d-activity .activity-row > button").click()');
  await wait('document.querySelector("#d-tabs .on")?.dataset.kind === "ssh"');
  assert.ok(await evaluate(id('b-send') + '.disabled'));
  assert.deepEqual(posts, [], 'opening log and live history must remain read-only');
}

module.exports = {page, run};
