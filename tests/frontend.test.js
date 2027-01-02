require('./release-desktop.test.js');
require('./release-layers.test.js');
require('./initial-user.test.js');
require('./desktop-entry.test.js');
require('./serial-progress.test.js');
require('./board-control.test.js');
require('./station-plan.test.js');
require('./station-status.test.js');
require('./board-links.test.js');
// Use an extra core in CI. Both entry points always run the complete suite.
if (process.argv.includes('--parallel-flashing')) {
  const runtime = process.execArgv.filter(flag => flag === '--no-opt');
  const flash = require('node:child_process').spawn(process.execPath,
    [...runtime, require.resolve('./flashing.test.js')], {stdio:'inherit'});
  flash.on('exit', (code, signal) => {
    if (code !== 0) {
      console.error('Flashing suite failed:', signal || code);
      process.exitCode = 1;
    }
  });
} else {
  require('./flashing.test.js');
}
require('./device-order.test.js');
'use strict';

// 无浏览器、无网络、无 tty：执行页面原脚本，用可控的延迟模拟最危险的交错。
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const {readAsset} = require('./browser_assets');
const {prepareElements, loadPreact} = require('./preact-dom');
require('./i18n.test.js');
const { TextDecoder } = require('node:util');

// Compile each bundle once. Every fixture still gets its own globals, DOM and timers.
const staticDir = path.join(__dirname, '..', 'static');
const commonScript = new vm.Script(fs.readFileSync(path.join(staticDir, 'ui-common.js'), 'utf8'), {filename:'index.html'});
const taskScript = new vm.Script(readAsset('static/tasks.js').toString(), {filename:'tasks.js'});
const appScript = new vm.Script(fs.readFileSync(path.join(staticDir, 'app.js'), 'utf8')
  .replace(/\bimport\(url\)/g, 'importBrowserModule(url)'), {filename:'app.js'});

class Element {
  constructor(tag = 'div') {
    this.tagName = tag; this.children = []; this.events = {};
    this.dataset = {}; this.style = {setProperty(name,value) { this[name]=value; }}; this.hidden = false;
    this.checked = true; this.disabled = false; this.value = ''; this._text = ''; this.files = []; this.onclick = null;
    this.attributes = {};
    if (tag === 'input') this.checked = false;
    if (tag === 'details') { this.open = false; this.ontoggle = null; }
    const classes = new Set();
    this.classList = {
      contains: name => classes.has(name),
      toggle(name, force) {
        const present = force === undefined ? !classes.has(name) : !!force;
        if (present) classes.add(name); else classes.delete(name);
        return present;
      },
      remove: name => classes.delete(name),
    };
  }
  set textContent(value) {
    for (const child of this.children) child.parentNode = null;
    this._text = value; this.children = [];
    this._textNode = value ? { nodeType: 3, nodeValue: String(value) } : null;
  }
  get textContent() { return String(this._text) + this.children.map(child => child.textContent || '').join(''); }
  get firstChild() { return this._textNode || this.children[0] || null; }
  set innerHTML(value) { this.textContent = value; }
  appendChild(child) { return this.insertBefore(child, null); }
  insertBefore(child, before) {
    if (child.parentNode) child.remove();
    const position = before ? this.children.indexOf(before) : this.children.length;
    if (this.tagName === 'select' && child.tagName === 'option' && !this.children.length) this.value = child.value;
    this.children.splice(position, 0, child);
    child.parentNode = this;
    return child;
  }
  addEventListener(name, fn) { (this.events[name] ||= []).push(fn); }
  removeEventListener(name, fn) {
    this.events[name] = (this.events[name] || []).filter(listener => listener !== fn);
  }
  setAttribute(name, value) {
    this.attributes[name] = String(value);
    if (name.startsWith('data-')) this.dataset[dataKey(name)] = String(value);
    if (this.tagName === 'a' && (name === 'href' || name === 'download')) this[name] = String(value);
  }
  getAttribute(name) { return this.attributes[name] ?? null; }
  emit(name, event = {type:name, target:this, currentTarget:this}) {
    for (const fn of this.events[name] || []) fn.call(this, event);
  }
  click() { if (!this.disabled) this.emit('click', { type: 'click', target:this, currentTarget:this, stopPropagation() {} }); }
  focus() {}
  scrollTo({top}) { this.scrollTop = top; }
  scrollIntoView(options) { this.scrolled = options || true; }
  select() {}
  remove() {
    this.removed = true;
    if (this.parentNode) {
      const siblings = this.parentNode.children, index = siblings.indexOf(this);
      if (index >= 0) siblings.splice(index, 1);
      this.parentNode = null;
    }
  }
  removeAttribute(name) {
    delete this.attributes[name];
    if (name.startsWith('data-')) delete this.dataset[dataKey(name)];
  }
  matches(selector) {
    if (selector.includes(':popover-open')) throw new SyntaxError('Popover not supported');
    return selector === '.action-menu[popover]' && this.getAttribute('popover') !== null
      || selector === '[data-menu-open]' && this.getAttribute('data-menu-open') !== null;
  }
  querySelector() { return this.head ||= new Element(); }
  show() { this.open = true; }
  showModal() { this.open = true; }
  close() { this.open = false; }
}

function dataKey(name) {
  return name.slice(5).replace(/-([a-z])/g, (_, letter) => letter.toUpperCase());
}

prepareElements(Element);
Element.prototype.title = '';
Element.prototype.onchange = null;
Element.prototype.onkeydown = null;
Element.prototype.oninput = null;
Element.prototype.onsubmit = null;
Element.prototype.onpaste = null;
Element.prototype.onblur = null;
Element.prototype.readOnly = false;

function harness(options = {}) {
  const elements = new Map();
  function findId(node, id) {
    if (node?.getAttribute?.('id') === id) return node;
    for (const child of node?.children || []) {
      const found = findId(child, id);
      if (found) return found;
    }
  }
  const get = id => {
    if (id.startsWith('board-tests-') && id !== 'board-tests-dialog') {
      const field = findId(elements.get('board-tests-dialog'), id);
      if (field) return field;
    }
    if (id === 'b-settings' || id === 'settings-activation-details') {
      const field = findId(id === 'b-settings' ? elements.get('workbench-actions') : document.body, id);
      if (field) return field;
    }
    if (id.startsWith('device-') || id.startsWith('count-')) {
      const control = findId(elements.get('device-filters'), id) || findId(elements.get('device-overview'), id);
      if (control) return control;
    }
    const record = findId(elements.get('d-records'), id);
    if (record) return record;
    if (id.startsWith('ft-') && id !== 'ft-review-dialog') {
      const field = findId(elements.get(id.startsWith('ft-review-') ? 'ft-review-dialog' : 'file-transfer-dialog'), id);
      if (field) return field;
    }
    if (id.startsWith('update-') && id !== 'update-dialog' || id.startsWith('web-refresh-') && id !== 'web-refresh-notice') {
      const field = findId(elements.get(id.startsWith('update-') ? 'update-dialog' : 'web-refresh-notice'), id);
      if (field) return field;
    }
    if (id.startsWith('diagnostics-') && id !== 'diagnostics-dialog') {
      const field = findId(elements.get('diagnostics-dialog'), id);
      if (field) return field;
    }
    if (id === 'conn-dot' || id === 'conn-txt') {
      const field = findId(elements.get('b-system-diagnostics'), id);
      if (field) return field;
    }
    if (id.startsWith('terminal-search')) {
      const control = findId(elements.get('terminal-search-area'), id);
      if (control) return control;
    }
    const workspaceControlHosts = {'b-device-pane':'device-pane-toggle', 'device-pane-icon':'device-pane-toggle',
      'b-reidentify':'terminal-serial-conflict', 'b-view-reconnect':'terminal-serial-conflict',
      'b-home':'device-directory-home', 'b-close':'device-directory-close',
      'b-records':'terminal-primary-tools', 'b-boot-compare':'terminal-primary-tools', 'b-tasks':'terminal-primary-tools',
      'b-file-transfer':'terminal-transfer-action', 'b-home-flash-menu':'directory-flash-actions',
      'b-usb-direct-flash':'directory-flash-actions', 'b-device-usb-flash':'board-flash-actions',
      'b-flash-discover':'directory-flash-actions', 'b-fast-flash':'directory-flash-actions',
      'b-ram-boot':'directory-flash-actions', 'home-flash-menu':'directory-flash-actions',
      'b-device-flash-menu':'board-flash-actions', 'flash-menu':'board-flash-actions', 'b-flash':'board-flash-actions',
      'b-device-fast-flash':'board-flash-actions', 'b-device-ram-boot':'board-flash-actions'};
    if (workspaceControlHosts[id]) {
      const control = findId(elements.get(workspaceControlHosts[id]), id);
      if (control) return control;
    }
    if (['terminal-tools-trigger', 'terminal-view-menu', 'terminal-font-size', 'b-expand', 'b-expand-label',
      'terminal-expand-icon', 'b-serial-size', 'b-redraw', 'b-command-nav', 'b-usage', 'b-commands'].includes(id)) {
      const field = findId(elements.get('terminal-view-tools'), id);
      if (field) return field;
    }
    const archiveHosts = {
      'archive-earlier':'d-archive','archive-pages':'d-archive','archive-later':'d-archive',
      'archive-position-seek':'archive-position','archive-position-value':'archive-position',
      'archive-live-follow':'archive-preview-tools','archive-copy-line':'archive-preview-tools',
      'archive-grub-source':'archive-preview-tools',
      'archive-share-role':'archive-preview-tools',
      'archive-copy-fallback':'archive-preview-link',
    };
    if (archiveHosts[id]) {
      const control = findId(elements.get(archiveHosts[id]), id);
      if (control) return control;
    }
    if (id.startsWith('device-agent-replay-')) {
      const field = findId(elements.get('device-agent-replay'), id);
      if (field) return field;
    }
    const boardActionHosts = {'d-name':'terminal-board-identity', 'd-dev':'terminal-board-identity',
      'd-key':'terminal-board-identity', 'b-switch':'terminal-board-switch', 'b-rescue':'terminal-device-actions',
      'b-info':'terminal-device-actions', 'b-identify':'terminal-device-actions', 'b-probe-settings':'terminal-device-actions',
      'b-management-mode':'terminal-device-actions',
      'b-device-diagnostics':'terminal-device-actions', 'device-menu':'terminal-device-actions',
      'b-device-menu':'terminal-device-actions', 'terminal-board-reconnect':'terminal-device-actions'};
    if (boardActionHosts[id]) {
      const field = findId(elements.get(boardActionHosts[id]), id);
      if (field) return field;
    }
    if (id.startsWith('boot-search-') && id !== 'boot-search-results') {
      const field = findId(elements.get('boot-search-results'), id);
      if (field) return field;
    }
    if (id.startsWith('ia-')) {
      const field = findId(elements.get('identity-association-dialog'), id);
      if (field) return field;
    }
    if (id.startsWith('probe-settings-')) {
      const field = findId(elements.get('probe-settings-dialog'), id);
      if (field) return field;
    }
    if (id !== 'ssh-credentials-dialog' && (id.startsWith('ssh-credentials-') || id.startsWith('ssh-root-'))) {
      const field = findId(elements.get('ssh-credentials-dialog'), id);
      if (field) return field;
    }
    if (['d-in', 'b-send', 'b-cr', 'b-ctrlc'].includes(id)) {
      const field = findId(elements.get('terminal-composer'), id);
      if (field) return field;
    }
    if (id === 'd-kbd' || id.startsWith('recover-channel-') || ['b-paste', 'b-input-owner', 'input-owner-label', 'input-owner-icon',
      'input-options-trigger', 'input-options-menu', 'd-right-paste', 'slow-paste-option', 'd-slow-paste'].includes(id)) {
      const field = findId(elements.get(id === 'd-kbd' ? 'terminal-keyboard-control' : 'terminal-input-actions'), id);
      if (field) return field;
    }
    if (id.startsWith('terminal-control') || id.startsWith('release-session-') || id === 'b-takeover' || id === 'b-release-session') {
      const field = findId(elements.get('terminal-session-controls'), id);
      if (field) return field;
    }
    if (!elements.has(id)) {
      const element = new Element();
      if (id === 'd-records' || id === 'web-refresh-notice') element.hidden = true;
      if (id === 'detail') element.hidden = true;
      elements.set(id, element);
    }
    return elements.get(id);
  };
  const requests = [], terminals = [], streams = [], timers = new Map(), intervals = [], dialogs = [];
  let nextTimer = 0;
  class Terminal {
    constructor(options = {}) {
      this.options = options;
      this.cols = 80; this.rows = 24; this.queued = []; this.parsed = '';
      this.decoder = new TextDecoder(); terminals.push(this);
      const owner = this;
      this.buffer = { active: {
        baseY: 0, cursorY: 0, cursorX: 0, viewportY: 0,
        get length() { return owner.parsed.split('\n').length; },
        getLine(row) {
          const line = owner.parsed.split('\n')[row]?.replace(/\s+$/, '');
          if (line === undefined) return undefined;
          return { translateToString: () => line, getCell: column => ({
            getWidth: () => 1, getChars: () => line[column] || '',
            isFgDefault: () => !owner.ansiCells?.has(row + ':' + column), isBgDefault: () => true,
          }) };
        },
      } };
      this.csi = new Map();
      this.parser = {
        registerCsiHandler: (id, fn) => {
          const key = (id.prefix || '') + (id.intermediates || '') + id.final, previous = this.csi.get(key);
          this.csi.set(key, params => fn(params) || (previous && previous(params)));
        },
        registerOscHandler() {}, registerDcsHandler() {},
      };
    }
    loadAddon() {}
    open() {}
    dispose() { this.disposed = true; }
    onData(fn) { this.data = fn; }
    paste(text) {
      text = text.replace(/\r?\n/g, '\r');
      this.data(this.bracketedPaste ? '\x1b[200~' + text + '\x1b[201~' : text);
    }
    onSelectionChange(fn) { this.selection = fn; }
    attachCustomKeyEventHandler(fn) { this.key = fn; }
    getSelection() { return ''; }
    clearSelection() { this.selected = undefined; }
    select(col, row, length) { this.selected = { col, row, length }; }
    scrollToLine(row) { this.scrolledToLine = row; }
    scrollLines(lines) { this.scrolledLines = (this.scrolledLines || 0) + lines; }
    focus() {}
    refresh() { this.refreshes = (this.refreshes || 0) + 1; }
    resize(cols, rows) { this.cols = cols; this.rows = rows; }
    registerMarker(offset) {
      const marker = { line: offset, dispose() { this.disposed = true; } };
      (this.markers ||= []).push(marker); return marker;
    }
    registerDecoration(options) {
      const decoration = { options, dispose() { this.disposed = true; } };
      (this.decorations ||= []).push(decoration); return decoration;
    }
    reset() { this.wasReset = true; this.parsed = ''; }
    clear() { this.wasCleared = true; }
    write(data, callback) { this.queued.push({ data, callback }); }
    flush() {
      // 故意允许 dispose 后仍执行旧解析器，验证回调自身也能拦住 CSI 6n 应答。
      while (this.queued.length) for (const { data, callback } of this.queued.splice(0)) {
        const text = typeof data === 'string' ? data : this.decoder.decode(data, { stream: true });
        const reset = text.lastIndexOf('\x1bc');
        this.parsed = reset < 0 ? this.parsed + text : text.slice(reset + 2);
        for (const match of text.matchAll(/\x1b\[>(\d+)z/g)) this.csi.get('>z')?.([Number(match[1])]);
        for (const match of text.matchAll(/\x1b\[8;(\d+);(\d+)t/g))
          this.csi.get('t')?.([8, Number(match[1]), Number(match[2])]);
        if (text.includes('\x1b[6n') && !this.csi.get('n')?.([6])) this.data('\x1b[1;184R');
        if (text.includes('\x1b[?12$p') && !this.csi.get('?$p')?.([12])) this.data('\x1b[?12;1$y');
        if (callback) callback();
      }
    }
  }
  let standaloneAgent = false;
  const document = {
    getElementById: id => id === 'device-agent' && !standaloneAgent ? null : get(id),
    createElement: tag => new Element(tag),
    createTextNode: textContent => ({textContent,nodeType:3}),
    createElementNS: (_, tag) => new Element(tag),
    querySelectorAll: selector => options.compactMedia && selector === 'button.compact-toggle'
      ? [get('b-compact-board'), get('b-compact-input')] : [],
    documentElement: new Element('html'), head: new Element('head'), body: new Element('body'), events: {}, activeElement: null,
    addEventListener(name, fn) { (this.events[name] ||= []).push(fn); },
    removeEventListener(name, fn) { this.events[name] = (this.events[name] || []).filter(listener => listener !== fn); },
    emit(name, event = {}) { for (const fn of this.events[name] || []) fn(event); },
    dispatchEvent(event) { this.emit(event.type, event); },
    visibilityState: 'visible',
    execCommand: options.execCommand || (() => true),
  };
  const sandbox = {
    document, Terminal, FitAddon: { FitAddon: class {
      fit() { this.fitted = true; }
      proposeDimensions() { return options.grid || { cols: 140, rows: 42 }; }
    } },
    performance: { now: options.performanceNow || (() => Date.now()) },
    Uint8Array, AbortController, Event, TextDecoder, TextEncoder, URL, URLSearchParams, Headers, crypto: require('node:crypto').webcrypto,
    AbortSignal: options.abortSignal,
    navigator: options.clipboard ? {clipboard: options.clipboard} : undefined,
    localStorage: options.storage ? {getItem:key=>options.storage.get(key) ?? null,
      setItem:(key,value)=>options.storage.set(key,String(value))} : undefined,
    history:options.history, console, location: { origin:'http://example.test', hash: options.hash || '', reload: options.reload, ...options.location },
    atob: value => Buffer.from(value, 'base64').toString('binary'),
    btoa: value => Buffer.from(value, 'binary').toString('base64'),
    setTimeout: (fn, delay) => { const id = ++nextTimer; timers.set(id, { fn, delay }); return id; },
    clearTimeout: id => timers.delete(id),
    setInterval: (fn, delay) => { intervals.push({ fn, delay }); return intervals.length; },
    fetch: (url, options = {}) => new Promise((resolve, reject) => {
      requests.push({ url, options, body: options.body ? JSON.parse(options.body) : null,
        resolve: (data, status = 200) => resolve({ status, ok: status < 400, json: () => Promise.resolve(data), text: () => Promise.resolve(data) }), reject, taken: false });
    }),
  };
  if (options.sse) sandbox.EventSource = class {
    constructor(url) { this.url = url; this.closed = false; streams.push(this); }
    close() { this.closed = true; }
    emit(data) { if (this.onmessage) this.onmessage({ data: JSON.stringify(data) }); }
    fail() { if (this.onerror) this.onerror(); }
  };
  // Browser globals live on window.  Mirror that relationship so separately loaded
  // modules expose the same globals here as they do in a real page.
  if (options.compactMedia) {
    sandbox.matchMedia = query => query.includes('max-width') ? options.compactMedia : {matches:false};
  }
  sandbox.window = sandbox;
  if (options.i18n) sandbox.DeckLabI18n = options.i18n;
  loadPreact(sandbox);
  const resizeListeners = [], blurListeners = [];
  const unload = new Set(), focusListeners = new Set();
  sandbox.addEventListener = function (type, listener) {
    if (type === 'resize') resizeListeners.push(listener);
    if (type === 'blur') blurListeners.push(listener);
    if (type === 'focus') focusListeners.add(listener);
    if (type === 'beforeunload') unload.add(listener);
  };
  sandbox.removeEventListener = function (type, listener) {
    if (type === 'beforeunload') unload.delete(listener);
    if (type === 'focus') focusListeners.delete(listener);
  };
  sandbox.confirm = text => {
    dialogs.push({kind: 'confirm', text});
    return typeof options.confirm === 'function' ? options.confirm(text) : options.confirm === true;
  };
  sandbox.prompt = (text, value) => {
    dialogs.push({kind: 'prompt', text});
    return options.prompt ? options.prompt(text, value) : '新编号';
  };
  commonScript.runInNewContext(sandbox);
  const flashCalls = [], flashImports = [];
  // Stub browser module loading in the VM. Chromium exercises the real imports.
  sandbox.importBrowserModule = async url => {
    if (options.boardTests && url === '/static/board-tests.js') {
      const {transformSync} = require('../frontend/node_modules/esbuild');
      const {code} = transformSync(readAsset('static/board-tests.js'), {format:'iife', globalName:'caseLibrary'});
      vm.runInNewContext(code, sandbox);
      return sandbox.caseLibrary;
    }
    assert.ok(options.flashCapture && url.startsWith('/static/flashing.js'), url);
    flashImports.push(url);
    if (options.flashCapture === 'retry' && flashImports.length === 1) throw new Error('fixture unavailable');
    return {flashing:{create: config => {
      options.flashOptions?.(config);
      return {open: (...args) => flashCalls.push(args), refreshUSB:options.refreshUSB};
    }}};
  };
  appScript.runInNewContext(sandbox);
  taskScript.runInNewContext(sandbox);
  if (options.wiring) {
    sandbox.dispatchEvent = () => {};
    vm.runInNewContext(readAsset('static/control-slots.js').toString(), sandbox);
  }
  if (options.transfer) vm.runInNewContext(readAsset('static/file-transfer.js').toString(), sandbox);
  if (options.agent) {
    standaloneAgent = true;
    get('device-agent').hidden = get('device-agent-history').hidden = get('device-agent-restricted').hidden = true;
    if (options.agent !== 'plaintext') {
      vm.runInNewContext(fs.readFileSync(path.join(__dirname, '..', 'vendor', 'markdown-it', 'markdown-it.min.js'), 'utf8'), sandbox);
    }
    vm.runInNewContext(readAsset('static/device-agent.js').toString(), sandbox);
  }
  const take = (route, predicate = () => true) => {
    const request = requests.find(r => !r.taken && r.url.split('?')[0] === route && predicate(r));
    assert.ok(request, 'missing request: ' + route);
    request.taken = true;
    return request;
  };
  const sends = () => requests.filter(r => r.url === '/api/session-send');
  const select = key => {
    const card = get('grid').children.find(child => child.dataset.key === key);
    assert.ok(card, 'device card: ' + key); card.click();
    return terminals.at(-1);
  };
  const check = (id, checked) => {
    const input = get(id);
    input.checked = checked;
    input.emit('change');
  };
  const timer = delay => [...timers.entries()].find(([, t]) => t.delay === delay);
  const fire = id => { const t = timers.get(id); timers.delete(id); assert.ok(t); t.fn(); };
  return { get, findId, check, document, requests, terminals, streams, timers, intervals, dialogs, take, sends, select, timer, fire,
    resize: () => resizeListeners.forEach(fn => fn()), unload,
    focus: () => focusListeners.forEach(fn => fn()),
    blur: () => blurListeners.forEach(fn => fn()),
    clientId: sandbox.DeckLabUI.clientId, clientFetch:sandbox.DeckLabUI.fetch,
    showTerminalStatus:sandbox.DeckLabUI.showTerminalStatus, transfer: sandbox.DeckLabFileTransfer,
    wiring: sandbox.DeckLabControlSlots, diagnosis: sandbox.DeckLabWiringDiagnosis,
    agent: sandbox.DeckLabDeviceAgent,
    tasks: sandbox.DeckLabTasks, flashCalls, flashImports };
}

async function drain() { for (let i = 0; i < 20; i++) await Promise.resolve(); }
async function setup(options) {
  const h = harness(options);
  h.take('/api/devices').resolve({ devices: ['A', 'B'].map(key => ({
    key, label: key, dev: '/mock/' + key, alive: true, bytes: 0, probes: 0,
  })) });
  await drain();
  return h;
}
function readResponse(key, bytes, off = bytes.length, sid = 'serial') {
  return { key, sid, off, data_b64: Buffer.from(bytes).toString('base64'), dev: '/mock/' + key };
}
function chooseSSH(h, sid = 'ssh1') {
  const button = h.get('d-tabs').children.find(child => child.textContent === 'SSH ' + sid);
  assert.ok(button); button.click();
}

const tests = [];
function test(name, fn) { tests.push([name, fn]); }

test('a terminal notice with the same text still replaces the previous operation notice', () => {
  const h = harness(), host = h.get('d-status');
  const first = h.showTerminalStatus('正在读取日志…');
  assert.equal(first(), true);
  const node = host.firstChild;
  const second = h.showTerminalStatus('正在读取日志…');
  assert.equal(host.firstChild, node, 'the browser text node stays mounted');
  assert.equal(first(), false, 'the previous operation cannot clear the current notice');
  assert.equal(second(), true);
  h.showTerminalStatus('');
  assert.equal(host.firstChild, null);
  assert.equal(second(), false);
});

test('assistant timeline retains each turn and its trace while streaming and loading earlier messages', async () => {
  const h = await setup({agent:true});
  h.take('/api/device-agent').resolve({available:true, configured:true, board_commands:true});
  await drain();
  const log = h.get('device-agent-log');
  Object.defineProperty(log, 'scrollHeight', {get: () => log.children.filter(child => child.className === 'device-agent-turn').length * 200});
  log.clientHeight = 80;
  const descendants = (node, name) => node.children.flatMap(child =>
    (child.className === name ? [child] : []).concat(child.children ? descendants(child, name) : []));
  const chat = {id:'fixture-chat', source:'web'};
  const frame = {id:'evidence-frame', width:640, height:400};
  const at = (answer, state = 'running') => ({id:'fixture-turn', message:'<b>prompt</b>', answer, state,
    events:[{step:1, tool:'capture_desktop', phase:'tool-start'},
      {step:1, tool:'capture_desktop', phase:'tool-end', ok:true, replay_frame:frame.id, frame}]});
  const archive = (before = false) => h.take('/api/device-agent/chats', request =>
    request.url.includes('chat_id=fixture-chat') && !request.url.includes('turn_id=')
    && request.url.includes('before=') === before);
  h.agent.openArchive(chat.id);
  archive().resolve({chat, previous:'older-cursor', turns:[at('A **partial** reply')]});
  await drain();
  const [turn] = descendants(log, 'device-agent-turn');
  const [trace] = descendants(turn, 'device-agent-trace');
  assert.ok(trace.open);
  assert.match(descendants(turn, 'device-agent-markdown')[0].textContent, /<strong>partial<\/strong>/);
  assert.equal(descendants(turn, 'device-agent-user')[0].firstChild.textContent, '<b>prompt</b>');
  assert.match(trace.children[0].textContent, /^1 个执行步骤$/);
  trace.open = false;
  trace.emit('toggle', {type:'toggle', currentTarget:trace});
  const [poll] = h.timer(850);
  h.fire(poll);
  const final = '## Result\n\n<em>raw</em> ![unsafe](https://example.test/track.png) [bad](javascript:probe) [good](https://example.test/)';
  h.take('/api/device-agent/chats', request => request.url.includes('turn_id=fixture-turn'))
    .resolve({chat_id:chat.id, turn:at(final, 'completed')});
  await drain();
  archive().resolve({chat, previous:'older-cursor', turns:[at(final, 'completed')]});
  await drain();
  assert.equal(descendants(log, 'device-agent-turn')[0], turn);
  assert.equal(descendants(turn, 'device-agent-trace')[0], trace);
  assert.equal(trace.open, false);
  const [answer] = descendants(turn, 'device-agent-markdown');
  assert.match(answer.textContent, /<h2>Result<\/h2>/);
  assert.doesNotMatch(answer.textContent, /<img|<em>|href="javascript:/);
  assert.match(answer.textContent, /target="_blank" rel="noopener noreferrer"/);

  log.scrollTop = 12;
  const earlier = descendants(log, 'device-agent-earlier')[0];
  earlier.emit('click', {type:'click', currentTarget:earlier});
  assert.equal(earlier.disabled, true);
  archive(true).resolve({chat, previous:'', turns:[{id:'older-turn', message:'older prompt', state:'completed'}, at('stale')]});
  await drain();
  const turns = descendants(log, 'device-agent-turn');
  assert.equal(turns.length, 2);
  assert.match(turns[0].textContent, /older prompt/);
  assert.equal(turns[1], turn);
  assert.equal(log.scrollTop, 212);
  assert.equal(descendants(log, 'device-agent-earlier').length, 0);
  const stepReplay = descendants(trace, 'device-agent-replay-link').find(button => button.textContent === '看此步画面');
  stepReplay.click();
  assert.equal(h.get('device-agent-replay').open, true);
  const frameRequest = h.take('/api/device-agent/frame');
  assert.match(frameRequest.url, /chat_id=fixture-chat&turn_id=fixture-turn&frame_id=evidence-frame/);
  frameRequest.resolve({}, 404);
  await drain();
});

test('assistant uses literal text when the Markdown renderer is absent', async () => {
  const h = await setup({agent:'plaintext'});
  h.take('/api/device-agent').resolve({available:true, configured:true, board_commands:true});
  await drain();
  const answer = '<strong>literal</strong>';
  assert.equal(h.document.head.children.length, 0);
  h.agent.openArchive('literal-chat');
  assert.equal(h.document.head.children[0].src, '/vendor/markdown-it/markdown-it.min.js');
  h.take('/api/device-agent/chats', request => request.url.includes('chat_id=literal-chat')).resolve({
    chat:{id:'literal-chat', source:'web'}, previous:'', turns:[{id:'literal-turn', message:'question', answer, state:'completed'}],
  });
  await drain();
  const group = h.get('device-agent-log').children.find(child => child.className === 'device-agent-turn');
  const reply = group.children.find(child => child.className === 'device-agent-answer');
  const message = reply.children.find(child => child.className === 'device-agent-markdown');
  assert.equal(message.firstChild.nodeValue, answer);
  assert.equal(message.getAttribute('data-i18n-ignore'), '');
  h.get('device-agent-close').click();
  h.get('b-device-agent').click();
  assert.equal(h.document.head.children.length, 1, 'a pending renderer request is shared after reopening');
});

test('release notes and the assistant share one lazy Markdown request and retain plain text on failure', async () => {
  const h = await setup({agent:'plaintext'});
  h.take('/api/device-agent').resolve({available:true, configured:true, board_commands:true});
  await drain();
  const release = {current:'1.19.7',latest:'1.20.0',available:false,notes:'**New release**'};
  h.get('decklab-version').click();
  h.take('/api/update-check').resolve(release); await drain();
  assert.equal(h.get('update-notes-body').textContent, release.notes);
  assert.equal(h.document.head.children.length, 1);
  const script = h.document.head.children[0];
  h.get('update-close').click();
  h.agent.openArchive('literal-chat');
  assert.deepEqual(h.document.head.children, [script]);
  script.onerror(); await drain();
  assert.equal(h.document.head.children.length, 0);
  h.get('decklab-version').click();
  h.take('/api/update-check').resolve(release); await drain();
  assert.equal(h.document.head.children.length, 1);
  assert.notEqual(h.document.head.children[0], script);
});

test('TitanX shows only the selected board in the case library and every slot in settings', async () => {
  const dialog = new Element('dialog');
  const descendants = node => [node, ...(node.children || []).flatMap(descendants)];
  const byId = id => descendants(dialog).find(node => node.getAttribute?.('id') === id);
  dialog.showModal = () => { dialog.open = true; };
  const data = {configured:true, personal:true, node_id:'pc-fixture', slots:{1:'BOARD-A',3:'BOARD-C'}, registered:['BOARD-A','BOARD-C']};
  let component = null;
  const requests = [], timers = new Map();
  let wiringSignal;
  let nextTimer = 0;
  const sandbox = {
    AbortSignal: class { static timeout() {} }, // No AbortSignal.any
    document:{getElementById:id => id === 'titanx-setup' ? dialog : byId(id), createElement:tag => new Element(tag),
      createElementNS:(_, tag) => new Element(tag)},
    AbortController,
    setTimeout:(fn, delay) => { timers.set(++nextTimer, {fn, delay}); return nextTimer; },
    clearTimeout:id => timers.delete(id),
    DeckLabUI:{fetch:async (url, options) => {
      requests.push({url, body:JSON.parse(options.body)});
      if (url === '/api/control-slots') {
        wiringSignal = options.signal;
        return new Promise((_, reject) => options.signal.addEventListener('abort', () => reject(new Error('cancelled'))));
      }
      return {ok:true, json:async () => component ? {component} : data};
    }},
    fetch:async (url, options) => {
      requests.push({url, body:JSON.parse(options.body)});
      return {ok:true, json:async () => ({})};
    },
  };
  sandbox.window = sandbox;
  loadPreact(sandbox);
  vm.runInNewContext(readAsset('static/titanx-setup.js').toString(), sandbox);
  async function view(serial) {
    dialog.open = false;
    dialog.emit('close');
    if (serial) sandbox.DeckLabTitanX.openBoard({serial});
    else sandbox.DeckLabTitanX.open();
    await drain();
    return (byId('titanx-registered')?.children || []).map(row => row.children.map(cell => cell.textContent));
  }
  const boardA = ['BOARD-A', '槽位 1桌面授权待确认', '平台已匹配'];
  const boardC = ['BOARD-C', '槽位 3桌面授权待确认', '平台已匹配'];
  assert.deepEqual(await view('BOARD-C'), [boardC]);
  byId('titanx-maintain-mqtt-auth').open = true;
  assert.deepEqual(await view('BOARD-B'), []);
  assert.equal(byId('titanx-maintain-mqtt-auth').open, false);
  assert.match(byId('titanx-scope').textContent, /BOARD-B.*尚未接入/);
  assert.deepEqual(await view(), [boardA, boardC]);
  data.has_lab = true;
  assert.deepEqual(await view(), [boardA, boardC]);
  assert.equal(byId('titanx-disconnect'), undefined, 'an older service could restore another profile');
  assert.match(byId('titanx-maintenance').textContent, /先升级工位服务/);
  delete data.has_lab;
  data.worker_state = 'active';
  data.worker_warning = '旧执行器授权记录无法核实。请由工位主用户核对旧记录，暂勿手动删除。';
  assert.deepEqual(await view(), [boardA, boardC], 'a grant warning alone does not change registration');
  assert.equal(byId('titanx-worker-state').textContent, '运行中');
  assert.equal(byId('titanx-message').textContent, data.worker_warning);
  data.personal_supported = false;
  await view();
  assert.equal(byId('titanx-worker-state').textContent, '需更新组件');
  assert.equal(byId('titanx-platform-state').textContent, '待回查');
  assert.match(byId('titanx-message').textContent, /更新 TitanX 组件.*旧执行器授权记录无法核实/);
  assert.equal(byId('titanx-message').getAttribute('data-error'), 'true');
  assert.ok(byId('titanx-disconnect'));
  assert.equal(byId('titanx-connection'), undefined);
  assert.equal(timers.size, 0, 'do not poll for registration with an unsupported worker');
  data.worker_loopback_required = true;
  await view();
  assert.equal(byId('titanx-worker-state').textContent, '未启动');
  assert.match(byId('titanx-message').textContent, /监听地址.*旧执行器授权记录无法核实/);
  assert.doesNotMatch(byId('titanx-message').textContent, /更新 TitanX 组件/);
  assert.ok(byId('titanx-disconnect'));
  assert.equal(byId('titanx-connection'), undefined);
  delete data.worker_loopback_required;
  delete data.worker_state;
  delete data.worker_warning;
  delete data.personal_supported;
  data.registered = ['BOARD-A'];
  data.reported_slots = ['3'];
  assert.deepEqual(await view('BOARD-C'), [['BOARD-C', '槽位 3桌面授权待确认', '平台未匹配']]);
  data.platform_error = '无法核对 TitanX 个人设备';
  assert.deepEqual(await view('BOARD-C'), [['BOARD-C', '槽位 3桌面授权待确认', '待回查']]);
  assert.equal(byId('titanx-message').textContent, data.platform_error);
  assert.deepEqual(await view('BOARD-A'), [boardA]);
  data.personal = false;
  assert.deepEqual(await view(), []);
  assert.match(byId('titanx-message').textContent, /更新工位服务/);
  assert.equal(byId('titanx-form').hidden, true);
  assert.equal(byId('titanx-readback').hidden, true);
  delete data.personal;
  assert.deepEqual(await view(), []);
  assert.equal(byId('titanx-readback').hidden, true);
  Object.assign(data, {configured:false, personal_supported:false, boards:[]});
  await view();
  assert.match(byId('titanx-message').textContent, /更新 TitanX 组件/);
  assert.equal(byId('titanx-form').hidden, true);
  data.worker_loopback_required = true;
  await view();
  assert.match(byId('titanx-message').textContent, /监听地址/);
  assert.equal(byId('titanx-submit'), undefined);
  delete data.worker_loopback_required;
  delete data.personal_supported;
  await view();
  assert.match(byId('titanx-message').textContent, /更新 TitanX 组件/);
  data.personal_supported = true;
  data.worker_warning = '旧执行器授权尚未收回。请先确认原板卡空闲并等待复查。';
  await view();
  assert.ok(byId('titanx-message').textContent.includes(data.worker_warning));
  assert.match(byId('titanx-message').textContent, /确认硬件身份/);
  // Closing the setup window cancels only the optional wiring hints.
  data.boards = [{serial:'BOARD-C',label:'C',online:true}];
  await view();
  assert.deepEqual(requests.at(-1), {url:'/api/control-slots', body:{action:'list'}});
  assert.equal(wiringSignal.aborted, false);
  dialog.open = false;
  dialog.emit('close');
  await drain();
  assert.equal(wiringSignal.aborted, true);
  assert.equal(timers.size, 0);
  component = {version:'1.19.116', local_install:false};
  await view();
  assert.equal(byId('titanx-component-install').hidden, true);
  assert.match(byId('titanx-message').textContent, /控制机本机/);
  component.local_install = true;
  await view();
  assert.equal(byId('titanx-component-install').hidden, false);
  byId('titanx-component-install').click();
  await drain();
  assert.deepEqual(requests.filter(request => request.url === '/api/components/titanx/install'),
    [{url:'/api/components/titanx/install', body:{version:'1.19.116'}}]);
  component = {...component, state:'installing'};
  await view();
  assert.equal(byId('titanx-component-install').hidden,true);
  assert.match(byId('titanx-message').textContent,/正在下载安装/);
  const [poll] = timers.values();
  assert.equal(poll.delay,3000);
  dialog.open = false;
  dialog.emit('close');
  assert.equal(timers.size,0);
  const count = requests.length;
  poll.fn();
  await drain();
  assert.equal(requests.length,count,'an already queued installer poll cannot read a closed dialog');
});

test('demo identifies simulated devices without offering a package update', async () => {
  const h = harness();
  h.take('/api/access').resolve({version:'demo',admin_signed_in:true});
  await drain();
  const tag = h.get('decklab-version');
  assert.equal(tag.textContent, '演示工位');
  assert.equal(tag.getAttribute('aria-label'), '演示工位仅使用模拟设备');
  assert.equal(tag.disabled, true);
  tag.click();
  assert.ok(!h.get('update-dialog').open);
});

test('header shows the running Web version from the existing access response', async () => {
  const h=harness();h.take('/api/access').resolve({version:'1.13.7',board_recovery_authorized:true});await drain();
  assert.equal(h.get('decklab-version').textContent,'v1.13.7');
  assert.equal(h.get('decklab-version').dataset.i18nIgnore,'');
  const unknown=harness();unknown.get('decklab-version').textContent='版本未知';
  unknown.take('/api/access').resolve({version:'<img src=x onerror=bad()>'});await drain();
  assert.equal(unknown.get('decklab-version').textContent,'版本未知');
});

async function serialIdentifyFixture(count, extras = [], owner = true) {
  const h = harness();
  const devices = Array.from({length:count}, (_, i) => ({
    key:'pending-' + i, dev:'COM' + (10 + i), alive:true, state:'pending', connection_id:'uart-' + i,
    probe_mode:'linux', port_addressable:false, port_alias:'Test ' + i,
  })).concat(extras);
  h.take('/api/access').resolve({board_recovery_authorized:owner});
  h.take('/api/devices').resolve({devices});
  await drain();
  const open = h.get('b-serial-identify'), dialog = h.get('serial-identify-dialog');
  const nodes = (tag, root = dialog) => (root.children || []).flatMap(child =>
    (child.tagName === tag ? [child] : []).concat(nodes(tag, child)));
  const button = text => {
    const match = nodes('button').find(child => child.textContent === text);
    assert.ok(match, 'missing ' + text + ' in ' + dialog.textContent);
    return match;
  };
  function receipt(req, state = 'completed') {
    return {id:'job-' + req.body.connection_id, kind:'identify', request_id:req.body.request_id, state,
      targets:[{connection_id:req.body.connection_id}], result:{serial:'SN-' + req.body.connection_id}};
  }
  const submissions = () => h.requests.filter(req => req.url === '/api/task-start');
  open.click();
  return {h, open, dialog, devices, nodes, button, receipt, submissions};
}

function portRow(n, changes = {}) {
  return {key:'interface-' + n, connection_id:'uart-' + n, label:'DUT' + n, by_path:'COM' + n, dev:'COM' + n,
    state:'online', serial:'', alive:true, management_mode:'port', port_alias:'DUT' + n, ...changes};
}

test('interface mode is per port, skips identification and rotates the selected terminal even with the same key', async () => {
  const h = harness({confirm:true});
  const other = portRow(8, {serial:'BOARD8', key:'other', management_mode:'board'});
  const board = portRow(17, {key:'pending', state:'pending', port_addressable:false, management_mode:'board'});
  h.take('/api/access').resolve({board_recovery_authorized:true});
  h.take('/api/devices').resolve({devices:[board,other]});
  await drain();
  h.select(board.key);
  h.get('b-management-mode').click();
  const change = h.take('/api/switch-mode');
  assert.equal(change.body.management_mode, 'port');
  assert.equal(change.body.by_path, 'COM17');
  assert.equal(change.body.connection_id, board.connection_id);
  assert.match(h.dialogs.at(-1).text, /复用/);
  const first = portRow(17, {connection_id:'fresh'});
  change.resolve({ok:true, device_key:first.key, connection_id:'fresh', by_path:first.by_path, management_mode:'port'});
  await drain();
  h.take('/api/devices').resolve({devices:[first,other]});
  await drain();
  assert.equal(h.get('b-identify').hidden,true);
  assert.equal(h.get('b-probe-settings').disabled,true);
  assert.equal(h.get('d-name').textContent,'DUT17');
  assert.doesNotMatch(h.get('d-tabs').textContent, /SSH|ADB/);
  assert.equal(h.get('b-management-mode').textContent,'切换为板卡模式');
  const previous = h.terminals.at(-1);
  h.get('b-switch').click();
  const swap = h.take('/api/switch-mode');
  assert.equal(swap.body.connection_id,'fresh');
  assert.equal(swap.body.management_mode,undefined);
  swap.resolve({ok:true, device_key:first.key, connection_id:'again', by_path:first.by_path, management_mode:'port'});
  await drain();
  h.take('/api/devices').resolve({devices:[{...first,connection_id:'again'},other]});
  await drain();
  assert.notEqual(h.terminals.at(-1),previous);
  h.get('b-management-mode').click();
  const exit = h.take('/api/switch-mode');
  assert.equal(exit.body.management_mode,'board');
  assert.equal(exit.body.connection_id,'again');
  h.select('other');
  exit.resolve({ok:true,device_key:'pending',by_path:'COM17',connection_id:'next',management_mode:'board'});
  await drain();
  assert.equal(h.get('b-identify').hidden,false);
  assert.equal(h.get('d-key').textContent,'SN BOARD8');
  assert.match(h.get('d-tabs').textContent, /SSH/);
});

test('batch input pins each UART, limits concurrency, skips swapped boards and never retries a missing receipt', async () => {
  const h=harness();
  const devices=Array.from({length:7},(_,i)=>portRow(i));
  devices.push(portRow(10,{controller:{provider:'esphome-board'}}),portRow(11,{busy:true}));
  h.take('/api/access').resolve({board_recovery_authorized:true});
  h.take('/api/devices').resolve({devices});
  await drain();
  h.get('b-batch-input').click();
  const dialog=h.get('batch-input-dialog');
  const button=(label,root=dialog)=>root.children?.reduce((match,node) =>
    match || (node.tagName==='button' && node.textContent===label ? node : button(label,node)),null);
  assert.doesNotMatch(dialog.textContent,/DUT10/);
  const input=h.findId(dialog,'batch-command');
  input.value='echo 你好';
  input.emit('input');
  button('选择当前列表可用终端').click();
  button('核对发送').click();
  const sends=()=>h.requests.filter(r=>r.url==='/api/session-send');
  assert.equal(sends().length,0);
  button('确认发送').click();
  assert.equal(sends().length,4);
  assert.equal(new Set(sends().map(send => send.body.request_id)).size,4);
  h.intervals.find(i=>i.delay===3000).fn();
  h.take('/api/devices').resolve({devices:devices.map((d,i)=>i===4 ? {...d,connection_id:'new-board'}:d)});
  await drain();
  sends()[0].reject(new Error('missing reply'));
  sends()[1].resolve({ok:false,error:'locked'},423);
  sends()[2].resolve({ok:true,written:1});
  sends()[3].resolve({ok:true,written:Buffer.byteLength('echo 你好\r')});
  await drain();
  assert.equal(sends().length,6);
  sends()[4].resolve({ok:true,written:Buffer.byteLength('echo 你好\r')});
  sends()[5].resolve({ok:false,code:'input-audit-unavailable',outcome:'not-issued'},503);
  await drain();
  for (const {body} of sends()) {
    assert.equal(body.sid,'serial');
    assert.equal(body.data,'echo 你好\r');
    assert.equal(body.connection_id,body.key.replace('interface-','uart-'));
  }
  assert.equal(new Set(sends().map(r=>r.body.key)).size,6);
  assert.ok(!sends().some(r=>r.body.key==='interface-4'));
  assert.match(dialog.textContent,/已发送 2 \/ 7/);
  assert.match(dialog.textContent,/发送失败工位输入审计不可用，本次未发送/);
  assert.match(dialog.textContent,/已跳过/);
  assert.match(dialog.textContent,/locked/);
  assert.match(dialog.textContent,/结果未知/);
});

test('batch input only offers active SSH or ADB sessions controlled by this page', async () => {
  const h = harness();
  const devices = [portRow(1, {serial:'BOARD-1', management_mode:'board'}),
    portRow(2, {serial:'BOARD-2', management_mode:'board'}), portRow(3)];
  h.take('/api/access').resolve({collaborator:{role:'operator'}});
  h.take('/api/devices').resolve({devices});
  await drain();
  h.get('b-batch-input').click();
  const dialog = h.get('batch-input-dialog');
  const all = node => (node.children || []).flatMap(child => [child, ...all(child)]);
  const selects = () => all(dialog).filter(n => n.tagName === 'select');
  const click = label => all(dialog).find(n => n.tagName === 'button' && n.textContent === label).click();
  const session = (sid, kind='ssh', client_id=h.clientId) =>
    ({sid,kind,alive:true,terminal_state:{controller:{actor:'web',client_id}}});
  const load = kind => {
    const picker = selects()[0];
    picker.value = kind;
    picker.emit('change');
    return devices.slice(0,2).map(d => h.take('/api/sessions',r => r.url.includes(d.connection_id)));
  };
  const stale = load('adb');
  const [first, second] = load('ssh');
  second.resolve({sessions:[session('another','ssh','other'),session('adb','adb'),{...session('gone'),alive:false}]});
  first.resolve({sessions:[session('ssh-one'),session('ssh-two')]});
  await drain();
  stale.forEach(req => req.resolve({sessions:[session('stale','adb')]}));
  await drain();
  assert.doesNotMatch(dialog.textContent,/DUT3|another|stale/);
  assert.match(dialog.textContent,/没有当前网页控制的会话/);
  assert.equal(selects().length,2);
  const target = selects()[1];
  target.value = 'ssh-two';
  target.emit('change');
  const input = h.findId(dialog,'batch-command');
  input.value = 'date';
  input.emit('input');
  click('选择当前列表可用终端');
  click('核对发送');
  click('确认发送');
  const sent = h.take('/api/session-send');
  assert.equal(sent.body.sid,'ssh-two');
  assert.equal(sent.body.connection_id,devices[0].connection_id);
  sent.resolve({ok:false,error:'unconfirmed'},503);
  await drain();
  assert.match(dialog.textContent,/结果未知/);
  assert.equal(h.requests.filter(r => r.url === '/api/session-send').length,1);
  assert.ok(!h.requests.some(r => /session-takeover|input-claim|ssh-connect/.test(r.url)));
});

test('port wiring uses the original connection with no board identifier or inherited agent permission', async () => {
  const h = harness();
  const d = portRow(17), ref = '@port:' + 'a'.repeat(24);
  h.take('/api/access').resolve({board_recovery_authorized:true});
  h.take('/api/devices').resolve({devices:[d]});
  await drain();
  h.select(d.key);
  h.take('/api/hardware').resolve({supported:true,actions:['reset']});
  await drain();
  h.get('board-slot-launcher').children[0].click();
  h.take('/api/control-slots', r => r.body.serial === '').resolve({revision:'rev',boards:[],controllers:[],bindings:[],connections:[],
    managed_ports:[{key:d.key,connection_id:d.connection_id,uart:d.dev,label:d.label,port_ref:ref}],
    serial_controllers:[{key:'controller',connection_id:'control',port:'COM8',slots:[0],power_slots:[]}]});
  await drain();
  const dialog = h.document.body.children.at(-1);
  assert.match(dialog.textContent,/DUT17/);
  assert.doesNotMatch(dialog.textContent,/@port:|进入下载模式并识别/);
  const slot = h.findId(dialog,'wiring-local-slot');
  slot.value = '0';
  slot.emit('change');
  const all = node => (node.children || []).flatMap(child => [child, ...all(child)]);
  all(dialog).find(n => n.tagName === 'button' && n.textContent === '保存串口接线').click();
  const saved = h.take('/api/control-slots',r => r.body.action === 'save-serial').body;
  assert.equal(saved.serial,ref);
  assert.equal(saved.connection_id,'control');
  assert.equal(saved.port_connections[ref],d.connection_id);
  assert.equal(saved.allow_agent,false);
});

test('serial identification uses the filtered list and clears checked rows when the registry degrades', async () => {
  const {h, open, dialog, devices, nodes, button, submissions} = await serialIdentifyFixture(20);
  button('关闭').click();
  h.get('device-search').value = 'COM17';
  h.get('device-search').emit('input');
  open.click();
  assert.deepEqual(nodes('strong').map(node => node.textContent), ['COM17']);
  const checkbox = nodes('input')[0];
  checkbox.checked = true;
  checkbox.emit('change');
  assert.equal(button('开始识别').disabled, false);
  h.intervals.find(item => item.delay === 3000).fn();
  h.take('/api/devices').resolve({devices, registry_degraded:true});
  await drain();
  assert.match(dialog.textContent, /注册库响应慢/);
  assert.ok(nodes('input').every(e => !e.checked && e.disabled));
  button('开始识别').click();
  assert.equal(submissions().length, 0);
});

test('wiring a single board permits one explicit UART only and a batch starts with no selection', async () => {
  const {h, dialog, devices, nodes, button, receipt, submissions} = await serialIdentifyFixture(2);
  button('关闭').click();
  const inventory = {revision:'revision-0', connections:[], controllers:[], bindings:[], boards:[],
    serial_controllers:[], serial_bindings:[], pending_uarts:devices.map(({key,dev,connection_id}) => ({key,port:dev,connection_id}))};
  const list = () => h.take('/api/control-slots', req => req.body.action === 'list');
  list().resolve(inventory);
  await drain();
  h.findId(h.get('wiring-entry'), 'b-wiring-guide').click();
  list().resolve(inventory);
  await drain();
  const guide = h.document.body.children.at(-1);
  const go = title => {
    const target = nodes('button', guide).find(node => node.textContent === title);
    assert.ok(target && !target.disabled, 'missing guide button ' + title);
    target.click();
  };
  go('直接放板接线');
  go('已接好，去识别');
  list().resolve(inventory);
  await drain();
  go('选择串口识别');
  assert.equal(dialog.open, true);
  assert.doesNotMatch(dialog.textContent, /选择全部|批量识别/);
  assert.equal(nodes('input').length, 2);
  assert.ok(nodes('input').every(node => node.getAttribute('type') === 'radio' && !node.checked));
  for (const i of [0, 1]) {
    const field = nodes('input')[i];
    field.checked = true;
    field.emit('change');
  }
  assert.deepEqual(nodes('input').map(node => node.checked), [false, true]);
  assert.equal(submissions().length, 0);
  button('开始识别').click();
  assert.deepEqual(submissions().map(req => req.body.connection_id), ['uart-1']);
  button('关闭').click();
  const request = submissions()[0];
  request.resolve({task:receipt(request)});
  await drain();
  list().resolve({...inventory, boards:[{serial:'SN-uart-1',uart:'COM11'}], pending_uarts:inventory.pending_uarts.slice(0,1)});
  await drain();
  assert.match(guide.textContent, /SN-uart-1/);
  go('返回接线图');
  go('一次接多块');
  go('已全部接好，去识别');
  list().resolve(inventory);
  await drain();
  go('批量选择串口');
  assert.match(dialog.textContent, /识别成功.*SN-uart-1/);
  button('重新选择').click();
  assert.ok(nodes('input').every(node => node.getAttribute('type') === 'checkbox' && !node.checked));
  button('选择全部待识别串口').click();
  assert.equal(nodes('input').filter(node => node.checked).length, 2);
  button('关闭').click();
  assert.equal(submissions().length, 1);
  assert.ok(h.requests.filter(req => req.url === '/api/control-slots').every(req => req.body.action === 'list'));
});

test('batch identification only sends a selected login profile to the selected connection', async () => {
  const {nodes, button, receipt, submissions} = await serialIdentifyFixture(2);
  button('选择全部待识别串口').click();
  const choices = nodes('select');
  assert.equal(choices.length, 2);
  choices[0].value = 'ubuntu';
  choices[0].emit('change');
  button('开始识别').click();
  const [first, second] = submissions();
  assert.equal(first.body.connection_id, 'uart-0');
  assert.equal(first.body.login_os, 'ubuntu');
  assert.ok(!('login_os' in second.body));
  for (const req of [first, second]) req.resolve({task:receipt(req)});
  await drain();
});

test('serial identification rechecks every queued connection and keeps independent results', async () => {
  const extras = [{controller:{provider:'esphome'}}, {alive:false}, {busy:true}, {input_owner:{id:'held'}},
    {capture_paused:true}, {probe_mode:'manual'}, {probe_mode:'custom'}, {state:'online', serial:'SN-1'}]
    .map((extra, i) => ({key:'x'+i, connection_id:'x'+i, alive:true, state:'pending', dev:'extra'+i, ...extra}));
  const {h, open, dialog, devices, nodes, button, receipt, submissions} = await serialIdentifyFixture(6, extras);
  assert.equal(open.hidden, false);
  assert.equal(dialog.open, true);
  assert.doesNotMatch(dialog.textContent, /extra0|extra1/);
  assert.equal(nodes('input').filter(e => e.disabled).length, 5);
  assert.ok(nodes('input').every(e => !e.checked));
  assert.equal(button('开始识别').disabled, true);
  button('选择全部待识别串口').click();
  assert.equal(nodes('input').filter(e => e.checked).length, 6);
  const start = button('开始识别');
  start.click();
  assert.equal(submissions().length, 4);
  const launched = submissions().map(req => req.body.connection_id);
  for (const req of submissions()) {
    const {key, serial, connection_id, kind, actor, request_id, ...rest} = req.body;
    assert.equal(kind, 'identify');
    assert.equal(actor, 'web');
    assert.equal(serial, '');
    assert.equal(devices.find(d => d.key === key).connection_id, connection_id);
    assert.match(request_id, /^[a-f0-9]{32}$/);
    assert.deepEqual(rest, {});
  }
  assert.equal(new Set(submissions().map(req => req.body.request_id)).size, 4);
  button('关闭').click();
  h.intervals.find(item => item.delay === 3000).fn();
  const waiting = devices.slice(0, 6).filter(d => !launched.includes(d.connection_id));
  waiting[0].connection_id = 'replaced';
  waiting[1].busy = true;
  h.take('/api/devices').resolve({devices});
  await drain();
  open.click();
  const [a,b,c,d] = submissions();
  b.resolve({task:{...receipt(b, 'failed'), error:'duplicate serial'}});
  a.resolve({task:receipt(a)});
  c.resolve({task:{...receipt(c), result:{identified:false}}});
  d.resolve({error:'console in use'}, 423);
  await drain();
  assert.equal(submissions().length, 4);
  assert.match(dialog.textContent, /已结束 6 \/ 6/);
  for (const label of ['串口连接已变化', '串口已占用或暂停采集', '识别成功', 'duplicate serial', '未确认板号', 'console in use']) {
    assert.ok(dialog.textContent.includes(label), label);
  }
  assert.equal(nodes('button').filter(el => el.textContent === '任务详情').length, 3);
  assert.equal(h.sends().length, 0);
});

test('batch identification surfaces a rejected login on its own row without retrying', async () => {
  const {dialog, button, receipt, submissions} = await serialIdentifyFixture(2);
  button('选择全部待识别串口').click();
  button('开始识别').click();
  const [first, second] = submissions();
  const error = '板卡拒绝串口登录。请在「设备 → 探测设置」核对账号来源，或手动登录后再识别。';
  first.resolve({task:{...receipt(first, 'failed'), error, result:{code:'serial-login-refused', cleanup_confirmed:true}}});
  second.resolve({task:receipt(second)});
  await drain();
  assert.equal(submissions().length, 2);
  assert.ok(dialog.textContent.includes(error));
  assert.match(dialog.textContent, /识别成功/);
  assert.match(englishI18n().translate(error), /rejected serial login/);
});

test('serial identification only queries the original request after a lost reply and never adopts another connection', async () => {
  const {h, dialog, button, receipt, submissions} = await serialIdentifyFixture(2);
  button('选择全部待识别串口').click();
  button('开始识别').click();
  const [a,b] = submissions();
  a.reject(new Error('lost'));
  b.resolve({task:receipt(b, 'running')});
  await drain();
  const query = h.take('/api/task', req => req.url.includes('request_id='));
  assert.ok(query.url.includes('request_id=' + a.body.request_id));
  assert.ok(query.url.includes('connection_id=' + a.body.connection_id));
  query.resolve({task:receipt(a)});
  h.take('/api/task').resolve({task:{...receipt(b), targets:[{connection_id:'other'}]}});
  await drain();
  assert.equal(submissions().length, 2);
  assert.ok(dialog.textContent.includes(receipt(a).result.serial));
  assert.ok(!dialog.textContent.includes(receipt(b).result.serial));
  assert.ok(dialog.textContent.includes(b.body.request_id));
  assert.match(dialog.textContent, /结果未知/);
});

test('serial identification stops only queued work and requires primary access', async () => {
  const denied = await serialIdentifyFixture(1, [], false);
  assert.equal(denied.open.hidden, true);
  assert.ok(!denied.dialog.open);
  const {h, dialog, button, receipt, submissions} = await serialIdentifyFixture(6);
  button('选择全部待识别串口').click();
  button('开始识别').click();
  button('停止排队').click();
  assert.equal(dialog.textContent.match(/已跳过/g)?.length, 2);
  assert.ok(button('等待已提交的任务结束').disabled);
  for (const req of submissions()) req.resolve({task:receipt(req)});
  await drain();
  assert.equal(submissions().length, 4);
  assert.equal(dialog.textContent.match(/已跳过/g)?.length, 2);
  assert.equal(dialog.textContent.match(/识别成功/g)?.length, 4);
  h.intervals.find(item => item.delay === 20000).fn();
  h.take('/api/access').resolve({board_recovery_authorized:false});
  await drain();
  assert.equal(dialog.open, false);
  assert.equal(dialog.textContent, '');
});

test('the USB topology entry follows the latest successful station access response', async () => {
  const h = harness();
  const refresh = h.intervals.find(item => item.delay === 20000).fn;
  const topology = h.get('b-usb-topology');
  h.take('/api/access').resolve({usb_topology_enabled:false});
  await drain();
  assert.equal(topology.hidden, true);
  refresh();
  h.take('/api/access').resolve({usb_topology_enabled:true});
  await drain();
  assert.equal(topology.hidden, false);
  refresh();
  h.take('/api/access').resolve({}, 503);
  await drain();
  assert.equal(topology.hidden, false);
  refresh();
  h.take('/api/access').resolve({usb_topology_enabled:false});
  await drain();
  assert.equal(topology.hidden, true);
});

test('server version changes prompt a manual page reload after a successful reconnect', async () => {
  let reloads = 0;
  const h = harness({reload: () => { reloads++; }});
  const check = h.intervals.find(item => item.delay === 20000).fn;
  const notice = h.get('web-refresh-notice');
  h.take('/api/access').resolve({version:'1.19.77', package_version:'1.19.77~private1'});
  await drain();
  assert.equal(notice.hidden, true);
  h.document.visibilityState = 'hidden';
  check();
  assert.equal(h.requests.filter(request => request.url === '/api/access').length, 1);
  h.document.visibilityState = 'visible';
  h.document.emit('visibilitychange');
  const disconnected = h.take('/api/access');
  assert.equal(disconnected.options.cache, 'no-store');
  check();
  assert.equal(h.requests.filter(request => request.url === '/api/access').length, 2);
  disconnected.resolve({version:'1.19.78'}, 503);
  await drain();
  assert.equal(notice.hidden, true);
  check();
  h.take('/api/access').resolve({version:'1.19.77', package_version:'1.19.77~private1'});
  await drain();
  assert.equal(notice.hidden, true);
  check();
  h.take('/api/access').resolve({version:'1.19.77', package_version:'1.19.77~private2'});
  await drain();
  assert.equal(notice.hidden, false);
  assert.equal(h.get('web-refresh-version').textContent, 'v1.19.77~private2');
  assert.equal(h.get('decklab-version').textContent, 'v1.19.77~private1');
  assert.equal(reloads, 0);
  h.get('web-refresh-page').click();
  assert.equal(reloads, 1);
});

test('the DeckLab logo returns to the directory without sending serial input', async () => {
  const h = await setup();
  const term = h.select('A');
  assert.equal(h.get('detail').hidden, false);
  h.get('b-home').click();
  assert.equal(h.get('detail').hidden, true);
  assert.equal(term.disposed, true);
  assert.equal(h.sends().length, 0);
});

test('version dialog selects the host installer and does not offer a downgrade', async () => {
  const h = harness();
  h.get('decklab-version').click();
  assert.equal(h.get('update-dialog').open, true);
  h.take('/api/update-check').resolve({current:'1.19.7',latest:'1.20.0',available:true,platform:'windows',channel:'nexus',notes:'- 共享终端自动旁观',release_url:'https://updates.example.test/decklab/v1.20.0/release.json',package:{url:'https://updates.example.test/decklab/v1.20.0/decklab-1.20.0-windows-x64-setup.exe'}});
  await drain();
  assert.equal(h.get('update-install').hidden, false);
  assert.equal(h.get('update-notes').hidden, false);
  assert.equal(h.get('update-notes-body').textContent, '- 共享终端自动旁观');
  assert.match(h.get('update-status').textContent, /Nexus 内部版/);
  assert.match(h.get('update-download').href, /^https:\/\/updates\.example\.test\//);
  assert.equal(h.get('decklab-version').classList.contains('has-update'), true);
  assert.equal(h.get('decklab-version').getAttribute('aria-label'), '有新版本 v1.20.0');
  assert.equal(h.get('update-command-row').hidden, true);
  assert.equal(h.get('update-open-installer').hidden, true);
  h.get('update-check').click();
  h.take('/api/update-check').resolve({current:'1.19.7',latest:'1.19.2',available:false,platform:'windows',package:{}});
  await drain();
  assert.equal(h.get('update-install').hidden, true);
  assert.equal(h.get('update-notes').hidden, true);
  assert.equal(h.get('update-notes-body').textContent, '');
  assert.match(h.get('update-status').textContent, /暂无更新/);
  assert.equal(h.get('decklab-version').classList.contains('has-update'), false);
});

test('the installed administrator page checks for a new version with the dialog closed', async () => {
  const h = harness();
  h.take('/api/access').resolve({version:'1.19.160', package_version:'1.19.160', admin_signed_in:true});
  await drain();
  assert.equal(h.get('update-dialog').open, undefined);
  h.take('/api/update-check').resolve({current:'1.19.160',latest:'1.19.161',available:true,platform:'linux',
    package:{url:'https://updates.example.test/decklab_1.19.161_amd64.deb'}});
  await drain();
  assert.equal(h.get('decklab-version').textContent, 'v1.19.160');
  assert.equal(h.get('decklab-version').classList.contains('has-update'), true);
});

test('an available release remains visible when older local builds omit package metadata', async () => {
  const h = harness();
  const installed = '1.19.206+local.g' + 'a'.repeat(40);
  h.take('/api/access').resolve({version:installed, package_version:installed, admin_signed_in:true});
  await drain();
  const response = {current:'1.19.206', latest:'1.19.207', available:true, channel:'nexus', platform:'linux', local_install:false};
  h.take('/api/update-check').resolve(response);
  await drain();
  assert.equal(h.get('decklab-version').classList.contains('has-update'), true);
  assert.equal(h.get('decklab-version').getAttribute('aria-label'), '有新版本 v1.19.207');
  h.get('decklab-version').click();
  h.take('/api/update-check').resolve(response);
  await drain();
  assert.equal(h.get('update-install').hidden, true);
  assert.match(h.get('update-status').textContent, /本地构建/);
  assert.equal(h.get('decklab-version').classList.contains('has-update'), true);
});

test('update actions require the latest observed workstation version including the local build', async () => {
  const installed = '1.19.206+local.g01234567';
  for (const observed of [{current:'1.19.205'}, {current:'1.19.206', package_version:'1.19.206+local.g89abcdef'}]) {
    const h = harness();
    h.take('/api/access').resolve({version:installed, package_version:installed, admin_signed_in:true});
    await drain();
    h.get('decklab-version').click();
    h.take('/api/update-check', r => r.url.includes('history=summary')).resolve({
      ...observed, latest:'1.19.207', available:true, platform:'linux', local_install:true, local_prepare:true,
      package:{url:'https://updates.example.test/new.deb'}});
    await drain();
    assert.match(h.get('update-status').textContent, /工位版本已变化/);
    assert.equal(h.get('update-install').hidden, true);
    h.get('update-open-installer').click();
    h.get('update-prepare').click();
    assert.equal(h.requests.some(r => r.url === '/api/update-install'), false);
  }
});

test('slow history is display-only and cannot replace the current installation offer', async () => {
  const h = harness();
  const summary = {current:'1.19.8', latest:'1.19.11', available:true, channel:'nexus', platform:'linux',
    local_install:true, history_pending:true, notes:'### Fixed\n- 最新说明', package:{url:'https://updates.example.test/new.deb'}};
  h.get('decklab-version').click();
  h.take('/api/update-check', req => req.url.endsWith('history=summary')).resolve(summary);
  await drain();
  const pending = h.take('/api/update-check', req => req.url.endsWith('history=1'));
  assert.equal(h.get('update-open-installer').disabled, false);
  assert.equal(h.get('update-open-installer').hidden, false);
  const changed = {...summary, package:{url:'https://example.test/other.deb'}, local_install:false,
    history_complete:true, history:[{version:'1.19.9', notes:'### Changed\n- 较早说明'},
      {version:'1.19.11', notes:summary.notes}, {version:'1.19.10', notes:'### Added\n- 中间说明'},
      {version:'1.19.8', notes:'- 当前版本不可重复'}, {version:'1.19.12', notes:'- 将来版本不可见'}]};
  pending.resolve(changed);
  await drain();
  assert.match(h.get('update-notes-body').textContent, /最新说明.*中间说明.*较早说明/);
  assert.doesNotMatch(h.get('update-notes-body').textContent, /不可/);
  assert.match(h.get('update-notes').textContent, /部分版本/);
  assert.equal(h.get('update-download').href, summary.package.url);
  assert.equal(h.get('update-open-installer').hidden, false);
  h.get('update-check').click();
  h.take('/api/update-check').resolve(summary);
  await drain();
  const late = h.take('/api/update-check');
  h.get('update-close').click();
  h.get('decklab-version').click();
  h.take('/api/update-check').resolve({error:'无权访问'}, 403);
  late.resolve(changed);
  await drain();
  assert.equal(late.options.signal.aborted, true);
  assert.equal(h.get('update-notes').hidden, true);
  assert.equal(h.get('update-install').hidden, true);
  assert.equal(h.requests.some(r => r.url === '/api/update-install'), false);
});

test('only a confirmed upgrade shows offline changes, once, with no installer controls', async () => {
  const storage = new Map();
  const page = async (version, extras = {}) => {
    const h = harness({storage});
    h.take('/api/access').resolve({version, package_version:version, admin_signed_in:true, ...extras});
    await drain();
    return h;
  };
  const first = await page('1.19.9+local.g1234abcd');
  assert.equal(first.get('update-dialog').open, undefined);
  const signedOut = await page('1.19.12', {admin_signed_in:false});
  assert.equal(signedOut.requests.some(r => r.url.startsWith('/api/update-check')), false);
  const next = await page('1.19.12');
  next.take('/api/update-check', r => r.url.endsWith('installed_since=1.19.9')).resolve({
    current:'1.19.12', installed_since:'1.19.9', history_complete:true, history:[{version:'1.19.12', notes:'- 更新'}],
    available:true, latest:'1.19.14', package:{url:'https://example.test/ignored.deb'}, local_install:true});
  await drain();
  assert.equal(next.get('update-dialog').open, true);
  assert.equal(next.get('update-title').textContent, '已更新到 v1.19.12');
  assert.equal(next.get('update-open-installer').hidden, true);
  next.get('update-dismiss').click();
  const again = await page('1.19.12');
  assert.equal(again.requests.some(r => r.url.includes('installed_since')), false);
  storage.clear();
  const replacement = await page('1.19.13', {update_install_status:{
    version:'1.19.13', previous_version:'1.19.12', state:'installed'}});
  const earlier = replacement.take('/api/update-check', r => r.url.includes('installed_since'));
  replacement.get('decklab-version').click();
  earlier.resolve({current:'1.19.13', installed_since:'1.19.12', history:[]});
  await drain();
  assert.equal(earlier.options.signal.aborted, true);
  assert.equal(replacement.get('update-title').textContent, 'DeckLab 更新');
});

test('closing a pending update check cannot restore an obsolete installation offer after reopening', async () => {
  const h = harness();
  h.get('decklab-version').click();
  const old = h.take('/api/update-check');
  h.get('update-close').click();
  assert.equal(old.options.signal.aborted, true);
  h.get('decklab-version').click();
  h.take('/api/update-check').resolve({error:'需要主访问凭证才能检查更新'}, 403);
  await drain();
  old.resolve({current:'1.19.7',latest:'1.20.0',available:true,platform:'linux',local_install:true,
    package:{url:'https://updates.example.test/decklab.deb'}});
  await drain();
  assert.match(h.get('update-status').textContent, /主访问凭证/);
  assert.equal(h.get('update-install').hidden, true);
  h.get('update-open-installer').click();
  assert.equal(h.requests.some(r => r.url === '/api/update-install'), false);
});

test('a local package installation ignores same-version receipts from other components', async () => {
  const h = harness();
  h.take('/api/access').resolve({version:'1.19.7'});
  h.get('decklab-version').click();
  h.take('/api/update-check').resolve({current:'1.19.7',latest:'1.20.0',available:true,platform:'linux',local_install:true,
    package:{url:'https://updates.example.test/decklab.deb'}});
  await drain();
  h.get('update-open-installer').click();
  h.take('/api/update-install').resolve({state:'install-started'}); await drain();
  const poll = h.intervals.find(item => item.delay === 20000).fn;
  for (const component of ['desktop', 'titanx', 'web', 'web-rollback']) {
    poll();
    h.take('/api/access').resolve({version:'1.20.0',update_install_failure:{version:'1.20.0',component,error:'附件安装失败'},
      update_install_status:{version:'1.20.0',component,state:'installed'}});
    await drain();
    assert.equal(h.get('update-open-installer').disabled, true);
    assert.match(h.get('update-install-status').textContent, /正在下载并校验安装包/);
  }
  poll();
  h.take('/api/access').resolve({version:'1.20.0',update_install_status:{version:'1.20.0',state:'installed'}});
  await drain();
  assert.equal(h.get('update-open-installer').hidden, true);
  assert.equal(h.get('update-install-status').textContent, '更新已安装。');
});

test('local Windows update submits the selected version and confirms the restarted version', async () => {
  const h = harness();
  h.take('/api/access').resolve({version:'1.19.104'});
  h.get('decklab-version').click();
  h.take('/api/update-check').resolve({current:'1.19.104',latest:'1.19.105',available:true,platform:'windows',
    local_install:true,package:{url:'https://updates.example.test/decklab.exe'}});
  await drain();
  assert.equal(h.get('update-open-installer').hidden, false);
  assert.equal(h.get('update-command-row').hidden, true);
  h.get('update-open-installer').click();
  const request = h.take('/api/update-install');
  assert.deepEqual(request.body, {version:'1.19.105'});
  assert.equal(h.get('update-open-installer').disabled, true);
  request.resolve({ok:true,state:'installer-opened'});
  await drain();
  assert.match(h.get('update-install-status').textContent, /正在安装更新/);
  assert.equal(h.get('update-open-installer').disabled, true);
  h.intervals.find(item => item.delay === 20000).fn();
  h.take('/api/access').resolve({version:'1.19.105'});
  await drain();
  assert.match(h.get('update-install-status').textContent, /更新已安装/);
  assert.equal(h.get('update-open-installer').hidden, true);
});

test('failed Windows Setup leaves the download and retry controls available', async () => {
  const h = harness();
  h.take('/api/access').resolve({version:'1.19.104'});
  h.get('decklab-version').click();
  h.take('/api/update-check').resolve({current:'1.19.104',latest:'1.19.105',available:true,platform:'windows',
    local_install:true,package:{url:'https://updates.example.test/decklab.exe'}});
  await drain();
  h.get('update-open-installer').click();
  h.take('/api/update-install').resolve({ok:true,state:'installer-opened'});
  await drain();
  h.intervals.find(item => item.delay === 20000).fn();
  h.take('/api/access').resolve({version:'1.19.104',update_install_failure:{version:'1.19.105',exit_code:2}});
  await drain();
  assert.match(h.get('update-install-status').textContent, /更新未完成/);
  assert.equal(h.get('update-open-installer').disabled, false);
  assert.equal(h.get('update-download').href, 'https://updates.example.test/decklab.exe');
});

test('local Ubuntu update starts the system installer and reports a busy station', async () => {
  const h = harness();
  h.take('/api/access').resolve({version:'1.19.109'});
  h.get('decklab-version').click();
  h.take('/api/update-check').resolve({current:'1.19.109',latest:'1.19.110',available:true,platform:'linux',
    local_install:true,package:{url:'https://updates.example.test/decklab.deb'}});
  await drain();
  assert.equal(h.get('update-open-installer').hidden, false);
  assert.equal(h.get('update-command-row').hidden, true);
  h.get('update-open-installer').click();
  const request = h.take('/api/update-install');
  assert.deepEqual(request.body, {version:'1.19.110'});
  request.resolve({ok:true,state:'install-started'});
  await drain();
  assert.equal(h.get('update-open-installer').disabled, true);
  assert.match(h.get('update-install-status').textContent, /正在下载并校验/);
  h.intervals.find(item => item.delay === 20000).fn();
  h.take('/api/access').resolve({version:'1.19.109',package_version:'1.19.110',
    update_install_status:{version:'1.19.110',state:'installing'}});
  await drain();
  assert.match(h.get('update-install-status').textContent, /正在安装更新/);
  assert.equal(h.get('update-open-installer').disabled, true);
  h.intervals.find(item => item.delay === 20000).fn();
  h.take('/api/access').resolve({version:'1.19.109',update_install_failure:{
    version:'1.19.110',exit_code:1,error:'采集器仍在使用，请结束任务或释放占用后重试'}});
  await drain();
  assert.match(h.get('update-install-status').textContent, /采集器仍在使用/);
  assert.equal(h.get('update-open-installer').disabled, false);
});

test('legacy web metadata never offers an update, polls an installer or prompts a reload', async () => {
  for (const platform of ['linux', 'windows']) {
    const h = harness();
    const baseline = {version:'1.19.116', package_version:'1.19.116', admin_signed_in:true};
    const offer = {current:baseline.version, latest:'1.20.0', available:false, platform,
      web_component:{version:'1.20.0', size:120000, can_install:true}, web_update_status:'split-unavailable'};
    h.take('/api/access').resolve({...baseline, web_component_version:'1.19.117',
      update_install_status:{version:'1.20.0', component:'web', state:'downloading'}});
    await drain();
    h.take('/api/update-check').resolve(offer);
    await drain();
    assert.equal(h.get('decklab-version').classList.contains('has-update'), false);
    h.get('decklab-version').click();
    h.take('/api/update-check').resolve(offer);
    await drain();
    assert.match(h.get('update-status').textContent, /暂无更新/);
    assert.equal(h.get('update-install').hidden, true);
    for (const id of ['update-web', 'update-open-web', 'update-web-status', 'update-rollback']) {
      assert.equal(h.findId(h.get('update-dialog'), id), undefined);
    }
    h.get('update-open-installer').click();
    h.intervals.find(item => item.delay === 20000).fn();
    h.take('/api/access').resolve({...baseline, web_component_version:'1.20.0',
      update_install_status:{version:'1.19.117', component:'web-rollback', state:'installing'}});
    await drain();
    assert.equal(h.get('web-refresh-notice').hidden, true);
    assert.equal(h.get('decklab-version').textContent, 'v1.19.116');
    assert.equal(h.get('update-check').disabled, false);
    assert.equal(h.requests.some(r => r.url.startsWith('/api/update-') && r.url.split('?')[0] !== '/api/update-check'), false);
  }
});

test('an interrupted package request follows its original receipt despite legacy web offers', async () => {
  let reloads = 0;
  const h = harness({reload: () => { reloads++; }});
  const baseline = {version:'1.19.116', package_version:'1.19.116'};
  h.take('/api/access').resolve(baseline);
  h.get('decklab-version').click();
  h.take('/api/update-check').resolve({current:baseline.version, latest:'1.20.0', available:true, platform:'linux',
    local_install:true, package:{url:'https://updates.example.test/decklab.deb'},
    web_component:{version:'1.20.0', size:120000, can_install:true}});
  await drain();
  assert.equal(h.findId(h.get('update-dialog'), 'update-open-web'), undefined);
  h.get('update-open-installer').click();
  const start = h.take('/api/update-install');
  assert.deepEqual(start.body, {version:'1.20.0'});
  start.reject(new Error('connection closed'));
  await drain();
  assert.match(h.get('update-install-status').textContent, /暂未确认/);
  h.get('update-check').click();
  h.take('/api/access').resolve({...baseline, web_component_version:'1.20.0',
    update_install_status:{version:'1.20.0', component:'web', state:'installed'}});
  await drain();
  assert.equal(h.get('update-open-installer').disabled, true);
  assert.equal(h.get('web-refresh-notice').hidden, true);
  h.get('update-check').click();
  h.take('/api/access').resolve({version:'1.20.0', package_version:'1.20.0',
    update_install_status:{version:'1.20.0', state:'installed'}});
  await drain();
  assert.equal(h.requests.filter(r => r.url === '/api/update-install').length, 1);
  assert.equal(h.get('update-open-installer').hidden, true);
  assert.equal(h.get('web-refresh-label').textContent, 'DeckLab 服务端已更新');
  assert.equal(h.get('web-refresh-version').textContent, 'v1.20.0');
  assert.equal(h.timer(1000), undefined);
  h.get('web-refresh-page').click();
  assert.equal(reloads, 1);
});

test('low log-disk space is visible without disabling terminal access', async () => {
  const h = harness();
  h.take('/api/devices').resolve({devices: [{key: 'A', label: 'A', alive: true}],
    storage: {available: true, warning: true}});
  await drain();
  assert.ok(h.get('conn-txt').textContent.includes('日志磁盘空间不足'));
  h.select('A');
  assert.equal(h.get('d-in').disabled, false);
});

test('continuous slow device replies advance the directory with bounded periodic requests', async () => {
  const h = harness(), tick = h.intervals.find(item => item.delay === 3000).fn;
  for (const key of ['A', 'B', 'C']) {
    const oldest = h.take('/api/devices');
    tick();
    tick();
    assert.equal(h.requests.filter(r => r.url === '/api/devices?session_activity=1' && !r.taken).length, 1);
    oldest.resolve({devices:[{key, alive:true}]});
    await drain();
    assert.deepEqual(h.get('grid').children.map(card => card.dataset.key), [key]);
  }
});

test('rejected serial interrupt opens only the blocking identification and never repeats the input', async () => {
  const h = harness();
  h.take('/api/access').resolve({board_recovery_authorized:true});
  const board = {key:'pending', label:'待识别', dev:'COM5', alive:true, state:'pending', serial:'', connection_id:'fixture'};
  const reason = '已读取板卡信息，原设备的执行占用待恢复。请打开已登记的设备，核实原操作停止后恢复执行占用。';
  h.take('/api/devices').resolve({devices:[{...board, identity_error:reason, reported_serial:'FIXTURE'}]});
  await drain();
  assert.ok(h.get('grid').textContent.includes(reason));
  const terminal = h.select('pending'), id = 'a'.repeat(24);
  terminal.data('\x03');
  h.sends()[0].resolve({ok:false, error:'UART identification requires recovery', blocking_task_id:id});
  await drain();
  const notice = h.get('d-status');
  assert.match(notice.textContent, /确认停止并释放串口/);
  notice.children[0].children.find(el => el.textContent === '任务详情').click();
  const query = h.take('/api/task');
  assert.ok(query.url.includes('id=' + id));
  query.resolve({task:{id, kind:'identify', actor:'web', updated:10, state:'failed', outcome:'unknown',
    targets:[{serial:'',connection_id:'fixture'}], flash:{identify_attachment:{path:'fixture'}},
    result:{cleanup_confirmed:false}}});
  await drain();
  assert.match(h.get('diagnostics-body').textContent, /确认停止并释放串口/);
  assert.deepEqual(h.sends().map(r => r.body.data), ['\x03']);
  assert.ok(!h.requests.some(r => r.url === '/api/task-recovery'));
});

test('terminal input gives intentional repeats distinct request IDs', async () => {
  const h = await setup(), terminal = h.select('A');
  for (const key of ['x', 'x']) {
    terminal.data(key);
    const sent = h.take('/api/session-send');
    assert.equal(sent.body.data, key);
    assert.match(sent.body.request_id, /^[0-9a-f]{32}$/);
    sent.resolve({ok:true, written:1});
    await drain();
  }
  assert.equal(new Set(h.sends().map(request => request.body.request_id)).size, 2);
});

test('command refresh follows the acknowledged write, including split input and legacy collectors', async () => {
  const h = await setup(), terminal = h.select('A');
  const historyRequests = () => h.requests.filter(r => r.url.startsWith('/api/commands?')).length;
  const initial = historyRequests();
  const send = async (data, reply) => {
    terminal.data(data);
    h.take('/api/session-send').resolve(reply);
    await drain();
  };
  await send('\r', {ok:true, commands_changed:false});
  await send('echo ok', {ok:true, commands_changed:false});
  assert.equal(historyRequests(), initial);
  await send('\r', {ok:true, commands_changed:true});
  assert.equal(historyRequests(), initial + 1);
  await send('\r', {ok:false, outcome:'unknown'});
  assert.equal(historyRequests(), initial + 1);
  await send('legacy\r', {ok:true});
  assert.equal(historyRequests(), initial + 2);
  terminal.data('\r');
  const stale = h.take('/api/session-send');
  h.select('B');
  const switched = historyRequests();
  stale.resolve({ok:true, commands_changed:true});
  await drain();
  assert.equal(historyRequests(), switched);
});

test('registry degradation overrides a pending claim, drops queued input and rejects late owners after recovery', async () => {
  const h = await setup({sse:true}), terminal = h.select('A'), stream = h.streams[0];
  const poll = async devices => {
    h.intervals.find(item => item.delay === 3000).fn();
    h.take('/api/devices').resolve({devices});
    await drain();
  };
  terminal.data('sent');
  terminal.data('queued');
  h.get('b-input-owner').click();
  const claim = h.take('/api/input-claim');
  const board = {key:'A', alive:true};
  await poll([{...board}, {key:'B', alive:true, registry_degraded:true}]);
  assert.equal(h.get('d-in').disabled, true);
  assert.equal(h.get('b-identify').disabled, true);
  assert.equal(terminal.options.cursorBlink, false);
  terminal.data('blocked');
  await poll([{...board, input_owner:{id:'peer', actor:'agent'}}]);
  claim.resolve({ok:true, input_owner:{id:'mine', actor:'web', client_id:h.clientId}});
  stream.emit({key:'A',sid:'serial',off:0,alive:true,input_owner:null});
  await drain();
  assert.equal(h.get('d-in').disabled, true);
  assert.equal(h.get('input-owner-label').textContent, '接管输入');
  await poll([{key:'A', alive:true, input_owner:null}]);
  h.sends()[0].resolve({ok:false, code:'session-controlled'});
  await drain();
  assert.equal(h.get('d-in').disabled, false);
  terminal.data('new');
  assert.deepEqual(h.sends().map(r => r.body.data), ['sent', 'new']);
});

test('registry degradation invalidates a pending clipboard read even after input recovers', async () => {
  let finish;
  const h = await setup({clipboard:{readText:() => new Promise(resolve => { finish = resolve; })}});
  h.select('A');
  h.get('b-paste').click();
  for (const registry_degraded of [true, false]) {
    h.intervals.find(item => item.delay === 3000).fn();
    h.take('/api/devices').resolve({devices:[{key:'A', alive:true, registry_degraded}]});
    await drain();
  }
  assert.equal(h.get('d-in').disabled, false);
  finish('obsolete');
  await drain();
  assert.equal(h.sends().length, 0);
});

test('registry degradation pauses the open flash workspace refresh until a healthy inventory arrives', async () => {
  let refreshes = 0;
  const h = await setup({flashCapture:true, refreshUSB:() => refreshes++});
  h.take('/api/access').resolve({});
  await drain();
  h.get('b-flash-discover').click();
  await drain();
  const tick = h.intervals.find(item => item.delay === 3000).fn;
  tick();
  h.take('/api/devices').resolve({devices:[{key:'A'}, {key:'B', registry_degraded:true}]});
  await drain();
  tick();
  assert.equal(refreshes, 1);
  h.take('/api/devices').resolve({devices:[{key:'A'}]});
  await drain();
  tick();
  assert.equal(refreshes, 2);
});

test('registry degradation survives an empty directory and late polls until explicit station recovery', async () => {
  let refreshes = 0;
  const h = harness({sse:true, flashCapture:true, refreshUSB:() => refreshes++});
  h.take('/api/access').resolve({});
  const board = {key:'A', serial:'SN-A', alive:true, connection_id:'uart'};
  h.take('/api/devices').resolve({devices:[board]});
  await drain();
  h.get('b-flash-discover').click();
  await drain();
  const terminal = h.select('A'), stream = h.streams[0];
  const poll = () => {
    h.intervals.find(item => item.delay === 3000).fn();
    return h.take('/api/devices');
  };
  terminal.data('sent');
  terminal.data('queued');
  const old = poll();
  poll().resolve({devices:[], registry_degraded:true});
  await drain();
  old.resolve({devices:[board], registry_degraded:false});
  h.sends()[0].resolve({ok:true});
  stream.emit({...readResponse('A','output'), input_owner:null});
  await drain();
  terminal.flush();
  assert.equal(terminal.parsed, 'output');
  assert.equal(h.get('grid').children.some(row => row.dataset.key === 'A'), false);
  assert.match(h.get('d-dev').textContent, /注册库响应慢/);
  for (const id of ['d-in','b-input-owner','d-name','b-identify','b-rescue']) assert.equal(h.get(id).disabled, true, id);
  const before = refreshes;
  poll().resolve({devices:[]});
  await drain();
  const late = poll();
  poll().resolve({devices:[], registry_degraded:false});
  await drain();
  late.resolve({devices:[], registry_degraded:true});
  await drain();
  assert.equal(refreshes, before);
  assert.doesNotMatch(h.get('d-dev').textContent, /注册库响应慢/);
  assert.equal(h.get('d-in').disabled, true, 'station recovery cannot verify the missing UART');
  terminal.data('absent');
  poll().resolve({devices:[{...board, connection_id:'replacement'}]});
  await drain();
  assert.equal(refreshes, before + 1);
  assert.equal(h.get('d-in').disabled, true, 'a different connection cannot unlock the previous view');
  poll().resolve({devices:[board]});
  await drain();
  assert.equal(h.get('d-in').disabled, false);
  assert.equal(h.get('d-name').disabled, false);
  terminal.data('new');
  assert.deepEqual(h.sends().map(r => r.body.data), ['sent', 'new']);
});

test('registry degradation at station or row level blocks serial input with mixed-version inventories', async () => {
  const h = harness(), board = {key:'A', alive:true};
  h.take('/api/devices').resolve({registry_degraded:true, devices:[board]});
  await drain();
  const terminal = h.select('A');
  assert.equal(h.get('d-in').disabled, true);
  const poll = async reply => {
    h.intervals.find(item => item.delay === 3000).fn();
    h.take('/api/devices').resolve(reply);
    await drain();
  };
  await poll({registry_degraded:false, devices:[board, {key:'B', registry_degraded:true}]});
  terminal.data('blocked');
  assert.equal(h.sends().length, 0);
  await poll({devices:[board]});
  terminal.data('healthy');
  assert.deepEqual(h.sends().map(r => r.body.data), ['healthy']);
});

test('a replaced UART immediately blocks the old terminal and keeps output available', async () => {
  const h = harness({sse:true}), board = {key:'A', serial:'SN-A', alive:true, connection_id:'first'};
  h.take('/api/devices').resolve({devices:[board]});
  await drain();
  const terminal = h.select('A'), stream = h.streams[0];
  terminal.data('one');
  terminal.data('queued');
  h.intervals.find(item => item.delay === 3000).fn();
  h.take('/api/devices').resolve({devices:[{...board, connection_id:'second'}]});
  await drain();
  h.sends()[0].resolve({ok:true});
  stream.emit({...readResponse('A','output'), input_owner:null});
  await drain();
  terminal.flush();
  assert.equal(terminal.parsed, 'output');
  assert.equal(h.get('d-in').disabled, true);
  terminal.data('stale');
  assert.equal(h.sends().length, 1);
  h.select('A').data('new');
  assert.deepEqual(h.sends().map(r => r.body.connection_id), ['first','second']);
});

test('late registry degradation after a newer failure revokes writes without replacing the directory', async () => {
  const h = await setup(), terminal = h.select('A');
  const poll = () => {
    h.intervals.find(item => item.delay === 3000).fn();
    return h.take('/api/devices');
  };
  const board = {key:'A', alive:true};
  const slow = {devices:[{key:'obsolete', registry_degraded:true}]};
  for (const reply of [slow, {devices:[board], registry_degraded:false}]) {
    const old = poll();
    poll().resolve({}, 503);
    await drain();
    old.resolve(reply);
    await drain();
    assert.equal(h.get('conn-txt').textContent, '服务不可达');
    assert.deepEqual(h.get('grid').children.map(row => row.dataset.key), ['A','B']);
    assert.equal(h.get('d-in').disabled, true);
    terminal.data('blocked');
  }
  assert.equal(h.sends().length, 0);
  const stale = poll();
  poll().resolve({devices:[board]});
  await drain();
  stale.resolve(slow);
  await drain();
  terminal.data('fresh');
  assert.deepEqual(h.sends().map(r => r.body.data), ['fresh']);
  assert.match(h.get('conn-txt').textContent, /已连接/);
});

test('older device polls cannot replace the current directory or connection status', async () => {
  for (const fail of [false, true]) {
    const h = harness(), old = h.take('/api/devices');
    h.intervals.find(item => item.delay === 3000).fn();
    h.take('/api/devices').resolve({ devices: [{key: 'new', label: 'new', alive: true}] });
    await drain();
    if (fail) old.reject(new Error('old connection failed'));
    else old.resolve({ devices: [{key: 'old', label: 'old', alive: true}],
      storage: {warning: true, available: false} });
    await drain();
    assert.deepEqual(h.get('grid').children.map(card => card.dataset.key), ['new']);
    assert.equal(h.get('conn-dot').className, 'dot');
    assert.ok(h.get('conn-txt').textContent.startsWith('已连接'));
    h.get('device-search').value = 'new'; h.get('device-search').emit('input');
    assert.deepEqual(h.get('grid').children.map(card => card.dataset.key), ['new']);
  }
});

test('serial ownership SSE updates without new output and rejects stale metadata', async () => {
  const h = harness({sse: true});
  h.take('/api/devices').resolve({devices: [{key: 'A', label: 'A', alive: true}]});
  await drain();
  h.select('A');
  const stream = h.streams[0];
  stream.emit({key: 'A', sid: 'serial', off: 5, alive: true, data_b64: 'aGVsbG8='});
  stream.emit({key: 'A', sid: 'serial', off: 5, alive: true, data_b64: '',
    input_owner: {id: 'peer', actor: 'web', client_id: 'another-client'}});
  assert.equal(h.get('d-in').disabled, true);
  assert.equal(h.get('input-owner-label').textContent, '接管输入');
  assert.equal(h.get('d-status').textContent, '另一客户端已占用串口输入；输出仍可查看');
  stream.emit({key: 'A', sid: 'serial', off: 4, alive: true, data_b64: '', input_owner: null});
  assert.equal(h.get('d-in').disabled, true);
  stream.emit({key: 'A', sid: 'serial', off: 5, alive: true, data_b64: '', input_owner: null});
  assert.equal(h.get('d-in').disabled, false);
  assert.equal(h.get('input-owner-label').textContent, '占用输入');
  assert.equal(h.get('d-status').textContent, '已恢复共享串口输入');
});

test('terminal input controls preserve preferences and close serial options when switching sessions', async () => {
  const storage = new Map([['decklab-terminal-right-paste', '0']]);
  const h = await setup({storage});
  h.select('A');
  const options = h.get('input-options-menu');
  options.hidePopover = () => { options.open = false; };
  assert.equal(h.get('d-right-paste').checked, false);
  h.check('d-right-paste', true);
  assert.equal(storage.get('decklab-terminal-right-paste'), '1');
  h.check('d-kbd', false);
  h.check('d-slow-paste', true);
  h.take('/api/sessions').resolve({key:'A', sessions:[{sid:'serial', kind:'serial'}, {sid:'ssh1', kind:'ssh'}]});
  await drain();
  options.open = true;
  chooseSSH(h);
  assert.equal(options.open, false);
  assert.equal(h.get('input-options-trigger').hidden, true);
  assert.equal(h.get('b-input-owner').hidden, true);
  assert.equal(h.get('d-kbd').checked, false);
  assert.equal(h.get('d-right-paste').checked, true);
  h.select('B');
  assert.equal(h.get('input-options-menu'), options);
  assert.equal(h.get('input-options-trigger').hidden, false);
  assert.equal(h.get('d-slow-paste').checked, false);
});

test('a quiet serial takeover cancels the remaining firmware paste and keeps subsequent input fresh', async () => {
  const h = await setup({sse:true});
  const terminal = h.select('A');
  h.check('d-slow-paste', true);
  h.document.emit('paste', {clipboardData:{getData:() => 'abc'},preventDefault(){},stopPropagation(){}});
  await drain();
  const writes = () => h.sends().map(request => request.body.data);
  assert.deepEqual(writes(),['a']);
  h.sends()[0].resolve({ok:true});
  await drain();
  assert.ok(h.timer(50));
  const sendOwner = input_owner => h.streams[0].emit({key:'A',sid:'serial',off:0,alive:true,input_owner});
  sendOwner({id:'peer',actor:'web',client_id:'different-page'});
  assert.equal(h.timer(50),undefined);
  for (const id of ['d-in','b-send','d-kbd','d-slow-paste','b-paste']) assert.equal(h.get(id).disabled,true,id);
  assert.equal(terminal.options.cursorBlink,false);
  terminal.data('readonly');
  await drain();
  assert.deepEqual(writes(),['a']);
  sendOwner(null);
  assert.equal(h.get('d-in').disabled,false);
  assert.equal(terminal.options.cursorBlink,true);
  h.check('d-slow-paste', false);
  terminal.data('new');
  await drain();
  assert.deepEqual(writes(),['a','new']);
});

test('serial polling applies ownership metadata but cannot replace a newer manual claim', async () => {
  const h = await setup();
  h.select('A');
  const frame = input_owner => ({key:'A',sid:'serial',off:0,alive:true,input_owner});
  const peer = {id:'peer',actor:'web',client_id:'different-page'};
  const older = h.take('/api/session');
  h.get('b-input-owner').click();
  h.take('/api/input-claim').resolve({ok:true,input_owner:{id:'mine',actor:'web',client_id:h.clientId}});
  await drain();
  older.resolve(frame(peer));
  await drain();
  assert.equal(h.get('input-owner-label').textContent,'释放输入');
  assert.equal(h.get('d-in').disabled,false);

  h.fire(h.timer(10)[0]);
  h.take('/api/session').resolve(frame(peer));
  await drain();
  assert.equal(h.get('input-owner-label').textContent,'接管输入');
  assert.equal(h.get('d-in').disabled,true);

  h.fire(h.timer(10)[0]);
  const withoutOwner = frame(peer);
  delete withoutOwner.input_owner;
  h.take('/api/session').resolve(withoutOwner);
  await drain();
  assert.equal(h.get('d-in').disabled,true);
  h.fire(h.timer(10)[0]);
  h.take('/api/session').resolve(frame(null));
  await drain();
  assert.equal(h.get('input-owner-label').textContent,'占用输入');
  assert.equal(h.get('d-in').disabled,false);
});

test('serial ownership keeps spectators read-only and human takeover restores input', async () => {
  const h = harness();
  h.take('/api/devices').resolve({ devices: [{key: 'A', label: 'A', alive: true, serial:'SN-A', connection_id:'serial-connection',
    input_owner: {id: 'agent-claim', actor: 'claude'}}] });
  await drain();
  const terminal = h.select('A');
  terminal.data('blocked');
  assert.equal(h.sends().length, 0);
  assert.equal(h.get('input-owner-label').textContent, '接管输入');
  assert.equal(h.get('input-owner-icon').getAttribute('href'), '/static/icons.svg#i-lock');
  h.get('b-input-owner').click();
  const request = h.take('/api/input-claim');
  assert.equal(request.body.takeover, true);
  assert.equal(request.body.expected_owner, 'agent-claim');
  assert.equal(request.body.connection_id, 'serial-connection');
  request.resolve({ok: true, input_owner: {id: 'human-claim', actor: 'web', client_id: request.options.headers.get('X-DeckLab-Client-Id')}});
  await drain();
  assert.equal(h.get('d-in').disabled, false);
  assert.equal(h.get('input-owner-label').textContent, '释放输入');
  assert.equal(h.get('input-owner-icon').getAttribute('href'), '/static/icons.svg#i-lock-open');
  h.get('b-input-owner').click();
  const release = h.take('/api/input-release');
  assert.equal(release.body.id, 'human-claim');
  assert.equal(release.body.connection_id, 'serial-connection');
  release.resolve({ok: true, input_owner: null});
  await drain();
  assert.equal(h.get('input-owner-label').textContent, '占用输入');
  assert.equal(h.get('input-owner-icon').getAttribute('href'), '/static/icons.svg#i-lock');
});

test('browser tab metadata leaves Fastboot JSON intact and stays on the same origin', async () => {
  const h = harness();
  const body = '{ "action": "sequence-list" }';
  const options = {method:'POST', headers:{'Content-Type':'application/json'}, body};
  for (const url of ['/api/flash-target', 'https://other.example.test/api']) {
    const reply = h.clientFetch(url, options);
    const request = h.take(url);
    assert.equal(request.options.body, body);
    if (url.startsWith('/')) {
      assert.equal(request.options.headers.get('X-DeckLab-Client-Id'), h.clientId);
      assert.equal(request.options.headers.get('Content-Type'), 'application/json');
    } else {
      assert.equal(request.options, options);
    }
    request.resolve({});
    await reply;
  }
});

test('independent human pages cannot mistake another browser reservation for their own', async () => {
  const one = harness(), two = harness();
  assert.notEqual(one.clientId, two.clientId);
  const board = {key: 'A', label: 'A', alive: true,
    input_owner: {id: 'first', actor: 'web', client_id: one.clientId}};
  one.take('/api/devices').resolve({devices: [board]});
  two.take('/api/devices').resolve({devices: [board]});
  await drain();
  one.select('A');
  const spectator = two.select('A');
  assert.equal(one.get('input-owner-label').textContent, '释放输入');
  assert.equal(two.get('input-owner-label').textContent, '接管输入');
  spectator.data('blocked');
  assert.equal(two.sends().length, 0);
  two.get('b-input-owner').click();
  const takeover = two.take('/api/input-claim');
  assert.equal(takeover.options.headers.get('X-DeckLab-Client-Id'), two.clientId);
  assert.equal(takeover.body.takeover, true);
  assert.equal(takeover.body.expected_owner, 'first');
});

test('serial input and claims explain a board hold without retrying or releasing it', async () => {
  const h = await setup(), terminal = h.select('A');
  const busy = {ok:false, error:'board operation or recovery hold is active'};
  terminal.data('x');
  h.take('/api/session-send').resolve(busy, 423); await drain();
  assert.match(h.get('d-status').textContent, /写入失败.*板卡有操作正在执行或等待恢复/);
  h.get('b-input-owner').click();
  h.take('/api/input-claim').resolve(busy, 423); await drain();
  assert.match(h.get('d-status').textContent, /^板卡有操作正在执行或等待恢复.*任务记录/);
  assert.equal(h.sends().length, 1);
  assert.equal(h.requests.filter(r => r.url === '/api/input-claim').length, 1);
  assert.equal(h.requests.some(r => r.url === '/api/input-release'), false);
});

test('late input ownership response cannot affect a newly selected device or leave its button disabled', async () => {
  const h = await setup();
  h.select('A');
  h.get('b-input-owner').click();
  const request = h.take('/api/input-claim');
  assert.equal(h.get('b-input-owner').disabled, true);
  h.select('B');
  assert.equal(h.get('b-input-owner').disabled, false);
  request.resolve({ok: true, input_owner: {id: 'old', actor: 'web'}});
  await drain();
  assert.equal(h.get('input-owner-label').textContent, '占用输入');
  assert.equal(h.get('b-input-owner').disabled, false);
});

async function boardReservation(options = {}) {
  const h = harness(Object.assign({confirm: true, prompt: () => '核对原执行进程已停止'}, options));
  h.take('/api/access').resolve(options.access || {board_recovery_authorized: true});
  const owner = {id: 'board-claim', scope: 'board', serial: 'SN-A', actor: 'web', client_id: h.clientId,
    generation: 7, state: 'recovery', expires: 100, ...options.owner};
  h.take('/api/devices').resolve({extension_channels_enabled:options.channelsEnabled, devices: [
    {key: 'A', label: 'A', serial: 'SN-A', connection_id: 'old-uart', alive: true,
      input_owner:options.owner === null ? null : owner, channel_owners:options.channels, ...options.resources},
    {key: 'B', label: 'B', serial: 'SN-B', connection_id: 'other-uart', alive: true}
  ]});
  await drain();
  const terminal = h.select('A');
  return {h, owner, terminal};
}

test('the transport summary separates board, raw keyboard and individual command reservations', async () => {
  const {h} = await boardReservation({resources:{task_busy:false,
    serial_input_owner:{id:'keyboard', actor:'shared-agent/abcdef0123456789',connection_id:'old-uart'}}});
  const summary = h.get('transport-status');
  assert.match(summary.textContent,/整板待恢复/);
  assert.match(summary.textContent,/串口输入.*shared-agent\/abcdef0123456789/);
  assert.doesNotMatch(summary.textContent,/可预约/);
  h.select('B');
  assert.doesNotMatch(summary.textContent,/shared-agent|待恢复|可预约/);
});

test('extension channel snapshots report real conflicts without claiming an independent board', async () => {
  const access = {extension_channels_authorized:true};
  const channel = {id:'debug', label:'Bench probe', serial:'SN-A', connection_id:'old-uart', display:'device',
    type:'jtag', protocol:'cmsis-dap', mode:'exclusive', board_policy:'independent', conflicts:['serial','flash'],
    state:'busy', sessions:[{actor:'shared-agent/probe', state:'active'}]};
  const resources = {task_busy:false, session_counts:{}, extension_channels:[
    channel, {...channel,id:'station',label:'Hidden',display:'station'}, {...channel,id:'stale',label:'Stale',connection_id:'other-uart'},
    {...channel,id:'other',label:'Other',device:'B'}, {...channel,id:'other-serial',label:'Other',serial:'SN-B'}
  ]};
  const {h} = await boardReservation({access,channelsEnabled:true,owner:null,resources});
  assert.equal(h.get('b-extension-channels').hidden,false);
  const panel = h.get('transport-status');
  assert.match(panel.textContent,/Bench probe已占用.*jtag.*cmsis-dap.*独占.*独立于整板预约.*shared-agent\/probe/);
  assert.match(panel.textContent,/串口已占用Bench probe.*刷机 USB已占用Bench probe/);
  assert.match(panel.textContent,/整板可预约/);
  assert.doesNotMatch(panel.textContent,/Hidden|Stale|Other|串口可输入/);
  h.select('B');
  assert.doesNotMatch(panel.textContent,/Bench probe|shared-agent\/probe/);
  assert.equal(h.requests.some(r => r.url === '/api/channels'),false);
  const {h:respect} = await boardReservation({access,channelsEnabled:true,owner:null,resources:{
    ...resources,extension_channels:[{...channel,board_policy:'respect'}]}});
  assert.match(respect.get('transport-status').textContent,/板控已占用Bench probe.*整板通路使用中/);
  const {h:changed} = await boardReservation({access,channelsEnabled:true,owner:null,resources:{
    ...resources,extension_channels:[{...channel,state:'changed',board_policy:'respect'}]}});
  assert.match(changed.get('transport-status').textContent,/Bench probe连接变化.*整板可预约/);
  assert.doesNotMatch(changed.get('transport-status').textContent,/板控已占用/);
});

test('anonymous extension blocks and older components never expose a channel action', async () => {
  const resources = {task_busy:false, session_counts:{}, extension_blocks:['board','ssh','desktop'],
    extension_channels:[{id:'meter', label:'Private meter', display:'device', serial:'SN-A',
      conflicts:['ssh'], board_policy:'respect', sessions:[{actor:'other',state:'active'}]}]};
  for (const options of [{access:{extension_channels_authorized:true}},{access:{},channelsEnabled:true}]) {
    const {h} = await boardReservation({...options,owner:null,resources});
    assert.equal(h.get('b-extension-channels').hidden,true);
    h.get('b-extension-channels').click();
    const panel = h.get('transport-status');
    assert.match(panel.textContent,/SSH已占用扩展通路.*远程桌面已占用扩展通路.*整板通路使用中扩展通路/);
    assert.doesNotMatch(panel.textContent,/整板可预约|Private meter/);
    assert.equal(h.requests.some(r => r.url === '/api/channels'),false);
  }
});

test('ADB and SSH sessions may be shared while flash USB and the whole board need exclusive access', async () => {
  const peer = {id:'one', scope:'channel',serial:'SN-A', actor:'shared-agent/a', channel:'ssh',
    generation:4, connection_id:'old-uart',session_name:'compiling', state:'active', expires:2000000000};
  const {h} = await boardReservation({owner:null,channels:{ssh:[peer, {...peer,id:'two',generation:5,session_name:'test-run'}]},
    resources:{task_busy:false,serial_input_owner:null,session_counts:{adb:1},flash_connected:true,
      links:{serial:{state:'connected'},ssh:{state:'observed'},adb:{state:'connected'},fastboot:{state:'connected'}}}});
  const row = h.get('transport-status');
  assert.match(row.textContent,/串口可输入/);
  assert.match(row.textContent,/SSH可并行/);
  assert.match(row.textContent,/ADB可并行/);
  assert.match(row.textContent,/刷机 USB需独占/);
  assert.match(row.textContent,/compiling.*到期.*test-run/);
  assert.match(row.textContent,/整板通路使用中/);
  assert.doesNotMatch(row.textContent,/可预约/);
});

test('desktop control, file transfer and scoped work do not invent an exclusive board owner', async () => {
  const {h} = await boardReservation({owner:null,resources:{
    session_counts:{desktop:1,ssh:2,transfer:1},task_busy:true,session_active:true,
    task_activity:{exclusive:false,recovery:false,paths:{ssh:'running',transfer:'queued'}},
    desktop_activity:{mode:'control',actor:'shared-agent/display',provider:'rdp',transport:'network'},
    transfer_activity:{channel:'adb',actor:'shared-agent/file'},
    links:{control:{state:'configured',providers:['esphome-board','home-assistant','redfish']},
      serial:{state:'connected'},adb:{state:'connected'},ssh:{state:'connected'}}
  }});
  const panel = h.get('transport-status');
  assert.match(panel.textContent,/串口可输入/);
  assert.match(panel.textContent,/远程桌面键鼠控制/);
  assert.match(panel.textContent,/shared-agent\/display.*RDP/);
  assert.match(panel.textContent,/SSH执行中 · 2/);
  assert.match(panel.textContent,/文件传输排队中.*ADB · shared-agent\/file/);
  assert.match(panel.textContent,/板控已配置.*ESP32 USB.*Home Assistant.*Redfish/);
  assert.match(panel.textContent,/整板通路使用中/);
  assert.doesNotMatch(panel.textContent,/任务占用|串口已占用|整板可预约/);
  h.select('B');
  assert.doesNotMatch(panel.textContent,/shared-agent|键鼠控制|串口可输入|可预约/);
});

test('a direct transfer occupies the UART without blocking independent remote commands', async () => {
  const {h} = await boardReservation({owner:null,resources:{
    session_counts:{transfer:1,adb:1},task_busy:false,session_active:true,
    transfer_activity:{channel:'serial',actor:'web',client_id:'peer'},
    links:{serial:{state:'connected'},adb:{state:'connected'},ssh:{state:'connected'}}
  }});
  const panel = h.get('transport-status');
  assert.match(panel.textContent,/串口文件传输中/);
  assert.match(panel.textContent,/传输期间不能向串口输入/);
  assert.match(panel.textContent,/ADB可并行/);
  assert.match(panel.textContent,/SSH可并行/);
  assert.doesNotMatch(panel.textContent,/串口可输入|整板可预约/);
});

test('view-only desktop, unverified inventory and recovery are distinct from keyboard control', async () => {
  const {h} = await boardReservation({owner:null,resources:{session_counts:{desktop:1},task_busy:false,
    desktop_activity:{mode:'view',actor:'web',client_id:'peer'}}});
  const panel = h.get('transport-status');
  assert.match(panel.textContent,/远程桌面仅查看/);
  assert.match(panel.textContent,/串口可输入/);
  assert.doesNotMatch(panel.textContent,/键鼠控制|串口已占用/);
  const {h:legacy} = await boardReservation({owner:null,resources:{links:{adb:{state:'connected'}}}});
  assert.doesNotMatch(legacy.get('transport-status').textContent,/可输入|可预约|未占用|可并行/);
  const {h:blocked} = await boardReservation({owner:null,resources:{task_busy:true,session_counts:{},
    task_activity:{exclusive:true,recovery:true,paths:{flash:'recovery'}}}});
  const summary = blocked.get('transport-status');
  assert.match(summary.textContent,/刷机 USB待恢复/);
  assert.match(summary.textContent,/整板待恢复/);
  assert.match(summary.textContent,/查看任务.*任务详情/);
  assert.doesNotMatch(summary.textContent,/可输入|可预约|未占用|串口下方/);
});

test('only a verified idle inventory advertises a free board, separate from USB connectivity', async () => {
  const {h} = await boardReservation({owner:null,resources:{serial_input_owner:null,task_busy:false,session_counts:{}}});
  assert.match(h.get('transport-status').textContent,/整板可预约/);
  assert.doesNotMatch(h.get('transport-status').textContent,/刷机 USB可刷写/);
  const {h:busy} = await boardReservation({owner:null,resources:{task_busy:true,session_counts:{}}});
  assert.match(busy.get('transport-status').textContent,/任务占用/);
  assert.doesNotMatch(busy.get('transport-status').textContent,/可预约/);
});

test('serial command lease is read-only and recovery cannot target a different connection, channel or generation', async () => {
  for (const changed of [{connection_id:'new-uart'}, {generation:8}, {channel:'ssh'}, {scope:'board'}, null]) {
    const {h, owner, terminal} = await boardReservation({owner:{scope:'channel', channel:'serial', connection_id:'old-uart'}});
    terminal.data('do not write');
    assert.equal(h.sends().length, 0);
    assert.equal(h.get('d-in').disabled, true);
    assert.equal(h.get('input-owner-label').textContent, '恢复串口预约');
    h.get('b-input-owner').click();
    const check = h.take('/api/input-owner');
    assert.match(check.url, /scope=channel&channel=serial/);
    check.resolve({channel:'serial', input_owner:{...owner, ...changed}});
    await drain();
    assert.equal(h.requests.filter(r => r.url === '/api/input-claim').length, 0);
    if (changed) {
      assert.equal(h.dialogs.length, 0);
      assert.equal(h.requests.filter(r => r.url === '/api/input-release').length, 0);
      continue;
    }
    const recovery = h.take('/api/input-release');
    assert.equal(recovery.body.scope, 'channel');
    assert.equal(recovery.body.channel, 'serial');
    assert.equal(recovery.body.expected_generation, owner.generation);
    recovery.resolve({ok:true, channel:'serial', input_owner:null});
    await drain();
    assert.equal(h.get('d-in').disabled, false);
  }
});

test('remote sessions leave serial usable and recover only the selected generation', async () => {
  const common = {scope:'channel', serial:'SN-A', actor:'agent', generation:4, state:'active', connection_id:'old-uart'};
  const channels = {ssh:[{...common, id:'ssh-claim', channel:'ssh'}],
    adb:[{...common, id:'adb-claim', channel:'adb'}, {...common, id:'watch', channel:'adb', generation:7, session_name:'monitor'}]};
  const {h} = await boardReservation({owner:null, channels});
  assert.equal(h.get('d-in').disabled, false);
  assert.equal(h.get('input-owner-label').textContent, '占用输入');
  assert.match(h.get('input-options-trigger').textContent, /ADB × 2.*SSH/);
  assert.match(h.get('recover-channel-adb-7').textContent, /ADB #7.*monitor/);
  h.get('recover-channel-adb-7').click();
  const check = h.take('/api/input-owner');
  assert.match(check.url, /scope=channel&channel=adb&generation=7/);
  check.resolve({channel:'adb', input_owner:channels.adb[1]});
  await drain();
  const recovery = h.take('/api/input-release');
  assert.equal(recovery.body.channel, 'adb');
  assert.equal(recovery.body.scope, 'channel');
  assert.equal(recovery.body.expected_generation, 7);
  assert.match(h.dialogs[0].text, /ADB.*monitor/);
  recovery.resolve({ok:true, channel:'adb', input_owner:null});
  await drain();
  assert.equal(h.get('d-in').disabled, false);
  assert.match(h.get('input-options-trigger').textContent, /ADB.*SSH/);
  assert.doesNotMatch(h.get('input-options-trigger').textContent, /× 2/);
  h.get('recover-channel-adb-4').click();
  h.take('/api/input-owner').resolve({channel:'adb', input_owner:channels.adb[1]});
  await drain();
  assert.deepEqual(h.requests.filter(r => r.url === '/api/input-release').map(r => r.body.expected_generation), [7]);
  const restricted = await boardReservation({owner:null, channels:{ssh:channels.ssh}, access:{}});
  assert.equal(restricted.h.get('recover-channel-ssh-4').disabled, true);
});

test('board reservation stays read-only and recovery confirms the freshly queried generation', async () => {
  const {h, owner, terminal} = await boardReservation();
  terminal.data('must-not-write');
  assert.equal(h.sends().length, 0, 'matching web actor/page does not provide the board lease proof');
  assert.equal(h.get('d-in').disabled, true);
  assert.equal(h.get('input-owner-label').textContent, '恢复执行占用');
  h.get('b-input-owner').click();
  const query = h.take('/api/input-owner');
  assert.ok(query.url.includes('serial=SN-A'));
  assert.ok(!query.url.includes('connection_id='), 'board recovery survives UART re-enumeration');
  assert.equal(h.requests.filter(r => r.url === '/api/input-release').length, 0);
  query.resolve({input_owner: owner, execution_scope: 'collector', cross_platform_exclusive: false});
  await drain();
  const recovery = h.take('/api/input-release');
  assert.deepEqual(recovery.body, {key: 'A', serial: 'SN-A', actor: 'web', scope: 'board',
    expected_generation: 7, process_stopped_confirmed: true, reason: '核对原执行进程已停止'});
  assert.equal(h.dialogs[0].kind, 'confirm');
  assert.ok(h.dialogs[0].text.includes('web') && h.dialogs[0].text.includes('7') && h.dialogs[0].text.includes('待恢复'));
  assert.equal(h.requests.filter(r => r.url === '/api/input-claim').length, 0, 'recovery never silently takes over');
  recovery.resolve({ok: true, input_owner: null}); await drain();
  assert.equal(h.get('d-in').disabled, false);
  assert.equal(h.get('input-owner-label').textContent, '占用输入');
  assert.match(h.get('d-status').textContent, /原任务结果保持不变/);
});

test('board recovery is unavailable without explicit primary-access authorization', async () => {
  for (const access of [{}, {board_recovery_authorized: false, agent_share_enabled: true, open_access: true}]) {
    const {h} = await boardReservation({access});
    assert.equal(h.get('b-input-owner').disabled, true);
    assert.equal(h.get('d-in').disabled, true);
    h.get('b-input-owner').click();
    assert.equal(h.requests.filter(r => r.url.startsWith('/api/input-owner')).length, 0);
    assert.equal(h.requests.filter(r => r.url === '/api/input-release').length, 0);
  }
});

test('board recovery requires stop confirmation and a nonempty reason before any POST', async () => {
  for (const options of [{confirm: false}, {prompt: () => null}, {prompt: () => '   '}]) {
    const {h, owner} = await boardReservation(options);
    h.get('b-input-owner').click();
    h.take('/api/input-owner').resolve({input_owner: owner}); await drain();
    assert.equal(h.requests.filter(r => r.url === '/api/input-release').length, 0);
    assert.equal(h.requests.filter(r => r.url === '/api/input-claim').length, 0);
    assert.equal(h.get('d-in').disabled, true);
    assert.equal(h.get('b-input-owner').disabled, false);
    assert.match(h.get('d-status').textContent, /占用仍保留/);
  }
});

test('changed board reservation requires a new click instead of reusing recovery intent', async () => {
  for (const changed of [{id: 'new-owner'}, {generation: 8}]) {
    const {h, owner} = await boardReservation();
    const fresh = Object.assign({}, owner, changed);
    h.get('b-input-owner').click();
    h.take('/api/input-owner').resolve({input_owner: fresh}); await drain();
    assert.equal(h.dialogs.length, 0);
    assert.equal(h.requests.filter(r => r.url === '/api/input-release').length, 0);
    assert.match(h.get('d-status').textContent, /执行占用已变化/);
    assert.equal(h.get('d-in').disabled, true);
    h.get('b-input-owner').click();
    h.take('/api/input-owner').resolve({input_owner: fresh}); await drain();
    assert.equal(h.take('/api/input-release').body.expected_generation, fresh.generation);
  }
});

test('board recovery distinguishes an occupied keyboard, a task hold and a missing receipt', async () => {
  const task = 'f'.repeat(24);
  for (const failure of ['busy', 'keyboard', 'task', 'forbidden', 'lost', 'invalid']) {
    const {h, owner} = await boardReservation();
    h.get('b-input-owner').click();
    h.take('/api/input-owner').resolve({input_owner: owner}); await drain();
    const recovery = h.take('/api/input-release');
    if (failure === 'lost') recovery.reject(new Error('connection lost'));
    else if (failure === 'invalid') recovery.resolve({ok:true});
    else if (failure === 'keyboard') recovery.resolve({ok:false, code:'serial-input-held',
      error:'release serial input before recovering the lease'}, 423);
    else if (failure === 'task') recovery.resolve({ok:false, error:'board task is still active',
      blocking_task_id:task}, 423);
    else recovery.resolve({ok: false, error: failure, code: failure}, failure === 'busy' ? 423 : 403);
    await drain();
    assert.equal(h.get('d-in').disabled, true, failure);
    assert.equal(h.get('input-owner-label').textContent, '恢复执行占用', failure);
    assert.equal(h.get('b-input-owner').disabled, false, failure);
    const message = h.get('d-status').textContent;
    if (failure === 'lost' || failure === 'invalid') {
      assert.match(message, /恢复尚未确认.*不重复恢复/, failure);
      assert.doesNotMatch(message, /占用仍保留/, failure);
    } else if (failure === 'keyboard') {
      assert.match(message, /归还串口输入/);
      assert.doesNotMatch(message, /任务记录|HTTP 423/);
    } else if (failure === 'task') {
      assert.ok(message.includes(task) && message.includes('任务'));
    } else assert.match(message, /占用仍保留/, failure);
    assert.equal(h.requests.filter(r => r.url === '/api/input-release').length, 1, 'no automatic replay');
    assert.equal(h.requests.filter(r => r.url === '/api/input-claim').length, 0);
  }
});

test('stale board recovery GET cannot prompt or POST after switching the selected device', async () => {
  const {h, owner} = await boardReservation();
  h.get('b-input-owner').click();
  const query = h.take('/api/input-owner');
  h.select('B');
  query.resolve({input_owner: owner}); await drain();
  assert.equal(h.dialogs.length, 0);
  assert.equal(h.requests.filter(r => r.url === '/api/input-release').length, 0);
  assert.equal(h.get('input-owner-label').textContent, '占用输入');
  assert.equal(h.get('b-input-owner').disabled, false);
});

test('stale board recovery POST cannot update another selected device', async () => {
  const {h, owner} = await boardReservation();
  h.get('b-input-owner').click();
  h.take('/api/input-owner').resolve({input_owner: owner}); await drain();
  const recovery = h.take('/api/input-release');
  h.select('B');
  recovery.resolve({ok: true, input_owner: null}); await drain();
  assert.equal(h.get('input-owner-label').textContent, '占用输入');
  assert.equal(h.get('b-input-owner').disabled, false);
  assert.ok(!h.get('d-status').textContent.includes('已人工恢复'));
});

test('missing or invalid current board ownership never reuses a stale generation', async () => {
  for (const invalid of [null, {scope: 'board', serial: 'SN-A', id: 'board-claim', generation: true, state: 'recovery'}]) {
    const {h} = await boardReservation();
    h.get('b-input-owner').click();
    h.take('/api/input-owner').resolve({input_owner: invalid}); await drain();
    assert.equal(h.requests.filter(r => r.url === '/api/input-release').length, 0);
    assert.equal(h.dialogs.length, 0);
  }
});

test('device share bookmarks select the stable serial even after a label change', async () => {
  const h = harness({ hash: '#device=SN%20A&plan=23&job=23_123&record=800' });
  const inventory = {devices: [{key:'renamed', label:'renamed', serial:'SN A', dev:'/mock/tty', alive:true}]};
  h.take('/api/devices').resolve(inventory); await drain();
  assert.equal(h.get('detail').hidden, false);
  assert.equal(h.get('d-name').textContent, 'renamed');
  assert.ok(h.take('/api/session').url.includes('key=renamed'));
  const reads = () => ['sessions','activity'].map(name => h.requests.filter(r => r.url.startsWith('/api/' + name + '?')).length);
  assert.deepEqual(reads(), [1, 1], 'opening the bookmark already requested each panel once');
  h.intervals.find(item => item.delay === 3000).fn();
  h.take('/api/devices').resolve(inventory); await drain();
  assert.deepEqual(reads(), [2, 2], 'subsequent directory polls still refresh the panels');
  const invalid = await setup({ hash: '#device=%ZZ' });
  assert.equal(invalid.terminals.length, 0);
});

test('queued old xterm output and CSI 6n cannot reach the new device', async () => {
  const h = await setup();
  const old = h.select('A');
  h.take('/api/session').resolve(readResponse('A', 'A history\x1b[6n'));
  await drain();
  assert.equal(old.queued.length, 1);
  const current = h.select('B');
  assert.equal(old.disposed, true);
  old.flush();
  await drain();
  assert.equal(current.parsed, '');
  assert.equal(h.sends().length, 0);
  h.take('/api/session').resolve(readResponse('B', 'B live\x1b[6n'));
  await drain(); current.flush(); await drain();
  assert.equal(h.sends().length, 0, 'current serial view is also a passive renderer');
});

test('the first screen is requested before auxiliary panels on board and session switches', async () => {
  const h = await setup();
  const firstRead = start => h.requests.slice(start).find(r => /^\/api\/(session|sessions|activity|tasks|logs|commands|hardware)\?/.test(r.url));
  h.select('A');
  assert.match(firstRead().url, /^\/api\/session\?.*sid=serial/);
  h.take('/api/sessions').resolve({sessions:[{sid:'serial',kind:'serial'}, {sid:'ssh1',kind:'ssh'}]});
  await drain();
  const start = h.requests.length;
  chooseSSH(h);
  assert.match(firstRead(start).url, /^\/api\/session\?.*sid=ssh1/);
});

test('history requests yield to EventSource and skip a superseded selection', async () => {
  const h = await setup({sse:true});
  const logs = () => h.requests.filter(r => r.url.startsWith('/api/logs?'));
  h.select('A');
  const oldDeadline = h.timer(3000);
  h.fire(h.timer(450)[0]);
  h.select('B');
  assert.equal(h.get('d-loading-status').textContent, '');
  assert.equal(h.timers.has(oldDeadline[0]), false);
  oldDeadline[1].fn();
  assert.equal(h.streams.at(-1).closed, false);
  assert.equal(logs().length, 0);
  for (const [id, timer] of [...h.timers]) if (timer.delay === 0) h.fire(id);
  assert.equal(logs().length, 1);
  assert.match(logs()[0].url, /[?&]key=B(&|$)/);
  assert.equal(h.requests.filter(r => r.url.startsWith('/api/session?')).length, 0);
});

test('a slow first event shows progress without interrupting a quiet, connected terminal', async () => {
  const h = await setup({sse:true});
  h.select('A');
  const source = h.streams.at(-1);
  assert.equal(h.get('d-loading-status').textContent, '');
  h.showTerminalStatus('other operation');
  h.fire(h.timer(450)[0]);
  assert.match(h.get('d-loading-status').textContent, /正在读取终端/);
  source.emit(readResponse('A', '', 0));
  assert.equal(h.get('d-loading-status').textContent, '');
  assert.equal(h.get('d-status').textContent, 'other operation');
  assert.equal(h.timer(3000), undefined);
  assert.equal(source.closed, false);
  assert.equal(h.requests.filter(r => r.url.startsWith('/api/session?')).length, 0);
});

test('a silent stream recovers the first snapshot on the same connection and resumes at its cursor', async () => {
  let clock = 0;
  const h = harness({sse:true, performanceNow:() => clock});
  h.take('/api/access').resolve({});
  h.take('/api/devices').resolve({devices:[{key:'A', serial:'SN-A', connection_id:'uart-a',
    label:'A', dev:'/mock/A', alive:true}]});
  await drain();
  const terminal = h.select('A'), first = h.streams.at(-1);
  h.fire(h.timer(450)[0]);
  h.fire(h.timer(3000)[0]);
  assert.equal(first.closed, true);
  const poll = h.take('/api/session');
  assert.equal(poll.url.split('?')[1], first.url.split('?')[1]);
  assert.match(poll.url, /connection_id=uart-a/);
  const geometry = {cols:100, rows:30};
  clock = 1100;
  poll.resolve({...readResponse('A', '', 7), terminal_state:{managed:true,revision:3,geometry,phase:'shell'},
    terminal_snapshot:{data:Buffer.from('prompt>').toString('base64'),pending:'',geometry}});
  await drain(); terminal.flush();
  assert.equal(h.get('d-loading-status').textContent, '');
  assert.equal(h.timer(8000), undefined);
  h.fire(h.timer(10)[0]);
  const resumed = h.streams.at(-1);
  assert.match(resumed.url, /[?&]off=7&/);
  assert.match(resumed.url, /terminal_rev=3&/);
  assert.match(resumed.url, /connection_id=uart-a/);
  first.emit(readResponse('A', 'stale', 99)); first.fail();
  resumed.emit(readResponse('A', '!', 8));
  await drain(); terminal.flush();
  assert.match(terminal.parsed, /prompt>!$/);
  assert.equal(h.sends().length, 0);
});

test('a stalled session read cannot replace a successful retry or follow a device switch', async () => {
  const h = await setup();
  h.take('/api/access').resolve({});
  await drain();
  const terminal = h.select('A'), stalled = h.take('/api/session');
  h.fire(h.timer(8000)[0]);
  assert.equal(stalled.options.signal.aborted, true);
  assert.match(h.get('d-status').textContent, /读取超时/);
  h.fire(h.timer(250)[0]);
  const retry = h.take('/api/session');
  assert.equal(retry.url, stalled.url);
  stalled.resolve(readResponse('A', 'late', 20));
  await drain();
  assert.ok(h.timer(8000));
  assert.equal(h.timer(10), undefined);
  retry.resolve(readResponse('A', 'live', 4));
  await drain(); terminal.flush();
  assert.equal(terminal.parsed, 'live');
  assert.equal(h.get('d-status').textContent, '');
  h.fire(h.timer(10)[0]);
  const pending = h.take('/api/session'), timeout = h.timer(8000);
  h.select('B');
  assert.equal(pending.options.signal.aborted, true);
  assert.equal(h.timers.has(timeout[0]), false);
  timeout[1].fn();
  pending.reject(new Error('aborted'));
  await drain();
  assert.equal(h.timer(250), undefined);
  assert.equal(h.get('d-status').textContent, '');
  assert.equal(h.sends().length, 0);
});

test('SSE pushes output and falls back to offset polling without leaking old views', async () => {
  const h = await setup({ sse: true });
  const firstTerm = h.select('A'), first = h.streams.at(-1);
  assert.ok(first.url.includes('/api/session-events?'));
  assert.equal(h.requests.filter(r => r.url.startsWith('/api/session?')).length, 0);
  first.emit(readResponse('A', 'hello', 5)); await drain(); firstTerm.flush();
  assert.equal(firstTerm.parsed, 'hello');
  const secondTerm = h.select('B'), second = h.streams.at(-1);
  assert.equal(first.closed, true);
  first.emit(readResponse('A', 'stale', 10));
  second.emit(readResponse('B', 'world', 5)); await drain(); secondTerm.flush();
  assert.equal(secondTerm.parsed, 'world');
  second.fail();
  assert.equal(second.closed, true);
  const fallback = h.requests.filter(r => r.url.startsWith('/api/session?')).at(-1);
  assert.ok(fallback.url.includes('key=B'));
  assert.ok(fallback.url.includes('off=5'));
});

test('a Web disconnect resumes the same terminal and SSE cursor after bounded polling', async () => {
  const h = harness({sse:true});
  h.take('/api/devices').resolve({devices:[{key:'A', serial:'SN-A', connection_id:'board-generation-a',
    label:'A', dev:'/mock/A', alive:true}]});
  await drain();
  const terminal = h.select('A'), original = h.streams.at(-1);
  const query = url => new URL(url, 'http://fixture.test').searchParams;
  assert.equal(query(original.url).get('connection_id'), 'board-generation-a');
  original.emit(readResponse('A', 'hello', 5));
  await drain(); terminal.flush();
  original.fail();
  const first = h.take('/api/session');
  assert.equal(query(first.url).get('off'), '5');
  assert.equal(query(first.url).get('connection_id'), 'board-generation-a');
  first.resolve(readResponse('A', 'must not render', 20), 503);
  await drain(); terminal.flush();
  assert.equal(terminal.parsed, 'hello');
  assert.match(h.get('d-status').textContent, /读取失败/);
  h.fire(h.timer(250)[0]);
  h.take('/api/session').reject(new Error('connection refused'));
  await drain();
  h.fire(h.timer(500)[0]);
  h.take('/api/session').resolve(readResponse('A', ' world', 11));
  await drain(); terminal.flush();
  assert.equal(h.get('d-status').textContent, '');
  h.fire(h.timer(10)[0]);
  const resumed = h.streams.at(-1);
  assert.notEqual(resumed, original);
  assert.equal(query(resumed.url).get('off'), '11');
  assert.equal(query(resumed.url).get('connection_id'), 'board-generation-a');
  original.emit(readResponse('A', 'stale stream', 99));
  resumed.emit(readResponse('A', '!', 12));
  await drain(); terminal.flush();
  assert.equal(terminal.parsed, 'hello world!');
  assert.equal(h.terminals.length, 1);
  terminal.data('x');
  await drain();
  assert.equal(h.sends().length, 1);
  assert.equal(h.sends()[0].body.connection_id, 'board-generation-a');
});

test('old servers without SSE keep polling and probe it with backoff', async () => {
  let clock = 0;
  const h = await setup({sse:true, performanceNow:() => clock});
  h.select('A');
  h.streams.at(-1).fail();
  h.take('/api/session').resolve(readResponse('A', '1', 1));
  await drain();
  h.fire(h.timer(10)[0]);
  assert.equal(h.streams.length, 1);
  clock = 1000;
  h.take('/api/session').resolve(readResponse('A', '2', 2));
  await drain();
  h.fire(h.timer(10)[0]);
  assert.equal(h.streams.length, 2);
  h.streams.at(-1).fail();
  clock = 2000;
  h.take('/api/session').resolve(readResponse('A', '3', 3));
  await drain();
  h.fire(h.timer(10)[0]);
  assert.equal(h.streams.length, 2);
  assert.match(h.take('/api/session').url, /[?&]off=3(&|$)/);
});

test('typing is ordered; unsent input and late send errors are discarded on switch', async () => {
  const h = await setup(); const old = h.select('A');
  old.data('1'); old.data('2'); old.data('3'); await drain();
  assert.deepEqual(h.sends().map(r => r.body.data), ['1']);
  h.sends()[0].resolve({ ok: true }); await drain();
  assert.deepEqual(h.sends().map(r => r.body.data), ['1', '23']);
  h.select('B'); h.showTerminalStatus('B status');
  h.sends()[1].reject(new Error('old failure')); await drain();
  old.data('stale'); await drain();
  assert.equal(h.sends().length, 2);
  assert.equal(h.get('d-status').textContent, 'B status');
});

test('closing a terminal disposes its stream and prevents queued input or fallback reads', async () => {
  const h = await setup({ sse: true }); const terminal = h.select('A');
  const stream = h.streams.at(-1);
  terminal.data('first'); terminal.data('queued'); await drain();
  const writing = h.sends()[0];
  h.get('b-close').click();
  assert.equal(terminal.disposed, true);
  assert.equal(stream.closed, true);
  stream.emit(readResponse('A', 'late output', 11)); stream.fail();
  writing.resolve({ ok: true }); await drain(); terminal.flush();
  terminal.data('late input'); await drain();
  assert.equal(h.sends().length, 1);
  assert.equal(h.requests.filter(r => r.url.startsWith('/api/session?')).length, 0);
  assert.equal(terminal.parsed, '');
  assert.equal(h.get('detail').hidden, true);
});

test('late session, log and identify responses stay with their original device', async () => {
  const h = await setup(); h.select('A');
  h.take('/api/access').resolve({}); await drain();
  const sessions = h.take('/api/sessions'), logs = h.take('/api/logs');
  h.get('b-identify').click(); const identify = h.take('/api/task-start');
  h.select('B');
  sessions.resolve({ key: 'A', sessions: [{ sid: 'ssh-old', kind: 'ssh' }] });
  logs.resolve({ key: 'A', label: 'A logs', files: [{ name: 'old.log', path: 'old', size: 1 }] });
  identify.resolve({ ok: true, task: { id: 'identify-old', state: 'completed', result: { ok: true, serial: 'A serial' } } }); await drain();
  assert.deepEqual(h.get('d-tabs').children.map(x => x.textContent), ['串口', 'ADB', '+ SSH 会话SSH 设置']);
  assert.equal(h.get('d-logs').children.length, 0);
  assert.equal(h.get('d-info').hidden, true);
  assert.equal(h.get('d-status').textContent, '');
  assert.equal(identify.body.key, 'A');
});

test('provisional identity is labeled as a candidate and warns about archive promotion', async () => {
  const h = harness();
  h.take('/api/devices').resolve({ devices: [{ key: 'milkv2', label: 'milkv2', serial: '0061020304050607',
    alive: true, dev: '/mock/ttyUSB1', info: { serial: '0061020304050607',
      serial_source: 'soc-sysfs', identity_status: 'provisional' } }] });
  await drain(); h.select('milkv2');
  const info = h.get('d-info').textContent;
  assert.match(info, /候选身份编号0061020304050607/);
  assert.match(info, /身份状态待确认（直接读取 EEPROM/);
  const cardText = h.get('grid').children[0].children.map(x => x.textContent).join(' ');
  assert.ok(cardText.includes('尚未正式确认'));
});

test('hourly serial probe failures remain visible on device cards until recovery', async () => {
  const h = harness();
  const device = { key: 'A', label: 'A', serial: 'SN-A', alive: true, state: 'online',
    serial_health: { status: 'error', reason: '串口主动探测失败：等待板子完整响应超时', last_success: 0 } };
  h.take('/api/devices').resolve({ devices: [device] });
  await drain();
  let card = h.get('grid').children[0];
  assert.ok(card.textContent.includes('探测异常'));
  assert.ok(card.textContent.includes('等待板子完整响应超时'));
  assert.ok(card.title.includes('串口收发验证：'));
  h.intervals.find(interval => interval.delay === 3000).fn();
  h.take('/api/devices').resolve({ devices: [{ ...device,
    serial_health: { status: 'ok', reason: '', last_success: Date.now() / 1000 } }] });
  await drain(); card = h.get('grid').children[0];
  assert.ok(!card.textContent.includes('探测异常'));
  assert.ok(card.textContent.includes('在线'));
});

test('UART silence shows the selected model wiring without any probe and clears on actual bytes', async () => {
  const h = harness({sse:true});
  const device = {key:'A', label:'A', serial:'SN-A', connection_id:'one', alive:true, state:'online',
    info:{model:'SpacemiT K1 MUSE-Pi-Pro'}, serial_health:{wiring_hint:'no-output',wiring_off:0}};
  h.take('/api/devices').resolve({devices:[device]}); await drain();
  h.select('A');
  const host = h.get('d-serial-wiring'), stream = h.streams.at(-1);
  const refresh = async board => {
    h.intervals.find(i => i.delay === 3000).fn();
    h.take('/api/devices').resolve({devices:[board]}); await drain();
  };
  const all = n => [n, ...(n.children || []).flatMap(all)];
  assert.equal(host.textContent,'');
  stream.emit({...readResponse('A',''),alive:true}); await drain();
  assert.match(host.textContent,/尚未收到数据/);
  assert.match(host.textContent,/已供电/);
  assert.match(host.textContent,/TX → 转串口 RX白线母头.*RX → 转串口 TX绿线母头/);
  assert.match(host.textContent,/GND → 转串口 GND黑线母头/);
  assert.match(host.textContent,/GND/);
  assert.ok(all(host).some(n => n.tagName === 'img' && /muse/i.test(n.getAttribute('src'))));
  assert.doesNotMatch(host.textContent,/接反/);
  stream.emit({...readResponse('A','boot'),alive:true}); await drain();
  assert.equal(host.textContent,'');
  await refresh(device);
  assert.equal(host.textContent,'','stale silence must not reappear');
  await refresh({...device,serial_health:{wiring_hint:'no-response',wiring_off:4}});
  assert.match(host.textContent,/转串口 TX → 板端 RX/);
  assert.match(host.textContent,/请勿重复发送/);
  all(host).find(n => n.tagName === 'button' && n.textContent === '×').click(); await drain();
  await refresh({...device,serial_health:{wiring_hint:'no-response',wiring_off:4}});
  assert.equal(host.textContent,'');
  await refresh({...device,serial_health:{wiring_hint:'reset-silent',wiring_off:4}});
  assert.match(host.textContent,/可能是 TX\/RX 接反/);
  stream.emit({...readResponse('A',' ok',7),alive:true}); await drain();
  assert.equal(host.textContent,'');
  assert.equal(h.requests.some(r=>/\/(?:input|probe|task-start|write)\b/.test(r.url)),false);
});

test('UART advice never guesses a pinout or follows stale, busy or disconnected terminals', async () => {
  const h = harness({sse:true});
  const device = {key:'A', label:'K3 Pico-ITX', serial:'SN-A', connection_id:'one', alive:true, state:'online',
    serial_health:{wiring_hint:'no-output',wiring_off:0}};
  h.take('/api/devices').resolve({devices:[device]}); await drain();
  h.select('A');
  const host = h.get('d-serial-wiring'), stream = h.streams.at(-1);
  const all = n => [n, ...(n.children || []).flatMap(all)];
  const refresh = async changes => {
    h.intervals.find(i => i.delay === 3000).fn();
    h.take('/api/devices').resolve({devices:[{...device,...changes}]}); await drain();
  };
  stream.emit({...readResponse('A',''),alive:true}); await drain();
  assert.match(host.textContent,/板端 TX → 转串口 RX/);
  assert.ok(!all(host).some(n => n.tagName === 'img'));
  all(host).find(n => n.tagName === 'button' && n.textContent === 'K3 Pico-ITX').click(); await drain();
  assert.ok(all(host).some(n => n.tagName === 'img' && /pico/.test(n.getAttribute('src'))));
  for (const changes of [{busy:true},{serial_conflict:{process:'other'}},{capture_paused:true},
    {flash_connected:true},{registry_degraded:true},{serial_health:{wiring_hint:'other',wiring_off:0}},{serial_health:{}}]) {
    await refresh(changes);
    assert.equal(host.textContent,'',JSON.stringify(changes));
  }
  await refresh({serial_health:{wiring_hint:'garbled',wiring_off:2}});
  assert.equal(host.textContent,'');
  h.streams.at(-1).emit({...readResponse('A','??'),alive:true}); await drain();
  assert.match(host.textContent,/波特率和 GND/);
  assert.doesNotMatch(host.textContent,/接反/);
  await refresh({serial_health:{}});
  assert.equal(host.textContent,'');
  await refresh({serial_health:{wiring_hint:'reset-silent',wiring_off:2}});
  assert.match(host.textContent,/接反/);
  await refresh({connection_id:'two'});
  assert.equal(host.textContent,'');
  stream.emit({...readResponse('A',''),alive:true}); await drain();
  assert.equal(host.textContent,'');
});

test('serial silence is distinct from capture liveness and clears with new data or a new connection', async () => {
  const h = harness();
  const device = {key:'A', label:'A', serial:'SN-A', connection_id:'one', alive:true, state:'online',
    last_rx:10, last_health_check:30, serial_health:{status:'ok', last_success:9}};
  h.take('/api/devices').resolve({devices:[device]});
  await drain();
  h.select('A');
  const refresh = async board => {
    h.intervals.find(interval => interval.delay === 3000).fn();
    h.take('/api/devices').resolve({devices:[board]});
    await drain();
  };
  const check = expected => {
    const card = h.get('grid').children[0], title = h.get('terminal-board-identity');
    assert.equal(card.textContent.includes('串口无回传'), expected);
    assert.equal(card.textContent.includes('采集器在线'), expected);
    assert.equal(title.textContent.includes('串口无回传'), expected);
  };
  check(false);
  const silent = {...device, serial_health:{...device.serial_health, no_rx_since:15}};
  await refresh(silent);
  check(true);
  await refresh({...device, last_rx:31});
  check(false);
  await refresh(silent);
  check(true);
  await refresh({...device, connection_id:'two'});
  check(false);
});

test('external serial conflicts follow the selected attachment, including Windows open failures', async () => {
  const h = harness();
  const board = {key:'A', label:'A', serial:'SN-A', dev:'/dev/ttyUSB4', connection_id:'one', alive:true, state:'online'};
  h.take('/api/devices').resolve({devices:[board]});
  await drain();
  h.select('A');
  const refresh = async device => {
    h.intervals.find(interval => interval.delay === 3000).fn();
    h.take('/api/devices').resolve({devices:[device]});
    await drain();
    return h.get('grid').children[0].textContent;
  };
  const banner = () => h.get('terminal-serial-conflict').textContent;
  assert.equal(banner(), '');
  const reader = {kind:'reader', process:'minicom', pid:123};
  assert.match(await refresh({...board, serial_conflict:reader}), /串口占用冲突.*minicom/);
  assert.match(banner(), /minicom.*PID 123.*丢失输出/);
  await refresh({...board, serial_conflict:{kind:'lock'}});
  assert.match(banner(), /串口可能被占用/);
  assert.doesNotMatch(banner(), /PID/);
  await refresh(board);
  assert.equal(banner(), '');
  await refresh({...board, serial_conflict:reader});
  const next = {...board, dev:'COM7', connection_id:'two', state:'pending', alive:false, serial:''};
  assert.match(await refresh({...next, serial_conflict:{kind:'busy'}}), /串口占用冲突.*自动重试/);
  assert.equal(banner(), '', 'an old terminal must not follow a replaced port');
  const denied = await refresh({...next, serial_conflict:{kind:'access_denied'}});
  assert.match(denied, /串口访问被拒绝.*权限/);
  assert.doesNotMatch(denied, /串口占用冲突/);
  assert.doesNotMatch(await refresh({...next, alive:true, connection_id:'three'}), /占用|访问被拒绝/);
});

test('serial open failures follow the current port and clear on recovery', async () => {
  const h = harness();
  const port = {key:'port', dev:'/dev/cu.usbserial-A', state:'pending', alive:false, connection_id:'failed'};
  h.take('/api/devices').resolve({devices:[port]});
  await drain();
  const refresh = async device => {
    h.intervals.find(interval => interval.delay === 3000).fn();
    h.take('/api/devices').resolve({devices:[device]});
    await drain();
    return h.get('grid').children[0].textContent;
  };
  for (const dev of [port.dev, '/dev/ttyUSB2', 'COM3']) {
    const failed = {...port, dev, fail_count:1};
    const error = await refresh(failed);
    assert.match(error, /串口打开失败.*驱动.*自动重试/);
    assert.doesNotMatch(error, /USB 临时身份|串口占用冲突/);
    assert.doesNotMatch(await refresh({...failed, fail_count:0}), /串口打开失败/);
    const busy = await refresh({...failed, serial_conflict:{kind:'reader', process:'test-terminal', pid:123}});
    assert.match(busy, /串口占用冲突.*test-terminal.*自动重试/);
    assert.doesNotMatch(busy, /串口打开失败|驱动/);
    const denied = await refresh({...failed, serial_conflict:{kind:'access_denied'}});
    assert.match(denied, /串口访问被拒绝.*权限.*自动重试/);
    assert.doesNotMatch(denied, /串口打开失败|驱动/);
    assert.equal(denied.includes('Mac'), dev === port.dev);
    const fresh = await refresh({...failed, alive:true, connection_id:'ready'});
    assert.match(fresh, /USB 临时身份/);
    assert.doesNotMatch(fresh, /被拒绝|自动重试/);
    assert.doesNotMatch(await refresh({...failed, state:'offline', dev:'', last_dev:dev}), /串口打开失败/);
  }
});

test('a reconnected serial port offers identification for the new attachment only', async () => {
  const h = harness();
  const prior = {serial:'OLD', label:'Earlier board', observed_at:100, others:[]};
  const port = {key:'unbound', serial:'', dev:'/dev/ttyUSB2', state:'pending', alive:true, probe_mode:'linux',
    connection_id:'fresh', bytes:0, port_candidate:{...prior, reconnected:true}};
  h.take('/api/devices').resolve({devices:[port]});
  await drain();
  h.select(port.key);
  const banner = () => h.get('terminal-serial-conflict').textContent;
  const card = () => h.get('grid').children[0].textContent;
  const refresh = async next => {
    h.intervals.find(interval => interval.delay === 3000).fn();
    h.take('/api/devices').resolve({devices:[next]});
    await drain();
  };
  assert.match(card(), /重新接入.*尚未收到数据/);
  assert.doesNotMatch(banner(), /识别设备/);
  h.take('/api/access').resolve({board_recovery_authorized:true});
  await drain();
  await refresh(port);
  assert.match(banner(), /尚未收到数据.*识别设备/);
  await refresh({...port, bytes:36});
  assert.doesNotMatch(card(), /尚未收到数据/);
  assert.match(banner(), /已收到数据/);
  await refresh({...port, serial_conflict:{kind:'reader'}});
  assert.doesNotMatch(banner(), /识别设备/);
  assert.match(banner(), /占用冲突/);
  for (const change of [{port_candidate:prior}, {port_candidate:undefined}, {busy:true}, {probe_mode:'manual'},
    {registry_degraded:true}, {capture_paused:true}, {management_mode:'port'}, {serial:'OTHER',state:'online'}]) {
    await refresh({...port,...change});
    assert.doesNotMatch(banner(), /识别设备/);
  }
  await refresh(port);
  assert.equal(h.requests.filter(r => r.url === '/api/task-start').length, 0);
  const button = h.get('b-reidentify');
  button.click();
  const start = h.take('/api/task-start');
  assert.equal(start.body.kind, 'identify');
  assert.equal(start.body.connection_id, 'fresh');
  assert.ok(!JSON.stringify(start.body).includes('OLD'));
  await refresh({...port,connection_id:'replacement'});
  assert.equal(banner(), '', 'do not follow the same key to its replacement');
  button.click();
  assert.equal(h.requests.filter(r => r.url === '/api/task-start').length, 1);
});

test('a brief reconnect keeps a single searchable name without reusing the old connection', async () => {
  const h = harness();
  const old = {serial:'BOARD-1', key:'old', label:'Lab board', state:'offline', alive:false, last_path:'slot'};
  const hint = {serial:old.serial, label:old.label, observed_at:10, reconnected:true, reconnect_ms:402,
    others:[{label:'Unrelated board', serial:'OTHER', observed_at:5}]};
  const port = {key:'pending', state:'pending', by_path:'slot', dev:'/dev/ttyUSB2', serial:'', alive:true,
    bytes:0, connection_id:'new', probe_mode:'linux', port_candidate:hint};
  const grid = h.get('grid');
  const refresh = async (device, archived = old) => {
    h.intervals.find(interval => interval.delay === 3000).fn();
    h.take('/api/devices').resolve({devices:[archived, device]});
    await drain();
  };
  h.take('/api/access').resolve({board_recovery_authorized:true});
  h.take('/api/devices').resolve({devices:[old, port]});
  await drain();
  assert.deepEqual(grid.children.map(item => item.dataset.key), ['pending']);
  const card = () => grid.children.find(item => item.dataset.key === 'pending').textContent;
  assert.match(card(), /Lab board.*板号待核.*ttyUSB2.*串口已重连.*402 ms/);
  assert.doesNotMatch(card(), /Unrelated board|上次是|USB 临时身份/);
  assert.equal((card().match(/串口已重连/g) || []).length, 1);
  await refresh({...port, bytes:60});
  assert.match(card(), /Lab board.*402 ms/);
  const children = node => (node.children || []).flatMap(child => [child, ...children(child)]);
  const archive = children(grid).find(item => item.tagName === 'button' && item.textContent.includes('原板记录'));
  assert.ok(archive);
  archive.click();
  assert.equal(h.get('d-name').textContent, 'Lab board');
  assert.match(h.get('terminal-serial-conflict').textContent, /402 ms.*板号待核.*查看新连接/);
  assert.equal(h.requests.filter(r => r.url === '/api/task-start').length, 0);
  await refresh(port, {...old, management:{reachable:true}});
  assert.equal(grid.children.length, 2, 'keep independent management available');
  for (const duration of [0, -1, 2001, '400', null, 2.5]) {
    await refresh({...port, port_candidate:{...hint, reconnect_ms:duration}});
    assert.match(card(), /待识别.*USB 临时身份/);
    assert.doesNotMatch(card(), /板号待核/);
  }
  await refresh({...port, serial_conflict:{kind:'reader'}});
  assert.doesNotMatch(card(), /板号待核|402 ms/);
  await refresh({...port, port_candidate:{...hint, reconnect_ms:2000}});
  assert.match(card(), /板号待核.*2000 ms/);
  await refresh({...port, state:'online', label:'Another board', serial:'OTHER'});
  assert.doesNotMatch(card(), /Lab board|板号待核|串口已重连/);
});

test('an open terminal stays on its own board until the owner chooses the current replacement', async () => {
  const h = harness();
  const board = {serial:'BOARD-1', key:'old', label:'Lab board', state:'online', alive:true,
    dev:'/dev/ttyUSB1', by_path:'slot', connection_id:'before'};
  const offline = {serial:board.serial, key:board.key, label:board.label, state:'offline', alive:false, last_path:'slot'};
  const port = {key:'pending', serial:'', dev:'/dev/ttyUSB2', by_path:'slot', state:'pending', alive:true,
    bytes:0, connection_id:'replacement', probe_mode:'linux', port_candidate:{
      serial:board.serial, label:board.label, observed_at:10, reconnected:true, reconnect_ms:407, others:[]}};
  h.take('/api/access').resolve({board_recovery_authorized:true});
  h.take('/api/devices').resolve({devices:[board]});
  await drain();
  h.select(board.key);
  const update = async devices => {
    h.intervals.find(interval => interval.delay === 3000).fn();
    h.take('/api/devices').resolve({devices});
    await drain();
  };
  await update([offline]);
  const banner = () => h.get('terminal-serial-conflict').textContent;
  assert.equal(banner(), '');
  await update([offline, port]);
  assert.equal(h.get('grid').children.length, 1);
  assert.equal(h.get('d-key').textContent, 'SN BOARD-1');
  assert.match(banner(), /串口已重连.*407 ms.*板号待核.*查看新连接/);
  const stale = h.get('b-view-reconnect');
  await update([offline, {...port, busy:true}]);
  assert.equal(banner(), '');
  stale.click();
  assert.equal(h.get('d-key').textContent, 'SN BOARD-1');
  await update([offline, {...port, connection_id:'newer'}]);
  assert.match(banner(), /查看新连接/);
  h.get('b-view-reconnect').click();
  assert.equal(h.get('d-key').textContent, 'pending');
  assert.match(banner(), /识别设备/);
  // The pending key is stable across USB resets. Its connection ID is not.
  await update([offline, {...port, connection_id:'third'}]);
  assert.match(banner(), /查看新连接/);
  assert.doesNotMatch(banner(), /识别设备/);
  h.get('b-view-reconnect').click();
  assert.match(banner(), /识别设备/);
  await update([offline, {...port, connection_id:'fourth', by_path:'unrelated'}]);
  assert.equal(banner(), '');
  assert.equal(h.requests.filter(r => r.url === '/api/task-start').length, 0);
});

test('a short verified reconnect stays online and offers a new terminal without probing', async () => {
  const h = harness();
  const board = {serial:'BOARD-1', key:'board-a', label:'Lab board', state:'online', alive:true,
    dev:'/dev/ttyUSB1', by_path:'slot', connection_id:'before'};
  h.take('/api/access').resolve({board_recovery_authorized:true});
  h.take('/api/devices').resolve({devices:[board]});
  await drain();
  h.select(board.key);
  const banner = () => h.get('terminal-serial-conflict').textContent;
  h.take('/api/session').resolve({error:'device connection changed'}, 404);
  await drain();
  assert.match(h.get('d-status').textContent, /设备连接已变化/);
  const retry = h.timer(250)[0];
  const update = async (id, changes = {}) => {
    h.intervals.find(interval => interval.delay === 3000).fn();
    h.take('/api/devices').resolve({devices:[{...board, dev:'/dev/ttyUSB2', connection_id:id,
      capture_events:[{event:'serial-capture-started', connection_id:id, reconnect_ms:512}], ...changes}]});
    await drain();
  };
  await update('next');
  assert.equal(h.get('grid').children.length, 1);
  assert.equal(h.get('d-status').textContent, '');
  assert.equal(h.timers.has(retry), false, 'the old connection no longer retries');
  const readCount = () => h.requests.filter(r => r.url.startsWith('/api/session?')).length;
  const priorReads = readCount();
  h.get('b-redraw').click();
  await drain();
  assert.equal(readCount(), priorReads, 'redraw does not restart the pinned terminal');
  assert.match(h.get('grid').textContent, /Lab board.*在线/);
  assert.match(banner(), /串口已重连.*512 ms.*查看新连接/);
  assert.doesNotMatch(banner(), /板号待核|识别设备/);
  const stale = h.get('b-view-reconnect');
  await update('next', {capture_events:[{event:'serial-capture-started', connection_id:'before', reconnect_ms:512}]});
  assert.equal(banner(), '');
  stale.click();
  assert.equal(h.requests.some(r => r.url.startsWith('/api/session?') && r.url.includes('connection_id=next')), false);
  await update('next', {by_path:'another'});
  assert.equal(banner(), '');
  await update('latest');
  h.get('b-view-reconnect').click();
  assert.equal(banner(), '');
  assert.equal(h.get('d-key').textContent, 'SN BOARD-1');
  assert.ok(h.requests.some(r => r.url.startsWith('/api/session?') && r.url.includes('connection_id=latest')));
  assert.equal(h.requests.filter(r => ['/api/task-start','/api/session-send'].includes(r.url)).length, 0);
});

test('switching pending and confirmed devices never reuses identity details', async () => {
  const h = harness();
  h.take('/api/devices').resolve({ devices: [
    { key: 'known', label: 'known', serial: 'SN-KNOWN', connection_id: 'known-1', alive: true,
      info: { serial: 'SN-KNOWN', hostname: 'known', serial_source: 'eeprom-onie',
        identity_status: 'confirmed', ts: 11 } },
    { key: 'pending', label: 'pending', serial: '', state: 'pending', connection_id: 'pending-1', alive: true,
      info: {} },
  ] });
  await drain();
  const pendingCard = h.get('grid').children.find(card => card.dataset.key === 'pending');
  assert.ok(pendingCard.children[0].children[0].textContent.includes('待识别'));
  assert.ok(!pendingCard.children.some(x => x.textContent.includes('EEPROM 尚未写入')),
    'unprobed USB reconnect is not proof of missing EEPROM');
  h.select('known');
  assert.match(h.get('d-info').textContent, /身份来源板载 EEPROM/);
  h.select('pending');
  assert.equal(h.get('d-info').hidden, true);
  h.select('known');
  assert.equal(h.get('d-info').hidden, false);
  assert.match(h.get('d-info').textContent, /身份来源板载 EEPROM（ONIE/);
});

test('device information shows the selected board links and refreshes them when USB mode changes', async () => {
  const h = harness();
  const board = {key: 'known', label: 'Known', serial: 'SAMPLE-1', connection_id: 'one', alive: true};
  const inventory = links => ({devices: [{...board, links}]});
  h.take('/api/devices').resolve(inventory({adb: {state:'connected', capabilities:['adb']}}));
  await drain(); h.select('known');
  assert.match(h.get('d-info').textContent, /设备链路ADB已连接终端/);
  h.intervals.find(interval => interval.delay === 3000).fn();
  h.take('/api/devices').resolve(inventory({adb:{state:'last_seen', capabilities:[]},
    fastboot:{state:'connected', capabilities:['flash']}}));
  await drain();
  assert.match(h.get('d-info').textContent, /ADB曾检测到Fastboot已连接刷写/);
  assert.doesNotMatch(h.get('d-info').textContent, /ADB已连接/);
});

test('device information groups configured control routes by action without dropping serial-only actions', async () => {
  const h = harness();
  h.take('/api/devices').resolve({devices:[{key:'fixture', serial:'SAMPLE-A', connection_id:'original', alive:true,
    links:{control:{state:'configured', capabilities:['hardware-reset','hardware-enter-download','hardware-power-on'],
      routes:{reset:['esphome-board','home-assistant'],'enter-download':['esphome-board','home-assistant'],'power-on':['esphome-board']}}}}]});
  await drain(); h.select('fixture');
  const info = h.get('d-info').textContent;
  assert.match(info, /板卡控制已配置复位 \/ 进入下载模式 · USB 串口 · 备用 Home Assistant（网络）上电 · USB 串口/);
});

test('pending view follows its promoted board after collector restart', async () => {
  const h = harness();
  h.take('/api/devices').resolve({ devices: [{
    key: 'unprovisioned-path', label: 'unprovisioned-path', serial: '', state: 'pending',
    connection_id: 'old-connection', by_path: 'usb-port-1', alive: true, dev: '/mock/ttyUSB2',
  }] });
  await drain(); const old = h.select('unprovisioned-path');
  assert.equal(h.get('d-name').textContent, '待识别');
  assert.equal(h.get('d-dev').textContent, '/mock/ttyUSB2');
  assert.equal(h.get('d-key').hidden, true);
  h.intervals.find(interval => interval.delay === 3000).fn();
  h.take('/api/devices').resolve({ devices: [{
    key: 'milkv', label: 'milkv', serial: 'SAMPLE-K1-000001', state: 'online',
    connection_id: 'new-connection', by_path: 'usb-port-1', alive: true, dev: '/mock/ttyUSB2',
    info: { serial: 'SAMPLE-K1-000001', serial_source: 'eeprom-onie', identity_status: 'confirmed' },
  }] });
  await drain();
  assert.equal(old.disposed, true);
  assert.equal(h.get('d-name').textContent, 'milkv');
  assert.equal(h.get('d-key').textContent, 'SN SAMPLE-K1-000001');
  assert.ok(h.requests.filter(r => r.url.startsWith('/api/session?')).at(-1).url.includes('key=milkv'));
});

test('preparing a board swap moves the live UART to an unprovisioned view', async () => {
  let approved = false;
  const h = harness({confirm: () => approved});
  h.take('/api/devices').resolve({ devices: [{ key: 'milkv', label: 'milkv', serial: 'SN001',
    state: 'online', connection_id: 'connection-1', by_path: 'usb-1', alive: true,
    dev: '/mock/ttyUSB1', hostname: 'riscv-118',
    info: { serial: 'SN001', hostname: 'riscv-118', serial_source: 'device-tree',
      identity_status: 'provisional', ts: 12 } }] });
  await drain(); h.select('milkv');
  assert.equal(h.get('b-switch').hidden, false);
  const status = h.get('d-status').textContent;
  h.get('b-switch').click();
  assert.match(h.dialogs[0].text, /串口和刷机关联.*\nmilkv · SN SN001/);
  assert.ok(!h.requests.some(r => r.url === '/api/switch-mode'));
  assert.equal(h.get('d-status').textContent, status);
  assert.equal(h.get('d-name').textContent, 'milkv');
  approved = true;
  h.get('b-switch').click();
  const request = h.take('/api/switch-mode');
  assert.deepEqual(request.body, { key: 'milkv', serial: 'SN001', connection_id:'connection-1', actor: 'web' });
  request.resolve({ ok: true, device_key: 'unprovisioned-path', serial: '', old_serial: 'SN001', connection_id:'replacement-1' });
  await drain();
  assert.equal(h.get('d-key').textContent, 'unprovisioned-path');
  assert.equal(h.get('d-info').hidden, true);
  assert.equal(h.get('d-name').textContent, '待识别');
  assert.equal(h.get('d-key').hidden, true);
  assert.ok(h.get('d-status').textContent.includes('串口和刷机关联已解除'));
});

test('late SSH connect response cannot switch the newly selected device', async () => {
  const h = await setup(); h.select('A');
  h.get('d-tabs').children.at(-1).children[0].click();
  const connect = h.take('/api/task-start');
  h.select('B'); const current = h.terminals.at(-1);
  connect.resolve({ ok: true, task: { id: 'ssh-old-task', state: 'completed', result: { ok: true, sid: 'ssh-old', ip: '192.0.2.1' } } }); await drain();
  assert.equal(h.terminals.at(-1), current);
  assert.equal(h.get('d-key').textContent, 'B');
  assert.equal(h.get('d-status').textContent, '');
  const {request_id: requestId, ...body} = connect.body;
  assert.match(requestId, /^[a-f0-9]{32}$/);
  assert.deepEqual(body, { key: 'A', kind: 'ssh-connect', actor: 'web' });
});

test('SSH identification adopts the canonical label before reading or sending', async () => {
  const h = await setup(); h.select('A');
  h.get('d-tabs').children.at(-1).children[0].click();
  h.take('/api/task-start').resolve({ ok: true, task: { id: 'ssh-task', state: 'completed', result: { ok: true, sid: 'ssh123', ip: '192.0.2.1',
    device_key: 'musepi2', serial: 'SN001', auto_configured: true } } });
  await drain();
  assert.ok(h.get('d-status').textContent.includes('已连接'));
  assert.ok(!h.get('d-status').textContent.includes('配置 root'));
  const currentRead = h.requests.filter(r => r.url.startsWith('/api/session?')).at(-1);
  const query = new URL(currentRead.url, 'http://fixture').searchParams;
  assert.equal(query.get('key'), 'musepi2');
  assert.equal(query.get('serial'), 'SN001');
  assert.equal(query.get('sid'), 'ssh123');
  h.terminals.at(-1).data('uname -a\r'); await drain();
  const {request_id, ...payload} = h.sends().at(-1).body;
  assert.match(request_id, /^[0-9a-f]{32}$/);
  assert.deepEqual(payload, {
    key: 'musepi2', serial: 'SN001', sid: 'ssh123', data: 'uname -a\r',
  });
});

function sshBoards(connection = 'connection-A') {
  return ['A', 'B'].map(key => ({key, label: key, serial: 'SN-' + key, alive: true,
    dev: '/mock/' + key, connection_id: key === 'A' ? connection : 'connection-B'}));
}
async function sshCredentialFixture(boards = sshBoards(), options = {}) {
  const h = harness(options);
  h.take('/api/devices').resolve({devices: boards});
  await drain(); h.select('A');
  return h;
}
function sshAuthFailure(request, user = 'root') {
  request.resolve({ok: true, task: {id: 'ssh-auth-failure', state: 'failed', error: 'SSH 认证失败',
    result: {code: 'ssh-authentication-failed', ssh_user: user}}});
}

async function adbFixture() {
  const h = await sshCredentialFixture();
  h.take('/api/access').resolve({adb_enabled: true});
  await drain();
  return h;
}

test('ADB waits for the first successful capability check and still supports older stations', async () => {
  const h = await sshCredentialFixture();
  const connect = () => h.get('d-tabs').children.find(button => button.textContent === 'ADB');
  const refresh = h.intervals.find(item => item.delay === 20000).fn;
  assert.equal(connect(), undefined);
  h.take('/api/access').resolve({}, 503);
  await drain();
  assert.equal(connect(), undefined);
  refresh();
  h.take('/api/access').resolve({adb_enabled: false});
  await drain();
  h.select('B');
  assert.equal(connect(), undefined);
  assert.equal(h.requests.filter(r => r.url === '/api/task-start').length, 0);
  refresh();
  h.take('/api/access').resolve({});
  await drain();
  assert.equal(connect().disabled, false);
  connect().click();
  const task = h.take('/api/task-start');
  assert.equal(task.body.kind, 'adb-connect');
  assert.equal(task.body.key, 'B');
});

test('a station without ADB withdraws its tab, including a stale connect action', async () => {
  const h = await adbFixture();
  const connect = () => h.get('d-tabs').children.find(button => button.textContent === 'ADB');
  const stale = connect();
  assert.ok(stale);
  h.intervals.find(item => item.delay === 20000).fn();
  h.take('/api/access').resolve({adb_enabled: false});
  await drain();
  assert.equal(connect(), undefined);
  stale.click();
  await drain();
  assert.equal(h.requests.filter(r => r.url === '/api/task-start').length, 0);
  h.select('B');
  assert.equal(connect(), undefined);
});

test('ADB tabs open independent terminals on the selected USB board', async () => {
  const h = await adbFixture();
  const tabs = () => h.get('d-tabs').children;
  for (const [label, sid] of [['ADB', 'adb000001'], ['+ ADB 会话', 'adb000002']]) {
    tabs().find(button => button.textContent === label).click();
    const request = h.take('/api/task-start');
    assert.equal(request.body.kind, 'adb-connect');
    assert.equal(request.body.serial, 'SN-A');
    assert.equal(request.body.connection_id, 'connection-A');
    assert.equal(request.options.headers.get('X-DeckLab-Client-Id'), h.clientId);
    request.resolve({task: {id: sid, kind: 'adb-connect', state: 'completed', result: {ok: true, sid}}});
    await drain();
    h.terminals.at(-1).data('pwd\r'); await drain();
    assert.equal(h.sends().at(-1).body.sid, sid);
  }
  assert.equal(tabs().filter(button => button.dataset.kind === 'adb').length, 2);
  tabs().find(button => button.textContent === '+ ADB 会话').click();
  const pending = h.take('/api/task-start');
  h.select('B');
  const terminal = h.terminals.at(-1);
  pending.resolve({task: {id: 'late', state: 'completed', result: {ok: true, sid: 'adb000003'}}});
  await drain();
  assert.equal(h.terminals.at(-1), terminal);
  assert.equal(tabs().filter(button => button.dataset.kind === 'adb').length, 0);
});

test('a lost ADB response looks up the original task without opening a second session', async () => {
  const h = await adbFixture();
  const tabs = () => h.get('d-tabs').children;
  tabs().find(button => button.textContent === 'ADB').click();
  const start = h.take('/api/task-start');
  const requestId = start.body.request_id;
  assert.match(requestId, /^[a-f0-9]{32}$/);
  start.reject(new Error('lost reply'));
  await drain();
  const lookup = h.take('/api/task', entry => entry.url.includes('request_id='));
  const query = new URL(lookup.url, 'https://fixture').searchParams;
  assert.equal(query.get('request_id'), requestId);
  assert.equal(query.get('connection_id'), 'connection-A');
  assert.equal(tabs().find(button => button.textContent === 'ADB').disabled, true);
  lookup.resolve({task: {id:'original-adb', kind:'adb-connect', request_id:requestId,
    state:'completed', result:{ok:true, sid:'adb123'}}});
  await drain();
  assert.ok(h.requests.some(request => request.url.startsWith('/api/session?') && request.url.includes('sid=adb123')));
  assert.equal(h.requests.filter(request => request.url === '/api/task-start').length, 1);

  tabs().find(button => button.textContent === '+ ADB 会话').click();
  h.take('/api/task-start').reject(new Error('lost second reply'));
  await drain();
  h.take('/api/task', entry => entry.url.includes('request_id=')).resolve({error:'task not found'}, 404);
  await drain();
  assert.match(h.get('d-status').textContent, /连接可能仍在后台执行，请先查看任务记录/);
  assert.equal(h.requests.filter(request => request.url === '/api/task-start').length, 2);
});

test('ADB submission is shared across views of the same connection', async () => {
  const h = await adbFixture();
  const connect = () => h.get('d-tabs').children.find(button => button.textContent === 'ADB');
  const starts = () => h.requests.filter(request => request.url === '/api/task-start');
  connect().click();
  const original = h.take('/api/task-start');
  connect().emit('click');
  const reopened = h.select('A');
  assert.equal(connect().disabled, true);
  connect().emit('click');
  assert.equal(starts().length, 1);

  h.select('B');
  assert.equal(connect().disabled, false);
  connect().click();
  const other = h.take('/api/task-start');
  assert.equal(other.body.connection_id, 'connection-B');
  other.resolve({task:{id:'adb-other', state:'completed', result:{ok:true,sid:'adb-other'}}});
  await drain();
  const terminal = h.terminals.at(-1);
  original.resolve({task:{id:'adb-old', state:'failed', error:'stale connection failure'}});
  await drain();
  assert.equal(reopened.disposed, true);
  assert.equal(h.terminals.at(-1), terminal);
  assert.doesNotMatch(h.get('d-status').textContent, /stale connection failure/);
  h.select('A');
  assert.equal(connect().disabled, false);
});

test('an ADB receipt and the start button are fenced when the board connection changes', async () => {
  const h = await adbFixture();
  const connect = () => h.get('d-tabs').children.find(button => button.textContent === 'ADB');
  const starts = () => h.requests.filter(request => request.url === '/api/task-start');
  const terminal = h.terminals.at(-1);
  connect().click();
  const original = h.take('/api/task-start');
  h.intervals.find(interval => interval.delay === 3000).fn();
  h.take('/api/devices').resolve({devices:sshBoards('replacement-A')});
  await drain();
  original.resolve({task:{id:'adb-old', state:'completed', result:{ok:true,sid:'adb-old'}}});
  await drain();
  assert.equal(h.terminals.at(-1), terminal);
  assert.equal(connect().disabled, true);
  connect().emit('click');
  assert.equal(starts().length, 1, 'an old view cannot submit against the replaced connection');
  h.select('A');
  connect().click();
  assert.equal(h.take('/api/task-start').body.connection_id, 'replacement-A');
});

test('ADB status offers one authorized retry for the failed task on the current connection', async () => {
  const failed = {id:'mock-adb-dropped', kind:'adb-connect', state:'failed', error:'USB ADB 已断开',
    targets:[{serial:'SN-A', connection_id:'connection-A'}],
    progress:{stages:[{phase:'adb-usb-transport-closed', endpoint:'01234567-abcd-efab-1234-0123456789ab'}]}};
  for (const authorized of [false, true]) {
    const h = await sshCredentialFixture();
    h.take('/api/access').resolve({board_recovery_authorized:authorized});
    await drain();
    const buttons = () => h.get('d-status').children[0]?.children?.filter(child => child.tagName === 'button') || [];
    h.get('d-tabs').children.find(button => button.textContent === 'ADB').click();
    h.take('/api/task-start').resolve({task:failed});
    await drain();
    assert.equal(buttons()[0].textContent, '任务详情');
    if (!authorized) {
      assert.equal(buttons().length, 1);
      continue;
    }
    const recover = buttons()[1];
    assert.equal(recover.textContent, '重启 ADB 服务并重连');
    recover.click();
    assert.match(h.get('d-status').textContent, /正在恢复 USB ADB/);
    const retry = h.take('/api/task-start');
    assert.equal(retry.body.recover_from, failed.id);
    assert.equal(retry.body.request_id, 'adb-recovery-' + failed.id);
    assert.equal(retry.body.serial, 'SN-A');
    assert.equal(retry.body.connection_id, 'connection-A');
    retry.reject(new Error('the response to the original recovery was lost'));
    await drain();
    const lookup = h.take('/api/task', entry => entry.url.includes('request_id='));
    assert.equal(new URL(lookup.url, 'https://fixture').searchParams.get('request_id'), retry.body.request_id);
    lookup.resolve({task:{...failed, id:'mock-adb-retry', request_id:retry.body.request_id}});
    await drain();
    assert.equal(buttons().length, 1, 'an unsuccessful explicit retry cannot offer a loop');
    const afterRetry = h.requests.length;
    recover.click();
    assert.equal(h.requests.length, afterRetry, 'the removed retry button is inert even on the same connection');
    const stale = buttons()[0];
    h.showTerminalStatus('正在查看任务记录');
    assert.equal(h.get('d-status').textContent, '正在查看任务记录');
    assert.equal(buttons().length, 0);
    stale.click();
    assert.equal(h.requests.length, afterRetry, 'a plain notice invalidates removed task controls');
    h.select('B');
    const requests = h.requests.length;
    stale.click(); recover.click();
    assert.equal(h.requests.length, requests, 'detached status buttons cannot act on the new board');
  }
});
function submitSshCredentials(h, user = 'ubuntu', password = 'private-ssh-password') {
  h.get('ssh-credentials-user').value = user;
  h.get('ssh-credentials-password').value = password;
  h.get('ssh-credentials-form').emit('submit', {type:'submit', preventDefault() {}});
}

test('known Debian and Buildroot open SSH setup without a speculative task', async () => {
  for (const family of ['debian', 'buildroot']) {
    const boards = sshBoards();
    boards[0].ssh_settings = {needs_credentials:true,user:'',os_family:family};
    const h = await sshCredentialFixture(boards);
    h.get('d-tabs').children.at(-1).children[0].click();
    assert.equal(h.get('ssh-credentials-dialog').open,true);
    assert.equal(h.get('ssh-credentials-user').value,'');
    assert.equal(h.requests.some(request=>request.url==='/api/task-start'),false);
  }
});

test('SSH validation leaves the password in the active input only and cancellation clears it', async () => {
  const storage = new Map();
  const h = await sshCredentialFixture(sshBoards(), {storage});
  h.get('d-tabs').children.at(-1).children[1].click();
  const input = h.get('ssh-credentials-password');
  const value = 'only-in-the-active-field';
  submitSshCredentials(h, '  ', value);
  assert.equal(h.get('ssh-credentials-status').textContent, '请填写 SSH 用户名');
  assert.equal(h.get('ssh-credentials-password'), input);
  assert.equal(input.value, value);
  assert.equal(input.getAttribute('value'), null);
  assert.ok(!h.get('ssh-credentials-form').textContent.includes(value));
  assert.ok(![...storage.values()].some(stored => stored.includes(value)));
  assert.equal(h.requests.filter(req => req.url === '/api/task-start').length, 0);
  h.get('ssh-credentials-cancel').click();
  assert.equal(input.value, '');
  assert.equal(h.get('ssh-credentials-status').textContent, '');
});

test('SSH authentication failures offer explicit credentials without replaying default guesses', async () => {
  const h = await sshCredentialFixture();
  h.get('d-tabs').children.at(-1).children[0].click();
  sshAuthFailure(h.take('/api/task-start'));
  await drain();
  assert.equal(h.get('ssh-credentials-dialog').open, true);
  assert.equal(h.get('ssh-credentials-user').value, 'root');
  assert.equal(h.get('ssh-credentials-password').value, '');
  submitSshCredentials(h);
  const retry = h.take('/api/task-start');
  const {request_id: requestId, ...body} = retry.body;
  assert.match(requestId, /^[a-f0-9]{32}$/);
  assert.deepEqual(body, {key: 'A', serial: 'SN-A', connection_id: 'connection-A', kind: 'ssh-connect',
    actor: 'web', ssh_user: 'ubuntu', ssh_password: 'private-ssh-password'});
  assert.equal(h.get('ssh-credentials-dialog').open, false);
  assert.equal(h.get('ssh-credentials-password').value, '');
  h.get('ssh-credentials-form').emit('submit', {type:'submit', preventDefault() {}});
  assert.equal(h.requests.filter(request => request.url === '/api/task-start').length, 2);
  sshAuthFailure(retry, 'ubuntu'); await drain();
  assert.equal(h.get('ssh-credentials-dialog').open, true);
  assert.equal(h.get('ssh-credentials-user').value, 'ubuntu');
  assert.equal(h.get('ssh-credentials-password').value, '');
  // A close event queued by consuming the previous form cannot close this new offer.
  h.get('ssh-credentials-dialog').emit('close');
  assert.equal(h.get('ssh-credentials-dialog').open, true);
  assert.equal(h.requests.filter(request => request.url === '/api/task-start').length, 2);
});

test('server SSH settings prefill only the account and default connections send no credentials', async () => {
  const boards = sshBoards(); boards[0].ssh_settings = {saved: true, user: 'ubuntu'};
  const h = await sshCredentialFixture(boards);
  const settings = h.get('d-tabs').children.at(-1).children[1];
  assert.equal(settings.textContent, 'SSH 设置 · 已保存');
  settings.click();
  assert.equal(h.get('ssh-credentials-user').value, 'ubuntu');
  assert.equal(h.get('ssh-credentials-password').value, '');
  assert.ok(h.get('ssh-credentials-saved-status').textContent.includes('服务端已保存'));
  h.get('ssh-credentials-cancel').click();
  h.get('d-tabs').children.at(-1).children[0].click();
  const request = h.take('/api/task-start');
  const {request_id: requestId, ...body} = request.body;
  assert.match(requestId, /^[a-f0-9]{32}$/);
  assert.deepEqual(body, {key: 'A', serial: 'SN-A', connection_id: 'connection-A',
    kind: 'ssh-connect', actor: 'web'});
  request.resolve({ok: true, task: {id: 'remembered-ssh', state: 'completed', result: {
    ok: true, sid: 'ssh-saved', ip: '192.0.2.1', ssh_credentials_saved: true}}});
  await drain();
  assert.ok(h.get('d-status').textContent.includes('SSH 账号已保存'));
  h.get('d-tabs').children.at(-1).children[1].click();
  assert.equal(h.get('ssh-credentials-user').value, 'ubuntu');
  assert.equal(h.get('ssh-credentials-password').value, '');

  // A newly loaded page obtains only public metadata from the server.
  const reloaded = await sshCredentialFixture(boards);
  reloaded.get('d-tabs').children.at(-1).children[1].click();
  assert.equal(reloaded.get('ssh-credentials-user').value, 'ubuntu');
  assert.equal(reloaded.get('ssh-credentials-password').value, '');
  assert.equal(reloaded.requests.filter(item => item.url === '/api/task-start').length, 0);
});

test('successful SSH changes update saved account metadata while rejected changes keep the old account', async () => {
  const boards = sshBoards(); boards[0].ssh_settings = {saved: true, user: 'ubuntu'};
  const h = await sshCredentialFixture(boards);
  h.get('d-tabs').children.at(-1).children[1].click();
  submitSshCredentials(h, 'debian', 'changed-password');
  sshAuthFailure(h.take('/api/task-start'), 'debian'); await drain();
  assert.equal(h.get('ssh-credentials-user').value, 'debian');
  assert.equal(h.get('ssh-credentials-password').value, '');
  h.get('ssh-credentials-cancel').click();
  h.get('d-tabs').children.at(-1).children[1].click();
  assert.equal(h.get('ssh-credentials-user').value, 'ubuntu');
  assert.ok(h.get('ssh-credentials-saved-status').textContent.includes('服务端已保存'));
  submitSshCredentials(h, 'debian', 'verified-new-password');
  h.take('/api/task-start').resolve({ok: true, task: {id: 'updated-ssh', state: 'completed', result: {
    ok: true, sid: 'ssh-updated', ip: '192.0.2.1', ssh_credentials_saved: true}}});
  await drain();
  h.get('d-tabs').children.at(-1).children[1].click();
  assert.equal(h.get('ssh-credentials-user').value, 'debian');
  assert.equal(h.get('ssh-credentials-password').value, '');
  assert.equal(h.get('d-tabs').children.at(-1).children[1].textContent, 'SSH 设置 · 已保存');
});

test('SSH storage failures preserve a working session without claiming the new credentials were saved', async () => {
  const h = await sshCredentialFixture();
  h.get('d-tabs').children.at(-1).children[1].click();
  submitSshCredentials(h);
  h.take('/api/task-start').resolve({ok: true, task: {id: 'storage-failure-ssh', state: 'completed', result: {
    ok: true, sid: 'ssh-working', ip: '192.0.2.1', ssh_credentials_saved: false,
    ssh_credentials_note: 'SSH 已连接，但凭据保存失败，请检查服务端存储'}}});
  await drain();
  assert.ok(h.get('d-status').textContent.includes('已连接'));
  assert.ok(h.get('d-status').textContent.includes('凭据保存失败'));
  assert.equal(h.get('d-tabs').children.at(-1).children[1].textContent, 'SSH 设置');
  assert.equal(h.get('ssh-credentials-password').value, '');
});

test('a concurrent server credential update remains visible when an older connection cannot save', async () => {
  const boards = sshBoards(); boards[0].ssh_settings = {saved: true, user: 'ubuntu'};
  const h = await sshCredentialFixture(boards);
  h.get('d-tabs').children.at(-1).children[1].click();
  submitSshCredentials(h, 'older-request', 'stale-password');
  const request = h.take('/api/task-start');
  const newerBoards = sshBoards(); newerBoards[0].ssh_settings = {saved: true, user: 'newer-account'};
  h.intervals.find(interval => interval.delay === 3000).fn();
  h.take('/api/devices').resolve({devices: newerBoards}); await drain();
  request.resolve({ok: true, task: {id: 'superseded-ssh', state: 'completed', result: {
    ok: true, sid: 'ssh-superseded', ip: '192.0.2.1', ssh_credentials_saved: false,
    ssh_credentials_note: 'SSH 已连接，但已保存配置或设备身份已变化，本次凭据未保存'}}});
  await drain();
  assert.ok(h.get('d-status').textContent.includes('本次凭据未保存'));
  h.get('d-tabs').children.at(-1).children[1].click();
  assert.equal(h.get('ssh-credentials-user').value, 'newer-account');
  assert.equal(h.get('ssh-credentials-password').value, '');
});

test('unidentified SSH settings explain identity checks and old callbacks cannot save another board', async () => {
  const pending = sshBoards(); pending[0].serial = '';
  const h = await sshCredentialFixture(pending);
  h.get('d-tabs').children.at(-1).children[1].click();
  assert.equal(h.get('ssh-credentials-saved-status').textContent, '连接时先核实设备身份，确认后按板号保存账号。');
  submitSshCredentials(h, 'old-user', 'must-not-follow-board');
  const request = h.take('/api/task-start');
  h.select('B');
  request.resolve({ok: true, task: {id: 'old-saved-ssh', state: 'completed', result: {
    ok: true, sid: 'ssh-old', ip: '192.0.2.1', ssh_credentials_saved: true}}});
  await drain();
  h.get('d-tabs').children.at(-1).children[1].click();
  assert.equal(h.get('ssh-credentials-user').value, 'root');
  assert.equal(h.get('ssh-credentials-password').value, '');
  assert.equal(h.get('d-tabs').children.at(-1).children[1].textContent, 'SSH 设置');
});

test('an unconfirmed pending SSH submission follows its original request through identity promotion', async () => {
  const pending = sshBoards(); pending[0].serial = '';
  const h = await sshCredentialFixture(pending);
  h.get('d-tabs').children.at(-1).children[0].click();
  const start = h.take('/api/task-start');
  start.reject(new Error('lost reply'));
  await drain();
  const lookup = h.take('/api/task', entry => entry.url.includes('request_id='));
  const query = new URL(lookup.url, 'https://fixture').searchParams;
  assert.equal(query.get('request_id'), start.body.request_id);
  assert.equal(query.get('connection_id'), 'connection-A');
  const promoted = [{...pending[0], key: 'identified', label: 'identified', serial: 'SN-A'}, pending[1]];
  h.intervals.find(item => item.delay === 3000).fn();
  h.take('/api/devices').resolve({devices: promoted});
  await drain();
  assert.equal(h.get('d-name').textContent, 'identified');
  lookup.resolve({task: {id: 'original-ssh', kind: 'ssh-connect', request_id: start.body.request_id,
    state: 'completed', result: {ok: true, sid: 'ssh-original', serial: 'SN-A', device_key: 'identified',
      ip: '192.0.2.1'}}});
  await drain();
  assert.match(h.get('d-status').textContent, /已连接/);
  assert.equal(h.requests.filter(r => r.url === '/api/task-start').length, 1);
  assert.ok(h.requests.some(req => req.url.startsWith('/api/session?') &&
    req.url.includes('key=identified') && req.url.includes('sid=ssh-original')));
});

test('pending SSH authentication failure prompts again on the confirmed device', async () => {
  const pending = sshBoards(); pending[0].serial = '';
  const h = await sshCredentialFixture(pending);
  h.get('d-tabs').children.at(-1).children[0].click();
  h.take('/api/task-start').resolve({task: {id: 'bad-login-after-identify', kind: 'ssh-connect',
    state: 'failed', error: 'SSH 认证失败', result: {code: 'ssh-authentication-failed',
      ssh_user: 'fixture-user', serial: 'SN-A', device_key: 'identified'}}});
  await drain();
  assert.equal(h.get('d-name').textContent, 'identified');
  assert.equal(h.get('ssh-credentials-dialog').open, true);
  submitSshCredentials(h, 'fixture-user', 'replacement');
  const retry = h.take('/api/task-start');
  assert.deepEqual([retry.body.key, retry.body.serial, retry.body.connection_id],
    ['identified', 'SN-A', 'connection-A']);
});

test('SSH settings reopen directly and never submit credentials after cancellation or a view change', async () => {
  for (const action of ['cancel', 'escape', 'device', 'close', 'connection']) {
    const h = await sshCredentialFixture();
    h.get('d-tabs').children.at(-1).children[1].click();
    assert.equal(h.requests.filter(request => request.url === '/api/task-start').length, 0);
    h.get('ssh-credentials-password').value = 'must-be-cleared';
    if (action === 'cancel') h.get('ssh-credentials-cancel').click();
    else if (action === 'escape') h.get('ssh-credentials-dialog').emit('cancel');
    else if (action === 'device') h.select('B');
    else if (action === 'close') h.get('b-close').click();
    else {
      h.intervals.find(interval => interval.delay === 3000).fn();
      h.take('/api/devices').resolve({devices: sshBoards('replacement-A')});
      await drain();
    }
    assert.equal(h.get('ssh-credentials-dialog').open, false, action);
    assert.equal(h.get('ssh-credentials-password').value, '', action);
    h.get('ssh-credentials-form').emit('submit', {type:'submit', preventDefault() {}});
    assert.equal(h.requests.filter(request => request.url === '/api/task-start').length, 0, action);
    if (action === 'cancel' || action === 'escape') {
      h.get('d-tabs').children.at(-1).children[1].click();
      assert.equal(h.get('ssh-credentials-dialog').open, true);
      assert.equal(h.get('ssh-credentials-password').value, '');
    }
  }
});

test('late SSH authentication failures cannot open credentials for another or replacement connection', async () => {
  for (const action of ['device', 'close', 'connection']) {
    const h = await sshCredentialFixture();
    h.get('d-tabs').children.at(-1).children[0].click();
    const request = h.take('/api/task-start');
    if (action === 'device') h.select('B');
    else if (action === 'close') h.get('b-close').click();
    else {
      h.intervals.find(interval => interval.delay === 3000).fn();
      h.take('/api/devices').resolve({devices: sshBoards('replacement-A')});
      await drain();
    }
    sshAuthFailure(request); await drain();
    assert.notEqual(h.get('ssh-credentials-dialog').open, true, action);
    assert.equal(h.get('ssh-credentials-password').value, '', action);
  }
});

test('SSH network failures and lost submissions do not ask for passwords or replay the request', async () => {
  const h = await sshCredentialFixture();
  h.get('d-tabs').children.at(-1).children[0].click();
  h.take('/api/task-start').resolve({ok: true, task: {id: 'network-failure', state: 'failed',
    error: 'SSH 连接超时', result: null}});
  await drain();
  assert.notEqual(h.get('ssh-credentials-dialog').open, true);
  h.get('d-status').children[0].children.find(child => child.textContent === '任务详情').click();
  h.take('/api/task', request => request.url.includes('id=network-failure')).resolve({task: {
    id: 'network-failure', kind: 'ssh-connect', state: 'failed',
    progress: {phase: 'authenticating-ssh-saved', stages: [{phase: 'authenticating-ssh-saved',
      endpoint: '192.0.2.23', at_ms: 1700000000000}]}}});
  await drain();
  assert.match(h.get('diagnostics-body').textContent, /使用已保存的账号验证 SSH.*192\.0\.2\.23/);
  h.get('diagnostics-close').click();
  h.get('d-tabs').children.at(-1).children[1].click();
  submitSshCredentials(h);
  h.take('/api/task-start').reject(new Error('lost response')); await drain();
  h.take('/api/task', request => request.url.includes('request_id=')).resolve({error: 'task not found'}, 404);
  await drain();
  assert.equal(h.requests.filter(request => request.url === '/api/task-start').length, 2);
  assert.equal(h.get('ssh-credentials-password').value, '');
  assert.equal(h.get('ssh-credentials-dialog').open, false);
  assert.ok(h.get('d-status').textContent.includes('连接可能仍在后台执行，请先查看任务记录'));
});

test('SSH authentication task history offers a credential retry only for the current connection', async () => {
  const h = await sshCredentialFixture();
  const task = {id: 'ssh-history', kind: 'ssh-connect', state: 'failed', actor: 'web', created: 1,
    error: 'SSH 认证失败', result: {code: 'ssh-authentication-failed', ssh_user: 'ubuntu'},
    targets: [{serial: 'SN-A', connection_id: 'connection-A'}]};
  h.take('/api/tasks').resolve({tasks: [task]}); await drain();
  const retry = h.get('d-tasks').children[0].children[1].children.find(child => child.textContent === '使用该账号重试');
  assert.equal(retry.textContent, '使用该账号重试');
  retry.click();
  assert.equal(h.get('ssh-credentials-dialog').open, true);
  assert.equal(h.get('ssh-credentials-user').value, 'ubuntu');
  h.select('B'); retry.click();
  assert.equal(h.get('ssh-credentials-dialog').open, false);
  assert.equal(h.requests.filter(request => request.url === '/api/task-start').length, 0);
});

test('root SSH guidance copies individual steps without sending them to a terminal', async () => {
  const h = await sshCredentialFixture();
  let copied;
  h.document.execCommand = () => { copied = h.document.body.children.at(-1)?.value; return true; };
  h.get('d-tabs').children.at(-1).children[1].click();
  const requestCount = h.requests.length;
  const steps = {
    passwd:'sudo passwd root',
    edit:'sudoedit /etc/ssh/sshd_config',
    config:'PermitRootLogin yes\nPasswordAuthentication yes',
    restart:'sudo /usr/sbin/sshd -t && sudo systemctl restart ssh',
    check:"sudo /usr/sbin/sshd -T | grep -E '^(permitrootlogin|passwordauthentication) '",
  };
  for (const [step, command] of Object.entries(steps)) {
    assert.equal(h.get('ssh-root-command-' + step).textContent, command, step);
    h.get('ssh-root-copy-' + step).click();
    assert.equal(copied, command);
  }
  assert.equal(h.requests.length, requestCount);
  assert.equal(h.sends().length, 0);
  assert.ok(h.get('ssh-root-copy-status').textContent.includes('分步执行'));
});

test('ADB root SSH setup previews the script only on the original board', async () => {
  const script = fs.readFileSync(path.join(__dirname, '..', 'static/root-ssh-policy.sh'), 'utf8');
  for (const switched of [false, true]) {
    const h = await sshCredentialFixture();
    h.get('d-tabs').children.at(-1).children[1].click();
    h.get('ssh-root-adb').click();
    const request = h.take('/static/root-ssh-policy.sh');
    if (switched) h.select('B');
    assert.equal(request.options.signal.aborted, switched);
    request.resolve(script); await drain();
    assert.equal(h.get('ssh-root-adb-preview').hidden, switched);
    if (!switched) assert.equal(h.get('ssh-root-adb-script').textContent, script);
    assert.equal(h.requests.filter(req => req.url === '/api/task-start').length, 0);
  }
});

test('late rename and SSH close responses cannot mutate another device', async () => {
  const h = await setup(); h.select('A');
  h.take('/api/sessions').resolve({ key: 'A', sessions: [
    { sid: 'serial', kind: 'serial' }, { sid: 'ssh1', kind: 'ssh' },
  ] }); await drain();
  h.get('d-name').click(); const rename = h.take('/api/label');
  h.get('d-tabs').children.find(child => child.textContent === '×').click();
  const close = h.take('/api/session-close');
  h.select('B');
  h.take('/api/sessions').resolve({ key: 'B', sessions: [
    { sid: 'serial', kind: 'serial' }, { sid: 'ssh1', kind: 'ssh' },
  ] }); await drain(); chooseSSH(h);
  const current = h.terminals.at(-1);
  rename.resolve({ ok: true, label: 'A renamed' });
  close.resolve({ ok: true }); await drain();
  assert.equal(h.terminals.at(-1), current);
  assert.equal(h.get('d-name').textContent, 'B');
  assert.ok(h.get('d-tabs').children.some(child => child.textContent === 'SSH ssh1'));
  assert.deepEqual(close.body, { key: 'A', sid: 'ssh1' });
});

test('bulk close keeps serial, foreign sessions and local sessions that failed to close', async () => {
  const h = await setup(); h.select('A');
  h.take('/api/sessions').resolve({key: 'A', sessions: [
    {sid:'serial', kind:'serial'}, {sid:'ssh-local', kind:'ssh', actor:'web'},
    {sid:'adb-local', kind:'adb', actor:'web', share_creator:'1234567890abcdef'}, {sid:'ssh-agent', kind:'ssh', actor:'agent'},
  ]}); await drain();
  const bar = h.get('d-tabs');
  bar.children.at(-1).children.find(button => button.textContent === '关闭全部会话').click();
  h.take('/api/session-close', req => req.body.sid === 'ssh-local').resolve({ok:true});
  h.take('/api/session-close', req => req.body.sid === 'adb-local').resolve({error:'busy'}, 409);
  await drain();
  assert.equal(h.requests.some(req => !req.taken && req.url === '/api/session-close'), false);
  assert.equal(bar.children.some(button => button.textContent === 'SSH web · ssh-local'), false);
  assert.ok(bar.children.some(button => button.textContent.startsWith('ADB · 分享访客 abcdef')));
  assert.ok(bar.children.some(button => button.textContent.includes('ssh-agent')));
  assert.ok(bar.children.some(button => button.textContent === '串口'));
  assert.match(h.get('d-status').textContent, /busy/);
});

test('pending serial labels update display without rekeying identity or replacing the terminal', async () => {
  const prompts = [];
  const h = harness({prompt:(_message, value) => { prompts.push(value); return prompts.length === 1 ? 'uart-left' : null; }});
  const key = 'unprovisioned-fixed-port';
  h.take('/api/devices').resolve({ devices: [{key, label: key, serial: '', state: 'pending',
    connection_id: 'pending-generation', dev:'/mock/ttyUSB2', by_path: 'usb-port-1', alive: true, info: {}}] });
  await drain();
  const terminal = h.select(key);
  h.get('d-name').click();
  const request = h.take('/api/label');
  assert.equal(request.body.key, key);
  assert.equal(request.body.serial, '');
  assert.equal(request.body.connection_id, 'pending-generation');
  request.resolve({ok: true, device_key: key, serial: '', label: 'uart-left', attachment_label: 'uart-left'});
  await drain();
  assert.equal(h.get('d-name').textContent, 'uart-left');
  h.get('d-name').click();
  assert.deepEqual(prompts, ['', 'uart-left']);
  assert.equal(h.terminals.at(-1), terminal);
  assert.equal(h.sends().length, 0);
});

test('historical confirmed boards can be renamed without a live UART', async () => {
  const h = harness({prompt:() => 'archived-alias'});
  const board = {key:'archived', serial:'SN-ARCHIVE', label:'old', alive:false};
  h.take('/api/devices').resolve({devices:[board]}); await drain();
  h.select(board.key); h.get('d-name').click();
  const request = h.take('/api/label');
  assert.deepEqual(request.body, {key:board.key, serial:board.serial, label:'archived-alias'});
  request.resolve({ok:true, label:'archived-alias', device_key:'archived-alias', serial:board.serial}); await drain();
  assert.equal(h.get('d-name').textContent, 'archived-alias');
  assert.equal(h.get('d-key').textContent, 'SN SN-ARCHIVE');
});

test('a blocked board replacement opens its original task without another switch request', async () => {
  const h = await sshCredentialFixture(sshBoards(), {confirm:true});
  h.take('/api/access').resolve({board_recovery_authorized:true});
  await drain();
  const blocker = 'b'.repeat(24), error = 'board operation or recovery hold is active';
  h.get('b-switch').click();
  h.take('/api/switch-mode').resolve({error, blocking_task_id:blocker}, 423); await drain();
  const open = h.get('d-status').children[0]?.children.find(button => button.textContent === '查看占用任务');
  assert.ok(open);
  open.click();
  const detail = h.take('/api/task', req => new URL(req.url, 'https://example.test').searchParams.get('id') === blocker);
  detail.resolve({task:{id:blocker, kind:'identify', actor:'web', state:'failed', updated:10, outcome:'unknown',
    flash:{identify_attachment:{path:'fixture'}}, result:{cleanup_confirmed:false}}}); await drain();
  assert.ok(h.get('diagnostics-body').textContent.includes(blocker));
  assert.match(h.get('diagnostics-body').textContent, /确认停止并释放串口/);
  assert.equal(h.requests.filter(r => r.url === '/api/task-recovery').length, 0);
  assert.equal(h.requests.filter(r => r.url === '/api/switch-mode').length, 1);
  h.get('b-switch').click();
  h.take('/api/switch-mode').resolve({error}, 423); await drain();
  assert.match(h.get('d-status').textContent, /等待恢复/);
});

test('a replaced UART excludes stale rename, switch and rescue replies and binds each request to the original connection', async () => {
  for (const [button, route, receipt] of [
    ['d-name','/api/label',{ok:true,label:'wrong',device_key:'wrong',serial:'SN-A'}],
    ['b-switch','/api/switch-mode',{ok:true,device_key:'pending',old_serial:'SN-A',connection_id:'pending-generation'}],
    ['b-rescue','/api/rescue',{ok:true,recovered:true,note:'retired note',hint:'retired hint'}],
  ]) {
    const h = await sshCredentialFixture(sshBoards(), {confirm:true});
    h.get(button).click(); h.get(button).click();
    const request = h.take(route);
    assert.deepEqual([request.body.key,request.body.serial,request.body.connection_id], ['A','SN-A','connection-A']);
    assert.equal(h.requests.filter(r => r.url === route).length, 1);
    h.intervals.find(t => t.delay === 3000).fn();
    h.take('/api/devices').resolve({devices:sshBoards('replacement-A')}); await drain();
    request.resolve(receipt); await drain();
    assert.equal(h.get('d-name').textContent, 'A');
    assert.equal(h.get('d-key').textContent, 'SN SN-A');
    assert.doesNotMatch(h.get('d-status').textContent, /retired|关联已解除|采集已恢复|正在/);
    assert.doesNotMatch(h.get('d-hint').textContent, /retired/);
    h.get(button).click();
    assert.equal(h.requests.filter(r => r.url === route).length, 1, 'do not reuse a stale attachment');
    assert.equal(h.get('b-rescue').disabled, false);
  }
});

test('a switch receipt follows the exact pending attachment when discovery has already archived the old board', async () => {
  const h = await sshCredentialFixture(sshBoards(), {confirm:true});
  h.get('b-switch').click(); const request = h.take('/api/switch-mode');
  const [original, other] = sshBoards();
  const pending = {key:'pending',label:'replacement',serial:'',connection_id:'new-generation',alive:true};
  h.intervals.find(t => t.delay === 3000).fn();
  h.take('/api/devices').resolve({devices:[{...original,alive:false,connection_id:''},pending,other]}); await drain();
  request.resolve({ok:true,device_key:'pending',old_serial:original.serial,serial:'',connection_id:pending.connection_id}); await drain();
  assert.equal(h.get('d-key').textContent, 'pending');
  assert.equal(h.get('d-name').textContent, 'replacement');
  h.select('A');
  assert.equal(h.get('d-key').textContent, 'SN SN-A', 'the offline archive remains intact');
});

test('late read failure cannot replace the new view status', async () => {
  const h = await setup(); h.select('A'); const oldRead = h.take('/api/session');
  h.select('B'); h.showTerminalStatus('B status');
  oldRead.reject(new Error('old network failure')); await drain();
  assert.equal(h.get('d-status').textContent, 'B status');
});

test('poll timer is cancelled and its callback cannot create a second poll chain', async () => {
  const h = await setup(); h.select('A');
  h.take('/api/session').resolve(readResponse('A', '')); await drain();
  const [id, oldTimer] = h.timer(10);
  h.select('B');
  assert.equal(h.timers.has(id), false);
  const count = h.requests.filter(r => r.url.startsWith('/api/session?')).length;
  oldTimer.fn(); await drain();
  assert.equal(h.requests.filter(r => r.url.startsWith('/api/session?')).length, count);
});

test('missing SSH session performs full terminal, offset, resize and poll transition', async () => {
  const h = await setup(); h.select('A');
  h.take('/api/sessions').resolve({ key: 'A', sessions: [
    { sid: 'serial', kind: 'serial' }, { sid: 'ssh1', kind: 'ssh' },
  ] }); await drain(); chooseSSH(h);
  const oldSSH = h.terminals.at(-1);
  const [, oldResize] = h.timer(250);
  h.take('/api/sessions').resolve({ key: 'A', sessions: [{ sid: 'serial', kind: 'serial' }] });
  await drain();
  assert.equal(oldSSH.disposed, true);
  assert.notEqual(h.terminals.at(-1), oldSSH);
  const lastRead = h.requests.filter(r => r.url.startsWith('/api/session?')).at(-1);
  assert.ok(lastRead.url.includes('sid=serial&off=0'));
  oldResize.fn(); await drain();
  assert.equal(h.requests.filter(r => r.url === '/api/session-resize').length, 0);
  oldSSH.data('stale SSH reply'); await drain();
  assert.equal(h.sends().length, 0);
});

test('split CJK bytes use one streaming xterm decoder per view', async () => {
  const h = await setup(); const term = h.select('A');
  const bytes = Buffer.from('中文');
  h.take('/api/session').resolve(readResponse('A', bytes.subarray(0, 2), 2));
  await drain(); assert.ok(term.queued[0].data instanceof Uint8Array); term.flush();
  assert.equal(term.parsed, '');
  h.fire(h.timer(10)[0]);
  h.take('/api/session').resolve(readResponse('A', bytes.subarray(2), bytes.length));
  await drain(); term.flush(); assert.equal(term.parsed, '中文');
});

test('a Mac serial reconnect names the reader and preserves the original request scope', async () => {
  const h = harness();
  h.take('/api/devices').resolve({devices:[{key:'A', label:'A', serial:'SN-A', dev:'/dev/cu.usbserial-A', alive:true, connection_id:'mac-reader'}]});
  await drain(); h.select('A');
  assert.match(h.get('b-rescue').title, /重新打开串口/);
  h.get('b-rescue').click();
  const request = h.take('/api/rescue');
  assert.match(h.get('d-status').textContent, /正在重新打开串口/);
  assert.equal(request.body.connection_id, 'mac-reader');
  request.resolve({ok:true, recovered:false, note:'已在原设备上重新打开串口，正在等待板卡输出。'});
  await drain();
  assert.match(h.get('d-status').textContent, /等待板卡输出/);
  assert.doesNotMatch(h.get('d-status').textContent, /采集已恢复|软拔插/);
});

test('a present adapter whose collector is not reading can still request a scoped USB rebind', async () => {
  const h = harness();
  h.take('/api/devices').resolve({devices:[{key:'A', label:'A', serial:'SN-A', alive:false, connection_id:'retrying'}]});
  await drain(); h.select('A'); h.get('b-rescue').click();
  const request = h.take('/api/rescue');
  const {request_id, ...target} = request.body;
  assert.match(request_id, /^[a-f\d]{32}$/);
  assert.deepEqual(target, {key:'A',serial:'SN-A',connection_id:'retrying',mode:'rebind'});
  request.resolve({ok:false,error:'busy'}); await drain();
  assert.match(h.get('d-status').textContent,/busy/);
  assert.equal(h.get('b-rescue').disabled,false);
});

test('closing the panel cancels late paste and rescue effects', async () => {
  const h = await setup(); h.select('A');
  h.get('b-paste').click(); const paste = h.document.body.children.at(-1).firstChild;
  h.get('b-rescue').click(); const rescue = h.take('/api/rescue');
  h.get('b-close').click();
  paste.emit('paste', { type:'paste', clipboardData: { getData: () => 'old clipboard' }, preventDefault() {} });
  rescue.resolve({ ok: false, recovered: false, note: 'not recovered' }); await drain();
  assert.equal(h.sends().length, 0);
  assert.equal(h.requests.filter(r => r.url === '/api/rescue').length, 1);
  assert.equal(h.get('detail').hidden, true);
  assert.equal(h.terminals[0].disposed, true);
});

test('reconnect directly rebinds USB but does not claim recovery without received bytes', async () => {
  const h = await setup(); h.select('A'); h.get('b-rescue').click();
  const first = h.take('/api/rescue');
  const {request_id: firstId, ...firstInput} = first.body;
  assert.match(firstId, /^[a-f\d]{32}$/);
  assert.deepEqual(firstInput, { key: 'A', mode: 'rebind' });
  first.resolve({ ok: true, recovered: false, note: 'steps done', requires_setup: false });
  await drain();
  assert.ok(h.get('d-status').textContent.includes('尚未确认采集恢复'));
  assert.equal(h.requests.filter(r => r.url === '/api/rescue').length, 1);
  h.get('b-rescue').click();
  const rebind = h.take('/api/rescue');
  const {request_id: secondId, ...secondInput} = rebind.body;
  assert.notEqual(secondId, firstId);
  assert.deepEqual(secondInput, firstInput);
  rebind.resolve({ ok: true, recovered: true, note: 'capture alive' }); await drain();
  assert.ok(h.get('d-status').textContent.includes('采集已恢复'));
});

test('an accepted USB rebind reads the original task until the collector confirms recovery', async () => {
  const h = await sshCredentialFixture(sshBoards());
  h.get('b-rescue').click();
  const start = h.take('/api/rescue');
  const task = {id:'123456789012345678901234', kind:'serial-rescue', request_id:start.body.request_id, state:'queued'};
  const taskURL = '/api/task?request_id=' + task.request_id;
  start.resolve({ok:true, task}, 202); await drain();
  h.take('/api/task', r => r.url === taskURL).resolve({task:{...task, state:'running'}});
  await drain();
  assert.equal(h.get('b-rescue').disabled, true);
  h.fire(h.timer(1000)[0]); await drain();
  h.take('/api/task', r => r.url === taskURL).resolve({
    task:{...task, state:'completed', outcome:'observed', result:{ok:true, recovered:true, note:'capture resumed'}},
  });
  await drain();
  assert.match(h.get('d-status').textContent, /采集已恢复.*capture resumed/);
  assert.equal(h.get('b-rescue').disabled, false);
  assert.equal(h.requests.filter(r => r.url === '/api/rescue').length, 1);
});

test('a lost USB rebind response finds its original unknown result without submitting again', async () => {
  const h = await sshCredentialFixture(sshBoards());
  h.get('b-rescue').click();
  const start = h.take('/api/rescue');
  const task = {id:'123456789012345678901234', kind:'serial-rescue', request_id:start.body.request_id, state:'failed', outcome:'unknown'};
  const taskURL = '/api/task?request_id=' + task.request_id;
  start.reject(new Error('connection reset')); await drain();
  h.take('/api/task', r => r.url === taskURL).resolve({error:'missing'}, 404); await drain();
  h.fire(h.timer(1000)[0]); await drain();
  h.take('/api/task', r => r.url === taskURL).resolve({task});
  await drain();
  assert.match(h.get('d-status').textContent, /结果未知.*123456789012345678901234.*原任务/);
  assert.equal(h.get('b-rescue').disabled, false);
  assert.equal(h.requests.filter(r => r.url === '/api/rescue').length, 1);
});

test('a USB rebind with no receipt shows the original request number after readback failures', async () => {
  const h = await sshCredentialFixture(sshBoards());
  h.get('b-rescue').click();
  const start = h.take('/api/rescue');
  const taskURL = '/api/task?request_id=' + start.body.request_id;
  start.resolve({error:'unavailable'}, 503); await drain();
  for (const status of [404, 503, 404]) {
    h.take('/api/task', r => r.url === taskURL).resolve({error:'unavailable'}, status);
    await drain();
    const retry = h.timer(1000);
    if (retry) { h.fire(retry[0]); await drain(); }
  }
  assert.ok(h.get('d-status').textContent.includes('请求编号 ' + start.body.request_id));
  assert.equal(h.get('b-rescue').disabled, false);
  assert.equal(h.requests.filter(r => r.url === '/api/rescue').length, 1);
  assert.equal(h.requests.filter(r => r.url === taskURL).length, 3);
});

test('an interrupted USB rebind with a definite not-issued outcome is reported as a failure', async () => {
  const h = await sshCredentialFixture(sshBoards());
  h.get('b-rescue').click();
  const start = h.take('/api/rescue');
  const task = {id:'123456789012345678901234', kind:'serial-rescue', request_id:start.body.request_id,
    state:'interrupted', outcome:'not-issued', result:{ok:false, note:'helper was never started'}};
  start.resolve({ok:true, task}, 202); await drain();
  h.take('/api/task', r => r.url.endsWith(task.request_id)).resolve({task}); await drain();
  assert.match(h.get('d-status').textContent, /自愈失败.*helper was never started/);
  assert.doesNotMatch(h.get('d-status').textContent, /结果未知/);
});

test('a native rebind refreshes discovery after a UART generation change without updating a stale view', async () => {
  const h = await sshCredentialFixture(sshBoards());
  h.get('b-rescue').click();
  const start = h.take('/api/rescue');
  const task = {id:'123456789012345678901234', kind:'serial-rescue', request_id:start.body.request_id, state:'running'};
  start.resolve({ok:true, task}, 202); await drain();
  const observed = h.take('/api/task', r => r.url.endsWith(task.request_id));
  h.intervals.find(t => t.delay === 3000).fn();
  h.take('/api/devices').resolve({devices:sshBoards('replacement-A')}); await drain();
  observed.resolve({task:{...task, state:'completed', outcome:'observed',
    result:{ok:true, recovered:true, note:'stale note', hint:'stale hint'}}}); await drain();
  h.take('/api/devices');
  assert.doesNotMatch(h.get('d-status').textContent, /stale|采集已恢复|正在/);
  assert.doesNotMatch(h.get('d-hint').textContent, /stale/);
  assert.equal(h.get('b-rescue').disabled, false);
});

test('terminal IME confirmation stays in the browser until text is committed', async () => {
  const h = await setup(), term = h.select('A');
  for (const type of ['keydown', 'keypress']) {
    assert.equal(term.key({type, isComposing:true, key:'Enter', keyCode:13}), false);
  }
  assert.equal(term.key({type:'keydown', key:'Enter', keyCode:13}), true);
  assert.equal(term.key({type:'keydown', ctrlKey:true, key:'c', code:'KeyC'}), true);
  assert.equal(h.sends().length, 0);
});

test('losing focus cancels pending paste even when the tab returns before the read settles', async () => {
  for (const state of ['hidden', 'restored', 'unfocused']) {
    let finish;
    const h = await setup({clipboard:{readText:() => new Promise(resolve => { finish = resolve; })}});
    h.select('A');
    h.get('b-paste').click();
    if (state === 'unfocused') h.blur();
    else {
      h.document.visibilityState = 'hidden'; h.document.emit('visibilitychange');
      if (state === 'restored') { h.document.visibilityState = 'visible'; h.document.emit('visibilitychange'); }
    }
    finish('old paste'); await drain();
    assert.equal(h.sends().length, 0);
    h.document.visibilityState = 'visible'; h.document.emit('visibilitychange');
    h.get('b-paste').click(); finish('new paste'); await drain();
    assert.deepEqual(h.sends().map(r => r.body.data), ['new paste']);
  }
});

test('a rejected, incomplete or lost terminal write cancels the queued tail and Return', async () => {
  for (const receipt of [null, {ok:false, error:'busy'}, {ok:true, outcome:'unknown'}, {ok:true, written:1}]) {
    const h = await setup(), term = h.select('A');
    term.data('字'); term.data('tail'); term.data('\r');
    const first = h.take('/api/session-send');
    if (receipt) first.resolve(receipt);
    else first.reject(new Error('disconnected'));
    await drain();
    assert.deepEqual(h.sends().map(r => r.body.data), ['字']);
    assert.match(h.get('d-status').textContent, /停止发送剩余输入/);
    term.data('新'); term.data('行');
    h.take('/api/session-send').resolve({ok:true, written:3});
    await drain();
    assert.deepEqual(h.sends().map(r => r.body.data), ['字', '新', '行']);
  }
});

test('only a pre-write audit rejection confirms no delivery and stops queued keys', async () => {
  const rejected = {ok:false, code:'input-audit-unavailable', error:'input audit unavailable; nothing was sent'};
  for (const [reply, refused] of [
    [rejected, true], // Older collectors do not return an outcome.
    [{...rejected, outcome:'not-issued'}, true],
    [{...rejected, written:1}, false],
    [{...rejected, outcome:'unknown'}, false],
    [{ok:false, error:'station registry unavailable'}, false],
    [{ok:false, code:'input-audit-unconfirmed', outcome:'unknown', written:1,
      error:'input audit unconfirmed; inspect the original terminal'}, false],
  ]) {
    const h = await setup(), term = h.select('A');
    term.data('A'); term.data('\r');
    h.take('/api/session-send').resolve({...reply}, 503);
    await drain();
    const message = h.get('d-status').textContent;
    if (refused) {
      assert.match(message, /输入审计.*未发送/);
      assert.doesNotMatch(message, /未确认|nothing was sent/);
    } else {
      assert.match(message, /写入结果未确认/);
      assert.doesNotMatch(message, /未发送|nothing was sent/);
    }
    assert.match(message, /停止发送/);
    assert.deepEqual(h.sends().map(r => r.body.data), ['A']);
  }
});

test('an HTTP retry stops pending input and warns that the first write may have arrived', async () => {
  const h = await setup(), term = h.select('A');
  term.data('A'); term.data('\r');
  h.take('/api/session-send').resolve({ok:false, outcome:'unknown',
    error:'terminal input already submitted; inspect the original terminal'}, 409);
  await drain();
  assert.match(h.get('d-status').textContent, /写入结果未确认.*未重复写入.*原终端.*停止发送/);
  assert.doesNotMatch(h.get('d-status').textContent, /写入失败/);
  assert.deepEqual(h.sends().map(r => r.body.data), ['A']);
});

test('a missing firmware paste receipt leaves no delayed bytes or automatic retries', async () => {
  const h = await setup(); h.select('A');
  h.check('d-slow-paste', true);
  h.document.emit('paste', {clipboardData:{getData:() => 'abc\r'}, preventDefault() {}, stopPropagation() {}});
  h.take('/api/session-send').reject(new Error('disconnected'));
  await drain();
  assert.equal(h.timer(50), undefined);
  assert.deepEqual(h.sends().map(r => r.body.data), ['a']);
});

test('Ctrl+V is handed back to the browser so native paste can reach the terminal', async () => {
  const h = await setup(); const term = h.select('A');
  const key = e => term.key(Object.assign({ type: 'keydown' }, e));
  // 交给 xterm 时它会编成 0x16 并 preventDefault,粘贴被一起吃掉 —— 必须返回 false
  assert.equal(key({ ctrlKey: true, code: 'KeyV', key: 'v' }), false);
  assert.equal(key({ ctrlKey: true, shiftKey: true, code: 'KeyV', key: 'V' }), false);
  // Cmd+V 交给 xterm:xterm 对带 meta 的快捷键跑完 evaluateKeyboardEvent 后 key 为
  // undefined、cancel 为 false,既不发字节也不 preventDefault,浏览器默认粘贴照常
  assert.equal(key({ metaKey: true, code: 'KeyV', key: 'v' }), true);
  // 其余控制键照旧发给板子
  assert.equal(key({ ctrlKey: true, code: 'KeyC', key: 'c' }), true);
  assert.equal(key({ ctrlKey: true, code: 'KeyD', key: 'd' }), true);
  // 原生 paste 挂在 document 上:焦点不在终端里时 paste 的目标是 body,
  // 挂在 d-term 上的监听器收不到,表现就是"按了完全没反应"
  h.document.activeElement = null;
  h.document.emit('paste', { clipboardData: { getData: () => 'ls\n' },
    preventDefault() {}, stopPropagation() {} });
  await drain();
  assert.deepEqual(h.sends().map(r => r.body.data), ['ls\r']);
  assert.ok(h.get('d-clipboard-status').textContent.includes('已粘贴'));
});

test('a browser without :modal can paste into a terminal only after the dialog closes', async () => {
  const h = await setup();
  h.select('A');
  let shown = true;
  h.document.querySelector = selector => {
    assert.doesNotMatch(selector, /:modal/);
    return shown && selector === 'dialog[open]' ? {} : null;
  };
  const paste = text => h.document.emit('paste', {clipboardData:{getData:() => text},
    preventDefault() {}, stopPropagation() {}});
  paste('in dialog');
  await drain();
  assert.equal(h.sends().length, 0);
  shown = false;
  paste('in terminal');
  await drain();
  assert.deepEqual(h.sends().map(r => r.body.data), ['in terminal']);
});

test('both paste entry points preserve Vim indentation with keyboard passthrough disabled', async () => {
  for (const toolbar of [false,true]) {
    const h = await setup();
    const term = h.select('A');
    term.bracketedPaste = true;
    h.check('d-kbd', false);
    let destination = h.document;
    if (toolbar) {
      h.get('b-paste').click();
      destination = h.document.body.children.at(-1).firstChild;
    }
    destination.emit('paste', {type:'paste', clipboardData:{getData:()=> 'one\r\n\t  two\n\nthree'},
      preventDefault(){}, stopPropagation(){}});
    term.data('ordinary keyboard input');
    await drain();
    assert.deepEqual(h.sends().map(r=>r.body.data), ['\x1b[200~one\r\t  two\r\rthree\x1b[201~']);
  }
});

test('opt-in firmware paste sends one serial character per acknowledged write', async () => {
  const h = await setup(); h.select('A');
  h.check('d-slow-paste', true);
  h.document.activeElement = null;
  h.document.emit('paste', { clipboardData: { getData: () => 'abc' },
    preventDefault() {}, stopPropagation() {} });
  await drain();
  assert.deepEqual(h.sends().map(r => r.body.data), ['a']);
  h.sends()[0].resolve({ ok: true }); await drain();
  assert.deepEqual(h.sends().map(r => r.body.data), ['a']);
  assert.ok(h.timer(50), 'next character waits after the write response');
  h.fire(h.timer(50)[0]); await drain();
  assert.deepEqual(h.sends().map(r => r.body.data), ['a', 'b']);
  h.sends()[1].resolve({ ok: true }); await drain();
  h.fire(h.timer(50)[0]); await drain();
  assert.deepEqual(h.sends().map(r => r.body.data), ['a', 'b', 'c']);
});

test('leaving a serial view cancels queued firmware paste', async () => {
  const h = await setup(); h.select('A');
  h.check('d-slow-paste', true);
  h.document.activeElement = null;
  h.document.emit('paste', { clipboardData: { getData: () => 'abc' },
    preventDefault() {}, stopPropagation() {} });
  await drain();
  h.select('B');
  assert.equal(h.get('d-slow-paste').checked, false);
  h.sends()[0].resolve({ ok: true }); await drain();
  assert.equal(h.sends().length, 1);
  assert.equal(h.timer(50), undefined);
});

test('paste is left to the browser while the command box has focus', async () => {
  const h = await setup(); h.select('A');
  const box = h.get('d-in'); box.tagName = 'INPUT';
  h.document.activeElement = box;
  let prevented = false;
  h.document.emit('paste', { clipboardData: { getData: () => 'typed by hand' },
    preventDefault() { prevented = true; }, stopPropagation() {} });
  await drain();
  assert.equal(h.sends().length, 0);
  assert.equal(prevented, false, '不能抢走发送命令框的粘贴');
});

test('an empty clipboard says so instead of looking dead', async () => {
  const h = await setup(); h.select('A');
  h.document.activeElement = null;
  h.document.emit('paste', { clipboardData: { getData: () => '' },
    preventDefault() {}, stopPropagation() {} });
  await drain();
  assert.equal(h.sends().length, 0);
  assert.ok(h.get('d-clipboard-status').textContent.includes('剪贴板'));
});

test('right-click paste reuses bracketed paste and never changes the layout status strip', async () => {
  const h = await setup({clipboard:{readText:() => Promise.resolve('a\n  b')}});
  const term = h.select('A');
  term.bracketedPaste = true;
  h.showTerminalStatus('existing status');
  const gesture = {button:2, preventDefault(){this.prevented=true;}, stopImmediatePropagation(){this.stopped=true;}};
  h.get('d-term').emit('mousedown', gesture);
  assert.ok(gesture.prevented && gesture.stopped);
  h.get('d-term').emit('contextmenu', gesture); await drain();
  assert.deepEqual(h.sends().map(r=>r.body.data), ['\x1b[200~a\r  b\x1b[201~']);
  assert.equal(h.get('d-status').textContent, 'existing status');
  assert.equal(h.requests.some(r=>r.url==='/api/session-resize'),false);
  const ordinary = {...gesture, shiftKey:true, prevented:false, stopped:false};
  h.get('d-term').emit('contextmenu', ordinary); await drain();
  assert.equal(ordinary.prevented,false);
  h.check('d-right-paste', false);
  const optedOut = {...ordinary, shiftKey:false};
  h.get('d-term').emit('contextmenu', optedOut);
  assert.equal(optedOut.prevented,false);
});

test('right-click clipboard fallback accepts native paste and never sends the old board after a switch', async () => {
  const h = await setup();
  h.select('A');
  h.get('d-term').emit('contextmenu', {button:2, preventDefault(){}, stopImmediatePropagation(){}});
  const field = h.document.body.children.at(-1).firstChild;
  assert.equal(field.className,'terminal-paste-field');
  h.select('B');
  field.emit('paste',{type:'paste',clipboardData:{getData:()=> 'stale'}, preventDefault(){}});
  assert.equal(h.sends().length,0);
});

test('changing the board connection while the clipboard is waiting discards the pending paste', async () => {
  let resolve;
  const h = await setup({clipboard:{readText:() => new Promise(done => { resolve = done; })}});
  h.select('A'); h.get('b-paste').click();
  h.intervals.find(timer => timer.delay === 3000).fn();
  h.take('/api/devices').resolve({devices:[{key:'A',label:'A',alive:true,connection_id:'next-attachment'}]});
  await drain(); resolve('stale'); await drain();
  assert.equal(h.sends().length,0);
});

test('a clipboard read that returns during a peer lease stays read-only and never claims input', async () => {
  let resolve;
  const h = await setup({sse:true,clipboard:{readText:() => new Promise(done => { resolve = done; })}});
  h.select('A'); h.get('b-paste').click();
  const stream = h.streams[0], state = {key:'A',sid:'serial',off:0,alive:true,data_b64:''};
  stream.emit({...state,input_owner:{id:'peer',actor:'web',client_id:'other-browser'}});
  resolve('held'); await drain();
  assert.equal(h.sends().length,0); assert.match(h.get('d-clipboard-status').textContent,/只读/);
  stream.emit({...state,input_owner:null}); await drain();
  assert.equal(h.sends().length,0); assert.equal(h.requests.some(r=>r.url==='/api/input-claim'),false);
});

test('editable content receives native paste and a pending toolbar read cannot interrupt typing', async () => {
  let resolve;
  const h = await setup({clipboard:{readText:() => new Promise(done => { resolve = done; })}});
  h.select('A'); h.get('b-paste').click();
  const editor = new Element('div'); editor.isContentEditable = true; h.document.activeElement = editor;
  let prevented = false;
  h.document.emit('paste',{preventDefault(){prevented=true;},stopPropagation(){},clipboardData:{getData:()=>'editor text'}});
  resolve('old clipboard'); await drain();
  assert.equal(prevented,false); assert.equal(h.sends().length,0);
});

test('terminal font size persists across board changes and reload', async () => {
  const storage = new Map();
  const h = await setup({storage});
  const term = h.select('A'), font = h.get('terminal-font-size');
  font.value = '20'; font.emit('change');
  assert.equal(term.options.fontSize,20);
  assert.equal(h.get('d-archive').style['--terminal-font-size'],'20px');
  assert.equal(h.select('B').options.fontSize,20);
  const next = await setup({storage});
  assert.equal(next.get('terminal-font-size').value,'20');
  assert.equal(next.select('A').options.fontSize,20);
  assert.equal(next.get('d-archive').style['--terminal-font-size'],'20px');
  next.get('terminal-font-size').value = 'auto';
  next.get('terminal-font-size').emit('change');
  assert.equal(next.get('d-archive').style['--terminal-font-size'],'14.5px');
});

test('manual font survives fixed firmware geometry and auto restores fitting', async () => {
  const h = await setup(), terminal = h.select('A'), font = h.get('terminal-font-size');
  h.take('/api/session').resolve(readResponse('A', '\x1b[47m\x1b[50;27H<Enter>=Select'));
  await drain(); terminal.flush();
  font.value = '24'; font.emit('change');
  assert.equal(terminal.options.fontSize,24);
  assert.deepEqual([terminal.cols,terminal.rows],[80,50]);
  font.value = 'auto'; font.emit('change');
  assert.ok(terminal.options.fontSize < 24);
});

test('selecting and replaying the third board never writes cursor position replies', async () => {
  const h = harness();
  h.take('/api/devices').resolve({ devices: [{ key: 'musepi2', label: 'musepi2',
    serial: '0123456789ABCDEF', alive: true, dev: '/fake/ttyUSB2' }] });
  await drain();
  const terminal = h.select('musepi2');
  h.take('/api/session').resolve(readResponse('musepi2', 'root@bianbu:~# \x1b[6n'.repeat(20)));
  await drain(); terminal.flush(); await drain();
  assert.equal(h.sends().length, 0, 'opening a console must not type CPR responses');
  // Live serial output is shared as well; a browser must never become a second responder.
  terminal.write('\x1b[6n'); terminal.flush(); await drain();
  assert.equal(h.sends().length, 0);
  terminal.data('uname -a\r'); await drain();
  assert.equal(h.sends()[0].body.data, 'uname -a\r', 'explicit keyboard input still works');
});

function archiveDay(h, index = 0) {
  return h.get('d-logs').children[index];
}
function expandDay(day) {
  day.open = true; day.emit('toggle', {type:'toggle', currentTarget:day});
  return day;
}
function chooseArchiveCapture(picker, value) {
  picker.value = value;
  picker.emit('change', {type:'change', currentTarget:picker});
}
function dailyRow(day) {
  return day.children.find(row => row.className === 'log-row');
}
function bootRows(day) {
  return day.children.filter(row => row.className === 'boot-entry').map(row => row.children[0]);
}

test('archived log terminal is isolated from late responses after switching devices', async () => {
  const h = await setup(); h.select('A');
  h.take('/api/logs').resolve({ key: 'A', serial: 'SN-A', files: [{ name: 'serial-test.log', size: 20 }] });
  await drain();
  const button = dailyRow(archiveDay(h)).children[0];
  assert.equal(button.tagName, 'button'); button.click();
  const archived = h.terminals.at(-1);
  assert.ok(h.get('d-term').scrolled);
  assert.equal(h.get('b-send').disabled, true);
  const log = h.take('/api/log');
  h.select('B');
  log.resolve({ data: '<script>not HTML</script>', start_off: 0, off: 20, size: 20 });
  await drain(); archived.flush();
  assert.equal(archived.disposed, true);
  assert.equal(archived.parsed, '');
});

test('multiple archived logs open as cached read-only terminal tabs', async () => {
  const h = await setup(); h.select('A');
  const files = [
    { name: 'serial-20260920.log', kind: 'serial', date: '2026-09-20', size: 20 },
    { name: 'serial-20260919.log', kind: 'serial', date: '2026-09-19', size: 10 },
  ];
  h.take('/api/logs').resolve({ key: 'A', serial: 'SN-A', files });
  await drain();
  dailyRow(archiveDay(h)).children[0].click();
  const newest = h.terminals.at(-1);
  assert.equal(newest.options.convertEol, true);
  h.take('/api/log').resolve({ data_b64: Buffer.from('new log').toString('base64'),
    data: 'new log', start_off: 0, off: 7, size: 7, more: false });
  h.take('/api/logs').resolve({ key: 'A', serial: 'SN-A', files });
  await drain();
  newest.flush();
  assert.equal(newest.parsed, 'new log');
  dailyRow(expandDay(archiveDay(h, 1))).children[0].click();
  const oldest = h.terminals.at(-1);
  h.take('/api/log').resolve({ data_b64: Buffer.from('old log').toString('base64'),
    data: 'old log', start_off: 0, off: 7, size: 7, more: false });
  await drain();
  oldest.flush(); oldest.data('must not be sent'); await drain();
  assert.equal(oldest.parsed, 'old log');
  assert.equal(h.sends().length, 0);
  assert.equal(h.requests.filter(r => r.url === '/api/session-resize').length, 0);
  const archiveButtons = h.get('d-tabs').children.filter(child => child.textContent.includes('串口日志'));
  assert.equal(archiveButtons.length, 2);
  archiveButtons[0].click();
  const cached = h.terminals.at(-1); cached.flush();
  assert.equal(cached.parsed, 'new log');
  assert.equal(h.requests.filter(r => r.url.startsWith('/api/log?')).length, 2,
    'switching back must use the cached archive snapshot');
});

test('a second search location in the same legacy archive reads the new offset without duplicating text', async () => {
  const h = await setup(); h.select('A');
  const file = 'serial-20260921.log';
  const result = {id:'same-boot',number:1,started:'2026-09-21 00:00:00',file,excerpt:'needle'};
  h.get('terminal-search').value = 'needle'; h.get('terminal-search').emit('input');
  h.get('terminal-search-boots').click();
  h.take('/api/boot-search').resolve({results:[{...result,file_off:32},{...result,file_off:80}],more:false,total:2});
  await drain();
  const matches = () => h.get('boot-search-matches').children;
  const offset = request => new URL(request.url, 'https://example.test').searchParams.get('off');
  const logReads = () => h.requests.filter(request => request.url.startsWith('/api/boot-log?'));

  matches()[0].click();
  const first = h.take('/api/boot-log');
  assert.equal(offset(first),'32');
  const initial = h.terminals.at(-1);
  first.resolve({data:'needle first\n',start_off:32,off:45,size:100});
  await drain(); initial.flush();
  matches()[0].click();
  await drain(); initial.flush();
  assert.equal(logReads().length,1);
  assert.equal(initial.parsed,'needle first\n');

  matches()[1].click();
  const second = h.take('/api/boot-log');
  assert.equal(offset(second),'80');
  const replacement = h.terminals.at(-1);
  assert.equal(initial.disposed,true);
  second.resolve({data:'needle second\n',start_off:80,off:94,size:100});
  await drain(); replacement.flush();
  assert.equal(replacement.parsed,'needle second\n');
  assert.equal(h.get('terminal-search').value,'needle');
  assert.equal(h.get('d-tabs').children.filter(tab => tab.dataset.kind === 'log').length,1);
  assert.equal(h.sends().length,0);
});

test('opening the current daily log after an anchored preview follows latest output in the same tab', async () => {
  const file = 'serial-20260921.log';
  const h = harness({hash:'#device=SN-B&log='+file+'&at=57'});
  h.take('/api/devices').resolve({devices:sshBoards()});
  await drain();
  const terminal = h.terminals.at(-1);
  h.take('/api/log').resolve({file,lines:[],range:{start:57,end:57,size:100}});
  h.take('/api/logs').resolve({key:'B',serial:'SN-B',current_serial_log:file,
    files:[{name:file,kind:'serial',date:'2026-09-21',size:100}]});
  await drain();
  assert.equal(h.get('d-archive').hidden,false,'an empty line page is still an active preview');
  dailyRow(archiveDay(h)).children[0].click();
  const latest = new URL(h.take('/api/log').url,'https://example.test').searchParams;
  assert.equal(latest.get('tail'),'1');
  assert.equal(latest.get('off'),null);
  assert.equal(h.terminals.at(-1),terminal);
  assert.equal(h.get('d-tabs').children.filter(tab => tab.dataset.kind === 'log').length,1);
});

test('parallel SSH terminals show distinct IDs and indicate which tab the agent reuses', async () => {
  const h = await sshCredentialFixture();
  const ssh = {kind:'ssh', actor:'agent', ip:'192.0.2.1', persistent:true};
  h.take('/api/sessions').resolve({key:'A',sessions:[{sid:'serial',kind:'serial'},
    {...ssh,sid:'ssh111111'}, {...ssh,sid:'ssh222222',dedicated:true}]});
  await drain();
  const tabs = h.get('d-tabs').children.filter(tab => tab.dataset.kind === 'ssh');
  assert.equal(tabs.length,2);
  assert.match(tabs[0].textContent,/111111/);
  assert.match(tabs[1].textContent,/222222/);
  assert.match(tabs[0].title,/持久 SSH/);
  assert.match(tabs[1].title,/独立 SSH/);
});

test('remote session close selects serial and retains the original cached archive tab', async () => {
  const h = await sshCredentialFixture();
  const serial = {sid:'serial',kind:'serial'};
  const ssh = {sid:'ssh-shared',kind:'ssh'};
  const files = [{name:'serial-20260920.log',kind:'serial',date:'2026-09-20',size:7}];
  h.take('/api/sessions').resolve({key:'A',sessions:[serial,ssh]});
  h.take('/api/logs').resolve({key:'A',serial:'SN-A',files});
  await drain();
  dailyRow(archiveDay(h)).children[0].click();
  const archive = h.terminals.at(-1);
  h.take('/api/log').resolve({data:'archive',start_off:0,off:7,size:7,more:false});
  h.take('/api/sessions').resolve({key:'A',sessions:[serial,ssh]});
  await drain();
  archive.flush();
  assert.equal(archive.parsed,'archive');
  chooseSSH(h, 'ssh-shared');
  const live = h.terminals.at(-1);
  const refresh = h.take('/api/sessions');
  assert.match(refresh.url, /connection_id=connection-A/);
  refresh.resolve({key:'A',sessions:[serial]});
  await drain();
  assert.equal(live.disposed,true);
  assert.equal(h.get('d-tabs').children[0].dataset.kind,'serial');
  assert.equal(h.get('d-tabs').children.some(tab => tab.dataset.kind === 'ssh'),false);
  h.get('d-tabs').children.find(tab => tab.dataset.kind === 'log').click();
  const reopened = h.terminals.at(-1);
  reopened.flush();
  assert.equal(reopened.parsed,'archive');
  assert.equal(h.requests.filter(request => request.url.startsWith('/api/log?')).length,1);
});

test('session lists from a superseded poll or link generation cannot affect the selected view', async () => {
  const h = await sshCredentialFixture();
  const serial = {sid:'serial',kind:'serial'}, tab = sid => ({sid,kind:'adb'});
  const terminal = h.terminals.at(-1), requests = () => h.requests.filter(request => request.url.startsWith('/api/sessions?'));
  const poll = async connection => {
    h.intervals.find(interval => interval.delay === 3000).fn();
    h.take('/api/devices').resolve({devices:sshBoards(connection)});
    await drain();
  };
  const stale = h.take('/api/sessions');
  await poll();
  const latest = h.take('/api/sessions');
  latest.resolve({key:'A',sessions:[serial,tab('latest')]});
  stale.resolve({key:'A',sessions:[serial,tab('stale')]});
  await drain();
  const tabs = () => h.get('d-tabs').textContent;
  assert.match(tabs(), /latest/);
  assert.doesNotMatch(tabs(), /stale/);
  await poll();
  const previousGeneration = h.take('/api/sessions');
  const before = requests().length;
  await poll('replacement-A');
  assert.equal(requests().length,before);
  previousGeneration.resolve({key:'A',sessions:[serial,tab('oldgen')]});
  await drain();
  assert.equal(h.terminals.at(-1),terminal);
  assert.doesNotMatch(tabs(), /oldgen/);
  h.select('A');
  assert.match(h.take('/api/sessions').url, /connection_id=replacement-A/);
});

test('unidentified attachment captures have separate selectors, URLs and cached tabs', async () => {
  const h = await setup(); h.select('A');
  const captures = [{id: 'new', started: '2026-11-16 11:00:00', current: true, size: 20},
    {id: 'old', started: '2026-11-16 10:00:00', current: false, size: 10}];
  const result = connection => ({key: 'A', serial: '', archive_connection: connection, connections: captures,
    files: [{name: 'serial-20261116.log', date: '2026-11-16', kind: 'serial', size: 10}]});
  h.take('/api/logs').resolve(result('new')); await drain();
  assert.equal(h.get('archive-connections').hidden, false);
  const picker = h.get('archive-connections').children[0];
  assert.equal(picker.value, 'new');
  assert.ok(picker.children[1].textContent.includes('历史连接'));
  chooseArchiveCapture(picker, 'old');
  const oldRequest = h.take('/api/logs');
  assert.ok(oldRequest.url.includes('archive_connection=old'));
  oldRequest.resolve(result('old')); await drain();
  let row = dailyRow(archiveDay(h));
  assert.ok(row.children.find(child => child.tagName === 'a').href.includes('archive_connection=old'));
  row.children.find(child => child.tagName === 'button').click();
  const previous = h.terminals.at(-1);
  let log = h.take('/api/log'); assert.ok(log.url.includes('archive_connection=old'));
  log.resolve({data: 'previous', off: 8, start_off: 0, size: 8});
  h.take('/api/logs').resolve(result('old')); await drain(); previous.flush();
  assert.equal(previous.parsed, 'previous');
  const oldPicker = h.get('archive-connections').children[0];
  chooseArchiveCapture(oldPicker, 'new');
  h.take('/api/logs').resolve(result('new')); await drain();
  row = dailyRow(archiveDay(h)); row.children[0].click();
  const current = h.terminals.at(-1);
  log = h.take('/api/log'); assert.ok(log.url.includes('archive_connection=new'));
  log.resolve({data: 'current', off: 7, start_off: 0, size: 7}); await drain(); current.flush();
  assert.equal(current.parsed, 'current');
  assert.equal(h.sends().length, 0);
  const stale = h.take('/api/logs');
  h.select('B'); chooseArchiveCapture(oldPicker, 'old');
  assert.equal(h.get('archive-connections').hidden, true);
  h.take('/api/logs', r => r.url.includes('key=B')).resolve({key: 'B', serial: 'SN-B', files: []}); await drain();
  stale.resolve(result('new')); await drain();
  assert.equal(h.get('archive-connections').hidden, true);
});

test('archive filtering cannot display files from the previous capture during an in-flight lookup', async () => {
  const h = await setup(); h.select('A');
  const captures = [{id:'live', started:'2026-11-16 11:00:00', current:true, size:10},
    {id:'old', started:'2026-11-16 09:00:00', size:10}];
  const response = connection => ({key:'A', archive_connection:connection, connections:captures, archive:connection,
    files:[{name:'serial-20261116.log', alias:connection + ' capture', date:'2026-11-16', size:10}]});
  h.take('/api/logs').resolve(response('live')); await drain();
  const filter = h.get('archive-filter'), picker = h.get('archive-connections').children[0];
  const filterCapture = value => {
    filter.value = value;
    filter.emit('input');
  };
  assert.match(h.get('d-logs').textContent, /live capture/);
  assert.equal(h.get('log-location').textContent,'logs/live/');
  h.get('b-records').click();
  const delayedRefresh = h.take('/api/logs');
  chooseArchiveCapture(picker, 'old');
  const requested = h.take('/api/logs', request => request.url.includes('archive_connection=old'));
  filterCapture('capture');
  assert.doesNotMatch(h.get('d-logs').textContent,/live capture/);
  assert.equal(h.get('log-location').textContent,'');
  delayedRefresh.resolve(response('live')); await drain();
  assert.doesNotMatch(h.get('d-logs').textContent,/live capture/);
  requested.resolve(response('old')); await drain();
  assert.match(h.get('d-logs').textContent,/old capture/);
  assert.equal(h.get('log-location').textContent,'logs/old/');
  assert.equal(h.get('archive-filter'),filter);
  assert.equal(filter.value,'capture');
  h.select('B');
  assert.equal(filter.value,'');
  assert.equal(h.get('log-location').textContent,'');
});

test('daily logs are downloadable and detected boot epochs open in terminal tabs', async () => {
  const h = await setup(); h.select('A');
  h.take('/api/logs').resolve({ key: 'A', serial: 'SN-A', files: [
    { name: 'serial-20260921.log', kind: 'serial', date: '2026-09-21', size: 100 },
  ], boots: [{ id: 'boot-abc', number: 3, started: '2026-09-21 08:00:00',
    marker: 'U-Boot SPL', size: 70, files: 1, dates: ['2026-09-21'], cross_day: false }] });
  await drain();
  const day = archiveDay(h);
  assert.equal(day.open, true);
  const link = dailyRow(day).children.find(child => child.tagName === 'a');
  assert.ok(link.href.includes('download=1'));
  assert.equal(link.download, 'serial-20260921.log');
  bootRows(day)[0].click();
  const request = h.take('/api/boot-log');
  assert.ok(request.url.includes('id=boot-abc'));
  request.resolve({ data: 'one boot', start_off: 0, off: 8, size: 8, more: false });
  await drain(); h.terminals.at(-1).flush();
  assert.equal(h.terminals.at(-1).parsed, 'one boot');
});

test('port log links keep the original capture across reload, reconnect and re-copy', async () => {
  const file = 'serial-20260921.log';
  for (const boot of ['', 'boot-abc']) {
    const suffix = boot ? '&boot=' + boot : '';
    const position = '#device=port&log=' + file + '&at=57';
    let hash = position + suffix; // Legacy links still open the current capture.
    for (const live of ['first', 'first', 'replacement']) {
      const h = harness({hash, execCommand:()=>false});
      h.take('/api/access').resolve({public_origin:'https://station.example.test'});
      h.take('/api/devices').resolve({devices:[{key:'port', serial:'', connection_id:live, alive:true}]});
      await drain();
      const request = h.take(boot ? '/api/boot-log' : '/api/log');
      const query = new URL(request.url, 'https://example.test').searchParams;
      assert.equal(query.get('archive_connection'), live === 'first' ? null : 'first');
      assert.equal(query.get('connection_id'), live === 'first' ? 'first' : null);
      assert.equal(query.get('off'), '57');
      assert.equal(query.get('id'), boot || null);
      request.resolve({file, lines:[{file,off:57,text:'original row'}]});
      await drain();
      h.get('archive-pages').children[0].children[0].click();
      hash = new URL(h.get('archive-copy-fallback').value).hash;
      assert.equal(hash, position + '&connection=first' + suffix);
      assert.equal(h.sends().length, 0);
    }
  }
});

test('only a pinned log link follows an archive key across management modes', async () => {
  const port = 'interface-0123456789abcdef', pending = 'unprovisioned-0123456789abcdef';
  const capture = '1234567890abcdef12345678', file = 'serial-20260921.log';
  const devices = [{key:'B', serial:'SN-B', alive:true, connection_id:'live', archive_keys:[port,pending]}];
  for (const [source, key, serial] of [[port,'B','SN-B'], [port,pending,''], [pending,port,'']]) {
    const hash = '#device='+source+'&log='+file+'&at=57&connection='+capture+'&boot=boot-abc';
    const h = harness({hash,execCommand:()=>false});
    h.take('/api/access').resolve({public_origin:'https://station.example.test'});
    const rows = [{...devices[0],key,serial}];
    if (serial) rows.unshift({key:port, serial:'UNRELATED', alive:false, connection_id:'offline'});
    h.take('/api/devices').resolve({devices:rows});
    await drain();
    const preview = h.take('/api/boot-log');
    const params = new URL(preview.url,'https://example.test').searchParams;
    assert.equal(params.get('key'), key);
    assert.equal(params.get('archive_key'), source);
    assert.equal(params.get('archive_connection'), capture);
    assert.equal(params.get('serial'), '');
    assert.equal(params.get('off'), '57');
    assert.equal(h.get('d-in').disabled, true);
    preview.resolve({file,lines:[{file,off:57,text:'old port capture'}]});
    await drain();
    h.get('archive-copy-line').click();
    assert.equal(new URL(h.get('archive-copy-fallback').value).hash, hash);
    assert.equal(h.sends().length,0);
  }
  for (const suffix of ['', '&log='+file+'&at=57', '&log='+file+'&at=57&connection=invalid']) {
    const h = harness({hash:'#device='+port+suffix});
    h.take('/api/devices').resolve({devices});
    await drain();
    assert.equal(h.terminals.length,0);
  }
  for (const rows of [[{key:port,serial:'UNRELATED'}], [...devices,{...devices[0],key:'other'}]]) {
    const h = harness({hash:'#device='+port+'&log='+file+'&at=57&connection='+capture});
    h.take('/api/devices').resolve({devices:rows});
    await drain();
    assert.equal(h.terminals.length,0);
  }
});

test('a log link opens the intended board archive before secondary requests or live I/O', async () => {
  const file = 'serial-20260921.log';
  const copyAttempts = [];
  const h = harness({hash:'#device=SN-B&log='+file+'&at=57',execCommand: command => {
    copyAttempts.push(command); return false;
  }});
  h.take('/api/access').resolve({public_origin:'https://station.example.test'});
  h.take('/api/devices').resolve({devices:[
    {key:'A',label:'A',serial:'SN-A',alive:true},
    {key:'B',label:'B',serial:'SN-B',connection_id:'live-B',alive:true},
  ]});
  await drain();
  const request = h.take('/api/log');
  const paths = h.requests.map(item => item.url.split('?')[0]);
  assert.equal(h.terminals.length, 1, 'the linked view does not mount a temporary live terminal');
  assert.equal(h.get('d-in').disabled, true);
  assert.equal(paths.includes('/api/session'), false);
  for (const path of ['/api/logs', '/api/commands', '/api/sessions']) {
    assert.ok(paths.indexOf(path) > h.requests.indexOf(request), path + ' should follow the requested log');
  }
  const query = new URL(request.url, 'https://example.test').searchParams;
  assert.equal(query.get('key'), 'B');
  assert.equal(query.get('serial'), 'SN-B');
  assert.equal(query.get('file'), file);
  assert.equal(query.get('off'), '57');
  assert.equal(query.get('view'), 'preview');
  request.resolve({file, lines:[{off:57,text:'selected row'}],previous:null,next:{file,off:80}});
  await drain();
  assert.equal(h.get('d-archive').hidden, false);
  assert.equal(h.get('archive-pages').children[0].children[0].getAttribute('aria-current'), 'true');
  assert.equal(h.get('archive-pages').children[0].children[0].scrolled.block, 'center');
  h.get('archive-pages').children[0].children[0].click();
  assert.deepEqual(copyAttempts,['copy']);
  assert.equal(h.get('archive-copy-fallback').hidden,false);
  assert.equal(h.get('archive-copy-fallback').value,'https://station.example.test/#device=SN-B&log=serial-20260921.log&at=57');
  assert.match(h.get('d-status').textContent,/Ctrl\+C/);
  h.get('archive-later').click();
  const next = h.take('/api/log');
  assert.equal(new URL(next.url, 'https://example.test').searchParams.get('off'), '80');
  h.select('A');
  assert.equal(next.options.signal.aborted,true);
  next.resolve({file,lines:[{off:80,text:'stale next page'}]});
  await drain();
  assert.equal(h.get('d-archive').hidden, true);
  assert.equal(h.get('archive-pages').textContent, '');
  assert.equal(h.sends().length, 0);
});

test('returning home consumes a delayed board link and invalidates its pending archive', async () => {
  const file = 'serial-20260921.log';
  const h = harness({hash:'#device=SN-B&log='+file+'&at=57'});
  const [a,b] = sshBoards();
  h.take('/api/devices').resolve({devices:[a]});
  await drain();
  assert.equal(h.terminals.length,0);

  h.intervals.find(interval => interval.delay === 3000).fn();
  h.take('/api/devices').resolve({devices:[a,b]});
  await drain();
  const archive = h.take('/api/log');
  const terminal = h.terminals.at(-1);
  assert.match(archive.url, /key=B/);
  assert.ok(h.get('d-in').disabled);
  assert.equal(h.requests.some(request => request.url.startsWith('/api/session?')),false);

  let focusCount = 0;
  h.get('device-search').focus = () => focusCount++;
  h.get('b-home').click();
  assert.equal(h.get('detail').hidden,true);
  assert.equal(terminal.disposed,true);
  assert.equal(archive.options.signal.aborted,true);
  h.take('/api/devices').resolve({devices:[a,b]});
  archive.resolve({file,lines:[{off:57,text:'discarded shared row'}]});
  await drain();
  assert.equal(h.get('archive-pages').textContent,'');
  assert.equal(h.terminals.length,1,'the consumed link must not reopen on a refresh');
  const requestCount = h.requests.length;
  h.get('b-home').click();
  assert.equal(focusCount,2);
  assert.equal(h.requests.length,requestCount,'the logo just focuses search on the directory');
  assert.equal(h.requests.some(request => request.url === '/api/session-close'),false);
});

test('owner log links grant the selected workstation role for seven days without delegation', async () => {
  for (const role of ['observer','operator']) {
    const file = 'serial-20260921.log';
    const h = harness({hash:'#device=SN-B&log='+file+'&at=57',execCommand:()=>false});
    h.take('/api/access').resolve({public_origin:'https://station.example.test', collaboration_enabled:true, log_share_role:role});
    h.take('/api/devices').resolve({devices:[{key:'B',label:'B',serial:'SN-B',alive:true}]});
    await drain();
    h.take('/api/log').resolve({file, lines:[{off:57,text:'target'},{off:89,text:'next'}]});
    await drain();
    const picker = h.get('archive-share-role');
    const link = h.get('archive-copy-fallback');
    const rows = () => h.get('archive-pages').children[0].children;
    const invites = () => h.requests.filter(r=>r.url==='/api/collaborators');
    const response = role => ({member:{role, delegate:false, created:20, expires:604820}, path:'/share/member-fixture-invite'});
    assert.equal(picker.value,role);
    assert.equal(invites().length,0,'opening a deep link must not invite anyone');
    rows()[0].click();
    const invite = h.take('/api/collaborators');
    assert.equal(invite.options.method,'POST');
    assert.deepEqual(invite.body,{action:'invite',name:'日志分享 · SN-B · 57',role,delegate:false,ttl:604800});
    assert.equal(link.hidden,true);
    assert.equal(h.get('archive-copy-line').disabled,true);
    rows()[1].click();
    assert.equal(invites().length,1);
    invite.resolve(response(role),201);
    await drain();
    assert.equal(link.value,'https://station.example.test/share/member-fixture-invite#device=SN-B&log=serial-20260921.log&at=89');
    assert.equal(h.get('archive-copy-line').disabled,false);
    picker.value='observer'; picker.emit('change');
    h.get('archive-copy-line').click();
    const changed = h.take('/api/collaborators');
    assert.equal(changed.body.role,'observer');
    picker.value=''; picker.emit('change');
    h.get('archive-copy-line').click();
    changed.resolve(response('observer'),201);
    await drain();
    assert.equal(invites().length,2);
    assert.equal(link.value,'https://station.example.test/#device=SN-B&log=serial-20260921.log&at=89');
    picker.value='operator'; picker.emit('change');
    for (const result of [response('observer'),{...response('operator'),path:'//other.example.test/'},{error:'denied'}]) {
      h.get('archive-copy-line').click();
      h.take('/api/collaborators').resolve(result, result.error ? 403 : 201);
      await drain();
      assert.equal(link.hidden,true);
      assert.match(h.get('d-status').textContent,/未能创建日志邀请/);
    }
    h.get('archive-copy-line').click();
    h.get('b-home').click();
    h.take('/api/collaborators').resolve(response('operator'),201);
    await drain();
    assert.ok(link.hidden && !link.value);
  }
});

test('Windows log sharing adds a reminder only for an issued invitation, without starting a probe', async () => {
  for (const copied of [false, true]) {
    const file = 'serial-20260921.log';
    const h = harness({hash:'#device=SN-B&log=' + file + '&at=57', execCommand:() => copied});
    const owner = {public_origin:'https://station.example.test', collaboration_enabled:true, log_share_role:'observer'};
    h.take('/api/access').resolve({...owner, windows_firewall:{port:9443}});
    h.take('/api/devices').resolve({devices:[{key:'B', label:'B', serial:'SN-B', alive:true}]});
    await drain();
    h.take('/api/log').resolve({file, lines:[{off:57, text:'target'}]});
    await drain();
    const status = h.get('d-status');
    const issue = async () => {
      h.get('archive-copy-line').click();
      h.take('/api/collaborators').resolve({member:{role:'observer', delegate:false, created:20, expires:604820},
        path:'/share/member-fixture-invite'}, 201);
      await drain();
    };
    assert.doesNotMatch(status.textContent, /Windows 防火墙/);
    await issue();
    assert.match(status.textContent, copied ? /已复制此行链接.*Windows 防火墙/ : /请按 Ctrl\+C.*Windows 防火墙/);
    const picker = h.get('archive-share-role');
    picker.value = ''; picker.emit('change');
    h.get('archive-copy-line').click();
    assert.doesNotMatch(status.textContent, /Windows 防火墙/);
    picker.value = 'observer'; picker.emit('change');
    h.intervals.find(item => item.delay === 20000).fn();
    h.take('/api/access').resolve(owner);
    await drain();
    await issue();
    assert.doesNotMatch(status.textContent, /Windows 防火墙/);
    assert.equal(h.requests.filter(r => r.url === '/api/access').length, 2);
    assert.equal(h.requests.filter(r => r.url === '/api/collaborators').length, 2);
  }
});

test('archive position jumps across the full log and cancels the previous page request', async () => {
  const file = 'serial-20260921.log';
  const h = harness({hash:'#device=SN-B&log='+file+'&at=57'});
  h.take('/api/devices').resolve({devices:[{key:'B',label:'B',serial:'SN-B',alive:true}]});
  await drain();
  const page = (start, text) => ({file, lines:[{off:start,text}],
    range:{start,end:start+6,size:1000}, previous:null, next:{file,off:start+6}});
  h.take('/api/log').resolve(page(57,'old row'));
  await drain();
  assert.equal(h.get('archive-position').hidden, false);
  h.get('archive-later').click();
  const old = h.take('/api/log');
  const thumb = h.get('archive-position-seek');
  thumb.value = '5600';
  thumb.emit('input');
  thumb.emit('change');
  assert.equal(old.options.signal.aborted, true);
  const seek = h.take('/api/log');
  const query = new URL(seek.url, 'https://example.test').searchParams;
  assert.equal(query.get('seek'), '560');
  assert.equal(query.get('file'), file);
  assert.equal(query.get('off'), null);
  seek.resolve(page(550,'new row'));
  await drain();
  old.resolve(page(63,'late row'));
  await drain();
  assert.equal(h.get('archive-pages').textContent, 'new row');
  assert.equal(h.get('archive-position-value').textContent, '55%');
  assert.equal(h.get('archive-copy-line').disabled, true);
});

test('dragging a paged archive previews each available position before release', async () => {
  const file = 'serial-20260921.log';
  const h = harness({hash:'#device=SN-B&log='+file+'&at=0'});
  h.take('/api/devices').resolve({devices:[{key:'B',label:'B',serial:'SN-B',alive:true}]});
  await drain();
  const page = (off, text) => ({file, lines:[{off,text}], range:{start:off,end:off+10,size:1000}});
  h.take('/api/log').resolve(page(0, 'initial'));
  await drain();
  const thumb=h.get('archive-position-seek');
  thumb.value='2000'; thumb.emit('input');
  h.fire(h.timer(70)[0]);
  const first=h.take('/api/log', r=>r.url.includes('seek=200'));
  thumb.value='4500'; thumb.emit('input');
  thumb.value='6500'; thumb.emit('input');
  first.resolve(page(200, 'during drag'));
  await drain();
  assert.equal(h.get('archive-pages').textContent, 'during drag');
  assert.equal(thumb.value, '6500');
  h.fire(h.timer(70)[0]);
  const second=h.take('/api/log', r=>r.url.includes('seek=650'));
  second.resolve(page(650, 'latest position'));
  await drain();
  assert.equal(h.get('archive-pages').textContent, 'latest position');
  thumb.emit('change');
  assert.equal(h.requests.filter(r=>r.url.includes('seek=')).length, 2, 'releasing an already displayed position does not fetch it again');
});

test('fully loaded boot keeps cross-day links and navigates without another API request', async () => {
  const day1 = 'serial-20260921.log', day2 = 'serial-20260922.log';
  const h = harness({hash:'#device=SN-B&log='+day2+'&at=5&boot=boot-abc',execCommand:()=>false});
  h.take('/api/access').resolve({public_origin:'https://station.example.test'});
  h.take('/api/devices').resolve({devices:[{key:'B',label:'B',serial:'SN-B',alive:true}]});
  await drain();
  const request = h.take('/api/boot-log');
  assert.match(request.url, /complete=auto/);
  request.resolve({file:day2, complete:true, range:{start:0,end:30,size:30}, previous:null, next:null,
    lines:[{file:day1,off:5,archive_off:0,text:'first day'},
           {file:day2,off:5,archive_off:15,text:'second day'}]});
  await drain();
  const [first, second] = h.get('archive-pages').children[0].children;
  assert.equal(first.getAttribute('aria-current'), null);
  assert.equal(second.getAttribute('aria-current'), 'true');
  first.click();
  assert.match(h.get('archive-copy-fallback').value, /log=serial-20260921\.log&at=5&boot=boot-abc/);
  const thumb = h.get('archive-position-seek');
  thumb.value = '6000';
  thumb.emit('input');
  assert.equal(second.scrolled.block, 'start', 'resident logs scroll during dragging');
  thumb.emit('change');
  assert.equal(second.scrolled.block, 'start');
  assert.equal(h.requests.filter(r=>r.url.startsWith('/api/boot-log')).length, 1);
});

test('GRUB archive preview untangles redraws and keeps the original line links and search text', async () => {
  const file = 'serial-20260921.log';
  const h = harness({hash:'#device=SN-B&log='+file+'&at=700&boot=boot-abc',execCommand:()=>false});
  h.take('/api/access').resolve({public_origin:'https://station.example.test'});
  h.take('/api/devices').resolve({devices:[{key:'B',label:'B',serial:'SN-B',alive:true}]});
  await drain();
  const at = '2026-09-21 12:34:56  ';
  const edge = '-'.repeat(76);
  const hint = 'Use the ^ and v keys to select which entry is highlighted.';
  const border = '/' + edge + '\\' + '|'.repeat(74) + '\\' + edge + '/     ';
  const entries = '*Debian GNU/Linux'.padEnd(77) + 'Advanced options for Debian GNU/Linux'.padEnd(77) + 'UEFI Firmware Settings';
  const tick = 'The highlighted entry will be executed automatically in ';
  const countdown = [2,1,0].map(n => tick + n + 's.').join('     ');
  const boot = "Booting " + String.fromCharCode(96) + "Debian GNU/Linux'";
  const other = ' Linux'.padEnd(77) + '*Advanced options for Linux'.padEnd(77) + 'UEFI Firmware Settings';
  const rows = ['GNU GRUB  version 2.12', border + hint, entries, countdown + '     ' + boot,
    'Loading Linux ...', '*unrelated           note', tick + '3s.    ERROR    ' + tick + '1s.',
    other, tick + '0s.      ' + boot, tick + '3s.   ' + tick + '5s.',
    border.trimEnd() + hint, entries.replace(/ {8,}/g, ''), 'LinuxAdvanced options for Linux*UEFI Firmware Settings',
    '*LinuxAdvanced options for BSDUEFI Firmware Settings', '*LinuxAdvanced options for Linux!'];
  h.take('/api/boot-log').resolve({file, complete:true, range:{start:0,end:5000,size:5000},
    lines:rows.map((text, i) => ({file,off:100 + i * 600,text:at + text}))});
  await drain();
  const lines = h.get('archive-pages').children[0].children;
  assert.equal(lines.length, rows.length);
  assert.equal(lines[1].textContent, at + hint);
  assert.equal(lines[1].getAttribute('aria-current'),'true');
  assert.match(lines[2].textContent, /\*Debian GNU\/Linux\n\s+Advanced options for Debian GNU\/Linux\n\s+UEFI Firmware Settings/);
  assert.equal(lines[3].textContent.split(tick).length, 2);
  assert.ok(lines[3].textContent.includes('2s') && lines[3].textContent.includes('0s') && lines[3].textContent.endsWith(boot));
  assert.equal(lines[4].textContent, at + rows[4]);
  assert.equal(lines[5].textContent, at + rows[5]);
  assert.equal(lines[6].textContent, at + rows[6]);
  assert.equal(lines[7].textContent, at + ' Linux\n*Advanced options for Linux\n UEFI Firmware Settings');
  assert.equal(lines[8].textContent, at + tick + '0s.\n' + boot);
  assert.equal(lines[9].textContent, at + rows[9]);
  assert.equal(lines[10].textContent, at + hint);
  assert.equal(lines[11].textContent, lines[2].textContent);
  assert.equal(lines[12].textContent, at + ' Linux\n Advanced options for Linux\n*UEFI Firmware Settings');
  assert.equal(lines[13].textContent, at + rows[13]);
  assert.equal(lines[14].textContent, at + rows[14]);
  lines[2].click();
  assert.match(h.get('archive-copy-fallback').value, /log=serial-20260921\.log&at=1300&boot=boot-abc/);
  h.get('archive-grub-source').click();
  assert.equal(lines[1].textContent, at + rows[1]);
  assert.equal(lines[2].textContent, at + entries);
  assert.equal(lines[3].textContent, at + rows[3]);
  assert.equal(lines[11].textContent, at + rows[11]);
  h.get('archive-grub-source').click();
  assert.equal(lines[1].textContent, at + hint);
  h.get('terminal-search').value = 'in 1s.';
  h.get('terminal-search').emit('input');
  h.get('terminal-search-next').click();
  assert.equal(lines[3].getAttribute('aria-current'),'true');
  assert.equal(lines[3].textContent, at + rows[3]);
  assert.equal(h.requests.filter(r=>r.url.startsWith('/api/boot-log')).length, 1);
});

test('archived input navigation pages older commands and opens their original line', async () => {
  const h = await setup(); h.select('A');
  h.get('b-command-nav').click();
  const first=h.take('/api/commands', r=>r.url.includes('view=history'));
  first.resolve({commands:[{kind:'ssh',command:'uname -a',at:'2026-06-01 09:01:02',repeat_count:3}],total:33});
  await drain();
  const [command, metadata] = h.get('d-command-history').children[0].children;
  assert.equal(command.textContent,'uname -a');
  assert.deepEqual(metadata.children.map(element => element.textContent),['×3','SSH','2026-06-01 09:01:02']);
  h.get('command-history-next').click();
  const older=h.take('/api/commands', r=>r.url.includes('view=history') && r.url.includes('offset=30'));
  const file='adb-session-20260501.log';
  older.resolve({commands:[{kind:'adb',command:'getprop',at:'2026-05-01 10:00:01',file,off:80}],total:31});
  await drain();
  h.get('d-command-history').children[0].click();
  const request=h.take('/api/log');
  const query=new URL(request.url,'https://example.test').searchParams;
  assert.equal(query.get('file'),file);
  assert.equal(query.get('off'),'80');
  request.resolve({file,lines:[{off:80,text:'tablet:/ $ getprop'}]});
  await drain();
  assert.equal(h.get('archive-pages').children[0].children[0].getAttribute('aria-current'),'true');
});

test('an error for a different board cannot replace displayed or loading commands', async () => {
  const h = await setup(); h.select('A');
  h.take('/api/commands').resolve({commands:[{command:'uname -a'}]}); await drain();
  h.get('b-commands').click();
  h.take('/api/commands', req => req.url.includes('view=frequent')).resolve({key:'B',error:'unrelated'});
  h.get('b-command-nav').click();
  h.take('/api/commands', req => req.url.includes('view=history')).resolve({key:'B',error:'unrelated'});
  await drain();
  assert.equal(h.get('d-commands').textContent, 'uname -a');
  assert.equal(h.get('command-history-status').textContent, '正在读取归档命令…');
});

test('history reopens the last valid page when archived commands were pruned', async () => {
  const h = await setup(); h.select('A');
  h.get('b-command-nav').click();
  const page = offset => h.take('/api/commands', req => req.url.includes('view=history') && req.url.includes('offset=' + offset));
  const commands = Array.from({length:30}, (_, i) => ({command:'echo ' + i}));
  page(0).resolve({commands,total:38}); await drain();
  h.get('command-history-next').click();
  page(30).resolve({commands:[],total:1}); await drain();
  page(0).resolve({commands:[{command:'pwd'}],total:1}); await drain();
  assert.equal(h.get('command-history-position').textContent, '1–1 / 1');
  assert.equal(h.get('command-history-pager').hidden, true);
  assert.equal(h.get('d-command-history').children[0].children[0].textContent, 'pwd');
});

test('a connection-scoped viewer reads the current command and original line without a cross-capture query', async () => {
  const h = harness(), file = 'serial-20261001.log';
  h.take('/api/devices').resolve({devices:[{key:'port', connection_id:'live', alive:true}]});
  await drain(); h.select('port');
  h.take('/api/logs').resolve({key:'port', archive_connection:'live', connections:[], files:[]});
  await drain();
  h.get('b-command-nav').click();
  const history = h.take('/api/commands', req => req.url.includes('view=history'));
  assert.equal(new URL(history.url,'https://example.test').searchParams.has('archive_connection'), false);
  history.resolve({commands:[{command:'pwd',kind:'serial',file,off:16}],total:1}); await drain();
  h.get('d-command-history').children[0].click();
  const preview = h.take('/api/log');
  const params = new URL(preview.url, 'https://example.test').searchParams;
  assert.equal(params.get('file'), file);
  assert.equal(params.get('off'), '16');
  assert.equal(params.has('archive_connection'), false);
});

test('the frequent command panel loads the archive-inclusive view without executing commands', async () => {
  const h = await setup(); h.select('A');
  h.get('b-commands').click();
  h.take('/api/commands',r=>r.url.includes('view=frequent')).resolve({commands:[{command:'uname -a',use_count:5}]});
  await drain();
  const chip=h.get('d-commands').children[0];
  assert.deepEqual(chip.children.map(element => element.textContent),['uname -a','×5']);
  chip.click();
  assert.equal(h.get('d-in').value,'uname -a');
  assert.equal(h.sends().length,0);
});

test('current daily archive follows appended rows and shares the original archive offset', async () => {
  const h = harness();
  h.take('/api/access').resolve({public_origin:'https://station.example.test'});
  h.take('/api/devices').resolve({devices:['A','B'].map(key => ({key,label:key,serial:'SN-'+key,alive:true}))});
  await drain();
  h.select('A');
  const file = 'serial-20260922.log';
  h.take('/api/logs').resolve({files:[{name:file,kind:'serial',date:'2026-09-22'}],current_serial_log:file,boots:[]});
  await drain();
  dailyRow(archiveDay(h)).children[0].click();
  h.take('/api/log', request => request.url.includes('tail=1')).resolve({
    file,current:true,complete:true,range:{start:0,end:60,size:60},lines:[{off:0,text:'already archived'}]});
  await drain();
  h.fire(h.timer(1000)[0]);
  h.take('/api/log', request => request.url.includes('after=60')).resolve({
    file,current:true,range:{start:60,end:90,size:90},lines:[{off:60,text:'live message'}]});
  await drain();
  const row = h.get('archive-pages').children[0].children[1];
  row.click();
  await drain();
  assert.match(h.get('archive-copy-fallback').value, /#device=SN-A&log=serial-20260922\.log&at=60$/);
  assert.equal(h.get('archive-live-follow').textContent, '继续跟随');
  assert.equal(h.timer(1000), undefined);
  h.get('archive-live-follow').click();
  const follow = h.take('/api/log', request => request.url.includes('tail=1'));
  h.select('B');
  assert.equal(follow.options.signal.aborted, true);
  follow.resolve({file,current:true,range:{start:90,end:120,size:120},lines:[{off:90,text:'stale after switch'}]});
  await drain();
  assert.equal(h.get('d-archive').hidden, true);
  assert.equal(h.get('archive-pages').textContent, '');
});
test('refresh includes new boots and preserves collapsed dates', async () => {
  const h = await setup(); h.select('A');
  const file = { name: 'serial-20261010.log', kind: 'serial', date: '2026-10-10', size: 100 };
  const boot = number => ({ id: 'boot-' + number, number, started: '2026-10-10 08:00:00',
    marker: 'U-Boot', dates: ['2026-10-10'], size: 40 });
  h.take('/api/logs').resolve({ key: 'A', files: [file], boots: [boot(1)] }); await drain();
  h.get('b-records').click();
  h.take('/api/logs').resolve({ key: 'A', files: [file], boots: [boot(1)] }); await drain();
  const day = archiveDay(h);
  const firstBoot = bootRows(day)[0], summary = day.children[0], daily = dailyRow(day);
  const refresh = h.intervals.find(item => item.delay === 15000).fn;
  refresh();
  h.take('/api/logs').resolve({key:'A', files:[file], boots:[boot(2), boot(1)]}); await drain();
  assert.equal(archiveDay(h), day);
  assert.equal(day.children[0], summary);
  assert.equal(dailyRow(day), daily);
  assert.equal(bootRows(day)[1], firstBoot);
  day.open = false;
  refresh();
  h.take('/api/logs').resolve({key:'A', files:[file], boots:[boot(3), boot(2), boot(1)]}); await drain();
  assert.equal(day.open, false, 'refresh preserves a collapsed day');
  assert.deepEqual(bootRows(expandDay(day)).map(row => row.children[0].textContent), ['启动 #3', '启动 #2', '启动 #1']);
});

test('a shell that still clears the catalog lets the next fetch mount it again', async () => {
  const h = await setup(); h.select('A');
  const result = {key:'A', files:[{name:'serial-20261010.log', kind:'serial', size:100}]};
  h.take('/api/logs').resolve(result); await drain();
  const disconnected = archiveDay(h);
  h.get('d-logs').textContent = '';
  h.get('b-records').click();
  h.take('/api/logs').resolve(result); await drain();
  assert.deepEqual(h.get('d-logs').children.map(day => day.dataset.date), ['2026-10-10']);
  assert.notEqual(archiveDay(h), disconnected);
  assert.equal(disconnected.parentNode, null);
});

test('older log-list responses cannot replace a newer refresh', async () => {
  const h = await setup(); h.select('A');
  const old = h.take('/api/logs');
  h.get('b-records').click();
  const fresh = h.take('/api/logs');
  const file = { name: 'serial-20261010.log', kind: 'serial', date: '2026-10-10', size: 100 };
  fresh.resolve({ key: 'A', files: [file], boots: [] }); await drain();
  old.resolve({ key: 'A', files: [], boots: [] }); await drain();
  assert.equal(archiveDay(h).dataset.date, '2026-10-10');
});

test('opening archived logs keeps the picker visible for quick switching', async () => {
  const h = await setup(); h.select('A');
  const files = [
    { name: 'serial-20261010.log', kind: 'serial', date: '2026-10-10', size: 100 },
    { name: 'serial-20261009.log', kind: 'serial', date: '2026-10-09', size: 80 },
  ];
  h.take('/api/logs').resolve({ key: 'A', files }); await drain();
  h.get('b-records').click();
  h.take('/api/logs').resolve({ key: 'A', files }); await drain();
  dailyRow(archiveDay(h)).children[0].click();
  assert.equal(h.get('d-records').hidden, false);
  assert.equal(h.get('console-layout').classList.contains('records-open'), true);
  dailyRow(expandDay(archiveDay(h, 1))).children[0].click();
  assert.equal(h.get('d-records').hidden, false);
  assert.equal(h.get('console-layout').classList.contains('records-open'), true);
});

test('record tabs avoid scrolling through unrelated history', async () => {
  const h = await setup(); h.select('A');
  h.get('b-records').click();
  assert.equal(h.get('record-panel-logs').hidden, false);
  assert.equal(h.get('record-panel-sessions').hidden, true);
  h.get('record-tab-sessions').click();
  assert.equal(h.get('record-panel-logs').hidden, true);
  assert.equal(h.get('record-panel-sessions').hidden, false);
  h.get('record-tab-events').click();
  assert.equal(h.get('record-panel-events').hidden, false);
  assert.equal(h.get('b-records').attributes['aria-pressed'], 'true');
  h.get('b-commands').click();
  assert.equal(h.get('history-tabs').hidden, true);
  assert.equal(h.get('records-heading').textContent, '常用命令');
  assert.equal(h.get('record-panel-commands').hidden, false);
});

test('log and input shortcuts open their own panel and can close it', async () => {
  const h = await setup(); h.select('A');
  h.get('b-command-nav').click();
  assert.equal(h.get('d-records').hidden, false);
  assert.equal(h.get('record-panel-inputs').hidden, false);
  assert.equal(h.get('b-command-nav').attributes['aria-pressed'], 'true');
  h.get('b-records').click();
  assert.equal(h.get('record-panel-logs').hidden, false);
  assert.equal(h.get('b-records').attributes['aria-pressed'], 'true');
  assert.equal(h.get('b-command-nav').attributes['aria-pressed'], 'false');
  h.get('b-records').click();
  assert.equal(h.get('d-records').hidden, true);
  assert.equal(h.get('b-records').attributes['aria-pressed'], 'false');
});

test('record tabs keep their nodes across panels and keyboard focus returns to the opener', async () => {
  const h = await setup(), term = h.select('A');
  const logs = h.get('record-tab-logs'), events = h.get('record-tab-events'), refresh = h.get('task-refresh');
  let focused = '', openings = 0;
  for (const id of ['record-tab-events', 'record-tab-logs', 'b-tasks', 'terminal-tools-trigger']) {
    h.get(id).focus = () => { focused = id; };
  }
  h.document.addEventListener('decklab:before-sidebar-open', () => { openings++; });
  h.get('b-records').click();
  logs.emit('keydown', {type:'keydown', key:'ArrowLeft', preventDefault() {}});
  assert.equal(focused, 'record-tab-events');
  assert.equal(events.getAttribute('aria-selected'), 'true');
  events.emit('keydown', {type:'keydown', key:'Home', preventDefault() {}});
  assert.equal(focused, 'record-tab-logs');
  assert.equal(logs.getAttribute('aria-selected'), 'true');
  h.get('b-command-nav').click();
  h.get('b-records-close').click();
  assert.equal(focused, 'terminal-tools-trigger');
  h.get('b-tasks').click();
  assert.equal(openings, 2, 'switching panels in the same open sidebar is not a second opening');
  assert.equal(h.get('task-refresh'), refresh);
  const before = h.requests.filter(r => r.url.startsWith('/api/tasks?')).length;
  refresh.click();
  assert.equal(h.requests.filter(r => r.url.startsWith('/api/tasks?')).length, before + 1);
  h.get('b-records-close').click();
  assert.equal(focused, 'b-tasks');
  assert.equal(h.terminals.length, 1);
  assert.equal(h.terminals[0], term);
});

test('pending ports precede online boards and historical boards sort last', async () => {
  const h = harness();
  h.take('/api/devices').resolve({ devices: [
    { key: 'old', label: 'old', serial: 'SN-OLD', state: 'offline', alive: false },
    { key: 'pending', label: 'pending', state: 'pending', alive: true },
    { key: 'live-a', label: 'live-a', serial: 'SN-A', state: 'online', alive: true },
    { key: 'live-b', label: 'live-b', serial: 'SN-B', state: 'online', alive: true },
  ] });
  await drain();
  assert.deepEqual(h.get('grid').children.map(card => card.dataset.key),
    ['pending', 'live-a', 'live-b', 'old']);
});

test('input navigator jumps to echoed commands without sending input', async () => {
  const h = await setup(); const terminal = h.select('A');
  terminal.parsed = 'root@bianbu:~# uname -a\nLinux riscv64\n'
    + 'ubuntu@ubuntu:~$ sudo dmesg\noutput\nPassword: hidden\n';
  h.get('b-command-nav').click();
  assert.equal(h.get('record-panel-inputs').hidden, false);
  assert.equal(h.get('command-nav-count').textContent, '2 条');
  const entries = h.get('d-command-nav').children;
  assert.equal(entries[0].children[1].children[0].textContent, 'uname -a');
  assert.equal(entries[1].children[1].children[0].textContent, 'sudo dmesg');
  const secondCommand = entries[1];
  entries[1].click();
  assert.equal(terminal.scrolledToLine, 2);
  assert.equal(h.get('d-command-nav').children[1], secondCommand);
  assert.equal(secondCommand.className, 'command-nav-item on');
  h.get('command-nav-prev').click();
  assert.equal(terminal.scrolledToLine, 0);
  assert.equal(secondCommand.className, 'command-nav-item');
  assert.equal(h.get('d-command-nav').children[0].className, 'command-nav-item on');
  const next = h.get('command-nav-next');
  h.get('b-command-nav').click();
  next.click(); // A click already queued before the panel was closed.
  assert.equal(terminal.scrolledToLine, 0);
  h.get('b-command-nav').click();
  assert.equal(h.get('command-nav-next'), next);
  next.click();
  assert.equal(terminal.scrolledToLine, 2);
  assert.equal(h.sends().length, 0);
});

test('shell semantic colors distinguish command tokens and preserve existing terminal colors', async () => {
  const h = await setup(); const terminal = h.select('A');
  const prompt = 'root@board:~# ';
  terminal.ansiCells = new Set(['0:' + prompt.length]);
  h.take('/api/session').resolve(readResponse('A',
    prompt + 'uname -a\r\nWARNING: kernel message\r\n' + prompt + 'dmesg\r\n'));
  await drain(); terminal.flush();
  const scheduled = h.timer(350); assert.ok(scheduled);
  h.fire(scheduled[0]);
  const foreground = terminal.decorations.filter(item => item.options.foregroundColor);
  const background = terminal.decorations.filter(item => item.options.backgroundColor);
  assert.equal(background.length, 0);
  assert.ok(foreground.length >= 6);
  const spans = row => foreground.filter(item => item.options.marker.line === row).map(item => item.options);
  assert.equal(spans(0)[1].x, prompt.length + 1, 'the ANSI-colored cell is skipped');
  assert.notEqual(spans(0)[1].foregroundColor, spans(0)[2].foregroundColor, 'command and option have different colors');
  assert.equal(spans(1)[0].width, 'WARNING'.length);
  assert.ok(terminal.parsed.includes(prompt + 'dmesg'), 'terminal bytes are unchanged');
  assert.equal(h.sends().length, 0);
});

test('shell colors in archive previews keep the text and the original selected line', async () => {
  const file = 'serial-20260921.log';
  const h = harness({hash:'#device=SN-B&log='+file+'&at=0'});
  h.take('/api/devices').resolve({devices:[{key:'B',label:'B',serial:'SN-B',alive:true}]});
  await drain();
  const text = '2026-09-21 12:34:56  root@board:~# printf --format "<test>" ordinary | cat';
  h.take('/api/log').resolve({file,lines:[{off:0,text}]});
  await drain();
  const row = h.get('archive-pages').children[0].children[0];
  assert.equal(row.textContent, text);
  assert.equal(row.getAttribute('aria-current'), 'true');
  assert.deepEqual(row.children.filter(el=>el.className?.startsWith('shell-token '))
    .map(el=>el.className.split(' ').at(-1)), ['shell-token-time', 'shell-token-prompt', 'shell-token-command',
    'shell-token-flag', 'shell-token-string', 'shell-token-operator', 'shell-token-command']);
});

test('queued command navigation and old buttons cannot change a replacement terminal', async () => {
  const h = await setup(); const old = h.select('A');
  h.take('/api/session').resolve(readResponse('A', 'root@board:~# uname -a\r\n'));
  await drain(); old.flush();
  h.get('b-command-nav').click();
  const oldButton = h.get('d-command-nav').children[0];
  const oldNext = h.get('command-nav-next');
  const [timerId, pending] = h.timer(350);
  const replacement = h.select('B');
  assert.equal(h.timers.has(timerId), false, 'disposing the view cancels navigation work');
  pending.fn(); // Simulate an already-dispatched browser timer after cancellation.
  oldButton.click();
  assert.equal(h.get('command-nav-count').textContent, '0 条');
  assert.notEqual(h.get('command-nav-next'), oldNext);
  assert.equal(h.get('command-nav-next').disabled, true);
  replacement.parsed = 'root@next:~# whoami\nroot\n';
  if (h.get('record-panel-inputs').hidden) h.get('b-command-nav').click();
  h.get('command-nav-next').click(); // The latest buffer is still empty in the panel.
  oldNext.click();
  assert.equal(replacement.scrolledToLine, undefined);
  assert.equal(replacement.selected, undefined);
  assert.equal(replacement.decorations?.length || 0, 0);
  assert.equal(h.sends().length, 0);
});

test('a cross-midnight boot opens directly from either date', async () => {
  const h = await setup(); h.select('A');
  h.take('/api/logs').resolve({ key: 'A', serial: 'SN-A', files: [
    { name: 'serial-20260921.log', kind: 'serial', date: '2026-09-21', size: 100 },
    { name: 'serial-20260920.log', kind: 'serial', date: '2026-09-20', size: 100 },
  ], boots: [
    { id: 'boot-3', number: 3, started: '2026-09-21 09:00:00', marker: 'U-Boot',
      dates: ['2026-09-21'], size: 30 },
    { id: 'boot-2', number: 2, started: '2026-09-20 23:59:00', marker: 'Boot ROM',
      dates: ['2026-09-20', '2026-09-21'], size: 80, cross_day: true },
    { id: 'boot-1', number: 1, started: '2026-09-20 10:00:00', marker: 'U-Boot',
      dates: ['2026-09-20'], size: 40 },
  ] });
  await drain();
  assert.deepEqual(h.get('d-logs').children.map(day => day.dataset.date), ['2026-09-21', '2026-09-20']);
  const latest = bootRows(archiveDay(h));
  assert.equal(latest.length, 2);
  assert.match(latest[1].textContent, /跨日延续/);
  const older = archiveDay(h, 1);
  assert.equal(older.open, false);
  assert.equal(older.children.length, 1, 'older dates render their entries on demand');
  const earlier = bootRows(expandDay(older));
  assert.deepEqual(earlier.map(row => row.children[0].textContent), ['启动 #2', '启动 #1']);
  earlier[0].click();
  assert.ok(h.take('/api/boot-log').url.includes('id=boot-2'));
});

test('boot comparison preserves archive selection and rejects a result for an earlier selection', async () => {
  const h = harness();
  const devices = [
    {key:'A', serial:'SN-A', label:'A', dev:'/mock/A', alive:true, bytes:0},
    {key:'B', serial:'SN-B', label:'B', dev:'/mock/B', alive:true, bytes:0},
    {key:'pending', label:'pending', dev:'/mock/pending', alive:true, bytes:0},
  ];
  h.take('/api/devices').resolve({devices});
  await drain();
  h.select('A');
  const dialog = h.get('boot-compare-dialog');
  const elements = node => [node, ...(node.children || []).flatMap(elements)];
  const item = id => elements(dialog).find(node => node.getAttribute?.('id') === id);
  const earlierRequests = new Set(h.requests);
  h.get('b-boot-compare').click();
  assert.equal(dialog.open, true);
  for (let index = 0; index < 2; index++) {
    h.take('/api/logs', req => !earlierRequests.has(req))
      .resolve({boots:[{id:'new', number:2}, {id:'old', number:1}]});
  }
  await drain();
  assert.equal(item('bc-left-boot').value, 'old');
  assert.equal(item('bc-right-boot').value, 'new');
  assert.equal(item('bc-left-device').children.length, 2);
  item('bc-run').click();
  const outdated = h.take('/api/boot-compare');
  const changedBoard = item('bc-right-device');
  changedBoard.value = 'B';
  changedBoard.emit('change', {type:'change', currentTarget:changedBoard});
  assert.equal(outdated.options.signal.aborted, true);
  h.take('/api/logs', req => req.url.includes('serial=SN-B')).resolve({boots:[{id:'other', number:3}]});
  outdated.resolve({counts:{added:0,removed:0,changed:1}, clues:[], rows:[{type:'replace', right:'outdated'}]});
  await drain();
  assert.equal(item('bc-results').hidden, true);
  assert.equal(item('bc-run').disabled, false);
  item('bc-run').click();
  const current = h.take('/api/boot-compare');
  const query = new URL(current.url, 'https://station.example.test').searchParams;
  assert.deepEqual([...query.values()], ['A','SN-A','old','B','SN-B','other']);
  current.resolve({counts:{added:0,removed:0,changed:1}, clues:[{line:3,text:'timeout <fixture>'}], rows:[
    {type:'replace', left_no:2, right_no:3, left:'old', right_spans:[{text:'<fixture>',changed:true}]},
  ]});
  await drain();
  assert.equal(item('bc-results').hidden, false);
  assert.match(item('bc-clues').textContent, /第 3 行.*timeout <fixture>/);
  const inline = elements(item('bc-diff')).find(node => node.className === 'bc-inline-add');
  assert.equal(inline.textContent, '<fixture>');
});

test('a terminal search miss opens an unfiltered archive search and retries after errors', async () => {
  const h = await setup(); h.select('A');
  h.get('terminal-search').value = 'panic'; h.get('terminal-search').emit('input');
  h.get('terminal-search-current').click();
  const first = h.take('/api/boot-search');
  const params = new URL(first.url, 'https://example.test').searchParams;
  assert.equal(params.get('q'), 'panic');
  for (const field of ['since', 'until', 'recent']) assert.equal(params.has(field), false);
  h.get('terminal-search-current').click();
  assert.equal(h.requests.some(r => !r.taken && r.url.startsWith('/api/boot-search')), false);
  first.resolve({error:'fixture error'}); await drain();
  h.get('terminal-search-current').click();
  h.take('/api/boot-search').resolve({results:[],more:false,total:0}); await drain();
  h.get('b-records-close').click();
  h.get('terminal-search-current').click();
  assert.equal(h.get('d-records').hidden, false);
});

test('all-boot search pages results and opens a complete read-only boot', async () => {
  const h = await setup(); h.select('A');
  h.get('terminal-search').value = 'panic'; h.get('terminal-search').emit('input');
  h.get('terminal-search-boots').click();
  const result = { id: 'boot-old', number: 4, started: '2026-09-20 10:00:00', line: 8,
    excerpt: 'kernel panic' };
  const first = h.take('/api/boot-search');
  const params = new URL(first.url, 'https://example.test').searchParams;
  assert.equal(params.has('since'), false);
  assert.equal(params.has('until'), false);
  assert.equal(params.get('recent'), '1');
  assert.equal(params.has('count'), false);
  const bounds = {since:'2026-09-20T10:00:00',until:'2026-09-21T10:00:00'};
  first.resolve({ results: Array(20).fill(result), more: true, bounds }); await drain();
  assert.equal(h.get('boot-search-matches').children.length, 20);
  assert.match(h.get('boot-search-summary').textContent, /正在统计总页数/);
  assert.equal(h.get('boot-search-since').value, bounds.since);
  assert.equal(h.get('boot-search-until').value, bounds.until);
  const count = h.take('/api/boot-search');
  const countParams = new URL(count.url, 'https://example.test').searchParams;
  assert.equal(countParams.get('count'), '1');
  assert.equal(countParams.get('until'), bounds.until);
  const firstMatch = h.get('boot-search-matches').children[0];
  count.resolve({total:21}); await drain();
  assert.equal(h.get('boot-search-matches').children[0], firstMatch, 'background count leaves visible matches intact');
  assert.match(h.get('boot-search-summary').textContent, /页码 1 \/ 2/);
  assert.equal(h.get('boot-search-results').hidden, false);
  assert.equal(h.get('d-records').hidden, false);
  h.get('boot-search-next').click();
  const page = h.take('/api/boot-search'); assert.ok(page.url.includes('offset=20'));
  page.resolve({ results: [result], more: false, total: 21 }); await drain();
  h.get('boot-search-matches').children[0].click();
  const read = h.take('/api/boot-log'); assert.ok(read.url.includes('id=boot-old'));
  read.resolve({ data: 'kernel panic\n', start_off: 0, off: 13, size: 13 }); await drain();
  h.terminals.at(-1).flush(); await drain();
  assert.equal(h.get('terminal-search').value, 'panic');
  assert.equal(h.get('terminal-search-status').textContent, '1 / 1');
  assert.equal(h.terminals.at(-1).selected.col, 7);
  assert.equal(h.get('d-in').disabled, true);
  assert.equal(h.sends().length, 0);
});

test('all-boot search jumps with the submitted time range and opens the exact matching row', async () => {
  const h = await setup(); h.select('A');
  const submit = {type:'submit', preventDefault() {}};
  const request = () => {
    const req = h.take('/api/boot-search');
    return [req, new URL(req.url, 'https://example.test').searchParams];
  };
  h.get('terminal-search').value = 'panic'; h.get('terminal-search').emit('input');
  h.get('terminal-search-boots').click();
  const [unfiltered] = request();
  unfiltered.resolve({results:[],more:false,total:0}); await drain();
  assert.equal(h.get('boot-search-results').hidden, false);
  h.get('boot-search-since').value = '2026-09-20T23:59';
  h.get('boot-search-since').emit('input');
  h.get('boot-search-until').value = '2026-09-21T00:01:59';
  h.get('boot-search-until').emit('input');
  h.get('boot-search-filter').emit('submit', submit);
  const [initial, filters] = request();
  assert.equal(filters.get('offset'), '0');
  assert.equal(filters.get('since'), '2026-09-20T23:59');
  assert.equal(filters.get('until'), '2026-09-21T00:01:59');
  assert.equal(filters.has('count'), false);
  const file = 'serial-20260921.log';
  initial.resolve({results:Array(20).fill({excerpt:'early',file,file_off:100}),
    anchor:{file,file_off:110}, more:true}); await drain();
  const [count, countParams] = request();
  assert.equal(countParams.get('count'), '1');
  assert.equal(countParams.get('anchor_file'), file);
  h.get('boot-search-until').value = '';
  h.get('boot-search-until').emit('input');
  h.get('boot-search-page').value = '3';
  h.get('boot-search-page').emit('input');
  h.get('boot-search-pager').emit('submit', submit);
  const [jump, params] = request();
  assert.equal(params.get('offset'), '40');
  assert.equal(params.get('until'), filters.get('until'));
  assert.equal(params.has('count'), false);
  assert.equal(params.get('anchor_off'), '110');
  const boot = {id:'cross-day', number:1, started:'2026-09-20 23:50:00', dates:['2026-09-20','2026-09-21']};
  jump.resolve({ results: [{...boot, date:'2026-09-21', at:'2026-09-21 00:01:00', line:68, file,
    file_off:65, excerpt:'2026-09-21 00:01:00  PANIC example'}], more:true }); await drain();
  count.resolve({total:59}); await drain();
  assert.match(h.get('boot-search-summary').textContent, /页码 3 \/ 3/);
  assert.equal(h.get('boot-search-page').value, '3');
  assert.equal(h.get('boot-search-page').getAttribute('max'), '3');
  const result = h.get('boot-search-matches').children[0];
  assert.equal(result.textContent, 'PANIC example');
  assert.equal(result.children[0].children[0].className, 'shell-search-hit');
  assert.equal(result.children[0].children[0].textContent, 'PANIC');
  result.click();
  const log = h.take('/api/boot-log');
  const anchor = new URL(log.url, 'https://example.test').searchParams;
  assert.equal(anchor.get('id'), 'cross-day');
  assert.equal(anchor.get('file'), file);
  assert.equal(anchor.get('off'), '65');
  log.resolve({file,lines:[{file,off:65,text:'panic at target'}],next:{file,off:80}}); await drain();
  const line = h.get('archive-pages').children[0].children[0];
  assert.equal(line.getAttribute('aria-current'), 'true');
  assert.equal(line.children.find(child => child.className === 'shell-search-hit')?.textContent, 'panic');
  h.get('archive-later').click();
  h.take('/api/boot-log').resolve({file,lines:[{file,off:80,text:'next PANIC'}]}); await drain();
  const later = h.get('archive-pages').children[1].children[0];
  assert.equal(later.children.find(child => child.className === 'shell-search-hit')?.textContent, 'PANIC');
  h.requests.filter(r=>r.url.startsWith('/api/logs?')).at(-1).resolve({files:[
    {name:'serial-20260920.log',date:'2026-09-20',size:100},{name:file,date:'2026-09-21',size:100}],boots:[boot]});
  await drain();
  assert.equal(archiveDay(h).dataset.date, '2026-09-21');
  assert.equal(archiveDay(h).children[0].getAttribute('aria-current'), 'true');
  assert.equal(bootRows(archiveDay(h))[0].getAttribute('aria-current'), 'true');
  assert.equal(archiveDay(h,1).children[0].getAttribute('aria-current'), null);
  assert.equal(bootRows(expandDay(archiveDay(h,1)))[0].getAttribute('aria-current'), null);
  h.get('boot-search-reset-time').click();
  const [, reset] = request();
  assert.equal(reset.get('offset'), '0');
  assert.equal(reset.has('since'), false);
  assert.equal(reset.has('until'), false);
  assert.equal(reset.has('recent'), false);
});

test('record sidebar responds to pointer drag and keyboard and saves its width', async () => {
  const storage = new Map(), h = await setup({storage});
  const resize = h.get('records-resize'), layout = h.get('console-layout');
  layout.clientWidth = 1000;
  h.get('d-records').offsetWidth = 400;
  layout.style.setProperty = (name, value) => { layout.style[name] = value; };
  resize.setPointerCapture = pointerId => assert.equal(pointerId, 7);
  resize.emit('pointerdown', {button:0,pointerId:7,clientX:600,preventDefault() {}});
  h.document.emit('pointermove', {pointerId:8,clientX:540});
  assert.equal(layout.style['--records-width'], undefined);
  h.document.emit('pointermove', {pointerId:7,clientX:540});
  assert.equal(layout.style['--records-width'], '460px');
  h.document.emit('pointerup', {type:'pointerup',pointerId:7});
  assert.equal(storage.get('decklab-records-width'), '460');
  resize.emit('keydown', {key:'End',preventDefault() {}});
  assert.equal(resize.getAttribute('aria-valuenow'), '740');
  assert.equal(storage.get('decklab-records-width'), '740');
});

test('cancelling a sidebar resize preserves the saved width and ignores the abandoned pointer', async () => {
  const storage = new Map([['decklab-records-width', '420']]);
  const h = await setup({storage}), separator = h.get('records-resize'), layout = h.get('console-layout');
  assert.equal(layout.style['--records-width'], '420px');
  layout.clientWidth = 1100;
  h.get('d-records').offsetWidth = 420;
  separator.setPointerCapture = () => {};
  separator.emit('pointerdown', {button:0, pointerId:2, clientX:600, preventDefault() {}});
  h.document.emit('pointermove', {pointerId:2, clientX:530});
  h.document.emit('pointercancel', {type:'pointercancel', pointerId:2});
  h.document.emit('pointermove', {pointerId:2, clientX:510});
  h.document.emit('pointerup', {type:'pointerup', pointerId:2});
  assert.equal(layout.style['--records-width'], '490px');
  assert.equal(storage.get('decklab-records-width'), '420');
  assert.equal(separator.classList.contains('dragging'), false);
});

test('detached archive controls cannot change another board selection', async () => {
  const h = await setup(); h.select('A');
  const logs = key => ({ key, files: [
    { name: 'serial-20261012.log', date: '2026-10-12', size: 100 },
  ], boots: [{ id: key + '-boot', number: 1, started: '2026-10-12 10:00:00',
    dates: ['2026-10-12'], size: 100 }] });
  h.take('/api/logs').resolve(logs('A')); await drain();
  const oldShow = bootRows(archiveDay(h))[0];
  h.select('B'); h.take('/api/logs').resolve(logs('B')); await drain();
  oldShow.click();
  assert.ok(!h.requests.some(request => request.url.startsWith('/api/boot-log')));
  bootRows(archiveDay(h))[0].click();
  assert.ok(h.take('/api/boot-log').url.includes('id=B-boot'));
});

test('superseded boot-search result buttons cannot open old archives', async () => {
  const h = await setup(); h.select('A');
  h.get('terminal-search').value = 'old'; h.get('terminal-search').emit('input');
  h.get('terminal-search-boots').click();
  h.take('/api/boot-search').resolve({ results: [{ id: 'old', number: 1, excerpt: 'old' }] });
  await drain(); const oldButton = h.get('boot-search-matches').children[0];
  h.get('terminal-search').value = 'new'; h.get('terminal-search').emit('input'); h.get('terminal-search-boots').click();
  h.take('/api/boot-search').resolve({ results: [] }); await drain();
  oldButton.click();
  assert.equal(h.requests.filter(r => r.url.startsWith('/api/boot-log')).length, 0);
  assert.equal(h.get('terminal-search').value, 'new');
});

test('late all-boot search responses cannot replace a newer search or device', async () => {
  const h = await setup(); h.select('A');
  h.get('terminal-search').value = 'old'; h.get('terminal-search').emit('input');
  h.get('terminal-search-boots').click(); const old = h.take('/api/boot-search');
  h.get('terminal-search').value = 'new'; h.get('terminal-search').emit('input'); h.get('terminal-search-boots').click();
  h.take('/api/boot-search').resolve({ results: [], more: false }); await drain();
  old.resolve({ results: [{ id: 'old', excerpt: 'old' }], more: false }); await drain();
  assert.equal(h.get('boot-search-matches').children.length, 0);
  h.get('terminal-search-boots').click(); const pending = h.take('/api/boot-search');
  h.select('B'); pending.resolve({ results: [{ id: 'wrong' }], more: false }); await drain();
  assert.equal(h.get('boot-search-results').hidden, true);
  assert.equal(h.get('boot-search-matches').children.length, 0);
});

test('board command chips remain usable after switching sessions without a prompt', async () => {
  const h = await setup(); h.select('A');
  h.take('/api/commands').resolve({ key: 'A', commands: [{ command: 'uname -a' }] }); await drain();
  const chip = h.get('d-commands').children[0];
  h.take('/api/sessions').resolve({ key: 'A', sessions: [
    { sid: 'serial', kind: 'serial' }, { sid: 'ssh1', kind: 'ssh' },
  ] }); await drain(); chooseSSH(h);
  assert.equal(h.terminals.at(-1).parsed, '');
  chip.click();
  assert.equal(h.get('d-in').value, 'uname -a');
  assert.equal(h.sends().length, 0);
  h.select('B'); h.get('d-in').value = '';
  chip.click(); assert.equal(h.get('d-in').value, '');
});

test('command chips respect the current read-only agent session after a tab switch', async () => {
  const h = await setup(); h.select('A');
  h.take('/api/commands').resolve({ key: 'A', commands: [{ command: 'uname -a' }] }); await drain();
  const chip = h.get('d-commands').children[0];
  h.take('/api/sessions').resolve({ key: 'A', sessions: [
    { sid: 'serial', kind: 'serial' }, { sid: 'ssh1', kind: 'ssh', actor: 'agent' },
  ] }); await drain();
  h.get('d-tabs').children.find(button => button.textContent.includes('只读')).click();
  chip.click();
  assert.equal(h.get('d-in').value, '');
  assert.ok(h.get('d-status').textContent.includes('只读'));
  assert.equal(h.sends().length, 0);
});

test('common commands fill the input without executing on click', async () => {
  const h = await setup(); h.select('A');
  h.take('/api/commands').resolve({ key: 'A', commands: [
    { command: 'journalctl -b', use_count: 4 },
  ] });
  await drain();
  h.get('d-commands').children[0].click();
  assert.equal(h.get('d-in').value, 'journalctl -b');
  assert.equal(h.sends().length, 0);
});

test('SSH sessions and key events have independent bounded pages', async () => {
  const h = await setup(); h.select('A');
  const sessions = Array.from({ length: 10 }, (_, i) => ({ sid: 'ssh' + i, actor: 'agent',
    status: 'completed', title: 'command ' + i, started: i + 1, exit_code: 0 }));
  const events = Array.from({ length: 10 }, (_, i) => ({ id: i, actor: 'service',
    action: 'identified', detail: 'usb-' + i, ts: i + 1 }));
  h.take('/api/activity').resolve({ sessions, session_total: 25, events, event_total: 12 });
  await drain();
  assert.equal(h.get('d-activity').children.length, 10);
  assert.equal(h.get('d-events').children.length, 10);
  assert.equal(h.get('d-events').children[0].children[0].children[0].textContent, '识别完成');
  assert.ok(h.get('d-activity').children[0].textContent.includes('已完成 · 退出码 0'));
  assert.ok(h.get('activity-page').textContent.includes('25 条'));
  assert.ok(h.get('event-page').textContent.includes('12 条'));

  h.get('activity-next').click();
  const sessionPage = h.take('/api/activity');
  assert.equal(h.get('activity-page').textContent, '第 1 / 3 页 · 25 条');
  assert.ok(h.get('activity-next').disabled && h.get('event-next').disabled);
  assert.ok(sessionPage.url.includes('session_offset=10'));
  assert.ok(sessionPage.url.includes('event_offset=0'));
  sessionPage.resolve({ sessions: sessions.slice(0, 3), session_total: 13,
    events, event_total: 12 });
  await drain();

  h.get('event-next').click();
  const eventPage = h.take('/api/activity');
  assert.ok(eventPage.url.includes('session_offset=10'));
  assert.ok(eventPage.url.includes('event_offset=10'));
  eventPage.resolve({ sessions: sessions.slice(0, 3), session_total: 13,
    events: events.slice(0, 2), event_total: 12 });
  await drain();
  assert.equal(h.get('d-events').children.length, 2);
});

test('ADB history selects USB sessions from the first page', async () => {
  const h = await setup(); h.select('A');
  h.take('/api/activity').resolve({sessions:[],events:[]}); await drain();
  const filter = h.get('activity-kind');
  filter.value = 'adb'; filter.emit('change');
  const request = h.take('/api/activity');
  assert.ok(request.url.includes('session_kind=adb'));
  assert.ok(request.url.includes('session_offset=0'));
  request.resolve({sessions:[{sid:'adb-1',title:'USB ADB',ip:'USB',status:'closed'}],events:[]});
  await drain();
  assert.ok(h.get('d-activity').textContent.includes('ADB · USB'));
  assert.ok(!h.get('d-activity').textContent.includes('SSH'));
});

test('earlier history pages and their archive replies cannot replace a later filter or selected board', async () => {
  const h = await setup(); h.select('A');
  const row = {sid:'ssh-old', started:1, status:'closed', title:'old SSH'};
  h.take('/api/logs').resolve({files:[]});
  h.take('/api/activity').resolve({sessions:[row], events:[]}); await drain();
  h.get('d-activity').children[0].children.at(-1).click();
  const oldFiles = h.take('/api/logs');
  const filter = h.get('activity-kind');
  filter.value = 'ssh'; filter.emit('change');
  const oldPage = h.take('/api/activity');
  filter.value = 'adb'; filter.emit('change');
  const newPage = h.take('/api/activity');
  assert.equal(oldPage.options.signal.aborted, true);
  newPage.resolve({sessions:[{sid:'adb2', title:'new selection', started:2, status:'closed'}]}); await drain();
  oldPage.resolve({sessions:[row]});
  oldFiles.resolve({files:[{name:'ssh-ssh-old-20260921.log'}]}); await drain();
  assert.ok(h.get('d-activity').textContent.includes('new selection'));
  assert.ok(!h.get('d-tabs').textContent.includes('SSH 记录'));
  h.get('d-activity').children[0].children.at(-1).click();
  const adbFiles = h.take('/api/logs');
  h.select('B');
  const nextBoard = h.take('/api/activity', r => r.url.includes('key=B'));
  assert.ok(nextBoard.url.includes('session_kind=adb') && nextBoard.url.includes('session_offset=0'));
  adbFiles.resolve({files:[{name:'adb-adb2-20260921.log'}]});
  nextBoard.resolve({error:'rejected'}); await drain();
  assert.ok(h.get('d-activity').textContent.includes('rejected') && h.get('d-events').textContent.includes('rejected'));
  assert.ok(h.get('activity-pager').hidden && h.get('event-pager').hidden);
  assert.equal(h.requests.filter(r => r.url.startsWith('/api/log?')).length,0);
});

test('same-connection history refresh preserves the day chooser, replacement hardware invalidates its action', async () => {
  const h = await sshCredentialFixture();
  const row = {sid:'ssh-days',started:1,status:'closed'};
  h.take('/api/logs').resolve({files:[]});
  const page = h.take('/api/activity');
  assert.equal(new URL(page.url, 'https://example.test').searchParams.get('connection_id'), 'connection-A');
  page.resolve({sessions:[row]}); await drain();
  h.get('d-activity').children[0].children.at(-1).click();
  const archive = h.take('/api/logs');
  assert.equal(new URL(archive.url, 'https://example.test').searchParams.get('connection_id'), 'connection-A');
  for (const [index, connection] of ['connection-A', 'replacement-A'].entries()) {
    h.intervals.find(interval => interval.delay === 3000).fn();
    h.take('/api/devices').resolve({devices:sshBoards(connection)}); await drain();
    if (index === 0) {
      h.take('/api/activity').resolve({sessions:[row]}); await drain();
      archive.resolve({files:['20260920','20260921'].map(d => ({name:'ssh-ssh-days-' + d + '.log'}))});
      await drain();
      assert.ok(h.get('d-activity').textContent.includes('2026-09-21'));
    } else {
      const date = h.get('d-activity').children[0].children[0].children.at(-1).children[0];
      date.click(); await drain();
      assert.equal(h.requests.filter(r => r.url.startsWith('/api/log?')).length, 0);
      h.take('/api/activity').resolve({sessions:[]}); await drain();
      assert.ok(h.get('d-activity').textContent.includes('尚无终端会话记录'));
    }
  }
});

test('completed SSH transcript opens in a read-only terminal tab', async () => {
  const h = await setup(); h.select('A');
  h.take('/api/logs').resolve({ key: 'A', serial: 'SN-A', files: [] });
  h.take('/api/activity').resolve({ sessions: [{ sid: 'ssh-done', actor: 'claude-code',
    status: 'completed', title: 'uname -a', started: 1, exit_code: 0 }], events: [] });
  await drain();
  h.get('d-activity').children[0].children.at(-1).click();
  h.take('/api/logs').resolve({ key: 'A', serial: 'SN-A', files: [
    { name: 'ssh-ssh-done-20260920.log', kind: 'ssh', size: 10 },
  ] });
  await drain();
  const terminal = h.terminals.at(-1);
  h.take('/api/log').resolve({ data_b64: Buffer.from('ssh output').toString('base64'),
    data: 'ssh output', start_off: 0, off: 10, size: 10, more: false });
  await drain(); terminal.flush(); terminal.data('must not be sent'); await drain();
  assert.equal(terminal.parsed, 'ssh output');
  assert.equal(h.sends().length, 0);
  assert.ok(h.get('d-tabs').children.some(child => child.textContent.includes('SSH 记录 · claude-code')));
  assert.equal(h.get('b-takeover').hidden, true);
});

test('multi-day SSH transcript opens the selected day for the exact session', async () => {
  const h = await setup(); h.select('A');
  h.take('/api/logs').resolve({files: []});
  h.take('/api/activity').resolve({sessions: [{sid: 's1', started: 1, status: 'closed'}], events: []});
  await drain();
  const row = h.get('d-activity').children[0];
  assert.ok(!row.textContent.includes('退出码'));
  row.children.at(-1).click();
  h.take('/api/logs').resolve({files: ['ssh-s1-20260919.log', 'ssh-s1-other-20260919.log',
    'ssh-s1-20260920.log'].map(name => ({name}))});
  await drain();
  const dates = row.children[0].children.at(-1).children;
  assert.deepEqual(dates.map(button => button.textContent), ['2026-09-20', '2026-09-19']);
  dates[1].click();
  assert.ok(h.take('/api/log').url.includes('file=ssh-s1-20260919.log'));
});

test('agent SSH activity opens read-only without input or resize writes', async () => {
  const h = await setup(); h.select('A');
  h.take('/api/activity').resolve({ next_offset: 1, sessions: [{ sid: 'sshabc', actor: 'claude-code',
    status: 'active', title: 'uname -a', started: 1, exit_code: null }] });
  await drain();
  h.get('d-activity').children[0].children.at(-1).click();
  const terminal = h.terminals.at(-1);
  terminal.data('must not be sent');
  h.take('/api/session', r => r.url.includes('sid=sshabc')).resolve(readResponse('A', '\x1b[6n', 4, 'sshabc'));
  await drain(); terminal.flush(); await drain();
  assert.equal(h.sends().length, 0);
  assert.equal(h.requests.filter(r => r.url === '/api/session-resize').length, 0);
  assert.equal(h.get('b-takeover').hidden, false);
  h.get('b-takeover').click();
  const takeover = h.take('/api/session-takeover');
  assert.deepEqual(takeover.body, { key: 'A', sid: 'sshabc' });
  assert.equal(h.get('b-takeover').disabled, true);
  h.get('b-takeover').click();
  assert.equal(h.requests.filter(request => request.url === '/api/session-takeover').length, 1);
  takeover.resolve({ ok: true, sid: 'sshabc' }); await drain();
  assert.equal(h.get('b-takeover').hidden, true);
  terminal.data('human intervention\r'); await drain();
  assert.equal(h.sends().at(-1).body.data, 'human intervention\r');
});

test('switching to the compact layout preserves a tap before the media change event', async () => {
  const listeners = [];
  const compactMedia = {matches:false, addEventListener(type, fn) {
    if (type === 'change') listeners.push(fn);
  }};
  const h = await setup({compactMedia});
  h.select('A');
  const board = h.get('b-compact-board'), pane = h.get('b-device-pane');
  const notify = () => listeners.forEach(fn => fn(compactMedia));

  compactMedia.matches = true;
  board.click();
  assert.equal(board.getAttribute('aria-expanded'), 'true');
  notify();
  assert.equal(board.getAttribute('aria-expanded'), 'true');
  compactMedia.matches = false;
  notify();
  assert.equal(board.getAttribute('aria-expanded'), 'false');

  compactMedia.matches = true;
  pane.click();
  notify();
  assert.equal(pane.getAttribute('aria-expanded'), 'true');
  compactMedia.matches = false;
  notify();
  compactMedia.matches = true;
  notify();
  assert.equal(pane.getAttribute('aria-expanded'), 'false');
});

test('workspace focus and layout follow device selection while preserving the original search field and saved pane width policy', async () => {
  const storage = new Map([['decklab-pane-collapsed','1']]);
  const h = harness({storage});
  h.take('/api/devices').resolve({devices:['A','B'].map(key => ({
    key, label:key, dev:'/mock/' + key, alive:true, bytes:0, probes:0, info:{hostname:'fixture-' + key},
  }))});
  await drain();
  const input = h.get('terminal-search'), pane = h.get('b-device-pane');
  let focused = 0, selected = 0;
  input.focus = () => focused++; input.select = () => selected++;
  const find = () => h.document.emit('keydown',{key:'F',metaKey:true,preventDefault() {}});
  find();
  assert.equal(focused,0);
  const terminal = h.select('A');
  assert.equal(pane.getAttribute('aria-expanded'),'false');
  pane.click();
  assert.equal(storage.get('decklab-pane-collapsed'),'0');
  assert.equal(pane.getAttribute('aria-expanded'),'true');
  assert.equal(pane.getAttribute('aria-label'),'收起设备列表');
  assert.equal(h.get('b-device-pane'), pane);
  assert.equal(h.get('device-pane-icon').getAttribute('href'),'/static/icons.svg#i-layout-sidebar-left-collapse');
  h.get('b-info').click();
  assert.equal(h.get('detail').classList.contains('info-open'), true);
  find();
  assert.equal(focused,1); assert.equal(selected,1);
  h.get('b-expand').click();
  assert.ok(h.document.body.classList.contains('terminal-max'));
  assert.equal(h.get('b-expand').getAttribute('aria-pressed'),'true');
  assert.equal(h.terminals.at(-1),terminal);
  assert.equal(h.get('terminal-search'),input);
  let directoryFocused = 0;
  h.get('device-search').focus = () => directoryFocused++;
  h.get('b-home').click();
  assert.equal(directoryFocused,1);
  assert.equal(h.document.body.classList.contains('terminal-max'),false);
  assert.equal(h.get('b-expand').getAttribute('aria-pressed'),'false');
  find(); assert.equal(focused,1);
  h.select('B');
  assert.equal(h.get('b-info').getAttribute('aria-expanded'),'false');
  h.get('b-close').click();
  assert.equal(directoryFocused,2);
  assert.equal(h.get('detail').hidden,true);
  assert.equal(h.get('b-device-pane'),pane);
});

test('terminal search selects matches and wraps in both directions', async () => {
  const h = await setup(); const terminal = h.select('A');
  h.take('/api/session').resolve(readResponse('A', 'alpha root\nbeta\nroot gamma'));
  await drain(); terminal.flush();
  h.get('terminal-search').value = 'root'; h.get('terminal-search').emit('input');
  h.get('terminal-search-next').click();
  assert.deepEqual(terminal.selected, { col: 6, row: 0, length: 4 });
  assert.equal(h.get('terminal-search-status').textContent, '1 / 2');
  h.get('terminal-search-next').click();
  assert.deepEqual(terminal.selected, { col: 0, row: 2, length: 4 });
  h.get('terminal-search-next').click();
  assert.deepEqual(terminal.selected, { col: 6, row: 0, length: 4 });
  h.get('terminal-search-prev').click();
  assert.deepEqual(terminal.selected, { col: 0, row: 2, length: 4 });
  h.get('terminal-search').value = ' root'; h.get('terminal-search').emit('input');
  h.get('terminal-search-next').click();
  assert.deepEqual(terminal.selected, { col: 5, row: 0, length: 5 });
  assert.equal(h.get('terminal-search-status').textContent, '1 / 1');
  h.get('terminal-search').emit('keydown', { type:'keydown', key: 'Escape', preventDefault() {} });
  assert.equal(h.get('terminal-search').value, '');
  assert.equal(h.get('terminal-search-status').textContent, '');
  assert.equal(terminal.selected, undefined);
  assert.equal(terminal.options.theme.selectionBackground, '#E6B45D');
});

test('automatic serial resize waits for idle prompt, cancels on typing and uses backend arbitration', async () => {
  const h = await setup(); const terminal = h.select('A');
  assert.equal(h.timer(400), undefined);
  h.take('/api/session').resolve(readResponse('A', 'root@ubuntu:~# '));
  await drain(); terminal.flush();
  assert.ok(h.timer(400));
  terminal.data('u');
  assert.equal(h.timer(400), undefined, 'typing must cancel queued setup');
  const h2 = harness();
  h2.take('/api/devices').resolve({devices: sshBoards()});
  await drain();
  const t2 = h2.select('A');
  h2.take('/api/session').resolve(readResponse('A', 'root@ubuntu:~# '));
  await drain(); t2.flush();
  h2.fire(h2.timer(400)[0]);
  const request = h2.take('/api/session-resize');
  assert.equal(request.body.automatic, true);
  assert.deepEqual([request.body.key, request.body.serial, request.body.connection_id, request.body.sid],
    ['A', 'SN-A', 'connection-A', 'serial']);
  assert.ok(request.options.headers.get('X-DeckLab-Client-Id'));
  request.resolve({ok: true, skipped: true, geometry: {cols: 100, rows: 30}});
  await drain();
  assert.equal(t2.cols, 100); assert.equal(t2.rows, 30, 'viewers follow the shared board size');
});

test('BusyBox ash directory prompts permit automatic and manual serial size synchronization', async () => {
  for (const prompt of ['~ # ', '/ # ', '/etc # ', '~/work $ ']) {
    const h = await setup(); const terminal = h.select('A');
    h.take('/api/session').resolve(readResponse('A', prompt));
    await drain(); terminal.flush();
    assert.ok(h.timer(400), 'schedule idle ash prompt: ' + prompt);
    h.fire(h.timer(400)[0]);
    const request = h.take('/api/session-resize');
    assert.equal(request.body.automatic, true);
    assert.equal(request.body.observed_off, prompt.length);
    assert.equal(request.body.cols, 140); assert.equal(request.body.rows, 42);
    request.resolve({ok: true, pending: true}); await drain();
    assert.equal(h.sends().length, 0, 'the collector owns shell setup writes');
  }
  const h = await setup(); const terminal = h.select('A');
  h.take('/api/session').resolve(readResponse('A', '~ # '));
  await drain(); terminal.flush(); h.get('b-serial-size').click();
  assert.equal(h.take('/api/session-resize').body.automatic, false);
});

test('ash resize detection rejects typed input and unrelated prompts and guards stale views', async () => {
  for (const output of ['~ # 111111', '/bin/ash: 111111: not found', '=> ', 'U-Boot# ',
    'login: ', 'Password: ', '# ', 'progress 50% #', '>>> ']) {
    const h = await setup(); const terminal = h.select('A');
    h.take('/api/session').resolve(readResponse('A', output));
    await drain(); terminal.flush(); h.get('b-serial-size').click();
    assert.equal(h.timer(400), undefined, 'do not schedule setup for: ' + output);
    assert.equal(h.requests.filter(r => r.url === '/api/session-resize').length, 0);
  }
  const h = await setup(); const terminal = h.select('A');
  h.take('/api/session').resolve(readResponse('A', '~ # '));
  await drain(); terminal.flush();
  terminal.data('1');
  assert.equal(h.timer(400), undefined, 'typing into ash cancels pending setup');
  h.get('b-serial-size').click();
  assert.equal(h.requests.filter(r => r.url === '/api/session-resize').length, 0);
  const h2 = await setup(); const t2 = h2.select('A');
  h2.take('/api/session').resolve(readResponse('A', '~ # '));
  await drain(); t2.flush();
  const staleSetup = h2.timer(400)[1].fn;
  h2.select('B'); staleSetup();
  assert.equal(h2.requests.filter(r => r.url === '/api/session-resize').length, 0);
});

test('serial size mode restriction is explicit and does not retry at the same output offset', async () => {
  const h = await setup(); const terminal = h.select('A');
  h.take('/api/session').resolve(readResponse('A', '~ # '));
  await drain(); terminal.flush();
  assert.ok(h.timer(400));
  h.get('b-serial-size').click();
  h.take('/api/session-resize').resolve({ok: false, code: 'terminal-mode-disabled',
    error: '当前探测模式未启用 Linux 终端尺寸同步'}, 409);
  await drain();
  assert.match(h.get('d-size-status').textContent, /当前探测模式未启用 Linux 终端尺寸同步/);
  assert.doesNotMatch(h.get('d-size-status').textContent, /等待空闲|等待新的空闲/);
  h.fire(h.timer(400)[0]); await drain();
  assert.equal(h.requests.filter(r => r.url === '/api/session-resize').length, 1,
    'the queued automatic attempt cannot retry the same rejected resize');
  assert.equal(h.sends().length, 0);
});

test('serial size sync requires an idle prompt and shared output updates every viewer', async () => {
  const h = await setup(); const terminal = h.select('A');
  h.get('b-serial-size').click();
  assert.equal(h.sends().length, 0, 'do not inject commands into unknown programs');
  h.take('/api/session').resolve(readResponse('A', 'root@ubuntu:~# '));
  await drain(); terminal.flush();
  h.get('b-serial-size').click();
  const resize = h.take('/api/session-resize');
  assert.equal(resize.body.cols, 140); assert.equal(resize.body.rows, 42);
  assert.equal(resize.body.automatic, false);
  assert.equal(resize.body.observed_off, 15);
  resize.resolve({ok: true, pending: true}); await drain();
  terminal.write('\x1b[8;42;140t'); terminal.flush();
  assert.equal(terminal.cols, 140);
  assert.equal(terminal.rows, 42);
  assert.equal(terminal.options.fontSize, 14.5);
  h.get('b-redraw').click();
  h.take('/api/session').resolve(readResponse('A', 'root@ubuntu:~# \x1b[8;42;140t'));
  await drain(); terminal.flush();
  assert.equal(terminal.cols, 140, 'shared resize marker survives replay');
  assert.equal(h.sends().length, 0, 'replay must not type shell commands');
  h.fire(h.timer(10)[0]);
  h.take('/api/session').resolve(readResponse('A', '\x1b[2J', 200));
  await drain(); terminal.flush();
  assert.equal(terminal.cols, 140, 'clear does not change board dimensions');
  assert.equal(terminal.rows, 42);
  h.fire(h.timer(10)[0]);
  h.take('/api/session').resolve(readResponse('A', 'Linux version 6.18.0\r\n', 300));
  await drain(); terminal.flush();
  assert.equal(terminal.cols, 140, 'a new kernel boot discards shell size synchronization');
});

test('APT preserves arrow input and refuses shell commands while installing', async () => {
  const h = await setup(); const terminal = h.select('A');
  h.take('/api/session').resolve(readResponse('A', '\x1b7\x1b[0;23r\x1b8\x1b[1A'));
  await drain(); terminal.flush();
  assert.equal(terminal.key({type: 'keydown', key: 'ArrowUp'}), true);
  assert.equal(terminal.key({type: 'keydown', key: 'ArrowDown'}), true);
  h.get('b-serial-size').click(); assert.equal(h.sends().length, 0, 'do not resize during APT');
  terminal.data('\x1b[A');
  assert.equal(h.sends()[0].body.data, '\x1b[A', 'preserve normal terminal passthrough');
});

test('early serial fills the available width and redraw replays from zero', async () => {
  const h = await setup(); const terminal = h.select('A');
  assert.equal(terminal.cols, 140);
  assert.equal(terminal.rows, 42, 'height should still follow the available terminal area');
  const firstRead = h.requests.filter(r => r.url.startsWith('/api/session?')).at(-1);
  h.fire(h.timer(450)[0]);
  assert.match(h.get('d-loading-status').textContent, /正在读取终端/);
  h.get('b-redraw').click();
  assert.equal(h.get('d-loading-status').textContent, '');
  assert.equal(firstRead.options.signal.aborted, true);
  assert.equal(terminal.wasReset, true);
  assert.equal(terminal.wasCleared, true);
  const reads = h.requests.filter(r => r.url.startsWith('/api/session?'));
  assert.equal(reads.length, 2);
  assert.ok(reads.at(-1).url.includes('off=0'));
  h.fire(h.timer(450)[0]);
  reads.at(-1).resolve(readResponse('A', '\x1b[2J\x1b[HGRUB menu'));
  await drain(); terminal.flush();
  assert.equal(h.get('d-loading-status').textContent, '');
  assert.equal(h.get('d-status').textContent, '');
  assert.ok(terminal.refreshes > 0, 'full-screen control output should force a complete repaint');
  // A late response from the pre-redraw read must remain harmless.
  firstRead.resolve(readResponse('A', 'stale', 5)); await drain(); terminal.flush();
  assert.ok(!terminal.parsed.includes('stale'));
});

test('live serial learns an EDK2 80x50 screen before parsing its cursor positions', async () => {
  const h = await setup(); const terminal = h.select('A');
  assert.equal(terminal.options.fontSize, 14.5);
  assert.equal(terminal.rows, 42);
  h.take('/api/session').resolve(readResponse('A',
    '\x1b[47m\x1b[05;58HDevice Path\x1b[50;27H<Enter>=Select'));
  await drain();
  assert.equal(terminal.cols, 80);
  assert.equal(terminal.rows, 50, 'EDK2 row 50 must not be clamped into the visible browser height');
  h.get('b-expand').click();
  assert.equal(h.get('terminal-expand-icon').getAttribute('href'), '/static/icons.svg#i-arrows-minimize');
  const expanded = h.timer(0); assert.ok(expanded); h.fire(expanded[0]);
  assert.ok(terminal.options.fontSize <= 10, 'maximized firmware screen should fit more rows');
  h.get('b-expand').click();
  assert.equal(h.get('terminal-expand-icon').getAttribute('href'), '/static/icons.svg#i-expand');
  const restored = h.timer(0); assert.ok(restored); h.fire(restored[0]);
  assert.ok(terminal.options.fontSize <= 14.5);
  terminal.flush(); await drain();
  assert.ok(terminal.refreshes > 0);
});

test('full clear lets GRUB leave the previous EDK2 50-row screen', async () => {
  const h = await setup(); const terminal = h.select('A');
  const first = h.take('/api/session');
  first.resolve(readResponse('A', '\x1b[2J\x1b[50;27HEDK2', 18));
  await drain();
  assert.equal(terminal.rows, 50);
  terminal.flush(); await drain();
  const poll = h.timer(10); assert.ok(poll); h.fire(poll[0]);
  h.take('/api/session').resolve(readResponse('A',
    '\x1b[0m\x1b[37m\x1b[40m\x1b[2J\x1b[01;01H\x1b[?25l', 54));
  await drain();
  assert.equal(terminal.rows, 24, 'a new lower screen must discard EDK2 logical height');
  terminal.flush(); await drain();
  assert.ok(terminal.refreshes > 0);
});

test('serial replay queues geometry changes until prior bytes have parsed', async () => {
  const h = await setup({sse: true}); const terminal = h.select('A'); const stream = h.streams.at(-1);
  const first = readResponse('A', 'first packet\r\n', 14);
  first.terminal_initial_geometry = first.terminal_geometry = {cols: 80, rows: 24};
  stream.emit(first);
  const second = readResponse('A', '\x1b[8;54;200tsecond packet\r\n', 50);
  second.terminal_initial_geometry = {cols: 80, rows: 24};
  second.terminal_geometry = {cols: 200, rows: 54};
  stream.emit(second);
  assert.equal(terminal.cols, 80, 'later frames must not resize an unparsed earlier frame');
  assert.equal(terminal.rows, 24);
  terminal.flush();
  assert.equal(terminal.cols, 200); assert.equal(terminal.rows, 54);
  assert.ok(terminal.parsed.indexOf('first packet') < terminal.parsed.indexOf('second packet'));
});

test('shared geometry metadata never interrupts fragmented OSC, CSI or UTF-8 bytes', async () => {
  const h = await setup({sse: true}); const terminal = h.select('A'); const stream = h.streams.at(-1);
  const raw = Buffer.from('\x1b]3008;start=test;machineid=board;cwd=/root\x1b\\\x1b[1;2H中文\x1b]3008;end=test;exit=success\x1b\\root@ubuntu:~# ');
  const boundaries = [0, 20, raw.indexOf(Buffer.from('\x1b\\')) + 1,
    raw.indexOf(Buffer.from('2H')), raw.indexOf(Buffer.from('中文')) + 1, raw.length];
  for(let n=1;n<boundaries.length;n++) {
    const frame = readResponse('A', raw.subarray(boundaries[n-1], boundaries[n]), boundaries[n]);
    frame.terminal_initial_geometry = frame.terminal_geometry = {cols: 140, rows: 42};
    stream.emit(frame);
  }
  terminal.flush(); await drain();
  assert.equal(terminal.parsed, raw.toString(), 'metadata must not insert control bytes into the UART stream');
  assert.equal(h.sends().length, 0);
});

test('redraw waits for queued writes and reset before applying replay geometry', async () => {
  const h = await setup({sse: true}); const terminal = h.select('A'); const oldStream = h.streams.at(-1);
  oldStream.emit(readResponse('A', '\x1b[8;54;200told queued bytes'));
  h.get('b-redraw').click();
  const fresh = readResponse('A', 'fresh bytes');
  fresh.terminal_initial_geometry = fresh.terminal_geometry = {cols: 100, rows: 30};
  h.streams.at(-1).emit(fresh);
  assert.ok(!terminal.queued.some(({data})=>Buffer.from(data).toString().includes('fresh bytes')),
    'fresh metadata and bytes must wait behind the reset barrier');
  terminal.flush(); await drain();
  assert.equal(terminal.cols, 100); assert.equal(terminal.rows, 30);
  assert.ok(terminal.parsed.endsWith('fresh bytes'));
});

test('passive serial size probes do not move the cursor but firmware positions still work', async () => {
  const h = await setup(); const terminal = h.select('A');
  for(const final of ['H', 'f']) {
    assert.equal(terminal.csi.get(final)?.([32766, 32766]), true);
    assert.ok(!terminal.csi.get(final)?.([50, 1]), 'retain real EDK2 row 50 positioning');
    assert.ok(!terminal.csi.get(final)?.([1, 1]), 'retain cursor home');
  }
  assert.equal(h.sends().length, 0);
});

test('parallel SSH and ADB commands preserve PTY control for the current writer only', async () => {
  for (const kind of ['ssh', 'adb']) {
    const sid = kind + '1';
    const lease = {scope:'channel', channel:kind, state:'active', generation:2, serial:'SN-A', connection_id:'old-uart'};
    const {h} = await boardReservation({sse:true, owner:null, channels:{[kind]:[lease]}});
    h.take('/api/sessions').resolve({sessions:[{sid:'serial',kind:'serial'}, {sid,kind,actor:'web'}]});
    await drain();
    h.get('d-tabs').children.find(b=>b.dataset.kind===kind).click();
    const terminal = h.terminals.at(-1), stream = h.streams.at(-1);
    const state = {managed:true,revision:1,geometry:{cols:160,rows:50},phase:'application',
      control_revision:2,controller:{actor:'web',client_id:h.clientId},release_supported:true};
    const packet = {...readResponse('A','',0,sid), terminal_state:state, terminal_writable:true};
    stream.emit(packet);
    assert.equal(h.get('d-in').disabled,false);
    assert.equal(h.get('b-takeover').hidden,true);
    stream.emit({...packet,terminal_writable:false,terminal_state:{...state,controller:{actor:'web',client_id:'peer'},control_revision:3}});
    assert.equal(h.get('d-in').disabled,true);
    terminal.data('blocked');
    h.intervals.find(item=>item.delay===3000).fn();
    h.take('/api/devices').resolve({devices:[{key:'A',label:'A',serial:'SN-A',connection_id:'old-uart',alive:true}]});
    await drain();
    assert.equal(h.get('d-in').disabled,true,'inventory alone cannot grant control');
    const current = h.streams.at(-1);
    assert.equal(current,stream);
    current.emit({...packet,terminal_state:{...state,control_revision:4}});
    assert.equal(h.get('d-in').disabled,false,'original controller resumes at the same offset');
    assert.equal(h.sends().length,0,'blocked input was discarded');
    terminal.data('fresh'); await drain();
    assert.deepEqual(h.sends().map(req=>req.body.data),['fresh']);
  }
});

test('managed shared SSH suppresses all protocol replies and updates quiet takeover state', async () => {
  const h = await setup({sse:true}); h.select('A');
  h.take('/api/sessions').resolve({key:'A',sessions:[{sid:'serial',kind:'serial'}, {sid:'ssh1',kind:'ssh',actor:'web'}]}); await drain();
  const tab = h.get('d-tabs').children.find(b=>b.dataset.kind==='ssh');
  tab.click();
  const terminal=h.terminals.at(-1), stream=h.streams.at(-1);
  const packet=readResponse('A','\x1b[6n\x1b[?12$p',20,'ssh1');
  packet.terminal_state={managed:true,revision:1,geometry:{cols:160,rows:50},phase:'application',control_revision:2};
  packet.terminal_writable=false;
  stream.emit(packet); terminal.flush(); await drain();
  assert.equal(terminal.cols,160); assert.equal(terminal.rows,50);
  assert.equal(terminal.csi.get('?$p')([12]),true);
  assert.equal(terminal.csi.get('$p')([4]),true);
  assert.equal(h.sends().length,0);
  assert.equal(h.get('d-in').disabled,true);
  assert.equal(h.get('b-takeover').hidden,false);
  assert.equal(h.timer(250),undefined,'an observer does not resize the source PTY');
  stream.emit({...packet,data_b64:'',terminal_writable:true,
    terminal_state:{...packet.terminal_state,control_revision:3}});
  assert.equal(h.get('d-in').disabled,false,'same-offset metadata grants input immediately');
  assert.equal(h.get('d-tabs').children.find(b=>b.dataset.kind==='ssh'), tab,
    'read-only and takeover updates keep the existing focusable tab button');
  stream.emit({...packet,data_b64:''});
  assert.equal(h.get('d-in').disabled,false,'stale controller metadata cannot undo takeover');
  terminal.data('live input'); await drain();
  assert.equal(h.sends().at(-1).body.data,'live input');
});

test('controlled ADB labels the browser and hands the same session back to its Agent', async () => {
  const h = await setup({sse:true}); h.select('A');
  const sid = 'adb123456', actor = 'device-agent/123abc';
  const state = {controller:{actor:'web',client_id:h.clientId},control_revision:2,release_supported:true};
  h.take('/api/sessions').resolve({sessions:[{sid:'serial',kind:'serial'},
    {sid,kind:'adb',actor,terminal_state:state}]});
  await drain();
  h.get('d-tabs').children.find(b=>b.dataset.kind==='adb').click();
  assert.match(h.get('terminal-controller').textContent,/当前页面/);
  assert.equal(h.get('terminal-control-label').textContent,'ADB 控制者');
  assert.equal(h.get('release-session-label').textContent,'交还 Agent');
  assert.match(h.get('release-session-icon').getAttribute('href'), /#i-switch$/);
  assert.equal(h.get('b-input-owner').hidden,true);
  h.get('b-release-session').click();
  const reply = h.take('/api/session-release');
  assert.equal(reply.body.sid,sid);
  assert.equal(reply.body.control_revision,2);
  reply.resolve({ok:true,sid,terminal_writable:false,terminal_state:{...state,control_revision:3,controller:{actor,client_id:''}}});
  await drain();
  assert.match(h.get('terminal-controller').textContent,/设备助手 · 123abc/);
  assert.equal(h.get('b-release-session').hidden,true);
  assert.equal(h.get('d-in').disabled,true);
  assert.equal(h.get('b-takeover').hidden,false);
  h.get('b-takeover').click();
  const takeover = h.take('/api/session-takeover');
  assert.equal(takeover.body.control_revision,3);
  takeover.resolve({ok:true,sid,terminal_writable:true,terminal_state:{...state,control_revision:4}});
  await drain();
  assert.match(h.get('d-status').textContent,/已接管 ADB 输入/);
  h.showTerminalStatus('正在查看任务记录');
  h.streams.at(-1).emit({...readResponse('A','',0,sid),terminal_writable:false,
    terminal_state:{...state,control_revision:5,controller:{actor:'web',client_id:'mcp-123abc'}}});
  assert.equal(h.get('d-in').disabled,true);
  assert.match(h.get('terminal-controller').textContent,/远程 MCP · 123abc/);
  assert.equal(h.get('d-status').textContent,'正在查看任务记录','a change of controller leaves other notices visible');
});

test('a center maintenance page recognizes its grant as the serial and ADB input controller', async () => {
  const h = harness({sse:true});
  const actor = 'shared-agent/0000000000000001', connection = 'maintenance-usb-connection';
  const original = {actor:'web',client_id:'original-tab'};
  h.take('/api/access').resolve({maintenance_browser_session:true, grant_actor:actor});
  h.take('/api/devices').resolve({devices:[{key:'A', label:'A', serial:'MAINTENANCE-FIXTURE', alive:true,
    connection_id:connection}]});
  await drain(); h.select('A');

  const serialOwner = {id:'current-serial-owner',actor,client_id:'',return_controller:original};
  h.streams[0].emit({...readResponse('A','',0,'serial'),input_owner:serialOwner});
  assert.equal(h.get('d-in').disabled,false);
  assert.equal(h.get('input-owner-label').textContent,'交还原操作者');
  h.get('b-input-owner').click();
  const serialRelease = h.take('/api/input-release');
  assert.equal(serialRelease.body.id,serialOwner.id);
  assert.equal(serialRelease.body.connection_id,connection);
  serialRelease.resolve({ok:true,input_owner:{...original,id:'previous-serial-owner'}});
  await drain();
  assert.equal(h.get('d-in').disabled,true);

  const sid = 'adbcafe', state = {controller:{actor,client_id:''},return_controller:original,
    control_revision:4,release_supported:true};
  h.take('/api/sessions').resolve({sessions:[{sid:'serial',kind:'serial'},{sid,kind:'adb',actor:'web',terminal_state:state}]});
  await drain();
  h.get('d-tabs').children.find(button => button.dataset.kind === 'adb').click();
  assert.equal(h.get('d-in').disabled,false);
  assert.equal(h.get('terminal-controller').textContent,'当前维护会话');
  h.get('b-release-session').click();
  const release = h.take('/api/session-release');
  assert.equal(release.body.connection_id,connection);
  assert.equal(release.body.control_revision,4);
  release.resolve({ok:true,sid,terminal_writable:false,terminal_state:{...state,controller:original,
    control_revision:5,return_controller:null}});
  await drain();
  assert.equal(h.get('b-release-session').hidden,true);
  assert.equal(h.get('d-in').disabled,true);
});

test('managed snapshots preserve fragmented bytes and wait behind queued screen output', async () => {
  const h=await setup({sse:true}), terminal=h.select('A'), stream=h.streams.at(-1);
  const state={managed:true,revision:1,geometry:{cols:100,rows:30},phase:'shell',control_revision:0};
  stream.emit({...readResponse('A','old',3),terminal_state:state});
  const prefix=Buffer.from('汉').subarray(0,1), suffix=Buffer.from('汉').subarray(1);
  stream.emit({...readResponse('A','',9),terminal_state:{...state,revision:2,geometry:{cols:120,rows:40}},
    terminal_snapshot:{data:Buffer.from('fresh').toString('base64'),pending:prefix.toString('base64'),geometry:{cols:120,rows:40}}});
  assert.equal(terminal.cols,100,'a newer geometry waits for the queued older write');
  assert.equal(terminal.wasReset, undefined, 'do not blank the terminal before queued snapshot bytes parse');
  terminal.flush(); await drain();
  stream.emit({...readResponse('A',suffix,11),terminal_state:{...state,revision:2,geometry:{cols:120,rows:40}}});
  terminal.flush(); await drain();
  assert.equal(terminal.cols,120); assert.equal(terminal.rows,40);
  assert.ok(terminal.parsed.endsWith('fresh汉')); assert.ok(!terminal.parsed.includes('old'));
  assert.ok(terminal.refreshes > 0, 'paint a recovered screen even when no new output follows');
});

test('serial can switch from a managed screen to raw startup output and back', async () => {
  const h = await setup({sse:true}), term = h.select('A'), stream = h.streams.at(-1);
  let off = 0;
  function send(text, state) {
    stream.emit({...readResponse('A',text,off += text.length),terminal_state:state});
    term.flush();
  }
  const managed = {managed:true,revision:1,phase:'shell',geometry:{cols:80,rows:24}};
  send('shell\r\n',managed);
  assert.deepEqual([term.cols,term.rows],[80,24]);
  send('sys: 0x10000200\r\nU-Boot SPL 2022.10\r\n\x1b[2J\x1b[50;1HGRUB',{managed:false});
  assert.equal(term.rows,50);
  send('\x1b[', {managed:false});
  send('r\x1b[Hmenu\r\n', {managed:false});
  assert.ok(term.parsed.endsWith('\x1b[2;50r\x1b[Hmenu\r\n'));
  send('[    0.000000] Linux version 6.18\r\n', {managed:false});
  assert.deepEqual([term.cols,term.rows],[140,42]);
  send('running',{...managed,revision:2,geometry:{cols:92,rows:28}});
  assert.deepEqual([term.cols,term.rows],[92,28]);
  assert.equal(h.sends().length,0);
});

test('managed serial reuses the viewport width after GRUB hands off to a Debian kernel', async () => {
  const h=await setup({sse:true}), terminal=h.select('A'), stream=h.streams.at(-1);
  function emit(phase, cols, rows, revision, off, text) {
    stream.emit({...readResponse('A',text,off),terminal_state:{managed:true,phase,
      geometry:{cols,rows},revision,control_revision:1}});
    terminal.flush();
  }
  emit('text',80,24,1,10,'early boot'); await drain();
  const first=h.take('/api/session-resize',r=>r.body.presentation);
  assert.equal(first.body.cols,140); first.resolve({ok:true}); await drain();
  emit('text',140,42,2,20,'wide boot'); await drain();
  emit('firmware',80,24,3,30,'GRUB menu'); await drain();
  emit('text',80,24,4,300,'[    0.000000] Linux version 6.18.3+deb13+4-k3-uefi\r\n');
  await drain();
  const resize=h.take('/api/session-resize',r=>r.body.presentation);
  assert.equal(resize.body.cols,140);
  assert.equal(resize.body.rows,42);
  resize.resolve({ok:true}); await drain();
  emit('text',140,42,5,330,'[    0.100000] more kernel output\r\n'); await drain();
  emit('text',140,42,5,360,'[    0.200000] more kernel output\r\n'); await drain();
  assert.equal(h.requests.filter(r=>r.body && r.body.presentation).length,2,
    'a matching shared grid does not produce more resize requests');
  assert.equal(h.sends().length,0,'boot layout changes must not type stty into firmware or the kernel');
});

test('managed fitting uses fresh character metrics and keeps a quiet grid stable', async () => {
  const h=await setup({sse:true}), terminal=h.select('A'), stream=h.streams.at(-1);
  const viewport={clientWidth:900,clientHeight:700,style:{}};
  terminal.element={querySelector:()=>viewport};
  let font=terminal.options.fontSize;
  const changes=[];
  Object.defineProperty(terminal.options,'fontSize',{get:()=>font,set:value=>{font=value;changes.push(value);}});
  terminal._core={_charSizeService:{get width(){return font*.6;},get height(){return font*1.2;}},
    _renderService:{dimensions:{css:{cell:{width:18,height:36}}}}};
  const state={managed:true,revision:1,geometry:{cols:205,rows:52},phase:'application',control_revision:0};
  for(let off=1;off<=5;off++) {
    stream.emit({...readResponse('A','x',off),terminal_state:state});
    terminal.flush(); await drain();
  }
  assert.equal(font,7, 'lagging renderer measurements must not shrink text to one pixel');
  assert.deepEqual(changes,[7], 'output and paint callbacks do not repeatedly reset the font');
  assert.equal(terminal.cols,205); assert.equal(terminal.rows,52);
  viewport.clientWidth=400;
  stream.emit({...readResponse('A','x',6),terminal_state:state});
  terminal.flush(); await drain();
  assert.ok(font<7, 'a real viewport change still refits the same logical grid');
  assert.equal(h.sends().length,0, 'fitting never sends a key to the board');
});

test('only local viewport changes resize a configured idle serial shell, coalescing changes and preserving keys', async () => {
  const grid = {cols:140, rows:42};
  const h = await setup({sse:true, grid}), terminal = h.select('A'), stream = h.streams.at(-1);
  const state = {managed:true, revision:1, geometry:{cols:100, rows:30}, phase:'shell', serial_ready:true, serial_configured:true};
  const emit = async (text, off, update) => {
    stream.emit({...readResponse('A', text, off), terminal_state:{...state, ...update}});
    terminal.flush(); await drain();
  };
  await emit('root@board:~# ', 14);
  h.resize();
  assert.equal(h.timer(400), undefined, 'an observer opening a configured terminal leaves the grid alone');
  await emit('', 15, {revision:2, geometry:{cols:99, rows:29}});
  assert.equal(h.timer(400), undefined);
  grid.cols = 135; h.resize();
  const earlier = h.timer(400)[0];
  grid.cols = 127; grid.rows = 35; h.resize();
  assert.equal(h.timers.has(earlier), false);
  h.fire(h.timer(400)[0]);
  const resize = h.take('/api/session-resize');
  assert.deepEqual([resize.body.cols, resize.body.rows, resize.body.automatic, resize.body.observed_off], [127, 35, true, 15]);
  terminal.data('echo ok\r');
  assert.equal(h.sends().length, 0);
  resize.resolve({ok:true, pending:true}); await drain();
  assert.equal(h.sends().at(-1).body.data, 'echo ok\r');
  h.sends().at(-1).resolve({ok:true}); await drain();
  await emit('', 33, {revision:3, geometry:{cols:127, rows:35}});
  h.resize();
  assert.equal(h.timer(400), undefined);
  assert.equal(h.requests.filter(r => r.url === '/api/session-resize').length, 1);
});

test('an idle-prompt race defers resize to a fresh offset and a lost resize reply does not trap keys', async () => {
  const grid = {cols:140, rows:42};
  const h = await setup({sse:true, grid}), terminal = h.select('A'), stream = h.streams.at(-1);
  h.take('/api/access').resolve({owner:true});
  const emit = async off => {
    stream.emit({...readResponse('A', off === 14 ? 'root@board:~# ' : '', off),
      terminal_state:{managed:true, revision:off, geometry:{cols:140, rows:42},
        phase:'shell', serial_ready:true, serial_configured:true}});
    terminal.flush(); await drain();
  };
  await emit(14);
  grid.cols = 159; h.resize();
  h.fire(h.timer(400)[0]);
  const first = h.take('/api/session-resize');
  first.resolve({ok:false, code:'not-idle'}, 409); await drain();
  if (h.timer(400)) h.fire(h.timer(400)[0]);
  assert.equal(h.requests.filter(r => r.url === '/api/session-resize').length, 1);
  await emit(36);
  h.fire(h.timer(400)[0]);
  const next = h.take('/api/session-resize');
  assert.deepEqual([next.body.cols, next.body.observed_off], [159,36]);
  terminal.data('pwd\r'); await drain();
  assert.equal(h.sends().length, 0);
  h.fire(h.timer(8000)[0]);
  assert.equal(next.options.signal.aborted, true);
  next.reject(new Error('aborted')); await drain();
  assert.deepEqual(h.sends().map(r => r.body.data), ['pwd\r']);
  await emit(51);
  assert.equal(h.timer(400), undefined, 'an unknown result must not be retried');
  assert.equal(h.requests.filter(r => r.url === '/api/session-resize').length, 2);
});

test('configured serial resize waits for a fresh prompt and never follows a hidden or switched view', async () => {
  const grid = {cols:140, rows:42};
  const h = await setup({sse:true, grid}), terminal = h.select('A'), stream = h.streams.at(-1);
  const state = {managed:true, geometry:{cols:140, rows:42}, phase:'shell', serial_ready:true, serial_configured:true};
  const emit = async (off, changes) => {
    stream.emit({...readResponse('A', off === 14 ? 'root@board:~# ' : '', off),
      terminal_state:{...state, revision:off, ...changes}});
    terminal.flush(); await drain();
  };
  await emit(14, {});
  grid.rows = 2; h.resize();
  assert.equal(h.timer(400), undefined);
  await emit(15, {serial_ready:false});
  grid.rows = 50; h.resize();
  assert.equal(h.timer(400), undefined);
  await emit(16, {phase:'application', serial_ready:false});
  await emit(17, {internal_output:true});
  assert.equal(h.timer(400), undefined);
  await emit(18, {});
  h.document.visibilityState = 'hidden';
  h.fire(h.timer(400)[0]);
  h.document.visibilityState = 'visible'; h.document.emit('visibilitychange');
  const old = h.timer(400)[0];
  h.select('B');
  assert.equal(h.timers.has(old), false);
  assert.equal(h.requests.filter(r => r.url === '/api/session-resize').length, 0);
});

test('first serial command waits for board dimensions and environment setup', async () => {
  const h=await setup({sse:true}), terminal=h.select('A'), stream=h.streams.at(-1);
  const state={managed:true,revision:1,geometry:{cols:80,rows:24},phase:'shell',control_revision:0,
    serial_ready:true,serial_configured:false};
  stream.emit({...readResponse('A','root@board:~# ',14),terminal_state:state});
  terminal.flush(); await drain();
  terminal.data('vim file\r'); await drain();
  assert.equal(h.sends().length,0,'queue input until the board stty/TERM barrier completes');
  h.take('/api/session-resize').resolve({ok:true,pending:true}); await drain();
  stream.emit({...readResponse('A','',20),terminal_state:{...state,revision:2,geometry:{cols:140,rows:42}}});
  terminal.flush(); await drain();
  assert.equal(h.sends().length,0,'geometry alone does not mean TERM setup finished');
  stream.emit({...readResponse('A','',21),terminal_state:{...state,serial_configured:true,
    revision:2,geometry:{cols:140,rows:42}}});
  await drain();
  assert.equal(h.sends().at(-1).body.data,'vim file\r');
});

test('pending serial startup finishes on a background tab when the fresh prompt precedes the reply', async () => {
  const grid = {cols:140, rows:42};
  const h = await setup({sse:true, grid}), terminal = h.select('A'), stream = h.streams.at(-1);
  const state = {managed:true, revision:1, geometry:{cols:80, rows:24}, phase:'shell', serial_ready:true, serial_configured:false};
  stream.emit({...readResponse('A', 'root@board:~# ', 14), terminal_state:state});
  terminal.flush(); await drain();
  terminal.data('pwd\r');
  const size = h.take('/api/session-resize');
  h.document.visibilityState = 'hidden';
  grid.rows = 9; h.resize();
  const ready = {...state, geometry:{cols:140, rows:42}, revision:2};
  stream.emit({...readResponse('A', '', 30), terminal_state:ready});
  terminal.flush(); await drain();
  if (h.timer(400)) h.fire(h.timer(400)[0]);
  size.resolve({ok:true, pending:true}); await drain();
  assert.equal(h.sends().length, 0);
  h.fire(h.timer(400)[0]);
  const env = h.take('/api/session-resize');
  assert.deepEqual([env.body.rows, env.body.cols, env.body.observed_off, env.body.automatic], [42,140,30,true]);
  stream.emit({...readResponse('A', '', 50), terminal_state:{...ready, serial_configured:true}});
  terminal.flush(); await drain();
  env.resolve({ok:true, pending:true}); await drain();
  assert.deepEqual(h.sends().map(r => r.body.data), ['pwd\r']);
  assert.equal(h.timer(400), undefined);
});

test('a bare Return reaches an unconfigured serial console without starting size sync', async () => {
  const h=await setup({sse:true}), terminal=h.select('A'), stream=h.streams.at(-1);
  stream.emit({...readResponse('A','root@board:~# ',14),terminal_state:{managed:true,revision:1,
    geometry:{cols:80,rows:24},phase:'shell',serial_ready:true,serial_configured:false}});
  terminal.flush(); await drain();
  terminal.data('\r'); await drain();
  assert.equal(h.sends().at(-1).body.data,'\r');
  assert.equal(h.requests.some(request=>request.url==='/api/session-resize'),false);
  assert.equal(h.timer(400),undefined,'do not run the cancelled automatic setup during input');
});

test('serial size waiting notice clears when a quiet shared state confirms success', async () => {
  const h=await setup({sse:true}), terminal=h.select('A'), stream=h.streams.at(-1);
  const state={managed:true,revision:1,geometry:{cols:80,rows:24},phase:'shell',
    serial_ready:true,serial_configured:false};
  stream.emit({...readResponse('A','root@board:~# ',14),terminal_state:state});
  terminal.flush(); await drain();
  h.get('b-serial-size').click();
  h.take('/api/session-resize').resolve({ok:false,code:'not-idle',error:'等待新的空闲 Linux shell 提示符'},409);
  await drain();
  assert.ok(h.get('d-size-status').textContent.includes('等待'));
  assert.ok(!h.get('d-size-status').textContent.includes('写入失败'), 'an idle-prompt race is a deferred setup');
  const waiting=h.get('d-size-status').textContent;
  stream.emit({...readResponse('A','',20),terminal_state:{...state,serial_configured:true,
    internal_output:true,geometry:{cols:140,rows:42},revision:2}});
  await drain();
  assert.equal(h.get('d-size-status').textContent,waiting,'internal helper output does not confirm completion');
  h.get('d-size-status').firstChild.nodeValue='Waiting for an idle console to synchronize size';
  stream.emit({...readResponse('A','',30),terminal_state:{...state,serial_configured:true,
    geometry:{cols:140,rows:42},revision:2}});
  await drain();
  assert.equal(h.get('d-size-status').textContent,'', 'metadata alone clears the completed setup notice');
});

test('late serial resize failure cannot undo success or overwrite a newer action notice', async () => {
  for(const newerNotice of ['', '识别完成']) {
    const h=await setup({sse:true}), terminal=h.select('A'), stream=h.streams.at(-1);
    const state={managed:true,revision:1,geometry:{cols:80,rows:24},phase:'shell',
      serial_ready:true,serial_configured:false};
    stream.emit({...readResponse('A','root@board:~# ',14),terminal_state:state});
    terminal.flush(); await drain(); h.get('b-serial-size').click();
    const request=h.take('/api/session-resize');
    if (newerNotice) h.showTerminalStatus(newerNotice);
    stream.emit({...readResponse('A','',30),terminal_state:{...state,serial_configured:true,
      geometry:{cols:140,rows:42},revision:2}});
    await drain();
    // A user command can make the shell busy again before the old HTTP result.
    stream.emit({...readResponse('A','',31),terminal_state:{...state,serial_configured:true,
      serial_ready:false,geometry:{cols:140,rows:42},revision:2}});
    request.resolve({ok:false,code:'not-idle',error:'等待新的空闲 Linux shell 提示符'},409);
    await drain();
    assert.equal(h.get('d-status').textContent,newerNotice);
  }
});

test('completed serial size sync preserves unrelated failures and verifies the requested grid', async () => {
  const h=await setup({sse:true}), terminal=h.select('A'), stream=h.streams.at(-1);
  const state={managed:true,revision:1,geometry:{cols:80,rows:24},phase:'shell',
    serial_ready:true,serial_configured:false};
  stream.emit({...readResponse('A','root@board:~# ',14),terminal_state:state});
  terminal.flush(); await drain(); h.get('b-serial-size').click();
  h.take('/api/session-resize').resolve({ok:false,code:'not-idle',error:'等待新的空闲 Linux shell 提示符'},409);
  await drain();
  const waiting=h.get('d-size-status').textContent;
  stream.emit({...readResponse('A','',20),terminal_state:{...state,serial_configured:true,
    geometry:{cols:100,rows:30},revision:2}});
  await drain();
  assert.equal(h.get('d-size-status').textContent,waiting,'a different grid does not satisfy the request');
  h.showTerminalStatus(' 写入失败：实际串口输入失败');
  stream.emit({...readResponse('A','',30),terminal_state:{...state,serial_configured:true,
    geometry:{cols:140,rows:42},revision:3}});
  await drain();
  assert.equal(h.get('d-status').textContent,' 写入失败：实际串口输入失败');
});

test('Linux boot restores the normal serial font after an uncleared EDK2 screen', async () => {
  const h = await setup(); const terminal = h.select('A');
  h.take('/api/session').resolve(readResponse('A', '\x1b[50;27HEDK2', 18));
  await drain(); terminal.flush();
  assert.equal(terminal.rows, 50);
  const poll = h.timer(10); assert.ok(poll); h.fire(poll[0]);
  h.take('/api/session').resolve(readResponse('A', '\r\n[    0.000000] Linux ver', 46));
  await drain(); terminal.flush();
  const next = h.timer(10); assert.ok(next); h.fire(next[0]);
  h.take('/api/session').resolve(readResponse('A', 'sion 6.18.3+\r\n\x1b[50;01Hfedora login:', 90));
  await drain(); terminal.flush();
  assert.equal(terminal.rows, 42);
  assert.equal(terminal.options.fontSize, 14.5);
});

test('a new boot epoch discards stale EDK2 screen state and older boots', async () => {
  const h = await setup(); const terminal = h.select('A');
  h.take('/api/session').resolve(readResponse('A',
    'old boot\x1b[47m\x1b[50;01HOLD BAR\r\n' +
    'U-Boot SPL 2022.10 (build one)\r\nfirst boot\r\n' +
    '\x00sys: 0x10000200\r\nU-Boot SPL 2022.10 (build two)\r\nlatest boot'));
  await drain(); terminal.flush(); await drain();
  assert.equal(terminal.wasReset, true);
  assert.equal(terminal.wasCleared, true);
  assert.ok(terminal.parsed.includes('U-Boot SPL 2022.10 (build two)'));
  assert.ok(terminal.parsed.includes('latest boot'));
  assert.ok(!terminal.parsed.includes('OLD BAR'));
  assert.ok(!terminal.parsed.includes('first boot'));
});

test('boot banner split across reads still resets the live terminal once', async () => {
  const h = await setup(); const terminal = h.select('A');
  h.take('/api/session').resolve(readResponse('A', 'stale\x1b[47m\r\nU-Boot SP', 20));
  await drain(); terminal.flush(); await drain();
  const poll = h.timer(10); assert.ok(poll); h.fire(poll[0]);
  h.take('/api/session').resolve(readResponse('A', 'L 2022.10 fresh', 35));
  await drain(); terminal.flush(); await drain();
  assert.equal(terminal.wasReset, true);
  assert.ok(terminal.parsed.includes('U-Boot SPL 2022.10 fresh'));
  assert.ok(terminal.parsed.includes('L 2022.10 fresh'));
  assert.ok(!terminal.parsed.includes('stale'));
});

test('legacy UART displays idle banner prefixes immediately without replaying them', async () => {
  const h = await setup({sse:true}), term = h.select('A'), stream = h.streams.at(-1);
  let text = '';
  for (const chunk of ['ok\r\nL', 'eft\r\n[', 'x]\r\nU', 'ser\r\n<', '6>\r\ns', 'hell']) {
    text += chunk;
    stream.emit(readResponse('A', chunk, text.length));
    term.flush();
    assert.equal(term.parsed, text);
  }
  stream.emit(readResponse('A', 'old', 3));
  stream.emit(readResponse('A', 'shell!', text.length + 1));
  term.flush();
  assert.equal(term.parsed, text + '!');
});

test('legacy UART keeps a split kernel prefix in place on the normal screen', async () => {
  const h = await setup({sse:true}), term = h.select('A'), stream = h.streams.at(-1);
  const loader = 'U-Boot 2022.10\r\n', prefix = 'Linux ver', rest = 'sion 6.1\r\n';
  stream.emit(readResponse('A', loader + prefix));
  term.flush();
  assert.equal(term.parsed, loader + prefix);
  Object.assign(term.buffer.active, {cursorY:1, cursorX:prefix.length});
  stream.emit(readResponse('A', rest, loader.length + prefix.length + rest.length));
  term.flush();
  assert.equal(term.parsed.split(prefix).length, 2);
  assert.ok(term.parsed.endsWith('\x1b[42;1H\n\x1b[1;10H' + rest));
});

test('legacy UART keeps ordinary text scrollable during a menu without a loader banner', async () => {
  const h = await setup({sse:true}), term = h.select('A'), stream = h.streams.at(-1);
  let off = 0;
  function send(chunk) {
    stream.emit(readResponse('A', chunk, off += chunk.length));
    term.flush();
  }
  const prior = 'serial line 0\r\nserial line 1\r\n';
  const menu = '\x1b[2J\x1b[47m\x1b[Hfirst menu cell\x1b[50;1Hlast menu cell';
  send(prior + menu);
  assert.equal(term.rows, 50);
  assert.equal(term.parsed, prior + '\x1b[r\x1b[50;1H\n\n\x1b[H\x1b[2;50r' + menu);
  Object.assign(term.buffer.active, {cursorY:49, cursorX:14});
  send('\x1b[2J\x1b[1;1Hsmaller menu');
  assert.equal(term.rows, 24);
  assert.ok(term.parsed.includes('\x1b[H\x1b[2;24r'));
  send('\r\n[    0.000');
  send('000] SBI DBCN extension detected\r\n');
  assert.ok(term.parsed.startsWith(prior));
  assert.ok(term.parsed.endsWith('\x1b[0m\x1b[?25h\x1b[?7h\x1b[r\x1b[2J\x1b[H[    0.000000] SBI DBCN extension detected\r\n'));
  assert.doesNotMatch(term.parsed, /\x1b\[\?1049h/);
  assert.equal(term.rows, 42);
  assert.equal(h.sends().length, 0);
});

test('legacy UART keeps each loader once and leaves firmware before the first kernel line', async () => {
  const rom = 'sys: 0x10000200', spl = 'U-Boot SPL 2022.10', loader = 'U-Boot 2022.10';
  const menu = '\x1b[2J\x1b[47m\x1b[50;1Hmenu\x1b[?25l\x1b[2;40r';
  const kernel = '<6>[    0.000000] Linux version 6.18';
  const boot = '\x00' + [rom, spl, loader, menu, kernel, '[    1.123456] ready', ''].join('\r\n');
  for (const chunks of [[boot], [...boot]]) {
    const h = await setup({sse:true}), term = h.select('A'), stream = h.streams.at(-1);
    let off = 0, resets = 0;
    const reset = term.reset.bind(term);
    term.reset = () => { resets++; reset(); };
    for (const chunk of chunks) {
      stream.emit(readResponse('A', chunk, off += chunk.length));
      term.flush();
    }
    assert.equal(resets, 1);
    assert.equal(term.rows, 42);
    assert.equal(term.cols, 140);
    let end = 0;
    for (const token of [rom, spl, loader, '\x1b[2J\x1b[47m', '\x1b[50;1Hmenu\x1b[?25l\x1b[2;40r', '\x1b[!p',
      '\x1b[?25h', '\x1b[?7h\x1b[r\x1b[2J', '\x1b[H' + kernel, 'ready']) {
      assert.equal(term.parsed.split(token).length, 2, 'render once: ' + token);
      const at = term.parsed.indexOf(token);
      assert.ok(at >= end, 'ordered stage: ' + token);
      end = at + token.length;
    }
    assert.doesNotMatch(term.parsed, /\x1b\[\?1049h/);
    assert.match(term.parsed, /\x1b\[(24|50);1H\n{3}\x1b\[H\x1b\[2;\1r/);
    for (const chunk of ['U-Boot SP', 'L 2022.10 restarted\r\n']) {
      stream.emit(readResponse('A', chunk, off += chunk.length));
      term.flush();
    }
    assert.equal(resets, 2);
    assert.equal(term.parsed, 'U-Boot SPL 2022.10 restarted\r\n');
    assert.equal(h.sends().length, 0);
  }
});

test('legacy UART drops earlier boots, rejects overlapping bytes and keeps scan state per view', async () => {
  const h = await setup({sse:true}), first = h.select('A'), stream = h.streams.at(-1);
  const old = 'U-Boot SPL 2022.10 old\r\nU-Boot 2022.10 old\r\nLinux version 6.1 old\r\n';
  const fresh = 'U-Boot SPL 2022.10 fresh\r\nU-Boot 2022.10 fresh\r\nLinux version 6.2 fresh\r\n';
  stream.emit(readResponse('A', old + fresh.slice(0, 5)));
  stream.emit(readResponse('A', fresh, old.length + fresh.length));
  first.flush();
  assert.doesNotMatch(first.parsed, /old/);
  assert.equal(first.parsed.split('fresh').length, 4);
  assert.ok(first.parsed.startsWith('U-Boot SPL 2022.10 fresh'));
  const partial = 'U-Boot SP';
  stream.emit(readResponse('A', partial, old.length + fresh.length + partial.length));
  first.flush();
  const second = h.select('B');
  h.streams.at(-1).emit(readResponse('B', 'L 2022.10 unrelated\r\n'));
  second.flush();
  assert.equal(second.parsed, 'L 2022.10 unrelated\r\n');
  assert.equal(second.wasReset, undefined);
});


test('queued serial identification shows the first probe update promptly and then polls normally', async () => {
  const h = await associationFixture(); h.get('b-identify').click();
  const start = h.take('/api/task-start');
  const task = {id:'identify-original', kind:'identify', request_id:start.body.request_id, state:'queued',
    targets:[{connection_id:start.body.connection_id}]};
  start.resolve({task});
  await drain();
  h.fire(h.timer(120)[0]);
  const read = () => h.take('/api/task', r => r.url.includes('id=identify-original'));
  read().resolve({task:{...task, state:'running', progress:{phase:'sending-probe'}}});
  await drain();
  assert.match(h.get('d-status').textContent, /分片发送/);
  h.fire(h.timer(500)[0]);
  read().resolve({task:{...task, state:'running', progress:{phase:'waiting-probe-response'}}});
  await drain();
  assert.match(h.get('d-status').textContent, /等待探测命令完整响应/);
  h.fire(h.timer(1000)[0]);
  read().resolve({task:{...task, state:'completed', result:{ok:true, serial:'BOARD-A'}}});
  await drain();
  assert.match(h.get('d-status').textContent, /识别完成/);
  h.fire(h.timer(3000)[0]);
  assert.equal(h.get('d-status').textContent, '', 'success leaves the terminal unobscured');
  assert.equal(h.requests.filter(r => r.url === '/api/task-start').length, 1);
});

test('durable identify resumes polling after network failure without starting again', async () => {
  const h = await setup(); h.select('A'); h.get('b-identify').click();
  h.take('/api/task-start').resolve({ok: true, task: {id: 'durable', state: 'running'}});
  await drain();
  h.take('/api/task').reject(new Error('network offline')); await drain();
  const retry = h.timer(2000); assert.ok(retry); h.fire(retry[0]);
  h.take('/api/task').resolve({task: {id: 'durable', state: 'completed', result: {ok: true, serial: 'SN-A'}}});
  await drain();
  assert.ok(h.get('d-status').textContent.includes('识别完成'));
  const timeout = h.timer(3000)[0];
  h.showTerminalStatus('后续操作失败');
  h.fire(timeout);
  assert.equal(h.get('d-status').textContent, '后续操作失败', 'an old timeout cannot clear a newer notice');
  assert.equal(h.requests.filter(r => r.url === '/api/task-start').length, 1);
});

test('revoked task access stops monitoring and reports failure', async () => {
  const h = await setup(); h.select('A'); h.get('b-identify').click();
  h.take('/api/task-start').resolve({ok: true, task: {id: 'revoked', state: 'running'}});
  await drain();
  h.take('/api/task').resolve({error: 'access revoked'}, 403); await drain();
  assert.ok(h.get('d-status').textContent.includes('access revoked'));
  assert.equal(h.timer(2000), undefined);
});

async function associationFixture() {
  const h = harness();
  h.take('/api/devices').resolve({devices: [
    {key: 'pending', label: '待识别', dev: 'COM5', alive: true, serial: '', connection_id: 'connection-A'},
    {key: 'old-board', label: 'old-board', serial: 'SN-OLD', last_dev: 'COM5', alive: false},
    {key: 'B', label: 'B', dev: 'COM6', serial: 'SN-NEW', alive: true, connection_id: 'connection-B'}]});
  await drain(); h.select('pending');
  return h;
}
function associationFailure(connection = 'connection-A') {
  return {id: 'identify-conflict', state: 'failed', error: '编号曾发生冲突', result: {
    code: 'identity-confirmation-required', identity_confirmation: {
      nonce: 'confirmation-nonce', serial: 'SN-OLD', label: 'old-board', hostname: 'debian',
      last_dev: 'COM5', last_seen: 1700000000, connection_id: connection}}};
}
async function openAssociation(h) {
  h.get('b-identify').click();
  h.take('/api/task-start').resolve({ok: true, task: associationFailure()});
  await drain();
}
function verifyAssociation(h) {
  h.get('ia-verified').checked = true; h.get('ia-verified').emit('change');
  h.get('ia-reason').value = '已核实旧日志归属，另一板已改为独立编号'; h.get('ia-reason').emit('input');
}

test('identify conflicts open the exact blocking task without starting a replacement', async () => {
  const blocker = 'fedcba9876543210fedcba98';
  for (const duringIdentify of [false, true]) {
    const h = await associationFixture();
    h.get('b-identify').click();
    const result = {blocking_task_id: blocker};
    const start = h.take('/api/task-start');
    if (duringIdentify) {
      start.resolve({ok:true, task:{id:'identify-held', state:'failed', result}});
    } else {
      start.resolve({...result, error:'board or USB endpoint is reserved by another task'}, 423);
    }
    await drain();
    const viewTask = h.get('d-status').children[0]?.children.find(button => button.textContent === '查看占用任务');
    assert.ok(viewTask);
    viewTask.click();
    const detail = h.take('/api/task', request => new URL(request.url, 'https://example.test').searchParams.get('id') === blocker);
    detail.resolve({task:{id:blocker, kind:'identify', state:'interrupted'}});
    await drain();
    assert.ok(h.get('diagnostics-body').textContent.includes(blocker));
    assert.equal(h.requests.filter(r => r.url === '/api/task-start').length, 1);
  }
});

test('identify conflict confirms archive ownership then submits one fresh identification', async () => {
  const h = await associationFixture(); await openAssociation(h);
  assert.equal(h.get('identity-association-dialog').open, true);
  assert.equal(h.get('ia-port').textContent, 'COM5');
  assert.equal(h.get('ia-serial').textContent, 'SN-OLD');
  assert.ok(h.get('ia-board').textContent.includes('old-board'));
  assert.ok(h.get('ia-last').textContent.includes('COM5'));
  assert.equal(h.get('ia-confirm').disabled, true);
  h.get('ia-verified').checked = true; h.get('ia-verified').emit('change');
  assert.equal(h.get('ia-confirm').disabled, true, 'verification details are required too');
  verifyAssociation(h);
  h.get('ia-confirm').click(); h.get('ia-confirm').click();
  const start = h.take('/api/task-start');
  assert.deepEqual(JSON.parse(JSON.stringify(start.body.association)), {
    nonce: 'confirmation-nonce', serial: 'SN-OLD', reason: '已核实旧日志归属，另一板已改为独立编号'});
  assert.equal(start.body.connection_id, 'connection-A');
  assert.equal(h.get('identity-association-dialog').open, false);
  assert.equal(h.requests.filter(r => r.url === '/api/task-start').length, 2);
  start.resolve({ok: true, task: {id: 'confirm-identified', state: 'completed', result: {
    ok: true, serial: 'SN-OLD', device_key: 'old-board', hostname: 'debian'}}});
  await drain();
  assert.equal(h.get('d-name').textContent, 'old-board');
  assert.ok(h.get('d-status').textContent.includes('识别完成'));
  assert.ok(h.requests.some(r => r.url.startsWith('/api/logs?') && r.url.includes('key=old-board')),
    'successful adoption opens the original archive catalog');
});

test('cancelling archive association or leaving its device never submits a confirmation', async () => {
  for (const action of ['ia-cancel', 'ia-close', 'b-close', 'switch', 'escape']) {
    const h = await associationFixture(); await openAssociation(h); verifyAssociation(h);
    if (action === 'switch') h.select('B');
    else if (action === 'escape') h.get('identity-association-dialog').emit('cancel');
    else h.get(action).click();
    h.get('ia-confirm').click();
    assert.equal(h.get('identity-association-dialog').open, false);
    assert.equal(h.requests.filter(r => r.url === '/api/task-start').length, 1, action);
  }
});

test('an active duplicate without a recovery offer cannot open archive confirmation', async () => {
  const h = await associationFixture(); h.get('b-identify').click();
  h.take('/api/task-start').resolve({ok: true, task: {id: 'duplicate-online', state: 'failed',
    error: '同一序列号已在另一个串口在线，拒绝合并设备'}});
  await drain();
  assert.notEqual(h.get('identity-association-dialog').open, true);
  assert.ok(h.get('d-status').textContent.includes('另一个串口在线'));
});

test('late archive offers and stale connection generations cannot associate a replacement board', async () => {
  for (const switched of [false, true]) {
    const h = await associationFixture(); h.get('b-identify').click();
    const start = h.take('/api/task-start');
    if (switched) h.select('B');
    start.resolve({ok: true, task: associationFailure(switched ? 'connection-A' : 'old-generation')});
    await drain();
    assert.notEqual(h.get('identity-association-dialog').open, true);
  }
  const h = await associationFixture(); await openAssociation(h); verifyAssociation(h);
  h.intervals.find(timer => timer.delay === 3000).fn();
  h.take('/api/devices').resolve({devices: [
    {key: 'pending', label: '待识别', alive: true, serial: '', connection_id: 'new-generation'}]});
  await drain(); h.get('ia-confirm').click();
  assert.equal(h.get('identity-association-dialog').open, false);
  assert.equal(h.requests.filter(r => r.url === '/api/task-start').length, 1);
});

test('archive confirmation failure or lost submission never reopens or replays the confirmation', async () => {
  for (const lost of [false, true]) {
    const h = await associationFixture(); await openAssociation(h); verifyAssociation(h);
    h.get('ia-confirm').click();
    const start = h.take('/api/task-start');
    if (lost) start.reject(new Error('submission response lost'));
    else start.resolve({ok: true, task: { ...associationFailure(), id: 'confirm-failed' }});
    await drain();
    assert.equal(h.get('identity-association-dialog').open, false);
    assert.equal(h.requests.filter(r => r.url === '/api/task-start').length, 2);
    assert.ok(h.get('d-status').textContent.includes('请求失败'));
    assert.equal(h.timer(2000), undefined);
  }
});

test('repeated identify clicks share one request and never replace an open offer', async () => {
  const h = await associationFixture();
  h.get('b-identify').click(); h.get('b-identify').click();
  assert.equal(h.requests.filter(r => r.url === '/api/task-start').length, 1);
  h.take('/api/task-start').resolve({ok: true, task: associationFailure()});
  await drain(); verifyAssociation(h);
  h.get('b-identify').click();
  assert.equal(h.get('identity-association-dialog').open, true);
  assert.equal(h.requests.filter(r => r.url === '/api/task-start').length, 1);
  h.get('ia-confirm').click();
  assert.equal(h.take('/api/task-start').body.actor, 'web');
});

test('a confirmation arriving after a new serial connection cannot promote the new board', async () => {
  const h = await associationFixture(); await openAssociation(h); verifyAssociation(h);
  h.get('ia-confirm').click();
  const submitted = h.take('/api/task-start');
  h.intervals.find(timer => timer.delay === 3000).fn();
  h.take('/api/devices').resolve({devices:[{key:'pending', label:'待识别', dev:'COM5',
    alive:true, serial:'', connection_id:'replacement-at-same-port'}]});
  await drain();
  submitted.resolve({ok:true, task:{id:'late-confirm', state:'completed',
    result:{ok:true, serial:'SN-OLD', device_key:'old-board'}}});
  await drain();
  assert.notEqual(h.get('d-name').textContent, 'old-board');
  assert.ok(!h.get('d-status').textContent.includes('识别完成'));
  assert.equal(h.requests.filter(r => r.url === '/api/task-start').length, 2);
});

test('confirmed identity uses the live port when the archive sorts before the pending connection', async () => {
  const h = harness();
  h.take('/api/devices').resolve({devices:[
    {key:'old-board', label:'saved alias', serial:'SN-OLD', alive:false},
    {key:'pending', label:'待识别', dev:'COM5', alive:true, serial:'', connection_id:'connection-A'}
  ]});
  await drain(); h.select('pending'); await openAssociation(h); verifyAssociation(h);
  h.get('ia-confirm').click();
  h.take('/api/task-start').resolve({ok:true, task:{id:'confirmed', state:'completed',
    result:{ok:true, serial:'SN-OLD', device_key:'old-board'}}});
  await drain();
  assert.equal(h.get('d-name').textContent, 'saved alias');
  assert.equal(h.get('d-dev').textContent, 'COM5');
  h.get('b-probe-settings').click();
  assert.match(h.take('/api/probe-settings').url, /connection_id=connection-A/);
});

test('a directory promotion before its task receipt keeps only the matching archive and connection', async () => {
  for (const returnedSerial of ['SN-OLD', 'unrelated']) {
    const h = await associationFixture(); await openAssociation(h); verifyAssociation(h);
    h.get('ia-confirm').click();
    const submitted = h.take('/api/task-start');
    h.intervals.find(timer => timer.delay === 3000).fn();
    h.take('/api/devices').resolve({devices:[{key:'old-board', label:'saved archive', dev:'COM5',
      alive:true, serial:'SN-OLD', connection_id:'connection-A'}]});
    await drain();
    assert.equal(h.get('d-name').textContent, 'saved archive');
    submitted.resolve({ok:true, task:{id:'archive-confirmed', state:'completed',
      result:{ok:true, serial:returnedSerial, device_key:'old-board'}}});
    await drain();
    assert.equal(h.get('d-status').textContent.includes('识别完成'), returnedSerial === 'SN-OLD');
    assert.equal(h.get('identity-association-dialog').open, false);
    assert.equal(h.requests.filter(r => r.url === '/api/task-start').length, 2);
  }
});

function englishI18n(onObserve) {
  const root = {nodeType: 1, childNodes: [], getAttribute: () => null};
  const translated = {navigator: {language: 'en-US'},
    document: {documentElement: root, querySelectorAll: () => []},
    MutationObserver: class {constructor(callback) { onObserve?.(callback); } observe() {}},
    CustomEvent: class {}, dispatchEvent() {}};
  translated.window = translated;
  vm.runInNewContext(fs.readFileSync(path.join(__dirname, '..', 'static/i18n.js'), 'utf8'), translated);
  return translated.DeckLabI18n;
}

test('pair-only status sentences are translated in English', async () => {
  const i18n = englishI18n();
  for (const sentence of ['USB 已出现，正在核对串口回显…',
    'USB 和串口已配对，板号待定。串口登录识别后会补上板号。']) {
    const english = i18n.translate(sentence);
    assert.notEqual(english, sentence, sentence);
    assert.doesNotMatch(english, /[一-鿿]/, sentence + ' kept Chinese text');
  }
});

test('archive confirmation copy is translated while board metadata remains literal', async () => {
  const root = {nodeType: 1, childNodes: [], getAttribute: () => null};
  const translated = {navigator: {language: 'en-US'},
    document: {documentElement: root, querySelectorAll: () => []},
    MutationObserver: class {observe() {}}, CustomEvent: class {}, dispatchEvent() {}};
  translated.window = translated;
  vm.runInNewContext(fs.readFileSync(path.join(__dirname, '..', 'static/i18n.js'), 'utf8'), translated);
  assert.equal(translated.DeckLabI18n.translate('关联已有设备档案'), 'Link existing board archive');
  assert.equal(translated.DeckLabI18n.translate('与上一步合批'), 'Group with previous step');
  assert.equal(translated.DeckLabI18n.translate('第 2–9 步共用一个 TitanX 计划'), 'Steps 2–9 share one TitanX plan');
  assert.equal(translated.DeckLabI18n.translate('TitanX 第 1 批 · 第 2 项 · '), 'TitanX Group 1 · Case 2 · ');
  assert.equal(translated.DeckLabI18n.translate('TitanX 合批 · 8 项'), 'TitanX group · 8 cases');
  assert.equal(translated.DeckLabI18n.translate('确认关联并重新识别'), 'Confirm link and identify again');
  assert.equal(translated.DeckLabI18n.translate('核实说明'), 'Verification details');
  const h = await associationFixture(); await openAssociation(h);
  for (const id of ['ia-port', 'ia-board', 'ia-serial', 'ia-last']) {
    assert.equal(h.get(id).getAttribute('data-i18n-ignore'), '');
  }
});

test('task history recovers progress on a fresh page and cancels only the selected board', async () => {
  const h = harness();
  h.take('/api/devices').resolve({devices: [{key: 'A', label: 'A', alive: true,
    serial: '', connection_id: 'connection-A'}]});
  await drain(); h.select('A');
  const history = h.take('/api/tasks');
  assert.equal(new URL(history.url, 'http://fixture').searchParams.get('connection_id'), 'connection-A');
  const running = {tasks: [{id: 'existing', kind: 'identify', state: 'running', actor: 'agent',
    created: 1, progress: {done: 1, total: 3, phase: 'probing'}, targets: []}]};
  history.resolve(running);
  await drain();
  const row = h.get('d-tasks').children[0];
  assert.ok(row.children[0].children[0].textContent.includes('执行中'));
  assert.equal(row.children[0].children[2].value, 1);
  const cancel = row.children[1].children[0];
  cancel.click();
  assert.equal(h.take('/api/task-cancel').body.id, 'existing');
  h.get('task-refresh').click();
  h.take('/api/tasks').resolve(running);
  await drain();
  assert.equal(h.get('d-tasks').children[0].children[1].children[0], cancel);
  assert.equal(cancel.disabled, true, 'refresh keeps cancellation disabled while its request is in flight');
  cancel.click();
  assert.equal(h.requests.filter(r => r.url === '/api/task-cancel').length, 1);
  assert.equal(h.requests.filter(r => r.url === '/api/task-start').length, 0);
});

test('command session history reads one page and validates the original command before opening', async () => {
  const h = harness();
  h.take('/api/devices').resolve({devices:['A','B'].map(key =>
    ({key,label:key,serial:'SN-'+key,connection_id:'uart-'+key,alive:true}))});
  await drain(); h.select('A');
  const id = 'a'.repeat(24), child = 'b'.repeat(24);
  const lease = {lease_channel:'ssh', lease_generation:42, session_name:'watch'};
  const parent = {id,kind:'command-session',actor:'agent',state:'running',...lease,progress:{phase:'waiting'},
    result:{command_count:11,successful_commands:10,unknown_commands:1}, targets:[{serial:'SN-A',connection_id:'old-connection'}]};
  const item = {index:11,id:child,kind:'ssh-command',request_id:'request-last',outcome:'unknown',state:'failed',exit_code:null};
  const task = {...item, command_session_id:id, command_index:11, targets:parent.targets, ...lease,
    result:{ssh_receipt:{command:'true',state:'unconfirmed',identity_channel:'uart',transport_reused:true}}};
  h.take('/api/tasks').resolve({tasks:[parent]}); await drain();
  const nodes = el => [el, ...(el.children || []).flatMap(nodes)];
  const button = text => nodes(h.get('d-tasks')).find(el => el.textContent === text && el.click);
  assert.match(h.get('d-tasks').textContent,/命令会话.*等待下一条命令.*结果未知 1/);
  assert.match(h.get('d-tasks').textContent,/SSH 命令会话 #42 watch/);
  assert.equal(button('取消'),undefined);
  button('查看命令').click();
  const page = h.take('/api/task');
  const params = new URL(page.url,'http://fixture').searchParams;
  assert.deepEqual(['id','serial','commands_after','commands_limit'].map(k=>params.get(k)),[id,'SN-A','10','10']);
  page.resolve({task:parent,command_page:{commands:[item],next_after:11,has_more:false}}); await drain();
  assert.match(h.get('d-tasks').textContent,/#11 · SSH · 结果未知.*request-last/);
  button('查看回执').click();
  h.take('/api/task').resolve({task:{...task,command_index:2}}); await drain();
  assert.match(h.get('d-tasks').textContent,/命令回执与请求不匹配/);
  for (const changed of [{lease_channel:'serial'}, {lease_generation:43}, {session_name:'peer'}]) {
    button('查看回执').click();
    h.take('/api/task').resolve({task:{...task,...changed}}); await drain();
    assert.match(h.get('d-tasks').textContent,/命令回执与请求不匹配/);
  }
  button('查看回执').click();
  h.take('/api/task').resolve({task:{...task,targets:[{serial:'SN-A',connection_id:'uart-A'}]}}); await drain();
  assert.match(h.get('d-tasks').textContent,/命令回执与请求不匹配/);
  button('查看回执').click();
  const original = h.take('/api/task');
  assert.equal(new URL(original.url,'http://fixture').searchParams.get('id'),child);
  original.resolve({task}); await drain();
  assert.match(h.get('adb-command-dialog').textContent,/命令 #11.*SSH 命令会话 #42 watch.*身份核对通路 · 串口.*已复用 SSH 连接/);
  button('上一页').click();
  const previous = h.take('/api/task');
  assert.match(previous.url,/commands_after=0/);
  h.select('B'); await drain();
  h.take('/api/tasks').resolve({tasks:[]}); await drain();
  previous.resolve({task:parent,command_page:{commands:[{...item,index:1}],next_after:1,has_more:true}}); await drain();
  assert.doesNotMatch(h.get('d-tasks').textContent,/request-last|命令会话/);
  assert.equal(h.requests.filter(r => r.url === '/api/task-start').length,0);
});

test('cancel in a command session targets only the in-flight command', async () => {
  const h = harness();
  h.take('/api/devices').resolve({devices:[{key:'A',label:'A',serial:'SN-A',connection_id:'uart-A',alive:true}]});
  await drain(); h.select('A');
  const child = 'e'.repeat(24);
  h.take('/api/tasks').resolve({tasks:[{id:'a'.repeat(24),kind:'command-session',state:'running',actor:'agent',
    result:{command_count:3,successful_commands:2,active_command_id:child}}]});
  await drain();
  const actions = h.get('d-tasks').children[0].children[1].children;
  actions.find(b=>b.textContent==='取消当前命令').click();
  assert.equal(h.take('/api/task-cancel').body.id,child);
  assert.equal(h.requests.filter(r => r.url === '/api/input-release').length,0);
});

test('TitanX list binds its project to the current board, ignores superseded replies and refreshes without a stale project', async () => {
  const h = harness({boardTests:true});
  h.take('/api/access').resolve({case_library_admin:true});
  h.take('/api/devices').resolve({devices:['A','B'].map(key=>({key,label:key,serial:'SN-'+key,connection_id:'uart-'+key,alive:true}))});
  await drain(); h.select('A');
  h.get('b-board-tests').click(); await drain();
  h.take('/api/board-test-cases').resolve({cases:[]});
  h.take('/api/tasks',r=>r.url.includes('history=cases')).resolve({tasks:[]});
  await drain();
  const node = suffix => h.get('board-tests-team-'+suffix);
  const read = () => h.take('/api/team-test-cases');
  const params = req => Object.fromEntries(new URL(req.url,'https://example.test').searchParams);
  const page = project => ({configured:true,personal:true,page:1,page_size:20,total:1,project,
    projects:[{code:'K1',name:'工程样机'},{code:'K3',name:'K3'}],cases:[{id:1,code:'CASE',name:project+' 用例'}]});
  const choose = project => {
    node('project-filter').value = project;
    node('project-filter').emit('change');
    return read();
  };
  node('tab').click(); await drain();
  const first = read();
  assert.deepEqual(params(first),{key:'A',serial:'SN-A',connection_id:'uart-A',view:'cases',page:'1',name:''});
  first.resolve(page('K3')); await drain();
  const old = choose('K1');
  const current = choose('K3');
  assert.equal(params(old).project,'K1');
  assert.equal(params(current).project,'K3');
  assert.equal(old.options.signal.aborted,true);
  current.resolve(page('K3')); await drain();
  old.resolve(page('K1')); await drain();
  assert.match(node('list').textContent,/K3 用例/);
  choose('K1').resolve(page('K3')); await drain();
  assert.match(node('status').textContent,/所选项目不符/);
  assert.equal(node('list').textContent,'');
  node('retry').click(); await drain();
  const refreshed = read();
  assert.deepEqual(params(refreshed),params(first));
  h.select('B'); await drain();
  refreshed.resolve(page('K3')); await drain();
  assert.equal(node('list').textContent,'');
  assert.match(node('status').textContent,/板卡连接已变化/);
  assert.equal(h.requests.some(r=>r.url.startsWith('/api/task-start')),false);
});

test('legacy TitanX retest receipts keep the original plan and failed round without requesting a new run', async () => {
  const h = harness({boardTests:true});
  h.take('/api/access').resolve({case_library_admin:true});
  h.take('/api/devices').resolve({devices:[{key:'A', label:'A', serial:'SN-A', connection_id:'uart-A', alive:true}]});
  await drain(); h.select('A');
  const task = {id:'c'.repeat(24), kind:'board-test', state:'failed', actor:'web', outcome:'observed', created:1,
    progress:{phase:'team-test-incomplete'}, result:{source:'titanx', platform_device:'fixture',
      case_name:'历史用例', platform_task_id:43, completed_rounds:2, total_rounds:3,
      retry_of:{plan_id:'42',job_id:'job-1',record_id:'84',round:3}}};
  h.take('/api/tasks').resolve({tasks:[task]}); await drain();
  const card = h.get('d-tasks').children[0];
  card.children[1].children.find(button => button.textContent === '查看轮次').click();
  await drain();
  h.take('/api/board-test-cases').resolve({cases:[]});
  h.take('/api/tasks').resolve({tasks:[task]}); await drain();
  h.take('/api/task').resolve({task}); await drain();
  assert.match(h.get('board-tests-result').textContent, /计划 #43.*复测 TitanX 原计划 42 · 第 3 轮 · 失败记录 84.*通过 2 轮/);
  assert.equal(h.requests.some(req => req.url.includes('view=retry') || req.url.startsWith('/api/task-start')), false);
});

test('TitanX plans show the same acknowledged phase in task history and the case library', async () => {
  const h = harness({boardTests:true});
  h.take('/api/access').resolve({case_library_admin:true,collaborator:{role:'maintainer'}});
  h.take('/api/devices').resolve({devices:[{key:'A', label:'A', serial:'SN-A', connection_id:'uart-A', alive:true}]});
  await drain(); h.select('A');
  const task = {id:'a'.repeat(24), kind:'team-plan', state:'running', actor:'web', outcome:'issued', created:1,
    progress:{phase:'waiting-team-plan', done:0, total:2}, result:{source:'titanx', personal:true,
      execution_mode:'ai_visual', platform_task_id:42, platform_device:'pc-test:1', case_name:'桌面示例'}};
  const phases = {
    'creating-team-plan':'正在创建 TitanX 计划', 'verifying-team-plan':'正在核对 TitanX 计划、用例和板卡',
    'starting-team-plan':'正在请求 TitanX 启动计划', 'waiting-team-plan':'已启动，等待 TitanX 返回原计划结果',
    'reading-team-results':'正在读取 TitanX 各轮结果', 'team-test-completed':'TitanX 全部轮次通过',
    'team-test-incomplete':'TitanX 计划未通过，请核对逐轮结果',
  };
  for (const [phase, label] of Object.entries(phases)) assert.equal(h.tasks.phaseLabel(phase), label);
  h.take('/api/tasks').resolve({tasks:[task]}); await drain();
  const card = h.get('d-tasks').children[0];
  assert.ok(card.textContent.includes(phases[task.progress.phase]));
  assert.match(card.textContent, /请在 TitanX 停止计划 42/);
  card.children[1].children.find(button => button.textContent === '查看轮次').click();
  await drain();
  assert.equal(h.requests.some(req => req.url.includes('test_cases=1')), false, 'a receipt never needs live ADB');
  h.take('/api/board-test-cases').resolve({cases:[]});
  h.take('/api/tasks').resolve({tasks:[task]}); await drain();
  h.take('/api/task').resolve({task}); await drain();
  const summary = () => h.get('board-tests-result').textContent;
  assert.ok(summary().includes(phases[task.progress.phase]));
  assert.doesNotMatch(summary(), /通过|creating-team-plan/);
  assert.equal(h.get('board-tests-cancel').hidden, true);
  h.get('board-tests-plan-log').click(); await drain();
  assert.equal(h.requests.some(r => r.url.includes('view=groups')), false, 'open the pinned plan directly');
  const history = () => h.take('/api/team-test-cases', req => req.url.includes('view=personal-logs'));
  const first = history();
  assert.ok(first.url.includes('plan_id=42') && first.url.includes('task_id=' + task.id));
  const ready = {plan_id:'42', plan_url:'https://example.test/task/taskdetail?id=42',
    job_id:'42_1', running:true, state:'执行中', logs:['开始图形测试'],
    cases:[{id:'81', code:'UI-1', times:2, state:'执行中', name:'桌面示例'}]};
  first.resolve(ready);
  assert.equal(h.requests.some(r => r.url.startsWith('/api/team-test-cases') && !r.taken),false);
  await drain();
  const logs = h.get('board-tests-personal-logs');
  assert.match(logs.textContent, /开始图形测试/);
  assert.match(logs.textContent, /打开 TitanX 计划详情/);
  const findLink = el => el.tagName === 'a' ? el : Array.from(el.children || []).map(findLink).find(Boolean);
  const link = () => findLink(logs);
  assert.equal(link().getAttribute('rel'), 'noopener noreferrer');
  assert.equal(link().getAttribute('href'), ready.plan_url + '&taskCaseId=81');
  h.fire(h.timer(5000)[0]);
  history().resolve({...ready, cases:[{...ready.cases[0], id:'9007199254740993'}]});
  await drain();
  assert.equal(link().getAttribute('href'), ready.plan_url);
  h.fire(h.timer(5000)[0]);
  history().resolve({...ready, plan_url:'https://example.test/task/taskdetail?id=43', running:false});
  await drain();
  assert.doesNotMatch(logs.textContent, /打开 TitanX 计划详情/);
  h.fire(h.timer(1000)[0]);
  const reading = {...task, outcome:'observed', progress:{...task.progress, phase:'reading-team-results'}};
  h.take('/api/task').resolve({task:reading}); await drain();
  assert.ok(summary().includes(phases[reading.progress.phase]));
  assert.doesNotMatch(summary(), /停止原计划|通过/);
  h.fire(h.timer(1000)[0]);
  const failed = {...reading, state:'failed', error:'团队测试未通过，请核对平台作业状态和逐轮结果',
    progress:{...task.progress, phase:'team-test-incomplete', done:1},
    result:{...task.result, completed_rounds:1}};
  h.take('/api/task').resolve({task:failed}); await drain();
  assert.match(summary(), /通过 1 轮 \/ 2/);
  assert.ok(summary().includes(failed.error));
  assert.doesNotMatch(summary(), /全部轮次通过|等待 TitanX/);
  assert.equal(h.timer(1000), undefined);
  assert.equal(h.requests.some(r => r.url === '/api/task-start'), false);
});

test('assistant ADB shares the usual live terminal and there is no separate command form', async () => {
  const h = harness();
  h.take('/api/devices').resolve({devices: [
    {key:'A', label:'Board A', alive:true, serial:'SN-A', connection_id:'uart-A'}
  ]});
  await drain(); h.select('A');
  const setup = h.take('/api/sessions');
  setup.resolve({sessions:[{sid:'serial',kind:'serial'}, {
    sid:'adba12345',kind:'adb',actor:'device-agent/test',alive:true
  }]});
  await drain();
  const tab = h.get('d-tabs').children.find(button => button.textContent.includes('ADB · 设备助手'));
  assert.ok(tab && tab.textContent.includes('只读'));
  tab.click();
  const stream = h.take('/api/session', r => r.url.includes('sid=adba12345'));
  assert.ok(stream.url.includes('key=A'));
  assert.equal(h.requests.some(req => req.url === '/api/task-start'), false);
  const markup = fs.readFileSync(path.join(__dirname, '..', 'index.html'), 'utf8');
  assert.doesNotMatch(markup, /id="(?:b-adb-command|adb-command-form)"/);
});

test('task-panel USB flash action opens its original target, independent of the selected UART', async () => {
  const h = harness({flashCapture: true});
  const current = {id: 'usb-only-original', kind: 'flash', state: 'interrupted', board_targets: [],
    flash_targets: [{target_id: 'original-usb-target', generation: 'initial-bootrom'}]};
  h.take('/api/devices').resolve({devices: [{key:'A', alive:true, serial:'SN-A', connection_id:'connection-A'}]});
  await drain();
  h.select('A');
  h.take('/api/tasks').resolve({tasks:[current]});
  await drain();
  const row = h.get('d-tasks').children[0];
  const receipt = row.children[1].children.find(button => button.textContent === '查看刷机');
  receipt.click();
  await drain();
  assert.deepEqual(h.flashImports, []);
  h.take('/api/access').resolve({collaborator:{role:'observer'}, flashing_enabled:true});
  await drain();
  assert.equal(h.get('board-flash-actions').textContent, '');
  receipt.click();
  await drain();
  assert.equal(h.flashCalls.length, 1);
  assert.equal(h.flashCalls[0][0].target_id, 'original-usb-target');
  assert.equal(h.flashCalls[0][0].target_generation, 'initial-bootrom');
  assert.equal(h.flashCalls[0][1].id, current.id);
  assert.equal('key' in h.flashCalls[0][0], false, 'never associate it with an unrelated current UART');
  assert.equal(h.requests.some(request => request.url === '/api/task-start'), false);
});

test('flash actions require a successful access check, including for an empty USB-only directory', async () => {
  for (const [status, access, enabled] of [
    [401, {}, false], [403, {}, false], [200, [], false],
    [200, {flashing_enabled:false}, false], [200, {flashing_enabled:'false'}, false],
    [200, {collaborator:{role:'operator'}}, false],
    [200, {grant_scope:'device', grant_role:'maintainer', maintainer_recovery_authorized:true}, true],
    [200, {collaborator:{role:'maintainer'}, flashing_enabled:true}, true],
    [200, {collaborator:{role:'maintainer'}, maintenance_browser_session:true, fleet_allocation_id:'sample'}, true],
    [200, {board_recovery_authorized:true}, true], [200, {}, true],
  ]) {
    const h = harness({flashCapture:true});
    const controls = () => [
      !!h.findId(h.get('directory-flash-actions'), 'b-usb-direct-flash'),
      !!h.findId(h.get('board-flash-actions'), 'b-flash'),
      h.get('grid').textContent.includes('只接了刷机线'),
    ];
    h.take('/api/devices').resolve({devices:[]});
    await drain();
    assert.deepEqual(controls(), [false, false, false]);
    h.take('/api/access').resolve(access, status);
    await drain();
    assert.deepEqual(controls(), [enabled, enabled, enabled]);
    assert.deepEqual(h.flashImports, []);
  }
});

test('a transient initial access failure gets one retry, a denial waits for the normal poll', async () => {
  for (const status of [503, 403]) {
    const h = harness({flashCapture:true});
    h.take('/api/access').resolve({}, status);
    await drain();
    h.take('/api/devices').resolve({devices:[]});
    await drain();
    assert.equal(h.get('directory-flash-actions').textContent, '');
    if (status === 403) {
      assert.equal(h.requests.filter(r => r.url === '/api/access').length, 1);
      h.intervals.find(item => item.delay === 20000).fn();
    }
    h.take('/api/access').resolve({flashing_enabled:true});
    await drain();
    assert.match(h.get('directory-flash-actions').textContent, /仅接 USB 刷机/);
    assert.deepEqual(h.flashImports, []);
  }
});

test('the workbench retries a failed flash module and reuses the loaded controller', async () => {
  const h = harness({flashCapture:'retry'});
  h.take('/api/access').resolve({});
  h.take('/api/devices').resolve({devices: []});
  await drain();
  assert.deepEqual(h.flashImports, []);
  h.get('b-flash-discover').click();
  await drain();
  assert.equal(h.flashCalls.length, 0);
  assert.match(h.get('share-status').textContent, /无法加载刷机工作区/);
  h.get('b-flash-discover').click();
  await drain();
  assert.deepEqual(h.flashCalls[0], [null, null, true, 'normal']);
  h.get('b-fast-flash').click();
  assert.deepEqual(h.flashCalls[1], [null, null, true, 'fast']);
  assert.deepEqual(h.flashImports, ['/static/flashing.js', '/static/flashing.js?retry=1']);
});

test('flash wiring shortcuts show pending ports or the station overview without selecting a device or starting a task', async () => {
  let flash;
  const h = harness({flashCapture:true, flashOptions:config=>{ flash=config; }});
  h.take('/api/access').resolve({board_recovery_authorized:true});
  const devices = [{key:'A', serial:'SN-A', label:'A', alive:true, state:'online', connection_id:'a'},
    ...['first', 'second'].map(key=>({key, label:key, alive:true, state:'pending', connection_id:key}))];
  h.take('/api/devices').resolve({devices}); await drain();
  h.get('b-flash-discover').click(); await drain();
  h.select('A');
  h.get('device-search').value='A'; h.get('device-search').emit('input');
  const before = h.terminals.length, start = h.requests.length;
  flash.openPendingPorts('SN-A · ESPHome controller-1 · 槽位 1');
  assert.match(h.get('share-status').textContent, /SN-A.*controller-1.*槽位 1/);
  assert.equal(h.get('device-search').value, '');
  assert.deepEqual(h.get('grid').children.map(item=>item.dataset.key).sort(), ['first','second']);
  assert.equal(h.terminals.length, before);
  assert.ok(!h.requests.slice(start).some(r=>r.url === '/api/control-slots'));
  flash.openWiring();
  h.take('/api/control-slots', r=>h.requests.indexOf(r) >= start && r.body.action === 'list' && !r.body.serial).resolve({
    revision:'fixture', boards:[], controllers:[], connections:[], bindings:[], serial_controllers:[]});
  await drain();
  assert.match(h.document.body.children.at(-1).textContent, /工位接线/);
  assert.ok(!h.requests.some(r=>['/api/task-start','/api/identify-batch','/api/usb-download-resolve'].includes(r.url)
    || r.url === '/api/control-slots' && r.body.action !== 'list'));
});

test('flash wiring shortcuts locate only a freshly matched network origin, controller, slot and board', async () => {
  const first = {origin:'https://a.example.test', key:'A/2', serial:'ONE'};
  const target = {origin:'https://b.example.test', key:'B/2', serial:'TWO'};
  for (const changed of [null, {key:'B/1'}, {origin:first.origin}, {serial:'OTHER'}, {suspended_on:'example-port'}]) {
    let flash;
    const h = harness({flashCapture:true, flashOptions:config=>{ flash=config; }});
    h.take('/api/access').resolve({board_recovery_authorized:true});
    h.take('/api/devices').resolve({devices:[]}); await drain();
    h.get('b-flash-discover').click(); await drain();
    const start = h.requests.length;
    flash.openWiring(target);
    h.take('/api/control-slots', r=>h.requests.indexOf(r) >= start && r.body.action === 'list').resolve({
      revision:'example', boards:[], serial_controllers:[], connections:[first.origin,target.origin],
      controllers:[{id:'A',origin:first.origin},{id:'B',origin:target.origin}], bindings:[first,{...target,...changed}]});
    await drain();
    const dialog = h.document.body.children.at(-1);
    const descendants = node => [node, ...(node.children || []).flatMap(descendants)];
    const byId = id => descendants(dialog).find(node=>node.getAttribute?.('id') === id);
    const address = descendants(dialog).find(node=>node.getAttribute?.('type') === 'url');
    assert.equal(address.value, changed ? '' : target.origin);
    assert.equal(byId('wiring-batch-controller').value, changed ? '' : 'B');
    assert.match(dialog.textContent, changed ? /无法确认原接线.*重新选择/ : /TWO.*b.example.test.*B\/2.*自行选择/);
    assert.equal(byId('wiring-batch-slot-2'), undefined);
    assert.ok(!h.requests.slice(start).some(r=>['/api/identify-batch','/api/task-start'].includes(r.url)
      || r.url === '/api/control-slots' && r.body.action !== 'list'));
    if (!changed) {
      byId('wiring-batch-scan').click();
      const {body} = h.take('/api/control-slots', r=>r.body.action === 'discover');
      assert.equal(body.origin, target.origin);
      assert.equal(body.controller, 'B');
      assert.equal(body.token, '');
    }
  }
});

test('without native popovers the workbench still starts and flash menus open and dismiss', async () => {
  const h = await setup({flashCapture:true});
  h.take('/api/access').resolve({});
  await drain();
  const trigger = h.get('b-home-flash-menu'), menu = h.get('home-flash-menu');
  const open = () => menu.matches('[data-menu-open]');
  let focused = false, positions = 0;
  menu.id = 'home-flash-menu';
  menu.contains = target => target === menu;
  trigger.focus = () => { focused = true; };
  trigger.closest = selector => selector === 'button[popovertarget]' ? trigger : null;
  trigger.getBoundingClientRect = () => { positions++; return {top:32, bottom:54, right:320}; };
  h.document.querySelector = selector => {
    assert.doesNotMatch(selector, /:popover-open/);
    if (selector === '[popovertarget="home-flash-menu"]') return trigger;
    return selector === '.action-menu[popover][data-menu-open]' && open() ? menu : null;
  };
  h.document.querySelectorAll = selector => {
    assert.doesNotMatch(selector, /:popover-open/);
    return selector === '.action-menu[popover][data-menu-open]' && open() ? [menu] : [];
  };
  const click = target => h.document.emit('click', {target});
  click(trigger);
  assert.equal(open(), true);
  assert.equal(trigger.getAttribute('aria-expanded'), 'true');
  h.resize();
  assert.ok(positions >= 2);
  click(menu);
  assert.equal(open(), true);
  h.document.emit('keydown', {key:'Escape', preventDefault() {}, stopImmediatePropagation() {}});
  assert.ok(focused);
  assert.equal(trigger.getAttribute('aria-expanded'), 'false');
  click(trigger); click(trigger);
  assert.equal(open(), false);
  click(trigger); click(h.document.body);
  assert.equal(open(), false);
  assert.deepEqual(h.flashCalls, []);
  click(trigger);
  menu.emit('click', {type:'click', currentTarget:menu, target:{closest:() => h.get('b-flash-discover')}});
  assert.equal(open(), false);
});

test('workbench launchers preserve USB-only and selected-board flashing scopes', async () => {
  const h = harness({flashCapture:true});
  h.take('/api/access').resolve({});
  const devices = ['A', 'B'].map(key => ({
    key, label:key, alive:true, serial:'SN-' + key, connection_id:'connection-' + key
  }));
  h.take('/api/devices').resolve({devices});
  await drain();
  h.get('b-usb-direct-flash').click();
  await drain();
  assert.deepEqual(h.flashCalls.splice(0)[0], [null, null, 'usb', 'normal']);
  h.select('B');
  h.get('b-device-usb-flash').click();
  assert.deepEqual(h.flashCalls.splice(0)[0], [null, null, 'usb', 'normal'], 'USB-only entry must forget the selected serial device');
  h.get('b-home').click();
  for (const [home, board, flow] of [
    ['b-flash-discover', 'b-flash', 'normal'],
    ['b-fast-flash', 'b-device-fast-flash', 'fast'],
    ['b-ram-boot', 'b-device-ram-boot', 'ram'],
  ]) {
    const action = h.get(board);
    action.click();
    assert.equal(h.flashCalls.length, 0, 'board action requires a selected board');
    h.get(home).click();
    await drain();
    assert.deepEqual(h.flashCalls.splice(0)[0], [null, null, true, flow]);
    h.select('B');
    assert.equal(h.get(board), action, 'selecting another board does not replace the action');
    action.click();
    const [[target, task, discover, selectedFlow]] = h.flashCalls.splice(0);
    assert.deepEqual([target.key, target.connection_id, task, discover, selectedFlow],
      ['B', 'connection-B', null, false, flow]);
    h.get('b-home').click();
  }
  assert.equal(h.requests.some(request => request.url === '/api/task-start'), false);
});

function copyHarness() {
  const h = harness({transfer: true});
  const boards = ['A', 'B'].map(key => ({key, alive: true, serial: 'SN-' + key, connection_id: 'connection-' + key}));
  h.transfer.open(boards[0], boards);
  h.get('ft-mode').value = 'copy'; h.get('ft-mode').emit('change');
  h.get('ft-target-device').value = 'B'; h.get('ft-target-device').emit('change');
  h.get('ft-source').value = '/source'; h.get('ft-source').emit('input');
  h.get('ft-target').value = '/target'; h.get('ft-target').emit('input');
  return h;
}
function runningCopy() {
  return {id: 'copy-task', kind: 'file-copy', state: 'running', progress: {done: 20, total: 100, phase: 'copying'}};
}
function completedCopy() {
  return {id: 'copy-task', state: 'completed', progress: {done: 100, total: 100},
    result: {ok: true, size: 100, sha256: 'digest', rate_diagnostics: {effective_kib_s: 8, source_kib_s: 13, destination_kib_s: 8}}};
}
const transferContract = {channels: ['serial', 'adb', 'ssh'], automatic_fallback: false, channel_parameter: 'channel',
  copy_channel_parameters: ['source_channel', 'destination_channel']};

test('transfer history shows two endpoints, durable progress and the final outcome without opening a shell', async () => {
  const h = copyHarness();
  h.get('ft-history').click();
  const history = h.take('/api/tasks', req => req.url.includes('category=file-transfer'));
  assert.equal(new URL(history.url, 'http://example.test').searchParams.get('target_serial'), 'SN-A');
  const started = 1785371234;
  const receipt = {direction:'copy', total_bytes:100,
    source:{kind:'board', device:'A', serial:'SN-A', channel:'adb', path:'/from.bin',
      state:'running', started_at:started, bytes:25, verified_bytes:0},
    destination:{kind:'board', device:'B', serial:'SN-B', channel:'ssh', path:'/to.bin',
      state:'running', started_at:started + 1, attempted_bytes:20, bytes:18, verified_bytes:0},
    stages:[{phase:'checking', at:started - 1}, {phase:'copying', at:started}]};
  const copy = {...runningCopy(), created:started - 1, actor:'web', progress:{...runningCopy().progress, transfer:receipt}};
  history.resolve({tasks:[copy]}); await drain();
  assert.equal(h.get('ft-review-dialog').open, true);
  assert.equal(h.get('ft-review-operation').textContent, '板间复制');
  const [from, to] = h.get('ft-review-endpoints').children;
  assert.match(from.textContent, /USB ADB.*SN-A.*from\.bin.*25 B/);
  assert.match(to.textContent, /SSH.*SN-B.*to\.bin.*20 B.*18 B/);
  assert.equal(h.get('ft-review-meter').value, 20);
  assert.match(h.get('ft-review-details').textContent, /USB ADB → SSH.*经控制机中转.*copy-task/);
  assert.equal(h.get('ft-review-timeline').children.length, 4);

  const poll = h.take('/api/task');
  assert.equal(new URL(poll.url, 'http://example.test').searchParams.get('id'), 'copy-task');
  assert.doesNotMatch(poll.url, /(?:\?|&)serial=/);
  const sha256 = 'd'.repeat(64);
  const final = {...completedCopy(), kind:copy.kind, created:copy.created, updated:started + 5, actor:copy.actor};
  final.result.sha256 = sha256;
  final.result.transfer = {...receipt, sha256,
    source:{...receipt.source, state:'complete', bytes:100, verified_bytes:100, finished_at:started + 3},
    destination:{...receipt.destination, state:'complete', bytes:100, verified_bytes:100, finished_at:started + 5}};
  poll.resolve({task:final}); await drain();
  assert.equal(h.get('ft-review-state').textContent, '已完成');
  assert.equal(h.get('ft-review-progress').hidden, true);
  assert.match(h.get('ft-review-details').textContent, new RegExp(sha256));
  assert.match(h.get('ft-review-details').textContent, /8\.0 KB\/s.*13\.0 KB\/s/);
  assert.ok(h.get('ft-review-timeline').textContent.includes('目标文件传输并校验完成'));
  h.get('ft-review-list').children[0].children[0].click();
  assert.equal(h.get('ft-review-state').textContent, '已完成');
  assert.equal(h.requests.filter(r => r.url.startsWith('/api/task?')).length, 1);
  assert.equal(h.requests.some(r => /\/api\/(?:task-start|session|serial|ssh|adb)(?:[?/]|$)/.test(r.url)), false);
});

test('transfer review keeps saved records separate from stale polling and labels older archive data', async () => {
  const h = copyHarness();
  const copy = {...runningCopy(), cancel_requested:true};
  h.transfer.review({key:'A', serial:'SN-A'}, copy);
  const pending = h.take('/api/task');
  assert.equal(h.get('ft-review-status').textContent, '已请求取消');
  const legacy = {id:'old-download', kind:'file-download', state:'completed', targets:[{serial:'SN-B'}],
    result:{channel:'ssh', size:0, path:'/empty.bin', artifact_id:'file', name:'来源端.bin'}};
  h.transfer.review({key:'B', serial:'SN-B'}, legacy);
  pending.resolve({task:{...copy, state:'cancelled', error:'transfer aborted'}}); await drain();
  assert.equal(h.get('ft-review-operation').textContent, '下载文件');
  assert.match(h.get('ft-review-endpoints').textContent, /SN-B.*empty\.bin.*控制机/);
  assert.match(h.get('ft-review-details').textContent, /old-download.*0 B/);
  assert.equal(h.get('ft-review-stages').hidden, true);
  assert.equal(h.get('ft-review-status').hidden, true);
  assert.equal(new URL(h.get('ft-review-download').href, 'http://example.test').searchParams.get('serial'), 'SN-B');
  const host = h.get('ft-review-endpoints').children[1];
  assert.equal(host.children.find(child => child.tagName === 'code').textContent, '来源端.bin');
  assert.equal(host.children.find(child => child.tagName === 'code').getAttribute('data-i18n-ignore'), '');

  h.transfer.review({key:'B', serial:'SN-B'}, {...legacy, id:'old-copy', kind:'file-copy',
    targets:[{serial:'SN-A'}, {serial:'SN-B'}], result:{source_device:'A', destination_device:'B', path:'/to.bin'}});
  assert.match(h.get('ft-review-endpoints').textContent, /来源端A目标端B\/to\.bin/);
  assert.match(h.get('ft-review-details').textContent, /关联板卡SN-A · SN-B/);
  assert.equal(h.get('ft-review-download').hidden, true);
});

test('transfer review distinguishes cancelled or failed writes from verified destination bytes', () => {
  const h = copyHarness();
  const transfer = {direction:'upload', total_bytes:100, failed_side:'destination', failed_operation:'writing',
    source:{kind:'host', name:'input.bin', state:'stopped', bytes:40, verified_bytes:0},
    destination:{kind:'board', device:'A', serial:'SN-A', channel:'adb', path:'/to.bin',
      state:'failed', attempted_bytes:40, bytes:0, verified_bytes:0}};
  for (const state of ['failed', 'cancelled']) {
    transfer.destination.state = state;
    h.transfer.review({key:'A', serial:'SN-A'}, {id:'upload-aborted', kind:'file-upload', state,
      error:'board write stopped', progress:{phase:'uploading', transfer}});
    assert.match(h.get('ft-review-details').textContent, state === 'failed' ? /出错位置目标端 · 写入阶段/ : /取消位置目标端 · 写入阶段/);
    assert.match(h.get('ft-review-endpoints').textContent, /尝试传输40 B已接收0 B已校验0 B/);
    assert.equal(h.get('ft-review-status').textContent, 'board write stopped');
    assert.equal(h.get('ft-review-progress').hidden, true);
    assert.equal(h.get('ft-review-download').hidden, true);
    assert.doesNotMatch(h.get('ft-review-details').textContent, /SHA-256/);
  }
});

function uploadHarness() {
  const h = copyHarness();
  h.get('ft-mode').value = 'upload'; h.get('ft-mode').emit('change');
  h.get('ft-file').files = [{name: 'image.bin', size: 3,
    slice: () => ({arrayBuffer: async () => new Uint8Array([1, 2, 3]).buffer})}];
  h.get('ft-file').emit('change');
  return h;
}
async function stageBrowserUpload(h) {
  h.take('/api/artifact-create').resolve({artifact: {id: 'stage'}}); await drain();
  const append = h.take('/api/artifact-append');
  assert.equal(append.body.serial, 'SN-A');
  assert.equal(append.body.offset, 0);
  assert.equal(append.body.data_b64, 'AQID');
  append.resolve({artifact: {received: 3}}); await drain();
  h.take('/api/artifact-seal').resolve({artifact: {size: 3, sha256: 'a'.repeat(64)}}); await drain();
}

test('browser upload stages before leasing UART and survives closing with its original scope', async () => {
  const h = uploadHarness(); h.get('ft-start').click();
  assert.equal(h.requests.filter(r => r.url === '/api/task-start').length, 0);
  h.get('ft-close').click();
  assert.equal(h.get('file-transfer-dialog').open, false);
  await stageBrowserUpload(h);
  const start = h.take('/api/task-start');
  assert.equal(start.body.kind, 'file-upload');
  assert.equal(start.body.channel, 'serial');
  assert.equal(start.body.artifact_id, 'stage');
  assert.equal(start.body.connection_id, 'connection-A');
  assert.equal(start.body.serial, 'SN-A');
  start.resolve({task: runningCopy()}); await drain();
  h.transfer.open({key: 'B'}, []);
  assert.ok(h.get('ft-board').textContent.startsWith('A'));
  h.take('/api/task').resolve({task: completedCopy()}); await drain();
  assert.ok(h.get('ft-status').textContent.includes('上传完成'));
  assert.equal(h.requests.filter(r => r.url.startsWith('/api/file-transfer/')).length, 0);
});

test('browser preserves explicit ADB upload selection until staged data is submitted', async () => {
  const h = uploadHarness();
  h.get('ft-channel').value = 'adb'; h.get('ft-channel').emit('change');
  h.get('ft-start').click();
  assert.equal(h.get('ft-channel').disabled, true);
  h.take('/api/capabilities').resolve({file_transfer: transferContract});
  await drain();
  await stageBrowserUpload(h);
  const start = h.take('/api/task-start');
  assert.equal(start.body.channel, 'adb');
  start.resolve({task: runningCopy()}); await drain();
  const task = completedCopy();
  task.result.channel = 'adb';
  h.take('/api/task').resolve({task}); await drain();
  assert.ok(h.get('ft-status').textContent.includes('USB ADB'));
  assert.ok(h.get('ft-status').textContent.includes('8.0 KB/s'));
  assert.equal(h.get('ft-channel').disabled, false);
});

test('board transfer labels preparation and verification separately from transfer speed', async () => {
  const h = copyHarness(); h.get('ft-start').click();
  const task = runningCopy();
  const phases = [
    {progress: {phase: 'checking', done: 0, total: 0}, text: '正在准备板端传输'},
    {progress: {phase: 'verifying', done: 100, total: 100}, text: '正在校验文件'},
  ];
  let request = h.take('/api/task-start');
  for (const phase of phases) {
    request.resolve({task: {...task, progress: phase.progress}}); await drain();
    const status = h.get('ft-status').textContent;
    assert.ok(status.includes(phase.text));
    assert.equal(status.includes('速率计算中'), false);
    if (phase.progress.phase === 'verifying') h.fire(h.timer(1000)[0]);
    request = h.take('/api/task');
  }
  request.resolve({task: completedCopy()}); await drain();
});

test('browser dispatches mixed-channel copy with independent source and destination', async () => {
  const h = copyHarness();
  assert.equal(h.get('ft-destination-channel-field').hidden, false);
  h.get('ft-channel').value = 'ssh'; h.get('ft-channel').emit('change');
  h.get('ft-destination-channel').value = 'adb'; h.get('ft-destination-channel').emit('change');
  h.get('ft-start').click();
  h.take('/api/capabilities').resolve({file_transfer: transferContract});
  await drain();
  const start = h.take('/api/task-start');
  assert.equal(start.body.source_channel, 'ssh');
  assert.equal(start.body.destination_channel, 'adb');
  assert.equal(start.body.to_serial, 'SN-B');
  start.resolve({task: runningCopy()}); await drain();
  const task = completedCopy();
  task.result.source_channel = 'ssh';
  task.result.destination_channel = 'adb';
  h.take('/api/task').resolve({task}); await drain();
  assert.ok(h.get('ft-status').textContent.includes('SSH → USB ADB'));
});

test('browser downloads over explicit SSH and keeps the resulting link board-scoped', async () => {
  const h = copyHarness();
  h.get('ft-mode').value = 'download'; h.get('ft-mode').emit('change');
  h.get('ft-channel').value = 'ssh'; h.get('ft-channel').emit('change');
  assert.equal(h.get('ft-destination-channel-field').hidden, true);
  h.get('ft-start').click();
  h.take('/api/capabilities').resolve({file_transfer: transferContract});
  await drain();
  const start = h.take('/api/task-start');
  assert.equal(start.body.kind, 'file-download');
  assert.equal(start.body.channel, 'ssh');
  start.resolve({task: runningCopy()}); await drain();
  const task = completedCopy();
  Object.assign(task.result, {channel: 'ssh', artifact_id: 'receipt-file', name: 'source.txt'});
  h.take('/api/task').resolve({task}); await drain();
  const status = h.get('ft-status');
  assert.ok(status.textContent.includes('SSH'));
  assert.equal(new URL(status.children.find(child => child.tagName === 'a').href, 'http://fixture').searchParams.get('serial'), 'SN-A');
});

test('browser rejects routes unless the collector guarantees explicit channel parameters and no fallback', async () => {
  for (const [makeHarness, advertised] of [
    [uploadHarness, {transport: 'serial'}],
    [uploadHarness, {...transferContract, automatic_fallback: true}],
    [uploadHarness, {...transferContract, channel_parameter: 'transport'}],
    [copyHarness, {...transferContract, copy_channel_parameters: ['channel']}],
  ]) {
    const h = makeHarness();
    h.get('ft-channel').value = 'ssh'; h.get('ft-channel').emit('change');
    h.get('ft-start').click();
    h.take('/api/capabilities').resolve({file_transfer: advertised});
    await drain();
    assert.ok(h.get('ft-status').textContent.includes('当前采集器不支持所选传输通路'));
    assert.equal(h.requests.some(r => r.url === '/api/artifact-create' || r.url === '/api/task-start'), false);
    assert.equal(h.get('ft-start').disabled, false);
  }
});

test('browser upload cancellation during staging deletes staging without writing UART', async () => {
  const h = uploadHarness(); h.get('ft-start').click();
  h.take('/api/artifact-create').resolve({artifact: {id: 'stage'}}); await drain();
  h.get('ft-cancel').click();
  h.take('/api/artifact-append').resolve({artifact: {received: 3}}); await drain();
  const cleanup = h.take('/api/artifact-delete');
  assert.equal(cleanup.body.id, 'stage'); cleanup.resolve({ok: true}); await drain();
  assert.equal(h.requests.filter(r => r.url === '/api/task-start').length, 0);
  assert.ok(h.get('ft-status').textContent.includes('已取消'));
});

test('lost upload submission is neither replayed nor allowed to delete a potentially claimed file', async () => {
  const h = uploadHarness(); h.get('ft-start').click(); await stageBrowserUpload(h);
  const start = h.take('/api/task-start');
  start.reject(new Error('offline')); await drain();
  const lookup = h.take('/api/task');
  assert.equal(new URL(lookup.url, 'http://fixture').searchParams.get('connection_id'), 'connection-A');
  lookup.resolve({error:'task not found'}, 404); await drain();
  assert.ok(h.get('ft-status').textContent.includes('提交结果未确认'));
  assert.ok(h.get('ft-status').textContent.includes(start.body.request_id));
  assert.equal(h.requests.filter(r => r.url === '/api/task-start').length, 1);
  assert.equal(h.requests.filter(r => r.url === '/api/artifact-delete').length, 0);
});

test('lost copy admission looks up the original request, checks both endpoints and follows the same task', async () => {
  for (const targetConnection of ['connection-B', 'replaced-connection-B']) {
    const h = copyHarness();
    h.get('ft-start').click();
    const start = h.take('/api/task-start');
    assert.match(start.body.request_id, /^[a-f0-9]{32}$/);
    start.reject(new Error('response lost')); await drain();
    const lookup = h.take('/api/task');
    const query = new URL(lookup.url, 'http://fixture').searchParams;
    assert.equal(query.get('request_id'), start.body.request_id);
    assert.equal(query.has('connection_id'), false);
    lookup.resolve({task: {...runningCopy(), request_id:start.body.request_id, targets:[
      {serial:'SN-A', connection_id:'connection-A'}, {serial:'SN-B', connection_id:targetConnection},
    ]}}); await drain();
    if (targetConnection === 'connection-B') {
      const follow = h.take('/api/task');
      assert.equal(new URL(follow.url, 'http://fixture').searchParams.get('id'), 'copy-task');
      follow.resolve({task: completedCopy()}); await drain();
      assert.match(h.get('ft-status').textContent, /板间复制完成/);
    } else {
      assert.match(h.get('ft-status').textContent, /提交结果未确认/);
    }
    assert.equal(h.requests.filter(request => request.url === '/api/task-start').length, 1);
  }
});

test('browser download uses a durable task and streams a scoped save link without a Blob limit', async () => {
  const h = copyHarness(); h.get('ft-mode').value = 'download'; h.get('ft-mode').emit('change');
  h.get('ft-start').click(); const start = h.take('/api/task-start');
  assert.equal(start.body.kind, 'file-download');
  start.resolve({task: runningCopy()}); await drain();
  h.get('ft-close').click();
  h.take('/api/task').resolve({task: {id: 'copy-task', state: 'completed',
    result: {size: 200 * 1024 * 1024, artifact_id: 'opaque', name: 'image.bin', sha256: 'digest'}}}); await drain();
  const link = h.get('ft-status').children.find(child => child.tagName === 'a');
  assert.equal(link.download, 'image.bin');
  const query = new URL(link.href, 'http://fixture').searchParams;
  assert.equal(query.get('serial'), 'SN-A'); assert.equal(query.get('id'), 'opaque');
  assert.equal(h.requests.filter(r => r.url === '/api/task-cancel').length, 0);
});

test('browser copy submits once, survives closing/reopening and polls without a single-board scope', async () => {
  const h = copyHarness(); h.get('ft-start').click();
  const start = h.take('/api/task-start');
  assert.equal(start.body.connection_id, 'connection-A');
  assert.equal(start.body.to_connection_id, 'connection-B');
  assert.equal(start.body.to_serial, 'SN-B');
  start.resolve({task: runningCopy()}); await drain();
  assert.equal(h.get('ft-progress').value, 20);
  const poll = h.take('/api/task');
  assert.equal(new URL(poll.url, 'http://fixture').searchParams.has('serial'), false);
  h.get('ft-close').click();
  assert.equal(h.get('file-transfer-dialog').open, false);
  assert.equal(h.requests.filter(r => r.url === '/api/task-cancel').length, 0);
  h.transfer.open({key: 'B'}, []);
  assert.equal(h.get('file-transfer-dialog').open, true);
  assert.ok(h.get('ft-board').textContent.startsWith('A'));
  poll.resolve({task: completedCopy()}); await drain();
  assert.ok(h.get('ft-status').textContent.includes('板间复制完成'));
  assert.equal(h.requests.filter(r => r.url.startsWith('/api/file-transfer/')).length, 0);
  assert.equal(h.get('ft-start').disabled, false);
});

test('copy cancellation during submission waits for its ID and cancels exactly once', async () => {
  const h = copyHarness(); h.get('ft-start').click(); h.get('ft-cancel').click();
  assert.equal(h.requests.filter(r => r.url === '/api/task-cancel').length, 0);
  h.take('/api/task-start').resolve({task: runningCopy()}); await drain();
  h.get('ft-cancel').click();
  const cancel = h.take('/api/task-cancel');
  assert.equal(cancel.body.id, 'copy-task');
  assert.equal(Object.hasOwn(cancel.body, 'serial'), false);
  assert.equal(h.requests.filter(r => r.url === '/api/task-cancel').length, 1);
  h.take('/api/task').resolve({task: {id: 'copy-task', state: 'cancelled', error: 'cancelled'}}); await drain();
  h.transfer.open({key: 'new-board'}, []);
  const currentStatus = h.get('ft-status').textContent;
  cancel.resolve({ok: true}); await drain();
  assert.equal(h.get('ft-status').textContent, currentStatus);
});

test('lost copy submission response is not replayed and asks users to inspect task history', async () => {
  const h = copyHarness(); h.get('ft-start').click();
  const start = h.take('/api/task-start');
  start.reject(new Error('connection lost')); await drain();
  h.take('/api/task').resolve({error:'task not found'}, 404); await drain();
  assert.ok(h.get('ft-status').textContent.includes('提交结果未确认'));
  assert.ok(h.get('ft-status').textContent.includes(start.body.request_id));
  assert.equal(h.requests.filter(r => r.url === '/api/task-start').length, 1);
  assert.equal(h.get('ft-start').disabled, false);
});

test('copy monitoring retries the same ID after network loss and stops on malformed task response', async () => {
  const h = copyHarness(); h.get('ft-start').click();
  h.take('/api/task-start').resolve({task: runningCopy()}); await drain();
  h.take('/api/task').reject(new Error('offline')); await drain();
  const retry = h.timer(2000); assert.ok(retry); h.fire(retry[0]);
  const poll = h.take('/api/task');
  assert.equal(new URL(poll.url, 'http://fixture').searchParams.get('id'), 'copy-task');
  poll.resolve({task: {id: 'another-task', state: 'completed'}}); await drain();
  assert.ok(h.get('ft-status').textContent.includes('不匹配'));
  assert.equal(h.timer(2000), undefined);
  assert.equal(h.requests.filter(r => r.url === '/api/task-start').length, 1);
});

test('completed background downloads offer a scoped file link after fresh-page history recovery', async () => {
  const h = harness();
  h.take('/api/devices').resolve({devices: [{key: 'A', serial: 'SN-A', alive: true}, {key: 'B', serial: 'SN-B', alive: true}]});
  await drain(); h.select('A');
  h.take('/api/tasks').resolve({tasks: [{id: 'download', kind: 'file-download', state: 'completed', actor: 'agent',
    created: 1, progress: {}, result: {artifact_id: 'opaque/file', name: '固件.bin', path: '/tmp/firmware', size: 10, channel: 'ssh'}}]});
  await drain();
  const row = h.get('d-tasks').children[0], link = row.children[1].children[0];
  assert.ok(row.children[0].children[0].textContent.includes('下载文件'));
  assert.ok(row.children[0].children[1].textContent.includes(' · SSH'));
  const query = new URL(link.href, 'http://fixture').searchParams;
  assert.equal(query.get('id'), 'opaque/file');
  assert.equal(query.get('serial'), 'SN-A');
  assert.equal(link.download, '固件.bin');
  h.select('B'); let blocked = false;
  link.emit('click', {type:'click', preventDefault() { blocked = true; }});
  assert.equal(blocked, true);
});

test('task history filters by involvement without narrowing multi-board cancellation scope', async () => {
  const h = harness();
  h.take('/api/devices').resolve({devices: [{key: 'A', label: 'A', serial: 'SN-A', alive: true}]});
  await drain(); h.select('A');
  const history = h.take('/api/tasks');
  const query = new URL(history.url, 'http://fixture').searchParams;
  assert.equal(query.get('target_serial'), 'SN-A');
  assert.equal(query.has('serial'), false);
  history.resolve({tasks: [{id: 'copy', kind: 'file-copy', state: 'running', actor: 'web',
    created: 1, progress: {done: 0, total: 100}, targets: [{serial: 'SN-A'}, {serial: 'SN-B'}]}]});
  await drain(); h.get('d-tasks').children[0].children[1].children[0].click();
  const cancel = h.take('/api/task-cancel');
  assert.equal(cancel.body.id, 'copy');
  assert.equal(Object.hasOwn(cancel.body, 'serial'), false);
});

test('tasks awaiting cancellation show unknown progress and cannot be cancelled twice', async () => {
  const h = harness();
  h.take('/api/devices').resolve({devices: [{key: 'A', serial: 'SN-A', alive: true}]});
  await drain(); h.select('A');
  h.take('/api/tasks').resolve({tasks: [{id: 'pending', kind: 'file-copy', state: 'running',
    actor: 'agent', cancel_requested: true, created: 1, progress: {done: 1024, total: 0}}]});
  await drain();
  const row = h.get('d-tasks').children[0];
  assert.equal(row.children[1].children[0].disabled, true);
  assert.equal(row.children[0].children.find(child => child.className === 'task-progress').max, undefined);
  assert.equal(h.get('task-pager').hidden, true);
});

test('runtime diagnostics are on demand and separate the web and collector status', async () => {
  const h = harness();
  assert.equal(h.requests.some(r => ['/healthz', '/api/health', '/api/diagnostics'].includes(r.url)), false);
  h.get('b-system-diagnostics').click();
  h.take('/healthz').resolve({version: '1.19.8', backend_transport: 'local',
    listeners:{http_port:8898, https:{state:'failed', port:8443, phase:'bind'}}});
  h.take('/api/health').resolve({}, 502);
  h.take('/api/diagnostics').resolve({management:[
    {id:'0000123412341234', provider:'redfish', state:'processor-absent'},
  ]});
  await drain();
  const report = h.get('diagnostics-body').textContent;
  assert.match(report, /网页服务.*1\.19\.8.*采集与归档.*HTTP 502/);
  assert.match(report, /HTTP 监听端口8898.*启动失败.*8443.*绑定端口/);
  assert.match(report, /管理控制器.*Redfish.*0000123412341234.*处理器缺失/);
  assert.equal(h.get('diagnostics-refresh').disabled, false);
});

test('station diagnostics separate audit directory errors from serial logging', async () => {
  const h = harness();
  h.get('b-system-diagnostics').click();
  h.take('/healthz').resolve({});
  h.take('/api/health').resolve({logging_ok:true, input_audit_issue:'directory-permissions'});
  h.take('/api/diagnostics').resolve({});
  await drain();
  assert.match(h.get('diagnostics-body').textContent, /日志写入正常.*输入审计.*目录权限/);
});

test('runtime support only copies the selected projection and stops by the original id', async () => {
  const h = harness();
  const copies = [];
  h.document.execCommand = command => {
    if (command !== 'copy') return false;
    const field = h.get('diagnostics-dialog').children.at(-1);
    if (!field?.value) return false;
    copies.push(field.value);
    return true;
  };
  h.take('/api/access').resolve({support:{available:true}});
  await drain();
  h.get('b-system-diagnostics').click();
  h.take('/healthz').resolve({version:'1.2.3'});
  h.take('/api/health').resolve({});
  h.take('/api/diagnostics').resolve({});
  await drain();
  assert.equal(h.requests.filter(req => req.url === '/api/support').length, 0);
  h.get('diagnostics-support-share').click();
  const share = h.take('/api/support'), link = 'https://station.example.test/support#sample';
  assert.equal(share.body.action, 'share');
  const support = {available:true, id:'one', expires:1893456000};
  share.resolve({...support, link});
  await drain();
  assert.deepEqual(copies, [link]);
  assert.doesNotMatch(h.get('diagnostics-body').textContent, /sample/);
  assert.match(h.get('diagnostics-body').textContent, /停止诊断共享/);
  h.get('diagnostics-support-report').click();
  h.take('/api/support').resolve({support, report:{test:'sanitized'}});
  await drain();
  assert.deepEqual(JSON.parse(copies[1]), {test:'sanitized'});
  h.get('diagnostics-support-stop').click();
  const stop = h.take('/api/support');
  assert.equal(stop.body.id, support.id);
  assert.equal(stop.body.action, 'stop');
  stop.resolve({}, 503);
  await drain();
  h.take('/api/access').resolve({support:{available:true}});
  await drain();
  assert.doesNotMatch(h.get('diagnostics-body').textContent, /停止诊断共享/);
  assert.equal(h.requests.filter(req => req.url === '/api/support').length, 3);
  h.get('diagnostics-support-share').click();
  h.get('diagnostics-close').click();
  h.take('/api/support').resolve({...support, link});
  await drain();
  assert.equal(copies.length, 2);
});

async function supportLogPicker(h) {
  h.take('/api/access').resolve({support:{available:true}});
  await drain();
  h.get('b-system-diagnostics').click();
  h.take('/healthz').resolve({version:'1.2.3'});
  h.take('/api/health').resolve({});
  h.take('/api/diagnostics').resolve({});
  await drain();
  assert.ok(!h.requests.some(r => r.url.includes('category=flashing')));
  const start = h.requests.length;
  h.check('diagnostics-support-logs', true);
  assert.equal(h.get('diagnostics-support-share').disabled, true);
  const tasks = h.take('/api/tasks', r => r.url.includes('category=flashing'));
  const devices = h.take('/api/devices', r => h.requests.indexOf(r) >= start);
  const change = (field, value) => {
    const input = h.get('diagnostics-support-' + field);
    input.value = value;
    input.emit('change');
  };
  return {tasks, devices, change};
}

test('support link pins the chosen flash and task interval even after a lost reply', async () => {
  const h = harness(), {tasks, devices, change} = await supportLogPicker(h);
  devices.resolve({devices:[]});
  tasks.resolve({tasks:Array.from({length:11}, (_,i) => ({kind:'flash', id:'new-' + i, state:'completed'}))});
  await drain();
  h.get('diagnostics-support-more').click();
  const task = {kind:'flash-preview', state:'failed', id:'d'.repeat(24), board_targets:['BOARD-A'], error:'failed（诊断 1234567abcde）'};
  h.take('/api/tasks', r => r.url.includes('offset=10')).resolve({tasks:[task]});
  await drain();
  assert.match(h.get('diagnostics-support-task').textContent, /1234567abcde/);
  change('task', task.id);
  assert.match(h.get('diagnostics-support-source').textContent, /整个刷机任务时段.*BOARD-A/);
  change('source','task');
  h.get('diagnostics-support-share').click();
  const req = h.take('/api/support');
  const logs = {task_id:task.id, serial:'BOARD-A'};
  assert.deepEqual(req.body, {action:'share', logs});
  req.resolve({}, 502);
  await drain();
  const support = {available:true, id:'original', expires:1893456000, logs};
  h.take('/api/access').resolve({support});
  await drain();
  assert.equal(h.requests.filter(r => r.url === '/api/support').length, 1);
  assert.match(h.get('diagnostics-body').textContent, /链接含日志/);
  assert.match(h.get('diagnostics-body').textContent, /BOARD-A/);
  h.get('diagnostics-support-share').click();
  const again = h.take('/api/support');
  assert.deepEqual(again.body,{action:'share',id:support.id});
  again.resolve({...support,link:'https://station.example.test/support#sample'});
  await drain();
  h.get('diagnostics-support-stop').click();
  const stop = h.take('/api/support');
  assert.deepEqual(stop.body,{action:'stop',id:support.id});
  stop.resolve({available:true});
  await drain();
  assert.doesNotMatch(h.get('diagnostics-body').textContent,/BOARD-A|链接含日志/);
});

test('support archive ignores late or mismatched connections and never shares SSH or ADB', async () => {
  const h = harness(), {tasks, devices, change} = await supportLogPicker(h);
  const conn = 'a'.repeat(24);
  devices.resolve({devices:[{key:'a',serial:'BOARD-A'},{key:'b',connection_id:conn},{key:'c',controller:true,serial:'CONTROL'}]});
  tasks.resolve({tasks:[{id:'usb',state:'failed',kind:'flash-preview'}]});
  await drain();
  assert.doesNotMatch(h.get('diagnostics-support-source').textContent,/CONTROL/);
  change('source','device-0');
  const old = h.take('/api/logs', r=>r.url.includes('serial=BOARD-A'));
  change('source','device-1');
  h.take('/api/logs',r=>r.url.includes('connection_id='+conn)).resolve({archive_connection:'stale',files:[]});
  await drain();
  assert.equal(h.get('diagnostics-support-share').disabled,true);
  assert.match(h.get('diagnostics-body').textContent,/请核对连接/);
  change('source','device-1');
  const file = 'serial-20260103.log';
  h.take('/api/logs').resolve({archive_connection:conn,files:[
    {kind:'serial',name:file,size:200},{kind:'ssh',name:'ssh-20260103.log',size:4},{kind:'adb',name:'adb-20260103.log',size:4}]});
  await drain();
  old.resolve({serial:'BOARD-A',files:[{kind:'serial',name:'serial-20260105.log',size:5}]});
  await drain();
  const choices = h.get('diagnostics-support-file').textContent;
  assert.match(choices,/serial-20260103\.log/);
  assert.doesNotMatch(choices,/20260105|ssh|adb/);
  assert.equal(h.get('diagnostics-support-share').disabled,true);
  change('file',file);
  h.get('diagnostics-support-share').click();
  const req = h.take('/api/support');
  assert.deepEqual(req.body,{action:'share',logs:{connection_id:conn,file}});
  req.resolve({},404);
  await drain();
  h.take('/api/access').resolve({support:{available:true}});
  await drain();
  change('task','usb');
  assert.doesNotMatch(h.get('diagnostics-support-source').textContent,/整个刷机任务时段/);
  h.get('diagnostics-support-share').click();
  assert.deepEqual(h.take('/api/support').body,{action:'share',logs:{task_id:'usb'}});
});

test('serial port exclusions round trip through workstation settings, independently of browser sorting', async () => {
  const h = harness();
  const descendants = node => [node, ...(node.children || []).flatMap(descendants)];
  h.get('b-settings').click();
  h.take('/api/settings').resolve({fields:[{name:'SERIAL_EXCLUDE_PORTS', restart:'collector'}],
    configuration:{environment:{SERIAL_EXCLUDE_PORTS:'COM1'}, documents:{}}, revision:'initial'});
  h.take('/api/device-preferences').resolve({}, 403);
  await drain();
  h.findId(h.document.body, 'settings-tab-serial').click();
  const input = h.findId(h.document.body, 'setting-serial-exclude-ports');
  assert.equal(input.value, 'COM1');
  assert.match(h.document.body.textContent, /排除串口.*端口号被复用/);
  input.value = 'COM1,COM8';
  input.emit('input');
  await drain();
  descendants(h.document.body).find(el => el.tagName === 'button' && el.textContent === '查看改动').click();
  await drain();
  const preview = h.take('/api/settings');
  assert.equal(preview.body.action, 'preview');
  assert.equal(preview.body.revision, 'initial');
  assert.equal(preview.body.configuration.environment.SERIAL_EXCLUDE_PORTS, 'COM1,COM8');
  preview.resolve({changes:[]});
  await drain();
});

test('resource sharing follows the active Windows listener across enrollment, changes and removal', async () => {
  const h = harness();
  const refresh = h.intervals.find(item => item.delay === 20000).fn;
  const byId = id => h.findId(h.document.body, id);
  const descendants = node => [node, ...(node.children || []).flatMap(descendants)];
  const probe = () => h.take('/api/access', r => r.options.headers?.['X-DeckLab-Check'] === 'windows-firewall');
  h.take('/api/access').resolve({});
  h.take('/api/devices').resolve({devices:[]});
  await drain();
  h.get('b-settings').click();
  h.take('/api/settings').resolve({fields:[{name:'PORT'}], configuration:{environment:{PORT:'8898'}, documents:{}}});
  h.take('/api/device-preferences').resolve({}, 403);
  await drain();
  byId('settings-tab-fleet').click();
  const station = {enrolled:false, center_url:'https://fleet.example.test', name:'Station', shared_serials:[],
    paused:false, share_all:false, revision:1};
  h.take('/api/fleet-node').resolve(station);
  await drain();
  const pane = byId('settings-panel-fleet');
  assert.doesNotMatch(pane.textContent, /Windows 防火墙/);
  const form = descendants(pane).find(node => node.tagName === 'form');
  const fields = {center_url:station.center_url, station_name:station.name, registration_code:'fixture'};
  form.elements = {namedItem:name => ({value:fields[name]})};
  form.emit('submit', {type:'submit', preventDefault() {}});
  const enroll = h.take('/api/fleet-node');
  assert.equal(enroll.body.action, 'enroll');
  enroll.resolve({...station, enrolled:true, revision:2});
  await drain();
  h.take('/api/devices').resolve({devices:[]});
  h.take('/api/access').resolve({windows_firewall:{port:9443}});
  await drain();
  assert.match(pane.textContent, /Windows 防火墙TCP 9443/);
  assert.match(pane.textContent, /工位已注册/);
  const old = probe();
  const draft = descendants(pane).find(node => node.tagName === 'input' && node.getAttribute('type') === 'checkbox');
  draft.checked = true;
  draft.emit('change');
  await drain();
  refresh();
  h.take('/api/access').resolve({windows_firewall:{port:18443}});
  await drain();
  assert.ok(old.options.signal.aborted);
  old.resolve({windows_firewall:{port:9443, profiles:{Private:'Allowed'}}});
  probe().resolve({windows_firewall:{port:18443, profiles:{Private:'Missing'}}});
  await drain();
  assert.match(pane.textContent, /TCP 18443.*未找到匹配的入站允许规则/);
  assert.doesNotMatch(pane.textContent, /TCP 9443/);
  h.focus();
  probe().resolve({windows_firewall:{port:18443, profiles:{Domain:'Allowed'}}});
  await drain();
  assert.match(pane.textContent, /TCP 18443.*本机规则允许访问/);
  h.focus();
  const removed = probe();
  refresh();
  h.take('/api/access').resolve({});
  await drain();
  assert.ok(removed.options.signal.aborted);
  removed.resolve({windows_firewall:{port:18443, profiles:{Private:'Missing'}}});
  await drain();
  const beforeFocus = h.requests.length;
  h.focus();
  assert.equal(h.requests.length, beforeFocus);
  assert.doesNotMatch(pane.textContent, /Windows 防火墙/);
  assert.ok(descendants(pane).includes(draft) && draft.checked, 'listener changes preserve the sharing draft');
  assert.equal(h.requests.filter(r => r.options.method === 'POST').length, 1);
});

test('workstation settings and activation diagnostics use the same local endpoint', async () => {
  const h = harness();
  assert.equal(h.requests.some(r => r.url.startsWith('/api/settings')), false);
  const config = {environment:{}, documents:{}};
  h.get('b-settings').click();
  h.take('/api/settings').resolve({fields:[{name:'BAUD'}], configuration:config});
  h.take('/api/device-preferences').resolve({}, 403);
  await drain();
  assert.equal(h.findId(h.document.body, 'settings-node-target'), undefined);
  assert.doesNotMatch(h.document.body.textContent, /节点间连接|后端 HTTPS|MCP Python/);
  assert.ok(h.findId(h.document.body, 'settings-tab-fleet'));
  assert.ok(h.findId(h.document.body, 'settings-tab-plugins'));
  h.get('settings-activation-details').click();
  h.take('/api/settings', r => r.url === '/api/settings').resolve({
    revision:'saved', active_revision:'active', configuration:{environment:{STATIC:'/fixture/private'}},
    activation:{state:'unknown', mode:'web-and-collector', revision:'saved', phase:'waiting-collector-revision',
      http_status:504, steps:[{phase:'requesting-collector-restart', at_ms:1700000000000}]},
  });
  await drain();
  const report = h.get('diagnostics-body').textContent;
  assert.match(report, /保存的配置修订saved.*当前生效的配置修订active.*结果未知.*504.*请求采集器重启/);
  assert.doesNotMatch(report, /fixture\/private/);
});

test('device menu keeps its mounted controls and diagnoses only the selected board', async () => {
  const h = await setup();
  const ids = ['b-info','b-identify','b-probe-settings','b-device-diagnostics'];
  const buttons = ids.map(h.get);
  assert.deepEqual(buttons.map(button => button.tagName), Array(4).fill('button'));
  const count = h.requests.length;
  buttons[3].click();
  assert.equal(h.requests.length,count);
  h.select('A'); h.select('B');
  assert.deepEqual(ids.map(h.get),buttons);
  assert.equal(buttons[0].disabled,true);
  buttons[3].click();
  const capture = h.take('/api/activity', request => request.url.includes('capture=1'));
  assert.match(capture.url, /key=B/);
  assert.equal(h.requests.filter(request => request.url.includes('/api/activity?capture=1&')).length,1);
});

test('capture diagnostics collapse only an explicitly linked interruption', async () => {
  const h = await associationFixture();
  h.get('b-device-diagnostics').click();
  h.take('/api/activity', r => r.url.includes('capture=1')).resolve({capture_events:[
    {event:'serial-capture-started', at:105.4, connection_id:'current', reconnect_ms:400, disconnected_at:105},
    {event:'serial-reader-disconnected', at:105, connection_id:'previous'},
    {event:'serial-capture-started', at:104, connection_id:'previous'},
    {event:'serial-reader-disconnected', at:103.9, connection_id:'earlier'}]});
  for (const r of h.requests.filter(r => r.url.startsWith('/api/sessions') && !r.taken)) r.resolve({sessions:[]});
  await drain();
  const log = h.get('diagnostics-body').textContent;
  assert.match(log, /串口已重连.*400 ms/);
  assert.equal((log.match(/串口读取中断/g) || []).length, 1);
  assert.equal((log.match(/开始采集/g) || []).length, 1);
  assert.match(log, /earlier/);
});

test('device diagnostics read the selected connection and discard late responses after switching', async () => {
  const h = await associationFixture();
  const scoped = r => new URL(r.url, 'http://fixture').searchParams.get('connection_id') === 'connection-A';
  h.take('/api/sessions', scoped).resolve({sessions:[{sid:'serial',kind:'serial'}]});
  h.get('b-device-diagnostics').click();
  h.take('/api/sessions', scoped).resolve({sessions: []});
  h.take('/api/activity', r => scoped(r) && r.url.includes('capture=1')).resolve({capture_events:[
    {event:'serial-archive-write-failed', at:1700000000, connection_id:'connection-A', received:4}]});
  await drain();
  assert.match(h.get('diagnostics-body').textContent, /COM5.*本次连接尚未收到数据.*归档写入失败/);
  h.get('diagnostics-refresh').click();
  const old = h.take('/api/sessions', scoped);
  h.select('B');
  old.resolve({}, 502);
  await drain();
  assert.equal(h.get('diagnostics-dialog').open, false);
  assert.equal(h.get('diagnostics-copy').disabled, true);
  assert.equal(h.get('diagnostics-body').textContent, '');
  assert.doesNotMatch(h.get('diagnostics-body').textContent, /HTTP 502/);
});

test('diagnostics copy the current report and remove it when scoped access fails on refresh', async () => {
  let copied;
  const h = harness({execCommand() { copied = h.document.body.children.at(-1).value; return true; }});
  h.take('/api/devices').resolve({devices:[{key:'A', label:'A', dev:'COM5', serial:'', alive:true, connection_id:'current'}]});
  await drain(); h.select('A');
  const scoped = r => new URL(r.url, 'http://example.test').searchParams.get('connection_id') === 'current';
  const capture = r => scoped(r) && r.url.includes('capture=1');
  h.take('/api/sessions', scoped).resolve({sessions:[{sid:'serial',kind:'serial'}]});
  h.get('b-device-diagnostics').click();
  assert.equal(h.get('diagnostics-title').textContent, '设备诊断');
  assert.equal(h.get('diagnostics-copy').disabled, true);
  h.take('/api/sessions', scoped).resolve({sessions:[]});
  h.take('/api/activity', capture).resolve({});
  await drain();
  const copy = h.get('diagnostics-copy');
  copy.click();
  assert.match(copied, /^设备诊断[\s\S]*串口 COM5/);
  h.get('diagnostics-refresh').click();
  assert.equal(copy.disabled, true);
  h.take('/api/sessions', scoped).resolve({error:'scope denied'}, 403);
  h.take('/api/activity', capture).resolve({});
  await drain();
  assert.equal(h.get('diagnostics-copy'), copy);
  assert.equal(copy.disabled, true);
  assert.equal(h.get('diagnostics-body').textContent, '');
  assert.match(h.get('diagnostics-status').textContent, /读取诊断失败.*HTTP 403/);
  copied = undefined;
  copy.emit('click');
  assert.equal(copied, undefined);
});

test('native diagnostic close clears the report and rejects an earlier dialog response', async () => {
  const h = harness();
  const dialog = h.get('diagnostics-dialog');
  const open = () => h.get('b-system-diagnostics').click();
  open();
  const previousWeb = h.take('/healthz'), previousCollector = h.take('/api/health');
  const previousManagement = h.take('/api/diagnostics');
  dialog.close();
  dialog.emit('close');
  assert.equal(h.get('diagnostics-body').textContent, '');
  open();
  h.take('/healthz').resolve({version:'current-web'});
  h.take('/api/health').resolve({version:'current-collector'});
  h.take('/api/diagnostics').resolve({management:[]});
  await drain();
  previousWeb.resolve({version:'previous-web'});
  previousCollector.resolve({version:'previous-collector'});
  previousManagement.resolve({management:[{id:'previous-management',provider:'redfish',state:'verified'}]});
  await drain();
  assert.match(h.get('diagnostics-body').textContent, /current-web.*current-collector/);
  assert.doesNotMatch(h.get('diagnostics-body').textContent, /previous-/);
  h.get('diagnostics-close').click();
  assert.equal(dialog.open, false);
  assert.equal(h.get('diagnostics-body').textContent, '');
  assert.equal(h.get('diagnostics-copy').disabled, true);
});

test('device diagnostics show ADB control and board execution outside serial input ownership', async () => {
  const h = harness(), owner = {scope:'board',actor:'device-agent/987654'};
  h.take('/api/devices').resolve({devices:[{key:'A',serial:'SN-A',connection_id:'current',alive:true,input_owner:owner,
    last_rx:100, last_health_check:142, serial_health:{status:'ok', last_success:90, no_rx_since:104}}]});
  await drain(); h.select('A');
  const diagnostic = r => new URL(r.url, 'http://fixture').searchParams.get('connection_id') === 'current';
  h.take('/api/sessions', diagnostic).resolve({sessions:[{sid:'serial',kind:'serial'}]});
  h.take('/api/hardware', diagnostic).resolve({});
  h.get('b-device-diagnostics').click();
  h.take('/api/hardware', diagnostic).resolve({});
  h.take('/api/activity', r => diagnostic(r) && r.url.includes('capture=1')).resolve({});
  h.take('/api/sessions', diagnostic).resolve({sessions:[{sid:'adb123456',kind:'adb',alive:true,
    terminal_state:{controller:{actor:'web',client_id:h.clientId}}}]});
  await drain();
  const report = h.get('diagnostics-body').textContent;
  assert.match(report, /ADB 控制者 · 123456当前页面/);
  assert.match(report, /主机采集检查.*最后收到数据/);
  assert.match(report, /采集器在线，串口命令发出后一直未收到数据。.*主动收发检查往返检查通过/);
  assert.match(report, /板级执行占用设备助手 · 987654/);
  assert.doesNotMatch(report, /串口输入占用/);
});

test('serial readback failures stop before the execute line', async () => {
  const h = harness();
  h.take('/api/devices').resolve({devices:[{key:'A',serial:'SN-A',connection_id:'current',alive:true}]});
  await drain(); h.select('A');
  const task = {id:'staged',kind:'serial-command',actor:'web',state:'failed',outcome:'not-issued',
    error:'串口回读与原命令不一致，未发送本步执行指令',
    progress:{phase:'verifying-command',stages:[{phase:'verifying-command',at_ms:1700000000000}]},
    result:{serial_receipt:{state:'input-discarded'},cleanup_confirmed:true}};
  h.take('/api/tasks').resolve({tasks:[task]});
  await drain();
  h.get('d-tasks').children[0].children[1].children.find(child => child.textContent === '任务详情').click();
  h.take('/api/task').resolve({task});
  await drain();
  const body = h.get('diagnostics-body').textContent;
  assert.match(body,/分片发送并回读校验串口命令/);
  assert.match(body,/未发送本步执行指令/);
  assert.doesNotMatch(body,/等待串口命令回执|超时前收到|发送探测命令/);
});

test('serial diagnostics separate no bytes, some bytes and older timeouts without a count', async () => {
  for (const count of [0, 9, undefined]) {
    const h = harness();
    h.take('/api/devices').resolve({devices:[{key:'A',serial:'SN-A',connection_id:'current',alive:true}]});
    await drain(); h.select('A');
    const task = {id:'check', kind:'serial-command', actor:'web', state:'failed', outcome:'unknown',
      progress:{phase:'waiting-probe-response', stages:[{phase:'sending-probe',at_ms:1700000000000}]},
      result:{serial_receipt:{state:'unconfirmed',wait_rx_bytes:count}}};
    h.take('/api/tasks').resolve({tasks:[task]});
    await drain();
    h.get('d-tasks').children[0].children[1].children.find(child => child.textContent === '任务详情').click();
    h.take('/api/task').resolve({task});
    await drain();
    const body = h.get('diagnostics-body').textContent;
    assert.match(body,/等待串口命令回执/);
    assert.doesNotMatch(body,/发送探测命令/);
    assert.equal(body.includes('超时前收到'), count !== undefined);
    if (count !== undefined) assert.ok(body.includes('超时前收到 ' + count + ' 字节'));
    assert.equal(body.includes('检查主机串口和 USB 连接'), count === 0);
  }
});

test('task diagnostics show original scope, uncertain outcome and recorded execution stages', async () => {
  const h = harness();
  h.take('/api/devices').resolve({devices: [{key: 'A', serial: 'SN-A', connection_id: 'current', alive: true}]});
  await drain(); h.select('A');
  const task = {id: 'inspect', kind: 'identify', actor: 'web', state: 'interrupted', outcome: 'unknown',
    request_id: 'original-request', targets: [{serial: 'SN-A', connection_id: 'previous'}],
    progress: {phase: 'waiting-probe-response', stages: [{phase: 'sending-probe', at_ms: 1700000000000}]}};
  h.take('/api/tasks').resolve({tasks: [task]});
  await drain();
  h.get('d-tasks').children[0].children[1].children.find(child => child.textContent === '任务详情').click();
  const request = h.take('/api/task');
  const params = new URL(request.url, 'http://fixture').searchParams;
  assert.equal(params.get('id'), task.id);
  assert.equal(params.has('serial') || params.has('connection_id'), false);
  request.resolve({task});
  await drain();
  const body = h.get('diagnostics-body');
  assert.match(body.children[0].textContent, /识别设备.*已中断.*最后阶段.*等待探测命令完整响应.*结果未知/);
  assert.doesNotMatch(body.children[0].textContent, /original-request|previous/);
  assert.equal(h.get('diagnostics-task-technical').open, false);
  assert.match(h.get('diagnostics-task-technical').textContent, /original-request.*previous/);
  assert.match(body.children.find(child => child.className === 'task-report-timeline').textContent, /执行经过.*发送探测命令/);
});

test('task diagnostics show the single slot diagnosis before its fallback code', async () => {
  for (const code of ['control-not-sent', 'unknown']) {
    const h = harness();
    h.take('/api/devices').resolve({devices:[{key:'A', serial:'SN-A', connection_id:'current', alive:true}]});
    await drain(); h.select('A');
    const task = {id:'4'.repeat(24), kind:'hardware-enter-download', actor:'web', state:'failed',
      error:'发送前检查失败', result:{code:'prior-board-busy', diagnosis:{code}}};
    h.take('/api/tasks').resolve({tasks:[task]}); await drain();
    h.get('d-tasks').children[0].children[1].children.find(child => child.textContent === '任务详情').click();
    h.take('/api/task').resolve({task}); await drain();
    assert.ok(h.get('diagnostics-task-technical').textContent.includes(
      '接线诊断' + (code === 'unknown' ? 'prior-board-busy' : code)));
  }
});

test('English batch details translate live and archived boot evidence without editing raw data', async () => {
  for (const running of [true, false]) {
    const h = harness({i18n:englishI18n()});
    h.take('/api/devices').resolve({devices:[{key:'A', serial:'SN-A', connection_id:'current', alive:true}]});
    await drain(); h.select('A');
    const phase = 'restoring-board-os';
    const task = {id:'b'.repeat(24), kind:'hardware-enter-download', state:running ? 'running' : 'completed',
      progress:{phase, stages:[{phase, at_ms:1700000000000}], done:4, total:4,
        slots:[{slot:0, restore:{result:'reset', verification:'waiting'}}]},
      result:{operation:'identify-batch', slots:[
        {slot:0, status:'bound', serial:'SN-已保存', port_alias:'绑定', port:'/dev/复位', slot_binding:{state:'saved'},
          restore:running ? undefined : {result:'reset', verification:'timeout', verified:false}},
        {slot:1, status:'bound', restore:{result:'reset', verification:'linux', verified:true}},
        {slot:2, status:'bound', restore:{result:'reset'}},
        {slot:3, status:'mismatch', message:'原文：已保存', diagnosis:{code:'serial-mismatch'}}],
        summary:{planned:4, probed:4, bound:3, mismatch:1}}};
    h.take('/api/tasks').resolve({tasks:[task]}); await drain();
    h.get('d-tasks').children[0].children[1].children.find(child => child.textContent === '任务详情').click();
    h.take('/api/task').resolve({task}); await drain();
    const technical = h.get('diagnostics-task-technical').textContent;
    assert.match(technical, /Resetting boards and verifying boot/);
    assert.match(technical, /Planned 4 slots · Bound 3.*Replacements refused 1/);
    assert.match(technical, /SN-已保存.*Port alias 绑定.*Serial port \/dev\/复位.*Saved/);
    assert.match(technical, /Reason: 原文：已保存.*serial-mismatch/);
    assert.match(technical, /Reset sent\. Linux boot messages seen/);
    assert.match(technical, /Reset sent \(boot unverified\)/);
    assert.doesNotMatch(technical, /未核对系统启动|把已绑定的板卡复位回系统|把Bound/);
    if (running) {
      assert.match(technical, /Reset sent\. Waiting for the OS to boot/);
      assert.doesNotMatch(technical, /Boot unverified \d/);
      assert.doesNotMatch(h.get('diagnostics-body').children[0].textContent, /100%/);
    } else {
      assert.match(technical, /Reset sent\. Timed out waiting for boot messages/);
      assert.match(technical, /Boot unverified 1/);
      assert.doesNotMatch(technical, /Waiting for the OS to boot/);
    }
  }
});

test('task diagnostics render a finished batch identification per slot', async () => {
  const h = harness();
  h.take('/api/devices').resolve({devices: [{key: 'A', serial: 'SN-A', connection_id: 'current', alive: true}]});
  await drain(); h.select('A');
  const task = {id: '4'.repeat(24), kind: 'hardware-enter-download', actor: 'web', state: 'completed',
    outcome: 'observed', created: 1700000000,
    result: {operation: 'identify-batch', controller: 'controller-example', allow_agent: true, restore_os: true,
      cleanup_confirmed: true,
      slots: [
        {slot: 0, controller: 'controller-example', status: 'bound', serial: 'SN-EXAMPLE-1',
          identity: {serial: 'SN-EXAMPLE-1', connection_id: 'connection-a'},
          uart_connection_id: 'connection-a', port: '/dev/serial/by-path/platform-example-port0',
          port_alias: 'PORT_A', identity_task_id: '5'.repeat(24),
          usb: {target_id: 'target-a', target_generation: 'generation-a', endpoint: '2.3', linked: true},
          slot_binding: {state: 'saved', revision: 'r'.repeat(64)},
          restore: {requested: true, result: 'reset', started_at: 1700000000, finished_at: 1700000090,
            verified: false, verification: 'timeout'},
          diagnosis: {code: 'ok'}},
        {slot: 1, controller: 'controller-example', status: 'not-run', timing: {}},
        {slot: 3, controller: 'controller-example', status: 'failed', code: 'controller-offline',
          diagnosis: {code: 'unknown', checks:[wiringCheck('controller', 'ok', 'controller-online')]}},
        {slot: 2, controller: 'controller-example', status: 'failed', code: 'uart-not-wired',
          diagnosis: {code: 'unknown'}, message: '回显超时'},
      ],
      summary: {planned: 4, probed: 2, bound: 1, rotated: 0, mismatch: 0, skipped: 0, failed: 2, conflict: 0, not_run: 1}}};
  h.take('/api/tasks').resolve({tasks: [task]});
  await drain();
  h.get('d-tasks').children[0].children[1].children.find(child => child.textContent === '任务详情').click();
  h.take('/api/task').resolve({task});
  await drain();
  const overview = h.get('diagnostics-body').children[0].textContent;
  assert.match(overview, /批量识别.*计划 4 个槽位 · 绑定 1/);
  assert.match(overview, /复位未核对 1/);
  const technical = h.get('diagnostics-task-technical').textContent;
  assert.match(technical, /批量识别回执/);
  assert.match(technical, /槽位 0 · 已绑定/);
  assert.match(technical, /SN-EXAMPLE-1.*接口别名 PORT_A.*USB 2\.3.*已保存.*复位：已复位，未看到系统启动（等待超时）.*读序列号任务 5555/);
  assert.match(technical, /复位未核对 1/);
  assert.match(technical, /槽位 1 · 未运行/);
  assert.match(technical, /槽位 3 · 失败.*控制器检查与诊断码矛盾.*controller-offline/);
  assert.doesNotMatch(technical, /控制器不在线/);
  assert.match(technical, /槽位 2 · 失败/);
  assert.match(technical, /回显超时.*原串口没有回显（uart-not-wired）/);
});

test('task diagnostic serial readbacks stay with their report after refreshing', async () => {
  let copied;
  const h = harness({execCommand() { copied = h.document.body.children.at(-1).value; return true; }});
  h.take('/api/devices').resolve({devices:[{key:'A', serial:'SN-A', connection_id:'current', alive:true}]});
  await drain(); h.select('A');
  const task = {id:'inspect', kind:'identify', state:'completed',
    progress:{stages:[{phase:'sending-probe', at_ms:1700000000000, endpoint:'fixture endpoint'}]}};
  h.take('/api/tasks').resolve({tasks:[task]});
  await drain();
  h.get('d-tasks').children[0].children[1].children.find(child => child.textContent === '任务详情').click();
  h.take('/api/task').resolve({task});
  await drain();
  const body = h.get('diagnostics-body');
  const action = label => body.children.find(child => child.className === 'ft-actions task-report-actions')
    .children.find(child => child.textContent === label);
  action('复制脱敏摘要').click();
  assert.match(copied, /识别设备 · inspect[\s\S]*发送探测命令/);
  assert.doesNotMatch(copied, /fixture endpoint/);
  action('查看任务时段串口').click();
  assert.equal(action('查看任务时段串口').disabled, true);
  const old = h.take('/api/logs', request => request.url.includes('task_window=inspect'));
  const scope = new URL(old.url, 'http://example.test').searchParams;
  assert.equal(scope.get('key'), 'A');
  assert.equal(scope.get('serial'), 'SN-A');
  h.get('diagnostics-refresh').click();
  h.take('/api/task').resolve({task});
  await drain();
  old.resolve({}, 502);
  await drain();
  assert.match(h.get('diagnostics-status').textContent, /读取时间/);
  action('查看任务时段串口').click();
  h.take('/api/logs', request => request.url.includes('task_window=inspect')).resolve({
    from:1700000000, to:1700000300, data:'<board-output>\n', limited:true});
  await drain();
  assert.match(body.textContent, /只显示可读取的末段日志/);
  assert.equal(body.children.find(child => child.tagName === 'pre').textContent, '<board-output>\n');
  assert.equal(action('下载串口片段').tagName, 'button');
});

test('board control task history explains how to recover a held execution reservation', async () => {
  const h = harness();
  h.take('/api/devices').resolve({devices: [{key:'A', serial:'SN-A', connection_id:'current', alive:true}]});
  await drain();
  h.select('A');
  const task = {id:'held-board', kind:'hardware-enter-download', actor:'web',
    state:'failed', outcome:'not-issued', error:'execution lease requires recovery',
    result:{collaborator:{name:'协作同事'}}};
  h.take('/api/tasks').resolve({tasks: [task]});
  await drain();
  assert.match(h.get('d-tasks').textContent, /工位管理员.*核实原操作已停止.*恢复执行占用/);
  h.get('d-tasks').children[0].children[1].children.find(child => child.textContent === '任务详情').click();
  h.take('/api/task').resolve({task}); await drain();
  const overview = h.get('diagnostics-body').children[0];
  assert.match(overview.textContent, /进入下载模式失败.*请联系工位管理员.*尚未发出.*协作同事/);
  assert.doesNotMatch(overview.textContent, /execution lease requires recovery/);
  assert.match(h.get('diagnostics-task-technical').textContent, /execution lease requires recovery/);
});

test('board control task details show controller confirmation independently from board evidence', async () => {
  const h = harness();
  h.take('/api/devices').resolve({devices: [{key: 'A', serial: 'SN-A', connection_id: 'current', alive: true}]});
  await drain(); h.select('A');
  const task = {id: 'board-reset', kind: 'hardware-reset', actor: 'web', state: 'completed', outcome: 'acknowledged',
    result: {control: {provider:'esphome-board', transport:'home-assistant', controller:'Fixture controller',slot:0,
      acknowledged:true,observation:'not-checked'}}};
  h.take('/api/tasks').resolve({tasks: [task]}); await drain();
  h.get('d-tasks').children[0].children[1].children.find(child => child.textContent === '任务详情').click();
  h.take('/api/task').resolve({task}); await drain();
  assert.match(h.get('diagnostics-body').children[0].textContent, /执行方已确认.*Home Assistant（网络）.*板卡响应未核对/);
  assert.match(h.get('diagnostics-task-technical').textContent, /Fixture controller \/ 0.*控制器回执已确认/);
});

test('serial driver tasks keep the instrument reading separate from address, slot and board evidence', async () => {
  for (const i18n of [undefined, englishI18n()]) {
    const h = harness({i18n});
    h.take('/api/devices').resolve({devices:[{key:'A', serial:'SN-A', connection_id:'current', alive:true}]});
    await drain(); h.select('A');
    const task = {id:'driver-task', kind:'hardware-driver', actor:'web', state:'completed', outcome:'acknowledged',
      result:{ok:true, action:'driver', control_result:'acknowledged', reading:{value:'-0.01200E+03', unit:'mA'},
        control:{provider:'serial-driver', driver:'meter', driver_action:'read-current', slot:0, unit:0,
          driver_action_label:'电表 B · 读取电流', acknowledged:true, observation:'not-checked'}}};
    h.take('/api/tasks').resolve({tasks:[task]}); await drain();
    const card = h.get('d-tasks').children[0];
    const route = i18n ? 'Custom serial driver' : '自制串口驱动';
    assert.ok(card.textContent.includes(route));
    assert.doesNotMatch(card.textContent, /驱动动作|read-current/);
    assert.match(card.textContent, /电表 B · 读取电流.*-0\.01200E\+03 mA/);
    card.children[1].children.find(child => child.textContent === '任务详情').click();
    h.take('/api/task').resolve({task}); await drain();
    const overview = h.get('diagnostics-body').children[0].textContent;
    assert.ok(overview.includes(route));
    assert.match(overview, /电表 B · 读取电流.*仪表读数-0\.01200E\+03 mA/);
    assert.doesNotMatch(overview, /驱动动作|read-current|板卡响应|Board response/);
    assert.equal(h.get('diagnostics-task-name').getAttribute('data-i18n-ignore'), '');
    const facts = h.get('diagnostics-body').children[0].children.find(el => el.className === 'task-report-facts');
    const reading = facts.children.find(el => el.children[0].textContent === '仪表读数');
    assert.equal(reading.children[1].getAttribute('data-i18n-ignore'), '');
    assert.match(h.get('diagnostics-task-technical').textContent, /驱动标识meter.*动作标识read-current.*控制器槽位0.*设备地址0/);
    assert.doesNotMatch(h.get('diagnostics-task-technical').textContent, /板卡响应|Board response/);
    h.get('diagnostics-refresh').click();
    h.take('/api/task').resolve({task:JSON.parse(JSON.stringify(task))}); await drain();
    assert.match(h.get('diagnostics-body').children[0].textContent, /电表 B · 读取电流.*仪表读数-0\.01200E\+03 mA/);
    if (i18n) assert.equal(i18n.translate('驱动动作 · 仪表读数 · 设备地址'), 'Driver action · Instrument reading · Device address');
  }
});

test('a missing receipt, stale reading or non-driver action never displays a measurement', async () => {
  const h = harness();
  h.take('/api/devices').resolve({devices:[{key:'A', serial:'SN-A', connection_id:'current', alive:true}]});
  await drain(); h.select('A');
  const result = {ok:true, action:'driver', control_result:'acknowledged', reading:{value:'0.00', unit:'mA'},
    control:{provider:'serial-driver', driver:'meter', driver_action:'read-current', acknowledged:true}};
  const base = {kind:'hardware-driver', actor:'web', state:'completed', outcome:'acknowledged', result};
  const tasks = [
    {...base, state:'interrupted', outcome:'unknown'},
    {...base, state:'running', outcome:'not-issued', result:{control:{...result.control, acknowledged:false}}},
    {...base, result:{...result, control_result:''}}, {...base, result:{...result, reading:{value:'NaN', unit:'mA'}}},
    {...base, result:{...result, reading:{value:'1e800', unit:'mA'}}},
    {...base, result:{...result, reading:{value:'1', unit:'mA\nV'}}},
    {...base, result:{...result, control:{...result.control, acknowledged:false}}},
    {...base, kind:'hardware-reset', result:{...result, action:'reset', control:{...result.control, driver_action_label:'自制动作'}}},
    {...base, result:{...result, reading:undefined, control:{...result.control, driver_action_label:'不\n显示'}}}, base,
  ].map((task, index) => ({...task, id:'driver-' + index}));
  h.take('/api/tasks').resolve({tasks}); await drain();
  const rows = h.get('d-tasks').children;
  assert.equal(rows.length, tasks.length);
  for (const row of rows.slice(0, -1)) assert.doesNotMatch(row.textContent, /mA|NaN/);
  assert.doesNotMatch(rows[1].textContent, /自制串口驱动/);
  assert.doesNotMatch(rows.at(-3).textContent, /自制动作|read-current/);
  assert.match(rows.at(-2).textContent, /read-current/);
  assert.match(rows.at(-1).textContent, /read-current.*0\.00 mA/);
});

test('task transport uses both board transfer legs and the recorded desktop or terminal route', () => {
  const route = harness().tasks.taskTransportRoute;
  assert.equal(route({kind:'file-copy',progress:{source_channel:'adb',destination_channel:'ssh'}}), 'USB ADB → SSH');
  const source = {channel:'adb',started_at:1700000000}, destination = {channel:'ssh'};
  assert.equal(route({kind:'file-copy',progress:{transfer:{source,destination}}}), 'USB ADB');
  assert.equal(route({kind:'file-copy',progress:{transfer:{source,destination:{...destination,started_at:1700000001}}}}), 'USB ADB → SSH');
  assert.equal(route({kind:'desktop-input',result:{desktop_route:'rdp-usb'}}), 'RDP（USB）');
  assert.equal(route({kind:'ssh-command',result:{ssh_receipt:{state:'exited'}}}), 'SSH');
  assert.equal(route({kind:'flash',outcome:'verified',flash_targets:[{target_id:'USB'}]}), 'USB Fastboot');
  assert.equal(route({kind:'flash',outcome:'not-issued',flash_targets:[{target_id:'USB'}]}), '');
  assert.equal(route({kind:'hardware-reset',result:{control:{provider:'esphome-board'}}}), '');
  assert.equal(route({kind:'hardware-reset',outcome:'issued',result:{control:{provider:'external'}}}), '外置板控驱动');
  assert.equal(route({kind:'hardware-reset',outcome:'not-issued',result:{control:{provider:'external'}}}), '');
  assert.equal(route({kind:'hardware-reset',outcome:'acknowledged',result:{control:{provider:'command'}}}), '控制机程序');
  assert.equal(route({kind:'hardware-reset',outcome:'not-issued',result:{control:{provider:'esphome-board',transport:'home-assistant'}}}), '');
  assert.equal(route({kind:'hardware-reset',outcome:'not-issued',result:{control:{provider:'esphome-board',transport:'serial',serial_written:true}}}), 'USB 串口');
  assert.equal(route({kind:'hardware-enter-download',outcome:'observed',result:{control:{provider:'esphome-board',transport:'serial'}},
    progress:{stages:[{phase:'sending-board-control'},{phase:'board-controller-acknowledged'},{phase:'board-usb-identity-verified'}]}}), 'USB 串口 → USB Fastboot');
  assert.equal(route({kind:'ssh-command',outcome:'not-issued',result:{ssh_receipt:{state:'checking'}}}), '');
});

test('clipboard tasks show the action name and transport in the task list and details', async () => {
  const h = harness();
  h.take('/api/devices').resolve({devices:[{key:'A',serial:'SN-A',connection_id:'current',alive:true}]});
  await drain(); h.select('A');
  const task = {id:'desktop-write', kind:'desktop-input', state:'completed', outcome:'acknowledged',
    result:{action:'clipboard', desktop_route:'rdp-usb', application_result:'clipboard-only'}};
  h.take('/api/tasks').resolve({tasks:[task]}); await drain();
  const card = h.get('d-tasks').children[0];
  assert.match(card.textContent, /写入桌面剪贴板/);
  card.children[1].children.find(child => child.textContent === '任务详情').click();
  h.take('/api/task').resolve({task}); await drain();
  assert.match(h.get('diagnostics-body').textContent, /写入桌面剪贴板.*RDP（USB）/);
});

test('task details follow the actual serial and SSH stages live and stop on the final receipt', async () => {
  let copied = '';
  const h = harness({execCommand() { copied = h.document.body.children.at(-1).value; return true; }});
  h.take('/api/devices').resolve({devices:[{key:'A',serial:'SN-A',connection_id:'current',alive:true}]});
  await drain(); h.select('A');
  const task = {id:'connect',kind:'ssh-connect',actor:'web',state:'running',
    progress:{stages:[{phase:'sending-probe',at_ms:1700000000000}]}};
  h.take('/api/tasks').resolve({tasks:[task]}); await drain();
  h.get('d-tasks').children[0].children[1].children.find(child => child.textContent === '任务详情').click();
  h.take('/api/task').resolve({task}); await drain();
  const body = h.get('diagnostics-body');
  assert.match(body.children[0].textContent, /执行中.*任务通路串口/);
  const technical = h.get('diagnostics-task-technical');
  technical.open = true;
  h.fire(h.timer(1500)[0]); await drain();
  h.take('/api/task').resolve({task:{...task,state:'completed',result:{sid:'ssh-test'},progress:{stages:[
    ...task.progress.stages,{phase:'opening-ssh-terminal',at_ms:1700000001000,endpoint:'192.0.2.4'}]}}}); await drain();
  assert.match(body.children[0].textContent, /已完成.*任务通路串口 → SSH/);
  assert.equal(h.get('diagnostics-task-technical'), technical);
  assert.equal(technical.open, true);
  assert.match(body.children.find(child => child.className === 'task-report-timeline').textContent,
    /打开 SSH 终端.*SSH · 192\.0\.2\.4/);
  body.children.find(child => child.className === 'ft-actions task-report-actions').children
    .find(child => child.textContent === '复制脱敏摘要').click();
  assert.match(copied, /任务通路 · 串口 → SSH/);
  assert.doesNotMatch(copied, /192\.0\.2\.4/);
  assert.equal(h.timer(1500), undefined);
});

test('external board control details show slot zero and its driver receipt', async () => {
  const h = harness();
  h.take('/api/devices').resolve({devices: [{key: 'A', serial: 'SN-A', connection_id: 'current', alive: true}]});
  await drain(); h.select('A');
  const task = {id: 'board-reset', kind: 'hardware-reset', actor: 'web', state: 'completed', outcome: 'acknowledged',
    result: {control: {provider:'external', driver:'esphome-board', slot:0, acknowledged:true,
      observation:'not-checked', driver_receipt_id:'fixture-receipt'}}};
  h.take('/api/tasks').resolve({tasks: [task]}); await drain();
  h.get('d-tasks').children[0].children[1].children.find(child => child.textContent === '任务详情').click();
  h.take('/api/task').resolve({task}); await drain();
  assert.match(h.get('diagnostics-body').children[0].textContent, /板卡响应未核对/);
  assert.match(h.get('diagnostics-task-technical').textContent,
    /外部程序.*esphome-board \/ 0.*控制器回执已确认 · fixture-receipt/);
});

async function rescueDetails(task, options = {}) {
  const h = harness(options);
  h.take('/api/access').resolve({board_recovery_authorized:options.authorized ?? true});
  h.take('/api/devices').resolve({devices:[{key:'A', serial:'SN-A', connection_id:'connection-A', alive:true}]});
  await drain(); h.select('A');
  h.take('/api/tasks').resolve({tasks:[task]}); await drain();
  const row = h.get('d-tasks').children[0];
  row.children[1].children.find(child => child.textContent === '任务详情').click();
  h.take('/api/task').resolve({task}); await drain();
  const body = h.get('diagnostics-body');
  const recovery = () => body.children.find(child => child.className === 'ft-actions task-report-actions').children
    .find(child => child.textContent === '确认停止并释放板卡');
  return {h, row, body, recovery};
}

test('automatic image recovery shows both original and replacement without offering a second release', async () => {
  const id='a'.repeat(24), next='b'.repeat(24);
  const task={id,kind:'image-prepare',state:'interrupted',outcome:'unknown',updated:1700000000,
    error:'collector restarted; execution outcome may be partial; not automatically replayed',
    targets:[{connection_id:'image-prepare:fixture'}],
    flash:{native_image_prepare:true,operation:'image-preparation',attempt_id:id,write_result:'not-started',
      cleanup_confirmed:true,recovery_required:false,recovery_confirmation:{actor:'collector',attempt_id:id,
        process_stopped_confirmed:true,retry_task_id:next}}};
  const pending=await rescueDetails({...task,image_recovery_pending:true,
    flash:{...task.flash,cleanup_confirmed:false,recovery_required:true,recovery_confirmation:undefined}});
  assert.match(pending.body.textContent,/正在自动恢复镜像准备/);
  assert.doesNotMatch(pending.body.textContent,/释放镜像占用|强制终止|not automatically replayed/);
  const {h,body}=await rescueDetails(task);
  assert.match(body.textContent,/镜像缓存已自动释放/);
  assert.match(body.textContent,new RegExp('重新准备任务'+next));
  assert.doesNotMatch(body.textContent,/释放镜像占用|核对板卡|not automatically replayed/);
  body.children.find(child=>child.className==='ft-actions task-report-actions').children
    .find(child=>child.textContent==='查看重新准备任务').click();
  const lookup=h.take('/api/task',request=>request.url.includes('id='+next));
  assert.equal(lookup.payload,undefined);
  lookup.resolve({task:{...task,id:next,state:'completed',outcome:'acknowledged',error:'',
    flash:{...task.flash,attempt_id:next,retry_of:id,recovery_confirmation:undefined}}});await drain();
  assert.match(body.textContent,new RegExp('原准备任务'+id));
});

test('an interrupted image is released from its original task without rerunning preparation or taking a board', async () => {
  const reason = '已确认镜像解包进程退出';
  const task = {id:'e'.repeat(24), kind:'image-prepare', state:'interrupted', outcome:'unknown', updated:1700000000,
    flash:{native_image_prepare:true, attempt_id:'d'.repeat(24), write_result:'not-started', recovery_required:true},
    result:{image:{name:'Debian-K3.tar.gz'}}};
  const release = body => body.children.find(child => child.className === 'ft-actions task-report-actions').children
    .find(child => child.textContent === '释放镜像占用');
  for (const [original, authorized] of [[task,false], [{...task,state:'running'},true],
    [{...task,flash:{...task.flash,attempt_id:undefined}},true],
    [{...task,flash:{...task.flash,recovery_required:false}},true]]) {
    const {body} = await rescueDetails(original,{authorized});
    assert.equal(release(body), undefined);
  }
  let confirmed = false, note = '';
  const {h,body} = await rescueDetails(task,{confirm:() => confirmed,prompt:() => note});
  assert.match(body.textContent, /镜像缓存待恢复/);
  assert.match(body.textContent, /未写盘/);
  release(body).click();
  confirmed = true;
  release(body).click();
  assert.equal(h.requests.filter(r => r.url === '/api/image-prepare').length, 0);
  note = reason;
  release(body).click();
  release(body).click();
  const request = h.take('/api/image-prepare');
  assert.deepEqual(request.body, {action:'recover',task_id:task.id,attempt_id:task.flash.attempt_id,reason,confirm_stopped:true});
  request.reject(new Error('lost reply')); await drain();
  const verify = h.take('/api/task');
  assert.equal(verify.url, '/api/task?id=' + task.id);
  verify.resolve({task:{...task,flash:{...task.flash,recovery_required:false,recovery_confirmation:{
    actor:'web',attempt_id:task.flash.attempt_id,reason,process_stopped_confirmed:true,confirmed_at:1700000001}}}});
  await drain();
  assert.equal(release(body), undefined);
  assert.match(body.textContent, /结果未知/);
  assert.match(h.get('diagnostics-status').textContent, /重新准备镜像/);
  assert.equal(h.requests.filter(r => r.url === '/api/image-prepare').length, 1);
  assert.equal(h.requests.filter(r => ['/api/task-recovery','/api/flash-recovery','/api/input-release'].includes(r.url)).length, 0);
});

test('serial driver recovery follows the original board task and preserves an unknown outcome', async () => {
  const reason = '控制器已停止，板上未通电';
  const original = {id:'d'.repeat(24), state:'failed', updated:1700000000, outcome:'unknown',
    result:{cleanup_confirmed:false, control:{provider:'serial-driver', driver:'bench-io'}}};
  for (const [kind, driver_action] of [['hardware-driver','read-current'], ['hardware-reset','reset']]) {
    const task = {...original, kind, result:{...original.result, control:{...original.result.control, driver_action}}};
    const {h,body,recovery} = await rescueDetails(task, {confirm:true, prompt:() => reason});
    assert.match(body.textContent, /待确认恢复/);
    recovery().click();
    const post = h.take('/api/task-recovery');
    assert.deepEqual(post.body, {id:task.id, expected_updated:task.updated, process_stopped_confirmed:true, reason});
    assert.equal(recovery().disabled, true);
    post.resolve({task:{...task, result:{...task.result, recovery_confirmation:{
      confirmed_stopped:true, previous_updated:task.updated, reason,
    }}}});
    await drain();
    assert.equal(recovery(), undefined);
    assert.match(body.textContent, /已人工释放，原结果不变/);
    assert.match(body.textContent, /结果未知/);
    assert.equal(h.requests.some(r => r.url === '/api/task-start'), false);
  }
  const task = {...original, kind:'hardware-reset'};
  for (const variant of [{kind:'flash'}, {updated:undefined}, {state:'running'}, {outcome:'not-issued'},
    {result:{...task.result, cleanup_confirmed:true}}, {result:{...task.result, control:{provider:'external'}}}]) {
    assert.equal((await rescueDetails({...task,...variant})).recovery(), undefined);
  }
  assert.equal((await rescueDetails(task,{authorized:false})).recovery(), undefined);
  const {h,recovery} = await rescueDetails(task,{confirm:false});
  recovery().click();
  assert.equal(h.requests.some(r => r.url === '/api/task-recovery'), false);
});

test('slot identification recovery releases only the exact reviewed hardware task', async () => {
  const task = {id:'3'.repeat(24), kind:'hardware-enter-download', state:'failed', outcome:'acknowledged',
    updated:1700000000, flash:{slot_control:{slot_number:0}}, result:{cleanup_confirmed:false}};
  const reason = '原识别任务和读端均已停止';
  const {h, body} = await rescueDetails(task, {confirm:true, prompt:() => reason});
  const recovery = () => body.children.find(child => child.className === 'ft-actions task-report-actions').children
    .find(child => child.textContent === '确认停止并释放控制槽位');
  recovery().click();
  const post = h.take('/api/task-recovery');
  assert.deepEqual(post.body, {id:task.id, expected_updated:task.updated, process_stopped_confirmed:true,
    reason});
  post.resolve({ok:true, task:{...task, result:{...task.result, recovery_confirmation:{
    confirmed_stopped:true, previous_updated:task.updated, reason,
  }}}});
  await drain();
  assert.equal(recovery(), undefined);
  assert.match(h.get('diagnostics-status').textContent, /原任务结果保持不变/);
  const {body:notOnboarding} = await rescueDetails({...task, flash:undefined}, {confirm:true});
  assert.doesNotMatch(notOnboarding.textContent, /确认停止并释放控制槽位/);
});

test('flash details distinguish pending cancellation from a confirmed or partial write', async () => {
  const task = {id:'writing', kind:'flash', state:'running', outcome:'issued', cancel_requested:true,
    flash:{write_result:{status:'not-started'}}, progress:{phase:'writing-nor', done:25, total:100}};
  const {h, body} = await rescueDetails(task);
  assert.match(body.children[0].textContent, /刷机执行中.*当前阶段写入 NOR25%.*已请求取消/);
  assert.doesNotMatch(body.children[0].textContent, /未写盘/);
  h.get('diagnostics-refresh').click();
  h.take('/api/task').resolve({task:{...task,state:'interrupted',outcome:'unknown',
    result:{write_result:{status:'unknown-or-partial'},verify_result:'not-completed'}}});
  await drain();
  assert.match(body.children[0].textContent, /已中断.*结果未知.*可能部分写入，结果待确认.*校验结果未完成/);
  assert.doesNotMatch(body.children[0].textContent, /25%|未写盘/);
});

test('the workbench opens the wiring editor for the selected board', async () => {
  const h = harness({wiring:true});
  h.take('/api/access').resolve({board_recovery_authorized:true});
  h.take('/api/devices').resolve({devices:[
    {key:'A', serial:'SN-A', connection_id:'connection-A', alive:true},
    {key:'B', serial:'SN-B', connection_id:'connection-B', alive:true},
  ]});
  await drain();
  h.select('A');
  h.take('/api/hardware').resolve({supported:true, actions:['reset']});
  await drain();
  h.select('B');
  h.take('/api/hardware').resolve({supported:true, actions:['reset']});
  await drain();
  h.get('board-slot-launcher').children[0].click();
  h.take('/api/control-slots', request => request.body.action === 'list').resolve({
    revision:'fixture-revision', connections:[], controllers:[], boards:[], bindings:[],
  });
  await drain();
  assert.match(h.document.body.children.at(-1).textContent, /绑定控制槽位 · SN-B/);
  assert.ok(!h.requests.some(request => request.url === '/api/task-start'));
});

test('registry degradation reaches the open workbench wiring editor and invalidates its USB draft', async () => {
  const h = harness({confirm:true});
  const board = {key:'A', serial:'SN-A', connection_id:'uart', alive:true};
  const inventory = {revision:'original', connections:[], controllers:[], bindings:[],
    boards:[{serial:board.serial, uart:'COM8'}], serial_controllers:[
      {key:'controller', connection_id:'control', port:'COM7', slots:[0], power_slots:[]}]};
  h.take('/api/access').resolve({board_recovery_authorized:true});
  h.take('/api/devices').resolve({devices:[board]});
  await drain();
  h.select('A');
  h.take('/api/hardware').resolve({supported:true, actions:['reset']});
  await drain();
  h.get('board-slot-launcher').children[0].click();
  const list = () => h.take('/api/control-slots', r => r.body.action === 'list' && r.body.serial === board.serial);
  list().resolve(inventory);
  await drain();
  const dialog = h.document.body.children.at(-1);
  const children = node => (node.children || []).flatMap(child => [child, ...children(child)]);
  const slot = () => children(dialog).find(n => n.getAttribute?.('id') === 'wiring-local-slot');
  const save = () => children(dialog).find(n => n.textContent === '保存串口接线' && n.tagName === 'button');
  slot().value = '0';
  slot().emit('change');
  assert.equal(save().disabled, false);
  const poll = async reply => {
    h.intervals.find(item => item.delay === 3000).fn();
    h.take('/api/devices').resolve(reply);
    await drain();
  };
  await poll({devices:[board, {key:'B', registry_degraded:true}]});
  assert.equal(save().disabled, true);
  await poll({devices:[], registry_degraded:true});
  await poll({devices:[]});
  assert.match(dialog.textContent, /注册库响应慢/);
  assert.equal(save().disabled, true);
  save().emit('click');
  assert.ok(!h.requests.some(r => r.body?.action === 'save-serial'));
  await poll({devices:[], registry_degraded:false});
  list().resolve({...inventory, revision:'fresh'});
  await drain();
  assert.equal(slot().value, '');
  assert.equal(save().disabled, true);
  slot().value = '0';
  slot().emit('change');
  save().click();
  assert.equal(h.take('/api/control-slots', r => r.body.action === 'save-serial').body.revision, 'fresh');
});

test('wiring scopes tokens to the chosen controller and opens the task blocking a slot', async () => {
  const h = harness({wiring:true, confirm:true});
  const origin = 'https://ha.example.test', revision = 'fixture-revision';
  const controller = (id, credential_saved) => ({id, origin, name:'Controller '+id, area:'Desk', credential_saved});
  const controllers = [controller('A', false), controller('B', true)];
  const scan = (id, ...slots) => ({origin, scan:id, controllers, slots});
  const row = (id, number) => ({key:id+'/'+number, name:'Controller '+id, area:'Desk',
    entities:{'enter-download':'button.fixture'}, present:true, serial:'', allow_agent:false});
  const blocking = 'f'.repeat(24), details = [];
  void h.wiring.open(null, {key:'fixture-key', connection_id:'fixture-uart'}, id => details.push(id), 'COM13');
  const request = action => h.take('/api/control-slots', req => req.body.action === action);
  request('list').resolve({revision, connections:[origin], controllers, boards:[], bindings:[]});
  await drain();
  const dialog = h.document.body.children.at(-1);
  assert.match(dialog.textContent, /COM13.*串口接的是目标板/);
  const children = node => (node.children || []).flatMap(child => [child, ...children(child)]);
  const button = label => children(dialog).find(node => node.tagName === 'button' && node.textContent === label);
  const select = () => children(dialog).find(node => node.tagName === 'select');
  const token = () => children(dialog).find(node => node.tagName === 'input' && node.getAttribute('type') === 'password');
  token().value = 'fixture-token-a'; token().emit('input');
  button('检测控制器').click();
  const preview = request('discover');
  assert.deepEqual([preview.body.controller, preview.body.token], ['', 'fixture-token-a']);
  preview.resolve(scan(''));
  await drain();
  assert.ok(button('保存接线').disabled, 'preview cannot be saved');
  select().value = 'A'; select().emit('change');
  const first = request('discover');
  assert.deepEqual([first.body.controller, first.body.token], ['A', 'fixture-token-a']);
  first.resolve(scan('scope-a', row('A',1)));
  await drain();
  assert.match(dialog.textContent, /槽位 1/);
  select().value = 'B'; select().emit('change');
  const second = request('discover');
  assert.deepEqual([second.body.controller, second.body.token], ['B', '']);
  assert.equal(token().value, '');
  second.resolve(scan('scope-b', row('B',2)));
  await drain();
  assert.doesNotMatch(dialog.textContent, /槽位 1/);
  button('进入下载模式并识别').click();
  const start = request('identify-slot');
  assert.deepEqual([start.body.scan, start.body.slot, start.body.key, start.body.connection_id],
    ['scope-b', 'B/2', 'fixture-key', 'fixture-uart']);
  assert.match(h.dialogs.at(-1).text, /目标板串口：COM13/);
  start.resolve({error:'原槽位任务仍占用', blocking_task_id:blocking}, 423);
  await drain();
  assert.match(dialog.textContent, /原槽位任务仍占用（阻塞任务：f{24}）/);
  button('任务详情').click();
  assert.deepEqual(details, [blocking]);
  assert.equal(h.requests.filter(req => req.body?.action === 'identify-slot').length, 1);
});

test('slot identification reports the automatic slot save and keeps manual save when it failed', async () => {
  for (const [binding, expected, pendingChange] of [
    [{state:'saved', revision:'r'.repeat(64)}, /槽位接线已自动保存/, false],
    [{state:'identity-bound-slot-unsaved', reason:'revision-conflict', message:'身份已绑定、槽位未保存'},
      /身份已绑定、槽位未保存/, true],
  ]) {
    const h = harness({wiring:true, confirm:true});
    const origin = 'https://ha.example.test', revision = 'fixture-revision';
    const controllers = [{id:'A', origin, name:'Controller A', area:'Desk', credential_saved:true}];
    const row = {key:'A/1', name:'Controller A', area:'Desk', entities:{'enter-download':'button.fixture'},
      present:true, serial:'', allow_agent:false};
    let saved = 0;
    void h.wiring.open(null, {key:'fixture-key', connection_id:'fixture-uart'}, () => {}, 'COM13');
    const request = action => h.take('/api/control-slots', req => req.body.action === action);
    request('list').resolve({revision, connections:[origin], controllers, boards:[], bindings:[]});
    await drain();
    const dialog = h.document.body.children.at(-1);
    const children = node => (node.children || []).flatMap(child => [child, ...children(child)]);
    const button = label => children(dialog).find(node => node.tagName === 'button' && node.textContent === label);
    const select = () => children(dialog).find(node => node.tagName === 'select');
    select().value = 'A'; select().emit('change');
    request('discover').resolve({origin, scan:'scope-a', controllers, slots:[row]});
    await drain();
    button('进入下载模式并识别').click();
    const start = request('identify-slot');
    start.resolve({task:{id:'a'.repeat(24), state:'completed', kind:'hardware-enter-download',
      result:{serial:'SN-EXAMPLE-1', slot_binding:binding}}});
    await drain();
    assert.match(dialog.textContent, expected);
    // A failed automatic save leaves this slot as a pending change, so the
    // existing manual save stores it; a saved slot has nothing pending.
    assert.equal(!!button('撤销变更'), pendingChange, JSON.stringify(binding));
    saved += h.requests.filter(req => req.body?.action === 'save').length;
    assert.equal(saved, 0, 'the browser never saves on its own');
  }
});

/* Stored wiring diagnoses mirror the Go classifier's reply: eight checks in
   its fixed order, one stable code, actions and no console text. */
function wiringCheck(step, status, code = '') { return {step, status, code}; }
function wiringDiagnosisFixture(code, checks, actions = [], extra = {}) {
  const severity = ['ok', 'ready', 'ready-pair-only'].includes(code) ? 'ok'
    : ['pair-only-pending-serial', 'boot-output-unmarked', 'echo-from-other-uart'].includes(code) ? 'warning' : 'error';
  return {version:1, code, severity, step:'', mode:'identity', identity_status:'confirmed',
    serial:'SN-EXAMPLE-1', uart_port:'COM8', usb_path:'', target_id:'', target_generation:'',
    checks, actions, rotation:null, ...extra};
}
const WIRING_STEPS = ['controller', 'control', 'boot-output', 'usb', 'loader', 'echo', 'identity', 'binding'];

function probeDiagnosis(code = 'ready') {
  const codes = ['controller-online', 'controller-acknowledged', 'boot-output-observed', 'usb-enumerated',
    'loader-ready', 'uart-echo-matched', 'identity-confirmed', ''];
  return wiringDiagnosisFixture(code, WIRING_STEPS.map((step, i) => wiringCheck(step, i === 7 ? 'pending' : 'ok', codes[i])),
    code === 'unknown' ? ['check-task-receipt'] : [], {usb_path:'1.2', target_id:'c'.repeat(24)});
}

function probeReceipt(slot, code = 'ready') {
  return {slot, status:'probed', serial:'SN-EXAMPLE-1', uart_connection_id:'a'.repeat(24),
    usb:{endpoint:'1.2', target_id:'c'.repeat(24)}, diagnosis:probeDiagnosis(code)};
}

test('probe diagnosis keeps pending binding separate from failures in slot history', async () => {
  const {panels, rescan} = await openWiringWithDiagnosis(null);
  const receipt = {...probeReceipt(1), message:'original detail'};
  const task = {id:'b'.repeat(24), kind:'hardware-enter-download', state:'running',
    flash:{identify_batch:{controller:'A'}}, result:{operation:'identify-batch', slots:[receipt]}};
  async function show(diagnosis) {
    receipt.diagnosis = diagnosis;
    (await rescan()).resolve({tasks:[task]});
    await drain();
    return panels()[0];
  }
  for (const code of ['ready', 'unknown']) {
    const panel = await show(probeDiagnosis(code));
    assert.match(panel.textContent, /待绑定.*original detail.*绑定待运行/);
    assert.doesNotMatch(panel.textContent, /全部通过|预检通过|查看任务记录|失败|已保存/);
  }
  for (const code of ['ready', 'unknown']) {
    for (const field of ['serial', 'uart_port', 'usb_path']) {
      const panel = await show({...probeDiagnosis(code), [field]:''});
      assert.doesNotMatch(panel.textContent, /待绑定|预检通过/);
    }
    const incomplete = probeDiagnosis(code);
    incomplete.checks[3].status = 'pending';
    assert.doesNotMatch((await show(incomplete)).textContent, /待绑定|预检通过/);
    const missingEcho = probeDiagnosis(code);
    missingEcho.checks[5].code = '';
    assert.doesNotMatch((await show(missingEcho)).textContent, /待绑定|预检通过/);
  }
  receipt.uart_connection_id = '';
  assert.match((await show(probeDiagnosis('unknown'))).textContent, /没有留下足够的证据.*查看任务记录/);
  receipt.status = 'failed';
  assert.match((await show(probeDiagnosis('unknown'))).textContent, /没有留下足够的证据.*original detail/);
  receipt.code = 'console-changed';
  assert.match((await show(probeDiagnosis())).textContent, /失败.*回显串口已经不在线.*original detail/);
  Object.assign(receipt, probeReceipt(1), {code:''});
  for (const code of ['ready', 'unknown']) {
    task.id = code === 'ready' ? 'c'.repeat(24) : 'd'.repeat(24);
    task.state = 'interrupted';
    assert.match((await show(probeDiagnosis(code))).textContent, /已中断.*未记录绑定结果.*original detail.*绑定结果未知/);
    task.state = 'running';
    assert.match((await show(probeDiagnosis(code))).textContent, /已中断.*未记录绑定结果/);
  }
});

test('probe diagnosis in task details preserves the later cancellation and restore result', async () => {
  for (const state of ['running', 'interrupted', 'cancelled']) {
    const h = harness({i18n:englishI18n()});
    h.take('/api/devices').resolve({devices:[{key:'A', serial:'SN-A', connection_id:'current', alive:true}]});
    await drain(); h.select('A');
    const task = {id:'b'.repeat(24), kind:'hardware-enter-download', state,
      result:{operation:'identify-batch', slots:state !== 'cancelled' ? [probeReceipt(0), probeReceipt(1, 'unknown')] : [
        {slot:0, status:'not-run', code:'bind-not-run', diagnosis:probeDiagnosis(), message:'raw detail'},
        {slot:1, status:'not-run', code:'bind-not-run', diagnosis:probeDiagnosis('unknown')},
        {slot:2, status:'bound', diagnosis:probeDiagnosis(), restore:{result:'reset', verification:'linux', verified:true}},
      ]}};
    h.take('/api/tasks').resolve({tasks:[task]}); await drain();
    h.get('d-tasks').children[0].children[1].children.find(child => child.textContent === '任务详情').click();
    h.take('/api/task').resolve({task}); await drain();
    const body = h.get('diagnostics-task-technical').textContent;
    if (state === 'running') {
      assert.match(body, /Binding pending.*Binding pending/);
      assert.doesNotMatch(body, /Unknown reason|Saved|All eight/);
    } else if (state === 'interrupted') {
      assert.match(body, /No binding result recorded.*No binding result recorded/);
      assert.doesNotMatch(body, /Binding pending|Saved|All eight/);
    } else {
      assert.match(body, /raw detail.*bind-not-run.*bind-not-run.*Linux boot messages seen/);
      assert.doesNotMatch(body, /Binding pending|Unknown reason|Ready/);
    }
  }
});

async function openWiringWithDiagnosis(diagnosis, serial = 'SN-EXAMPLE-1', tasks) {
  const h = harness({wiring:true, confirm:true});
  const origin = 'https://ha.example.test', revision = 'fixture-revision';
  const controllers = [{id:'A', origin, name:'Controller A', area:'Desk', credential_saved:true}];
  const row = {key:'A/1', name:'Controller A', area:'Desk', entities:{'enter-download':'button.fixture'},
    present:true, serial, allow_agent:false};
  const details = [];
  void h.wiring.open(null, null, id => details.push(id));
  const request = action => h.take('/api/control-slots', req => req.body.action === action);
  request('list').resolve({revision, connections:[origin], controllers,
    boards:[{serial, uart:'COM8'}], bindings:[{origin, key:'A/1', serial}]});
  await drain();
  const dialog = h.document.body.children.at(-1);
  const children = node => (node.children || []).flatMap(child => [child, ...children(child)]);
  const controllerSelect = children(dialog).find(node => node.tagName === 'select');
  controllerSelect.value = 'A'; controllerSelect.emit('change');
  request('discover').resolve({origin, scan:'scope-a', controllers, slots:[row]});
  await drain();
  h.take('/api/tasks', req => req.url === '/api/tasks?limit=20').resolve({tasks:tasks || [{
    id:'a'.repeat(24), kind:'hardware-enter-download', state:'completed',
    result:{diagnosis}, flash:{slot_control:{slot_number:1, controller:'Controller A', prior_serial:serial}},
  }]});
  await drain();
  const panels = () => children(dialog).filter(node => node.className === 'wiring-diagnosis');
  const rescan = async (rows = [row]) => {
    children(dialog).find(node => node.tagName === 'button' && node.textContent === '读取槽位').click();
    request('discover').resolve({origin, scan:'scope-a', controllers, slots:rows});
    await drain();
    return h.take('/api/tasks', req => req.url === '/api/tasks?limit=20');
  };
  return {h, dialog, children, details, panels, rescan, row, request};
}

test('every stored wiring diagnosis code has one Chinese sentence', () => {
  const h = harness({wiring:true});
  const codes = ['ok', 'ready', 'ready-pair-only', 'pair-only-pending-serial', 'boot-output-unmarked',
    'echo-from-other-uart', 'controller-offline', 'control-not-sent', 'controller-not-acknowledged', 'no-boot-output', 'no-new-usb',
    'ambiguous-new-usb', 'loader-unavailable', 'loader-prepare-failed', 'uart-not-wired', 'uart-not-collected',
    'uart-ambiguous', 'serial-mismatch', 'eeprom-empty', 'eeprom-placeholder', 'eeprom-i2c-failure',
    'eeprom-conflict', 'executor-unavailable', 'uart-already-identified', 'cancelled', 'unknown'];
  for (const code of codes) {
    const text = h.diagnosis.diagnosisText(code);
    assert.ok(text && !text.startsWith('未知诊断代码'), code);
    assert.match(text, /。$/, code);
    assert.equal(text.split('。').filter(Boolean).length, 1, code + ' is one sentence');
  }
  assert.deepEqual([...h.diagnosis.steps], WIRING_STEPS);
  for (const step of WIRING_STEPS) assert.ok(h.diagnosis.stepText(step), step);
  for (const status of ['ok', 'warn', 'fail', 'skip', 'pending']) assert.ok(h.diagnosis.statusText(status), status);
  for (const action of ['check-controller-usb', 'check-reset-wire', 'check-uart-cable', 'check-uart-tx-rx',
    'check-usb-cable', 'identify-one-board', 'check-executor', 'start-uart-collection', 'select-echoing-uart',
    'check-board-identity', 'initialise-eeprom', 'check-eeprom-bus', 'resolve-serial-conflict', 'install-executor',
    'select-pending-uart', 'check-board-status', 'check-task-receipt', 'retry']) {
    assert.ok(h.diagnosis.actionText(action), action);
  }
});

test('a slot row shows the stored diagnosis of its latest task with eight steps and actions', async () => {
  const diagnosis = wiringDiagnosisFixture('uart-not-wired', [
    wiringCheck('controller', 'ok', 'controller-online'), wiringCheck('control', 'ok', 'controller-acknowledged'),
    wiringCheck('boot-output', 'ok', 'boot-output-observed'), wiringCheck('usb', 'ok', 'usb-enumerated'),
    wiringCheck('loader', 'skip'), wiringCheck('echo', 'fail', 'uart-not-wired'),
    wiringCheck('identity', 'skip'), wiringCheck('binding', 'skip'),
  ], ['check-uart-cable', 'check-uart-tx-rx']);
  const {dialog, children} = await openWiringWithDiagnosis(diagnosis);
  const panel = children(dialog).find(node => node.className === 'wiring-diagnosis');
  assert.ok(panel, 'the slot row keeps the diagnosis of its latest task');
  const steps = children(panel).filter(node => node.tagName === 'li' && node.dataset.status);
  assert.deepEqual(steps.map(node => node.dataset.step), WIRING_STEPS);
  assert.equal(steps.find(node => node.dataset.step === 'echo').dataset.status, 'fail');
  assert.equal(steps.find(node => node.dataset.step === 'identity').dataset.status, 'skip');
  assert.match(panel.textContent, /串口回显/);
  assert.match(panel.textContent, /选中的串口在采集，但没有收到回显。/);
  assert.match(panel.textContent, /建议动作/);
  assert.match(panel.textContent, /检查串口线/);
  assert.match(panel.textContent, /检查串口 TX\/RX 是否接反/);
});

test('slot diagnoses use the newest matching receipt, including a failed batch slot without a serial', async () => {
  const {dialog, panels, row, rescan, children, details} = await openWiringWithDiagnosis(wiringDiagnosisFixture('no-new-usb', []));
  const old = {id:'a'.repeat(24), kind:'hardware-enter-download', state:'failed', created:20,
    flash:{slot_control:{slot_number:1, controller:'Controller A', prior_serial:row.serial}},
    error:'old failure', result:{diagnosis:wiringDiagnosisFixture('no-new-usb', [])}};
  const batch = {id:'b'.repeat(24), kind:old.kind, state:'completed', created:10, updated:30,
    flash:{identify_batch:{controller:'A'}, slot_control:{slot_number:3, controller:'A', prior_serial:row.serial}},
    error:'whole batch error', result:{operation:'identify-batch', slots:[
      {slot:1, serial:row.serial, status:'bound', diagnosis:{code:'unknown', severity:'error'}},
      {slot:2, status:'failed', code:'control-not-sent', message:'slot two refusal', blocking_task_id:'c'.repeat(24),
        diagnosis:{code:'unknown', checks:[wiringCheck('controller', 'ok', 'controller-online')]}},
      {slot:3, status:'failed', code:'controller-offline', message:'unrelated failure'},
    ]}};
  const rows = [row, {...row, key:'A/2', serial:''}];
  (await rescan(rows)).resolve({tasks:[old, batch]});
  await drain();
  assert.equal(panels().length, 1);
  assert.equal(panels()[0].getAttribute('data-code'), 'control-not-sent');
  assert.match(panels()[0].textContent, /没有发出控制请求.*slot two refusal.*阻塞任务.*c{24}.*控制器在线/);
  assert.doesNotMatch(dialog.textContent, /old failure|whole batch error|unrelated failure|未知原因|控制器不在线|没有出现新的下载 USB/);
  children(panels()[0]).filter(node => node.tagName === 'button').forEach(button => button.click());
  assert.deepEqual(details, [batch.id, 'c'.repeat(24)]);
  batch.result.slots[0].diagnosis = wiringDiagnosisFixture('ok', []);
  batch.result.slots[0].code = 'controller-offline';
  (await rescan(rows)).resolve({tasks:[old, batch]});
  await drain();
  assert.deepEqual(panels().map(panel => panel.getAttribute('data-code')), ['ok', 'control-not-sent']);
  assert.match(panels()[0].textContent, /八步接线检查全部通过/);
  batch.result.slots = [{slot:1, prior_serial:row.serial, status:'failed', message:'missing diagnostic evidence'}];
  (await rescan(rows)).resolve({tasks:[batch]});
  await drain();
  assert.equal(panels().length, 1);
  assert.match(panels()[0].textContent, /missing diagnostic evidence/);
});

test('slot diagnoses exclude other boards, controllers, providers and missing board references', async () => {
  const {panels, row, rescan} = await openWiringWithDiagnosis(wiringDiagnosisFixture('ok', []));
  const task = {id:'a'.repeat(24), kind:'hardware-enter-download', error:'other task'};
  const single = fields => ({...task, flash:{slot_control:{slot_number:1, controller:'A', ...fields}}});
  const batch = (controller, receipt) => ({...task, flash:{identify_batch:{controller}, slot_control:{prior_serial:row.serial}},
    result:{slots:[{slot:1, code:'no-new-usb', ...receipt}]}});
  (await rescan()).resolve({tasks:[single({}), single({prior_serial:'OTHER'}),
    single({prior_serial:row.serial, provider:'esphome-board'}),
    single({prior_serial:row.serial, controller:'B'}), single({prior_serial:row.serial, slot_number:0}),
    batch('B', {serial:row.serial}), batch('A', {}), batch('A', {serial:'OTHER', prior_serial:row.serial}),
    batch('A', {serial:row.serial, identity:{serial:'OTHER'}}), batch('A', {controller:'B', serial:row.serial})]});
  await drain();
  assert.equal(panels().length, 0);
});

function slotDigest(origin, key) {
  return require('node:crypto').createHash('sha256').update(origin + '\0' + key).digest('hex');
}

test('slot digests isolate same-name controllers and the same batch controller at another origin', async () => {
  const {panels, row, rescan, dialog} = await openWiringWithDiagnosis(null, '', []);
  const digest = slotDigest('https://ha.example.test', row.key);
  const other = slotDigest('https://ha.example.test', 'B/1');
  const elsewhere = slotDigest('https://other.example.test', row.key);
  const single = slot_digest => ({id:'a'.repeat(24), kind:'hardware-enter-download', state:'failed',
    flash:{slot_control:{controller:row.name, slot_number:1, slot_digest}}, error:'single failure'});
  const batch = slot_digest => ({id:'b'.repeat(24), kind:'hardware-enter-download', state:'completed',
    flash:{identify_batch:{controller:'A', slots:[{slot:1, slot_digest}, {slot:2, slot_digest:other}]},
      slot_control:{controller:'A', slot_number:2, slot_digest:other}},
    result:{operation:'identify-batch', controller:'A', slots:[{slot:1, controller:'A', status:'failed',
      code:'controller-offline', diagnosis:{code:'unknown', checks:[wiringCheck('controller', 'ok', 'controller-online')]}}]}});
  const scanned = [{...row, slot_digest:digest}];
  (await rescan(scanned)).resolve({tasks:[single(other), batch(elsewhere)]});
  await drain();
  assert.equal(panels().length, 0);
  (await rescan(scanned)).resolve({tasks:[single(digest)]});
  await drain();
  assert.match(dialog.textContent, /single failure/);
  (await rescan(scanned)).resolve({tasks:[batch(digest)]});
  await drain();
  assert.match(panels()[0].textContent, /控制器检查与诊断码矛盾.*controller-offline.*控制器在线/);
  assert.equal(panels()[0].getAttribute('data-code'), 'controller-offline');
  assert.doesNotMatch(dialog.textContent, /控制器不在线|single failure/);
  (await rescan()).resolve({tasks:[single(digest), batch(digest)]});
  await drain();
  assert.equal(panels().length, 0, 'a legacy scan cannot verify a digest');
  (await rescan()).resolve({tasks:[single(undefined)]});
  await drain();
  assert.match(dialog.textContent, /single failure/);
});

test('slot diagnosis refresh retains matching panels on failure and ignores obsolete responses', async () => {
  const {panels, row, rescan, dialog} = await openWiringWithDiagnosis(wiringDiagnosisFixture('ok', []));
  const late = await rescan();
  for (const status of [503, 413, 200]) {
    (await rescan()).resolve({}, status);
    await drain();
    assert.match(dialog.textContent, /无法读取最近的任务/);
    assert.equal(panels()[0].getAttribute('data-code'), 'ok');
  }
  late.resolve({tasks:[]});
  await drain();
  assert.equal(panels().length, 1);
  (await rescan([{...row, serial:'OTHER'}])).resolve({}, 503);
  await drain();
  assert.equal(panels().length, 0);
  (await rescan()).resolve({tasks:[]});
  await drain();
  assert.doesNotMatch(dialog.textContent, /无法读取最近的任务/);
});

test('slot preflight refusal links both the failed task and its blocker despite a late history reply', async () => {
  const {panels, rescan, children, dialog, details, request} = await openWiringWithDiagnosis(null);
  const late = await rescan();
  children(dialog).find(node => node.tagName === 'button' && node.textContent === '复位核对').click();
  const id = 'd'.repeat(24), blocker = 'e'.repeat(24);
  request('verify-slot').resolve({task:{id, state:'failed', updated:1700000000,
    error:'该槽位的板卡仍被控制任务占用，未发送控制请求（阻塞任务：' + blocker + '）',
    result:{diagnosis:wiringDiagnosisFixture('control-not-sent', [], ['check-board-status'])}}});
  await drain();
  late.resolve({tasks:[]});
  await drain();
  const panel = panels()[0];
  assert.match(panel.textContent, /2023.*d{24}.*发送前的检查未通过.*仍被控制任务占用.*阻塞任务.*e{24}.*核对原板是否在线或被占用/);
  children(panel).filter(node => node.tagName === 'button').forEach(button => button.click());
  assert.deepEqual(details, [id, blocker]);
});

test('slot diagnosis keeps the preflight reason from old archives without a diagnosis', async () => {
  const {panels} = await openWiringWithDiagnosis(null, 'SN-A', [{id:'a'.repeat(24), kind:'hardware-enter-download',
    state:'failed', error:'board control preflight failed; no control request sent',
    flash:{slot_control:{slot_number:1, controller:'A', prior_serial:'SN-A'}}}]);
  assert.match(panels()[0].textContent, /发送前检查失败，未向控制器发出指令/);
});

test('a pending stored diagnosis keeps all eight steps and shows 待运行', async () => {
  const diagnosis = wiringDiagnosisFixture('cancelled', [
    wiringCheck('controller', 'ok', 'controller-online'), wiringCheck('control', 'pending'),
    wiringCheck('boot-output', 'pending'), wiringCheck('usb', 'pending'), wiringCheck('loader', 'pending'),
    wiringCheck('echo', 'pending'), wiringCheck('identity', 'pending'), wiringCheck('binding', 'pending'),
  ]);
  const {dialog, children} = await openWiringWithDiagnosis(diagnosis);
  const panel = children(dialog).find(node => node.className === 'wiring-diagnosis');
  assert.ok(panel);
  const steps = children(panel).filter(node => node.tagName === 'li' && node.dataset.status);
  assert.equal(steps.length, 8);
  assert.equal(steps.filter(node => node.dataset.status === 'pending').length, 7);
  assert.match(panel.textContent, /待运行/);
  assert.match(panel.textContent, /识别被取消。/);
});

test('a bound slot ignores the pair-only diagnosis of its UART history', async () => {
  const h = harness({wiring:true});
  const origin = 'https://ha.example.test', revision = 'fixture-revision', serial = 'SN-EXAMPLE-1';
  const controllers = [{id:'A', origin, name:'Controller A', area:'Desk', credential_saved:true}];
  const row = {key:'A/1', name:'Controller A', area:'Desk', entities:{'enter-download':'button.fixture'},
    present:true, serial, allow_agent:false};
  const diagnosis = wiringDiagnosisFixture('pair-only-pending-serial', [
    wiringCheck('controller', 'ok', 'controller-online'), wiringCheck('control', 'ok', 'controller-acknowledged'),
    wiringCheck('boot-output', 'ok', 'boot-output-observed'), wiringCheck('usb', 'ok', 'usb-enumerated'),
    wiringCheck('loader', 'ok', 'loader-not-required'), wiringCheck('echo', 'ok', 'uart-echo-matched'),
    wiringCheck('identity', 'warn', 'identity-pending'), wiringCheck('binding', 'ok', 'binding-requested'),
  ], [], {mode:'pair-only', identity_status:'pending', serial:''});
  void h.wiring.open(null, null);
  const request = action => h.take('/api/control-slots', req => req.body.action === action);
  request('list').resolve({revision, connections:[origin], controllers,
    boards:[{serial, uart:'COM8'}], bindings:[{origin, key:'A/1', serial}]});
  await drain();
  const dialog = h.document.body.children.at(-1);
  const children = node => (node.children || []).flatMap(child => [child, ...children(child)]);
  const select = children(dialog).find(node => node.tagName === 'select');
  select.value = 'A'; select.emit('change');
  request('discover').resolve({origin, scan:'scope-a', controllers, slots:[row]});
  await drain();
  // The pair-only task is found through the UART's connection identity, which
  // a later serial login resolved to this board. Its empty serial still means
  // it never described this bound slot.
  h.take('/api/tasks', req => req.url === '/api/tasks?limit=20').resolve({tasks:[{
    id:'a'.repeat(24), kind:'hardware-enter-download', state:'completed',
    result:{serial:'', paired:{connection_id:'fixture-uart', by_path:'/dev/serial/by-path/example',
      usb_endpoint:'2.3.1'}, diagnosis},
    flash:{slot_control:{slot_number:1, controller:'Controller A', prior_serial:serial}},
  }]});
  await drain();
  assert.equal(children(dialog).find(node => node.className === 'wiring-diagnosis'), undefined,
    'a pair-only task must not paint a diagnosis on a bound slot');
  assert.doesNotMatch(dialog.textContent, /板号待定/);
});

async function pendingWiringHistory(duplicateName = false) {
  const h = harness({wiring:true, confirm:true});
  const origin = 'http://ha.example.test';
  const controllers = [{id:'A', origin, name:'Controller A', area:'Desk', credential_saved:true}];
  if (duplicateName) controllers.push({...controllers[0], id:'B'});
  const uart = {key:'fixture-board', connection_id:'fixture-uart'};
  const inventory = {revision:'revision', connections:[origin], controllers, boards:[], bindings:[], pending_uarts:[uart]};
  const digest = slotDigest(origin, 'A/1');
  const row = {key:'A/1', name:'Controller A', area:'Desk', entities:{'enter-download':'button.fixture'},
    present:true, serial:'', allow_agent:false, slot_digest:digest};
  const request = action => h.take('/api/control-slots', req => req.body.action === action);
  const pairingRequest = () => h.take('/api/tasks', req => req.url.includes('connection_id=fixture-uart'));
  const paired = {id:'a'.repeat(24), kind:'hardware-enter-download', state:'completed', updated:10,
    flash:{slot_control:{controller:row.name, slot_number:1, slot_digest:digest}},
    result:{serial:'', paired:{connection_id:uart.connection_id, slot_digest:digest},
      diagnosis:wiringDiagnosisFixture('pair-only-pending-serial', [], [], {serial:''})}};
  const failure = {id:'c'.repeat(24), kind:paired.kind, state:'failed', updated:100, error:'new live error',
    flash:paired.flash, result:{diagnosis:wiringDiagnosisFixture('control-not-sent', [], [], {serial:''})}};
  void h.wiring.open(null, uart, undefined, 'COM8');
  const dialog = h.document.body.children.at(-1);
  const children = node => (node.children || []).flatMap(child => [child, ...children(child)]);
  const button = label => children(dialog).find(node => node.tagName === 'button' && node.textContent === label);
  const panel = () => children(dialog).find(node => node.className === 'wiring-diagnosis');
  const scan = async (initial = false, slot = row) => {
    if (initial) {
      request('list').resolve(inventory);
      await drain();
      pairingRequest().resolve({tasks:[]});
      const controller = children(dialog).find(node => node.tagName === 'select');
      controller.value = 'A'; controller.emit('change');
    } else button('读取槽位').click();
    request('discover').resolve({origin, scan:'scope-a', controllers, slots:[slot]});
    await drain();
    return {pair:pairingRequest(), recent:h.take('/api/tasks', req => req.url === '/api/tasks?limit=20')};
  };
  return {h, dialog, request, paired, failure, row, panel, button, scan};
}

// v1.19.184 scans omit the digest, but the task already carries the
// admission and the original UART target. A successful read has no slot_binding.
async function startWiringIdentification(legacy, compactStart = false) {
  const ui = await pendingWiringHistory();
  const {h, row, button, request, scan} = ui;
  const scanned = {...row};
  if (legacy) delete scanned.slot_digest;
  const history = await scan(true, scanned);
  button('进入下载模式并识别').click();
  const post = request('identify-slot');
  const {request_id, connection_id} = post.body;
  const task = {id:'d'.repeat(24), kind:'hardware-enter-download', actor:'web', request_id,
    targets:[{connection_id, serial:''}],
    flash:{request_id, attempt_id:request_id, slot_control:{controller:row.name, slot_number:1,
      prior_serial:'', slot_digest:row.slot_digest}}};
  post.resolve({task:{...(compactStart ? {id:task.id} : task), state:'running'}});
  await drain();
  const poll = h.take('/api/task', req => req.url.includes('id=' + task.id));
  const result = {serial:'SN-EXAMPLE-1', control_result:'acknowledged', flash_usb:'2.3',
    control:{provider:'home-assistant', controller:row.name, slot:1, acknowledged:true, observation:'usb-identity-verified'}};
  return {...ui, history, poll, task:{...task, state:'completed', result}};
}

test('live slot identification accepts v1.19.184 and current receipts without reviving late pairing history', async () => {
  for (const legacy of [true, false]) {
    const {dialog, button, task, poll, history, paired, h} = await startWiringIdentification(legacy);
    poll.resolve({task});
    await drain();
    history.pair.resolve({tasks:[paired]});
    history.recent.resolve({tasks:[]});
    await drain();
    assert.match(dialog.textContent, /已识别 SN-EXAMPLE-1。核对槽位后点击保存接线/);
    assert.ok(button('撤销变更'));
    assert.doesNotMatch(dialog.textContent, /任务响应与请求不匹配|板号待定/);
    assert.equal(h.requests.filter(item => item.body?.action === 'identify-slot').length, 1);
    assert.ok(!h.requests.some(item => item.body?.action === 'save'));
  }
});

test('live slot identification preserves original errors and matching pair-only results across scan versions', async () => {
  for (const legacy of [true, false]) {
    const failed = await startWiringIdentification(legacy, true);
    failed.poll.resolve({task:{...failed.task, state:'failed', result:null, error:'原板卡已上线，未发送控制请求'}});
    await drain();
    assert.match(failed.panel().textContent, /原板卡已上线，未发送控制请求/);
    assert.doesNotMatch(failed.dialog.textContent, /任务响应与请求不匹配/);
    // Pair-only support predates scan digests but was added after v1.19.184.
    const paired = await startWiringIdentification(legacy);
    paired.poll.resolve({task:{...paired.task, result:paired.paired.result}});
    await drain();
    assert.ok(paired.button('重新识别'));
    assert.match(paired.panel().textContent, /板号待定/);
    paired.button('重新识别').click();
    const retry = paired.request('identify-slot');
    retry.resolve({task:{id:'e'.repeat(24), state:'failed', error:'new failure', request_id:retry.body.request_id,
      flash:{slot_control:paired.task.flash.slot_control}}});
    await drain();
    paired.history.pair.resolve({tasks:[paired.paired]});
    paired.history.recent.resolve({tasks:[]});
    await drain();
    assert.match(paired.panel().textContent, /new failure/);
    assert.doesNotMatch(paired.panel().textContent, /板号待定/);
  }
});

test('live slot identification rejects wrong task, request, controller, slot, UART and conflicting digests', async () => {
  for (const legacy of [true, false]) {
    for (const change of [
      task => { task.id = 'f'.repeat(24); },
      task => { task.request_id = 'f'.repeat(32); },
      task => { task.flash.slot_control.controller = 'Other'; },
      task => { task.flash.slot_control.slot_number = 2; },
      task => { task.targets[0].connection_id = 'other-uart'; },
      task => { task.result.control.controller = 'Other'; },
      task => { task.flash.attempt_id = 'f'.repeat(32); },
      task => { task.flash.slot_control.slot_digest = 'f'.repeat(64); },
      task => { task.result = {serial:'', paired:{connection_id:'fixture-uart', slot_digest:'f'.repeat(64)}}; },
      task => { task.result = {serial:'', paired:{connection_id:'other-uart'}}; },
    ]) {
      const {dialog, button, poll, task, panel} = await startWiringIdentification(legacy);
      change(task);
      poll.resolve({task});
      await drain();
      assert.match(dialog.textContent, /任务响应与请求不匹配/, String(change));
      assert.equal(panel(), undefined);
      assert.equal(button('撤销变更'), undefined);
      assert.doesNotMatch(dialog.textContent, /SN-EXAMPLE-1|板号待定/);
    }
  }
});

test('late live slot completion during registry recovery cannot bind a new scan', async () => {
  const {h, button, poll, task, scan, dialog} = await startWiringIdentification(true);
  h.wiring.setDegraded(true);
  h.wiring.setDegraded(false);
  poll.resolve({task});
  await drain();
  const recovered = await scan(true);
  recovered.recent.resolve({tasks:[]});
  recovered.pair.resolve({tasks:[]});
  await drain();
  assert.equal(button('撤销变更'), undefined);
  assert.doesNotMatch(dialog.textContent, /SN-EXAMPLE-1|任务响应与请求不匹配/);
});

test('legacy slot history rejects ambiguous names while a matching digest survives a rename', async () => {
  const {failure, paired, panel, scan} = await pendingWiringHistory(true);
  const first = await scan(true);
  const flash = {slot_control:{controller:'Controller A', slot_number:1}};
  first.recent.resolve({tasks:[{...failure, flash}]});
  first.pair.resolve({tasks:[{...paired, flash, result:{...paired.result, paired:{connection_id:'fixture-uart'}}}]});
  await drain();
  assert.equal(panel(), undefined);
  const second = await scan();
  second.recent.resolve({tasks:[{...failure, flash:{slot_control:{...failure.flash.slot_control, controller:'Old name'}}}]});
  second.pair.resolve({tasks:[]});
  await drain();
  assert.match(panel().textContent, /new live error/);
});

test('slot history and UART pairing select the latest receipt in both arrival orders and after rescanning', async () => {
  for (const first of ['pair', 'recent']) {
    const {dialog, paired, failure, panel, scan} = await pendingWiringHistory();
    const replies = await scan(true);
    for (const source of [first, first === 'pair' ? 'recent' : 'pair']) {
      replies[source].resolve({tasks:[source === 'pair' ? paired : failure]});
      await drain();
    }
    assert.match(panel().textContent, /new live error/);
    assert.doesNotMatch(dialog.textContent, /板号待定/);
    const refresh = await scan();
    refresh.pair.resolve({tasks:[{...paired, updated:110}]});
    refresh.recent.resolve({tasks:[failure]});
    await drain();
    assert.match(panel().textContent, /板号待定/);
    const newer = await scan();
    newer.recent.resolve({tasks:[{...failure, updated:120}]});
    newer.pair.resolve({tasks:[paired]});
    await drain();
    assert.match(panel().textContent, /new live error/);
    assert.doesNotMatch(dialog.textContent, /板号待定/);
  }
});

test('late UART pairing and empty slot history cannot overwrite a live refusal', async () => {
  const {dialog, paired, failure, panel, button, request, scan} = await pendingWiringHistory();
  const {pair, recent} = await scan(true);
  button('进入下载模式并识别').click();
  request('identify-slot').resolve({task:failure});
  await drain();
  assert.match(panel().textContent, /new live error/);
  pair.resolve({tasks:[paired]});
  await drain();
  recent.resolve({tasks:[]});
  await drain();
  assert.match(panel().textContent, /new live error/);
  assert.doesNotMatch(dialog.textContent, /板号待定/);
  const empty = await scan();
  empty.recent.resolve({tasks:[]});
  empty.pair.resolve({tasks:[]});
  await drain();
  assert.equal(panel(), undefined);
});

test('UART pairing validates both digests and rejects stale scans and pre-recovery replies', async () => {
  const {h, paired, row, panel, scan, request, button, dialog} = await pendingWiringHistory();
  const wrong = slotDigest('http://ha.example.test', 'B/1');
  const other = {...paired, flash:{slot_control:{...paired.flash.slot_control, slot_digest:wrong}}};
  const stale = await scan(true);
  const current = await scan();
  stale.pair.resolve({tasks:[paired]});
  stale.recent.resolve({tasks:[paired]});
  current.pair.resolve({tasks:[other]});
  current.recent.resolve({tasks:[{...paired, result:{...paired.result,
    paired:{...paired.result.paired, slot_digest:wrong}}}]});
  await drain();
  assert.equal(panel(), undefined);
  button('进入下载模式并识别').click();
  request('identify-slot').resolve({task:other});
  await drain();
  assert.equal(panel(), undefined);
  assert.doesNotMatch(dialog.textContent, /板号待定/);
  const before = await scan();
  h.wiring.setDegraded(true);
  h.wiring.setDegraded(false);
  const recovered = await scan(true);
  before.pair.resolve({tasks:[paired]});
  before.recent.resolve({tasks:[paired]});
  recovered.recent.resolve({tasks:[]});
  recovered.pair.resolve({tasks:[]});
  await drain();
  assert.equal(panel(), undefined);
  const legacy = await scan(false, {...row, slot_digest:undefined});
  legacy.recent.resolve({tasks:[]});
  legacy.pair.resolve({tasks:[{...paired, flash:{slot_control:{controller:row.name, slot_number:1}},
    result:{...paired.result, paired:{connection_id:'fixture-uart'}}}]});
  await drain();
  assert.match(panel().textContent, /板号待定/);
  const outage = await scan(false, {...row, slot_digest:undefined});
  outage.pair.resolve({}, 503);
  outage.recent.resolve({tasks:[]});
  await drain();
  assert.match(dialog.textContent, /无法读取最近的任务/);
  assert.match(panel().textContent, /板号待定/);
});

test('a pair-only identification marks its slot row 板号待定 and offers re-identification', async () => {
  const h = harness({wiring:true, confirm:true});
  const origin = 'https://ha.example.test', revision = 'fixture-revision';
  const controllers = [{id:'A', origin, name:'Controller A', area:'Desk', credential_saved:true}];
  const row = {key:'A/1', name:'Controller A', area:'Desk', entities:{'enter-download':'button.fixture'},
    present:true, serial:'', allow_agent:false};
  const paired = {connection_id:'fixture-uart', by_path:'/dev/serial/by-path/example', usb_endpoint:'2.3.1',
    target_id:'a'.repeat(24), target_generation:'b'.repeat(24)};
  const diagnosis = wiringDiagnosisFixture('pair-only-pending-serial', [
    wiringCheck('controller', 'ok', 'controller-online'), wiringCheck('control', 'ok', 'controller-acknowledged'),
    wiringCheck('boot-output', 'ok', 'boot-output-observed'), wiringCheck('usb', 'ok', 'usb-enumerated'),
    wiringCheck('loader', 'ok', 'loader-not-required'), wiringCheck('echo', 'ok', 'uart-echo-matched'),
    wiringCheck('identity', 'warn', 'identity-pending'), wiringCheck('binding', 'ok', 'binding-requested'),
  ], [], {mode:'pair-only', identity_status:'pending', serial:''});
  void h.wiring.open(null, {key:'fixture-key', connection_id:'fixture-uart'}, undefined, 'COM13');
  const request = action => h.take('/api/control-slots', req => req.body.action === action);
  request('list').resolve({revision, connections:[origin], controllers, boards:[], bindings:[]});
  await drain();
  const dialog = h.document.body.children.at(-1);
  const children = node => (node.children || []).flatMap(child => [child, ...children(child)]);
  const button = label => children(dialog).find(node => node.tagName === 'button' && node.textContent === label);
  const select = () => children(dialog).find(node => node.tagName === 'select');
  select().value = 'A'; select().emit('change');
  request('discover').resolve({origin, scan:'scope-a', controllers, slots:[row]});
  await drain();
  button('进入下载模式并识别').click();
  request('identify-slot').resolve({task:{id:'c'.repeat(24), state:'completed',
    result:{serial:'', printed:false, paired, diagnosis}}});
  await drain();
  assert.match(dialog.textContent, /板号待定/);
  assert.equal(button('进入下载模式并识别'), undefined, 'a paired row does not pretend to identify for the first time');
  assert.ok(button('重新识别'), 'a wrong or stale pairing must stay repairable');
  assert.equal(button('保存串口接线'), undefined);
  assert.ok(!h.requests.some(req => req.body?.action === 'save' || req.body?.action === 'save-serial'));
  const identifications = () => h.requests.filter(req => req.body?.action === 'identify-slot').length;
  const before = identifications();
  button('重新识别').click();
  await drain();
  assert.equal(identifications(), before + 1, 'a paired slot can be identified again');
});

test('a stored pair-only task keeps 板号待定 in the serial form without a save button', async () => {
  const h = harness({wiring:true, confirm:true});
  const controller = {key:'local-controller', connection_id:'controller-uart', label:'USB controller',
    port:'COM7', slots:[0, 1], power_slots:[0]};
  const paired = {connection_id:'target-uart', by_path:'/dev/serial/by-path/example', usb_endpoint:'2.3.1',
    target_id:'a'.repeat(24), target_generation:'b'.repeat(24)};
  const diagnosis = wiringDiagnosisFixture('pair-only-pending-serial', [
    wiringCheck('controller', 'ok', 'controller-online'), wiringCheck('control', 'ok', 'controller-acknowledged'),
    wiringCheck('boot-output', 'ok', 'boot-output-observed'), wiringCheck('usb', 'ok', 'usb-enumerated'),
    wiringCheck('loader', 'ok', 'loader-not-required'), wiringCheck('echo', 'ok', 'uart-echo-matched'),
    wiringCheck('identity', 'warn', 'identity-pending'), wiringCheck('binding', 'ok', 'binding-requested'),
  ], [], {mode:'pair-only', identity_status:'pending', serial:''});
  const request = action => h.take('/api/control-slots', req => req.body.action === action);
  void h.wiring.open(null, {key:'pending-board', connection_id:'target-uart'}, undefined, 'COM8');
  request('list').resolve({revision:'fixture-revision', connections:[], controllers:[], boards:[], bindings:[],
    serial_controllers:[controller]});
  await drain();
  h.take('/api/tasks', req => req.url.includes('connection_id=target-uart')).resolve({tasks:[{
    id:'d'.repeat(24), kind:'hardware-enter-download', state:'completed',
    result:{serial:'', paired, diagnosis},
    flash:{slot_control:{slot_number:0, provider:'esphome-board', controller:'fixture-controller'}},
  }]});
  await drain();
  const dialog = h.document.body.children.at(-1);
  const children = node => (node.children || []).flatMap(child => [child, ...children(child)]);
  const button = label => children(dialog).find(node => node.tagName === 'button' && node.textContent === label);
  const byId = id => children(dialog).find(node => node.getAttribute?.('id') === id);
  byId('wiring-local-slot').value = '0'; byId('wiring-local-slot').emit('change');
  await drain();
  assert.match(dialog.textContent, /板号待定/);
  assert.equal(button('保存串口接线'), undefined, 'a paired slot has no save button');
  assert.ok(button('重新识别'));
  // Switching to another controller must drop the pairing display.
  byId('wiring-local-controller').value = 'other-controller';
  byId('wiring-local-controller').emit('change');
  await drain();
  assert.doesNotMatch(dialog.textContent, /板号待定/,
    'a pairing from another controller must not follow the selection');
});

test('a changed USB controller offers only the exact saved wiring and reconciles a lost save', async () => {
  for (const variant of ['cancel', 'single', 'group', 'lost', 'reconnected', 'conflict', 'older', 'changed', 'offline', 'malformed']) {
    const confirmations = [];
    const h = harness({wiring:true, confirm:message => { confirmations.push(message); return variant !== 'cancel'; }});
    const slots = {'0':'DEMO-0', '1':'DEMO-1', '2':'DEMO-2', '3':'DEMO-3'};
    const controller = {key:'same-port', connection_id:'new-connection', label:'ESPHome #2', port:'COM14',
      slots:[0,1,2,3], power_slots:[0], number:2, replacement_slots:variant === 'older' ? undefined :
        variant === 'malformed' ? {...slots, '1':'DEMO-0'} : slots};
    const inventory = {revision:'before', connections:[], controllers:[], bindings:[],
      serial_slot_control:true, serial_controllers:[controller],
      boards:controller.slots.map(n => ({serial:'DEMO-'+n, label:'Fixture '+n, uart:n === 2 && variant === 'offline' ? '' : 'COM'+n})),
      serial_bindings:controller.slots.map(slot => ({slot, controller_key:controller.key, allow_agent:slot%2 === 1,
        controller_current:false, fallback:slot === 0, serial:'DEMO-'+slot}))};
    const request = action => h.take('/api/control-slots', r => r.body.action === action);
    const writes = () => h.requests.filter(r => r.url === '/api/control-slots' && r.body.action !== 'list');
    void h.wiring.open('DEMO-0');
    request('list').resolve(inventory);
    await drain();
    const dialog = h.document.body.children.at(-1);
    const children = node => (node.children || []).flatMap(child => [child, ...children(child)]);
    const byId = id => children(dialog).find(node => node.getAttribute?.('id') === id);
    const group = () => byId('wiring-replace-controller');
    assert.match(dialog.textContent, /原接线与当前控制器不匹配/);
    assert.equal(writes().length, 0);
    assert.ok(!byId('wiring-slot-reset'), 'stale wiring must never operate a physical button');
    if (['older','offline','malformed'].includes(variant)) {
      assert.ok(!group(), variant);
      continue;
    }
    assert.match(dialog.textContent, /Board0 · Fixture 0 · DEMO-0.*Board3 · Fixture 3 · DEMO-3/);
    if (variant === 'changed') {
      const checkbox = byId('wiring-local-allow-agent');
      checkbox.checked = true;
      checkbox.emit('change');
      await drain();
      assert.ok(!group());
      assert.equal(writes().length, 0);
      continue;
    }
    if (variant === 'single') {
      children(dialog).find(node => node.tagName === 'button' && node.textContent === '仅保存本板接线').click();
      const single = request('save-serial');
      assert.deepEqual(single.body, {action:'save-serial', revision:'before', controller_key:controller.key,
        connection_id:controller.connection_id, serial:'DEMO-0', slot:0, allow_agent:false});
      single.resolve({ok:true, revision:'after'});
    } else {
      group().click();
      assert.match(confirmations[0], /ESPHome #2 · COM14\nBoard0 .*DEMO-0\nBoard1 .*DEMO-1\nBoard2 .*DEMO-2\nBoard3 .*DEMO-3/);
      if (variant === 'cancel') {
        assert.equal(writes().length, 0);
        assert.ok(dialog.open);
        continue;
      }
      group().click();
      const replace = request('replace-serial');
      assert.deepEqual(replace.body, {action:'replace-serial', revision:'before', controller_key:controller.key,
        connection_id:controller.connection_id, replacement_slots:slots});
      if (variant === 'group') replace.resolve({ok:true, revision:'after'});
      else if (variant === 'conflict') replace.resolve({error:'stale wiring'}, 409);
      else {
        replace.reject(new Error('lost response'));
        await drain();
        request('list').resolve({...inventory, revision:'after',
          serial_controllers:[{...controller, connection_id:variant === 'lost' ? controller.connection_id : 'replugged'}],
          serial_bindings:inventory.serial_bindings.map(row => ({...row, controller_current:true}))});
      }
    }
    await drain();
    assert.equal(writes().length, 1);
    assert.equal(dialog.open, ['conflict','reconnected'].includes(variant), variant);
    if (variant === 'reconnected') {
      assert.match(dialog.textContent, /无法确认是否保存成功/);
      assert.ok(!group());
    }
    if (variant === 'conflict') assert.match(dialog.textContent, /stale wiring/);
  }
});

async function fullSerialSlots({accept = true, capability = true, stale = false, pending = true, controlOnly = false} = {}) {
  const confirmations = [], details = [];
  const h = harness({wiring:true, confirm:msg => { confirmations.push(msg); return accept; }});
  const controller = {key:'controller', connection_id:'ctrl-uart', label:'Control', port:'COM14',
    slots:[0,1,2,3], power_slots:[0]};
  const request = action => h.take('/api/control-slots', req => req.body.action === action);
  const writes = () => h.requests.filter(r => r.url === '/api/control-slots' && r.body.action !== 'list');
  void h.wiring.open(controlOnly ? {controlOnly:true} : null, pending ? {key:'pending', connection_id:'target-uart'} : null,
    id => details.push(id), pending ? 'COM8' : '');
  request('list').resolve({revision:'revision-a', connections:[], controllers:[], bindings:[],
    serial_slot_control:capability || undefined, serial_controllers:[controller],
    boards:controller.slots.map(n => ({serial:'DEMO-'+n, uart:n ? 'COM'+n : ''})),
    serial_bindings:controller.slots.map(slot => ({slot, controller_key:controller.key, allow_agent:false,
      controller_current:!stale, serial:'DEMO-'+slot}))});
  await drain();
  if (pending) {
    h.take('/api/tasks', r => r.url.includes('connection_id=target-uart')).resolve({tasks:[]});
    await drain();
  }
  const dialog = h.document.body.children.at(-1);
  const children = node => (node.children || []).flatMap(child => [child, ...children(child)]);
  const button = label => children(dialog).find(node => node.tagName === 'button' && node.textContent === label);
  const byId = id => children(dialog).find(node => node.getAttribute?.('id') === id);
  const select = async n => {
    const picker = byId('wiring-local-slot');
    picker.value = String(n);
    picker.emit('change');
    await drain();
  };
  const task = (req, command = 'reset') => ({id:'a'.repeat(24), state:'completed', outcome:'acknowledged',
    kind:'hardware-'+command, request_id:req.body.request_id, targets:[{serial:'DEMO-0'}],
    result:{action:command, control_result:'acknowledged', control:{provider:'esphome-board', transport:'serial',
      observation:'not-checked', acknowledged:true, slot:0}}});
  return {h, request, writes, confirmations, details, dialog, button, byId, select, task};
}

test('flash shortcut opens just a slot picker without a saved wiring form or discovery', async () => {
  const p = await fullSerialSlots({pending:false, controlOnly:true});
  assert.match(p.dialog.textContent, /按槽位复位或进入下载模式/);
  assert.doesNotMatch(p.dialog.textContent, /批量识别|Home Assistant|保存接线|允许 AI|进入下载模式并识别/);
  assert.ok(!p.byId('wiring-local-board') && !p.byId('wiring-controller-number'));
  assert.equal(p.byId('wiring-local-slot').value, '');
  assert.ok(p.byId('wiring-slot-reset').disabled && p.byId('wiring-slot-download').disabled);
  await p.select(3);
  assert.ok(!p.byId('wiring-slot-reset').disabled && !p.byId('wiring-slot-download').disabled);
  assert.equal(p.writes().length, 0);
  const older = await fullSerialSlots({pending:false, controlOnly:true, capability:false});
  assert.ok(!older.byId('wiring-local-slot') && !older.byId('wiring-slot-reset'));
  assert.match(older.dialog.textContent, /未检测到可按槽位操作/);
  assert.equal(older.writes().length, 0);
});

test('full wiring offers independent physical reset and download without submitting a probe, binding or flash', async () => {
  for (const options of [{pending:true}, {pending:false}, {pending:false,controlOnly:true}]) for (const command of ['reset','enter-download']) {
    const p = await fullSerialSlots(options);
    const choices = p.byId('wiring-local-slot').children.slice(1);
    assert.equal(choices.length, 4);
    assert.ok(choices.every((o, i) => !o.disabled && o.textContent.includes('DEMO-'+i)));
    await p.select(0);
    assert.equal(p.writes().length, 0);
    const reset = command === 'reset';
    p.byId(reset ? 'wiring-slot-reset' : 'wiring-slot-download').click();
    const req = p.request('control-serial-slot');
    assert.match(p.confirmations[0], /Control.*COM14.*槽位 0.*DEMO-0/);
    assert.match(req.body.request_id, /^[0-9a-f]{32}$/);
    assert.deepEqual(req.body, {action:'control-serial-slot', controller_key:'controller', controller_connection_id:'ctrl-uart',
      expected_serial:'DEMO-0', slot:0, revision:'revision-a', command, request_id:req.body.request_id});
    assert.equal(p.byId('wiring-slot-reset').disabled, true);
    assert.equal(p.byId('wiring-slot-download').disabled, true);
    if (reset) {
      req.reject(new Error('lost reply'));
      await drain();
      p.h.take('/api/task', r => r.url.includes('request_id='+req.body.request_id)).resolve({task:p.task(req)});
    } else req.resolve({task:p.task(req, command)});
    await drain();
    assert.match(p.dialog.textContent, reset ? /控制器已确认复位/ : /控制器已确认下载模式请求/);
    assert.equal(p.writes().length, 1);
    assert.ok(!p.h.requests.some(req => req.url.includes('flash') || req.url === '/api/task-start'));
    p.button('任务详情').click();
    assert.deepEqual(p.details, ['a'.repeat(24)]);
  }
});

test('slot controls reject stale, uncertain or cancelled actions and keep legacy forms unchanged', async () => {
  for (const opt of [{capability:false}, {stale:true}]) {
    const p = await fullSerialSlots(opt);
    assert.ok(p.byId('wiring-local-slot').children.slice(1).every(o => o.disabled));
    await p.select(0);
    assert.ok(!p.byId('wiring-slot-reset'));
    assert.ok(p.button('进入下载模式并识别').disabled);
  }
  const declined = await fullSerialSlots({accept:false});
  await declined.select(0);
  declined.byId('wiring-slot-reset').click();
  assert.equal(declined.writes().length, 0);
  for (const fault of ['busy','timeout','other','not-issued','unknown','no-ack']) {
    const p = await fullSerialSlots();
    await p.select(0);
    p.byId('wiring-slot-reset').click();
    const req = p.request('control-serial-slot');
    const task = p.task(req);
    if (fault === 'busy') req.resolve({error:'slot in use'}, 423);
    else if (fault === 'timeout') {
      req.resolve({error:'no response'}, 503);
      await drain();
      p.h.take('/api/task').resolve({error:'unavailable'}, 503);
    } else {
      if (fault === 'other') task.result.control.slot = 1;
      if (fault === 'no-ack') task.result.control.acknowledged = false;
      if (['not-issued','unknown'].includes(fault)) Object.assign(task, {state:'failed', outcome:fault, error:'controller changed'});
      req.resolve({task});
    }
    await drain();
    const uncertain = !['busy','not-issued'].includes(fault);
    assert.doesNotMatch(p.dialog.textContent, /控制器已确认复位/);
    assert.equal(!!p.byId('wiring-slot-download').disabled, uncertain, fault);
    if (uncertain) assert.ok(p.dialog.textContent.includes(req.body.request_id));
    assert.equal(p.writes().length, 1);
  }
});

test('pending UART can only reidentify its saved offline board on a full serial controller', async () => {
  for (const same of [true, false]) {
    const p = await fullSerialSlots();
    await p.select(2);
    assert.ok(p.button('进入下载模式并识别').disabled);
    assert.equal(p.byId('wiring-slot-reset').disabled, false);
    await p.select(0);
    p.button('进入下载模式并识别').click();
    const req = p.request('identify-serial-slot');
    assert.equal(req.body.key, 'pending');
    assert.equal(req.body.connection_id, 'target-uart');
    assert.equal(req.body.expected_serial, 'DEMO-0');
    req.resolve({task:{...p.task(req,'enter-download'), targets:[{connection_id:'target-uart'}],
      result:{serial:same ? 'DEMO-0' : 'DIFFERENT'}}});
    await drain();
    assert.match(p.dialog.textContent, same ? /原板已核实/ : /返回的板号与原槽位不符/);
    assert.equal(p.writes().length, 1);
    if (same) assert.equal(p.byId('wiring-local-allow-agent').checked, false);
  }
});

test('reidentifying a bound slot checks the original request when the response is lost and never repeats the reset', async () => {
  for (const mode of ['recovered', 'lost', 'wrong-target', 'unknown', 'busy']) {
    const p = await fullSerialSlots();
    await p.select(0);
    p.button('进入下载模式并识别').click();
    const req = p.request('identify-serial-slot');
    if (mode === 'busy') {
      req.reject(Object.assign(new Error('slot busy'), {status:423}));
    } else {
      req.reject(new Error('connection closed'));
      await drain();
      const lookup = p.h.take('/api/task', r => r.url.includes('request_id='+req.body.request_id));
      const task = {...p.task(req, 'enter-download'),
        targets:[{connection_id:mode === 'wrong-target' ? 'unrelated' : 'target-uart'}],
        result:{serial:'DEMO-0'}};
      if (mode === 'unknown') Object.assign(task, {state:'failed', outcome:'unknown', error:'lost acknowledgement'});
      if (mode === 'lost') lookup.reject(new Error('unavailable'));
      else lookup.resolve({task});
    }
    await drain();
    if (mode === 'recovered') {
      assert.match(p.dialog.textContent, /原板已核实/);
    } else if (mode === 'busy') {
      assert.equal(p.byId('wiring-slot-reset').disabled, false);
      assert.ok(!p.h.requests.some(r => r.url.includes('request_id=')));
    } else {
      assert.doesNotMatch(p.dialog.textContent, /原板已核实/);
      assert.ok(p.dialog.textContent.includes(req.body.request_id), mode);
      assert.ok(p.byId('wiring-slot-reset').disabled && p.byId('wiring-slot-download').disabled, mode);
      assert.ok(p.button('进入下载模式并识别').disabled, mode);
    }
    assert.equal(p.writes().length, 1, mode);
  }
});

test('the wiring diagnosis page only calls routes in the contract snapshot', async () => {
  const contract = JSON.parse(fs.readFileSync(path.join(__dirname, '..', 'tests/contracts/station-contract.json'), 'utf8'));
  const routes = new Set(contract.api_routes);
  const diagnosis = wiringDiagnosisFixture('ok', [
    wiringCheck('controller', 'ok', 'controller-online'), wiringCheck('control', 'ok', 'controller-acknowledged'),
    wiringCheck('boot-output', 'ok', 'boot-output-observed'), wiringCheck('usb', 'ok', 'usb-enumerated'),
    wiringCheck('loader', 'ok', 'loader-ready'), wiringCheck('echo', 'ok', 'uart-echo-matched'),
    wiringCheck('identity', 'ok', 'identity-confirmed'), wiringCheck('binding', 'ok', 'binding-done'),
  ]);
  const {h} = await openWiringWithDiagnosis(diagnosis);
  const used = [...new Set(h.requests.map(request => request.url.split('?')[0]).filter(url => url.startsWith('/api/')))];
  assert.ok(used.includes('/api/tasks'), 'the page reads the stored task result');
  for (const route of used) assert.ok(routes.has(route), route + ' is missing from tests/contracts/station-contract.json');
});

test('station wiring offers reset verification only for a bound slot with download control', async () => {
  let accept = false;
  const h = harness({wiring:true, confirm:() => accept});
  const origin = 'https://ha.example.test', revision = 'fixture-revision', blocking = 'b'.repeat(24), details = [];
  const controllers = [{id:'A', origin, name:'Controller A', area:'Desk', credential_saved:true}];
  const slot = (number, serial, entities) => ({key:'A/' + number, name:'Controller A', area:'Desk', entities,
    present:true, serial, allow_agent:false});
  const download = {'enter-download':'button.fixture'};
  const rows = [slot(1, 'SN-EXAMPLE-1', download), slot(2, '', download), slot(3, 'SN-EXAMPLE-2', {reset:'switch.fixture'})];
  void h.wiring.open(null, null, id => details.push(id));
  const request = action => h.take('/api/control-slots', req => req.body.action === action);
  request('list').resolve({revision, connections:[origin], controllers, boards:[], bindings:[
    {origin, key:'A/1', serial:'SN-EXAMPLE-1'}, {origin, key:'A/3', serial:'SN-EXAMPLE-2'}]});
  await drain();
  const dialog = h.document.body.children.at(-1);
  const children = node => (node.children || []).flatMap(child => [child, ...children(child)]);
  const buttons = label => children(dialog).filter(node => node.tagName === 'button' && node.textContent === label);
  const select = () => children(dialog).find(node => node.tagName === 'select');
  select().value = 'A'; select().emit('change');
  request('discover').resolve({origin, scan:'scope-a', controllers, slots:rows});
  await drain();
  // Only the bound slot with an enter-download entity can be verified; an
  // unbound slot and a reset-only slot have nothing to verify.
  assert.equal(buttons('复位核对').length, 1);
  assert.equal(buttons('进入下载模式并识别').length, 0, 'no pending UART was chosen');
  buttons('复位核对')[0].click();
  await drain();
  assert.match(h.dialogs.at(-1).text, /槽位 1 复位并核对已绑定的板卡？板卡会复位。\n已绑定板卡：SN-EXAMPLE-1/);
  assert.match(h.dialogs.at(-1).text, /停在下载模式（loader）/);
  assert.ok(!h.requests.some(req => req.body?.action === 'verify-slot'), 'a declined confirmation sends nothing');
  accept = true;
  buttons('复位核对')[0].click();
  const start = request('verify-slot');
  assert.deepEqual([start.body.scan, start.body.slot, start.body.revision], ['scope-a', 'A/1', revision]);
  assert.ok(!('key' in start.body) && !('connection_id' in start.body), 'verification never preselects a UART');
  start.resolve({task:{id:'a'.repeat(24), state:'completed', kind:'hardware-enter-download',
    result:{serial:'SN-EXAMPLE-1', verified_by:'usb-serial'}}});
  await drain();
  assert.match(dialog.textContent, /复位核对通过：SN-EXAMPLE-1（USB 序列号一致，串口无回显）/);
  assert.match(dialog.textContent, /板卡仍停在下载模式/);
  assert.equal(buttons('复位回系统').length, 1);
  assert.ok(!h.requests.some(req => req.url === '/api/task-start'));
  assert.ok(!h.requests.some(req => req.body?.action === 'save'), 'a verification never saves wiring');
  // A busy board reports the blocking task and offers its details.
  buttons('复位核对')[0].click();
  request('verify-slot').resolve({error:'该槽位的板卡仍被控制任务占用', blocking_task_id:blocking}, 423);
  await drain();
  assert.match(dialog.textContent, /该槽位的板卡仍被控制任务占用/);
  assert.equal(buttons('复位回系统').length, 0);
  buttons('任务详情')[0].click();
  assert.deepEqual(details, [blocking]);
  buttons('复位核对')[0].click();
  const message = '所需资源被任务占用或等待恢复，本次未发送控制请求';
  request('verify-slot').resolve({error:message + '（阻塞任务：' + blocking + '）',blocking_task_id:blocking}, 423);
  await drain();
  assert.ok(dialog.textContent.includes(message));
  assert.equal(dialog.textContent.split(blocking).length, 2);
  buttons('任务详情')[0].click();
  assert.deepEqual(details, [blocking, blocking]);
});

async function verifiedWiring() {
  const serial = 'SN-EXAMPLE', origin = 'https://ha.example.test', key = 'A/2', details = [];
  const page = {accept:true};
  const h = harness({wiring:true, confirm:() => page.accept});
  h.take('/api/devices').resolve({devices:[]});
  await drain();
  const controllers = [{id:'A', origin, name:'Controller A', area:'Desk', credential_saved:true}];
  const inventory = {revision:'fixture-revision', connections:[origin], controllers, boards:[],
    bindings:[{origin, key, serial}]};
  const read = action => h.take('/api/control-slots', req => req.body.action === action);
  const board = {key:'fixture', serial, connection_id:'connection', alive:false};
  const capability = {supported:true, actions:['reset'], wiring:{number:2, revision:'fixture-control'}};
  void h.wiring.open(null, null, id => details.push(id));
  read('list').resolve(inventory);
  await drain();
  const dialog = h.document.body.children.at(-1);
  const children = node => (node.children || []).flatMap(child => [child, ...children(child)]);
  const button = label => children(dialog).find(node => node.tagName === 'button' && node.textContent === label);
  const select = children(dialog).find(node => node.tagName === 'select');
  select.value = 'A'; select.emit('change');
  read('discover').resolve({origin, scan:'scope-a', controllers,
    slots:[{key, name:'Controller A', serial, entities:{'enter-download':'button.loader'}, present:true}]});
  await drain();
  button('复位核对').click();
  read('verify-slot').resolve({task:{id:'a'.repeat(24), state:'completed', kind:'hardware-enter-download',
    result:{serial, verified_by:'uart-echo'}}});
  await drain();
  const restore = button('复位回系统');
  assert.ok(restore);
  assert.match(dialog.textContent, /串口回显一致/);
  const starts = () => h.requests.filter(req => req.url === '/api/task-start');
  const directory = async (rows = {devices:[board]}) => {
    restore.click();
    h.take('/api/devices').resolve(rows);
    await drain();
  };
  const hardware = async (reply = capability) => {
    const target = h.take('/api/hardware');
    assert.deepEqual(Object.fromEntries(new URLSearchParams(target.url.split('?')[1])),
      {serial, key:board.key, connection_id:board.connection_id});
    target.resolve(reply);
    await drain();
  };
  const list = async (reply = inventory) => { read('list').resolve(reply); await drain(); };
  return Object.assign(page, {h, board, details, dialog, button, restore, starts, directory, hardware, list, inventory, capability});
}

test('verified wiring requires a second confirmation and a single revision-pinned reset task', async () => {
  const p = await verifiedWiring(), {h, board} = p;
  p.accept = false;
  p.restore.click();
  assert.match(h.dialogs.at(-1).text, /确认复位回系统？\nController A · 槽位 2\n已绑定板卡：SN-EXAMPLE/);
  assert.equal(h.requests.filter(r => r.url === '/api/devices?session_activity=1' && !r.taken).length, 0);
  p.accept = true;
  await p.directory();
  p.restore.click();
  await p.hardware();
  await p.list();
  const post = h.take('/api/task-start'), id = 'b'.repeat(24), request_id = post.body.request_id;
  assert.match(request_id, /^[a-f0-9]{32}$/);
  assert.deepEqual(post.body, {kind:'hardware-reset', actor:'web', request_id, wiring_revision:'fixture-control',
    key:board.key, serial:board.serial, connection_id:board.connection_id});
  const task = {id, request_id, kind:'hardware-reset', targets:[board], state:'running'};
  post.resolve({task});
  await drain();
  p.button('任务详情').click();
  assert.deepEqual(p.details, [id]);
  h.take('/api/task', r => r.url.includes('id=' + id)).resolve({task:{...task, state:'completed',
    result:{control_result:'acknowledged'}}});
  await drain();
  p.restore.click();
  assert.equal(p.starts().length, 1);
  assert.match(p.dialog.textContent, /已发出复位，是否回到系统请看串口/);
  assert.ok(!p.button('复位回系统'));
});

test('verified wiring rejects changed bindings, unverified targets, handoff and degraded callbacks', async () => {
  for (const fault of ['duplicate', 'slow', 'handoff', 'no-reset', 'changed', 'rebound', 'degraded', 'closed']) {
    const p = await verifiedWiring();
    if (fault === 'duplicate') await p.directory({devices:[p.board, {...p.board, key:'other'}]});
    else if (fault === 'slow') await p.directory({devices:[p.board, {registry_degraded:true}]});
    else {
      await p.directory();
      if (fault === 'handoff') await p.hardware({...p.capability, slot_handoff:true});
      else if (fault === 'no-reset') await p.hardware({...p.capability, actions:[]});
      else {
        await p.hardware();
        if (fault === 'closed') p.dialog.close();
        if (fault === 'degraded') p.h.wiring.setDegraded(true);
        if (fault === 'changed') await p.list({...p.inventory, revision:'new'});
        else if (fault === 'rebound') await p.list({...p.inventory, bindings:[{...p.inventory.bindings[0], serial:'other'}]});
        else await p.list();
      }
    }
    assert.equal(p.starts().length, 0, fault);
  }
});

test('verified wiring keeps unacknowledged or missing reset receipts distinct from success', async () => {
  for (const [control_result, expected] of [['written', /尚未收到控制器确认/], [undefined, /控制回执未收到/]]) {
    const p = await verifiedWiring();
    await p.directory();
    await p.hardware();
    await p.list();
    const post = p.h.take('/api/task-start');
    post.resolve({task:{id:'b'.repeat(24), request_id:post.body.request_id, kind:'hardware-reset', targets:[p.board],
      state:'completed', result:{control_result}}});
    await drain();
    assert.match(p.dialog.textContent, expected);
    assert.doesNotMatch(p.dialog.textContent, /已发出复位/);
  }
});

test('verified wiring retains the submitted reset receipt across degradation without reviving the action', async () => {
  for (const timing of ['before-recovery', 'after-recovery', 'identified']) {
    const p = await verifiedWiring(), {h, board, dialog} = p;
    await p.directory();
    await p.hardware();
    await p.list();
    const post = h.take('/api/task-start'), request_id = post.body.request_id, id = 'c'.repeat(24);
    h.wiring.setDegraded(true);
    const recover = async () => { h.wiring.setDegraded(false); await p.list(); };
    if (timing === 'after-recovery') await recover();
    post.reject(new Error('lost'));
    await drain();
    const lookup = h.take('/api/task', r => r.url.includes('request_id=' + request_id));
    if (timing === 'identified') {
      lookup.resolve({task:{id, request_id, kind:'hardware-reset', state:'completed',
        targets:[{serial:board.serial, connection_id:board.connection_id}], result:{control_result:'written'}}});
    } else lookup.resolve({error:'unavailable'}, 503);
    await drain();
    if (timing !== 'after-recovery') await recover();
    assert.ok(dialog.textContent.includes(board.serial));
    if (timing === 'identified') {
      assert.match(dialog.textContent, /尚未收到控制器确认/);
      p.button('任务详情').click();
      assert.deepEqual(p.details, [id]);
    } else assert.ok(dialog.textContent.includes('提交结果未知，请先在任务中检查记录。请求编号 ' + request_id));
    assert.ok(!p.button('复位回系统'));
    p.restore.click();
    assert.equal(p.starts().length, 1);
  }
});

test('verified wiring looks up a lost submission once and never resubmits a reset', async () => {
  const p = await verifiedWiring();
  await p.directory();
  await p.hardware();
  await p.list();
  const post = p.h.take('/api/task-start'), request_id = post.body.request_id;
  post.resolve({error:'fixture'}, 502);
  await drain();
  p.h.take('/api/task', r => r.url.includes('request_id=' + request_id)).resolve({task:{
    id:'d'.repeat(24), kind:'hardware-reset', state:'completed', request_id,
    targets:[{...p.board, connection_id:'other'}], result:{control_result:'acknowledged'}}});
  await drain();
  p.restore.click();
  assert.equal(p.starts().length, 1);
  assert.ok(p.dialog.textContent.includes('提交结果未知，请先在任务中检查记录。请求编号 ' + request_id));
  assert.doesNotMatch(p.dialog.textContent, /已发出复位/);
});

test('moving between Home Assistant controllers confirms the old and new wiring together', async () => {
  const h = harness({wiring:true, confirm:true});
  const origin = 'https://ha.example.test', serial = 'FIXTURE-BOARD';
  const controllers = ['A', 'B'].map(id => ({id, origin, name:'Controller ' + id, area:'Desk', credential_saved:true}));
  const request = action => h.take('/api/control-slots', req => req.body.action === action);
  void h.wiring.open(serial);
  request('list').resolve({revision:'fixture-revision', connections:[origin], controllers,
    boards:[{serial, uart:'COM8'}], bindings:[{origin, key:'A/3', serial}]});
  await drain();
  request('discover').resolve({origin, scan:'old-fixture-scan', controllers, slots:[]});
  await drain();
  const dialog = h.document.body.children.at(-1);
  const children = node => (node.children || []).flatMap(child => [child, ...children(child)]);
  const button = label => children(dialog).find(node => node.tagName === 'button' && node.textContent === label);
  const choose = children(dialog).find(node => node.tagName === 'select');
  choose.value = 'B'; choose.emit('change');
  request('discover').resolve({origin, scan:'fixture-scan', controllers,
    slots:[{key:'B/3', name:'Controller B', entities:{reset:'switch.fixture'}, present:true, serial:'', allow_agent:false}]});
  await drain();
  button('绑定到空槽').click();
  button('保存接线').click();
  const save = request('save');
  assert.deepEqual(save.body.changes['B/3'], {serial, allow_agent:true, move_from:{origin, key:'A/3'}});
  assert.match(h.dialogs.at(-1).text, /Controller B.*FIXTURE-BOARD\n解除旧接线 · Controller A/);
  save.resolve({ok:true});
  await drain();
});

test('moving a board after USB slot identification keeps its saved AI opt-out', async () => {
  const h = harness({wiring:true, confirm:true});
  const pending = {key:'pending-board', connection_id:'target-uart'};
  const controller = {key:'local-controller', connection_id:'controller-uart', label:'USB controller',
    port:'COM7', slots:[0, 1], power_slots:[0]};
  const request = action => h.take('/api/control-slots', req => req.body.action === action);
  void h.wiring.open(null, pending, undefined, 'COM8');
  request('list').resolve({revision:'fixture-revision', connections:[], controllers:[], boards:[], bindings:[],
    serial_controllers:[controller], serial_bindings:[{controller_key:controller.key, slot:1, serial:'VERIFIED-BOARD', allow_agent:false}]});
  await drain();
  const dialog = h.document.body.children.at(-1);
  const children = node => (node.children || []).flatMap(child => [child, ...children(child)]);
  const button = label => children(dialog).find(node => node.tagName === 'button' && node.textContent === label);
  const select = () => children(dialog).find(node => node.getAttribute?.('id') === 'wiring-local-slot');
  assert.ok(button('进入下载模式并识别').disabled);
  assert.ok(select().children.find(node => node.value === '1').disabled);
  select().value = '0'; select().emit('change');
  assert.equal(button('进入下载模式并识别').disabled, false);
  button('进入下载模式并识别').click();
  const start = request('identify-serial-slot');
  assert.deepEqual([start.body.key, start.body.connection_id, start.body.controller_key,
    start.body.controller_connection_id, start.body.slot],
    [pending.key, pending.connection_id, controller.key, controller.connection_id, 0]);
  assert.match(h.dialogs.at(-1).text, /槽位 0[^\n]*进入下载模式[\s\S]*COM8/);
  start.resolve({task:{id:'c'.repeat(24), state:'completed', result:{serial:'VERIFIED-BOARD'}}});
  await drain();
  assert.match(dialog.textContent, /已识别 VERIFIED-BOARD/);
  assert.equal(select().value, '0');
  button('保存串口接线').click();
  const save = request('save-serial');
  assert.deepEqual([save.body.serial, save.body.controller_key, save.body.connection_id, save.body.slot],
    ['VERIFIED-BOARD', controller.key, controller.connection_id, 0]);
  assert.equal(save.body.allow_agent, false);
  save.resolve({ok:true});
  await drain();
  assert.equal(dialog.open, false);
});

test('the initialization guide links to HTTPS and verifies two boards in succession', async () => {
  const h = harness({wiring:true, confirm:true});
  const origin = 'https://workstation.example.test:8443';
  const controller = {key:'usb-controller', connection_id:'controller-uart', port:'COM7', slots:[0, 1], power_slots:[0]};
  const pending = [{key:'board-a', connection_id:'uart-a', port:'COM8'}, {key:'board-b', connection_id:'uart-b', port:'COM9'}];
  const boards = [], serial_bindings = [];
  const request = action => h.take('/api/control-slots', item => item.body.action === action);
  const inventory = remaining => ({revision:`revision-${boards.length}`, connections:[], controllers:[], bindings:[],
    boards:[...boards], serial_bindings:[...serial_bindings], serial_controllers:[controller], pending_uarts:remaining});
  void h.wiring.openGuide();
  const access = h.requests.filter(item => item.url === '/api/access');
  for (const item of access) item.resolve({public_origin:origin, managed_https_origins:[origin]});
  h.take('/api/fleet-node').resolve({enrolled:true});
  request('list').resolve(inventory(pending));
  await drain();
  const dialog = h.document.body.children.at(-1);
  const children = node => (node.children || []).flatMap(child => [child, ...children(child)]);
  const button = label => children(dialog).find(node => node.tagName === 'button' && node.textContent === label);
  const select = (id, value) => {
    const node = children(dialog).find(node => node.getAttribute?.('id') === id);
    node.value = value; node.emit('change');
  };
  assert.equal(children(dialog).find(node => node.tagName === 'a').getAttribute('href'), origin);
  button('开始接线').click();
  assert.match(dialog.textContent, /U4-F 四层工位/);
  button('直接放板接线').click();
  button('一次接多块').click();
  button('已全部接好，去识别').click();
  request('list').resolve(inventory(pending));
  await drain();
  for (const [slot, uart] of pending.entries()) {
    select('wiring-guide-uart', uart.key);
    button('返回接线图').click();
    select('wiring-diagram-slot', slot === 0 ? '0' : '1-3');
    button('识别与绑定').click();
    assert.ok(button('进入下载模式并识别').disabled);
    select('wiring-local-slot', String(slot));
    button('返回接线图').click();
    select('wiring-diagram-slot', slot === 0 ? '1-3' : '0');
    button('识别与绑定').click();
    button('进入下载模式并识别').click();
    const start = request('identify-serial-slot');
    assert.deepEqual([start.body.key, start.body.connection_id, start.body.slot], [uart.key, uart.connection_id, slot]);
    assert.equal(start.body.port, undefined);
    const serial = 'VERIFIED-' + slot, usb = '2.3.' + slot;
    start.resolve({task:{id:String(slot + 1).repeat(24), state:'completed', result:{serial, flash_usb:usb}}});
    await drain();
    assert.match(dialog.textContent, new RegExp(`${serial}.*${uart.port}.*USB ${usb}`));
    button('工位全景').click();
    button('识别与绑定').click();
    assert.match(dialog.textContent, new RegExp(`${serial}.*${uart.port}.*USB ${usb}`));
    const allowAI = h.findId(dialog,'wiring-local-allow-agent');
    assert.equal(allowAI.checked, true, 'each newly identified board defaults to allowed');
    if (slot === 0) {
      allowAI.checked = false;
      allowAI.emit('change');
    }
    button('保存串口接线').click();
    const save = request('save-serial');
    assert.deepEqual([save.body.serial, save.body.controller_key, save.body.slot, save.body.revision],
      [serial, controller.key, slot, `revision-${slot}`]);
    assert.equal(save.body.allow_agent, slot !== 0);
    save.resolve({ok:true});
    await drain();
    boards.push({serial, uart:uart.port, flash_usb:usb});
    serial_bindings.push({serial, slot, controller_key:controller.key, allow_agent:save.body.allow_agent});
    request('list').resolve(inventory(pending.slice(slot + 1)));
    await drain();
    assert.equal(dialog.open, true);
  }
  assert.match(dialog.textContent, /VERIFIED-0.*VERIFIED-1/);
  button('关闭').click();
});

test('the guide explains PCB1 before the first slot choice on each direct entry path', async () => {
  for (const [step, id, advice] of [
    ['overview', 'station-slot0', /只看日志无需板控.*按层选板型.*空层.*从下往上接 Board0–3.*第 1 层.*自动.*Pico-ITX 和 MUSE Pi Pro 接板控前，请硬件同事引出 4 根公头线/],
    ['connect', 'wiring-diagram-slot', /手动修改.*只看日志.*只接日志串口.*实际插口/],
    ['identify', 'wiring-local-slot', /实际插口.*左下的 Board3.*槽位 3/],
  ]) {
    const h = harness({wiring:true});
    const inventory = {revision:'r1', connections:[], controllers:[], bindings:[], boards:[], serial_bindings:[],
      serial_controllers:[{key:'pcb', connection_id:'ctl', port:'COM7', slots:[0,1,2,3], power_slots:[0]}]};
    void h.wiring.openGuide();
    h.requests.filter(item => item.url === '/api/access').forEach(item => item.resolve({managed_https_origins:[]}));
    h.take('/api/fleet-node').resolve({enrolled:false});
    h.take('/api/control-slots').resolve(inventory);
    await drain();
    const dialog = h.document.body.children.at(-1);
    const children = node => (node.children || []).flatMap(child => [child, ...children(child)]);
    assert.equal(h.findId(dialog, 'wiring-slot-guide'), undefined);
    children(dialog).find(node => node.getAttribute?.('data-guide-step') === step).click();
    if (step === 'identify') h.take('/api/control-slots').resolve(inventory);
    await drain();
    const hint = h.findId(dialog, 'wiring-slot-guide');
    const choice = h.findId(dialog, id);
    assert.ok(children(dialog).indexOf(hint) < children(dialog).indexOf(choice));
    assert.match(choice.getAttribute('aria-describedby'), /\bwiring-slot-guide\b/);
    assert.match(hint.textContent, /ESP32.*实际插口.*Board0–3.*每口接一块板/);
    assert.match(hint.textContent, /Board0 接电源键和下载键.*复位和进刷机模式.*开机、唤醒、强制关机/);
    assert.match(hint.textContent, /Board1–3 接复位键和下载键，只能复位和进刷机模式/);
    assert.match(hint.textContent, /正对 PCB1.*左上 Board2.*右上 Board0.*左下 Board3.*右下 Board1/);
    assert.match(hint.textContent, advice);
    if (step === 'identify') assert.equal(choice.value, '', 'a wiring example must not select a real slot');
    assert.ok(h.requests.filter(item => item.url === '/api/control-slots').every(item => item.body.action === 'list'));
  }
});

test('direct wiring from access restores the saved rack without loading the 3D viewer or selecting a real slot', async () => {
  const key = 'decklab.u4f.layout.v1';
  const rack = {bays:['empty','empty','CoM260','empty'],acrylic:[false,false,false,true],slot0:3};
  for (const saved of [JSON.stringify(rack), '{broken', JSON.stringify({...rack,slot0:1})]) {
    const h = harness({wiring:true, storage:new Map([[key,saved]])});
    void h.wiring.openGuide();
    h.requests.filter(item => item.url === '/api/access').forEach(item => item.resolve({managed_https_origins:[]}));
    h.take('/api/fleet-node').resolve({enrolled:false});
    h.take('/api/control-slots').resolve({revision:'revision-0', connections:[], controllers:[], bindings:[],
      boards:[], serial_bindings:[], serial_controllers:[], pending_uarts:[]});
    await drain();
    const dialog = h.document.body.children.at(-1);
    const children = node => (node.children || []).flatMap(child => [child, ...children(child)]);
    const attr = (key, value) => children(dialog).find(item => item.getAttribute?.(key) === value);
    const start = h.requests.length;
    attr('data-guide-step','connect').click();
    const restored = saved === JSON.stringify(rack);
    const picker = attr('id','wiring-diagram-bay');
    assert.equal(Number(picker.value), restored ? 3 : 0);
    assert.equal(picker.children.length, restored ? 2 : 5);
    assert.equal(attr('id','wiring-diagram-slot').value, restored ? '0' : 'serial');
    if (restored) {
      assert.match(dialog.textContent,/第 3 层 · OTG 05 · UART 06 · LAN 3 · Board0/);
      attr('data-photo','controller').click();
      assert.ok(attr('data-controller-slot','0'));
    }
    assert.equal(h.requests.length,start);
  }
});

test('single-board wiring continues from a saved rack without reusing the previous binding', async () => {
  const key = 'decklab.u4f.layout.v1';
  const layout = {bays:['empty','CoM260','empty','K1 MUSE Pi Pro'], acrylic:[false,false,false,false], slot0:4};
  const storage = new Map([[key,JSON.stringify(layout)]]);
  const h = harness({wiring:true, storage});
  const inventory = {revision:'r1', connections:[], controllers:[], bindings:[], serial_bindings:[], pending_uarts:[],
    boards:[{serial:'SAMPLE-1',uart:'COM8'}], serial_controllers:[{key:'pcb', connection_id:'ctl', slots:[0,1,2,3], power_slots:[0]}]};
  const request = action => h.take('/api/control-slots', req => req.body.action === action);
  void h.wiring.openGuide();
  h.requests.filter(item => item.url === '/api/access').forEach(item => item.resolve({managed_https_origins:[]}));
  h.take('/api/fleet-node').resolve({enrolled:false});
  request('list').resolve(inventory);
  await drain();
  const dialog = h.document.body.children.at(-1);
  const children = node => (node.children || []).flatMap(child => [child, ...children(child)]);
  const button = label => children(dialog).find(node => node.tagName === 'button' && node.textContent === label);
  const field = id => h.findId(dialog, id);
  const select = (id,value) => { const element = field(id); element.value = value; element.emit('change'); };
  button('放板接线').click();
  assert.equal(Number(field('wiring-diagram-bay').value),2);
  assert.equal(field('wiring-diagram-slot').value,'1-3');
  button('控制器槽位').click();
  assert.match(dialog.textContent,/第 2 层 → PCB1 · 右下 Board1/);
  button('已接好，去识别').click();
  request('list').resolve(inventory);
  await drain();
  assert.equal(field('wiring-local-slot').value,'');
  select('wiring-local-board','SAMPLE-1');
  select('wiring-local-slot','3');
  assert.equal(button('继续接线 · 第 4 层'), undefined);
  button('返回接线图').click();
  button('下一层').click();
  button('上一层').click();
  button('识别与绑定').click();
  assert.equal(field('wiring-local-slot').value,'3');
  button('保存串口接线').click();
  const save = request('save-serial');
  assert.equal(save.body.slot,3,'use the explicitly chosen real slot, not the planned socket');
  save.resolve({ok:true});
  await drain();
  const saved = {...inventory, revision:'r2', serial_bindings:[{serial:'SAMPLE-1',controller_key:'pcb',slot:3}]};
  request('list').resolve(saved);
  await drain();
  button('继续接线 · 第 4 层').click();
  assert.equal(Number(field('wiring-diagram-bay').value),4);
  assert.equal(field('wiring-diagram-board').value,'muse-pi-pro');
  assert.equal(field('wiring-diagram-slot').value,'0');
  assert.match(dialog.textContent,/四根短铜柱/);
  select('wiring-diagram-board','pico');
  button('已接好，去识别').click();
  request('list').resolve(saved);
  await drain();
  assert.equal(field('wiring-local-board').value,'');
  assert.equal(field('wiring-local-slot').value,'');
  button('返回接线图').click();
  assert.equal(field('wiring-diagram-board').value,'pico');
  assert.deepEqual(JSON.parse(storage.get(key)), layout);
  assert.deepEqual(h.requests.filter(req => req.url === '/api/control-slots').map(req => req.body.action),
    ['list','list','save-serial','list','list']);
  h.wiring.setDegraded(true);
  h.wiring.setDegraded(false);
  request('list').resolve(saved);
  await drain();
  assert.equal(Number(field('wiring-diagram-bay').value),4);
  assert.equal(field('wiring-diagram-board').value,'pico');
  button('关闭').click();
  dialog.emit('close');
  void h.wiring.openGuide(undefined,'wiring');
  request('list').resolve(saved);
  await drain();
  const reopened = h.document.body.children.at(-1);
  children(reopened).find(node => node.getAttribute?.('data-guide-step') === 'connect').click();
  assert.equal(Number(h.findId(reopened,'wiring-diagram-bay').value),2);
  children(reopened).find(node => node.tagName === 'button' && node.textContent === '下一层').click();
  assert.equal(h.findId(reopened,'wiring-diagram-board').value,'muse-pi-pro');
});

test('the rack editor uses station layout, serializes changes and reads back a lost receipt before reopening', async () => {
  const key = 'decklab.u4f.layout.v1';
  const stale = {bays:['Pico','empty','empty','empty'],acrylic:[true,true,true,true],slot0:1};
  const saved = {bays:['empty','CoM260','Pico','empty'],acrylic:[false,false,true,false],slot0:2};
  const storage = new Map([[key,JSON.stringify(stale)]]);
  const h = harness({wiring:true, storage, abortSignal: class {}});
  const inventory = {revision:'wiring-9', connections:[], controllers:[], bindings:[], boards:[],
    serial_bindings:[], serial_controllers:[], rack_revision:'layout-1', rack_layout:saved};
  const request = action => h.take('/api/control-slots', r => r.body.action === action);
  const begin = () => {
    void h.wiring.openGuide(undefined,'wiring');
    h.requests.filter(r => r.url === '/api/access').forEach(r => r.resolve({managed_https_origins:[]}));
    h.take('/api/fleet-node').resolve({enrolled:false});
  };
  const dialog = () => h.document.body.children.at(-1);
  const children = node => (node.children || []).flatMap(child => [child, ...children(child)]);
  const attr = (key,value) => children(dialog()).find(item => item.getAttribute?.(key) === String(value));
  const choose = async (field, value) => { field.value = value; field.emit('change'); await drain(); };
  const writes = () => h.requests.filter(r => r.body?.action === 'save-rack-layout');
  begin();
  request('list').resolve(inventory);
  await drain();
  assert.equal(attr('data-bay',2).value,'CoM260');
  assert.equal(Number(attr('id','station-slot0').value),2);
  assert.ok(attr('data-rack-save','saved'));
  assert.equal(writes().length,0);
  await choose(attr('data-bay',1),'K1 MUSE Pi Pro');
  const first = request('save-rack-layout');
  assert.equal(first.body.rack_revision,'layout-1');
  assert.deepEqual(first.body.rack_layout,{...saved,bays:['K1 MUSE Pi Pro','CoM260','Pico','empty']});
  assert.equal(first.options.keepalive,true);
  assert.ok(attr('data-rack-save','saving'));
  assert.equal(h.unload.size,1);
  const event = {preventDefault() { this.prevented = true; }};
  for (const listener of h.unload) listener(event);
  assert.equal(event.prevented,true);
  await choose(attr('data-bay',3),'Pico');
  await choose(attr('aria-label','本层 Pico 底部安装方式'),'posts');
  await choose(attr('id','station-slot0'),'3');
  assert.equal(writes().length,1);
  first.resolve({rack_revision:'layout-2',rack_layout:first.body.rack_layout});
  await drain();
  const last = request('save-rack-layout');
  assert.deepEqual(last.body,{action:'save-rack-layout',rack_revision:'layout-2',
    rack_layout:{bays:['K1 MUSE Pi Pro','CoM260','Pico','empty'],acrylic:[false,false,false,false],slot0:3}});
  attr('data-guide-step','connect').click();
  attr('data-guide-step','overview').click();
  await drain();
  assert.ok(attr('data-rack-save','saving'));
  assert.equal(h.unload.size,1);
  const latest = {...inventory,rack_revision:'layout-3',rack_layout:last.body.rack_layout};
  dialog().close();
  dialog().emit('close');
  await drain();
  begin();
  assert.equal(h.requests.filter(r => r.body?.action === 'list' && !r.taken).length,0);
  // Older browsers have AbortSignal but no static timeout helper.
  h.fire(h.timer(8000)[0]);
  assert.equal(last.options.signal.aborted, true);
  assert.equal(first.options.signal.aborted, false);
  last.reject(new Error('lost'));
  await drain();
  const recovery = request('list');
  assert.equal(recovery.options.signal.aborted, false);
  assert.deepEqual(recovery.body,{action:'list'});
  recovery.resolve(latest);
  await drain();
  request('list').resolve(latest);
  await drain();
  assert.equal(attr('data-bay',1).value,'K1 MUSE Pi Pro');
  assert.equal(Number(attr('id','station-slot0').value),3);
  assert.ok(attr('data-rack-save','saved'));
  assert.equal(writes().length,2);
  assert.equal(h.unload.size,0);
  h.document.emit('visibilitychange');
  const late = request('list');
  await choose(attr('data-bay',2),'empty');
  late.resolve(inventory);
  await drain();
  assert.ok(attr('data-rack-save','saving'));
  request('save-rack-layout').resolve({error:'stale'},409);
  await drain();
  request('list').resolve({...latest,rack_revision:'layout-4',rack_layout:stale});
  await drain();
  assert.ok(attr('data-rack-save','conflict'));
  await choose(attr('data-bay',3),'empty');
  assert.equal(writes().length,3);
  assert.equal(h.unload.size,0);
  assert.equal(storage.get(key),JSON.stringify(stale));
  dialog().close();
  dialog().emit('close');
  await drain();
  begin();
  request('list').resolve(latest);
  await drain();
  h.document.emit('visibilitychange');
  request('list').resolve({...latest,rack_revision:'layout-5',rack_layout:stale});
  await drain();
  assert.ok(attr('data-rack-save','changed'));
  await choose(attr('data-bay',1),'Pico');
  assert.ok(attr('data-rack-save','conflict'));
  assert.equal(writes().length,3);
});

test('layout migration needs an edit or explicit save and the old browser-only path surfaces write errors', async () => {
  const layout = {bays:['Pico','empty','empty','CoM260'],acrylic:[true,true,false,false],slot0:4};
  for (const snapshot of [{rack_revision:'empty'}, {}, {rack_unavailable:true}]) {
    const storage = new Map([['decklab.u4f.layout.v1',JSON.stringify(layout)]]);
    const h = harness({wiring:true,storage});
    void h.wiring.openGuide(undefined,'wiring');
    h.requests.filter(r => r.url === '/api/access').forEach(r => r.resolve({managed_https_origins:[]}));
    h.take('/api/fleet-node').resolve({enrolled:false});
    h.take('/api/control-slots').resolve({...snapshot,revision:'w',connections:[],controllers:[],bindings:[],boards:[]});
    await drain();
    const dialog = h.document.body.children.at(-1);
    const children = node => (node.children || []).flatMap(child => [child, ...children(child)]);
    const start = h.requests.length;
    if (snapshot.rack_revision) {
      assert.equal(h.requests.filter(r => r.body?.action === 'save-rack-layout').length,0);
      children(dialog).find(el => el.tagName === 'button' && el.textContent === '保存当前布局').click();
      const save = h.take('/api/control-slots');
      assert.deepEqual(save.body,{action:'save-rack-layout',rack_revision:'empty',rack_layout:layout});
      save.reject(new Error('lost'));
      await drain();
      h.take('/api/control-slots').reject(new Error('still offline'));
      await drain();
      assert.match(dialog.textContent,/无法确认工位布局/);
      assert.equal(h.requests.length,start+2);
    } else {
      storage.set = () => { throw new Error('quota'); };
      h.findId(dialog,'station-reset').click();
      await drain();
      assert.match(dialog.textContent,snapshot.rack_unavailable ? /无法读取工位布局/ : /浏览器无法保存布局/);
      assert.equal(h.requests.length,start);
    }
  }
});

test('reordering and emptying rack bays changes diagrams and estimates without choosing or writing a real slot', async () => {
  const h = harness({wiring:true});
  void h.wiring.openGuide(undefined, 'wiring');
  h.requests.filter(item => item.url === '/api/access').forEach(item => item.resolve({managed_https_origins:[]}));
  h.take('/api/fleet-node').resolve({enrolled:false});
  const inventory = {revision:'revision-0', connections:[], controllers:[], bindings:[], boards:[],
    serial_bindings:[], serial_controllers:[{key:'controller', connection_id:'ctl', slots:[0,1,2,3], power_slots:[0]}],
    pending_uarts:[{key:'board',connection_id:'uart',port:'COM1'}]};
  h.take('/api/control-slots').resolve(inventory);
  await drain();
  const start = h.requests.length;
  const dialog = h.document.body.children.at(-1);
  const children = node => (node.children || []).flatMap(child => [child, ...children(child)]);
  const attr = (key, value) => children(dialog).find(item => item.getAttribute?.(key) === String(value));
  const field = id => attr('id', id);
  const button = label => children(dialog).find(node => node.tagName === 'button' && node.textContent === label);
  const diagram = () => [Number(field('wiring-diagram-bay').value), field('wiring-diagram-board').value,
    field('wiring-diagram-slot').value];
  const choose = async (node, value) => {
    node.value = value;
    node.emit('change');
    await drain();
  };
  const step = name => attr('data-guide-step',name).click();
  const select = (n,value) => choose(attr('data-bay',n),value);
  const downloads = () => children(dialog).filter(node => node.getAttribute?.('download')?.endsWith('.3mf'))
    .map(node => [node.getAttribute('href'),node.getAttribute('download')]);
  await select(2,'Pico');
  await select(3,'empty');
  await select(4,'CoM260');
  assert.match(dialog.textContent,/第 4 层 · CoM260 · Board0.*OTG 07 · UART 08 · LAN 4/);
  assert.ok(attr('aria-label','按层接线表'));
  assert.match(dialog.textContent,/4 只相同的一体托盘.*左前弹扣只锁抽屉，板卡未固定/);
  field('wiring-station-toggle').click();
  await drain();
  assert.match(dialog.textContent,/第 4 层 · slot0（Board0）/);
  assert.equal(attr('data-lan',3),undefined);
  assert.ok(attr('data-lan',4));
  const csv = decodeURIComponent(field('station-csv').getAttribute('href'));
  assert.match(csv,/4,CoM260,供电,PCB1 DC OUT/);
  assert.doesNotMatch(csv,/^3,/m);
  step('rack');
  assert.match(dialog.textContent,/通用托盘 × 4.*4 只相同的一体托盘/);
  const kit = downloads();
  assert.equal(kit.length,5);
  assert.equal(attr('href','/static/wiring/u4f-tray.3mf').getAttribute('download'),'DeckLab-U4F-Tray.3mf');
  step('connect');
  assert.deepEqual(diagram(), [1,'pico','1-3'], 'start at the bottom, not the last edited bay');
  assert.equal(button('上一层').disabled, true);
  attr('data-photo','controller').click();
  assert.ok(attr('data-controller-slot',3));
  button('一次接多块').click();
  button('接刷机 USB').click();
  attr('data-next-bay',2).click();
  assert.deepEqual(diagram(), [2,'pico','1-3']);
  assert.equal(attr('data-photo','place').getAttribute('aria-pressed'),'true');
  attr('data-photo','usb').click();
  assert.equal(attr('data-next-bay',3), undefined);
  attr('data-next-bay',4).click();
  assert.deepEqual(diagram(), [4,'com260','0']);
  assert.equal(button('下一层').disabled, true);
  assert.equal(field('wiring-diagram-bay').children.length,4);
  assert.match(dialog.textContent,/从正上方放入板卡.*保留原装黑底座.*外圈托面/);
  assert.deepEqual(downloads(),[['/static/wiring/u4f-tray.3mf','DeckLab-U4F-Tray.3mf']]);
  attr('data-photo','controller').click();
  assert.ok(attr('data-controller-slot',0));
  assert.equal(attr('data-controller-slot',1),undefined);
  attr('data-photo','usb').click();
  assert.equal(button('已全部接好，去识别').className, 'pri');
  assert.equal(attr('data-next-bay',1), undefined);
  attr('data-photo','controller').click();
  await choose(field('wiring-diagram-bay'),'2');
  assert.equal(field('wiring-diagram-board').value,'pico');
  assert.equal(field('wiring-diagram-slot').value,'1-3');
  assert.ok(attr('data-controller-slot',1));
  assert.equal(attr('data-controller-slot',2),undefined);
  step('overview');
  await select(1,'CoM260');
  await choose(field('station-slot0'),'4');
  attr('data-layer',1).click();
  await drain();
  step('connect');
  attr('data-photo','control').click();
  assert.match(dialog.textContent,/左起第 5 根 · SYS_RST/);
  attr('data-photo','uart').click();
  assert.match(dialog.textContent,/左起第 2 根 · GND/);
  await choose(field('wiring-diagram-bay'),'4');
  assert.match(dialog.textContent,/左起第 6 根 · GND/);
  await choose(field('wiring-diagram-board'),'muse-pi-pro');
  assert.deepEqual(diagram(), [4,'muse-pi-pro','0']);
  assert.match(dialog.textContent,/右起第 4 根 · TX → 转串口 RX/);
  attr('data-photo','controller').click();
  assert.match(dialog.textContent,/第 4 层 → PCB1 · 右上 Board0/);
  assert.match(dialog.textContent,/USB-C PD 供电。PCB1 的两个圆口留空/);
  assert.doesNotMatch(dialog.textContent,/DC OUT 用配套/);
  await choose(field('wiring-diagram-slot'),'serial');
  assert.equal(attr('data-photo','control'), undefined);
  assert.match(dialog.textContent,/第 4 层 · UART 08 · 本层已修改/);
  button('上一层').click();
  assert.deepEqual(diagram(), [2,'pico','1-3']);
  button('下一层').click();
  assert.deepEqual(diagram(), [4,'muse-pi-pro','serial']);
  step('overview');
  attr('data-layer',1).click();
  await drain();
  step('connect');
  assert.deepEqual(diagram(), [4,'muse-pi-pro','serial'], 'inspecting a different bay must not overwrite a manual edit');
  button('恢复本层').click();
  assert.deepEqual(diagram(), [4,'com260','0']);
  await choose(field('wiring-diagram-bay'),'0');
  assert.deepEqual(diagram(), [0,'com260','0']);
  assert.equal(button('下一层'), undefined);
  await choose(field('wiring-diagram-bay'),'4');
  assert.deepEqual(diagram(), [4,'com260','0']);
  step('overview');
  field('station-k1').click();
  await drain();
  assert.equal(attr('data-bay',4).value,'K1 MUSE Pi Pro');
  assert.match(dialog.textContent,/第 4 层 · K1 MUSE Pi Pro.*USB-C 供电与刷机共用/);
  assert.ok(attr('src','/static/wiring/u4f-lite-k1.jpg'));
  field('wiring-station-toggle').click();
  await drain();
  const mixed = decodeURIComponent(field('station-csv').getAttribute('href'));
  assert.match(mixed,/4,K1 MUSE Pi Pro,刷机及供电,USB 07/);
  assert.doesNotMatch(mixed,/4,K1 MUSE Pi Pro,供电/);
  step('rack');
  assert.deepEqual(downloads(),kit,'Changing boards must not change the printing projects');
  assert.ok(attr('src','/static/wiring/u4f-lite-assembly.jpg'));
  assert.match(dialog.textContent,/清点零件.*通用托盘 × 4/);
  for (const [index, expected] of [
    [6,/放入 K1 MUSE Pi Pro.*保留原装上下铜柱，长柱朝上.*下方四根短铜柱放在托盘内侧的四个托位上/],
    [7,/放入 Pico 高版或低版.*低版铜柱落到杯底.*亚克力底板落在杯口/],
    [8,/放入 CoM260.*保留原装黑底座.*外圈托面/],
    [9,/托底保持水平.*只检查弹扣是否回位/],
    [10,/停任务、断电拔线.*托底水平抽出.*平放后向上取板/],
  ]) {
    attr('data-assembly',index).click();
    await drain();
    assert.match(dialog.textContent,expected);
    if (index === 6) {
      assert.match(dialog.textContent,/平底或内螺纹.*裸板.*突出螺杆.*不适用/);
      assert.match(dialog.textContent,/未装散热器.*短铜柱约 6 mm，长铜柱约 13 mm.*未经实测/);
    } else {
      assert.doesNotMatch(dialog.textContent,/模型中短铜柱/);
    }
    assert.equal(attr('src','/static/wiring/u4f-lite-assembly.jpg').getAttribute('alt'),attr('data-assembly',index).title);
  }
  step('connect');
  assert.deepEqual(diagram(), [1,'pico','1-3']);
  for (const expected of [[2,'com260','0'], [3,'pico','1-3'], [4,'muse-pi-pro','1-3']]) {
    button('下一层').click();
    assert.deepEqual(diagram(), expected);
  }
  attr('data-photo','place').click();
  assert.match(dialog.textContent,/从正上方放入板卡.*USB-C 在左，J24 在右.*四根短铜柱.*尺寸未经实测.*左前弹扣只锁抽屉，板卡未固定/);
  assert.deepEqual(downloads(),[['/static/wiring/u4f-tray.3mf','DeckLab-U4F-Tray.3mf']]);
  attr('data-photo','uart').click();
  assert.match(dialog.textContent,/右起第 4 根 · TX → 转串口 RX/);
  attr('data-photo','control').click();
  assert.match(dialog.textContent,/白线母头不能接地/);
  step('overview');
  await choose(field('station-slot0'),'1');
  const byLayer = children(dialog).filter(node => node.className === 'station-bay');
  assert.deepEqual(byLayer.map(node => [node.getAttribute('data-board'),
    children(node).find(item => item.tagName === 'small').textContent]), [
    ['K1 MUSE Pi Pro','Board3'], ['Pico','Board2'], ['CoM260','Board1'], ['Pico','Board0'],
  ]);
  step('connect');
  for (const slot of [0,1,2,3]) {
    await choose(field('wiring-diagram-bay'),String(slot+1));
    attr('data-photo','controller').click();
    assert.ok(attr('data-controller-slot',slot));
  }
  step('overview');
  for (const layer of [1,2,3,4]) await select(layer,'empty');
  assert.equal(Number(field('station-slot0').value),0);
  field('wiring-station-toggle').click();
  await drain();
  assert.equal(field('station-usb-length'), undefined);
  assert.doesNotMatch(dialog.textContent, /NaN|Infinity|第 2 层 · slot0/);
  field('wiring-station-toggle').click();
  await drain();
  step('connect');
  assert.equal(field('wiring-diagram-bay'), undefined);
  assert.equal(button('下一层'), undefined);
  assert.ok(field('wiring-diagram-board'));
  step('overview');
  field('station-reset').click();
  await drain();
  assert.equal(attr('data-bay',2).value,'CoM260');
  assert.equal(h.requests.length,start);
  step('identify');
  h.take('/api/control-slots').resolve(inventory);
  await drain();
  assert.equal(field('wiring-guide-uart').value,'');
  assert.ok(!field('wiring-local-slot') || !field('wiring-local-slot').value);
});

test('the initialization guide registers by name and shows board-specific pin positions', async () => {
  const h = harness({wiring:true});
  const slots = [0, 1, 2, 3];
  const controller = {key:'usb-controller', connection_id:'controller-uart', port:'COM7', slots, power_slots:[0]};
  void h.wiring.openGuide();
  h.requests.filter(item => item.url === '/api/access').forEach(item => item.resolve({managed_https_origins:[]}));
  h.take('/api/fleet-node').resolve({enrolled:false, self_enrollment:true});
  h.take('/api/control-slots').resolve({revision:'revision-0', connections:[], controllers:[], bindings:[],
    boards:[], serial_controllers:[controller], pending_uarts:[],
    serial_bindings:slots.map(slot => ({slot, controller_key:controller.key, serial:'OCCUPIED-' + slot}))});
  await drain();
  const dialog = h.document.body.children.at(-1);
  const children = node => (node.children || []).flatMap(child => [child, ...children(child)]);
  const field = id => children(dialog).find(node => node.getAttribute?.('id') === id);
  const accessStep = () => children(dialog).find(node => node.tagName === 'button' && node.textContent === '工位访问');
  accessStep().click();
  const oldAccess = h.requests.filter(item => item.url === '/api/access').at(-1);
  const oldRegistration = h.take('/api/fleet-node');
  const name = children(dialog).find(node => node.tagName === 'input');
  name.value = 'test-station';
  name.emit('input');
  children(dialog).find(node => node.tagName === 'form').emit('submit', {type:'submit', preventDefault() {}});
  const enroll = h.take('/api/fleet-node', request => request.body?.action === 'self-enroll');
  assert.deepEqual(enroll.body, {action:'self-enroll', name:'test-station'});
  assert.match(dialog.textContent, /正在登记工位/);
  children(dialog).find(node => node.tagName === 'button' && node.textContent === '先接线').click();
  const step = id => children(dialog).find(node => node.getAttribute?.('data-guide-step') === id).click();
  const photo = id => children(dialog).find(node => node.getAttribute?.('data-photo') === id).click();
  const advance = label => children(dialog).find(node => node.tagName === 'button' && node.textContent === label).click();
  assert.equal(field('wiring-diagram-board'), undefined);
  assert.equal(field('wiring-local-slot'), undefined);
  assert.equal(field('station-usb-length'), undefined);
  assert.equal(field('station-flat'), undefined);
  assert.match(dialog.textContent, /U4-F 四层工位/);
  // Desk planning is local to the guide, even while registration is in progress.
  const beforePlan = h.requests.length;
  const margins = () => children(dialog).map(node => node.getAttribute?.('data-margin')).filter(v => v != null).map(Number);
  // This fixture has no WebGL. Show the assembled station, keep the calculator and allow retry.
  assert.match(dialog.textContent, /3D 预览不可用/);
  field('station-3d').click();
  await drain();
  assert.ok(children(dialog).some(node => node.getAttribute?.('src') === '/static/wiring/u4f-rack.jpg'));
  const setLayer = n => children(dialog).find(node => node.getAttribute?.('data-layer') === String(n)).click();
  const mount = () => children(dialog).find(node => node.getAttribute?.('aria-label') === '本层 Pico 底部安装方式');
  setLayer(4);
  await drain();
  assert.equal(mount().value, 'acrylic');
  mount().value = 'posts';
  mount().emit('change');
  await drain();
  setLayer(2);
  await drain();
  assert.equal(mount(), undefined);
  setLayer(4);
  await drain();
  assert.equal(mount().value, 'posts');
  field('wiring-station-toggle').click();
  await drain();
  assert.deepEqual(margins(), [2, -4, -14, -22]);
  field('wiring-station-toggle').click();
  await drain();
  mount().value = 'acrylic';
  mount().emit('change');
  await drain();
  field('wiring-station-toggle').click();
  await drain();
  assert.deepEqual(field('station-usb-length').children.map(item => Number(item.value)), [20, 50, 100, 150, 200, 300, 500]);
  assert.deepEqual(margins(), [2, -4, -14, -23]);
  const lanLengths = () => children(dialog).filter(node => node.getAttribute?.('data-lan'))
    .map(node => node.children.at(-1).textContent);
  assert.deepEqual(lanLengths(), ['45 cm', '59 cm', '63 cm', '74 cm', '124 cm']);
  assert.match(dialog.textContent, /第 2 层 · slot0（Board0）.*PCB1 DC IN 39 cm → DC OUT → CoM260 DC IN 60 cm/);
  assert.match(dialog.textContent, /四个 USB 口对面是 DC IN，侧边是 DC OUT/);
  assert.ok(!children(dialog).some(node => node.getAttribute?.('aria-label') === '预览中的 PCB1 DC IN 位置'));
  const switchGap = children(dialog).find(node => node.getAttribute?.('data-spacing') === 'switchGap');
  switchGap.value = '40';
  switchGap.emit('input');
  await drain();
  assert.deepEqual(lanLengths(), ['80 cm', '94 cm', '98 cm', '109 cm', '159 cm']);
  assert.deepEqual(margins(), [2, -4, -14, -23]);
  field('station-usb-length').value = '100';
  field('station-usb-length').emit('change');
  await drain();
  assert.deepEqual(margins(), [52, 46, 36, 27]);
  const gap = children(dialog).find(node => node.getAttribute?.('data-spacing') === 'gap');
  gap.value = '60';
  gap.emit('input');
  await drain();
  assert.equal(margins()[3], -23);
  field('wiring-station-toggle').click();
  await drain();
  assert.equal(field('station-usb-length'), undefined);
  assert.ok(children(dialog).some(node => node.getAttribute?.('href') === '/static/wiring/u4f-ports.jpg'));
  step('rack');
  assert.match(dialog.textContent, /4 盘 21 件.*STEP \/ STP.*GLB.*OBJ \/ MTL/);
  assert.ok(children(dialog).some(node => node.getAttribute?.('href') === '/static/wiring/u4f-kit.3mf'));
  assert.ok(children(dialog).some(node => node.getAttribute?.('href') === '/static/wiring/u4f-lite.3mf'));
  assert.ok(children(dialog).some(node => node.getAttribute?.('href') === '/static/wiring/u4f-lite-assembly.jpg'));
  assert.ok(children(dialog).some(node => node.getAttribute?.('href') === '/static/wiring/u4f-assembly.jpg'));
  assert.match(dialog.textContent, /4 只相同的一体托盘.*331 g.*尚待实物试装.*34 g.*1 小时 12 分钟.*前两盘各有 2 只通用托盘.*456 g/);
  assert.equal(field('wiring-guide-uart'), undefined);
  step('overview');
  field('wiring-station-toggle').click();
  await drain();
  assert.equal(margins()[3], -23);
  assert.match(dialog.textContent, /PCB1 DC IN 39 cm → DC OUT → CoM260 DC IN 60 cm/);
  step('rack');
  step('connect');
  assert.match(dialog.textContent, /通用托盘.*四脚对准外圈杯座/);
  assert.ok(children(dialog).some(node => node.getAttribute?.('download') === 'DeckLab-U4F-Tray.3mf'));
  advance('接日志串口');
  assert.match(dialog.textContent, /USB 转串口线 · 只接三根.*板端 TX → 转串口 RX.*电源线不接.*单独绝缘/);
  const checkSerialColors = () => {
    const expected = {white:'#fff', green:'#057349', black:'#182127'};
    const marks = children(dialog).filter(node => node.getAttribute?.('data-wire'));
    assert.deepEqual(Object.fromEntries(marks.map(node =>
      [node.getAttribute('data-wire'), node.style['--wire-color']])), expected);
    assert.match(dialog.textContent, /TXD? → 转串口 RX白线母头.*RXD? → 转串口 TX绿线母头/);
    assert.match(dialog.textContent, /GND → 转串口 GND黑线母头/);
    assert.match(dialog.textContent, /配套串口线的母头.*其他线按转接器的 TX、RX、GND 标记接/);
    assert.doesNotMatch(dialog.textContent, /红线母头/);
  };
  checkSerialColors();
  advance('接控制线');
  assert.equal(h.requests.length, beforePlan);
  enroll.resolve({enrolled:true});
  await drain();
  oldAccess.resolve({managed_https_origins:[]});
  oldRegistration.resolve({enrolled:false, self_enrollment:true});
  await drain();
  assert.match(dialog.textContent, /FDL 右脚 · REC.*RST 左脚 · RESET/);
  assert.deepEqual(field('wiring-diagram-slot').children.map(option => [option.value, option.textContent, !!option.disabled]),
    [['serial', '只接日志串口', false], ['0', '槽位 0 · 电源键', false], ['1-3', '槽位 1–3 · 复位键（接法相同）', false]]);
  assert.equal(field('wiring-local-slot'), undefined);
  advance('接控制器槽位');
  assert.match(dialog.textContent, /右下 Board1/);
  advance('接刷机 USB');
  assert.equal(children(dialog).find(node => node.getAttribute?.('data-photo') === 'usb').getAttribute('aria-pressed'), 'true');
  assert.equal(h.requests.length, beforePlan);
  photo('controller');
  field('wiring-diagram-bay').value = '0';
  field('wiring-diagram-bay').emit('change');
  for (const [mode, positions] of [['0', ['0']], ['1-3', ['1', '2', '3']]]) {
    field('wiring-diagram-slot').value = mode;
    field('wiring-diagram-slot').emit('change');
    assert.deepEqual(children(dialog).map(node => node.getAttribute?.('data-controller-slot')).filter(Boolean), positions);
    assert.match(dialog.textContent, /ESP32 背面的 USB-C 接到工位电脑.*供电并收发串口指令/);
    assert.equal(dialog.textContent.includes('PCB1 的两个圆口留空'), mode === '0');
  }
  field('wiring-diagram-slot').value = '0';
  field('wiring-diagram-slot').emit('change');
  photo('control');
  const pins = () => children(dialog).filter(node => node.getAttribute?.('data-wire'));
  const pinLabels = () => Object.fromEntries(pins().map(node => [node.getAttribute('data-wire'), Number(node.textContent)]));
  const sockets = () => children(dialog).map(node => node.getAttribute?.('data-contact')).filter(Boolean);
  const checkHeader = (expected, direction = 1) => {
    assert.deepEqual(pinLabels(), expected);
    if (direction === 1) {
      // The metal pins occupy y=190–221 in the source. Pads below J14 are not targets.
      for (const node of pins()) {
        const x = 485 + Number.parseFloat(node.style.left) * 169 / 100;
        const y = 182 + Number.parseFloat(node.style.top) * 78 / 100;
        assert.ok(Math.abs(x - (500 + (Number(node.textContent) - 1)*12.75)) < 1);
        assert.ok(y > 190 && y < 221);
      }
    }
    const row = pins().sort((a, b) => Number(a.textContent) - Number(b.textContent));
    assert.equal(row[0].parentNode.getAttribute('data-header'), 'true');
    // At the 17rem minimum (270px inside the border), badges including outlines span 20px.
    const x = node => Number.parseFloat(node.style.left) * 270 / 100;
    for (let i = 1; i < row.length; i++) {
      assert.ok(direction * (x(row[i]) - x(row[i-1])) > 20, 'positions must be in order and legible');
    }
  };
  const checkButtonPads = (expected, unused) => {
    assert.deepEqual(pinLabels(), expected);
    assert.deepEqual(sockets(), ['red','white','green','black']);
    const labels = cls => children(dialog).filter(node => node.className === cls).map(node => Number(node.textContent));
    assert.deepEqual(labels('wiring-unused-pad'), unused);
    assert.deepEqual(labels('wiring-pad-number'), Object.values(expected).sort((a,b) => a-b));
    assert.deepEqual(children(dialog).filter(node => node.getAttribute?.('data-contact')).map(node => Number(node.textContent)),
      ['red','white','green','black'].map(color => expected[color]));
    for (const node of pins()) assert.equal(node.style['--wire-color'], undefined);
    assert.match(dialog.textContent, /板端飞线颜色和摆放顺序都不固定.*断电后从公头沿线找到焊点.*无法确认时先别接/);
  };
  checkButtonPads({red:4, white:3, green:1, black:2}, [5,6]);
  assert.match(dialog.textContent, /ESP32 专用 USB 控制线.*四个母头.*日志串口另用一根线.*Board0.*公头.*请硬件同事从 FDL 下载键和 PWR 电源键各焊出两根/);
  assert.match(dialog.textContent, /PWR 左脚 · POWERKEY绿线母头.*PWR 右脚 · GND黑线母头.*FDL 左脚 · GND白线母头.*FDL 右脚 · REC红线母头.*DC 转 ATX/);
  field('wiring-diagram-slot').value = '1-3';
  field('wiring-diagram-slot').emit('change');
  checkButtonPads({red:4, white:3, green:5, black:6}, [1,2]);
  assert.match(dialog.textContent, /FDL 左脚 · GND白线母头.*FDL 右脚 · REC红线母头.*RST 左脚 · RESET绿线母头.*RST 右脚 · GND黑线母头/);
  field('wiring-diagram-slot').value = '0';
  field('wiring-diagram-slot').emit('change');
  field('wiring-diagram-board').value = 'com260';
  field('wiring-diagram-board').emit('change');
  checkHeader({red:3, white:4, green:1, black:2});
  assert.deepEqual(sockets(), ['green','black','red','white'], 'J14 sockets follow the header from PWR_BTN');
  assert.match(dialog.textContent, /CoM260 直接用 J14 公针，无需另焊引线/);
  assert.doesNotMatch(dialog.textContent, /请硬件同事/);
  assert.match(dialog.textContent, /USB 口朝下，J14 从左往右数.*左端 PWR_BTN 算第 1 根.*核对信号名/);
  assert.ok(children(dialog).some(node => node.getAttribute?.('href') === '/static/wiring/com260-header.png'));
  assert.match(dialog.textContent, /左起第 1 根 · PWR_BTN绿线母头.*左起第 3 根 · FC_REC红线母头.*四个 USB 口对面是 DC IN，侧边是 DC OUT.*DC OUT 用配套 DC 转 DC 线接 CoM260 的 DC IN/);
  photo('controller');
  assert.match(dialog.textContent, /只用一只适配器，接 PCB1 的 DC IN.*DC OUT 用配套 DC 转 DC 线接 CoM260 的 DC IN.*开发板单独供电，两个圆口都留空/);
  photo('uart');
  assert.doesNotMatch(dialog.textContent, /DC OUT|收发串口指令/);
  checkHeader({black:6, white:9, green:10});
  assert.deepEqual(sockets(), []);
  checkSerialColors();
  assert.match(dialog.textContent, /左起第 6 根 · GND → 转串口 GND.*左起第 9 根 · UART_TXD.*左起第 10 根 · UART_RXD/);
  field('wiring-diagram-slot').value = '1-3';
  field('wiring-diagram-slot').emit('change');
  checkHeader({black:2, white:9, green:10});
  checkSerialColors();
  assert.match(dialog.textContent, /左起第 2 根 · GND → 转串口 GND/);
  photo('control');
  checkHeader({red:3, white:4, green:5, black:6});
  assert.deepEqual(sockets(), ['red','white','green','black']);
  assert.match(dialog.textContent, /左起第 6 根 · GND黑线母头/);
  field('wiring-diagram-slot').value = '0';
  field('wiring-diagram-slot').emit('change');
  field('wiring-diagram-board').value = 'muse-pi-pro';
  field('wiring-diagram-board').emit('change');
  checkButtonPads({red:5, white:6, green:2, black:1}, [3,4]);
  assert.match(dialog.textContent, /PWR 左脚 · GND黑线母头.*PWR 右脚 · POWERKEY绿线母头.*FDL 左脚 · 隔离触点红线母头.*FDL 右脚 · 隔离触点白线母头/);
  assert.match(dialog.textContent, /白线母头不能接地/);
  photo('uart');
  checkHeader({black:3, white:4, green:5}, -1); // J24 outside row, counted from the mounting hole.
  assert.match(dialog.textContent, /J24 靠板边的外排.*右侧螺丝孔往左数.*前两根留空.*第 3 根开始.*右起第 3 根 · GND/);
  checkSerialColors();
  assert.doesNotMatch(dialog.textContent, /偶数排|公头/);
  assert.deepEqual(children(dialog).filter(node => node.className === 'wiring-skip-pin').map(node => node.textContent), ['1','2']);
  assert.match(dialog.textContent, /右起第 4 根 · TX → 转串口 RX.*右起第 5 根 · RX → 转串口 TX/);
  photo('usb');
  assert.match(dialog.textContent, /供电与刷机共用的 USB-C 口/);
  photo('control');
  field('wiring-diagram-slot').value = '1-3';
  field('wiring-diagram-slot').emit('change');
  checkButtonPads({red:5, white:6, green:4, black:3}, [1,2]);
  assert.match(dialog.textContent, /RST 左脚 · GND黑线母头.*RST 右脚 · RESET绿线母头.*FDL 左脚 · 隔离触点红线母头.*FDL 右脚 · 隔离触点白线母头/);
  photo('place');
  assert.match(dialog.textContent, /4 根带公头的引线.*请硬件同事从 FDL 下载键和 RST 复位键各焊出两根.*板端飞线颜色和摆放顺序都不固定.*从正上方放入板卡/);
  step('identify');
  h.take('/api/control-slots').resolve({revision:'revision-0', connections:[], controllers:[], bindings:[],
    boards:[], serial_controllers:[controller], pending_uarts:[],
    serial_bindings:slots.map(slot => ({slot, controller_key:controller.key, serial:'OCCUPIED-' + slot}))});
  await drain();
  assert.ok(field('wiring-local-slot').children.slice(1).every(option => option.disabled));
  accessStep().click();
  assert.match(dialog.textContent, /工位已登记，正在申请 HTTPS 证书/);
  const origin = 'https://workstation.example.test:8443';
  h.requests.filter(item => item.url === '/api/access').at(-1).resolve({public_origin:origin, managed_https_origins:[origin]});
  h.take('/api/fleet-node').resolve({enrolled:true, name:'test-station', self_enrollment:true});
  await drain();
  assert.match(dialog.textContent, /test-station.*中心签发的证书已加载/);
  assert.equal(children(dialog).find(node => node.tagName === 'a').getAttribute('href'), origin);
});

async function openBatchPanel(details, prior = '', i18n) {
  const h = harness({wiring:true, confirm:true, i18n});
  const origin = 'https://ha.example.test', revision = 'fixture-revision';
  const controllers = [{id:'A', origin, name:'Controller A', area:'Desk', credential_saved:true}];
  const slot = (slotNumber, serial = '') => ({key:'A/' + slotNumber, name:'Controller A', area:'Desk',
    entities:{'enter-download':'button.board_' + slotNumber + '_fastboot',
      reset:'button.board_' + slotNumber + '_reset'}, present:true, serial, allow_agent:false});
  void h.wiring.open(null, null, details);
  h.take('/api/control-slots', request => request.body.action === 'list').resolve(
    {revision, connections:[origin], controllers, boards:[], bindings:[]});
  await drain();
  const dialog = h.document.body.children.at(-1);
  const all = node => (node.children || []).flatMap(child => [child, ...all(child)]);
  const byId = id => all(dialog).find(node => node.getAttribute?.('id') === id);
  const choose = byId('wiring-batch-controller');
  choose.value = 'A';
  choose.emit('change');
  h.take('/api/control-slots', request => request.body.action === 'discover').resolve(
    {origin, scan:'scan-batch', controllers, slots:[slot(0, prior), slot(1), slot(2), slot(3)]});
  await drain();
  const tick = slotNumber => {
    const box = byId('wiring-batch-slot-' + slotNumber);
    box.checked = true;
    box.emit('change');
  };
  return {h, dialog, byId, tick, revision, origin, controllers, slot};
}

test('probe diagnosis on a live batch distinguishes complete snapshots from a real unknown', async () => {
  for (const english of [false, true]) {
    const {h, dialog, byId, tick} = await openBatchPanel(null, '', english ? englishI18n() : undefined);
    tick(0); tick(1); tick(2);
    byId('wiring-batch-start').click();
    const task = {id:'b'.repeat(24), state:'running', kind:'hardware-enter-download',
      result:{operation:'identify-batch', controller:'A', slots:[
        probeReceipt(0), probeReceipt(1, 'unknown'),
        {slot:2, status:'failed', diagnosis:probeDiagnosis('unknown'), message:'raw failure'},
      ]}};
    h.take('/api/identify-batch').resolve({task});
    await drain();
    assert.equal(dialog.textContent.split(english ? 'Binding pending' : '待绑定').length, 3);
    assert.equal(dialog.textContent.split('（unknown）').length, 2);
    assert.match(dialog.textContent, /raw failure/);
    const children = node => (node.children || []).flatMap(child => [child, ...children(child)]);
    const table = children(dialog).find(node => node.className === 'wiring-batch-table');
    assert.doesNotMatch(table.textContent, /全部通过|已保存|All eight|Saved/);
    h.take('/api/task').resolve({task:{...task, state:'cancelled', result:{...task.result,
      slots:[{slot:0, status:'not-run', code:'bind-not-run', diagnosis:probeDiagnosis()}]}}});
    await drain();
    assert.match(dialog.textContent, /bind-not-run/);
    assert.doesNotMatch(dialog.textContent, /待绑定|Binding pending/);
  }
});

test('probe diagnosis reconciles interrupted, cancelled and failed slots in one open window', async () => {
  for (const [state, status, code, label, delayed] of [
    ['cancelled', 'not-run', 'bind-not-run', '未进入绑定', false],
    ['interrupted', 'probed', '', '未记录绑定结果', false],
    ['completed', 'failed', 'console-changed', '回显串口已经不在线', true],
  ]) {
    const {h, dialog, revision} = await openBatchPanel();
    const task = {id:'b'.repeat(24), kind:'hardware-enter-download', state:'running',
      flash:{identify_batch:{controller:'A', slots:[{slot:0}]}},
      result:{operation:'identify-batch', controller:'A', slots:[probeReceipt(0)]}};
    const history = h.take('/api/tasks', r => r.url === '/api/tasks?limit=20');
    h.take('/api/tasks', r => r.url.includes('offset=0')).resolve({tasks:[task]});
    if (!delayed) history.resolve({tasks:[task]});
    await drain();
    assert.equal(dialog.textContent.split('待绑定').length - 1, delayed ? 1 : 2);
    const slot = {...probeReceipt(0, state === 'cancelled' ? 'unknown' : 'ready'), status, code, message:'slot detail'};
    h.take('/api/task').resolve({task:{...task, state, error:'batch detail', result:{...task.result, slots:[slot]}}});
    await drain();
    h.take('/api/control-slots', r => r.body.action === 'list').resolve({revision});
    if (delayed) history.resolve({tasks:[task]});
    await drain();
    assert.equal(dialog.textContent.split(label).length - 1, 2, dialog.textContent);
    assert.equal(dialog.textContent.split('slot detail').length - 1, 2);
    assert.doesNotMatch(dialog.textContent, /待绑定|预检通过/);
    if (state === 'interrupted') assert.match(dialog.textContent, /batch detail/);
    if (status === 'not-run') assert.match(dialog.textContent, /绑定未运行/);
    if (status === 'failed') assert.match(dialog.textContent, /绑定未绑定/);
  }
});

test('probe diagnosis never resumes or polls a batch already cancelled in history', async () => {
  for (const order of ['late resume', 'late 403', 'early 403', 'stale poll', 'scheduled poll']) {
    const {h, dialog, byId} = await openBatchPanel();
    const task = {id:'b'.repeat(24), kind:'hardware-enter-download', state:'running', updated:100,
      flash:{identify_batch:{controller:'A', slots:[{slot:0}]}},
      result:{operation:'identify-batch', controller:'A', slots:[probeReceipt(0, 'unknown')]}};
    const stopped = {...task, state:'cancelled', updated:110, result:{...task.result, slots:[
      {...probeReceipt(0, 'unknown'), status:'not-run', code:'bind-not-run', message:'cancelled slot detail'},
    ]}};
    const history = h.take('/api/tasks', r => r.url === '/api/tasks?limit=20');
    const resume = h.take('/api/tasks', r => r.url.includes('offset=0'));
    const polls = () => h.requests.filter(r => r.url.startsWith('/api/task?id=' + task.id));
    let poll;
    if (order !== 'late resume') {
      resume.resolve({tasks:[task]}); await drain();
      assert.ok(byId('wiring-batch-cancel'));
      poll = h.take('/api/task');
      if (order === 'early 403') poll.resolve({error:'access revoked'}, 403);
      if (order === 'scheduled poll') poll.resolve({task});
      await drain();
    }
    history.resolve({tasks:[stopped]}); await drain();
    if (order === 'late resume') resume.resolve({tasks:[task]});
    if (order === 'late 403') poll.resolve({error:'access revoked'}, 403);
    if (order === 'stale poll') poll.resolve({task});
    if (order === 'scheduled poll') h.fire(h.timer(1000)[0]);
    await drain();
    assert.match(dialog.textContent, /未进入绑定.*cancelled slot detail/);
    assert.doesNotMatch(dialog.textContent, /待绑定|绑定待运行|取消批量识别/, order);
    assert.equal(byId('wiring-batch-cancel'), undefined, order);
    assert.equal(polls().length, order === 'late resume' ? 0 : 1, order);
    if (order !== 'late resume') assert.match(dialog.textContent, /批量识别已取消/);
  }
});

test('probe diagnosis remembers cancellation even when a newer task owns the same history row', async () => {
  for (const order of ['late resume', 'stale history', 'other task only']) {
    const cancelled = order !== 'other task only';
    const {h, dialog, byId, origin, controllers, slot} = await openBatchPanel();
    const task = {id:'b'.repeat(24), kind:'hardware-enter-download', state:'running', updated:100,
      flash:{identify_batch:{controller:'A', slots:[{slot:0}]}},
      result:{operation:'identify-batch', controller:'A', slots:[probeReceipt(0, 'unknown')]}};
    const stopped = {...task, state:'cancelled', updated:110, result:{...task.result, slots:[
      {...probeReceipt(0, 'unknown'), status:'not-run', code:'bind-not-run', message:'earlier cancellation'},
    ]}};
    const newer = {...task, id:'c'.repeat(24), state:'completed', updated:120, result:{...task.result, slots:[
      {...probeReceipt(0, 'unknown'), status:'failed', code:'console-changed', message:'newer failure'},
    ]}};
    const resume = h.take('/api/tasks', r => r.url.includes('offset=0'));
    h.take('/api/tasks', r => r.url === '/api/tasks?limit=20').resolve({tasks:cancelled ? [newer, stopped] : [newer]});
    await drain();
    if (order === 'stale history') {
      byId('wiring-batch-scan').click();
      h.take('/api/control-slots', r => r.body.action === 'discover').resolve({origin, scan:'next', controllers, slots:[slot(0)]});
      await drain();
      h.take('/api/tasks', r => r.url === '/api/tasks?limit=20').resolve({tasks:[task]});
      await drain();
      assert.match(dialog.textContent, /newer failure/);
    }
    resume.resolve({tasks:[task]});
    await drain();
    const polls = h.requests.filter(r => r.url.startsWith('/api/task?id=' + task.id));
    assert.match(dialog.textContent, /回显串口已经不在线.*newer failure/);
    assert.doesNotMatch(dialog.textContent, /earlier cancellation/);
    if (cancelled) {
      assert.equal(polls.length, 0);
      assert.doesNotMatch(dialog.textContent, /待绑定|取消批量识别/);
      assert.equal(byId('wiring-batch-cancel'), undefined);
    } else {
      assert.equal(polls.length, 1, 'another task alone cannot rule out this running batch');
      assert.ok(byId('wiring-batch-cancel'));
    }
  }
});

test('probe diagnosis rejects a foreign slot when history tries to settle a watched batch', async () => {
  const {h, byId, dialog} = await openBatchPanel();
  const task = {id:'b'.repeat(24), kind:'hardware-enter-download', state:'running',
    flash:{identify_batch:{controller:'A', slots:[{slot:0}, {slot:1}]}},
    result:{operation:'identify-batch', controller:'A', slots:[probeReceipt(0, 'unknown'), probeReceipt(1, 'unknown')]}};
  h.take('/api/tasks', r => r.url.includes('offset=0')).resolve({tasks:[task]}); await drain();
  const slots = [{...probeReceipt(0), status:'not-run', code:'bind-not-run'},
    {...probeReceipt(1), controller:'B', status:'bound', message:'foreign slot'}];
  h.take('/api/tasks', r => r.url === '/api/tasks?limit=20').resolve({tasks:[
    {...task, state:'cancelled', result:{...task.result, slots}},
  ]});
  await drain();
  assert.ok(byId('wiring-batch-cancel'));
  assert.doesNotMatch(dialog.textContent, /foreign slot|批量识别已取消/);
  h.take('/api/task').resolve({task:{...task, state:'interrupted', error:'original task stopped'}});
  await drain();
  assert.match(dialog.textContent, /original task stopped/);
});

test('registry degradation blocks an open batch and requires a new scan and selection after recovery', async () => {
  const {h, dialog, byId, tick} = await openBatchPanel();
  tick(0);
  const start = byId('wiring-batch-start');
  assert.equal(start.disabled, false);
  h.wiring.setDegraded(true);
  assert.match(dialog.textContent, /注册库响应慢/);
  assert.equal(start.disabled, true);
  start.emit('click');
  assert.equal(h.dialogs.length, 0);
  h.wiring.setDegraded(false);
  const origin = 'https://ha.example.test', controllers = [{id:'A', origin, credential_saved:true}];
  h.take('/api/control-slots', r => r.body.action === 'list').resolve({
    revision:'new', connections:[origin], controllers, boards:[], bindings:[]});
  await drain();
  const choose = byId('wiring-batch-controller');
  choose.value = 'A';
  choose.emit('change');
  const scan = h.take('/api/control-slots', r => r.body.action === 'discover');
  assert.equal(scan.body.revision, 'new');
  scan.resolve({origin, scan:'fresh', controllers, slots:[{key:'A/0', name:'A', present:true,
    entities:{'enter-download':'button.fixture', reset:'button.reset'}}]});
  await drain();
  assert.equal(byId('wiring-batch-start').disabled, true);
  tick(0);
  byId('wiring-batch-start').click();
  assert.equal(h.take('/api/identify-batch').body.scan, 'fresh');
});

test('registry degradation discards late slot scans and stale pending UART selections', async () => {
  const {h, byId} = await openBatchPanel();
  byId('wiring-batch-scan').click();
  const old = h.take('/api/control-slots', r => r.body.action === 'discover');
  h.wiring.setDegraded(true);
  h.wiring.setDegraded(false);
  h.take('/api/control-slots', r => r.body.action === 'list').resolve({
    revision:'fresh', connections:[], controllers:[], boards:[], bindings:[]});
  await drain();
  old.resolve({origin:'https://ha.example.test', scan:'old', controllers:[], slots:[
    {key:'A/0', name:'A', present:true, entities:{'enter-download':'button.fixture'}}]});
  await drain();
  assert.equal(byId('wiring-batch-slot-0'), undefined);
  assert.equal(byId('wiring-batch-start').disabled, true);

  const page = harness({wiring:true});
  void page.wiring.open(null, {key:'pending', connection_id:'before'});
  const list = () => page.take('/api/control-slots', r => r.body.action === 'list');
  const first = list();
  page.wiring.setDegraded(true);
  page.wiring.setDegraded(false);
  const inventory = {revision:'new', controllers:[], boards:[], bindings:[], connections:[]};
  list().resolve({...inventory, pending_uarts:[{key:'pending', connection_id:'after'}]});
  await drain();
  first.resolve({...inventory, pending_uarts:[{key:'pending', connection_id:'before'}]});
  await drain();
  assert.match(page.document.body.children.at(-1).textContent, /设备连接已变化/);
});

test('reopening the wiring panel follows a running batch instead of starting another', async () => {
  const h = harness({wiring:true});
  const origin = 'https://ha.example.test', revision = 'fixture-revision';
  const controllers = [{id:'A', origin, name:'Controller A', area:'Desk', credential_saved:true}];
  void h.wiring.open();
  h.take('/api/control-slots', request => request.body.action === 'list').resolve(
    {revision, connections:[origin], controllers, boards:[], bindings:[]});
  await drain();
  const dialog = h.document.body.children.at(-1);
  const all = node => (node.children || []).flatMap(child => [child, ...all(child)]);
  const byId = id => all(dialog).find(node => node.getAttribute?.('id') === id);
  const taskId = '9'.repeat(24);
  const running = {id:taskId, state:'running', kind:'hardware-enter-download', created:1700000000,
    progress:{phase:'checking-usb-identity', done:1, total:2, slot:2,
      slots:[{slot:0, status:'probed', serial:'SN-EXAMPLE-1', port_alias:'PORT_A'}]},
    result:{operation:'identify-batch', controller:'A', restore_os:false,
      slots:[{slot:0, controller:'A', status:'probed', serial:'SN-EXAMPLE-1', port_alias:'PORT_A',
        prior_serial:'SN-OLD-1'}]},
    flash:{identify_batch:{controller:'A', restore_os:false,
      slots:[{slot:0, prior_serial:'SN-OLD-1'}, {slot:2, prior_serial:''}]}}};
  const tasks = h.take('/api/tasks');
  assert.ok(tasks.url.includes('limit=20'));
  tasks.resolve({tasks:[running]});
  await drain();
  assert.match(dialog.textContent, /当前槽位 2/);
  assert.match(dialog.textContent, /阶段：等待新 USB 并核对串口/);
  assert.match(dialog.textContent, /已探测 1\/2 个槽位/);
  assert.equal(byId('wiring-batch-allow-agent').checked, false, 'an older task without a recorded choice grants nothing');
  assert.equal(byId('wiring-batch-start').disabled, true, 'a running batch cannot be started again');
  assert.equal(byId('wiring-batch-start').textContent, '批量识别进行中…');
  assert.ok(byId('wiring-batch-cancel'));
  h.take('/api/task', request => request.url.includes('id=' + taskId)).resolve(
    {task:{...running, state:'completed', result:{...running.result,
      summary:{planned:2, probed:2, bound:1, rotated:0, mismatch:0, skipped:0, failed:1, conflict:0, not_run:0}}}});
  await drain();
  assert.match(dialog.textContent, /批量识别已结束/);
  assert.equal(byId('wiring-batch-cancel'), undefined);
});

test('a reloaded batch follows live boot checks while keeping its existing binding receipt', async () => {
  const h = harness({wiring:true});
  const origin = 'https://ha.example.test';
  const controllers = [{id:'A', origin, name:'Controller A', credential_saved:true}];
  void h.wiring.open();
  h.take('/api/control-slots').resolve({revision:'revision', connections:[origin], controllers, boards:[], bindings:[]});
  await drain();
  const dialog = h.document.body.children.at(-1);
  const row = {slot:0, controller:'A', status:'bound', serial:'SN-A', slot_binding:{state:'saved'}};
  const task = {id:'8'.repeat(24), state:'running', kind:'hardware-enter-download',
    progress:{phase:'restoring-board-os', slot:0, slots:[{slot:0, restore:{result:'reset', verification:'waiting'}}]},
    result:{operation:'identify-batch', controller:'A', restore_os:true, slots:[row]}};
  h.take('/api/tasks').resolve({tasks:[task]});
  await drain();
  assert.match(dialog.textContent, /当前槽位 0.*SN-A.*已保存.*正在等待系统启动/);
  h.take('/api/task').resolve({task:{...task, state:'completed', result:{...task.result,
    slots:[{...row, restore:{result:'reset', verification:'timeout', verified:false}}], summary:{planned:1, bound:1}}}});
  await drain();
  assert.match(dialog.textContent, /复位未核对 1.*SN-A.*已保存.*未看到系统启动/);
  assert.doesNotMatch(dialog.textContent, /正在等待系统启动/);
});

test('batch panel starts one controller batch and shows live progress', async () => {
  const {h, dialog, byId, tick, revision} = await openBatchPanel();
  assert.equal(byId('wiring-batch-allow-agent').checked, true, 'AI access is on by default');
  assert.equal(byId('wiring-batch-restore-os').checked, false, 'restoring the system is off by default');
  assert.match(dialog.textContent, /第一遍逐个识别，不保存。第二遍每个槽位绑定成功后立即保存该槽位。/);
  assert.doesNotMatch(dialog.textContent, /90 秒/);
  tick(0);
  tick(2);
  assert.equal(byId('wiring-batch-start').disabled, false);
  byId('wiring-batch-start').click();
  assert.match(h.dialogs.at(-1).text, /逐个复位/);
  assert.match(h.dialogs.at(-1).text, /第一遍逐个识别，不保存。第二遍每个槽位绑定成功后立即保存该槽位。/);
  assert.doesNotMatch(h.dialogs.at(-1).text, /90 秒/);
  assert.match(h.dialogs.at(-1).text, /槽位 0、槽位 2/);
  const start = h.take('/api/identify-batch');
  assert.deepEqual(Object.keys(start.body).sort(),
    ['allow_agent', 'request_id', 'restore_os', 'revision', 'scan', 'slots']);
  assert.deepEqual([start.body.scan, start.body.slots, start.body.revision, start.body.allow_agent, start.body.restore_os],
    ['scan-batch', ['A/0', 'A/2'], revision, true, false]);
  assert.match(start.body.request_id, /^[0-9a-f]{32}$/);
  const taskId = 'b'.repeat(24);
  start.resolve({task:{id:taskId, state:'running', kind:'hardware-enter-download',
    progress:{phase:'preparing-batch-slot', done:0, total:2, slot:0}}});
  await drain();
  assert.match(dialog.textContent, /当前槽位 0/);
  assert.match(dialog.textContent, /阶段：准备槽位/);
  assert.match(dialog.textContent, /已探测 0\/2 个槽位/);
  assert.match(dialog.textContent, /用时 [0-9]+ 秒/);

  h.take('/api/task', request => request.url.includes('id=' + taskId)).resolve(
    {task:{id:taskId, state:'running', kind:'hardware-enter-download',
      progress:{phase:'checking-usb-identity', done:1, total:2, slot:2,
        slots:[{slot:0, status:'probed', serial:'SN-EXAMPLE-1', port_alias:'PORT_A'}]}}});
  await drain();
  assert.match(dialog.textContent, /当前槽位 2/);
  assert.match(dialog.textContent, /阶段：等待新 USB 并核对串口/);
  assert.match(dialog.textContent, /已探测 1\/2 个槽位/);
  assert.match(dialog.textContent, /SN-EXAMPLE-1/);

  const result = {
    operation:'identify-batch', controller:'controller-example', allow_agent:true, restore_os:false,
    cleanup_confirmed:true,
    slots:[
      {slot:0, controller:'controller-example', status:'bound', serial:'SN-EXAMPLE-1',
        identity:{serial:'SN-EXAMPLE-1', connection_id:'connection-a'},
        uart_connection_id:'connection-a', port:'/dev/serial/by-path/platform-example-port0', port_alias:'PORT_A',
        usb:{target_id:'target-a', target_generation:'generation-a', endpoint:'2.3', linked:true},
        slot_binding:{state:'saved', revision:'r'.repeat(64)},
        restore:{requested:true, result:'reset', started_at:1700000000, finished_at:1700000003},
        diagnosis:{version:1, code:'ok', severity:'ok', step:'', checks:[], actions:[], rotation:null}},
      {slot:2, controller:'controller-example', status:'failed', code:'controller-offline', message:'回显超时',
        diagnosis:{version:1, code:'uart-not-wired', severity:'error', step:'echo', identity_status:'not-read',
          checks:[], actions:['check-uart-cable'], rotation:null}},
    ],
    summary:{planned:2, probed:2, bound:1, rotated:0, mismatch:0, skipped:0, failed:1, conflict:0, not_run:0},
  };
  h.fire(h.timer(1000)[0]);
  h.take('/api/task').resolve({task:{id:taskId, state:'completed', kind:'hardware-enter-download', result}});
  await drain();
  assert.match(dialog.textContent, /批量识别已结束/);
  assert.match(dialog.textContent, /计划 2 个槽位 · 绑定 1 · 换板 0 · 跳过 0 · 失败 1 · 冲突 0 · 未运行 0/);
  assert.match(dialog.textContent, /SN-EXAMPLE-1/);
  assert.match(dialog.textContent, /PORT_A/);
  assert.match(dialog.textContent, /2\.3/);
  assert.match(dialog.textContent, /已保存/);
  assert.match(dialog.textContent, /回显超时.*原串口没有回显（uart-not-wired）/);
  assert.match(dialog.textContent, /已复位（未核对系统启动）/);
  assert.doesNotMatch(dialog.textContent, /复位未核对 \d/);
  assert.equal(byId('wiring-batch-cancel'), undefined);
});

test('batch boot checks retain saved rows, merge live observations and count only finished checks', async () => {
  const {h, dialog, byId, tick} = await openBatchPanel();
  [0, 2, 3].forEach(tick);
  const restore = byId('wiring-batch-restore-os');
  restore.checked = true;
  restore.emit('change');
  assert.match(dialog.textContent, /至少间隔 2 秒.*同时观察.*90 秒.*423.*不会改变识别和保存结果/);
  byId('wiring-batch-start').click();
  assert.match(h.dialogs.at(-1).text, /90 秒.*423/);
  const start = h.take('/api/identify-batch');
  assert.equal(start.body.restore_os, true);
  const slots = [0, 2, 3].map(slot => ({slot, status:'bound', serial:'SN-' + slot, slot_binding:{state:'saved'}}));
  const running = {id:'e'.repeat(24), state:'running', kind:'hardware-enter-download',
    progress:{phase:'restoring-board-os', slot:0, slots:slots.map(({slot}) =>
      ({slot, restore:{result:'reset', verified:false, verification:'waiting'}}))},
    result:{operation:'identify-batch', restore_os:true, slots, summary:{planned:3, bound:3}}};
  start.resolve({task:running});
  await drain();
  assert.match(dialog.textContent, /当前槽位 0.*正在复位并核对系统启动/);
  assert.equal(dialog.textContent.match(/正在等待系统启动/g).length, 3);
  assert.match(dialog.textContent, /SN-2.*已保存.*正在等待系统启动/);
  const finished = [
    {result:'reset', verification:'linux', verified:true, verified_at:1700000004},
    {result:'reset', verification:'uart-changed', verified:false},
    {result:'reset', verification:'not-watched', verified:false},
  ];
  // Even if a stale progress row is retained, the completed receipt takes precedence.
  const task = {...running, state:'completed', result:{...running.result,
    slots:slots.map((row, i) => ({...row, restore:finished[i]}))}};
  h.take('/api/task', request => request.url.includes(running.id)).resolve({task});
  await drain();
  assert.match(dialog.textContent, /复位未核对 2/);
  assert.match(dialog.textContent, /SN-0.*已看到 Linux 启动信息.*SN-2.*串口连接已变化.*SN-3.*无法观察串口/);
  assert.doesNotMatch(dialog.textContent, /正在等待系统启动/);
});

test('interrupted batches preserve raw errors and count only recorded boot checks without a summary', async () => {
  let notify;
  const i18n = englishI18n(callback => { notify = callback; });
  const {h, dialog, tick, byId} = await openBatchPanel(null, '', i18n);
  [0, 1, 2, 3].forEach(tick);
  const toggle = byId('wiring-batch-restore-os');
  toggle.checked = true;
  toggle.emit('change');
  byId('wiring-batch-start').click();
  const raw = '原文：已保存，未复位，复位失败';
  const slot = (slot, restore) => ({slot, status:'bound', serial:'SN-' + slot, slot_binding:{state:'saved'}, restore});
  h.take('/api/identify-batch').resolve({task:{id:'a'.repeat(24), state:'interrupted', kind:'hardware-enter-download',
    result:{operation:'identify-batch', restore_os:true, slots:[
      slot(0, {result:'failed', requested:true, error:'controller-not-acknowledged'}),
      slot(1, {result:'reset', verification:'not-watched', verified:false}),
      {...slot(2, {result:'failed', requested:false, error:raw}), message:raw},
      slot(3, {result:'reset'}),
    ]}}});
  await drain();
  const all = node => (node.children || []).flatMap(child => [child, ...all(child)]);
  const cells = all(dialog).filter(node => node.tagName === 'td');
  const rendered = cells.map(cell => {
    const text = {nodeType:3, nodeValue:cell.textContent, parentElement:{
      closest: selector => selector.includes('[data-i18n-ignore]') && cell.getAttribute('data-i18n-ignore') != null,
    }};
    notify([{type:'characterData', target:text}]);
    return text.nodeValue;
  });
  assert.match(rendered.join(' '), /The controller did not acknowledge the reset request/);
  assert.doesNotMatch(rendered.join(' '), /download-mode request/);
  assert.equal(rendered.filter(value => value.includes(raw)).length, 2);
  assert.match(i18n.translate(dialog.textContent), /Boot unverified 1/);
  assert.doesNotMatch(dialog.textContent, /计划 \d+ 个槽位 · 绑定/);
});

test('a cancelled boot check differs from a cancelled reset and contradictory evidence never verifies Linux', async () => {
  const {h, dialog, byId, tick} = await openBatchPanel();
  [0, 1, 2, 3].forEach(tick);
  const restore = byId('wiring-batch-restore-os');
  restore.checked = true;
  restore.emit('change');
  byId('wiring-batch-start').click();
  const rows = [{result:'reset', verification:'cancelled', verified:false}, {result:'cancelled'},
    {result:'reset', verification:'linux', verified:false}, {result:'failed', error:'reset unavailable'}];
  h.take('/api/identify-batch').resolve({task:{id:'1'.repeat(24), state:'cancelled', kind:'hardware-enter-download',
    result:{operation:'identify-batch', restore_os:true, summary:{planned:4, bound:4},
      slots:rows.map((row, slot) => ({slot, serial:'SN-' + slot, status:'bound',
        slot_binding:{state:'saved'}, restore:row}))}}});
  await drain();
  assert.match(dialog.textContent, /复位未核对 2/);
  assert.match(dialog.textContent, /SN-0.*启动核对已取消.*SN-1.*复位已取消.*SN-2.*未核对系统启动.*SN-3.*复位失败/);
  assert.doesNotMatch(dialog.textContent, /已看到 Linux 启动信息/);
});

test('batch panel falls back to the slot refusal and hides unknown after a successful binding', async () => {
  const {h, dialog, byId, tick} = await openBatchPanel();
  tick(0);
  tick(1);
  tick(2);
  byId('wiring-batch-start').click();
  const task = {id:'7'.repeat(24), kind:'hardware-enter-download'};
  h.take('/api/identify-batch').resolve({task:{...task, state:'running'}});
  await drain();
  const slots = [
    {slot:0, status:'bound', serial:'SN-A', slot_binding:{state:'saved'}, diagnosis:{code:'unknown'}},
    {slot:1, status:'failed', code:'control-not-sent', message:'slot one refused',
      diagnosis:{code:'unknown', checks:[wiringCheck('controller', 'ok', 'controller-online')]}},
    {slot:2, status:'failed', code:'controller-offline',
      diagnosis:{code:'unknown', checks:[wiringCheck('controller', 'ok', 'controller-online')]}},
  ];
  h.take('/api/task').resolve({task:{...task, state:'completed',
    result:{operation:'identify-batch', controller:'A', slots, cleanup_confirmed:true}}});
  await drain();
  assert.match(dialog.textContent, /slot one refused.*没有发出控制请求（control-not-sent）/);
  assert.match(dialog.textContent, /控制器检查与诊断码矛盾.*controller-offline/);
  assert.doesNotMatch(dialog.textContent, /未知原因|控制器不在线/);
});

test('batch panel reports conflict, skip reasons and an unsaved slot', async () => {
  const {h, dialog, byId, tick} = await openBatchPanel();
  tick(0);
  tick(1);
  tick(3);
  byId('wiring-batch-start').click();
  const taskId = 'd'.repeat(24);
  h.take('/api/identify-batch').resolve({task:{id:taskId, state:'running', kind:'hardware-enter-download',
    progress:{phase:'committing-batch', done:3, total:3, slot:3}}});
  await drain();
  const result = {
    operation:'identify-batch', controller:'controller-example', cleanup_confirmed:true,
    identity_conflicts:['SN-EXAMPLE-3'],
    slots:[
      {slot:0, controller:'controller-example', status:'skipped', code:'prior-board-busy',
        blocked_by:['center-allocation', 'pending-switch'], blocking_task_id:'c'.repeat(24)},
      {slot:1, controller:'controller-example', status:'conflict', code:'duplicate-serial-in-batch',
        serial:'SN-EXAMPLE-3'},
      {slot:3, controller:'controller-example', status:'bound', serial:'SN-EXAMPLE-4',
        port_alias:'PORT_D', usb:{target_id:'target-d', target_generation:'generation-d', endpoint:'2.4', linked:true},
        slot_binding:{state:'identity-bound-slot-unsaved', reason:'bound-elsewhere'}},
    ],
    summary:{planned:3, probed:2, bound:1, rotated:0, mismatch:0, skipped:1, failed:0, conflict:1, not_run:0},
  };
  h.take('/api/task').resolve({task:{id:taskId, state:'completed', kind:'hardware-enter-download', result}});
  await drain();
  assert.match(dialog.textContent, /原板卡仍被占用/);
  assert.match(dialog.textContent, /中心已把这台工位分给其他任务/);
  assert.match(dialog.textContent, /这个槽位有待处理的换板/);
  assert.match(dialog.textContent, /阻塞任务 c{24}/);
  assert.match(dialog.textContent, /序列号冲突/);
  assert.match(dialog.textContent, /冲突，未保存/);
  assert.match(dialog.textContent, /同一批里有两个槽位读到相同序列号/);
  assert.match(dialog.textContent, /身份已绑定、槽位未保存（这块板已绑定在另一个槽位）/);
});

async function unsavedBatch(panel, letter, degradeWhileRunning = false) {
  const {h, byId, tick} = panel;
  tick(0);
  tick(1);
  byId('wiring-batch-start').click();
  const task = {id:letter.repeat(24), kind:'hardware-enter-download'};
  h.take('/api/identify-batch').resolve({task:{...task, state:'running'}});
  await drain();
  if (degradeWhileRunning) h.wiring.setDegraded(true);
  const slots = [0, 1].map(slot => ({slot, controller:'A', status:'bound', serial:'SN-' + letter + slot,
    slot_binding:{state:'identity-bound-slot-unsaved', reason:'revision-conflict'}}));
  h.take('/api/task').resolve({task:{...task, state:'completed',
    result:{operation:'identify-batch', controller:'A', slots, cleanup_confirmed:true}}});
  await drain();
  const inventory = {revision:panel.revision, connections:[panel.origin], controllers:panel.controllers,
    boards:slots.map(row => ({serial:row.serial, uart:'COM' + row.slot})), bindings:[]};
  h.take('/api/control-slots', r => r.body.action === 'list').resolve(inventory);
  await drain();
  return inventory;
}

test('batch repair preserves completed receipts and requires a matching controller, slot and board after recovery', async () => {
  for (const during of [false, true]) {
    const details = [], panel = await openBatchPanel(id => details.push(id));
    const {h, byId, dialog, origin, controllers, slot} = panel;
    const inventory = await unsavedBatch(panel, 'a', during);
    if (!during) h.wiring.setDegraded(true);
    const repair = () => byId('wiring-batch-repair-0');
    assert.equal(repair().disabled, true);
    h.wiring.setDegraded(false);
    assert.equal(repair().disabled, true);
    const other = {...controllers[0], id:'B'};
    h.take('/api/control-slots', r => r.body.action === 'list').resolve({...inventory, controllers:[other,...controllers]});
    await drain();
    assert.match(dialog.textContent, /配置版本冲突/);
    assert.match(dialog.textContent, /请重新选择原控制器/);
    byId('wiring-batch-details').click();
    assert.deepEqual(details, ['a'.repeat(24)]);
    const scan = async (id, rows, boards = inventory.boards) => {
      const choose = byId('wiring-batch-controller');
      if (choose.value === id) byId('wiring-batch-scan').click();
      else { choose.value = id; choose.emit('change'); }
      h.take('/api/control-slots', r => r.body.action === 'discover').resolve({
        scan:'fresh', origin, slots:rows, controllers:[other,...controllers], boards});
      await drain();
    };
    await scan('B', [{...slot(0), key:'B/0'}]);
    assert.equal(repair().disabled, true);
    await scan('A', [slot(1)]);
    assert.equal(repair().disabled, true);
    byId('wiring-batch-scan').click();
    h.take('/api/control-slots', r => r.body.action === 'discover').resolve({
      scan:'other', origin:'https://other.example.test', slots:[slot(0)],
      controllers:[{...controllers[0], origin:'https://other.example.test'}]});
    await drain();
    assert.equal(repair().disabled, true, 'the controller ID alone does not establish its origin');
    await scan('A', [slot(0, 'SN-other')]);
    assert.equal(repair().disabled, true);
    await scan('A', [slot(0)], [{serial:'SN-other', uart:'COM0'}]);
    assert.match(dialog.textContent, /无法核对原槽位和板号/);
    repair().emit('click');
    assert.ok(!h.requests.some(r => r.body?.action === 'retry-slot-save'));
    await scan('A', [slot(0)]);
    assert.equal(byId('wiring-batch-start').disabled, true, 'old selections stay cleared');
    assert.equal(repair().disabled, false);
    repair().click();
    const retry = h.take('/api/control-slots', r => r.body.action === 'retry-slot-save');
    assert.deepEqual([retry.body.origin, retry.body.key, retry.body.serial], [origin, 'A/0', 'SN-a0']);
  }
});

test('batch repair pairs the reviewed binding and original AI choice with the collector', async () => {
  const serial = 'SN-a0';
  for (const [prior, bound, allow] of [['', serial, true], [serial, '', false], ['', '', false], [serial, serial, true]]) {
    const panel = await openBatchPanel(null, prior);
    const {h, byId, dialog, origin, controllers, slot} = panel;
    const toggle = value => {
      const box = byId('wiring-batch-allow-agent');
      box.checked = value;
      box.emit('change');
    };
    toggle(allow);
    const inventory = await unsavedBatch(panel, 'a', true);
    h.wiring.setDegraded(false);
    const list = () => h.take('/api/control-slots', r => r.body.action === 'list');
    list().resolve({...inventory, bindings:bound ? [{origin, ...slot(0, bound)}] : []});
    await drain();
    const choose = byId('wiring-batch-controller');
    choose.value = 'A';
    choose.emit('change');
    const scan = async current => {
      h.take('/api/control-slots', r => r.body.action === 'discover').resolve({
        scan:'fresh', origin, controllers, slots:[slot(0, current)]});
      await drain();
    };
    await scan(bound);
    toggle(!allow);
    const repair = () => byId('wiring-batch-repair-0');
    const submit = () => {
      repair().click();
      return h.take('/api/control-slots', r => r.body.action === 'retry-slot-save');
    };
    const retry = submit();
    assert.deepEqual(retry.body, {action:'retry-slot-save', origin, key:'A/0', serial,
      expected_serial:bound, allow_agent:allow});
    retry.resolve({state:'identity-bound-slot-unsaved', reason:'wiring-changed'});
    await drain();
    assert.equal(repair().disabled, true);
    assert.match(dialog.textContent, /接线或槽位清单已变化/);
    list().resolve({...inventory, revision:'changed', bindings:bound ? [] : [{origin, ...slot(0, serial)}]});
    await drain();
    assert.equal(repair().disabled, true);
    byId('wiring-batch-scan').click();
    await scan(bound ? '' : serial);
    const reviewed = submit();
    assert.deepEqual(reviewed.body, {action:'retry-slot-save', origin, key:'A/0', serial,
      expected_serial:bound ? '' : serial, allow_agent:allow});
    reviewed.resolve({ok:true, state:'saved', revision:'r'.repeat(64)});
    await drain();
    assert.match(dialog.textContent, /槽位接线已保存/);
    assert.equal(repair(), undefined);
    assert.equal(h.requests.filter(r => r.body?.action === 'retry-slot-save').length, 2);
    list().resolve({...inventory, revision:'r'.repeat(64), bindings:[{origin, ...slot(0, serial)}]});
    await drain();
  }
});

test('late batch repair success and failure cannot alter another task or release its pending repair', async () => {
  for (const success of [true, false]) {
    const panel = await openBatchPanel();
    const {h, byId, dialog, origin, controllers, slot} = panel;
    const inventory = await unsavedBatch(panel, 'a');
    const repair = number => {
      byId('wiring-batch-repair-' + number).click();
      return h.take('/api/control-slots', r => r.body.action === 'retry-slot-save');
    };
    const first = repair(0);
    if (success) {
      h.wiring.setDegraded(true);
      h.wiring.setDegraded(false);
      h.take('/api/control-slots', r => r.body.action === 'list').resolve(inventory);
      await drain();
      const choose = byId('wiring-batch-controller');
      choose.value = 'A';
      choose.emit('change');
      h.take('/api/control-slots', r => r.body.action === 'discover').resolve({
        scan:'new', origin, controllers, slots:[slot(0),slot(1)]});
      await drain();
    }
    const fresh = await unsavedBatch(panel, 'b');
    const second = repair(1);
    assert.equal(second.body.serial, 'SN-b1');
    if (success) first.resolve({state:'saved', revision:'old'});
    else first.resolve({error:'stale refusal'}, 409);
    await drain();
    const list = () => h.take('/api/control-slots', r => r.body.action === 'list');
    const outdated = success && list();
    assert.match(dialog.textContent, /正在补存/);
    assert.doesNotMatch(dialog.textContent, /槽位接线已保存|stale refusal/);
    assert.equal(byId('wiring-batch-repair-0').disabled, true);
    assert.equal(byId('wiring-batch-repair-1').disabled, true);
    second.resolve({state:'saved'});
    await drain();
    if (outdated) {
      outdated.resolve({...fresh, revision:'old'});
      await drain();
    }
    list().resolve({...fresh, revision:'authoritative'});
    await drain();
    byId('wiring-batch-scan').click();
    assert.equal(h.take('/api/control-slots', r => r.body.action === 'discover').body.revision, 'authoritative');
    assert.equal(byId('wiring-batch-repair-0').disabled, false);
    assert.equal(byId('wiring-batch-repair-1'), undefined);
  }
});

test('batch panel retries an unsaved slot save and explains disabled slots', async () => {
  const {h, dialog, byId, tick} = await openBatchPanel();
  tick(0);
  tick(1);
  tick(2);
  byId('wiring-batch-start').click();
  const taskId = 'a'.repeat(24);
  h.take('/api/identify-batch').resolve({task:{id:taskId, state:'running', kind:'hardware-enter-download',
    progress:{phase:'committing-batch', done:3, total:3, slot:2}}});
  await drain();
  const result = {
    operation:'identify-batch', controller:'controller-example', allow_agent:true, restore_os:false,
    cleanup_confirmed:true,
    slots:[
      {slot:0, controller:'controller-example', status:'conflict', code:'duplicate-serial-in-batch',
        serial:'SN-EXAMPLE-9'},
      {slot:1, controller:'controller-example', status:'failed', code:'uart-not-wired'},
      {slot:2, controller:'controller-example', status:'bound', serial:'SN-EXAMPLE-2',
        identity:{serial:'SN-EXAMPLE-2', connection_id:'connection-b'},
        port_alias:'PORT_C', usb:{target_id:'target-c', target_generation:'generation-c', endpoint:'2.3', linked:true},
        slot_binding:{state:'identity-bound-slot-unsaved', reason:'revision-conflict'}},
    ],
    summary:{planned:3, probed:2, bound:1, rotated:0, mismatch:0, skipped:0, failed:1, conflict:1, not_run:0},
  };
  h.take('/api/task').resolve({task:{id:taskId, state:'completed', kind:'hardware-enter-download', result}});
  await drain();
  assert.match(dialog.textContent, /序列号冲突，这个槽位没有绑定身份，不能补存/);
  assert.match(dialog.textContent, /识别失败，这个槽位没有绑定身份，不能补存/);
  assert.equal(byId('wiring-batch-repair-0').disabled, true);
  assert.equal(byId('wiring-batch-repair-1').disabled, true);
  assert.equal(byId('wiring-batch-repair-2').disabled, false);

  byId('wiring-batch-repair-2').click();
  const repair = h.take('/api/control-slots', request => request.body.action === 'retry-slot-save');
  assert.deepEqual(repair.body, {action:'retry-slot-save', origin:'https://ha.example.test',
    key:'A/2', serial:'SN-EXAMPLE-2', expected_serial:'', allow_agent:true});
  repair.resolve({ok:true, state:'saved', revision:'r'.repeat(64)});
  await drain();
  h.take('/api/control-slots', request => request.body.action === 'list');
  assert.match(dialog.textContent, /槽位接线已保存/);
  assert.match(dialog.textContent, /已保存/);
  assert.equal(byId('wiring-batch-repair-2'), undefined, 'a saved slot no longer offers the repair');
  assert.equal(byId('wiring-batch-repair-0').disabled, true, 'other slots stay unchanged');
});

test('batch panel reloads the wiring revision after a save and can scan again', async () => {
  const {h, byId, tick} = await openBatchPanel();
  tick(0);
  byId('wiring-batch-start').click();
  const taskId = 'd'.repeat(24);
  h.take('/api/identify-batch').resolve({task:{id:taskId, state:'running', kind:'hardware-enter-download',
    progress:{phase:'saving-batch-slot', done:0, total:1, slot:0}}});
  await drain();
  h.take('/api/task').resolve({task:{id:taskId, state:'completed', kind:'hardware-enter-download',
    result:{operation:'identify-batch', controller:'A', cleanup_confirmed:true,
      slots:[{slot:0, controller:'A', status:'bound', serial:'SN-EXAMPLE-1',
        slot_binding:{state:'saved', revision:'revision-after'}}],
      summary:{planned:1, probed:1, bound:1, rotated:0, mismatch:0, skipped:0, failed:0, conflict:0, not_run:0}}}});
  await drain();
  const origin = 'https://ha.example.test';
  const controllers = [{id:'A', origin, name:'Controller A', area:'Desk', credential_saved:true}];
  const slot = {key:'A/0', name:'Controller A', area:'Desk',
    entities:{'enter-download':'button.board_0_fastboot', reset:'button.board_0_reset'},
    present:true, serial:'SN-EXAMPLE-1', allow_agent:false};
  h.take('/api/control-slots', request => request.body.action === 'list').resolve(
    {revision:'revision-after', connections:[origin], controllers,
      boards:[], bindings:[{origin, key:'A/0', serial:'SN-EXAMPLE-1', allow_agent:false}]});
  await drain();
  assert.equal(byId('wiring-batch-scan').disabled, false, 'the dialog reloaded its wiring revision');
  byId('wiring-batch-scan').click();
  const discover = h.take('/api/control-slots', request => request.body.action === 'discover');
  assert.equal(discover.body.revision, 'revision-after', 'the next scan sends the saved revision');
  discover.resolve({origin, scan:'scan-after', controllers, slots:[slot]});
  await drain();
  tick(0);
  assert.equal(byId('wiring-batch-start').disabled, false, 'the same dialog can start the next batch');
});

test('batch repair writes the Home Assistant origin the batch scanned', async () => {
  const h = harness({wiring:true, confirm:true});
  const oldOrigin = 'http://ha.example.test', origin = 'https://ha.example.test';
  const revision = 'fixture-revision';
  const controllers = [
    {id:'A', origin:oldOrigin, name:'Controller A old', area:'Desk', credential_saved:true},
    {id:'A', origin, name:'Controller A', area:'Desk', credential_saved:true}];
  const slot = (number, serial = '') => ({key:'A/' + number, name:'Controller A', area:'Desk',
    entities:{'enter-download':'button.board_' + number + '_fastboot'}, present:true, serial, allow_agent:false});
  void h.wiring.open();
  h.take('/api/control-slots', request => request.body.action === 'list').resolve(
    {revision, connections:[oldOrigin, origin], controllers, boards:[], bindings:[]});
  await drain();
  const dialog = h.document.body.children.at(-1);
  const all = node => (node.children || []).flatMap(child => [child, ...all(child)]);
  const byId = id => all(dialog).find(node => node.getAttribute?.('id') === id);
  const source = () => all(dialog).find(node => node.tagName === 'input'
    && node.getAttribute('type') === 'url');
  source().value = origin;
  source().emit('change');
  await drain();
  const choose = byId('wiring-batch-controller');
  choose.value = 'A';
  choose.emit('change');
  h.take('/api/control-slots', request => request.body.action === 'discover').resolve(
    {origin, scan:'scan-batch', controllers, slots:[slot(0, 'SN-OLD-1'), slot(1)]});
  await drain();
  const tick = number => {
    const box = byId('wiring-batch-slot-' + number);
    box.checked = true;
    box.emit('change');
  };
  tick(0);
  byId('wiring-batch-start').click();
  const taskId = 'c'.repeat(24);
  h.take('/api/identify-batch').resolve({task:{id:taskId, state:'running', kind:'hardware-enter-download',
    progress:{phase:'binding-batch-slot', done:1, total:1, slot:0}}});
  await drain();
  h.take('/api/task').resolve({task:{id:taskId, state:'completed', kind:'hardware-enter-download',
    result:{operation:'identify-batch', controller:'A', cleanup_confirmed:true,
      slots:[{slot:0, controller:'A', status:'bound', serial:'SN-NEW-1',
        slot_binding:{state:'identity-bound-slot-unsaved', reason:'revision-conflict'}}],
      summary:{planned:1, probed:1, bound:1, rotated:0, mismatch:0, skipped:0, failed:0, conflict:0, not_run:0}}}});
  await drain();
  byId('wiring-batch-repair-0').click();
  const repair = h.take('/api/control-slots', request => request.body.action === 'retry-slot-save');
  assert.equal(repair.body.origin, origin, 'the retry stays on the origin the batch scanned');
  assert.equal(repair.body.key, 'A/0');
});

test('batch panel keeps repair unavailable while the batch runs', async () => {
  const {h, byId, tick} = await openBatchPanel();
  tick(0);
  tick(1);
  byId('wiring-batch-start').click();
  const taskId = 'a'.repeat(24);
  h.take('/api/identify-batch').resolve({task:{id:taskId, state:'running', kind:'hardware-enter-download',
    progress:{phase:'saving-batch-slot', done:0, total:2, slot:1},
    result:{operation:'identify-batch', controller:'controller-example',
      slots:[{slot:0, controller:'controller-example', status:'bound', serial:'SN-EXAMPLE-1',
        slot_binding:{state:'identity-bound-slot-unsaved', reason:'revision-conflict'}}]}}});
  await drain();
  assert.equal(byId('wiring-batch-repair-0').disabled, true,
    'a repair writes the settings revision the running batch compares against');
  byId('wiring-batch-repair-0').click();
  assert.equal(h.requests.filter(request => request.body?.action === 'retry-slot-save').length, 0);
  h.take('/api/task').resolve({task:{id:taskId, state:'completed', kind:'hardware-enter-download',
    result:{operation:'identify-batch', controller:'controller-example', cleanup_confirmed:true,
      slots:[{slot:0, controller:'controller-example', status:'bound', serial:'SN-EXAMPLE-1',
        slot_binding:{state:'identity-bound-slot-unsaved', reason:'revision-conflict'}}],
      summary:{planned:2, probed:1, bound:1, rotated:0, mismatch:0, skipped:0, failed:1, conflict:0, not_run:0}}}});
  await drain();
  assert.equal(byId('wiring-batch-repair-0').disabled, false, 'the repair returns once the batch stopped');
});

test('batch panel keeps the repair button when the retry is refused', async () => {
  const {h, dialog, byId, tick} = await openBatchPanel();
  tick(0);
  byId('wiring-batch-start').click();
  const taskId = 'b'.repeat(24);
  h.take('/api/identify-batch').resolve({task:{id:taskId, state:'running', kind:'hardware-enter-download',
    progress:{phase:'binding-batch-slot', done:1, total:1, slot:0}}});
  await drain();
  h.take('/api/task').resolve({task:{id:taskId, state:'completed', kind:'hardware-enter-download',
    result:{operation:'identify-batch', controller:'controller-example', cleanup_confirmed:true,
      slots:[{slot:0, controller:'controller-example', status:'bound', serial:'SN-EXAMPLE-1',
        port_alias:'PORT_A', slot_binding:{state:'identity-bound-slot-unsaved', reason:'revision-conflict'}}],
      summary:{planned:1, probed:1, bound:1, rotated:0, mismatch:0, skipped:0, failed:0, conflict:0, not_run:0}}}});
  await drain();
  byId('wiring-batch-repair-0').click();
  const repair = h.take('/api/control-slots', request => request.body.action === 'retry-slot-save');
  repair.resolve({ok:true, state:'identity-bound-slot-unsaved', reason:'bound-elsewhere'});
  await drain();
  assert.match(dialog.textContent, /槽位接线仍未保存：这块板已绑定在另一个槽位/);
  assert.equal(byId('wiring-batch-repair-0').disabled, false, 'the user can correct the wiring and retry');
  h.wiring.setDegraded(true);
  assert.equal(byId('wiring-batch-repair-0').disabled, true);
  byId('wiring-batch-repair-0').emit('click');
  assert.equal(h.requests.filter(r => r.body?.action === 'retry-slot-save').length, 1);
});

test('batch panel opens the archived task after the batch ends', async () => {
  const opened = [];
  const {h, byId, tick} = await openBatchPanel(id => opened.push(id));
  tick(0);
  byId('wiring-batch-start').click();
  const taskId = 'c'.repeat(24);
  h.take('/api/identify-batch').resolve({task:{id:taskId, state:'running', kind:'hardware-enter-download',
    progress:{phase:'saving-batch-slot', done:1, total:1, slot:0}}});
  await drain();
  h.take('/api/task').resolve({task:{id:taskId, state:'completed', kind:'hardware-enter-download',
    result:{operation:'identify-batch', controller:'controller-example', cleanup_confirmed:true,
      slots:[{slot:0, status:'bound', serial:'SN-EXAMPLE-1', slot_binding:{state:'saved', revision:'r'.repeat(64)}}],
      summary:{planned:1, probed:1, bound:1, rotated:0, mismatch:0, skipped:0, failed:0, conflict:0, not_run:0}}}});
  await drain();
  byId('wiring-batch-details').click();
  assert.deepEqual(opened, [taskId]);
});

test('batch panel cancels through the task cancel route and shows the ending', async () => {
  const {h, dialog, byId, tick} = await openBatchPanel();
  tick(0);
  byId('wiring-batch-start').click();
  const taskId = 'e'.repeat(24);
  h.take('/api/identify-batch').resolve({task:{id:taskId, state:'running', kind:'hardware-enter-download',
    progress:{phase:'sending-board-control', done:0, total:1, slot:0}}});
  await drain();
  h.wiring.setDegraded(true);
  byId('wiring-batch-cancel').click();
  const cancel = h.take('/api/task-cancel');
  assert.deepEqual(cancel.body, {id:taskId, actor:'web'});
  cancel.resolve({ok:true, task:{id:taskId, state:'running', cancel_requested:true}});
  await drain();
  assert.match(dialog.textContent, /已请求取消/);
  h.take('/api/task').resolve({task:{id:taskId, state:'cancelled', kind:'hardware-enter-download',
    cancel_requested:true, result:{operation:'identify-batch', cleanup_confirmed:true,
      slots:[{slot:0, status:'not-run', code:'bind-not-run'}],
      summary:{planned:1, probed:0, bound:0, rotated:0, mismatch:0, skipped:0, failed:0, conflict:0, not_run:1}}}});
  await drain();
  assert.match(dialog.textContent, /批量识别已取消/);
  assert.match(dialog.textContent, /未运行 1/);
  assert.equal(byId('wiring-batch-cancel'), undefined);
});

test('batch panel explains Go skip, rotation and conflict codes in Chinese', async () => {
  const {h, dialog, byId, tick} = await openBatchPanel();
  tick(0); tick(1); tick(2); tick(3);
  byId('wiring-batch-start').click();
  const taskId = 'a'.repeat(24);
  h.take('/api/identify-batch').resolve({task:{id:taskId, state:'running', kind:'hardware-enter-download',
    progress:{phase:'committing-batch', done:4, total:4, slot:3}}});
  await drain();
  h.take('/api/task').resolve({task:{id:taskId, state:'completed', kind:'hardware-enter-download',
    result:{operation:'identify-batch', controller:'A', cleanup_confirmed:true,
      slots:[
        {slot:0, controller:'A', status:'skipped', code:'resource-held',
          blocked_by:['task', 'lease'], blocking_task_id:'a'.repeat(24)},
        {slot:1, controller:'A', status:'mismatch', code:'rotation-blocked',
          rotation:{blocked_by:['previous-board-online', 'connection-generation']}},
        {slot:2, controller:'A', status:'rotated', serial:'SN-EXAMPLE-2',
          slot_binding:{state:'pending-save'}, restore:{result:'failed', error:'task cancelled'}},
        {slot:3, controller:'A', status:'failed', code:'identity-conflict', blocked_by:['resource']},
      ],
      summary:{planned:4, probed:2, bound:1, rotated:1, mismatch:1, skipped:1, failed:1, conflict:0, not_run:0}}}});
  await drain();
  assert.match(dialog.textContent, /槽位的刷机资源被其他任务占用/);
  assert.match(dialog.textContent, /板卡有运行中的任务、板卡已有输入占用/);
  assert.match(dialog.textContent, /阻塞任务 a{24}/);
  assert.match(dialog.textContent, /换板被拒绝/);
  assert.match(dialog.textContent, /原板卡仍在另一处在线/);
  assert.match(dialog.textContent, /串口连接代次无效/);
  assert.match(dialog.textContent, /已换板并绑定/);
  assert.match(dialog.textContent, /复位失败：任务已取消/);
  assert.match(dialog.textContent, /板载序列号存在身份冲突/);
});

test('rejected batch drops waiting rows and links only the explicit blocking task', async () => {
  const raw = 'station USB enumeration is in use by another identification or flash task';
  const id = 'c'.repeat(24);
  const children = node => (node.children || []).flatMap(child => [child, ...children(child)]);
  for (const blocker of [id, '', 'bad-' + id]) {
    const details = [];
    const {h, dialog, byId, tick} = await openBatchPanel(key => details.push(key));
    const table = () => children(dialog).find(node => node.className === 'wiring-batch-table');
    tick(2);
    byId('wiring-batch-start').click();
    assert.ok(table());
    h.take('/api/identify-batch').resolve({error:raw, code:'input-owned', blocking_task_id:blocker}, 423);
    await drain();
    assert.ok(!table());
    assert.equal(byId('wiring-batch-slot-2').checked, true);
    assert.match(dialog.textContent, /其他任务正在使用 USB，本次批量识别未启动/);
    const original = children(dialog).find(node => node.tagName === 'code' && node.textContent === raw);
    assert.equal(original.getAttribute('data-i18n-ignore'), '');
    assert.ok(!byId('wiring-batch-cancel'));
    if (blocker === id) {
      assert.match(dialog.textContent, new RegExp(id));
      byId('wiring-batch-details').click();
      assert.deepEqual(details, [id]);
    } else {
      assert.doesNotMatch(dialog.textContent, new RegExp(id));
      assert.ok(!byId('wiring-batch-details'));
    }
    byId('wiring-batch-start').click();
    assert.ok(table());
    assert.ok(!byId('wiring-batch-details'));
    assert.ok(!dialog.textContent.includes(raw));
    h.take('/api/identify-batch').resolve({error:'stale scan ' + id}, 409);
    await drain();
    assert.ok(!table());
    assert.ok(!byId('wiring-batch-details'));
    assert.match(dialog.textContent, /stale scan/);
  }
  assert.match(englishI18n().translate('其他任务正在使用 USB，本次批量识别未启动。'), /Batch identification did not start/);
});

test('a delayed resume cannot turn a rejected batch into its blocker', async () => {
  const {h, dialog, byId, tick} = await openBatchPanel();
  const resume = h.take('/api/tasks', r => r.url.includes('offset=0'));
  const task = {id:'b'.repeat(24), kind:'hardware-enter-download', state:'running',
    flash:{identify_batch:{controller:'A', slots:[{slot:0}]}},
    result:{operation:'identify-batch', controller:'A', slots:[probeReceipt(0, 'unknown')]}};
  tick(2);
  byId('wiring-batch-start').click();
  h.take('/api/identify-batch').resolve({error:'busy', blocking_task_id:task.id}, 423);
  await drain();
  resume.resolve({tasks:[task]});
  await drain();
  assert.match(dialog.textContent, /busy/);
  assert.ok(!byId('wiring-batch-cancel'));
  assert.ok(!h.requests.some(r => r.url.startsWith('/api/task?id=' + task.id)));
  tick(1);
  assert.ok(!dialog.textContent.includes(task.id));
});

test('batch panel explains a station without the batch route', async () => {
  const {h, dialog, byId, tick} = await openBatchPanel();
  tick(0);
  byId('wiring-batch-start').click();
  h.take('/api/identify-batch').resolve({error:'not found'}, 404);
  await drain();
  assert.match(dialog.textContent, /当前工位不支持批量识别，请更新 DeckLab/);
  assert.doesNotMatch(dialog.textContent, /not found/);
  assert.equal(byId('wiring-batch-start').disabled, false, 'the same selection can be retried after an upgrade');
});

test('batch panel keeps the summary and cleanup warning visible after a failure', async () => {
  const {h, dialog, byId, tick} = await openBatchPanel();
  tick(0);
  tick(1);
  byId('wiring-batch-start').click();
  const taskId = 'f'.repeat(24);
  h.take('/api/identify-batch').resolve({task:{id:taskId, state:'running', kind:'hardware-enter-download',
    progress:{phase:'sending-board-control', done:0, total:2, slot:0}}});
  await drain();
  h.take('/api/task').resolve({task:{id:taskId, state:'failed', kind:'hardware-enter-download',
    error:'board control outcome unknown; inspect the original task and board before another action',
    result:{operation:'identify-batch', controller:'controller-example', cleanup_confirmed:false,
      slots:[{slot:0, controller:'controller-example', status:'failed', code:'controller-offline'}],
      summary:{planned:2, probed:0, bound:0, rotated:0, mismatch:0, skipped:0, failed:1, conflict:0, not_run:1}}}});
  await drain();
  assert.match(dialog.textContent, /控制结果未确认/);
  assert.match(dialog.textContent, /批量识别已停止/);
  assert.match(dialog.textContent, /计划 2 个槽位/);
  assert.match(dialog.textContent, /未运行 1/);
  assert.match(dialog.textContent, /占用还没有确认释放/);
});

test('batch panel only calls routes that exist in the station contract snapshot', async () => {
  const contract = JSON.parse(fs.readFileSync(path.join(__dirname, 'contracts', 'station-contract.json'), 'utf8'));
  const source = fs.readFileSync(path.join(__dirname, '..', 'frontend', 'src', 'browser-modules',
    'control-slots', 'batch.ts'), 'utf8');
  const literal = [...source.matchAll(/['"](\/api\/[A-Za-z0-9_\/-]+)['"]/g)].map(match => match[1]);
  assert.ok(literal.includes('/api/identify-batch'));
  assert.ok(literal.includes('/api/task-cancel'));
  for (const route of new Set([...literal, '/api/task'])) {
    assert.ok(contract.api_routes.includes(route), 'batch panel route missing from contract: ' + route);
  }
  const {h, byId, tick} = await openBatchPanel();
  tick(0);
  byId('wiring-batch-start').click();
  h.take('/api/identify-batch').resolve({task:{id:'f'.repeat(24), state:'completed', kind:'hardware-enter-download',
    result:{operation:'identify-batch', cleanup_confirmed:true, slots:[],
      summary:{planned:1, probed:0, bound:0, rotated:0, mismatch:0, skipped:0, failed:0, conflict:0, not_run:1}}}});
  await drain();
  for (const request of h.requests) {
    const route = request.url.split('?')[0];
    if (route.startsWith('/api/')) {
      assert.ok(contract.api_routes.includes(route), 'batch panel called a route missing from the contract: ' + route);
    }
  }
});

const httpStation = assigned => ({origin:'http://127.0.0.1:8898', protocol:'http:', assign:url => assigned.push(url)});

async function firstBoardGuide({devices = [], launch = '', assigned = [], history, flashCapture = false} = {}) {
  const search = launch && '?setup=' + launch;
  const h = harness({flashCapture, location:{...httpStation(assigned), search, href:'http://127.0.0.1:8898/' + search}, history});
  const poll = async (rows, status=200, degraded=false) => {
    h.intervals.find(item => item.delay === 3000).fn();
    h.take('/api/devices').resolve({devices:rows, registry_degraded:degraded}, status);
    await drain();
  };
  h.take('/api/devices').resolve({devices});
  await drain();
  assert.ok(!h.findId(h.get('wiring-entry'), 'b-first-board'));
  h.take('/api/access').resolve({board_recovery_authorized:true});
  await drain();
  if (!launch) h.findId(h.get('wiring-entry'), 'b-first-board').click();
  await drain();
  const dialog = h.document.body.children.at(-1);
  const children = el => [el, ...(el.children || []).flatMap(children)];
  const buttons = text => children(dialog).filter(node => node.tagName === 'button' && node.textContent === text);
  const consoles = () => buttons('打开串口');
  const access = h.take('/api/access');
  const fleet = h.take('/api/fleet-node');
  return {h, dialog, poll, buttons, consoles, access, fleet};
}

test('quick start watches actual UARTs without waiting for a rack or issuing board input', async () => {
  const {h, dialog, poll, buttons, consoles, access, fleet} = await firstBoardGuide();
  assert.match(dialog.textContent, /先看串口日志.*未检测到日志串口/);
  assert.ok(dialog.textContent.includes('macOS 上检查 /dev/cu.*'));
  assert.ok(dialog.textContent.includes('macOS 终端"$HOME/Applications/DeckLab Station/decklab" demo --port 0'));
  assert.ok(dialog.textContent.includes('前台预览时，也可在该预览的目录运行 ./decklab demo --port 0'));
  assert.match(dialog.textContent, /还没接板.*decklab-demo --port 0.*\\decklab\.exe demo --port 0.*demo-k[13]/);
  assert.equal(consoles().length, 0);
  access.resolve({https_center_managed:false, setup_https_state:'disabled'});
  fleet.resolve({self_enrollment:false, enrolled:false});
  await drain();
  assert.match(dialog.textContent, /远程访问（可选）.*本机可以直接使用/);
  assert.doesNotMatch(dialog.textContent, /等待登记|正在申请/);
  assert.ok(!h.timer(4000), 'standalone setup should not poll for a certificate forever');
  const uart = {key:'port',dev:'COM9',alive:true,state:'pending',connection_id:'uart-1',last_rx:1,capture_started:12,
    label:'old-alias',recent_output:[{text:'sample-output'}]};
  const board = {key:'board',dev:'/dev/ttyUSB1',alive:true,serial:'example-board',label:'Demo',connection_id:'uart-2',capture_started:9,last_rx:15};
  await poll([uart, board, {...uart, key:'controller', dev:'COM2', controller:{provider:'example'}},
    {key:'old',dev:'COM4',alive:false,last_dev:'COM4'}, {key:'net',alive:true,label:'No-UART'}]);
  assert.equal(consoles().length, 2);
  assert.match(dialog.textContent, /COM9新接入待识别等待串口输出.*ttyUSB1新接入.*example-board.*已收到串口输出/);
  assert.doesNotMatch(dialog.textContent, /COM2|COM4|No-UART|sample-output|old-alias/);
  const stale = consoles()[0];
  await poll([{...uart,connection_id:'uart-3',serial:'replacement',state:'online',label:'Replacement'}]);
  stale.click();
  await drain();
  assert.equal(dialog.open, true);
  assert.equal(h.terminals.length, 0);
  await poll([{...uart,alive:false,serial_conflict:{kind:'access_denied'}},{...board,capture_paused:true}]);
  assert.match(dialog.textContent, /串口访问被拒绝.*采集已暂停/);
  assert.equal(consoles().length, 0);
  const failed = {...uart,dev:'/dev/cu.usbserial-A',alive:false,fail_count:1};
  await poll([failed]);
  assert.match(dialog.textContent, /串口打开失败.*驱动.*自动重试/);
  assert.equal(consoles().length, 0);
  await poll([{...failed,serial_conflict:{kind:'access_denied'}}]);
  assert.match(dialog.textContent, /串口访问被拒绝.*Mac.*权限.*自动重试/);
  assert.doesNotMatch(dialog.textContent, /串口打开失败/);
  assert.equal(consoles().length, 0);
  await poll([{...failed,alive:true,fail_count:0,connection_id:'recovered'}]);
  assert.equal(consoles().length, 1);
  assert.doesNotMatch(dialog.textContent, /串口访问被拒绝|串口打开失败/);
  await poll([board]);
  const expired = consoles()[0];
  const timeout = [...h.timers].find(([,t]) => t.delay > 8000 && t.delay <= 9000);
  h.fire(timeout[0]);
  assert.match(dialog.textContent,/设备列表已过期/);
  expired.click();
  assert.equal(dialog.open, true);
  buttons('刷新设备列表')[0].click();
  h.take('/api/devices').resolve({devices:[board]});
  await drain();
  assert.equal(consoles().length, 1);
  await poll([],503);
  assert.equal(consoles().length, 0);
  await poll([board],200,true);
  assert.equal(consoles().length, 0);
  await poll([board]);
  assert.doesNotMatch(dialog.textContent, /新接入/, 'reconnecting must reset the baseline');
  await poll([{...board,connection_id:'new-id'}, uart]);
  assert.match(dialog.textContent, /只看新接入的串口.*ttyUSB1Demo.*COM9新接入/);
  assert.doesNotMatch(dialog.textContent, /decklab-demo|demo-k[13]/);
  await poll([board]);
  assert.doesNotMatch(dialog.textContent, /新接入/);
  assert.equal(h.sends().length, 0);
  consoles()[0].click();
  await drain();
  assert.equal(dialog.open, false);
  assert.ok(h.take('/api/session').url.includes('key=board'));
  assert.equal(h.sends().length, 0);
  assert.ok(h.requests.every(r => r.url !== '/api/control-slots' || r.body?.action === 'list'));
  dialog.emit('close');
  assert.ok(![...h.timers].some(([,t]) => t.delay > 8000 && t.delay <= 9000));
});

test('quick start can reopen before the previous close event and still receive a new UART', async () => {
  const {h, dialog, poll, access, fleet} = await firstBoardGuide();
  const start = h.findId(h.get('wiring-entry'), 'b-first-board');
  dialog.close();
  start.click();
  const next = h.document.body.children.at(-1);
  assert.ok(next !== dialog && next.open);
  assert.equal(dialog.parentNode, null);
  dialog.emit('close');
  access.resolve({});
  fleet.resolve({enrolled:false});
  start.click();
  assert.equal(h.document.body.children.at(-1), next, 'a delayed close must not allow duplicate dialogs');
  await poll([{key:'fixture', dev:'COM8', connection_id:'new', alive:true, state:'pending'}]);
  assert.match(next.textContent, /COM8.*打开串口/);
  assert.equal(h.sends().length, 0);
});

test('an incomplete controller list does not hide a UART or expose an internal exception', async () => {
  const {h, dialog, consoles} = await firstBoardGuide({devices:[
    {key:'uart',dev:'COM5',connection_id:'v1',alive:true}]});
  h.take('/api/control-slots', req => 'serial' in req.body).resolve({
    controllers:[], boards:[], bindings:[], serial_controllers:[], serial_bindings:[]});
  await drain();
  assert.match(dialog.textContent, /工位接线信息不完整/);
  assert.doesNotMatch(dialog.textContent, /undefined|TypeError|Cannot read/);
  assert.equal(consoles().length, 1);
  consoles()[0].click();
  await drain();
  assert.ok(h.take('/api/session').url.includes('key=uart'));
});

test('setup opens USB-only flashing without a UART and ignores stale callbacks', async () => {
  const {h, dialog, poll, buttons} = await firstBoardGuide({flashCapture:true});
  assert.equal(h.flashCalls.length, 0);
  const stale = buttons('仅接 USB 刷机')[0];
  assert.ok(stale && !stale.disabled);
  await poll([], 200, true);
  assert.equal(buttons('仅接 USB 刷机').length, 0);
  stale.click();
  await drain();
  assert.equal(h.flashCalls.length, 0);
  await poll([]);
  buttons('仅接 USB 刷机')[0].click();
  await drain();
  assert.ok(!dialog.open);
  assert.deepEqual(h.flashCalls, [[null, null, 'usb', 'normal']]);
  stale.click();
  await drain();
  assert.equal(h.flashCalls.length, 1);
  assert.equal(h.terminals.length, 0);
});

test('a healthy empty directory rechecks unavailable collector capabilities before offering USB-only flashing', async () => {
  const {h, dialog, poll, buttons} = await firstBoardGuide({flashCapture:true});
  const accessReads = () => h.requests.filter(r => r.url === '/api/access').length;
  const old = h.get('b-usb-direct-flash');
  h.document.visibilityState = 'visible';
  h.intervals.find(item => item.delay === 20000).fn();
  h.take('/api/access').resolve({board_recovery_authorized:true, flashing_enabled:false, collector_capabilities_pending:true});
  await drain();
  const before = accessReads();
  old.click();
  await poll([], 503);
  await poll([], 200, true);
  assert.equal(accessReads(), before);
  await poll([]);
  assert.equal(buttons('仅接 USB 刷机').length, 0);
  assert.match(dialog.textContent, /正在确认 USB 刷机功能/);
  assert.match(h.get('directory-flash-actions').textContent, /正在确认 USB 刷机功能/);
  assert.equal(accessReads(), before + 1, 'a recovered device list should recheck access without waiting for the 20 s poll');
  h.take('/api/access').resolve({board_recovery_authorized:true, flashing_enabled:true});
  await drain();
  assert.match(h.get('directory-flash-actions').textContent, /仅接 USB 刷机/);
  assert.ok(dialog.open);
  assert.equal(h.flashImports.length, 0);
  buttons('仅接 USB 刷机')[0].click();
  await drain();
  assert.deepEqual(h.flashCalls, [[null, null, 'usb', 'normal']]);
});

test('an unavailable collector gets one access retry per outage without reopening a closed guide', async () => {
  const {h, dialog, poll} = await firstBoardGuide({flashCapture:true});
  const accessReads = () => h.requests.filter(r => r.url === '/api/access').length;
  const refresh = h.intervals.find(item => item.delay === 20000).fn;
  const unavailable = {board_recovery_authorized:true, flashing_enabled:false, collector_capabilities_pending:true};
  h.document.visibilityState = 'visible';
  refresh();
  h.take('/api/access').resolve(unavailable);
  await drain();
  const before = accessReads();
  await poll([]);
  const retry = h.take('/api/access');
  dialog.close();
  dialog.emit('close');
  await poll([]);
  assert.equal(accessReads(), before + 1);
  retry.resolve(unavailable);
  await drain();
  await poll([]);
  await poll([]);
  assert.equal(accessReads(), before + 1);
  refresh();
  h.take('/api/access').resolve({board_recovery_authorized:true, flashing_enabled:true});
  await drain();
  assert.equal(dialog.open, false);
  assert.equal(h.flashImports.length, 0);
  assert.match(h.get('directory-flash-actions').textContent, /仅接 USB 刷机/);
  refresh();
  h.take('/api/access').resolve(unavailable);
  await drain();
  await poll([]);
  h.take('/api/access').resolve({board_recovery_authorized:false, flashing_enabled:false});
  await drain();
  await poll([]);
  assert.equal(accessReads(), before + 4);
  assert.equal(h.get('directory-flash-actions').textContent, '');
  assert.equal(h.get('wiring-entry').textContent, '');
  assert.equal(h.requests.some(r => r.url === '/api/task-start'), false);
});

test('a serial-only workstation removes flash shortcuts and ignores stale buttons without losing the UART', async () => {
  const {h, dialog, poll, consoles, buttons} = await firstBoardGuide({flashCapture:true});
  const guide = buttons('仅接 USB 刷机')[0], directory = h.get('b-usb-direct-flash');
  h.document.visibilityState = 'visible';
  h.intervals.find(item => item.delay === 20000).fn();
  h.take('/api/access').resolve({board_recovery_authorized:true, flashing_enabled:false});
  await drain();
  assert.equal(buttons('仅接 USB 刷机').length, 0);
  assert.equal(h.get('directory-flash-actions').textContent, '');
  assert.equal(h.get('board-flash-actions').textContent, '');
  guide.click();
  directory.click();
  await drain();
  assert.equal(h.flashImports.length, 0);
  assert.ok(dialog.open);
  const before = h.requests.filter(r => r.url === '/api/access').length;
  await poll([{key:'uart',dev:'/dev/cu.usbserial-1',alive:true,connection_id:'live',state:'pending'}]);
  assert.equal(h.requests.filter(r => r.url === '/api/access').length, before);
  assert.equal(buttons('仅接 USB 刷机').length, 0);
  assert.match(dialog.textContent, /cu\.usbserial-1/);
  consoles()[0].click();
  await drain();
  assert.ok(h.take('/api/session').url.includes('key=uart'));
});

test('losing owner access removes the first-board list and revokes its callbacks', async () => {
  const {h, dialog, consoles, buttons} = await firstBoardGuide({flashCapture:true, devices:[
    {key:'uart',dev:'COM7',connection_id:'v1',alive:true,management_mode:'port',port_alias:'Debug'}]});
  assert.match(dialog.textContent, /COM7Debug接口模式/);
  const old = consoles()[0], oldUSB = buttons('仅接 USB 刷机')[0];
  h.document.visibilityState = 'visible';
  h.intervals.find(item => item.delay === 20000).fn();
  h.take('/api/access').resolve({board_recovery_authorized:false});
  await drain();
  assert.doesNotMatch(dialog.textContent, /COM7/);
  assert.equal(h.get('wiring-entry').textContent, '');
  old.click();
  oldUSB.click();
  await drain();
  assert.equal(h.flashCalls.length, 0);
  assert.equal(h.terminals.length, 0);
});

test('a post-HTTPS landing and local setup both show the first UART, a late probe cannot redirect a terminal', async () => {
  for (const launch of ['workstation','wiring']) {
    const assigned = [], rewrites = [];
    const {h, dialog, consoles, access, fleet} = await firstBoardGuide({launch, assigned,
      history:{replaceState:(_, __, url) => rewrites.push(url.search)},
      devices:[{key:'uart',dev:'COM6',connection_id:'v1',alive:true}]});
    assert.match(dialog.textContent,/先看串口日志.*COM6/);
    const origin = 'https://workbench.example.test:8443';
    access.resolve({managed_https_origins:[origin]});
    fleet.resolve({enrolled:true, certificate_status:'active',name:'workbench'});
    await drain();
    const probe = launch === 'workstation' ? h.take(origin + '/healthz') : undefined;
    consoles()[0].click();
    probe?.resolve({ok:true});
    await drain();
    assert.equal(dialog.open, false);
    assert.deepEqual(rewrites, ['']);
    assert.deepEqual(assigned, []);
    assert.ok(h.take('/api/session').url.includes('key=uart'));
  }
});

test('setup waits for the HTTPS listener independently of center renewal and then rechecks the origin', async () => {
  for (const state of ['failed', 'active']) {
    const assigned = [];
    const h = harness({wiring:true, location:httpStation(assigned)});
    const origin = 'https://station.example.test:8443';
    const refresh = pending => {
      h.requests.filter(item => item.url === '/api/access').forEach(item => item.resolve({
        setup_https_state:pending ? state : 'active', https_local_only:pending,
        https_pending_listeners:pending ? 1 : undefined, managed_https_origins:pending ? [] : [origin],
      }));
      h.take('/api/fleet-node').resolve({enrolled:true, certificate_status:'active', name:'station'});
    };
    void h.wiring.openGuide(undefined, 'access', true);
    refresh(true);
    h.take('/api/control-slots').resolve({revision:'revision-0', connections:[], controllers:[], bindings:[], boards:[],
      serial_bindings:[], serial_controllers:[], pending_uarts:[]});
    await drain();
    const dialog = h.document.body.children.at(-1);
    assert.match(dialog.textContent, /等待监听.*监听地址或端口暂不可用.*自动重试/);
    assert.doesNotMatch(dialog.textContent, /启动失败|请重启|正在申请 HTTPS/);
    assert.equal(h.requests.some(item => item.url.startsWith(origin)), false);
    h.fire(h.timer(4000)[0]);
    refresh(false);
    await drain();
    const probe = h.take(origin + '/healthz');
    assert.equal(probe.options.credentials, 'omit');
    probe.resolve({ok:true});
    await drain();
    assert.deepEqual(assigned, []);
    chooseWorkstationHTTPS(dialog);
    assert.deepEqual(assigned, [origin + '/?setup=wiring']);
  }
});

test('the initialization guide stays local when a retained certificate has no LAN listener', async () => {
  const assigned = [];
  const h = harness({wiring:true, location:httpStation(assigned)});
  const origin = 'https://pico.stations.example.test:8443';
  void h.wiring.openGuide(undefined, 'access', true);
  h.requests.filter(item => item.url === '/api/access').forEach(item => item.resolve({
    public_origin:origin, managed_https_origins:[origin], https_local_only:true,
  }));
  h.take('/api/fleet-node').resolve({enrolled:true, self_enrolled:true, name:'pico', revision:3,
    certificate_status:'registration-refused'});
  h.take('/api/control-slots').resolve({revision:'revision-0', connections:[], controllers:[], bindings:[], boards:[],
    serial_bindings:[], serial_controllers:[], pending_uarts:[]});
  await drain();
  const dialog = h.document.body.children.at(-1);
  assert.match(dialog.textContent, /仅限本机访问.*重启 DeckLab/);
  assert.match(dialog.textContent, /中心已拒绝此工位的证书申请/);
  assert.doesNotMatch(dialog.textContent, /正在申请 HTTPS|打开工位 HTTPS/);
  assert.equal(h.requests.some(item => item.url.startsWith(origin)), false);
  assert.equal(h.timer(4000), undefined);
  assert.deepEqual(assigned, []);
});

function chooseWorkstationHTTPS(dialog) {
  const children = node => (node.children || []).flatMap(child => [child, ...children(child)]);
  children(dialog).find(node => node.tagName === 'button' && node.textContent.startsWith('切换到工位 HTTPS')).click();
}

test('the initialization guide offers HTTPS and waits for the user to click', async () => {
  const assigned = [];
  const h = harness({wiring:true, location:httpStation(assigned)});
  const origin = 'https://pico.stations.example.test:8443';
  const inventory = {revision:'revision-0', connections:[], controllers:[], bindings:[], boards:[], serial_bindings:[],
    serial_controllers:[], pending_uarts:[]};
  const certificate = () => {
    h.requests.filter(item => item.url === '/api/access').forEach(item => item.resolve({public_origin:origin, managed_https_origins:[origin]}));
    h.take('/api/fleet-node').resolve({enrolled:true, self_enrolled:true, name:'pico', revision:3});
  };
  const probe = () => h.requests.filter(item => item.url === origin + '/healthz').at(-1);
  void h.wiring.openGuide(undefined, 'access', true);
  certificate();
  h.take('/api/control-slots').resolve(inventory);
  await drain();
  const dialog = h.document.body.children.at(-1);
  assert.match(dialog.textContent, /正在确认这个浏览器能打开工位 HTTPS/);
  assert.deepEqual([probe().options.mode, probe().options.credentials], ['no-cors', 'omit']);
  probe().reject(new TypeError('untrusted certificate'));
  await drain();
  assert.deepEqual(assigned, []);
  assert.match(dialog.textContent, /暂时打不开工位 HTTPS.*可以先在本机接线/);
  h.fire(h.timer(4000)[0]);
  certificate();
  await drain();
  probe().resolve({ok:true});
  await drain();
  assert.deepEqual(assigned, []);
  chooseWorkstationHTTPS(dialog);
  assert.deepEqual(assigned, [origin + '/?setup=wiring']);
  assert.match(dialog.textContent, /正在转到工位 HTTPS/);
  assert.equal(h.timer(4000), undefined);
});

test('first setup waits for DNS before trying the signed IP without trusting arbitrary addresses or losing wiring', async () => {
  const name = 'https://pico.stations.example.test:8443', ip = 'https://192.0.2.17:8443';
  for (const outcome of ['ip', 'untrusted', 'wiring', 'closed', 'name', 'delayed', 'manual']) {
    const manual = outcome === 'manual';
    const assigned = [];
    const h = harness({wiring:true, location:httpStation(assigned)});
    void h.wiring.openGuide(undefined, 'access', true);
    h.take('/api/control-slots').resolve({revision:'revision-0', connections:[], controllers:[], bindings:[], boards:[],
      serial_bindings:[], serial_controllers:[], pending_uarts:[]});
    const refresh = async () => {
      h.requests.filter(item => item.url === '/api/access').forEach(item => item.resolve({
        public_origin:manual ? ip : name,
        managed_https_origins:['invalid', 'http://192.0.2.17', 'https://user@example.test', ip + '/path', ip, name, ip],
        lan_hosts:['192.0.2.18'],
      }));
      h.take('/api/fleet-node').resolve({enrolled:true, self_enrolled:!manual, name:'pico'});
      await drain();
    };
    await refresh();
    const dialog = h.document.body.children.at(-1);
    const ready = manual || outcome === 'name' || outcome === 'delayed';
    const attempts = outcome === 'delayed' ? 17 : ready ? 1 : 19;
    for (let n = 1; n <= attempts; n++) {
      const probe = h.take(name + '/healthz');
      if (ready && n === attempts) probe.resolve({});
      else probe.reject(new TypeError('no DNS'));
      await drain();
      if (n < attempts) {
        assert.deepEqual(assigned, []);
        assert.match(dialog.textContent, /等待工位域名生效/);
        assert.ok(!h.requests.some(item => item.url === ip + '/healthz'));
        h.fire(h.timer(4000)[0]);
        await refresh();
      }
    }
    if (!ready) {
      const fallback = h.take(ip + '/healthz');
      assert.equal(fallback.options.credentials, 'omit');
      assert.equal(fallback.options.referrerPolicy, 'no-referrer');
      assert.equal(fallback.options.mode, 'no-cors');
      assert.equal(fallback.options.redirect ?? 'follow', 'follow');
      if (outcome === 'closed') dialog.close();
      if (outcome === 'wiring') {
        const children = node => (node.children || []).flatMap(child => [child, ...children(child)]);
        children(dialog).find(node => node.tagName === 'button' && node.textContent === '工位全景').click();
      }
      if (outcome === 'untrusted') fallback.reject(new TypeError('untrusted'));
      else fallback.resolve({});
      await drain();
    }
    assert.deepEqual(h.requests.filter(item => item.url.endsWith('/healthz')).map(item => item.url),
      [...Array(attempts).fill(name + '/healthz'), ...(ready ? [] : [ip + '/healthz'])]);
    assert.deepEqual(assigned, []);
    if (ready || outcome === 'ip') chooseWorkstationHTTPS(dialog);
    assert.deepEqual(assigned, ready ? [name + '/?setup=wiring'] : outcome === 'ip' ? [ip + '/?setup=wiring'] : []);
    if (outcome === 'untrusted') assert.match(dialog.textContent, /HTTPS 证书已签发.*暂时打不开工位 HTTPS.*根证书/);
  }
});

test('a guide opened from settings stays on its page when HTTPS is ready', async () => {
  const assigned = [], origin = 'https://pico.stations.example.test:8443';
  const h = harness({wiring:true, location:httpStation(assigned)});
  void h.wiring.openGuide();
  h.requests.filter(item => item.url === '/api/access').forEach(item => item.resolve({managed_https_origins:[origin]}));
  h.take('/api/fleet-node').resolve({enrolled:true, name:'pico'});
  h.take('/api/control-slots').resolve({revision:'revision-0', connections:[], controllers:[], bindings:[], boards:[],
    serial_bindings:[], serial_controllers:[], pending_uarts:[]});
  await drain();
  assert.equal(h.requests.some(item => item.url.startsWith(origin)), false);
  assert.deepEqual(assigned, []);
  assert.match(h.document.body.children.at(-1).textContent, /打开工位 HTTPS.*中心签发的证书已加载/);
});

test('the first-run guide stays once the user moves on to wiring', async () => {
  const assigned = [], origin = 'https://pico.stations.example.test:8443';
  const h = harness({wiring:true, location:httpStation(assigned)});
  void h.wiring.openGuide(undefined, 'access', true);
  h.take('/api/control-slots').resolve({revision:'revision-0', connections:[], controllers:[], bindings:[], boards:[],
    serial_bindings:[], serial_controllers:[], pending_uarts:[]});
  await drain();
  const dialog = h.document.body.children.at(-1);
  const children = node => (node.children || []).flatMap(child => [child, ...children(child)]);
  const button = label => children(dialog).find(node => node.tagName === 'button' && node.textContent === label);
  button('工位全景').click();
  button('工位访问').click();
  for (const item of h.requests.filter(item => item.url === '/api/access' && !item.taken)) {
    item.taken = true;
    item.resolve({managed_https_origins:[origin]});
  }
  for (const item of h.requests.filter(item => item.url === '/api/fleet-node' && !item.taken)) {
    item.taken = true;
    item.resolve({enrolled:true, name:'pico'});
  }
  await drain();
  assert.equal(h.requests.some(item => item.url.startsWith(origin)), false);
  assert.deepEqual(assigned, []);
});

test('the initialization guide keeps a wiring session on its page', async () => {
  const assigned = [], origin = 'https://pico.stations.example.test:8443';
  const h = harness({wiring:true, location:httpStation(assigned)});
  void h.wiring.openGuide(undefined, 'wiring');
  h.requests.filter(item => item.url === '/api/access').forEach(item => item.resolve({managed_https_origins:[origin]}));
  h.take('/api/fleet-node').resolve({enrolled:true, name:'pico'});
  h.take('/api/control-slots').resolve({revision:'revision-0', connections:[], controllers:[], bindings:[], boards:[],
    serial_bindings:[], serial_controllers:[], pending_uarts:[]});
  await drain();
  assert.equal(h.requests.some(item => item.url.startsWith(origin)), false);
  assert.deepEqual(assigned, []);
  assert.match(h.document.body.children.at(-1).textContent, /U4-F 四层工位/);
});

test('a renamed station does not move to the origin its rename retires', async () => {
  const assigned = [], origin = name => `https://${name}.stations.example.test:8443`;
  const h = harness({wiring:true, location:httpStation(assigned)});
  const access = name => {
    h.requests.filter(item => item.url === '/api/access').forEach(item => item.resolve({managed_https_origins:[origin(name)]}));
  };
  const fleet = (name, revision) => h.take('/api/fleet-node', item => !item.body)
    .resolve({enrolled:true, self_enrolled:true, name, revision});
  void h.wiring.openGuide(undefined, 'access', true);
  access('pico');
  fleet('pico', 3);
  h.take('/api/control-slots').resolve({revision:'revision-0', connections:[], controllers:[], bindings:[], boards:[],
    serial_bindings:[], serial_controllers:[], pending_uarts:[]});
  await drain();
  h.take(origin('pico') + '/healthz').reject(new TypeError('unresolved'));
  await drain();
  const dialog = h.document.body.children.at(-1);
  const children = node => (node.children || []).flatMap(child => [child, ...children(child)]);
  children(dialog).find(node => node.tagName === 'button' && node.textContent === '修改名称').click();
  const input = children(dialog).find(node => node.tagName === 'input');
  input.value = 'bench';
  input.emit('input');
  children(dialog).find(node => node.tagName === 'form').emit('submit', {type:'submit', preventDefault() {}});
  h.take('/api/fleet-node', item => item.body?.action === 'rename')
    .resolve({enrolled:true, self_enrolled:true, name:'bench', revision:4});
  await drain();
  access('pico');
  fleet('bench', 4);
  await drain();
  assert.equal(h.requests.some(item => item.url === origin('pico') + '/healthz' && !item.taken), false);
  h.fire(h.timer(4000)[0]);
  access('bench');
  fleet('bench', 4);
  await drain();
  h.take(origin('bench') + '/healthz').resolve({ok:true});
  await drain();
  assert.deepEqual(assigned, []);
  chooseWorkstationHTTPS(dialog);
  assert.deepEqual(assigned, [origin('bench') + '/?setup=wiring']);
});

test('renaming from the retiring domain stops polling it and offers only its signed IP', async () => {
  for (const lost of [false, true]) {
    const assigned = [], origin = 'https://desk.example.test:8443', ip = 'https://192.0.2.7:8443';
    const h = harness({wiring:true, location:{origin, protocol:'https:', assign:url => assigned.push(url)}});
    void h.wiring.openGuide(undefined, 'access');
    h.requests.filter(item => item.url === '/api/access').forEach(item => item.resolve({
      managed_https_origins:[origin, 'https://alias.example.test', 'https://192.0.2.3/other', ip]}));
    h.take('/api/fleet-node').resolve({enrolled:true, self_enrolled:true, name:'desk', revision:3});
    h.take('/api/control-slots').resolve({revision:'revision-0', connections:[], controllers:[], bindings:[], boards:[],
      serial_bindings:[], serial_controllers:[], pending_uarts:[]});
    await drain();
    const dialog = h.document.body.children.at(-1);
    const children = node => (node.children || []).flatMap(child => [child, ...children(child)]);
    children(dialog).find(node => node.tagName === 'button' && node.textContent === '修改名称').click();
    const input = children(dialog).find(node => node.tagName === 'input');
    input.value = 'bench';
    input.emit('input');
    children(dialog).find(node => node.tagName === 'form').emit('submit', {type:'submit', preventDefault() {}});
    const rename = h.take('/api/fleet-node', item => item.body?.action === 'rename');
    const pending = h.requests.length;
    if (lost) rename.reject(new TypeError('network'));
    else rename.resolve({name:'bench', revision:4, station_origin_retired:true});
    await drain();
    assert.match(dialog.textContent, lost ? /更名结果未确认/ : /工位名称已修改，原域名已停用/);
    assert.deepEqual(children(dialog).filter(node => node.tagName === 'a').map(node => node.textContent), [ip]);
    assert.equal(h.requests.length, pending);
    assert.deepEqual(assigned, []);
  }
});

test('the wiring guide covers a board connected by its console alone', async () => {
  const h = harness({wiring:true});
  void h.wiring.openGuide(undefined, 'wiring');
  h.requests.filter(item => item.url === '/api/access').forEach(item => item.resolve({managed_https_origins:[]}));
  h.take('/api/fleet-node').resolve({enrolled:false});
  const inventory = ports => ({revision:'revision-0', connections:[], controllers:[], bindings:[], boards:[],
    serial_bindings:[], serial_controllers:[], pending_uarts:ports.map(port => ({key:port, connection_id:'uart-' + port, port}))});
  h.take('/api/control-slots').resolve(inventory([]));
  await drain();
  const dialog = h.document.body.children.at(-1);
  const children = node => (node.children || []).flatMap(child => [child, ...children(child)]);
  const field = id => children(dialog).find(node => node.getAttribute?.('id') === id);
  const button = label => children(dialog).find(node => node.tagName === 'button' && node.textContent === label);
  // A station without a controller needs only placement and console wiring.
  button('直接放板接线').click();
  assert.equal(field('wiring-diagram-slot').value, 'serial');
  assert.match(field('wiring-slot-guide').textContent, /只看日志选「只接日志串口」/);
  assert.doesNotMatch(field('wiring-slot-guide').textContent, /手动修改/);
  assert.match(dialog.textContent, /通用托盘.*四脚对准外圈杯座.*仅供静置试装/);
  assert.doesNotMatch(dialog.textContent, /控制线依次接/);
  button('接日志串口').click();
  assert.equal(button('接控制线'), undefined);
  assert.match(dialog.textContent, /USB 转串口线 · 只接三根.*板端 TX → 转串口 RX.*电源线不接.*单独绝缘/);
  assert.doesNotMatch(dialog.textContent, /FDL 右脚|刷机 USB ·/);
  assert.equal(field('wiring-local-slot'), undefined);
  button('已接好，去识别').click();
  h.take('/api/control-slots').resolve(inventory([]));
  await drain();
  assert.match(dialog.textContent, /还没有检测到串口/);
  assert.equal(field('wiring-slot-guide'), undefined, 'console-only identification needs no controller slot');
  button('重新检测连接').click();
  h.take('/api/control-slots').resolve(inventory(['COM8']));
  await drain();
  assert.match(dialog.textContent, /COM8新串口，等待识别/);
  assert.equal(field('wiring-diagram-slot'), undefined);
  button('返回接线图').click();
  assert.equal(field('wiring-diagram-slot').value, 'serial');
  field('wiring-diagram-slot').value = '1-3';
  field('wiring-diagram-slot').emit('change');
  button('控制线').click();
  assert.match(dialog.textContent, /FDL 右脚 · REC/);
  field('wiring-diagram-slot').value = 'serial';
  field('wiring-diagram-slot').emit('change');
  button('识别与绑定').click();
  h.take('/api/control-slots').resolve(inventory(['COM8', 'COM9']));
  await drain();
  assert.match(dialog.textContent, /COM9新串口，等待识别/);
  assert.equal(field('wiring-local-board'), undefined);
  button('完成接线').click();
  assert.equal(dialog.open, false);
});

test('the device list leads to the wiring guide and counts free controller slots', async () => {
  const h = harness();
  const entry = () => h.get('wiring-entry');
  const board = {key:'A', label:'A', dev:'/mock/A', alive:true, connection_id:'uart-a'};
  const poll = devices => h.take('/api/devices').resolve({devices});
  poll([board]);
  await drain();
  assert.equal(entry().textContent, '');
  h.take('/api/access').resolve({board_recovery_authorized:true});
  await drain();
  const inventory = bound => ({revision:'revision-0', connections:[], controllers:[], bindings:[], boards:[], pending_uarts:[],
    serial_controllers:[{key:'usb', connection_id:'controller', slots:[0, 1, 2, 3], power_slots:[0]}],
    serial_bindings:bound.map(slot => ({serial:'BOARD-' + slot, controller_key:'usb', slot, allow_agent:true}))});
  h.take('/api/control-slots').resolve(inventory([0]));
  await drain();
  assert.match(entry().textContent, /3 个控制槽位空闲.*3D 工位状态.*接线指引/);
  // A changed attachment reads the wiring again; an unchanged poll does not.
  const refresh = h.intervals.find(item => item.delay === 3000).fn;
  refresh();
  poll([board]);
  await drain();
  assert.equal(h.requests.some(item => item.url === '/api/control-slots' && !item.taken), false);
  refresh();
  poll([board, {...board, key:'B', label:'B', connection_id:'uart-b'}]);
  await drain();
  h.take('/api/control-slots').resolve(inventory([0, 1, 2, 3]));
  await drain();
  assert.equal(entry().textContent, '3D 工位状态接线指引');
  refresh();
  poll([board, {...board, key:'B', label:'B', connection_id:'new-controller'}]);
  await drain();
  const changed = inventory([0, 2]);
  changed.serial_bindings.forEach(row => { row.controller_current = false; });
  h.take('/api/control-slots').resolve(changed);
  await drain();
  assert.match(entry().textContent, /2 处控制接线待核对.*3D 工位状态.*接线指引/);
  assert.doesNotMatch(entry().textContent, /空闲/);
});

test('the 3D guide follows current connections and discards late, stale and revoked readings', async () => {
  const h = harness();
  const ctl = {key:'usb', label:'Controller A', port:'COM2', connection_id:'ctl', slots:[0,1,2,3], power_slots:[0]};
  const inventory = {revision:'revision-1', connections:[], controllers:[], bindings:[], boards:[{serial:'S3',uart:'COM6'}],
    pending_uarts:[], serial_controllers:[ctl], serial_bindings:[{controller_key:'usb',controller_current:true,slot:2,serial:'S3'}]};
  const board = {key:'device', serial:'S3', label:'Board Three', dev:'COM6', connection_id:'uart', alive:true,
    system_usage:{sampled_at:Date.now()/1000-2,cpu:27,memory:{percent:33},disk:{percent:58}},
    serial_health:{status:'error',reason:'timeout'}};
  const devices = [{...ctl,dev:ctl.port,controller:{provider:'example'},alive:true},board];
  const read = () => h.take('/api/control-slots', r=>r.body.action==='list' && !('serial' in r.body));
  const refresh = h.intervals.find(item=>item.delay===3000).fn;
  const poll = async function (reply={devices},status=200) {
    refresh();
    h.take('/api/devices').resolve(reply,status);
    await drain();
  };
  h.take('/api/devices').resolve({devices});
  await drain();
  assert.equal(h.get('wiring-entry').textContent,'');
  h.take('/api/access').resolve({board_recovery_authorized:true});
  await drain();
  read().resolve(inventory);
  await drain();
  h.findId(h.get('wiring-entry'),'b-rack-status').click();
  await drain();
  const dialog = h.document.body.children.at(-1);
  const find = id => h.findId(dialog,id);
  assert.match(dialog.textContent,/正在读取工位布局/);
  h.take('/api/control-slots', r=>'serial' in r.body).resolve(inventory);
  await drain();
  const observe = read();
  h.take('/api/access').resolve({board_recovery_authorized:true});
  h.take('/api/fleet-node').resolve({enrolled:false});
  observe.resolve(inventory);
  await drain();
  assert.match(dialog.textContent,/Board Three.*收发异常/);
  assert.equal(find('station-scenario'),undefined);
  assert.equal(find('station-demo-cable'),undefined);
  assert.ok(find('station-next-issue'));
  assert.match(dialog.textContent,/CPU27%.*内存33%.*磁盘58%/);
  // Collector time may differ from this browser. A fresh system response and
  // a failed NIC must be visible independently even while UART has an error.
  const sample = {sampled_at:100,source:'adb',ethernet:[{name:'eth0',state:'down'}]};
  const wired = {...board,runtime_observation:sample,system_usage:{sampled_at:100,cpu:19}};
  await poll({devices:[devices[0],wired],server_time:102});
  read().resolve(inventory);
  await drain();
  assert.match(dialog.textContent,/运行中.*链路断开/);
  assert.match(dialog.textContent,/CPU19%/);
  assert.match(find('station-next-issue').textContent,/2/);
  find('station-next-issue').click();
  await drain();
  assert.match(dialog.textContent,/交换机.*LAN 3/);
  assert.match(dialog.textContent,/检查网线两端和交换机.*eth0/);
  assert.equal(find('station-photo'),undefined);
  await poll({devices:[devices[0],{...wired,runtime_observation:{...sample,
    ethernet:[{name:'eth0',state:'up',speed_mbps:1000}]}}],server_time:104});
  read().resolve(inventory);
  await drain();
  assert.match(dialog.textContent,/1 Gbps/);
  assert.doesNotMatch(dialog.textContent,/链路断开/);
  assert.match(find('station-next-issue').textContent,/1/);
  await poll({devices:[devices[0],wired],server_time:191});
  read().resolve(inventory);
  await drain();
  assert.doesNotMatch(dialog.textContent,/运行中|链路断开|1 Gbps/);
  await poll({devices:[devices[0], {...board,system_usage:{sampled_at:Date.now()/1000-301,cpu:71}}]});
  read().resolve(inventory);
  await drain();
  assert.doesNotMatch(dialog.textContent,/CPU27%|CPU71%/);
  await poll();
  const late = read();
  await poll({devices:[{...devices[0],connection_id:'other'},board]});
  assert.ok(late.options.signal.aborted);
  assert.doesNotMatch(dialog.textContent,/Board Three|收发异常/);
  read().resolve(inventory);
  await drain();
  assert.match(dialog.textContent,/等待同步/);
  late.resolve(inventory);
  await drain();
  assert.doesNotMatch(dialog.textContent,/Board Three|收发异常/);
  await poll();
  read().resolve(inventory);
  await drain();
  assert.match(dialog.textContent,/Board Three/);
  const expiry = () => [...h.timers].find(([,t]) => t.delay > 8000 && t.delay <= 9000);
  h.fire(expiry()[0]);
  await drain();
  assert.match(dialog.textContent,/状态已过期/);
  assert.doesNotMatch(dialog.textContent,/Board Three|收发异常/);
  await poll();
  read().resolve(inventory);
  await drain();
  await poll({devices,registry_degraded:true});
  assert.match(dialog.textContent,/设备目录暂不可用/);
  assert.doesNotMatch(dialog.textContent,/Board Three|收发异常/);
  await poll({devices,registry_degraded:false});
  // The binding form independently reloads its revision when the registry recovers.
  h.take('/api/control-slots', r=>'serial' in r.body).resolve(inventory);
  read().resolve(inventory);
  await drain();
  assert.match(dialog.textContent,/收发异常/);
  await poll({},503);
  assert.match(dialog.textContent,/状态已过期/);
  await poll();
  read().resolve({error:'denied'},403);
  await drain();
  assert.match(dialog.textContent,/无查看权限/);
  assert.doesNotMatch(dialog.textContent,/Board Three|收发异常/);
  await poll({devices:[devices[0], {...board,serial_health:{status:'ok'}}]});
  read().resolve(inventory);
  await drain();
  assert.match(dialog.textContent,/Board Three.*已连接/);
  assert.equal(find('station-next-issue'),undefined);
  await poll();
  const closed = read();
  dialog.close();
  dialog.emit('close');
  await drain();
  assert.ok(closed.options.signal.aborted);
  closed.resolve(inventory);
  await drain();
  assert.equal(expiry(),undefined);
  await poll();
  assert.ok(!h.requests.some(r=>r.url==='/api/control-slots' && (!r.taken || r.body.action!=='list')));
});

test('a self-enrolled station corrects its name from the initialization guide', async () => {
  const h = harness({wiring:true});
  void h.wiring.openGuide();
  const origin = 'https://tempreture.stations.example.test:8443';
  h.requests.filter(item => item.url === '/api/access').forEach(item => item.resolve({public_origin:origin, managed_https_origins:[origin]}));
  h.take('/api/fleet-node').resolve({enrolled:true, self_enrolled:true, self_enrollment:true, name:'tempreture', revision:3});
  h.take('/api/control-slots').resolve({revision:'revision-0', connections:[], controllers:[], bindings:[],
    boards:[], serial_controllers:[], pending_uarts:[], serial_bindings:[]});
  await drain();
  const dialog = h.document.body.children.at(-1);
  const children = node => (node.children || []).flatMap(child => [child, ...children(child)]);
  const button = text => children(dialog).find(node => node.tagName === 'button' && node.textContent === text);
  button('工位访问').click();
  await drain();
  button('修改名称').click();
  const input = children(dialog).find(node => node.tagName === 'input');
  assert.equal(input.value, 'tempreture');
  input.value = 'lisi';
  input.emit('input');
  children(dialog).find(node => node.tagName === 'form').emit('submit', {type:'submit', preventDefault() {}});
  const taken = h.take('/api/fleet-node', request => request.body?.action === 'rename');
  assert.deepEqual(taken.body, {action:'rename', name:'lisi', revision:3});
  taken.resolve({error:'这个工位名称已被占用，请换一个名称。'}, 409);
  await drain();
  assert.match(dialog.textContent, /已被占用/);
  const retry = children(dialog).find(node => node.tagName === 'input');
  retry.value = 'Temperature';
  retry.emit('input');
  children(dialog).find(node => node.tagName === 'form').emit('submit', {type:'submit', preventDefault() {}});
  const rename = h.take('/api/fleet-node', request => request.body?.action === 'rename');
  assert.deepEqual(rename.body, {action:'rename', name:'temperature', revision:3});
  rename.resolve({enrolled:true, self_enrolled:true, name:'temperature', revision:4});
  await drain();
  assert.match(dialog.textContent, /temperature.*修改名称/);
  assert.match(dialog.textContent, /正在按新名称换发 HTTPS 证书/);
  assert.equal(children(dialog).some(node => node.tagName === 'input'), false);
});

test('authorized serial rescue diagnostics release only the reviewed task and display the saved acknowledgment', async () => {
  let confirmed = false, reason = '  ';
  const task = {id:'123456789012345678901234', kind:'serial-rescue', state:'interrupted', outcome:'unknown',
    updated:1700000000, result:{note:'helper response lost', cleanup_confirmed:false}};
  const {h, row, body, recovery} = await rescueDetails(task, {confirm:() => confirmed, prompt:() => reason});
  assert.match(row.textContent, /重新连接串口/);
  assert.match(body.textContent, /结果未知.*helper response lost/);
  recovery().click();
  assert.deepEqual(h.dialogs.map(dialog => dialog.kind), ['confirm']);
  confirmed = true;
  recovery().click();
  assert.equal(h.requests.filter(r => r.url === '/api/task-recovery').length, 0);
  reason = ' 核对辅助程序已退出 ';
  recovery().click();
  recovery().click();
  const post = h.take('/api/task-recovery');
  assert.equal(h.get('diagnostics-refresh').disabled, true);
  assert.deepEqual(post.body, {id:task.id, expected_updated:task.updated, process_stopped_confirmed:true,
    reason:reason.trim()});
  post.resolve({ok:true, task:{...task, result:{...task.result, recovery_confirmation:{
    actor:'web', confirmed_at:1700000001, confirmed_stopped:true, previous_updated:task.updated, reason:reason.trim(),
  }}}});
  await drain();
  assert.match(body.children[0].textContent, /结果未知.*helper response lost/);
  assert.match(h.get('diagnostics-task-technical').textContent, /恢复执行占用已确认.*核对辅助程序已退出/);
  assert.match(h.get('diagnostics-status').textContent, /原任务结果保持不变/);
  assert.equal(recovery(), undefined);
  assert.equal(h.get('diagnostics-refresh').disabled, false);
  assert.equal(h.requests.filter(r => r.url === '/api/task-recovery').length, 1);
  assert.equal(h.requests.filter(r => ['/api/rescue','/api/input-release'].includes(r.url)).length, 0);
});

test('serial rescue diagnostics only offer recovery on a held unknown task with owner access', async () => {
  const task = {id:'123456789012345678901234', kind:'serial-rescue', state:'failed', outcome:'unknown',
    updated:1700000000, result:{note:'helper response lost', cleanup_confirmed:false}};
  for (const [record, authorized] of [[task, false], [{...task, outcome:'observed'}, true],
    [{...task, state:'running'}, true], [{...task, kind:'identify'}, true],
    [{...task, result:{cleanup_confirmed:true}}, true]]) {
    const {recovery} = await rescueDetails(record, {authorized});
    assert.equal(recovery(), undefined);
  }
});

test('an unconfirmed serial rescue release requires reading task details before another confirmation', async () => {
  const task = {id:'123456789012345678901234', kind:'serial-rescue', state:'failed', outcome:'unknown',
    updated:1700000000, result:{cleanup_confirmed:false}};
  const {h, recovery} = await rescueDetails(task, {confirm:true});
  recovery().click();
  h.take('/api/task-recovery').reject(new Error('response lost')); await drain();
  assert.match(h.get('diagnostics-status').textContent, /恢复尚未确认.*请先查询原操作/);
  assert.equal(recovery().disabled, true);
  recovery().click();
  assert.equal(h.requests.filter(r => r.url === '/api/task-recovery').length, 1);
  h.get('diagnostics-refresh').click();
  h.take('/api/task').resolve({task:{...task, result:{cleanup_confirmed:false,
    recovery_confirmation:{confirmed_stopped:true, reason:'confirmed'}}}});
  await drain();
  assert.equal(recovery(), undefined);
});

test('a recovery receipt must acknowledge the reviewed revision and reason', async () => {
  const task = {id:'123456789012345678901234', kind:'serial-rescue', state:'failed', outcome:'unknown',
    updated:1700000000, result:{cleanup_confirmed:false}};
  const {h, recovery} = await rescueDetails(task, {confirm:true, prompt:() => 'original process inspected'});
  recovery().click();
  h.take('/api/task-recovery').resolve({task:{...task, result:{...task.result, recovery_confirmation:{
    confirmed_stopped:true, previous_updated:task.updated, reason:'another confirmation',
  }}}});
  await drain();
  assert.match(h.get('diagnostics-status').textContent, /恢复尚未确认.*任务响应与请求不匹配/);
  assert.equal(recovery().disabled, true);
  recovery().click();
  assert.equal(h.requests.filter(r => r.url === '/api/task-recovery').length, 1);
});

test('one-shot serial login uses the original request after a lost response and reports probe progress', async () => {
  const h = await associationFixture();
  h.get('b-probe-settings').click();
  h.take('/api/probe-settings').resolve({mode:'linux', connection_id:'connection-A'});
  await drain();
  h.get('probe-settings-login-os').value = 'debian';
  h.get('probe-settings-login-os').emit('change');
  h.get('probe-settings-identify-once').click();
  const req = h.take('/api/task-start');
  const {request_id, connection_id, login_os, kind} = req.body;
  assert.match(request_id, /^[a-f0-9]{32}$/);
  assert.equal(connection_id, 'connection-A');
  assert.equal(login_os, 'debian');
  assert.equal(kind, 'identify');
  req.reject(new Error('lost response'));
  await drain();
  const lookup = h.take('/api/task', r => r.url.includes('request_id=' + request_id));
  assert.ok(lookup.url.includes('connection_id=' + connection_id));
  const task = {id:'original', request_id, kind, targets:[{connection_id}], state:'running', progress:{phase:'sending-probe'}};
  lookup.resolve({task});
  await drain();
  assert.match(h.get('d-status').textContent, /分片发送/);
  h.take('/api/task', r => r.url.includes('id=original')).resolve({task:{...task, state:'completed', result:{ok:true, serial:'BOARD-A'}}});
  await drain();
  assert.equal(h.requests.filter(r => r.url === '/api/task-start').length, 1);
  assert.equal(h.requests.filter(r => r.url.startsWith('/api/probe-settings') && r.options.method === 'POST').length, 0);
  h.get('b-identify').click();
  const next = h.take('/api/task-start');
  assert.ok(!('login_os' in next.body));
  assert.notEqual(next.body.request_id, request_id);
});

test('serial identification does not accept another connection after a lost submission', async () => {
  const h = await associationFixture();
  h.get('b-identify').click();
  const start = h.take('/api/task-start');
  start.reject(new Error('lost'));
  await drain();
  const {kind, request_id} = start.body;
  h.take('/api/task', r => r.url.includes('request_id=' + request_id)).resolve({task:{
    id:'replaced', kind, request_id, targets:[{connection_id:'old'}], state:'completed', result:{ok:true, serial:'OTHER'},
  }});
  await drain();
  assert.match(h.get('d-status').textContent, /结果未知/);
  assert.ok(h.get('d-status').textContent.includes(request_id));
  assert.equal(h.requests.filter(r => r.url === '/api/task-start').length, 1);
});

test('custom probe settings work before identification and save without running a command', async () => {
  const h = await associationFixture();
  h.get('b-probe-settings').click();
  assert.equal(h.get('probe-settings-dialog').open, true);
  const load = h.take('/api/probe-settings');
  assert.match(load.url, /connection_id=connection-A/);
  load.resolve({mode: 'linux', command: '', default_command: 'printf HOST=buildroot', login_os_family: 'debian'});
  await drain();
  assert.equal(h.get('probe-settings-command').readOnly, true);
  assert.equal(h.get('probe-settings-os').textContent, '当前识别为 Debian');
  assert.match(h.get('probe-settings-login-policy').textContent, /Debian/);
  assert.equal(h.get('probe-settings-command-field').hidden, true);
  h.get('probe-settings-mode').value = 'custom'; h.get('probe-settings-mode').emit('change');
  assert.equal(h.get('probe-settings-save').disabled, true, 'empty custom command is invalid');
  h.get('probe-settings-command').value = "printf 'HOST=buildroot\\n'\necho MODEL=K3";
  h.get('probe-settings-command').emit('input');
  h.get('probe-settings-save').click();
  const save = h.take('/api/probe-settings', request => request.options.method === 'POST');
  assert.deepEqual(save.body, {key: 'pending', connection_id: 'connection-A', mode: 'custom',
    command: "printf 'HOST=buildroot\\n'\necho MODEL=K3"});
  save.resolve({ok: true}); await drain();
  assert.match(h.get('probe-settings-status').textContent, /已保存/);
  assert.equal(h.requests.filter(request => request.url === '/api/task-start').length, 0,
    'saving configuration must not execute a board command');
  h.get('probe-settings-mode').value = 'manual'; h.get('probe-settings-mode').emit('change');
  assert.equal(h.get('probe-settings-command').disabled, true);
  h.get('probe-settings-save').click();
  const manual = h.take('/api/probe-settings', request => request.options.method === 'POST');
  assert.equal(manual.body.mode, 'manual'); assert.equal(manual.body.command, '');
});

test('probe settings never present a default during loading or an unconfirmed save', async () => {
  const h = await associationFixture();
  h.get('b-probe-settings').click();
  const load = h.take('/api/probe-settings');
  assert.equal(h.get('probe-settings-mode').value, '');
  assert.equal(h.get('probe-settings-save').disabled, true);
  const abort = request => request.options.signal.addEventListener('abort', () => request.reject(new Error('aborted')));
  abort(load);
  h.fire(h.timer(5000)[0]); await drain();
  assert.match(h.get('probe-settings-status').textContent, /读取超时/);
  h.get('probe-settings-reload').click();
  h.take('/api/probe-settings').resolve({mode:'manual'}); await drain();
  h.get('probe-settings-mode').value = 'linux';
  h.get('probe-settings-mode').emit('change');
  assert.match(h.get('probe-settings-current').textContent, /禁用设备识别/);
  h.get('probe-settings-save').click();
  const save = h.take('/api/probe-settings', r => r.options.method === 'POST');
  abort(save);
  h.fire(h.timer(10000)[0]); await drain();
  assert.match(h.get('probe-settings-status').textContent, /保存结果未确认/);
  assert.equal(h.get('probe-settings-save').disabled, true);
  h.get('probe-settings-reload').click();
  h.take('/api/probe-settings').resolve({mode:'linux', connection_id:'connection-A'}); await drain();
  assert.match(h.get('probe-settings-current').textContent, /Linux/);
  assert.equal(h.requests.filter(r => r.url === '/api/probe-settings' && r.options.method === 'POST').length, 1);
});

test('probe settings show where the selected serial login comes from', async () => {
  const h = await associationFixture();
  for (const [source, rule] of [['os', /工位为该系统配置/], ['board', /这块板/], ['port', /这个接口/],
    ['builtin', /Bianbu 内置/], ['station', /工位通用/]]) {
    h.get('b-probe-settings').click();
    h.take('/api/probe-settings').resolve({mode:'linux', login_os_family:source === 'station' ? 'ubuntu' : 'bianbu',
      console_login_source:source, console_login_override:!['builtin', 'station'].includes(source)});
    await drain();
    assert.match(h.get('probe-settings-login-policy').textContent, rule);
    h.get('probe-settings-close').click();
  }
});

test('stale probe settings cannot alter another connection and saved commands remain literal', async () => {
  const h = await associationFixture(); h.get('b-probe-settings').click();
  const old = h.take('/api/probe-settings'); h.select('B');
  assert.equal(h.get('probe-settings-dialog').open, false);
  old.resolve({mode: 'custom', command: 'echo HOST=stale', default_command: ''}); await drain();
  assert.equal(h.get('probe-settings-command').value, '');
  h.get('b-probe-settings').click();
  h.take('/api/probe-settings').resolve({mode: 'custom', command: 'echo HOST=在线', default_command: ''});
  await drain();
  assert.equal(h.get('probe-settings-command').value, 'echo HOST=在线');
  h.get('probe-settings-save').click(); const saving = h.take('/api/probe-settings', r => r.options.method === 'POST');
  h.select('pending'); saving.resolve({ok: false, error: 'stale B failure'}, 409); await drain();
  assert.equal(h.get('d-status').textContent, '');
});

test('reopening probe settings ignores a queued close and a previous request for the same port', async () => {
  const h = await associationFixture();
  h.get('b-probe-settings').click();
  const first = h.take('/api/probe-settings');
  h.get('probe-settings-close').click();
  h.get('b-probe-settings').click();
  const second = h.take('/api/probe-settings');
  h.get('probe-settings-dialog').emit('close');
  second.resolve({mode:'custom', command:'echo CURRENT'}); await drain();
  const draft = h.get('probe-settings-command');
  draft.value = 'echo NEW';
  draft.emit('input');
  first.resolve({mode:'manual', command:'echo OLD'}); await drain();
  assert.equal(h.get('probe-settings-dialog').open, true);
  assert.equal(h.get('probe-settings-mode').value, 'custom');
  assert.equal(h.get('probe-settings-command'), draft);
  assert.equal(draft.value, 'echo NEW');
  h.get('b-home').click();
  assert.equal(h.get('probe-settings-dialog').open, false);
  assert.equal(h.get('probe-settings-dialog').textContent, '');
  assert.equal(h.requests.filter(req => req.options.method === 'POST' && req.url === '/api/probe-settings').length, 0);
});

test('an obsolete probe editor cannot submit the new port’s command', async () => {
  const h = await associationFixture();
  h.get('b-probe-settings').click();
  h.take('/api/probe-settings').resolve({mode:'custom', command:'echo A'}); await drain();
  const oldSave = h.get('probe-settings-save');
  h.select('B');
  h.get('b-probe-settings').click();
  h.take('/api/probe-settings').resolve({mode:'custom', command:'echo B'}); await drain();
  oldSave.click();
  assert.equal(h.requests.filter(req => req.options.method === 'POST' && req.url === '/api/probe-settings').length, 0);
  assert.equal(h.get('probe-settings-command').value, 'echo B');
  h.get('probe-settings-save').click();
  const save = h.take('/api/probe-settings', req => req.options.method === 'POST');
  assert.equal(save.body.key, 'B');
  assert.equal(save.body.command, 'echo B');
});

test('custom probe output stays visible without claiming a bound identity', async () => {
  const h = await associationFixture(); h.get('b-identify').click();
  h.take('/api/task-start').resolve({ok: true, task: {id: 'custom-probe', state: 'completed',
    result: {ok: true, identified: false, serial: '', ips: [], raw: '启动 在线\ncustom result'}}});
  await drain();
  assert.equal(h.get('b-info').disabled, false);
  assert.match(h.get('d-info').textContent, /启动 在线\ncustom result/);
  assert.doesNotMatch(h.get('d-info').textContent, /待确认（/);
  assert.match(h.get('d-status').textContent, /尚未绑定设备身份/);
});

test('stale task history cannot replace newly selected board tasks', async () => {
  const h = await setup(); h.select('A'); const old = h.take('/api/tasks');
  h.select('B'); const current = h.take('/api/tasks');
  current.resolve({tasks: [{id: 'B-task', kind: 'identify', state: 'completed', actor: 'web',
    created: 1, progress: {}, result: {serial: 'SN-B'}}]}); await drain();
  old.resolve({tasks: [{id: 'A-task', kind: 'identify', state: 'failed', actor: 'web',
    created: 1, progress: {}, error: 'A failed'}]}); await drain();
  assert.equal(h.get('d-tasks').children[0].children[0].children[2].textContent, 'SN SN-B');
});

test('terminal receipts follow the latest authorized directory refresh', require('./session-list.test.js'));

(async () => {
  for (const [name, fn] of tests) {
    await fn(); console.log('ok - ' + name);
  }
  console.log(tests.length + ' frontend isolation tests passed');
})().catch(error => { console.error(error); process.exitCode = 1; });
