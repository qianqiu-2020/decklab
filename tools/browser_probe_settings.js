'use strict';

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const delay = ms => new Promise(resolve => setTimeout(resolve, ms));

module.exports = async function probeSettings({evaluate, rpc, out, posts, fixtures, probeSettingsPosts, probeSettingsReplies}) {
  const id = name => "document.getElementById('probe-settings-" + name + "')";
  const mode = id('mode'), command = id('command'), save = id('save'), status = id('status'), dialog = id('dialog');
  const select = key => evaluate(`document.querySelector('[data-key="${key}"]').click()`);
  const open = "document.getElementById('b-probe-settings').click()";
  const close = id('close') + '.click()';
  const setMode = value => evaluate(`${mode}.value = ${JSON.stringify(value)};
    ${mode}.dispatchEvent(new Event('change', {bubbles:true}))`);
  const setDraft = value => evaluate(`${command}.value = ${JSON.stringify(value)};
    ${command}.dispatchEvent(new Event('input', {bubbles:true}))`);
  async function wait(expression, message) {
    for (let i = 0; i < 120; i++) {
      if (await evaluate(expression)) return;
      await delay(50);
    }
    assert.fail(message);
  }
  function defer(method) {
    let reply;
    probeSettingsReplies[method].push(respond => { reply = respond; });
    async function received() {
      for (let i = 0; i < 50 && !reply; i++) await delay(50);
      assert.ok(reply, 'Expected fixture ' + method + ' /api/probe-settings');
    }
    async function respond(result) {
      await received();
      reply(result);
      // A response released by Node may still be in flight to the browser.
      await evaluate("new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)))");
    }
    return Object.assign(respond, {received});
  }
  const board = fixtures.find(device => device.key === 'unprovisioned-demo');
  const connection = board.connection_id;
  const before = probeSettingsPosts.length;
  const writes = () => posts.filter(route => route === '/api/task-start' || route === '/api/session-send').length;
  const initialWrites = writes();
  const literal = '<img src=x onerror="window.probeInjected=true">';
  const draft = "printf '%s\\n' '" + literal + "'\nprintf 'MODEL=K3\\n'";
  const waitReady = () => wait(`${dialog}.open && !${mode}.disabled`, 'probe mode was never made editable');
  const locked = () => evaluate(`${mode}.disabled && ${save}.disabled`);

  await select(board.key);
  const oldGet = defer('GET');
  await evaluate(open);
  assert.ok(await locked());
  assert.equal(await evaluate(mode + '.value'), '');
  assert.equal(await evaluate(mode + '.closest("label").hidden'), true);
  await oldGet.received();
  const currentGet = defer('GET');
  await evaluate(close + '; ' + open); // native close event is queued after reopening.
  await currentGet({result:{mode:'linux', default_command:literal, login_os_family:'buildroot', console_login_source:'os'}});
  await waitReady();
  assert.equal(await evaluate(id('default-command') + '.textContent'), literal);
  assert.equal(await evaluate(id('default-command') + ".querySelector('img')"), null);
  assert.match(await evaluate(id('os') + '.textContent'), /Buildroot/);
  assert.match(await evaluate(id('login-policy') + '.textContent'), /工位为该系统配置/);
  fs.writeFileSync(path.join(out, 'ui-probe-login-source.png'), Buffer.from((await rpc('Page.captureScreenshot', {format:'png'})).data, 'base64'));
  await setMode('custom');
  await setDraft(draft);
  await oldGet({result:{mode:'manual', default_command:'retired dialog'}});
  assert.equal(await evaluate(mode + '.value'), 'custom');
  await setMode('manual');
  assert.match(await evaluate(dialog + '.innerText'), /手动点击.*也不会执行/);
  assert.match(await evaluate(id('current') + '.textContent'), /Linux/);
  assert.equal(await evaluate(id('command-field') + '.hidden'), true);
  await setMode('linux');
  assert.equal(await evaluate(id('default') + '.hidden'), false);
  await setMode('custom');
  assert.equal(await evaluate(command + '.value'), draft, 'custom draft survives other modes');
  await setDraft(' \n');
  assert.equal(await evaluate(save + '.disabled'), true);
  await setDraft(draft);
  assert.equal(await evaluate('window.probeInjected === undefined'), true);
  assert.equal(await evaluate(save + '.disabled'), false);
  const pendingSave = defer('POST');
  await evaluate(save + '.click(); ' + save + '.click()');
  assert.ok(await locked());
  await pendingSave();
  await wait(status + '.textContent.includes("已保存")', 'save receipt missing');
  assert.equal(probeSettingsPosts.length, before + 1);
  assert.deepEqual(probeSettingsPosts.at(-1), {
    payload:{key:board.key, connection_id:connection, mode:'custom', command:draft},
    clientId:await evaluate('DeckLabUI.clientId'),
  });
  assert.equal(writes(), initialWrites, 'saving settings must not run a task or enter a shell command');
  fs.writeFileSync(path.join(out, 'ui-probe-settings.png'), Buffer.from((await rpc('Page.captureScreenshot', {format:'png'})).data, 'base64'));

  await evaluate(`window.retiredProbeControls = [${id('close')}, ${command}, ${save}]; ${close}`);
  const replaced = fixtures.find(device => device.key === 'milkv2');
  const previousConnection = replaced.connection_id;
  await select(replaced.key);
  await evaluate(open);
  await waitReady();
  await setMode('custom');
  await setDraft('second board draft');
  await evaluate(`const [retiredClose, retiredInput, retiredSave] = window.retiredProbeControls;
    retiredInput.value = 'retired draft';
    retiredInput.dispatchEvent(new Event('input', {bubbles:true}));
    retiredSave.click(); retiredClose.click(); delete window.retiredProbeControls;`);
  assert.equal(await evaluate(dialog + '.open'), true, 'retired controls cannot close the current board dialog');
  assert.equal(await evaluate(command + '.value'), 'second board draft');
  assert.equal(probeSettingsPosts.length, before + 1);
  const staleSave = defer('POST');
  await setDraft('old connection draft');
  await evaluate(save + '.click()');
  await staleSave.received();
  replaced.connection_id = previousConnection + '-replacement';
  await wait('!' + dialog + '.open', 'same USB port reconnect must close the retired dialog');
  await select(board.key);
  await select(replaced.key);
  await evaluate(open);
  await waitReady();
  await setMode('custom');
  await setDraft('new connection draft');
  await staleSave({status:409, result:{error:'retired connection'}});
  assert.equal(await evaluate(command + '.value'), 'new connection draft');
  assert.equal(await evaluate(status + '.textContent'), '');

  const deniedSave = defer('POST');
  await evaluate(save + '.click()');
  await deniedSave({status:403, result:{error:'Saving denied by fixture'}});
  await wait(status + '.textContent.includes("Saving denied by fixture")', 'save permission failure not shown');
  assert.equal(await evaluate(command + '.value'), 'new connection draft');
  assert.equal(await evaluate(save + '.disabled'), false, 'failed save preserves the draft for an explicit retry');
  assert.equal(probeSettingsPosts.length, before + 3);
  await evaluate(close);
  const deniedGet = defer('GET');
  await evaluate(open);
  await deniedGet({status:403, result:{error:literal}});
  await wait(status + '.textContent === ' + JSON.stringify(literal), 'server error must render literally');
  assert.equal(await evaluate(status + ".querySelector('img')"), null);
  assert.ok(await locked());
  const deniedCount = probeSettingsPosts.length;
  await evaluate(save + '.click()');
  assert.equal(probeSettingsPosts.length, deniedCount);
  assert.equal(writes(), initialWrites);

  await evaluate(close);
  replaced.connection_id = previousConnection;
  await select(board.key);
};
