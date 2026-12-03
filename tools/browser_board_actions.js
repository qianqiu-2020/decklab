'use strict';

const assert = require('node:assert/strict');

module.exports = async function boardActions({evaluate, rpc, ws, fixtures, posts}) {
  const id = name => 'document.getElementById(' + JSON.stringify(name) + ')';
  const click = name => evaluate(id(name) + '.click()');
  const select = key => evaluate(`document.querySelector('[data-key="${key}"]').click()`);
  async function wait(expression) {
    for (let i = 0; i < 90; i++) {
      if (await evaluate(expression)) return;
      await new Promise(resolve => setTimeout(resolve, 50));
    }
    assert.fail(expression);
  }
  async function dialog(button, accept, text) {
    let timer, listener;
    const opened = new Promise((resolve, reject) => {
      timer = setTimeout(() => reject(new Error('native dialog did not open for ' + button)), 5000);
      listener = event => {
        const msg = JSON.parse(event.data);
        if (msg.method === 'Page.javascriptDialogOpening') resolve(msg.params);
      };
      ws.addEventListener('message', listener);
    });
    try {
      const clicked = click(button);
      const prompt = await opened;
      await rpc('Page.handleJavaScriptDialog', {accept, ...(text ? {promptText:text} : {})});
      await clicked;
      return prompt;
    } finally {
      clearTimeout(timer);
      ws.removeEventListener('message', listener);
    }
  }
  // These three actions terminate in simulated JSON responses. Discovery still uses the loopback fixture.
  await evaluate(`window.boardActions = [];
    const originalFetch = window.fetch;
    window.fetch = function(url, options) {
      if (options?.method === 'POST' && ['/api/label','/api/switch-mode','/api/rescue'].includes(url)) {
        const payload = JSON.parse(options.body);
        return new Promise(resolve => boardActions.push({url, payload,
          reply: data => resolve(new Response(JSON.stringify(data), {headers:{'Content-Type':'application/json'}}))}));
      }
      return originalFetch.call(this, url, options);
    };`);
  const reply = (n, data) => evaluate('boardActions[' + n + '].reply(' + JSON.stringify(data) + ')');
  const pending = fixtures.find(board => !board.serial);
  await select(pending.key);
  const rename = await dialog('d-name', false);
  assert.equal(rename.type, 'prompt');
  assert.ok(rename.message.includes('串口标签'));
  assert.equal(rename.defaultPrompt, pending.label);
  assert.equal(await evaluate('boardActions.length'), 0);
  await dialog('d-name', true, 'fixture-port');
  const submitted = await evaluate('boardActions[0].payload');
  assert.deepEqual([submitted.key, submitted.serial, submitted.connection_id, submitted.label],
    [pending.key, '', pending.connection_id, 'fixture-port']);
  pending.label = 'fixture-port';
  await reply(0, {ok:true,label:pending.label,attachment_label:pending.label,serial:'',device_key:pending.key});
  await wait(id('d-name') + '.textContent === "fixture-port"');
  assert.equal(await evaluate(id('d-key') + '.textContent'), pending.key);

  const known = fixtures.find(board => board.key === 'milkv2');
  await select(known.key);
  const switchQuestion = await dialog('b-switch', false);
  assert.equal(switchQuestion.type, 'confirm');
  assert.ok(switchQuestion.message.includes(known.key + ' · SN ' + known.serial));
  assert.equal(await evaluate('boardActions.length'), 1);
  await dialog('b-switch', true);
  assert.equal(await evaluate('boardActions[1].payload.connection_id'), known.connection_id);
  await reply(1, {ok:false,error:'fixture busy'});
  await wait(id('d-status') + '.textContent.includes("fixture busy")');
  await evaluate('document.querySelector(\'[popovertarget="device-menu"]\').click()');
  await click('b-rescue'); await click('b-rescue');
  assert.equal(await evaluate('boardActions.length'), 3);
  assert.deepEqual(await evaluate('[boardActions[2].payload.key,boardActions[2].payload.connection_id,boardActions[2].payload.mode]'),
    [known.key, known.connection_id, 'rebind']);
  await reply(2, {ok:true,recovered:false,note:'fixture completed'});
  await wait(id('d-status') + '.textContent.includes("尚未确认采集恢复")');
  assert.equal(await evaluate(id('b-rescue') + '.disabled'), false);

  await click('b-rescue'); await select('musepi2');
  await reply(3, {ok:true,recovered:true,note:'old device',hint:'retired hint'});
  assert.ok(!await evaluate(id('d-status') + '.textContent.includes("old device")'));
  assert.equal(await evaluate(id('d-name') + '.textContent'), 'musepi2');
  assert.equal(await evaluate(id('d-hint') + '.hidden'), true);
  assert.deepEqual(posts, [], 'no board mutation reaches any station');
};
