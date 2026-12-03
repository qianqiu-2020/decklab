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
const evidence = path.join(root, 'build', platform === 'linux' ? 'web-component-browser' : 'web-component-browser-windows');
const profile = fs.mkdtempSync(path.join(os.tmpdir(), 'decklab-web-component-browser-'));
const baseline = '1.19.116', latest = '1.20.0';
const fullPackageURL = platform === 'linux' ? 'https://updates.example.test/decklab_1.20.0_amd64.deb'
  : 'https://updates.example.test/decklab-1.20.0-windows-x64-setup.exe';
const installs = [], access = [], errors = [];
const mime = new Map([['.html', 'text/html'], ['.js', 'text/javascript'], ['.mjs', 'text/javascript'],
  ['.css', 'text/css'], ['.svg', 'image/svg+xml'], ['.png', 'image/png'], ['.woff2', 'font/woff2']]);
let webStatus = '', chrome, socket;

function json(response, payload, status = 200) {
  response.writeHead(status, {'Content-Type':'application/json', 'Cache-Control':'no-store'});
  response.end(JSON.stringify(payload));
}

const server = http.createServer(async (request, response) => {
  try {
    const {pathname} = new URL(request.url, 'http://127.0.0.1');
    if (pathname === '/api/access') {
      const result = {version:baseline, package_version:baseline, collector_version:baseline,
        web_component_version:webStatus === 'installed' ? latest : baseline};
      if (webStatus) result.update_install_status = {version:latest, component:'web', state:webStatus};
      access.push(result);
      return json(response, result);
    }
    if (pathname === '/api/update-check') {
      return json(response, {current:baseline, latest, available:true, platform, channel:'github',
        local_install:true, package:{url:fullPackageURL}, notes:'- Fixture release notes',
        web_component:{version:latest, size:123456, can_install:webStatus !== 'installed'}});
    }
    if (pathname === '/api/update-install') {
      const chunks = [];
      for await (const chunk of request) chunks.push(chunk);
      const body = JSON.parse(Buffer.concat(chunks).toString('utf8'));
      installs.push({method:request.method, type:request.headers['content-type'], body});
      if (body.component === 'web') {
        webStatus = 'downloading';
        return json(response, {ok:true, state:'install-started', component:'web'});
      }
      return json(response, {ok:true, state:platform === 'linux' ? 'install-started' : 'installer-opened'});
    }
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
    response.writeHead(200, {'Content-Type':mime.get(path.extname(target)) || 'application/octet-stream'});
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
  async function readAccess(state) {
    const previous = access.length;
    webStatus = state;
    // Invoke the same visible-tab check used by the periodic access poll.
    await wait(async () => {
      if (access.slice(previous).some(receipt => receipt.update_install_status?.state === state)) return true;
      await evaluate('document.dispatchEvent(new Event("visibilitychange"))');
      return false;
    }, 'access receipt for ' + state);
  }
  async function screenshot(filename) {
    const result = await rpc('Page.captureScreenshot', {format:'png'});
    fs.writeFileSync(path.join(evidence, filename), Buffer.from(result.data, 'base64'));
  }

  fs.mkdirSync(evidence, {recursive:true});
  await rpc('Runtime.enable');
  await rpc('Page.enable');
  await rpc('Page.addScriptToEvaluateOnNewDocument', {source:"localStorage.setItem('decklab-language', 'zh-CN')"});
  await rpc('Emulation.setDeviceMetricsOverride', {width:1280, height:840, deviceScaleFactor:1, mobile:false});
  await rpc('Page.navigate', {url:address});
  await until(element('decklab-version') + `?.textContent === 'v${baseline}'`, 'initial package version');
  assert.equal(await evaluate(refreshNotice + '.hidden'), true);
  await press('decklab-version');
  const webButton = element('update-open-web'), fullButton = element('update-open-installer');
  await until(`${webButton} && ${webButton}.checkVisibility() && !${webButton}.disabled`, 'web-only offer');
  assert.equal(await evaluate(webButton + '.textContent.trim()'), '仅更新网页');
  assert.match(await evaluate(element('update-web-summary') + '.textContent'), /v1\.20\.0 · 120\.6 KB/);
  assert.equal(await evaluate(fullButton + '.checkVisibility()'), true);
  assert.equal(await evaluate(element('update-download') + '.href'), fullPackageURL);
  await screenshot('choices.png');

  await press('update-open-web');
  await until(`${webButton}.disabled && ${fullButton}.disabled && /下载/.test(${installStatus})`, 'web download');
  await wait(() => installs.length === 1, 'web-only install request');
  assert.deepEqual(installs, [{method:'POST', type:'application/json', body:{version:latest, component:'web'}}]);

  await readAccess('downloading');
  await until(`/下载/.test(${installStatus})`, 'download receipt');
  assert.equal(await evaluate(refreshNotice + '.hidden'), true);
  await readAccess('installing');
  await until(`/安装|更新网页/.test(${installStatus}) && !/下载/.test(${installStatus})`, 'web installation receipt');
  assert.equal(await evaluate(fullButton + '.disabled'), true);
  assert.equal(await evaluate(refreshNotice + '.hidden'), true);
  await readAccess('installed');
  await until(`!${refreshNotice}.hidden && /刷新|完成|已安装|已更新/.test(${installStatus})`, 'completed web-only refresh');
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
  assert.deepEqual(errors, []);
  fs.writeFileSync(path.join(evidence, 'acceptance.json'), JSON.stringify({installs, access,
    browser:(await rpc('Browser.getVersion')).product, screenshots:['choices.png','refresh.png']}, null, 2) + '\n');
  console.log(`ok - Chromium separates ${platform} web-only and full updates, observes each web receipt, and reloads without a package or collector version change`);
})().catch(error => { console.error(error); process.exitCode = 1; }).finally(async () => {
  if (socket) socket.close();
  await stopBrowser(chrome);
  if (server.listening) await new Promise(resolve => server.close(resolve));
  fs.rmSync(profile, {recursive:true, force:true});
});
