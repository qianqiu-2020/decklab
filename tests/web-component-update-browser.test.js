'use strict';
// Real Chromium and application assets, with a loopback update protocol fixture.
const assert = require('node:assert/strict');
const fs = require('node:fs');
const http = require('node:http');
const os = require('node:os');
const path = require('node:path');
const {launchBrowser, stopBrowser} = require('../tools/browser_launch');

const root = path.resolve(__dirname, '..');
const platform = process.argv[2] || 'linux';
assert.ok(['linux', 'windows'].includes(platform));
const evidence = process.env.DECKLAB_BROWSER_ARTIFACTS || path.join(root, 'build', platform === 'linux' ? 'web-component-browser' : 'web-component-browser-windows');
const profile = fs.mkdtempSync(path.join(os.tmpdir(), 'decklab-web-component-browser-'));
const baseline = '1.19.116', latest = '1.20.0';
const fullPackageURL = platform === 'linux' ? 'https://updates.example.test/decklab_1.20.0_amd64.deb'
  : 'https://updates.example.test/decklab-1.20.0-windows-x64-setup.exe';
const installs = [], access = [], checks = [], errors = [];
const blockedTask = '0123456789abcdef01234567', taskReads = [];
const rollbacks = [];
const notes = '## Release preview\n\n- **Verified changes**\n- `literal`\n\n[reference](https://docs.example.test/release)\n\n![sample](/inert-update-image)\n\n<i data-note>raw text</i>';
let channel = 'nexus', checkStatus = 200, downloadURL = fullPackageURL;
let holdInstall = false, deferredInstall, dropWebReply = false, blockPackage = false;
let rollbackOffer, dropRollbackReply = false;
let windowsWebStatus, webOffered = false;
let accessOverride = {}, accessStatus = 200;
const mime = new Map([['.html', 'text/html'], ['.js', 'text/javascript'], ['.mjs', 'text/javascript'],
  ['.css', 'text/css'], ['.svg', 'image/svg+xml'], ['.png', 'image/png'], ['.woff2', 'font/woff2']]);
let webStatus = '', chrome, socket;

function json(response, payload, status = 200) {
  response.writeHead(status, {'Content-Type':'application/json', 'Cache-Control':'no-store'});
  response.end(JSON.stringify(payload));
}

const server = http.createServer(async (request, response) => {
  try {
    const {pathname, searchParams} = new URL(request.url, 'http://127.0.0.1');
    if (pathname === '/api/access') {
      const result = {version:baseline, package_version:baseline, collector_version:baseline,
        web_component_version:webStatus === 'installed' ? latest : baseline};
      if (webStatus) result.update_install_status = {version:latest, component:'web', state:webStatus};
      Object.assign(result, accessOverride);
      access.push(result);
      return json(response, accessStatus === 200 ? result : {error:'access temporarily unavailable'}, accessStatus);
    }
    if (pathname === '/api/update-check') {
      const code = checkStatus;
      const result = code === 200 ? {current:baseline, latest, available:true, platform, channel,
        local_install:true, package:{url:downloadURL}, notes,
        web_update_status:windowsWebStatus,
        web_component:webOffered ? {version:latest, size:123456, can_install:webStatus !== 'installed'} : undefined}
        : {error:code === 403 ? '当前客户端无权更新' : '更新服务暂时不可用'};
      checks.push({code,channel});
      return json(response, result, code);
    }
    if (pathname === '/api/update-install') {
      const chunks = [];
      for await (const chunk of request) chunks.push(chunk);
      const body = JSON.parse(Buffer.concat(chunks).toString('utf8'));
      if (blockPackage && !body.component) {
        assert.equal(body.version, latest);
        return json(response, {error:'存在设备操作占用或恢复保留，请先处理', blocking_task_id:blockedTask}, 423);
      }
      installs.push({method:request.method, type:request.headers['content-type'], body});
      if (body.component === 'web') {
        webStatus = 'downloading';
        if (dropWebReply) {
          dropWebReply = false;
          response.writeHead(200, {'Content-Type':'application/json', 'Content-Length':'80'});
          response.write('{"ok":true,', () => response.destroy());
          return;
        }
        const reply = () => json(response, {ok:true, state:'install-started', component:'web'});
        if (holdInstall) {
          holdInstall = false;
          deferredInstall = reply;
          return;
        }
        return reply();
      }
      return json(response, {ok:true, state:platform === 'linux' ? 'install-started' : 'installer-opened'});
    }
    if (pathname === '/api/update-web-rollback') {
      if (request.method === 'GET') return json(response, rollbackOffer || {}, rollbackOffer ? 200 : 404);
      const chunks = [];
      for await (const chunk of request) chunks.push(chunk);
      const body = JSON.parse(Buffer.concat(chunks).toString('utf8'));
      rollbacks.push({method:request.method, type:request.headers['content-type'], body});
      if (dropRollbackReply) {
        dropRollbackReply = false;
        response.writeHead(200, {'Content-Type':'application/json', 'Content-Length':'96'});
        response.write('{"state":"install-started",', () => response.destroy());
        return;
      }
      return json(response, {state:'install-started', version:rollbackOffer.version, component:'web-rollback'});
    }
    if (pathname === '/api/task') {
      taskReads.push(searchParams.get('id'));
      return json(response, {task:{id:blockedTask, kind:'hardware-enter-download', state:'failed',
        outcome:'unknown', actor:'web', progress:{}, result:{cleanup_confirmed:false}}});
    }
    if (pathname === '/inert-update-image') errors.push('release notes requested an image');
    if (pathname.startsWith('/api/')) return json(response, {devices:[]});
    const target = path.resolve(root, '.' + (pathname === '/' ? '/index.html' : pathname));
    if (target !== path.join(root, 'index.html') &&
        !['static', 'vendor'].some(folder => target.startsWith(path.join(root, folder) + path.sep))) {
      response.writeHead(404).end();
      return;
    }
    const asset = await fs.promises.readFile(target).catch(error => {
      if (error.code !== 'ENOENT') throw error;
      return null;
    });
    if (asset === null) return response.writeHead(404).end();
    response.writeHead(200, {'Content-Type':mime.get(path.extname(target)) || 'application/octet-stream', 'Cache-Control':'no-store'});
    response.end(asset);
  } catch (error) {
    errors.push(error.message);
    json(response, {error:'Browser fixture request failed'}, 500);
  }
});

(async () => {
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  const launched = await launchBrowser(profile);
  chrome = launched.chrome;
  const browserURL = 'http://127.0.0.1:' + launched.port;
  const address = 'http://127.0.0.1:' + server.address().port + '/';
  const tab = await (await fetch(browserURL + '/json/new?about:blank', {method:'PUT'})).json();
  socket = new WebSocket(tab.webSocketDebuggerUrl);
  await new Promise((resolve, reject) => { socket.onopen = resolve; socket.onerror = reject; });
  let sequence = 0;
  const pending = new Map();
  socket.onmessage = event => {
    const message = JSON.parse(event.data);
    if (message.id) {
      const item = pending.get(message.id);
      if (!item) return;
      pending.delete(message.id);
      clearTimeout(item.timer);
      if (message.error) item.reject(new Error(JSON.stringify(message.error)));
      else item.resolve(message.result);
    } else if (message.method === 'Runtime.exceptionThrown') {
      const detail = message.params.exceptionDetails;
      errors.push(detail.exception?.description || detail.text);
    }
  };
  function rpc(method, params = {}) {
    return new Promise((resolve, reject) => {
      const id = ++sequence;
      const timer = setTimeout(() => { pending.delete(id); reject(new Error('Chromium timeout: ' + method)); }, 10000);
      pending.set(id, {resolve, reject, timer});
      socket.send(JSON.stringify({id, method, params}));
    });
  }
  async function evaluate(expression) {
    const result = await rpc('Runtime.evaluate', {expression, returnByValue:true, awaitPromise:true, userGesture:true});
    if (result.exceptionDetails) throw new Error(JSON.stringify(result.exceptionDetails));
    return result.result.value;
  }
  async function wait(check, description) {
    for (let attempt = 0; attempt < 100; attempt++) {
      if (await check()) return;
      await new Promise(resolve => setTimeout(resolve, 50));
    }
    throw new Error('Timed out: ' + description);
  }
  const until = (expression, description) => wait(() => evaluate(expression), description);
  const element = id => `document.getElementById(${JSON.stringify(id)})`;
  const press = id => evaluate(element(id) + '.click()');
  const installStatus = element('update-install-status') + '.textContent';
  const refreshNotice = element('web-refresh-notice');
  const paint = () => evaluate('new Promise(done => requestAnimationFrame(() => requestAnimationFrame(done)))');
  async function readAccess(state, overrides = {}, code = 200) {
    const previous = access.length;
    webStatus = state;
    accessOverride = overrides;
    accessStatus = code;
    // Invoke the same visible-tab check used by the periodic access poll.
    await wait(async () => {
      if (access.length > previous) return true;
      await evaluate('document.dispatchEvent(new Event("visibilitychange"))');
      return false;
    }, 'access receipt for ' + state);
    await paint();
  }
  async function screenshot(filename) {
    const result = await rpc('Page.captureScreenshot', {format:'png'});
    fs.writeFileSync(path.join(evidence, filename), Buffer.from(result.data, 'base64'));
  }

  fs.mkdirSync(evidence, {recursive:true});
  await rpc('Runtime.enable');
  await rpc('Page.enable');
  await rpc('Page.addScriptToEvaluateOnNewDocument', {source:"localStorage.setItem('decklab-language', 'zh-CN')"});
  // Pause one already-decoded, successful response. Aborting the original HTTP
  // signal cannot retract data that has already reached the browser.
  await rpc('Page.addScriptToEvaluateOnNewDocument',{source:`(() => {
    const original = window.fetch;
    window.fetch = async (input, init) => {
      const capture = window.holdPreviousOffer && new URL(typeof input === 'string' ? input : input.url,location.href).pathname === '/api/update-check';
      if (capture) window.holdPreviousOffer = false;
      const reply = await original(input,init);
      if (capture) {
        const parse = reply.json.bind(reply);
        reply.json = async () => {
          const data = await parse();
          await new Promise(resolve => { window.releasePreviousOffer = resolve; });
          window.previousOfferDelivered = true;
          return data;
        };
      }
      return reply;
    };
  })()`});
  await rpc('Emulation.setDeviceMetricsOverride', {width:1280, height:840, deviceScaleFactor:1, mobile:false});
  await rpc('Page.navigate', {url:address});
  await until(element('decklab-version') + `?.textContent === 'v${baseline}'`, 'initial package version');
  assert.equal(await evaluate(refreshNotice + '.hidden'), true);
  const initialClient = await evaluate('DeckLabUI.clientId');
  const markdownURL = '/vendor/markdown-it/markdown-it.min.js';
  const markdownRequests = () => evaluate('performance.getEntriesByType("resource").filter(entry=>new URL(entry.name).pathname==='
    +JSON.stringify(markdownURL)+').length');
  const eager = fs.readFileSync(path.join(root,'index.html'),'utf8').includes('src="'+markdownURL+'"');
  const beforeOffer = await markdownRequests();
  assert.equal(beforeOffer,eager ? 1 : 0,'homepage follows its own packaged Markdown loading policy');
  await evaluate(element('decklab-version') + '.focus()');
  await press('decklab-version');
  await until(element('update-open-installer') + '?.checkVisibility()', 'whole-package update offer');
  assert.equal(await evaluate('document.activeElement.id'), 'update-close', 'the focused close control survives the first offer');
  assert.equal(await evaluate('document.querySelectorAll("#update-title").length'), 1);
  assert.equal(await evaluate(element('update-web') + '.hidden'), true);
  assert.equal(await evaluate(element('update-rollback') + '.hidden'), true);
  await rpc('Input.dispatchKeyEvent', {type:'keyDown', key:'Escape', code:'Escape', windowsVirtualKeyCode:27});
  await rpc('Input.dispatchKeyEvent', {type:'keyUp', key:'Escape', code:'Escape', windowsVirtualKeyCode:27});
  await until('!document.getElementById("update-dialog").open', 'Escape closes the update dialog');
  assert.equal(await evaluate('document.activeElement.id'), 'decklab-version');
  blockPackage = true;
  await press('decklab-version');
  await until(element('update-open-installer') + '?.checkVisibility()', 'package offer before recovery refusal');
  await press('update-open-installer');
  await until(element('update-review-blocking-task') + '?.checkVisibility()', 'blocking task link');
  await press('update-review-blocking-task');
  await wait(() => taskReads.length === 1, 'load the exact original task');
  assert.deepEqual(taskReads, [blockedTask]);
  assert.equal(await evaluate(element('update-dialog') + '.open'), false);
  await until(element('diagnostics-dialog') + '.open', 'original task details dialog');
  await press('diagnostics-close');
  blockPackage = false;
  webOffered = true;
  await press('decklab-version');
  const webButton = element('update-open-web'), fullButton = element('update-open-installer');
  const rollbackButton = element('update-rollback-web');
  await until(`${webButton} && ${webButton}.checkVisibility() && !${webButton}.disabled`, 'web-only offer');
  assert.equal(await evaluate(webButton + '.textContent.trim()'), '仅更新网页');
  assert.match(await evaluate(element('update-web-summary') + '.textContent'), /v1\.20\.0 · 120\.6 KB/);
  assert.equal(await evaluate(fullButton + '.checkVisibility()'), true);
  assert.equal(await evaluate('DeckLabUI.clientId'), initialClient, 'new offers become visible on the existing page');
  assert.equal(await evaluate(`!!(${fullButton}.compareDocumentPosition(${webButton}) & Node.DOCUMENT_POSITION_FOLLOWING)`), true,
    'the full installer remains the first installation choice');
  assert.equal(await evaluate(rollbackButton + '.checkVisibility()'), false, 'older station has no rollback control');
  assert.equal(await evaluate(element('update-download') + '.href'), fullPackageURL);
  const status = element('update-status')+'.textContent', notesBody = element('update-notes-body');
  assert.match(await evaluate(status), /Nexus 内部版/);
  await until(notesBody+'.querySelector("strong")?.textContent === "Verified changes"', 'safe release Markdown renders on first visit without opening the device assistant');
  assert.equal(await evaluate(notesBody+'.querySelector("code")?.textContent'), 'literal');
  assert.equal(await markdownRequests(),1,'rendering notes uses exactly one same-origin Markdown asset');
  assert.equal(await evaluate(notesBody+'.querySelectorAll("a,img,i[data-note]").length'), 0);
  assert.match(await evaluate(notesBody+'.textContent'), /<i data-note>raw text<\/i>/);
  await screenshot('choices.png');

  if (platform === 'windows') {
    const diagnosis = element('update-web-status');
    webOffered = false;
    for (const [mode, message] of [['administrator-token', 'Windows 标准账户'],
      ['single-process', 'decklab.exe station'], ['split-unavailable', 'Agent 进程'],
      ['ready', '暂无匹配组件']]) {
      windowsWebStatus = mode;
      await press('update-check');
      await until(`${diagnosis}?.checkVisibility() && ${diagnosis}.textContent.includes(${JSON.stringify(message)}) &&
        !${webButton}.checkVisibility() && ${fullButton}.checkVisibility()`, 'Windows station diagnosis ' + mode);
    }
    await evaluate('DeckLabI18n.setLocale("en")');
    await until(`${diagnosis}.textContent.includes('has no compatible component available')`, 'translated station diagnosis');
    await evaluate('DeckLabI18n.setLocale("zh-CN")');
    webOffered = true;
    await press('update-check');
    await until(`${webButton}.checkVisibility() && ${diagnosis} === null`, 'compatible Web offer replaces guidance');
    assert.equal(installs.length, 0, 'checking station capability sends no install request');
  }

  channel = 'github';
  downloadURL = 'data:text/plain,inert-download';
  await press('update-check');
  await until(`/GitHub 正式版/.test(${status}) && !${fullButton}.checkVisibility() && ${webButton}.checkVisibility()`, 'safe web offer without an allowed package download');
  checkStatus = 503;
  await press('update-check');
  await until(`/更新服务暂时不可用/.test(${status}) && !${webButton}.checkVisibility()`, 'temporary update service failure');
  checkStatus = 200; downloadURL = fullPackageURL;
  await press('update-check');
  await until(`${fullButton}.checkVisibility() && !${fullButton}.disabled`, 'restored package offer');
  await evaluate(`window.previousInstallButtons=[${fullButton},${webButton}]`);
  await evaluate('window.holdPreviousOffer = true');
  await press('update-check');
  await until('typeof releasePreviousOffer === "function"', 'old permitted response decoded before closing');
  await press('update-close');
  checkStatus = 403;
  await press('decklab-version');
  await until(`/当前客户端无权更新/.test(${status})`, 'new dialog rechecks access before the old response arrives');
  await evaluate('releasePreviousOffer()');
  await until('previousOfferDelivered === true', 'late result delivered after access denial');
  await paint();
  await evaluate(`previousInstallButtons.forEach(button=>button.click());${fullButton}.click();${webButton}.click()`);
  await paint();
  assert.match(await evaluate(status), /当前客户端无权更新/);
  assert.equal(await evaluate(`${fullButton}.checkVisibility() || ${webButton}.checkVisibility()`), false);
  assert.equal(installs.length, 0, 'a stale offer must never submit an installation');
  await screenshot('access-denied.png');

  checkStatus = 200;
  await press('update-check');
  await until(`${webButton}.checkVisibility() && !${webButton}.disabled`, 'recovered permission');
  holdInstall = true;
  await evaluate(`${webButton}.click(); ${webButton}.click(); ${fullButton}.click()`);
  await until(`${webButton}.disabled && ${fullButton}.disabled && /下载/.test(${installStatus})`, 'web download');
  await wait(() => installs.length === 1, 'web-only install request');
  assert.deepEqual(installs, [{method:'POST', type:'application/json', body:{version:latest, component:'web'}}]);

  const checksAtStart = checks.length;
  await press('update-close');
  await press('decklab-version');
  await until(`${webButton}.disabled && ${fullButton}.disabled && /下载/.test(${installStatus})`, 'reopen while the install POST is pending');
  await evaluate(`${webButton}.click(); ${fullButton}.click()`);
  assert.equal(installs.length, 1);
  assert.equal(checks.length, checksAtStart);
  deferredInstall();
  await readAccess('downloading');
  await until(`/下载/.test(${installStatus})`, 'download receipt');
  await readAccess('downloading', {}, 503);
  await until(`${webButton}.disabled && !${refreshNotice}.checkVisibility()`, 'temporary API outage retains install state');
  await readAccess('downloading', {update_install_failure:{version:latest, error:'unrelated full package'},
    update_install_status:{version:latest, component:'desktop',state:'installed'}});
  assert.equal(await evaluate(webButton+'.disabled'),true);
  assert.doesNotMatch(await evaluate(installStatus), /unrelated full package|网页已更新/);
  await readAccess('downloading', {update_install_status:{version:latest,component:'web',state:'installed'}});
  assert.equal(await evaluate(webButton+'.disabled'),true, 'correct receipt still requires the active web version');
  assert.equal(await evaluate(refreshNotice + '.hidden'), true);
  await readAccess('installing');
  await until(`/安装|更新网页/.test(${installStatus}) && !/下载/.test(${installStatus})`, 'web installation receipt');
  assert.equal(await evaluate(fullButton + '.disabled'), true);
  assert.equal(await evaluate(refreshNotice + '.hidden'), true);
  await press('update-close');
  await press('decklab-version');
  await until(`${webButton}.disabled && /安装|更新网页/.test(${installStatus})`, 'reopen after installation was accepted');
  assert.equal(checks.length, checksAtStart);
  assert.equal(installs.length, 1);
  webStatus = 'installed';
  await until(`!${refreshNotice}.hidden && /刷新|完成|已安装|已更新/.test(${installStatus})`, 'installation reports completion without a visibility change');
  assert.equal(await evaluate(element('web-refresh-label') + '.textContent'), 'DeckLab 网页已更新');
  assert.equal(await evaluate(element('web-refresh-version') + '.textContent'), 'v' + latest);
  assert.equal(await evaluate(element('decklab-version') + '.textContent'), 'v' + baseline);
  for (const state of ['downloading', 'installing', 'installed']) {
    assert.ok(access.some(receipt => receipt.update_install_status?.component === 'web'
      && receipt.update_install_status.state === state && receipt.version === baseline
      && receipt.package_version === baseline && receipt.collector_version === baseline));
  }
  await press('update-close');
  await screenshot('refresh.png');

  const pageId = await evaluate('DeckLabUI.clientId');
  await press('web-refresh-page');
  await until(`window.DeckLabUI && DeckLabUI.clientId !== ${JSON.stringify(pageId)} &&
    ${element('decklab-version')}?.textContent === 'v${baseline}' && ${refreshNotice}.hidden`, 'fresh page on the new web version');
  await press('decklab-version');
  await until(`${fullButton}.checkVisibility() && !${fullButton}.disabled`, 'full package still offered');
  await press('update-open-installer');
  await until(`${fullButton}.disabled`, 'full install submitted');
  await wait(() => installs.length === 2, 'full install request');
  assert.deepEqual(installs[1], {method:'POST', type:'application/json', body:{version:latest}});
  assert.equal(installs.length, 2);
  await readAccess('installed', {update_install_failure:{version:latest,component:'desktop',error:'unrelated desktop package'}});
  assert.equal(await evaluate(fullButton+'.disabled'),true);
  assert.doesNotMatch(await evaluate(installStatus), /unrelated desktop package/);
  await readAccess('installed', {version:latest,package_version:latest,
    update_install_status:{version:latest,state:'installed'}});
  await until(`${fullButton}.hidden && /已安装/.test(${installStatus})`, 'verified package activation');
  assert.match(await evaluate(element('web-refresh-label')+'.textContent'), /服务端已更新/);

  // The service can start reloading after accepting the update but before returning its response.
  webStatus = '';
  const earlierFailure = {version:latest, component:'web', exit_code:1, error:'旧的失败回执'};
  accessOverride = {update_install_failure:earlierFailure, update_install_status:undefined};
  const beforeLostReply = await evaluate('DeckLabUI.clientId');
  await rpc('Page.navigate', {url:address});
  await until(`window.DeckLabUI && DeckLabUI.clientId !== ${JSON.stringify(beforeLostReply)} &&
    ${element('decklab-version')}?.textContent === 'v${baseline}'`, 'baseline before the interrupted response');
  await press('decklab-version');
  await until(`${webButton}.checkVisibility() && !${webButton}.disabled`, 'web offer before interrupted response');
  dropWebReply = true;
  await press('update-open-web');
  await wait(() => installs.length === 3, 'accepted web install with dropped HTTP reply');
  const progressButton = element('update-check');
  await until(`${webButton}.disabled && !${progressButton}.disabled && ${progressButton}.textContent === '检查进度'`,
    'browser follows an unknown submission outcome');
  await readAccess('downloading', {update_install_failure:earlierFailure, update_install_status:undefined});
  assert.doesNotMatch(await evaluate(installStatus), /旧的失败回执/, 'stale receipt does not resolve the new request');
  await evaluate(`${webButton}.click(); ${fullButton}.click()`);
  assert.equal(installs.length, 3, 'an unknown response is not a reason to submit again');
  await readAccess('installing');
  await until(`/正在安装网页组件/.test(${installStatus})`, 'receipt from the original install after the response was lost');

  const activePage = await evaluate('DeckLabUI.clientId');
  await rpc('Page.navigate', {url:address});
  await until(`window.DeckLabUI && DeckLabUI.clientId !== ${JSON.stringify(activePage)} &&
    ${element('decklab-version')}?.textContent === 'v${baseline}'`, 'reload during web installation');
  await press('decklab-version');
  await until(`${element('update-check')}.textContent === '检查进度' && !${element('update-check')}.disabled &&
    /正在安装网页组件/.test(${installStatus})`, 'reloaded page follows the running install');
  await press('update-check');
  webStatus = 'installed';
  await until(`!${refreshNotice}.hidden && /已更新/.test(${installStatus})`, 'verified original install completes after reload');
  assert.equal(installs.length, 3);
  const rollbackId = await evaluate('DeckLabUI.clientId');
  await rpc('Page.navigate', {url:address});
  await until(`window.DeckLabUI && DeckLabUI.clientId !== ${JSON.stringify(rollbackId)} &&
    ${element('decklab-version')}?.textContent === 'v${baseline}' && ${refreshNotice}.hidden`, 'active component before rollback');
  if (platform === 'linux') {
    dropRollbackReply = true;
    await readAccess('installed', {update_install_status:undefined,
      update_install_failure:{version:baseline, component:'web-rollback', exit_code:1, error:'旧的回滚失败回执'}});
  }
  rollbackOffer = {version:baseline, token:'a1'.repeat(32)};
  checkStatus = 503;
  await evaluate('delete window.releasePreviousOffer; window.holdPreviousOffer = true');
  await press('decklab-version');
  await until('typeof releasePreviousOffer === "function"', 'remote check deliberately paused');
  await until(`${rollbackButton}.checkVisibility() && !${rollbackButton}.disabled &&
    /正在检查更新/.test(${status})`, 'local rollback is available while release lookup is still pending');
  assert.equal(await evaluate(rollbackButton + '.textContent'), '回滚网页');
  assert.match(await evaluate(element('update-rollback-target')+'.textContent'), /v1\.19\.116/);
  assert.match(await evaluate(element('update-rollback-continuity')+'.textContent'), /板卡任务继续运行/);
  await evaluate(`${rollbackButton}.click(); ${rollbackButton}.click(); ${webButton}.click(); ${fullButton}.click()`);
  await wait(() => rollbacks.length === 1, 'one local rollback request');
  assert.deepEqual(rollbacks, [{method:'POST',type:'application/json',body:{token:rollbackOffer.token}}]);
  await until(`${rollbackButton}.disabled && ${progressButton}.textContent === '检查进度'`, 'follow the rollback receipt');
  assert.doesNotMatch(await evaluate(installStatus), /旧的回滚失败回执/);
  await evaluate('releasePreviousOffer()');
  await until(`/更新服务暂时不可用/.test(${status})`, 'release failure is reported during local rollback');
  const rollbackReceipt = {version:baseline,component:'web-rollback'};
  await readAccess('installed', {web_component_version:latest,
    update_install_status:{...rollbackReceipt,state:'installing'}});
  await until(`/正在回滚网页/.test(${installStatus})`, 'rollback progress');
  if (platform === 'linux') {
    const rollingBackPage = await evaluate('DeckLabUI.clientId');
    await rpc('Page.navigate', {url:address});
    await until(`window.DeckLabUI && DeckLabUI.clientId !== ${JSON.stringify(rollingBackPage)} &&
      ${element('decklab-version')}?.textContent === 'v${baseline}'`, 'reload during rollback');
    await press('decklab-version');
    await until(`${progressButton}.textContent === '检查进度' && /正在回滚网页/.test(${installStatus})`,
      'new page follows the accepted rollback');
    assert.equal(rollbacks.length, 1, 'reloading does not submit a second rollback');
  }
  await readAccess('installed', {web_component_version:null,
    update_install_status:{version:baseline,component:'web',state:'installed'}});
  assert.equal(await evaluate(rollbackButton+'.disabled'), true, 'update receipts cannot finish a rollback');
  await readAccess('installed', {web_component_version:latest,
    update_install_status:{...rollbackReceipt,state:'installed'}});
  assert.equal(await evaluate(rollbackButton+'.disabled'), true, 'rollback receipt still needs the returned active version');
  rollbackOffer = {};
  await readAccess('installed', {web_component_version:null,
    update_install_status:{...rollbackReceipt,state:'installed'}});
  await until(`/网页已回滚/.test(${installStatus}) && !${rollbackButton}.checkVisibility()`, 'base page verified after rollback');
  assert.equal(await evaluate(element('web-refresh-label')+'.textContent'), 'DeckLab 网页已回滚');
  assert.equal(await evaluate(element('web-refresh-version')+'.textContent'), 'v'+baseline);
  assert.equal(await evaluate(element('decklab-version')+'.textContent'), 'v'+baseline);
  assert.equal(rollbacks.length, 1);
  assert.equal(installs.length, 3);
  checkStatus = 200;
  const staleFailure = {...earlierFailure, updated:100};
  await readAccess('', {web_component_version:null, update_install_failure:staleFailure});
  await press('update-check');
  await until(`${webButton}.checkVisibility() && !${webButton}.disabled`, 'web offer after rollback');
  dropWebReply = true;
  await press('update-open-web');
  await wait(() => installs.length === 4, 'accepted retry with lost response');
  await until(`${webButton}.disabled && ${progressButton}.textContent === '检查进度'`, 'follow the retry');
  await readAccess('', {web_component_version:null, update_install_failure:staleFailure});
  assert.equal(await evaluate(webButton + '.disabled'), true, 'unchanged failure still belongs to the old attempt');
  await readAccess('', {web_component_version:null, update_install_failure:{...staleFailure, updated:101}});
  await until(`!${webButton}.disabled && /旧的失败回执/.test(${installStatus})`, 'new failure resolves retry without seeing in-flight progress');
  assert.deepEqual(errors, []);
  fs.writeFileSync(path.join(evidence, 'acceptance.json'), JSON.stringify({platform, checks, installs, rollbacks, access, lostReplyRecovered:true, markdown:{preloadedByShell:eager,beforeOffer,afterOffer:1},
    browser:(await rpc('Browser.getVersion')).product, screenshots:['choices.png','access-denied.png','refresh.png']}, null, 2) + '\n');
  console.log(`ok - Chromium separates ${platform} web-only install and rollback from full updates, checks receipts and keeps the package and collector version`);
})().catch(error => { console.error(error); process.exitCode = 1; }).finally(async () => {
  if (socket) socket.close();
  await stopBrowser(chrome);
  if (server.listening) await new Promise(resolve => server.close(resolve));
  // Chromium subprocesses may finish writing after the browser process exits.
  await fs.promises.rm(profile, {recursive:true, force:true, maxRetries:10, retryDelay:100});
});
