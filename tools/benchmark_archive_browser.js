'use strict';
// The host timestamps the verified receipt on arrival, before this process closes Chromium.
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const readline = require('node:readline');
const {createHash} = require('node:crypto');
const {isIP} = require('node:net');
const {launchBrowser, stopBrowser} = require('./browser_launch');

// Only fixed, credential-free diagnostics may be printed to the caller.
class ProbeError extends Error {}

function expectedOrigin(settings) {
  const url = new URL(settings.browser_url);
  if (url.protocol !== 'http:' || isIP(url.hostname) !== 4 || url.href !== url.origin + '/' ||
      !settings.owner || !settings.key || !settings.serial || !settings.archive || !/^[0-9a-f]{64}$/.test(settings.sha256) ||
      !Number.isSafeInteger(settings.anchor) || settings.anchor < 0 ||
      !Number.isSafeInteger(settings.utf8_bytes) || settings.utf8_bytes < 1) {
    throw new ProbeError('Invalid browser benchmark settings');
  }
  return url.origin;
}

// This function is installed in each new document before the application runs.
function observeVisibleLine() {
  window.WebSocket = class { constructor() { throw Error('Read-only browser'); } };
  let previous = null;
  function frame() {
    const row = document.querySelector('#archive-content .archive-line[aria-current="true"]');
    if (row && row.checkVisibility({opacityProperty: true, visibilityProperty: true})) {
      const bounds = row.getBoundingClientRect();
      const textRange = document.createRange();
      textRange.selectNodeContents(row);
      // Probe the text extent, not just a blank portion of the enclosing full-width row.
      const visible = [...textRange.getClientRects()].some(rect => {
        const left = Math.max(rect.left, bounds.left, 0);
        const right = Math.min(rect.right, bounds.right, innerWidth);
        const top = Math.max(rect.top, bounds.top, 0);
        const bottom = Math.min(rect.bottom, bounds.bottom, innerHeight);
        return right > left && bottom > top &&
          row.contains(document.elementFromPoint((left + right) / 2, (top + bottom) / 2));
      });
      if (visible) {
        if (previous === row) {
          const index = [...row.parentNode.children].indexOf(row);
          window.decklabBenchmarkVisible(JSON.stringify({text: row.textContent, index}));
          return;
        }
        previous = row;
      } else {
        previous = null;
      }
    } else {
      previous = null;
    }
    requestAnimationFrame(frame);
  }
  requestAnimationFrame(frame);
}

function digest(text) {
  return createHash('sha256').update(text, 'utf8').digest('hex');
}

function verifyReceipt(settings, body, visible) {
  const validLine = line => line.off === settings.anchor && (line.file || body.file) === settings.archive;
  if (body.key !== settings.key || body.file !== settings.archive || !Array.isArray(body.lines) ||
      !Number.isSafeInteger(visible.index) || body.lines.filter(validLine).length !== 1 ||
      !body.lines[visible.index] || !validLine(body.lines[visible.index])) {
    throw new ProbeError('The selected archive row differs from the requested location');
  }
  const text = visible.text;
  if (typeof text !== 'string' || !text.trim() || body.lines[visible.index].text !== text ||
      Buffer.byteLength(text) !== settings.utf8_bytes || digest(text) !== settings.sha256) {
    throw new ProbeError('Visible archive content differs from the pinned source');
  }
}

async function measure(settings) {
  const origin = expectedOrigin(settings);
  const profile = fs.mkdtempSync(path.join(os.tmpdir(), 'decklab-bench-chromium-'));
  let chrome, socket, input, deadline, interrupt, cancelled = false;
  const cancel = () => {
    cancelled = true;
    if (interrupt) interrupt(new ProbeError('Browser measurement cancelled'));
    else if (chrome) chrome.kill('SIGTERM');
  };
  process.once('SIGTERM', cancel);
  process.once('SIGINT', cancel);
  try {
    const browser = await launchBrowser(profile, ['--disable-background-networking', '--no-proxy-server']);
    chrome = browser.chrome;
    if (cancelled) throw new ProbeError('Browser measurement cancelled');
    const debuggerUrl = 'http://127.0.0.1:' + browser.port;
    const version = await (await fetch(debuggerUrl + '/json/version')).json();
    const pages = await (await fetch(debuggerUrl + '/json/list')).json();
    socket = new WebSocket(pages.find(tab => tab.type === 'page').webSocketDebuggerUrl);
    await new Promise((resolve, reject) => {socket.onopen = resolve; socket.onerror = reject;});

    let nextId = 0, responseId, archive, visible;
    let resolveReceipt, rejectReceipt;
    const receipt = new Promise((resolve, reject) => {resolveReceipt = resolve; rejectReceipt = reject;});
    interrupt = rejectReceipt;
    receipt.catch(() => {}); // CDP may fail before the parent sends GO.
    const pending = new Map();
    function rpc(method, params = {}) {
      return new Promise((resolve, reject) => {
        const id = ++nextId;
        pending.set(id, {resolve, reject});
        socket.send(JSON.stringify({id, method, params}));
      });
    }
    function finish() {
      if (!archive || !visible) return;
      verifyReceipt(settings, archive, visible);
      resolveReceipt({visible_ns: visible.ns, sha256: settings.sha256,
        utf8_bytes: settings.utf8_bytes, browser: version.Browser});
    }

    async function event(method, params) {
      if (method === 'Fetch.requestPaused') {
        const {requestId, request} = params;
        if (request.method !== 'GET' || new URL(request.url).origin !== origin) {
          await rpc('Fetch.failRequest', {requestId, errorReason: 'BlockedByClient'});
          return;
        }
        // Only the isolated guest receives this short-lived owner's credentials.
        const headers = Object.entries(request.headers).filter(([k]) => k.toLowerCase() !== 'authorization')
          .map(([name, value]) => ({name, value}));
        headers.push({name: 'Authorization', value: 'Bearer ' + settings.owner});
        await rpc('Fetch.continueRequest', {requestId, headers});
      } else if (method === 'Network.responseReceived') {
        const url = new URL(params.response.url);
        const query = url.searchParams;
        if (url.origin !== origin || url.pathname !== '/api/log' || query.get('view') !== 'preview' ||
            query.get('file') !== settings.archive || query.get('off') !== String(settings.anchor) ||
            query.get('serial') !== settings.serial || query.get('key') !== settings.key) return;
        if (params.response.status !== 200) throw new ProbeError('Archive preview did not return HTTP 200');
        responseId = params.requestId;
      } else if (method === 'Network.loadingFinished' && params.requestId === responseId) {
        const data = await rpc('Network.getResponseBody', {requestId: responseId});
        archive = JSON.parse(data.base64Encoded ? Buffer.from(data.body, 'base64').toString('utf8') : data.body);
        finish();
      } else if (method === 'Runtime.bindingCalled' && params.name === 'decklabBenchmarkVisible') {
        visible = {...JSON.parse(params.payload), ns: process.hrtime.bigint().toString()};
        finish();
      }
    }
    socket.onmessage = ({data}) => {
      const msg = JSON.parse(data);
      if (msg.id && pending.has(msg.id)) {
        const handler = pending.get(msg.id);
        pending.delete(msg.id);
        if (msg.error) handler.reject(new Error('Chromium rejected a debugger request'));
        else handler.resolve(msg.result);
      } else if (msg.method) {
        event(msg.method, msg.params).catch(rejectReceipt);
      }
    };
    socket.onclose = () => {
      const error = new Error('Chromium debugger disconnected');
      for (const {reject} of pending.values()) reject(error);
      pending.clear();
      rejectReceipt(error);
    };
    await rpc('Runtime.enable');
    await rpc('Runtime.addBinding', {name: 'decklabBenchmarkVisible'});
    await rpc('Page.enable');
    await rpc('Network.enable');
    await rpc('Network.setCacheDisabled', {cacheDisabled: true});
    await rpc('Network.setBypassServiceWorker', {bypass: true});
    await rpc('Fetch.enable', {patterns: [{urlPattern: '*', requestStage: 'Request'}]});
    await rpc('Emulation.setDeviceMetricsOverride', {width: 1440, height: 960, deviceScaleFactor: 1, mobile: false});
    await rpc('Page.addScriptToEvaluateOnNewDocument', {source: '(' + observeVisibleLine.toString() + ')()'});
    input = readline.createInterface({input: process.stdin});
    input.on('line', line => {if (line === 'CANCEL') cancel();});
    const start = input[Symbol.asyncIterator]().next();
    process.stdout.write('READY\n');
    const signal = await Promise.race([start, receipt]);
    if (signal.value !== 'GO') throw new ProbeError('Browser measurement cancelled');
    const url = new URL(origin);
    url.hash = new URLSearchParams({device: settings.serial, log: settings.archive, at: settings.anchor});
    deadline = setTimeout(() => rejectReceipt(new ProbeError('Timed out waiting for the visible archive row')), 35000);
    await Promise.race([rpc('Page.navigate', {url: url.href}), receipt]);
    const result = await receipt;
    process.stdout.write(JSON.stringify(result) + '\n');
  } finally {
    clearTimeout(deadline);
    process.removeListener('SIGTERM', cancel);
    process.removeListener('SIGINT', cancel);
    if (input) input.close();
    if (socket) socket.close();
    if (chrome) await stopBrowser(chrome);
    fs.rmSync(profile, {recursive: true, force: true, maxRetries: 5, retryDelay: 100});
  }
}

if (require.main === module) {
  Promise.resolve().then(() => measure(JSON.parse(fs.readFileSync(process.argv[2], 'utf8'))))
    // Emit neither the source line nor credentials or URLs from transport diagnostics.
    .catch(error => {
      console.error(error instanceof ProbeError ? error.message : 'Chromium did not verify the archive row');
      process.exitCode = 1;
    });
}
