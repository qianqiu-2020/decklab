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
assert.ok(['linux', 'windows', 'darwin'].includes(platform));
const evidence = process.env.DECKLAB_BROWSER_ARTIFACTS || path.join(root, 'build', platform === 'linux' ? 'package-update-browser' : 'package-update-browser-' + platform);
const profile = fs.mkdtempSync(path.join(os.tmpdir(), 'decklab-package-update-browser-'));
const baseline = '1.19.116', latest = '1.20.0';
const fullPackageURL = platform === 'linux' ? 'https://updates.example.test/decklab_1.20.0_amd64.deb'
  : platform === 'darwin' ? 'https://updates.example.test/decklab-1.20.0-macos-arm64.dmg'
  : 'https://updates.example.test/decklab-1.20.0-windows-x64-setup.exe';
const installs = [], preparations = [], access = [], checks = [], errors = [];
const blockedTask = '0123456789abcdef01234567', taskReads = [];
const notes = '## Release preview\n\n- **Verified changes**\n- `literal`\n\n[reference](https://docs.example.test/release)\n\n![sample](/inert-update-image)\n\n<i data-note>raw text</i>';
let channel = 'nexus', checkStatus = 200, downloadURL = fullPackageURL;
let holdInstall = false, deferredInstall, dropReply = false, blockPackage = false;
let canPrepare = false, foreground = false;
let accessOverride = {}, accessStatus = 200;
const mime = new Map([['.html', 'text/html'], ['.js', 'text/javascript'], ['.mjs', 'text/javascript'],
  ['.css', 'text/css'], ['.svg', 'image/svg+xml'], ['.png', 'image/png'], ['.woff2', 'font/woff2']]);
let packageStatus = '', chrome, socket;
let historyMode = '';
const previous = '1.19.202', historyTarget = '1.19.207';
const changes = [
  {version:historyTarget, date:'2026-12-24', notes:'### Added\n- [测试计划](docs/modules/case-plans.md)支持合并同板的连续脚本，逐项查看轮次和日志。\n### Fixed\n- 串口被其他程序占用时，设备列表和终端会显示提示。'},
  {version:'1.19.206', date:'2026-12-23', notes:'### Added\n- 首次设置时可在验证通过的 HTTPS 域名自动填入一次密码。\n### Changed\n- 可提前下载安装包，等工位空闲后再安装。'},
  {version:'1.19.205', date:'2026-12-22', notes:'### Added\n- 可在同一个用例中组合本机脚本和 AI 桌面步骤。\n### Fixed\n- 识别设备时，终端不再随提示栏上下跳动。'},
  {version:'1.19.204', date:'2026-12-22', notes:'### Added\n- 可单独预约串口、ADB 或 SSH。'},
  {version:'1.19.203', date:'2026-12-21', notes:'### Fixed\n- ![sample](/inert-update-image) <i data-note>text</i>'},
];

function json(response, payload, status = 200) {
  response.writeHead(status, {'Content-Type':'application/json', 'Cache-Control':'no-store'});
  response.end(JSON.stringify(payload));
}

const server = http.createServer(async (request, response) => {
  try {
    const {pathname, searchParams} = new URL(request.url, 'http://127.0.0.1');
    if (pathname === '/api/access') {
      const version = packageStatus === 'installed' ? latest : baseline;
      const result = {version, package_version:version, collector_version:version};
      if (packageStatus) result.update_install_status = {version:latest, state:packageStatus};
      Object.assign(result, accessOverride);
      access.push(result);
      return json(response, accessStatus === 200 ? result : {error:'access temporarily unavailable'}, accessStatus);
    }
    if (pathname === '/api/update-check') {
      if (historyMode) {
        if (searchParams.has('installed_since')) {
          assert.equal(searchParams.get('installed_since'), previous);
          return json(response, {current:historyTarget, installed_since:previous, history:changes, history_complete:true});
        }
        if (historyMode === 'installed') return json(response, {current:historyTarget, latest:historyTarget, available:false});
        const history = searchParams.get('history') === '1' ? changes : undefined;
        const local = historyMode === 'local';
        return json(response, {current:previous, latest:historyTarget, available:true, platform, channel:'nexus',
          history_pending:searchParams.get('history') === 'summary',
          local_install:local, local_prepare:local, package:{url:fullPackageURL.replace(latest, historyTarget)},
          install_blocker:local ? undefined : foreground ? 'mac-foreground' : 'local-browser-required', notes:changes[0].notes,
          history, history_complete:history ? true : undefined});
      }
      if (channel === 'offline' || channel === 'missing') {
        const offline = channel === 'offline';
        return json(response, {current:baseline, latest:offline ? baseline : latest, available:false, platform,
          channel:offline ? 'offline' : 'github', local_install:false, install_blocker:foreground ? 'mac-foreground' : undefined});
      }
      const code = checkStatus;
      const result = code === 200 ? {current:baseline, latest, available:true, platform, channel,
        local_install:true, local_prepare:canPrepare || undefined, package:{url:downloadURL}, notes,
        // Old stations can still publish an independent offer and diagnosis.
        web_update_status:'split-unavailable', web_component:{version:latest, size:123456, can_install:true}}
        : {error:code === 403 ? '当前客户端无权更新' : '更新服务暂时不可用'};
      checks.push({code,channel});
      return json(response, result, code);
    }
    if (pathname === '/api/update-install') {
      const chunks = [];
      for await (const chunk of request) chunks.push(chunk);
      const body = JSON.parse(Buffer.concat(chunks).toString('utf8'));
      if (body.prepare_version) {
        assert.ok(canPrepare);
        assert.deepEqual(body, {prepare_version:latest});
        preparations.push(body);
        packageStatus = 'preparing';
        accessOverride = {};
        if (dropReply) {
          dropReply = false;
          response.writeHead(200, {'Content-Type':'application/json', 'Content-Length':'80'});
          response.write('{"ok":true,', () => response.destroy());
          return;
        }
        return json(response, {ok:true, state:'prepare-started', version:latest});
      }
      assert.deepEqual(body, {version:latest});
      if (blockPackage) {
        return json(response, {error:'存在设备操作占用或恢复保留，请先处理', blocking_task_id:blockedTask}, 423);
      }
      installs.push({method:request.method, type:request.headers['content-type'], body});
      if (dropReply) {
        dropReply = false;
        response.writeHead(200, {'Content-Type':'application/json', 'Content-Length':'80'});
        response.write('{"ok":true,', () => response.destroy());
        return;
      }
      const reply = () => json(response, {ok:true, state:platform === 'windows' ? 'installer-opened' : 'install-started'});
      if (holdInstall) {
        holdInstall = false;
        deferredInstall = reply;
        return;
      }
      return reply();
    }
    if (pathname.startsWith('/api/update-')) errors.push('unexpected update route: ' + pathname);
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
    packageStatus = state;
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
  const prepareButton = element('update-prepare');
  assert.equal(await evaluate(prepareButton + '.checkVisibility()'), false, 'older servers cannot offer preparation');
  await press('update-prepare');
  assert.equal(installs.length + preparations.length, 0, 'a hidden preparation action never installs');
  assert.equal(await evaluate('document.activeElement.id'), 'update-close', 'the focused close control survives the first offer');
  assert.equal(await evaluate('document.querySelectorAll("#update-title").length'), 1);
  const obsolete = 'document.querySelectorAll("#update-web,#update-rollback,#update-open-web,#update-web-status").length';
  assert.equal(await evaluate(obsolete), 0);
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
  canPrepare = true;
  await press('decklab-version');
  const fullButton = element('update-open-installer');
  await until(fullButton + '.checkVisibility()', 'full package available after releasing the station');
  assert.equal(await evaluate(prepareButton + '.checkVisibility()'), true);
  assert.equal(await evaluate('DeckLabUI.clientId'), initialClient);
  assert.equal(await evaluate(obsolete), 0);
  assert.equal(await evaluate(element('update-download') + '.href'), fullPackageURL);
  const status = element('update-status')+'.textContent', notesBody = element('update-notes-body');
  assert.match(await evaluate(status), /Nexus 内部版/);
  await until(notesBody+'.querySelector("strong")?.textContent === "Verified changes"', 'safe release Markdown renders on first visit without opening the device assistant');
  assert.equal(await evaluate(notesBody+'.querySelector("code")?.textContent'), 'literal');
  assert.equal(await markdownRequests(),1,'rendering notes uses exactly one same-origin Markdown asset');
  assert.equal(await evaluate(notesBody+'.querySelectorAll("a,img,i[data-note]").length'), 0);
  assert.match(await evaluate(notesBody+'.textContent'), /<i data-note>raw text<\/i>/);
  await screenshot('choices.png');

  const dialog = element('update-dialog'), dialogText = dialog + '.innerText';
  assert.doesNotMatch(await evaluate(dialogText), /Control-C/);
  if (platform === 'darwin') {
    assert.match(await evaluate(dialogText), /「立即更新」会同时更新工位和已安装的菜单栏应用。/);
    assert.doesNotMatch(await evaluate(dialogText), /双击「安装 DeckLab」/);
    channel = 'offline';
    await press('update-check');
    await until(`/离线更新/.test(${status}) && !${fullButton}.checkVisibility()`, 'local Mac build has no remote channel');
    assert.match(await evaluate(status), /Apple 芯片版 DMG.*双击「安装 DeckLab」/);
    assert.equal(await evaluate(element('update-download') + '.checkVisibility()'), false);
    assert.equal(await evaluate(prepareButton + '.checkVisibility()'), false);
    assert.equal(await evaluate(element('update-command-row') + '.checkVisibility()'), false);
    assert.doesNotMatch(await evaluate(dialogText), /Control-C/);
    await screenshot('offline.png');
    await evaluate('DeckLabI18n.setLocale("en")');
    await press('update-check');
    await until(`/offline updates only.*Apple silicon DMG.*double-click Install DeckLab/.test(${status})`,
      'English offline DMG guidance');
    await evaluate('DeckLabI18n.setLocale("zh-CN")');
    foreground = true;
    await press('update-check');
    await until(`/启动终端.*Control-C.*自定义.*默认目录.*DMG.*双击「安装 DeckLab」/.test(${dialogText})`,
      'stop the Mac preview and preserve data before using the offline DMG');
    assert.equal(await evaluate(fullButton + '.checkVisibility()'), false);
    assert.equal(await evaluate(element('update-download') + '.checkVisibility()'), false);
    await rpc('Emulation.setDeviceMetricsOverride', {width:390, height:760, deviceScaleFactor:1, mobile:true});
    await paint();
    assert.ok(await evaluate(dialog + '.scrollWidth <= ' + dialog + '.clientWidth'));
    await screenshot('foreground-offline.png');
    await rpc('Emulation.setDeviceMetricsOverride', {width:1280, height:840, deviceScaleFactor:1, mobile:false});
    channel = 'missing';
    await press('update-check');
    await until(`/当前平台暂无可校验/.test(${status}) && !${fullButton}.checkVisibility()`, 'no Apple silicon package in latest release');
    assert.doesNotMatch(await evaluate(dialogText), /Control-C/);
    foreground = false;
  }
  channel = 'github';
  if (platform === 'darwin') {
    downloadURL = 'https://updates.example.test/decklab-1.20.0-macos-arm64-complete.zip';
    await press('update-check');
    await until(`/GitHub 正式版.*暂无可校验.*同渠道的新版 DMG.*双击「安装 DeckLab」/.test(${status}) && !${fullButton}.checkVisibility()`,
      'do not offer the previous ZIP as the new Mac release');
    assert.equal(await evaluate(element('update-download') + '.checkVisibility()'), false);
    assert.equal(await evaluate(prepareButton + '.checkVisibility()'), false);
  }
  downloadURL = 'data:text/plain,inert-download';
  await press('update-check');
  await until(`/GitHub 正式版/.test(${status}) && /暂无可校验/.test(${status}) && !${fullButton}.checkVisibility()`,
    'a legacy offer never substitutes for an unsafe installer');
  assert.equal(await evaluate(obsolete), 0);
  checkStatus = 503;
  await press('update-check');
  await until(`/更新服务暂时不可用/.test(${status}) && !${fullButton}.checkVisibility()`, 'temporary update service failure');
  checkStatus = 200; downloadURL = fullPackageURL;
  await press('update-check');
  await until(`${fullButton}.checkVisibility() && !${fullButton}.disabled`, 'restored package offer');
  await evaluate(`window.previousInstallButton=${fullButton}`);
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
  await evaluate(`previousInstallButton.click();${fullButton}.click()`);
  await paint();
  assert.match(await evaluate(status), /当前客户端无权更新/);
  assert.equal(await evaluate(`${fullButton}.checkVisibility()`), false);
  assert.equal(installs.length, 0, 'a stale offer must never submit an installation');
  await screenshot('access-denied.png');

  checkStatus = 200;
  await press('update-check');
  await until(`${fullButton}.checkVisibility() && !${fullButton}.disabled`, 'recovered permission');
  holdInstall = true;
  await evaluate(`${fullButton}.click(); ${fullButton}.click()`);
  await until(`${fullButton}.disabled && /下载/.test(${installStatus})`, 'package download');
  await wait(() => installs.length === 1, 'a single package install request');
  assert.deepEqual(installs, [{method:'POST', type:'application/json', body:{version:latest}}]);

  const checksAtStart = checks.length;
  await press('update-close');
  await press('decklab-version');
  await until(`${fullButton}.disabled && /下载/.test(${installStatus})`, 'reopen while the install POST is pending');
  await evaluate(`${fullButton}.click()`);
  assert.equal(installs.length, 1);
  assert.equal(checks.length, checksAtStart);
  deferredInstall();
  await readAccess('downloading');
  await until(`/下载/.test(${installStatus})`, 'download receipt');
  await readAccess('downloading', {}, 503);
  await until(`${fullButton}.disabled && !${refreshNotice}.checkVisibility()`, 'temporary API outage retains install state');
  for (const component of ['web','web-rollback','desktop','titanx']) {
    await readAccess('downloading', {web_component_version:latest,
      update_install_failure:{version:latest, component, error:'unrelated receipt'},
      update_install_status:{version:latest, component, state:'installed'}});
    assert.equal(await evaluate(fullButton+'.disabled'), true);
    assert.doesNotMatch(await evaluate(installStatus), /unrelated receipt|已安装/);
    assert.equal(await evaluate(refreshNotice + '.hidden'), true);
  }
  await readAccess('installing');
  await until(`/正在安装更新/.test(${installStatus}) && !/下载/.test(${installStatus})`, 'package installation receipt');
  assert.equal(await evaluate(fullButton + '.disabled'), true);
  assert.equal(await evaluate(refreshNotice + '.hidden'), true);
  await press('update-close');
  await press('decklab-version');
  await until(`${fullButton}.disabled && /正在安装更新/.test(${installStatus})`, 'reopen after installation was accepted');
  assert.equal(checks.length, checksAtStart);
  assert.equal(installs.length, 1);
  packageStatus = 'installed';
  await until(`!${refreshNotice}.hidden && ${fullButton}.hidden && /已安装/.test(${installStatus})`,
    'installation reports completion without a visibility change');
  assert.equal(await evaluate(element('web-refresh-label') + '.textContent'), 'DeckLab 服务端已更新');
  assert.equal(await evaluate(element('web-refresh-version') + '.textContent'), 'v' + latest);
  assert.equal(await evaluate(element('decklab-version') + '.textContent'), 'v' + baseline);
  for (const state of ['downloading', 'installing', 'installed']) {
    assert.ok(access.some(receipt => !receipt.update_install_status?.component
      && receipt.update_install_status?.state === state && receipt.package_version === receipt.version));
  }
  await press('update-close');
  await screenshot('refresh.png');

  const pageId = await evaluate('DeckLabUI.clientId');
  await press('web-refresh-page');
  await until(`window.DeckLabUI && DeckLabUI.clientId !== ${JSON.stringify(pageId)} &&
    ${element('decklab-version')}?.textContent === 'v${latest}' && ${refreshNotice}.hidden`, 'fresh page on the new package version');

  // The service can start reloading after accepting the update but before returning its response.
  packageStatus = '';
  const earlierFailure = {version:latest, updated:100, exit_code:1, error:'旧的失败回执'};
  accessOverride = {update_install_failure:earlierFailure, update_install_status:undefined};
  const beforeLostReply = await evaluate('DeckLabUI.clientId');
  await rpc('Page.navigate', {url:address});
  await until(`window.DeckLabUI && DeckLabUI.clientId !== ${JSON.stringify(beforeLostReply)} &&
    ${element('decklab-version')}?.textContent === 'v${baseline}'`, 'baseline before the interrupted response');
  await press('decklab-version');
  await until(`${fullButton}.checkVisibility() && !${fullButton}.disabled`, 'package offer before interrupted response');
  dropReply = true;
  await press('update-open-installer');
  await wait(() => installs.length === 2, 'accepted package install with dropped HTTP reply');
  const progressButton = element('update-check');
  await until(`${fullButton}.disabled && !${progressButton}.disabled && ${progressButton}.textContent === '检查进度'`,
    'browser follows an unknown submission outcome');
  await readAccess('downloading', {update_install_failure:earlierFailure, update_install_status:undefined});
  assert.doesNotMatch(await evaluate(installStatus), /旧的失败回执/, 'stale receipt does not resolve the new request');
  await evaluate(`${fullButton}.click(); ${fullButton}.click()`);
  assert.equal(installs.length, 2, 'an unknown response is not a reason to submit again');
  await readAccess('installing');
  await until(`/正在安装更新/.test(${installStatus})`, 'receipt from the original install after the response was lost');

  const activePage = await evaluate('DeckLabUI.clientId');
  await rpc('Page.navigate', {url:address});
  await until(`window.DeckLabUI && DeckLabUI.clientId !== ${JSON.stringify(activePage)} &&
    ${element('decklab-version')}?.textContent === 'v${baseline}'`, 'reload during package installation');
  await press('decklab-version');
  await until(`${element('update-check')}.textContent === '检查进度' && !${element('update-check')}.disabled &&
    /正在安装更新/.test(${installStatus})`, 'reloaded page follows the running install');
  await press('update-check');
  packageStatus = 'installed';
  await until(`!${refreshNotice}.hidden && /已安装/.test(${installStatus})`, 'verified original install completes after reload');
  assert.equal(installs.length, 2);

  await readAccess('', {update_install_failure:earlierFailure});
  await press('update-check');
  await until(`${fullButton}.checkVisibility() && !${fullButton}.disabled`, 'offer for a new attempt');
  dropReply = true;
  await press('update-open-installer');
  await wait(() => installs.length === 3, 'dropped reply to a later attempt');
  await until(`${progressButton}.textContent === '检查进度'`, 'follow the later attempt');
  await readAccess('', {update_install_failure:earlierFailure});
  assert.equal(await evaluate(fullButton + '.disabled'), true, 'stale failure cannot unlock a retry');
  await readAccess('', {update_install_failure:{...earlierFailure,updated:101,blocking_task_id:blockedTask}});
  await until(`!${fullButton}.disabled && /旧的失败回执/.test(${installStatus})`, 'new failure resolves the unconfirmed install');
  await until(element('update-review-blocking-task') + '?.checkVisibility()', 'late refusal also links the blocker');
  // Preparation is independent of the exclusive cutover. Losing the response
  // and reloading the page must never upgrade it into an installation.
  dropReply = true;
  await evaluate(`${prepareButton}.click(); ${prepareButton}.click(); ${fullButton}.click()`);
  await wait(() => preparations.length === 1, 'exactly one preparation');
  await readAccess('preparing');
  await until(`${fullButton}.disabled && /不会自动安装/.test(${installStatus})`, 'preparation keeps the installer disabled');
  const preparingPage = await evaluate('DeckLabUI.clientId');
  await rpc('Page.navigate', {url:address});
  await until(`window.DeckLabUI && DeckLabUI.clientId !== ${JSON.stringify(preparingPage)} &&
    ${element('decklab-version')}?.textContent === 'v${baseline}'`, 'reload during preparation');
  await press('decklab-version');
  await until(`${progressButton}.textContent === '检查进度' && /不会自动安装/.test(${installStatus})`, 'rejoin preparation');
  await readAccess('prepared');
  await until(`!${fullButton}.disabled && ${fullButton}.checkVisibility() && ${prepareButton}.disabled &&
    /已准备好/.test(${installStatus})`, 'wait for a separate cutover request');
  await press('update-close');
  await press('decklab-version');
  await until(`!${fullButton}.disabled && ${prepareButton}.disabled && /已准备好/.test(${installStatus})`, 'reopen a prepared update');
  await screenshot('prepared.png');
  assert.equal(installs.length, 3, 'preparation never posts an installation');
  blockPackage = true;
  await press('update-open-installer');
  await until(element('update-review-blocking-task') + '?.checkVisibility()', 'a task started after preparation blocks cutover');
  assert.equal(installs.length, 3);
  assert.equal(preparations.length, 1);
  blockPackage = false;
  await press('update-open-installer');
  await wait(() => installs.length === 4, 'manual cutover after the task is clear');
  await readAccess('prepared');
  assert.equal(await evaluate(fullButton + '.disabled'), true, 'a preparation receipt cannot finish a cutover');
  await readAccess('installed');
  await until(`/更新已安装/.test(${installStatus})`, 'manual installation after preparation');
  await press('update-close');
  // Another tab or the CLI installs the prepared package while this tab
  // misses the intermediate receipt. Only the actual package can finish it.
  const updatingPage = await evaluate('DeckLabUI.clientId');
  packageStatus = 'preparing';
  accessOverride = {};
  await rpc('Page.navigate', {url:address});
  await until(`window.DeckLabUI && DeckLabUI.clientId !== ${JSON.stringify(updatingPage)} &&
    ${element('decklab-version')}?.textContent === 'v${baseline}'`, 'rejoin external preparation');
  await press('decklab-version');
  await until(`/不会自动安装/.test(${installStatus})`, 'visible external preparation');
  await readAccess('installed', {package_version:baseline});
  assert.equal(await evaluate(progressButton + '.textContent'), '检查进度', 'a receipt cannot override the old package');
  await readAccess('installed', {update_install_status:{version:latest, state:'installed', component:'desktop'}});
  assert.equal(await evaluate(progressButton + '.textContent'), '检查进度', 'a desktop update is unrelated');
  await readAccess('installed');
  await until(`/更新已安装/.test(${installStatus})`, 'an external installation supersedes the missed preparation');
  assert.equal(await evaluate(status), '当前版本 v' + latest);
  await screenshot('external-install.png');
  assert.equal(installs.length, 4);
  assert.equal(preparations.length, 1);
  await press('update-close');
  historyMode = 'local';
  packageStatus = '';
  const localVersion = platform === 'linux' ? previous + '+local.g0123456789abcdef' : previous;
  accessOverride = {version:localVersion, package_version:localVersion, admin_signed_in:true};
  await rpc('Page.navigate', {url:address});
  await until(element('decklab-version') + '?.dataset.updateLabel === "有新版本 v' + historyTarget + '"', 'visible update badge');
  assert.equal(await evaluate('getComputedStyle(' + element('decklab-version') + ',"::after").content'), '"有新版本 v' + historyTarget + '"');
  await screenshot('available.png');
  await press('decklab-version');
  await until(fullButton + '?.checkVisibility() && !!' + element('update-older'), 'local history and installer');
  assert.match(await evaluate(status), /共 5 个版本/);
  const visibleVersions = 'Array.from(document.querySelectorAll(".update-release")).filter(el=>el.checkVisibility()).map(el=>el.querySelector("h3").firstChild.textContent)';
  assert.deepEqual(await evaluate(visibleVersions), changes.slice(0, 3).map(row => 'v' + row.version));
  assert.doesNotMatch(await evaluate(notesBody + '.textContent'), /docs\/modules|###|\[测试计划\]/);
  assert.equal(await evaluate(notesBody+'.querySelectorAll("a,img,i[data-note]").length'), 0);
  await paint();
  await screenshot('history.png');
  await evaluate(element('update-older') + '.querySelector("summary").click()');
  assert.deepEqual(await evaluate(visibleVersions), changes.map(row => 'v' + row.version));
  await rpc('Emulation.setDeviceMetricsOverride', {width:390, height:760, deviceScaleFactor:1, mobile:true});
  await paint();
  assert.equal(await evaluate(dialog + '.scrollWidth <= ' + dialog + '.clientWidth'), true);
  assert.equal(await evaluate(fullButton + '.getBoundingClientRect().bottom < innerHeight'), true);
  await screenshot('history-mobile.png');
  await rpc('Emulation.setDeviceMetricsOverride', {width:1280, height:840, deviceScaleFactor:1, mobile:false});
  historyMode = 'remote';
  await press('update-check');
  await until(element('update-blocker') + '?.checkVisibility() && !' + fullButton + '.checkVisibility()', 'remote update guidance');
  if (platform === 'darwin') {
    assert.match(await evaluate(element('update-instructions') + '.textContent'), /同渠道.*DMG.*双击「安装 DeckLab」/);
    assert.equal(await evaluate(element('update-download') + '.href'), fullPackageURL.replace(latest, historyTarget));
    assert.equal(await evaluate(element('update-command-row') + '.checkVisibility()'), false);
    assert.equal(await evaluate(element('update-command') + '.textContent'), '');
  }
  assert.doesNotMatch(await evaluate(dialogText), /Control-C/);
  await screenshot('remote.png');
  if (platform === 'darwin') {
    foreground = true;
    await evaluate('DeckLabI18n.setLocale("en")');
    await press('update-check');
    await until(`/Control-C.*terminal.*custom.*default folder.*DMG.*double-click Install DeckLab/.test(${dialogText})`,
      'English Mac preview guidance');
    assert.equal(await evaluate(element('update-download') + '.checkVisibility()'), true);
    assert.equal(await evaluate(fullButton + '.checkVisibility()'), false);
    await screenshot('foreground-manual-en.png');
    await evaluate('DeckLabI18n.setLocale("zh-CN")');
    foreground = false;
  }
  await press('update-close');
  historyMode = 'installed';
  accessOverride = {version:historyTarget, package_version:historyTarget, admin_signed_in:true};
  await rpc('Page.navigate', {url:address});
  await until(element('update-dismiss') + '?.checkVisibility()', 'installed changes appear after reload');
  assert.equal(await evaluate(status), '自 v' + previous + ' 以来的更新 · 共 5 个版本');
  assert.equal(await evaluate(element('update-title') + '.textContent'), '已更新到 v' + historyTarget);
  assert.equal(await evaluate(fullButton+'.checkVisibility()'), false);
  await screenshot('installed.png');
  await press('update-dismiss');
  const pageID = await evaluate('DeckLabUI.clientId');
  await rpc('Page.navigate', {url:address});
  await until('window.DeckLabUI && DeckLabUI.clientId !== ' + JSON.stringify(pageID) + ' && ' +
    element('decklab-version') + '?.textContent === "v' + historyTarget + '"', 'revisit after update');
  await paint();
  assert.equal(await evaluate(dialog + '.open'), false);
  assert.equal(installs.length, 4);
  assert.equal(preparations.length, 1);
  assert.deepEqual(errors, []);
  fs.writeFileSync(path.join(evidence, 'acceptance.json'), JSON.stringify({platform, checks, preparations, installs, access, lostReplyRecovered:true, markdown:{preloadedByShell:eager,beforeOffer,afterOffer:1},
    browser:(await rpc('Browser.getVersion')).product, screenshots:[...(platform === 'darwin' ? ['offline.png','foreground-offline.png','foreground-manual-en.png'] : []), 'choices.png','access-denied.png','refresh.png','prepared.png','external-install.png','available.png','history.png','history-mobile.png','remote.png','installed.png']}, null, 2) + '\n');
  console.log(`ok - Chromium validates ${platform} package updates, stale offers and interrupted installer responses`);
})().catch(error => { console.error(error); process.exitCode = 1; }).finally(async () => {
  if (socket) socket.close();
  await stopBrowser(chrome);
  if (server.listening) await new Promise(resolve => server.close(resolve));
  // Chromium subprocesses may finish writing after the browser process exits.
  await fs.promises.rm(profile, {recursive:true, force:true, maxRetries:10, retryDelay:100});
});
