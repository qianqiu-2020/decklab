'use strict';
const assert = require('node:assert/strict');

module.exports = async function agentModel({evaluate, rpc, until}) {
  const check = '#device-agent-check', retry = '#device-agent-runtime-retry', save = '#device-agent-save';
  const status = '#device-agent-runtime', form = '#device-agent-config-form', key = '#device-agent-key';
  const click = selector => evaluate(`document.querySelector(${JSON.stringify(selector)}).click()`);
  await rpc('Page.addScriptToEvaluateOnNewDocument', {source:`(() => {
    const original = window.fetch;
    const mock = window.modelFixture = {requests:[], replies:[], authorized:true};
    const ready = {available:true,configured:true,url:'https://model.example.test',runtime:'ready',board_commands:true};
    window.fetch = (input, options) => {
      const path = new URL(typeof input === 'string' ? input : input.url, location.origin).pathname;
      if (!path.startsWith('/api/device-agent')) return original(input, options);
      if (!mock.authorized) return Promise.resolve(Response.json({error:'需要主访问凭证'}, {status:403}));
      if (path === '/api/device-agent/chats') return Promise.resolve(Response.json({chats:[],next:''}));
      if (path === '/api/device-agent') return Promise.resolve(Response.json({...ready,available:false,runtime:'docker-missing'}));
      mock.requests.push({path, data:JSON.parse(options.body)});
      return new Promise(resolve => mock.replies.push((status=200) => {
        const data = status === 200 ? path.endsWith('/check') ? {answer:'模型样图检查通过'} : ready
          : {error:status === 403 ? '需要主访问凭证' : '模拟模型检查失败'};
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
  await evaluate('modelFixture.replies.shift()()');
  await until(() => evaluate(`document.querySelector('${key}').value === '' &&
    !document.querySelector('#device-agent-config').open`), 'saving clears the credential');
  await evaluate('document.querySelector("#device-agent-config").open = true');
  await click(check);
  await evaluate('modelFixture.replies.shift()(403)');
  await until(() => evaluate('document.querySelector("#device-agent-restricted").checkVisibility()'), 'expired authorization hides settings');
  assert.equal(await evaluate(`document.querySelector('${key}') === null`), true);
  return {preparation_and_save_serialized:true, model_check_retry:true, saved_key_cleared:true, denied_form_unmounted:true};
};
