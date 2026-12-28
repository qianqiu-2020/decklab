'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const vm = require('node:vm');
const path = require('node:path');
const code = fs.readFileSync(path.join(__dirname, '../native/mcp-gateway/internal/desktopentry/open.js'), 'utf8');
const script = new vm.Script(code.replace('export function desktopOpen', 'function desktopOpen'));

// One origin, separate page globals. Control delivery and timeouts independently
// so races do not depend on the test machine or the browser's focus policy.
function browser() {
  const pending = [], peers = new Set(), timers = new Map();
  let now = 10000, next = 0;
  class Channel {
    constructor(name) { this.name = name; peers.add(this); }
    close() { peers.delete(this); }
    postMessage(data) {
      for (const tab of peers) {
        if (tab !== this && tab.name === this.name) pending.push(() => peers.has(tab) && tab.onmessage({data}));
      }
    }
  }
  function deliver() {
    let budget = 100;
    while (pending.length) {
      assert.ok(--budget, 'broadcast loop');
      pending.shift()();
    }
  }
  function tick(ms) {
    now += ms;
    for (const [id, timer] of timers) {
      if (timer.at <= now && timers.delete(id)) timer.callback();
    }
  }
  function tab(options = {}) {
    const handlers = {};
    const on = (name, fn) => { handlers[name] = fn; };
    const status = {starts:0, closes:0, active:options.active !== false};
    const location = {hash:options.hash ?? '#decklab-open', pathname:'/', search:'?setup=wiring'};
    const history = {length:options.length || 1, replaceState(_, __, url) { status.replaced = url; }};
    const win = {location, BroadcastChannel:Channel, opener:options.opener, focus() {}, addEventListener:on,
      close() { status.closes++; if (!options.deny) win.closed = true; }};
    win.top = options.frame ? {} : win;
    const document = {title:'DeckLab', documentElement:{lang:'en'}, addEventListener:on,
      createElement:() => ({style:{}, append(...items) { status.choice = items.at(-1); },
        showModal() { status.notice = true; }, remove() { status.notice = false; }}),
      body:{append() {}}};
    const navigator = {userActivation:{hasBeenActive:false}};
    const context = vm.createContext({window:win, location, history, navigator, document,
      BroadcastChannel:options.block ? class { constructor() { throw Error('unsupported'); }} : Channel,
      performance:{getEntriesByType:() => [{type:options.nav || 'navigate'}]},
      setTimeout(callback, ms) { timers.set(++next, {at:now + ms, callback}); return next; },
      clearTimeout:id => timers.delete(id), Date:{now:() => now}, Math:{random:() => options.random ?? ++next / 100}});
    script.runInContext(context);
    context.desktopOpen(options.page || 'workbench', () => { status.starts++; return () => status.active; });
    return Object.assign(status, {handlers, document, navigator});
  }
  return {tab, deliver, tick};
}

{
  const {tab, deliver, tick} = browser();
  const first = tab({random:0.9}), second = tab({random:0.1}), third = tab({random:0.7});
  deliver(); tick(500);
  const tabs = [first, second, third];
  assert.equal(tabs.filter(t => t.starts === 1 && !t.closes).length, 1);
  assert.equal(tabs.filter(t => t.closes === 1 && !t.starts).length, 2);
  assert.ok(tabs.every(t => t.replaced === '/?setup=wiring'));
  const winner = tabs.find(t => t.starts);
  winner.handlers.pagehide();
  const retry = tab(); deliver(); tick(500);
  assert.equal(retry.starts, 1);
  retry.handlers.pagehide();
  winner.handlers.pageshow({persisted:true});
  const duplicate = tab(); deliver();
  assert.equal(duplicate.closes, 1);
  assert.equal(winner.starts, 1);
}
{
  const {tab, deliver, tick} = browser();
  const original = tab({hash:''});
  for (const option of [{hash:''}, {hash:'#log'}, {opener:{}}, {length:2}, {frame:true},
    {nav:'reload'}, {nav:'back_forward'}, {block:true}, {page:'login'}, {page:'setup'}]) {
    const manual = tab(option); deliver(); tick(500);
    assert.equal(manual.starts, 1);
    assert.equal(manual.closes, 0);
    if (option.hash !== undefined) assert.equal(manual.replaced, undefined);
  }
  const edited = tab();
  edited.navigator.userActivation.hasBeenActive = true;
  deliver(); tick(500);
  assert.equal(edited.closes, 0);
  assert.equal(edited.starts, 1);
  assert.equal(original.closes, 0);
}
{
  const {tab, deliver, tick} = browser();
  const old = tab({hash:'', active:false});
  const fresh = tab(); deliver(); tick(500);
  assert.equal(fresh.starts, 1, 'a shared or unavailable tab must not block the local workbench');
  old.handlers.pagehide();
  fresh.document.hidden = true;
  fresh.handlers.visibilitychange(); tick(3000);
  const blocked = tab({deny:true}); deliver();
  assert.ok(blocked.notice);
  assert.equal(fresh.document.title, '● DeckLab');
  tick(3000);
  assert.equal(blocked.closes, 1);
  assert.equal(blocked.starts, 0);
  blocked.choice.onclick();
  assert.equal(blocked.starts, 1);
  assert.equal(blocked.notice, false);
  fresh.document.hidden = false;
  fresh.handlers.visibilitychange();
  assert.equal(fresh.document.title, 'DeckLab');
}
