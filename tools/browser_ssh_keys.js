'use strict';
// The isolated smoke station supplies board inventory. Hold each key task in
// the mock transport so the test can change the observed metadata independently.
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

module.exports = async function checkKeys({evaluate, rpc, out, board, beforeKey}) {
  const wait = async expression => {
    for (let n = 0; n < 60; n++) {
      if (await evaluate(expression)) return;
      await new Promise(resolve => setTimeout(resolve, 50));
    }
    throw new Error('SSH fixture timed out: ' + expression);
  };
  const capture = async name => {
    const shot = await rpc('Page.captureScreenshot', {format:'png'});
    fs.writeFileSync(path.join(out, name + '.png'), Buffer.from(shot.data, 'base64'));
  };
  const fingerprint = 'SHA256:' + 'A'.repeat(43);
  const original = board.ssh_settings;
  await evaluate('(' + ((id, fingerprint) => {
    const byId = name => document.getElementById('ssh-' + name);
    const previous = window.fetch;
    const f = window.keyFixture = {byId, previous, requests:[], lookups:[], opens:[]};
    window.fetch = (url, options) => {
      const u = new URL(url, location.href);
      if (u.pathname === '/api/task' && u.searchParams.has('request_id')) {
        f.lookups.push(Object.fromEntries(u.searchParams));
        return Promise.resolve(Response.json({task:f.task}));
      }
      if (u.pathname === '/api/task' && f.task && u.searchParams.get('id') === f.task.id)
        return Promise.resolve(Response.json({task:f.task}));
      if (u.pathname !== '/api/task-start') return previous(url, options);
      const input = JSON.parse(options.body);
      const task = {id:'key-task-' + f.requests.length, kind:input.kind, request_id:input.request_id,
        targets:[{serial:input.serial, connection_id:input.connection_id}]};
      if (input.kind === 'ssh-connect') {
        f.opens.push(input);
        return Promise.resolve(Response.json({task:{...task, state:'failed', error:'fixture key refused',
          result:{code:'ssh-key-failed', ssh_user:'tester'}}}));
      }
      f.requests.push(input);
      return new Promise((resolve, reject) => {
        f.finish = (status, lose = false) => {
          const failed = status === 'verification-failed';
          f.task = {...task, state:failed ? 'failed' : 'completed', error:failed ? 'fixture verification error' : '',
            result:{ok:!failed, ssh_enable_receipt:{state:'exited', channel:'adb', key_action:input.ssh_key_action,
              key_user:input.ssh_user, key_fingerprint:fingerprint, key_status:status}}};
          if (lose) reject(new TypeError('fixture dropped reply'));
          else resolve(Response.json({task:f.task}));
        };
      });
    };
    f.openSettings = () => [...document.querySelectorAll('#d-tabs button')].find(b => b.textContent.startsWith('SSH 设置')).click();
    f.setUser = user => {
      byId('key-user').value = user;
      byId('key-user').dispatchEvent(new Event('input', {bubbles:true}));
    };
    document.querySelector('[data-key="' + id + '"]').click();
    f.openSettings();
  }) + ')(' + JSON.stringify(board.key) + ',' + JSON.stringify(fingerprint) + ')');
  await wait('keyFixture.byId("key-user")?.value === "root"');
  assert.ok((await evaluate('keyFixture.byId("credentials-target").textContent')).endsWith(' · SN ' + board.serial));
  await capture('ui-ssh-key-setup');
  await evaluate(`keyFixture.setUser('bad user');keyFixture.byId('key-install').click();`);
  assert.deepEqual(await evaluate('[keyFixture.requests.length, document.activeElement.id]'), [0,'ssh-key-user']);
  await evaluate(`keyFixture.setUser('tester');
    keyFixture.byId('credentials-password').value = 'discard-this-fixture-draft';
    keyFixture.byId('key-install').click();
    keyFixture.byId('key-install').click();`);
  const [first] = await evaluate('keyFixture.requests');
  assert.match(first.request_id, /^[0-9a-f]{32}$/);
  assert.deepEqual(first, {key:board.key, serial:board.serial, connection_id:board.connection_id, actor:'web',
    request_id:first.request_id, kind:'ssh-enable', ssh_key_action:'install', ssh_user:'tester', ssh_key_fingerprint:''});
  assert.deepEqual(await evaluate('[keyFixture.requests.length, keyFixture.byId("credentials-password").value, keyFixture.byId("key-install").disabled]'),
    [1,'',true], 'the key task must not send a password or repeat a pending write');
  board.ssh_settings = {...original, key_user:'tester', key_status:'pending', key_fingerprint:fingerprint};
  await evaluate('keyFixture.finish("verification-failed")');
  await wait('keyFixture.byId("key-state")?.textContent === "待验证"');
  assert.deepEqual(await evaluate('[keyFixture.byId("key-status").textContent, keyFixture.byId("key-user").readOnly, keyFixture.byId("key-connect")]'),
    ['fixture verification error',true,null], 'writing the public key alone cannot mark sign-in verified');
  assert.ok(await evaluate('document.querySelector("#d-tabs").textContent.includes("SSH 设置 · 待验证")'));
  await evaluate('keyFixture.byId("key-tasks").click()');
  await wait('document.querySelector("#diagnostics-task-name")?.textContent === "配置 SSH 免密登录"');
  const details = await evaluate('document.querySelector("#diagnostics-dialog").textContent');
  for (const expected of ['fixture verification error','登录验证失败','tester',fingerprint,'USB ADB'])
    assert.ok(details.includes(expected), 'missing key task detail: ' + expected);
  await evaluate('document.querySelector("#diagnostics-close").click();keyFixture.openSettings()');
  await evaluate('keyFixture.byId("key-install").click()');
  assert.equal(await evaluate('keyFixture.requests[1].ssh_key_fingerprint'), fingerprint);
  board.ssh_settings = {...board.ssh_settings, saved:true, user:'tester', needs_credentials:false, key_status:'ready'};
  await evaluate('keyFixture.finish("verified", true)');
  await wait('keyFixture.byId("key-state")?.textContent === "已验证"');
  assert.ok(await evaluate('document.querySelector("#d-tabs").textContent.includes("SSH 设置 · 免密")'));
  assert.equal(await evaluate('keyFixture.requests.length'), 2);
  assert.deepEqual(await evaluate('keyFixture.lookups'), [{serial:board.serial, connection_id:board.connection_id,
    request_id:await evaluate('keyFixture.requests[1].request_id')}], 'lost replies must query the exact original task');
  await capture('ui-ssh-key-ready');
  await rpc('Emulation.setDeviceMetricsOverride', {width:390, height:844, deviceScaleFactor:1, mobile:true});
  await evaluate('DeckLabI18n.setLocale("en")');
  await wait('keyFixture.byId("key-title")?.textContent === "Passwordless SSH"');
  assert.ok(await evaluate(`(() => {
    const d = keyFixture.byId('credentials-dialog'), r = d.getBoundingClientRect();
    const c = keyFixture.byId('key-connect').getBoundingClientRect();
    return r.left >= 0 && r.right <= innerWidth && r.top >= 0 && r.bottom <= innerHeight && d.scrollWidth <= d.clientWidth + 1
      && c.top >= r.top && c.bottom <= r.bottom && document.elementFromPoint(c.left + 5, c.top + 5).id === 'ssh-key-connect';
  })()`), 'the key fingerprint and English actions must fit on mobile');
  await capture('ui-ssh-key-mobile-en');
  await rpc('Emulation.setDeviceMetricsOverride',{width:1440,height:1000,deviceScaleFactor:1,mobile:false});
  await evaluate('DeckLabI18n.setLocale("zh-CN");keyFixture.byId("key-connect").click()');
  await wait('keyFixture.byId("key-status")?.textContent === "fixture key refused"');
  const [connection] = await evaluate('keyFixture.opens');
  assert.ok(!Object.hasOwn(connection, 'ssh_user') && !Object.hasOwn(connection, 'ssh_password'));
  await evaluate('keyFixture.byId("key-remove").click();keyFixture.byId("key-cancel").click();keyFixture.byId("key-remove").click()');
  assert.equal(await evaluate('keyFixture.requests.length'), 2);
  await evaluate('keyFixture.byId("key-confirm").click()');
  const third = await evaluate('keyFixture.requests[2]');
  assert.equal(third.ssh_key_action, 'remove');
  assert.equal(third.ssh_key_fingerprint, fingerprint);
  board.ssh_settings = original;
  await evaluate('keyFixture.finish("removed")');
  await wait('keyFixture.byId("key-status")?.textContent === "已移除此工位的公钥。"');
  await evaluate('keyFixture.byId("key-install").click();keyFixture.finish("removed")');
  await wait('keyFixture.byId("key-state")?.textContent === "结果待核对"');
  assert.deepEqual(await evaluate('[keyFixture.byId("key-install").disabled, !!keyFixture.byId("key-tasks"), keyFixture.requests.length]'),
    [true,true,4], 'a mismatched receipt cannot enable another write or claim success');
  await evaluate('keyFixture.byId("credentials-close").click();keyFixture.openSettings()');
  board.ssh_settings = beforeKey;
  await evaluate(`keyFixture.byId('key-install').click();
    document.querySelector('[data-key="milkv"]').click();
    keyFixture.finish('verified');`);
  await evaluate('new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)))');
  assert.deepEqual(await evaluate('[keyFixture.requests.length,keyFixture.opens.length,keyFixture.byId("credentials-dialog").open]'),
    [5,1,false], 'a late key task cannot open a terminal or a prompt on another board');
  await evaluate('window.fetch = keyFixture.previous; delete window.keyFixture');
};
