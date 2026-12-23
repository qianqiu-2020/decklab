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
      if (u.pathname === '/api/task' && f.flash && u.searchParams.get('id') === f.flash.id)
        return Promise.resolve(Response.json({task:f.flash}));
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
        f.finish = (status, lose = false, includeSetting = false) => {
          if (status === 'no-address') {
            f.task = {...task, state:'failed', outcome:'not-issued',
              error:'未读到可用的 IPv4 地址，本次未写入公钥。请检查板上的有线或无线网络。'};
            resolve(Response.json({task:f.task}));
            return;
          }
          const failed = status === 'verification-failed';
          const station = input.ssh_key_action === 'preference';
          f.task = {...task, state:failed ? 'failed' : 'completed', error:failed ? 'fixture verification error' : '',
            result:{ok:!failed, ssh_enable_receipt:{state:'exited', channel:station ? 'station' : 'adb', key_action:input.ssh_key_action,
              ...(station || includeSetting ? {key_auto_restore:input.ssh_key_auto_restore} : {}),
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
  assert.equal(await evaluate('keyFixture.byId("key-auto-restore").checked'), true, 'new keys opt in by default');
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
    request_id:first.request_id, kind:'ssh-enable', ssh_key_action:'install', ssh_user:'tester', ssh_key_fingerprint:'', ssh_key_auto_restore:true});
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
  assert.equal(await evaluate('keyFixture.byId("key-auto-restore").checked'), true, 'a legacy key defaults to automatic restore');
  assert.ok(await evaluate('document.querySelector("#d-tabs").textContent.includes("SSH 设置 · 免密")'));
  assert.equal(await evaluate('keyFixture.requests.length'), 2);
  assert.deepEqual(await evaluate('keyFixture.lookups'), [{serial:board.serial, connection_id:board.connection_id,
    request_id:await evaluate('keyFixture.requests[1].request_id')}], 'lost replies must query the exact original task');
  await capture('ui-ssh-key-ready');
  await rpc('Emulation.setDeviceMetricsOverride', {width:390, height:844, deviceScaleFactor:1, mobile:true});
  await evaluate('DeckLabI18n.setLocale("en")');
  await wait('keyFixture.byId("key-title")?.textContent === "Passwordless SSH"');
  await wait('keyFixture.byId("key-auto-restore").parentElement.textContent.includes("Restore passwordless SSH")');
  assert.ok(await evaluate(`(() => {
    const d = keyFixture.byId('credentials-dialog'), r = d.getBoundingClientRect();
    const c = keyFixture.byId('key-connect').getBoundingClientRect();
    return r.left >= 0 && r.right <= innerWidth && r.top >= 0 && r.bottom <= innerHeight && d.scrollWidth <= d.clientWidth + 1
      && c.top >= r.top && c.bottom <= r.bottom && document.elementFromPoint(c.left + 5, c.top + 5).id === 'ssh-key-connect';
  })()`), 'the key fingerprint and English actions must fit on mobile');
  await capture('ui-ssh-key-mobile-en');
  await rpc('Emulation.setDeviceMetricsOverride',{width:1440,height:1000,deviceScaleFactor:1,mobile:false});
  await evaluate('DeckLabI18n.setLocale("zh-CN");keyFixture.byId("key-auto-restore").click();keyFixture.byId("key-auto-restore").click()');
  const preference = await evaluate('keyFixture.requests.at(-1)');
  assert.deepEqual(preference, {...first, request_id:preference.request_id, ssh_key_action:'preference',
    ssh_key_auto_restore:false, ssh_key_fingerprint:fingerprint});
  assert.notEqual(preference.request_id, first.request_id);
  assert.deepEqual(await evaluate('[keyFixture.requests.length,keyFixture.byId("key-auto-restore").disabled]'),[3,true]);
  board.ssh_settings = {...board.ssh_settings, key_auto_restore:false};
  await evaluate('keyFixture.finish("saved",true)');
  await wait('keyFixture.byId("key-preference-notice")?.textContent.includes("已关闭自动恢复")');
  assert.equal(await evaluate('keyFixture.lookups.at(-1).request_id'), preference.request_id);
  await evaluate('keyFixture.byId("credentials-close").click();keyFixture.openSettings()');
  assert.equal(await evaluate('keyFixture.byId("key-auto-restore").checked'), false);
  // A completed flash can have a failed SSH restore. Preserve both outcomes.
  const restore = {status:'failed', message:'新系统未取得可用的 SSH 地址，请检查网络', channel:'uart', task_id:'flash-restore-fixture'};
  await evaluate('keyFixture.byId("key-auto-restore").click()');
  board.ssh_settings = {...board.ssh_settings, key_auto_restore:true, key_restore:restore,
    saved:false, user:'', key_status:'pending', needs_credentials:true};
  await evaluate('keyFixture.finish("saved")');
  await wait('keyFixture.byId("key-restore")?.textContent.includes("恢复失败")');
  assert.equal(await evaluate('keyFixture.byId("key-state").textContent'), '待验证');
  assert.ok((await evaluate('keyFixture.byId("key-restore").textContent')).includes(restore.message));
  await evaluate('DeckLabI18n.setLocale("en")');
  await wait('keyFixture.byId("key-restore").textContent.includes("Check the network.")');
  await evaluate('DeckLabI18n.setLocale("zh-CN")');
  await capture('ui-ssh-restore-failed');
  const flash = {id:restore.task_id, kind:'flash', state:'completed', result:{write_result:'completed'},
    flash:{ssh_key_restore:restore}, progress:{phase:'restoring-ssh-key', stages:[{phase:'waiting-ssh-restore'}]}};
  await evaluate('keyFixture.flash=' + JSON.stringify(flash) + ';keyFixture.byId("key-restore-task").click()');
  await wait('document.querySelector("#diagnostics-task-name")?.textContent === "刷机"');
  const flashReport = await evaluate('document.querySelector("#diagnostics-dialog").textContent');
  for (const expected of ['写入完成','恢复失败','串口',restore.message,'正在恢复 SSH 免密登录','等待新系统启动后恢复 SSH 免密登录'])
    assert.ok(flashReport.includes(expected), 'missing SSH restore detail: ' + expected);
  await capture('ui-ssh-restore-task');
  await evaluate('document.querySelector("#diagnostics-close").click();keyFixture.openSettings();keyFixture.byId("key-auto-restore").click()');
  assert.equal(await evaluate('keyFixture.requests.at(-1).ssh_key_action'), 'preference', 'a pending key still has a station preference');
  board.ssh_settings = {...board.ssh_settings, key_auto_restore:false};
  await evaluate('keyFixture.finish("saved")');
  await wait('keyFixture.byId("key-preference-notice")?.textContent.includes("已关闭自动恢复")');
  await evaluate('keyFixture.byId("key-install").click()');
  assert.equal(await evaluate('keyFixture.requests.at(-1).ssh_key_auto_restore'), false, 'reconfiguration preserves the opt-out');
  board.ssh_settings = {...board.ssh_settings, saved:true, user:'tester', needs_credentials:false, key_status:'ready', key_restore:undefined};
  await evaluate('keyFixture.finish("verified",false,true)');
  await wait('keyFixture.byId("key-state")?.textContent === "已验证"');
  await evaluate('keyFixture.byId("key-auto-restore").click();keyFixture.finish("saved")');
  await wait('keyFixture.byId("key-state")?.textContent === "结果待核对"');
  assert.deepEqual(await evaluate('[keyFixture.byId("key-auto-restore").disabled,keyFixture.byId("key-auto-restore").checked]'),
    [true,false], 'a saved receipt cannot overrule unchanged station metadata');
  await evaluate('keyFixture.byId("credentials-close").click();keyFixture.openSettings();keyFixture.byId("key-connect").click()');
  await wait('keyFixture.byId("key-status")?.textContent === "fixture key refused"');
  const [connection] = await evaluate('keyFixture.opens');
  assert.ok(!Object.hasOwn(connection, 'ssh_user') && !Object.hasOwn(connection, 'ssh_password'));
  await evaluate('keyFixture.byId("key-auto-restore").click()');
  board.ssh_settings = {...board.ssh_settings, key_auto_restore:true};
  await evaluate('keyFixture.finish("saved")');
  await wait('keyFixture.byId("key-preference-notice")?.textContent.includes("已开启")');
  assert.equal(await evaluate('keyFixture.byId("key-status").textContent'), 'fixture key refused',
    'a preference-only receipt must not clear a failed SSH login');
  const beforeRemoval = await evaluate('keyFixture.requests.length');
  await evaluate('keyFixture.byId("key-remove").click();keyFixture.byId("key-cancel").click();keyFixture.byId("key-remove").click()');
  assert.equal(await evaluate('keyFixture.requests.length'), beforeRemoval);
  await evaluate('keyFixture.byId("key-confirm").click()');
  const removal = await evaluate('keyFixture.requests.at(-1)');
  assert.equal(removal.ssh_key_action, 'remove');
  assert.equal(removal.ssh_key_fingerprint, fingerprint);
  assert.ok(!Object.hasOwn(removal, 'ssh_key_auto_restore'));
  board.ssh_settings = original;
  await evaluate('keyFixture.finish("removed")');
  await wait('keyFixture.byId("key-status")?.textContent === "已移除此工位的公钥。"');
  await evaluate('keyFixture.byId("key-install").click()');
  assert.ok(await evaluate('keyFixture.byId("key-status").textContent.includes("核对当前 IP")'));
  await evaluate('keyFixture.finish("no-address")');
  await wait('keyFixture.byId("key-status")?.textContent.includes("本次未写入公钥")');
  assert.deepEqual(await evaluate('[keyFixture.byId("key-state").textContent,keyFixture.byId("key-install").disabled,!!keyFixture.byId("key-tasks"),keyFixture.requests.length]'),
    ['未配置',false,true,beforeRemoval + 2], 'a failed address preflight must not claim a write or resubmit');
  await capture('ui-ssh-key-no-address');
  await evaluate('keyFixture.byId("key-auto-restore").click();keyFixture.byId("key-install").click();keyFixture.finish("removed")');
  assert.equal(await evaluate('keyFixture.requests.at(-1).ssh_key_auto_restore'), false, 'first setup can opt out before writing');
  await wait('keyFixture.byId("key-state")?.textContent === "结果待核对"');
  assert.deepEqual(await evaluate('[keyFixture.byId("key-install").disabled, !!keyFixture.byId("key-tasks"), keyFixture.requests.length]'),
    [true,true,beforeRemoval + 3], 'a mismatched receipt cannot enable another write or claim success');
  await evaluate('keyFixture.byId("credentials-close").click();keyFixture.openSettings()');
  board.ssh_settings = beforeKey;
  await evaluate(`keyFixture.byId('key-install').click();
    document.querySelector('[data-key="milkv"]').click();
    keyFixture.finish('verified');`);
  await evaluate('new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)))');
  assert.deepEqual(await evaluate('[keyFixture.requests.length,keyFixture.opens.length,keyFixture.byId("credentials-dialog").open]'),
    [beforeRemoval + 4,1,false], 'a late key task cannot open a terminal or a prompt on another board');
  await evaluate('window.fetch = keyFixture.previous; delete window.keyFixture');
};
