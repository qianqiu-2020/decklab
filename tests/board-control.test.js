'use strict';
const {readAsset} = require('./browser_assets');
const assert = require('node:assert/strict');
const vm = require('node:vm');
const {prepareElements, loadPreact} = require('./preact-dom');
const source = ['tasks.js', 'board-control.js'].map(name => readAsset('static/' + name).toString()).join('\n');
class Element {
  constructor(tag = 'div') {
    this.tagName = tag; this.events = {}; this.children = []; this.text = ''; this.value = '';
    this.hidden = false; this.disabled = false; this.onclick = null;
  }
  set textContent(value) { this.text = value; this.children = []; }
  get textContent() { return this.text + this.children.map(node => node.textContent).join(''); }
  appendChild(child) { return this.insertBefore(child, null); }
  insertBefore(child, before) {
    if (before === child) return child;
    child.parentNode?.removeChild(child);
    const at = this.children.indexOf(before);
    this.children.splice(at < 0 ? this.children.length : at, 0, child);
    child.parentNode = this;
    return child;
  }
  setAttribute(name, value) { this[name] = value; }
  removeAttribute(name) { delete this[name]; }
  addEventListener(name, fn) { this.events[name] = fn; }
  removeEventListener(name) { delete this.events[name]; }
  click() { if (!this.disabled) this.events.click?.call(this, {type:'click', target:this, currentTarget:this}); }
  close() { this.open = false; }
  showModal() { this.open = true; }
}
prepareElements(Element);
const drain = async () => { for (let i = 0; i < 12; i++) await Promise.resolve(); };
function replySubmission(request, task) {
  const {request_id, kind, serial, connection_id} = request.body;
  request.reply({task:{request_id, kind, targets:[{serial, connection_id}], ...task}});
}
function harness({owner = false} = {}) {
  const nodes = new Map(), requests = [], notices = [], shown = [], receipted = [], bindings = [];
  function find(node, id) {
    if (node?.id === id) return node;
    for (const child of node?.children || []) {
      const found = find(child, id);
      if (found) return found;
    }
  }
  function get(id) {
    for (const host of ['board-control-dialog', 'board-power-launcher', 'board-slot-launcher']) {
      const field = find(nodes.get(host), id);
      if (field) return field;
    }
    if (!nodes.has(id)) nodes.set(id, new Element());
    return nodes.get(id);
  }
  const sandbox = {window:{crypto:require('node:crypto').webcrypto}, URLSearchParams, document:{createElement:tag => new Element(tag),
    createElementNS:(_, tag) => new Element(tag)}, setTimeout() {}};
  loadPreact(sandbox); sandbox.window.preact = sandbox.preact;
  vm.runInNewContext(source, sandbox);
  let ctx = {key: 'A', serial: 'SN-A', connectionId: 'A1'};
  const control = sandbox.window.DeckLabBoardControl.create({byId: get, getView: () => ctx,
    canBind: () => owner,
    openSlots: (serial, pending) => bindings.push([serial, pending]),
    notice: (message, view, id) => { notices.push(message); receipted.push([view.key, id]); },
    openTaskDetails: (view, id) => shown.push([view.key, id]),
    fetch: (url, options) => new Promise((resolve, reject) => requests.push({url, reject, body: options && options.body && JSON.parse(options.body),
      reply: data => resolve({ok: true, json: () => Promise.resolve(data)})}))});
  return {get, requests, notices, shown, receipted, bindings, control, owner(value) { owner = value; },
    switchView(value) { ctx = value; }, select(value) { ctx = value; control.refresh(ctx); }, ctx};
}
(async () => {
  const degraded = harness({owner:true});
  degraded.select(degraded.ctx);
  degraded.select({...degraded.ctx, registryDegraded:true});
  degraded.requests[0].reply({supported:true, actions:['reset']}); await drain();
  assert.equal(degraded.get('b-board-control').hidden, true);
  assert.equal(degraded.get('b-board-slot-bind').hidden, true);
  degraded.select(degraded.ctx);
  assert.equal(degraded.requests.length, 2);
  const h = harness(); h.control.refresh(h.ctx);
  assert.equal(h.requests.length, 1); assert.equal(h.requests[0].body, undefined);
  h.select({key: 'B', serial: 'SN-B', connectionId: 'B1'});
  h.requests[0].reply({supported: true, actions: ['reset']}); await drain();
  assert.equal(h.get('b-board-control').hidden, true, 'stale capabilities stay hidden');
  h.requests[1].reply({supported: true, actions: ['reset', 'enter-download', 'flash'],
    routes:{reset:['esphome-board','home-assistant'], 'enter-download':['esphome-board']}}); await drain();
  h.get('b-board-control').click();
  assert.equal(h.get('board-control-dialog').open, true);
  assert.equal(h.get('board-control-target').textContent, 'SN-B');
  assert.equal(h.get('board-control-reset').hidden, false);
  assert.equal(h.get('board-control-enter-download').hidden, false);
  assert.equal(h.get('board-control-reset-route').textContent, 'USB 串口 · 备用 Home Assistant（网络）');
  assert.equal(h.get('board-control-enter-download-route').textContent, 'USB 串口');
  assert.equal(h.get('board-control-power-off').hidden, true);
  assert.equal(h.requests.length, 2, 'opening confirmation sends no mutation');
  h.get('board-control-reset').click(); h.get('board-control-enter-download').click();
  assert.equal(h.requests.length, 3, 'double click only submits once');
  assert.equal(h.requests[2].body.serial, 'SN-B');
  assert.equal(h.requests[2].body.connection_id, 'B1');
  assert.equal(h.requests[2].body.kind, 'hardware-reset');
  h.select({key: 'C', serial: 'SN-C', connectionId: 'C1'});
  assert.equal(h.get('board-control-dialog').open, false);
  h.get('board-control-status').textContent = 'new board';
  replySubmission(h.requests[2], {id:'task-B', state:'completed', result:{control_result:'acknowledged'}}); await drain();
  assert.equal(h.get('board-control-status').textContent, 'new board', 'late task receipt cannot update another target');
  assert.deepEqual(h.notices, [], 'late task receipt cannot announce success on another board');

  const next = harness(); next.control.refresh(next.ctx);
  next.requests[0].reply({supported: true, actions: ['enter-download']}); await drain();
  next.get('b-board-control').click();
  next.get('board-control-enter-download').click();
  assert.match(next.requests[1].body.request_id, /^[a-f0-9]{32}$/);
  replySubmission(next.requests[1], {id: 'download', state: 'running', outcome:'issued', result: {
    control:{provider:'esphome-board', transport:'home-assistant'},
  }}); await drain();
  assert.equal(next.get('board-control-dialog').open, true, 'wait for the controller receipt');
  assert.equal(next.get('board-control-status').textContent, '实际通路 · Home Assistant（网络） · 正在执行…');
  next.requests[2].reply({task: {id: 'download', state: 'completed', result: {
    control_result: 'acknowledged', control: {provider:'esphome-board', transport:'home-assistant'},
  }}}); await drain();
  assert.equal(next.get('board-control-dialog').open, false, 'success closes the dialog');
  assert.deepEqual(next.notices, ['Home Assistant（网络） · 控制请求已确认，请查看终端启动输出。']);
  assert.deepEqual(next.receipted, [['A', 'download']]);

  next.get('b-board-control').click();
  next.get('board-control-enter-download').click();
  assert.notEqual(next.requests[3].body.request_id, next.requests[1].body.request_id, 'each new user confirmation is a distinct task');
  replySubmission(next.requests[3], {id:'failed', state:'failed', error:'controller unavailable'}); await drain();
  next.control.refresh(next.ctx);
  assert.equal(next.get('board-control-dialog').open, true);
  assert.equal(next.get('board-control-status').textContent, 'controller unavailable任务详情');
  next.get('board-control-status').children.find(node => node.tagName === 'button').click();
  assert.deepEqual(next.shown, [['A', 'failed']]);
  assert.equal(next.get('board-control-enter-download').disabled, true);
  next.get('board-control-close').click();
  next.control.refresh(next.ctx);
  next.requests[4].reply({supported: true, actions: ['reset']}); await drain();
  next.get('b-board-control').click();
  next.get('board-control-reset').click();
  next.requests[5].reject(new Error('connection closed')); await drain();
  const requestId = next.requests[5].body.request_id;
  assert.equal(next.requests[6].url, '/api/task?key=A&serial=SN-A&connection_id=A1&request_id=' + requestId);
  next.requests[6].reject(new Error('lookup unavailable')); await drain();
  assert.equal(next.get('board-control-dialog').open, true);
  assert.equal(next.get('board-control-status').textContent, '提交结果未知，请先在任务中检查记录。请求编号 ' + requestId);

  const slots = harness();
  slots.control.refresh(slots.ctx);
  slots.requests[0].reply({supported: true, actions: ['reset', 'enter-download', 'power-on', 'power-off'],
    wiring: {name:'Fixture controller', number:0, revision:'fixture-0'}});
  await drain();
  slots.get('b-board-control').click();
  assert.equal(slots.get('board-control-power-on').hidden, false);
  assert.equal(slots.get('board-control-power-off').hidden, false);
  for (const number of [1, 2, 3]) {
    slots.select({key: 'board-' + number, serial: 'SN-' + number, connectionId: 'conn-' + number});
    slots.requests[number].reply({supported: true, actions: ['reset', 'enter-download'],
      wiring: {name:'Fixture controller', number}});
    await drain();
    slots.get('b-board-control').click();
    assert.equal(slots.get('board-control-power-on').hidden, true);
    assert.equal(slots.get('board-control-power-off').hidden, true);
  }
  assert.equal(slots.requests.length, 4, 'each slot only queries its own capabilities');
  slots.get('board-control-reset').click();
  replySubmission(slots.requests[4], {id:'uart-write', state:'completed', result:{
    control_result:'written', control:{provider:'esphome-board', transport:'serial'},
  }});
  await drain();
  assert.deepEqual(slots.notices, ['USB 串口 · 串口命令已写入，尚未收到控制器确认。']);

  const binding = harness({owner:true});
  binding.control.refresh(binding.ctx);
  binding.requests[0].reply({supported:true, actions:['reset'], slot_handoff:true,
    wiring:{name:'<board controller>', number:0, revision:'current-revision'}});
  await drain();
  binding.get('b-board-control').click();
  assert.equal(binding.get('board-control-target').textContent, 'SN-A · <board controller> / 0');
  assert.equal(binding.get('board-slot-bind').textContent, '确认换板接线');
  binding.get('board-slot-bind').click();
  assert.deepEqual(binding.bindings, [['SN-A', null]]);
  const retired = binding.get('board-control-reset');
  binding.owner(false);
  retired.click(); binding.get('board-slot-bind').click();
  assert.equal(binding.requests.length, 1, 'permission changes invalidate the open dialog immediately');
  assert.equal(binding.bindings.length, 1);
  binding.owner(true);
  binding.switchView({...binding.ctx, connectionId:'A2'});
  retired.click();
  assert.equal(binding.requests.length, 1, 'a changed generation must not reuse the old wiring revision');
  binding.select({key:'pending', serial:'', connectionId:'C2'});
  binding.get('b-board-slot-bind').click();
  assert.deepEqual(JSON.parse(JSON.stringify(binding.bindings.at(-1))), ['', {key:'pending', connection_id:'C2'}]);
  assert.equal(binding.requests.length, 1, 'a pending port can enter the slot editor without controlling hardware');

  const bmc = harness({owner:true});
  const bmcCaps = {supported:true, actions:['reset']};
  bmc.control.refresh(bmc.ctx);
  bmc.requests[0].reply({...bmcCaps, management:{provider:'bmc'}});
  await drain();
  bmc.get('b-board-control').click();
  assert.equal(bmc.get('board-control-management').textContent, '等待 BMC 观测');
  bmc.requests[1].reply({...bmcCaps, management:{
    provider:'bmc', reachable:true, identity_verified:true, availability:'offline'}});
  await drain();
  assert.equal(bmc.get('board-control-management').textContent, 'BMC 可达，管理记录已匹配 · 管理代理离线');
  bmc.get('board-control-close').click();
  bmc.get('b-board-control').click();
  bmc.select({key:'other', serial:'SN-B', connectionId:'BMC-B'});
  bmc.requests[2].reply({...bmcCaps, management:{
    provider:'bmc', reachable:true, identity_verified:false, availability:'unknown'}});
  bmc.requests[3].reply(bmcCaps);
  await drain();
  bmc.get('b-board-control').click();
  assert.equal(bmc.get('board-control-management').textContent, '', 'late BMC data stays scoped to its original board');

  const shared = harness();
  shared.control.refresh(shared.ctx);
  shared.requests[0].reply({supported:true, actions:['reset'], wiring:{name:'Fixture', number:0, revision:'revision-1'}});
  await drain();
  shared.get('b-board-control').click();
  const oldReset = shared.get('board-control-reset');
  shared.switchView({...shared.ctx, sid:'adb-session'});
  shared.control.refresh({...shared.ctx, sid:'adb-session'});
  assert.equal(shared.get('board-control-dialog').open, true, 'switching terminals on the same connection keeps the target');
  oldReset.click();
  assert.equal(shared.requests[1].body.wiring_revision, 'revision-1');
  shared.control.close(); shared.get('b-board-control').click();
  assert.equal(shared.get('board-control-dialog').open, false, 'closing an in-flight action does not let it submit twice');
  shared.select({...shared.ctx, key:'renamed'});
  shared.requests[2].reply({supported:true, actions:['reset']});
  await drain();
  shared.get('b-board-control').click();
  assert.equal(shared.get('board-control-dialog').open, false, 'renaming the same connection preserves an outstanding action');
  replySubmission(shared.requests[1], {id:'finished', state:'completed', result:{control_result:'acknowledged'}});
  await drain();
  shared.get('b-board-control').click();
  oldReset.click();
  assert.equal(shared.requests.length, 3, 'a detached button cannot issue an action from the new dialog');

  console.log('ok - board control closes on success, retains failures, and preserves target scope and submits each direct action once');
})().catch(error => { console.error(error); process.exitCode = 1; });
