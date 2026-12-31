'use strict';
const {readAsset} = require('./browser_assets');

const assert = require('node:assert/strict');
const vm = require('node:vm');
const {prepareElements, loadPreact} = require('./preact-dom');

class Element {
  constructor(tag = 'div') {
    this.tagName = tag; this.children = []; this.events = {}; this.dataset = {};
    this.value = ''; this.attributes = {}; this._text = ''; this.classes = new Set(); this.style = {};
    this.classList = { toggle: (name, value) => value ? this.classes.add(name) : this.classes.delete(name),
      remove: name => this.classes.delete(name) };
  }
  set textContent(value) { this._text = String(value); this.children = []; }
  get textContent() { return this._text + this.children.map(child => child.textContent).join(''); }
  get parentElement() { return this.parentNode || null; }
  set innerHTML(value) { this.textContent = value; }
  appendChild(child) { return this.insertBefore(child,null); }
  insertBefore(child, before) {
    if(child.parentNode){const old=child.parentNode.children;old.splice(old.indexOf(child),1);}
    child.parentNode=this;const index=before?this.children.indexOf(before):this.children.length;
    this.children.splice(index,0,child);return child;
  }
  addEventListener(name, handler) { (this.events[name] ||= []).push(handler); }
  removeEventListener(name, handler) { this.events[name] = (this.events[name] || []).filter(fn => fn !== handler); }
  setAttribute(name, value) {
    this.attributes[name] = String(value);
    if (name === 'class') this.className = String(value);
    const key = dataKey(name);
    if (key) this.dataset[key] = String(value);
  }
  removeAttribute(name) {
    delete this.attributes[name];
    const key = dataKey(name);
    if (key) delete this.dataset[key];
    if (name === 'class') this.className = '';
  }
  emit(name, extra = {}) {
    const event = { type:name, currentTarget:this, preventDefault() { this.prevented = true; },
      stopPropagation() { this.stopped = true; }, ...extra };
    (this.events[name] || []).forEach(fn => fn.call(this, event));
    return event;
  }
  click() { if (!this.disabled) this.emit('click'); }
  focus() { this.focused = true; }
  remove() {
    const siblings = this.parentNode.children;
    siblings.splice(siblings.indexOf(this), 1);
    this.parentNode = null;
  }
  getBoundingClientRect() {
    if (this.rect) return this.rect;
    const top = this.parentNode ? this.parentNode.children.indexOf(this) * 100 : 0;
    return {top,height:100,bottom:top+100,left:0,width:100,right:100};
  }
}

prepareElements(Element);
for (const event of ['click', 'mouseenter', 'mouseleave', 'focus', 'blur', 'change', 'input', 'pointermove', 'toggle', 'submit']) Element.prototype['on' + event] = null;
Element.prototype.title = '';
Element.prototype.dateTime = '';
Element.prototype.open = false;
Element.prototype.hidden = false;
Element.prototype.checked = false;
Element.prototype.disabled = false;

function dataKey(name) {
  return name.startsWith('data-') ? name.slice(5).replace(/-([a-z])/g, (_, letter) => letter.toUpperCase()) : '';
}

function harness(storage = new Map(), clock = Date) {
  const elements = new Map(), requests = [], opened = [], usageHistory = [];
  const findById = (node, id) => node?.attributes?.id === id ? node :
    node?.children?.map(child => findById(child, id)).find(Boolean);
  const byId = id => {
    const control = findById(elements.get('device-filters'), id) || findById(elements.get('device-overview'), id);
    if (control) return control;
    const host = id.startsWith('usb-') ? 'usb-topology-dialog' : id.startsWith('serial-') ? 'serial-warning' : '';
    const mounted = host && id !== host && findById(elements.get(host), id);
    if (mounted) return mounted;
    if (!elements.has(id)) elements.set(id, new Element());
    return elements.get(id);
  };
  const doc = Object.assign(new Element('document'), {createElement: name => new Element(name),
    createElementNS: (_, name) => new Element(name), body: new Element('body')});
  const grid = byId('grid');
  grid.rect = {top:0,bottom:600,height:600,left:0,right:400,width:400};
  let seq = 0;
  const timers = new Map();
  const context = { document: doc, location: { hash: '' }, Date:clock, addEventListener() {}, innerWidth:400, innerHeight:600,
    confirm: () => true, alert: () => {},
    localStorage: { getItem: key => storage.get(key), setItem: (key, value) => storage.set(key, value) },
    setTimeout: (run, delay) => { const id = ++seq; timers.set(id, {run,delay}); return id; },
    clearTimeout: id => timers.delete(id), AbortController, URLSearchParams };
  context.window = context;
  loadPreact(context);
  for (const name of ['board-links.js', 'devices.js']) {
    vm.runInNewContext(readAsset('static/' + name).toString(), context);
  }
  context.DeckLabUI = {showTerminalStatus() {}};
  const controller = context.DeckLabDevices.create({ byId,
    fetch: (url, init) => new Promise((resolve, reject) => requests.push(Object.assign(
      payload => resolve({ok: true, json: () => Promise.resolve(payload)}),
      {url, method:init?.method, body:init?.body, reject}))),
    formatBytes: number => String(number || 0), age: ts => clock !== Date && ts ? Math.floor(clock.now()/1000 - ts) + ' s' : 'now',
    open: key => opened.push(key), showUsage: key => usageHistory.push(key),
    getView: () => null, isCurrent: () => false, loadSessions() {}, loadActivity() {}, renderInfo() {} });
  const card = key => grid.children.find(item => item.dataset.key === key);
  function pointer(name, x, y, target = doc) {
    return target.emit(name, {pointerType:'mouse', pointerId:1, isPrimary:true, button:0, clientX:x, clientY:y});
  }
  return { byId, controller, context, createMode:context.DeckLabDevices.createMode, opened, usageHistory, storage, card, pointer, doc, grid, requests,
    bindShortcuts: bind => context.DeckLabDevices.bindShortcuts(byId, bind), bindUsbTopology: context.DeckLabDevices.bindUsbTopology,
    renderWiring(key) {
      const board = controller.find(key), host = byId('d-info');
      context.DeckLabBoardLinks.renderDeviceInfo(host, board?.info, board?.links, controller.describeWiring(board));
      return host.children[0]?.children[0];
    },
    async poll(devices, warnings) {
      controller.poll();
      const index = requests.findIndex(request => request.url === '/api/devices?session_activity=1');
      requests.splice(index, 1)[0]({ devices, usb_serial_warnings:warnings });
      await Promise.resolve(); await Promise.resolve(); await Promise.resolve();
    },
    async answer(url, payload, ok = true) {
      const index = requests.findIndex(request => request.url === url);
      assert.ok(index >= 0, 'no pending request for ' + url);
      const request = requests.splice(index, 1)[0];
      if (ok) request(payload); else request.reject(new Error('refused'));
      for (let i = 0; i < 6; i++) await Promise.resolve();
    },
    cards: () => byId('grid').children,
    order: () => byId('grid').children.filter(card => card.dataset.orderId).map(card => card.dataset.key),
    move: (key, direction) => card(key).emit('keydown', {altKey:true,key:direction === 'up' ? 'ArrowUp' : 'ArrowDown'}),
    hold() {
      const entry = [...timers.entries()].find(([, item]) => item.delay === 350);
      if (!entry) return false;
      timers.delete(entry[0]); entry[1].run(); return true;
    } };
}

const board = (serial, values = {}) => ({ key: serial, label: serial, serial, alive: true,
  state: 'online', info: {}, bytes: 0, ...values });
const pending = (path, values = {}) => ({ key: 'pending-' + path, label: 'pending-' + path,
  serial: '', by_path: path, connection_id: 'connection-' + path, dev: '/dev/' + path,
  alive: true, state: 'pending', info: {}, bytes: 0, ...values });

const usageCell = card => card.children.find(node => node.className?.split(' ').includes('device-usage'));

const tests = [];
function test(name, run) { tests.push([name, run]); }

test('polling preserves card, history button and surviving output nodes across a rename and log advance', async () => {
  const h = harness(), rows = [1,2,3,4].map(at => ({at, text:'Log ' + at}));
  const old = board('SERIAL', {key:'before', recent_output:rows.slice(0,3)});
  const second = board('B');
  await h.poll([old, second]);
  const card = h.card('before'), other = h.card('B');
  const heading = card.children.find(node => node.className === 'r1');
  const connection = card.children.find(node => node.className === 'meta');
  const activity = card.children.find(node => node.className === 'device-activity');
  const keep = activity.children[1];
  const history = usageCell(card).children.at(-1);
  await h.poll([{...old, key:'after', recent_output:rows.slice(1)}, {...second, bytes:123456}]);
  assert.equal(h.card('after'), card);
  assert.equal(h.card('B'), other);
  assert.equal(card.children.find(node => node.className === 'r1'), heading);
  assert.equal(card.children.find(node => node.className === 'meta'), connection);
  assert.match(connection.textContent, /ID after/);
  assert.equal(activity.children[0], keep);
  assert.equal(usageCell(card).children.at(-1), history);
  history.emit('click'); card.click();
  assert.deepEqual(h.usageHistory, ['after']); assert.deepEqual(h.opened, ['after']);
  await h.poll([second]);
  history.emit('click'); card.click();
  assert.deepEqual(h.usageHistory, ['after']); assert.deepEqual(h.opened, ['after']);
});

test('unchanged cards skip grid rendering but keep current connections, selection and health', async () => {
  const h = harness(), render = h.context.preact.render;
  let renders = 0;
  h.context.preact.render = (vnode, root, ...rest) => {
    if (root === h.grid) renders++;
    return render(vnode, root, ...rest);
  };
  const first = board('A', {connection_id:'first'}), next = {...first, connection_id:'second'};
  await h.poll([first, board('B')]);
  assert.equal(renders, 1);
  await h.poll([next, board('B')]);
  assert.equal(renders, 1);
  assert.equal(h.controller.find('A').connection_id, 'second');
  h.card('A').click();
  assert.deepEqual(h.opened, ['A']);
  assert.equal(h.controller.find(h.opened[0]).connection_id, 'second');
  h.controller.selectionChanged('B');
  h.controller.markSelected();
  assert.match(h.card('B').className, /\bsel\b/);
  assert.equal(renders, 2);
  await h.poll([next, board('B', {registry_degraded:true})]);
  assert.match(h.card('A').textContent, /注册库响应慢/);
  await h.poll([next, board('B')]);
  assert.doesNotMatch(h.card('A').textContent, /注册库响应慢/);
  assert.equal(renders, 4);
  await h.poll([{...next, last_line:'new output'}, board('B')]);
  assert.match(h.card('A').textContent, /new output/);
  assert.equal(renders, 5);
});

test('a held pointer reads the current stable board identity even before repaint', async () => {
  const h = harness(), first = board('SERIAL', {key:'old'}), second = board('B');
  await h.poll([first, second]);
  const card = h.card('old');
  h.pointer('pointerdown', 10, 10, card);
  await h.poll([{...first, key:'new'}, second]);
  assert.equal(h.card('old'), card);
  card.click();
  assert.deepEqual(h.opened, ['new']);
  await h.poll([second]);
  card.click();
  assert.deepEqual(h.opened, ['new']);
});

test('a late stream packet cannot enable serial writing during registry degradation', () => {
  const h = harness(), view = {sid:'serial', registryDegraded:true, inputQueue:['queued']};
  const mode = h.createMode({isCurrent:() => true, owns:() => false, display() {}, composer() {},
    sessionControls() {}, inputControls() {}, advance() {}, rememberOwner() {}});
  mode.fromInventory(view, null);
  assert.equal(view.readonly, true);
  assert.equal(view.inputQueue.length, 0);
  mode.fromStream(view, null);
  assert.equal(view.readonly, true);
  view.registryDegraded = false;
  mode.fromInventory(view, null);
  assert.equal(view.readonly, false);
});

test('pending history and registry warnings refresh without changing the attachment', async () => {
  const h = harness(), port = pending('example');
  const hint = {label:'Earlier A', serial:'SN-A', observed_at:20,
    others:[{label:'Earlier B', serial:'SN-B', observed_at:10}]};
  await h.poll([port]);
  assert.doesNotMatch(h.card(port.key).textContent, /上次是/);
  await h.poll([{...port, port_candidate:hint, registry_degraded:true}]);
  const card = h.card(port.key);
  const cells = card.children.filter(node => node.className === 'meta');
  assert.equal(cells.length, 1, 'all connection details share one grid cell');
  assert.match(cells[0].textContent, /上次是 Earlier A.*SN-A.*见于.*Earlier B.*SN-B.*重新识别串口/);
  assert.match(card.textContent, /注册库响应慢/);
  await h.poll([port]);
  assert.doesNotMatch(h.card(port.key).textContent, /上次是|重新识别串口|注册库响应慢/);
});

test('reported serial collisions keep pending ports separate from their known archive', async () => {
  const h = harness(), known = board('DUP', {key:'known', by_path:'port-a'});
  const conflict = pending('port-b', {reported_serial:'DUP', identity_error:'Duplicate serial'});
  await h.poll([known, conflict]);
  assert.deepEqual(h.order(), [conflict.key, known.key]);
  const archive = h.card(known.key), port = h.card(conflict.key);
  await h.poll([conflict, known]);
  assert.equal(h.card(known.key), archive); assert.equal(h.card(conflict.key), port);
  port.click(); archive.click();
  assert.deepEqual(h.opened, [conflict.key, known.key]);
});

test('legacy duplicate serials and pending paths retain independently addressable cards and saved order', async () => {
  const storage = new Map(), h = harness(storage);
  const left = board('DUP', {key:'first', by_path:'p1', connection_id:'c1'});
  const right = board('DUP', {key:'second', by_path:'p2', connection_id:'c2'});
  const a = pending('shared', {key:'third', connection_id:'c3'});
  const b = pending('shared', {key:'fourth', connection_id:'c4'});
  const rows = [left, right, a, b];
  await h.poll(rows);
  const original = rows.map(row => h.card(row.key));
  assert.equal(new Set(original.map(card => card.dataset.orderId)).size, 4);
  const firstOrder = h.order();
  await h.poll(rows.slice().reverse());
  assert.deepEqual(h.order(), firstOrder);
  for (let i = 0; i < rows.length; i++) {
    const card = h.card(rows[i].key);
    assert.equal(card, original[i]);
    card.click();
    if (rows[i].serial) usageCell(card).children.at(-1).emit('click');
  }
  assert.deepEqual(h.opened, rows.map(row => row.key));
  assert.deepEqual(h.usageHistory, ['first','second']);
  h.move('second', 'up');
  const saved = h.order(), reopened = harness(storage);
  await reopened.poll(rows.slice().reverse());
  assert.deepEqual(reopened.order(), saved);
  // Legacy data without unique API keys cannot safely route an action by key.
  await reopened.poll([{...left, key:'same'}, {...right, key:'same'}]);
  const ambiguous = reopened.cards();
  assert.equal(ambiguous.length, 2);
  for (const card of ambiguous) {
    assert.equal(card.attributes['aria-disabled'], 'true');
    card.click(); usageCell(card).children.at(-1).emit('click');
  }
  assert.deepEqual(reopened.opened, []); assert.deepEqual(reopened.usageHistory, []);
});

test('unchanged source snapshots still advance tooltips, archived dates and sample freshness', async () => {
  let now = new Date(2026, 0, 4, 23, 59, 58).getTime();
  class Clock extends Date {
    constructor(...args) { super(...(args.length ? args : [now])); }
    static now() { return now; }
  }
  const h = harness(new Map(), Clock), ts = now / 1000;
  const snapshot = board('A', {last_health_check:ts-5, recent_output:[{at:ts,text:'saved',archived:true}],
    system_usage:{sampled_at:ts-129, cpu:20}});
  await h.poll([snapshot]);
  const card = h.card('A'), usage = usageCell(card);
  const activity = card.children.find(el => el.className === 'device-activity');
  const history = usage.children.at(-1), stamp = activity.children[0].children[0].textContent;
  assert.match(card.title, /5 s/); assert.ok(!usage.textContent.includes('采样过期'));
  now += 3000;
  await h.poll([snapshot]);
  assert.equal(h.card('A'), card); assert.equal(usage.children.at(-1), history);
  assert.match(card.title, /8 s/); assert.ok(usage.textContent.includes('采样过期'));
  assert.notEqual(activity.children[0].children[0].textContent, stamp);
});

test('USB driver warning stays separate from board history and clears after reattachment', async () => {
  const h = harness(), devices = [board('history', {alive:false})];
  const ch = {port:'2-3',chip:'CH340',brltty_rule:true}, ft = {port:'2-4',chip:'FTDI FT232',brltty_rule:false};
  await h.poll(devices, [ch, ft]);
  const panel = h.byId('serial-warning'), summary = panel.children[0];
  assert.equal(panel.hidden,false);
  assert.equal(summary.tagName, 'summary');
  assert.match(h.byId('serial-warning-ports').textContent,/CH340.*FTDI/);
  assert.equal(h.byId('serial-brltty-ports').textContent,'CH340 · USB 2-3');
  panel.open = true;
  await h.poll(devices, [ft]);
  assert.equal(panel.children[0], summary);
  assert.equal(panel.open,true);
  assert.equal(h.byId('serial-warning-brltty').hidden,true);
  await h.poll(devices);
  assert.equal(panel.hidden,true);
  assert.equal(panel.open,false);
  assert.deepEqual(panel.children, []);
  assert.deepEqual(h.order(), ['history']);
});

test('macOS reports a missing serial port without Linux driver instructions or a phantom board', async () => {
  const h = harness();
  await h.poll([], [{platform:'darwin', chip:'CP210x', port:'1-3.2'}]);
  const panel = h.byId('serial-warning');
  assert.equal(panel.hidden, false);
  assert.match(panel.textContent, /CP210x.*1-3\.2.*macOS/);
  assert.doesNotMatch(panel.textContent, /journalctl|brltty|systemctl/);
  assert.deepEqual(h.order(), []);
  await h.poll([board('connected')]);
  assert.equal(panel.hidden, true);
  assert.deepEqual(h.order(), ['connected']);
});

test('only the latest device poll can show or clear the USB driver warning', async () => {
  const h = harness(), devices = [board('current')];
  const warning = {port:'2-3',chip:'CH340',brltty_rule:true};
  await h.poll(devices, [warning]);
  const panel = h.byId('serial-warning');
  panel.open = true;
  h.controller.poll();
  const old = h.requests.shift();
  h.controller.poll();
  h.requests.shift().reject(new Error('current poll disconnected'));
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(panel.hidden, true);
  assert.equal(panel.open, false);
  assert.deepEqual(panel.children, []);
  old({devices:[board('old')], usb_serial_warnings:[warning]});
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(panel.hidden, true);
  assert.deepEqual(h.order(), ['current']);

  h.controller.poll();
  const oldFailure = h.requests.shift();
  await h.poll(devices, [warning]);
  oldFailure.reject(new Error('old poll disconnected'));
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(panel.hidden, false);
  assert.equal(panel.open, false);
  assert.equal(h.byId('serial-warning-ports').textContent, 'CH340 · USB 2-3');
});

test('status order refreshes legacy saved positions and the combined filter tracks live changes', async () => {
  const storage = new Map([['decklab.device-order.v1', JSON.stringify({version:1,ids:['board:H','board:B','board:A']})]]);
  const h = harness(storage), historical = board('H', {alive:false,state:'offline'});
  const port = pending('slot', {attachment_label:'lab port'}), a = board('A', {label:'lab A'}), b = board('B');
  await h.poll([historical, a, b, port]);
  assert.equal(h.byId('device-sort').value,'status');
  assert.deepEqual(h.order(), [port.key,'B','A','H']);
  const filter=h.byId('device-filter');filter.value='active';filter.emit('change');
  assert.deepEqual(h.order(), [port.key,'B','A']);
  const search=h.byId('device-search');search.value='lab';search.emit('input');
  assert.deepEqual(h.order(), [port.key,'A']);
  await h.poll([board('H',{label:'lab reconnected'}),board('A',{state:'offline',alive:false}),b,port]);
  assert.deepEqual(h.order(),[port.key,'H']);
  search.value='';search.emit('input');filter.value='all';filter.emit('change');
  assert.deepEqual(h.order(),[port.key,'H','B','A']);
  const sort=h.byId('device-sort');sort.value='manual';sort.emit('change');
  assert.deepEqual(h.order(),['H','B','A',port.key]);
  sort.value='status';sort.emit('change');
  const reopened=harness(storage);await reopened.poll([historical,a,b,port]);
  assert.deepEqual(reopened.order(),[port.key,'B','A','H']);
});

test('status choices survive a reload without saving the search or changing the sort', async () => {
  const storage = new Map(), devices = [board('A'), board('H', {alive:false, state:'offline'}), pending('usb')];
  let h = harness(storage);
  await h.poll(devices);
  const sort = h.byId('device-sort');
  sort.value = 'manual'; sort.emit('change');
  for (const [value, visible] of [
    ['active', ['A', 'pending-usb']], ['pending', ['pending-usb']], ['online', ['A']],
    ['offline', ['H']], ['all', ['A', 'H', 'pending-usb']],
  ]) {
    const filter = h.byId('device-filter'), search = h.byId('device-search');
    filter.value = value; filter.emit('change');
    search.value = 'no match'; search.emit('input');
    assert.deepEqual(h.order(), []);
    h = harness(storage);
    assert.equal(h.byId('device-filter').value, value);
    assert.equal(h.byId('device-search').value, '');
    assert.equal(h.byId('device-sort').value, 'manual');
    await h.poll(devices);
    assert.deepEqual(h.order(), visible);
  }
});

test('count buttons and clear persist, but opening pending ports only affects the current view', async () => {
  const storage = new Map(), devices = [board('A'), pending('usb')];
  const h = harness(storage);
  await h.poll(devices);
  h.byId('count-online').parentElement.click();
  h.controller.showPending();
  assert.deepEqual(h.order(), ['pending-usb']);
  await h.poll([...devices, board('B')]);
  const reopened = harness(storage);
  await reopened.poll(devices);
  assert.deepEqual(reopened.order(), ['A']);
  reopened.byId('count-online').parentElement.click();
  assert.equal(harness(storage).byId('device-filter').value, 'all');
  reopened.byId('count-history').parentElement.click();
  const empty = harness(storage);
  await empty.poll(devices);
  assert.deepEqual(empty.order(), []);
  assert.equal(empty.byId('device-clear-filters').hidden, false);
  empty.byId('device-clear-filters').click();
  assert.equal(harness(storage).byId('device-filter').value, 'all');
});

test('a filtered manual move starts from the displayed status order and keeps hidden slots', async () => {
  const h=harness(), archived=board('H',{alive:false,state:'offline'}), port=pending('new');
  await h.poll([archived,board('A'),board('B'),port]);
  const filter=h.byId('device-filter');filter.value='active';filter.emit('change');
  h.move('A', 'up');assert.equal(h.byId('device-sort').value,'manual');
  filter.value='all';filter.emit('change');
  assert.deepEqual(h.order(),['A',port.key,'B','H']);
  h.byId('device-sort').value='status';h.byId('device-sort').emit('change');
  assert.deepEqual(h.order(),[port.key,'A','B','H']);
});

test('keyboard reorder saves personal order across reload and online changes without selecting a board', async () => {
  const storage = new Map(), h = harness(storage);
  await h.poll([board('A'), board('B'), board('C', { alive: false, state: 'offline' })]);
  assert.deepEqual(h.order(), ['A', 'B', 'C']);
  h.move('C', 'up');
  assert.deepEqual(h.order(), ['A', 'C', 'B']);
  assert.deepEqual(h.opened, []);
  assert.ok(h.card('C').focused);
  await h.poll([board('A', { alive: false, state: 'offline' }), board('B'), board('C'), board('D')]);
  assert.deepEqual(h.order(), ['A', 'C', 'B', 'D']);
  const reloaded = harness(storage);
  await reloaded.poll([board('B'), board('A'), board('D'), board('C')]);
  assert.deepEqual(reloaded.order(), ['A', 'C', 'B', 'D']);
  reloaded.move('A', 'up'); reloaded.move('D', 'down');
  assert.deepEqual(reloaded.order(), ['A', 'C', 'B', 'D']);
});

test('filtered moves preserve hidden positions and keyboard movement keeps focus', async () => {
  const h = harness();
  await h.poll([board('A', { label: 'group-A' }), board('B'), board('C', { label: 'group-C' }), board('D')]);
  h.byId('device-search').value = 'group'; h.byId('device-search').emit('input');
  const event = h.move('C', 'up');
  assert.equal(event.prevented, true); assert.equal(event.stopped, true);
  assert.deepEqual(h.order(), ['C', 'A']);
  h.byId('device-search').value = ''; h.byId('device-search').emit('input');
  assert.deepEqual(h.order(), ['C', 'B', 'A', 'D']);
  assert.deepEqual(h.opened, []);
});

test('device shortcuts follow visible personal order, wrap, and ignore missing slots', async () => {
  const h = harness();
  await h.poll([board('A'), board('B', {alive:false,state:'offline'}), board('C')]);
  h.move('C', 'up'); h.move('C', 'up');
  h.byId('device-filter').value = 'online'; h.byId('device-filter').emit('change');
  assert.deepEqual(h.order(), ['C','A']);
  assert.equal(h.controller.jump(0, 1), true);
  h.controller.selectionChanged('A');
  assert.equal(h.controller.jump(1), true);
  h.controller.selectionChanged('C');
  assert.equal(h.controller.jump(-1), true);
  assert.equal(h.controller.jump(0, 8), false);
  assert.equal(h.controller.jump(0, 0), false);
  assert.deepEqual(h.opened, ['A','C','A']);
});

test('pending aliases remain visible and identification adopts attachment order without following stale offline paths', async () => {
  const h = harness();
  await h.poll([board('A'), pending('slot2', { attachment_label: '左侧板' }), board('OLD', { alive: false, state: 'offline', last_path: 'slot2' })]);
  h.byId('device-sort').value = 'manual'; h.byId('device-sort').emit('change');
  h.move('pending-slot2', 'up');
  assert.ok(h.cards()[0].textContent.includes('左侧板'));
  assert.deepEqual(h.order(), ['pending-slot2', 'A', 'OLD']);
  await h.poll([board('NEW', { by_path: 'slot2' }), board('A'), board('OLD', { alive: false, state: 'offline', last_path: 'slot2' })]);
  assert.deepEqual(h.order(), ['NEW', 'A', 'OLD']);
  await h.poll([board('NEW', { alive: false, state: 'offline', last_path: 'slot2' }), board('A'), board('OLD', { alive: false, state: 'offline' }), pending('slot2')]);
  assert.deepEqual(h.order(), ['NEW', 'A', 'OLD', 'pending-slot2']);
});

test('renaming preserves serial order and reconnecting a known archive does not move its saved position', async () => {
  const h = harness();
  await h.poll([board('A'), board('B'), board('C', { alive: false, state: 'offline' }), pending('slot')]);
  h.move('pending-slot', 'up');
  await h.poll([board('A', { key: 'renamed-A', label: 'renamed-A' }), board('B'), board('C', { by_path: 'slot' })]);
  assert.deepEqual(h.order(), ['renamed-A', 'B', 'C']);
});

test('download USB badges preserve serial-offline state and personal order across attachment changes', async () => {
  const h = harness(), download = board('USB', { alive: false, state: 'offline', flash_connected: true, flash_mode: 'fastboot' });
  await h.poll([board('A'), download]);
  h.move('USB', 'up');
  const card = h.cards()[0];
  assert.deepEqual(h.order(), ['USB', 'A']);
  assert.ok(card.className.includes('offline'));
  assert.ok(card.textContent.includes('USB 下载模式'));
  assert.ok(card.textContent.includes('串口离线，刷机 USB 已连接'));
  assert.ok(!card.textContent.includes('历史设备'));
  assert.equal(download.alive, false);
  assert.equal(h.byId('count-online').textContent, '1');
  await h.poll([board('A'), { ...download, flash_connected: false, flash_last_seen: 100 }]);
  assert.deepEqual(h.order(), ['USB', 'A']);
  assert.ok(h.cards()[0].textContent.includes('历史设备'));
  assert.ok(!h.cards()[0].textContent.includes('USB 下载模式'));
  assert.ok(h.cards()[0].textContent.includes('上次检测刷机 USB：now'));
  await h.poll([board('A'), { ...download, usb_wiring:{flash:{state:'last_verified',path:'2-3.3'}} }]);
  assert.ok(!h.cards()[0].textContent.includes('USB 下载模式'));
  assert.doesNotMatch(h.cards()[0].textContent, /USB 接线|2-3\.3/);
  assert.match(h.renderWiring('USB').textContent, /刷机口 · 2-3\.3.*当前下载模式未核实/);
});

test('a powered-off Redfish system remains discoverable without claiming an active UART', async () => {
  const h = harness();
  const server = board('Rack', {alive:false, state:'offline', dev:'',
    management:{provider:'redfish', reachable:true, power_state:'Off'}});
  await h.poll([server]);
  h.byId('device-filter').value = 'online';
  h.byId('device-filter').emit('change');
  assert.deepEqual(h.order(), ['Rack']);
  assert.equal(h.byId('count-online').textContent, '1');
  assert.match(h.cards()[0].textContent, /BMC 在线.*Redfish · 电源状态 Off/);
  await h.poll([Object.assign({}, server, {management:{provider:'redfish', reachable:false, power_state:'Unknown'}})]);
  assert.deepEqual(h.order(), []);
  assert.equal(h.byId('count-history').textContent, '1');
});

test('BMC observation distinguishes controller reachability from board-agent availability', async () => {
  const h = harness();
  const status = {provider:'bmc', reachable:true, identity_verified:true, availability:'offline', source:'bmc-inventory'};
  const rack = board('Rack', {alive:false, state:'offline', dev:'', last_dev:'',
    needs_provisioning:true, info:{serial_source:'bmc', identity_status:'provisional'}, management_observation:status});
  await h.poll([rack]);
  const card = h.card('Rack');
  assert.match(card.textContent, /管理代理离线.*仅通过 BMC 观察.*BMC 可达，管理记录已匹配/);
  assert.doesNotMatch(card.textContent, /Redfish|undefined|EEPROM/);
  assert.equal(h.byId('count-online').textContent, '0');
  await h.poll([{...rack, management_observation:{...status, availability:'online'}}]);
  assert.equal(h.card('Rack'), card, 'refresh keeps the existing device card');
  assert.match(card.textContent, /管理代理在线/);
  assert.equal(h.byId('count-online').textContent, '0');
  await h.poll([{...rack, management_observation:{...status, identity_verified:false, availability:'unknown'}}]);
  assert.match(card.textContent, /管理代理状态未知.*BMC 可达，未能匹配管理记录/);
  await h.poll([{...rack, management_observation:{...status, reachable:false, identity_verified:false, availability:'unknown'}}]);
  assert.match(card.textContent, /未确认 BMC 可达/);
  await h.poll([{...rack, management_observation:{...status, checked_at:3}, alive:true, dev:'/dev/ttyUSB0', state:'online'}]);
  assert.match(card.textContent, /在线.*\/dev\/ttyUSB0.*BMC 可达，管理记录已匹配/);
  assert.equal(h.byId('count-online').textContent, '1');
});

test('a recognized ESPHome controller moves from pending to online with its attachment preserved', async () => {
  const h = harness(), port = pending('controller', {dev:'COM7', needs_provisioning:true});
  await h.poll([port]);
  const row = h.card(port.key);
  assert.equal(h.byId('count-pending').textContent, '1');
  await h.poll([{...port, label:'ESPHome · COM7', state:'online', needs_provisioning:false,
    controller:{provider:'esphome-board', slots:[0,1,2,3], power_slots:[0]}}]);
  assert.equal(h.card(port.key), row);
  assert.match(row.textContent, /ESPHome · COM7.*板卡控制器/);
  assert.doesNotMatch(row.textContent, /待识别|USB 临时身份|EEPROM/);
  assert.equal(h.byId('count-online').textContent, '1');
  assert.equal(h.byId('count-pending').textContent, '0');
});

test('USB wiring labels distinguish a live path from registered and historical paths and are searchable', async () => {
  const h = harness(), pico = board('Pico', {connection_id:'attached', usb_wiring:{
    serial:{state:'identified',device:'/dev/ttyUSB0',path:'3-4.2',speed_mbps:12},
    adb:{state:'registered',path:'2-3.3'}, flash:{state:'last_verified',path:'3-4.4.2',mode:'loader'}
  }});
  await h.poll([pico, board('Other')]);
  assert.doesNotMatch(h.cards()[0].textContent, /USB 接线|3-4\.2/);
  const wiring = h.renderWiring('Pico');
  assert.match(wiring.textContent, /串口 · 3-4\.2.*ADB · 2-3\.3 · 仅登记.*刷机口 · 3-4\.4\.2.*当前下载模式未核实/);
  wiring.children[0].click();
  await h.poll([pico, board('Other')]);
  assert.equal(h.renderWiring('Pico').open, true);
  assert.match(wiring.textContent, /USB 总线 3 › 主机端口 4 › 集线器端口 2全速 12 Mb\/s/);
  h.byId('device-search').value = '3-4.4.2';
  h.byId('device-search').emit('input');
  assert.deepEqual(h.order(), ['Pico']);
});

const find = (node, match) => match(node) ? node : node?.children?.map(child => find(child, match)).find(Boolean);
const settle = async () => { for (let i = 0; i < 8; i++) await Promise.resolve(); };

test('port order follows aliases, keeps offline boards in place and shows aliased empty ports', async () => {
  const storage = new Map(), h = harness(storage);
  const ports = {'usb-0:1.4':'A10', 'usb-0:1.1':'A2', 'usb-0:1.2':'A1', 'usb-0:1.9':'B1'};
  // The hub enumerates 1.1 before 1.2, but the case labels them A2 and A1.
  const devices = [
    board('X', {by_path:'usb-0:1.1'}),
    board('Y', {alive:false, state:'offline', by_path:'', last_path:'usb-0:1.2'}),
    board('Z', {by_path:'usb-0:1.4'}),
    board('W', {by_path:'usb-0:3.1'}),
    board('V', {alive:false, state:'offline'}),
    pending('usb-0:2.1'),
  ];
  await h.poll(devices);
  const sort = h.byId('device-sort');
  sort.value = 'port'; sort.emit('change');
  await h.answer('/api/port-aliases', {guarded:true, ports, revision:'r1'});
  assert.deepEqual(h.order(), ['Y', 'X', 'Z', 'pending-usb-0:2.1', 'W', 'V']);
  const rows = h.cards().map(card => card.dataset.orderId ? card.dataset.key : 'empty:' + card.dataset.port);
  assert.deepEqual(rows, ['Y', 'empty:usb-0:1.2', 'X', 'Z', 'empty:usb-0:1.9', 'pending-usb-0:2.1', 'W', 'V']);
  assert.match(h.card('X').textContent, /A2/);
  const empty = h.cards().find(card => card.dataset.port === 'usb-0:1.9');
  assert.match(empty.textContent, /B1.*空接口/);
  // Status filters that exclude offline rows hide empty ports too.
  const filter = h.byId('device-filter');
  filter.value = 'online'; filter.emit('change');
  assert.equal(h.cards().some(card => card.dataset.port), false);
  filter.value = 'all'; filter.emit('change');
  const search = h.byId('device-search');
  search.value = 'b1'; search.emit('input');
  assert.deepEqual(h.cards().map(card => card.dataset.port), ['usb-0:1.9']);
  search.value = ''; search.emit('input');
  // The choice survives a reload, and older pages still read `manual:false`.
  const saved = JSON.parse(storage.get('decklab.device-order.v1'));
  assert.equal(saved.mode, 'port'); assert.equal(saved.manual, false);
  const reopened = harness(storage);
  await reopened.poll(devices);
  assert.equal(reopened.byId('device-sort').value, 'port');
  // A plain move switches to manual order.
  h.move('Z', 'up');
  assert.equal(h.byId('device-sort').value, 'manual');
  assert.equal(h.cards().some(card => card.dataset.port), false);
});

test('the serial wiring row edits the port alias and removing it from an empty port re-sorts', async () => {
  const h = harness();
  await h.poll([board('X', {connection_id:'live', by_path:'usb-0:1.1', usb_wiring:{serial:{state:'identified', device:'/dev/ttyUSB0', attachment:'usb-0:1.1', path:'1-1.1'}}}),
    board('Y', {by_path:'usb-0:1.2'})]);
  const sort = h.byId('device-sort');
  sort.value = 'port'; sort.emit('change');
  await h.answer('/api/port-aliases', {guarded:true, ports:{'usb-0:1.9':'A0'}, revision:'r1'});
  assert.deepEqual(h.cards().map(card => card.dataset.port || card.dataset.key), ['usb-0:1.9', 'X', 'Y']);
  const wiring = h.renderWiring('X');
  const form = find(wiring, node => node.className === 'dev-port-alias');
  assert.ok(form, 'serial row offers the alias editor');
  const input = find(form, node => node.tagName === 'input');
  input.value = ' B2 '; input.emit('input');
  await settle();
  form.emit('submit');
  await h.answer('/api/port-aliases', {guarded:true, ports:{'usb-0:1.9':'A0', 'usb-0:1.1':'B2'}, revision:'r2'});
  assert.deepEqual(h.cards().map(card => card.dataset.port || card.dataset.key), ['usb-0:1.9', 'X', 'Y']);
  assert.match(h.card('X').textContent, /B2/);
  const remove = find(h.cards()[0], node => node.className === 'empty-port-remove');
  remove.click();
  await h.answer('/api/port-aliases', {guarded:true, ports:{'usb-0:1.1':'B2'}, revision:'r3'});
  assert.deepEqual(h.cards().map(card => card.dataset.port || card.dataset.key), ['X', 'Y']);
});

test('viewers without alias access sort by row aliases and see no alias editor', async () => {
  const h = harness();
  await h.poll([board('A', {by_path:'usb-0:1.9', port_alias:'B2', port_addressable:true}),
    board('B', {by_path:'usb-0:1.10', port_alias:'A1', port_addressable:true,
      usb_wiring:{serial:{state:'identified', device:'/dev/ttyUSB1', attachment:'usb-0:1.10'}}})]);
  const sort = h.byId('device-sort');
  sort.value = 'port'; sort.emit('change');
  await h.answer('/api/port-aliases', {}, false);
  assert.deepEqual(h.order(), ['B', 'A']);
  assert.match(h.card('A').textContent, /B2/);
  assert.match(h.card('B').textContent, /A1/);
  assert.equal(find(h.renderWiring('B'), node => node.className === 'dev-port-alias'), undefined);
  // A refused read is not retried on every redraw.
  await h.poll([board('A', {by_path:'usb-0:1.9', port_alias:'B2', port_addressable:true}),
    board('B', {by_path:'usb-0:1.10', port_alias:'A1', port_addressable:true})]);
  assert.equal(h.requests.filter(request => request.url === '/api/port-aliases').length, 0);
});

test('owner numbering assigns the visible interface order', async () => {
  const h = harness();
  await h.poll([board('A', {by_path:'usb-0:1.2', connection_id:'two', port_addressable:true}),
    board('B', {by_path:'usb-0:1.1', connection_id:'one', port_addressable:true})]);
  const sort = h.byId('device-sort');
  sort.value = 'port'; sort.emit('change');
  await h.answer('/api/port-aliases', {guarded:true, ports:{'usb-0:1.1':'1', 'usb-0:1.2':'2'}, revision:'r1'});
  assert.deepEqual(h.order(), ['B', 'A']);
  const reused = h.card('A');
  await h.poll([board('A', {by_path:'usb-0:1.2', connection_id:'new-two', port_addressable:true}),
    board('B', {by_path:'usb-0:1.1', connection_id:'one', port_addressable:true})]);
  assert.equal(h.card('A'), reused);
  const button = h.byId('device-number-ports');
  assert.equal(button.disabled, false);
  button.click();
  const post = h.requests.find(request => request.url === '/api/port-aliases');
  assert.equal(post.method, 'POST');
  assert.deepEqual(JSON.parse(post.body), {action:'number', ports:['usb-0:1.1', 'usb-0:1.2'],
    connection_ids:['one','new-two'], remove_ports:[], revision:'r1'});
  await h.answer('/api/port-aliases', {guarded:true, ports:{'usb-0:1.1':'0', 'usb-0:1.2':'1'}, revision:'r2'});
  const alias = key => find(h.card(key), node => node.className === 'pill port-alias').textContent;
  assert.equal(alias('B'), '0');
  assert.equal(alias('A'), '1');
});

test('numbering is disabled when the visible rows have no addressable port', async () => {
  const h = harness();
  await h.poll([board('A', {by_path:'usb-0:1.1', connection_id:'one', port_addressable:true}),
    board('B', {by_path:'COM7', port_alias:'A3', port_addressable:false})]);
  const sort = h.byId('device-sort');
  sort.value = 'port'; sort.emit('change');
  await h.answer('/api/port-aliases', {guarded:true, ports:{'usb-0:1.1':'A4', 'COM7':'A3'}, revision:'r1'});
  assert.equal(h.byId('device-number-ports').disabled, false);
  // Only the COM-keyed row survives the search, so there is nothing to number.
  const search = h.byId('device-search');
  search.value = 'COM7'; search.emit('input');
  assert.equal(h.byId('device-number-ports').disabled, true);
  h.byId('device-number-ports').click();
  assert.equal(h.requests.some(request => request.method === 'POST'), false);
  search.value = ''; search.emit('input');
  assert.equal(h.byId('device-number-ports').disabled, false);
});

test('numbering stays disabled against a collector that does not advertise addressable ports', async () => {
  // An older collector omits port_addressable and rejects every numbering
  // request with 接口位置无效, so the button must not invite that request.
  const h = harness();
  await h.poll([board('A', {by_path:'usb-0:1.2'}), board('B', {by_path:'usb-0:1.1'})]);
  const sort = h.byId('device-sort');
  sort.value = 'port'; sort.emit('change');
  await h.answer('/api/port-aliases', {guarded:true, ports:{'usb-0:1.1':'1'}, revision:'r1'});
  assert.deepEqual(h.order(), ['B', 'A']);
  assert.equal(h.byId('device-number-ports').disabled, true);
  h.byId('device-number-ports').click();
  assert.equal(h.requests.some(request => request.method === 'POST'), false);
  // Once the collector is upgraded and marks its rows, numbering is offered.
  await h.poll([board('A', {by_path:'usb-0:1.2', connection_id:'two', port_addressable:true}),
    board('B', {by_path:'usb-0:1.1', connection_id:'one', port_addressable:true})]);
  assert.equal(h.byId('device-number-ports').disabled, false);
  h.byId('device-number-ports').click();
  const post = h.requests.find(request => request.method === 'POST');
  assert.deepEqual(JSON.parse(post.body), {action:'number', ports:['usb-0:1.1', 'usb-0:1.2'],
    connection_ids:['one','two'], remove_ports:[], revision:'r1'});
});

test('COM-keyed ports are display-only and excluded from numbering', async () => {
  const h = harness();
  await h.poll([board('A', {by_path:'COM7', port_alias:'A3', port_addressable:false}),
    board('B', {by_path:'usb-0:1.1', connection_id:'one', port_addressable:true})]);
  const sort = h.byId('device-sort');
  sort.value = 'port'; sort.emit('change');
  await h.answer('/api/port-aliases', {guarded:true, ports:{'COM7':'A3', 'usb-0:1.1':'A4'}, revision:'r1'});
  assert.match(h.card('A').title, /Windows 仅以 COM 名定位，此接口不能按别名寻址/);
  assert.equal(find(h.card('A'), node => node.className === 'pill port-alias').textContent, 'A3');
  h.byId('device-number-ports').click();
  const post = h.requests.find(request => request.url === '/api/port-aliases');
  assert.deepEqual(JSON.parse(post.body), {action:'number', ports:['usb-0:1.1'],
    connection_ids:['one'], remove_ports:[], revision:'r1'});
  await h.answer('/api/port-aliases', {guarded:true, ports:{'COM7':'A3', 'usb-0:1.1':'0'}, revision:'r2'});
});

test('history-only aliases are listed individually and cancel sends no request', async () => {
  const h = harness(), sort = h.byId('device-sort');
  const old = (name, path) => board(name, {alive:false, state:'offline', last_path:path, port_addressable:true});
  await h.poll([pending('stale', {port_addressable:true})]);
  sort.value = 'port'; sort.emit('change');
  const devices = Array.from({length:6}, (_, i) => pending('live-' + i, {port_addressable:true}));
  await h.poll([...devices, old('A','p'), old('B','q'), old('C','p'), old('D','live-0')]);
  const ports = {p:'X', q:'Y', spare:'Reserve', 'live-0':'Keep'};
  await h.answer('/api/port-aliases', {guarded:true, ports, revision:'r1'});
  const button = h.byId('device-number-ports');
  let prompt;
  h.context.confirm = text => { prompt = text; return false; };
  button.click();
  assert.match(prompt, /6 个接口编号为 0–5/);
  assert.deepEqual(prompt.split('\n').slice(2), ['「X」 · p', '「Y」 · q']);
  assert.equal(h.requests.length, 0);
  h.context.confirm = () => true;
  button.click(); button.click();
  assert.equal(h.requests.length, 1);
  assert.deepEqual(JSON.parse(h.requests[0].body), {action:'number', revision:'r1',
    ports:devices.map(row => row.by_path), connection_ids:devices.map(row => row.connection_id), remove_ports:['p','q']});
});

test('only the owner can remove an offline alias, and a late read cannot restore it', async () => {
  let now = 0;
  const h = harness(new Map(), class extends Date { static now() { return now; } }), sort = h.byId('device-sort');
  const devices = [board('Old', {alive:false, state:'offline', last_path:'history', port_alias:'Past',
    usb_wiring:{adb:{state:'last_verified', path:'2-3.1', current:false}, flash:{state:'unknown', current:false}}})];
  await h.poll(devices);
  sort.value = 'port'; sort.emit('change');
  await h.answer('/api/port-aliases', {}, false);
  assert.equal(h.cards().length, 1);
  const wiring = h.renderWiring('Old');
  assert.match(wiring.textContent, /ADB · 2-3.1.*刷机口 · 待核实/);
  assert.doesNotMatch(wiring.textContent, /刷机口 · 2-3.1/);
  const previous = {guarded:true, ports:{history:'Past'}, revision:'r1'};
  now += 31000; await h.poll(devices);
  await h.answer('/api/port-aliases', previous);
  now += 31000; await h.poll(devices);
  const lateRead = h.requests.shift();
  const empty = h.cards().find(row => row.dataset.port === 'history');
  find(empty, node => node.className === 'empty-port-remove').click();
  assert.deepEqual(JSON.parse(h.requests[0].body), {port:'history', alias:'', connection_id:'', revision:'r1'});
  await h.answer('/api/port-aliases', {guarded:true, ports:{}, revision:'r2'});
  lateRead(previous); await settle();
  assert.equal(h.cards().length, 1);
  assert.doesNotMatch(h.card('Old').textContent, /Past/);
});

test('an alias draft is discarded on reconnection at the same port', async () => {
  const h = harness(), device = pending('port', {usb_wiring:{serial:{state:'unidentified', path:'2-3'}}});
  await h.poll([device]);
  h.renderWiring(device.key);
  await h.answer('/api/port-aliases', {guarded:true, ports:{port:'Original'}, revision:'r1'});
  const input = () => find(h.renderWiring(device.key), node => node.tagName === 'input');
  const before = input();
  before.value = 'Draft'; before.emit('input'); await settle();
  assert.equal(input().value, 'Draft');
  await h.poll([{...device, connection_id:'new'}]);
  assert.equal(input().value, 'Original');
});

test('old collectors and degraded inventories do not offer guarded numbering', async () => {
  const h = harness(), sort = h.byId('device-sort');
  await h.poll([pending('live', {port_addressable:true})]);
  sort.value = 'port'; sort.emit('change');
  await h.answer('/api/port-aliases', {ports:{old:'Past'}, revision:'r1'});
  assert.equal(h.byId('device-number-ports').disabled, true);
  assert.equal(find(h.grid, node => node.className === 'empty-port-remove'), undefined);
  const next = harness(h.storage);
  await next.poll([pending('live', {port_addressable:true, registry_degraded:true})]);
  await next.answer('/api/port-aliases', {guarded:true, ports:{old:'Past'}, revision:'r1'});
  assert.equal(next.byId('device-number-ports').disabled, true);
  assert.equal(find(next.grid, node => node.className === 'empty-port-remove'), undefined);
});

test('empty inventories keep alias removal blocked until station health recovers', async () => {
  const h = harness(), sort = h.byId('device-sort');
  sort.value = 'port'; sort.emit('change');
  await h.answer('/api/port-aliases', {guarded:true, ports:{spare:'Shelf'}, revision:'r1'});
  const remove = () => find(h.grid, node => node.className === 'empty-port-remove');
  assert.ok(remove());
  for (const state of [true, undefined, false]) {
    h.controller.poll();
    await h.answer('/api/devices?session_activity=1', {devices:[], registry_degraded:state});
    assert.equal(!!remove(), state === false);
  }
});

test('a shared physical USB path stays in the same label when changing modes', async () => {
  const h = harness();
  const device = (adb, flash, flashPath = '2-3.1') => board('CoM', {usb_wiring:{
    adb:{state:adb,path:'2-3.1'}, flash:{state:flash,path:flashPath,mode:'loader'}
  }});
  const wiring = () => h.renderWiring('CoM');
  const summary = () => wiring().children[0].textContent;
  await h.poll([device('verified', 'last_verified', '3-4.1')]);
  const inAdb = summary();
  assert.match(inAdb, /ADB \/ 刷机口 · 2-3\.1/);
  assert.doesNotMatch(wiring().textContent, /3-4\.1|当前下载模式未核实/);
  await h.poll([device('last_verified', 'verified')]);
  assert.equal(summary(), inAdb);
  assert.match(wiring().textContent, /当前 ADB 未核实/);
});

test('workbench displays only three timestamped outputs and current resource values', async () => {
  const h = harness(), now = Math.floor(Date.now()/1000);
  await h.poll([board('A', {recent_output:[
    {text:'old line', at:now-40}, {text:'--- 历史结束 ---', at:now-30},
    {text:'kernel', at:now-20}, {text:'service', at:now-10}, {text:'login:', at:now}
  ], system_usage:{sampled_at:now,source:'ssh',cpu_cores:{used:.64,total:16,models:[
    {name:'X100',count:8,used:.16,percent:2},{name:'A100',count:8,used:.48,percent:6}]},
    memory:{used_kib:2097152,total_kib:8388608}, disk:{used_kib:41943040,total_kib:104857600},
    trend:[[now-60,3,24,40,{X100:1,A100:5}],[now,4,25,40,{X100:2,A100:6}]]}}),
    board('K1', {system_usage:{sampled_at:now,source:'serial',cpu_cores:{used:.3,total:8,models:[{name:'X60',count:8}]}}}),
    board('Unknown core model', {system_usage:{sampled_at:now,cpu_cores:{used:.8,total:4,models:[]}}})]);
  const activity=h.cards()[0].children.find(node => node.className==='device-activity');
  assert.deepEqual(activity.children.map(row=>row.children.at(-1).textContent), ['kernel','service','login:']);
  assert.ok(activity.children.every(row=>row.children[0].tagName==='time' && row.children[0].dateTime));
  const usage=usageCell(h.cards()[0]);
  assert.match(usage.textContent, /X1000\.16 \/ 8 核 · 2%A1000\.48 \/ 8 核 · 6%/);
  assert.doesNotMatch(usage.textContent, /CPU|16 核/);
  assert.match(usage.textContent, /内存2\.0 \/ 8\.0 GiB磁盘 \/40\.0 \/ 100\.0 GiB采样.*SSH/);
  const history = usage.children.find(node=>node.className==='device-usage-history-link');
  assert.equal(history.textContent,'性能历史');
  assert.match(history.children[0].children[0].attributes.href, /#i-cpu-2$/);
  assert.equal(usage.children[0].children.filter(row=>row.children.some(el=>el.tagName==='canvas')).length,4);
  const k1=usageCell(h.cards()[1]);
  assert.match(k1.textContent, /X600\.3 \/ 8 核.*串口/);
  assert.match(usageCell(h.cards()[2]).textContent, /CPU0\.8 \/ 4 核/);
});

test('archived output is displayed with a calendar date for a previous day', async () => {
  const h = harness();
  const previous = new Date(Date.now() - 2 * 86400000);
  await h.poll([board('A', {alive:false,state:'offline',recent_output:[
    {text:'last archived board output',at:previous.getTime()/1000,archived:true},
  ]})]);
  const activity=h.cards()[0].children.find(node => node.className==='device-activity');
  const time=activity.children[0].children[0];
  assert.equal(time.dateTime,previous.toISOString());
  assert.match(time.textContent, /\d.*\d.*\s\d.*:/);
  assert.match(activity.textContent, /last archived board output/);
});

test('only metrics above 80 percent are marked as high usage', async () => {
  const h = harness(), now = Date.now()/1000;
  await h.poll([board('A', {system_usage:{sampled_at:now, cpu:77,
    cpu_cores:{used:12,total:16,models:[{name:'X100',count:8,used:7,percent:87.5},
      {name:'A100',count:8,used:5,percent:62.5}]},
    memory:{percent:80,used_kib:80,total_kib:100},disk:{percent:81,used_kib:81,total_kib:100}}})]);
  const usage = usageCell(h.cards()[0]);
  assert.deepEqual(usage.children[0].children.filter(node=>node.className==='device-usage-high')
    .map(node=>node.children[0].textContent), ['X100','磁盘 /']);
});

test('performance history reads back the exact time and percentage of a selected sample', () => {
  const h = harness(), now = Math.floor(Date.now()/1000);
  h.controller.renderUsageHistory(board('A',{system_usage:{sampled_at:now,
    cpu:9.5, memory:{percent:54.8}, disk:{percent:25},
    trend:[[now-60,6.25,48.3,23.9],[now,9.5,54.8,25]]}}));
  const host = h.byId('d-usage-history');
  const tabs = host.children.find(node=>node.className==='usage-metrics');
  tabs.children.find(node=>node.textContent==='内存').emit('click');
  const body = host.children.find(node=>node.className==='usage-inspector');
  const summary = body.children.find(node=>node.className==='usage-summary');
  const slider = body.children.find(node=>node.className==='usage-history-slider');
  assert.equal(summary.children[0].children[1].textContent,'54.8%');
  slider.value='0';slider.emit('input');
  assert.equal(summary.children[0].children[1].textContent,'48.3%');
  assert.equal(summary.children[0].children[2].dateTime,new Date((now-60)*1000).toISOString());
  assert.match(slider.attributes['aria-valuetext'], /48\.3%$/);
});

test('offline performance history loads longer ranges without applying stale responses', async () => {
  const h = harness(), now = Math.floor(Date.now()/1000);
  const offline = board('A', {alive:false,state:'offline'});
  h.controller.renderUsageHistory(offline);
  const host = h.byId('d-usage-history');
  const select = host.children[0].children[0];
  select.value = 'week';
  select.emit('change');
  assert.match(h.requests[0].url, /key=A&serial=A&range=hour$/);
  assert.match(h.requests[1].url, /key=A&serial=A&range=week$/);
  const week = h.requests.pop(), hour = h.requests.pop();
  const sample = (percent, time) => ({cpu:percent, sampled_at:time, trend:[[time,percent,null,null]]});
  week({start:now-604800, end:now, usage:sample(93.25,now-172800)});
  await new Promise(resolve => setImmediate(resolve));
  hour({start:now-3600, end:now, usage:sample(10,now-600)});
  await new Promise(resolve => setImmediate(resolve));
  const body = host.children.find(node=>node.className==='usage-inspector');
  const summary = body.children.find(node=>node.className==='usage-summary');
  assert.equal(summary.children[0].children[1].textContent,'93.25%');
  assert.equal(summary.children[0].children[2].dateTime,new Date((now-172800)*1000).toISOString());
  assert.equal(host.children[0].children[0].value,'week');
});

test('USB topology shows companion buses once per physical connector and offers a separate Linux view', async () => {
  const h = harness(), dialog = h.byId('usb-topology-dialog');
  dialog.showModal = () => { dialog.open = true; };
  dialog.close = () => { dialog.open = false; };
  const device = (path, product, bindings = [], children = [], speed = 480) =>
    ({path, product, device_number:2, drivers:[], bindings, children, speed_mbps:speed});
  const hubNode = (path, product, children, hub_ports, speed) =>
    ({...device(path, product, [], children, speed), hub_ports});
  const serial = {key:'pico', label:'Pico', serial:'DEMO-001', kind:'serial', device:'/dev/ttyUSB1'};
  const adb = {key:'pico', label:'Pico', kind:'adb', serial:'DEMO-001'};
  const probe = {key:'pico', label:'JTAG', kind:'channel', channel:'probe-rsp', protocol:'rsp', serial:'DEMO-001'};
  const direct = {key:'direct', label:'Direct', kind:'serial', serial:'DEMO-002', device:'/dev/ttyUSB3'};
  const ethernet = Object.assign(device('2-4.1', 'AX88179A'), {network:['enxdock']});
  const offline = Object.assign(device('3-4.3', 'ADB device'), {adb_state:'offline'});
  const billboard = Object.assign(device('2-4.2', 'USB Billboard Device'), {billboard:true, device_number:47});
  const disk = Object.assign(device('2-5', 'USB disk', [], [], 5000), {drivers:['uas']});
  const bluetooth = Object.assign(device('2-6', 'USB radio', [], [], 12), {drivers:['btusb']});
  const reply = {available:true, buses:[{bus:2, children:[
    hubNode('2-3', 'Hub', [
      device('2-3.1', 'FTDI', [serial], [], 12),
      hubNode('2-3.4', 'Internal hub', [hubNode('2-3.4.2', 'Internal hub', [], 2)], 2)
    ], 4),
    hubNode('2-4', 'Dock', [ethernet,billboard], 4, 5000), disk, bluetooth
  ]}, {bus:3, children:[
    hubNode('3-4', 'Companion Hub', [
      device('3-4.2', 'ADB device', [adb, probe], [], 5000), offline,
      hubNode('3-4.4', 'Internal hub', [
        device('3-4.4.1', 'Camera'),
        hubNode('3-4.4.2', 'Internal hub', [device('3-4.4.2.1', 'FTDI', [serial], [], 12)], 2, 5000)
      ], 2, 5000)
    ], 4, 5000),
    hubNode('3-5', 'Dock companion', [], 4),
    device('3-7', 'FTDI', [direct], [], 12),
    device('3-8', 'USB 2.0 storage')
  ]}],
  physical:[
    {kind:'dock', connector:'port0', paths:['2-4','3-5'], network:['enxdock']},
    {kind:'hub', connector:'port1', paths:['2-3','3-4'], downstream_ports:6,
      slots:[['1','2-3.1'], ['2','3-4.2'], ['3','3-4.3'], ['4.1','3-4.4.1'], ['4.2.1','3-4.4.2.1'], ['4.2.2','']]
        .map(([port,device_path]) => ({port, paths:['2-3.'+port,'3-4.'+port], device_path}))},
    {kind:'direct_serial', paths:['3-7']}
  ], port_protocols:{
    '2-3.1':480, '3-4.1':5000, '2-3.3':5000, '3-4.3':480, '3-4.4.2.2':5000,
    '2-4.2':5000, '3-5':5000, '3-7':480, '3-8':480,
  }, recorded:[
    {key:'pico', label:'Pico', serial:'DEMO-001', kind:'flash', path:'2-3.2', state:'last_verified'},
    {key:'old', label:'Old Board', kind:'flash', path:'2-3.3', state:'last_verified'},
    {key:'saved', label:'Saved Board', kind:'adb', path:'2-3.4.2.2', state:'registered'},
    {key:'missing', label:'Missing Hub Board', kind:'flash', path:'2-17.4', state:'last_verified'}
  ]};
  let resolve;
  h.bindUsbTopology(h.byId, route => {
    assert.equal(route, '/api/usb-topology');
    return new Promise(done => { resolve = response => done({ok:true, json:async () => response}); });
  }, key => h.opened.push(key));
  h.byId('b-usb-topology').click();
  resolve(reply);
  await new Promise(done => setImmediate(done));
  const tree = h.byId('usb-topology-tree');
  const physicalPanel = h.byId('usb-topology-physical');
  const physical = h.byId('usb-topology-connections');
  assert.equal(tree.hidden, true);
  assert.equal(tree.textContent, '');
  assert.equal(physicalPanel.hidden, false);
  assert.equal(physical.children.length, 3);
  assert.match(physical.textContent, /带网口的 USB 扩展坞.*enxdock/);
  assert.doesNotMatch(physical.children[0].textContent, /USB 3\.x 口当前走 USB 2\.0/);
  assert.match(physical.children[1].textContent, /USB-C port1.*USB 集线器.*6 个下游端口.*上联速率超高速 5 Gb\/s高速 480 Mb\/s2-3 \/ 3-4/);
  const rows = physical.children[1].children[1].children;
  assert.match(rows[0].textContent, /2-3\.1全速 12 Mb\/s.*Pico · 串口/);
  assert.match(rows[0].textContent, /全速 12 Mb\/s端口能力 USB 3\.x · ≥5 Gb\/s/);
  assert.doesNotMatch(rows[0].textContent, /当前走 USB 2\.0/);
  assert.match(rows[1].textContent, /3-4\.2超高速 5 Gb\/s.*Pico · ADB \/ 刷机口ID pico · SN DEMO-001/);
  const historyBadge = row => row.children.find(el => el.className?.includes('usb-topology-history'));
  assert.equal(historyBadge(rows[1]), undefined);
  assert.deepEqual(Array.from(rows.slice(0,3), row =>
    row.children.find(el=>el.className==='usb-topology-link-speed').dataset.speedTier), ['full','super','high']);
  assert.equal(rows[0].children.find(el=>el.textContent==='2-3.1').title,'USB 总线 2 › 主机端口 3 › 集线器端口 1');
  assert.match(rows[2].textContent, /480 Mb\/s.*ADB 离线/);
  assert.match(rows[2].textContent, /USB 3\.x 口当前走 USB 2\.0若设备支持 USB 3\.x/);
  assert.equal(historyBadge(rows[2]).textContent, 'Old Board · 刷机口');
  assert.match(rows[3].children[0].textContent, /端口 4内置集线器.*2-3\.4.*3-4\.4/);
  const secondTier = rows[3].children[1].children;
  assert.match(secondTier[0].textContent, /端口 1.*3-4\.4\.1.*Camera/);
  assert.match(secondTier[1].children[0].textContent, /端口 2内置集线器.*2-3\.4\.2.*3-4\.4\.2/);
  assert.equal(secondTier[1].children[1].children[1].textContent, '端口 2空闲端口能力 USB 3.x · ≥5 Gb/sSaved Board · ADB');
  assert.ok(historyBadge(secondTier[1].children[1].children[1]));
  assert.match(physical.children[2].textContent, /直连串口.*全速 12 Mb\/s端口能力 USB 2\.0 · 480 Mb\/s.*Direct/);
  assert.doesNotMatch(physical.children[2].textContent, /端口识别为 USB 2\.0/);
  const chips=rows.flatMap(row=>row.children.filter(el=>el.tagName==='button' && el.dataset.boardTone !== undefined));
  assert.equal(chips.length,3);
  assert.match(chips[2].textContent, /JTAG · rsp/);
  assert.equal(chips[0].dataset.boardTone,chips[1].dataset.boardTone);
  assert.equal(chips[0].dataset.boardTone,chips[2].dataset.boardTone);
  const highlighted = chip => chip.className.split(' ').includes('same-board');
  chips[0].emit('mouseenter');
  await Promise.resolve();
  assert.ok(chips.every(highlighted));
  chips[0].emit('mouseleave');
  await Promise.resolve();
  assert.ok(!chips.some(highlighted));
  assert.doesNotMatch(physical.textContent, /Companion Hub|USB 总线|Missing Hub Board/);
  assert.match(h.byId('usb-topology-other-devices').textContent, /USB disk/);
  assert.match(h.byId('usb-topology-other-devices').textContent, /USB 存储驱动 \(uas\).*蓝牙驱动 \(btusb\)/);
  assert.match(h.byId('usb-topology-other-devices').textContent, /端口识别为 USB 2\.0.*先换一个支持 USB 3\.x 的口/);
  h.byId('usb-topology-linux-view').click();
  assert.match(tree.textContent, /USB-C 模式提示设备地址 47/);
  assert.doesNotMatch(tree.textContent, /Pico · 刷机口|上次核实|仅登记/);
  h.byId('usb-topology-physical-view').click();
  h.byId('usb-topology-managed').checked = true;
  h.byId('usb-topology-managed').emit('change');
  assert.equal(physical.children.length, 2);
  const hub = physical.children[0];
  assert.equal(hub.className, 'usb-topology-card');
  assert.equal(hub.children[0].className, 'usb-topology-card-head');
  assert.match(hub.textContent, /内置集线器.*内置集线器.*3-4\.4\.2\.1.*Pico · 串口/);
  assert.doesNotMatch(physical.textContent, /enxdock|Camera|USB disk|Missing Hub Board/);
  assert.match(hub.textContent, /Old Board · 刷机口.*ADB 离线/);
  assert.match(hub.textContent, /端口 2空闲.*Saved Board · ADB/);
  h.byId('usb-topology-linux-view').click();
  assert.equal(physicalPanel.hidden, true);
  assert.equal(tree.hidden, false);
  const busCards=tree.children[0].children;
  assert.ok(busCards.every(bus=>bus.className===hub.className && bus.children[0].className===hub.children[0].className));
  const roots=busCards.flatMap(bus=>bus.children[1].children);
  assert.deepEqual(Array.from(roots,n=>n.dataset.tone),[hub.dataset.tone,hub.dataset.tone,'2']);
  assert.match(tree.textContent, /USB 总线 2.*2-3.*Hub.*2-3\.1全速 12 Mb\/s.*FTDI.*Pico · 串口 · \/dev\/ttyUSB1.*USB 总线 3.*3-4.*Companion Hub.*Pico · ADB/);
  assert.doesNotMatch(tree.textContent, /Camera|Missing Hub Board/);
  assert.match(tree.textContent, /2-3\.3空闲端口能力 USB 3\.x · ≥5 Gb\/sOld Board · 刷机口/);
  h.byId('usb-topology-physical-view').click();
  const findButton = node => node.tagName === 'button' ? node : node.children?.map(findButton).find(Boolean);
  findButton(physical).click();
  assert.equal(dialog.open, false);
  assert.deepEqual(h.opened, ['pico']);
  h.byId('b-usb-topology').click();
  h.byId('usb-topology-close').click();
  resolve(reply);
  await new Promise(done => setImmediate(done));
  assert.equal(physical.textContent, '');
});

test('USB throughput is opt-in and a late sample cannot update a closed view', async () => {
  const h = harness(), dialog = h.byId('usb-topology-dialog'), calls = [];
  dialog.showModal = () => { dialog.open = true; };
  dialog.close = () => { dialog.open = false; dialog.emit('close'); };
  h.bindUsbTopology(h.byId, route => new Promise(resolve => {
    calls.push({route, reply: value => resolve({ok:true,json:async () => value})});
  }), () => {});
  h.byId('b-usb-topology').click();
  assert.equal(calls.length, 1);
  calls.shift().reply({available:true, recorded:[], buses:[{bus:2, children:[
    {path:'2-3', instance:'12:7', device_number:7, product:'Hub', bindings:[], drivers:[], children:[], speed_mbps:5000}
  ]}], physical:[{kind:'hub', connector:'port0', paths:['2-3']}]});
  await new Promise(done => setImmediate(done));
  assert.equal(calls.length, 0);
  const toggle = h.byId('usb-throughput-toggle');
  const panel = h.byId('usb-topology-connections');
  const originalCard = panel.children[0];
  toggle.click();
  assert.equal(calls[0].route, '/api/usb-throughput');
  calls.shift().reply({available:true, dropped:0, devices:{
    '2-3':{instance:'12:7',tx_bytes_per_second:32000000,rx_bytes_per_second:1200000}}});
  await new Promise(done => setImmediate(done));
  assert.match(panel.textContent, /发送 32 MB\/s · 接收 1\.2 MB\/s/);
  assert.equal(panel.children[0], originalCard, 'sampling updates only its existing label');
  toggle.click();
  toggle.click();
  h.byId('usb-topology-close').click();
  calls.shift().reply({available:true, dropped:0, devices:{
    '2-3':{instance:'12:7',tx_bytes_per_second:64000000,rx_bytes_per_second:0}}});
  await new Promise(done => setImmediate(done));
  assert.equal(toggle.attributes['aria-pressed'], 'false');
  assert.doesNotMatch(panel.textContent, /64 MB\/s/);
});

test('search matches the visible temporary label and the historical serial port', async () => {
  const h = harness();
  const named = pending('p1', {attachment_label: '工位样板'});
  await h.poll([named, board('A', {state: 'offline', alive: false, last_dev: 'COM9'})]);
  const search = h.byId('device-search');
  search.value = ' 工位 '; search.emit('input');
  assert.deepEqual(h.order(), [named.key]);
  search.value = 'com9'; search.emit('input');
  assert.deepEqual(h.order(), ['A']);
});

test('long press reorders a device while polling preserves pending and active gestures', async () => {
  const h = harness();
  await h.poll([board('A'), board('B'), board('C')]);
  const originalCard = h.cards()[0], source = h.card('C');
  h.pointer('pointerdown', 50, 230, source);
  await h.poll([board('A'), board('B'), board('C'), board('D')]);
  assert.equal(h.cards()[0], originalCard, 'a pending press must keep its DOM');
  assert.equal(h.hold(), true);
  assert.equal(h.doc.body.children[0].textContent, 'C');
  h.pointer('pointermove', 50, 25);
  assert.deepEqual(h.order(), ['C', 'A', 'B']);
  assert.equal(h.cards()[1], originalCard, 'preview moves existing elements');
  h.pointer('pointerup', 50, 25);
  assert.deepEqual(h.order(), ['C', 'A', 'B', 'D']);
  h.card('C').emit('click', {detail:1});
  assert.deepEqual(h.opened, []);
  assert.ok(h.card('C').focused);
});

test('touch tap and scroll keep working and holding previews without saving until release', async () => {
  const h = harness();
  await h.poll([board('A'), board('B'), board('C')]);
  const initial = h.storage.get('decklab.device-order.v1'), source = h.card('C');
  function touch(phase, y, target = h.grid) {
    const touches = [{identifier:10,clientX:50,clientY:y}];
    return target.emit(phase, {touches, changedTouches:touches});
  }
  touch('touchstart', 230, source);
  assert.equal(touch('touchmove', 190).prevented, undefined);
  assert.equal(h.hold(), false, 'scroll cancels the hold before activation');
  touch('touchstart', 230, source);
  assert.equal(touch('touchend', 230).prevented, undefined);
  source.emit('click', {detail:1});
  assert.deepEqual(h.opened, ['C']);

  touch('touchstart', 230, source);
  assert.equal(h.hold(), true);
  assert.equal(touch('touchmove', 10).prevented, true);
  assert.deepEqual(h.order(), ['C','A','B']);
  assert.equal(h.storage.get('decklab.device-order.v1'),initial);
  assert.equal(touch('touchend', 10).prevented,true);
  assert.deepEqual(JSON.parse(h.storage.get('decklab.device-order.v1')).ids,['board:C','board:A','board:B']);
});

test('Escape and release outside the list cancel without saving', async () => {
  const h=harness();await h.poll([board('A'),board('B'),board('C')]);
  const initial=h.storage.get('decklab.device-order.v1');
  h.pointer('pointerdown',50,225,h.card('C')); h.hold();
  h.pointer('pointermove',50,25);
  assert.deepEqual(h.order(),['C','A','B']);
  h.doc.emit('keydown',{key:'Escape'});
  assert.deepEqual(h.order(),['A','B','C']);
  h.pointer('pointerdown',50,25,h.card('A')); h.hold();
  h.pointer('pointermove',50,275);
  assert.deepEqual(h.order(),['B','C','A']);
  h.pointer('pointerup',599,275);
  assert.deepEqual(h.order(),['A','B','C']);
  assert.equal(h.storage.get('decklab.device-order.v1'),initial);
});

test('filtered preview preserves hidden slots and horizontal layouts use the x midpoint', async () => {
  const h=harness();await h.poll([board('A',{label:'group-A'}),board('B'),board('C',{label:'group-C'}),board('D')]);
  h.byId('device-search').value='group';h.byId('device-search').emit('input');
  h.cards()[0].rect={top:0,bottom:100,height:100,left:0,right:100,width:100};
  h.cards()[1].rect={top:0,bottom:100,height:100,left:110,right:210,width:100};
  h.pointer('pointerdown',50,50,h.card('A')); h.hold();
  h.pointer('pointermove',200,10);
  assert.deepEqual(h.order(),['C','A']);
  h.pointer('pointerup',200,10);
  h.byId('device-search').value='';h.byId('device-search').emit('input');
  assert.deepEqual(h.order(),['C','B','A','D']);
});

test('external drops and corrupted or unavailable browser storage cannot break discovery', async () => {
  const badStorage = new Map([['decklab.device-order.v1', '{malformed'], ['decklab.device-filter.v1', 'unknown']]);
  const h = harness(badStorage);
  await h.poll([board('A'), board('B')]);
  assert.equal(h.byId('device-filter').value, 'all');
  h.cards()[0].emit('drop', { dataTransfer: { getData: () => 'board:B' } });
  assert.deepEqual(h.order(), ['A', 'B']);
  const unavailable = { get: () => { throw new Error('private'); }, set: () => { throw new Error('private'); } };
  const privatePage = harness(unavailable);
  await privatePage.poll([board('A'), board('B')]);
  privatePage.move('B', 'up');
  assert.deepEqual(privatePage.order(), ['B', 'A']);
  const filter = privatePage.byId('device-filter');
  filter.value = 'pending'; filter.emit('change');
  assert.deepEqual(privatePage.order(), []);
  await privatePage.poll([board('A'), pending('usb')]);
  assert.deepEqual(privatePage.order(), ['pending-usb']);
});

test('device shortcut capture ignores IME and AltGraph, and protects editable targets and modal dialogs', () => {
  const key = 'decklab.device-shortcuts.v1';
  const storage = new Map([[key, JSON.stringify({prev:'Alt+Shift+1', next:'Ctrl+P', number:'Alt+Shift'})]]);
  const h = harness(storage), jumps = [];
  h.bindShortcuts((direction, position) => jumps.push([direction,position]));
  h.doc.querySelector = () => null;
  const press = extra => h.doc.emit('keydown', {code:'ArrowRight', key:'ArrowRight', altKey:true, shiftKey:true,
    target:{closest:() => null}, stopImmediatePropagation() { this.stopped = true; }, ...extra});
  for (const flags of [{isComposing:true}, {keyCode:229}, {getModifierState:name=>name==='AltGraph'},
    {target:{closest:selector=>selector.includes('textarea')}}, {target:{closest:()=>null,isContentEditable:true}}]) {
    assert.equal(press(flags).prevented, undefined);
  }
  h.doc.querySelector = () => true;
  assert.equal(press({}).prevented, undefined);
  assert.deepEqual(jumps, []);
  h.doc.querySelector = () => null;
  assert.equal(press({}).stopped, true, 'conflicting saved bindings fall back to defaults');
  assert.equal(press({repeat:true}).prevented, true);
  press({code:'Digit3', key:'#'});
  assert.deepEqual(jumps, [[1,null], [0,2]]);
});

test('unavailable browser storage leaves the active shortcut unchanged after a failed save', () => {
  const storage = {get() { throw new Error('storage disabled'); }, set() { throw new Error('storage disabled'); }};
  const h = harness(storage), dialog = h.byId('device-shortcuts');
  dialog.showModal = () => { dialog.open = true; };
  function byId(node, id) {
    if (node.attributes?.id === id) return node;
    for (const child of node.children || []) { const found = byId(child, id); if (found) return found; }
  }
  h.bindShortcuts(() => assert.fail('capturing a shortcut must not navigate'));
  h.byId('b-shortcuts').click();
  byId(dialog,'shortcut-prev').click();
  h.doc.emit('keydown', {key:'p', code:'KeyP', ctrlKey:true, stopImmediatePropagation() {}});
  assert.equal(byId(dialog,'shortcuts-status').textContent, '浏览器未能保存快捷键');
  byId(dialog,'shortcut-prev').emit('blur');
  assert.equal(byId(dialog,'shortcut-prev').textContent, 'Alt + Shift + ←');
});

(async function () {
  for (const [name, run] of tests) { await run(); console.log('ok - ' + name); }
  console.log(tests.length + ' device order tests passed');
})().catch(error => { console.error(error); process.exitCode = 1; });
