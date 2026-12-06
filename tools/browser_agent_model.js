'use strict';
const assert = require('node:assert/strict');

module.exports = async function agentModel({evaluate, rpc, until}) {
  const check = '#device-agent-check', retry = '#device-agent-runtime-retry', save = '#device-agent-save';
  const status = '#device-agent-runtime', form = '#device-agent-config-form', key = '#device-agent-key';
  const url = '#device-agent-url', origin = 'https://model.example.test';
  const click = selector => evaluate(`document.querySelector(${JSON.stringify(selector)}).click()`);
  await rpc('Page.addScriptToEvaluateOnNewDocument', {source:`(() => {
    const original = window.fetch;
    const mock = window.modelFixture = {requests:[], replies:[], authorized:true, available:false, revision:'1'.repeat(32),
      url:'https://model.example.test/v1/chat/completions'};
    const ready = () => ({available:true,configured:true,url:mock.url,runtime:'ready',board_commands:true,
      model_url_guard:true,config_revision:mock.revision});
    window.fetch = (input, options) => {
      const path = new URL(typeof input === 'string' ? input : input.url, location.origin).pathname;
      if (!path.startsWith('/api/device-agent')) return original(input, options);
      if (!mock.authorized) return Promise.resolve(Response.json({error:'需要主访问凭证'}, {status:403}));
      if (path === '/api/device-agent/chats') return Promise.resolve(Response.json({chats:[],next:''}));
      if (path === '/api/device-agent')
        return Promise.resolve(Response.json(mock.available ? ready() : {...ready(),available:false,runtime:'docker-missing'}));
      const request = JSON.parse(options.body);
      mock.requests.push({path, data:request});
      return new Promise((resolve, reject) => mock.replies.push((status=200, loseReply=false) => {
        if (status === 200 && path.endsWith('/runtime')) mock.available = true;
        if (status === 200 && path.endsWith('/config')) {
          if (request.expected_url !== mock.url || request.expected_revision !== mock.revision) status = 409;
          else {
            mock.url = request.url;
            mock.revision = request.request_id;
            if (loseReply) return reject(new TypeError('fixture disconnected'));
          }
        }
        const data = status === 200 ? path.endsWith('/check') ? {answer:'模型样图检查通过'} : ready()
          : {error:status === 403 ? '需要主访问凭证' : status === 409 ? '模型地址已变化，请核对当前地址后再保存' : '模拟模型检查失败'};
        resolve(Response.json(data, {status}));
      }));
    };
  })()`});
  await rpc('Page.reload');
  await until(() => evaluate('document.querySelector("#b-device-agent")?.hidden === false'), 'assistant available');
  await click('#b-device-agent');
  await until(() => evaluate(`document.querySelector('${retry}')?.checkVisibility() &&
    document.querySelector('${status}').textContent.includes('安装 Docker')`), 'missing runtime prompt');
  await click(retry);
  assert.ok(await evaluate(`document.querySelector('${retry}').disabled && document.querySelector('${save}').disabled`));
  await evaluate(`document.querySelector('${form}').requestSubmit(); document.querySelector('${retry}').click()`);
  assert.equal(await evaluate('modelFixture.requests.length'), 1, 'one mutation runs while the runtime request is pending');
  await evaluate('modelFixture.replies.shift()()');
  await until(() => evaluate(`!document.querySelector('${check}').disabled`), 'runtime ready for model check');
  await click(check);
  await evaluate('modelFixture.replies.shift()(502)');
  await until(() => evaluate(`!document.querySelector('${check}').disabled &&
    document.querySelector('${status}').textContent.includes('模拟模型检查失败')`), 'failed model check can be retried');
  await click(check);
  await evaluate('modelFixture.replies.shift()()');
  await until(() => evaluate(`document.querySelector('${status}').textContent === '模型样图检查通过'`), 'model check result');
  await evaluate(`document.querySelector('${key}').value='fixture-model-credential';document.querySelector('${form}').requestSubmit()`);
  assert.equal(await evaluate('modelFixture.requests.at(-1).data.key === "fixture-model-credential"'), true);
  const keySaveCount = await evaluate('modelFixture.requests.length');
  await evaluate('modelFixture.replies.shift()(200, true)');
  await until(() => evaluate(`document.querySelector('${key}').value === '' &&
    !document.querySelector('#device-agent-config').open`), 'original key save is confirmed after losing its response');
  assert.equal(await evaluate('modelFixture.requests.length'), keySaveCount, 'readback does not repeat the key change');
  await evaluate(`(() => {
    document.querySelector('#device-agent-config').open = true;
    const field = document.querySelector('${url}');
    field.value = '${origin}/v3/chat/completions';
    field.dispatchEvent(new Event('input', {bubbles:true}));
    modelFixture.url = '${origin}/v2/chat/completions';
    document.querySelector('${form}').requestSubmit();
  })()`);
  await until(() => evaluate('modelFixture.replies.length === 1'), 'stale save submitted');
  assert.equal(await evaluate('modelFixture.requests.at(-1).data.expected_url'), origin + '/v1/chat/completions');
  await evaluate('modelFixture.replies.shift()()');
  await until(() => evaluate(`!document.querySelector('${save}').disabled &&
    document.querySelector('${status}').textContent.includes('/v2/chat/completions') &&
    document.querySelector('${url}').value.includes('/v3/chat/completions')`),
  'conflict rereads the saved address and preserves the draft');
  await evaluate(`document.querySelector('${form}').requestSubmit()`);
  await until(() => evaluate('modelFixture.replies.length === 1'), 'reviewed save submitted');
  assert.equal(await evaluate('modelFixture.requests.at(-1).data.expected_url'), origin + '/v2/chat/completions');
  await evaluate('modelFixture.replies.shift()()');
  await until(() => evaluate("modelFixture.url.endsWith('/v3/chat/completions') && !document.querySelector('#device-agent-config').open"),
    'reviewed model endpoint saved');
  await evaluate(`document.querySelector('#device-agent-config').open = true;
    document.querySelector('${key}').value='fixture-stale-key';
    modelFixture.revision='3'.repeat(32);
    document.querySelector('${form}').requestSubmit();`);
  await until(() => evaluate('modelFixture.replies.length === 1'), 'stale key rotation submitted');
  await evaluate('modelFixture.replies.shift()()');
  await until(() => evaluate(`document.querySelector('${status}').textContent.includes('模型地址已变化') &&
    document.querySelector('${key}').value === '' && document.querySelector('#device-agent-config').open`),
    'a same-address key conflict refreshes the settings and clears the stale key');
  await evaluate('document.querySelector("#device-agent-config").open = true');
  await click(check);
  await evaluate('modelFixture.replies.shift()(403)');
  await until(() => evaluate('document.querySelector("#device-agent-restricted").checkVisibility()'), 'expired authorization hides settings');
  assert.equal(await evaluate(`document.querySelector('${key}') === null`), true);
  return {preparation_and_save_serialized:true, model_check_retry:true, lost_key_save_confirmed:true,
    stale_save_preserves_draft:true, stale_key_refused:true, denied_form_unmounted:true};
};
