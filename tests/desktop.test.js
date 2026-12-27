'use strict';
const {readAsset} = require('./browser_assets');
const vm = require('vm'), assert = require('assert');
const {prepareElements, loadPreact} = require('./preact-dom');
const tick = () => new Promise(resolve => setImmediate(resolve));
const pause = ms => new Promise(resolve => setTimeout(resolve, ms));
const cleanup = [];
function fixture(configuration = {}) {
  const nodes = {}, calls = [], sockets = [], displays = [], keyboards = [], listeners = {}, intervals = [];
  const document = {activeElement: null, hidden: false, fullscreenElement: null,
    addEventListener(name, fn) { (listeners[name] ||= []).push(fn); },
    querySelectorAll() { return []; },
    createElement(tag) { return new Element(tag); },
    createElementNS(namespace, tag) { const node = new Element(tag); node.namespaceURI = namespace; return node; },
    exitFullscreen() { this.fullscreenElement = null; return Promise.resolve(); }};
  class Element {
    constructor(tag, id) {
      this.tagName = tag; this.children = []; this.id = id; this.listeners = {}; this.hidden = false; this.value = ''; this.textContent = '';
      this.onclick = this.onchange = this.oninput = null;
      this.checked = this.disabled = this.open = false; this.dataset = {};
      this.attributes = {}; this.width = 640; this.height = 480; this.clientWidth = 400; this.clientHeight = 200;
      const classes = new Set(); this.classList = {toggle: (x, on) => on ? classes.add(x) : classes.delete(x), contains: x => classes.has(x)};
    }
    get parentElement() { return this.parentNode || null; }
    get id() { return this._id; }
    set id(value) { this._id = value; if (value) nodes[value] = this; }
    set textContent(value) { this.text = value; this.children = []; }
    get textContent() { return String(this.text || '') + this.children.map(x=>x.textContent).join(''); }
    appendChild(child) { return this.insertBefore(child, null); }
    insertBefore(child, before) {
      if (child === before) return child;
      if (child.parentNode) child.parentNode.removeChild(child);
      this.children.splice(before ? this.children.indexOf(before) : this.children.length, 0, child);
      child.parentNode = this;
      return child;
    }
    remove() { if (this.parentNode) this.parentNode.removeChild(this); }
    addEventListener(name, fn) { (this.listeners[name] ||= []).push(fn); }
    removeEventListener(name, fn) { this.listeners[name] = (this.listeners[name] || []).filter(x => x !== fn); }
    setAttribute(name, value) { this.attributes[name] = value; if (name === 'id') this.id = value; }
    getAttribute(name) { return this.attributes[name] ?? null; }
    removeAttribute(name) { delete this.attributes[name]; }
    cloneNode() { return new Element(this.tagName, this.id); }
    replaceWith(next) { nodes[this.id] = next; }
    getBoundingClientRect() { return {left: 0, top: 0, width: 200, height: 100}; }
    focus() { document.activeElement = this; this.fire('focus'); }
    select() { this.selected = true; }
    setPointerCapture(id) { this.capture = id; }
    hasPointerCapture(id) { return this.capture === id; }
    releasePointerCapture(id) { if (this.capture === id) this.capture = null; }
    contains(node) { return this.id === 'desktop-panel' && node.id === 'desktop-image'; }
    requestFullscreen() { document.fullscreenElement = this; return Promise.resolve(); }
    fire(name, extra = {}) {
      for (const fn of [...(this.listeners[name] || [])]) fn.call(this, Object.assign({type:name, currentTarget:this, target:this,
        preventDefault() {}, stopImmediatePropagation() {}}, extra));
    }
  }
  prepareElements(Element);
  const $ = id => nodes[id] || new Element('div', id);
  class Display {
    constructor(canvas) { this.canvas = canvas; this.rectangles = []; displays.push(this); }
    resize(w, h) { this.canvas.width = w; this.canvas.height = h; }
    imageRect(x, y, w, h, mime, bytes) { this.rectangles.push({x, y, w, h, mime, length: bytes.length}); }
    blitImage() { throw new Error('unexpected raw frame'); }
    flip() { this.flips = (this.flips || 0) + 1; }
    flush() { return this.wait || Promise.resolve(); }
    autoscale(w, h) { this.fit = [w, h]; }
  }
  class Keyboard {
    constructor(canvas) { this.canvas = canvas; this.held = new Map(); keyboards.push(this); }
    grab() { this.grabbed = true; }
    ungrab() { this.grabbed = false; for (const [code, keysym] of this.held) this.onkeyevent(keysym, code, false); this.held.clear(); }
    press(keysym, code, down) { if (down) this.held.set(code, keysym); else this.held.delete(code); this.onkeyevent(keysym, code, down); }
  }
  class Socket {
    constructor(url, protocol) { this.url = url; this.protocol = protocol; this.readyState = 0; this.sent = []; this.acked = 0; sockets.push(this); }
    open() { this.readyState = 1; this.onopen(); }
    send(value) { assert.strictEqual(this.readyState, 1); this.sent.push(JSON.parse(value)); }
    close() { this.readyState = 3; if (this.onclose) this.onclose(); }
    server(value) { this.onmessage({data: JSON.stringify(value)}); }
    ackAll() {
      let message;
      while ((message = this.sent.find(x => (x.type === 'input' || x.type === 'release_all') && x.seq > this.acked))) {
        this.acked = message.seq; this.server({type: 'ack', seq: message.seq, ok: true});
      }
    }
    inputs() { return this.sent.filter(x => x.type === 'input'); }
  }
  let view = {key: 'board-a', serial: 'SERIAL-A', connectionId:configuration.connectionId}, reads = 0, writes = 0, copied = '';
  let configured = !configuration.setup || !!configuration.saved, connection = configuration.saved || {};
  const fetch = async (url, options) => {
    const body = options && options.body && JSON.parse(options.body); calls.push({url, body});
    if (url.startsWith('/api/desktop/sessions') && configuration.readSettings)
      await configuration.readSettings(options.signal);
    if (url === '/api/desktop/quick-open' && configuration.onQuickOpen)
      await configuration.onQuickOpen(options.signal);
    const serial = body && body.serial || new URL(url, 'http://decklab.test').searchParams.get('serial');
    let data = {ok: true};
    if (url.startsWith('/api/desktop/sessions')) data = {supported: configured, sessions: configuration.previous ? [configuration.previous] : [],
      ...(configuration.maintenanceActor ? {quick_connect:true} : {}),
      ...(configuration.setup ? {setup:{revision:configuration.revision || 'revision-1',quick_connect:!!configuration.quick,usb_recovery:!!configuration.recovery,auto_detect:configuration.auto,connection,hosts:['10.0.0.2'],suggested_user:'user'}} : {})};
    else if (url === '/api/desktop/discover') data = configuration.discovery ? await configuration.discovery() : {candidates:[
      {id:'rdp-service',provider:'rdp',host:'10.0.0.2',port:3389,certificate_sha256:'a'.repeat(64)},
      {id:'vnc-service',provider:'vnc',host:'10.0.0.2',port:5900}]};
    else if (url === '/api/desktop/configure') {
      configured=true; connection={provider:body.provider,transport:body.transport,host:body.host,port:body.port,username:body.username,password_saved:true,certificate_policy:body.certificate_policy};
      data={ok:true,setup:{revision:'revision-2',auto_detect:configuration.auto,connection,hosts:['10.0.0.2']}};
    }
    else if (url === '/api/desktop/close' && configuration.closeFailure)
      return {ok:false,status:configuration.closeFailure,json:async()=>({error:'desktop session not found'})};
    else if (url === '/api/desktop/close' && body.takeover && configuration.closePrevious) {
      data = await configuration.closePrevious();
      if (data.ok) configuration.previous = null;
    }
    else if (url === '/api/desktop/login-stage') {
      data = {login_stage:configuration.readStage ? await configuration.readStage(options.signal) : configuration.liveStage || 'initial'};
    }
    else if (url === '/api/desktop/quick-open' && configuration.failNextOpen) {
      configuration.failNextOpen = false;
      return {ok:false,status:502,json:async()=>({code:'desktop-connection-refused',error:'starting'})};
    }
    else if (url === '/api/desktop/quick-open' && configuration.quickFailure) {
      return {ok:false,status:configuration.quickStatus || 502,json:async()=>configuration.quickFailure};
    }
    else if (url === '/api/desktop/quick-open' && configuration.lostOpen) {
      configuration.previous = {id:'session-'+serial, serial, actor:'web', client_id:body.client_id,
        connection_id:body.connection_id, ...configuration.lostOpen};
      throw new Error('open response lost');
    }
    else if (url === '/api/desktop/quick-open') data = {session:{id:'session-'+serial, serial, auto_usb:body.auto_usb,auto_detect:body.auto_detect,identified_via:configuration.via, login_stage:configuration.stage || 'initial'}};
    else if (url === '/api/desktop/open') {
      if (configuration.previous) return {ok:false,status:409,json:async()=>({error:'another client owns the desktop'})};
      if (configuration.connectionFailure && connection.certificate_policy !== 'accept') return {ok:false,status:502,json:async()=>configuration.connectionFailure};
      data = {session: {id: 'session-' + serial, serial}};
    }
    return {ok: true, status: 200, json: async () => data};
  };
  const window = {document, fetch, URL, location: new URL('http://decklab.test/'), sessionStorage:configuration.sessionStorage,
    navigator: {clipboard: {readText: async () => { reads++; return 'LOCAL'; }, writeText: async text => { writes++; copied = text; }}},
    atob: value => Buffer.from(value, 'base64').toString('binary'),
    requestAnimationFrame: fn => setImmediate(fn), cancelAnimationFrame: clearImmediate,
    addEventListener(name, fn) { (listeners[name] ||= []).push(fn); }, confirm: () => true};
  const context = {window, document, AbortController, Headers, URL, URLSearchParams, setTimeout, clearTimeout, setInterval(fn, ms) { intervals.push({fn, ms}); return setInterval(fn, ms); }, clearInterval, console, Date, Math, Promise, Map, Uint8Array};
  vm.createContext(context);
  loadPreact(context); window.preact = context.preact;
  for (const file of ['static/ui-common.js', 'static/tasks.js', 'static/desktop.js']) vm.runInContext(readAsset(file).toString(), context);
  const desktop = window.DeckLabDesktop.create({byId: $, fetch: window.DeckLabUI.fetch,
    getView: () => view, canPreview: () => false, isOwner: () => !!configuration.quick,
    canQuickConnect: () => !!(configuration.quick || configuration.maintenanceActor),
    maintenanceActor: () => configuration.maintenanceActor || '', showSerial:configuration.showSerial, showSSH:configuration.showSSH,
    clientId: window.DeckLabUI.clientId, copyText:text=>{copied=text;return true;}, websocketFactory: (url, protocol) => new Socket(url, protocol), libraryLoader: async () => ({Display, Keyboard}),
    stageCheckDelay: configuration.stageCheckDelay, seatRetryDelay: 10, ackTimeout: configuration.ackTimeout, settingsTimeout: configuration.settingsTimeout,
    requestAnimationFrame: window.requestAnimationFrame, cancelAnimationFrame: clearImmediate});
  $('desktop-scale').value = 'fit';
  cleanup.push(() => desktop.close());
  const frame = (sequence = 1, extra = {}) => Object.assign({type: 'frame', sequence, generation: 'display-1',
    frame_id: 'mode-1', width: 1000, height: 500, x: 0, y: 0, rect_width: 1000, rect_height: 500,
    mime: 'image/png', png_base64: Buffer.from('PNG').toString('base64'), reset: sequence === 1}, extra);
  async function open(readyFields = {}) {
    desktop.refresh(view); await tick(); $('b-desktop').fire('click'); await tick(); await tick();
    const socket = sockets.at(-1); assert.ok(socket, $('desktop-status').textContent || JSON.stringify(calls)); socket.open();
    socket.server({...readyFields, type: 'ready', session: {id: 'session-' + view.serial, serial: view.serial, ...configuration.liveConnection}, capabilities: {text:true, clipboard:{read:true,write:true,encoding:'utf-8'}}});
    socket.server(frame()); await tick(); await tick(); return socket;
  }
  return {nodes, $, calls, sockets, displays, keyboards, desktop, frame, open, window, document, intervals,
    switchBoard() { view = {key: 'board-b', serial: 'SERIAL-B'}; desktop.refresh(view); },
    replug() { view = {...view, connectionId:'other-link'}; desktop.refresh(view); },
    edit(id, value, event = 'input') { $(id).value = value; $(id).fire(event); },
    clipboard: () => ({reads, writes, copied}), fireGlobal(name) { for (const fn of listeners[name] || []) fn(); }};
}
(async function () {
  {
    const mac = fixture(), stream = await mac.open(), image = mac.$('desktop-image');
    mac.window.navigator.platform = 'MacIntel';
    mac.window.navigator.keyboard = {lock: async () => {}, unlock() {}};
    image.focus();
    mac.$('desktop-fullscreen').fire('click'); await tick(); mac.fireGlobal('fullscreenchange'); await tick();
    const input = action => {
      const start = stream.inputs().length;
      action();
      stream.ackAll();
      return stream.inputs().slice(start).map(({event}) => event.code || event.type);
    };
    const press = () => image.fire('keydown', {code:'MetaRight',metaKey:true});
    const lift = () => image.fire('keyup', {code:'MetaRight'});
    assert.deepEqual(input(() => { press(); lift(); }), ['MetaRight','MetaRight']);
    assert.deepEqual(input(() => {
      press();
      image.fire('keydown', {code:'KeyV',metaKey:true});
      image.fire('paste', {clipboardData:{getData:() => '中文'}});
      lift();
    }), ['clipboard','ControlLeft','KeyV','KeyV','ControlLeft'], 'Command-V must not tap Super first');
    assert.deepEqual(input(() => {
      press();
      image.fire('keydown', {code:'KeyC',metaKey:true});
      lift();
    }), ['ControlLeft','KeyC','KeyC','ControlLeft']);
    await pause(170);
    assert.equal(stream.inputs().at(-1).event.type, 'clipboard-read');
    stream.server({type:'clipboard',text:'COPY'}); stream.ackAll(); await tick();
    // The browser did not send keyup for either shortcut.
    for (const code of ['KeyC','KeyV']) {
      image.fire('keydown', {code});
      image.fire('keyup', {code,stopImmediatePropagation:() => assert.fail(code + ' release was swallowed')});
    }
    assert.deepEqual(input(() => {
      press();
      image.fire('keydown', {code:'KeyE',metaKey:true});
      mac.keyboards.at(-1).press(0x65,'KeyE',true);
      mac.keyboards.at(-1).press(0x65,'KeyE',false);
      lift();
    }), ['MetaRight','KeyE','KeyE','MetaRight']);
    assert.deepEqual(input(() => {
      press();
      mac.document.fullscreenElement = null;
      mac.fireGlobal('fullscreenchange');
      lift();
    }), [], 'unlock discards a pending Command');
    mac.desktop.close();
  }
  const attached = {key:'board-a',serial:'SERIAL-A',connectionId:'current-link'};
  const networkRDP = {provider:'rdp',transport:'network',host:'192.0.2.21',port:3389,username:'rdp',password_saved:true};
  const denied = {code:'desktop-authentication-failed',error:'denied'};
  async function enter(config) {
    const f = fixture(config);
    f.desktop.refresh({...attached, connectionId:config.connectionId});
    f.$('b-desktop').fire('click'); await tick(); await tick();
    return f;
  }
  async function click(f, id) {
    f.$(id).fire('click'); await tick(); await tick();
  }
  for (const stage of ['initial','finishing','lxqt-greeter','lxqt-initial']) {
    const provider = stage.startsWith('lxqt-') ? 'vnc' : 'rdp';
    const f = fixture({setup:true,auto:true,connectionId:attached.connectionId,via:'serial-ssh',stage,
      stageCheckDelay:5,liveConnection:{provider,transport:'network'}});
    const stream = await f.open();
    assert.match(f.$('desktop-meta').textContent,provider === 'vnc' ? /WayVNC（串口识别，SSH 传输）/ : /RDP（串口识别，网络传输）/);
    if (stage === 'finishing') assert.match(f.$('desktop-login-stage').textContent,/重新连接画面/);
    await pause(20);
    stream.close();
    await pause(40);
    assert.deepStrictEqual(f.calls.filter(x => x.body).map(x => x.url),['/api/desktop/quick-open'],
      'no console input or SSH login from a handover timer');
    f.desktop.close();
  }
  for (const mode of ['greeter','no-recovery','wizard-retry','wizard-busy']) {
    const wizard = mode.startsWith('wizard-');
    const config = {setup:true,quick:true,auto:true,recovery:mode !== 'no-recovery',connectionId:attached.connectionId,
      saved:{provider:wizard?'rdp':'vnc',transport:'auto'},stage:wizard?'initial':'lxqt-greeter',via:'adb'};
    const f = fixture(config);
    const stream = await f.open();
    const opens = () => f.calls.filter(c => c.url === '/api/desktop/quick-open').map(c => c.body);
    config.failNextOpen = wizard;
    if (mode === 'wizard-busy') config.previous={id:'another-session',client_id:'different-page'};
    stream.close();
    await pause(wizard ? 120 : 50);
    const count = mode === 'wizard-retry' ? 3 : mode === 'no-recovery' ? 1 : 2;
    assert.equal(opens().length,count);
    assert.equal(opens()[0].auto_detect,true);
    for (const m of opens().slice(1)) assert.ok(m.auto_usb && !m.auto_detect,'handover can only retry USB');
    if (mode !== 'wizard-busy') {
      f.$('desktop-refresh').fire('click'); await tick(); await tick();
      assert.equal(opens().length,count+1);
      assert.equal(opens().at(-1).auto_detect,true,'explicit reconnect retains the selected mode after USB handover');
    }
    f.desktop.close();
  }
  for (const stage of ['initial','finishing','lxqt-greeter']) {
    const config = {setup:true,quick:true,auto:true,recovery:true,connectionId:attached.connectionId,
      saved:networkRDP,liveConnection:{transport:'network'},stage,stageCheckDelay:5,liveStage:'login'};
    const f = fixture(config);
    const stream = await f.open();
    if (stage === 'finishing') assert.match(f.$('desktop-login-stage').textContent,/重新连接画面/);
    await pause(20);
    config.quickFailure = {code:'desktop-network-failed',error:'network down',login_stage:'usb-unavailable'};
    stream.close(); await pause(45);
    const posts = () => f.calls.filter(c => c.body);
    assert.deepEqual(posts().map(c => c.url),['/api/desktop/quick-open'],'no timer can fall back to a network password');
    assert.match(f.$('desktop-overlay').textContent,/重新连接画面/);
    await click(f,'desktop-refresh'); await pause(45);
    assert.deepEqual(posts().map(c => c.url),['/api/desktop/quick-open','/api/desktop/close','/api/desktop/quick-open']);
    assert.ok(posts().every(c => !c.body.auto_detect && !c.body.auto_usb));
    f.desktop.close();
  }
  for (const outcome of ['success','unavailable','denied','lost']) {
    const config = {setup:true,quick:true,auto:true,recovery:true,connectionId:attached.connectionId,
      saved:{provider:'rdp',transport:'usb'},liveConnection:{transport:'usb'},stage:'initial'};
    const f = fixture(config);
    const stream = await f.open();
    if (outcome === 'unavailable') {
      config.quickStatus = 409;
      config.quickFailure = {code:'desktop-usb-unavailable',login_stage:'login',error:'no verified USB desktop'};
    } else if (outcome === 'denied') {
      config.quickStatus = 403;
      config.quickFailure = {code:'desktop-connection-failed',error:'denied'};
    } else if (outcome === 'lost') {
      config.onQuickOpen = () => { throw new Error('reply lost'); };
    }
    stream.close(); await pause(100);
    const requests = f.calls.filter(c => c.url === '/api/desktop/quick-open');
    assert.equal(requests.length,2,'no retry after a lost, unavailable or denied USB handover');
    assert.ok(requests[1].body.auto_usb && !requests[1].body.auto_detect);
    assert.equal(f.sockets.length,outcome === 'success' ? 2 : 1);
    if (outcome === 'unavailable') assert.match(f.$('desktop-recovery').textContent,/自动识别并连接/);
    f.desktop.close();
  }
  {
    const config = {setup:true,quick:true,auto:true,recovery:true,connectionId:attached.connectionId,
      saved:networkRDP,liveConnection:{provider:'vnc',transport:'usb'},stage:'lxqt-greeter'};
    const f = fixture(config);
    const stream = await f.open();
    stream.close(); await pause(60);
    const requests = f.calls.filter(c => c.url === '/api/desktop/quick-open');
    assert.equal(requests.length,2);
    assert.ok(requests[1].body.auto_usb && !requests[1].body.auto_detect,
      'a verified USB greeter after an image change must never retry old network settings');
    f.desktop.close();
  }
  for (const changed of ['revision','method','read-failed','lost-capability']) {
    const config = {setup:true,quick:true,auto:true,recovery:true,connectionId:attached.connectionId,
      saved:{provider:'rdp',transport:'auto'},stage:'login',via:'adb'};
    const f = fixture(config);
    const stream = await f.open();
    stream.close();
    if (changed === 'lost-capability') config.auto = false;
    else config.revision = 'revision-2';
    if (changed === 'method') config.saved.transport = 'usb';
    if (changed === 'read-failed') config.readSettings = () => { throw new Error('read failed'); };
    config.quickStatus = 409;
    config.quickFailure = {error:'settings changed'};
    const opens = () => f.calls.filter(c => c.url === '/api/desktop/quick-open').map(c => c.body);
    await click(f,'desktop-refresh');
    assert.equal(opens().length,2,'a revision conflict cannot resubmit the connection');
    assert.equal(opens()[1].revision,'revision-1');
    assert.match(f.$('desktop-overlay').textContent,/核对当前桌面设置/);
    config.quickFailure = null; config.readSettings = null;
    await click(f,'desktop-refresh');
    assert.equal(opens().length,3);
    if (changed === 'method' || changed === 'lost-capability') assert.ok(!opens()[2].auto_detect,'automatic mode must not override new settings');
    else assert.equal(opens()[2].revision,'revision-2');
    assert.equal(f.sockets.length,2);
    f.desktop.close();
  }
  for (const close of ['switch','dismiss']) {
    let signal;
    const f = fixture({setup:true,auto:true,connectionId:attached.connectionId,
      onQuickOpen(s) {
        signal = s;
        return new Promise((_, reject) => s.addEventListener('abort', () => reject(new Error('cancelled'))));
      }});
    f.desktop.refresh(attached); f.$('b-desktop').fire('click'); await tick(); await tick();
    assert.ok(signal && !signal.aborted);
    if (close === 'switch') f.switchBoard();
    else f.desktop.close();
    await tick();
    assert.equal(signal.aborted,true);
    assert.equal(f.sockets.length,0);
    assert.equal(f.calls.length,2);
  }
  for (const saved of [undefined,{provider:'rdp',transport:'auto'}]) {
    const f = fixture({setup:true,auto:true,connectionId:attached.connectionId,via:'serial-ssh',saved,stage:'login'});
    await f.open();
    const writes = () => f.calls.filter(x => x.body);
    assert.deepStrictEqual(writes().map(x=>x.url),['/api/desktop/quick-open']);
    assert.deepStrictEqual(writes()[0].body,{key:attached.key,serial:attached.serial,client_id:f.window.DeckLabUI.clientId,
      connection_id:attached.connectionId,revision:'revision-1',auto_detect:true});
    f.$('desktop-settings').fire('click'); await tick();
    assert.equal(f.$('desktop-protocol').value,'auto');
    assert.ok(f.$('desktop-host-field').hidden && f.$('desktop-password-field').hidden);
    f.$('desktop-connection').fire('submit'); await tick(); await tick();
    const config = writes().find(x=>x.url==='/api/desktop/configure').body;
    assert.equal(config.transport,'auto'); assert.equal(config.connection_id,attached.connectionId);
    assert.ok(!('password' in config) && !('host' in config));
    assert.equal(writes().at(-1).body.revision,'revision-2');
    f.desktop.close();
  }
  {
    const f = fixture({setup:true,auto:true,connectionId:attached.connectionId,stage:'login',
      lostOpen:{auto_detect:true,identified_via:'serial-ssh',login_stage:'login'}});
    await f.open();
    assert.deepStrictEqual(f.calls.map(x=>x.url.split('?')[0]),['/api/desktop/sessions','/api/desktop/quick-open','/api/desktop/sessions']);
    f.desktop.close();
  }
  for (const action of ['ssh','manual','stale']) {
    let opened=0;
    const f = fixture({setup:true,auto:true,connectionId:attached.connectionId,showSSH:()=>opened++,
      saved:{provider:'rdp',host:'old.example.test',username:'former',password_saved:true,transport:'network'},
      connectionFailure:{code:'desktop-authentication-failed',error:'denied'},
      quickFailure:{code:'desktop-ssh-required',error:'Set up SSH',serial_hosts:['192.0.2.47']}});
    f.desktop.refresh(attached); f.$('b-desktop').fire('click'); await tick(); await tick();
    const automatic=f.$('desktop-auto-detect');
    automatic.fire('click'); automatic.fire('click'); await tick(); await tick();
    const posts=f.calls.filter(x=>x.body);
    assert.deepStrictEqual(posts.map(x=>x.url),['/api/desktop/open','/api/desktop/quick-open']);
    assert.equal(posts[1].body.auto_detect,true);
    assert.ok(!JSON.stringify(posts).match(/former|old\.example|password/));
    if (action==='manual') {
      f.$('desktop-open-network').fire('click'); await tick();
      assert.equal(f.$('desktop-host').value,'192.0.2.47');
      assert.equal(f.$('desktop-user').value,'');
      assert.equal(f.$('desktop-password').value,'');
      assert.equal(f.$('desktop-certificate-policy').value,'system');
    } else {
      const ssh=f.$('desktop-open-ssh');
      if (action==='stale') f.switchBoard();
      ssh.fire('click'); await tick();
      assert.equal(opened,action==='ssh'?1:0);
    }
    f.desktop.close();
  }
  for (const origin of ['usb','network','saved-denied','fresh','auto']) {
    const saved = origin === 'fresh' ? undefined : origin === 'auto' || origin === 'usb'
      ? {provider:'rdp',transport:origin} : networkRDP;
    const firstError = origin === 'usb' ? {code:'desktop-usb-unavailable',login_stage:'initial',error:'no USB credentials'}
      : origin === 'network' ? {code:'desktop-network-failed',error:'unreachable'}
      : origin === 'saved-denied' ? {...denied,saved_entry:true} : null;
    const sshRequired = {code:'desktop-ssh-required',error:'connect SSH first'};
    let opened = 0;
    const config = {setup:true,quick:true,auto:true,recovery:true,connectionId:attached.connectionId,
      saved,showSSH:()=>opened++,quickFailure:firstError || sshRequired,quickStatus:!firstError || origin === 'usb' ? 409 : 502};
    const f = await enter(config);
    if (firstError) {
      assert.match(f.$('desktop-recovery').textContent,/自动识别并连接/);
      config.quickFailure = sshRequired; config.quickStatus = 409;
      await click(f,'desktop-auto-detect');
    }
    const writes = () => f.calls.filter(c => c.body);
    const before = writes().length;
    await click(f,'desktop-open-ssh');
    assert.equal(opened,1);
    assert.match(f.$('b-desktop').textContent,/继续自动识别桌面/);
    assert.equal(writes().length,before,'visiting SSH must not itself start a desktop');
    config.quickFailure = null;
    f.$('b-desktop').fire('click'); await click(f,'b-desktop');
    assert.equal(writes().length,before+1,'only the explicit return can start a new connection');
    assert.equal(writes().at(-1).url,'/api/desktop/quick-open');
    assert.deepEqual(writes().at(-1).body,writes()[before-1].body,'return skips the old saved endpoint');
    assert.ok(writes().at(-1).body.auto_detect);
    assert.ok(!writes().some(c => c.url === '/api/desktop/configure'));
    assert.doesNotMatch(f.$('b-desktop').textContent,/继续自动识别/);
    assert.equal(f.sockets.length,1);
    f.desktop.close();
  }
  for (const change of ['revision','unsupported','replug','switch','switch-during-read','failed-read']) {
    const config = {setup:true,quick:true,auto:true,recovery:true,connectionId:attached.connectionId,showSSH:()=>{},
      saved:{provider:'vnc',transport:'usb'},quickStatus:409,quickFailure:{code:'desktop-usb-unavailable',login_stage:'login',error:'no USB'}};
    const f = await enter(config);
    config.quickFailure = {code:'desktop-ssh-unavailable',error:'check SSH'};
    await click(f,'desktop-auto-detect');
    await click(f,'desktop-open-ssh');
    config.quickFailure = null;
    if (change === 'revision' || change === 'unsupported') {
      if (change === 'revision') config.revision = 'revision-2';
      else config.auto = false;
      await click(f,'b-desktop');
      assert.match(f.$('desktop-overlay').textContent,/核对当前桌面设置/);
      assert.equal(f.calls.filter(c => c.body).length,2,'changed settings require explicit confirmation');
      await click(f,'desktop-refresh');
      assert.ok(!f.calls.at(-1).body.auto_detect && !f.calls.at(-1).body.auto_usb);
    } else if (change === 'switch-during-read') {
      let complete;
      config.readSettings = () => new Promise(resolve => { complete = resolve; });
      await click(f,'b-desktop'); f.switchBoard(); complete(); await tick(); await tick();
      assert.equal(f.calls.filter(c => c.body).length,2,'a late read cannot authorize a connection');
    } else if (change === 'failed-read') {
      config.readSettings = () => { throw new Error('read error'); };
      await click(f,'b-desktop');
      assert.equal(f.calls.filter(c => c.body).length,2);
      assert.equal(f.$('desktop-session-actions').hidden,false);
      config.readSettings = null;
      await click(f,'desktop-refresh');
      assert.equal(f.calls.filter(c => c.body).length,3);
      assert.equal(f.calls.at(-1).body.auto_detect,true);
    } else {
      if (change === 'switch') f.switchBoard(); else f.replug();
      await click(f,'b-desktop');
      assert.ok(!f.calls.at(-1).body.auto_detect && !f.calls.at(-1).body.auto_usb);
    }
    assert.doesNotMatch(f.$('b-desktop').textContent,/继续自动识别/);
    f.desktop.close();
  }
  for (const auto of [undefined,true]) {
    const config = {setup:true,quick:true,auto,recovery:true,connectionId:attached.connectionId,
      saved:{provider:'rdp',transport:'usb'},quickStatus:409,quickFailure:{login_stage:'login',error:'missing desktop'}};
    const f = await enter(config);
    await pause(45);
    assert.equal(f.calls.filter(c => c.body).length,1,'unknown results require the user to retry');
    assert.equal(f.$('desktop-recovery').hidden,true);
    await click(f,'desktop-refresh');
    assert.equal(f.calls.filter(c => c.body).length,2);
    assert.ok(f.calls.filter(c => c.body).every(c => !c.body.auto_detect));
    f.desktop.close();
  }
  for (const stage of ['usb-unavailable','login']) {
    const storage = new Map();
    const sessionStorage = {getItem:k=>storage.get(k), setItem:(k,v)=>storage.set(k,v), removeItem:k=>storage.delete(k)};
    const config = {setup:true,quick:true,auto:true,recovery:true,connectionId:attached.connectionId,saved:networkRDP,
      sessionStorage,quickFailure:{...denied,login_stage:stage}};
    for (const saved of [undefined,false,true]) {
      config.quickFailure.saved_entry = saved;
      const f = await enter(config);
      const posts = f.calls.filter(c => c.body);
      assert.deepEqual(posts.map(c => c.url),['/api/desktop/quick-open']);
      assert.equal(posts[0].body.auto_detect,undefined,'saved manual entry does not authorize UART');
      assert.equal(storage.size,saved ? 1 : 0,'quick-open requires a positive saved-entry receipt');
      assert.equal(f.$('desktop-recovery').hidden,!saved);
      f.desktop.close();
    }
    const retry = await enter(config);
    assert.equal(retry.calls.filter(c => c.body).length,0,'refresh cannot silently repeat a rejected quick-open');
    assert.match(retry.$('desktop-recovery').textContent,/自动识别并连接/);
    assert.doesNotMatch(retry.$('desktop-recovery').textContent,/通过 USB 自动连接/);
    retry.$('desktop-auto-detect').fire('click'); await tick(); await tick();
    assert.equal(retry.calls.filter(c => c.body).length,1);
    assert.equal(retry.calls.find(c => c.body).body.auto_detect,true);
    assert.match(retry.$('desktop-recovery').textContent,/自动识别的桌面入口/);
    assert.doesNotMatch(retry.$('desktop-recovery').textContent,/重试已保存/);
    retry.desktop.close();
    const manual = await enter(config);
    manual.$('desktop-retry-saved').fire('click'); await tick(); await tick();
    assert.deepEqual(manual.calls.filter(c => c.body).map(c => c.url),['/api/desktop/open']);
    assert.equal(storage.size,0);
    manual.desktop.close();
  }
  {
    const config = {setup:true,quick:true,auto:true,recovery:true,connectionId:attached.connectionId,
      saved:{provider:'vnc',transport:'usb'},quickStatus:409,
      quickFailure:{code:'desktop-usb-unavailable',login_stage:'usb-unavailable',error:'No USB'}};
    const f = await enter(config);
    assert.equal(f.calls.filter(c => c.body).length,1);
    assert.ok(!f.calls.find(c => c.body).body.auto_detect,'saving USB alone never authorizes UART');
    assert.match(f.$('desktop-recovery').textContent,/自动识别并连接/);
    const stale = f.$('desktop-auto-detect');
    config.quickFailure={code:'desktop-serial-unconfirmed',error:'Unconfirmed'};
    stale.fire('click'); await tick(); await tick();
    assert.equal(f.calls.filter(c=>c.body).at(-1).body.auto_detect,true);
    assert.doesNotMatch(f.$('desktop-recovery').textContent,/自动识别并连接/);
    stale.fire('click'); await tick(); await tick();
    assert.equal(f.calls.filter(c => c.body).length,2,'a stale recovery button cannot authorize a second UART operation');
    f.desktop.close();
  }
  for (const method of ['auto','usb']) {
    for (const outcome of ['busy','lost','mismatch']) {
      const config = {setup:true,auto:method === 'auto',recovery:true,connectionId:attached.connectionId,
        saved:networkRDP,connectionFailure:denied};
      const f = await enter(config);
      const matching = method === 'auto' ? {auto_detect:true,identified_via:'serial-ssh'} : {auto_usb:true};
      if (outcome === 'busy') {
        config.previous = {id:'other-desktop',client_id:'other-page'};
        config.quickStatus = 423;
        config.quickFailure = {code:'desktop-busy',error:'busy'};
      } else {
        config.lostOpen = outcome === 'lost' ? matching : method === 'auto' ? {auto_usb:true} : {auto_detect:true};
      }
      f.$(method === 'auto' ? 'desktop-auto-detect' : 'desktop-auto-usb').fire('click'); await tick(); await tick();
      const opens = () => f.calls.filter(c => c.url === '/api/desktop/quick-open').map(c => c.body);
      assert.equal(opens().length,1);
      assert.equal(f.sockets.length,outcome === 'lost' ? 1 : 0,'only recover the requested connection mode');
      if (outcome === 'busy') {
        let finish;
        config.closePrevious = () => new Promise(resolve => { finish = resolve; });
        config.quickFailure = null;
        f.$('desktop-replace').fire('click'); f.$('desktop-replace').fire('click'); await tick();
        f.$('desktop-refresh').fire('click'); await tick();
        assert.equal(opens().length,1,'do not race a pending takeover');
        finish({ok:true}); await tick(); await tick();
        assert.equal(f.calls.filter(c=>c.url === '/api/desktop/close').length,1);
        assert.equal(opens().length,2);
        assert.deepStrictEqual(opens()[1],opens()[0],'replacement keeps the temporary choice');
        assert.equal(f.sockets.length,1);
      }
      assert.equal(f.calls.filter(c => c.url === '/api/desktop/open').length,1);
      assert.ok(!f.calls.some(c => c.url === '/api/desktop/configure'));
      f.desktop.close();
    }
  }
  {
    const storage = new Map();
    const sessionStorage = {getItem:k=>storage.get(k), setItem:(k,v)=>storage.set(k,v), removeItem:k=>storage.delete(k)};
    const options = {setup:true, recovery:true, saved:{provider:'rdp',host:'board.example.test',username:'old-user',password_saved:true},
      connectionId:attached.connectionId, stage:'login', sessionStorage,
      connectionFailure:{code:'desktop-authentication-failed',error:'authentication failed'}};
    const first = await enter(options);
    assert.strictEqual(first.$('desktop-recovery').hidden, false);
    assert.match(first.$('desktop-recovery').textContent,/RDP.*Linux/);
    assert.deepStrictEqual(first.calls.filter(x => x.body).map(x => x.url), ['/api/desktop/open']);
    assert.ok(!JSON.stringify([...storage]).match(/old-user|board\.example|password|authentication failed/));
    first.desktop.close();
    const retry = await enter(options);
    assert.strictEqual(retry.calls.filter(x => x.body).length, 0, 'reload must not repeat rejected credentials');
    assert.equal(retry.$('desktop-recovery').hidden, false);
    const usb = retry.$('desktop-auto-usb');
    usb.fire('click'); usb.fire('click'); await tick(); await tick();
    const sent = retry.calls.filter(x => x.body);
    assert.strictEqual(sent.length, 1);
    assert.strictEqual(sent[0].url, '/api/desktop/quick-open');
    assert.deepStrictEqual(sent[0].body, {key:attached.key, serial:attached.serial, client_id:retry.window.DeckLabUI.clientId,
      connection_id:attached.connectionId, auto_usb:true});
    assert.strictEqual(retry.sockets.length, 1);
    retry.desktop.close();
    const recovered = await enter({...options,connectionFailure:null});
    const saved = recovered.$('desktop-retry-saved');
    saved.fire('click'); saved.fire('click'); await tick(); await tick();
    assert.deepStrictEqual(recovered.calls.filter(x=>x.body).map(x=>x.url), ['/api/desktop/open']);
    assert.strictEqual(storage.size, 0);
    recovered.desktop.close();
    for (const change of [{recovery:false}, {saved:{provider:'rdp',transport:'usb'}}, {saved:{provider:'vnc'}}]) {
      const other = await enter({...options,...change});
      assert.strictEqual(other.$('desktop-recovery').hidden, true);
      assert.strictEqual(storage.size, 0);
      other.desktop.close();
    }
    (await enter(options)).desktop.close();
    for (const change of [{revision:'revision-2'}, {connectionId:'other-link'}]) {
      const other = await enter({...options,...change,connectionFailure:null});
      assert.deepStrictEqual(other.calls.filter(x=>x.body).map(x=>x.url), ['/api/desktop/open']);
      other.desktop.close();
    }
  }
  for (const [saved, provider, stage, label] of [['rdp','vnc','lxqt-initial','WayVNC'], ['vnc','rdp','login','RDP']]) {
    const changed = fixture({setup:true, quick:true, recovery:true, saved:{provider:saved, transport:'usb', allow_agent:true},
      connectionId:attached.connectionId, stage, liveConnection:{provider, transport:'usb'}});
    await changed.open();
    const requests = changed.calls.filter(call => call.body);
    assert.deepStrictEqual(requests.map(call => call.url), ['/api/desktop/quick-open']);
    assert.strictEqual(requests[0].body.connection_id, attached.connectionId);
    assert.strictEqual(requests[0].body.auto_usb, undefined);
    assert.strictEqual(changed.$('desktop-recovery').hidden, true);
    assert.ok(changed.$('desktop-meta').textContent.includes(label + '（USB）'));
    changed.desktop.close();
  }
  {
    const config = {setup:true, quick:true, recovery:true, saved:{provider:'rdp',transport:'network'},
      connectionId:attached.connectionId, stage:'lxqt-initial',
      quickFailure:{code:'desktop-network-failed', login_stage:'lxqt-initial', error:'endpoint unavailable'}};
    const changed = fixture(config);
    changed.desktop.refresh(attached);
    changed.$('b-desktop').fire('click'); await tick(); await tick();
    assert.strictEqual(changed.$('desktop-recovery').hidden, false);
    assert.ok(changed.$('desktop-recovery').textContent.includes('通过 USB 自动连接'));
    assert.strictEqual(changed.$('desktop-login-guide').hidden, true, 'no wizard instructions before a frame is available');
    config.quickFailure = null;
    const action = changed.$('desktop-auto-usb');
    action.fire('click'); action.fire('click'); await tick(); await tick();
    const attempts = () => changed.calls.filter(x => x.url === '/api/desktop/quick-open');
    assert.strictEqual(attempts().length, 2);
    assert.deepStrictEqual(attempts()[1].body, {key:attached.key, serial:attached.serial,
      client_id:changed.window.DeckLabUI.clientId, connection_id:attached.connectionId, auto_usb:true});
    assert.strictEqual(changed.sockets.length, 1);
    assert.strictEqual(changed.$('desktop-recovery').hidden, true);
    changed.$('desktop-refresh').fire('click'); await tick(); await tick();
    assert.strictEqual(attempts()[2].body.auto_usb, true, 'reconnect keeps the temporary USB selection');
    assert.ok(!changed.calls.some(call => call.url === '/api/desktop/configure'));
    changed.switchBoard(); action.fire('click'); await tick();
    assert.strictEqual(attempts().length, 3);
    changed.desktop.close();
  }
  for (const code of ['desktop-connection-timeout','desktop-connection-failed',undefined]) {
    const failure = {code,error:'连接失败',details:{stage:'connect'}};
    const timedOut = code === 'desktop-connection-timeout';
    for (const recovery of [false,true]) {
      const f = await enter({setup:true, saved:networkRDP, connectionId:attached.connectionId, recovery,
        connectionFailure:failure});
      const showUSB = !!code && recovery;
      assert.equal(f.$('desktop-recovery').hidden,!showUSB);
      if (showUSB) {
        assert.equal(f.$('desktop-recovery-title').textContent,timedOut ? '远程桌面连接超时' : '无法连接已保存的桌面');
        assert.match(f.$('desktop-recovery').textContent,/通过 USB 自动连接/);
      } else if (timedOut) {
        assert.match(f.$('desktop-overlay').textContent,/远程桌面连接超时.*重新连接画面/);
      } else assert.equal(f.$('desktop-overlay').textContent,'连接失败');
      assert.deepEqual(JSON.parse(f.$('desktop-error-details').textContent),failure.details);
      assert.equal(f.$('desktop-connect-without-pin').hidden,true);
      assert.deepEqual(f.calls.map(call => call.url.split('?')[0]),
        ['/api/desktop/sessions','/api/desktop/open','/api/desktop/sessions'],
        'check the original session after HTTP 502 without retrying');
      f.desktop.close();
    }
  }
  for (const stage of ['lxqt-not-installed','lxqt-unavailable','']) {
    let switches = 0;
    const missing = fixture({setup:true, saved:{provider:'rdp'}, recovery:true, connectionId:attached.connectionId,
      connectionFailure:{code:'desktop-network-failed', login_stage:stage, error:'transport', details:{stage:'transport'}},
      showSerial:() => { switches++; }});
    missing.desktop.refresh(attached);
    missing.$('b-desktop').fire('click'); await tick(); await tick();
    const recovery = missing.$('desktop-recovery');
    assert.strictEqual(recovery.hidden, false);
    assert.strictEqual(missing.calls.find(x => x.url === '/api/desktop/open').body.connection_id, attached.connectionId);
    assert.strictEqual(recovery.textContent.includes('Minimal'), stage === 'lxqt-not-installed');
    assert.strictEqual(recovery.textContent.includes('尚未就绪'), stage === 'lxqt-unavailable');
    assert.strictEqual(recovery.textContent.includes('通过 USB 自动连接'), !stage);
    assert.ok(missing.$('desktop-error-details').textContent.includes('transport'));
    const terminal = missing.$('desktop-open-serial');
    if (!stage) missing.switchBoard();
    terminal.fire('click'); terminal.fire('click'); await tick();
    assert.strictEqual(switches, stage ? 1 : 0);
    assert.strictEqual(missing.$('desktop-panel').hidden, true);
    assert.strictEqual(missing.calls.filter(x => x.body).length, 1, 'terminal shortcut never writes to the board');
  }
  const connection = fixture({setup:true, saved:{provider:'rdp'}, liveConnection:{provider:'vnc', transport:'usb'}});
  await connection.open();
  assert.equal(connection.$('desktop-meta').textContent, 'SERIAL-A · WayVNC（USB） · 1000 × 500');
  connection.switchBoard();
  assert.doesNotMatch(connection.$('desktop-meta').textContent, /WayVNC/);
  connection.desktop.close();

  let attempts = 0;
  const delayed = fixture({setup:true, quick:true, settingsTimeout:15, readSettings(signal) {
    if (++attempts === 1)
      return new Promise((resolve, reject) => signal.addEventListener('abort', () => reject(new Error('aborted'))));
  }});
  delayed.desktop.refresh({key:'board-a',serial:'SERIAL-A'});
  delayed.$('b-desktop').fire('click');
  delayed.$('b-desktop').fire('click');
  await pause(40);
  assert.equal(attempts, 1);
  assert.ok(delayed.$('desktop-overlay').textContent.includes('读取桌面设置超时'));
  delayed.$('desktop-refresh').fire('click');
  await tick(); await tick();
  assert.equal(attempts, 2);
  assert.equal(delayed.calls.filter(x => x.url === '/api/desktop/quick-open').length, 1);
  for (const [description, published, matches] of [
    ['current owner and attachment', {}, true],
    ['other controller', {client_id:'another-client'}, false],
    ['old attachment', {connection_id:'old-attachment'}, false],
    ['missing attachment', {connection_id:undefined}, false],
  ]) {
    const recovered = fixture({setup:true, quick:true, connectionId:'original-attachment', lostOpen:published});
    recovered.desktop.refresh({key:'board-a', serial:'SERIAL-A', connectionId:'original-attachment'});
    recovered.$('b-desktop').fire('click');
    await tick(); await tick();
    assert.equal(recovered.sockets.length, matches ? 1 : 0, description);
    assert.equal(recovered.$('desktop-replace').hidden, matches);
    assert.equal(recovered.calls.filter(x => x.url === '/api/desktop/quick-open').length, 1);
    assert.equal(recovered.calls.filter(x => x.url.startsWith('/api/desktop/sessions?')).length, 2);
    assert.equal(recovered.calls.filter(x => x.url === '/api/desktop/close').length, 0);
    recovered.desktop.close();
  }
  const maintainer = fixture({connectionId:'current-maintenance-attachment', maintenanceActor:'fixture-maintainer',
    lostOpen:{actor:'fixture-maintainer', client_id:''}});
  maintainer.desktop.refresh({key:'board-a', serial:'SERIAL-A', connectionId:'current-maintenance-attachment'});
  maintainer.$('b-desktop').fire('click');
  await tick(); await tick();
  assert.equal(maintainer.calls.filter(x => x.url === '/api/desktop/quick-open').length, 1);
  assert.equal(maintainer.calls.filter(x => x.url === '/api/desktop/open').length, 0);
  assert.equal(maintainer.sockets.length, 1);
  assert.equal(maintainer.calls.filter(x => x.url.startsWith('/api/desktop/sessions?')).length, 2);
  maintainer.desktop.close();
  for (const switchBoard of [false, true]) {
    const greeter = fixture({setup:true, quick:true, stage:'lxqt-greeter'});
    const login = await greeter.open();
    login.server({type:'error', code:'desktop-stream-stopped', error:'screen closed'});
    if (switchBoard) greeter.switchBoard();
    await pause(35);
    assert.equal(greeter.calls.filter(x => x.url === '/api/desktop/close').length, switchBoard ? 0 : 1);
    assert.equal(greeter.calls.filter(x => x.url === '/api/desktop/quick-open').length, switchBoard ? 1 : 2);
    assert.equal(login.inputs().length, 0);
    greeter.desktop.close();
  }
  for (const end of ['disconnect', 'still-connected', 'leave']) {
    const settings = {setup:true, quick:true, stage:'initial', stageCheckDelay:10};
    const wizard = fixture(settings), old = await wizard.open();
    settings.stage = 'login';
    if (end === 'disconnect') {
      settings.failNextOpen = true;
      old.server({type:'error', code:'desktop-stream-stopped', error:'closed'});
    } else {
      settings.liveStage = 'login';
      if (end === 'leave') wizard.switchBoard();
    }
    await pause(110);
    assert.equal(wizard.calls.filter(x => x.url === '/api/desktop/close').length, end === 'leave' ? 0 : 1);
    assert.equal(wizard.calls.filter(x => x.url === '/api/desktop/quick-open').length,
      end === 'leave' ? 1 : end === 'disconnect' ? 3 : 2);
    assert.equal(old.inputs().length, 0);
    wizard.desktop.close();
  }
  let startStage, finishStage;
  const stageRequest = new Promise(resolve => { startStage = resolve; });
  const staleWizard = fixture({setup:true, quick:true, stage:'initial', stageCheckDelay:1, readStage(signal) {
    return new Promise(resolve => { finishStage = resolve; startStage(signal); });
  }});
  await staleWizard.open();
  const stageSignal = await stageRequest;
  staleWizard.switchBoard();
  assert.equal(stageSignal.aborted, true, 'changing boards cancels an in-flight desktop setup query');
  finishStage('login');
  await tick();
  assert.equal(staleWizard.calls.filter(x => x.url === '/api/desktop/close').length, 0,
    'a stale login reply cannot close or reconnect a desktop on the new board');
  staleWizard.desktop.close();
  const firstBoot = fixture({setup:true,quick:true});
  const wizardSocket = await firstBoot.open();
  assert.equal(firstBoot.calls.filter(x => x.url === '/api/desktop/quick-open').length, 1);
  assert.ok(firstBoot.$('desktop-login-stage').textContent.includes('创建普通用户'));
  assert.ok(!firstBoot.calls.some(x => x.url === '/api/desktop/configure'));
  assert.equal(firstBoot.$('desktop-move-wizard').hidden, false);
  wizardSocket.server({type:'observed',ok:true,frame_id:'mode-1',sequence:1});
  firstBoot.$('desktop-move-wizard').fire('click'); wizardSocket.ackAll();
  assert.deepStrictEqual(wizardSocket.inputs().map(x => [x.event.code,x.event.down]), [
    ['MetaLeft',true],['ShiftLeft',true],['ArrowRight',true],
    ['ArrowRight',false],['ShiftLeft',false],['MetaLeft',false]
  ]);
  firstBoot.switchBoard();
  assert.equal(firstBoot.$('desktop-move-wizard').hidden, true);
  assert.equal(firstBoot.$('desktop-login-guide').hidden, true);
  const unavailable = fixture({setup:true,quick:true,quickFailure:{
    code:'desktop-authentication-failed', error:'authentication failed', login_stage:'usb-unavailable'
  }});
  unavailable.desktop.refresh({key:'board-a',serial:'SERIAL-A'});
  await tick(); unavailable.$('b-desktop').fire('click'); await tick(); await tick();
  assert.match(unavailable.$('desktop-overlay').textContent,/入口凭据/);
  assert.match(unavailable.$('desktop-login-stage').textContent,/USB ADB 未就绪/);
  assert.equal(unavailable.$('desktop-login-guide').hidden,false);
  assert.equal(unavailable.$('desktop-move-wizard').hidden,true);
  assert.equal(unavailable.sockets.length,0);
  const fallback = fixture({setup:true,quick:true,stage:'usb-unavailable'});
  await fallback.open();
  assert.match(fallback.$('desktop-login-stage').textContent,/USB ADB 未就绪/);
  assert.equal(fallback.$('desktop-move-wizard').hidden,true);
  fallback.desktop.close();
  const failure=fixture({connectionFailure:{error:'证书不受信任 · ERRCONNECT_TLS_CONNECT_FAILED',code:'desktop-certificate-rejected',
    details:{stage:'certificate',native_code:'0x00020008',traceback:'File "/server/desktop.py", line 10\nTLS failed <script>'}}});
  failure.desktop.refresh({key:'board-a',serial:'SERIAL-A'});await tick();failure.$('b-desktop').fire('click');await tick();await tick();
  assert.strictEqual(failure.$('desktop-error').hidden,false);assert.strictEqual(failure.$('desktop-error').open,false);
  assert.ok(failure.$('desktop-error-details').textContent.includes('0x00020008'));
  assert.ok(failure.$('desktop-error-details').textContent.includes('<script>'));
  assert.strictEqual(failure.$('desktop-error-details').children.filter(node => node.nodeType === 1).length,0,
    'details are text, never server-supplied markup');
  failure.$('desktop-error-copy').fire('click');assert.ok(failure.clipboard().copied.includes('traceback'));
  failure.switchBoard();assert.strictEqual(failure.$('desktop-error').hidden,true);
  const f = fixture(), ws = await f.open(), $ = f.$;
  assert.strictEqual(ws.protocol, 'decklab-desktop-v1');
  assert.ok(ws.url.startsWith('ws://decklab.test/api/desktop/stream?'));
  assert.ok(!/password|token=/.test(ws.url));
  assert.ok($('detail').classList.contains('desktop-active'));
  assert.strictEqual($('desktop-panel').hidden, false);
  assert.strictEqual(f.calls.find(x => x.url === '/api/desktop/open').body.client_id, f.window.DeckLabUI.clientId);
  assert.strictEqual(f.calls.filter(x => x.url.startsWith('/api/desktop/frame')).length, 0, 'continuous viewing must never poll screenshots');
  assert.strictEqual(ws.sent[0].type, 'observed');
  ws.server({type: 'observed', ok: true, frame_id: 'mode-1', sequence: 1});
  f.intervals.find(x => x.ms === 5000).fn();
  ws.server({type: 'heartbeat', ok: true});
  ws.server({type: 'bound', ok: true});
  assert.strictEqual(ws.readyState, 1, 'real observed/heartbeat/bind receipts keep the stream open');
  assert.deepStrictEqual(JSON.parse(JSON.stringify(ws.sent.at(-1))), {type: 'observed', frame_id: 'mode-1', sequence: 1}, 'quiet desktops renew only the flushed observation');
  ws.server(f.frame(2, {x: 4, y: 5, rect_width: 20, rect_height: 10})); await tick(); await tick();
  assert.strictEqual(f.displays[0].rectangles.length, 2, 'native deltas render without any capture request');
  const canvas = $('desktop-image');
  canvas.fire('pointerdown', {button: 0, pointerId: 1, clientX: 100, clientY: 50});
  for (let i = 0; i < 10; i++) canvas.fire('pointermove', {clientX: 110 + i, clientY: 50});
  await tick();
  f.keyboards.at(-1).press(0xffe3, 'ControlLeft', true);
  canvas.fire('pointerup', {button: 0, pointerId: 1, clientX: 120, clientY: 50});
  assert.strictEqual(ws.inputs().length, 1, 'wait for the single in-flight input acknowledgement');
  ws.ackAll();
  const inputs = ws.inputs();
  assert.deepStrictEqual([inputs[0].event.x, inputs[0].event.y, inputs[0].event.buttons], [500, 250, 1]);
  assert.deepStrictEqual(inputs.slice(1).map(x => x.event.type), ['pointer', 'key', 'pointer']);
  assert.strictEqual(inputs[1].event.x, 595, 'pointer movement coalesces without skipping key/button order');
  assert.strictEqual(inputs.at(-1).event.buttons, 0);
  assert.deepStrictEqual(inputs.map(x => x.seq), [1, 2, 3, 4]);
  assert.strictEqual(inputs[0].frame_id, 'mode-1');
  f.keyboards.at(-1).press(65, 'KeyA', true); // queued behind one in-flight key
  f.keyboards.at(-1).press(66, 'KeyB', true);
  canvas.fire('blur'); ws.ackAll();
  assert.strictEqual(ws.inputs().filter(x => x.event.code === 'KeyB').length, 0, 'focus loss drops unsent keys instead of replaying');
  assert.strictEqual(ws.sent.at(-1).type, 'release_all');
  canvas.focus(); $('desktop-key').fire('click');
  ws.server(f.frame(3, {reset: true, frame_id: 'mode-after-blur'})); await tick(); await tick(); ws.ackAll();
  const combo = ws.inputs().slice(-6).map(x => [x.event.code, x.event.down]);
  assert.deepStrictEqual(combo, [['ControlLeft', true], ['AltLeft', true], ['Delete', true], ['Delete', false], ['AltLeft', false], ['ControlLeft', false]]);
  canvas.fire('wheel', {clientX: 20, clientY: 10, deltaY: 120, deltaMode: 0}); ws.ackAll();
  assert.strictEqual(ws.inputs().at(-1).event.steps, 3);
  $('desktop-scale').value = '1.5'; $('desktop-scale').fire('change'); assert.strictEqual(f.displays[0].scale, 1.5);
  const locks = [];
  f.window.navigator.keyboard = {lock: async codes => { locks.push(Array.from(codes)); }, unlock: () => locks.push('released')};
  $('desktop-fullscreen').fire('click'); await tick(); assert.strictEqual(f.document.fullscreenElement, $('desktop-panel'));
  f.fireGlobal('fullscreenchange'); assert.strictEqual($('desktop-fullscreen').textContent, '退出全屏');
  assert.deepEqual(locks, [['MetaLeft', 'MetaRight', 'Tab']]);
  const beforeF8 = ws.inputs().length;
  $('desktop-f8-super').checked = true; $('desktop-f8-super').fire('change');
  canvas.fire('keydown',{code:'F8'});
  canvas.fire('keydown',{code:'F8',repeat:true});
  f.keyboards.at(-1).press(0x65,'KeyE',true);
  f.keyboards.at(-1).press(0x65,'KeyE',false);
  canvas.fire('keyup',{code:'F8'});
  ws.ackAll();
  assert.deepEqual(ws.inputs().slice(beforeF8).map(m=>[m.event.code,m.event.down]), [
    ['MetaLeft',true],['KeyE',true],['KeyE',false],['MetaLeft',false]]);
  $('desktop-f8-super').checked = false; $('desktop-f8-super').fire('change');
  const metaCount = () => ws.inputs().filter(m => m.event.code === 'MetaRight').length;
  const originalMeta = metaCount();
  const metaPress = () => { for (const type of ['keydown','keyup']) canvas.fire(type,{code:'MetaRight'}); ws.ackAll(); };
  metaPress();
  assert.equal(metaCount(), originalMeta + 2, 'the locked physical key is delivered once');
  f.document.fullscreenElement = null; f.fireGlobal('fullscreenchange');
  metaPress();
  assert.equal(metaCount(), originalMeta + 2, 'a local system key is not duplicated remotely');
  assert.strictEqual(locks.at(-1), 'released');
  assert.deepStrictEqual(f.clipboard(), {reads: 0, writes: 0, copied: ''});
  $('desktop-clipboard-toggle').fire('click'); ws.server({type:'clipboard',text:'REMOTE'}); ws.ackAll();
  assert.strictEqual($('desktop-text').value, 'REMOTE');
  assert.strictEqual(f.clipboard().writes, 0, 'the fallback view never writes the host clipboard');
  $('desktop-clipboard-toggle').fire('click');
  const paste = text => canvas.fire('paste',{clipboardData:{getData:type=>type==='text/plain'?text:''}});
  const beforePaste = ws.inputs().length;
  paste('中文 😀');
  assert.strictEqual(ws.inputs().length,beforePaste+1);
  assert.strictEqual(ws.inputs().at(-1).event.type,'clipboard');
  ws.ackAll();
  assert.deepStrictEqual(ws.inputs().slice(beforePaste).map(x => x.event.code || x.event.type),
    ['clipboard','ControlLeft','KeyV','KeyV','ControlLeft']);
  assert.strictEqual(ws.inputs()[beforePaste].event.text,'中文 😀');
  const beforeCopy = ws.inputs().length;
  canvas.fire('keydown',{code:'KeyC',ctrlKey:true});
  canvas.fire('keyup',{code:'KeyC',ctrlKey:true});
  ws.ackAll(); await pause(170);
  assert.deepStrictEqual(ws.inputs().slice(beforeCopy).map(x => x.event.code || x.event.type),
    ['ControlLeft','KeyC','KeyC','ControlLeft','clipboard-read']);
  ws.server({type:'clipboard',text:'COPIED'}); ws.ackAll(); await tick();
  assert.deepStrictEqual(f.clipboard(),{reads:0,writes:1,copied:'COPIED'});
  assert.strictEqual($('desktop-clipboard').hidden,true);
  $('desktop-clipboard-toggle').fire('click'); ws.server({type:'clipboard',available:false}); ws.ackAll();
  assert.strictEqual($('desktop-text').value,'');
  assert.ok($('desktop-status').textContent.includes('暂无可读'));
  ws.server({type:'ready',session:{id:'session-SERIAL-A',serial:'SERIAL-A'},capabilities:{text:true,clipboard:{read:true,write:true,encoding:'latin-1'}}});
  paste('中文'); ws.ackAll();
  assert.strictEqual(ws.inputs().at(-1).event.type,'text','Unicode VNC input falls back to typing');
  assert.strictEqual(ws.inputs().at(-1).event.text,'中文');
  f.edit('desktop-paste-text', '手动粘贴');
  $('desktop-paste-submit').fire('click'); ws.ackAll();
  assert.strictEqual(ws.inputs().at(-1).event.text,'手动粘贴');
  f.edit('desktop-paste-text', '');
  $('desktop-paste-submit').fire('click'); await tick(); ws.ackAll();
  assert(ws.inputs().some(m=>m.event.type==='clipboard' && m.event.text==='LOCAL'));
  const beforeRepeat = ws.inputs().length;
  canvas.fire('keydown',{ctrlKey:true,code:'KeyV',repeat:true}); ws.ackAll();
  assert.equal(ws.inputs().length,beforeRepeat);
  const beforeInvalid = ws.inputs().length;
  for (const invalid of ['a\0b','\ud800','\udc00','中'.repeat(1025),'a'.repeat(32769)]) {
    paste(invalid); ws.ackAll();
    assert.strictEqual(ws.inputs().length,beforeInvalid,'invalid or oversized text never reaches the native provider');
  }
  paste('😀'.repeat(1024)); ws.ackAll();
  assert.strictEqual(ws.inputs().at(-1).event.text,'😀'.repeat(1024));
  const oldCanvas = canvas, oldDraws = f.displays[0].rectangles.length;
  f.switchBoard(); assert.strictEqual(ws.readyState, 3);
  ws.server(f.frame(3)); await tick(); assert.strictEqual(f.displays[0].rectangles.length, oldDraws, 'old stream cannot paint another board');
  assert.strictEqual(f.calls.filter(x => x.url === '/api/desktop/close').length, 0, 'changing views never closes the MCP/native session');
  const ws2 = await f.open(); assert.notStrictEqual($('desktop-image'), oldCanvas, 'fresh canvas isolates late noVNC image decodes');
  ws2.server({type: 'error', error: '输入结果未知', needs_observation: true}); await tick();
  assert.strictEqual(ws2.readyState, 3);
  assert.ok($('desktop-status').textContent.includes('未知'));
  assert.strictEqual(f.sockets.length, 2, 'disconnects never automatically reconnect or replay input');
  f.desktop.close();
  const g = fixture(), ws3 = await g.open();
  ws3.server(g.frame(3)); await tick(); assert.strictEqual(ws3.readyState, 3, 'a missing dirty rectangle requires a fresh observation');
  g.desktop.close();
  const observer = fixture(), observerSocket = await observer.open({view_only:true});
  const viewer = observer.$('desktop-image'), tools = observer.$('desktop-input-tools');
  const controls = () => Array.from(tools.children, el => el.id);
  assert.deepStrictEqual(controls(), ['desktop-status']);
  assert.strictEqual(observer.$('desktop-status').textContent, '已连接 · 只读');
  assert.strictEqual(viewer.getAttribute('aria-label'), '只读远程桌面');
  assert.strictEqual(observer.$('desktop-clipboard').hidden, true);
  viewer.focus();
  viewer.fire('pointerdown', {button:0,clientX:40,clientY:30});
  observer.keyboards.at(-1).press(65,'KeyA',true);
  viewer.fire('wheel',{deltaY:10,clientX:40,clientY:30});
  viewer.fire('paste',{clipboardData:{getData:()=>'not sent'}});
  observerSocket.server({type:'reset',needs_observation:true});
  observerSocket.server(observer.frame(2,{reset:true,frame_id:'readonly-new-mode'}));
  await tick(); await tick();
  observer.$('desktop-close').fire('click');
  observer.document.hidden = true; observer.fireGlobal('visibilitychange');
  observer.intervals.find(x=>x.ms===5000).fn();
  observer.document.hidden = false; observer.fireGlobal('visibilitychange');
  observer.$('b-desktop').fire('click'); await tick(); await tick();
  assert.strictEqual(observer.sockets.length,1);
  assert.strictEqual(observerSocket.sent.at(-1).frame_id,'readonly-new-mode');
  assert.strictEqual(observer.$('desktop-status').textContent,'已连接 · 只读');
  assert.deepStrictEqual(controls(),['desktop-status']);
  assert.strictEqual(observer.keyboards.at(-1).grabbed,undefined);
  assert.deepStrictEqual(observer.clipboard(),{reads:0,writes:0,copied:''});
  observer.desktop.close();
  assert(observerSocket.sent.some(m=>m.type==='heartbeat'));
  assert(observerSocket.sent.every(m=>m.type==='observed' || m.type==='heartbeat'),
    'physical input, focus loss, reset and detach leave the display stream read-only');
  const nextControl = await observer.open(); // An older station has no view_only field.
  assert(controls().includes('desktop-super'));
  observer.$('desktop-image').fire('pointerdown', {button:0,clientX:40,clientY:30});
  assert.strictEqual(nextControl.inputs().at(-1).event.type,'pointer');
  observer.desktop.close();
  const reset = fixture(), resetSocket = await reset.open();
  resetSocket.server({type: 'reset', needs_observation: true, reason: 'frame-gap'});
  reset.$('desktop-image').fire('pointerdown', {button: 0, clientX: 20, clientY: 10});
  assert.strictEqual(resetSocket.inputs().length, 0, 'reset disables input until a full frame flushes');
  resetSocket.server(reset.frame(4, {frame_id: 'mode-2', reset: true})); await tick(); await tick();
  assert.strictEqual(resetSocket.readyState, 1);
  assert.strictEqual(resetSocket.sent.filter(x=>x.type==='release_all').length, 0, 'server reset does not start an endless client release/resync cycle');
  reset.$('desktop-image').fire('pointerdown', {button: 0, clientX: 20, clientY: 10});
  assert.strictEqual(resetSocket.inputs().at(-1).frame_id, 'mode-2');
  reset.desktop.close();
  const timeout = fixture({ackTimeout: 15}), timeoutSocket = await timeout.open();
  timeout.$('desktop-image').fire('pointerdown', {button: 0, clientX: 20, clientY: 10});
  timeout.$('desktop-image').fire('pointerup', {button: 0, clientX: 20, clientY: 10});
  await pause(35);
  assert.strictEqual(timeoutSocket.readyState, 3, 'unknown input receipt closes instead of resending');
  assert.strictEqual(timeoutSocket.inputs().length, 1, 'queued input never replays after an unknown outcome');
  assert.strictEqual(timeout.sockets.length, 1);
  timeout.desktop.close();
  const staleRender = fixture(), staleSocket = await staleRender.open();
  let finishOldRender;
  staleRender.displays[0].wait = new Promise(resolve => { finishOldRender = resolve; });
  staleSocket.server(staleRender.frame(2)); await tick();
  staleRender.desktop.close();
  const tabs = fixture(), tabSocket = await tabs.open();
  const initialObservations = tabSocket.sent.filter(x=>x.type==='observed').length;
  tabs.$('desktop-close').fire('click');
  assert.strictEqual(tabSocket.readyState, 1, 'returning to the terminal keeps the same desktop transport');
  tabSocket.ackAll();
  tabSocket.server(tabs.frame(2, {reset:true,frame_id:'hidden-fresh-mode'})); await tick(); await tick();
  assert.strictEqual(tabs.displays[0].rectangles.length, 2, 'hidden desktop still consumes incremental display updates');
  assert.strictEqual(tabSocket.sent.filter(x=>x.type==='observed').length, initialObservations, 'hidden desktop never observes or authorizes input');
  tabs.intervals.find(x=>x.ms===5000).fn();
  assert.strictEqual(tabSocket.sent.at(-1).type, 'heartbeat', 'only heartbeat keeps the hidden transport alive');
  tabs.$('desktop-image').fire('pointerdown', {button:0,clientX:20,clientY:10});
  tabs.$('desktop-clipboard-toggle').fire('click');
  assert.strictEqual(tabSocket.inputs().length, 0, 'hidden physical events and toolbar clicks never enqueue input');
  tabs.$('b-desktop').fire('click'); await tick(); await tick();
  assert.strictEqual(tabs.sockets.length, 1, 'same-page return uses no replacement handshake or native cleanup wait');
  assert.strictEqual(tabs.calls.filter(x=>x.url==='/api/desktop/open').length, 1);
  assert.strictEqual(tabSocket.sent.at(-1).type, 'observed');
  assert.strictEqual(tabSocket.sent.at(-1).frame_id, 'hidden-fresh-mode');
  tabs.$('desktop-close').fire('click'); tabs.$('b-desktop').fire('click'); await tick();
  assert.strictEqual(tabs.sockets.length, 1, 'immediate return before release ack also keeps the same transport');
  tabSocket.ackAll(); tabSocket.server(tabs.frame(3,{reset:true,frame_id:'immediate-return-mode'})); await tick(); await tick();
  tabs.$('desktop-image').fire('pointerdown', {button:0,clientX:20,clientY:10});
  assert.strictEqual(tabSocket.inputs().at(-1).frame_id, 'immediate-return-mode');
  tabSocket.ackAll(); tabs.document.hidden = true; tabs.fireGlobal('visibilitychange'); tabSocket.ackAll();
  const beforeHiddenObservation = tabSocket.sent.filter(x=>x.type==='observed').length;
  tabSocket.server(tabs.frame(4,{reset:true,frame_id:'page-visible-again-mode'})); await tick(); await tick();
  assert.strictEqual(tabSocket.sent.filter(x=>x.type==='observed').length,beforeHiddenObservation,'a background browser tab never observes even after a fresh frame');
  tabs.document.hidden = false; tabs.fireGlobal('visibilitychange'); await tick(); await tick();
  assert.strictEqual(tabSocket.sent.at(-1).type,'observed');
  assert.strictEqual(tabSocket.sent.at(-1).frame_id,'page-visible-again-mode','a quiet display re-observes its flushed frame when the browser tab becomes visible');
  tabs.desktop.close(); assert.strictEqual(tabSocket.readyState, 3, 'closing the board still detaches the transport');
  const toolbar = fixture(), toolbarSocket = await toolbar.open();
  toolbar.$('desktop-image').fire('blur');
  toolbarSocket.server(toolbar.frame(2));
  assert.strictEqual(toolbarSocket.readyState, 1, 'old in-transit deltas before release ack are ignored');
  toolbarSocket.ackAll(); toolbar.$('desktop-clipboard-toggle').fire('click');
  assert.strictEqual(toolbarSocket.inputs().length, 0, 'one new toolbar click waits for a complete observation');
  toolbarSocket.server(toolbar.frame(3, {reset: true, frame_id: 'fresh-after-release'})); await tick(); await tick();
  assert.strictEqual(toolbarSocket.inputs().length, 1);
  assert.strictEqual(toolbarSocket.inputs()[0].event.type, 'clipboard-read');
  assert.strictEqual(toolbarSocket.inputs()[0].frame_id, 'fresh-after-release');
  toolbarSocket.ackAll();
  toolbarSocket.server(toolbar.frame(4)); await tick(); await tick();
  assert.strictEqual(toolbarSocket.inputs().length, 1, 'fresh display updates never repeat the toolbar action');
  toolbar.$('desktop-image').fire('blur'); toolbarSocket.ackAll();
  toolbar.$('desktop-clipboard-toggle').fire('click'); // close the fallback panel
  toolbar.$('desktop-clipboard-toggle').fire('click'); // a new read waits for observation
  toolbar.switchBoard(); toolbarSocket.server(toolbar.frame(5, {reset: true})); await tick();
  const replacement = await toolbar.open();
  assert.strictEqual(replacement.inputs().length, 0, 'a pending toolbar intent never crosses a board/version change');
  toolbar.desktop.close();
  const freshSocket = await staleRender.open();
  finishOldRender(); await tick(); await tick();
  staleRender.displays.at(-1).wait = new Promise(() => {});
  for (let seq = 2; seq <= 18; seq++) freshSocket.server(staleRender.frame(seq));
  assert.strictEqual(freshSocket.readyState, 3, 'late render completion from another connection cannot weaken the 16-frame backpressure limit');
  staleRender.desktop.close();
  const setup = fixture({setup:true});
  setup.desktop.refresh({key:'board-a',serial:'SERIAL-A'}); await tick();
  assert.strictEqual(setup.$('b-desktop').hidden,false,'unconfigured boards keep a discoverable desktop entry');
  setup.$('b-desktop').fire('click'); await tick(); await tick();
  assert.strictEqual(setup.$('desktop-connection').hidden,false);
  assert.strictEqual(setup.calls.filter(x=>x.url==='/api/desktop/discover').length,1);
  assert.strictEqual(setup.calls.filter(x=>x.url==='/api/desktop/open').length,0,'discovery never logs in');
  setup.$('desktop-services').value='rdp-service'; setup.$('desktop-services').fire('change');
  assert.strictEqual(setup.$('desktop-certificate-policy').value,'accept');
  assert.strictEqual(setup.$('desktop-pin-field').hidden,true);
  setup.edit('desktop-certificate-policy', 'pin', 'change');
  setup.$('desktop-trust').checked=false; setup.$('desktop-trust').fire('change');
  setup.edit('desktop-password', 'server-only'); setup.$('desktop-connection').fire('submit'); await tick();
  assert.strictEqual(setup.calls.filter(x=>x.url==='/api/desktop/configure').length,0,'optional pins still need human trust');
  setup.edit('desktop-certificate-policy', 'accept', 'change');
  setup.$('desktop-connection').fire('submit'); await tick(); await tick();
  const submitted=setup.calls.find(x=>x.url==='/api/desktop/configure').body;
  assert.strictEqual(submitted.candidate_id,'rdp-service');
  assert.strictEqual(submitted.certificate_policy,'accept');
  assert.strictEqual(submitted.certificate_sha256,'');
  assert.strictEqual(submitted.client_id,setup.window.DeckLabUI.clientId);
  assert.strictEqual(setup.calls.filter(x=>x.url==='/api/desktop/open').length,1);
  assert.strictEqual(setup.$('desktop-password').value,'','passwords disappear from the form after saving');
  setup.desktop.close();
  const pinned = fixture({setup:true,
    saved:{provider:'rdp',host:'10.0.0.2',port:3389,username:'rdp',password_saved:true,certificate_sha256:'a'.repeat(64)},
    connectionFailure:{code:'desktop-certificate-rejected',error:'证书已更换'}});
  pinned.desktop.refresh({key:'board-a',serial:'SERIAL-A'}); await tick();
  pinned.$('b-desktop').fire('click'); await tick(); await tick();
  assert.strictEqual(pinned.$('desktop-connect-without-pin').hidden,false);
  pinned.$('desktop-connect-without-pin').fire('click'); await tick(); await tick();
  const recovery = pinned.calls.find(x=>x.url==='/api/desktop/configure').body;
  assert.strictEqual(recovery.certificate_policy,'accept');
  assert.strictEqual(recovery.reuse_password,true);
  assert.strictEqual(recovery.password,undefined);
  assert.strictEqual(pinned.sockets.length,1);
  pinned.desktop.close();
  const vncSetup=fixture({setup:true});vncSetup.desktop.refresh({key:'board-a',serial:'SERIAL-A'});await tick();
  vncSetup.$('b-desktop').fire('click');await tick();await tick();
  vncSetup.$('desktop-services').value='vnc-service';vncSetup.$('desktop-services').fire('change');
  assert.strictEqual(vncSetup.$('desktop-certificate-field').hidden,true);
  vncSetup.$('desktop-connection').fire('submit');await tick();await tick();
  assert.strictEqual(vncSetup.calls.find(x=>x.url==='/api/desktop/configure').body.provider,'vnc');
  vncSetup.desktop.close();
  let finishDiscovery;
  const lateSetup=fixture({setup:true,discovery:()=>new Promise(resolve=>{finishDiscovery=resolve;})});
  lateSetup.desktop.refresh({key:'board-a',serial:'SERIAL-A'});await tick();lateSetup.$('b-desktop').fire('click');await tick();
  lateSetup.switchBoard();await tick();finishDiscovery({candidates:[{id:'old',host:'old-board',provider:'vnc',port:5900}]});await tick();
  assert.strictEqual(lateSetup.$('desktop-host').value,'','late discovery never replaces the new board fields');
  assert.strictEqual(lateSetup.calls.filter(x=>x.url==='/api/desktop/open').length,0);
  lateSetup.desktop.close();
  let receiveDiscovery;
  const editing = fixture({setup:true,discovery:() => new Promise(resolve => {receiveDiscovery = resolve;})});
  editing.desktop.refresh({key:'board-a',serial:'SERIAL-A'});
  editing.$('b-desktop').fire('click'); await tick();
  editing.edit('desktop-host', 'operator.example.test');
  receiveDiscovery({candidates:[{id:'detected',provider:'rdp',host:'detected.example.test',port:3389}]});
  await tick();
  assert.strictEqual(editing.$('desktop-host').value, 'operator.example.test');
  assert.strictEqual(editing.$('desktop-services').value, '');
  assert.strictEqual(editing.calls.filter(x => x.url === '/api/desktop/configure').length, 0);
  editing.desktop.close();
  const ended=fixture({closeFailure:404});await ended.open();
  ended.$('desktop-disconnect').fire('click');await tick();await tick();
  assert.ok(ended.$('desktop-status').textContent.includes('重新连接'),'a session the server already dropped still disconnects locally');
  ended.$('desktop-settings').fire('click');
  assert.ok(!ended.$('desktop-status').textContent.includes('先断开'),'settings open after the server dropped the session');
  ended.desktop.close();
  const failedClose=fixture({setup:true,saved:{provider:'rdp',host:'desktop.example.test',port:3389,username:'rdp'},closeFailure:500});await failedClose.open();
  failedClose.$('desktop-disconnect').fire('click');await tick();await tick();
  failedClose.$('desktop-settings').fire('click');
  assert.equal(failedClose.$('desktop-connection').hidden,false,'settings remain accessible after a disconnect failure');
  assert.equal(failedClose.$('desktop-save-connect').textContent,'保存并重新连接');
  failedClose.$('desktop-connection').fire('submit');await tick();await tick();
  assert.equal(failedClose.calls.filter(x=>x.url==='/api/desktop/configure').length,0,'save waits for a confirmed close');
  failedClose.desktop.close();
  for (const outcome of ['closed', 'unconfirmed', 'switched']) {
    let finish;
    const previous = fixture({connectionId:'link-a', previous:{id:'original-session'},
      closePrevious:() => new Promise(resolve => { finish = resolve; })});
    previous.desktop.refresh({key:'board-a', serial:'SERIAL-A', connectionId:'link-a'});
    previous.$('b-desktop').fire('click'); await tick(); await tick();
    assert.equal(previous.$('desktop-replace').hidden, false);
    previous.$('desktop-replace').fire('click'); previous.$('desktop-replace').fire('click'); await tick();
    const closes = previous.calls.filter(call => call.url === '/api/desktop/close');
    assert.deepEqual(closes.map(({body}) => body), [{key:'board-a', serial:'SERIAL-A',
      client_id:previous.window.DeckLabUI.clientId, sid:'original-session', takeover:true, connection_id:'link-a'}]);
    if (outcome === 'switched') previous.switchBoard();
    finish({ok:outcome !== 'unconfirmed'}); await tick(); await tick();
    assert.equal(previous.calls.filter(call => call.url === '/api/desktop/open').length, outcome === 'closed' ? 2 : 1);
    previous.desktop.close();
  }
  for (const state of ['empty','original','replacement','unavailable']) {
    const config = {connectionId:attached.connectionId,previous:{id:'original-session'},
      closePrevious() {
        if (state === 'empty') config.previous = null;
        if (state === 'replacement') config.previous = {id:'replacement'};
        if (state === 'unavailable') config.readSettings = () => { throw new Error('lost status'); };
        throw new Error('lost close');
      }};
    const f = await enter(config);
    const before = f.calls.length;
    f.$('desktop-replace').fire('click'); await tick(); await tick();
    assert.deepEqual(f.calls.slice(before).map(c => c.url.split('?')[0]),
      ['/api/desktop/close','/api/desktop/sessions',...(state === 'empty'?['/api/desktop/open']:[])],
      'a lost close requires affirmative evidence that no desktop remains');
    f.desktop.close();
  }
  console.log('Desktop UI: native incremental stream, noVNC rendering/input, ordered drag/keys, release, clipboard, fullscreen and stale isolation passed');
})().catch(error => { console.error(error); process.exitCode = 1; }).finally(() => { for (const close of cleanup) close(); });
