'use strict';
// Real Chromium against the browser smoke server's simulated SSH accounts and terminals.
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const delay = ms => new Promise(resolve => setTimeout(resolve, ms));

module.exports = async function runSshChecks({evaluate, rpc, address, out, posts, fixtures, sshConnectPosts, sshAuthentications}) {
  await evaluate('Array.from(document.querySelectorAll("#d-tabs button")).find(button=>button.textContent.includes("+ SSH")).click()');
  for(let n=0;n<30 && !await evaluate('document.querySelector("#ssh-credentials-dialog").open');n++)await delay(50);
  assert.equal(await evaluate('document.querySelector("#ssh-credentials-dialog").open'),true);
  assert.equal(await evaluate('document.querySelector("#ssh-credentials-user").value'),'root');
  assert.equal(await evaluate('document.querySelector("#ssh-key-setup") === null'),true,'pending ports cannot configure SSH keys');
  assert.equal(await evaluate('document.querySelector("#ssh-credentials-password").type'),'password');
  assert.equal(sshConnectPosts.length,1);
  assert.equal(sshConnectPosts[0].connection_id,'test-unprovisioned-demo');
  await evaluate('document.querySelector("#ssh-credentials-target").textContent += " · 浏览器测试夹具，模拟设备"');
  const sshShot=await rpc('Page.captureScreenshot',{format:'png'});
  fs.writeFileSync(path.join(out,'ui-ssh-credentials.png'),Buffer.from(sshShot.data,'base64'));
  await evaluate('(' + (() => {
    const original = window.fetch;
    const fixture = window.sshGuideFixture = {reads:0, signal:null, original};
    window.fetch = (url, options) => {
      if (new URL(url, location.href).pathname !== '/static/root-ssh-policy.sh') return original(url, options);
      fixture.reads++;
      fixture.signal = options.signal;
      return new Promise(resolve => { fixture.finish = () => resolve(new Response('fixture-only delayed policy')); });
    };
    const preview = document.querySelector('#ssh-root-adb');
    preview.click();
    preview.click();
  }) + ')()');
  assert.deepEqual(await evaluate('[sshGuideFixture.reads,document.querySelector("#ssh-root-adb").disabled]'), [1,true]);
  await evaluate('(' + (() => {
    document.querySelector('#ssh-credentials-cancel').click();
    [...document.querySelectorAll('#d-tabs button')].find(button => button.textContent.startsWith('SSH 设置')).click();
    sshGuideFixture.finish();
    window.fetch = sshGuideFixture.original;
  }) + ')()');
  await evaluate('new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)))');
  assert.equal(await evaluate('sshGuideFixture.signal.aborted'), true, 'retiring the prompt cancels its preview');
  assert.equal(await evaluate('document.querySelector("#ssh-root-adb-preview").hidden'), true);
  assert.equal(await evaluate('document.querySelector("#ssh-root-adb-script").textContent'), '', 'the retired prompt cannot supply the new prompt with a preview');
  const attempts = sshConnectPosts.length;
  await evaluate(`document.querySelector('#ssh-credentials-user').value = ' ';
    document.querySelector('#ssh-credentials-password').value = 'local-only-invalid-draft';
    document.querySelector('#ssh-credentials-form').requestSubmit();`);
  assert.deepEqual(await evaluate(`[document.activeElement.id, document.querySelector('#ssh-credentials-status').textContent,
    document.querySelector('#ssh-credentials-password').value, document.querySelector('#ssh-credentials-dialog').open]`),
    ['ssh-credentials-user', '请填写 SSH 用户名', 'local-only-invalid-draft', true]);
  assert.equal(sshConnectPosts.length, attempts, 'invalid username must keep the draft local');
  const serialWrites=posts.filter(route=>route==='/api/session-send').length;
  const policy = 'synthetic preview text ✓\n';
  await evaluate('(' + ((policy) => {
    const original = window.fetch;
    const fixture = window.sshGuideFixture = {attempts:0,original};
    window.fetch = (url, options) => {
      if (new URL(url,location.href).pathname !== '/static/root-ssh-policy.sh') return original(url,options);
      if (++fixture.attempts === 1) return Promise.resolve(new Response('unavailable',{status:503}));
      return Promise.resolve(new Response(policy));
    };
    fixture.password = document.querySelector('#ssh-credentials-password');
    document.querySelector('#ssh-root-guide summary').click();
    document.querySelector('#ssh-root-adb').click();
  }) + ')(' + JSON.stringify(policy) + ')');
  for (let n=0;n<30 && !await evaluate('document.querySelector("#ssh-root-copy-status").textContent.includes("请重试")');n++) await delay(50);
  assert.equal(await evaluate('document.querySelector("#ssh-root-copy-status").textContent'), '无法读取配置命令，请重试。');
  await evaluate('document.querySelector("#ssh-root-adb").click()');
  for (let n=0;n<30 && await evaluate('document.querySelector("#ssh-root-adb-preview").hidden');n++) await delay(50);
  assert.deepEqual(await evaluate('(' + (() => [
    sshGuideFixture.attempts,document.querySelector('#ssh-root-adb-script').textContent,
    document.querySelector('#ssh-credentials-password') === sshGuideFixture.password,sshGuideFixture.password.value,
    document.querySelector('#ssh-root-guide').open]) + ')()'), [2,policy,true,'local-only-invalid-draft',true]);
  const encoded = await evaluate('(' + (() => {
    const execute = document.execCommand;
    document.execCommand = action => {
      const area = [...document.querySelectorAll('textarea')].find(field => field.style.opacity === '0');
      sshGuideFixture.copied = area?.value;
      return action === 'copy';
    };
    try { document.querySelector('#ssh-root-adb-copy').click(); }
    finally { document.execCommand = execute; window.fetch = sshGuideFixture.original; }
    return sshGuideFixture.copied;
  }) + ')()');
  const wrapper = /^printf %s '([^']+)' \| base64 -d \| sh$/.exec(encoded);
  assert.equal(Buffer.from(wrapper?.[1] || '', 'base64').toString('utf8'),policy,'copies the unchanged preview as the original command wrapper');
  assert.equal(await evaluate('document.querySelector("#ssh-root-copy-status").textContent.includes("本板 ADB")'),true);
  assert.equal(posts.filter(route=>route==='/api/session-send').length,serialWrites,'ADB guidance must only preview and copy');

  await evaluate('document.querySelector("#ssh-root-guide").open=true;document.querySelector("#ssh-root-copy-passwd").click()', true);
  assert.ok(await evaluate('document.querySelector("#ssh-root-copy-status").textContent.includes("分步执行")'));
  assert.equal(posts.filter(route=>route==='/api/session-send').length,serialWrites,'root guide must only copy');
  await evaluate(`document.querySelector('#ssh-credentials-user').value='ubuntu';
    document.querySelector('#ssh-credentials-password').value='fixture-draft';
    const line = document.querySelector('#d-in');
    line.value='existing draft';
    line.dispatchEvent(new Event('input', {bubbles:true}));
    document.querySelector('#ssh-root-stage-passwd').click()`);
  assert.equal(await evaluate('document.querySelector("#d-in").value'),'existing draft');
  await evaluate(`const activeLine = document.querySelector('#d-in');
    activeLine.value=''; activeLine.dispatchEvent(new Event('input', {bubbles:true}));
    document.querySelector('#ssh-root-stage-passwd').click()`);
  assert.deepEqual(await evaluate(`[document.activeElement.id, document.querySelector('#d-in').value,
    document.querySelector('#ssh-credentials-password').value,document.querySelector('#ssh-credentials-dialog').matches(':modal')]`),
    ['d-in','sudo passwd root','fixture-draft',false]);
  assert.equal(posts.filter(route=>route==='/api/session-send').length,serialWrites);
  const rootGuideShot=await rpc('Page.captureScreenshot',{format:'png'});
  fs.writeFileSync(path.join(out,'ui-ssh-root-guide.png'),Buffer.from(rootGuideShot.data,'base64'));
  await evaluate('document.querySelector("#ssh-root-guide").open=false;document.querySelector("#ssh-credentials-user").value="ubuntu";document.querySelector("#ssh-credentials-password").value="simulated-password-only";document.querySelector("#ssh-credentials-form").requestSubmit()');
  for(let n=0;n<30 && sshConnectPosts.length<2;n++)await delay(50);
  assert.equal(sshConnectPosts[1].ssh_user,'ubuntu');
  assert.equal(sshConnectPosts[1].ssh_password,'simulated-password-only');
  for(let n=0;n<30 && !await evaluate('document.querySelector("#ssh-credentials-dialog").open');n++)await delay(50);
  assert.equal(await evaluate('document.querySelector("#ssh-credentials-password").value'),'');
  await evaluate('document.querySelector("#ssh-credentials-target").textContent += " · 浏览器测试夹具，模拟设备"');
  await rpc('Emulation.setDeviceMetricsOverride',{width:390,height:844,deviceScaleFactor:1,mobile:true});
  await delay(100);
  assert.ok(await evaluate('(()=>{const r=document.querySelector("#ssh-credentials-dialog").getBoundingClientRect();return r.left>=0&&r.right<=innerWidth;})()'));
  const sshMobileShot=await rpc('Page.captureScreenshot',{format:'png'});
  fs.writeFileSync(path.join(out,'ui-ssh-credentials-mobile.png'),Buffer.from(sshMobileShot.data,'base64'));
  await evaluate('document.querySelector("#ssh-root-guide").open=true');
  assert.ok(await evaluate('(()=>{const d=document.querySelector("#ssh-credentials-dialog");const r=d.getBoundingClientRect();return r.left>=0&&r.right<=innerWidth&&r.top>=0&&r.bottom<=innerHeight&&d.scrollWidth<=d.clientWidth+1;})()'), 'expanded mobile guidance must stay within the viewport without horizontal overflow');
  const rootGuideMobileShot=await rpc('Page.captureScreenshot',{format:'png'});
  fs.writeFileSync(path.join(out,'ui-ssh-root-guide-mobile.png'),Buffer.from(rootGuideMobileShot.data,'base64'));
  await evaluate('document.querySelector("#ssh-credentials-password").value="must-clear";document.querySelector("#ssh-credentials-cancel").click()');
  assert.equal(await evaluate('document.querySelector("#ssh-credentials-password").value'),'');
  // A verified account belongs to the board serial in the server fixture, so a
  // new page can reuse it without receiving or storing the password in JS.
  await rpc('Emulation.setDeviceMetricsOverride',{width:1440,height:1000,deviceScaleFactor:1,mobile:false});
  await evaluate('document.querySelector(\'[data-key="musepi2"]\').click();Array.from(document.querySelectorAll("#d-tabs button")).find(button=>button.textContent.includes("+ SSH")).click()');
  for(let n=0;n<30 && !await evaluate('document.querySelector("#ssh-credentials-dialog").open');n++)await delay(50);
  assert.equal(await evaluate('document.querySelector("#ssh-credentials-dialog").open'),true);
  assert.ok(await evaluate('document.querySelector("#ssh-credentials-intro").textContent.includes("服务端")'));
  await evaluate('document.querySelector("#ssh-credentials-user").value="ubuntu";document.querySelector("#ssh-credentials-password").value="simulated-saved-password-only";document.querySelector("#ssh-credentials-form").requestSubmit()');
  for(let n=0;n<40 && !await evaluate('document.querySelector("#d-status").textContent.includes("192.0.2.42")');n++)await delay(50);
  assert.equal(await evaluate('document.querySelector("#ssh-credentials-dialog").open'),false);
  assert.equal(await evaluate('document.querySelector("#ssh-credentials-password").value'),'');
  const rememberedBoard = fixtures.find(device => device.key === 'musepi2');
  const keyBoard = fixtures.find(device => device.key === 'milkv2');
  const beforeKey = keyBoard.ssh_settings;
  keyBoard.ssh_settings = {saved:false, user:'', os_family:'debian', needs_credentials:true, key_management:true};
  assert.deepEqual(rememberedBoard.ssh_settings,{saved:true,user:'ubuntu'});
  await evaluate('Array.from(document.querySelectorAll("#d-tabs button")).find(button=>button.textContent.startsWith("SSH 设置")).click()');
  assert.equal(await evaluate('document.querySelector("#ssh-key-setup") === null'),true,'credential access does not imply key management');
  assert.equal(await evaluate('document.querySelector("#ssh-credentials-user").value'),'ubuntu');
  assert.equal(await evaluate('document.querySelector("#ssh-credentials-password").value'),'');
  assert.ok(await evaluate('document.querySelector("#ssh-credentials-saved-status").textContent.includes("已保存")'));
  const rememberedShot=await rpc('Page.captureScreenshot',{format:'png'});
  fs.writeFileSync(path.join(out,'ui-ssh-remembered.png'),Buffer.from(rememberedShot.data,'base64'));
  await rpc('Emulation.setDeviceMetricsOverride',{width:390,height:844,deviceScaleFactor:1,mobile:true});
  await delay(100);
  assert.ok(await evaluate('(()=>{const d=document.querySelector("#ssh-credentials-dialog");const r=d.getBoundingClientRect();return r.left>=0&&r.right<=innerWidth&&d.scrollWidth<=d.clientWidth+1;})()'));
  const rememberedMobileShot=await rpc('Page.captureScreenshot',{format:'png'});
  fs.writeFileSync(path.join(out,'ui-ssh-remembered-mobile.png'),Buffer.from(rememberedMobileShot.data,'base64'));
  await evaluate('document.querySelector("#ssh-credentials-cancel").click()');
  await rpc('Emulation.setDeviceMetricsOverride',{width:1440,height:1000,deviceScaleFactor:1,mobile:false});
  await evaluate('window.sshReloadMarker=true');
  await rpc('Page.navigate',{url:address + '/#device=' + rememberedBoard.serial});
  for(let n=0;n<50 && !await evaluate('!window.sshReloadMarker && Array.from(document.querySelectorAll("#d-tabs button")).some(button=>button.textContent.startsWith("SSH 设置"))');n++)await delay(100);
  await evaluate('DeckLabI18n.setLocale("zh-CN");Array.from(document.querySelectorAll("#d-tabs button")).find(button=>button.textContent.startsWith("SSH 设置")).click()');
  assert.equal(await evaluate('document.querySelector("#ssh-credentials-user").value'),'ubuntu','new page must prefill the server-stored account');
  assert.equal(await evaluate('document.querySelector("#ssh-credentials-password").value'),'','new page must never receive the stored password');
  assert.equal(await evaluate('JSON.stringify({local:{...localStorage},session:{...sessionStorage}}).includes("simulated-saved-password-only")'),false);
  assert.equal(await evaluate('fetch("/api/devices").then(response=>response.text()).then(text=>text.includes("simulated-saved-password-only")||text.includes("ssh_password"))'),false);
  // A rejected replacement does not overwrite the remembered account. A fresh
  // settings form uses server metadata instead of the failed retry's username.
  const beforeReplacement = sshConnectPosts.length;
  await evaluate('document.querySelector("#ssh-credentials-user").value="debian";document.querySelector("#ssh-credentials-password").value="rejected-fixture-password";document.querySelector("#ssh-credentials-form").requestSubmit()');
  for(let n=0;n<30 && !await evaluate('document.querySelector("#ssh-credentials-dialog").open');n++)await delay(50);
  assert.equal(sshConnectPosts.length,beforeReplacement+1);
  assert.deepEqual(rememberedBoard.ssh_settings,{saved:true,user:'ubuntu'});
  assert.equal(await evaluate('document.querySelector("#ssh-credentials-password").value'),'');
  await evaluate('document.querySelector("#ssh-credentials-cancel").click();Array.from(document.querySelectorAll("#d-tabs button")).find(button=>button.textContent.startsWith("SSH 设置")).click()');
  assert.equal(await evaluate('document.querySelector("#ssh-credentials-user").value'),'ubuntu');
  await evaluate('document.querySelector("#ssh-credentials-cancel").click();Array.from(document.querySelectorAll("#d-tabs button")).find(button=>button.textContent.includes("+ SSH")).click()');
  for(let n=0;n<30 && sshConnectPosts.length<beforeReplacement+2;n++)await delay(50);
  assert.equal(sshConnectPosts.length,beforeReplacement+2);
  assert.equal(Object.hasOwn(sshConnectPosts.at(-1),'ssh_user'),false);
  assert.equal(Object.hasOwn(sshConnectPosts.at(-1),'ssh_password'),false);
  assert.equal(sshAuthentications.at(-1).user,'ubuntu','default connection must reuse the server account');
  assert.equal(sshAuthentications.at(-1).password,'simulated-saved-password-only');
  for(let n=0;n<30 && !await evaluate('document.querySelector("#d-status").textContent.includes("192.0.2.42")');n++)await delay(50);
  assert.equal(await evaluate('document.querySelector("#ssh-credentials-dialog").open'),false);
  await evaluate('document.querySelector("#b-desktop").click()');
  for(let n=0;n<40 && await evaluate('document.querySelector("#desktop-connection").hidden');n++)await delay(50);
  const beforeCommand=posts.filter(route=>route==='/api/session-send').length;
  await evaluate(`document.querySelector('#desktop-user').value='rdp';
    document.querySelector('#desktop-user').dispatchEvent(new Event('input', {bubbles:true}));
    document.querySelector('#desktop-password').value='fixture-only';
    document.querySelector('#desktop-password').dispatchEvent(new Event('input', {bubbles:true}));
    document.querySelector('#desktop-credentials-stage').click()`);
  assert.deepEqual(await evaluate(`[document.activeElement.id,document.querySelector('#d-in').value,
    document.querySelector('#desktop-password').value,document.querySelector('#desktop-connection').hidden]`),
    ['d-in','sudo grdctl --system status --show-credentials','fixture-only',false]);
  assert.equal(posts.filter(route=>route==='/api/session-send').length,beforeCommand);
  await evaluate('document.querySelector("#b-send").click()');
  for(let n=0;n<30 && posts.filter(route=>route==='/api/session-send').length===beforeCommand;n++)await delay(50);
  assert.equal(posts.filter(route=>route==='/api/session-send').length,beforeCommand+1);
  await evaluate('document.querySelector("#desktop-password").focus()');
  assert.equal(await evaluate('document.activeElement.value'),'fixture-only');
  await evaluate('document.querySelector("#desktop-setup-close").click()');
  assert.equal(await evaluate('document.querySelector("#desktop-password").value'),'');
  await evaluate('Array.from(document.querySelectorAll("#d-tabs button")).find(button=>button.textContent.startsWith("SSH 设置")).click();document.querySelector("#ssh-credentials-password").value="must-not-reach-replacement"');
  rememberedBoard.connection_id = 'test-musepi2-replacement';
  for(let n=0;n<80 && await evaluate('document.querySelector("#ssh-credentials-dialog").open');n++)await delay(50);
  assert.equal(await evaluate('document.querySelector("#ssh-credentials-dialog").open'),false,'replacement connection must close an old credentials form');
  assert.equal(await evaluate('document.querySelector("#ssh-credentials-password").value'),'');
  const beforeStaleSubmit=sshConnectPosts.length;
  await evaluate('document.querySelector("#ssh-credentials-form").requestSubmit()');
  await delay(100);
  assert.equal(sshConnectPosts.length,beforeStaleSubmit,'stale form must not submit credentials for a replacement connection');
  await require('./browser_ssh_keys')({evaluate, rpc, out, board:keyBoard, beforeKey});
  await evaluate(`document.querySelector('[data-key="milkv2"]').click();
    const fetchBeforeSsh = window.fetch;
    window.fetch = function (url, options) {
      if (new URL(url, location.href).pathname !== '/api/task-start') return fetchBeforeSsh.call(this, url, options);
      window.fetch = fetchBeforeSsh;
      return new Promise(resolve => {
        window.finishOldSshTask = () => resolve(Response.json({ok:true, task:{id:'late-ssh', state:'completed',
          result:{ok:true, sid:'ssh-retired', ip:'192.0.2.123', device_key:'milkv2'}}}));
      });
    };
    Array.from(document.querySelectorAll('#d-tabs button')).find(button => button.textContent.includes('+ SSH')).click();
    document.querySelector('[data-key="milkv"]').click();
    window.finishOldSshTask(); delete window.finishOldSshTask;`);
  await evaluate('new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)))');
  assert.ok(await evaluate(`!document.querySelector('#d-status').textContent.includes('192.0.2.123')
    && !document.querySelector('#d-tabs').textContent.includes('retired')
    && !document.querySelector('#ssh-credentials-dialog').open`), 'late success must not switch to the other board’s SSH session');
};
