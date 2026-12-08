'use strict';
const {readAsset} = require('../tests/browser_assets');
// Measure the shipped directory renderer with an in-memory /api/devices fixture.
// Node 22+ and a local Chromium; no collector, board or application server.
// Each round populates an empty grid, refreshes identical data, then changes one
// log line. DOM totals count grid-subtree mutations and whole-card moves.
// through_layout_ms ends at a forced layout read. renderer_thread_ms measures
// Chrome's main-thread CPU between the surrounding DevTools metric snapshots.
const fs = require('node:fs');
const http = require('node:http');
const os = require('node:os');
const path = require('node:path');
const {createHash} = require('node:crypto');
const {parseArgs} = require('node:util');
const {launchBrowser, stopBrowser} = require('./browser_launch');

const root = path.resolve(__dirname, '..');

function installFixture() {
  const grid = document.getElementById('grid');
  let reply, finish, boards, count, populatedBoard;
  const now = Math.floor(Date.now() / 1000);
  // Hold the wall clock fixed within the experiment; performance.now remains real.
  Date.now = () => now * 1000;
  const noop = () => {};
  const directory = window.DeckLabDevices.create({
    byId: id => document.getElementById(id), age: window.DeckLabUI.age,
    fetch: async url => {
      if (url !== '/api/devices') throw new Error('Unexpected fixture request');
      return {ok:true, json: async () => reply};
    },
    open: noop, loadSessions: noop, loadActivity: () => finish(), getView: () => null,
  });
  function device(i) {
    const id = String(i).padStart(4, '0');
    const memory = {used_kib: 2 * 1024 ** 2, total_kib: 8 * 1024 ** 2, percent: 25};
    const disk = {used_kib: 4 * 1024 ** 2, total_kib: 32 * 1024 ** 2, percent: 12.5};
    const trend = Array.from({length: 60}, (_, j) =>
      [now - (60 - j) * 60, 20 + j % 10, 25, 12.5]);
    return {
      key: 'example-' + id, serial: 'EXAMPLE-' + id, label: 'Board ' + id,
      alive: true, state: 'online', hostname: 'test-' + id,
      dev: '/dev/example-' + id, by_path: '/fixture/port-' + id,
      connection_id: 'connection-' + id, last_health_check: now - 15,
      serial_health: {status: 'ok', last_success: now - 75}, info: {},
      recent_output: [0, 1, 2].map(n => ({at: now - 10 + n, text: 'Example log line ' + n})),
      system_usage: {sampled_at: now - 60, source: 'ssh', cpu: 20,
        cpu_cores: {used: 1.6, total: 8}, disk, memory, trend},
    };
  }
  window.prepareGrid = function (size, scenario) {
    if (count !== size) {
      count = size;
      boards = Array.from({length: count}, (_, i) => device(i));
    }
    reply = {devices: scenario === 'clear' ? [] : structuredClone(boards)};
    if (scenario === 'one') reply.devices[count - 1].recent_output[2].text = 'Changed last log line';
    if (scenario === 'populate') populatedBoard = new WeakRef(reply.devices[0]);
  };
  // At the forced GC boundary the directory has received two newer snapshots.
  window.retainsPopulatedBoard = () => populatedBoard.deref() !== undefined;
  window.pollGrid = async function () {
    const records = [];
    const observer = new MutationObserver(changes => { records.push(...changes); });
    observer.observe(grid, {subtree: true, childList: true, attributes: true, characterData: true});
    const start = performance.now();
    await new Promise(resolve => { finish = resolve; directory.poll(); });
    // Allow translation observers and other poll microtasks to finish.
    await Promise.resolve();
    const beforeLayout = performance.now();
    const last = grid.lastElementChild;
    const bounds = last && last.getBoundingClientRect();
    const end = performance.now();
    records.push(...observer.takeRecords());
    observer.disconnect();
    if (grid.querySelectorAll(':scope > .dev').length !== reply.devices.length ||
        !bounds || bounds.width <= 0 || bounds.height <= 0) throw new Error('Directory did not render');
    if (reply.devices.length) {
      const expected = reply.devices.at(-1).recent_output[2].text;
      if (!last.querySelector('.device-activity').textContent.includes(expected)) {
        throw new Error('Last board did not show the requested log line');
      }
    }
    let cardInserts = 0, cardRemovals = 0;
    for (const change of records) {
      if (change.target !== grid || change.type !== 'childList') continue;
      for (const node of change.addedNodes) if (node.classList?.contains('dev')) cardInserts++;
      for (const node of change.removedNodes) if (node.classList?.contains('dev')) cardRemovals++;
    }
    return {render_ms: beforeLayout - start, layout_flush_ms: end - beforeLayout,
      through_layout_ms: end - start, grid_mutations: records.length, card_inserts: cardInserts,
      card_removals: cardRemovals};
  };
}

function serveFixture(source) {
  const assets = path.basename(source) === 'static' ? source : path.join(source, 'static');
  const index = path.join(path.dirname(assets), 'index.html');
  const hasPage = fs.existsSync(index);
  const template = fs.readFileSync(hasPage ? index : path.join(root, 'index.html'), 'utf8');
  const scripts = ['/static/i18n.js', '/static/ui-common.js'];
  if (fs.existsSync(path.join(path.dirname(assets), 'vendor/preact/preact.umd.js'))) {
    scripts.push('/vendor/preact/preact.umd.js');
  }
  for (const companion of ['device-overview.js', 'device-card.js']) {
    const url = '/static/' + companion;
    if (hasPage ? template.includes('src="' + url + '"') : fs.existsSync(path.join(assets, companion))) {
      scripts.push(url);
    }
  }
  scripts.push('/static/devices.js');
  const inject = '<script>localStorage.setItem("decklab-language","zh-CN")</script>' +
    scripts.map(file => '<script src="' + file + '"></script>').join('') +
    '<script>(' + installFixture.toString() + ')()</script>';
  let html = template.replace(/<script\b[^>]*>[\s\S]*?<\/script>/gi, '')
    .replace(/<link[^>]*href="vendor\/xterm\.css"[^>]*>/i, '').replace('</body>', inject + '</body>');
  if (!hasPage && !scripts.includes('/vendor/preact/preact.umd.js') && !html.includes('id="device-search"')) {
    html = html.replace('<div id="device-filters"></div>',
      '<div id="device-filters"><input id="device-search"><select id="device-filter"><option value="all">all</option></select>' +
      '<select id="device-sort"><option value="status">status</option></select></div>' +
      '<div hidden><span id="count-online"></span><span id="count-history"></span><span id="count-pending"></span></div>');
  }
  const routes = new Map([['/', ['text/html', html]]]);
  const types = {js: 'text/javascript', css: 'text/css', svg: 'image/svg+xml', png: 'image/png'};
  for (const route of [...scripts, '/static/app.css', '/static/icons.svg', '/static/decklab.svg', '/static/decklab.png']) {
    routes.set(route, [types[route.split('.').pop()], readAsset(route, path.dirname(assets))]);
  }
  const server = http.createServer((req, res) => {
    const item = routes.get(req.url);
    if (!item || req.method !== 'GET') { res.writeHead(404).end(); return; }
    res.writeHead(200, {'Content-Type': item[0]}).end(item[1]);
  });
  const hash = createHash('sha256').update(routes.get('/static/devices.js')[1]).digest('hex');
  const scriptHashes = Object.fromEntries(scripts.map(file => [file, createHash('sha256').update(routes.get(file)[1]).digest('hex')]));
  return {server, hash, scriptHashes};
}

async function connect(port, address) {
  const tab = await (await fetch('http://127.0.0.1:' + port + '/json/new?' + encodeURIComponent(address),
    {method: 'PUT'})).json();
  const socket = new WebSocket(tab.webSocketDebuggerUrl);
  await new Promise((resolve, reject) => { socket.onopen = resolve; socket.onerror = reject; });
  let nextId = 0;
  const pending = new Map();
  socket.onmessage = event => {
    const msg = JSON.parse(event.data), task = pending.get(msg.id);
    if (!task) return;
    pending.delete(msg.id);
    clearTimeout(task.timer);
    if (msg.error) task.reject(new Error(msg.error.message));
    else task.resolve(msg.result);
  };
  function rpc(method, params = {}) {
    const id = ++nextId;
    return new Promise((resolve, reject) => {
      const timer = setTimeout(() => { pending.delete(id); reject(new Error(method + ' timed out')); }, 30000);
      pending.set(id, {resolve, reject, timer});
      socket.send(JSON.stringify({id, method, params}));
    });
  }
  async function evaluate(expression) {
    const result = await rpc('Runtime.evaluate', {expression, awaitPromise: true, returnByValue: true});
    if (result.exceptionDetails) throw new Error(result.exceptionDetails.exception?.description || result.exceptionDetails.text);
    return result.result.value;
  }
  async function cpuTime() {
    const {metrics} = await rpc('Performance.getMetrics');
    const metric = metrics.find(m => m.name === 'ThreadTime');
    if (!metric || !Number.isFinite(metric.value)) throw new Error('Chromium did not report renderer thread time');
    return metric.value * 1000;
  }
  return {rpc, evaluate, socket, cpuTime};
}

function summarize(rows) {
  const stats = {};
  for (const name of Object.keys(rows[0])) {
    const values = rows.map(row => row[name]).sort((a, b) => a - b);
    stats[name] = {p50: +values[Math.ceil(values.length * .5) - 1].toFixed(3),
      p95: +values[Math.ceil(values.length * .95) - 1].toFixed(3)};
  }
  return stats;
}

async function main() {
  const {values} = parseArgs({options: {source: {type: 'string', default: root}, samples: {type: 'string', default: '15'},
    sizes: {type: 'string', default: '4,64,256'}, output: {type: 'string'}, help: {type: 'boolean'}}});
  if (values.help) {
    console.log('node tools/benchmark_device_grid.js [--source ROOT_OR_STATIC] [--sizes 4,64,256] [--samples 15] [--output result.json]');
    return;
  }
  const sizes = values.sizes.split(',').map(Number), samples = Number(values.samples);
  if (!Number.isInteger(samples) || samples < 1 || samples > 1000 ||
      !sizes.every(n => Number.isInteger(n) && n > 0 && n <= 4096)) throw new Error('Invalid grid size or sample count');
  const {server, hash, scriptHashes} = serveFixture(path.resolve(values.source));
  const profile = fs.mkdtempSync(path.join(os.tmpdir(), 'decklab-device-grid-'));
  let chrome, client;
  try {
    await new Promise((resolve, reject) => { server.once('error', reject); server.listen(0, '127.0.0.1', resolve); });
    const address = 'http://127.0.0.1:' + server.address().port;
    const browser = await launchBrowser(profile, ['--window-size=1440,1000']);
    chrome = browser.chrome;
    client = await connect(browser.port, 'about:blank');
    await client.rpc('Performance.enable', {timeDomain: 'threadTicks'});
    await client.rpc('Emulation.setDeviceMetricsOverride', {width: 1440, height: 1000, deviceScaleFactor: 1, mobile: false});
    await client.rpc('Page.navigate', {url: address});
    const deadline = Date.now() + 10000;
    while (!await client.evaluate('typeof window.pollGrid === "function" && document.readyState === "complete"')) {
      if (Date.now() >= deadline) throw new Error('Grid fixture did not load');
      await new Promise(resolve => setTimeout(resolve, 25));
    }
    const version = (await client.rpc('Browser.getVersion')).product;
    const result = {chromium: version, devices_sha256: hash, scripts_sha256: scriptHashes,
      samples, locale: 'zh-CN', viewport: [1440, 1000], sizes: {}, raw: {}, retained: {}};
    for (const size of sizes) {
      const cases = {populate: [], unchanged: [], one: []};
      for (let i = 0; i <= samples; i++) {
        // The first trip warms the browser. Each populate sample starts with an empty DOM.
        for (const scenario of ['clear', 'populate', 'unchanged', 'one']) {
          await client.evaluate('prepareGrid(' + size + ',' + JSON.stringify(scenario) + ')');
          const cpu = await client.cpuTime();
          const row = await client.evaluate('pollGrid()');
          row.renderer_thread_ms = (await client.cpuTime()) - cpu;
          if (i > 0 && scenario !== 'clear') cases[scenario].push(row);
        }
      }
      result.sizes[size] = Object.fromEntries(Object.entries(cases).map(([scenario, rows]) => [scenario, summarize(rows)]));
      result.raw[size] = cases;
      await client.rpc('HeapProfiler.collectGarbage');
      const {metrics} = await client.rpc('Performance.getMetrics');
      result.retained[size] = {
        js_heap_bytes: metrics.find(row => row.name === 'JSHeapUsedSize').value,
        retains_old_snapshot: await client.evaluate('retainsPopulatedBoard()'),
        ...await client.rpc('Memory.getDOMCounters'),
      };
      console.error('Measured ' + size + ' boards, ' + samples + ' rounds per scenario');
    }
    const json = JSON.stringify(result, null, 2) + '\n';
    if (values.output) fs.writeFileSync(values.output, json);
    else process.stdout.write(json);
  } finally {
    if (client) client.socket.close();
    await stopBrowser(chrome);
    server.closeAllConnections();
    await new Promise(resolve => server.close(resolve));
    fs.rmSync(profile, {recursive: true, force: true});
  }
}

main().catch(error => { console.error(error.message); process.exitCode = 1; });
