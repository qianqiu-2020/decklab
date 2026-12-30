'use strict';
const {readAsset} = require('./browser_assets');

const assert = require('node:assert/strict');
const {createHash,webcrypto} = require('node:crypto');
const vm = require('node:vm');
const {prepareElements, loadPreact} = require('./preact-dom');

const scripts = ['ui-common.js', 'share.js'].map(name => ({
  name,
  source: readAsset('static/' + name).toString(),
}));
const station = 'https://station.example.test:9443';
const local = 'http://127.0.0.1:8898';
const lan = 'http://192.0.2.161:8898';
const boardA = {key:'board-a', label:'Board A', serial:'SN-A'};
const boardB = {key:'board-b', label:'Board B', serial:'SN-B'};
const tick = () => new Promise(resolve => setImmediate(resolve));
const deferred = () => {
  let resolve, reject;
  const promise = new Promise((accept, decline) => { resolve = accept; reject = decline; });
  return {promise, resolve, reject};
};

class Element {
  constructor(tag, document) {
    this.tagName = tag;
    this.document = document;
    this.children = [];
    this.attributes = {};
    this.dataset = {};
    this.events = {};
    this.style = {};
    this.id = this.value = '';
    this.open = this.hidden = this.disabled = this.readOnly = false;
  }
  get textContent() { return this.children.map(child => child.textContent).join(''); }
  set textContent(value) {
    for (const child of this.children) child.parentNode = null;
    this.children = [];
    if (value) this.appendChild(this.document.createTextNode(value));
  }
  appendChild(child) { return this.insertBefore(child, null); }
  insertBefore(child, before) {
    if (child === before) return child;
    child.remove();
    this.children.splice(before ? this.children.indexOf(before) : this.children.length, 0, child);
    child.parentNode = this;
    return child;
  }
  remove() { this.parentNode?.removeChild(this); }
  setAttribute(name, value) { this.attributes[name] = String(value); }
  getAttribute(name) { return this.attributes[name] ?? null; }
  removeAttribute(name) { delete this.attributes[name]; }
  addEventListener(name, callback) { (this.events[name] ||= []).push(callback); }
  removeEventListener(name, callback) {
    this.events[name] = (this.events[name] || []).filter(listener => listener !== callback);
  }
  emit(type) {
    for (const listener of this.events[type] || []) listener.call(this, {type, target:this, currentTarget:this});
  }
  click() { if (!this.disabled) this.emit('click'); }
  showModal() { this.open = true; }
  close() { this.open = false; queueMicrotask(() => this.emit('close')); }
  focus() { this.document.activeElement = this; }
  select() { this.selectionStart = 0; this.selectionEnd = this.value.length; }
}

prepareElements(Element);
for (const event of ['click', 'change', 'input']) Element.prototype['on' + event] = null;

async function fixture(access = {}, origin = local) {
  const requests = [], grants = [], members = [], copied = [];
  let selected = boardA;
  const controls = {nativeCopies:0, rejectClipboard:false, rejectLink:false};
  const document = {
    activeElement:null,
    createElement(tag) { return new Element(tag, document); },
    createElementNS(namespace, tag) { return new Element(tag, document); },
    getElementById(id) {
      function find(node) {
        if (node.id === id) return node;
        for (const child of node.childNodes || []) {
          const match = find(child);
          if (match) return match;
        }
        return null;
      }
      return find(document.body);
    },
    execCommand(command) {
      assert.equal(command, 'copy');
      controls.nativeCopies++;
      return !controls.rejectNativeCopy;
    },
  };
  document.body = document.createElement('body');
  for (const [tag, id] of [
    ['span','web-share-platform-controls'], ['span','web-share-device-control'], ['span','web-share-agent-control'],
    ['span','share-status'], ['div','device-share-status'], ['dialog','agent-share-dialog'], ['dialog','collaboration-dialog'],
  ]) {
    const node = document.createElement(tag);
    node.id = id;
    document.body.appendChild(node);
  }
  const windowEvents = document.createElement('window');
  const context = {
    addEventListener:windowEvents.addEventListener.bind(windowEvents),
    removeEventListener:windowEvents.removeEventListener.bind(windowEvents),
    document, location:new URL(origin), URL, TextDecoder, TextEncoder, AbortController, setTimeout, clearTimeout,
    DeckLabShareSelection:() => selected,
    DeckLabI18n:{setDefaultLocale() {}},
    navigator:{clipboard:{async writeText(text) {
      const hold = controls.clipboardGate;
      controls.clipboardGate = null;
      if (hold) await hold.promise;
      if (controls.rejectClipboard) throw new Error('Fixture clipboard permission denied');
      copied.push(text);
    }}},
    async fetch(route, options = {}) {
      const body = options.body ? JSON.parse(options.body) : undefined;
      requests.push({route, method:options.method, body});
      let result;
      switch (route) {
        case '/api/access':
          if (options.headers?.['X-DeckLab-Check'] === 'windows-firewall') {
            assert.equal(options.mode, 'same-origin');
            assert.equal(options.cache, 'no-store');
            assert.equal(options.body, undefined);
            controls.probe = options.signal;
            if (controls.firewall) return controls.firewall(options.signal);
          }
          result = {share_enabled:true, agent_share_enabled:true, mcp_enabled:true, mcp_url:'/mcp', lan_hosts:['192.0.2.161'], ...access};
          break;
        case '/api/share-link': {
          if (controls.rejectLink) throw new Error('Fixture network unavailable');
          const hold = controls.linkGate;
          controls.linkGate = null;
          if (hold) await hold.promise;
          result = {path:'/share/fixture-web-link'};
          break;
        }
        case '/api/collaborators': {
          if (body?.action === 'invite') {
            const member = {...body, id:'fixture-member-' + (members.length + 1), expires:Date.now()/1000 + body.ttl};
            members.push(member);
            result = {member, path:'/share/member-fixture-invite'};
          } else result = {members:[...members]};
          break;
        }
        case '/api/agent-grants':
          result = {grants:grants.map(grant => ({...grant}))};
          break;
        case '/api/agent-share': {
          const grant = {id:'fixture-' + (grants.length + 1), actor:'Fixture Agent', created:1, ...body};
          grants.push(grant);
          const hold = controls.grantGate;
          controls.grantGate = null;
          if (hold) await hold.promise;
          result = {grant, token:token(grant.id)};
          break;
        }
        case '/api/agent-revoke':
          grants.find(grant => grant.id === body.id).revoked = 2;
          result = {sessions_closed:true};
          break;
        default:
          throw new Error('Unexpected fixture request ' + route);
      }
      return {ok:true, json:async () => result};
    },
  };
  context.window = context;
  loadPreact(context);
  for (const {name, source} of scripts) {
    vm.runInNewContext(source, context, {filename:'static/' + name});
  }
  await tick();
  function byId(id) {
    const node = document.getElementById(id);
    assert.ok(node, 'Missing mounted element ' + id);
    return node;
  }
  return {
    document, context, byId, copied, controls, grants, requests, windowEvents,
    count:route => requests.filter(request => request.route === route).length,
    async click(id) { byId(id).click(); await tick(); },
    change(id, value, event = 'change') {
      const node = byId(id);
      node.value = value;
      node.emit(event);
    },
    select(board) {
      selected = board;
      context.DeckLabSharing.selectionChanged();
    },
  };
}

const token = id => 'fixture-only-token-' + id;
const config = fixture => Object.values(JSON.parse(fixture.byId('agent-share-text').value).mcpServers)[0];
const archiveOrigin = fixture => fixture.context.DeckLabPageShareOrigin();

async function grantLifecycle() {
  const h = await fixture();
  assert.equal(h.byId('b-share').hidden, false);
  assert.equal(h.byId('b-device-share').hidden, false);
  assert.equal(h.byId('b-agent-share').disabled, false);
  await h.click('b-agent-share');
  assert.match(h.byId('agent-share-prompt-help').textContent, /生成授权后会附上 MCP 配置/);
  assert.doesNotMatch(h.byId('agent-share-dialog').textContent, /stdio|pip install|SKILL\.md/);
  assert.ok(h.document.getElementById('agent-share-format') === null, 'unexpected element agent-share-format');
  assert.equal(h.byId('agent-share-scope').value, 'all');
  assert.match(h.byId('agent-share-prompt').value, /list_devices.*SN-A/);
  assert.doesNotMatch(h.byId('agent-share-prompt').value, /mcpServers|Bearer/);
  await h.click('agent-share-copy-prompt');
  assert.match(h.copied.at(-1), /list_devices.*SN-A/);
  assert.doesNotMatch(h.copied.at(-1), /mcpServers|Bearer/);
  assert.equal(h.count('/api/agent-share'), 0);
  assert.equal(h.byId('agent-share-copy-endpoint').disabled, false);
  assert.equal(h.byId('agent-share-address-mode').value, 'lan');
  assert.equal(h.byId('agent-share-url').value, lan);
  await h.click('agent-share-copy-endpoint');
  assert.equal(h.copied.at(-1), lan + '/mcp');
  assert.equal(h.grants.length, 0, 'copying the endpoint must not mint a token');
  h.change('agent-share-address-mode', 'local');
  assert.equal(h.byId('agent-share-endpoint').value, local + '/mcp');
  h.change('agent-share-address-mode', 'lan');

  await h.click('agent-share-create');
  assert.deepEqual(h.requests.find(request => request.route === '/api/agent-share').body,
    {scope:'all', serial:''});
  const issued = h.byId('agent-share-text').value;
  const service = Object.keys(JSON.parse(issued).mcpServers)[0];
  const command = '/mcp__' + service + '__decklab-flash';
  assert.ok(h.byId('agent-share-flash-guide').textContent.includes(command));
  assert.ok(h.byId('agent-share-flash-guide').textContent.includes('decklab://guides/flash'));
  assert.doesNotMatch(h.byId('agent-share-flash-guide').textContent, /Bearer/);
  assert.doesNotMatch(h.copied.at(-1), /decklab-flash|decklab:\/\/guides/);
  assert.deepEqual(config(h), {
    type:'http', url:lan + '/mcp', headers:{Authorization:'Bearer ' + token('fixture-1')},
  });
  assert.match(h.copied.at(-1), /list_devices.*SN-A/);
  assert.ok(h.copied.at(-1).includes(issued));
  assert.equal(h.byId('agent-share-prompt').value, h.copied.at(-1));
  assert.match(h.byId('agent-share-status').textContent, /已自动复制/);
  await h.click('agent-share-copy-flash');
  assert.equal(h.copied.at(-1), command);
  assert.match(h.byId('agent-share-status').textContent, /不含令牌/);
  assert.equal(h.byId('agent-share-text').value, issued);
  assert.equal(h.count('/api/agent-share'), 1);
  assert.equal(h.byId('agent-share-create').hidden, true);
  assert.equal(h.byId('agent-share-copy').hidden, false);
  assert.equal(h.byId('agent-share-text').hidden, false);
  await h.click('agent-share-create');
  assert.equal(h.grants.length, 1, 'copying an existing grant never mints another');
  assert.ok(!h.byId('agent-share-grants').textContent.includes(token('fixture-1')));

  h.change('agent-share-url', 'https://legacy.example.test', 'input');
  assert.equal(config(h).url, 'https://legacy.example.test/mcp');
  assert.equal(h.grants.length, 1, 'editing the origin reuses the issued grant');
  h.change('agent-share-url', 'https://fixture:password@legacy.example.test', 'input');
  assert.equal(h.byId('agent-share-text').value, '');
  assert.ok(h.byId('agent-share-copy').disabled && h.byId('agent-share-create').disabled);
  h.change('agent-share-url', lan, 'input');
  assert.equal(h.byId('agent-share-text').value, issued);

  h.controls.rejectClipboard = true;
  await h.click('agent-share-copy');
  assert.equal(h.controls.nativeCopies, 1, 'clipboard rejection keeps the HTTP fallback');
  h.controls.rejectClipboard = false;
  await h.click('agent-share-copy');
  assert.ok(h.copied.at(-1).includes(h.byId('agent-share-text').value));
  h.byId('agent-share-grants').children[0].children[1].click();
  await tick();
  assert.equal(h.grants[0].revoked, 2);
  assert.equal(h.document.getElementById('agent-share-flash-guide'), null);
  assert.equal(h.byId('agent-share-grants').children[0].children.length, 1, 'revoked entries have no revoke action');
  assert.equal(h.byId('agent-share-text').value, '');
  assert.match(h.byId('agent-share-status').textContent, /相关终端会话已关闭/);

  h.select({key:'usb-attachment', label:'串口', alive:true, connection_id:'fixture-connection'});
  await h.click('agent-share-close');
  await h.click('b-agent-share');
  h.change('agent-share-scope', 'device');
  assert.equal(h.byId('agent-share-create').disabled, false, 'an active port can be shared without a board serial');
  assert.match(h.byId('agent-share-hint').textContent, /无需识别/);
  await h.click('agent-share-create');
  assert.deepEqual(h.requests.filter(request => request.route === '/api/agent-share').at(-1).body,
    {scope:'connection', key:'usb-attachment', connection_id:'fixture-connection'});
  assert.equal(config(h).headers.Authorization, 'Bearer ' + token('fixture-2'));
  assert.equal(h.document.getElementById('agent-share-flash-guide'), null);
  assert.match(h.byId('agent-share-hint').textContent, /当前串口连接/);
  const previousField = h.byId('agent-share-text');
  await h.click('agent-share-close');
  assert.equal(previousField.value, '', 'closing the dialog erases the old field');
  assert.ok(h.document.getElementById('agent-share-text') === null, 'unexpected element agent-share-text');
  h.select({key:'usb-attachment', label:'串口', alive:false});
  await h.click('b-agent-share');
  assert.ok(h.document.getElementById('agent-share-copy-prompt') === null, 'unexpected element agent-share-copy-prompt');
  h.change('agent-share-scope', 'device');
  assert.equal(h.byId('agent-share-scope').value, 'device', 'an unavailable port does not widen the grant');
  assert.equal(h.byId('agent-share-create').disabled, true);
}

async function stationGrantInstructions() {
  const h = await fixture({public_origin:station});
  h.select(boardA);
  await h.click('b-agent-share-all');
  assert.equal(h.byId('agent-share-scope').value, 'all');
  assert.ok(h.document.getElementById('agent-share-copy-prompt') === null, 'unexpected element agent-share-copy-prompt');
  await h.click('agent-share-create');
  const text = h.copied.at(-1);
  const json = h.byId('agent-share-text').value;
  assert.match(text, /DeckLab MCP.*list_devices/);
  assert.match(text, /指定.*设备/);
  assert.doesNotMatch(text, /SN-A|Board A/);
  assert.equal(text.split(json).length, 2);
  assert.equal(h.byId('agent-share-prompt').value, text);
  assert.equal(config(h).url, station + '/mcp');
  await h.click('agent-share-copy-json');
  assert.equal(h.copied.at(-1), json);
  await h.click('agent-share-copy');
  assert.equal(h.copied.at(-1), text);
  assert.equal(h.count('/api/agent-share'), 1);
  const preview = h.byId('agent-share-prompt');
  h.change('agent-share-scope', 'device');
  assert.doesNotMatch(preview.value, /Bearer/);
  await h.click('agent-share-create');
  assert.match(h.copied.at(-1), /list_devices.*SN-A/);
  assert.doesNotMatch(h.copied.at(-1), /fixture-1/);
  await h.click('agent-share-copy-prompt');
  assert.doesNotMatch(h.copied.at(-1), /mcpServers|Bearer/);
  h.change('agent-share-scope', 'all');
  h.controls.rejectClipboard = h.controls.rejectNativeCopy = true;
  await h.click('agent-share-create');
  assert.match(h.byId('agent-share-status').textContent, /手动复制/);
  assert.match(h.byId('agent-share-prompt').value, /list_devices[\s\S]*Bearer/);
  await h.click('agent-share-close');
}

async function grantRaces() {
  const h = await fixture();
  await h.click('b-agent-share');
  h.change('agent-share-scope', 'device');
  const grant = h.controls.grantGate = deferred();
  await h.click('agent-share-create');
  h.change('agent-share-address-mode', 'local');
  h.change('agent-share-scope', 'all');
  assert.equal(h.byId('agent-share-scope').value, 'device');
  assert.equal(h.byId('agent-share-create').disabled, true);
  await h.click('agent-share-create');
  assert.equal(h.count('/api/agent-share'), 1, 'pending scope and address changes cannot duplicate a grant');

  await h.click('agent-share-close');
  h.select(boardB);
  await h.click('b-agent-share');
  h.change('agent-share-scope', 'device');
  const oldCopies = h.copied.length;
  grant.resolve();
  await tick();
  assert.equal(h.byId('agent-share-text').value, '', 'stale grants cannot replace a new dialog');
  assert.equal(h.copied.length, oldCopies, 'closing prevents copying the late old grant');
  assert.match(h.byId('agent-share-hint').textContent, /SN-B/);
  assert.equal(h.byId('agent-share-create').disabled, false);
  await h.click('agent-share-create');
  assert.ok(h.byId('agent-share-text').value);
  h.change('agent-share-scope', 'all');
  assert.equal(h.byId('agent-share-text').value, '', 'scope changes clear the old credentials');
  assert.equal(h.byId('agent-share-copy').disabled, true);

  const exerciseRejectedCopy = async (changeView, button = 'agent-share-copy') => {
    const rejection = h.controls.clipboardGate = deferred();
    await h.click(button);
    const fallbacks = h.controls.nativeCopies;
    await changeView();
    rejection.reject(new Error('Fixture delayed Clipboard rejection'));
    await tick();
    assert.equal(h.controls.nativeCopies, fallbacks, 'a stale grant must not reach the fallback clipboard');
    assert.equal(h.byId('agent-share-text').value, '');
  };
  await h.click('agent-share-create');
  assert.deepEqual(h.requests.filter(request => request.route === '/api/agent-share').at(-1).body,
    {scope:'all', serial:''});
  await exerciseRejectedCopy(() => h.change('agent-share-scope', 'device'));
  await h.click('agent-share-create');
  await exerciseRejectedCopy(() => h.change('agent-share-scope', 'all'), 'agent-share-copy-flash');
  assert.equal(h.document.getElementById('agent-share-copy-flash'), null);
  h.change('agent-share-scope', 'device');

  await h.click('agent-share-create');
  await exerciseRejectedCopy(async () => {
    await h.click('agent-share-close');
    h.select(boardA);
    await h.click('b-agent-share');
    h.change('agent-share-scope', 'device');
  });
  assert.match(h.byId('agent-share-hint').textContent, /SN-A/);
}

async function pageLinkRaces() {
  const h = await fixture();
  await h.click('b-share');
  assert.equal(h.copied.at(-1), lan + '/share/fixture-web-link');
  const request = h.controls.linkGate = deferred();
  await h.click('b-device-share');
  assert.ok(h.byId('b-device-share').disabled && h.byId('b-share').disabled);
  h.select(boardB);
  assert.equal(h.byId('b-device-share').disabled, false);
  await h.click('b-device-share');
  assert.equal(h.copied.at(-1), lan + '/share/fixture-web-link#device=SN-B');
  const copyCount = h.copied.length;
  request.resolve();
  await tick();
  assert.equal(h.copied.length, copyCount, 'a delayed result cannot copy the former device link');
  assert.match(h.byId('device-share-status').textContent, /24 小时有效/);

  h.controls.rejectLink = true;
  await h.click('b-device-share');
  assert.match(h.byId('device-share-status').textContent, /分享失败/);
  assert.ok(!h.byId('b-share').disabled && !h.byId('b-device-share').disabled);
  h.controls.rejectLink = false;
  h.controls.rejectClipboard = h.controls.rejectNativeCopy = true;
  await h.click('b-device-share');
  const fallback = h.byId('share-link-copy');
  assert.equal(fallback.value, lan + '/share/fixture-web-link#device=SN-B');
  assert.ok(h.document.activeElement === fallback, 'manual copy field must have focus');
  assert.equal(fallback.selectionEnd, fallback.value.length);
  h.select(boardA);
  assert.ok(h.document.getElementById('share-link-copy') === null, 'unexpected element share-link-copy');
}

async function originAndAccess() {

  const limited = {share_local_only:true, local_origin:local, share_host_allowed:true};
  const loopback = await fixture(limited);
  assert.equal(archiveOrigin(loopback), '');
  await loopback.click('b-device-share');
  assert.equal(loopback.count('/api/share-link'), 0);
  assert.match(loopback.byId('device-share-status').textContent, /仅限本机.*监听地址/);
  await loopback.click('b-agent-share');
  assert.equal(loopback.byId('agent-share-address-mode').value, 'local');
  await loopback.click('agent-share-create');
  assert.equal(config(loopback).url, local + '/mcp');
  loopback.change('agent-share-address-mode', 'lan');
  assert.equal(loopback.byId('agent-share-endpoint').value, '');
  assert.match(loopback.byId('agent-share-dialog').textContent, /仅限本机.*监听地址/);

  const members = await fixture({...limited, collaboration_enabled:true}, 'https://localhost:8443');
  await members.click('b-device-share');
  members.change('collaboration-name', '同事甲', 'input');
  await members.click('collaboration-save');
  assert.ok(!members.requests.some(r => r.method === 'POST' && r.route === '/api/collaborators'));
  assert.match(members.byId('collaboration-dialog').textContent, /仅限本机.*监听地址/);
  const proxy = await fixture({...limited, public_origin:station});
  assert.equal(archiveOrigin(proxy), station);
  const open = await fixture({open_access:true, share_enabled:false, mcp_enabled:false});
  assert.equal(open.byId('b-device-share').hidden, false);
  assert.equal(open.byId('b-device-share').disabled, false);
  await open.click('b-device-share');
  assert.equal(open.copied.at(-1), lan + '/#device=SN-A');
  assert.deepEqual(open.requests.map(request => request.route), ['/api/access']);
  await open.click('b-agent-share');
  assert.ok(open.byId('agent-share-copy-endpoint').disabled && open.byId('agent-share-create').disabled);
  assert.equal(open.byId('agent-share-endpoint').value, '');
  assert.match(open.byId('agent-share-mcp-status').textContent, /服务端/);
  assert.match(open.byId('agent-share-hint').textContent, /MCP 调用仍需令牌/);
  await open.click('agent-share-create');
  assert.equal(open.count('/api/agent-share'), 0, 'unavailable MCP does not issue an unused credential');

  const denied = await fixture({share_enabled:false, agent_share_enabled:false});
  assert.equal(denied.byId('b-share').hidden, true);
  assert.ok(denied.byId('b-device-share').disabled && denied.byId('b-agent-share').disabled);
  await denied.click('b-device-share');
  await denied.click('b-agent-share');
  assert.equal(denied.count('/api/share-link') + denied.count('/api/agent-share'), 0);

  for (const [configured, dedicated] of [[station,false], ['',false], [station,true], ['',true]]) {
    const h = await fixture({public_origin:configured, dedicated_https:dedicated, local_origin:local, share_host_allowed:false},
      'https://unknown.example.test');
    if (dedicated && !configured) {
      assert.equal(archiveOrigin(h), '');
      await h.click('b-device-share');
      assert.equal(h.copied.length, 0);
      assert.equal(h.count('/api/share-link'), 0);
      await h.click('b-agent-share');
      assert.equal(h.byId('agent-share-create').disabled, true);
      continue;
    }
    const expected = configured || lan;
    assert.equal(archiveOrigin(h), expected, 'archive shares use the station origin');
    await h.click('b-device-share');
    assert.equal(h.copied.at(-1), expected + '/share/fixture-web-link#device=SN-A');
    await h.click('b-agent-share');
    await h.click('agent-share-create');
    assert.equal(config(h).url, expected + '/mcp');
    if (configured) {
      h.change('agent-share-url', 'https://unknown.example.test', 'input');
      assert.equal(h.byId('agent-share-text').value, '', 'untrusted endpoints cannot display the credential');
      h.change('agent-share-address-mode', 'local');
      assert.equal(h.byId('agent-share-endpoint').value, local + '/mcp');
    }
  }

  for (const [browser, expected] of [[local, 'https://192.0.2.10:8443'],
    ['http://100.64.0.3:8898', 'https://100.64.0.3:8443'],
    ['https://100.64.0.3:9443', 'https://100.64.0.3:9443']]) {
    const h = await fixture({local_origin:local, share_host_allowed:true,
      lan_hosts:['192.0.2.10'], share_https_port:8443, collaboration_enabled:true}, browser);
    assert.equal(archiveOrigin(h), expected);
    await h.click('b-agent-share');
    await h.click('agent-share-create');
    assert.equal(config(h).url, expected + '/mcp');
    h.change('agent-share-address-mode', 'local');
    assert.equal(h.byId('agent-share-endpoint').value, local + '/mcp');
  }
}

async function windowsFirewall() {
  const access = {public_origin:station, collaboration_enabled:true, agent_share_enabled:true, share_enabled:true,
    mcp_enabled:true, windows_firewall:{port:9443, profiles:{Private:'Missing'}}};
  const h = await fixture(access);
  const dialog = h.byId('collaboration-dialog');
  assert.equal(h.count('/api/access'), 1);
  await h.click('b-share');
  assert.match(dialog.textContent, /Windows 防火墙TCP 9443.*未找到匹配的入站允许规则/);
  assert.match(dialog.textContent, /Windows 安全中心.*decklab.exe/);
  assert.equal(h.count('/api/access'), 2);
  h.change('collaboration-name', '测试', 'input');
  h.context.DeckLabSharing.updateAccess(access);
  assert.equal(h.count('/api/access'), 2, 'editing and normal access polls must not recheck');
  assert.equal(h.requests.some(r => r.method === 'POST'), false);
  const findCheck = node => node.tagName === 'button' && node.textContent === '重新检查'
    ? node : Array.from(node.childNodes || [], findCheck).find(Boolean);
  for (const [profiles,expected] of [
    [{Private:'Allowed'}, /另一台电脑打开工位首页验证/],
    [{Private:'Subnet'}, /同一子网/],
    [{Public:'Missing'}, /请改用可信的工作网络/],
    [{Domain:'Allowed', Public:'Review'}, /有入站规则需要核对/],
    [{Domain:'Allowed', Private:'Subnet'}, /各网络的入站规则不同.*域网络 · 有允许规则.*专用网络 · 仅本地子网/],
    [{Private:'Allowed', Public:'Missing'}, /各网络的入站规则不同.*公用网络 · 未找到允许规则/],
    [{Private:'Allowed', Public:'Allowed'}, /公用网络也允许访问/],
    [{Domain:'Missing', Private:'Missing'}, /未找到匹配的入站允许规则/],
    [{Domain:'FirewallOff'}, /检测到防火墙已关闭/],
    [{unknown:'Allowed'}, /未能读取防火墙规则/],
    [undefined, /未能读取防火墙规则/],
  ]) {
    access.windows_firewall.profiles = profiles;
    const button = findCheck(dialog);
    assert.equal(button.getAttribute('type') || button.type, 'button');
    button.click();
    await tick();
    assert.match(dialog.textContent, expected);
    assert.equal(h.byId('collaboration-name').value, '测试');
  }
  const count = h.count('/api/access');
  h.document.hidden = true;
  h.windowEvents.emit('online');
  assert.equal(h.count('/api/access'), count);
  h.document.hidden = false;
  const previous = deferred();
  h.controls.firewall = () => previous.promise;
  h.windowEvents.emit('focus');
  h.windowEvents.emit('online');
  h.windowEvents.emit('focus');
  assert.equal(h.count('/api/access'), count + 1);
  h.controls.firewall = null;
  access.windows_firewall.profiles = {Public:'Missing'};
  previous.resolve({ok:true, json:async () => ({windows_firewall:{port:9443, profiles:{Private:'Allowed'}}})});
  await tick();
  assert.equal(h.count('/api/access'), count + 2);
  assert.match(dialog.textContent, /当前是公用网络/);
  assert.equal(h.byId('collaboration-name').value, '测试');
  const hold = deferred();
  h.controls.firewall = () => hold.promise;
  findCheck(dialog).click();
  await tick();
  const signal = h.controls.probe;
  assert.match(dialog.textContent, /正在检查工位/);
  h.controls.firewall = null;
  access.windows_firewall = {port:18443, profiles:{Domain:'Missing'}};
  h.context.DeckLabSharing.updateAccess(access);
  await tick();
  assert.ok(signal.aborted);
  hold.resolve({ok:true, json:async () => ({windows_firewall:{port:9443, profiles:{Private:'Allowed'}}})});
  await tick();
  assert.match(dialog.textContent, /TCP 18443.*未找到匹配/);
  assert.doesNotMatch(dialog.textContent, /TCP 9443/);
  assert.equal(h.requests.some(r => r.method === 'POST'), false);
  await h.click('collaboration-save');
  assert.equal(h.requests.filter(r => r.method === 'POST').length, 1, 'an advisory cannot interrupt or duplicate an invitation');
  await h.click('collaboration-agent');
  const agent = h.byId('agent-share-dialog');
  h.change('agent-share-address-mode', 'lan');
  await tick();
  assert.match(agent.textContent, /Windows 防火墙/);
  h.change('agent-share-address-mode', 'local');
  assert.doesNotMatch(agent.textContent, /Windows 防火墙/);
  const afterClose = h.count('/api/access');
  h.windowEvents.emit('focus');
  h.windowEvents.emit('online');
  assert.equal(h.count('/api/access'), afterClose, 'a hidden notice must stop checking');
  h.context.DeckLabSharing.updateAccess({...access, windows_firewall:undefined});
  h.change('agent-share-address-mode', 'lan');
  assert.doesNotMatch(agent.textContent, /Windows 防火墙/);
  h.context.DeckLabSharing.updateAccess({});
  assert.equal(agent.open, false);
}

async function namedCollaborator() {
  const h = await fixture({collaboration_enabled:true});
  assert.equal(h.byId('b-agent-share-all').hidden, true);
  await h.click('b-device-share');
  assert.equal(h.byId('collaboration-dialog').open, true);
  assert.equal(h.byId('collaboration-save').disabled, true);
  h.change('collaboration-name', '同事甲', 'input');
  h.change('collaboration-role', 'maintainer');
  const notice = /切换接口管理模式.*修改本地用例.*TitanX/;
  assert.match(h.byId('collaboration-dialog').textContent, notice);
  h.byId('collaboration-delegate').checked = false;
  h.byId('collaboration-delegate').emit('change');
  assert.doesNotMatch(h.byId('collaboration-dialog').textContent, notice);
  h.byId('collaboration-delegate').checked = true;
  h.byId('collaboration-delegate').emit('change');
  await h.click('collaboration-save');
  const invitation = h.requests.find(request => request.method === 'POST' && request.route === '/api/collaborators');
  assert.deepEqual(invitation.body, {action:'invite', name:'同事甲', role:'maintainer', delegate:true, ttl:604800});
  assert.equal(h.copied.at(-1), lan + '/share/member-fixture-invite#device=SN-A');
  assert.match(h.byId('collaboration-dialog').textContent, /同事甲/);
  await h.click('collaboration-agent');
  assert.equal(h.byId('agent-share-dialog').open, true);
  h.change('agent-share-name', '同事甲的调试 Agent', 'input');
  h.change('agent-share-role', 'maintainer');
  assert.match(h.byId('agent-share-dialog').textContent, notice);
  h.change('agent-share-scope', 'device');
  assert.doesNotMatch(h.byId('agent-share-dialog').textContent, notice);
  h.change('agent-share-scope', 'all');
  assert.match(h.byId('agent-share-dialog').textContent, notice);
  h.change('agent-share-role', 'operator');
  assert.doesNotMatch(h.byId('agent-share-dialog').textContent, notice);
  await h.click('agent-share-create');
  assert.equal(h.document.getElementById('agent-share-flash-guide'), null);
  assert.equal(h.grants[0].name, '同事甲的调试 Agent');
  assert.match(h.copied.at(-1), /list_devices[\s\S]*mcpServers/);
  assert.doesNotMatch(h.copied.at(-1), /SN-A/);
}

async function existingCaseGrants() {
  const h = await fixture();
  h.grants.push({scope:'team-cases',role:'author',id:'a',actor:'Test',created:100,expires:3700},
    {scope:'team-cases',role:'debugger',id:'b',actor:'Test',created:100,expires:3700,
      serial:'SN-A',case_code:'OS_TEST_0002',pc_script_sha256:'a'.repeat(64)});
  await h.click('b-agent-share');
  const list = h.byId('agent-share-grants');
  assert.match(list.textContent,/仅编写团队用例/);
  assert.match(list.textContent,/单板调试 · SN SN-A · OS_TEST_0002 · 上位机 SHA-256 /);
  for (const row of Array.from(list.children)) {
    row.children[1].click();
    await tick();
  }
  assert.deepEqual(h.grants.map(g => g.revoked), [2, 2]);
  assert.equal(h.count('/api/agent-share'), 0);
}

async function diagnosticViewer() {
  // Run the embedded support page outside an administrator's workbench.
  const html = readAsset('native/mcp-gateway/internal/stationweb/support.html').toString();
  const script = html.match(/<script nonce="SCRIPT_NONCE">([\s\S]+?)<\/script>/)[1];
  const elements = {}, requests = [], copied = [], downloads = [];
  const document = {
    getElementById:id => elements[id],
    createTextNode:textContent => ({textContent, remove() {}}),
    createElement:tag => new Element(tag, document),
  };
  for (const name of ['status', 'result', 'refresh', 'copy']) elements[name] = document.createElement('div');
  elements.result.replaceChildren = () => { elements.result.textContent = ''; };
  const token = 'a'.repeat(43);
  const view = {
    AbortController, Blob, document, location:{hash:'#' + token}, addEventListener() {},
    setTimeout() {}, clearTimeout() {}, history:{replaceState(a,b,path) { view.path = path; }},
    navigator:{clipboard:{writeText:text => copied.push(text)}},
    URL:{createObjectURL(blob) { downloads.push(blob); return 'blob:demo'; }},
    fetch(url, options) {
      const request = deferred();
      requests.push({...request, url, options});
      return request.promise;
    },
  };
  async function respond(kind, after, data, status = 200) {
    const {url, options, resolve} = requests.shift();
    assert.equal(url, '/api/support');
    assert.equal(options.credentials, 'omit');
    assert.equal(options.headers.Authorization, 'DeckLab-Support ' + token);
    assert.equal(options.headers['X-DeckLab-Support-Log'], kind);
    assert.equal(options.headers['X-DeckLab-Support-After'], kind ? String(after) : undefined);
    resolve({ok:status === 200, status, json:async () => ({kind, after, ...data})});
    await tick();
  }
  view.window = view;
  vm.runInNewContext(script, view, {filename:'support.html'});
  assert.equal(view.path, '/support');
  const report = {collector:{}, https:{}, time:100, version:'demo'};
  await respond(undefined, 0, {report, expires:200, logs:{task_id:'task', serial:'board'}});
  assert.equal(requests.length, 0);
  const [flash, serial] = elements.result.children.filter(el => el.tagName === 'article');
  const button = (card, name) => card.children.find(el => el.tagName === 'section')
    .children.find(el => el.textContent === name);
  button(flash, '查看刷机日志').onclick();
  await respond('flash', 0, {state:'failed', gap:true, next:3, more:true,
    events:[{cursor:3, event:'executor-error', code:'image-invalid', message:'<test>'}]});
  assert.match(flash.textContent, /较早事件存在缺失/);
  assert.match(flash.textContent, /#3 .*image-invalid.*<test>/);
  button(flash, '下一页').onclick();
  await respond('flash', 3, {next:4, more:false, events:[{cursor:4, message:'finished'}]});
  assert.match(flash.textContent, /#4 .*finished/);
  assert.doesNotMatch(flash.textContent, /<test>/);
  button(serial, '下载全部').onclick();
  await respond('serial', 0, {next:70, more:true, data:''});
  await respond('serial', 70, {next:125, more:true, data:'line one\n'});
  await respond('serial', 125, {next:180, more:false, data:'line two\n'});
  assert.equal(await downloads[0].text(), 'line one\nline two\n');
  elements.copy.click();
  assert.deepEqual(JSON.parse(copied[0]), report);
  button(serial, '下载全部').onclick();
  button(serial, '取消读取').onclick();
  assert.equal(requests[0].options.signal.aborted, true);
  await respond('serial', 0, {next:125, more:false, data:'late'});
  assert.equal(downloads.length, 1);
  button(flash, '上一页').onclick();
  await respond('flash', 0, {}, 403);
  assert.equal(elements.result.textContent, '');
  assert.equal(elements.copy.disabled, true);
  assert.match(elements.status.textContent, /撤销/);
}

async function main() {
  await diagnosticViewer();
  await existingCaseGrants();
  await grantLifecycle();
  await stationGrantInstructions();
  await grantRaces();
  await pageLinkRaces();
  await originAndAccess();
  await namedCollaborator();
  await windowsFirewall();
  console.log('ok - share links, scoped Streamable HTTP grants, address rules, revocation and asynchronous clipboard isolation');
}

main().catch(error => { console.error(error); process.exitCode = 1; });
